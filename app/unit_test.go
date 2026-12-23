package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFolderID(t *testing.T) {
	for link, want := range map[string]string{
		"https://drive.google.com/drive/folders/1AbC_def-GHIjklmno?usp=sharing": "1AbC_def-GHIjklmno",
		"https://drive.google.com/drive/u/0/folders/1AbC_def-GHIjklmno":         "1AbC_def-GHIjklmno",
		"https://drive.google.com/open?id=1AbC_def-GHIjklmno":                   "1AbC_def-GHIjklmno",
		" 1AbC_def-GHIjklmno ": "1AbC_def-GHIjklmno",
		"https://example.com/": "",
		"Kundenordner":         "",
	} {
		if got := folderID(link); got != want {
			t.Errorf("%q: %q statt %q", link, got, want)
		}
	}
}

func TestNewer(t *testing.T) {
	if !newer("1.10.0", "1.9.9") || newer("1.0.0", "1.0.0") || newer("1.0.0", "1.0.1") {
		t.Fatal("Versionsvergleich falsch")
	}
}

func TestRcloneAccess(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rclone.conf")
	_ = os.WriteFile(p, []byte("[alt]\ntype = drive\ntoken = {\"refresh_token\":\"x\"}\n\n[ws]\ntype = drive\nclient_id = a\nclient_secret = b\ntoken = {\"access_token\":\"q\",\"refresh_token\":\"r\"}\n"), 0o600)
	got := rcloneAccess(p)
	if len(got) != 1 || got["ws"].RefreshToken != "r" || got["ws"].ClientID != "a" {
		t.Fatal(got)
	}
}

func TestSourceItems(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "A", "x"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "A", "x", "1.txt"), []byte("1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "2.txt"), []byte("22"), 0o644)
	s, _, err := newSource([]string{filepath.Join(dir, "A"), filepath.Join(dir, "2.txt")})
	if err != nil {
		t.Fatal(err)
	}
	files, total, err := s.scan()
	if err != nil || len(files) != 2 || total != 3 {
		t.Fatal(files, total, err)
	}
	for _, f := range files {
		if !s.has(f) {
			t.Error("nicht wiedergefunden: ", f.Path)
		}
	}
}
