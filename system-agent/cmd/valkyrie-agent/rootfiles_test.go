package main

import (
	"strings"
	"testing"
	"time"
)

func TestRootSession(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	rf := &RootFiles{now: func() time.Time { return now }}
	if ok, _ := rf.check("anything", true); ok {
		t.Fatal("locked by default")
	}
	tok, until := rf.Unlock()
	if len(tok) < 40 || !until.Equal(now.Add(time.Hour)) {
		t.Fatal(tok, until)
	}
	if ok, _ := rf.check(tok+"x", true); ok {
		t.Fatal("wrong token accepted")
	}
	// Use keeps it alive past 15 minutes...
	for i := 0; i < 3; i++ {
		now = now.Add(10 * time.Minute)
		if ok, _ := rf.check(tok, true); !ok {
			t.Fatal("active session refused at", i)
		}
	}
	// ...but never past one hour.
	now = now.Add(31 * time.Minute)
	if ok, _ := rf.check(tok, true); ok {
		t.Fatal("past the hard limit")
	}
	// Idle timeout, and a new unlock replaces the old token.
	tok, _ = rf.Unlock()
	old := tok
	now = now.Add(16 * time.Minute)
	if ok, _ := rf.check(tok, false); ok {
		t.Fatal("idle session accepted")
	}
	tok, _ = rf.Unlock()
	if ok, _ := rf.check(old, true); ok {
		t.Fatal("old token accepted")
	}
	rf.Lock("test")
	if ok, _ := rf.check(tok, true); ok {
		t.Fatal("locked session accepted")
	}
}

func TestDescribe(t *testing.T) {
	got := describe("etc/ssh", "", "", "tmp", []string{"a", "b", "c", "d", "e", "f"})
	if !strings.Contains(got, "/etc/ssh") || !strings.Contains(got, "(+more)") || !strings.Contains(got, "dest=/tmp") {
		t.Fatal(got)
	}
}
