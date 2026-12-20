package docker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestParseLogs(t *testing.T) {
	var data []byte
	data = append(data, frame(1, "2026-12-19T10:00:00.000000001Z hello\n2026-12-19T10:00:01Z sec")...)
	data = append(data, frame(1, "ond line\n")...) // a line split across frames
	data = append(data, frame(2, "2026-12-19T10:00:02Z oops\n")...)
	lines := ParseLogs(data, false)
	if len(lines) != 3 || lines[0].Text != "hello" || lines[1].Text != "second line" || lines[2].Stream != "err" || lines[2].Text != "oops" {
		t.Fatalf("%+v", lines)
	}
	tty := ParseLogs([]byte("2026-12-19T10:00:00Z a\r\n2026-12-19T10:00:01Z b\r\n"), true)
	if len(tty) != 2 || tty[1].Text != "b" || tty[1].Time != "2026-12-19T10:00:01Z" {
		t.Fatalf("%+v", tty)
	}
	if got := ParseLogs([]byte("no timestamp here\n"), true); got[0].Time != "" || got[0].Text != "no timestamp here" {
		t.Fatalf("%+v", got)
	}
}

func good() Spec {
	return Spec{Name: "web", Image: "nginx:1.27", Restart: "unless-stopped", Network: "bridge",
		Env: []string{"A=1", "B="}, Ports: []Port{{Host: 8080, Guest: 80, Proto: "tcp"}, {Host: 0, Guest: 443, Proto: "tcp"}},
		Mounts:  []Mount{{Type: "bind", Source: "/mnt/ssd/web", Target: "/usr/share/nginx/html", ReadOnly: true}, {Type: "volume", Source: "data", Target: "/data"}},
		Devices: []string{"/dev/dri", "/dev/ttyUSB0:/dev/ttyUSB0:rw"}, CapAdd: []string{"NET_ADMIN"}, ExtraHosts: []string{"db.local:192.168.1.20"}}
}

func TestValidate(t *testing.T) {
	if err := (func() *Spec { s := good(); return &s })().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Spec){
		"name":  func(s *Spec) { s.Name = "../x" },
		"image": func(s *Spec) { s.Image = "nginx latest" },
		"env":   func(s *Spec) { s.Env = []string{"=x"} },
		"port":  func(s *Spec) { s.Ports = []Port{{Host: 70000, Guest: 80, Proto: "tcp"}} },
		"dup port": func(s *Spec) {
			s.Ports = []Port{{Host: 80, Guest: 80, Proto: "tcp"}, {Host: 80, Guest: 81, Proto: "tcp"}}
		},
		"bind":       func(s *Spec) { s.Mounts = []Mount{{Type: "bind", Source: "relative", Target: "/x"}} },
		"target":     func(s *Spec) { s.Mounts = []Mount{{Type: "volume", Target: "/x"}, {Type: "volume", Target: "/x/"}} },
		"restart":    func(s *Spec) { s.Restart = "sometimes" },
		"network":    func(s *Spec) { s.Network = "bad network" },
		"host+extra": func(s *Spec) { s.Network = "host"; s.Networks = []string{"backend"} },
		"cap":        func(s *Spec) { s.CapAdd = []string{"net admin"} },
		"device":     func(s *Spec) { s.Devices = []string{"/etc/shadow"} },
		"memory":     func(s *Spec) { s.MemoryMB = 2 },
		"dns":        func(s *Spec) { s.DNS = []string{"dns.google"} },
		"workdir":    func(s *Spec) { s.WorkingDir = "app" },
	} {
		s := good()
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

const oldJSON = `{"Id":"0123456789ab0123456789ab0123456789ab0123456789ab0123456789abcdef","Name":"/web","Image":"sha256:feed",
"State":{"Status":"running","Running":true},
"Config":{"Hostname":"0123456789ab","Image":"nginx:1.26","Env":["OLD=1"],"Cmd":["nginx"],"Labels":{"keep":"me"},
  "ExposedPorts":{"80/tcp":{}},"Volumes":{"/data":{}},"Healthcheck":{"Test":["CMD","true"]},"StopSignal":"SIGQUIT"},
"HostConfig":{"NetworkMode":"backend","Memory":536870912,"MemorySwap":1073741824,"Sysctls":{"net.core.somaxconn":"1024"},
  "LogConfig":{"Type":"json-file","Config":{"max-size":"10m"}},"Binds":["/old:/old"],"RestartPolicy":{"Name":"always"}},
"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}],
"NetworkSettings":{"Networks":{"backend":{"Aliases":["web","0123456789ab","api"],"IPAMConfig":{"IPv4Address":"172.20.0.5"}}}}}`

func TestCreateBodyKeepsUnshownSettings(t *testing.T) {
	var old inspect
	var raw map[string]any
	json.Unmarshal([]byte(oldJSON), &old)
	dec := json.NewDecoder(strings.NewReader(oldJSON))
	dec.UseNumber()
	dec.Decode(&raw)
	spec := specOf(&old)
	if spec.Hostname != "" || spec.Network != "backend" || spec.MemoryMB != 512 || spec.Mounts[0].Source != "data" {
		t.Fatalf("spec %+v", spec)
	}
	spec.Image = "nginx:1.27"
	spec.Ports = []Port{{Host: 8080, Guest: 80, Proto: "tcp"}}
	spec.MemoryMB = 256
	body, err := CreateBody(raw, &old, spec)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(body)
	out := string(b)
	for _, want := range []string{`"Healthcheck":{"Test":["CMD","true"]}`, `"StopSignal":"SIGQUIT"`, `"net.core.somaxconn":"1024"`, `"max-size":"10m"`,
		`"Image":"nginx:1.27"`, `"HostPort":"8080"`, `"Memory":268435456`, `"MemorySwap":0`, `"Labels":{"keep":"me"}`,
		`"Aliases":["api"]`, `"IPv4Address":"172.20.0.5"`, `"Binds":null`, `"Source":"data"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	for _, bad := range []string{`"Hostname"`, `"Volumes"`} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %s", bad)
		}
	}
}

// fakeEngine is enough of the Docker API to run an edit, failing where asked.
type fakeEngine struct {
	mu        sync.Mutex
	calls     []string
	failOn    string
	renamedTo []string
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, call)
	if r.URL.Path == "/containers/"+strings.Repeat("0123456789ab", 5)+"0123/rename" || strings.HasSuffix(r.URL.Path, "/rename") {
		f.renamedTo = append(f.renamedTo, r.URL.Query().Get("name"))
	}
	fail := f.failOn != "" && strings.HasPrefix(call, f.failOn)
	f.mu.Unlock()
	if fail {
		w.WriteHeader(400)
		w.Write([]byte(`{"message":"port is already allocated"}`))
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/containers/web/json":
		w.Write([]byte(oldJSON))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/images/"):
		w.Write([]byte(`{}`))
	case r.URL.Path == "/containers/create":
		w.WriteHeader(201)
		w.Write([]byte(`{"Id":"` + strings.Repeat("f", 64) + `"}`))
	default:
		w.WriteHeader(204)
	}
}

func testManager(t *testing.T, f *fakeEngine) *Manager {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	c := &Client{HTTP: &http.Client{Transport: tr}, Long: &http.Client{Transport: tr}, stats: map[string]usage{}}
	return &Manager{C: c}
}

func wait(t *testing.T, m *Manager) Job {
	for i := 0; i < 200; i++ {
		if j := m.Status(); !j.Running {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return Job{}
}

func TestRecreate(t *testing.T) {
	f := &fakeEngine{}
	m := testManager(t, f)
	var old inspect
	json.Unmarshal([]byte(oldJSON), &old)
	spec := specOf(&old)
	spec.Image = "nginx:1.27"
	spec.Networks = []string{"frontend"}
	if err := m.Update(context.Background(), "web", spec, false); err != nil {
		t.Fatal(err)
	}
	if err := m.Update(context.Background(), "web", spec, false); err == nil || !strings.Contains(err.Error(), "still running") {
		// a second edit while the first runs is refused (it may already be done; then nil is fine)
		if err != nil {
			t.Fatal(err)
		}
	}
	j := wait(t, m)
	if !j.Done || j.Error != "" || j.Result != "web" {
		t.Fatalf("%+v", j)
	}
	got := strings.Join(f.calls, "\n")
	for _, want := range []string{"/stop", "/rename", "POST /containers/create", "POST /networks/frontend/connect", "/start", "DELETE /containers/0123"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	if strings.Index(got, "DELETE /containers/0123") < strings.Index(got, "/start") {
		t.Error("old container removed before the new one started")
	}
}

func TestRecreateRollsBack(t *testing.T) {
	f := &fakeEngine{failOn: "POST /containers/" + strings.Repeat("f", 64) + "/start"}
	m := testManager(t, f)
	var old inspect
	json.Unmarshal([]byte(oldJSON), &old)
	if err := m.Update(context.Background(), "web", specOf(&old), false); err != nil {
		t.Fatal(err)
	}
	j := wait(t, m)
	if j.Done || !strings.Contains(j.Error, "port is already allocated") || !strings.Contains(j.Error, "previous container was restored") {
		t.Fatalf("%+v", j)
	}
	got := strings.Join(f.calls, "\n")
	if !strings.Contains(got, "DELETE /containers/"+strings.Repeat("f", 64)) {
		t.Error("new container not discarded")
	}
	if len(f.renamedTo) != 2 || f.renamedTo[0] != "web-valkyrie-old" || f.renamedTo[1] != "web" {
		t.Errorf("renames %v", f.renamedTo)
	}
	if strings.Contains(got, "DELETE /containers/0123") {
		t.Error("old container deleted despite failure")
	}
	if !strings.HasSuffix(got, "POST /containers/0123456789ab0123456789ab0123456789ab0123456789ab0123456789abcdef/start") {
		t.Errorf("old container not restarted:\n%s", got)
	}
}

func TestBulk(t *testing.T) {
	f := &fakeEngine{failOn: "POST /containers/db/stop"}
	m := testManager(t, f)
	if err := m.Bulk(context.Background(), []string{"web", "db", "cache"}, "stop", false); err != nil {
		t.Fatal(err)
	}
	j := wait(t, m)
	got := strings.Join(f.calls, "\n")
	for _, want := range []string{"POST /containers/web/stop", "POST /containers/db/stop", "POST /containers/cache/stop"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
	if j.Done || !strings.Contains(j.Error, "1 of 3 failed") || !strings.Contains(j.Error, "db: port is already allocated") {
		t.Fatalf("%+v", j)
	}
	f.failOn = ""
	f.calls = nil
	if err := m.Bulk(context.Background(), []string{"web", "db"}, "remove", true); err != nil {
		t.Fatal(err)
	}
	if j := wait(t, m); !j.Done || !strings.Contains(strings.Join(f.calls, " "), "DELETE /containers/db") {
		t.Fatalf("%+v %v", j, f.calls)
	}
	for _, bad := range [][]string{{}, {"../x"}, {"a", "a"}} {
		if m.Bulk(context.Background(), bad, "stop", false) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if m.Bulk(context.Background(), []string{"web"}, "exec", false) == nil {
		t.Error("unknown action accepted")
	}
}
