package watchdog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"valkyrie.local/system-agent/internal/docker"
)

type fakeTargets struct {
	mu      sync.Mutex
	running map[string]bool
	log     []string
	fail    error
}

func (f *fakeTargets) add(s string) { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock() }
func (f *fakeTargets) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.log...)
}

func setup(t *testing.T) (*Manager, *fakeTargets) {
	m := New()
	dir := t.TempDir()
	m.File, m.HistoryFile, m.HistoryUSB = filepath.Join(dir, "watchdog.json"), filepath.Join(dir, "h.gz"), filepath.Join(dir, "usb", "h.gz")
	m.MountRoot = t.TempDir()
	f := &fakeTargets{running: map[string]bool{}}
	m.TargetRunning = func(_ context.Context, t Target) (bool, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.running[t.Name], nil
	}
	m.TargetStart = func(_ context.Context, t Target) error {
		if err := m.ReadyTarget(t); err != nil {
			return err // the real start paths check this too
		}
		f.add("start " + t.Name)
		f.mu.Lock()
		f.running[t.Name] = true
		f.mu.Unlock()
		return nil
	}
	m.TargetStop = func(_ context.Context, t Target) error {
		f.add("stop " + t.Name)
		f.mu.Lock()
		f.running[t.Name] = false
		f.mu.Unlock()
		return nil
	}
	m.TargetRestart = func(_ context.Context, t Target) error {
		f.add("restart " + t.Name)
		return f.fail
	}
	m.TargetPrepare = func(_ context.Context, t Target) error { f.add("prepare " + t.Name); return nil }
	m.Send = func(context.Context, Webhook, string, string, bool) error { return nil }
	m.Notify = func(level, key, title, body string) {}
	return m, f
}

func tcpMon(id string) Monitor {
	return Monitor{ID: id, Name: "Media " + id, Enabled: true, Interval: 30, Timeout: 5, FailAfter: 1, RecoverAfter: 1,
		Check: Check{Kind: "tcp", Host: "192.168.1.50", Port: 445}}
}

// probeSeq makes the next checks of a monitor pass or fail.
func probeSeq(m *Manager) func(ok bool) {
	var mu sync.Mutex
	up := false
	m.Probe = func(context.Context, Monitor) (float64, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if up {
			return 12, "Port open", nil
		}
		return 0, "", errors.New("Port 445 does not answer")
	}
	return func(ok bool) { mu.Lock(); up = ok; mu.Unlock() }
}

// flow builds a workflow: the trigger plus nodes, wired as given.
func flow(nodes []Node, edges ...Edge) Flow {
	return Flow{Nodes: append([]Node{{ID: TriggerID, Type: "trigger"}}, nodes...), Edges: append([]Edge{}, edges...)}
}

func guardFlow(targets ...Target) Flow {
	return flow([]Node{{ID: "g", Type: "guard", Targets: targets}}, Edge{TriggerID, "down", "g"})
}

// settle waits until no workflow runs (runs that repeat while a state lasts excepted).
func settle(m *Manager) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		busy := 0
		for _, a := range m.runs {
			busy += len(a.log.Steps) + 1
		}
		m.mu.Unlock()
		if busy == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func check(t *testing.T, m *Manager, id string) Item {
	t.Helper()
	if err := m.CheckNow(id); err != nil {
		t.Fatal(err)
	}
	m.checkAll(context.Background())
	settle(m)
	for _, it := range m.Snapshot().Monitors {
		if it.ID == id {
			return it
		}
	}
	t.Fatal("no monitor", id)
	return Item{}
}

func TestGuardKeepsAppStoppedUntilUp(t *testing.T) {
	ctx := context.Background()
	m, f := setup(t)
	set := probeSeq(m)
	mon := tcpMon("media")
	app := Target{Kind: "project", Name: "jellyfin", Storage: "disk:ssd"}
	mon.Flow = guardFlow(app)
	if err := m.Save(ctx, mon, ""); err != nil {
		t.Fatal(err)
	}
	if !m.Guarded("jellyfin", "disk:ssd") || m.Ready("jellyfin", "disk:ssd") == nil {
		t.Fatal("not guarded before the first check")
	}
	if got := strings.Join(f.calls(), ","); got != "prepare jellyfin" {
		t.Fatal("Docker's restart policy not turned off:", got)
	}
	if it := check(t, m, "media"); it.State != "down" || len(f.calls()) != 1 {
		t.Fatal(it.State, f.calls())
	}
	set(true)
	if it := check(t, m, "media"); it.State != "up" || f.calls()[1] != "start jellyfin" || m.Ready("jellyfin", "disk:ssd") != nil {
		t.Fatal(it.State, f.calls())
	}
	set(false)
	if it := check(t, m, "media"); it.State != "down" || f.calls()[2] != "stop jellyfin" {
		t.Fatal(it.State, f.calls())
	}
	// A disk move in progress: nothing is stopped meanwhile.
	set(true)
	check(t, m, "media")
	m.StopBlocked = func() string { return "a disk move" }
	set(false)
	if it := check(t, m, "media"); !strings.Contains(it.Action, "waiting for a disk move") || f.running["jellyfin"] != true {
		t.Fatal(it.Action)
	}
	m.StopBlocked = nil
	// Paused: the app stops and stays guarded.
	mon.Enabled = false
	if err := m.Save(ctx, mon, "media"); err != nil {
		t.Fatal(err)
	}
	if it := check(t, m, "media"); it.State != "paused" || f.running["jellyfin"] || m.Ready("jellyfin", "disk:ssd") == nil {
		t.Fatal(it.State, f.calls())
	}
	// After an agent restart nothing is trusted until a fresh check.
	n := New()
	n.File = m.File
	if err := n.Load(); err != nil || !n.Guarded("jellyfin", "disk:ssd") || n.Ready("jellyfin", "disk:ssd") == nil {
		t.Fatal("guard lost after restart", err)
	}
}

// Two monitors guarding the same app: it starts only when both are up.
func TestTwoGuards(t *testing.T) {
	ctx := context.Background()
	m, _ := setup(t)
	ok := map[string]bool{}
	m.Probe = func(_ context.Context, mon Monitor) (float64, string, error) {
		if ok[mon.ID] {
			return 1, "ok", nil
		}
		return 0, "", errors.New("down")
	}
	app := Target{Kind: "vm", Name: "win11"}
	for _, id := range []string{"share", "dns"} {
		mon := tcpMon(id)
		mon.Flow = guardFlow(app)
		if err := m.Save(ctx, mon, ""); err != nil {
			t.Fatal(err)
		}
	}
	ok["share"] = true
	check(t, m, "share")
	check(t, m, "dns")
	if m.VMReady("win11") == nil {
		t.Fatal("started with one dependency down")
	}
	ok["dns"] = true
	check(t, m, "dns")
	if err := m.VMReady("win11"); err != nil {
		t.Fatal(err)
	}
	if m.VMReady("other") != nil || m.ContainerReady("win11") != nil {
		t.Fatal("unguarded targets refused")
	}
}

func TestThresholds(t *testing.T) {
	m, _ := setup(t)
	set := probeSeq(m)
	mon := tcpMon("web")
	mon.FailAfter, mon.RecoverAfter = 3, 2
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	set(true)
	if it := check(t, m, "web"); it.State != "up" {
		t.Fatal(it.State)
	}
	set(false)
	for i, want := range []string{"up", "up", "down"} {
		if it := check(t, m, "web"); it.State != want {
			t.Fatalf("failure %d: %s %s", i+1, it.State, it.Detail)
		}
	}
	set(true)
	if it := check(t, m, "web"); it.State != "down" || !strings.Contains(it.Detail, "1 of 2") {
		t.Fatal(it.State, it.Detail)
	}
	if it := check(t, m, "web"); it.State != "up" {
		t.Fatal(it.State)
	}
	s := m.Snapshot()
	if s.Counts["up"] != 1 || s.Monitors[0].Uptime24 <= 0 || s.Monitors[0].Uptime24 >= 1 || len(s.Monitors[0].Bar) < 48 {
		t.Fatalf("%+v %v", s.Counts, s.Monitors[0].Uptime24)
	}
	types := []string{}
	for _, e := range s.Events {
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "up,down" {
		t.Fatal("events", types) // newest first; no event for the first result
	}
}

// The previous version's "restart, at most N per hour, then give up" becomes a Repeat →
// Limit → Restart workflow that behaves the same.
func TestRestartsAreLimited(t *testing.T) {
	m, f := setup(t)
	unit = time.Millisecond
	defer func() { unit = time.Second }()
	set := probeSeq(m)
	var mu sync.Mutex
	var notes []string
	m.Notify = func(level, key, title, body string) { mu.Lock(); notes = append(notes, level+" "+title); mu.Unlock() }
	mon := tcpMon("app")
	mon.Flow = fromLegacy(true, Webhook{}, nil, []Target{{Kind: "container", Name: "nextcloud"}, {Kind: "service", Name: "nginx"}}, 2, 30, 1)
	mon.Flow.Nodes[2].Seconds = 20 // repeat every 20 ms in this test
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	set(false)
	m.checkAll(context.Background()) // goes down: restart now, again 20 ms later, then the limit
	time.Sleep(200 * time.Millisecond)
	if n := strings.Count(strings.Join(f.calls(), ","), "restart nextcloud"); n != 2 {
		t.Fatal("restarts:", f.calls())
	}
	mu.Lock()
	gave := 0
	for _, n := range notes {
		if strings.Contains(n, "restarts did not help") {
			gave++
		}
	}
	mu.Unlock()
	if gave != 1 || !strings.Contains(strings.Join(notes, ","), "warn Media app is DOWN") {
		t.Fatal(notes)
	}
	// Back up: the repeat stops; the success branch notifies.
	set(true)
	if it := check(t, m, "app"); it.State != "up" || it.Running {
		t.Fatal(it.State, it.Running)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(notes, ","), "ok Media app is UP") {
		t.Fatal(notes)
	}
}

func TestValidation(t *testing.T) {
	m, _ := setup(t)
	good := tcpMon("ok")
	bad := map[string]func(*Monitor){
		"id":              func(x *Monitor) { x.ID = "../x" },
		"timeout":         func(x *Monitor) { x.Timeout = 30 },
		"interval":        func(x *Monitor) { x.Interval = 5 },
		"fail after":      func(x *Monitor) { x.FailAfter = 50 },
		"guarded service": func(x *Monitor) { x.Flow = guardFlow(Target{Kind: "service", Name: "nginx"}) },
		"agent restart": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "r", Type: "restart", Targets: []Target{{Kind: "service", Name: "valkyrie-agent"}}}}, Edge{TriggerID, "down", "r"})
		},
		"guard and restart": func(x *Monitor) {
			c := Target{Kind: "container", Name: "a"}
			x.Flow = guardFlow(c)
			x.Flow.Nodes = append(x.Flow.Nodes, Node{ID: "r", Type: "restart", Targets: []Target{c}})
			x.Flow.Edges = append(x.Flow.Edges, Edge{TriggerID, "up", "r"})
		},
		"ram project": func(x *Monitor) { x.Flow = guardFlow(Target{Kind: "project", Name: "a", Storage: "ram"}) },
		"guard on success": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "g", Type: "guard", Targets: []Target{{Kind: "vm", Name: "w"}}}}, Edge{TriggerID, "up", "g"})
		},
		"guard after a wait": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "w", Type: "wait", Seconds: 5}, {ID: "g", Type: "guard", Targets: []Target{{Kind: "vm", Name: "w"}}}},
				Edge{TriggerID, "down", "w"}, Edge{"w", "next", "g"})
		},
		"loop": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "wait", Seconds: 5}, {ID: "b", Type: "wait", Seconds: 5}},
				Edge{TriggerID, "down", "a"}, Edge{"a", "next", "b"}, Edge{"b", "next", "a"})
		},
		"bad port": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "wait", Seconds: 5}}, Edge{TriggerID, "sideways", "a"})
		},
		"wire to nowhere": func(x *Monitor) { x.Flow = flow(nil, Edge{TriggerID, "down", "ghost"}) },
		"two triggers": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "t2", Type: "trigger"}})
		},
		"no trigger": func(x *Monitor) { x.Flow = Flow{Nodes: []Node{{ID: "a", Type: "wait", Seconds: 5}}} },
		"duplicate node": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "wait", Seconds: 5}, {ID: "a", Type: "wait", Seconds: 6}})
		},
		"wire to trigger": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "wait", Seconds: 5}}, Edge{"a", "next", TriggerID})
		},
		"wait too long":   func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "wait", Seconds: 90000}}) },
		"repeat too fast": func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "repeat", Seconds: 1}}) },
		"if no condition": func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "if"}}) },
		"if bad time": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "if", Cond: "time", TimeFrom: "25:00", TimeTo: "08:00"}})
		},
		"limit zero":  func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "limit"}}) },
		"email no to": func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "email", SMTPHost: "mail.x", From: "a@x.y"}}) },
		"email clear pass": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "email", SMTPHost: "mail.x", From: "a@x.y", To: "b@x.y", Username: "u"}})
		},
		"http auth header": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "http", URL: "https://x.y/", Headers: []Header{{"Authorization", "x"}}}})
		},
		"http header newline": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "http", URL: "https://x.y/", Headers: []Header{{"X-A", "a\r\nX-B: b"}}}})
		},
		"command root": func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "command", Command: ""}}) },
		"notify level": func(x *Monitor) { x.Flow = flow([]Node{{ID: "a", Type: "notify", Level: "panic"}}) },
		"too many nodes": func(x *Monitor) {
			x.Flow = flow(nil)
			for i := 0; i < 41; i++ {
				x.Flow.Nodes = append(x.Flow.Nodes, Node{ID: "w" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Type: "wait", Seconds: 1})
			}
		},
		"url credentials": func(x *Monitor) {
			x.Check = Check{Kind: "http", URL: "https://u:p@example.com/", Method: "GET", Status: "200"}
		},
		"status": func(x *Monitor) {
			x.Check = Check{Kind: "http", URL: "https://example.com/", Method: "GET", Status: "ok"}
		},
		"head keyword": func(x *Monitor) {
			x.Check = Check{Kind: "http", URL: "https://e.com/", Method: "HEAD", Status: "200", Keyword: "x"}
		},
		"disk both":    func(x *Monitor) { x.Check = Check{Kind: "disk_space", Path: "/mnt/a", FreePct: 10, FreeGB: 5} },
		"smart device": func(x *Monitor) { x.Check = Check{Kind: "smart", Device: "../sda"} },
		"smb root uid": func(x *Monitor) {
			x.Check = Check{Kind: "smb", Host: "nas", Share: "m", Username: "u", Secret: "p", Mount: true}
		},
		"smb ipv6": func(x *Monitor) {
			x.Check = Check{Kind: "smb", Host: "fe80::1", Share: "m", Username: "u", Secret: "p"}
		},
		"command empty": func(x *Monitor) { x.Check = Check{Kind: "command", Command: "  "} },
		"webhook scheme": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "webhook", Service: "ntfy", URL: "file:///etc/shadow"}})
		},
		"webhook kind": func(x *Monitor) {
			x.Flow = flow([]Node{{ID: "a", Type: "webhook", Service: "sms", URL: "https://x.y/"}})
		},
		"secret newline": func(x *Monitor) {
			x.Check = Check{Kind: "smb", Host: "nas", Share: "m", Username: "u", Secret: "p\nusername=root"}
		},
		"unknown kind": func(x *Monitor) { x.Check = Check{Kind: "telepathy"} },
	}
	for name, change := range bad {
		x := good
		x.Flow = Flow{}
		change(&x)
		if err := m.Save(context.Background(), x, ""); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := m.Save(context.Background(), good, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Save(context.Background(), good, ""); err == nil {
		t.Fatal("duplicate ID accepted")
	}
	x := good
	x.ID = "renamed"
	if err := m.Save(context.Background(), x, "ok"); err == nil {
		t.Fatal("ID changed")
	}
}

// Passwords, webhook addresses (they hold tokens), email passwords and HTTP
// Authorization values never leave the agent; a blank one on edit keeps the saved one
// while the page still says has_secret, and is removed when it does not.
func TestSecretsStayInside(t *testing.T) {
	m, _ := setup(t)
	mon := tcpMon("nas")
	mon.Check = Check{Kind: "smb", Host: "nas.local", Share: "Media", Username: "reader", Secret: "s3cret-pass", UID: 1000, GID: 1000, Mount: true}
	mon.Flow = flow([]Node{{ID: "hook", Type: "webhook", Service: "ntfy", URL: "https://ntfy.sh/valkyrie-token-123"},
		{ID: "mail", Type: "email", SMTPHost: "smtp.example.com", From: "nas@example.com", To: "me@example.com", Username: "me", Secret: "mail-pass-9"},
		{ID: "api", Type: "http", URL: "https://api.example.com/x", Secret: "Bearer api-key-7"}},
		Edge{TriggerID, "down", "hook"}, Edge{TriggerID, "down", "mail"}, Edge{TriggerID, "up", "api"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	snap := m.Snapshot()
	b, _ := json.Marshal(snap)
	for _, secret := range []string{"s3cret", "token-123", "mail-pass", "api-key"} {
		if strings.Contains(string(b), secret) {
			t.Fatal(secret, "returned:", string(b))
		}
	}
	for _, n := range snap.Monitors[0].Flow.Nodes {
		if n.Type != "trigger" && !n.HasSecret {
			t.Fatal("has_secret missing on", n.ID)
		}
		if n.ID == "hook" && (n.Host != "ntfy.sh" || n.Label != "") {
			t.Fatal("webhook host not shown:", n.Host)
		}
	}
	if st, _ := os.Stat(m.File); st.Mode().Perm() != 0o600 {
		t.Fatal("file mode", st.Mode())
	}
	// Edit with the page's copy (secrets blank, has_secret set): all are kept.
	edit := snap.Monitors[0].Monitor
	edit.Name = "Renamed"
	if err := m.Save(context.Background(), edit, "nas"); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := readFile(m.File)
	f := saved[0].Flow
	hook, _ := f.node("hook")
	mail, _ := f.node("mail")
	api, _ := f.node("api")
	if saved[0].Check.Secret != "s3cret-pass" || hook.URL != "https://ntfy.sh/valkyrie-token-123" || mail.Secret != "mail-pass-9" || api.Secret != "Bearer api-key-7" {
		t.Fatalf("blank fields on edit dropped the saved ones: %+v", f)
	}
	// Removing the HTTP secret on the page (has_secret off) clears it; a node of another
	// type with the same ID never inherits one.
	for i := range edit.Flow.Nodes {
		switch edit.Flow.Nodes[i].ID {
		case "api":
			edit.Flow.Nodes[i].HasSecret = false
		case "hook":
			edit.Flow.Nodes[i] = Node{ID: "hook", Type: "http", URL: "https://example.com/", HasSecret: true}
		}
	}
	if err := m.Save(context.Background(), edit, "nas"); err != nil {
		t.Fatal(err)
	}
	saved, _, _ = readFile(m.File)
	api, _ = saved[0].Flow.node("api")
	hook, _ = saved[0].Flow.node("hook")
	if api.Secret != "" || hook.Secret != "" || hook.URL != "https://example.com/" {
		t.Fatalf("%+v %+v", api, hook)
	}
}

// The first Watchdog's rules become monitors that behave the same.
func TestConvertsOldRules(t *testing.T) {
	m, _ := setup(t)
	old := `[{"id":"media","name":"Windows media","kind":"smb","enabled":true,"interval":10,"project":"jellyfin","storage":"disk:ssd",
	"host":"windows.local","share":"Media","username":"reader","secret":"pw","read_only":true,"uid":1000,"gid":1000},
	{"id":"web","name":"Web","kind":"http","enabled":false,"interval":30,"url":"https://example.com/"}]`
	os.WriteFile(m.File, []byte(old), 0o600)
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	list := m.Snapshot().Monitors
	if len(list) != 2 {
		t.Fatal(list)
	}
	smb, web := list[0], list[1]
	guards := smb.Flow.Guards()
	if smb.Check.Kind != "smb" || !smb.Check.Mount || !smb.HasSecret || smb.Timeout >= smb.Interval || smb.FailAfter != 1 ||
		len(guards) != 1 || guards[0] != (Target{Kind: "project", Name: "jellyfin", Storage: "disk:ssd"}) ||
		len(smb.Flow.next(TriggerID, "down")) != 2 || smb.Flow.next(TriggerID, "up")[0].Type != "notify" {
		t.Fatalf("%+v", smb)
	}
	if web.Enabled || web.Check.Status != "200-299" || web.Check.Method != "GET" {
		t.Fatalf("%+v", web)
	}
	b, _ := os.ReadFile(m.File)
	if !strings.Contains(string(b), `"version": 3`) {
		t.Fatal("not rewritten in the new format")
	}
	if err := m.Load(); err != nil {
		t.Fatal("new format does not load:", err)
	}
	os.WriteFile(m.File, []byte(`{"version":9,"monitors":[]}`), 0o600)
	if m.Load() == nil {
		t.Fatal("unknown version accepted")
	}
}

func TestHTTPCheck(t *testing.T) {
	m, _ := setup(t)
	status, body := 200, "Welcome to Jellyfin"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	run := func(c Check) error {
		mon := Monitor{ID: "x", Timeout: 5, Check: c}
		mon.Defaults()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _, err := m.probe(ctx, mon)
		return err
	}
	if err := run(Check{Kind: "http", URL: srv.URL, Keyword: "Jellyfin"}); err != nil {
		t.Fatal(err)
	}
	if err := run(Check{Kind: "http", URL: srv.URL, Keyword: "Plex"}); err == nil || !strings.Contains(err.Error(), "Plex") {
		t.Fatal("missing keyword passed", err)
	}
	status = 503
	if err := run(Check{Kind: "http", URL: srv.URL}); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatal(err)
	}
	if err := run(Check{Kind: "http", URL: srv.URL, Status: "200-299,503"}); err != nil {
		t.Fatal("accepted code refused", err)
	}
	status = 200
	if err := run(Check{Kind: "http", URL: srv.URL + "/old", Status: "200"}); err == nil {
		t.Fatal("redirect followed without asking")
	}
	if err := run(Check{Kind: "http", URL: srv.URL + "/old", Status: "200", Follow: true}); err != nil {
		t.Fatal(err)
	}
	if err := run(Check{Kind: "tcp", Host: "127.0.0.1", Port: 1}); err == nil {
		t.Fatal("closed port passed")
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	h, p, _ := strings.Cut(host, ":")
	port := 0
	for _, c := range p {
		port = port*10 + int(c-'0')
	}
	if err := run(Check{Kind: "tcp", Host: h, Port: port}); err != nil {
		t.Fatal(err)
	}
	if err := run(Check{Kind: "dns", Name: "localhost", Expect: "127.0.0.1"}); err != nil {
		t.Log("dns:", err) // depends on the test machine's resolver
	}
	if err := run(Check{Kind: "dns", Name: "localhost", Expect: "10.9.9.9"}); err == nil {
		t.Fatal("wrong DNS answer passed")
	}
}

func TestContainerDiskAndCommandChecks(t *testing.T) {
	m, _ := setup(t)
	m.List = func(context.Context) ([]docker.Container, error) {
		return []docker.Container{{Name: "web", State: "running", Status: "Up 2 hours (healthy)"},
			{Name: "db", State: "running", Status: "Up 1 hour (unhealthy)"}, {Name: "plain", State: "running", Status: "Up 3 minutes"},
			{Name: "off", State: "exited", Status: "Exited (0)"}}, nil
	}
	ctx := context.Background()
	probe := func(c Check) error {
		_, _, err := m.probe(ctx, Monitor{ID: "x", Check: c})
		return err
	}
	for name, want := range map[string]bool{"web": true, "db": false, "plain": true, "off": false, "gone": false} {
		if got := probe(Check{Kind: "container", Name: name}) == nil; got != want {
			t.Errorf("container %s: %v", name, got)
		}
	}
	if probe(Check{Kind: "container", Name: "plain", Healthy: true}) == nil {
		t.Error("no health check counted as healthy")
	}
	if err := probe(Check{Kind: "disk_space", Path: "/", FreePct: 1}); err != nil {
		t.Error(err)
	}
	if err := probe(Check{Kind: "disk_space", Path: "/", FreeGB: 1000000}); err == nil {
		t.Error("a million GB free on /")
	}
	if probe(Check{Kind: "mount", Path: "/no/such/mount"}) == nil {
		t.Error("missing mount passed")
	}
	if os.Getuid() != 0 {
		t.Skip("custom commands switch to the administrator account: needs root")
	}
	m.CommandUser = "nobody"
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, detail, err := m.probe(c, Monitor{ID: "x", Check: Check{Kind: "command", Command: "id -u; echo all good"}})
	if err != nil || detail != "all good" {
		t.Fatal(detail, err)
	}
	_, _, err = m.probe(c, Monitor{ID: "x", Check: Check{Kind: "command", Command: "id -u >&2; exit 3"}})
	if err == nil || err.Error() != "Exit 3: 65534" {
		t.Fatal("not run as the account, or exit code lost:", err)
	}
	short, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	start := time.Now()
	_, _, err = m.probe(short, Monitor{ID: "x", Check: Check{Kind: "command", Command: "sleep 30 & sleep 30"}})
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatal("timeout did not end the command", err)
	}
	m.CommandUser = "root"
	if _, _, err = m.probe(c, Monitor{ID: "x", Check: Check{Kind: "command", Command: "true"}}); err == nil {
		t.Fatal("command ran as root")
	}
}

func TestWebhooks(t *testing.T) {
	var got []*http.Request
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, bodies = append(got, r), append(bodies, string(b))
		if strings.Contains(r.URL.Path, "broken") {
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	for _, kind := range []string{"ntfy", "discord", "gotify", "json"} {
		if err := send(ctx, Webhook{Kind: kind, URL: srv.URL + "/" + kind}, "NAS is DOWN", "Port 445 does not answer", true); err != nil {
			t.Fatal(kind, err)
		}
	}
	if got[0].Header.Get("Priority") != "high" || !strings.HasPrefix(got[0].Header.Get("Title"), "NAS is DOWN") || bodies[0] != "Port 445 does not answer" {
		t.Fatal("ntfy", got[0].Header, bodies[0])
	}
	var d map[string]any
	json.Unmarshal([]byte(bodies[1]), &d)
	if !strings.Contains(d["content"].(string), "NAS is DOWN") {
		t.Fatal("discord", bodies[1])
	}
	json.Unmarshal([]byte(bodies[2]), &d)
	if d["priority"].(float64) != 8 {
		t.Fatal("gotify", bodies[2])
	}
	if err := send(ctx, Webhook{Kind: "json", URL: srv.URL + "/broken"}, "t", "b", false); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatal("failed webhook not reported", err)
	}
	// A state change sends it; a failure shows in the activity log.
	m, _ := setup(t)
	m.Send = send
	set := probeSeq(m)
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{{ID: "h", Type: "webhook", Service: "json", URL: srv.URL + "/broken"}}, Edge{TriggerID, "down", "h"})
	if err := m.Save(ctx, mon, ""); err != nil {
		t.Fatal(err)
	}
	set(true)
	check(t, m, "nas")
	set(false)
	check(t, m, "nas")
	deadline := time.Now().Add(3 * time.Second)
	for {
		found := false
		for _, e := range m.Snapshot().Events {
			found = found || strings.HasPrefix(e.Text, "Webhook (json) failed")
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("webhook failure not logged")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHistory(t *testing.T) {
	h := newHistory()
	now := time.Now().Unix()
	for i := int64(0); i < 24*12; i++ { // a day, one check every five minutes, one in four failing
		h.add("a", now-86400+i*300, i%4 != 0, 10)
	}
	h.add("a", now-9*86400, true, 1) // older than a week: dropped
	h.add("gone", now, true, 1)
	h.prune(now, map[string]bool{"a": true})
	if _, ok := h.Buckets["gone"]; ok {
		t.Fatal("deleted monitor kept")
	}
	up, avg := h.uptime("a", now-86400)
	if up < 0.74 || up > 0.76 || avg != 10 {
		t.Fatal(up, avg)
	}
	if up7, _ := h.uptime("a", now-keepSec); up7 != up {
		t.Fatal("old data counted", up7)
	}
	pts := h.series("a", now, 86400, 3600)
	if len(pts) < 24 || len(pts) > 25 {
		t.Fatal(len(pts))
	}
	path := filepath.Join(t.TempDir(), "x", "h.gz")
	if err := h.save(path); err != nil {
		t.Fatal(err)
	}
	if back := loadHistory(path); back == nil || len(back.Buckets["a"]) != len(h.Buckets["a"]) {
		t.Fatal("history not restored")
	}
	os.WriteFile(path, []byte("not gzip"), 0o600)
	if loadHistory(path) != nil {
		t.Fatal("garbage loaded")
	}
}

// A slow dependency never blocks editing or checking the other monitors, and the result
// of a check for a monitor changed meanwhile is dropped.
func TestSlowCheckBlocksNothing(t *testing.T) {
	ctx := context.Background()
	m, _ := setup(t)
	release := make(chan struct{})
	started := make(chan string, 4)
	m.Probe = func(_ context.Context, mon Monitor) (float64, string, error) {
		started <- mon.ID
		if mon.ID == "slow" {
			<-release
		}
		return 1, "ok", nil
	}
	for _, id := range []string{"slow", "fast"} {
		if err := m.Save(ctx, tcpMon(id), ""); err != nil {
			t.Fatal(err)
		}
	}
	wg := m.start(ctx)
	got := map[string]bool{<-started: true, <-started: true}
	if !got["slow"] || !got["fast"] {
		t.Fatal(got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Snapshot().Monitors[1].State != "up" {
		if time.Now().After(deadline) {
			t.Fatal("the fast monitor waited for the slow one")
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() { s := tcpMon("slow"); s.Enabled = false; done <- m.Save(ctx, s, "slow") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("saving waited for a slow check")
	}
	close(release)
	wg.Wait()
	m.checkAll(ctx)
	if st := m.Snapshot().Monitors[0]; st.State != "paused" {
		t.Fatalf("stale result kept: %+v", st)
	}
}

// Trying a check never mounts a share and can reuse the saved password.
func TestTryCheck(t *testing.T) {
	m, _ := setup(t)
	var seen Monitor
	m.Probe = func(_ context.Context, mon Monitor) (float64, string, error) {
		seen = mon
		return 5, "Share reachable", nil
	}
	mon := tcpMon("nas")
	mon.Check = Check{Kind: "smb", Host: "nas", Share: "m", Username: "u", Secret: "pw", UID: 1000, GID: 1000, Mount: true}
	m.Save(context.Background(), mon, "")
	mon.Check.Secret = ""
	res, err := m.Test(context.Background(), mon)
	if err != nil || !res.OK || seen.Check.Mount || seen.Check.Secret != "pw" {
		t.Fatal(res, err, seen.Check)
	}
	if _, err := m.Test(context.Background(), Monitor{ID: "x", Check: Check{Kind: "http", URL: "ftp://x"}}); err == nil {
		t.Fatal("invalid check tried")
	}
}
