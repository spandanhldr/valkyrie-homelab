// Package updates keeps Alpine's packages up to date: it checks what can be upgraded,
// marks security fixes using Alpine's security database (secdb), installs either the
// security fixes or every update, saves the result to the boot USB and reboots when asked
// to, by hand or on a schedule.
//
// Diskless Alpine runs from RAM: packages are installed again from the package cache on
// the USB at every boot. apk upgrade writes the new packages to that cache, "apk cache
// clean" removes the old ones, and lbu commit saves the package list, so an update
// survives a reboot. The kernel comes from the boot USB and is never upgraded here
// (update-kernel is a separate, deliberate step).
package updates

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Package struct {
	Name     string   `json:"name"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Origin   string   `json:"origin"`
	Security bool     `json:"security"`
	CVEs     []string `json:"cves,omitempty"`
	Kernel   bool     `json:"kernel,omitempty"` // from the boot USB: not upgraded here
}

type Run struct {
	Start    int64  `json:"start"`
	End      int64  `json:"end"`
	Mode     string `json:"mode"`    // security, full
	Trigger  string `json:"trigger"` // manual, schedule
	Packages int    `json:"packages"`
	Names    string `json:"names"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
	Reboot   bool   `json:"reboot"` // a reboot followed (or was requested)
}

// Schedule is a time of day on chosen days, in the server's time zone.
type Schedule struct {
	Freq     string `json:"freq"`      // daily, weekly, monthly
	Days     []int  `json:"days"`      // weekly: 0 = Sunday … 6 = Saturday
	MonthDay int    `json:"month_day"` // monthly: 1–28
	Time     string `json:"time"`      // HH:MM
}

type Settings struct {
	Check       bool     `json:"check"`        // look for updates once a day and notify
	Auto        bool     `json:"auto"`         // install updates on the schedule
	AutoMode    string   `json:"auto_mode"`    // security, full
	AutoAt      Schedule `json:"auto_at"`      //
	RebootAfter bool     `json:"reboot_after"` // reboot as soon as updates are installed
	RebootMode  string   `json:"reboot_mode"`  // without RebootAfter: schedule, never
	RebootAt    Schedule `json:"reboot_at"`    // only reboots when an update is waiting for it
}

func DefaultSettings() Settings {
	return Settings{Check: true, AutoMode: "security", AutoAt: Schedule{Freq: "weekly", Days: []int{0}, MonthDay: 1, Time: "03:30"},
		RebootAfter: true, RebootMode: "schedule", RebootAt: Schedule{Freq: "daily", MonthDay: 1, Time: "04:30"}}
}

type saved struct {
	Checked       int64     `json:"checked"`
	Packages      []Package `json:"packages"`
	SecdbOK       bool      `json:"secdb_ok"`
	History       []Run     `json:"history"`
	RebootPending int64     `json:"reboot_pending"` // when updates started waiting for a reboot
	RebootWhy     string    `json:"reboot_why"`
	LastAuto      int64     `json:"last_auto"`
	LastReboot    int64     `json:"last_reboot"`
	LastCheck     int64     `json:"last_check"`
	Notified      string    `json:"notified"` // summary of the last "updates available" note
}

type Manager struct {
	Dir       string // settings and history (/etc/valkyrie-agent: saved by lbu)
	Release   string // /etc/alpine-release
	Secdb     string // https://secdb.alpinelinux.org
	Installed string // apk's database of installed packages
	Command   func(ctx context.Context, name string, args ...string) *exec.Cmd
	Fetch     func(ctx context.Context, url string) ([]byte, error)
	Lbu       func(ctx context.Context) error
	Reboot    func(ctx context.Context) error
	Notify    func(level, key, title, body string)
	Busy      func() string // work that must not be interrupted by a reboot
	Now       func() time.Time
	BootAt    func() time.Time

	mu       sync.Mutex
	settings Settings
	st       saved
	running  bool
	phase    string
	out      bytes.Buffer
	started  time.Time
}

func New() *Manager {
	m := &Manager{Dir: "/etc/valkyrie-agent", Release: "/etc/alpine-release", Secdb: "https://secdb.alpinelinux.org",
		Installed: "/lib/apk/db/installed", Now: time.Now, BootAt: bootTime}
	m.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
		return cmd
	}
	m.Fetch = fetch
	return m
}

// Load reads the settings and history. A reboot since updates were installed clears the
// "reboot needed" flag and is noted.
func (m *Manager) Load() {
	m.mu.Lock()
	restarted := ""
	defer func() {
		m.mu.Unlock()
		if restarted != "" && m.Notify != nil {
			m.Notify("ok", "updates-reboot", "Restarted with the new updates", restarted)
		}
	}()
	m.settings = DefaultSettings()
	if b, err := os.ReadFile(filepath.Join(m.Dir, "updates.json")); err == nil {
		s := DefaultSettings()
		if json.Unmarshal(b, &s) == nil && checkSettings(&s) == nil {
			m.settings = s
		}
	}
	if b, err := os.ReadFile(filepath.Join(m.Dir, "updates-state.json")); err == nil {
		json.Unmarshal(b, &m.st)
	}
	m.started = m.Now()
	if m.st.RebootPending > 0 && m.BootAt().Unix() > m.st.RebootPending {
		restarted = m.st.RebootWhy
		if restarted == "" {
			restarted = "The updates are now in use."
		}
		m.st.RebootPending, m.st.RebootWhy = 0, ""
		m.saveLocked()
	}
}

// ------------------------------------------------------------------ status ---

type Status struct {
	Alpine        string    `json:"alpine"`
	Checked       int64     `json:"checked"`
	Packages      []Package `json:"packages"`
	Security      int       `json:"security"`
	SecdbOK       bool      `json:"secdb_ok"`
	Running       bool      `json:"running"`
	Phase         string    `json:"phase"`
	Output        string    `json:"output"`
	RebootPending bool      `json:"reboot_pending"`
	RebootWhy     string    `json:"reboot_why"`
	History       []Run     `json:"history"`
	Settings      Settings  `json:"settings"`
	NextAuto      int64     `json:"next_auto"`
	NextReboot    int64     `json:"next_reboot"`
	TimeZone      string    `json:"time_zone"`
	Now           int64     `json:"now"`
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	s := Status{Alpine: m.alpine(), Checked: m.st.Checked, Packages: m.st.Packages, SecdbOK: m.st.SecdbOK, Running: m.running,
		Phase: m.phase, Output: m.out.String(), RebootPending: m.st.RebootPending > 0, RebootWhy: m.st.RebootWhy,
		History: m.st.History, Settings: m.settings, Now: now.Unix()}
	if s.Packages == nil {
		s.Packages = []Package{}
	}
	if s.History == nil {
		s.History = []Run{}
	}
	for _, p := range s.Packages {
		if p.Security && !p.Kernel {
			s.Security++
		}
	}
	if m.settings.Auto {
		s.NextAuto = Next(m.settings.AutoAt, now).Unix()
	}
	if !m.settings.RebootAfter && m.settings.RebootMode == "schedule" {
		s.NextReboot = Next(m.settings.RebootAt, now).Unix()
	}
	name, off := now.Zone()
	s.TimeZone = fmt.Sprintf("%s (UTC%+03d:%02d)", zoneName(name), off/3600, abs(off%3600)/60)
	return s
}

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}

// zoneName names the zone the schedules use: TZ when set (Go uses it), else /etc/localtime.
func zoneName(short string) string {
	if time.Local.String() != "Local" {
		return time.Local.String()
	}
	if t, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(t, "zoneinfo/"); i >= 0 {
			return t[i+len("zoneinfo/"):]
		}
	}
	return short
}

func (m *Manager) alpine() string {
	b, _ := os.ReadFile(m.Release)
	return strings.TrimSpace(string(b))
}

// branch is the repository branch of this Alpine, e.g. v3.25 (edge for development).
func (m *Manager) branch() string {
	v := m.alpine()
	if p := strings.SplitN(v, ".", 3); len(p) >= 2 && !strings.Contains(v, "_") {
		return "v" + p[0] + "." + p[1]
	}
	return "edge"
}

// ---------------------------------------------------------------- settings ---

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func checkSchedule(s *Schedule) error {
	switch s.Freq {
	case "daily":
	case "weekly":
		if len(s.Days) == 0 || len(s.Days) > 7 {
			return errors.New("Choose at least one day of the week.")
		}
		seen := map[int]bool{}
		for _, d := range s.Days {
			if d < 0 || d > 6 || seen[d] {
				return errors.New("Invalid day of the week.")
			}
			seen[d] = true
		}
		sort.Ints(s.Days)
	case "monthly":
		if s.MonthDay < 1 || s.MonthDay > 28 {
			return errors.New("Choose a day of the month from 1 to 28.")
		}
	default:
		return errors.New("Choose daily, weekly or monthly.")
	}
	if !hhmm.MatchString(s.Time) {
		return errors.New("Enter the time as HH:MM (24-hour).")
	}
	if s.Days == nil {
		s.Days = []int{}
	}
	return nil
}

func checkSettings(s *Settings) error {
	if s.AutoMode != "security" && s.AutoMode != "full" {
		return errors.New("Choose security updates or all updates.")
	}
	if s.RebootMode != "schedule" && s.RebootMode != "never" {
		return errors.New("Choose when to reboot.")
	}
	if err := checkSchedule(&s.AutoAt); err != nil {
		return fmt.Errorf("Update schedule: %w", err)
	}
	if err := checkSchedule(&s.RebootAt); err != nil {
		return fmt.Errorf("Reboot schedule: %w", err)
	}
	return nil
}

// SetSettings saves the settings and the system configuration (lbu), so a reboot keeps them.
func (m *Manager) SetSettings(ctx context.Context, s Settings) error {
	if err := checkSettings(&s); err != nil {
		return err
	}
	m.mu.Lock()
	old := m.settings
	m.settings = s
	now := m.Now().Unix()
	// A schedule takes effect from now on: a time that already passed today is not caught up.
	if !old.Auto || old.AutoAt.Time != s.AutoAt.Time || old.AutoAt.Freq != s.AutoAt.Freq {
		m.st.LastAuto = now
	}
	if old.RebootAt.Time != s.RebootAt.Time || old.RebootAt.Freq != s.RebootAt.Freq {
		m.st.LastReboot = now
	}
	err := m.writeJSON("updates.json", m.settings)
	m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	return m.commit(ctx)
}

func (m *Manager) commit(ctx context.Context) error {
	if m.Lbu == nil {
		return nil
	}
	if err := m.Lbu(ctx); err != nil {
		return fmt.Errorf("Saved in RAM, but lbu commit failed (run doas lbu commit): %v", err)
	}
	return nil
}

func (m *Manager) writeJSON(name string, v any) error {
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	p := filepath.Join(m.Dir, name)
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		os.Remove(p + ".tmp")
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (m *Manager) saveLocked() {
	if len(m.st.History) > 50 {
		m.st.History = m.st.History[len(m.st.History)-50:]
	}
	if err := m.writeJSON("updates-state.json", m.st); err != nil {
		log.Printf("Updates: state not saved: %v", err)
	}
}

// -------------------------------------------------------------- schedules ---

// occurrence reports whether day d (at midnight) is one of the schedule's days.
func (s Schedule) on(d time.Time) bool {
	switch s.Freq {
	case "daily":
		return true
	case "weekly":
		for _, w := range s.Days {
			if int(d.Weekday()) == w {
				return true
			}
		}
	case "monthly":
		return d.Day() == s.MonthDay
	}
	return false
}

func (s Schedule) at(d time.Time) time.Time {
	var h, mi int
	fmt.Sscanf(s.Time, "%d:%d", &h, &mi)
	return time.Date(d.Year(), d.Month(), d.Day(), h, mi, 0, 0, d.Location())
}

// Next is the first scheduled time after now.
func Next(s Schedule, now time.Time) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for i := 0; i < 62; i++ {
		d := day.AddDate(0, 0, i)
		if t := s.at(d); s.on(d) && t.After(now) {
			return t
		}
	}
	return time.Time{}
}

// Prev is the last scheduled time at or before now.
func Prev(s Schedule, now time.Time) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for i := 0; i < 62; i++ {
		d := day.AddDate(0, 0, -i)
		if t := s.at(d); s.on(d) && !t.After(now) {
			return t
		}
	}
	return time.Time{}
}

// due reports a scheduled time that passed since last, at most an hour ago: a server
// that was off at that time does not update or reboot right after it starts again.
func due(s Schedule, now time.Time, last int64) bool {
	p := Prev(s, now)
	return !p.IsZero() && p.Unix() > last && now.Sub(p) < time.Hour
}

// Run checks the schedules every 30 seconds until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick(ctx)
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	now := m.Now()
	m.mu.Lock()
	s, st, running, up := m.settings, m.st, m.running, now.Sub(m.started)
	m.mu.Unlock()
	if running {
		return
	}
	if s.Auto && due(s.AutoAt, now, st.LastAuto) {
		m.mu.Lock()
		m.st.LastAuto = now.Unix()
		m.saveLocked()
		m.mu.Unlock()
		if err := m.Apply(ctx, s.AutoMode, s.RebootAfter, "schedule"); err != nil {
			m.note("error", "updates-run", "Scheduled update did not start", err.Error())
		}
		return
	}
	if !s.RebootAfter && s.RebootMode == "schedule" && st.RebootPending > 0 && due(s.RebootAt, now, st.LastReboot) {
		m.mu.Lock()
		m.st.LastReboot = now.Unix()
		m.saveLocked()
		m.mu.Unlock()
		m.reboot(ctx, "Scheduled reboot to finish the updates")
		return
	}
	// The daily check: 10 minutes after start, then every 24 hours.
	if s.Check && up > 10*time.Minute && now.Unix()-st.LastCheck > 24*3600 {
		m.mu.Lock()
		m.st.LastCheck = now.Unix()
		m.mu.Unlock()
		m.StartCheck(ctx, true)
	}
}

// ------------------------------------------------------------------ checking ---

// StartCheck looks for updates in the background. With notify, new findings are announced.
func (m *Manager) StartCheck(ctx context.Context, notify bool) error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return errors.New("Updates are being checked or installed.")
	}
	m.running, m.phase = true, "Checking for updates"
	m.out.Reset()
	m.mu.Unlock()
	go func() {
		defer m.done()
		pkgs, secOK, err := m.check(ctx)
		m.mu.Lock()
		m.phase = ""
		m.st.LastCheck = m.Now().Unix()
		if err != nil {
			m.phase = "Check failed: " + err.Error()
			m.saveLocked()
			m.mu.Unlock()
			if notify {
				m.note("warn", "updates-check", "Could not check for updates", err.Error())
			}
			return
		}
		m.st.Checked, m.st.Packages, m.st.SecdbOK = m.Now().Unix(), pkgs, secOK
		sec, n := 0, 0
		for _, p := range pkgs {
			if !p.Kernel {
				n++
				if p.Security {
					sec++
				}
			}
		}
		summary := fmt.Sprintf("%d/%d", n, sec)
		announce := notify && n > 0 && summary != m.st.Notified
		if announce || n == 0 {
			m.st.Notified = summary
		}
		m.saveLocked()
		m.mu.Unlock()
		if announce {
			level, title := "info", fmt.Sprintf("%d update%s available", n, plural(n))
			if sec > 0 {
				level, title = "warn", fmt.Sprintf("%d update%s available, %d with security fixes", n, plural(n), sec)
			}
			m.note(level, "updates-available", title, "Install them on the Updates page, or let the schedule do it.")
		}
	}()
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

var upgradeLine = regexp.MustCompile(`^\(\d+/\d+\)\s+(Upgrading|Downgrading|Replacing)\s+(\S+)\s+\((\S+)\s+->\s+(\S+)\)`)

var kernelPkg = regexp.MustCompile(`^linux-(lts|virt|edge|stable|rpi\d*|starfive|asahi)$`)

func (m *Manager) check(ctx context.Context) ([]Package, bool, error) {
	m.setPhase("Downloading the package index")
	if out, err := m.run(ctx, 5*time.Minute, "apk", "update", "--no-progress"); err != nil {
		return nil, false, fmt.Errorf("apk update failed: %s", lastLine(out, err))
	}
	m.setPhase("Looking for updates")
	out, err := m.run(ctx, 5*time.Minute, "apk", "upgrade", "--simulate", "--no-progress")
	if err != nil {
		return nil, false, fmt.Errorf("apk upgrade --simulate failed: %s", lastLine(out, err))
	}
	pkgs := []Package{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if mt := upgradeLine.FindStringSubmatch(strings.TrimSpace(sc.Text())); mt != nil && mt[1] == "Upgrading" {
			pkgs = append(pkgs, Package{Name: mt[2], From: mt[3], To: mt[4], Kernel: kernelPkg.MatchString(mt[2])})
		}
	}
	origins := installedOrigins(m.Installed)
	for i := range pkgs {
		pkgs[i].Origin = origins[pkgs[i].Name]
		if pkgs[i].Origin == "" {
			pkgs[i].Origin = pkgs[i].Name
		}
	}
	m.setPhase("Checking Alpine's security database")
	fixes, secErr := m.secfixes(ctx)
	if secErr != nil {
		log.Printf("Updates: security database: %v", secErr)
	}
	for i := range pkgs {
		p := &pkgs[i]
		for ver, cves := range fixes[p.Origin] {
			if ver == "0" {
				continue
			}
			if m.vcmp(ctx, p.From, ver) < 0 && m.vcmp(ctx, ver, p.To) <= 0 {
				p.Security = true
				p.CVEs = append(p.CVEs, cves...)
			}
		}
		sort.Strings(p.CVEs)
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].Security != pkgs[j].Security {
			return pkgs[i].Security
		}
		return pkgs[i].Name < pkgs[j].Name
	})
	return pkgs, secErr == nil, nil
}

// installedOrigins maps installed package names to their source package (secdb's names).
func installedOrigins(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	name := ""
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "P:"):
			name = l[2:]
		case strings.HasPrefix(l, "o:") && name != "":
			out[name] = l[2:]
		case l == "":
			name = ""
		}
	}
	return out
}

type secdb struct {
	Packages []struct {
		Pkg struct {
			Name     string              `json:"name"`
			Secfixes map[string][]string `json:"secfixes"`
		} `json:"pkg"`
	} `json:"packages"`
}

func (m *Manager) secfixes(ctx context.Context) (map[string]map[string][]string, error) {
	out := map[string]map[string][]string{}
	for _, repo := range []string{"main", "community"} {
		b, err := m.Fetch(ctx, fmt.Sprintf("%s/%s/%s.json", strings.TrimRight(m.Secdb, "/"), m.branch(), repo))
		if err != nil {
			return out, err
		}
		var db secdb
		if err := json.Unmarshal(b, &db); err != nil {
			return out, fmt.Errorf("%s.json: %v", repo, err)
		}
		for _, p := range db.Packages {
			if out[p.Pkg.Name] == nil {
				out[p.Pkg.Name] = map[string][]string{}
			}
			for v, c := range p.Pkg.Secfixes {
				out[p.Pkg.Name][v] = append(out[p.Pkg.Name][v], c...)
			}
		}
	}
	return out, nil
}

// vcmp compares two Alpine versions with apk itself: -1, 0 or 1.
func (m *Manager) vcmp(ctx context.Context, a, b string) int {
	out, _ := m.run(ctx, 10*time.Second, "apk", "version", "-t", a, b)
	switch strings.TrimSpace(out) {
	case "<":
		return -1
	case ">":
		return 1
	case "=":
		return 0
	}
	return 2 // unknown versions never count as a fix
}

func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "valkyrie-agent")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// --------------------------------------------------------------- installing ---

// Apply installs updates in the background: mode security (only packages with security
// fixes) or full (everything except the kernel). With reboot, the server restarts when
// anything was installed.
func (m *Manager) Apply(ctx context.Context, mode string, reboot bool, trigger string) error {
	if mode != "security" && mode != "full" {
		return errors.New("Choose security updates or all updates.")
	}
	if m.Busy != nil {
		if why := m.Busy(); why != "" {
			return errors.New(why)
		}
	}
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return errors.New("Updates are being checked or installed.")
	}
	m.running, m.phase = true, "Starting"
	m.out.Reset()
	m.mu.Unlock()
	go m.apply(ctx, mode, reboot, trigger)
	return nil
}

func (m *Manager) apply(ctx context.Context, mode string, reboot bool, trigger string) {
	defer m.done()
	r := Run{Start: m.Now().Unix(), Mode: mode, Trigger: trigger}
	finish := func(ok bool, msg string) {
		r.End, r.OK, r.Message = m.Now().Unix(), ok, msg
		m.mu.Lock()
		m.phase = msg
		m.st.History = append(m.st.History, r)
		if ok && r.Packages > 0 {
			if m.st.RebootPending == 0 {
				m.st.RebootPending = m.Now().Unix()
			}
			m.st.RebootWhy = fmt.Sprintf("%d package%s updated (%s)", r.Packages, plural(r.Packages), trimNames(r.Names))
		}
		m.saveLocked()
		m.mu.Unlock()
	}
	pkgs, secOK, err := m.check(ctx)
	if err != nil {
		finish(false, err.Error())
		m.note("error", "updates-run", "Updates were not installed", err.Error())
		return
	}
	m.mu.Lock()
	m.st.Checked, m.st.Packages, m.st.SecdbOK = m.Now().Unix(), pkgs, secOK
	m.mu.Unlock()
	if mode == "security" && !secOK {
		msg := "Alpine's security database could not be downloaded, so security fixes cannot be told apart. Nothing was installed."
		finish(false, msg)
		m.note("error", "updates-run", "Security updates were not installed", msg)
		return
	}
	var names []string
	for _, p := range pkgs {
		if !p.Kernel && (mode == "full" || p.Security) {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		what := "updates"
		if mode == "security" {
			what = "security updates"
		}
		finish(true, "No "+what+" to install.")
		if trigger == "schedule" {
			m.note("ok", "updates-run", "Scheduled update: nothing to install", "This server is up to date ("+what+").")
		}
		return
	}
	r.Packages, r.Names = len(names), strings.Join(names, " ")
	m.setPhase(fmt.Sprintf("Installing %d update%s", len(names), plural(len(names))))
	out, err := m.run(ctx, 30*time.Minute, "apk", append([]string{"upgrade", "--no-progress"}, names...)...)
	if err != nil {
		msg := "apk upgrade failed: " + lastLine(out, err)
		finish(false, msg)
		m.note("error", "updates-run", "Updates failed", msg+". The packages that did install are kept; run the update again.")
		return
	}
	// Keep only the current packages in the USB cache, then save the package list (lbu).
	if _, err := os.Stat("/etc/apk/cache"); err == nil {
		m.setPhase("Cleaning the package cache on the USB")
		if out, err := m.run(ctx, 5*time.Minute, "apk", "cache", "-v", "clean"); err != nil {
			m.logf("apk cache clean: %s\n", lastLine(out, err))
		}
	}
	m.setPhase("Saving the configuration (lbu commit)")
	if err := m.commit(ctx); err != nil {
		m.logf("%v\n", err)
	}
	r.Reboot = reboot
	msg := fmt.Sprintf("Installed %d update%s.", len(names), plural(len(names)))
	finish(true, msg)
	if reboot {
		m.note("ok", "updates-run", msg+" Restarting now", trimNames(r.Names))
		m.reboot(ctx, msg)
		return
	}
	m.note("ok", "updates-run", msg, "Services keep running the old versions until the server reboots. "+trimNames(r.Names))
	m.note("warn", "updates-reboot", "Reboot needed to finish the updates", "Reboot from the power menu, or wait for the reboot schedule on the Updates page.")
}

func (m *Manager) reboot(ctx context.Context, why string) {
	if m.Reboot == nil {
		return
	}
	if m.Busy != nil {
		if b := m.Busy(); b != "" {
			m.note("warn", "updates-reboot", "Reboot postponed", b+" It will be tried again at the next scheduled time.")
			return
		}
	}
	if err := m.Reboot(ctx); err != nil {
		m.note("error", "updates-reboot", "Reboot failed", err.Error())
	}
}

func trimNames(names string) string {
	if len(names) > 300 {
		return names[:300] + "…"
	}
	return names
}

// ------------------------------------------------------------------- helpers ---

// done marks the check or update finished, after its notifications went out.
func (m *Manager) done() {
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
}

func (m *Manager) note(level, key, title, body string) {
	if m.Notify != nil {
		m.Notify(level, key, title, body)
	}
}

func (m *Manager) setPhase(p string) {
	m.mu.Lock()
	m.phase = p
	m.mu.Unlock()
	m.logf("== %s\n", p)
}

func (m *Manager) logf(format string, a ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out.Len() < 256<<10 {
		fmt.Fprintf(&m.out, format, a...)
	}
}

// run executes a command and returns its output. The output also streams to the page while
// the command runs (the progress bar follows apk's "(3/9) Upgrading …" lines).
func (m *Manager) run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := m.Command(ctx, name, args...)
	var b bytes.Buffer
	quiet := name == "apk" && len(args) > 0 && args[0] == "version"
	if quiet {
		cmd.Stdout, cmd.Stderr = &b, &b
	} else {
		m.logf("$ %s %s\n", name, strings.Join(args, " "))
		w := &live{m: m, b: &b}
		cmd.Stdout, cmd.Stderr = w, w
	}
	err := cmd.Run()
	return b.String(), err
}

// live copies command output to the result and, as it arrives, to the page's output.
type live struct {
	m  *Manager
	b  *bytes.Buffer
	mu sync.Mutex
}

func (l *live) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.b.Write(p)
	l.mu.Unlock()
	l.m.mu.Lock()
	if l.m.out.Len() < 256<<10 {
		l.m.out.Write(p)
	}
	l.m.mu.Unlock()
	return len(p), nil
}

func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
		return l
	}
	return err.Error()
}

// bootTime reads when the system started.
func bootTime() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for _, l := range strings.Split(string(b), "\n") {
		var t int64
		if _, err := fmt.Sscanf(l, "btime %d", &t); err == nil {
			return time.Unix(t, 0)
		}
	}
	return time.Time{}
}
