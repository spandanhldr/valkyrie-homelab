package watchdog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"valkyrie.local/system-agent/internal/docker"
)

type Manager struct {
	File        string // monitors: /etc/valkyrie-agent/watchdog.json (saved to the USB by lbu)
	HistoryFile string // a week of results, in RAM: survives agent restarts
	HistoryUSB  string // the same on the boot USB every 30 minutes: survives reboots
	MountRoot   string
	CommandUser string // custom checks run as this account (the administrator), never root

	Lbu       func(context.Context) error
	Probe     func(context.Context, Monitor) (float64, string, error)
	List      func(context.Context) ([]docker.Container, error)
	VMRunning func(string) bool

	TargetRunning func(context.Context, Target) (bool, error)
	TargetStart   func(context.Context, Target) error
	TargetStop    func(context.Context, Target) error
	TargetRestart func(context.Context, Target) error
	TargetPrepare func(context.Context, Target) error // a new guard: turn off Docker's own restarts
	TargetExists  func(Target) error

	StopBlocked func() string // nothing is stopped while this says why (a disk move)
	Busy        func() string // nothing is started while this says why
	Notify      func(level, key, title, body string)
	Send        func(context.Context, Webhook, string, string, bool) error // webhook sender

	mu           sync.Mutex
	op           sync.Mutex // configuration edits, mounts and actions, one at a time
	monitors     []Monitor
	status       map[string]*state
	hist         *history
	dirty        bool
	wake         chan struct{}
	inflight     map[string]bool
	runs         map[string]*activeRun // the running workflow of each monitor
	limits       map[string][]int64    // limit nodes: when they let a run pass
	runSeq       int64
	stateChanged bool // a monitor changed state: save the history to the USB soon
	root         context.Context
	wg           sync.WaitGroup // workflow runs (tests wait for them)
}

type state struct {
	State      string // pending, up, down, paused
	Detail     string
	Checked    int64
	MS         float64
	Since      int64
	Fails, Oks int
	Action     string
}

func New() *Manager {
	m := &Manager{File: "/etc/valkyrie-agent/watchdog.json", HistoryFile: "/var/lib/valkyrie-agent/watchdog-history.json.gz",
		HistoryUSB: "/media/usb/valkyrie-agent/watchdog-history.json.gz", MountRoot: MountRoot,
		status: map[string]*state{}, hist: newHistory(), wake: make(chan struct{}, 1), inflight: map[string]bool{},
		runs: map[string]*activeRun{}, limits: map[string][]int64{}}
	m.Probe = m.probe
	m.Send = send
	return m
}

// Load reads the monitors (converting the first Watchdog's rules) and the history.
func (m *Manager) Load() error {
	list, converted, err := readFile(m.File)
	if err != nil {
		return err
	}
	if converted {
		if err := m.persist(list); err != nil {
			return err
		}
		log.Printf("watchdog: %d monitor(s) converted to workflows", len(list))
	}
	h := loadHistory(m.HistoryFile)
	if u := loadHistory(m.HistoryUSB); u != nil && (h == nil || u.Saved > h.Saved) {
		h = u
	}
	m.mu.Lock()
	m.monitors = list
	if h != nil {
		m.hist = h
	}
	// The state each monitor had before the restart: a monitor still down is not
	// reported again, one that changed meanwhile is. Guards still wait for a fresh
	// check (Checked stays 0).
	for _, mon := range list {
		if l, ok := m.hist.Last[mon.ID]; ok && mon.Enabled && (l.State == "up" || l.State == "down") {
			m.status[mon.ID] = &state{State: l.State, Since: l.Since, Detail: "Before the restart: " + l.State + "; checking again"}
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) persist(list []Monitor) error {
	b, err := json.MarshalIndent(file{Version: 3, Monitors: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.File), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(m.File), ".watchdog-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if ce := f.Close(); err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), m.File)
}

func (m *Manager) commit(ctx context.Context) error {
	if m.Lbu != nil {
		if err := m.Lbu(ctx); err != nil {
			return fmt.Errorf("Saved in RAM but not on the boot USB; run doas lbu commit: %w", err)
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

func (m *Manager) find(id string) (Monitor, int) {
	for i, x := range m.monitors {
		if x.ID == id {
			return x, i
		}
	}
	return Monitor{}, -1
}

// current reports whether mon is still exactly the saved monitor (not edited, paused or deleted).
func (m *Manager) current(mon Monitor) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	x, i := m.find(mon.ID)
	return i >= 0 && reflect.DeepEqual(x, mon)
}

// ------------------------------------------------------------- snapshot ---

type Item struct {
	Monitor
	Summary   string    `json:"summary"`
	State     string    `json:"state"`
	Detail    string    `json:"detail"`
	Checked   int64     `json:"checked"`
	MS        float64   `json:"ms"`
	Since     int64     `json:"since"`
	Action    string    `json:"action"`
	Fails     int       `json:"fails"`
	HasSecret bool      `json:"has_secret"`
	Running   bool      `json:"running"`  // its workflow is running
	LastRun   *RunLog   `json:"last_run"` // without steps
	MountPath string    `json:"mount_path,omitempty"`
	Mounted   bool      `json:"mounted"`
	Uptime24  float64   `json:"uptime_24h"` // -1: no checks
	Uptime7   float64   `json:"uptime_7d"`
	AvgMS     float64   `json:"avg_ms"`
	Bar       []float64 `json:"bar"` // last 24 hours in half hours: share of good checks, -1 none
}

type Snapshot struct {
	Monitors []Item         `json:"monitors"`
	Events   []Event        `json:"events"`
	Counts   map[string]int `json:"counts"`
	Kinds    []string       `json:"kinds"`
}

// public removes secrets: the SMB password, webhook addresses (they hold tokens), email
// passwords and HTTP Authorization values. has_secret says one is saved; the webhook's
// host is shown in its place.
func public(mon Monitor) (Monitor, bool) {
	hasSecret := mon.Check.Secret != ""
	mon.Check.Secret = ""
	nodes := make([]Node, len(mon.Flow.Nodes))
	for i, n := range mon.Flow.Nodes {
		n.Targets = append([]Target{}, n.Targets...)
		n.Headers = append([]Header{}, n.Headers...)
		n.Days = append([]int{}, n.Days...)
		if n.Type == "webhook" {
			n.HasSecret, n.Host = n.URL != "", hostOf(n.URL)
			n.URL = ""
		}
		if n.Secret != "" {
			n.HasSecret, n.Secret = true, ""
		}
		if n.Check != nil {
			c := *n.Check
			if c.Secret != "" {
				n.HasSecret, c.Secret = true, ""
			}
			n.Check = &c
		}
		nodes[i] = n
	}
	mon.Flow.Nodes = nodes
	mon.Flow.Edges = append([]Edge{}, mon.Flow.Edges...)
	return mon, hasSecret
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().Unix()
	s := Snapshot{Monitors: []Item{}, Counts: map[string]int{"up": 0, "down": 0, "paused": 0, "pending": 0}, Kinds: Kinds}
	for _, mon := range m.monitors {
		pub, hasSecret := public(mon)
		it := Item{Monitor: pub, Summary: mon.Check.Summary(), HasSecret: hasSecret, State: "pending", Detail: "Waiting for the first check"}
		if runs := m.hist.Runs[mon.ID]; len(runs) > 0 {
			last := *runs[0]
			last.Steps = nil
			it.LastRun = &last
		}
		it.Running = m.runs[mon.ID] != nil
		if st := m.status[mon.ID]; st != nil && st.State != "" {
			it.State, it.Detail, it.Checked, it.MS, it.Since, it.Action, it.Fails = st.State, st.Detail, st.Checked, st.MS, st.Since, st.Action, st.Fails
		}
		if !mon.Enabled {
			it.State = "paused"
		}
		if mon.Check.Kind == "smb" && mon.Check.Mount {
			it.MountPath = filepath.Join(m.MountRoot, mon.ID)
			_, it.Mounted = mountAt(it.MountPath)
		}
		it.Uptime24, it.AvgMS = m.hist.uptime(mon.ID, now-86400)
		it.Uptime7, _ = m.hist.uptime(mon.ID, now-keepSec)
		for _, p := range m.hist.series(mon.ID, now, 86400, 1800) {
			it.Bar = append(it.Bar, p.Up)
		}
		s.Counts[it.State]++
		s.Monitors = append(s.Monitors, it)
	}
	s.Events = append([]Event{}, m.hist.Events[:min(len(m.hist.Events), 100)]...)
	return s
}

// History returns one monitor's chart for the last day (5-minute steps) or week (hourly).
func (m *Manager) History(id, span string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, i := m.find(id); i < 0 {
		return nil, errors.New("Unknown monitor.")
	}
	now := time.Now().Unix()
	length, step := int64(86400), int64(300)
	if span == "7d" {
		length, step = keepSec, 3600
	} else if span != "24h" {
		return nil, errors.New("Choose 24h or 7d.")
	}
	up, avg := m.hist.uptime(id, now-length)
	events := []Event{}
	for _, e := range m.hist.Events {
		if e.ID == id && e.At >= now-length && len(events) < 200 {
			events = append(events, e)
		}
	}
	runs := []RunLog{}
	for _, r := range m.hist.Runs[id] {
		c := *r
		c.Steps = append([]Step{}, r.Steps...)
		runs = append(runs, c)
	}
	return map[string]any{"points": m.hist.series(id, now, length, step), "step": step, "uptime": up, "avg_ms": avg, "events": events, "runs": runs}, nil
}

// ---------------------------------------------------------------- guards ---

// GuardedTarget reports whether a monitor (paused ones too) guards t: then only the
// Watchdog starts it, also after a reboot.
func (m *Manager) GuardedTarget(t Target) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mon := range m.monitors {
		for _, g := range mon.Flow.Guards() {
			if g.Key() == t.Key() {
				return true
			}
		}
	}
	return false
}

// ReadyTarget allows starting t only while every monitor guarding it is on, up and
// checked recently.
func (m *Manager) ReadyTarget(t Target) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().Unix()
	for _, mon := range m.monitors {
		for _, g := range mon.Flow.Guards() {
			if g.Key() != t.Key() {
				continue
			}
			st := m.status[mon.ID]
			if !mon.Enabled || st == nil || st.State != "up" || now-st.Checked > int64(mon.Interval+mon.Timeout+30) {
				return fmt.Errorf("Watchdog: %s is waiting for %q to be up. Open Watchdog to check it.", t.Label(), mon.Name)
			}
		}
	}
	return nil
}

// Guarded and Ready are the Docker project forms (Compose and disk moves use them).
func (m *Manager) Guarded(project, storage string) bool {
	return m.GuardedTarget(Target{Kind: "project", Name: project, Storage: storage})
}

func (m *Manager) Ready(project, storage string) error {
	return m.ReadyTarget(Target{Kind: "project", Name: project, Storage: storage})
}

func (m *Manager) VMReady(name string) error {
	return m.ReadyTarget(Target{Kind: "vm", Name: name})
}

func (m *Manager) ContainerReady(name string) error {
	return m.ReadyTarget(Target{Kind: "container", Name: name})
}

// ------------------------------------------------------------- editing ---

func (m *Manager) Save(ctx context.Context, mon Monitor, old string) error {
	m.op.Lock()
	defer m.op.Unlock()
	mon.Flow.Nodes = append([]Node{}, mon.Flow.Nodes...) // never change the caller's copy
	mon.Flow.Edges = append([]Edge{}, mon.Flow.Edges...)
	m.mu.Lock()
	list := append([]Monitor{}, m.monitors...)
	m.mu.Unlock()
	idx := -1
	for i, x := range list {
		if x.ID == old && old != "" {
			idx = i
		}
		if x.ID == mon.ID && x.ID != old {
			return errors.New("A monitor with this ID already exists.")
		}
	}
	if old != "" && (idx < 0 || mon.ID != old) {
		return errors.New("The ID of a monitor cannot change.")
	}
	var prev Monitor
	if idx >= 0 {
		prev = list[idx]
		if mon.Check.Secret == "" && sameSecretOwner(mon.Check, prev.Check) {
			mon.Check.Secret = prev.Check.Secret
		}
		// Blank secrets of nodes that had one keep it (has_secret still set by the page).
		for i := range mon.Flow.Nodes {
			if p, ok := prev.Flow.node(mon.Flow.Nodes[i].ID); ok && p.Type == mon.Flow.Nodes[i].Type {
				keepSecrets(&mon.Flow.Nodes[i], p)
			}
		}
		pc, nc := prev.Check, mon.Check
		if pc.Kind == "smb" && pc.Mount && (nc.Kind != "smb" || !nc.Mount || nc.Host != pc.Host || nc.Share != pc.Share || nc.UID != pc.UID ||
			nc.GID != pc.GID || nc.ReadOnly != pc.ReadOnly || nc.Username != pc.Username || nc.Domain != pc.Domain || nc.Secret != pc.Secret) {
			if _, ok := mountAt(filepath.Join(m.MountRoot, prev.ID)); ok {
				return errors.New("Unmount the share first (pause the monitor, then Unmount) before changing its connection or mount settings.")
			}
		}
	}
	mon.Defaults()
	if !mon.Check.usesSecret() {
		mon.Check.Secret = ""
	}
	for i, n := range mon.Flow.Nodes {
		if n.Type != "email" && n.Type != "http" {
			mon.Flow.Nodes[i].Secret = ""
		}
		if n.Type != "webhook" && n.Type != "http" {
			mon.Flow.Nodes[i].URL = ""
		}
		if n.Type != "check" {
			mon.Flow.Nodes[i].Check = nil
		} else if n.Check != nil && !n.Check.usesSecret() {
			c := *n.Check
			c.Secret = ""
			mon.Flow.Nodes[i].Check = &c
		}
	}
	if err := mon.Validate(); err != nil {
		return err
	}
	if idx < 0 && len(list) >= MaxMonitors {
		return fmt.Errorf("At most %d monitors.", MaxMonitors)
	}
	before, known := map[string]bool{}, map[string]bool{}
	for _, t := range prev.Flow.Guards() {
		before[t.Key()] = true
	}
	for _, n := range prev.Flow.Nodes {
		for _, t := range n.Targets {
			known[t.Key()] = true
		}
	}
	// Only new targets must exist: pausing or editing a monitor whose app was removed
	// meanwhile still works.
	var all []Target
	for _, n := range mon.Flow.Nodes {
		all = append(all, n.Targets...)
	}
	for _, t := range all {
		if m.TargetExists != nil && !known[t.Key()] {
			if err := m.TargetExists(t); err != nil {
				return fmt.Errorf("%s: %v", t.Label(), err)
			}
		}
	}
	for _, t := range mon.Flow.Guards() {
		if before[t.Key()] {
			continue
		}
		if m.Busy != nil && m.Busy() != "" {
			return errors.New("Wait for the running job (" + m.Busy() + ") before adding a guard.")
		}
		if m.TargetPrepare != nil {
			if err := m.TargetPrepare(ctx, t); err != nil {
				return fmt.Errorf("%s: %v", t.Label(), err)
			}
		}
	}
	if idx < 0 {
		list = append(list, mon)
	} else {
		list[idx] = mon
	}
	if err := m.persist(list); err != nil {
		return err
	}
	// Renaming, moving steps around or editing the workflow keeps the monitor's state, so a
	// monitor that is down does not run its failure branch again after each edit. A new
	// check, timing or pause starts over.
	sameCheck := idx >= 0 && reflect.DeepEqual(prev.Check, mon.Check) && prev.Enabled == mon.Enabled && prev.Interval == mon.Interval &&
		prev.Timeout == mon.Timeout && prev.FailAfter == mon.FailAfter && prev.RecoverAfter == mon.RecoverAfter
	m.mu.Lock()
	m.monitors = list
	if !sameCheck {
		delete(m.status, mon.ID)
	}
	if !sameCheck || !sameSteps(prev.Flow, mon.Flow) {
		for k := range m.limits {
			if strings.HasPrefix(k, mon.ID+"/") {
				delete(m.limits, k)
			}
		}
	}
	m.mu.Unlock()
	if !sameCheck || !sameSteps(prev.Flow, mon.Flow) {
		m.cancelRuns(mon.ID) // a run of the old workflow stops
	}
	m.signal()
	return m.commit(ctx)
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	list := append([]Monitor{}, m.monitors...)
	mon, i := m.find(id)
	m.mu.Unlock()
	if i < 0 {
		return errors.New("Unknown monitor.")
	}
	if mon.Check.Kind == "smb" {
		if _, ok := mountAt(filepath.Join(m.MountRoot, id)); ok {
			return errors.New("Pause this monitor and unmount its share before deleting it.")
		}
	}
	list = append(list[:i], list[i+1:]...)
	if err := m.persist(list); err != nil {
		return err
	}
	m.cancelRuns(id)
	m.mu.Lock()
	m.monitors = list
	delete(m.status, id)
	delete(m.hist.Buckets, id)
	delete(m.hist.Runs, id)
	m.dirty = true
	m.mu.Unlock()
	return m.commit(ctx)
}

func (m *Manager) CheckNow(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, i := m.find(id); i < 0 {
		return errors.New("Unknown monitor.")
	}
	if st := m.status[id]; st != nil {
		st.Checked = 0
	}
	m.signal()
	return nil
}

// TestResult is the outcome of trying a check from the editor.
type TestResult struct {
	OK     bool    `json:"ok"`
	Detail string  `json:"detail"`
	MS     float64 `json:"ms"`
}

// Test runs a check once without saving it (an SMB share is listed, never mounted). A
// blank password reuses the one saved for the same monitor.
func (m *Manager) Test(ctx context.Context, mon Monitor) (TestResult, error) {
	mon.Defaults()
	if mon.Check.Secret == "" && mon.Check.usesSecret() {
		m.mu.Lock()
		if prev, i := m.find(mon.ID); i >= 0 && sameSecretOwner(mon.Check, prev.Check) {
			mon.Check.Secret = prev.Check.Secret
		}
		m.mu.Unlock()
	}
	mon.Check.Mount = false
	if err := mon.Check.validate(); err != nil {
		return TestResult{}, err
	}
	if mon.Timeout < 1 || mon.Timeout > 60 {
		mon.Timeout = 10
	}
	c, cancel := context.WithTimeout(ctx, time.Duration(mon.Timeout)*time.Second)
	defer cancel()
	ms, detail, err := m.Probe(c, mon)
	if err != nil {
		return TestResult{OK: false, Detail: err.Error(), MS: ms}, nil
	}
	return TestResult{OK: true, Detail: detail, MS: ms}, nil
}

// Unmount releases an SMB monitor's share. Never forced: the monitor must be paused (so a
// check cannot mount it again) and the apps it guards stopped.
func (m *Manager) Unmount(ctx context.Context, id string) error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	mon, i := m.find(id)
	m.mu.Unlock()
	if i < 0 || mon.Check.Kind != "smb" || mon.Enabled {
		return errors.New("Pause the SMB monitor before unmounting.")
	}
	if m.Busy != nil && m.Busy() != "" {
		return errors.New("Wait for the current job.")
	}
	if m.TargetRunning != nil {
		for _, t := range mon.Flow.Guards() {
			if running, err := m.TargetRunning(ctx, t); err != nil || running {
				return errors.New("Wait for " + t.Label() + " to stop.")
			}
		}
	}
	path := filepath.Join(m.MountRoot, id)
	x, ok := mountAt(path)
	if !ok {
		return nil
	}
	if x.Type != "cifs" || !strings.EqualFold(x.Source, "//"+mon.Check.Host+"/"+mon.Check.Share) {
		return errors.New("Refusing to unmount an unexpected filesystem.")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := run(c, "/bin/umount", path); err != nil {
		return errors.New("Unmounting failed; stop everything else using the share and try again.")
	}
	return nil
}

// ----------------------------------------------------------------- loop ---

func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.root = ctx
	m.mu.Unlock()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	lastRAM, lastUSB := time.Now(), time.Now()
	for {
		m.start(ctx) // each monitor in its own goroutine: a slow check never delays the others
		if time.Since(lastRAM) >= time.Minute {
			m.saveHistory(m.HistoryFile)
			lastRAM = time.Now()
		}
		m.mu.Lock()
		changed := m.stateChanged
		m.mu.Unlock()
		if time.Since(lastUSB) >= 30*time.Minute || (changed && time.Since(lastUSB) >= 15*time.Second) {
			m.mu.Lock()
			m.stateChanged = false
			m.mu.Unlock()
			m.saveHistory(m.HistoryUSB)
			lastUSB = time.Now()
		}
		select {
		case <-ctx.Done():
			m.saveHistory(m.HistoryFile)
			m.saveHistory(m.HistoryUSB)
			return
		case <-t.C:
		case <-m.wake:
		}
	}
}

func (m *Manager) saveHistory(path string) {
	m.mu.Lock()
	ids := map[string]bool{}
	for _, mon := range m.monitors {
		ids[mon.ID] = true
	}
	m.hist.prune(time.Now().Unix(), ids)
	m.hist.Last = map[string]Last{}
	for id, st := range m.status {
		if ids[id] && (st.State == "up" || st.State == "down") {
			m.hist.Last[id] = Last{State: st.State, Since: st.Since}
		}
	}
	b, _ := json.Marshal(m.hist)
	m.mu.Unlock()
	h := newHistory()
	json.Unmarshal(b, h)
	if err := h.save(path); err != nil {
		log.Printf("watchdog: history not saved to %s: %v", path, err)
	}
}

func (m *Manager) start(ctx context.Context) *sync.WaitGroup {
	var wg sync.WaitGroup
	m.mu.Lock()
	list := append([]Monitor{}, m.monitors...)
	m.mu.Unlock()
	for _, mon := range list {
		if ctx.Err() != nil {
			break
		}
		m.mu.Lock()
		busy := m.inflight[mon.ID]
		m.inflight[mon.ID] = true
		m.mu.Unlock()
		if busy {
			continue
		}
		wg.Add(1)
		go func(mon Monitor) {
			defer wg.Done()
			defer func() { m.mu.Lock(); delete(m.inflight, mon.ID); m.mu.Unlock() }()
			m.reconcile(ctx, mon)
		}(mon)
	}
	return &wg
}

// checkAll checks every due monitor and waits (tests).
func (m *Manager) checkAll(ctx context.Context) { m.start(ctx).Wait() }

func (m *Manager) reconcile(ctx context.Context, mon Monitor) {
	m.mu.Lock()
	var checked int64
	if st := m.status[mon.ID]; st != nil {
		checked = st.Checked
	}
	m.mu.Unlock()
	now := time.Now().Unix()
	if !m.current(mon) || (checked > 0 && now-checked < int64(mon.Interval)) {
		return
	}
	var ms float64
	var detail string
	var err error
	if mon.Enabled {
		c, cancel := context.WithTimeout(ctx, time.Duration(mon.Timeout)*time.Second)
		ms, detail, err = m.Probe(c, mon)
		cancel()
	}
	// The check ran without the lock, so editing monitors never waits for a slow
	// dependency. Actions are serialized with edits; a result for a monitor changed
	// meanwhile is dropped.
	m.op.Lock()
	defer m.op.Unlock()
	if !m.current(mon) {
		return
	}
	now = time.Now().Unix()
	m.mu.Lock()
	st := m.status[mon.ID]
	if st == nil {
		st = &state{State: "pending", Since: now}
		m.status[mon.ID] = st
	}
	prev := st.State
	st.Checked = now
	switch {
	case !mon.Enabled:
		st.State, st.Detail, st.Fails, st.Oks, st.MS = "paused", "Paused", 0, 0, 0
	case err != nil:
		st.Fails++
		st.Oks = 0
		st.MS = ms
		st.Detail = err.Error()
		switch {
		case st.Fails >= mon.FailAfter, st.State == "down": // still down (e.g. known from before a restart)
			st.State = "down"
		case st.State == "up":
			st.Detail = fmt.Sprintf("Check failed (%d of %d before down): %s", st.Fails, mon.FailAfter, err)
		default:
			st.State = "pending"
		}
	default:
		st.Oks++
		st.Fails = 0
		st.MS = ms
		st.Detail = detail
		if st.State != "down" || st.Oks >= mon.RecoverAfter {
			st.State = "up"
		} else {
			st.Detail = fmt.Sprintf("Check passed (%d of %d before up): %s", st.Oks, mon.RecoverAfter, detail)
		}
	}
	if mon.Enabled {
		m.hist.add(mon.ID, now, err == nil, ms)
		m.dirty = true
	}
	changed := st.State != prev && !(prev == "pending" && st.State == "pending")
	prevSince := st.Since
	if changed {
		st.Since = now
	}
	cur := *st
	if changed {
		m.stateChanged = true
	}
	m.mu.Unlock()
	if changed && (cur.State == "down" || cur.State == "up" || cur.State == "paused") && !(prev == "pending" && cur.State == "up") {
		m.changed(mon, prev, cur, prevSince)
	}
	m.act(ctx, mon, cur)
}

func (m *Manager) event(mon Monitor, typ, text string) {
	m.mu.Lock()
	m.hist.event(Event{At: time.Now().Unix(), ID: mon.ID, Name: mon.Name, Type: typ, Text: text})
	m.dirty = true
	m.mu.Unlock()
	log.Printf("watchdog %s: %s: %s", mon.ID, typ, text)
}

func (m *Manager) setAction(mon Monitor, text string) {
	m.mu.Lock()
	if st := m.status[mon.ID]; st != nil {
		st.Action = text
	}
	m.mu.Unlock()
}

// changed logs a state change and runs the workflow's branch: failure when it went
// down, success when it came back. Pausing cancels a running workflow.
func (m *Manager) changed(mon Monitor, prev string, cur state, prevSince int64) {
	text := map[string]string{"down": "Down: ", "up": "Up again: ", "paused": "Paused"}[cur.State]
	if cur.State != "paused" {
		text += cur.Detail
	}
	m.event(mon, cur.State, text)
	switch {
	case cur.State == "paused":
		m.cancelRuns(mon.ID)
	case cur.State == "down":
		m.startRun(mon, "down", false, prevSince)
	case cur.State == "up" && prev == "down":
		m.startRun(mon, "up", false, prevSince)
	}
}

// act keeps guarded targets in line with the state and restarts targets when down.
func (m *Manager) act(ctx context.Context, mon Monitor, cur state) {
	var notes []string
	if guards := mon.Flow.Guards(); len(guards) > 0 && m.TargetRunning != nil {
		for _, t := range guards {
			running, err := m.TargetRunning(ctx, t)
			if err != nil {
				notes = append(notes, t.Label()+": cannot tell if it runs ("+err.Error()+")")
				continue
			}
			switch {
			case cur.State == "up" && !running:
				if m.Busy != nil && m.Busy() != "" {
					notes = append(notes, t.Label()+": waiting for "+m.Busy())
					continue
				}
				if err := m.TargetStart(ctx, t); err != nil {
					notes = append(notes, t.Label()+": start failed, will retry ("+err.Error()+")")
					continue
				}
				m.event(mon, "action", "Started "+t.Label())
				notes = append(notes, "Started "+t.Label())
			case (cur.State == "down" || cur.State == "paused") && running:
				if m.StopBlocked != nil && m.StopBlocked() != "" {
					notes = append(notes, t.Label()+": waiting for "+m.StopBlocked())
					continue
				}
				if err := m.TargetStop(ctx, t); err != nil {
					notes = append(notes, t.Label()+": stop failed, will retry ("+err.Error()+")")
					continue
				}
				m.event(mon, "action", "Stopped "+t.Label())
				notes = append(notes, "Stopped "+t.Label())
			case running:
				notes = append(notes, t.Label()+" running")
			default:
				notes = append(notes, t.Label()+" stopped")
			}
		}
	}
	m.setAction(mon, strings.Join(notes, " · "))
}

// --------------------------------------------------------------- webhook ---

func send(ctx context.Context, w Webhook, title, body string, bad bool) error {
	host, _ := os.Hostname()
	var payload []byte
	headers := map[string]string{"Content-Type": "application/json"}
	switch w.Kind {
	case "ntfy":
		payload = []byte(body)
		headers = map[string]string{"Content-Type": "text/plain; charset=utf-8", "Title": title + " (" + host + ")",
			"Priority": map[bool]string{true: "high", false: "default"}[bad], "Tags": map[bool]string{true: "warning", false: "white_check_mark"}[bad]}
	case "discord":
		payload, _ = json.Marshal(map[string]string{"content": "**" + title + "** (" + host + ")\n" + body})
	case "gotify":
		payload, _ = json.Marshal(map[string]any{"title": title + " (" + host + ")", "message": body, "priority": map[bool]int{true: 8, false: 4}[bad]})
	case "slack":
		payload, _ = json.Marshal(map[string]string{"text": "*" + title + "* (" + host + ")\n" + body})
	case "telegram":
		// https://api.telegram.org/bot<token>/sendMessage?chat_id=<id>: the chat goes in the
		// body too, which Telegram reads in any case.
		msg := map[string]string{"text": title + " (" + host + ")\n" + body}
		if u, err := url.Parse(w.URL); err == nil && u.Query().Get("chat_id") != "" {
			msg["chat_id"] = u.Query().Get("chat_id")
		}
		payload, _ = json.Marshal(msg)
	default:
		payload, _ = json.Marshal(map[string]any{"title": title, "message": body, "down": bad, "server": host, "time": time.Now().UTC().Format(time.RFC3339)})
	}
	req, err := http.NewRequestWithContext(ctx, "POST", w.URL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "Valkyrie-Watchdog/1")
	private := []string{}
	for k := range headers {
		private = append(private, k)
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: redirectPolicy(true, private)}).Do(req)
	if err != nil {
		return errors.New("no answer from " + req.URL.Host)
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s answered %d", req.URL.Host, res.StatusCode)
	}
	return nil
}

// sameSteps reports whether two workflows do the same (only positions or names differ).
func sameSteps(a, b Flow) bool {
	strip := func(f Flow) Flow {
		c := Flow{Edges: f.Edges, Nodes: make([]Node, len(f.Nodes))}
		for i, n := range f.Nodes {
			n.X, n.Y, n.Label = 0, 0, ""
			c.Nodes[i] = n
		}
		return c
	}
	return reflect.DeepEqual(strip(a), strip(b))
}
