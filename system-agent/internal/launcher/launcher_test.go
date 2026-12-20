package launcher

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func mkzip(t *testing.T, files map[string]string, comment string, symlink string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range files {
		w, _ := z.Create(name)
		w.Write([]byte(body))
	}
	if symlink != "" {
		h := &zip.FileHeader{Name: symlink}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := z.CreateHeader(h)
		w.Write([]byte("/etc/shadow"))
	}
	z.SetComment(comment)
	z.Close()
	return buf.Bytes()
}

func TestUnpack(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "app")
	sha := strings.Repeat("a", 40)
	rev, err := Unpack(mkzip(t, map[string]string{"main.py": "x", "homepage/views.py": "y"}, sha, ""), dir)
	if err != nil || rev != sha {
		t.Fatal(rev, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "homepage", "views.py")); string(b) != "y" {
		t.Fatal("not unpacked")
	}
	for _, p := range []string{dir, filepath.Join(dir, "homepage"), filepath.Join(dir, "homepage", "views.py")} {
		if st, _ := os.Stat(p); st.Mode().Perm()&0o004 == 0 {
			t.Errorf("%s not readable by the homepage account: %v", p, st.Mode())
		}
	}
	for name, data := range map[string][]byte{
		"traversal": mkzip(t, map[string]string{"../evil": "x"}, sha, ""),
		"absolute":  mkzip(t, map[string]string{"/etc/evil": "x"}, sha, ""),
		"symlink":   mkzip(t, map[string]string{"a": "x"}, sha, "link"),
		"nocomment": mkzip(t, map[string]string{"a": "x"}, "", ""),
	} {
		if _, err := Unpack(data, dir); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := New("x/y; rm -rf /"); err == nil {
		t.Error("bad repository accepted")
	}
}

func TestRemote(t *testing.T) {
	d := t.TempDir()
	l := &Launcher{Dir: d, Repo: "someone/valkyrie-homelab"}
	if _, err := l.remote(); err != errNoKey {
		t.Fatal("no key and no marker must wait for the homepage component", err)
	}
	os.WriteFile(filepath.Join(d, PublicMarker), nil, 0o644)
	if r, _ := l.remote(); r != "https://github.com/someone/valkyrie-homelab.git" {
		t.Fatal(r)
	}
	os.WriteFile(filepath.Join(d, "deploy_key"), []byte("k"), 0o600)
	if r, _ := l.remote(); r != "git@github.com:someone/valkyrie-homelab.git" {
		t.Fatal("a deploy key (private fork) wins:", r)
	}
}
