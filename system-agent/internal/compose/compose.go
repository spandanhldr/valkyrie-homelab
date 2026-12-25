// Package compose installs Docker Compose projects uploaded through the dashboard.
// The agent owns storage selection, folder layout and the exact docker commands; the
// caller supplies only a project name, a storage kind and the YAML text.
package compose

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
	"strings"
	"sync"
	"syscall"
	"time"
	"valkyrie.local/system-agent/internal/storage"
)

var ProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

const (
	MaxYAML   = 256 << 10
	maxOutput = 64 << 10
	Docker    = "/usr/bin/docker"
)

// Storage describes where a project's folder (compose.yaml and relative bind mounts) lives.
type Storage struct {
	Kind    string
	Mount   string   // must be a mount point ("" for RAM)
	Base    string   // folder holding one subfolder per project
	FS      []string // accepted filesystem types
	Require string   // a file that must exist on the mount (boot USB marker)
}

type Manager struct {
	Storages map[string]Storage // RAM and the boot USB
	Disks    storage.Finder     // every data disk mounted under /mnt
	Mounts   string             // /proc/mounts
	Command  func(ctx context.Context, dir string, args ...string) *exec.Cmd
	Owner    uint32 // required owner of storage folders (root)

	mu     sync.Mutex
	status Status
	// Blocked reports a reason deployments must wait (a pending power action).
	Blocked func() string
	// Guarded projects are restored by Watchdog, not the unconditional boot restore.
	Guarded    func(project, storage string) bool
	GuardReady func(project, storage string) error
	// Notify reports what happened at boot to the dashboard's notifications.
	Notify func(level, key, title, body string)
	// Boot restore: how long to wait for Docker to answer, and between retries of a
	// project that failed (images are pulled again after every reboot: the network may lag).
	DockerWait time.Duration
	RetryDelay time.Duration
	Retries    int
}

type Status struct {
	Project string `json:"project"`
	Phase   string `json:"phase"`
	Done    int    `json:"done"`
	Running bool   `json:"running"`
	Output  string `json:"output"`
}

func New(hostname string) *Manager {
	return &Manager{
		Storages: map[string]Storage{
			"ram": {Kind: "ram", Base: "/run/valkyrie-stacks"},
			"usb": {Kind: "usb", Mount: "/media/usb", Base: "/media/usb/valkyrie-stacks", FS: []string{"vfat", "ext4"},
				Require: hostname + ".apkovl.tar.gz"},
		},
		Disks:  storage.Default(),
		Mounts: "/proc/mounts",
		Command: func(ctx context.Context, dir string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, Docker, args...)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/root"}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
			return cmd
		},
		status:     Status{Phase: "Ready"},
		DockerWait: 3 * time.Minute,
		RetryDelay: 30 * time.Second,
		Retries:    3,
	}
}

// trusted refuses symlinks and anything not owned by root (Owner) or writable by others.
func (m *Manager) trusted(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if st.Mode()&os.ModeSymlink != 0 || !ok || sys.Uid != m.Owner || st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("expected root ownership and no group or public writes on %s", path)
	}
	return nil
}

// Base returns the validated project base folder for a storage kind: "ram", "usb" or a
// data disk ("disk:<folder under /mnt>", or "ssd" for /mnt/ssd).
func (m *Manager) Base(kind string) (string, error) {
	s, ok := m.Storages[kind]
	if !ok {
		if _, isDisk := storage.IDFor(kind); !isDisk {
			return "", errors.New("unknown storage")
		}
		f := m.Disks
		f.Owner = m.Owner
		d, err := f.Find(kind)
		if err != nil {
			return "", err
		}
		base := filepath.Join(d.Mount, "valkyrie-stacks")
		if _, err := os.Lstat(base); err == nil {
			if err := m.trusted(base); err != nil {
				return "", err
			}
		}
		return base, nil
	}
	if s.Mount != "" {
		data, err := os.ReadFile(m.Mounts)
		if err != nil {
			return "", err
		}
		found := false
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 4 || f[1] != s.Mount || !strings.HasPrefix(f[0], "/dev/") {
				continue
			}
			rw := false
			for _, o := range strings.Split(f[3], ",") {
				rw = rw || o == "rw"
			}
			for _, fs := range s.FS {
				if fs == f[2] && rw {
					found = true
				}
			}
		}
		if !found {
			return "", fmt.Errorf("no supported writable drive is mounted at %s", s.Mount)
		}
		if err := m.trusted(s.Mount); err != nil {
			return "", err
		}
		if s.Require != "" {
			if st, err := os.Stat(filepath.Join(s.Mount, s.Require)); err != nil || !st.Mode().IsRegular() {
				return "", errors.New("this USB is not the Valkyrie boot drive")
			}
		}
	}
	if _, err := os.Lstat(s.Base); err == nil {
		if err := m.trusted(s.Base); err != nil {
			return "", err
		}
	}
	return s.Base, nil
}

func (m *Manager) Available() map[string]bool {
	out := map[string]bool{}
	for _, o := range m.Options() {
		out[o.ID] = o.Available
	}
	return out
}

// Option is one storage choice shown on the Docker install page.
type Option struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Detail     string `json:"detail"`
	Available  bool   `json:"available"`
	Persistent bool   `json:"persistent"`
	Reason     string `json:"reason"`
	Free       int64  `json:"free"`
}

// Options lists RAM, the boot USB and every data disk, usable or not.
func (m *Manager) Options() []Option {
	out := []Option{}
	for _, k := range []string{"ram", "usb"} {
		if _, ok := m.Storages[k]; !ok {
			continue
		}
		o := Option{ID: k, Label: map[string]string{"ram": "RAM", "usb": "Boot USB"}[k], Persistent: k != "ram",
			Detail: map[string]string{"ram": "temporary: gone after a reboot", "usb": "valkyrie-stacks on the boot USB"}[k]}
		if _, err := m.Base(k); err != nil {
			o.Reason = err.Error()
		} else {
			o.Available = true
		}
		out = append(out, o)
	}
	f := m.Disks
	f.Owner = m.Owner
	for _, d := range f.List() {
		o := Option{ID: d.ID, Label: d.Label(), Detail: d.FSType, Persistent: true, Free: d.Free, Available: d.Available, Reason: d.Reason}
		if o.Available {
			if _, err := m.Base(d.ID); err != nil {
				o.Available, o.Reason = false, err.Error()
			}
		}
		out = append(out, o)
	}
	return out
}

// kinds lists the persistent storages that are usable now (for restore and name checks).
func (m *Manager) kinds() []string {
	out := []string{}
	for _, o := range m.Options() {
		if o.Available {
			out = append(out, o.ID)
		}
	}
	return out
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *Manager) Busy() string {
	if m.Status().Running {
		return "Wait for the current Docker installation or restore to finish."
	}
	return ""
}

func (m *Manager) set(f func(*Status)) {
	m.mu.Lock()
	f(&m.status)
	m.mu.Unlock()
}

func (m *Manager) log(text string) {
	m.set(func(s *Status) {
		s.Output += text
		if len(s.Output) > maxOutput {
			s.Output = s.Output[len(s.Output)-maxOutput:]
		}
	})
}

type Request struct {
	Project string
	Storage string
	Restore bool
	YAML    []byte
}

func isDisk(kind string) bool {
	_, ok := storage.IDFor(kind)
	return ok
}

func (r Request) Validate() error {
	switch {
	case !ProjectRE.MatchString(r.Project):
		return errors.New("Project names use lower-case letters, digits, - and _ (up to 63).")
	case r.Storage != "ram" && r.Storage != "usb" && !isDisk(r.Storage):
		return errors.New("Choose a storage.")
	case r.Restore && r.Storage == "ram":
		return errors.New("RAM projects cannot start after a reboot.")
	case len(strings.TrimSpace(string(r.YAML))) == 0 || len(r.YAML) > MaxYAML:
		return errors.New("Upload one Compose YAML file up to 256 KiB.")
	}
	return nil
}

// Start validates and launches a deployment in the background.
func (m *Manager) Start(r Request) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if id, ok := storage.IDFor(r.Storage); ok {
		r.Storage = id
	}
	if _, err := m.Base(r.Storage); err != nil {
		return errors.New("That storage is not available: " + err.Error())
	}
	for _, kind := range append([]string{"ram"}, m.kinds()...) {
		if kind == r.Storage {
			continue
		}
		if base, err := m.Base(kind); err == nil {
			if _, err := os.Stat(filepath.Join(base, r.Project, "compose.yaml")); err == nil {
				where := strings.ToUpper(kind)
				if d, ok := strings.CutPrefix(kind, "disk:"); ok {
					where = "/mnt/" + d
				}
				return fmt.Errorf("Project %q is already saved on %s. Choose another name or that storage.", r.Project, where)
			}
		}
	}
	if m.Blocked != nil {
		if why := m.Blocked(); why != "" {
			return errors.New(why)
		}
	}
	m.mu.Lock()
	if m.status.Running {
		m.mu.Unlock()
		return errors.New("Another installation or restore is running.")
	}
	m.status = Status{Project: r.Project, Phase: "Starting", Running: true}
	m.mu.Unlock()
	go func() {
		defer m.set(func(s *Status) { s.Running = false })
		m.deploy(r.Project, r.Storage, r.YAML, r.Restore)
	}()
	return nil
}

var steps = []struct {
	phase string
	args  []string
}{
	{"Validate", []string{"config", "--quiet"}},
	{"Pull images", []string{"pull", "--ignore-buildable"}},
	{"Start services", []string{"up", "-d", "--wait", "--wait-timeout", "120"}},
}

// deploy writes the YAML (when given) and runs the three fixed compose steps.
func (m *Manager) deploy(project, kind string, yaml []byte, restore bool) bool {
	fail := func(err error) bool {
		m.log("\nInstaller error: " + err.Error() + "\n")
		m.set(func(s *Status) { s.Phase = "Failed" })
		return false
	}
	base, err := m.Base(kind)
	if err != nil {
		return fail(err)
	}
	folder := filepath.Join(base, project)
	saved := filepath.Join(folder, "compose.yaml")
	marker := filepath.Join(folder, ".restore")
	tmp := filepath.Join(folder, "upload.tmp.yaml")
	newFolder := false
	if yaml != nil {
		if _, err := os.Lstat(folder); os.IsNotExist(err) {
			newFolder = true
		}
		for _, dir := range []string{base, folder} {
			if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
				return fail(err)
			}
			if err := m.trusted(dir); err != nil {
				return fail(err)
			}
		}
		if _, err := os.Lstat(saved); err == nil {
			if err := m.trusted(saved); err != nil {
				return fail(err)
			}
		}
		os.Remove(tmp)
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return fail(err)
		}
		_, err = f.Write(yaml)
		if err == nil {
			err = f.Sync()
		}
		f.Close()
		defer os.Remove(tmp)
		if err != nil {
			return fail(err)
		}
	} else {
		for _, p := range []string{folder, saved, marker} {
			if _, err := os.Lstat(p); p == marker && os.IsNotExist(err) {
				continue // started by hand (not marked for restore)
			}
			if err := m.trusted(p); err != nil {
				return fail(err)
			}
		}
	}
	file := "compose.yaml"
	if yaml != nil {
		file = "upload.tmp.yaml"
	}
	m.log("Project directory: " + folder + "\n")
	for i, step := range steps {
		m.log(fmt.Sprintf("\n[%d/3] %s\n", i+1, step.phase))
		m.set(func(s *Status) { s.Phase, s.Done = step.phase, i })
		if i == 1 {
			if yaml == nil {
				m.log("Using local images when available. Missing images will be pulled at startup.\n")
				continue
			}
			// The YAML passed validation: it replaces the saved file. The restore flag follows
			// this upload's choice now, so a project whose first start fails (for example a
			// one-off init container) is still tried again after a reboot.
			os.Remove(marker)
			if err := os.Rename(tmp, saved); err != nil {
				return fail(err)
			}
			file = "compose.yaml"
			if restore && kind != "ram" {
				if f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600); err == nil {
					f.Close()
					m.log("Restore at boot enabled.\n")
				}
			}
		}
		args := []string{"compose", "--ansi", "never", "--progress", "plain", "-p", project, "-f", file}
		if i == 2 && m.Guarded != nil && m.Guarded(project, kind) {
			if m.GuardReady != nil {
				if err := m.GuardReady(project, kind); err != nil {
					return fail(err)
				}
			}
			override, err := m.guardOverride(folder, args)
			if err != nil {
				return fail(err)
			}
			defer os.Remove(override)
			args = append(args, "-f", override)
		}
		if code := m.run(folder, append(args, step.args...)); code != 0 {
			m.log(fmt.Sprintf("\n%s exited with code %d.\n", step.phase, code))
			if i == 0 && newFolder {
				os.Remove(tmp)
				os.Remove(folder) // a new project that never validated leaves no empty folder
			}
			m.set(func(s *Status) { s.Phase = step.phase + " failed" })
			return false
		}
	}
	m.log("\nServices are running.\n")
	m.set(func(s *Status) { s.Phase, s.Done = "Installed", 3 })
	return true
}

func (m *Manager) run(dir string, args []string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := m.Command(ctx, dir, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		m.log(err.Error() + "\n")
		return 1
	}
	cmd.Stderr = cmd.Stdout
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		m.log("Could not start docker: " + err.Error() + "\n")
		return 1
	}
	r := bufio.NewReader(out)
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			m.log(strings.ToValidUTF8(string(buf[:n]), "\uFFFD"))
		}
		if err == io.EOF || err != nil {
			break
		}
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// dockerReady waits until the Docker daemon answers. OpenRC reports docker as started
// before its socket accepts requests, and the agent starts right after it at boot.
func (m *Manager) dockerReady() bool {
	deadline := time.Now().Add(m.DockerWait)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := m.Command(ctx, "/", "info", "--format", "{{.ServerVersion}}")
		cmd.Stdout, cmd.Stderr = nil, nil
		err := cmd.Run()
		cancel()
		if err == nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(3 * time.Second)
	}
}

// RestoreAll starts every project marked "start after reboot" (USB and data disks), one by
// one, after Docker answers. A project that fails is tried again a few times.
func (m *Manager) RestoreAll() {
	m.mu.Lock()
	if m.status.Running {
		m.mu.Unlock()
		return
	}
	m.status = Status{Phase: "Restoring", Running: true}
	m.mu.Unlock()
	defer m.set(func(s *Status) {
		s.Running = false
		if s.Phase == "Restoring" {
			s.Phase = "Ready"
		}
	})
	type item struct{ name, kind string }
	todo := []item{}
	for _, kind := range m.kinds() {
		base, err := m.Base(kind)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !ProjectRE.MatchString(e.Name()) {
				continue
			}
			if st, err := os.Lstat(filepath.Join(base, e.Name(), ".restore")); err != nil || !st.Mode().IsRegular() {
				continue
			}
			if m.Guarded != nil && m.Guarded(e.Name(), kind) {
				continue
			}
			todo = append(todo, item{e.Name(), kind})
		}
	}
	if len(todo) == 0 {
		return
	}
	if !m.dockerReady() {
		log.Printf("Compose restore: Docker did not answer within %s; no project was started", m.DockerWait)
		m.note("error", "compose-restore", "Docker projects were not started after the reboot", "Docker did not start. Start the projects from the Docker install page.")
		m.set(func(s *Status) {
			s.Phase = "Restore failed"
			s.Output = "Docker did not start. Start the projects from the Docker install page.\n"
		})
		return
	}
	failed := []string{}
	for _, it := range todo {
		ok := false
		for try := 1; try <= m.Retries && !ok; try++ {
			if try > 1 {
				log.Printf("Compose restore: retrying %s in %s (attempt %d of %d)", it.name, m.RetryDelay, try, m.Retries)
				time.Sleep(m.RetryDelay)
			}
			log.Printf("Restoring Compose project %s from %s", it.name, it.kind)
			m.set(func(s *Status) { s.Project, s.Done, s.Output = it.name, 0, "" })
			ok = m.deploy(it.name, it.kind, nil, false)
		}
		if !ok {
			log.Printf("Compose restore: %s failed; see the Docker install page", it.name)
			failed = append(failed, it.name)
		}
	}
	if len(failed) > 0 {
		m.set(func(s *Status) { s.Phase = "Restore failed: " + strings.Join(failed, ", ") })
		m.note("error", "compose-restore", "Docker projects failed to start after the reboot", strings.Join(failed, ", ")+": see the output on the Docker install page.")
	} else {
		m.note("ok", "compose-restore", fmt.Sprintf("%d Docker project%s started again after the reboot", len(todo), map[bool]string{true: "", false: "s"}[len(todo) == 1]), "")
	}
}

func (m *Manager) note(level, key, title, body string) {
	if m.Notify != nil {
		m.Notify(level, key, title, body)
	}
}

// guardOverride keeps Docker from independently restarting guarded services, including
// after a daemon restart. It does not modify the user's saved Compose source.
func (m *Manager) guardOverride(folder string, base []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := m.Command(ctx, folder, append(append([]string{}, base...), "config", "--services")...).Output()
	if err != nil {
		return "", errors.New("Could not determine the guarded project's services.")
	}
	services := map[string]map[string]any{}
	for _, name := range strings.Fields(string(out)) {
		services[name] = map[string]any{"restart": "no", "deploy": map[string]any{"restart_policy": map[string]string{"condition": "none"}}}
	}
	if len(services) == 0 {
		return "", errors.New("Guarded project has no services.")
	}
	f, err := os.CreateTemp(folder, ".watchdog-*.json")
	if err != nil {
		return "", err
	}
	if err = json.NewEncoder(f).Encode(map[string]any{"services": services}); err == nil {
		err = f.Close()
	} else {
		f.Close()
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// ProjectExists accepts only the same trusted saved project used by manual starts.
func (m *Manager) ProjectExists(name, storage string) error {
	_, err := m.project(name, storage)
	return err
}
