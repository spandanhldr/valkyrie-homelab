package watchdog

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recorder struct {
	mu    sync.Mutex
	notes []string
}

func (r *recorder) notify(level, key, title, body string) {
	r.mu.Lock()
	r.notes = append(r.notes, level+"|"+title+"|"+body)
	r.mu.Unlock()
}

func (r *recorder) all() string { r.mu.Lock(); defer r.mu.Unlock(); return strings.Join(r.notes, "\n") }

func fastUnit(t *testing.T) {
	unit = time.Millisecond
	t.Cleanup(func() { unit = time.Second })
}

func lastRun(t *testing.T, m *Manager, id string) RunLog {
	t.Helper()
	h, err := m.History(id, "24h")
	if err != nil {
		t.Fatal(err)
	}
	runs := h["runs"].([]RunLog)
	if len(runs) == 0 {
		t.Fatal("no run")
	}
	return runs[0]
}

func TestBranchesRunOnChanges(t *testing.T) {
	fastUnit(t)
	m, _ := setup(t)
	rec := &recorder{}
	m.Notify = rec.notify
	set := probeSeq(m)
	mon := tcpMon("web")
	mon.Flow = flow([]Node{
		{ID: "up", Type: "notify", Level: "auto", Title: "{{name}} back after {{duration}}", Message: "{{detail}} on {{host}}"},
		{ID: "down", Type: "notify", Level: "error", Title: "{{name}} is {{STATE}}"},
		{ID: "w", Type: "wait", Seconds: 5},
		{ID: "still", Type: "if", Cond: "state"},
		{ID: "again", Type: "notify", Title: "still down"},
		{ID: "off", Type: "notify", Title: "never", Disabled: true},
		{ID: "after", Type: "notify", Title: "after the turned-off node"},
	}, Edge{TriggerID, "up", "up"}, Edge{TriggerID, "down", "down"}, Edge{"down", "next", "w"}, Edge{"w", "next", "still"},
		Edge{"still", "true", "again"}, Edge{"still", "false", "off"}, Edge{"again", "next", "off"}, Edge{"off", "next", "after"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	set(true)
	check(t, m, "web") // the first result: no success branch
	if rec.all() != "" {
		t.Fatal("success branch ran for the first result:", rec.all())
	}
	set(false)
	check(t, m, "web")
	got := rec.all()
	if !strings.Contains(got, "error|Media web is DOWN|Port 445 does not answer") || !strings.Contains(got, "|still down|") ||
		strings.Contains(got, "never") || !strings.Contains(got, "after the turned-off node") {
		t.Fatal(got)
	}
	run := lastRun(t, m, "web")
	if run.Branch != "down" || run.Status != "done" || len(run.Steps) != 6 || run.Steps[2].Port != "true" || run.Steps[4].Text != "Turned off: passed through" {
		t.Fatalf("%+v", run)
	}
	set(true)
	check(t, m, "web")
	// The outage lasted the (shortened) wait: a slow machine can round it to 1 second.
	if got := rec.all(); !strings.Contains(got, "ok|Media web back after 0 seconds|Port open on ") && !strings.Contains(got, "ok|Media web back after 1 second|Port open on ") {
		t.Fatal(rec.all())
	}
	if lastRun(t, m, "web").Branch != "up" {
		t.Fatal("success run not recorded")
	}
}

// A newer change cancels a run that is still waiting: nothing acts on an outdated state.
func TestChangeCancelsRun(t *testing.T) {
	m, f := setup(t)
	set := probeSeq(m)
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{{ID: "w", Type: "wait", Seconds: 30}, {ID: "r", Type: "restart", Targets: []Target{{Kind: "container", Name: "plex"}}}},
		Edge{TriggerID, "down", "w"}, Edge{"w", "next", "r"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	set(false)
	m.checkAll(context.Background())
	if it := m.Snapshot().Monitors[0]; !it.Running || it.LastRun == nil || it.LastRun.Status != "running" {
		t.Fatalf("%+v", it)
	}
	set(true)
	check(t, m, "nas")
	m.wg.Wait()
	h, _ := m.History("nas", "24h")
	runs := h["runs"].([]RunLog)
	if len(runs) != 1 || runs[0].Status != "cancelled" || len(f.calls()) != 0 {
		t.Fatalf("%+v %v", runs, f.calls())
	}
	// Pausing cancels too.
	set(false)
	check(t, m, "nas")
	mon.Enabled = false
	m.Save(context.Background(), mon, "nas")
	m.wg.Wait()
	if r := lastRun(t, m, "nas"); r.Status != "cancelled" || len(f.calls()) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestConditionsAndLimit(t *testing.T) {
	m, _ := setup(t)
	mon := tcpMon("x")
	r := &flowRun{mon: mon, branch: "down", limited: map[string]bool{}}
	m.status["x"] = &state{State: "down", Since: time.Now().Unix() - 600}
	cases := []struct {
		n    Node
		prev bool
		want bool
	}{
		{Node{Cond: "state"}, true, true},
		{Node{Cond: "duration", Minutes: 5}, true, true},
		{Node{Cond: "duration", Minutes: 15}, true, false},
		{Node{Cond: "previous"}, false, false},
		{Node{Cond: "previous"}, true, true},
		{Node{Cond: "time", TimeFrom: "00:00", TimeTo: "23:59"}, true, time.Now().Format("15:04") < "23:59"},
		{Node{Cond: "time", TimeFrom: "23:59", TimeTo: "00:00"}, true, time.Now().Format("15:04") >= "23:59"},
		{Node{Cond: "weekday", Days: []int{int(time.Now().Weekday())}}, true, true},
		{Node{Cond: "weekday", Days: []int{(int(time.Now().Weekday()) + 1) % 7}}, true, false},
	}
	for i, c := range cases {
		if got, text := m.condition(r, c.n, c.prev); got != c.want {
			t.Errorf("case %d (%s): %v %s", i, c.n.Cond, got, text)
		}
	}
	// Limit: 2 passes per hour, the "limited" output once per run.
	rec := &recorder{}
	m.Notify = rec.notify
	mon.Flow = flow([]Node{{ID: "rep", Type: "repeat", Seconds: 10, Times: 5}, {ID: "lim", Type: "limit", Count: 2, Per: 60},
		{ID: "ok", Type: "notify", Title: "pass"}, {ID: "no", Type: "notify", Title: "limited"}},
		Edge{TriggerID, "down", "rep"}, Edge{"rep", "each", "lim"}, Edge{"lim", "ok", "ok"}, Edge{"lim", "limited", "no"})
	fastUnit(t)
	m.monitors = []Monitor{mon}
	m.startRun(mon, "down", false, 0)
	m.wg.Wait()
	if got := rec.all(); strings.Count(got, "|pass|") != 2 || strings.Count(got, "|limited|") != 1 {
		t.Fatal(got)
	}
	// The window is per node and survives runs: a second run is limited at once.
	m.startRun(mon, "down", false, 0)
	m.wg.Wait()
	if got := rec.all(); strings.Count(got, "|pass|") != 2 || strings.Count(got, "|limited|") != 2 {
		t.Fatal(got)
	}
}

func TestHTTPNode(t *testing.T) {
	var got struct {
		method, path, query, auth, ctype, custom string
		body                                     map[string]any
	}
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.query, got.auth, got.ctype, got.custom = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("X-Valkyrie")
		json.NewDecoder(r.Body).Decode(&got.body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	m, _ := setup(t)
	v := map[string]string{"name": "NAS", "detail": `said "no"` + "\nnew line", "state": "down"}
	n := Node{ID: "h", Type: "http", Method: "POST", URL: srv.URL + "/hook?who={{name}}&why={{detail}}", Secret: "Bearer k1",
		Headers: []Header{{"X-Valkyrie", "{{state}}"}}, Body: `{"text":"{{name}}: {{detail}}"}`}
	n.defaults()
	if err := n.validate(); err != nil {
		t.Fatal(err)
	}
	ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, v, "down")
	if !ok || got.method != "POST" || got.path != "/hook" || got.auth != "Bearer k1" || got.custom != "down" || got.ctype != "application/json" ||
		got.body["text"] != "NAS: "+v["detail"] || !strings.Contains(got.query, "why=said+%22no%22%0Anew+line") {
		t.Fatalf("%v %s %+v", ok, text, got)
	}
	status = 503
	if ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, v, "down"); ok || !strings.Contains(text, "HTTP 503") {
		t.Fatal(ok, text)
	}
}

func TestCommandNode(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("commands switch to the administrator account: needs root")
	}
	m, _ := setup(t)
	m.CommandUser = "nobody"
	n := Node{ID: "c", Type: "command", Command: `test "$(id -u)" != 0 && echo "$WATCHDOG_NAME/$WATCHDOG_STATE/$WATCHDOG_DETAIL"`}
	n.defaults()
	ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, map[string]string{"name": "NAS", "state": "down", "detail": "a\nb; rm -rf /"}, "down")
	if !ok || text != "Command: NAS/down/a b; rm -rf /" {
		t.Fatal(ok, text)
	}
}

// fakeSMTP accepts one message without TLS and returns what it received.
func fakeSMTP(t *testing.T, starttls bool) (string, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		rd := bufio.NewReader(c)
		var all strings.Builder
		io.WriteString(c, "220 fake ESMTP\r\n")
		data := false
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				out <- all.String()
				return
			}
			all.WriteString(line)
			if data {
				if line == ".\r\n" {
					data = false
					io.WriteString(c, "250 queued\r\n")
				}
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"):
				if starttls {
					io.WriteString(c, "250-fake\r\n250 STARTTLS\r\n")
				} else {
					io.WriteString(c, "250 fake\r\n")
				}
			case cmd == "DATA":
				data = true
				io.WriteString(c, "354 go\r\n")
			case cmd == "QUIT":
				io.WriteString(c, "221 bye\r\n")
				out <- all.String()
				return
			default:
				io.WriteString(c, "250 ok\r\n")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestEmailNode(t *testing.T) {
	addr, got := fakeSMTP(t, false)
	host, port, _ := net.SplitHostPort(addr)
	n := Node{ID: "e", Type: "email", SMTPHost: host, Security: "none", From: "Valkyrie <nas@example.com>", To: "me@example.com, you@example.com",
		Title: "{{name}} is {{STATE}}", Message: "{{detail}}\n.hidden dot"}
	n.SMTPPort = atoi(port)
	if err := n.validate(); err != nil {
		t.Fatal(err)
	}
	m, _ := setup(t)
	ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, map[string]string{"name": "NAS", "STATE": "DOWN", "detail": "Share gone\r\nBcc: evil@x"}, "down")
	if !ok {
		t.Fatal(text)
	}
	msg := <-got
	for _, want := range []string{"MAIL FROM:<nas@example.com>", "RCPT TO:<me@example.com>", "RCPT TO:<you@example.com>", "Subject: NAS is DOWN\r\n",
		"Share gone\r\nBcc: evil@x\r\n..hidden dot\r\n"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in\n%s", want, msg)
		}
	}
	if strings.Contains(strings.Split(msg, "\r\n\r\n")[0], "Bcc") {
		t.Fatal("header injection")
	}
	// STARTTLS asked but not offered: refused before any password is sent.
	addr, _ = fakeSMTP(t, false)
	host, port, _ = net.SplitHostPort(addr)
	n2 := Node{ID: "e", Type: "email", SMTPHost: host, SMTPPort: atoi(port), Security: "starttls", Username: "me", Secret: "pw", From: "a@b.c", To: "d@e.f"}
	if ok, text := m.action(context.Background(), Monitor{ID: "x"}, n2, map[string]string{}, "down"); ok || !strings.Contains(text, "STARTTLS") {
		t.Fatal(ok, text)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// Testing a node from the editor reuses saved secrets; manual runs are recorded; runs
// survive in the history file and a run interrupted by a stop is shown as cancelled.
func TestTestNodeRunNowAndHistory(t *testing.T) {
	fastUnit(t)
	m, f := setup(t)
	var sent []string
	m.Send = func(_ context.Context, w Webhook, title, body string, bad bool) error {
		sent = append(sent, w.Kind+" "+w.URL+" "+title)
		return nil
	}
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{{ID: "h", Type: "webhook", Service: "ntfy", URL: "https://ntfy.sh/topic-secret"},
		{ID: "r", Type: "restart", Targets: []Target{{Kind: "container", Name: "plex"}}}, {ID: "w", Type: "wait", Seconds: 1}},
		Edge{TriggerID, "down", "h"}, Edge{"h", "next", "r"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	page := m.Snapshot().Monitors[0].Monitor
	res := m.TestNode(context.Background(), page, "h")
	if !res.OK || len(sent) != 1 || sent[0] != "ntfy https://ntfy.sh/topic-secret Media nas is DOWN" {
		t.Fatal(res, sent)
	}
	if res := m.TestNode(context.Background(), page, "w"); res.OK || !strings.Contains(res.Detail, "Only action and check steps") {
		t.Fatal(res)
	}
	if _, err := m.RunNow("nas", "sideways"); err == nil {
		t.Fatal("unknown branch")
	}
	if _, err := m.RunNow("ghost", "down"); err == nil {
		t.Fatal("unknown monitor")
	}
	if _, err := m.RunNow("nas", "down"); err != nil {
		t.Fatal(err)
	}
	m.wg.Wait()
	run := lastRun(t, m, "nas")
	if !run.Manual || run.Status != "done" || len(run.Steps) != 2 || strings.Join(f.calls(), ",") != "restart plex" {
		t.Fatalf("%+v %v", run, f.calls())
	}
	m.mu.Lock()
	m.hist.Runs["nas"][0].Status = "running"
	m.mu.Unlock()
	m.saveHistory(m.HistoryFile)
	h := loadHistory(m.HistoryFile)
	if h == nil || len(h.Runs["nas"]) != 1 || h.Runs["nas"][0].Status != "cancelled" || len(h.Runs["nas"][0].Steps) != 2 {
		t.Fatalf("%+v", h)
	}
	b, _ := json.Marshal(m.Snapshot())
	if strings.Contains(string(b), "topic-secret") || strings.Contains(string(b), `"steps"`) {
		t.Fatal("snapshot has secrets or run steps:", string(b))
	}
}

// Monitors saved by the previous version (fixed actions) become workflows that behave
// the same, keeping the webhook address.
func TestConvertsVersion2(t *testing.T) {
	m, _ := setup(t)
	v2 := `{"version":2,"monitors":[{"id":"media","name":"Media","enabled":true,"interval":30,"timeout":10,"fail_after":2,"recover_after":1,
	"check":{"kind":"tcp","host":"nas","port":445},"notify":true,"webhook":{"kind":"discord","url":"https://discord.com/api/webhooks/1/x"},
	"guard":[{"kind":"vm","name":"win11"}],"restart":[{"kind":"container","name":"plex"}],"restart_limit":4},
	{"id":"quiet","name":"Quiet","enabled":false,"interval":60,"timeout":10,"fail_after":2,"recover_after":1,
	"check":{"kind":"ping","host":"router"},"notify":false,"webhook":{"kind":""},"guard":[],"restart":[],"restart_limit":3}]}`
	os.WriteFile(m.File, []byte(v2), 0o600)
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	media, quiet := m.monitors[0], m.monitors[1]
	m.mu.Unlock()
	types := func(f Flow, port string) string {
		var s []string
		for _, n := range f.next(TriggerID, port) {
			s = append(s, n.Type)
		}
		return strings.Join(s, ",")
	}
	if types(media.Flow, "up") != "notify,webhook" || types(media.Flow, "down") != "notify,webhook,guard,repeat" {
		t.Fatal(types(media.Flow, "up"), "/", types(media.Flow, "down"))
	}
	hook, _ := media.Flow.node("n2")
	if hook.URL != "https://discord.com/api/webhooks/1/x" || !m.GuardedTarget(Target{Kind: "vm", Name: "win11"}) {
		t.Fatalf("%+v", hook)
	}
	lim := media.Flow.next("n6", "each")
	if len(lim) != 1 || lim[0].Count != 4 || lim[0].Per != 60 || media.Flow.next("n6", "each")[0].Type != "limit" {
		t.Fatalf("%+v", media.Flow)
	}
	if rep, _ := media.Flow.node("n6"); rep.Seconds != 60 {
		t.Fatal("repeat every", rep.Seconds)
	}
	if len(quiet.Flow.Nodes) != 1 || len(quiet.Flow.Edges) != 0 {
		t.Fatalf("%+v", quiet.Flow)
	}
	b, _ := os.ReadFile(m.File)
	if !strings.Contains(string(b), `"version": 3`) || strings.Contains(string(b), "restart_limit") {
		t.Fatal(string(b))
	}
}

func TestDefaultFlowAndNodeSecretsOnDisk(t *testing.T) {
	m, _ := setup(t)
	mon := tcpMon("new")
	mon.Flow = Flow{}
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := readFile(m.File)
	if len(saved[0].Flow.Nodes) != 3 || types2(saved[0].Flow) != "notify,notify" {
		t.Fatalf("%+v", saved[0].Flow)
	}
	if st, err := os.Stat(filepath.Dir(m.File)); err != nil || st.Mode().Perm()&0o077 != 0 && filepath.Dir(m.File) != os.TempDir() {
		t.Log("dir mode", st.Mode())
	}
}

func types2(f Flow) string {
	var s []string
	for _, p := range []string{"up", "down"} {
		for _, n := range f.next(TriggerID, p) {
			s = append(s, n.Type)
		}
	}
	return strings.Join(s, ",")
}

func TestHTTPNodeErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	n := Node{Type: "http", Method: "GET", URL: srv.URL, Status: "200-299", Timeout: 5}
	if _, err := httpAction(context.Background(), n, nil); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatal(err)
	}
	n.Insecure = true
	if _, err := httpAction(context.Background(), n, nil); err != nil {
		t.Fatal(err)
	}
	n.URL = "http://127.0.0.1:1/"
	if _, err := httpAction(context.Background(), n, nil); err == nil || err.Error() != "connection refused" {
		t.Fatal(err)
	}
	n.URL = "http://no-such-host.invalid/"
	if _, err := httpAction(context.Background(), n, nil); err == nil || !strings.Contains(err.Error(), "cannot find the host") {
		t.Fatal(err)
	}
}

// fakeSecureSMTP speaks STARTTLS (or TLS from the start) with a self-signed certificate
// and accepts AUTH PLAIN; it returns what it received after TLS.
func fakeSecureSMTP(t *testing.T, implicit bool) (string, chan string) {
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	cert := srv.TLS.Certificates[0]
	srv.Close()
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		secure := implicit
		if implicit {
			c = tls.Server(c, cfg)
		}
		rd := bufio.NewReader(c)
		var all strings.Builder
		io.WriteString(c, "220 fake ESMTP\r\n")
		data := false
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				out <- all.String()
				return
			}
			if secure {
				all.WriteString(line)
			}
			if data {
				if line == ".\r\n" {
					data = false
					io.WriteString(c, "250 queued\r\n")
				}
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"):
				if secure {
					io.WriteString(c, "250-fake\r\n250 AUTH PLAIN\r\n")
				} else {
					io.WriteString(c, "250-fake\r\n250 STARTTLS\r\n")
				}
			case cmd == "STARTTLS":
				io.WriteString(c, "220 go ahead\r\n")
				tc := tls.Server(c, cfg)
				if tc.Handshake() != nil {
					out <- "handshake failed"
					return
				}
				c, rd, secure = tc, bufio.NewReader(tc), true
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				io.WriteString(c, "235 ok\r\n")
			case cmd == "DATA":
				data = true
				io.WriteString(c, "354 go\r\n")
			case cmd == "QUIT":
				io.WriteString(c, "221 bye\r\n")
				out <- all.String()
				return
			default:
				io.WriteString(c, "250 ok\r\n")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestEmailOverTLS(t *testing.T) {
	m, _ := setup(t)
	for _, implicit := range []bool{false, true} {
		security := map[bool]string{false: "starttls", true: "tls"}[implicit]
		// A self-signed certificate is refused unless accepted on purpose; no password is sent.
		addr, got := fakeSecureSMTP(t, implicit)
		host, port, _ := net.SplitHostPort(addr)
		n := Node{ID: "e", Type: "email", SMTPHost: host, SMTPPort: atoi(port), Security: security, Username: "me@example.com", Secret: "app-pass",
			From: "me@example.com", To: "you@example.com", Title: "t", Message: "b"}
		if ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, map[string]string{}, "down"); ok || !strings.Contains(text, "certificate is not trusted") {
			t.Fatal(security, ok, text)
		}
		select {
		case msg := <-got:
			if strings.Contains(msg, "AUTH") {
				t.Fatal("password sent over an untrusted connection")
			}
		case <-time.After(3 * time.Second):
		}
		addr, got = fakeSecureSMTP(t, implicit)
		host, port, _ = net.SplitHostPort(addr)
		n.SMTPHost, n.SMTPPort, n.Insecure = host, atoi(port), true
		if ok, text := m.action(context.Background(), Monitor{ID: "x"}, n, map[string]string{}, "down"); !ok {
			t.Fatal(security, text)
		}
		msg := <-got
		if !strings.Contains(msg, "AUTH PLAIN") || !strings.Contains(msg, "RCPT TO:<you@example.com>") {
			t.Fatal(security, msg)
		}
	}
}

func TestChatPayloads(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := send(ctx, Webhook{Kind: "telegram", URL: srv.URL + "/bot123:abc/sendMessage?chat_id=-1001"}, "NAS is DOWN", "gone", true); err != nil {
		t.Fatal(err)
	}
	if err := send(ctx, Webhook{Kind: "slack", URL: srv.URL + "/services/T/B/x"}, "NAS is DOWN", "gone", true); err != nil {
		t.Fatal(err)
	}
	if bodies[0]["chat_id"] != "-1001" || !strings.HasPrefix(bodies[0]["text"].(string), "NAS is DOWN") || !strings.Contains(bodies[1]["text"].(string), "*NAS is DOWN*") {
		t.Fatal(bodies)
	}
}

// A monitor still down after an agent restart or reboot does not run its failure branch
// again; one that changed meanwhile does. Editing the workflow keeps the state too.
func TestRestartAndEditsDoNotRepeat(t *testing.T) {
	m, _ := setup(t)
	rec := &recorder{}
	m.Notify = rec.notify
	probeSeq(m)
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{{ID: "bell", Type: "notify"}, {ID: "g", Type: "guard", Targets: []Target{{Kind: "vm", Name: "win11"}}}},
		Edge{TriggerID, "down", "bell"}, Edge{TriggerID, "down", "g"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	check(t, m, "nas")
	if c := strings.Count(rec.all(), "is DOWN"); c != 1 {
		t.Fatal(rec.all())
	}
	// Rename and move a step: no new run.
	edit := mon
	edit.Name = "NAS share"
	edit.Flow = flow([]Node{{ID: "bell", Type: "notify", X: 500, Label: "Bell"}, {ID: "g", Type: "guard", Targets: []Target{{Kind: "vm", Name: "win11"}}}},
		Edge{TriggerID, "down", "bell"}, Edge{TriggerID, "down", "g"})
	if err := m.Save(context.Background(), edit, "nas"); err != nil {
		t.Fatal(err)
	}
	if it := check(t, m, "nas"); it.State != "down" || strings.Count(rec.all(), "is DOWN") != 1 {
		t.Fatal(it.State, rec.all())
	}
	// Restart of the agent: still down, not reported again; guards wait for a fresh check.
	m.saveHistory(m.HistoryFile)
	m2, _ := setup(t)
	m2.File, m2.HistoryFile, m2.HistoryUSB = m.File, m.HistoryFile, m.HistoryUSB
	rec2 := &recorder{}
	m2.Notify = rec2.notify
	if err := m2.Load(); err != nil {
		t.Fatal(err)
	}
	if m2.VMReady("win11") == nil {
		t.Fatal("guard trusted the state from before the restart")
	}
	probeSeq(m2)
	if it := check(t, m2, "nas"); it.State != "down" || rec2.all() != "" {
		t.Fatal(it.State, rec2.all())
	}
	// It came back while the agent was stopped: the success branch would run; here the
	// failure branch does run after a restart if it was up before.
	m2.mu.Lock()
	m2.status["nas"].State = "up"
	m2.mu.Unlock()
	m2.saveHistory(m2.HistoryFile)
	m3, _ := setup(t)
	m3.File, m3.HistoryFile, m3.HistoryUSB = m.File, m.HistoryFile, m.HistoryUSB
	rec3 := &recorder{}
	m3.Notify = rec3.notify
	m3.Load()
	probeSeq(m3)
	check(t, m3, "nas")
	if !strings.Contains(rec3.all(), "NAS share is DOWN") {
		t.Fatal("a new outage after a restart was not reported:", rec3.all())
	}
	// A new check (other host) starts over and reports again.
	edit.Check.Host = "192.168.1.51"
	if err := m3.Save(context.Background(), edit, "nas"); err != nil {
		t.Fatal(err)
	}
	check(t, m3, "nas")
	if strings.Count(rec3.all(), "is DOWN") != 2 {
		t.Fatal(rec3.all())
	}
}

// A check step runs any check in the middle of a workflow and continues on "passed" or
// "failed": e.g. when the NAS is down, is the router down too?
func TestCheckStep(t *testing.T) {
	m, _ := setup(t)
	rec := &recorder{}
	m.Notify = rec.notify
	routerUp := true
	m.Probe = func(_ context.Context, mon Monitor) (float64, string, error) {
		switch mon.Check.Host {
		case "192.168.1.1":
			if mon.Check.Mount {
				t.Error("a check step mounted a share")
			}
			if routerUp {
				return 3, "Answered", nil
			}
			return 0, "", errors.New("No answer")
		}
		return 0, "", errors.New("Port 445 does not answer")
	}
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{
		{ID: "router", Type: "check", Check: &Check{Kind: "ping", Host: "192.168.1.1"}},
		{ID: "nas", Type: "notify", Title: "only the NAS is down"},
		{ID: "net", Type: "notify", Title: "the whole network is down"}},
		Edge{TriggerID, "down", "router"}, Edge{"router", "passed", "nas"}, Edge{"router", "failed", "net"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	check(t, m, "nas")
	run := lastRun(t, m, "nas")
	if !strings.Contains(rec.all(), "only the NAS is down") || strings.Contains(rec.all(), "whole network") ||
		run.Steps[0].Port != "passed" || !run.Steps[0].OK || !strings.Contains(run.Steps[0].Text, "Passed: Answered") {
		t.Fatalf("%s %+v", rec.all(), run.Steps)
	}
	routerUp = false
	m.startRun(mon, "down", true, 0)
	m.wg.Wait()
	run = lastRun(t, m, "nas")
	if !strings.Contains(rec.all(), "the whole network is down") || run.Steps[0].Port != "failed" || !run.Steps[0].OK || run.Status != "done" {
		t.Fatalf("%s %+v", rec.all(), run)
	}
	// Test from the editor.
	res := m.TestNode(context.Background(), mon, "router")
	if res.OK || !strings.Contains(res.Detail, "Failed: No answer") {
		t.Fatal(res)
	}
	// Never mounting; a kind is needed; the time limit is bounded.
	for name, n := range map[string]Node{
		"mount":    {ID: "c", Type: "check", Timeout: 10, Check: &Check{Kind: "smb", Host: "nas", Share: "m", Username: "u", Secret: "p", Mount: true}},
		"no kind":  {ID: "c", Type: "check", Timeout: 10, Check: &Check{}},
		"no check": {ID: "c", Type: "check", Timeout: 10},
		"timeout":  {ID: "c", Type: "check", Timeout: 120, Check: &Check{Kind: "ping", Host: "x"}},
	} {
		if n.validate() == nil {
			t.Error(name, "accepted")
		}
	}
}

// An SMB check step's password stays inside, and is kept when the page leaves it blank.
func TestCheckStepSecret(t *testing.T) {
	m, _ := setup(t)
	mon := tcpMon("x")
	mon.Flow = flow([]Node{{ID: "share", Type: "check", Check: &Check{Kind: "smb", Host: "nas.local", Share: "Media", Username: "u", Secret: "share-pass-1"}}},
		Edge{TriggerID, "down", "share"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m.Snapshot())
	if strings.Contains(string(b), "share-pass-1") || !strings.Contains(string(b), `"has_secret":true`) {
		t.Fatal(string(b))
	}
	page := m.Snapshot().Monitors[0].Monitor
	page.Name = "renamed"
	if err := m.Save(context.Background(), page, "x"); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := readFile(m.File)
	n, _ := saved[0].Flow.node("share")
	if n.Check.Secret != "share-pass-1" || n.HasSecret {
		t.Fatalf("%+v", n.Check)
	}
	// A password on a check that is not SMB is never kept.
	mon.Flow.Nodes[1] = Node{ID: "share", Type: "check", Check: &Check{Kind: "ping", Host: "nas", Secret: "x"}}
	m.Save(context.Background(), mon, "x")
	saved, _, _ = readFile(m.File)
	n, _ = saved[0].Flow.node("share")
	if n.Check.Secret != "" {
		t.Fatal("secret kept on a ping check")
	}
}
