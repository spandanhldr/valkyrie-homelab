package files

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func home(t *testing.T) (*Home, string) {
	d := t.TempDir()
	root := filepath.Join(d, "home")
	os.Mkdir(root, 0o755)
	os.WriteFile(filepath.Join(d, "secret"), []byte("outside"), 0o600)
	os.MkdirAll(filepath.Join(root, "docs", "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "a.txt"), []byte("hello"), 0o644)
	os.WriteFile(filepath.Join(root, "docs", "sub", "b.bin"), []byte{0, 1, 2}, 0o644)
	os.Symlink(filepath.Join(d, "secret"), filepath.Join(root, "escape"))
	os.Symlink("/etc", filepath.Join(root, "etc"))
	os.Symlink("docs", filepath.Join(root, "inside"))
	h, err := OpenHome(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.NewFile(uintptr(h.FD), "home").Close() })
	return h, root
}

func TestConfinement(t *testing.T) {
	h, _ := home(t)
	for _, bad := range []string{"../secret", "escape", "etc/passwd", "/etc/passwd", "docs/../../secret", "a\x00b"} {
		if _, err := h.Preview(bad); err == nil {
			t.Errorf("%q: read outside home", bad)
		}
	}
	if p, err := h.Preview("inside/a.txt"); err != nil || p.Text != "hello" {
		t.Fatalf("symlink inside home: %v %+v", err, p)
	}
	if err := h.Mkdir("", "../x"); err == nil {
		t.Error("bad name accepted")
	}
	if _, err := h.List("etc"); !errors.Is(err, ErrOutside) {
		t.Errorf("list through symlink: %v", err)
	}
}

func TestListAndOps(t *testing.T) {
	h, root := home(t)
	l, err := h.List("")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, e := range l.Entries {
		kinds[e.Name] = e.Type
	}
	if kinds["docs"] != "dir" || kinds["inside"] != "dir" || !l.Writable {
		t.Fatalf("%v", kinds)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(h.Mkdir("", "new"))
	if err := h.Mkdir("", "new"); !errors.Is(err, ErrExists) {
		t.Fatalf("mkdir twice: %v", err)
	}
	must(h.Copy("docs", []string{"a.txt", "sub"}, "new"))
	if b, _ := os.ReadFile(filepath.Join(root, "new", "sub", "b.bin")); !bytes.Equal(b, []byte{0, 1, 2}) {
		t.Fatal("copy failed")
	}
	if err := h.Copy("", []string{"docs"}, "docs/sub"); err == nil {
		t.Fatal("copied a folder into itself")
	}
	if err := h.Copy("", []string{"escape"}, "new"); err == nil {
		t.Fatal("copied a symlink")
	}
	must(h.Rename("new", "a.txt", "c.txt"))
	if err := h.Rename("new", "c.txt", "sub"); !errors.Is(err, ErrExists) {
		t.Fatalf("rename over existing: %v", err)
	}
	if err := h.Move("", []string{"docs"}, "inside/sub"); err == nil {
		t.Fatal("moved into itself through a symlink")
	}
	must(h.Move("new", []string{"c.txt"}, ""))
	ex, _ := h.Exists("", []string{"c.txt", "nope", "../x"})
	if len(ex) != 1 {
		t.Fatalf("exists %v", ex)
	}
	must(h.Delete("", []string{"new", "escape"}))
	if _, err := os.Lstat(filepath.Join(root, "new")); err == nil {
		t.Fatal("not deleted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "secret")); err != nil {
		t.Fatal("deleting a symlink removed its target")
	}
}

func TestUploadAndZip(t *testing.T) {
	h, root := home(t)
	body := strings.Repeat("x", 1000)
	if err := h.Upload("", "photos/2024/a.jpg", 1000, false, 1700000000000, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(root, "photos", "2024", "a.jpg"))
	if err != nil || st.Size() != 1000 || st.ModTime().Unix() != 1700000000 {
		t.Fatalf("upload: %v %v", err, st)
	}
	if err := h.Upload("", "photos/2024/a.jpg", 3, false, 0, strings.NewReader("abc")); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrite without replace: %v", err)
	}
	if err := h.Upload("", "photos/2024/a.jpg", 3, true, 0, strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if err := h.Upload("", "short.txt", 10, false, 0, strings.NewReader("abc")); err == nil {
		t.Fatal("short upload accepted")
	}
	if err := h.Upload("", "etc/evil", 3, false, 0, strings.NewReader("abc")); err == nil {
		t.Fatal("uploaded through symlink")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Fatal("temporary file left behind")
		}
	}
	var buf bytes.Buffer
	if err := h.Zip("", &buf); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	want := "home/NOT-INCLUDED.txt home/docs/a.txt home/docs/sub/b.bin home/photos/2024/a.jpg"
	if strings.Join(names, " ") != want {
		t.Fatalf("zip has %v", names)
	}
	for _, f := range z.File {
		if f.Name == "home/NOT-INCLUDED.txt" {
			r, _ := f.Open()
			b, _ := io.ReadAll(r)
			if !strings.Contains(string(b), "home/etc  (symbolic link)") {
				t.Fatalf("list: %q", b)
			}
		}
	}
}
