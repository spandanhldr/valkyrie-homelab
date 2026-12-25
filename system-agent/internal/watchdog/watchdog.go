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

	mu       sync.Mutex
	op       sync.Mutex // configuration edits, mounts and actions, one at a time
	monitors []Monitor
	status   map[string]*state
	hist     *history
	dirty    bool
	wake     chan struct{}
	inflight map[string]bool
}

type state struct {
	State       string // pending, up, down, paused
	Detail      string
	Checked     int64
	MS          float64
	Since       int64
	Fails, Oks  int
	Action      string
	Restarts    []int64
	LastRestart int64
	GaveUp      bool
}

func New() *Manager {
	m := &Manager{File: "/etc/valkyrie-agent/watchdog.json", HistoryFile: "/var/lib/valkyrie-agent/watchdog-history.json.gz",
		HistoryUSB: "/media/usb/valkyrie-agent/watchdog-history.json.gz", MountRoot: MountRoot,
		status: map[string]*state{}, hist: newHistory(), wake: make(chan struct{}, 1), inflight: map[string]bool{}}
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
		log.Printf("watchdog: %d rule(s) converted to monitors", len(list))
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
	m.mu.Unlock()
	return nil
}

func (m *Manager) persist(list []Monitor) error {
	b, err := json.MarshalIndent(file{Version: 2, Monitors: list}, "", "  ")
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
	Summary     string    `json:"summary"`
	State       string    `json:"state"`
	Detail      string    `json:"detail"`
	Checked     int64     `json:"checked"`
	MS          float64   `json:"ms"`
	Since       int64     `json:"since"`
	Action      string    `json:"action"`
	Fails       int       `json:"fails"`
	HasSecret   bool      `json:"has_secret"`
	HasWebhook  bool      `json:"has_webhook"`
	WebhookHost string    `json:"webhook_host,omitempty"`
	MountPath   string    `json:"mount_path,omitempty"`
	Mounted     bool      `json:"mounted"`
	Uptime24    float64   `json:"uptime_24h"` // -1: no checks
	Uptime7     float64   `json:"uptime_7d"`
	AvgMS       float64   `json:"avg_ms"`
	Bar         []float64 `json:"bar"` // last 24 hours in half hours: share of good checks, -1 none
}

type Snapshot struct {
	Monitors []Item         `json:"monitors"`
	Events   []Event        `json:"events"`
	Counts   map[string]int `json:"counts"`
	Kinds    []string       `json:"kinds"`
}

func public(mon Monitor) (Monitor, bool, bool, string) {
	hasSecret, hasHook, host := mon.Check.Secret != "", mon.Webhook.URL != "", ""
	if u, err := url.Parse(mon.Webhook.URL); err == nil {
		host = u.Host
	}
	mon.Check.Secret, mon.Webhook.URL = "", ""
	mon.Guard = append([]Target{}, mon.Guard...)
	mon.Restart = append([]Target{}, mon.Restart...)
	return mon, hasSecret, hasHook, host
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().Unix()
	s := Snapshot{Monitors: []Item{}, Counts: map[string]int{"up": 0, "down": 0, "paused": 0, "pending": 0}, Kinds: Kinds}
	for _, mon := range m.monitors {
		pub, hasSecret, hasHook, host := public(mon)
		it := Item{Monitor: pub, Summary: mon.Check.Summary(), HasSecret: hasSecret, HasWebhook: hasHook, WebhookHost: host, State: "pending",
			Detail: "Waiting for the first check"}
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
	return map[string]any{"points": m.hist.series(id, now, length, step), "step": step, "uptime": up, "avg_ms": avg, "events": events}, nil
}

// ---------------------------------------------------------------- guards ---

// GuardedTarget reports whether a monitor (paused ones too) guards t: then only the
// Watchdog starts it, also after a reboot.
func (m *Manager) GuardedTarget(t Target) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mon := range m.monitors {
		for _, g := range mon.Guard {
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
		for _, g := range mon.Guard {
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
	mon.Defaults()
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
		if mon.Check.Kind == "smb" && prev.Check.Kind == "smb" && mon.Check.Secret == "" {
			mon.Check.Secret = prev.Check.Secret
		}
		if mon.Webhook.Kind != "" && mon.Webhook.URL == "" {
			mon.Webhook.URL = prev.Webhook.URL
		}
		pc, nc := prev.Check, mon.Check
		if pc.Kind == "smb" && pc.Mount && (nc.Kind != "smb" || !nc.Mount || nc.Host != pc.Host || nc.Share != pc.Share || nc.UID != pc.UID ||
			nc.GID != pc.GID || nc.ReadOnly != pc.ReadOnly || nc.Username != pc.Username || nc.Domain != pc.Domain || nc.Secret != pc.Secret) {
			if _, ok := mountAt(filepath.Join(m.MountRoot, prev.ID)); ok {
				return errors.New("Unmount the share first (pause the monitor, then Unmount) before changing its connection or mount settings.")
			}
		}
	}
	if mon.Check.Kind != "smb" {
		mon.Check.Secret = ""
	}
	if mon.Webhook.Kind == "" {
		mon.Webhook.URL = ""
	}
	if err := mon.Validate(); err != nil {
		return err
	}
	if idx < 0 && len(list) >= MaxMonitors {
		return fmt.Errorf("At most %d monitors.", MaxMonitors)
	}
	before, known := map[string]bool{}, map[string]bool{}
	for _, t := range prev.Guard {
		before[t.Key()], known[t.Key()] = true, true
	}
	for _, t := range prev.Restart {
		known[t.Key()] = true
	}
	// Only new targets must exist: pausing or editing a monitor whose app was removed
	// meanwhile still works.
	for _, t := range append(append([]Target{}, mon.Guard...), mon.Restart...) {
		if m.TargetExists != nil && !known[t.Key()] {
			if err := m.TargetExists(t); err != nil {
				return fmt.Errorf("%s: %v", t.Label(), err)
			}
		}
	}
	for _, t := range mon.Guard {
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
	m.mu.Lock()
	m.monitors = list
	delete(m.status, mon.ID)
	m.mu.Unlock()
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
	m.mu.Lock()
	m.monitors = list
	delete(m.status, id)
	delete(m.hist.Buckets, id)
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
	if mon.Check.Kind == "smb" && mon.Check.Secret == "" {
		m.mu.Lock()
		if prev, i := m.find(mon.ID); i >= 0 && prev.Check.Kind == "smb" {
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
		for _, t := range mon.Guard {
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
	t := time.NewTicker(time.Second)
	defer t.Stop()
	lastRAM, lastUSB := time.Now(), time.Now()
	for {
		m.start(ctx) // each monitor in its own goroutine: a slow check never delays the others
		if time.Since(lastRAM) >= time.Minute {
			m.saveHistory(m.HistoryFile)
			lastRAM = time.Now()
		}
		if time.Since(lastUSB) >= 30*time.Minute {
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
		if st.Fails >= mon.FailAfter {
			st.State = "down"
		} else if st.State == "up" {
			st.Detail = fmt.Sprintf("Check failed (%d of %d before down): %s", st.Fails, mon.FailAfter, err)
		} else {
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
	if changed {
		st.Since = now
		if st.State == "up" {
			st.GaveUp = false
		}
	}
	cur := *st
	m.mu.Unlock()
	if changed && (cur.State == "down" || cur.State == "up" || cur.State == "paused") && !(prev == "pending" && cur.State == "up") {
		m.changed(mon, prev, cur)
	}
	m.act(ctx, mon, cur, changed)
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

// changed reports a state change: the activity log, the bell and the webhook.
func (m *Manager) changed(mon Monitor, prev string, cur state) {
	text := map[string]string{"down": "Down: ", "up": "Up again: ", "paused": "Paused"}[cur.State]
	if cur.State != "paused" {
		text += cur.Detail
	}
	m.event(mon, cur.State, text)
	if cur.State == "paused" || prev == "paused" && cur.State == "up" {
		return
	}
	title := mon.Name + " is " + strings.ToUpper(cur.State)
	if mon.Notify && m.Notify != nil {
		level := "warn"
		if cur.State == "up" {
			level = "ok"
		}
		m.Notify(level, "watchdog-"+mon.ID, title, cur.Detail)
	}
	m.hook(mon, title, cur.Detail, cur.State == "down")
}

func (m *Manager) hook(mon Monitor, title, body string, bad bool) {
	if mon.Webhook.Kind == "" || mon.Webhook.URL == "" || m.Send == nil {
		return
	}
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := m.Send(c, mon.Webhook, title, body, bad); err != nil {
			m.event(mon, "error", "Webhook failed: "+err.Error())
		}
	}()
}

// act keeps guarded targets in line with the state and restarts targets when down.
func (m *Manager) act(ctx context.Context, mon Monitor, cur state, changed bool) {
	var notes []string
	if len(mon.Guard) > 0 && m.TargetRunning != nil {
		for _, t := range mon.Guard {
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
	if cur.State == "down" && len(mon.Restart) > 0 && m.TargetRestart != nil {
		now := time.Now().Unix()
		every := int64(max(60, mon.Interval*mon.FailAfter))
		m.mu.Lock()
		st := m.status[mon.ID]
		recent := st.Restarts[:0]
		for _, t := range st.Restarts {
			if now-t < 3600 {
				recent = append(recent, t)
			}
		}
		st.Restarts = recent
		due := changed || now-st.LastRestart >= every
		allowed := len(st.Restarts) < mon.RestartLimit
		gaveUp := st.GaveUp
		if due && allowed {
			st.Restarts = append(st.Restarts, now)
			st.LastRestart = now
		}
		if due && !allowed {
			st.GaveUp = true
		}
		m.mu.Unlock()
		switch {
		case due && allowed:
			for _, t := range mon.Restart {
				if m.StopBlocked != nil && m.StopBlocked() != "" {
					notes = append(notes, t.Label()+": waiting for "+m.StopBlocked())
					continue
				}
				if err := m.TargetRestart(ctx, t); err != nil {
					m.event(mon, "error", "Restarting "+t.Label()+" failed: "+err.Error())
					notes = append(notes, "Restart of "+t.Label()+" failed")
					continue
				}
				m.event(mon, "action", "Restarted "+t.Label())
				notes = append(notes, "Restarted "+t.Label())
			}
		case due && !gaveUp:
			text := fmt.Sprintf("Gave up: restarted %d times in the last hour and it is still down", mon.RestartLimit)
			m.event(mon, "error", text)
			if mon.Notify && m.Notify != nil {
				m.Notify("error", "watchdog-"+mon.ID+"-gave-up", mon.Name+": restarts did not help", text)
			}
			m.hook(mon, mon.Name+": restarts did not help", text, true)
			notes = append(notes, "Gave up restarting for this hour")
		case !allowed:
			notes = append(notes, "Gave up restarting for this hour")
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
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return errors.New("no answer from " + req.URL.Host)
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s answered %d", req.URL.Host, res.StatusCode)
	}
	return nil
}

// Notification test from the editor: sends a test message to the webhook.
func (m *Manager) TestWebhook(ctx context.Context, id string, w Webhook) error {
	if w.URL == "" {
		m.mu.Lock()
		if prev, i := m.find(id); i >= 0 && prev.Webhook.Kind != "" {
			w.URL = prev.Webhook.URL
		}
		m.mu.Unlock()
	}
	probe := Monitor{ID: "test", Name: "Test", Interval: 30, Timeout: 10, FailAfter: 1, RecoverAfter: 1, RestartLimit: 1, Webhook: w,
		Check: Check{Kind: "ping", Host: "127.0.0.1"}}
	if err := probe.Validate(); err != nil {
		return err
	}
	if w.Kind == "" {
		return errors.New("Choose a webhook service.")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return m.Send(c, w, "Valkyrie test message", "If you can read this, the Watchdog's webhook works.", false)
}
