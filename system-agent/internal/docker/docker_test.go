package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	var in []raw
	err := json.Unmarshal([]byte(`[{"Id":"`+strings.Repeat("a", 64)+`","Names":["/hello"],"Image":"nginx","State":"running","Status":"Up","Labels":{"com.docker.compose.project":"example","secret":"do-not-leak"},"Mounts":[{"Source":"/secret"}],"Command":"do-not-leak","Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"IP":"127.0.0.1","PrivatePort":81,"PublicPort":8081,"Type":"tcp"},{"PrivatePort":0,"PublicPort":8080,"Type":"tcp"}]}]`), &in)
	if err != nil {
		t.Fatal(err)
	}
	out := Sanitize(in)
	body, _ := json.Marshal(out)
	if len(out) != 1 || out[0].Name != "hello" || out[0].Project != "example" || len(out[0].Ports) != 2 || !out[0].Ports[1].Local ||
		strings.Contains(string(body), "secret") || strings.Contains(string(body), "do-not-leak") || strings.Contains(string(body), "aaaa") {
		t.Fatalf("bad inventory: %s", body)
	}
}

func TestUsage(t *testing.T) {
	var s statsJSON
	json.Unmarshal([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":300},"system_cpu_usage":2000,"online_cpus":4},
	"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":1000},
	"memory_stats":{"usage":1000,"limit":8000,"stats":{"inactive_file":200}}}`), &s)
	cpu, mem, limit := Usage(s)
	if cpu != 80 || mem != 800 || limit != 8000 {
		t.Fatalf("got %v %v %v", cpu, mem, limit)
	}
}

func TestFixedRequestsAndStats(t *testing.T) {
	id := strings.Repeat("b", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/containers/json?all=1":
			w.Write([]byte(`[{"Id":"` + id + `","Names":["/web"],"State":"running","Ports":[]}]`))
		case "/containers/" + id + "/stats?stream=false":
			w.Write([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":2000,"online_cpus":2},"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":1000},"memory_stats":{"usage":5000,"limit":9000}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := New()
	c.HTTP = &http.Client{Transport: rewrite{srv.URL}}
	c.Sample(context.Background())
	list, err := c.List(context.Background())
	if err != nil || len(list) != 1 || list[0].CPU == nil || *list[0].CPU != 20 || *list[0].Mem != 5000 || *list[0].MemLimit != 9000 {
		t.Fatalf("got %+v %v", list, err)
	}
}

type rewrite struct{ base string }

func (t rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	req, _ := http.NewRequestWithContext(r.Context(), r.Method, t.base+r.URL.RequestURI(), r.Body)
	return http.DefaultTransport.RoundTrip(req)
}
