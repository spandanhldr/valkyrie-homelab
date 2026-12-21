package vm

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Job is one long VM operation (snapshot, revert, clone) shown on the page.
type Job struct {
	Kind     string  `json:"kind"`
	VM       string  `json:"vm"`
	Phase    string  `json:"phase"`
	Running  bool    `json:"running"`
	Error    string  `json:"error"`
	Progress float64 `json:"progress"` // 0-100, -1 unknown
	Started  int64   `json:"started"`
}

func (m *Manager) JobStatus() Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.job
}

func (m *Manager) setJob(f func(j *Job)) {
	m.mu.Lock()
	f(&m.job)
	m.mu.Unlock()
}

// runJob starts fn in the background; only one job runs at a time.
func (m *Manager) runJob(kind, vm string, fn func() error) error {
	m.mu.Lock()
	if m.job.Running {
		m.mu.Unlock()
		return fmt.Errorf("Wait for the current %s of %s to finish.", m.job.Kind, m.job.VM)
	}
	if b := m.busy[vm]; b != "" {
		m.mu.Unlock()
		return fmt.Errorf("%s is busy: %s.", vm, b)
	}
	m.job = Job{Kind: kind, VM: vm, Phase: "Starting", Running: true, Progress: -1, Started: time.Now().Unix()}
	m.busy[vm] = kind
	m.mu.Unlock()
	go func() {
		err := fn()
		m.mu.Lock()
		delete(m.busy, vm)
		m.job.Running = false
		if err != nil {
			m.job.Error, m.job.Phase = err.Error(), "Failed"
			log.Printf("VM %s %s failed: %v", vm, kind, err)
		} else {
			m.job.Phase, m.job.Progress = "Done", 100
		}
		m.mu.Unlock()
	}()
	return nil
}

// ------------------------------------------------------------- snapshots ---

var snapRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)

type Snapshot struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parent      string `json:"parent"`
	Created     int64  `json:"created"`
	State       string `json:"state"` // VM state when taken: running, shutoff…
	Memory      bool   `json:"memory"`
	Current     bool   `json:"current"`
}

func snapshotNames(vm string) []string {
	out, err := virsh("snapshot-list", vm, "--name", "--topological")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

func (m *Manager) Snapshots(name string) ([]Snapshot, error) {
	if _, _, err := m.load(name); err != nil {
		return nil, err
	}
	cur, _ := virsh("snapshot-current", name, "--name")
	cur = strings.TrimSpace(cur)
	list := []Snapshot{}
	for _, s := range snapshotNames(name) {
		out, err := virsh("snapshot-dumpxml", name, s)
		if err != nil {
			continue
		}
		x, err := ParseXML([]byte(out))
		if err != nil {
			continue
		}
		created, _ := strconv.ParseInt(text(x, "creationTime"), 10, 64)
		snap := Snapshot{Name: s, Description: text(x, "description"), Parent: text(x, "parent/name"), Created: created,
			State: text(x, "state"), Current: s == cur}
		if mem := x.Find("memory"); mem != nil && mem.Attr("snapshot") == "external" {
			snap.Memory = true
		}
		list = append(list, snap)
	}
	return list, nil
}

// saveSnapshots copies libvirt's snapshot records (kept in RAM) to the VM's folder. When
// libvirt can't be asked, the saved records are left alone rather than wiped.
func (m *Manager) saveSnapshots(name, dir string) {
	sdir := filepath.Join(dir, "snapshots")
	if err := os.MkdirAll(sdir, 0o711); err != nil {
		log.Printf("Snapshots of %s: %v", name, err)
		return
	}
	os.Chmod(sdir, 0o711)
	out, err := virsh("snapshot-list", name, "--name", "--topological")
	if err != nil {
		log.Printf("Snapshots of %s not saved: %v", name, err)
		return
	}
	names := strings.Fields(out)
	keep := map[string]bool{"order": true, "current": true}
	saved := []string{}
	for _, s := range names {
		x, err := virsh("snapshot-dumpxml", name, s, "--security-info")
		if err == nil {
			err = writeAtomic(filepath.Join(sdir, s+".xml"), []byte(x))
		}
		if err != nil {
			log.Printf("Snapshot %s of %s not saved: %v", s, name, err)
			if _, e := os.Stat(filepath.Join(sdir, s+".xml")); e != nil {
				continue // nothing to restore it from
			}
		}
		saved = append(saved, s)
		keep[s+".xml"] = true
	}
	if err := writeAtomic(filepath.Join(sdir, "order"), []byte(strings.Join(saved, "\n"))); err != nil {
		log.Printf("Snapshots of %s not saved: %v", name, err)
		return
	}
	cur, _ := virsh("snapshot-current", name, "--name")
	if err := writeAtomic(filepath.Join(sdir, "current"), []byte(strings.TrimSpace(cur))); err != nil {
		log.Printf("Current snapshot of %s not saved: %v", name, err)
	}
	entries, _ := os.ReadDir(sdir)
	for _, e := range entries {
		if !keep[e.Name()] && strings.HasSuffix(e.Name(), ".xml") {
			os.Remove(filepath.Join(sdir, e.Name()))
		}
	}
	if err := m.saveCopy(name, dir); err != nil {
		log.Printf("Copy of %s's settings not saved: %v", name, err)
	}
}

// writeAtomic replaces a file in one step, so a crash or full disk never leaves half of it.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// restoreSnapshots gives libvirt its snapshot records back after a reboot.
func (m *Manager) restoreSnapshots(name, dir string) {
	sdir := filepath.Join(dir, "snapshots")
	order, err := os.ReadFile(filepath.Join(sdir, "order"))
	if err != nil || len(snapshotNames(name)) > 0 {
		return
	}
	for _, s := range strings.Fields(string(order)) {
		if !snapRE.MatchString(s) {
			continue
		}
		if _, err := virsh("snapshot-create", name, filepath.Join(sdir, s+".xml"), "--redefine"); err != nil {
			log.Printf("Snapshot %s of %s: %v", s, name, err)
		}
	}
	if cur := readTrim(filepath.Join(sdir, "current")); snapRE.MatchString(cur) {
		virsh("snapshot-current", name, cur)
	}
}

// CreateSnapshot takes an external snapshot: disks get a new overlay file, the old image
// stays as it was. A running VM's memory is saved too: reverting resumes it where it was.
func (m *Manager) CreateSnapshot(name, snap, desc string) error {
	if !snapRE.MatchString(snap) {
		return errors.New("Snapshot name: letters, digits, dot, dash and underscore, up to 40.")
	}
	if len(desc) > 500 {
		return errors.New("Description: up to 500 characters.")
	}
	dom, f, err := m.load(name)
	if err != nil {
		return err
	}
	for _, s := range snapshotNames(name) {
		if s == snap {
			return errors.New("A snapshot with this name exists.")
		}
	}
	// libvirt can only revert a running VM's snapshot that includes its memory, so a
	// running VM is always saved with its memory and a stopped one disk-only.
	running := m.Running(name)
	memory := running // a running VM always saves memory: a disk-only snapshot of it could not be reverted
	if running {
		// The running VM's disks (saved changes may add disks that exist after a restart only).
		if live, err := dumpXML(name, false); err == nil {
			dom = live
		}
	}
	if dom.Find("devices/hostdev") != nil && memory {
		return errors.New("A VM with passed-through devices cannot save its memory: shut it down, then take the snapshot.")
	}
	args := []string{"snapshot-create-as", "--domain", name, "--name", snap, "--atomic"}
	if desc != "" {
		args = append(args, "--description", desc)
	}
	if memory {
		os.MkdirAll(filepath.Join(f.path, "snapshots"), 0o711)
		os.Chmod(filepath.Join(f.path, "snapshots"), 0o711) // QEMU writes the memory file
		args = append(args, "--memspec", "file="+filepath.Join(f.path, "snapshots", snap+".mem")+",snapshot=external")
	} else {
		args = append(args, "--disk-only")
	}
	disks := 0
	for _, d := range dom.Find("devices").All("disk") {
		t, src := d.Find("target"), d.Find("source")
		if t == nil {
			continue
		}
		if d.Attr("device") != "disk" || d.Find("readonly") != nil || src == nil || src.Attr("file") == "" {
			args = append(args, "--diskspec", t.Attr("dev")+",snapshot=no")
			continue
		}
		base := strings.TrimSuffix(filepath.Base(src.Attr("file")), ".qcow2")
		base = strings.Split(base, ".")[0] // disk.snap1.qcow2 → disk
		args = append(args, "--diskspec", t.Attr("dev")+",snapshot=external,file="+filepath.Join(f.path, base+"."+snap+".qcow2"))
		disks++
	}
	if disks == 0 {
		return errors.New("This VM has no disk to snapshot.")
	}
	return m.runJob("snapshot", name, func() error {
		m.setJob(func(j *Job) { j.Phase = "Taking snapshot " + snap })
		_, err := virshT(30*time.Minute, args...)
		m.saveSnapshots(name, f.path)
		return err
	})
}

func (m *Manager) RevertSnapshot(name, snap string) error {
	_, f, err := m.load(name)
	if err != nil {
		return err
	}
	list, _ := m.Snapshots(name)
	var s *Snapshot
	for i := range list {
		if list[i].Name == snap {
			s = &list[i]
		}
	}
	if s == nil {
		return errors.New("No such snapshot.")
	}
	if m.Running(name) && !s.Memory {
		return errors.New("Shut the VM down first: this snapshot has no memory state.")
	}
	return m.runJob("revert", name, func() error {
		m.setJob(func(j *Job) { j.Phase = "Reverting to " + snap })
		_, err := virshT(30*time.Minute, "snapshot-revert", name, snap)
		m.saveSnapshots(name, f.path)
		if err == nil && !m.Running(name) {
			if dom, err := dumpXML(name, true); err == nil {
				m.netDown(name, dom)
			}
		} else if err == nil {
			if dom, err := dumpXML(name, true); err == nil {
				m.netUp(name, dom)
			}
		}
		return err
	})
}

// DeleteSnapshot merges the snapshot's changes so the VM stays as it is now.
func (m *Manager) DeleteSnapshot(name, snap string) error {
	_, f, err := m.load(name)
	if err != nil {
		return err
	}
	found := false
	for _, s := range snapshotNames(name) {
		found = found || s == snap
	}
	if !found {
		return errors.New("No such snapshot.")
	}
	return m.runJob("delete snapshot", name, func() error {
		m.setJob(func(j *Job) { j.Phase = "Deleting snapshot " + snap + " (merging disk changes)" })
		_, err := virshT(60*time.Minute, "snapshot-delete", name, snap)
		if err == nil {
			os.Remove(filepath.Join(f.path, "snapshots", snap+".mem"))
		}
		m.saveSnapshots(name, f.path)
		return err
	})
}

// ----------------------------------------------------------------- clone ---

var progressRE = regexp.MustCompile(`\((\d+(?:\.\d+)?)/100%\)`)

// convert copies an image chain into one new qcow2 (flattening snapshots), with progress.
func (m *Manager) convert(src, dst string, part, parts int) error {
	cmd := exec.Command(QEMUImg, "convert", "-p", "-U", "-O", "qcow2", src, dst)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	r := bufio.NewReader(out)
	for {
		chunk, err := r.ReadString('\r')
		if mm := progressRE.FindStringSubmatch(chunk); mm != nil {
			v, _ := strconv.ParseFloat(mm[1], 64)
			m.setJob(func(j *Job) { j.Progress = (float64(part) + v/100) / float64(parts) * 100 })
		}
		if err != nil {
			break
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("qemu-img convert: %s", strings.TrimSpace(stderr.String()))
	}
	return os.Chmod(dst, 0o600)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, _ := in.Stat()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && st != nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			os.Chown(dst, int(sys.Uid), int(sys.Gid))
		}
	}
	return err
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			if sys, ok := info.Sys().(*syscall.Stat_t); ok {
				os.Chown(target, int(sys.Uid), int(sys.Gid))
			}
			return nil
		}
		return copyFile(p, target)
	})
}

// Clone copies a stopped VM: disks are flattened (snapshots are not copied), network
// cards get new MAC addresses, routed cards become NAT and port forwards are dropped
// (they would clash with the original).
func (m *Manager) Clone(src, dst, storage string) error {
	if err := m.blocked(); err != nil {
		return err
	}
	if !NameRE.MatchString(dst) || dst == "iso" {
		return errors.New(`New name: lowercase letters, digits and hyphens, up to 31 characters (not "iso").`)
	}
	dom, f, err := m.load(src)
	if err != nil {
		return err
	}
	if m.Running(src) {
		return errors.New("Shut the VM down before cloning it.")
	}
	if err := m.setBusy(dst, "being created"); err != nil {
		return errors.New("A VM with this name is being created or changed.")
	}
	claimed := true
	defer func() {
		if claimed {
			m.setBusy(dst, "")
		}
	}()
	if _, err := m.find(dst); err == nil || definedNames()[dst] {
		return errors.New("A VM with this name already exists.")
	}
	if storage == "" {
		storage = f.kind
	}
	if id, ok := storageID(storage); ok {
		storage = id
	}
	caps := m.Capabilities()
	if !validStore(storage) || !caps.Stores[storage] {
		return errors.New("Choose available storage for the copy.")
	}
	root, err := m.StoreRoot(storage)
	if err != nil {
		return err
	}
	hw := m.hardware(dom)
	var need int64
	for _, d := range hw.Disks {
		if d.Device == "disk" {
			need += int64(d.Used)
		}
	}
	if need+gib > freeBytes(root) {
		return fmt.Errorf("Not enough space on %s: the disks use %s.", storeName(storage), human(need))
	}
	os.Mkdir(root, 0o711)
	dir := filepath.Join(root, dst)
	if err := os.Mkdir(dir, 0o711); err != nil {
		return err
	}
	os.Chmod(dir, 0o711)
	err = m.runJob("clone", src, func() error {
		defer m.setBusy(dst, "") // the name stays claimed until the copy is done
		fail := func(e error) error { os.RemoveAll(dir); return e }
		nd := dom.Clone()
		nd.Ensure("name").Text = dst
		nd.RemoveAll("uuid")
		for i := range hw.NICs {
			hw.NICs[i].MAC, hw.NICs[i].Forwards = "", []Forward{}
			if hw.NICs[i].Mode == "nat" || hw.NICs[i].Mode == "routed" {
				hw.NICs[i].Mode, hw.NICs[i].IP = "nat", ""
			}
		}
		hw.Name, hw.Storage, hw.Autostart = dst, storage, false
		meta := readMeta(dom)
		meta.Storage, meta.Created, meta.Autostart = storage, nowUnix(), false
		for i := range hw.Disks {
			hw.Disks[i].SizeGB = 0 // never resize while cloning
		}
		if _, err := m.apply(nd, hw, dir, meta, caps, false); err != nil {
			return fail(err)
		}
		// Copy each disk (its current state) into the new folder.
		var disks []*Node
		for _, d := range nd.Find("devices").All("disk") {
			if s := d.Find("source"); d.Attr("device") == "disk" && s != nil && s.Attr("file") != "" {
				disks = append(disks, d)
			}
		}
		for i, d := range disks {
			s := d.Find("source")
			name := "disk.qcow2"
			if i > 0 {
				name = fmt.Sprintf("disk-%d.qcow2", i+1)
			}
			target := filepath.Join(dir, name)
			m.setJob(func(j *Job) { j.Phase = fmt.Sprintf("Copying disk %d of %d to %s", i+1, len(disks), dst) })
			if err := m.convert(s.Attr("file"), target, i, len(disks)); err != nil {
				return fail(err)
			}
			s.SetAttr("file", target)
			d.RemoveAll("backingStore")
			if drv := d.Find("driver"); drv != nil {
				drv.SetAttr("type", "qcow2")
			}
		}
		m.setJob(func(j *Job) { j.Phase = "Copying firmware variables and TPM"; j.Progress = 99 })
		if isFile(filepath.Join(f.path, "nvram.fd")) {
			if err := copyFile(filepath.Join(f.path, "nvram.fd"), filepath.Join(dir, "nvram.fd")); err != nil {
				return fail(err)
			}
		}
		if st, err := os.Stat(filepath.Join(f.path, "tpm")); err == nil && st.IsDir() {
			if err := copyDir(filepath.Join(f.path, "tpm"), filepath.Join(dir, "tpm")); err != nil {
				return fail(err)
			}
		}
		m.assignNATIPs(nd, dst)
		if err := m.defineFilter(dst, readMeta(nd).Firewall); err != nil {
			return fail(err)
		}
		if err := m.define(nd, dir, false); err != nil {
			virsh("nwfilter-undefine", FilterName(dst))
			return fail(err)
		}
		m.syncNetworks()
		log.Printf("Cloned VM %s to %s on %s", src, dst, storage)
		return nil
	})
	if err != nil {
		os.RemoveAll(dir) // the job never started: don't leave an empty folder behind
		return err
	}
	claimed = false // released by the job
	return nil
}
