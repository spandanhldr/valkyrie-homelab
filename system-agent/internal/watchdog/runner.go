package watchdog

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Workflow runs: when a monitor goes down its failure branch runs, when it comes back up
// its success branch. A new change (or a pause, edit or delete) cancels the run still
// going, so a "wait" or "repeat" never acts on an outdated state.

const (
	maxSteps    = 300
	runsKept    = 20
	testDetail  = "This is a test from the Valkyrie Watchdog editor."
	stepTextMax = 300
)

// unit is one second of a wait or repeat node (shorter in tests).
var unit = time.Second

type Step struct {
	Node string `json:"node"`
	Type string `json:"type"`
	At   int64  `json:"at"`
	OK   bool   `json:"ok"`
	Port string `json:"port,omitempty"` // the output it continued on
	Text string `json:"text"`
}

type RunLog struct {
	ID      int64  `json:"id"`
	Monitor string `json:"monitor"`
	Branch  string `json:"branch"` // up (success) or down (failure)
	Manual  bool   `json:"manual,omitempty"`
	Started int64  `json:"started"`
	Ended   int64  `json:"ended,omitempty"`
	Status  string `json:"status"` // running, done, failed (a step failed), cancelled
	Steps   []Step `json:"steps,omitempty"`
}

type activeRun struct {
	cancel context.CancelFunc
	log    *RunLog
}

// run is one execution's private state.
type flowRun struct {
	mon     Monitor
	branch  string
	manual  bool
	log     *RunLog
	vars    map[string]string
	limited map[string]bool
	test    bool // a test of the editor's workflow: waits are skipped, limits not counted
}

func (m *Manager) step(r *flowRun, n Node, ok bool, port, text string) {
	if len(text) > stepTextMax {
		text = text[:stepTextMax] + "…"
	}
	m.mu.Lock()
	r.log.Steps = append(r.log.Steps, Step{Node: n.ID, Type: n.Type, At: time.Now().Unix(), OK: ok, Port: port, Text: text})
	if !ok && r.log.Status == "running" {
		r.log.Status = "failed"
	}
	m.mu.Unlock()
}

func (m *Manager) stateOf(id string) (string, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.status[id]; st != nil {
		return st.State, st.Since
	}
	return "pending", 0
}

// cancelRuns stops a monitor's running workflow (a change, pause, edit or delete).
func (m *Manager) cancelRuns(id string) {
	m.mu.Lock()
	a := m.runs[id]
	delete(m.runs, id)
	m.mu.Unlock()
	if a != nil {
		a.cancel()
	}
}

func human(sec int64) string {
	switch {
	case sec == 1:
		return "1 second"
	case sec < 90:
		return fmt.Sprintf("%d seconds", sec)
	case sec < 5400:
		return fmt.Sprintf("%d minutes", sec/60)
	case sec < 172800:
		return fmt.Sprintf("%.1f hours", float64(sec)/3600)
	}
	return fmt.Sprintf("%.1f days", float64(sec)/86400)
}

func (m *Manager) vars(mon Monitor, branch string, prevSince int64) map[string]string {
	state, since := m.stateOf(mon.ID)
	m.mu.Lock()
	detail := ""
	if st := m.status[mon.ID]; st != nil {
		detail = st.Detail
	}
	m.mu.Unlock()
	if detail == "" {
		detail = testDetail
	}
	host, _ := os.Hostname()
	now := time.Now()
	v := map[string]string{"name": mon.Name, "id": mon.ID, "group": mon.Group, "state": branch, "STATE": strings.ToUpper(branch),
		"detail": detail, "check": mon.Check.Summary(), "host": host, "time": now.Format("2006-01-02 15:04:05"),
		"since": time.Unix(max(since, 1), 0).Format("2006-01-02 15:04:05"), "current": state, "duration": ""}
	if prevSince > 0 && since >= prevSince {
		v["duration"] = human(since - prevSince) // how long the previous state lasted
	}
	return v
}

var tmplRE = regexp.MustCompile(`\{\{\s*([A-Za-z_]+)\s*\}\}`)

// render fills in {{name}}, {{state}}, {{detail}}… escaping each value with esc.
func render(s string, vars map[string]string, esc func(string) string) string {
	return tmplRE.ReplaceAllStringFunc(s, func(t string) string {
		k := tmplRE.FindStringSubmatch(t)[1]
		v, ok := vars[k]
		if !ok {
			return t
		}
		if esc != nil {
			return esc(v)
		}
		return v
	})
}

func jsonEsc(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func titleOf(n Node, v map[string]string) string {
	t := n.Title
	if t == "" {
		t = "{{name}} is {{STATE}}"
	}
	return oneLine(render(t, v, nil))
}

func messageOf(n Node, v map[string]string) string {
	t := n.Message
	if t == "" {
		t = "{{detail}}"
	}
	return render(t, v, nil)
}

// startRun runs a monitor's branch in the background, cancelling a run still going.
func (m *Manager) startRun(mon Monitor, branch string, manual bool, prevSince int64) *RunLog {
	m.cancelRuns(mon.ID)
	if len(mon.Flow.next(TriggerID, branch)) == 0 {
		return nil // nothing wired to this output
	}
	m.mu.Lock()
	root := m.root
	m.mu.Unlock()
	if root == nil {
		root = context.Background()
	}
	ctx, cancel := context.WithCancel(root)
	m.mu.Lock()
	m.runSeq++
	lg := &RunLog{ID: time.Now().UnixMilli()*10 + m.runSeq%10, Monitor: mon.ID, Branch: branch, Manual: manual, Started: time.Now().Unix(), Status: "running", Steps: []Step{}}
	m.runs[mon.ID] = &activeRun{cancel: cancel, log: lg}
	list := append([]*RunLog{lg}, m.hist.Runs[mon.ID]...)
	m.hist.Runs[mon.ID] = list[:min(len(list), runsKept)]
	m.mu.Unlock()
	r := &flowRun{mon: mon, branch: branch, manual: manual, log: lg, vars: m.vars(mon, branch, prevSince), limited: map[string]bool{}}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		for _, n := range mon.Flow.next(TriggerID, branch) {
			m.walk(ctx, r, n, true)
		}
		m.mu.Lock()
		if ctx.Err() != nil && r.log.Status == "running" {
			r.log.Status = "cancelled"
		} else if r.log.Status == "running" {
			r.log.Status = "done"
		}
		r.log.Ended = time.Now().Unix()
		if a := m.runs[mon.ID]; a != nil && a.log == lg {
			delete(m.runs, mon.ID)
		}
		m.dirty = true
		m.mu.Unlock()
	}()
	return lg
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func firstPort(t string) string {
	if p := NodeTypes[t]; len(p) > 0 {
		return p[0]
	}
	return ""
}

func (m *Manager) follow(ctx context.Context, r *flowRun, n Node, port string, ok bool) {
	for _, c := range r.mon.Flow.next(n.ID, port) {
		m.walk(ctx, r, c, ok)
	}
}

// walk runs a node, then the nodes wired to the output it chose, one after another.
func (m *Manager) walk(ctx context.Context, r *flowRun, n Node, prevOK bool) {
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	steps := len(r.log.Steps)
	m.mu.Unlock()
	if steps >= maxSteps {
		if steps == maxSteps {
			m.step(r, n, false, "", "Stopped: more than 300 steps in one run")
		}
		return
	}
	if n.Disabled {
		port := firstPort(n.Type)
		m.step(r, n, true, port, "Turned off: passed through")
		m.follow(ctx, r, n, port, prevOK)
		return
	}
	switch n.Type {
	case "guard":
		labels := []string{}
		for _, t := range n.Targets {
			labels = append(labels, t.Label())
		}
		m.step(r, n, true, "", "Kept stopped while it is down, started when it is up: "+strings.Join(labels, ", "))
	case "wait":
		if r.test {
			m.step(r, n, true, "next", "Skipped in a test (waits "+human(int64(n.Seconds))+" in a real run)")
			m.follow(ctx, r, n, "next", prevOK)
			return
		}
		if !sleep(ctx, time.Duration(n.Seconds)*unit) {
			return
		}
		m.step(r, n, true, "next", "Waited "+human(int64(n.Seconds)))
		m.follow(ctx, r, n, "next", prevOK)
	case "if":
		yes, text := m.condition(r, n, prevOK)
		port := map[bool]string{true: "true", false: "false"}[yes]
		m.step(r, n, true, port, text)
		m.follow(ctx, r, n, port, prevOK)
	case "limit":
		key := r.mon.ID + "/" + n.ID
		now := time.Now().Unix()
		m.mu.Lock()
		recent := []int64{}
		for _, t := range m.limits[key] {
			if now-t < int64(n.Per)*60 {
				recent = append(recent, t)
			}
		}
		ok := len(recent) < n.Count
		if ok {
			recent = append(recent, now)
		}
		if !r.test { // a test shows what would happen and uses nothing up
			m.limits[key] = recent
		}
		m.mu.Unlock()
		if ok {
			m.step(r, n, true, "ok", fmt.Sprintf("%d of %d in %s", len(recent), n.Count, human(int64(n.Per)*60)))
			m.follow(ctx, r, n, "ok", prevOK)
			return
		}
		if r.limited[n.ID] {
			m.step(r, n, true, "", "Still over the limit")
			return
		}
		r.limited[n.ID] = true // the "limited" output runs once per run
		m.step(r, n, true, "limited", fmt.Sprintf("Limit reached: %d times in %s", n.Count, human(int64(n.Per)*60)))
		m.follow(ctx, r, n, "limited", prevOK)
	case "check":
		passed, _, text := m.runCheck(ctx, r.mon, n)
		if ctx.Err() != nil {
			return
		}
		port := map[bool]string{true: "passed", false: "failed"}[passed]
		m.step(r, n, true, port, text) // a failed check is an answer, not an error
		m.follow(ctx, r, n, port, passed)
	case "repeat":
		for i := 0; n.Times == 0 || i < n.Times; i++ {
			if (r.manual || r.test) && i > 0 { // before waiting for the next round
				m.step(r, n, true, "", map[bool]string{true: "Tests repeat once", false: "Manual runs repeat once"}[r.test])
				return
			}
			if i > 0 && !sleep(ctx, time.Duration(n.Seconds)*unit) {
				return
			}
			if state, _ := m.stateOf(r.mon.ID); !r.manual && !r.test && state != r.branch {
				m.step(r, n, true, "", "Stopped repeating: it is "+state+" now")
				return
			}
			m.step(r, n, true, "each", fmt.Sprintf("Round %d", i+1))
			m.follow(ctx, r, n, "each", prevOK)
		}
	default:
		ok, text := m.action(ctx, r.mon, n, r.vars, r.branch)
		if ctx.Err() != nil {
			return
		}
		m.step(r, n, ok, "next", text)
		if r.test { // shown in the test's result, not the monitor's history
		} else if ok && n.Type != "notify" { // the bell itself shows notifications
			m.event(r.mon, "action", text)
		} else if !ok {
			m.event(r.mon, "error", text)
		}
		m.follow(ctx, r, n, "next", ok)
	}
}

func (m *Manager) condition(r *flowRun, n Node, prevOK bool) (bool, string) {
	state, since := m.stateOf(r.mon.ID)
	now := time.Now()
	switch n.Cond {
	case "state":
		return state == r.branch, "It is " + state + " now"
	case "duration":
		d := now.Unix() - since
		return state == r.branch && d >= int64(n.Minutes)*60, fmt.Sprintf("%s for %s", state, human(d))
	case "time":
		hm := now.Format("15:04")
		in := n.TimeFrom <= hm && hm < n.TimeTo
		if n.TimeFrom > n.TimeTo { // over midnight
			in = hm >= n.TimeFrom || hm < n.TimeTo
		}
		return in, "It is " + hm
	case "weekday":
		for _, d := range n.Days {
			if int(now.Weekday()) == d {
				return true, "It is " + now.Weekday().String()
			}
		}
		return false, "It is " + now.Weekday().String()
	case "previous":
		return prevOK, map[bool]string{true: "The step before succeeded", false: "The step before failed"}[prevOK]
	}
	return false, "Unknown condition"
}

// action runs one action node and says what happened.
func (m *Manager) action(ctx context.Context, mon Monitor, n Node, v map[string]string, branch string) (bool, string) {
	fail := func(prefix string, err error) (bool, string) { return false, prefix + ": " + err.Error() }
	switch n.Type {
	case "notify":
		if m.Notify == nil {
			return false, "Notifications are not available"
		}
		level := n.Level
		if level == "auto" {
			level = map[string]string{"down": "warn", "up": "ok"}[branch]
		}
		title := titleOf(n, v)
		m.Notify(level, "watchdog-"+mon.ID+"-"+n.ID, title, messageOf(n, v))
		return true, "Notification: " + title
	case "webhook":
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := m.Send(c, Webhook{Kind: n.Service, URL: n.URL}, titleOf(n, v), messageOf(n, v), branch == "down"); err != nil {
			return fail("Webhook ("+n.Service+") failed", err)
		}
		return true, "Sent to " + n.Service
	case "http":
		c, cancel := context.WithTimeout(ctx, time.Duration(n.Timeout)*time.Second)
		defer cancel()
		text, err := httpAction(c, n, v)
		if err != nil {
			return fail(n.Method+" "+hostOf(n.URL)+" failed", err)
		}
		return true, text
	case "email":
		c, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		if err := sendMail(c, n, titleOf(n, v), messageOf(n, v)); err != nil {
			return fail("Email failed", err)
		}
		return true, "Email sent to " + n.To
	case "command":
		c, cancel := context.WithTimeout(ctx, time.Duration(n.Timeout)*time.Second)
		defer cancel()
		env := []string{}
		for _, k := range []string{"name", "id", "state", "detail", "check", "host", "duration"} {
			env = append(env, "WATCHDOG_"+strings.ToUpper(k)+"="+oneLine(v[k]))
		}
		_, out, err := m.command(c, n.Command, env, func() float64 { return 0 })
		if err != nil {
			return fail("Command failed", err)
		}
		return true, "Command: " + out
	case "start", "stop", "restart":
		var done, failed []string
		for _, t := range n.Targets {
			var err error
			switch {
			case n.Type == "start" && m.Busy != nil && m.Busy() != "":
				err = errors.New("waiting for " + m.Busy())
			case n.Type != "start" && m.StopBlocked != nil && m.StopBlocked() != "":
				err = errors.New("waiting for " + m.StopBlocked())
			case n.Type == "start" && m.TargetStart != nil:
				err = m.TargetStart(ctx, t)
			case n.Type == "stop" && m.TargetStop != nil:
				err = m.TargetStop(ctx, t)
			case n.Type == "restart" && m.TargetRestart != nil:
				err = m.TargetRestart(ctx, t)
			default:
				err = errors.New("not available")
			}
			if err != nil {
				failed = append(failed, t.Label()+" ("+err.Error()+")")
			} else {
				done = append(done, t.Label())
			}
		}
		var parts []string
		if len(done) > 0 {
			parts = append(parts, map[string]string{"start": "Started ", "stop": "Stopped ", "restart": "Restarted "}[n.Type]+strings.Join(done, ", "))
		}
		if len(failed) > 0 {
			parts = append(parts, map[string]string{"start": "Start", "stop": "Stop", "restart": "Restart"}[n.Type]+" failed: "+strings.Join(failed, ", "))
		}
		text := strings.Join(parts, "; ")
		return len(failed) == 0, text
	}
	return false, "This node cannot run on its own"
}

func hostOf(s string) string {
	if u, err := url.Parse(s); err == nil {
		return u.Host
	}
	return "?"
}

func httpAction(ctx context.Context, n Node, v map[string]string) (string, error) {
	addr := render(n.URL, v, url.QueryEscape)
	if !validURL(addr) {
		return "", errors.New("the address is invalid after filling in the values")
	}
	body := strings.TrimSpace(n.Body)
	isJSON := strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[")
	if isJSON {
		body = render(body, v, jsonEsc)
	} else {
		body = render(body, v, nil)
	}
	var rd io.Reader
	if body != "" && n.Method != "GET" && n.Method != "HEAD" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, n.Method, addr, rd)
	if err != nil {
		return "", errors.New("invalid request")
	}
	if rd != nil {
		req.Header.Set("Content-Type", map[bool]string{true: "application/json", false: "text/plain; charset=utf-8"}[isJSON])
	}
	req.Header.Set("User-Agent", "Valkyrie-Watchdog/1")
	for _, h := range n.Headers {
		req.Header.Set(h.Name, oneLine(render(h.Value, v, nil)))
	}
	if n.Secret != "" {
		req.Header.Set("Authorization", n.Secret)
	}
	tr := &http.Transport{DisableKeepAlives: true} // direct, like the checks: no proxy
	if n.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	private := []string{}
	for _, h := range n.Headers {
		private = append(private, h.Name)
	}
	res, err := (&http.Client{Transport: tr, CheckRedirect: redirectPolicy(true, private)}).Do(req)
	if err != nil {
		return "", requestError(ctx, err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if !statusOK(res.StatusCode, n.Status) {
		return "", fmt.Errorf("HTTP %d (expected %s)", res.StatusCode, n.Status)
	}
	return fmt.Sprintf("%s %s: HTTP %d", n.Method, req.URL.Host, res.StatusCode), nil
}

// requestError says in a few words why a request got no answer.
func requestError(ctx context.Context, err error) error {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var uerr *url.Error
	switch {
	case ctx.Err() != nil:
		return errors.New("timed out")
	case errors.As(err, &dns):
		return errors.New("cannot find the host " + dns.Name)
	case errors.As(err, &cert):
		return errors.New("its certificate is not trusted (tick “Accept any certificate” for a self-signed one)")
	case strings.Contains(err.Error(), "connection refused"):
		return errors.New("connection refused")
	case errors.As(err, &uerr):
		return errors.New("no answer from " + hostOf(uerr.URL))
	}
	return errors.New("no answer")
}

// sendMail sends a plain-text email through the node's SMTP server. A password is only
// sent over TLS (STARTTLS or TLS), never in the clear.
func sendMail(ctx context.Context, n Node, subject, body string) error {
	addr := net.JoinHostPort(n.SMTPHost, strconv.Itoa(n.SMTPPort))
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(45 * time.Second)
	}
	d := &net.Dialer{Deadline: deadline}
	cfg := &tls.Config{ServerName: n.SMTPHost, InsecureSkipVerify: n.Insecure}
	certErr := func(prefix string, err error) error {
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) {
			return errors.New("the server's certificate is not trusted (tick “Accept any certificate” for a self-signed one)")
		}
		return errors.New(prefix)
	}
	var conn net.Conn
	var err error
	if n.Security == "tls" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, cfg)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return certErr("cannot reach "+addr, err)
	}
	conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, n.SMTPHost)
	if err != nil {
		conn.Close()
		return errors.New("not an SMTP server")
	}
	defer c.Close()
	if n.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS")
		}
		if err := c.StartTLS(cfg); err != nil {
			return certErr("STARTTLS failed: "+oneLine(err.Error()), err)
		}
	}
	if n.Username != "" {
		if n.Security == "none" {
			return errors.New("a password is only sent with STARTTLS or TLS")
		}
		if err := c.Auth(smtp.PlainAuth("", n.Username, n.Secret, n.SMTPHost)); err != nil {
			return errors.New("sign-in refused: " + oneLine(err.Error()))
		}
	}
	from, _ := mail.ParseAddress(n.From)
	to, _ := mail.ParseAddressList(n.To)
	if err := c.Mail(from.Address); err != nil {
		return errors.New("sender refused: " + oneLine(err.Error()))
	}
	var rcpt []string
	for _, a := range to {
		if err := c.Rcpt(a.Address); err != nil {
			return errors.New("recipient " + a.Address + " refused: " + oneLine(err.Error()))
		}
		rcpt = append(rcpt, a.String())
	}
	w, err := c.Data()
	if err != nil {
		return errors.New("message refused")
	}
	var msg bytes.Buffer
	host, _ := os.Hostname()
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%d.watchdog@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n",
		from.String(), strings.Join(rcpt, ", "), mime.QEncoding.Encode("utf-8", oneLine(subject)), time.Now().Format(time.RFC1123Z), time.Now().UnixNano(), host)
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		msg.WriteString(line + "\r\n") // the SMTP writer adds the leading-dot escaping
	}
	if _, err := w.Write(msg.Bytes()); err != nil {
		return errors.New("sending failed")
	}
	if err := w.Close(); err != nil {
		return errors.New("message refused: " + oneLine(err.Error()))
	}
	c.Quit()
	return nil
}

// ---------------------------------------------------------- from the editor ---

// TestNode runs one action node of the editor's workflow now, with test values. Blank
// secrets reuse the saved ones of the same node.
func (m *Manager) TestNode(ctx context.Context, mon Monitor, nodeID string) TestResult {
	n, ok := mon.Flow.node(nodeID)
	if !ok {
		return TestResult{Detail: "Unknown node."}
	}
	switch n.Type {
	case "notify", "webhook", "http", "email", "command", "start", "stop", "restart", "check":
	default:
		return TestResult{Detail: "Only action and check steps can be tested."}
	}
	m.mu.Lock()
	if prev, i := m.find(mon.ID); i >= 0 {
		if p, ok := prev.Flow.node(nodeID); ok && p.Type == n.Type {
			keepSecrets(&n, p)
		}
	}
	m.mu.Unlock()
	n.Disabled = false
	n.defaults()
	if err := n.validate(); err != nil {
		return TestResult{Detail: err.Error()}
	}
	branch := "down"
	if e := firstEdgeInto(mon.Flow, TriggerID, nodeID); e != "" {
		branch = e
	}
	v := m.vars(mon, branch, 0)
	if v["name"] == "" {
		v["name"] = "Test monitor"
	}
	v["detail"] = testDetail
	if n.Type == "check" {
		passed, ms, text := m.runCheck(ctx, mon, n)
		return TestResult{OK: passed, Detail: text, MS: ms}
	}
	start := time.Now()
	ok, text := m.action(ctx, mon, n, v, branch)
	return TestResult{OK: ok, Detail: text, MS: float64(time.Since(start).Milliseconds())}
}

// TestFlow runs the editor's workflow (saved or not) once and waits for it: branch "auto"
// checks first and follows the outcome, "up" or "down" runs that branch. Actions really
// run (notifications are sent, apps restarted); waits are skipped and limits not used up.
// The run is returned, not added to the monitor's history.
func (m *Manager) TestFlow(ctx context.Context, mon Monitor, branch string) (*RunLog, error) {
	if branch != "auto" && branch != "up" && branch != "down" {
		return nil, errors.New("Choose automatic, success or failure.")
	}
	if strings.TrimSpace(mon.Name) == "" {
		mon.Name = "Test monitor"
	}
	if mon.ID == "" {
		mon.ID = "test"
	}
	m.mu.Lock() // secrets first: Defaults clears what the page says about them
	if prev, i := m.find(mon.ID); i >= 0 {
		if mon.Check.Secret == "" && sameSecretOwner(mon.Check, prev.Check) {
			mon.Check.Secret = prev.Check.Secret
		}
		for j, n := range mon.Flow.Nodes {
			if p, ok := prev.Flow.node(n.ID); ok && p.Type == n.Type {
				keepSecrets(&mon.Flow.Nodes[j], p)
			}
		}
	}
	m.mu.Unlock()
	mon.Defaults()
	mon.Check.Mount = false
	if err := mon.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, testFlowLimit)
	defer cancel()
	lg := &RunLog{ID: time.Now().UnixMilli(), Monitor: mon.ID, Branch: branch, Manual: true, Started: time.Now().Unix(), Status: "running", Steps: []Step{}}
	detail := ""
	if branch == "auto" {
		c, cancelCheck := context.WithTimeout(ctx, time.Duration(mon.Timeout)*time.Second)
		ms, found, err := m.Probe(c, mon)
		cancelCheck()
		branch, detail = "up", found
		text := fmt.Sprintf("%s (%.0f ms) — the success output runs", found, ms)
		if err != nil {
			branch, detail, text = "down", err.Error(), err.Error()+" — the failure output runs"
		}
		lg.Branch = branch
		lg.Steps = append(lg.Steps, Step{Node: TriggerID, Type: "trigger", At: time.Now().Unix(), OK: true, Port: branch, Text: text})
	} else {
		lg.Steps = append(lg.Steps, Step{Node: TriggerID, Type: "trigger", At: time.Now().Unix(), OK: true, Port: branch,
			Text: map[string]string{"up": "Treated as up: the success output runs", "down": "Treated as down: the failure output runs"}[branch]})
	}
	r := &flowRun{mon: mon, branch: branch, manual: true, test: true, log: lg, vars: m.vars(mon, branch, 0), limited: map[string]bool{}}
	if detail != "" {
		r.vars["detail"] = detail // {{detail}} is what this check found
	}
	if len(mon.Flow.next(TriggerID, branch)) == 0 {
		lg.Steps[0].Text += " (nothing is wired to it)"
	}
	for _, n := range mon.Flow.next(TriggerID, branch) {
		m.walk(ctx, r, n, true)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		lg.Status = "cancelled"
		lg.Steps = append(lg.Steps, Step{At: time.Now().Unix(), Text: "Stopped: a test may take at most " + human(int64(testFlowLimit/time.Second))})
	case lg.Status == "running":
		lg.Status = "done"
	}
	lg.Ended = time.Now().Unix()
	log.Printf("watchdog %s: workflow tested from the editor (%s branch, %s)", mon.ID, branch, lg.Status)
	return lg, nil
}

// testFlowLimit caps a test of the whole workflow.
var testFlowLimit = 2 * time.Minute

// firstEdgeInto guesses which branch a node belongs to (for {{state}} in a test).
func firstEdgeInto(f Flow, from, to string) string {
	seen := map[string]bool{}
	var find func(id string) bool
	find = func(id string) bool {
		if id == to {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		for _, e := range f.Edges {
			if e.From == id && find(e.To) {
				return true
			}
		}
		return false
	}
	for _, p := range []string{"down", "up"} {
		for _, e := range f.Edges {
			if e.From == from && e.Port == p && find(e.To) {
				return p
			}
		}
	}
	return ""
}

// RunNow runs a saved monitor's success or failure branch now (from the editor).
func (m *Manager) RunNow(id, branch string) (*RunLog, error) {
	if branch != "up" && branch != "down" {
		return nil, errors.New("Choose the success or the failure branch.")
	}
	m.mu.Lock()
	mon, i := m.find(id)
	m.mu.Unlock()
	if i < 0 {
		return nil, errors.New("Save the monitor first.")
	}
	lg := m.startRun(mon, branch, true, 0)
	if lg == nil {
		return nil, errors.New("Nothing is wired to this output yet.")
	}
	log.Printf("watchdog %s: %s branch run by hand", id, branch)
	return lg, nil
}

func keepSecrets(n *Node, prev Node) {
	if n.Type == "webhook" && n.URL == "" && n.HasSecret {
		n.URL = prev.URL
	}
	if (n.Type == "email" || n.Type == "http") && n.Secret == "" && n.HasSecret {
		n.Secret = prev.Secret
	}
	if n.Type == "check" && n.Check != nil && prev.Check != nil && n.Check.Secret == "" && n.HasSecret && sameSecretOwner(*n.Check, *prev.Check) {
		c := *n.Check
		c.Secret = prev.Check.Secret
		n.Check = &c
	}
}

// runCheck runs a check step: any check, like the trigger's, but never mounting.
func (m *Manager) runCheck(ctx context.Context, mon Monitor, n Node) (bool, float64, string) {
	c, cancel := context.WithTimeout(ctx, time.Duration(n.Timeout)*time.Second)
	defer cancel()
	sub := Monitor{ID: mon.ID, Name: mon.Name, Timeout: n.Timeout, Check: *n.Check}
	sub.Check.Mount = false
	ms, detail, err := m.Probe(c, sub)
	if err != nil {
		if c.Err() != nil && ctx.Err() == nil {
			return false, ms, fmt.Sprintf("Failed: no answer within %d s (%s)", n.Timeout, n.Check.Summary())
		}
		return false, ms, "Failed: " + err.Error() + " (" + n.Check.Summary() + ")"
	}
	text := "Passed: " + n.Check.Summary()
	if detail != "" {
		text = "Passed: " + detail + " (" + n.Check.Summary() + ")"
	}
	if ms > 0 {
		text += fmt.Sprintf(" · %.0f ms", ms)
	}
	return true, ms, text
}
