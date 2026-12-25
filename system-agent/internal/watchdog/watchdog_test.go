package watchdog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"valkyrie.local/system-agent/internal/docker"
)

func setup(t *testing.T) *Manager {
	m := New()
	m.File = filepath.Join(t.TempDir(), "rules.json")
	m.MountRoot = t.TempDir()
	return m
}
func testRule() Rule {
	return Rule{ID: "media", Name: "Media", Kind: "tcp", Host: "192.168.1.50", Port: 445, Interval: 30, Enabled: true, Project: "jellyfin", Storage: "disk:ssd"}
}
func TestBootDelayedAndRecovery(t *testing.T) {
	ctx := context.Background()
	m := setup(t)
	r := testRule()
	online, running := false, false
	var actions []string
	m.Probe = func(context.Context, Rule) error {
		if !online {
			return errors.New("offline")
		}
		return nil
	}
	m.List = func(context.Context) ([]docker.Container, error) {
		if running {
			return []docker.Container{{Name: "jellyfin-1", Project: r.Project, State: "running"}}, nil
		}
		return nil, nil
	}
	m.Act = func(p, s, a string) error {
		if p != r.Project || s != r.Storage {
			t.Fatal(p, s)
		}
		actions = append(actions, a)
		running = a == "start"
		if running && m.Ready(p, s) != nil {
			t.Fatal("started before ready")
		}
		return nil
	}
	m.Stop = func(_ context.Context, n string) error {
		if n != "jellyfin-1" {
			t.Fatal(n)
		}
		actions = append(actions, "stop")
		running = false
		return nil
	}
	if e := m.Save(ctx, r, ""); e != nil {
		t.Fatal(e)
	}
	if !m.Guarded(r.Project, r.Storage) || m.Ready(r.Project, r.Storage) == nil {
		t.Fatal("boot not guarded")
	}
	m.reconcile(ctx)
	if len(actions) != 0 || m.Snapshot().Rules[0].State != "unavailable" {
		t.Fatal(actions, m.Snapshot())
	}
	check := func() {
		if e := m.CheckNow(r.ID); e != nil {
			t.Fatal(e)
		}
		m.reconcile(ctx)
	}
	online = true
	check()
	if len(actions) != 1 || actions[0] != "start" {
		t.Fatal(actions)
	}
	check()
	if len(actions) != 1 {
		t.Fatal(actions)
	}
	online = false
	m.Busy = func() string { return "Other deployment" }
	check()
	if len(actions) != 2 || actions[1] != "stop" {
		t.Fatal(actions)
	}
	online = true
	m.Busy = nil
	check()
	if len(actions) != 3 || actions[2] != "start" {
		t.Fatal(actions)
	}
	r.Enabled = false
	if e := m.Save(ctx, r, r.ID); e != nil {
		t.Fatal(e)
	}
	check()
	if len(actions) != 4 || actions[3] != "stop" || m.Ready(r.Project, r.Storage) == nil {
		t.Fatal(actions)
	}
	// Rules survive a restart, results do not: fail closed until a fresh probe.
	n := New()
	n.File = m.File
	if e := n.Load(); e != nil {
		t.Fatal(e)
	}
	if !n.Guarded(r.Project, r.Storage) || n.Ready(r.Project, r.Storage) == nil {
		t.Fatal("restart bypass")
	}
}
func TestSecretAndValidation(t *testing.T) {
	m := setup(t)
	r := Rule{ID: "media", Name: "Windows", Kind: "smb", Host: "windows.local", Share: "Media", Username: "reader", Secret: "test-password", Interval: 30, UID: 1000, GID: 1000, ReadOnly: true, Enabled: true}
	if e := m.Save(context.Background(), r, ""); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(m.Snapshot())
	if strings.Contains(string(b), r.Secret) || !strings.Contains(string(b), `"has_secret":true`) {
		t.Fatal(string(b))
	}
	st, e := os.Stat(m.File)
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, e)
	}
	r.Secret = ""
	if e = m.Save(context.Background(), r, r.ID); e != nil {
		t.Fatal(e)
	}
	if !m.Snapshot().Rules[0].HasSecret {
		t.Fatal("lost saved credential")
	}
	r.ID = "../bad"
	if e = m.Save(context.Background(), r, ""); e == nil {
		t.Fatal("accepted bad path")
	}
	r.ID = "media"
	r.Secret = "bad\nusername=other"
	if e = m.Save(context.Background(), r, r.ID); e == nil {
		t.Fatal("accepted credential injection")
	}
}
func TestMountInfo(t *testing.T) {
	data := `43 25 0:37 / /mnt/valkyrie-network/media rw,relatime - cifs //windows/Media rw`
	m, ok := parseMount(data, "/mnt/valkyrie-network/media")
	if !ok || m.Type != "cifs" || m.Source != "//windows/Media" {
		t.Fatal(m, ok)
	}
	if _, ok = parseMount(data, "/mnt/valkyrie-network"); ok {
		t.Fatal("parent is not mount")
	}
}
func TestHTTPChecks(t *testing.T) {
	m := setup(t)
	status := 200
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer h.Close()
	r := Rule{Kind: "http", URL: h.URL}
	if e := m.probe(context.Background(), r); e != nil {
		t.Fatal(e)
	}
	status = 503
	if e := m.probe(context.Background(), r); e == nil {
		t.Fatal("503 accepted")
	}
}

// A slow dependency never blocks editing rules or checking the other rules, and the result of
// a check for a rule that was changed meanwhile is dropped.
func TestSlowCheckBlocksNothing(t *testing.T) {
	ctx := context.Background()
	m := setup(t)
	release := make(chan struct{})
	started := make(chan string, 4)
	m.Probe = func(c context.Context, r Rule) error {
		started <- r.ID
		if r.ID == "slow" {
			<-release
		}
		return nil
	}
	slow := Rule{ID: "slow", Name: "Slow", Kind: "tcp", Host: "10.0.0.1", Port: 80, Interval: 30, Enabled: true}
	fast := Rule{ID: "fast", Name: "Fast", Kind: "tcp", Host: "10.0.0.2", Port: 80, Interval: 30, Enabled: true}
	for _, r := range []Rule{slow, fast} {
		if e := m.Save(ctx, r, ""); e != nil {
			t.Fatal(e)
		}
	}
	wg := m.start(ctx)
	got := map[string]bool{<-started: true, <-started: true}
	if !got["slow"] || !got["fast"] {
		t.Fatal(got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Snapshot().Rules[1].State != "healthy" {
		if time.Now().After(deadline) {
			t.Fatal("the fast rule waited for the slow one")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Edit and pause the slow rule while its check hangs: returns at once.
	done := make(chan error, 1)
	go func() { s := slow; s.Enabled = false; done <- m.Save(ctx, s, s.ID) }()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("saving waited for a slow check")
	}
	// A second round does not start the same rule twice while it is still being checked.
	m.CheckNow("fast")
	m.start(ctx)
	if id := <-started; id != "fast" {
		t.Fatal("rule checked twice at once:", id)
	}
	close(release)
	wg.Wait()
	m.reconcile(ctx)
	if st := m.Snapshot().Rules[0]; st.State != "paused" {
		t.Fatalf("stale result of the old rule kept: %+v", st.Result)
	}
}
