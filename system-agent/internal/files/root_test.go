package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestWholeFileSystem(t *testing.T) {
	h, err := OpenHome("/")
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(h.FD)
	h.HomeRel = "home/someone"
	l, err := h.List("")
	if err != nil || l.Path != "" || l.Home != "home/someone" || l.Root {
		t.Fatalf("%+v %v", l, err)
	}
	names := map[string]bool{}
	for _, e := range l.Entries {
		names[e.Name] = true
	}
	if !names["etc"] || !names["proc"] {
		t.Fatalf("listing of / incomplete: %v", names)
	}
	// Absolute symlinks resolve inside "/" (RESOLVE_IN_ROOT), e.g. /proc/self -> /proc/<pid>
	// is a magic link and stays refused, but ordinary files read normally.
	if p, err := h.Preview("etc/hostname"); err == nil && p.Kind == "" {
		t.Fatal("empty preview")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "target"), []byte("via link"), 0o644)
	os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, "abs-link"))
	rel := strings.TrimPrefix(dir, "/")
	if p, err := h.Preview(rel + "/abs-link"); err != nil || p.Text != "via link" {
		t.Fatalf("absolute link: %+v %v", p, err)
	}
}

func TestRootGuard(t *testing.T) {
	h := &Home{AsRoot: true}
	for _, c := range []struct {
		writes, parents []string
		ok              bool
	}{
		{nil, []string{""}, false},           // delete/rename/move a top-level folder
		{nil, []string{"etc"}, true},         // inside /etc is allowed
		{[]string{"proc/sys/x"}, nil, false}, // pseudo file systems
		{[]string{"sys"}, nil, false},
		{[]string{"dev/null"}, nil, false},
		{[]string{"/newdir"}, nil, true}, // mkdir at the top
		{[]string{"home/bubun"}, []string{"tmp"}, true},
		{[]string{"devices"}, nil, true}, // only the exact top-level name counts
	} {
		err := h.guard(c.writes, c.parents)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrSystem) {
			t.Errorf("%v %v: %v", c.writes, c.parents, err)
		}
	}
	if err := (&Home{}).guard(nil, []string{""}); err != nil {
		t.Fatal("the normal helper relies on kernel permissions only")
	}
}

// Deleting a folder that holds a mount point must not erase the mounted file system.
func TestDeleteKeepsMounts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to mount a tmpfs")
	}
	d := t.TempDir()
	mp := filepath.Join(d, "outer", "disk")
	os.MkdirAll(mp, 0o755)
	if err := syscall.Mount("tmpfs", mp, "tmpfs", 0, "size=1m"); err != nil {
		t.Skip("cannot mount tmpfs here: ", err)
	}
	defer syscall.Unmount(mp, syscall.MNT_DETACH)
	os.WriteFile(filepath.Join(mp, "precious"), []byte("data"), 0o644)
	h, err := OpenHome(d)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(h.FD)
	for _, c := range [][2]string{{"", "outer"}, {"outer", "disk"}} {
		err := h.Delete(c[0], []string{c[1]})
		if err == nil || !strings.Contains(err.Error(), "mounted file system") {
			t.Fatalf("delete %v: %v", c, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(mp, "precious")); err != nil || string(b) != "data" {
		t.Fatal("mounted data was touched", err)
	}
	os.WriteFile(filepath.Join(d, "outer", "plain"), []byte("x"), 0o644)
	if err := h.Delete("outer", []string{"plain"}); err != nil {
		t.Fatal(err)
	}
}
