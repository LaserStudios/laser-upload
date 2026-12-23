package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Google wird genau einmal verbunden. Der Zugang geht an den eigenen Server, danach
// braucht kein Rechner mehr eine Google-Anmeldung.

type googleAccess struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	RefreshToken string `json:"refreshToken"`
	Email        string `json:"email"`
}

func rcloneConfigFile() string {
	if p := os.Getenv("RCLONE_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "rclone", "rclone.conf")
}

// rcloneAccess liest vorhandene Drive-Anmeldungen mit eigener Client-ID aus rclone.
func rcloneAccess(file string) map[string]googleAccess {
	out := map[string]googleAccess{}
	f, err := os.Open(file)
	if err != nil {
		return out
	}
	defer f.Close()
	section, values := "", map[string]string{}
	flush := func() {
		var t struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.Unmarshal([]byte(values["token"]), &t)
		if values["type"] == "drive" && values["client_id"] != "" && values["client_secret"] != "" && t.RefreshToken != "" {
			out[section] = googleAccess{ClientID: values["client_id"], ClientSecret: values["client_secret"], RefreshToken: t.RefreshToken}
		}
		values = map[string]string{}
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			section = line[1 : len(line)-1]
		} else if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			values[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	flush()
	return out
}

const googleTokenURL = "https://oauth2.googleapis.com/token"

func (a *App) importRclone(name string) error {
	acc, ok := rcloneAccess(rcloneConfigFile())[name]
	if !ok {
		return errors.New("Diese rclone-Anmeldung gibt es nicht mehr.")
	}
	return a.connectGoogle(acc)
}

func (a *App) connectGoogle(acc googleAccess) error {
	tok, err := exchange(a.ctx, url.Values{"grant_type": {"refresh_token"}, "client_id": {acc.ClientID}, "client_secret": {acc.ClientSecret}, "refresh_token": {acc.RefreshToken}})
	if err != nil {
		return err
	}
	if acc.Email, err = a.email(tok.AccessToken); err != nil {
		return friendly(err)
	}
	if err := a.hub.call(a.ctx, "POST", "google", acc, nil); err != nil {
		return friendly(err)
	}
	a.hub.dropGoogleToken()
	a.fetchState()
	return nil
}

type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func exchange(ctx context.Context, v url.Values) (oauthToken, error) {
	var t oauthToken
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", googleTokenURL, strings.NewReader(v.Encode()))
	if err != nil {
		return t, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := httpClient.Do(req)
	if err != nil {
		return t, friendly(err)
	}
	defer res.Body.Close()
	if json.NewDecoder(res.Body).Decode(&t) != nil || res.StatusCode != 200 || t.AccessToken == "" {
		return t, errors.New("Google lehnt diese Anmeldung ab. Bitte neu bei Google anmelden.")
	}
	return t, nil
}

func (a *App) email(token string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", a.drive.base+"/drive/v3/about?fields=user(emailAddress)", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", readDriveError(res)
	}
	var r struct{ User struct{ EmailAddress string } }
	err = json.NewDecoder(res.Body).Decode(&r)
	return r.User.EmailAddress, err
}

// loginGoogle: Anmeldung im Browser mit der JSON-Datei des Desktop-Clients aus der Google Cloud.
func (a *App) loginGoogle() error {
	file, err := a.desktop.PickJSON()
	if err != nil || file == "" {
		return err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var c struct {
		Installed struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		}
	}
	if json.Unmarshal(b, &c) != nil || c.Installed.ClientID == "" {
		return errors.New("Das ist nicht die JSON-Datei eines Desktop-Clients aus der Google Cloud.")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	random := func() string {
		x := make([]byte, 32)
		_, _ = rand.Read(x)
		return base64.RawURLEncoding.EncodeToString(x)
	}
	state, verifier := random(), random()
	challenge := sha256.Sum256([]byte(verifier))
	redirect := "http://" + ln.Addr().String()
	codes := make(chan string, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<p style='font:18px sans-serif;margin:40px'>Fertig. Du kannst dieses Fenster schließen und zurück zu Laser Upload gehen.</p>"))
		select {
		case codes <- r.URL.Query().Get("code"):
		default:
		}
	})}
	go srv.Serve(ln)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	a.desktop.OpenURL("https://accounts.google.com/o/oauth2/v2/auth?" + url.Values{
		"client_id": {c.Installed.ClientID}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {"https://www.googleapis.com/auth/drive"},
		"access_type": {"offline"}, "prompt": {"consent select_account"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}.Encode())
	var code string
	select {
	case code = <-codes:
	case <-time.After(5 * time.Minute):
		return errors.New("Die Google-Anmeldung wurde nicht abgeschlossen.")
	case <-a.ctx.Done():
		return a.ctx.Err()
	}
	if code == "" {
		return errors.New("Die Google-Anmeldung wurde abgebrochen.")
	}
	t, err := exchange(a.ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {c.Installed.ClientID}, "client_secret": {c.Installed.ClientSecret},
		"code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil {
		return err
	}
	return a.connectGoogle(googleAccess{ClientID: c.Installed.ClientID, ClientSecret: c.Installed.ClientSecret, RefreshToken: t.RefreshToken})
}
