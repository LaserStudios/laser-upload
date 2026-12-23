package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Diese Tests brauchen den Server aus server/ (npm run test:server startet ihn).
// GOOGLE_TOKEN_URL des Servers muss auf http://127.0.0.1:8799/token zeigen.
const testPassword = "test-passwort-123"

func testServer(t *testing.T) string {
	s := os.Getenv("TEST_SERVER")
	if s == "" {
		t.Skip("TEST_SERVER ist nicht gesetzt")
	}
	return s
}

type noDesktop struct{ folder string }

func (d noDesktop) PickFolder(string) (string, error) { return d.folder, nil }
func (noDesktop) PickFiles() ([]string, error)        { return nil, nil }
func (noDesktop) PickJSON() (string, error)           { return "", nil }
func (noDesktop) OpenURL(string)                      {}

type machine struct {
	*App
	kill context.CancelFunc
}

func newMachine(t *testing.T, dir, server, google, folder string) *machine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a, err := newApp(ctx, dir, server, google, noDesktop{folder})
	if err != nil {
		t.Fatal(err)
	}
	if !a.loggedIn() {
		if err := a.login(testPassword); err != nil {
			t.Fatal(err)
		}
	} else {
		a.resumeAll()
	}
	t.Cleanup(func() { a.shutdown(); cancel() })
	return &machine{a, cancel}
}

func (m *machine) job(t *testing.T, name string) hubJob {
	t.Helper()
	m.fetchState()
	for _, j := range m.view().Jobs {
		if j.Name == name {
			return j
		}
	}
	return hubJob{}
}

func (m *machine) waitFor(t *testing.T, name string, limit time.Duration, ok func(hubJob) bool) hubJob {
	t.Helper()
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		for _, p := range m.view().Preparing {
			if p.Error != "" {
				t.Fatal("Vorbereitung: ", p.Error)
			}
		}
		j := m.job(t, name)
		if j.ID != "" && ok(j) {
			return j
		}
		time.Sleep(100 * time.Millisecond)
	}
	j := m.job(t, name)
	t.Fatalf("Zeit abgelaufen: %+v, hier: %+v", j, j.Here)
	return j
}
func done(j hubJob) bool { return j.Status == "done" }

func makeFiles(t *testing.T, dir string, big int) map[string]string {
	t.Helper()
	sizes := map[string]int{"Clip 1.mov": big, "Ton/Ü ß & 'x'.wav": 300_000, "Ton/tief/leer.txt": 0, "a%20#?.txt": 12, "Ton/._weg": 5, "Thumbs.db": 5}
	sums := map[string]string{}
	src := rand.NewChaCha8([32]byte{byte(big)})
	for name, n := range sizes {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, n)
		_, _ = src.Read(b)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if !ignored(filepath.Base(p)) {
			s := md5.Sum(b)
			sums[name] = hex.EncodeToString(s[:])
		}
	}
	return sums
}

// throttle ist ein Vermittler zum Server, der Daten bremst, zählt und Verbindungen kappen kann.
type throttle struct {
	net.Listener
	mu    sync.Mutex
	conns map[net.Conn]bool
	bytes int64
	rate  int
}

func newThrottle(t *testing.T, target string, rate int) *throttle {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &throttle{Listener: ln, conns: map[net.Conn]bool{}, rate: rate}
	t.Cleanup(func() { ln.Close(); p.cut() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns[c], p.conns[up] = true, true
			p.mu.Unlock()
			go func() { _, _ = io.Copy(c, up); c.Close() }()
			go func() {
				defer up.Close()
				buf := make([]byte, 256<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						p.mu.Lock()
						p.bytes += int64(n)
						p.mu.Unlock()
						time.Sleep(time.Duration(n) * time.Second / time.Duration(p.rate))
						if _, e := up.Write(buf[:n]); e != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return p
}
func (p *throttle) url() string { return "http://" + p.Addr().String() }
func (p *throttle) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		c.Close()
	}
	p.conns = map[net.Conn]bool{}
}
func (p *throttle) count() int64 { p.mu.Lock(); defer p.mu.Unlock(); return p.bytes }

func TestCloudflare(t *testing.T) {
	server := testServer(t)
	proxy := newThrottle(t, strings.TrimPrefix(server, "http://"), 40<<20)
	src := filepath.Join(t.TempDir(), "Dreh Köln")
	const big = 400 << 20
	sums := makeFiles(t, src, big)
	data := t.TempDir()

	a := newMachine(t, data, proxy.url(), "", "")
	if err := a.begin(startRequest{Paths: []string{src}, Target: "r2"}); err != nil {
		t.Fatal(err)
	}
	j := a.waitFor(t, "Dreh Köln", time.Minute, func(j hubJob) bool { return j.BytesDone > 90<<20 })
	if j.Files != 4 {
		t.Fatalf("%d Dateien statt 4", j.Files)
	}
	proxy.cut() // WLAN weg
	a.waitFor(t, "Dreh Köln", time.Minute, func(j hubJob) bool { return j.BytesDone > 200<<20 })
	a.shutdown() // Rechner aus
	a.kill()
	before := a.job(t, "Dreh Köln")

	// Der zweite Rechner macht mit einer Kopie der Dateien an derselben Stelle weiter.
	clone := filepath.Join(t.TempDir(), "Kopie")
	if err := os.CopyFS(clone, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	b := newMachine(t, t.TempDir(), server, "", clone)
	id := b.job(t, "Dreh Köln").ID
	if err := b.join(id); err != nil {
		t.Fatal(err)
	}
	j = b.waitFor(t, "Dreh Köln", time.Minute, done)
	t.Logf("vor dem Wechsel %d MB, über die gebremste Leitung %d MB von %d MB", before.BytesDone>>20, proxy.count()>>20, big>>20)
	if proxy.count() > 600<<20 {
		t.Fatal("zu viel doppelt gesendet")
	}

	// Kunde: ohne Passwort, mit Passwort, Teilbereich
	get := func(c *http.Client, path string, header map[string]string) (*http.Response, []byte) {
		req, _ := http.NewRequest("GET", server+"/d/"+j.Slug+path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		r, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		body, _ := io.ReadAll(r.Body)
		return r, body
	}
	var info struct {
		Locked, Complete bool
		Files            []fileEntry
	}
	_, body := get(http.DefaultClient, "/info", nil)
	_ = json.Unmarshal(body, &info)
	if len(info.Files) != 4 || !info.Complete {
		t.Fatalf("%s", body)
	}
	for _, f := range info.Files {
		r, body := get(http.DefaultClient, fmt.Sprintf("/f/%d", f.I), nil)
		s := md5.Sum(body)
		if r.StatusCode != 200 || hex.EncodeToString(s[:]) != sums[f.Path] {
			t.Fatalf("%s: Status %d, Inhalt falsch", f.Path, r.StatusCode)
		}
		if f.Size == big {
			r, part := get(http.DefaultClient, fmt.Sprintf("/f/%d", f.I), map[string]string{"Range": "bytes=1000-1999"})
			if r.StatusCode != 206 || !bytes.Equal(part, body[1000:2000]) || r.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000-1999/%d", big) {
				t.Fatal("Teilbereich falsch", r.Status, r.Header)
			}
		}
	}
	if err := b.hub.call(b.ctx, "PATCH", "jobs/"+id, map[string]any{"password": "geheim"}, nil); err != nil {
		t.Fatal(err)
	}
	if r, _ := get(http.DefaultClient, "/f/0", nil); r.StatusCode != 403 {
		t.Fatal("Datei trotz Passwort offen")
	}
	jar, _ := cookiejar.New(nil)
	customer := &http.Client{Jar: jar}
	for pw, want := range map[string]int{"falsch": 403, "geheim": 200} {
		r, err := customer.Post(server+"/d/"+j.Slug+"/unlock", "application/json", strings.NewReader(`{"password":"`+pw+`"}`))
		if err != nil || r.StatusCode != want {
			t.Fatal(pw, err, r.StatusCode)
		}
		if c := r.Header.Get("Set-Cookie"); want == 200 {
			// Der Test läuft ohne HTTPS, deshalb wird das Secure-Cookie von Hand gesetzt.
			if r, _ := get(http.DefaultClient, "/f/0", map[string]string{"Cookie": strings.Split(c, ";")[0]}); r.StatusCode != 200 {
				t.Fatal("Passwort öffnet nicht")
			}
		}
	}

	if err := b.remove(id); err != nil {
		t.Fatal(err)
	}
	if r, _ := get(http.DefaultClient, "/info", nil); r.StatusCode != 404 {
		t.Fatal("Link geht nach dem Löschen noch")
	}
	for range 50 {
		if b.job(t, "Dreh Köln").ID == "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Löschen wird nicht fertig")
}

// Zwei Rechner gleichzeitig: jede Datei genau einmal.
func TestTwoMachines(t *testing.T) {
	server := testServer(t)
	src := filepath.Join(t.TempDir(), "Zwei")
	_ = os.MkdirAll(src, 0o755)
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("%03d.jpg", i)), bytes.Repeat([]byte{byte(i)}, 200_000), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := newMachine(t, t.TempDir(), server, "", src)
	b := newMachine(t, t.TempDir(), server, "", src)
	if err := a.begin(startRequest{Paths: []string{src}, Target: "r2", Days: 7}); err != nil {
		t.Fatal(err)
	}
	j := a.waitFor(t, "Zwei", time.Minute, func(j hubJob) bool { return j.Status != "preparing" })
	if err := b.join(j.ID); err != nil {
		t.Fatal(err)
	}
	j = a.waitFor(t, "Zwei", time.Minute, done)
	sent := a.runner(j.ID).moved.Load() + b.runner(j.ID).moved.Load()
	t.Logf("a %d MB, b %d MB", a.runner(j.ID).moved.Load()/1e6, b.runner(j.ID).moved.Load()/1e6)
	if sent != 300*200_000 || j.FilesDone != 300 {
		t.Fatalf("gesendet %d, fertig %d", sent, j.FilesDone)
	}
	if b.runner(j.ID).moved.Load() == 0 {
		t.Fatal("zweiter Rechner hat nichts getan")
	}
	if j.ExpiresAt == nil || *j.ExpiresAt-*j.DoneAt != 7*24*3600*1000 {
		t.Fatal("Löschfrist falsch")
	}
	if err := a.remove(j.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLogin(t *testing.T) {
	server := testServer(t)
	h := &Hub{base: server}
	if err := h.call(context.Background(), "GET", "state", nil, nil); !isStatus(err, 401) {
		t.Fatal("ohne Anmeldung erreichbar: ", err)
	}
	dir := t.TempDir()
	a := newMachine(t, dir, server, "", "")
	if again, _ := newApp(context.Background(), dir, server, "", noDesktop{}); !again.loggedIn() {
		t.Fatal("nach Neustart nicht mehr angemeldet")
	}
	a.fetchState()
	if err := a.hub.call(a.ctx, "DELETE", "devices/"+a.view().Device, nil, nil); err != nil {
		t.Fatal(err)
	}
	a.fetchState()
	if a.loggedIn() {
		t.Fatal("entfernter Rechner kommt noch rein")
	}
}

// ---------------------------------------------------------------- Nachgebautes Google Drive

type fakeFile struct {
	id, name, mime, parent string
	data                   []byte
}
type fakeSession struct {
	file *fakeFile
	size int64
	data []byte
	over bool
}
type fakeDrive struct {
	mu       sync.Mutex
	files    map[string]*fakeFile
	sessions map[string]*fakeSession
	received int64
	cutAt    int64 // bricht die Verbindung einmal ab, wenn so viele Bytes da sind
	limitAt  int   // so viele Anfragen für neue Uploads werden mit dem Tageslimit abgelehnt
	corrupt  bool  // die nächste große Datei kommt beschädigt an
	n        int
}

func newFakeDrive(t *testing.T) (*fakeDrive, string) {
	d := &fakeDrive{files: map[string]*fakeFile{"kundenordner1": {id: "kundenordner1", mime: folderMime}}, sessions: map[string]*fakeSession{}}
	s := httptest.NewServer(d)
	t.Cleanup(s.Close)
	return d, s.URL
}

var byParent = regexp.MustCompile(`^'([^']+)' in parents`)
var byName = regexp.MustCompile(`name='((?:[^'\\]|\\.)*)'`)

func (d *fakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer testzugang" {
		w.WriteHeader(401)
		return
	}
	reply := func(f *fakeFile) {
		s := md5.Sum(f.data)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id, "name": f.name, "mimeType": f.mime, "size": strconv.Itoa(len(f.data)), "md5Checksum": hex.EncodeToString(s[:]),
			"capabilities": map[string]bool{"canAddChildren": true}})
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/session/"); ok {
		d.put(w, r, id, reply)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.n++
	var meta struct {
		Name, MimeType string
		Parents        []string
	}
	if r.Method != "GET" {
		_ = json.NewDecoder(r.Body).Decode(&meta)
	}
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	switch {
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		if d.limitAt > 0 {
			d.limitAt--
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":{"message":"limit","errors":[{"reason":"userRateLimitExceeded"}]}}`)
			return
		}
		size, _ := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
		f := &fakeFile{id: fmt.Sprint("datei", d.n), name: meta.Name}
		if r.Method == "PATCH" {
			f = d.files[id]
		} else {
			f.parent = meta.Parents[0]
		}
		s := fmt.Sprint("s", d.n)
		d.sessions[s] = &fakeSession{file: f, size: size}
		w.Header().Set("Location", "http://"+r.Host+"/session/"+s)
	case r.Method == "POST":
		f := &fakeFile{id: fmt.Sprint("ordner", d.n), name: meta.Name, mime: meta.MimeType, parent: meta.Parents[0]}
		d.files[f.id] = f
		reply(f)
	case id == "files":
		q := r.URL.Query().Get("q")
		out := []map[string]any{}
		for _, f := range d.files {
			m := byName.FindStringSubmatch(q)
			if f.parent == byParent.FindStringSubmatch(q)[1] && (m == nil || strings.ReplaceAll(m[1], `\'`, `'`) == f.name) {
				s := md5.Sum(f.data)
				out = append(out, map[string]any{"id": f.id, "name": f.name, "mimeType": f.mime, "size": strconv.Itoa(len(f.data)), "md5Checksum": hex.EncodeToString(s[:])})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": out})
	case d.files[id] != nil:
		reply(d.files[id])
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"error":{"message":"weg","errors":[{"reason":"notFound"}]}}`)
	}
}

func (d *fakeDrive) put(w http.ResponseWriter, r *http.Request, id string, reply func(*fakeFile)) {
	d.mu.Lock()
	s := d.sessions[id]
	d.mu.Unlock()
	if s == nil {
		w.WriteHeader(404)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Range"), "bytes */") {
		var from, to, size int64
		if n, _ := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &size); n != 3 || size != s.size || from != int64(len(s.data)) || r.ContentLength != to-from+1 {
			http.Error(w, "falscher Bereich", 400)
			return
		}
		buf := make([]byte, 1<<20)
		for {
			n, err := r.Body.Read(buf)
			d.mu.Lock()
			s.data = append(s.data, buf[:n]...)
			d.received += int64(n)
			cut := d.cutAt > 0 && d.received > d.cutAt
			if cut {
				d.cutAt = 0
				s.data = s.data[:len(s.data)&^(256<<10-1)] // Google behält nur ganze 256-KiB-Blöcke
			}
			d.mu.Unlock()
			if cut {
				panic(http.ErrAbortHandler)
			}
			if err != nil {
				break
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if int64(len(s.data)) == s.size {
		if !s.over {
			s.over = true
			s.file.data = s.data
			if d.corrupt && s.size > 1<<20 {
				d.corrupt = false
				s.file.data = bytes.Clone(s.data)
				s.file.data[5] ^= 1
			}
			d.files[s.file.id] = s.file
		}
		reply(s.file)
		return
	}
	if len(s.data) > 0 {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.data)-1))
	}
	w.WriteHeader(308)
}

func (d *fakeDrive) tree(t *testing.T, root string) map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]string{}
	var walk func(id, prefix string)
	walk = func(id, prefix string) {
		for _, f := range d.files {
			if f.parent != id {
				continue
			}
			if f.mime == folderMime {
				walk(f.id, prefix+f.name+"/")
				continue
			}
			if _, dup := out[prefix+f.name]; dup {
				t.Fatal("doppelt: " + prefix + f.name)
			}
			s := md5.Sum(f.data)
			out[prefix+f.name] = hex.EncodeToString(s[:])
		}
	}
	walk(root, "")
	return out
}

func TestDrive(t *testing.T) {
	server := testServer(t)
	ln, err := net.Listen("tcp", "127.0.0.1:8799")
	if err != nil {
		t.Fatal(err)
	}
	tokens := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"access_token":"testzugang","expires_in":3600}`)
	})}
	go tokens.Serve(ln)
	t.Cleanup(func() { tokens.Close() })

	drive, url := newFakeDrive(t)
	proxy := newThrottle(t, strings.TrimPrefix(url, "http://"), 40<<20)
	const big = 300 << 20
	src := filepath.Join(t.TempDir(), "Dreh Drive")
	sums := makeFiles(t, src, big)
	drive.cutAt, drive.limitAt = 60<<20, 1

	data := t.TempDir()
	a := newMachine(t, data, server, proxy.url(), "")
	if err := a.hub.call(a.ctx, "POST", "google", googleAccess{"id", "secret", "refresh", "test@example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	q := startRequest{Paths: []string{src}, Target: "drive", Link: "https://drive.google.com/drive/folders/kundenordner1?usp=sharing"}
	if err := a.begin(q); err != nil {
		t.Fatal(err)
	}
	a.waitFor(t, "Dreh Drive", 90*time.Second, func(j hubJob) bool { return j.BytesDone > 170<<20 })
	a.shutdown() // mitten in der großen Datei beenden
	a.kill()

	b := newMachine(t, data, server, url, "") // derselbe Rechner nach dem Neustart
	b.waitFor(t, "Dreh Drive", time.Minute, done)
	check := func() {
		t.Helper()
		got := drive.tree(t, "kundenordner1")
		for name, sum := range sums {
			if got["Dreh Drive/"+name] != sum {
				t.Fatalf("%s fehlt oder ist falsch: %v", name, got)
			}
		}
		if len(got) != len(sums) {
			t.Fatal("zu viele Dateien: ", got)
		}
	}
	check()
	t.Logf("empfangen %d MB für %d MB", drive.received>>20, big>>20)
	if drive.received > big+20<<20 {
		t.Fatal("zu viel doppelt gesendet")
	}
	if err := b.remove(b.job(t, "Dreh Drive").ID); err != nil {
		t.Fatal(err)
	}

	// Noch einmal hochladen: alles schon da, nichts wird gesendet, nichts doppelt.
	before := drive.received
	if err := b.begin(q); err != nil {
		t.Fatal(err)
	}
	b.waitFor(t, "Dreh Drive", time.Minute, done)
	if check(); drive.received != before {
		t.Fatal("vorhandene Dateien wurden noch einmal gesendet")
	}
	if err := b.remove(b.job(t, "Dreh Drive").ID); err != nil {
		t.Fatal(err)
	}

	// Beschädigt angekommen: wird bemerkt und an derselben Stelle ersetzt.
	sums = makeFiles(t, src, 20<<20)
	drive.corrupt = true
	if err := b.begin(q); err != nil {
		t.Fatal(err)
	}
	b.waitFor(t, "Dreh Drive", time.Minute, done)
	if check(); drive.corrupt {
		t.Fatal("Fehlerfall nicht ausgelöst")
	}
}
