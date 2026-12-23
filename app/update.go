package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const releaseURL = "https://github.com/LaserStudios/laser-upload/releases/download/app/"

// Updater lädt neue Versionen im Hintergrund und tauscht sie aus, wenn gerade nichts hochlädt.
type Updater struct {
	app *App

	mu   sync.Mutex
	next string // bereitliegende Version
	file string
}

type releaseInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for k := range 3 {
		var m, n int
		if k < len(x) {
			m, _ = strconv.Atoi(x[k])
		}
		if k < len(y) {
			n, _ = strconv.Atoi(y[k])
		}
		if m != n {
			return m > n
		}
	}
	return false
}

func (u *Updater) ready() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.next
}

func (u *Updater) run() {
	if !canUpdate() {
		return
	}
	first := true
	for u.app.ctx.Err() == nil {
		if err := u.check(); err == nil && first && u.ready() != "" && !u.app.busy() {
			_ = u.apply() // direkt nach dem Start stört ein Neustart niemanden
		}
		first = false
		wait(u.app.ctx, 6*time.Hour)
	}
}

func fetch(ctx context.Context, name string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", releaseURL+name, nil)
	if err != nil {
		return nil, err
	}
	res, err := httpClient.Do(req)
	if err == nil && res.StatusCode != 200 {
		res.Body.Close()
		err = fmt.Errorf("Update: Fehler %d", res.StatusCode)
	}
	return res, err
}

func (u *Updater) check() error {
	ctx, cancel := context.WithTimeout(u.app.ctx, 10*time.Minute)
	defer cancel()
	res, err := fetch(ctx, "version.json")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var info releaseInfo
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		return err
	}
	if !newer(info.Version, version) || info.Version == u.ready() {
		return nil
	}
	bin, err := fetch(ctx, "LaserUpload.exe")
	if err != nil {
		return err
	}
	defer bin.Body.Close()
	f, err := os.CreateTemp("", "LaserUpload-*.exe")
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), bin.Body)
	err = errors.Join(err, f.Close())
	if err == nil && hex.EncodeToString(h.Sum(nil)) != info.SHA256 {
		err = errors.New("Update: Prüfsumme stimmt nicht")
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	u.mu.Lock()
	u.next, u.file = info.Version, f.Name()
	u.mu.Unlock()
	return nil
}

func (u *Updater) apply() error {
	u.mu.Lock()
	file := u.file
	u.mu.Unlock()
	if file == "" {
		return errors.New("Es liegt kein Update bereit.")
	}
	return installAndRestart(file)
}
