// Package migrate moves everything on one data disk to another and points everything that
// used the old disk at the new one: saved Docker projects (their folders, compose.yaml and
// .env paths), their containers, VMs (folders, disk images, ISOs, snapshots, libvirt
// definitions) and SMB shares.
//
// Order: plan → stop what uses the disk → copy with rsync → verify → switch (rewrite paths,
// put the old data aside in valkyrie-old-<time>, redefine VMs, update shares) → start again.
// Until the switch, the old disk is never changed; if anything fails before or during the
// switch, the copy is removed and everything starts again from the old disk. The old data
// stays in valkyrie-old-<time> on the old disk until the operator deletes it.
package migrate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/storage"
	"valkyrie.local/system-agent/internal/vm"
)

// Folders on a data disk that Valkyrie fills; two disks may both have them (merged).
const (
	stacksDir = "valkyrie-stacks"
	vmsDir    = "valkyrie-vms"
	isoDir    = "iso"
)

var holdRE = regexp.MustCompile(`^valkyrie-old-\d{8}-\d{6}$`)

type Compose interface {
	Projects() ([]compose.Project, bool)
	Containers() ([]compose.Container, error)
	Down(folder, project string) (string, error)
	Up(folder, project string) (string, error)
	StopContainer(name string) error
}

type VMs interface {
	Uses(root string) []vm.Use
	Hold(names []string, why string) (func(), error)
	ShutdownWait(name string, wait time.Duration) error
	Redefine(name string) error
	Start(name string) error
}

type Shares interface {
	Using(root string) []string
	StopService(ctx context.Context)
	StartService(ctx context.Context) error
	Relocate(ctx context.Context, root, newRoot string) ([]string, error)
}

type Manager struct {
	Guarded func(project, storage string) bool
	Disks   func() []storage.Disk
	Compose Compose
	VMs     VMs // nil when the vm component is not installed
	Shares  Shares
	Other   func() string // other work that must not overlap (power, installs, disk jobs)
	Lbu     func() error
	Notify  func(level, key, title, body string)
	State   string // /etc/valkyrie-agent/migrations.json
	Rsync   string
	Owner   uint32
	VMWait  time.Duration
	Statfs  func(path string) (used, free int64) // space on a mount (tests replace it)

	mu     sync.Mutex
	status Status
}

func New() *Manager {
	return &Manager{State: "/etc/valkyrie-agent/migrations.json", Rsync: "rsync", VMWait: 2 * time.Minute,
		Statfs: statfs, status: Status{Phase: "Ready"}}
}

// ------------------------------------------------------------------ plan ---

type Disk struct {
	ID    string `json:"id"`
	Mount string `json:"mount"`
	Label string `json:"label"`
	Used  int64  `json:"used"`
	Free  int64  `json:"free"`
}

type Project struct {
	Name    string `json:"name"`
	Storage string `json:"storage"`
	Folder  string `json:"folder"`
	Running bool   `json:"running"`
	Stored  bool   `json:"stored"` // the folder moves
	Refs    bool   `json:"refs"`   // compose.yaml or .env names paths on the disk
}

type Manual struct {
	Name    string   `json:"name"`
	Project string   `json:"project"`
	Running bool     `json:"running"`
	Paths   []string `json:"paths"`
	Why     string   `json:"why"`
}

// Plan is what a migration will do, shown before it starts.
type Plan struct {
	Source   Disk      `json:"source"`
	Target   Disk      `json:"target"`
	Entries  []string  `json:"entries"`  // top-level files and folders that move
	Projects []Project `json:"projects"` // saved Docker projects affected
	VMs      []vm.Use  `json:"vms"`
	ISOs     []string  `json:"isos"`
	Shares   []string  `json:"shares"`
	Manual   []Manual  `json:"manual"`   // containers Valkyrie cannot remap
	Problems []string  `json:"problems"` // reasons it cannot start
	Notes    []string  `json:"notes"`
	created  []string  // target paths the copy creates (removed again if it fails)
}

func statfs(path string) (used, free int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0
	}
	return int64(st.Blocks-st.Bfree) * st.Bsize, int64(st.Bavail) * st.Bsize
}

func names(dir string) []string {
	entries, _ := os.ReadDir(dir)
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// Plan checks a migration from one data disk to another without changing anything.
func (m *Manager) Plan(source, target string) (*Plan, error) {
	var src, dst *storage.Disk
	all := m.Disks()
	for i := range all {
		if all[i].ID == source {
			src = &all[i]
		}
		if all[i].ID == target {
			dst = &all[i]
		}
	}
	if src == nil || dst == nil {
		return nil, errors.New("Choose two data disks mounted under /mnt.")
	}
	if src.ID == dst.ID {
		return nil, errors.New("Choose two different disks.")
	}
	p := &Plan{Entries: []string{}, Projects: []Project{}, VMs: []vm.Use{}, ISOs: []string{}, Shares: []string{},
		Manual: []Manual{}, Problems: []string{}, Notes: []string{}}
	p.Source = Disk{ID: src.ID, Mount: src.Mount, Label: src.Label()}
	p.Target = Disk{ID: dst.ID, Mount: dst.Mount, Label: dst.Label()}
	p.Source.Used, p.Source.Free = m.Statfs(src.Mount)
	p.Target.Used, p.Target.Free = m.Statfs(dst.Mount)
	for _, d := range []*storage.Disk{src, dst} {
		if !d.Available {
			p.Problems = append(p.Problems, d.Mount+": "+d.Reason)
		}
	}
	if storage.Under(dst.Mount, src.Mount) || storage.Under(src.Mount, dst.Mount) {
		p.Problems = append(p.Problems, "One disk is mounted inside the other.")
	}
	if _, err := exec.LookPath(m.Rsync); err != nil {
		p.Problems = append(p.Problems, "rsync is not installed. Run the installer again with the core component.")
	}
	if m.Other != nil {
		if why := m.Other(); why != "" {
			p.Problems = append(p.Problems, why)
		}
	}
	if st := m.Status(); st.Running {
		p.Problems = append(p.Problems, "A migration is already running.")
	}

	// What moves, and what would collide with files already on the target.
	var conflicts []string
	for _, e := range names(src.Mount) {
		if e == "lost+found" || holdRE.MatchString(e) {
			continue
		}
		p.Entries = append(p.Entries, e)
		to := filepath.Join(dst.Mount, e)
		if !exists(to) {
			p.created = append(p.created, to)
			continue
		}
		if e != stacksDir && e != vmsDir {
			conflicts = append(conflicts, to)
			continue
		}
		for _, c := range names(filepath.Join(src.Mount, e)) {
			sub := filepath.Join(to, c)
			if e == vmsDir && c == isoDir && exists(sub) {
				for _, f := range names(filepath.Join(src.Mount, e, c)) {
					if exists(filepath.Join(sub, f)) {
						conflicts = append(conflicts, filepath.Join(sub, f))
					} else {
						p.created = append(p.created, filepath.Join(sub, f))
					}
				}
				continue
			}
			if exists(sub) {
				conflicts = append(conflicts, sub)
			} else {
				p.created = append(p.created, sub)
			}
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		if len(conflicts) > 10 {
			conflicts = append(conflicts[:10], fmt.Sprintf("and %d more", len(conflicts)-10))
		}
		p.Problems = append(p.Problems, "Already on "+dst.Mount+" (rename or delete them first): "+strings.Join(conflicts, ", "))
	}
	if len(p.Entries) == 0 {
		p.Problems = append(p.Problems, src.Mount+" is empty: nothing to move.")
	}
	if need := p.Source.Used + 1<<30; need > p.Target.Free {
		p.Problems = append(p.Problems, fmt.Sprintf("Not enough space on %s: %s is used on %s, %s is free (1 GiB is kept free).",
			dst.Mount, human(p.Source.Used), src.Mount, human(p.Target.Free)))
	}

	// Saved Docker projects: on the disk, or naming paths on it.
	projects, dockerOK := m.Compose.Projects()
	folders := map[string]bool{}
	for _, pr := range projects {
		folders[pr.Path] = true
		x := Project{Name: pr.Name, Storage: pr.Storage, Folder: pr.Path, Running: pr.Running > 0,
			Stored: storage.Under(pr.Path, src.Mount), Refs: compose.References(pr.Path, src.Mount)}
		if x.Stored || x.Refs {
			p.Projects = append(p.Projects, x)
			if m.Guarded != nil && m.Guarded(x.Name, x.Storage) {
				p.Problems = append(p.Problems, "Project "+x.Name+" is managed by Watchdog. Detach its guard before moving the project.")
			}
		}
	}
	if !dockerOK {
		p.Notes = append(p.Notes, "Docker is not answering: containers could not be checked.")
	}
	// Containers using the disk that Valkyrie cannot point elsewhere: started outside
	// Valkyrie, or from a project whose files do not name the paths (variables set elsewhere).
	if list, err := m.Compose.Containers(); err != nil {
		p.Notes = append(p.Notes, "Docker did not list its containers, so containers started outside Valkyrie could not be checked ("+err.Error()+").")
	} else {
		mapped := map[string]bool{}
		for _, x := range p.Projects {
			if x.Refs || x.Stored {
				mapped[x.Name] = true
			}
		}
		for _, c := range list {
			var on []string
			for _, s := range c.Mounts {
				if storage.Under(s, src.Mount) {
					on = append(on, s)
				}
			}
			if len(on) == 0 {
				continue
			}
			mine := c.Project != "" && folders[c.Folder]
			if mine && mapped[c.Project] && (compose.References(c.Folder, src.Mount) || storage.Under(c.Folder, src.Mount)) {
				continue
			}
			why := "started outside Valkyrie (docker run or another Compose folder)"
			if mine {
				why = "its project's files do not name these paths, so they cannot be changed"
			}
			p.Manual = append(p.Manual, Manual{Name: c.Name, Project: c.Project, Running: c.Running, Paths: on, Why: why})
		}
	}
	if m.VMs != nil {
		p.VMs = m.VMs.Uses(src.Mount)
	}
	for _, f := range names(filepath.Join(src.Mount, vmsDir, isoDir)) {
		if strings.HasSuffix(f, ".iso") {
			p.ISOs = append(p.ISOs, f)
		}
	}
	if m.Shares != nil {
		p.Shares = m.Shares.Using(src.Mount)
	}
	stops := 0
	for _, x := range p.Projects {
		if x.Running {
			stops++
		}
	}
	for _, v := range p.VMs {
		if v.Running {
			stops++
		}
	}
	if stops > 0 || len(p.Shares) > 0 {
		p.Notes = append(p.Notes, "Running Docker projects and VMs that use the disk are stopped for the copy and started again from "+dst.Mount+"; shares are offline meanwhile.")
	}
	p.Notes = append(p.Notes, "Do not change files on either disk while the migration runs (Files page, SMB, SSH).")
	return p, nil
}

func human(n int64) string {
	f, u := float64(n), []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for f >= 1024 && i < len(u)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, u[i])
}

// ---------------------------------------------------------------- status ---

type Status struct {
	ID       string   `json:"id"`
	Running  bool     `json:"running"`
	Kind     string   `json:"kind"` // migrate, delete
	Phase    string   `json:"phase"`
	Step     int      `json:"step"`
	Steps    int      `json:"steps"`
	Percent  int      `json:"percent"`
	Done     int64    `json:"done"`
	Speed    string   `json:"speed"`
	Source   string   `json:"source"`
	Target   string   `json:"target"`
	Result   string   `json:"result"` // ok, failed, rolled-back
	Error    string   `json:"error"`
	Warnings []string `json:"warnings"`
	Output   string   `json:"output"`
	Started  int64    `json:"started"`
	Finished int64    `json:"finished"`
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Warnings = append([]string{}, s.Warnings...)
	return s
}

// Busy names a running migration (other work waits for it).
func (m *Manager) Busy() string {
	if m.Status().Running {
		return "A disk migration is running."
	}
	return ""
}

func (m *Manager) set(f func(*Status)) {
	m.mu.Lock()
	f(&m.status)
	m.mu.Unlock()
}

func (m *Manager) log(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	log.Print("Migration: " + line)
	m.set(func(s *Status) {
		s.Output += line + "\n"
		if len(s.Output) > 64<<10 {
			s.Output = s.Output[len(s.Output)-48<<10:]
		}
	})
}

func (m *Manager) phase(step int, text string) {
	m.log("== %s", text)
	m.set(func(s *Status) { s.Step, s.Phase, s.Percent, s.Speed = step, text, 0, "" })
}

func (m *Manager) warn(format string, a ...any) {
	w := fmt.Sprintf(format, a...)
	m.log("Warning: %s", w)
	m.set(func(s *Status) { s.Warnings = append(s.Warnings, w) })
}

// ----------------------------------------------------------------- record ---

// Record is one migration, kept in the state file so the old copy can be deleted later
// and an interrupted migration is cleaned up at the next start.
type Record struct {
	ID       string   `json:"id"`
	Source   string   `json:"source"`
	Target   string   `json:"target"`
	SrcMount string   `json:"source_mount"`
	DstMount string   `json:"target_mount"`
	Holding  string   `json:"holding"`
	Created  []string `json:"created,omitempty"`
	Phase    string   `json:"phase"` // copy, switch, done
	Result   string   `json:"result"`
	Error    string   `json:"error,omitempty"`
	Started  int64    `json:"started"`
	Finished int64    `json:"finished,omitempty"`
	Deleted  bool     `json:"deleted"`
	Size     int64    `json:"size"`
	Warnings []string `json:"warnings,omitempty"`
}

type stateFile struct {
	Current *Record  `json:"current"`
	Past    []Record `json:"past"`
}

func (m *Manager) load() stateFile {
	var st stateFile
	if data, err := os.ReadFile(m.State); err == nil {
		json.Unmarshal(data, &st)
	}
	if st.Past == nil {
		st.Past = []Record{}
	}
	return st
}

func (m *Manager) save(st stateFile) {
	if len(st.Past) > 20 {
		st.Past = st.Past[len(st.Past)-20:]
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	os.MkdirAll(filepath.Dir(m.State), 0o700)
	tmp := m.State + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, m.State)
	}
}

func (m *Manager) updateCurrent(f func(r *Record)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.load()
	if st.Current != nil {
		f(st.Current)
		m.save(st)
	}
}

// History lists finished migrations, newest first.
func (m *Manager) History() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	past := m.load().Past
	out := make([]Record, 0, len(past))
	for i := len(past) - 1; i >= 0; i-- {
		r := past[i]
		r.Created = nil
		out = append(out, r)
	}
	return out
}

// Recover runs at agent start: a migration interrupted before its switch (agent restart,
// power loss) has its partial copy removed; one interrupted during the switch is reported.
func (m *Manager) Recover() {
	m.mu.Lock()
	st := m.load()
	r := st.Current
	m.mu.Unlock()
	if r == nil {
		return
	}
	if r.Phase == "copy" {
		removed := 0
		for _, p := range r.Created {
			if storage.Under(p, r.DstMount) && p != r.DstMount {
				os.RemoveAll(p)
				removed++
			}
		}
		r.Result, r.Error = "failed", "interrupted (the agent restarted); the partial copy was removed and nothing was switched"
		m.note("warn", "Disk migration interrupted", fmt.Sprintf("Moving %s to %s stopped before switching. The partial copy was removed; everything still uses %s. Projects and VMs that were stopped start again as usual after a reboot, or start them by hand.", r.SrcMount, r.DstMount, r.SrcMount))
	} else {
		r.Result, r.Error = "failed", "interrupted while switching; check the Docker install, VMs and Shares pages"
		m.note("error", "Disk migration interrupted while switching", fmt.Sprintf("Moving %s to %s was interrupted after the copy. The old data is in %s if it was already put aside. Check the Docker install, VMs and Shares pages.", r.SrcMount, r.DstMount, r.Holding))
	}
	r.Finished = time.Now().Unix()
	r.Created = nil
	m.mu.Lock()
	st = m.load()
	st.Past = append(st.Past, *r)
	st.Current = nil
	m.save(st)
	m.mu.Unlock()
}

func (m *Manager) note(level, title, body string) {
	if m.Notify != nil {
		m.Notify(level, "", title, body)
	}
}

// ------------------------------------------------------------------- run ---

type Options struct {
	Source   string
	Target   string
	Checksum bool // compare every byte after copying (slower), not only sizes and times
	Accept   bool // the operator accepted the containers that cannot be remapped
}

// Start checks the plan again and runs the migration in the background.
func (m *Manager) Start(o Options) error {
	p, err := m.Plan(o.Source, o.Target)
	if err != nil {
		return err
	}
	if len(p.Problems) > 0 {
		return errors.New(strings.Join(p.Problems, " "))
	}
	if len(p.Manual) > 0 && !o.Accept {
		return errors.New("Some containers use the disk but cannot be moved automatically; confirm that you will fix them.")
	}
	var release func()
	if m.VMs != nil && len(p.VMs) > 0 {
		var names []string
		for _, v := range p.VMs {
			names = append(names, v.Name)
		}
		if release, err = m.VMs.Hold(names, "moving to another disk"); err != nil {
			return err
		}
	}
	now := time.Now()
	id := now.Format("20060102-150405")
	m.mu.Lock()
	if m.status.Running {
		m.mu.Unlock()
		if release != nil {
			release()
		}
		return errors.New("A migration is already running.")
	}
	m.status = Status{ID: id, Running: true, Kind: "migrate", Phase: "Starting", Steps: 5, Source: p.Source.Mount,
		Target: p.Target.Mount, Warnings: []string{}, Started: now.Unix()}
	st := m.load()
	st.Current = &Record{ID: id, Source: p.Source.ID, Target: p.Target.ID, SrcMount: p.Source.Mount, DstMount: p.Target.Mount,
		Holding: filepath.Join(p.Source.Mount, "valkyrie-old-"+id), Created: p.created, Phase: "copy", Started: now.Unix(),
		Size: p.Source.Used}
	m.save(st)
	m.mu.Unlock()
	var once sync.Once
	free := func() {
		once.Do(func() {
			if release != nil {
				release()
			}
		})
	}
	go func() {
		defer free()
		m.run(p, o, id, free)
	}()
	return nil
}

// what the migration stopped, to start again.
type stopped struct {
	projects []Project
	vms      []string
	shares   bool
}

func (m *Manager) run(p *Plan, o Options, id string, release func()) {
	ctx := context.Background()
	root, newRoot := p.Source.Mount, p.Target.Mount
	m.log("Moving %s (%s) to %s (%s)", root, p.Source.Label, newRoot, p.Target.Label)
	var st stopped
	finish := func(result, errText string) {
		m.mu.Lock()
		s := m.load()
		if s.Current != nil {
			r := *s.Current
			r.Result, r.Error, r.Finished, r.Created, r.Phase = result, errText, time.Now().Unix(), nil, "done"
			r.Warnings = append([]string{}, m.status.Warnings...)
			if result != "ok" {
				r.Holding = ""
			}
			s.Past = append(s.Past, r)
			s.Current = nil
			m.save(s)
		}
		m.status.Running, m.status.Result, m.status.Error, m.status.Finished = false, result, errText, time.Now().Unix()
		if result == "ok" {
			m.status.Phase, m.status.Percent = "Done", 100
		}
		m.mu.Unlock()
		if m.Lbu != nil {
			m.Lbu()
		}
	}
	// Before the switch nothing on the old disk changed: remove the copy and start again there.
	redefined := false // VMs were defined from the new disk: define them from the old one again
	rollback := func(stage string, err error) {
		m.log("%s failed: %v", stage, err)
		m.log("Removing the copy from %s and starting everything again from %s", newRoot, root)
		for _, c := range p.created {
			if storage.Under(c, newRoot) && c != newRoot {
				os.RemoveAll(c)
			}
		}
		if redefined {
			for _, v := range p.VMs {
				if err := m.VMs.Redefine(v.Name); err != nil {
					m.warn("VM %s: %v", v.Name, err)
				}
			}
		}
		release()
		m.restart(ctx, st, false, root, newRoot)
		finish("rolled-back", fmt.Sprintf("%s failed: %v. Nothing was changed: everything still uses %s.", stage, err, root))
		m.note("error", "Disk migration failed", fmt.Sprintf("Moving %s to %s: %s failed (%v). The copy was removed and everything still uses %s.", root, newRoot, stage, err, root))
	}

	// 1. Stop what writes to the disk.
	m.phase(1, "Stopping what uses "+root)
	for _, x := range p.Projects {
		if !x.Running {
			continue
		}
		m.log("Docker project %s: removing its containers (volumes are kept)", x.Name)
		if out, err := m.Compose.Down(x.Folder, x.Name); err != nil {
			m.log("%s", strings.TrimSpace(out))
			rollback("Stopping Docker project "+x.Name, err)
			return
		}
		st.projects = append(st.projects, x)
	}
	for _, c := range p.Manual {
		if c.Running {
			m.log("Container %s: stopping (not started again: it still names %s)", c.Name, strings.Join(c.Paths, ", "))
			if err := m.Compose.StopContainer(c.Name); err != nil {
				m.warn("Could not stop container %s: %v", c.Name, err)
			}
		}
	}
	// VMs shut down together, each turned off if it has not stopped after VMWait.
	var wg sync.WaitGroup
	errs := make([]error, len(p.VMs))
	for i, v := range p.VMs {
		if !v.Running {
			continue
		}
		m.log("VM %s: shutting down (up to %s, then turned off)", v.Name, m.VMWait)
		st.vms = append(st.vms, v.Name)
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.VMs.ShutdownWait(v.Name, m.VMWait)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			rollback("Stopping VM "+p.VMs[i].Name, err)
			return
		}
	}
	if len(p.Shares) > 0 {
		m.log("Samba: stopping (shares %s)", strings.Join(p.Shares, ", "))
		m.Shares.StopService(ctx)
		st.shares = true
	}

	// 2. Copy.
	m.phase(2, "Copying to "+newRoot)
	args := []string{"-aHAXS", "--numeric-ids", "--no-inc-recursive", "--info=progress2", "--outbuf=L"}
	if err := m.rsync(append(args, m.sources(p)...), newRoot+"/", true); err != nil {
		rollback("Copying", err)
		return
	}

	// 3. Verify.
	how := "sizes and modification times"
	if o.Checksum {
		how = "every byte"
	}
	m.phase(3, "Checking the copy ("+how+")")
	vargs := []string{"-aHAXS", "--numeric-ids", "--no-inc-recursive", "--dry-run", "--itemize-changes", "--out-format=%i %n"}
	if o.Checksum {
		vargs = append(vargs, "--checksum")
	}
	if err := m.verify(append(vargs, m.sources(p)...), newRoot+"/"); err != nil {
		rollback("Checking the copy", err)
		return
	}

	// 4. Switch.
	m.phase(4, "Switching to "+newRoot)
	m.updateCurrent(func(r *Record) { r.Phase = "switch" })
	var undo []func()
	fail := func(err error) {
		m.log("Switching failed: %v; undoing", err)
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		m.updateCurrent(func(r *Record) { r.Phase = "copy" })
		rollback("Switching", err)
	}
	moved := func(path string) string {
		if out, n := storage.ReplaceRoot(path, root, newRoot); n > 0 {
			return out
		}
		return path
	}
	for _, x := range p.Projects {
		folder := x.Folder
		if x.Stored {
			folder = moved(folder)
		}
		files, err := compose.Rewrite(folder, root, newRoot)
		if err != nil {
			fail(fmt.Errorf("project %s: %v", x.Name, err))
			return
		}
		for _, f := range files {
			m.log("Docker project %s: paths changed in %s", x.Name, f)
		}
		if !x.Stored {
			undo = append(undo, func() { compose.Unrewrite(files) })
		}
	}
	for _, v := range p.VMs {
		folder, oldKind, newKind := v.Folder, "", ""
		if v.Stored {
			folder, oldKind, newKind = moved(folder), p.Source.ID, p.Target.ID
		}
		files, err := vm.RewriteFiles(folder, root, newRoot, oldKind, newKind)
		if err != nil {
			fail(fmt.Errorf("VM %s: %v", v.Name, err))
			return
		}
		if len(files) > 0 {
			m.log("VM %s: paths changed in %d file(s)", v.Name, len(files))
		}
		if !v.Stored {
			undo = append(undo, func() { vm.UnrewriteFiles(files) })
		}
		// Snapshot overlays name their base image inside the image file.
		images, err := vm.RebaseImages(folder, root, newRoot)
		if !v.Stored {
			undo = append(undo, func() { vm.Unrebase(images) })
		}
		if err != nil {
			fail(fmt.Errorf("VM %s: %v", v.Name, err))
			return
		}
		for _, im := range images {
			m.log("VM %s: %s now based on %s", v.Name, filepath.Base(im.File), strings.Replace(im.Backing, root, newRoot, 1))
		}
	}
	// Put the old data aside, so nothing finds two copies.
	hold := filepath.Join(root, "valkyrie-old-"+id)
	if err := os.Mkdir(hold, 0o700); err != nil {
		fail(err)
		return
	}
	undo = append(undo, func() { os.Remove(hold) })
	for _, e := range p.Entries {
		from, to := filepath.Join(root, e), filepath.Join(hold, e)
		if err := os.Rename(from, to); err != nil {
			fail(fmt.Errorf("putting %s aside: %v", from, err))
			return
		}
		undo = append(undo, func() { os.Rename(to, from) })
	}
	m.log("Old data put aside in %s (delete it from the Disks page once everything works)", hold)
	if len(p.VMs) > 0 {
		redefined = true
		for _, v := range p.VMs {
			if err := m.VMs.Redefine(v.Name); err != nil {
				fail(fmt.Errorf("VM %s: %v", v.Name, err))
				return
			}
			m.log("VM %s: defined again from %s", v.Name, newRoot)
		}
	}
	if len(p.Shares) > 0 {
		changed, err := m.Shares.Relocate(ctx, root, newRoot)
		if err != nil {
			fail(fmt.Errorf("shares: %v", err))
			return
		}
		st.shares = false // Relocate started Samba with the new folders
		m.log("Shares now on %s: %s", newRoot, strings.Join(changed, ", "))
	}
	m.updateCurrent(func(r *Record) { r.Phase = "start" })

	// 5. Start again from the new disk.
	m.phase(5, "Starting again from "+newRoot)
	release()
	m.restart(ctx, st, true, root, newRoot)
	for _, c := range p.Manual {
		m.warn("Container %s still names %s: recreate it with paths on %s.", c.Name, strings.Join(c.Paths, ", "), newRoot)
	}
	finish("ok", "")
	st2 := m.Status()
	level, body := "ok", fmt.Sprintf("Everything from %s is now on %s. The old data is kept in %s until you delete it on the Disks page.", root, newRoot, hold)
	if len(st2.Warnings) > 0 {
		level, body = "warn", body+" "+strings.Join(st2.Warnings, " ")
	}
	m.note(level, "Disk migration finished", body)
}

// restart starts what the migration stopped, from the new disk after a switch or the old one.
func (m *Manager) restart(ctx context.Context, st stopped, switched bool, root, newRoot string) {
	for _, x := range st.projects {
		folder := x.Folder
		if switched && x.Stored {
			folder, _ = storage.ReplaceRoot(folder, root, newRoot)
		}
		m.log("Docker project %s: starting from %s", x.Name, folder)
		if out, err := m.Compose.Up(folder, x.Name); err != nil {
			m.log("%s", strings.TrimSpace(out))
			m.warn("Docker project %s did not start: %v. Start it on the Docker install page.", x.Name, err)
		}
	}
	for _, v := range st.vms {
		m.log("VM %s: starting", v)
		if err := m.VMs.Start(v); err != nil {
			m.warn("VM %s did not start: %v", v, err)
		}
	}
	if st.shares {
		if err := m.Shares.StartService(ctx); err != nil {
			m.warn("Samba did not start: %v", err)
		}
	}
}

func (m *Manager) sources(p *Plan) []string {
	out := make([]string, 0, len(p.Entries))
	for _, e := range p.Entries {
		out = append(out, filepath.Join(p.Source.Mount, e))
	}
	return out
}

var progressRE = regexp.MustCompile(`^\s*([\d,]+)\s+(\d+)%\s+(\S+)`)

// rsync copies, reporting progress from --info=progress2.
func (m *Manager) rsync(args []string, dest string, progress bool) error {
	cmd := exec.Command(m.Rsync, append(args, dest)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errBuf strings.Builder
	cmd.Stderr = &limited{w: &errBuf, n: 16 << 10}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	sc.Split(splitCR)
	last := time.Time{}
	for sc.Scan() {
		if mm := progressRE.FindStringSubmatch(sc.Text()); mm != nil && progress {
			done, _ := strconv.ParseInt(strings.ReplaceAll(mm[1], ",", ""), 10, 64)
			pct, _ := strconv.Atoi(mm[2])
			m.set(func(s *Status) { s.Done, s.Percent, s.Speed = done, pct, mm[3] })
			if time.Since(last) > 30*time.Second {
				m.log("%s copied (%d%%, %s)", human(done), pct, mm[3])
				last = time.Now()
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		if e := strings.TrimSpace(errBuf.String()); e != "" {
			m.log("%s", e)
			return fmt.Errorf("rsync: %s", lastLine(e))
		}
		return err
	}
	return nil
}

// verify compares the copy with the original; any file that differs fails it.
func (m *Manager) verify(args []string, dest string) error {
	cmd := exec.Command(m.Rsync, append(args, dest)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	var outBuf, errBuf strings.Builder
	cmd.Stdout, cmd.Stderr = &limited{w: &outBuf, n: 1 << 20}, &limited{w: &errBuf, n: 16 << 10}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rsync: %s", lastLine(strings.TrimSpace(errBuf.String()+" "+err.Error())))
	}
	var diff []string
	for _, line := range strings.Split(outBuf.String(), "\n") {
		if line == "" || strings.HasPrefix(line, ".d") {
			continue // folder times are set after their contents
		}
		diff = append(diff, line)
	}
	if len(diff) > 0 {
		for i, d := range diff {
			if i == 20 {
				m.log("… and %d more", len(diff)-20)
				break
			}
			m.log("differs: %s", d)
		}
		return fmt.Errorf("%d item(s) differ between the disks", len(diff))
	}
	m.log("The copy matches the original.")
	return nil
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func splitCR(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		if b == '\r' || b == '\n' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(b []byte) (int, error) {
	if l.n > 0 {
		k := min(len(b), l.n)
		l.w.Write(b[:k])
		l.n -= k
	}
	return len(b), nil
}

// ------------------------------------------------------------ old copies ---

// DeleteOld deletes the old data a migration put aside, in the background.
func (m *Manager) DeleteOld(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.Running {
		return errors.New("Wait until the running job finishes.")
	}
	st := m.load()
	idx := -1
	for i, r := range st.Past {
		if r.ID == id && r.Result == "ok" && !r.Deleted && r.Holding != "" {
			idx = i
		}
	}
	if idx < 0 {
		return errors.New("No old copy with this name.")
	}
	r := st.Past[idx]
	hold := filepath.Clean(r.Holding)
	if filepath.Dir(hold) != r.SrcMount || !holdRE.MatchString(filepath.Base(hold)) {
		return errors.New("Unexpected folder; not deleted.")
	}
	mounted := false
	for _, d := range m.Disks() {
		mounted = mounted || d.Mount == r.SrcMount
	}
	if !mounted {
		return fmt.Errorf("%s is not mounted.", r.SrcMount)
	}
	fi, err := os.Lstat(hold)
	if err != nil {
		if os.IsNotExist(err) {
			st.Past[idx].Deleted = true
			m.save(st)
			return nil
		}
		return err
	}
	sys, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || !ok || sys.Uid != m.Owner {
		return errors.New("Unexpected folder; not deleted.")
	}
	m.status = Status{ID: id, Running: true, Kind: "delete", Phase: "Deleting " + hold, Steps: 1, Step: 1,
		Source: r.SrcMount, Target: r.DstMount, Warnings: []string{}, Started: time.Now().Unix()}
	go func() {
		err := os.RemoveAll(hold)
		m.mu.Lock()
		s := m.load()
		for i := range s.Past {
			if s.Past[i].ID == id && err == nil {
				s.Past[i].Deleted = true
			}
		}
		m.save(s)
		m.status.Running, m.status.Finished = false, time.Now().Unix()
		if err != nil {
			m.status.Result, m.status.Error = "failed", err.Error()
		} else {
			m.status.Result, m.status.Phase, m.status.Percent = "ok", "Deleted "+hold, 100
		}
		m.mu.Unlock()
		if m.Lbu != nil {
			m.Lbu()
		}
		if err != nil {
			m.note("error", "Old copy not deleted", err.Error())
		} else {
			m.note("ok", "Old copy deleted", hold+" was deleted.")
		}
	}()
	return nil
}
