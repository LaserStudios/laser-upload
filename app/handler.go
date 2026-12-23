package main

import (
	"embed"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strconv"
)

//go:embed ui
var uiFiles embed.FS

func uiFS() fs.FS {
	f, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		panic(err)
	}
	return f
}

// handler ist die Schnittstelle zwischen Oberfläche und Programm. Im Fenster läuft sie ohne Netzwerk-Port.
func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			out, err := fn(r)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if err != nil {
				w.WriteHeader(400)
				out = map[string]string{"error": friendly(err).Error()}
			} else if out == nil {
				out = struct{}{}
			}
			_ = json.NewEncoder(w).Encode(out)
		})
	}
	body := func(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }
	job := func(pattern string, fn func(id string, r *http.Request) error) {
		handle("POST /local/jobs/{id}/"+pattern, func(r *http.Request) (any, error) { return nil, fn(r.PathValue("id"), r) })
	}

	handle("GET /local/state", func(*http.Request) (any, error) { return a.view(), nil })
	handle("POST /local/login", func(r *http.Request) (any, error) {
		var q struct{ Password string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return nil, a.login(q.Password)
	})
	handle("POST /local/pick/folder", func(*http.Request) (any, error) {
		p, err := a.desktop.PickFolder("Welchen Ordner hochladen?")
		if p == "" {
			return []string{}, err
		}
		return []string{p}, err
	})
	handle("POST /local/pick/files", func(*http.Request) (any, error) {
		p, err := a.desktop.PickFiles()
		if p == nil {
			p = []string{}
		}
		return p, err
	})
	handle("POST /local/inspect", func(r *http.Request) (any, error) {
		var paths []string
		if err := body(r, &paths); err != nil {
			return nil, err
		}
		src, _, err := newSource(paths)
		if err != nil {
			return nil, err
		}
		files, total, err := src.scan()
		return map[string]any{"files": len(files), "bytes": total}, err
	})
	handle("POST /local/start", func(r *http.Request) (any, error) {
		var q startRequest
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return nil, a.begin(q)
	})
	handle("POST /local/dismiss/{key}", func(r *http.Request) (any, error) {
		k, err := strconv.Atoi(r.PathValue("key"))
		a.dismiss(k)
		return nil, err
	})
	job("pause", func(id string, _ *http.Request) error { return a.pause(id) })
	job("resume", func(id string, _ *http.Request) error { return a.resume(id) })
	job("join", func(id string, _ *http.Request) error { return a.join(id) })
	job("delete", func(id string, _ *http.Request) error { return a.remove(id) })
	job("edit", func(id string, r *http.Request) error {
		var q map[string]any
		if err := body(r, &q); err != nil {
			return err
		}
		if err := a.hub.call(a.ctx, "PATCH", "jobs/"+id, q, nil); err != nil {
			return err
		}
		a.fetchState()
		return nil
	})
	handle("GET /local/google", func(*http.Request) (any, error) {
		return slices.Sorted(maps.Keys(rcloneAccess(rcloneConfigFile()))), nil
	})
	handle("POST /local/google/import/{name}", func(r *http.Request) (any, error) { return nil, a.importRclone(r.PathValue("name")) })
	handle("POST /local/google/login", func(*http.Request) (any, error) { return nil, a.loginGoogle() })
	handle("POST /local/devices/{id}/remove", func(r *http.Request) (any, error) {
		err := a.hub.call(a.ctx, "DELETE", "devices/"+r.PathValue("id"), nil, nil)
		a.fetchState()
		return nil, err
	})
	handle("POST /local/open/{id}", func(r *http.Request) (any, error) {
		for _, j := range a.view().Jobs {
			if j.ID == r.PathValue("id") {
				a.desktop.OpenURL(j.Link)
			}
		}
		return nil, nil
	})
	handle("POST /local/update", func(*http.Request) (any, error) { return nil, a.updater.apply() })
	mux.Handle("/", http.FileServerFS(uiFS()))
	return mux
}
