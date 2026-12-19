package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreAndSave(t *testing.T) {
	d := t.TempDir()
	s := &Store{Dir: filepath.Join(d, "ram"), USB: filepath.Join(d, "usb"), Legacy: []string{filepath.Join(d, "old")},
		UID: os.Getuid(), GID: os.Getgid()}
	os.MkdirAll(filepath.Join(d, "old"), 0700)
	os.WriteFile(filepath.Join(d, "old", "apps.json"), []byte(`{"apps":{}}`), 0600)
	os.WriteFile(filepath.Join(d, "old", "discovered.json"), []byte(`{"wrong":"kind"}`), 0600)
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir, "apps.json")); string(b) != `{"apps":{}}` {
		t.Fatalf("legacy restore: %q", b)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "discovered.json")); err == nil {
		t.Fatal("invalid file restored")
	}
	os.WriteFile(filepath.Join(s.Dir, "apps.json"), []byte(`{"apps":{"c:x":{}}}`), 0600)
	os.Symlink("/etc/passwd", filepath.Join(s.Dir, "discovered.json"))
	s.Save()
	if b, _ := os.ReadFile(filepath.Join(s.USB, "apps.json")); string(b) != `{"apps":{"c:x":{}}}` {
		t.Fatalf("save: %q", b)
	}
	if _, err := os.Stat(filepath.Join(s.USB, "discovered.json")); err == nil {
		t.Fatal("followed a symlink")
	}
	// Restore never overwrites an existing file.
	os.WriteFile(filepath.Join(s.USB, "apps.json"), []byte(`{"apps":{"other":{}}}`), 0600)
	s.Prepare()
	if b, _ := os.ReadFile(filepath.Join(s.Dir, "apps.json")); string(b) != `{"apps":{"c:x":{}}}` {
		t.Fatalf("overwrote: %q", b)
	}
}
