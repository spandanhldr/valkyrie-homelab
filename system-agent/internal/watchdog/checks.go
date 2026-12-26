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
		return ping(ctx, c.Host, slow)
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

var pingTime = regexp.MustCompile(`time[=<]([0-9.]+) ?ms`)

func ping(ctx context.Context, host string, slow func(float64) error) (float64, string, error) {
	deadline, _ := ctx.Deadline()
	wait := int(time.Until(deadline).Seconds())
	if wait < 1 {
		wait = 1
	}
	cmd := exec.CommandContext(ctx, "ping", "-c", "1", "-W", strconv.Itoa(wait), host)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0, "", errors.New("No reply to ping")
	}
	took := 0.0
	if m := pingTime.FindSubmatch(out); m != nil {
		took, _ = strconv.ParseFloat(string(m[1]), 64)
	}
	return took, fmt.Sprintf("Replied in %.1f ms", took), slow(took)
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
	req, err := http.NewRequestWithContext(ctx, c.Method, c.URL, nil)
	if err != nil {
		return 0, "", errors.New("Invalid address")
	}
	req.Header.Set("User-Agent", "Valkyrie-Watchdog/1")
	tr := &http.Transport{DisableKeepAlives: true, Proxy: nil}
	if c.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	cl := &http.Client{Transport: tr}
	if !c.Follow {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	res, err := cl.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "certificate") {
			return 0, "", errors.New("Certificate not trusted (tick 'Accept any certificate' for self-signed ones)")
		}
		return 0, "", errors.New("No answer")
	}
	defer res.Body.Close()
	var body []byte
	if c.Keyword != "" {
		body, _ = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	}
	took := float64(time.Since(start).Microseconds()) / 1000
	if !statusOK(res.StatusCode, c.Status) {
		return took, "", fmt.Errorf("HTTP %d (expected %s)", res.StatusCode, c.Status)
	}
	if c.Keyword != "" && !bytes.Contains(body, []byte(c.Keyword)) {
		return took, "", fmt.Errorf("HTTP %d but %q is not on the page", res.StatusCode, c.Keyword)
	}
	return took, fmt.Sprintf("HTTP %d in %.0f ms", res.StatusCode, took), slow(took)
}

func dnsCheck(ctx context.Context, c Check, ms func() float64) (float64, string, error) {
	r := net.DefaultResolver
	if c.Server != "" {
		server := net.JoinHostPort(c.Server, "53")
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server)
		}}
	}
	network := map[string]string{"": "ip", "A": "ip4", "AAAA": "ip6"}[c.Record]
	ips, err := r.LookupIP(ctx, network, c.Name)
	took := ms()
	if err != nil || len(ips) == 0 {
		return took, "", errors.New("Name not found")
	}
	var list []string
	match := c.Expect == ""
	for _, ip := range ips {
		list = append(list, ip.String())
		if c.Expect != "" && ip.Equal(net.ParseIP(c.Expect)) {
			match = true
		}
	}
	if !match {
		return took, "", fmt.Errorf("Answer %s, expected %s", strings.Join(list, ", "), c.Expect)
	}
	return took, strings.Join(list, ", "), nil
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
