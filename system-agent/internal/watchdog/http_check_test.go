package watchdog

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func httpProbe(t *testing.T, m *Manager, c Check) (string, error) {
	t.Helper()
	mon := Monitor{ID: "x", Interval: 60, Check: c}
	mon.Defaults()
	if err := mon.Check.validate(); err != nil {
		t.Fatalf("invalid check %+v: %v", mon.Check, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, detail, err := m.probe(ctx, mon)
	return detail, err
}

func TestHTTPCheckAuthBodyAndAnswer(t *testing.T) {
	m, _ := setup(t)
	var got struct{ method, auth, key, ctype, custom, body string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.auth, got.key, got.ctype, got.custom, got.body = r.Method, r.Header.Get("Authorization"), r.Header.Get("X-API-Key"), r.Header.Get("Content-Type"), r.Header.Get("X-Env"), string(b)
		if r.URL.Path == "/private" {
			if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != "s3cret" {
				w.WriteHeader(401)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok","version":2.5,"healthy":true,"down":false,"data":{"items":[{"state":"running"},{"state":"stopped"}]},"error":null}`)
	}))
	defer srv.Close()
	// Basic authentication: refused without, accepted with; the hint names the cause.
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL + "/private"}); err == nil || !strings.Contains(err.Error(), "does it need authentication") {
		t.Fatal(err)
	}
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL + "/private", Auth: "basic", Username: "admin", Secret: "wrong"}); err == nil || !strings.Contains(err.Error(), "check the credentials") {
		t.Fatal(err)
	}
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL + "/private", Auth: "basic", Username: "admin", Secret: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	// Bearer token, an API-key header, extra headers, and a POST body sent as JSON.
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, Method: "POST", Auth: "bearer", Secret: "tok-1",
		Headers: []Header{{"X-Env", "prod"}}, Body: `{"ping":true}`}); err != nil {
		t.Fatal(err)
	}
	if got.method != "POST" || got.auth != "Bearer tok-1" || got.custom != "prod" || got.ctype != "application/json" || got.body != `{"ping":true}` {
		t.Fatalf("%+v", got)
	}
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, Method: "PUT", Auth: "header", AuthHeader: "X-API-Key", Secret: "k-9",
		Body: "a=1&b=2", ContentType: "form"}); err != nil || got.key != "k-9" || got.ctype != "application/x-www-form-urlencoded" || got.method != "PUT" {
		t.Fatal(err, got)
	}
	// Keyword must / must not appear.
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, Keyword: `"error":"`, Absent: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, Keyword: "stopped", Absent: true}); err == nil || !strings.Contains(err.Error(), "contains") {
		t.Fatal(err)
	}
	// Values in the JSON answer.
	cases := []struct {
		path, want string
		ok         bool
		msg        string
	}{
		{"status", "ok", true, ""}, {"status", "", true, ""}, {"version", "2.5", true, ""}, {"healthy", "true", true, ""},
		{"data.items[0].state", "running", true, ""}, {"data.items[1].state", "running", false, `is "stopped"`},
		{"down", "", false, "is false"}, {"error", "", false, "is null"}, {"data.items[5].state", "", false, "missing"}, {"nope", "", false, "missing"},
	}
	for _, c := range cases {
		detail, err := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, JSONPath: c.path, JSONValue: c.want})
		if (err == nil) != c.ok || (err != nil && !strings.Contains(err.Error(), c.msg)) {
			t.Errorf("%s = %q: %v %s", c.path, c.want, err, detail)
		}
	}
	if detail, _ := httpProbe(t, m, Check{Kind: "http", URL: srv.URL, JSONPath: "data.items[0].state"}); !strings.Contains(detail, "data.items[0].state = running") {
		t.Fatal(detail)
	}
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>") }))
	defer html.Close()
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: html.URL, JSONPath: "status"}); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatal(err)
	}
}

// selfSigned makes a TLS server whose certificate expires in the given time.
func selfSigned(t *testing.T, life time.Duration) *httptest.Server {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(life),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	return srv
}

func TestHTTPCertificateExpiry(t *testing.T) {
	m, _ := setup(t)
	soon := selfSigned(t, 5*24*time.Hour)
	defer soon.Close()
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: soon.URL, Insecure: true, CertDays: 10}); err == nil || !strings.Contains(err.Error(), "expires in 4 days") {
		t.Fatal(err)
	}
	if detail, err := httpProbe(t, m, Check{Kind: "http", URL: soon.URL, Insecure: true, CertDays: 3}); err != nil || !strings.Contains(detail, "certificate valid 4 more days") {
		t.Fatal(detail, err)
	}
	if _, err := httpProbe(t, m, Check{Kind: "http", URL: soon.URL, CertDays: 3}); err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Fatal(err)
	}
}

func TestCheckValidationNew(t *testing.T) {
	bad := map[string]Check{
		"method":          {Kind: "http", URL: "https://x.y/", Method: "TRACE", Status: "200"},
		"body on GET":     {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Body: "x"},
		"basic no user":   {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Auth: "basic", Secret: "p"},
		"bearer empty":    {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Auth: "bearer"},
		"header no name":  {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Auth: "header", Secret: "k"},
		"auth header":     {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Headers: []Header{{"Authorization", "x"}}},
		"header newline":  {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Headers: []Header{{"X-A", "a\r\nb"}}},
		"json path":       {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", JSONPath: "a..b"},
		"json value only": {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", JSONValue: "ok"},
		"cert on http":    {Kind: "http", URL: "http://x.y/", Method: "GET", Status: "200", CertDays: 10},
		"absent no word":  {Kind: "http", URL: "https://x.y/", Method: "GET", Status: "200", Absent: true},
		"dns record":      {Kind: "dns", Name: "x.y", Record: "SRV"},
		"dns A text":      {Kind: "dns", Name: "x.y", Record: "A", Expect: "mail.x.y"},
		"ping count":      {Kind: "ping", Host: "x", Count: 20},
		"ping loss":       {Kind: "ping", Host: "x", Count: 3, MaxLoss: 95},
	}
	for name, c := range bad {
		if c.validate() == nil {
			t.Error(name, "accepted")
		}
	}
	good := []Check{
		{Kind: "dns", Name: "example.com", Record: "MX", Expect: "mail.example.com"},
		{Kind: "dns", Name: "example.com", Record: "TXT", Expect: "v=spf1"},
		{Kind: "ping", Host: "x", Count: 5, MaxLoss: 20},
		{Kind: "http", URL: "https://x.y/api", Method: "DELETE", Status: "204", Auth: "basic", Username: "u"},
	}
	for _, c := range good {
		if err := c.validate(); err != nil {
			t.Error(c, err)
		}
	}
}

// HTTP credentials stay inside like SMB passwords: never returned, kept when the page
// leaves them blank with the same authentication, dropped when authentication is off.
func TestHTTPCredentialsStayInside(t *testing.T) {
	m, _ := setup(t)
	mon := tcpMon("api")
	mon.Check = Check{Kind: "http", URL: "https://api.example.com/health", Auth: "bearer", Secret: "token-xyz"}
	if err := m.Save(context.Background(), mon, ""); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m.Snapshot())
	if strings.Contains(string(b), "token-xyz") || !m.Snapshot().Monitors[0].HasSecret {
		t.Fatal(string(b))
	}
	page := m.Snapshot().Monitors[0].Monitor
	page.Name = "API"
	if err := m.Save(context.Background(), page, "api"); err != nil {
		t.Fatal(err)
	}
	if saved, _, _ := readFile(m.File); saved[0].Check.Secret != "token-xyz" {
		t.Fatal("token lost on edit")
	}
	// Switching to an API-key header does not reuse the bearer token.
	page.Check.Auth, page.Check.AuthHeader = "header", "X-API-Key"
	if err := m.Save(context.Background(), page, "api"); err == nil {
		t.Fatal("a token was reused for another kind of authentication")
	}
	page.Check.Auth, page.Check.AuthHeader = "", ""
	if err := m.Save(context.Background(), page, "api"); err != nil {
		t.Fatal(err)
	}
	if saved, _, _ := readFile(m.File); saved[0].Check.Secret != "" {
		t.Fatal("token kept without authentication")
	}
}

func TestPingCount(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("ping needs root")
	}
	if _, err := exec.LookPath("ping"); err != nil {
		t.Skip("no ping")
	}
	// Even with a short time limit (the default of 1 s for a quick test) the pings fit.
	for _, limit := range []time.Duration{1500 * time.Millisecond, 8 * time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		_, detail, err := ping(ctx, "127.0.0.1", 3, 0, func(float64) error { return nil })
		cancel()
		if err != nil || !strings.Contains(detail, "3 of 3 replies") {
			t.Errorf("%v: %s %v", limit, detail, err)
		}
	}
}
