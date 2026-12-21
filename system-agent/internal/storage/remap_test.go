package storage

import "testing"

func TestReplaceRoot(t *testing.T) {
	for _, c := range []struct {
		in, out string
		n       int
	}{
		{"- /mnt/a/data:/data", "- /mnt/b/data:/data", 1},
		{"path: /mnt/a", "path: /mnt/b", 1},
		{`"/mnt/a/x" '/mnt/a/y' >/mnt/a/z<`, `"/mnt/b/x" '/mnt/b/y' >/mnt/b/z<`, 3},
		{"DATA=/mnt/a/media\nX=/mnt/abc/y", "DATA=/mnt/b/media\nX=/mnt/abc/y", 1}, // /mnt/abc is another disk
		{"/x/mnt/a/y /mnt/a-old /mnt/a.bak", "/x/mnt/a/y /mnt/a-old /mnt/a.bak", 0},
		{"source=/mnt/a/,target=/d", "source=/mnt/b/,target=/d", 1},
		{"nothing here", "nothing here", 0},
	} {
		got, n := ReplaceRoot(c.in, "/mnt/a", "/mnt/b")
		if got != c.out || n != c.n {
			t.Errorf("%q → %q (%d), want %q (%d)", c.in, got, n, c.out, c.n)
		}
	}
	if !Under("/mnt/a/x", "/mnt/a") || !Under("/mnt/a", "/mnt/a") || Under("/mnt/ab", "/mnt/a") {
		t.Fatal("Under")
	}
}
