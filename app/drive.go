package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const folderMime = "application/vnd.google-apps.folder"

type Drive struct {
	hub  *Hub
	base string // https://www.googleapis.com
}

type driveFile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size,string"`
	MD5      string `json:"md5Checksum"`
}

type driveError struct {
	Status  int
	Reason  string
	Message string
}

func (e *driveError) Error() string {
	switch e.Reason {
	case "storageQuotaExceeded", "teamDriveFileLimitExceeded":
		return "Der Google-Drive-Speicher ist voll."
	case "insufficientFilePermissions", "insufficientPermissions", "cannotAddParent", "teamDriveMembershipRequired":
		return "Kein Schreibrecht im Drive-Ordner. Der Kunde muss dein Konto als Bearbeiter hinzufügen."
	case "notFound":
		return "Der Drive-Ordner ist nicht erreichbar. Stimmt der Link, und ist er für dein Konto freigegeben?"
	}
	return fmt.Sprintf("Google Drive meldet Fehler %d: %s", e.Status, e.Message)
}

// throttled: Google bremst. Das umfasst auch das Tageslimit von 750 GB pro Konto.
func (e *driveError) throttled() bool {
	switch e.Reason {
	case "userRateLimitExceeded", "rateLimitExceeded", "dailyLimitExceeded", "uploadLimitExceeded", "sharingRateLimitExceeded":
		return true
	}
	return e.Status == 429
}
func (e *driveError) permanent() bool {
	return !e.throttled() && e.Status >= 400 && e.Status < 500 && e.Status != 401 && e.Status != 408
}

func readDriveError(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	e := &driveError{Status: res.StatusCode}
	var j struct {
		Error struct {
			Message string
			Errors  []struct{ Reason string }
		}
	}
	if json.Unmarshal(b, &j) == nil {
		e.Message = j.Error.Message
		if len(j.Error.Errors) > 0 {
			e.Reason = j.Error.Errors[0].Reason
		}
	}
	return e
}

func (d *Drive) do(ctx context.Context, method, target string, body io.Reader, length int64, header map[string]string) (*http.Response, error) {
	tok, err := d.hub.googleToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = length
	if length == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := httpClient.Do(req)
	if err == nil && res.StatusCode == 401 {
		d.hub.dropGoogleToken()
	}
	return res, err
}

func (d *Drive) json(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var b []byte
	if in != nil {
		b, _ = json.Marshal(in)
	}
	res, err := d.do(ctx, method, d.base+"/drive/v3/"+path, bytes.NewReader(b), int64(len(b)), map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return readDriveError(res)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

var folderLink = regexp.MustCompile(`(?:/folders/|[?&]id=)([A-Za-z0-9_-]{10,})`)
var plainID = regexp.MustCompile(`^[A-Za-z0-9_-]{15,}$`)

func folderID(link string) string {
	link = strings.TrimSpace(link)
	if m := folderLink.FindStringSubmatch(link); m != nil {
		return m[1]
	}
	if plainID.MatchString(link) {
		return link
	}
	return ""
}

func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (d *Drive) list(ctx context.Context, q string) ([]driveFile, error) {
	var out []driveFile
	page := ""
	for {
		v := url.Values{"q": {q + " and trashed=false"}, "pageSize": {"1000"}, "supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"},
			"fields": {"nextPageToken,files(id,name,mimeType,size,md5Checksum)"}}
		if page != "" {
			v.Set("pageToken", page)
		}
		var r struct {
			Files         []driveFile
			NextPageToken string
		}
		if err := d.json(ctx, "GET", "files?"+v.Encode(), nil, &r); err != nil {
			return nil, err
		}
		out = append(out, r.Files...)
		if page = r.NextPageToken; page == "" {
			return out, nil
		}
	}
}

func (d *Drive) folder(ctx context.Context, parent, name string) (string, error) {
	found, err := d.list(ctx, quote(parent)+" in parents and name="+quote(name)+" and mimeType="+quote(folderMime))
	if err != nil {
		return "", err
	}
	if len(found) > 0 {
		return found[0].ID, nil
	}
	var f driveFile
	err = d.json(ctx, "POST", "files?supportsAllDrives=true&fields=id", map[string]any{"name": name, "mimeType": folderMime, "parents": []string{parent}}, &f)
	return f.ID, err
}

// canWrite prüft den Kundenordner, bevor irgendetwas angelegt wird.
func (d *Drive) canWrite(ctx context.Context, id string) error {
	var f struct {
		MimeType     string
		Capabilities struct{ CanAddChildren bool }
	}
	if err := d.json(ctx, "GET", "files/"+url.PathEscape(id)+"?supportsAllDrives=true&fields=mimeType,capabilities/canAddChildren", nil, &f); err != nil {
		return err
	}
	if f.MimeType != folderMime {
		return errors.New("Der Link zeigt nicht auf einen Drive-Ordner.")
	}
	if !f.Capabilities.CanAddChildren {
		return &driveError{Status: 403, Reason: "insufficientFilePermissions"}
	}
	return nil
}

// ---------------------------------------------------------------- Fortsetzbarer Upload

var errSessionGone = errors.New("Upload-Sitzung abgelaufen")

// startSession legt eine Sitzung an, die eine Woche lang fortgesetzt werden kann, auch von einem anderen Rechner.
// existing: gleichnamige Datei, die eine neue Version bekommt.
func (d *Drive) startSession(ctx context.Context, parent, name, existing string, size int64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	method, path, meta := "POST", "files", map[string]any{"name": name, "parents": []string{parent}}
	if existing != "" {
		method, path, meta = "PATCH", "files/"+url.PathEscape(existing), map[string]any{}
	}
	b, _ := json.Marshal(meta)
	res, err := d.do(ctx, method, d.base+"/upload/drive/v3/"+path+"?uploadType=resumable&supportsAllDrives=true&fields=id,name,size,md5Checksum",
		bytes.NewReader(b), int64(len(b)), map[string]string{"Content-Type": "application/json; charset=UTF-8", "X-Upload-Content-Length": strconv.FormatInt(size, 10)})
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", readDriveError(res)
	}
	loc := res.Header.Get("Location")
	if loc == "" {
		return "", errors.New("Google hat keine Upload-Sitzung geliefert.")
	}
	return loc, nil
}

// createEmpty legt eine Datei ohne Inhalt an. Dafür braucht Drive keine Upload-Sitzung.
func (d *Drive) createEmpty(ctx context.Context, parent, name string) error {
	var f driveFile
	return d.json(ctx, "POST", "files?supportsAllDrives=true&fields=id", map[string]any{"name": name, "parents": []string{parent}}, &f)
}

// sessionAnswer liest den Stand einer Sitzung: fertige Datei oder Zahl der sicher gespeicherten Bytes.
func sessionAnswer(res *http.Response) (*driveFile, int64, error) {
	defer res.Body.Close()
	switch {
	case res.StatusCode == 200 || res.StatusCode == 201:
		var f driveFile
		return &f, 0, json.NewDecoder(res.Body).Decode(&f)
	case res.StatusCode == 308:
		r := res.Header.Get("Range")
		if r == "" {
			return nil, 0, nil
		}
		last, err := strconv.ParseInt(r[strings.LastIndex(r, "-")+1:], 10, 64)
		return nil, last + 1, err
	case res.StatusCode == 404 || res.StatusCode == 410:
		return nil, 0, errSessionGone
	}
	return nil, 0, readDriveError(res)
}

func (d *Drive) sessionState(ctx context.Context, session string, size int64) (*driveFile, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := d.do(ctx, "PUT", session, nil, 0, map[string]string{"Content-Range": fmt.Sprintf("bytes */%d", size)})
	if err != nil {
		return nil, 0, err
	}
	return sessionAnswer(res)
}

func (d *Drive) sendChunk(ctx context.Context, session string, body io.Reader, from, length, size int64, onRead func(int)) (*driveFile, int64, error) {
	ctx, w, stop := newWatchBody(ctx, body, onRead)
	defer stop()
	h := map[string]string{"Content-Range": fmt.Sprintf("bytes %d-%d/%d", from, from+length-1, size)}
	res, err := d.do(ctx, "PUT", session, w, length, h)
	if err != nil {
		return nil, 0, err
	}
	return sessionAnswer(res)
}
