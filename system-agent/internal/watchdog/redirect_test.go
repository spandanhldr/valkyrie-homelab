package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Credentials and the owner's headers never follow a redirect to another host.
func TestRedirectsKeepCredentialsHome(t *testing.T) {
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"X-Api-Key", "Authorization", "X-Env"} {
			if r.Header.Get(h) != "" {
				leaked = append(leaked, h)
			}
		}
		w.Write([]byte("ok"))
	}))
	defer other.Close()
	var sameHost []string
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/landing", http.StatusFound)
		case "/here":
			http.Redirect(w, r, "/landed", http.StatusFound)
		case "/landed":
			sameHost = append(sameHost, r.Header.Get("X-Api-Key"))
			w.Write([]byte("ok"))
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	}))
	defer home.Close()
	m, _ := setup(t)
	check := Check{Kind: "http", Method: "GET", Status: "200", Follow: true, Auth: "header", AuthHeader: "X-API-Key", Secret: "k-1",
		Headers: []Header{{"X-Env", "prod"}}}
	for _, path := range []string{"/away", "/here"} {
		c := check
		c.URL = home.URL + path
		if _, err := httpProbe(t, m, c); err != nil {
			t.Fatal(path, err)
		}
	}
	if len(leaked) != 0 || len(sameHost) != 1 || sameHost[0] != "k-1" {
		t.Fatalf("leaked to another host: %v; same host got %v", leaked, sameHost)
	}
	c := check
	c.URL = home.URL + "/loop"
	if _, err := httpProbe(t, m, c); err == nil || !strings.Contains(err.Error(), "No answer") && !strings.Contains(err.Error(), "redirect") {
		t.Fatal("endless redirects were followed:", err)
	}
	// The HTTP request action and webhooks use the same rule.
	leaked = nil
	n := Node{ID: "h", Type: "http", Method: "POST", URL: home.URL + "/away", Headers: []Header{{"X-Api-Key", "k-2"}}, Secret: "Bearer s"}
	n.defaults()
	if ok, text := m.action(context.Background(), Monitor{ID: "x", Name: "x"}, n, map[string]string{}, "down"); !ok {
		t.Fatal(text)
	}
	if len(leaked) != 0 {
		t.Fatal("the HTTP request action leaked", leaked)
	}
}
