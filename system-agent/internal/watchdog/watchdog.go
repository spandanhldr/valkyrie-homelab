// Package watchdog monitors external dependencies and manages saved Compose projects.
// It runs inside the trusted local agent, never inside the homepage or a container.
package watchdog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/docker"
)

const MountRoot = "/mnt/valkyrie-network"

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
var hostRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var shareRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 ._$-]{0,79}$`)

type Rule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // tcp, http, mount, smb
	Enabled  bool   `json:"enabled"`
	Interval int    `json:"interval"`
	Project  string `json:"project"` // empty = monitor only
	Storage  string `json:"storage"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	URL      string `json:"url"`
	Path     string `json:"path"`
	Share    string `json:"share"`
	Username string `json:"username"`
	Domain   string `json:"domain"`
	Secret   string `json:"secret,omitempty"` // private config; never returned by Status
	ReadOnly bool   `json:"read_only"`
	UID      int    `json:"uid"`
	GID      int    `json:"gid"`
}

type Result struct {
	State   string `json:"state"`
	Detail  string `json:"detail"`
	Action  string `json:"action"`
	Checked int64  `json:"checked"`
}
type Item struct {
	Rule
	Result
	HasSecret bool   `json:"has_secret"`
	MountPath string `json:"mount_path,omitempty"`
	Mounted   bool   `json:"mounted"`
}
type Event struct {
	At     int64  `json:"at"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}
type Snapshot struct {
	Rules  []Item  `json:"rules"`
	Events []Event `json:"events"`
}

type Manager struct {
	File           string
	MountRoot      string
	Lbu            func(context.Context) error
	Probe          func(context.Context, Rule) error
	List           func(context.Context) ([]docker.Container, error)
	DisableRestart func(context.Context, string) error
	Act            func(string, string, string) error
	Stop           func(context.Context, string) error
	StopBlocked    func() string
	Busy           func() string
	ProjectExists  func(string, string) error
	Notify         func(level, key, title, body string)
	mu             sync.Mutex
	op             sync.Mutex // serialize configuration edits and reconciliation
	rules          []Rule
	results        map[string]Result
	events         []Event
	wake           chan struct{}
	inflight       map[string]bool // rules being checked now
}

func New() *Manager {
	m := &Manager{File: "/etc/valkyrie-agent/watchdog.json", MountRoot: MountRoot, results: map[string]Result{}, wake: make(chan struct{}, 1), inflight: map[string]bool{}}
	m.Probe = m.probe
	return m
}
func safeText(s string, n int) bool { return len(s) <= n && !strings.ContainsAny(s, "\r\n\x00") }
func validHost(s string) bool       { return hostRE.MatchString(s) || net.ParseIP(s) != nil }
func (r Rule) Validate() error {
	if !idRE.MatchString(r.ID) || strings.TrimSpace(r.Name) == "" || !safeText(r.Name, 100) || r.Interval < 10 || r.Interval > 3600 {
		return errors.New("Use a rule ID (lower-case letters, digits, _ or -), a name and an interval of 10–3600 seconds.")
	}
	if r.Project != "" && (!compose.ProjectRE.MatchString(r.Project) || r.Storage == "" || r.Storage == "ram") {
		return errors.New("Choose a saved persistent Compose project, or monitor only.")
	}
	switch r.Kind {
	case "tcp":
		if !validHost(r.Host) || r.Port < 1 || r.Port > 65535 {
			return errors.New("Enter a server hostname/IP and TCP port (1–65535).")
		}
	case "http":
		u, e := url.Parse(r.URL)
		if e != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || !validHost(u.Hostname()) || len(r.URL) > 512 {
			return errors.New("Enter an HTTP or HTTPS URL without credentials.")
		}
	case "mount":
		if !filepath.IsAbs(r.Path) || filepath.Clean(r.Path) != r.Path || r.Path == "/" || !safeText(r.Path, 512) {
			return errors.New("Enter an absolute mount point (not /).")
		}
	case "smb":
		// mount.cifs UNC uses host names or IPv4; IPv6 literals are intentionally not accepted.
		if !hostRE.MatchString(r.Host) || !shareRE.MatchString(r.Share) || strings.TrimSpace(r.Username) == "" || !safeText(r.Username, 128) || !safeText(r.Domain, 128) || !safeText(r.Secret, 512) || r.Secret == "" || r.UID < 1 || r.UID > 65535 || r.GID < 1 || r.GID > 65535 {
			return errors.New("SMB requires an IPv4/hostname, share name, username, password and non-root UID/GID (1–65535).")
		}
	default:
		return errors.New("Unknown dependency type.")
	}
	return nil
}
func (m *Manager) Load() error {
	b, e := os.ReadFile(m.File)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var rules []Rule
	if e = json.Unmarshal(b, &rules); e != nil {
		return e
	}
	if len(rules) > 32 {
		return errors.New("too many watchdog rules")
	}
	seen := map[string]bool{}
	targets := map[string]bool{}
	for _, r := range rules {
		if e = r.Validate(); e != nil {
			return e
		}
		if seen[r.ID] || (r.Project != "" && targets[r.Project]) {
			return errors.New("duplicate watchdog ID or project")
		}
		seen[r.ID] = true
		targets[r.Project] = true
	}
	m.mu.Lock()
	m.rules = rules
	m.mu.Unlock()
	return nil
}
func (m *Manager) persist(rules []Rule) error {
	b, e := json.MarshalIndent(rules, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(m.File), ".watchdog-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), m.File)
}
func (m *Manager) commit(ctx context.Context) error {
	if m.Lbu != nil {
		if e := m.Lbu(ctx); e != nil {
			return fmt.Errorf("Saved in RAM but boot persistence failed; run doas lbu commit: %w", e)
		}
	}
	return nil
}
func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Snapshot{Rules: []Item{}, Events: append([]Event{}, m.events...)}
	for _, r := range m.rules {
		has := r.Secret != ""
		r.Secret = ""
		v := m.results[r.ID]
		if v.State == "" {
			v.State = "waiting"
			v.Detail = "Waiting for first check"
		}
		p := ""
		if r.Kind == "smb" {
			p = filepath.Join(m.MountRoot, r.ID)
		}
		_, mounted := mountAt(p)
		s.Rules = append(s.Rules, Item{Rule: r, Result: v, HasSecret: has, MountPath: p, Mounted: mounted})
	}
	return s
}

// Guarded also includes paused rules: pausing must not let the normal boot restore start the stack.
func (m *Manager) Guarded(project, storage string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rules {
		if r.Project == project {
			return true
		}
	}
	return false
}
func (m *Manager) Ready(project, storage string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rules {
		if r.Project != project {
			continue
		}
		v := m.results[r.ID]
		if r.Storage != storage || !r.Enabled || v.State != "healthy" || time.Now().Unix()-v.Checked > int64(r.Interval+30) {
			return errors.New("Watchdog: dependency not ready or rule paused. Open Watchdog to check it.")
		}
	}
	return nil
}
func (m *Manager) Save(ctx context.Context, r Rule, old string) error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	rules := append([]Rule{}, m.rules...)
	m.mu.Unlock()
	idx := -1
	for i, x := range rules {
		if x.ID == old {
			idx = i
		}
		if x.ID == r.ID && x.ID != old {
			return errors.New("That rule ID already exists.")
		}
		if r.Project != "" && x.Project == r.Project && x.ID != old {
			return errors.New("That project already has a watchdog rule.")
		}
	}
	if old != "" && (idx < 0 || r.ID != old) {
		return errors.New("Rule ID cannot change.")
	}
	if idx >= 0 {
		prev := rules[idx]
		if r.Secret == "" && r.Kind == "smb" {
			r.Secret = prev.Secret
		}
		if prev.Kind == "smb" && (r.Kind != "smb" || r.Host != prev.Host || r.Share != prev.Share || r.UID != prev.UID || r.GID != prev.GID || r.ReadOnly != prev.ReadOnly || r.Username != prev.Username || r.Domain != prev.Domain || r.Secret != prev.Secret) {
			if _, ok := mountAt(filepath.Join(m.MountRoot, prev.ID)); ok {
				return errors.New("Unmount the old SMB share before changing its connection or mount permissions.")
			}
		}
	}
	if r.Kind != "smb" {
		r.Secret = ""
	}
	if e := r.Validate(); e != nil {
		return e
	}
	if len(rules) >= 32 && idx < 0 {
		return errors.New("At most 32 rules are supported.")
	}
	if r.Project != "" && m.ProjectExists != nil {
		if e := m.ProjectExists(r.Project, r.Storage); e != nil {
			return e
		}
	}
	if r.Project != "" && m.Busy != nil && m.Busy() != "" {
		return errors.New("Wait for the current host operation before attaching or editing a guarded project.")
	}
	if r.Project != "" && m.List != nil && m.DisableRestart != nil {
		// Existing containers must not bypass the dependency after a Docker daemon restart.
		list, e := m.List(ctx)
		if e != nil {
			return errors.New("Docker must be available when attaching a project.")
		}
		for _, c := range list {
			if c.Project == r.Project {
				if e = m.DisableRestart(ctx, c.Name); e != nil {
					return fmt.Errorf("Could not disable automatic restart for %s: %w", c.Name, e)
				}
			}
		}
	}
	if idx < 0 {
		rules = append(rules, r)
	} else {
		rules[idx] = r
	}
	if e := m.persist(rules); e != nil {
		return e
	}
	m.mu.Lock()
	m.rules = rules
	delete(m.results, r.ID)
	m.mu.Unlock()
	m.signal()
	return m.commit(ctx)
}
func (m *Manager) Delete(ctx context.Context, id string) error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	rules := append([]Rule{}, m.rules...)
	m.mu.Unlock()
	i := -1
	for j, r := range rules {
		if r.ID == id {
			i = j
			break
		}
	}
	if i < 0 {
		return errors.New("Unknown watchdog rule.")
	}
	if rules[i].Kind == "smb" {
		if _, ok := mountAt(filepath.Join(m.MountRoot, id)); ok {
			return errors.New("Pause this rule, stop consumers and unmount its SMB folder before deleting it.")
		}
	}
	rules = append(rules[:i], rules[i+1:]...)
	if e := m.persist(rules); e != nil {
		return e
	}
	m.mu.Lock()
	m.rules = rules
	delete(m.results, id)
	m.mu.Unlock()
	return m.commit(ctx)
}
func (m *Manager) CheckNow(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rules {
		if r.ID == id {
			v := m.results[id]
			v.Checked = 0
			m.results[id] = v
			m.signal()
			return nil
		}
	}
	return errors.New("Unknown watchdog rule.")
}
func (m *Manager) record(r Rule, v Result) {
	m.mu.Lock()
	old := m.results[r.ID]
	m.results[r.ID] = v
	changed := old.State != v.State || old.Detail != v.Detail || old.Action != v.Action
	if changed {
		detail := v.Detail
		if v.Action != "" {
			detail += " · " + v.Action
		}
		m.events = append([]Event{{At: time.Now().Unix(), ID: r.ID, Name: r.Name, State: v.State, Detail: detail}}, m.events...)
		if len(m.events) > 100 {
			m.events = m.events[:100]
		}
	}
	m.mu.Unlock()
	if changed {
		log.Printf("watchdog %s: %s / %s / %s", r.ID, v.State, v.Detail, v.Action)
	}
	if m.Notify != nil && old.State != v.State && (v.State == "unavailable" || v.State == "healthy" && old.State == "unavailable") {
		level := "warn"
		if v.State == "healthy" {
			level = "ok"
		}
		m.Notify(level, "watchdog-"+r.ID, r.Name+": "+v.State, v.Detail)
	}
}
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		m.start(ctx) // each rule in its own goroutine: a slow check never delays the others
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.wake:
		}
	}
}

// start checks every rule that is due and not already being checked, concurrently.
func (m *Manager) start(ctx context.Context) *sync.WaitGroup {
	var wg sync.WaitGroup
	m.mu.Lock()
	rules := append([]Rule{}, m.rules...)
	m.mu.Unlock()
	for _, r := range rules {
		if ctx.Err() != nil {
			break
		}
		m.mu.Lock()
		busy := m.inflight[r.ID]
		m.inflight[r.ID] = true
		m.mu.Unlock()
		if busy {
			continue
		}
		wg.Add(1)
		go func(r Rule) {
			defer wg.Done()
			defer func() { m.mu.Lock(); delete(m.inflight, r.ID); m.mu.Unlock() }()
			m.reconcileRule(ctx, r)
		}(r)
	}
	return &wg
}

// reconcile checks every due rule and waits for the checks (tests and one-shot use).
func (m *Manager) reconcile(ctx context.Context) { m.start(ctx).Wait() }

// current reports whether r is still exactly the saved rule (not edited, paused or deleted).
func (m *Manager) current(r Rule) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.rules {
		if x == r {
			return true
		}
	}
	return false
}

func (m *Manager) reconcileRule(ctx context.Context, r Rule) {
	m.mu.Lock()
	prior := m.results[r.ID]
	m.mu.Unlock()
	now := time.Now().Unix()
	if !m.current(r) || (prior.Checked > 0 && now-prior.Checked < int64(r.Interval)) {
		return
	}
	v := Result{State: "paused", Detail: "Monitoring paused", Checked: now, Action: prior.Action}
	if r.Enabled {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		e := m.Probe(c, r)
		cancel()
		v.Checked = time.Now().Unix()
		if e != nil {
			v.State = "unavailable"
			v.Detail = e.Error()
		} else {
			v.State = "healthy"
			v.Detail = "Dependency available"
		}
	}
	// The check ran without the configuration lock, so editing, pausing or deleting rules
	// never waits for a slow dependency. Starting or stopping a project is serialized with
	// those edits, and a result for a rule that changed meanwhile is dropped.
	m.op.Lock()
	defer m.op.Unlock()
	if !m.current(r) {
		return
	}
	if r.Project == "" || m.List == nil || m.Act == nil {
		v.Action = ""
		m.record(r, v)
		return
	}
	// Publish availability before invoking Compose: it checks Ready itself. Keep the
	// prior action so consecutive identical checks do not fill the activity feed.
	m.record(r, v)
	if v.State == "healthy" && m.Busy != nil && m.Busy() != "" {
		v.Action = "Waiting for other host operations"
		m.record(r, v)
		return
	}
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	list, e := m.List(c)
	cancel()
	if e != nil {
		v.Action = "Docker unavailable; retrying"
		m.record(r, v)
		return
	}
	running := false
	for _, x := range list {
		if x.Project == r.Project && (x.State == "running" || x.State == "restarting" || x.State == "paused") {
			running = true
			break
		}
	}
	action := ""
	if v.State == "healthy" && !running {
		action = "start"
	}
	if v.State != "healthy" && running {
		action = "stop"
	}
	if action != "" {
		if action == "stop" && m.Stop != nil {
			// Storage loss takes priority over an unrelated download/deployment.
			// Stop only this project's active containers, without pulling anything.
			if m.StopBlocked != nil && m.StopBlocked() != "" {
				v.Action = "Waiting for host migration"
				m.record(r, v)
				return
			}
			for _, x := range list {
				if x.Project != r.Project || (x.State != "running" && x.State != "restarting" && x.State != "paused") {
					continue
				}
				c, cancel := context.WithTimeout(ctx, 70*time.Second)
				e = m.Stop(c, x.Name)
				cancel()
				if e != nil {
					break
				}
			}
		} else {
			e = m.Act(r.Project, r.Storage, action)
		}
		if e != nil {
			v.Action = "Will retry: " + e.Error()
		} else {
			v.Action = map[string]string{"start": "Starting project", "stop": "Stopping project"}[action]
		}
	} else if running {
		v.Action = "Project running"
	} else {
		v.Action = "Project stopped"
	}
	m.record(r, v)
}

// Unmount is explicit and never forced. Pause the rule first so a check cannot
// remount it; the associated project must be stopped before releasing the share.
func (m *Manager) Unmount(ctx context.Context, id string) error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	var r Rule
	for _, x := range m.rules {
		if x.ID == id {
			r = x
			break
		}
	}
	m.mu.Unlock()
	if r.ID == "" || r.Kind != "smb" || r.Enabled {
		return errors.New("Pause the SMB watchdog before unmounting.")
	}
	if m.Busy != nil && m.Busy() != "" {
		return errors.New("Wait for the current host operation.")
	}
	if r.Project != "" && m.List != nil {
		list, e := m.List(ctx)
		if e != nil {
			return e
		}
		for _, x := range list {
			if x.Project == r.Project && (x.State == "running" || x.State == "paused" || x.State == "restarting") {
				return errors.New("Wait for the guarded project to stop.")
			}
		}
	}
	path := filepath.Join(m.MountRoot, r.ID)
	x, ok := mountAt(path)
	if !ok {
		return nil
	}
	if x.Type != "cifs" || !strings.EqualFold(x.Source, "//"+r.Host+"/"+r.Share) {
		return errors.New("Refusing to unmount an unexpected filesystem.")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if e := run(c, "/bin/umount", path); e != nil {
		return errors.New("SMB unmount failed; stop all other consumers and try again.")
	}
	return nil
}

func tcp(ctx context.Context, host string, port int) error {
	c, e := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	if e != nil {
		return errors.New("TCP endpoint is unreachable")
	}
	c.Close()
	return nil
}
func (m *Manager) probe(ctx context.Context, r Rule) error {
	switch r.Kind {
	case "tcp":
		return tcp(ctx, r.Host, r.Port)
	case "http":
		req, e := http.NewRequestWithContext(ctx, "GET", r.URL, nil)
		if e != nil {
			return errors.New("Invalid HTTP endpoint")
		}
		cl := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{DisableKeepAlives: true}}
		res, e := cl.Do(req)
		if e != nil {
			return errors.New("HTTP endpoint is unreachable")
		}
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return fmt.Errorf("HTTP returned %d", res.StatusCode)
		}
		return nil
	case "mount":
		if _, ok := mountAt(r.Path); !ok {
			return errors.New("Mount point is not mounted")
		}
		return accessible(ctx, r.Path)
	case "smb":
		return m.smb(ctx, r)
	}
	return errors.New("Unknown dependency type")
}
