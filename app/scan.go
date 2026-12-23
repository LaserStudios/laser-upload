package main

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type fileEntry struct {
	I     int    `json:"i"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	State int    `json:"state"`
}

// Source beschreibt, wo die Dateien eines Uploads auf diesem Rechner liegen.
// Ein einzelner Ordner: Dir. Mehrere Dateien oder Ordner: Items (Name im Upload -> Pfad).
type Source struct {
	Dir   string            `json:"dir,omitempty"`
	Items map[string]string `json:"items,omitempty"`
}

func (s Source) local(rel string) string {
	if s.Dir != "" {
		return filepath.Join(s.Dir, filepath.FromSlash(rel))
	}
	first, rest, _ := strings.Cut(rel, "/")
	base, ok := s.Items[first]
	if !ok {
		return ""
	}
	return filepath.Join(base, filepath.FromSlash(rest))
}

func ignored(name string) bool {
	switch strings.ToLower(name) {
	case "thumbs.db", "desktop.ini", ".ds_store", "#recycle", "@eadir", "$recycle.bin", "system volume information":
		return true
	}
	return strings.HasPrefix(name, "._")
}

func newSource(paths []string) (Source, string, error) {
	if len(paths) == 0 {
		return Source{}, "", errors.New("Nichts ausgewählt.")
	}
	if len(paths) == 1 {
		p := filepath.Clean(paths[0])
		st, err := os.Stat(p)
		if err != nil {
			return Source{}, "", err
		}
		name := baseName(p)
		if st.IsDir() {
			return Source{Dir: p}, name, nil
		}
		return Source{Items: map[string]string{name: p}}, name, nil
	}
	s := Source{Items: map[string]string{}}
	for _, p := range paths {
		p = filepath.Clean(p)
		n := baseName(p)
		if _, dup := s.Items[n]; dup {
			return Source{}, "", errors.New("Zwei ausgewählte Elemente heißen gleich: " + n)
		}
		s.Items[n] = p
	}
	return s, baseName(filepath.Dir(filepath.Clean(paths[0]))), nil
}

// baseName liefert auch für ein ganzes Laufwerk (E:\) einen brauchbaren Namen.
func baseName(p string) string {
	n := strings.Trim(filepath.Base(p), `\/.`)
	if n == "" || strings.HasSuffix(n, ":") {
		n = strings.Trim(filepath.VolumeName(p), `:\/`)
		if n == "" {
			return "Upload"
		}
		return "Laufwerk " + n
	}
	return n
}

func (s Source) scan() ([]fileEntry, int64, error) {
	var out []fileEntry
	var total int64
	walk := func(root, prefix string) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p != root && ignored(d.Name()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			out = append(out, fileEntry{I: len(out), Path: path.Join(prefix, filepath.ToSlash(rel)), Size: info.Size()})
			total += info.Size()
			return nil
		})
	}
	if s.Dir != "" {
		err := walk(s.Dir, "")
		return out, total, err
	}
	for name, p := range s.Items {
		if err := walk(p, name); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

func (s Source) has(f fileEntry) bool {
	p := s.local(f.Path)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Size() == f.Size
}

func fileMD5(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 1<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
