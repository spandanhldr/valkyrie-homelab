package updates

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var ist = time.FixedZone("IST", 5*3600+1800)

func TestSchedules(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, ist) // a Monday
	weekly := Schedule{Freq: "weekly", Days: []int{0, 3}, Time: "03:30"}
	if n := Next(weekly, now); n != time.Date(2026, 12, 23, 3, 30, 0, 0, ist) {
		t.Fatal("next weekly", n)
	}
	if p := Prev(weekly, now); p != time.Date(2026, 12, 20, 3, 30, 0, 0, ist) {
		t.Fatal("prev weekly", p)
	}
	daily := Schedule{Freq: "daily", Time: "09:45"}
	if !due(daily, now, 0) || due(daily, now, now.Unix()) {
		t.Fatal("daily due")
	}
	if due(daily, now.Add(2*time.Hour), 0) {
		t.Fatal("a time missed by more than an hour is not caught up")
	}
	monthly := Schedule{Freq: "monthly", MonthDay: 28, Time: "23:00"}
	if n := Next(monthly, now); n != time.Date(2026, 12, 28, 23, 0, 0, 0, ist) {
		t.Fatal("monthly", n)
	}
	for _, bad := range []Schedule{{Freq: "hourly", Time: "01:00"}, {Freq: "daily", Time: "25:00"}, {Freq: "weekly", Time: "01:00"},
		{Freq: "weekly", Days: []int{7}, Time: "01:00"}, {Freq: "monthly", MonthDay: 31, Time: "01:00"}} {
		if checkSchedule(&bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	s := DefaultSettings()
	if checkSettings(&s) != nil || !s.RebootAfter || !s.Check {
		t.Fatal("defaults: reboot after updates, daily check")
	}
}

// fakeAPK answers like apk on a server with three updates, one with a security fix.
type fakeAPK struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeAPK) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	f.mu.Lock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	f.mu.Unlock()
	out := ""
	switch {
	case len(args) > 1 && args[0] == "upgrade" && args[1] == "--simulate":
		out = "(1/4) Upgrading libcrypto3 (3.5.1-r0 -> 3.5.2-r0)\n(2/4) Upgrading busybox (1.37.0-r20 -> 1.37.0-r21)\n" +
			"(3/4) Installing newdep (1.0-r0)\n(4/4) Upgrading linux-lts (6.12.1-r0 -> 6.12.9-r0)\nOK: 300 MiB in 100 packages"
	case args[0] == "version":
		out = cmp(args[2], args[3])
	}
	return exec.CommandContext(ctx, "sh", "-c", "printf '%s\\n' \"$0\"", out)
}

// cmp orders the few versions used here.
func cmp(a, b string) string {
	order := []string{"3.5.0-r1", "3.5.1-r0", "3.5.2-r0", "3.5.3-r0"}
	idx := func(v string) int {
		for i, o := range order {
			if o == v {
				return i
			}
		}
		return -1
	}
	switch i, j := idx(a), idx(b); {
	case i < 0 || j < 0:
		return "?"
	case i < j:
		return "<"
	case i > j:
		return ">"
	}
	return "="
}

func testManager(t *testing.T) (*Manager, *fakeAPK, *[]string) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "installed")
	os.WriteFile(installed, []byte("P:libcrypto3\nV:3.5.1-r0\no:openssl\n\nP:busybox\nV:1.37.0-r20\no:busybox\n\n"), 0o644)
	release := filepath.Join(dir, "release")
	os.WriteFile(release, []byte("3.25.1\n"), 0o644)
	f := &fakeAPK{}
	notes := &[]string{}
	var mu sync.Mutex
	m := New()
	m.Dir, m.Release, m.Installed, m.Command = dir, release, installed, f.command
	m.Fetch = func(_ context.Context, url string) ([]byte, error) {
		if !strings.Contains(url, "/v3.25/") {
			t.Errorf("secdb branch: %s", url)
		}
		if strings.HasSuffix(url, "main.json") {
			return []byte(`{"packages":[{"pkg":{"name":"openssl","secfixes":{"3.5.0-r1":["CVE-OLD"],"3.5.2-r0":["CVE-2026-1"],"3.5.3-r0":["CVE-LATER"],"0":["CVE-NA"]}}}]}`), nil
		}
		return []byte(`{"packages":[]}`), nil
	}
	m.Notify = func(level, key, title, body string) {
		mu.Lock()
		*notes = append(*notes, level+": "+title)
		mu.Unlock()
	}
	m.Load()
	return m, f, notes
}

func wait(t *testing.T, m *Manager) Status {
	for i := 0; i < 200; i++ {
		if s := m.Status(); !s.Running {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("still running")
	return Status{}
}

func TestCheckMarksSecurityFixes(t *testing.T) {
	m, _, notes := testManager(t)
	if err := m.StartCheck(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	s := wait(t, m)
	if len(s.Packages) != 3 || !s.SecdbOK || s.Security != 1 {
		t.Fatalf("%+v", s.Packages)
	}
	p := s.Packages[0]
	if p.Name != "libcrypto3" || !p.Security || p.Origin != "openssl" || strings.Join(p.CVEs, ",") != "CVE-2026-1" {
		t.Fatalf("security package: %+v", p)
	}
	for _, p := range s.Packages {
		if p.Name == "linux-lts" && !p.Kernel {
			t.Fatal("the kernel must be marked")
		}
	}
	if len(*notes) != 1 || !strings.Contains((*notes)[0], "2 updates available, 1 with security fixes") {
		t.Fatalf("notes %v", *notes)
	}
	m.StartCheck(context.Background(), true)
	wait(t, m)
	if len(*notes) != 1 {
		t.Fatal("the same findings are announced once")
	}
}

func TestApplySecurityOnlyAndReboot(t *testing.T) {
	m, f, notes := testManager(t)
	lbu, rebooted := 0, 0
	m.Lbu = func(context.Context) error { lbu++; return nil }
	m.Reboot = func(context.Context) error { rebooted++; return nil }
	if err := m.Apply(context.Background(), "security", false, "manual"); err != nil {
		t.Fatal(err)
	}
	s := wait(t, m)
	var upgrade string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "apk upgrade --no-progress") {
			upgrade = c
		}
	}
	if upgrade != "apk upgrade --no-progress libcrypto3" {
		t.Fatalf("security mode installs only security fixes, never the kernel: %q", upgrade)
	}
	if lbu != 1 || rebooted != 0 || !s.RebootPending || len(s.History) != 1 || !s.History[0].OK {
		t.Fatalf("lbu %d reboot %d %+v", lbu, rebooted, s)
	}
	if !strings.Contains(strings.Join(*notes, "|"), "Reboot needed") {
		t.Fatalf("notes %v", *notes)
	}
	// Full mode with reboot: everything but the kernel, then a reboot.
	f.calls = nil
	m.Apply(context.Background(), "full", true, "schedule")
	wait(t, m)
	for _, c := range f.calls {
		if strings.HasPrefix(c, "apk upgrade --no-progress") && c != "apk upgrade --no-progress busybox libcrypto3" && c != "apk upgrade --no-progress libcrypto3 busybox" {
			t.Fatalf("full: %q", c)
		}
	}
	if rebooted != 1 {
		t.Fatal("reboot after update")
	}
	// After the reboot the flag clears and the restart is noted.
	m2 := New()
	m2.Dir, m2.Release, m2.Notify = m.Dir, m.Release, m.Notify
	m2.BootAt = func() time.Time { return time.Now().Add(time.Hour) }
	m2.Load()
	time.Sleep(20 * time.Millisecond)
	if m2.Status().RebootPending || !strings.Contains(strings.Join(*notes, "|"), "Restarted with the new updates") {
		t.Fatalf("after reboot: %v", *notes)
	}
}

func TestSecurityModeNeedsSecdb(t *testing.T) {
	m, f, _ := testManager(t)
	m.Fetch = func(context.Context, string) ([]byte, error) { return nil, os.ErrDeadlineExceeded }
	m.Apply(context.Background(), "security", false, "manual")
	s := wait(t, m)
	if len(s.History) != 1 || s.History[0].OK || !strings.Contains(s.History[0].Message, "security database") {
		t.Fatalf("%+v", s.History)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "apk upgrade --no-progress") {
			t.Fatal("nothing may be installed without the security database")
		}
	}
}

func TestScheduledRunAndSettings(t *testing.T) {
	m, _, _ := testManager(t)
	lbu := 0
	m.Lbu = func(context.Context) error { lbu++; return nil }
	s := DefaultSettings()
	s.Auto, s.AutoMode, s.AutoAt = true, "full", Schedule{Freq: "daily", Time: "03:30"}
	s.RebootAfter, s.RebootMode, s.RebootAt = false, "schedule", Schedule{Freq: "daily", Time: "04:30"}
	now := time.Date(2026, 12, 21, 3, 0, 0, 0, ist)
	m.Now = func() time.Time { return now }
	if err := m.SetSettings(context.Background(), s); err != nil || lbu != 1 {
		t.Fatal(err, lbu)
	}
	rebooted := 0
	m.Reboot = func(context.Context) error { rebooted++; return nil }
	now = time.Date(2026, 12, 21, 3, 31, 0, 0, ist)
	m.started = now.Add(-time.Hour)
	m.tick(context.Background())
	st := wait(t, m)
	if len(st.History) != 1 || st.History[0].Trigger != "schedule" || rebooted != 0 || !st.RebootPending {
		t.Fatalf("scheduled update %+v reboot %d", st.History, rebooted)
	}
	m.tick(context.Background()) // same window: not again
	if len(wait(t, m).History) != 1 {
		t.Fatal("ran twice")
	}
	now = time.Date(2026, 12, 21, 4, 31, 0, 0, ist)
	m.tick(context.Background())
	if rebooted != 1 {
		t.Fatal("the reboot schedule reboots when updates wait for it")
	}
	bad := s
	bad.AutoMode = "everything"
	if m.SetSettings(context.Background(), bad) == nil {
		t.Fatal("bad mode accepted")
	}
}
