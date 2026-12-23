package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Hub spricht mit dem eigenen Server bei Cloudflare (Ordner server/).
type Hub struct {
	base string

	mu     sync.Mutex
	bearer string
	google googleToken
}

type googleToken struct {
	Token   string `json:"token"`
	Expires int64  `json:"expires"`
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

func isStatus(err error, status int) bool {
	var a *apiError
	return errors.As(err, &a) && a.Status == status
}

// Uploads laufen über HTTP/1.1, damit jeder Teil eine eigene Verbindung bekommt und die Leitung voll wird.
var transport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 20 * time.Second}).DialContext,
	TLSHandshakeTimeout:   20 * time.Second,
	MaxIdleConnsPerHost:   16,
	IdleConnTimeout:       60 * time.Second,
	ExpectContinueTimeout: time.Second,
	WriteBufferSize:       256 << 10,
	Protocols:             http1Only(),
}

func http1Only() *http.Protocols {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	return p
}

var httpClient = &http.Client{Transport: transport}

func (h *Hub) setToken(t string) {
	h.mu.Lock()
	h.bearer, h.google = t, googleToken{}
	h.mu.Unlock()
}

func (h *Hub) request(ctx context.Context, method, path string, body io.Reader, length int64, header map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, h.base+"/api/"+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.ContentLength = length
	}
	h.mu.Lock()
	if h.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+h.bearer)
	}
	h.mu.Unlock()
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 256<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != 200 {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = fmt.Sprintf("Der Server antwortet mit Fehler %d.", res.StatusCode)
		}
		return &apiError{res.StatusCode, e.Error}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (h *Hub) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if in == nil {
		return h.request(ctx, method, path, nil, 0, nil, out)
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return h.request(ctx, method, path, bytes.NewReader(b), int64(len(b)), map[string]string{"Content-Type": "application/json"}, out)
}

// googleToken liefert einen kurzlebigen Zugang. Der dauerhafte Zugang bleibt auf dem Server.
func (h *Hub) googleToken(ctx context.Context) (string, error) {
	h.mu.Lock()
	t := h.google
	h.mu.Unlock()
	if t.Token != "" && time.UnixMilli(t.Expires).After(time.Now().Add(5*time.Minute)) {
		return t.Token, nil
	}
	if err := h.call(ctx, "GET", "google", nil, &t); err != nil {
		return "", err
	}
	h.mu.Lock()
	h.google = t
	h.mu.Unlock()
	return t.Token, nil
}

func (h *Hub) dropGoogleToken() {
	h.mu.Lock()
	h.google = googleToken{}
	h.mu.Unlock()
}

// ---------------------------------------------------------------- Übertragung überwachen

var errStalled = errors.New("Verbindung hängt")

// watchBody meldet jeden gelesenen Block und bricht ab, wenn die Leitung zu lange steht.
type watchBody struct {
	r      io.Reader
	timer  *time.Timer
	onRead func(int)
}

const (
	stallTimeout  = 90 * time.Second
	answerTimeout = 5 * time.Minute // nach dem letzten Byte darf der Server länger brauchen
)

func newWatchBody(ctx context.Context, r io.Reader, onRead func(int)) (context.Context, *watchBody, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	w := &watchBody{r: r, onRead: onRead}
	w.timer = time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	return ctx, w, func() { w.timer.Stop(); cancel(nil) }
}

func (w *watchBody) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if err != nil {
		w.timer.Reset(answerTimeout)
	} else {
		w.timer.Reset(stallTimeout)
	}
	if n > 0 {
		w.onRead(n)
	}
	return n, err
}
