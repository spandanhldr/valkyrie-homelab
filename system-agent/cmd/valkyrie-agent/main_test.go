package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"valkyrie.local/system-agent/internal/auth"
	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/docker"
	"valkyrie.local/system-agent/internal/peer"
	"valkyrie.local/system-agent/internal/power"
	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/shares"
)

const apiUID = 1234

func agent(t *testing.T, pam func([]byte) bool, ran *[]string) *rpc.Server {
	a := &Agent{Auth: &auth.Verifier{Check: func(_ context.Context, p []byte) bool { return pam(p) }},
		Docker: docker.New(),
		Power:  &power.Controller{Run: func(_ context.Context, action string) error { *ran = append(*ran, action); return nil }}}
	s := rpc.New(apiUID)
	a.Routes(s)
	return s
}

func call(s *rpc.Server, uid int, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if uid >= 0 {
		r = r.WithContext(peer.WithUID(r.Context(), uint32(uid)))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestNoGenericOperations(t *testing.T) {
	s := agent(t, func([]byte) bool { t.Fatal("unexpected PAM"); return false }, &[]string{})
	for _, c := range []struct{ m, p string }{{"POST", "/v1/exec"}, {"GET", "/containers/json"}, {"POST", "/v1/docker/containers"},
		{"GET", "/v1/docker/containers?all=0"}, {"GET", "/internal/verify"}, {"POST", "/internal/power"}} {
		if w := call(s, apiUID, c.m, c.p, ""); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s %s: %d", c.m, c.p, w.Code)
		}
	}
	if w := call(s, 999, "GET", "/v1/health", ""); w.Code != 403 {
		t.Errorf("stranger: %d", w.Code)
	}
}

func TestPowerNeedsPassword(t *testing.T) {
	ran := []string{}
	s := agent(t, func(p []byte) bool { return string(p) == "right" }, &ran)
	for _, c := range []struct {
		uid  int
		body string
		want int
	}{
		{0, `{"action":"reboot","password":"right"}`, 403}, // root uses SSH, not this route
		{apiUID, `{"action":"reboot","password":"wrong"}`, 403},
		{apiUID, `{"action":"reboot;sh","password":"right"}`, 400},
		{apiUID, `{"action":"reboot","password":"right","extra":1}`, 400},
		{apiUID, `{"action":"poweroff","password":"right"}`, 202},
		{apiUID, `{"action":"reboot","password":"right"}`, 409}, // already pending
	} {
		if w := call(s, c.uid, "POST", "/v1/power", c.body); w.Code != c.want {
			t.Errorf("%s: got %d want %d (%s)", c.body, w.Code, c.want, w.Body)
		}
	}
	if len(ran) != 1 || ran[0] != "poweroff" {
		t.Fatalf("ran %v", ran)
	}
}

func TestVerifyLimits(t *testing.T) {
	calls := 0
	s := agent(t, func(p []byte) bool { calls++; return string(p) == "test" }, &[]string{})
	for _, p := range []string{"", "bad\n", strings.Repeat("x", 513)} {
		if strings.Contains(call(s, apiUID, "POST", "/internal/verify", p).Body.String(), `"ok":true`) {
			t.Fatal("invalid password allowed")
		}
	}
	for i := 0; i < 6; i++ {
		ok := strings.Contains(call(s, apiUID, "POST", "/internal/verify", "wrong").Body.String(), `"ok":true`)
		if ok {
			t.Fatal("wrong password allowed")
		}
	}
	if calls != 5 {
		t.Fatalf("PAM calls %d", calls)
	}
}

func TestComposeDeployNeedsPassword(t *testing.T) {
	a := &Agent{Auth: &auth.Verifier{Check: func(_ context.Context, p []byte) bool { return string(p) == "right" }},
		Compose: compose.New("odin")}
	s := rpc.New(apiUID)
	a.ComposeRoutes(s)
	body := `{"project":"web","storage":"ram","restore":false,"yaml":"services: {}","password":"wrong"}`
	if w := call(s, apiUID, "POST", "/v1/compose/deploy", body); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := call(s, apiUID, "POST", "/v1/compose/deploy", `{"project":"web","password":"right","command":"rm -rf /"}`); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	if w := call(s, apiUID, "POST", "/v1/compose/deploy", `{"project":"../etc","storage":"ram","yaml":"a","password":"right"}`); w.Code != 409 {
		t.Fatalf("bad project: %d %s", w.Code, w.Body)
	}
	if w := call(s, apiUID, "GET", "/v1/compose/status", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"phase":"Ready"`) {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
}

func TestComposeProjectActionsNeedPassword(t *testing.T) {
	a := &Agent{Auth: &auth.Verifier{Check: func(_ context.Context, p []byte) bool { return string(p) == "right" }}, Compose: compose.New("odin")}
	s := rpc.New(apiUID)
	a.ComposeRoutes(s)
	for _, action := range []string{"start", "down", "delete"} {
		if w := call(s, apiUID, "POST", "/v1/compose/projects/action", `{"project":"web","storage":"usb","action":"`+action+`","password":"wrong"}`); w.Code != 403 {
			t.Errorf("%s with a wrong password: %d", action, w.Code)
		}
	}
	for _, body := range []string{`{"project":"web","storage":"usb","action":"shell"}`, `{"project":"web","storage":"usb","action":"stop","extra":1}`} {
		if w := call(s, apiUID, "POST", "/v1/compose/projects/action", body); w.Code != 400 {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	// stop needs no password; a project that is not saved is refused.
	if w := call(s, apiUID, "POST", "/v1/compose/projects/action", `{"project":"no-such-project","storage":"ram","action":"stop"}`); w.Code != 409 {
		t.Errorf("stop of a missing project: %d %s", w.Code, w.Body)
	}
}

func TestSharesNeedPassword(t *testing.T) {
	ran := []string{}
	m := shares.New("nobody")
	m.StateFile = t.TempDir() + "/shares.json"
	m.Run = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name)
		return nil, nil
	}
	a := &Agent{Auth: &auth.Verifier{Check: func(_ context.Context, p []byte) bool { return string(p) == "right" }}, Shares: m}
	s := rpc.New(apiUID)
	a.ShareRoutes(s)
	if w := call(s, apiUID, "GET", "/v1/shares", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"shares":[]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	ran = nil // reading the status may ask Samba (when installed)
	for _, c := range []struct{ path, body string }{
		{"/v1/shares/save", `{"share":{"name":"a","path":"/mnt/a","guest":true},"password":"wrong"}`},
		{"/v1/shares/delete", `{"name":"a","password":"wrong"}`},
		{"/v1/shares/users", `{"action":"create","name":"alice","secret":"long enough","password":"wrong"}`},
	} {
		if w := call(s, apiUID, "POST", c.path, c.body); w.Code != 403 {
			t.Errorf("%s without the right password: %d", c.path, w.Code)
		}
	}
	if len(ran) != 0 {
		t.Fatal("commands ran without a password:", ran)
	}
	if w := call(s, apiUID, "POST", "/v1/shares/users", `{"action":"create","name":"alice","secret":"long enough","password":"right","extra":1}`); w.Code != 400 {
		t.Fatal("unknown field accepted", w.Code)
	}
	if w := call(s, apiUID, "POST", "/v1/shares/users", `{"action":"shell","name":"alice","password":"right"}`); w.Code != 400 {
		t.Fatal("unknown action accepted", w.Code)
	}
}
