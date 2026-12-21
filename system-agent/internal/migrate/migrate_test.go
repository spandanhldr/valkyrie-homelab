package migrate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/storage"
	"valkyrie.local/system-agent/internal/vm"
)

type calls struct {
	mu  sync.Mutex
	got []string
}

func (c *calls) add(s string) { c.mu.Lock(); c.got = append(c.got, s); c.mu.Unlock() }
func (c *calls) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.got...)
}

type fakeCompose struct {
	c        *calls
	projects []compose.Project
	ctrs     []compose.Container
}

func (f *fakeCompose) Projects() ([]compose.Project, bool)      { return f.projects, true }
func (f *fakeCompose) Containers() ([]compose.Container, error) { return f.ctrs, nil }
func (f *fakeCompose) Down(folder, p string) (string, error) {
	f.c.add("down " + p + " " + folder)
	return "", nil
}
func (f *fakeCompose) Up(folder, p string) (string, error) {
	f.c.add("up " + p + " " + folder)
	return "", nil
}
func (f *fakeCompose) StopContainer(n string) error { f.c.add("stop " + n); return nil }

type fakeVMs struct {
	c        *calls
	uses     []vm.Use
	failName string
}

func (f *fakeVMs) Uses(root string) []vm.Use { return f.uses }
func (f *fakeVMs) Hold(n []string, why string) (func(), error) {
	f.c.add("hold " + strings.Join(n, ","))
	return func() { f.c.add("release") }, nil
}
func (f *fakeVMs) ShutdownWait(n string, d time.Duration) error { f.c.add("shutdown " + n); return nil }
func (f *fakeVMs) Redefine(n string) error {
	f.c.add("redefine " + n)
	if n == f.failName {
		return errors.New("libvirt said no")
	}
	return nil
}
func (f *fakeVMs) Start(n string) error { f.c.add("start " + n); return nil }

type fakeShares struct {
	c     *calls
	using []string
}

func (f *fakeShares) Using(root string) []string             { return f.using }
func (f *fakeShares) StopService(ctx context.Context)        { f.c.add("samba stop") }
func (f *fakeShares) StartService(ctx context.Context) error { f.c.add("samba start"); return nil }
func (f *fakeShares) Relocate(ctx context.Context, a, b string) ([]string, error) {
	f.c.add("shares " + a + " → " + b)
	return f.using, nil
}

func write(t *testing.T, p, data string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(p string) string { b, _ := os.ReadFile(p); return string(b) }

type world struct {
	m        *Manager
	c        *calls
	src, dst string
	other    string // a project and a VM on other storage that point at the source disk
	vms      *fakeVMs
	compose  *fakeCompose
}

func setup(t *testing.T) *world {
	d := t.TempDir()
	os.Chmod(d, 0o755)
	src, dst, other := filepath.Join(d, "mnt", "disk-a"), filepath.Join(d, "mnt", "disk-b"), filepath.Join(d, "usb")
	for _, p := range []string{src, dst, other} {
		os.MkdirAll(p, 0o755)
	}
	// The old disk: a project, a VM with a snapshot, an ISO, a user folder and a sparse file.
	write(t, filepath.Join(src, "valkyrie-stacks/web/compose.yaml"), "services:\n  web:\n    volumes:\n      - ./data:/data\n      - "+src+"/media:/media:ro\n")
	write(t, filepath.Join(src, "valkyrie-stacks/web/data/index.html"), "hello")
	write(t, filepath.Join(src, "valkyrie-vms/vm1/domain.xml"), "<domain><name>vm1</name><metadata><valkyrie:vm><valkyrie:storage>disk:disk-a</valkyrie:storage></valkyrie:vm></metadata><devices><disk><source file='"+src+"/valkyrie-vms/vm1/disk.qcow2'/></disk><disk><source file='"+src+"/valkyrie-vms/iso/a.iso'/></disk></devices></domain>")
	write(t, filepath.Join(src, "valkyrie-vms/vm1/snapshots/s1.xml"), "<domainsnapshot><disk file='"+src+"/valkyrie-vms/vm1/disk.s1.qcow2'/></domainsnapshot>")
	write(t, filepath.Join(src, "valkyrie-vms/iso/a.iso"), "iso")
	write(t, filepath.Join(src, "media/song.flac"), "music")
	f, _ := os.Create(filepath.Join(src, "valkyrie-vms/vm1/disk.qcow2"))
	f.Truncate(64 << 20) // sparse: 64 MiB with no data
	f.Close()
	os.Symlink("song.flac", filepath.Join(src, "media/link.flac"))
	// A snapshot overlay names its base image by full path inside the file.
	if q, err := exec.LookPath("qemu-img"); err == nil {
		base, top := filepath.Join(src, "valkyrie-vms/vm1/base.qcow2"), filepath.Join(src, "valkyrie-vms/vm1/top.qcow2")
		exec.Command(q, "create", "-q", "-f", "qcow2", base, "1M").Run()
		if out, err := exec.Command(q, "create", "-q", "-f", "qcow2", "-b", base, "-F", "qcow2", top).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	// The new disk already has a VM of its own (the folders merge).
	write(t, filepath.Join(dst, "valkyrie-vms/vm2/domain.xml"), "<domain><name>vm2</name></domain>")
	// Elsewhere: a project and a VM pointing at the old disk.
	write(t, filepath.Join(other, "valkyrie-stacks/jelly/compose.yaml"), "services:\n  j:\n    volumes:\n      - "+src+"/media:/media\n")
	write(t, filepath.Join(other, "valkyrie-stacks/jelly/.env"), "MEDIA="+src+"/media\nOTHER=/mnt/disk-ab/x\n")
	write(t, filepath.Join(other, "valkyrie-vms/vm3/domain.xml"), "<domain><name>vm3</name><devices><disk><source file='"+src+"/valkyrie-vms/iso/a.iso'/></disk></devices></domain>")

	c := &calls{}
	w := &world{c: c, src: src, dst: dst, other: other}
	w.compose = &fakeCompose{c: c, projects: []compose.Project{
		{Name: "web", Storage: "disk:disk-a", Path: filepath.Join(src, "valkyrie-stacks/web"), Running: 1},
		{Name: "jelly", Storage: "usb", Path: filepath.Join(other, "valkyrie-stacks/jelly"), Running: 1},
		{Name: "idle", Storage: "usb", Path: filepath.Join(other, "valkyrie-stacks/idle")},
	}, ctrs: []compose.Container{
		{Name: "web-web-1", Running: true, Project: "web", Folder: filepath.Join(src, "valkyrie-stacks/web"), Mounts: []string{filepath.Join(src, "valkyrie-stacks/web/data")}},
		{Name: "handmade", Running: true, Mounts: []string{filepath.Join(src, "media")}},
		{Name: "unrelated", Running: true, Mounts: []string{"/srv"}},
	}}
	w.vms = &fakeVMs{c: c, uses: []vm.Use{
		{Name: "vm1", Folder: filepath.Join(src, "valkyrie-vms/vm1"), Running: true, Stored: true},
		{Name: "vm3", Folder: filepath.Join(other, "valkyrie-vms/vm3"), Refs: true},
	}}
	m := New()
	m.State = filepath.Join(d, "migrations.json")
	m.Owner = uint32(os.Getuid())
	m.VMWait = time.Second
	// The test folders share one filesystem (a small RAM disk on the server during
	// installation), so the space check gets fixed numbers.
	m.Statfs = func(path string) (int64, int64) {
		if path == src {
			return 100 << 20, 1 << 30
		}
		return 0, 50 << 30
	}
	m.Disks = func() []storage.Disk {
		return []storage.Disk{{ID: "disk:disk-a", Name: "disk-a", Mount: src, FSType: "ext4", Available: true},
			{ID: "disk:disk-b", Name: "disk-b", Mount: dst, FSType: "ext4", Available: true}}
	}
	m.Compose, m.VMs, m.Shares = w.compose, w.vms, &fakeShares{c: c, using: []string{"media"}}
	w.m = m
	return w
}

func (w *world) wait(t *testing.T) Status {
	t.Helper()
	for i := 0; i < 600; i++ {
		if s := w.m.Status(); !s.Running {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("migration did not finish")
	return Status{}
}

func TestPlan(t *testing.T) {
	w := setup(t)
	p, err := w.m.Plan("disk:disk-a", "disk:disk-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Problems) != 0 {
		t.Fatal(p.Problems)
	}
	if strings.Join(p.Entries, ",") != "media,valkyrie-stacks,valkyrie-vms" {
		t.Fatal(p.Entries)
	}
	got := map[string]Project{}
	for _, x := range p.Projects {
		got[x.Name] = x
	}
	if !got["web"].Stored || !got["jelly"].Refs || got["jelly"].Stored || len(got) != 2 {
		t.Fatalf("projects %+v", p.Projects)
	}
	if len(p.Manual) != 1 || p.Manual[0].Name != "handmade" || len(p.VMs) != 2 || len(p.ISOs) != 1 || len(p.Shares) != 1 {
		t.Fatalf("manual %+v vms %+v isos %v shares %v", p.Manual, p.VMs, p.ISOs, p.Shares)
	}
	// Negative cases.
	if _, err := w.m.Plan("disk:disk-a", "disk:disk-a"); err == nil {
		t.Fatal("same disk accepted")
	}
	if _, err := w.m.Plan("disk:disk-a", "disk:nope"); err == nil {
		t.Fatal("unknown disk accepted")
	}
	write(t, filepath.Join(w.dst, "media/x"), "clash")
	write(t, filepath.Join(w.dst, "valkyrie-vms/vm1/domain.xml"), "clash")
	p, _ = w.m.Plan("disk:disk-a", "disk:disk-b")
	if len(p.Problems) != 1 || !strings.Contains(p.Problems[0], "media") || !strings.Contains(p.Problems[0], "vm1") {
		t.Fatal("conflicts", p.Problems)
	}
	if err := w.m.Start(Options{Source: "disk:disk-a", Target: "disk:disk-b", Accept: true}); err == nil {
		t.Fatal("started with conflicts")
	}
	w.m.Statfs = func(path string) (int64, int64) {
		if path == w.src {
			return 10 << 30, 1 << 30
		}
		return 0, 10 << 30 // 10 GiB used, 10 GiB free: the 1 GiB margin does not fit
	}
	p, _ = w.m.Plan("disk:disk-a", "disk:disk-b")
	if !strings.Contains(strings.Join(p.Problems, " "), "Not enough space") {
		t.Fatal("space ignored", p.Problems)
	}
	w.m.Other = func() string { return "A Docker install is running." }
	p, _ = w.m.Plan("disk:disk-a", "disk:disk-b")
	if !strings.Contains(strings.Join(p.Problems, " "), "Docker install") {
		t.Fatal("busy ignored")
	}
}

func TestManualContainersNeedConsent(t *testing.T) {
	w := setup(t)
	if err := w.m.Start(Options{Source: "disk:disk-a", Target: "disk:disk-b"}); err == nil || !strings.Contains(err.Error(), "containers") {
		t.Fatal(err)
	}
	if exists(filepath.Join(w.dst, "media")) {
		t.Fatal("copied without consent")
	}
}

func TestMigrate(t *testing.T) {
	w := setup(t)
	if err := w.m.Start(Options{Source: "disk:disk-a", Target: "disk:disk-b", Checksum: true, Accept: true}); err != nil {
		t.Fatal(err)
	}
	s := w.wait(t)
	if s.Result != "ok" {
		t.Fatalf("%s: %s\n%s", s.Result, s.Error, s.Output)
	}
	src, dst := w.src, w.dst
	// Everything copied, the old data put aside, the new disk's own VM untouched.
	if read(filepath.Join(dst, "media/song.flac")) != "music" || read(filepath.Join(dst, "valkyrie-stacks/web/data/index.html")) != "hello" ||
		read(filepath.Join(dst, "valkyrie-vms/vm2/domain.xml")) == "" {
		t.Fatal("copy incomplete")
	}
	if l, _ := os.Readlink(filepath.Join(dst, "media/link.flac")); l != "song.flac" {
		t.Fatal("symlink", l)
	}
	var st syscall.Stat_t
	syscall.Stat(filepath.Join(dst, "valkyrie-vms/vm1/disk.qcow2"), &st)
	if st.Size != 64<<20 || st.Blocks*512 > 1<<20 {
		t.Fatalf("sparse disk image grew: size %d, %d bytes allocated", st.Size, st.Blocks*512)
	}
	holds, _ := filepath.Glob(filepath.Join(src, "valkyrie-old-*"))
	if len(holds) != 1 || !exists(filepath.Join(holds[0], "media/song.flac")) || exists(filepath.Join(src, "media")) {
		t.Fatal("old data not put aside", holds)
	}
	// References point at the new disk.
	if y := read(filepath.Join(dst, "valkyrie-stacks/web/compose.yaml")); !strings.Contains(y, dst+"/media:/media:ro") || strings.Contains(y, src) {
		t.Fatal("stored project", y)
	}
	jelly := filepath.Join(w.other, "valkyrie-stacks/jelly")
	if !strings.Contains(read(jelly+"/compose.yaml"), dst+"/media") || read(jelly+"/.env") != "MEDIA="+dst+"/media\nOTHER=/mnt/disk-ab/x\n" ||
		!exists(jelly+"/compose.yaml.before-migration") {
		t.Fatal("project elsewhere", read(jelly+"/.env"))
	}
	d := read(filepath.Join(dst, "valkyrie-vms/vm1/domain.xml"))
	if strings.Contains(d, src) || !strings.Contains(d, "<valkyrie:storage>disk:disk-b</valkyrie:storage>") || !strings.Contains(d, dst+"/valkyrie-vms/iso/a.iso") {
		t.Fatal("VM", d)
	}
	if strings.Contains(read(filepath.Join(dst, "valkyrie-vms/vm1/snapshots/s1.xml")), src) {
		t.Fatal("snapshot")
	}
	if q, err := exec.LookPath("qemu-img"); err == nil {
		out, _ := exec.Command(q, "info", "-U", filepath.Join(dst, "valkyrie-vms/vm1/top.qcow2")).CombinedOutput()
		if !strings.Contains(string(out), "backing file: "+dst+"/valkyrie-vms/vm1/base.qcow2") {
			t.Fatal("overlay not rebased:", string(out))
		}
	} else {
		t.Log("qemu-img not installed: overlay rebase not tested")
	}
	if !strings.Contains(read(filepath.Join(w.other, "valkyrie-vms/vm3/domain.xml")), dst+"/valkyrie-vms/iso/a.iso") {
		t.Fatal("VM elsewhere")
	}
	// The order of what was stopped and started.
	want := []string{"hold vm1,vm3", "down web " + src + "/valkyrie-stacks/web", "down jelly " + jelly, "stop handmade", "shutdown vm1",
		"samba stop", "redefine vm1", "redefine vm3", "shares " + src + " → " + dst, "release",
		"up web " + dst + "/valkyrie-stacks/web", "up jelly " + jelly, "start vm1"}
	if got := strings.Join(w.c.list(), " | "); got != strings.Join(want, " | ") {
		t.Fatalf("calls:\n%s\nwant:\n%s", got, strings.Join(want, " | "))
	}
	if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "handmade") {
		t.Fatal("warnings", s.Warnings)
	}
	// History, then deleting the old copy.
	h := w.m.History()
	if len(h) != 1 || h[0].Result != "ok" || h[0].Holding != holds[0] {
		t.Fatalf("%+v", h)
	}
	if err := w.m.DeleteOld("nope"); err == nil {
		t.Fatal("deleted an unknown copy")
	}
	if err := w.m.DeleteOld(h[0].ID); err != nil {
		t.Fatal(err)
	}
	w.wait(t)
	if exists(holds[0]) || !w.m.History()[0].Deleted || !exists(filepath.Join(dst, "media/song.flac")) {
		t.Fatal("old copy not deleted")
	}
}

// A failed copy removes what it copied and starts everything again from the old disk.
func TestCopyFailureRollsBack(t *testing.T) {
	w := setup(t)
	bad := filepath.Join(t.TempDir(), "rsync")
	os.WriteFile(bad, []byte("#!/bin/sh\nmkdir -p \""+w.dst+"/media\"; echo 'rsync: write failed: No space left on device (28)' >&2; exit 11\n"), 0o755)
	w.m.Rsync = bad
	if err := w.m.Start(Options{Source: "disk:disk-a", Target: "disk:disk-b", Accept: true}); err != nil {
		t.Fatal(err)
	}
	s := w.wait(t)
	if s.Result != "rolled-back" || !strings.Contains(s.Error, "No space left") {
		t.Fatalf("%s %s", s.Result, s.Error)
	}
	if exists(filepath.Join(w.dst, "media")) || !exists(filepath.Join(w.dst, "valkyrie-vms/vm2/domain.xml")) || !exists(filepath.Join(w.src, "media/song.flac")) {
		t.Fatal("copy not removed, or something else deleted")
	}
	got := strings.Join(w.c.list(), " | ")
	if !strings.Contains(got, "up web "+w.src+"/valkyrie-stacks/web") || !strings.Contains(got, "start vm1") || !strings.Contains(got, "samba start") || strings.Contains(got, "redefine") {
		t.Fatal(got)
	}
}

// A failure while switching undoes the switch: old data back in place, files restored.
func TestSwitchFailureUndoes(t *testing.T) {
	w := setup(t)
	w.vms.failName = "vm3"
	jelly := filepath.Join(w.other, "valkyrie-stacks/jelly")
	before := read(jelly + "/compose.yaml")
	if err := w.m.Start(Options{Source: "disk:disk-a", Target: "disk:disk-b", Accept: true}); err != nil {
		t.Fatal(err)
	}
	s := w.wait(t)
	if s.Result != "rolled-back" {
		t.Fatalf("%s %s\n%s", s.Result, s.Error, s.Output)
	}
	holds, _ := filepath.Glob(filepath.Join(w.src, "valkyrie-old-*"))
	if len(holds) != 0 || !exists(filepath.Join(w.src, "media/song.flac")) || exists(filepath.Join(w.dst, "media")) {
		t.Fatal("old data not put back", holds)
	}
	if read(jelly+"/compose.yaml") != before || exists(jelly+"/compose.yaml.before-migration") {
		t.Fatal("project file not restored")
	}
	if strings.Contains(read(filepath.Join(w.other, "valkyrie-vms/vm3/domain.xml")), w.dst) {
		t.Fatal("VM file not restored")
	}
	got := strings.Join(w.c.list(), " | ")
	if !strings.Contains(got, "up jelly "+jelly) || !strings.Contains(got, "up web "+w.src+"/valkyrie-stacks/web") || strings.Count(got, "redefine vm1") != 2 {
		t.Fatal(got)
	}
	if h := w.m.History(); len(h) != 1 || h[0].Result != "rolled-back" || h[0].Holding != "" {
		t.Fatalf("%+v", h)
	}
}

func TestRecoverRemovesPartialCopy(t *testing.T) {
	w := setup(t)
	partial := filepath.Join(w.dst, "media")
	write(t, partial+"/half", "x")
	w.m.save(stateFile{Current: &Record{ID: "x", SrcMount: w.src, DstMount: w.dst, Phase: "copy",
		Created: []string{partial, "/etc"}}})
	var notes []string
	w.m.Notify = func(l, k, title, b string) { notes = append(notes, title) }
	w.m.Recover()
	if exists(partial) || !exists("/etc") || len(notes) != 1 {
		t.Fatal("recover", notes)
	}
	if h := w.m.History(); len(h) != 1 || h[0].Result != "failed" {
		t.Fatalf("%+v", h)
	}
}
