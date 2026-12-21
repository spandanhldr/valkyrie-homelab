package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"valkyrie.local/system-agent/internal/storage"
)

// Use is a VM that lives on a disk being moved, or points at files on it (an ISO or an
// extra disk image).
type Use struct {
	Name    string `json:"name"`
	Folder  string `json:"folder"`
	Running bool   `json:"running"`
	Stored  bool   `json:"stored"` // its folder is on the disk
	Refs    bool   `json:"refs"`   // it names files on the disk from elsewhere
}

// Uses lists the VMs affected by moving the disk mounted at root.
func (m *Manager) Uses(root string) []Use {
	out := []Use{}
	for _, f := range m.dirs() {
		u := Use{Name: filepath.Base(f.path), Folder: f.path, Stored: storage.Under(f.path, root)}
		if !u.Stored {
			for _, p := range vmFiles(f.path) {
				if data, err := os.ReadFile(p); err == nil {
					if _, n := storage.ReplaceRoot(string(data), root, root+"\x00"); n > 0 {
						u.Refs = true
					}
				}
			}
		}
		if u.Stored || u.Refs {
			u.Running = m.Running(u.Name)
			out = append(out, u)
		}
	}
	return out
}

// vmFiles are a VM's files that name host paths: its domain XML and saved snapshots.
func vmFiles(dir string) []string {
	out := []string{filepath.Join(dir, "domain.xml")}
	snaps, _ := filepath.Glob(filepath.Join(dir, "snapshots", "*.xml"))
	return append(out, snaps...)
}

// Hold marks VMs as busy so nothing else changes them; the returned function releases them.
func (m *Manager) Hold(names []string, why string) (func(), error) {
	var held []string
	for _, n := range names {
		if err := m.setBusy(n, why); err != nil {
			for _, h := range held {
				m.setBusy(h, "")
			}
			return nil, err
		}
		held = append(held, n)
	}
	return func() {
		for _, h := range held {
			m.setBusy(h, "")
		}
	}, nil
}

// ShutdownWait asks a VM to shut down, waits, and turns it off if it does not.
func (m *Manager) ShutdownWait(name string, wait time.Duration) error {
	if !m.Running(name) {
		return nil
	}
	if domState(name) == "paused" {
		virsh("resume", name)
	}
	virsh("shutdown", name, "--mode", "acpi")
	end := time.Now().Add(wait)
	for time.Now().Before(end) {
		if !m.Running(name) {
			m.afterStop(name)
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	if _, err := virsh("destroy", name); err != nil && m.Running(name) {
		return fmt.Errorf("%s did not stop: %v", name, err)
	}
	m.afterStop(name)
	return nil
}

// RewriteFiles changes the paths on root in a VM folder's files to newRoot, and its storage
// from oldKind to newKind when the folder itself moved. Originals are kept as
// <file>.before-migration. It returns the files changed.
func RewriteFiles(dir, root, newRoot, oldKind, newKind string) ([]string, error) {
	var changed []string
	for _, p := range vmFiles(dir) {
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return changed, err
		}
		out, n := storage.ReplaceRoot(string(data), root, newRoot)
		if oldKind != "" && filepath.Base(p) == "domain.xml" {
			old := "<valkyrie:storage>" + oldKind + "</valkyrie:storage>"
			if strings.Contains(out, old) {
				out = strings.Replace(out, old, "<valkyrie:storage>"+newKind+"</valkyrie:storage>", 1)
				n++
			}
		}
		if n == 0 {
			continue
		}
		if err := os.WriteFile(p+".before-migration", data, 0o600); err != nil {
			return changed, err
		}
		if err := writeAtomic(p, []byte(out)); err != nil {
			return changed, err
		}
		changed = append(changed, p)
	}
	return changed, nil
}

// UnrewriteFiles puts back what RewriteFiles changed.
func UnrewriteFiles(files []string) {
	for _, p := range files {
		if data, err := os.ReadFile(p + ".before-migration"); err == nil {
			writeAtomic(p, data)
			os.Remove(p + ".before-migration")
		}
	}
}

// Redefine replaces libvirt's definition of a stopped VM with the one in its folder (after
// the folder moved or its paths changed), with its snapshots and firewall.
func (m *Manager) Redefine(name string) error {
	if m.Running(name) {
		return errors.New(name + " is running")
	}
	if definedNames()[name] {
		if _, err := virsh("undefine", name, "--keep-nvram", "--snapshots-metadata", "--checkpoints-metadata"); err != nil {
			return err
		}
	}
	f, err := m.find(name)
	if err != nil {
		return err
	}
	if err := m.defineFile(f); err != nil {
		return err
	}
	m.restoreSnapshots(name, f.path)
	if dom, err := dumpXML(name, true); err == nil {
		if err := m.defineFilter(name, readMeta(dom).Firewall); err != nil {
			return fmt.Errorf("firewall: %v", err)
		}
	}
	m.mu.Lock()
	delete(m.errs, name)
	m.mu.Unlock()
	return nil
}

func (m *Manager) blocked() error {
	if m.Blocked != nil {
		if why := m.Blocked(); why != "" {
			return errors.New(why)
		}
	}
	return nil
}

// Rebased is a disk image whose backing file path was changed.
type Rebased struct {
	File, Backing, Format string // Backing: the path it had before
}

// RebaseImages changes, inside every qcow2 image of a VM folder, a backing file path on root
// to the same path under newRoot. Snapshot overlays name their base image by its full path
// inside the image itself, so a moved VM would not start otherwise. Only the image header
// changes (qemu-img rebase -u); the data is not touched.
func RebaseImages(dir, root, newRoot string) ([]Rebased, error) {
	var done []Rebased
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(p, ".qcow2") {
			return nil
		}
		out, err := run(QEMUImg, "info", "-U", "--output=json", p)
		if err != nil {
			return nil // not an image QEMU can read: nothing to rebase
		}
		var info struct {
			Backing string `json:"backing-filename"`
			Format  string `json:"backing-filename-format"`
		}
		if json.Unmarshal([]byte(out), &info) != nil || info.Backing == "" {
			return nil
		}
		nb, n := storage.ReplaceRoot(info.Backing, root, newRoot)
		if n == 0 || nb == info.Backing {
			return nil
		}
		args := []string{"rebase", "-u", "-b", nb}
		if info.Format != "" {
			args = append(args, "-F", info.Format)
		}
		if _, err := run(append([]string{QEMUImg}, append(args, p)...)...); err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		done = append(done, Rebased{File: p, Backing: info.Backing, Format: info.Format})
		return nil
	})
	return done, err
}

// Unrebase puts back the backing file paths RebaseImages changed.
func Unrebase(list []Rebased) {
	for _, r := range list {
		args := []string{"rebase", "-u", "-b", r.Backing}
		if r.Format != "" {
			args = append(args, "-F", r.Format)
		}
		run(append([]string{QEMUImg}, append(args, r.File)...)...)
	}
}
