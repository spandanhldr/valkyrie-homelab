package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Testing the whole workflow from the editor: unsaved, checked first or forced to a branch,
// waits skipped, limits not used up, nothing added to the history.
func TestTestFlow(t *testing.T) {
	m, f := setup(t)
	set := probeSeq(m)
	var sent []string
	m.Send = func(_ context.Context, w Webhook, title, body string, bad bool) error {
		sent = append(sent, title+"|"+body)
		return nil
	}
	mon := tcpMon("")
	mon.Name = ""
	mon.Flow = flow([]Node{
		{ID: "h", Type: "webhook", Service: "ntfy", URL: "https://ntfy.sh/t"},
		{ID: "w", Type: "wait", Seconds: 600},
		{ID: "l", Type: "limit", Count: 1, Per: 60},
		{ID: "r", Type: "restart", Targets: []Target{{Kind: "container", Name: "plex"}}},
		{ID: "u", Type: "webhook", Service: "ntfy", URL: "https://ntfy.sh/up", Title: "{{name}} back"},
		{ID: "rp", Type: "repeat", Times: 0, Seconds: 60},
	}, Edge{TriggerID, "down", "h"}, Edge{"h", "next", "w"}, Edge{"w", "next", "l"}, Edge{"l", "ok", "r"},
		Edge{TriggerID, "up", "u"}, Edge{"u", "next", "rp"})

	// auto: the check fails, so the failure output runs; the 10-minute wait is skipped.
	set(false)
	start := time.Now()
	run, err := m.TestFlow(context.Background(), mon, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second || run.Status != "done" || run.Branch != "down" {
		t.Fatalf("%+v", run)
	}
	var texts []string
	for _, s := range run.Steps {
		texts = append(texts, s.Node+":"+s.Port)
	}
	if strings.Join(texts, ",") != "trigger:down,h:next,w:next,l:ok,r:next" || !strings.Contains(run.Steps[0].Text, "does not answer") ||
		!strings.Contains(run.Steps[2].Text, "Skipped in a test") || !strings.Contains(sent[0], "does not answer") || strings.Join(f.calls(), ",") != "restart plex" || len(sent) != 1 {
		t.Fatalf("%v %+v %v %v", texts, run.Steps, f.calls(), sent)
	}
	// Limits are not used up by tests: the next test passes the limit again.
	run, _ = m.TestFlow(context.Background(), mon, "down")
	if run.Steps[3].Port != "ok" || !strings.Contains(run.Steps[0].Text, "Treated as down") {
		t.Fatalf("%+v", run.Steps)
	}
	// auto with the check passing runs the success output; an endless repeat runs once.
	set(true)
	run, _ = m.TestFlow(context.Background(), mon, "auto")
	texts = nil
	for _, s := range run.Steps {
		texts = append(texts, s.Node+":"+s.Port)
	}
	if run.Branch != "up" || strings.Join(texts, ",") != "trigger:up,u:next,rp:each,rp:" || !strings.Contains(sent[len(sent)-1], "Test monitor back") {
		t.Fatalf("%v %v", texts, sent)
	}
	// Nothing was saved or added to the history, and no monitor was created.
	if len(m.Snapshot().Monitors) != 0 || len(m.hist.Runs) != 0 || len(m.hist.Events) != 0 {
		t.Fatalf("%+v %+v", m.Snapshot().Monitors, m.hist)
	}
}

func TestTestFlowErrorsAndLimits(t *testing.T) {
	m, _ := setup(t)
	probeSeq(m)(false)
	mon := tcpMon("nas")
	mon.Flow = flow(nil)
	if _, err := m.TestFlow(context.Background(), mon, "sideways"); err == nil {
		t.Fatal("unknown branch")
	}
	bad := mon
	bad.Check.Port = 0
	if _, err := m.TestFlow(context.Background(), bad, "auto"); err == nil {
		t.Fatal("an invalid check was tested")
	}
	cyc := mon
	cyc.Flow = flow([]Node{{ID: "a", Type: "notify"}, {ID: "b", Type: "notify"}}, Edge{TriggerID, "down", "a"}, Edge{"a", "next", "b"}, Edge{"b", "next", "a"})
	if _, err := m.TestFlow(context.Background(), cyc, "down"); err == nil {
		t.Fatal("a cycle was run")
	}
	// Nothing wired: says so.
	run, err := m.TestFlow(context.Background(), mon, "up")
	if err != nil || !strings.Contains(run.Steps[0].Text, "nothing is wired") {
		t.Fatal(run, err)
	}
	// A test that runs too long is stopped and says why.
	old := testFlowLimit
	testFlowLimit = 200 * time.Millisecond
	defer func() { testFlowLimit = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	slow := mon
	slow.Flow = flow([]Node{{ID: "c", Type: "http", URL: srv.URL, Method: "GET", Timeout: 10}}, Edge{TriggerID, "down", "c"})
	run, err = m.TestFlow(context.Background(), slow, "down")
	if err != nil || run.Status != "cancelled" || !strings.Contains(run.Steps[len(run.Steps)-1].Text, "at most") {
		t.Fatalf("%+v %v", run, err)
	}
}

// The saved secrets are used when the editor leaves them blank.
func TestTestFlowKeepsSavedSecrets(t *testing.T) {
	m, _ := setup(t)
	probeSeq(m)(false)
	var urls []string
	m.Send = func(_ context.Context, w Webhook, title, body string, bad bool) error {
		urls = append(urls, w.URL)
		return nil
	}
	mon := tcpMon("nas")
	mon.Flow = flow([]Node{{ID: "h", Type: "webhook", Service: "ntfy", URL: "https://ntfy.sh/secret-topic"}}, Edge{TriggerID, "down", "h"})
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	page := m.Snapshot().Monitors[0].Monitor // the URL is not sent to the page
	if _, err := m.TestFlow(context.Background(), page, "down"); err != nil || len(urls) != 1 || urls[0] != "https://ntfy.sh/secret-topic" {
		t.Fatal(err, urls)
	}
}
