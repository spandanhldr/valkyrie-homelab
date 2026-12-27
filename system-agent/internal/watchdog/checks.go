package watchdog

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// probe runs one check. It returns the response time in milliseconds (0 if not
// measured) and a short description of the result; err means the check failed.
func (m *Manager) probe(ctx context.Context, mon Monitor) (float64, string, error) {
	c := mon.Check
	start := time.Now()
	ms := func() float64 { return float64(time.Since(start).Microseconds()) / 1000 }
	slow := func(took float64) error {
		if c.MaxMS > 0 && took > float64(c.MaxMS) {
			return fmt.Errorf("Too slow: %.0f ms (limit %d ms)", took, c.MaxMS)
		}
		return nil
	}
	switch c.Kind {
	case "tcp":
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
		if err != nil {
			return 0, "", fmt.Errorf("Port %d does not answer", c.Port)
		}
		took := ms()
		conn.Close()
		return took, fmt.Sprintf("Port open, %.0f ms", took), slow(took)
	case "ping":
		return ping(ctx, c.Host, c.Count, c.MaxLoss, slow)
	case "http":
		return m.http(ctx, c, start, slow)
	case "dns":
		return dnsCheck(ctx, c, ms)
	case "container":
		return m.container(ctx, c)
	case "vm":
		if m.VMRunning == nil {
			return 0, "", errors.New("VMs are not installed")
		}
		if !m.VMRunning(c.Name) {
			return 0, "", errors.New("VM is not running")
		}
		return 0, "VM running", nil
	case "service":
		if _, err := os.Stat("/etc/init.d/" + c.Name); err != nil {
			return 0, "", errors.New("No such service")
		}
		if err := run(ctx, "/sbin/rc-service", c.Name, "status"); err != nil {
			return 0, "", errors.New("Service is not started")
		}
		return 0, "Service started", nil
	case "disk_space":
		return diskSpace(c)
	case "smart":
		return smart(ctx, c.Device)
	case "mount":
		if _, ok := mountAt(c.Path); !ok {
			return 0, "", errors.New("Not mounted")
		}
		if err := accessible(ctx, c.Path); err != nil {
			return 0, "", err
		}
		return 0, "Mounted and readable", nil
	case "smb":
		if err := m.smb(ctx, mon); err != nil {
			return 0, "", err
		}
		if c.Mount {
			return ms(), "Share reachable and mounted", nil
		}
		return ms(), "Share reachable", nil
	case "command":
		return m.command(ctx, c.Command, nil, ms)
	}
	return 0, "", errors.New("Unknown check type")
}

var (
	pingTime = regexp.MustCompile(`time[=<]([0-9.]+) ?ms`)
	pingAvg  = regexp.MustCompile(`= [0-9.]+/([0-9.]+)/`)
	pingRecv = regexp.MustCompile(`([0-9]+) packets transmitted, ([0-9]+) (packets )?received`)
)

func ping(ctx context.Context, host string, count, maxLoss int, slow func(float64) error) (float64, string, error) {
	if count < 1 {
		count = 1
	}
	// ping must finish (and print its summary) before the check's time limit kills it:
	// -w ends the whole run a little earlier, and the pings are spaced to fit.
	left := time.Second
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline) - 300*time.Millisecond
	}
	wait := max(1, int(left.Seconds()))
	gap := min(0.5, max(0.2, float64(wait-1)/float64(count)))
	cmd := exec.CommandContext(ctx, "ping", "-c", strconv.Itoa(count), "-i", strconv.FormatFloat(gap, 'f', 1, 64), "-w", strconv.Itoa(wait), "-W", strconv.Itoa(min(wait, 5)), host)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, _ := cmd.CombinedOutput()
	sent, got := count, 0
	if m := pingRecv.FindSubmatch(out); m != nil {
		sent, _ = strconv.Atoi(string(m[1]))
		got, _ = strconv.Atoi(string(m[2]))
	} else {
		got = bytes.Count(out, []byte(" bytes from ")) // stopped before its summary
	}
	if got == 0 {
		if s := strings.TrimSpace(string(out)); strings.Contains(s, "ping: ") && !strings.Contains(s, " bytes from ") {
			line := s[strings.LastIndex(s, "ping: "):]
			if i := strings.IndexByte(line, '\n'); i > 0 {
				line = line[:i]
			}
			return 0, "", errors.New("No reply to ping (" + safeLine(line, 120) + ")")
		}
		return 0, "", errors.New("No reply to ping")
	}
	sent = max(sent, got)
	loss := 100 * (sent - got) / sent
	took := 0.0
	if m := pingAvg.FindSubmatch(out); m != nil {
		took, _ = strconv.ParseFloat(string(m[1]), 64)
	} else if m := pingTime.FindSubmatch(out); m != nil {
		took, _ = strconv.ParseFloat(string(m[1]), 64)
	}
	if loss > maxLoss {
		return took, "", fmt.Errorf("%d of %d pings lost (%d%%, %d%% allowed)", sent-got, sent, loss, maxLoss)
	}
	if count > 1 {
		return took, fmt.Sprintf("%d of %d replies, average %.1f ms", got, sent, took), slow(took)
	}
	return took, fmt.Sprintf("Replied in %.1f ms", took), slow(took)
}

func safeLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func statusOK(code int, spec string) bool {
	for _, part := range strings.Split(spec, ",") {
		lo, hi, found := strings.Cut(part, "-")
		a, _ := strconv.Atoi(lo)
		b := a
		if found {
			b, _ = strconv.Atoi(hi)
		}
		if code >= a && code <= b {
			return true
		}
	}
	return false
}

func (m *Manager) http(ctx context.Context, c Check, start time.Time, slow func(float64) error) (float64, string, error) {
	var body io.Reader
	if c.Body != "" {
		body = strings.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, c.URL, body)
	if err != nil {
		return 0, "", errors.New("Invalid address")
	}
	req.Header.Set("User-Agent", "Valkyrie-Watchdog/1")
	if c.Body != "" {
		kind := c.ContentType
		if kind == "" {
			kind = map[bool]string{true: "json", false: "text"}[strings.HasPrefix(strings.TrimSpace(c.Body), "{") || strings.HasPrefix(strings.TrimSpace(c.Body), "[")]
		}
		req.Header.Set("Content-Type", map[string]string{"json": "application/json", "form": "application/x-www-form-urlencoded",
			"text": "text/plain; charset=utf-8", "xml": "application/xml"}[kind])
	}
	for _, h := range c.Headers {
		req.Header.Set(h.Name, h.Value)
	}
	switch c.Auth {
	case "basic":
		req.SetBasicAuth(c.Username, c.Secret)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.Secret)
	case "header":
		req.Header.Set(c.AuthHeader, c.Secret)
	}
	tr := &http.Transport{DisableKeepAlives: true, Proxy: nil}
	if c.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	private := []string{}
	for _, h := range c.Headers {
		private = append(private, h.Name)
	}
	if c.Auth == "header" {
		private = append(private, c.AuthHeader)
	}
	cl := &http.Client{Transport: tr, CheckRedirect: redirectPolicy(c.Follow, private)}
	res, err := cl.Do(req)
	if err != nil {
		var cert *tls.CertificateVerificationError
		switch {
		case errors.As(err, &cert) || strings.Contains(err.Error(), "certificate"):
			return 0, "", errors.New("Certificate not trusted (tick 'Accept any certificate' for self-signed ones)")
		case ctx.Err() != nil:
			return 0, "", errors.New("No answer in time")
		case strings.Contains(err.Error(), "connection refused"):
			return 0, "", errors.New("Connection refused")
		case strings.Contains(err.Error(), "no such host"):
			return 0, "", errors.New("Host name not found")
		}
		return 0, "", errors.New("No answer")
	}
	defer res.Body.Close()
	var page []byte
	if c.Keyword != "" || c.JSONPath != "" {
		page, _ = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	}
	took := float64(time.Since(start).Microseconds()) / 1000
	if !statusOK(res.StatusCode, c.Status) {
		hint := ""
		if (res.StatusCode == 401 || res.StatusCode == 403) && c.Auth == "" {
			hint = " — does it need authentication?"
		} else if res.StatusCode == 401 || res.StatusCode == 403 {
			hint = " — check the credentials"
		}
		return took, "", fmt.Errorf("HTTP %d (expected %s)%s", res.StatusCode, c.Status, hint)
	}
	if c.Keyword != "" {
		has := bytes.Contains(page, []byte(c.Keyword))
		if !c.Absent && !has {
			return took, "", fmt.Errorf("HTTP %d but %q is not on the page", res.StatusCode, c.Keyword)
		}
		if c.Absent && has {
			return took, "", fmt.Errorf("HTTP %d but the page contains %q", res.StatusCode, c.Keyword)
		}
	}
	detail := fmt.Sprintf("HTTP %d in %.0f ms", res.StatusCode, took)
	if c.JSONPath != "" {
		got, err := jsonValue(page, c.JSONPath)
		if err != nil {
			return took, "", fmt.Errorf("HTTP %d but %s", res.StatusCode, err)
		}
		if c.JSONValue != "" && got != c.JSONValue {
			return took, "", fmt.Errorf("%s is %q, expected %q", c.JSONPath, got, c.JSONValue)
		}
		if c.JSONValue == "" && (got == "null" || got == "false" || got == "") {
			return took, "", fmt.Errorf("%s is %s", c.JSONPath, map[bool]string{true: "empty", false: got}[got == ""])
		}
		detail += fmt.Sprintf(", %s = %s", c.JSONPath, got)
	}
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		left := time.Until(res.TLS.PeerCertificates[0].NotAfter)
		days := int(left.Hours() / 24)
		if c.CertDays > 0 && left < time.Duration(c.CertDays)*24*time.Hour {
			if left <= 0 {
				return took, "", errors.New("The certificate has expired")
			}
			return took, "", fmt.Errorf("The certificate expires in %d days (%s)", days, res.TLS.PeerCertificates[0].NotAfter.Format("2 Jan 2006"))
		}
		if c.CertDays > 0 {
			detail += fmt.Sprintf(", certificate valid %d more days", days)
		}
	}
	return took, detail, slow(took)
}

// redirectPolicy follows at most 5 redirects (none when follow is false). Credentials and the
// owner's own headers go only to the host they were entered for: Go already drops
// Authorization and cookies on a move to another host; this also drops the custom ones
// (an API key in X-API-Key, a token header), and all of them on a move from HTTPS to HTTP.
func redirectPolicy(follow bool, private []string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if !follow {
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		first := via[0].URL
		if req.URL.Host != first.Host || (first.Scheme == "https" && req.URL.Scheme != "https") {
			for _, h := range append(private, "Authorization", "Cookie") {
				req.Header.Del(h)
			}
		}
		return nil
	}
}

// jsonValue finds a value in a JSON answer by a path like data.items[0].state and gives
// it as text (numbers as written, true/false, null; objects as JSON).
func jsonValue(page []byte, path string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(page))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", errors.New("the answer is not JSON")
	}
	parts := strings.FieldsFunc(strings.ReplaceAll(path, "]", ""), func(r rune) bool { return r == '.' || r == '[' })
	for _, part := range parts {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[part]
			if !ok {
				return "", fmt.Errorf("%s is missing from the answer", path)
			}
			v = next
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return "", fmt.Errorf("%s is missing from the answer", path)
			}
			v = x[i]
		default:
			return "", fmt.Errorf("%s is missing from the answer", path)
		}
	}
	switch x := v.(type) {
	case nil:
		return "null", nil
	case string:
		return x, nil
	case json.Number:
		return x.String(), nil
	case bool:
		return strconv.FormatBool(x), nil
	}
	b, _ := json.Marshal(v)
	return string(b), nil
}

func dnsCheck(ctx context.Context, c Check, ms func() float64) (float64, string, error) {
	r := net.DefaultResolver
	if c.Server != "" {
		server := net.JoinHostPort(c.Server, "53")
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server)
		}}
	}
	var list []string
	var err error
	switch c.Record {
	case "", "A", "AAAA":
		var ips []net.IP
		ips, err = r.LookupIP(ctx, map[string]string{"": "ip", "A": "ip4", "AAAA": "ip6"}[c.Record], c.Name)
		for _, ip := range ips {
			list = append(list, ip.String())
		}
	case "CNAME":
		var name string
		name, err = r.LookupCNAME(ctx, c.Name)
		if err == nil && strings.TrimSuffix(name, ".") != strings.TrimSuffix(c.Name, ".") {
			list = []string{strings.TrimSuffix(name, ".")}
		}
	case "MX":
		var mx []*net.MX
		mx, err = r.LookupMX(ctx, c.Name)
		for _, x := range mx {
			list = append(list, fmt.Sprintf("%s (%d)", strings.TrimSuffix(x.Host, "."), x.Pref))
		}
	case "TXT":
		list, err = r.LookupTXT(ctx, c.Name)
	case "NS":
		var ns []*net.NS
		ns, err = r.LookupNS(ctx, c.Name)
		for _, x := range ns {
			list = append(list, strings.TrimSuffix(x.Host, "."))
		}
	}
	took := ms()
	if err != nil || len(list) == 0 {
		what := "Name not found"
		if c.Record != "" && c.Record != "A" && c.Record != "AAAA" {
			what = "No " + c.Record + " record"
		}
		return took, "", errors.New(what)
	}
	if c.Expect != "" {
		match := false
		for _, a := range list {
			if ip := net.ParseIP(c.Expect); ip != nil {
				match = match || ip.Equal(net.ParseIP(a))
			} else {
				match = match || strings.Contains(strings.ToLower(a), strings.ToLower(strings.TrimSuffix(c.Expect, ".")))
			}
		}
		if !match {
			return took, "", fmt.Errorf("Answer %s, expected %s", strings.Join(list, ", "), c.Expect)
		}
	}
	text := strings.Join(list, ", ")
	if len(text) > 200 {
		text = text[:200] + "…"
	}
	return took, text, nil
}

func (m *Manager) container(ctx context.Context, c Check) (float64, string, error) {
	if m.List == nil {
		return 0, "", errors.New("Docker is not installed")
	}
	list, err := m.List(ctx)
	if err != nil {
		return 0, "", errors.New("Docker is not answering")
	}
	for _, x := range list {
		if x.Name != c.Name {
			continue
		}
		if x.State != "running" {
			return 0, "", fmt.Errorf("Container is %s", x.State)
		}
		if strings.Contains(x.Status, "(unhealthy)") {
			return 0, "", errors.New("Container is unhealthy")
		}
		if c.Healthy && strings.Contains(x.Status, "(health: starting)") {
			return 0, "", errors.New("Container health check still starting")
		}
		if c.Healthy && !strings.Contains(x.Status, "(healthy)") {
			return 0, "", errors.New("Container has no health check (untick 'healthy')")
		}
		return 0, x.Status, nil
	}
	return 0, "", errors.New("No such container")
}

func diskSpace(c Check) (float64, string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(c.Path, &st); err != nil {
		return 0, "", errors.New("Folder not found")
	}
	total, free := float64(st.Blocks)*float64(st.Bsize), float64(st.Bavail)*float64(st.Bsize)
	if total == 0 {
		return 0, "", errors.New("Empty filesystem")
	}
	pct := free / total * 100
	detail := fmt.Sprintf("%.0f%% free (%.1f GB of %.1f GB)", pct, free/1e9, total/1e9)
	if c.FreePct > 0 && pct < float64(c.FreePct) {
		return 0, "", fmt.Errorf("Only %s", detail)
	}
	if c.FreeGB > 0 && free < float64(c.FreeGB)*1e9 {
		return 0, "", fmt.Errorf("Only %s", detail)
	}
	return 0, detail, nil
}

func smart(ctx context.Context, device string) (float64, string, error) {
	tool, err := exec.LookPath("smartctl")
	if err != nil {
		return 0, "", errors.New("smartctl is not installed")
	}
	if _, err := os.Stat("/sys/block/" + device); err != nil {
		return 0, "", errors.New("No such disk")
	}
	cmd := exec.CommandContext(ctx, tool, "-H", "-j", "/dev/"+device)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, _ := cmd.Output() // smartctl's exit code is a bit mask; the JSON says what matters
	var rep struct {
		Status *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
	}
	if json.Unmarshal(out, &rep) != nil || rep.Status == nil {
		return 0, "", errors.New("The disk does not report SMART health")
	}
	if !rep.Status.Passed {
		return 0, "", errors.New("SMART health check FAILED: back up this disk")
	}
	return 0, "SMART health passed", nil
}

// command runs a custom check as the administrator account (the same rights as its
// terminal), never as root, in its own process group so a timeout ends all of it.
func (m *Manager) command(ctx context.Context, command string, env []string, ms func() float64) (float64, string, error) {
	if m.CommandUser == "" {
		return 0, "", errors.New("No administrator account to run commands as")
	}
	u, err := user.Lookup(m.CommandUser)
	if err != nil {
		return 0, "", errors.New("Administrator account not found")
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == 0 || gid == 0 {
		return 0, "", errors.New("Commands never run as root")
	}
	// Exactly the account's own groups: never the agent's (root's) supplementary groups.
	var groups []uint32
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil && n != 0 {
				groups = append(groups, uint32(n))
			}
		}
	}
	home := u.HomeDir
	if st, err := os.Stat(home); err != nil || !st.IsDir() {
		home = "/"
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = home
	cmd.Env = append([]string{"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + home, "USER=" + u.Username, "LC_ALL=C"}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limitBuf{b: &out, n: 4096}, &limitBuf{b: &out, n: 4096}
	if err := cmd.Start(); err != nil {
		return 0, "", errors.New("Could not run the command")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		return ms(), "", errors.New("Timed out")
	}
	took := ms()
	last := lastLine(out.String())
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		if last == "" {
			last = "no output"
		}
		return took, "", fmt.Errorf("Exit %d: %s", code, last)
	}
	if last == "" {
		last = "Exit 0"
	}
	return took, last, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

type limitBuf struct {
	b *bytes.Buffer
	n int
}

func (l *limitBuf) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
