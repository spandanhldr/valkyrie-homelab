package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Project is a Compose project saved on the boot USB or a data disk (or in RAM).
type Project struct {
	Name       string `json:"name"`
	Storage    string `json:"storage"`
	Label      string `json:"label"`
	Path       string `json:"path"`
	Restore    bool   `json:"restore"`
	Containers int    `json:"containers"`
	Running    int    `json:"running"`
}

// counts asks Docker how many containers each Compose project has, and how many run.
func (m *Manager) counts() (map[string][2]int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := m.Command(ctx, "/", "ps", "-a", "--format", `{{.Label "com.docker.compose.project"}}	{{.State}}`)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, nil
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	got := map[string][2]int{}
	for _, line := range strings.Split(out.String(), "\n") {
		name, state, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || name == "" {
			continue
		}
		c := got[name]
		c[0]++
		if state == "running" {
			c[1]++
		}
		got[name] = c
	}
	return got, true
}

// Projects lists every saved project folder on every usable storage.
func (m *Manager) Projects() ([]Project, bool) {
	labels := map[string]string{}
	for _, o := range m.Options() {
		labels[o.ID] = o.Label
	}
	counts, dockerOK := m.counts()
	out := []Project{}
	for _, kind := range m.kinds() { // RAM, the boot USB and data disks that are usable now
		base, err := m.Base(kind)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			folder := filepath.Join(base, e.Name())
			if !e.IsDir() || !ProjectRE.MatchString(e.Name()) || m.trusted(folder) != nil {
				continue
			}
			if st, err := os.Lstat(filepath.Join(folder, "compose.yaml")); err != nil || !st.Mode().IsRegular() {
				continue
			}
			p := Project{Name: e.Name(), Storage: kind, Label: labels[kind], Path: folder}
			if st, err := os.Lstat(filepath.Join(folder, ".restore")); err == nil && st.Mode().IsRegular() {
				p.Restore = true
			}
			c := counts[e.Name()]
			p.Containers, p.Running = c[0], c[1]
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, dockerOK
}

// project finds a saved project and checks its files the same way a restore does.
func (m *Manager) project(name, kind string) (string, error) {
	if !ProjectRE.MatchString(name) {
		return "", errors.New("Unknown project.")
	}
	if kind != "ram" && kind != "usb" && !isDisk(kind) {
		return "", errors.New("Choose a storage.")
	}
	base, err := m.Base(kind)
	if err != nil {
		return "", errors.New("That storage is not available: " + err.Error())
	}
	folder := filepath.Join(base, name)
	for _, p := range []string{folder, filepath.Join(folder, "compose.yaml")} {
		if err := m.trusted(p); err != nil {
			return "", fmt.Errorf("Project %s is not saved on that storage.", name)
		}
	}
	return folder, nil
}

// Actions on saved projects. "start", "stop", "down" and "delete" run as a background job
// whose output shows on the Docker install page; "restore-on" and "restore-off" finish
// before returning.
var ProjectActions = map[string]bool{"start": true, "stop": true, "down": true, "restore-on": true, "restore-off": true, "delete": true}

func (m *Manager) Act(name, kind, action string) error {
	if !ProjectActions[action] {
		return errors.New("Unknown action.")
	}
	folder, err := m.project(name, kind)
	if err != nil {
		return err
	}
	marker := filepath.Join(folder, ".restore")
	switch action {
	case "restore-on":
		if kind == "ram" {
			return errors.New("RAM projects cannot start after a reboot.")
		}
		f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		return f.Close()
	case "restore-off":
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if action == "start" && m.GuardReady != nil {
		if err := m.GuardReady(name, kind); err != nil {
			return err
		}
	}
	if action == "delete" {
		return m.Delete([]Ref{{Project: name, Storage: kind}}, false)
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
	m.status = Status{Project: name, Phase: map[string]string{"start": "Starting", "stop": "Stopping", "down": "Removing containers"}[action], Running: true}
	m.mu.Unlock()
	compose := []string{"compose", "--ansi", "never", "--progress", "plain", "-p", name, "-f", "compose.yaml"}
	switch action {
	case "start":
		go func() {
			defer m.set(func(s *Status) { s.Running = false })
			m.deploy(name, kind, nil, false)
		}()
	case "stop", "down":
		go func() {
			defer m.set(func(s *Status) { s.Running = false })
			m.log("Project directory: " + folder + "\n")
			if code := m.run(folder, append(compose, action)); code != 0 {
				m.set(func(s *Status) { s.Phase = fmt.Sprintf("%s failed (exit %d)", action, code) })
				return
			}
			m.set(func(s *Status) { s.Phase = map[string]string{"stop": "Stopped", "down": "Containers removed"}[action] })
		}()
	}
	return nil
}

// Ref names a saved project on a storage.
type Ref struct {
	Project string `json:"project"`
	Storage string `json:"storage"`
}

// Delete removes saved projects one after another in one background job: their containers
// and networks ("docker compose down"), then their folders (compose.yaml and bind-mounted
// data such as ./data). With purge, the project's named volumes and its images go too,
// which frees the most space; an image another container still uses is kept.
func (m *Manager) Delete(refs []Ref, purge bool) error {
	if len(refs) == 0 || len(refs) > 50 {
		return errors.New("Choose between 1 and 50 projects.")
	}
	folders := make([]string, len(refs))
	seen := map[string]bool{}
	for i, r := range refs {
		if m.Guarded != nil && m.Guarded(r.Project, r.Storage) {
			return errors.New("Detach the project from Watchdog before deleting it.")
		}
		folder, err := m.project(r.Project, r.Storage)
		if err != nil {
			return err
		}
		if seen[folder] {
			return errors.New("A project is listed twice.")
		}
		seen[folder], folders[i] = true, folder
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
	title := refs[0].Project
	if len(refs) > 1 {
		title = fmt.Sprintf("%d projects", len(refs))
	}
	m.status = Status{Project: title, Phase: "Deleting", Running: true}
	m.mu.Unlock()
	go func() {
		defer m.set(func(s *Status) { s.Running = false })
		var failed []string
		for i, r := range refs {
			folder := folders[i]
			m.set(func(s *Status) { s.Phase = fmt.Sprintf("Deleting %s (%d of %d)", r.Project, i+1, len(refs)) })
			m.log(fmt.Sprintf("== %s: %s\n", r.Project, folder))
			compose := []string{"compose", "--ansi", "never", "--progress", "plain", "-p", r.Project, "-f", "compose.yaml"}
			var images []string
			if purge {
				out, _ := m.output(folder, append(compose, "config", "--images"))
				images = strings.Fields(out)
			}
			down := append(compose, "down", "--remove-orphans")
			if purge {
				down = append(down, "--volumes")
			}
			if code := m.run(folder, down); code != 0 {
				m.log(fmt.Sprintf("docker compose down exited with code %d; %s was not deleted.\n\n", code, r.Project))
				failed = append(failed, r.Project)
				continue
			}
			for _, img := range images {
				if m.run(folder, []string{"image", "rm", img}) != 0 {
					m.log("Kept image " + img + " (another container uses it, or it is already gone).\n")
				}
			}
			if err := os.RemoveAll(folder); err != nil {
				m.log("Could not delete the folder: " + err.Error() + "\n\n")
				failed = append(failed, r.Project)
				continue
			}
			m.log("Deleted " + folder + "\n\n")
		}
		m.set(func(s *Status) {
			s.Done = len(refs) - len(failed)
			if len(failed) > 0 {
				s.Phase = "Delete failed for " + strings.Join(failed, ", ")
			} else {
				s.Phase = "Deleted"
			}
		})
	}()
	return nil
}

// output runs a docker command and returns what it printed (stdout only).
func (m *Manager) output(dir string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := m.Command(ctx, dir, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, nil
	err := cmd.Run()
	return out.String(), err
}
