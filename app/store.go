package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// localJob: ein Upload, an dem dieser Rechner mitarbeitet.
type localJob struct {
	Source Source `json:"source"`
	Paused bool   `json:"paused,omitempty"`
}

type storeData struct {
	Token string               `json:"token,omitempty"` // mit dem Windows-Konto verschlüsselt
	Jobs  map[string]*localJob `json:"jobs"`
	Links []string             `json:"links,omitempty"` // zuletzt benutzte Drive-Links
	Days  int                  `json:"days,omitempty"`  // zuletzt gewählte Löschfrist
}

type Store struct {
	mu   sync.Mutex
	file string
	data storeData
}

func openStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{file: filepath.Join(dir, "state.json")}
	if b, err := os.ReadFile(s.file); err == nil {
		if json.Unmarshal(b, &s.data) != nil {
			_ = os.Rename(s.file, s.file+".defekt")
			s.data = storeData{}
		}
	}
	if s.data.Jobs == nil {
		s.data.Jobs = map[string]*localJob{}
	}
	return s, nil
}

func (s *Store) update(change func(d *storeData)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.data)
	b, err := json.MarshalIndent(s.data, "", " ")
	if err != nil {
		return err
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

func (s *Store) read(look func(d storeData)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	look(s.data)
}

func (s *Store) token() string {
	var enc string
	s.read(func(d storeData) { enc = d.Token })
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(raw) == 0 {
		return ""
	}
	plain, err := unprotect(raw)
	if err != nil {
		return ""
	}
	return string(plain)
}

func (s *Store) setToken(t string) error {
	if t == "" {
		return s.update(func(d *storeData) { d.Token = "" })
	}
	enc, err := protect([]byte(t))
	if err != nil {
		return err
	}
	return s.update(func(d *storeData) { d.Token = base64.StdEncoding.EncodeToString(enc) })
}
