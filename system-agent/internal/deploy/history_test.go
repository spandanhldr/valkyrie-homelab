package deploy

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mkzip(t *testing.T, path, sha, release string) {
	f, _ := os.Create(path)
	z := zip.NewWriter(f)
	w, _ := z.Create("release.json")
	w.Write([]byte(release))
	z.SetComment(sha)
	z.Close()
	f.Close()
}

func TestHistory(t *testing.T) {
	d := t.TempDir()
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	rel := `{"source":"` + b + `","actor":"spandan"}`
	mkzip(t, filepath.Join(d, "previous.zip"), a, `{"source":"`+a+`","actor":"spandan"}`)
	mkzip(t, filepath.Join(d, "current.zip"), b, rel)
	os.WriteFile(filepath.Join(d, "release.json"), []byte(rel), 0644)
	os.WriteFile(filepath.Join(d, "log"), []byte("noise\nHealthy homepage "+a+"\nRejecting release "+c+" (failed)\nHealthy homepage "+b+"\n"), 0644)
	h := Paths{Log: filepath.Join(d, "log"), Store: d, Release: filepath.Join(d, "release.json")}.Read()
	if h.Active == nil || *h.Active != b || len(h.Records) != 3 || h.Records[0].ID != b || h.Records[0].Status != "active" ||
		h.Records[1].Status != "rejected" || *h.Records[0].Actor != "spandan" || len(h.Warnings) != 0 {
		t.Fatalf("%+v", h)
	}
	empty := Paths{Log: filepath.Join(d, "none"), Store: filepath.Join(d, "none")}.Read()
	if len(empty.Records) != 0 || len(empty.Warnings) != 1 {
		t.Fatalf("%+v", empty)
	}
}
