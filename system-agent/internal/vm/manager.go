package vm

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"valkyrie.local/system-agent/internal/lan"
)

type Manager struct {
	Paths   Paths
	mu      sync.Mutex
	errs    map[string]string
	pending map[string]bool       // configuration changed while running: applies after a restart
	cpu     map[string][3]float64 // last sample: time, cpu ns, percent (-1 = unknown)
	stop    bool
	busy    map[string]string       // long operation per VM (clone, snapshot…)
	balloon map[string]time.Time    // when memory statistics were last switched on per VM
	listen  map[string]*listenCache // listening TCP ports inside each guest (guest agent)
	job     Job
	moves   map[string]*isoMove // ISO id → move in progress

	usbMu        sync.Mutex // boot USB kept writable while ISOs are written to it
	usbWriters   int
	usbRemounted bool

	fwMu        sync.Mutex // serializes host firewall reconciliation
	firewallLAN string
	lvMu        sync.Mutex
	lvChecked   time.Time
	lvErr       error
	models      []string
	videos      map[string]bool // video models this QEMU build offers (nil: unknown)
	videoLogged map[string]bool
	Notify      func(level, key, title, body string) // dashboard notifications
	Blocked     func() string                        // a disk migration: no new VMs or ISOs
	GuardReady  func(name string) error              // the Watchdog: not while a dependency is down
}

func New() *Manager {
	return &Manager{Paths: DefaultPaths(), errs: map[string]string{}, pending: map[string]bool{}, cpu: map[string][3]float64{},
		busy: map[string]string{}, moves: map[string]*isoMove{}}
}

// libvirtUp is a cached check (every request asks for capabilities).
func (m *Manager) libvirtUp() error {
	m.lvMu.Lock()
	defer m.lvMu.Unlock()
	if time.Since(m.lvChecked) < 10*time.Second {
		return m.lvErr
	}
	m.lvChecked = time.Now()
	if _, err := os.Stat(Virsh); err != nil {
		m.lvErr = errors.New("libvirt is not installed. Re-run the installer with the vm component.")
	} else if _, err := virshT(8*time.Second, "version"); err != nil {
		m.lvErr = errors.New("libvirt is not running: doas rc-service libvirtd start")
	} else {
		m.lvErr = nil
	}
	return m.lvErr
}

// find returns the folder of a VM.
func (m *Manager) find(name string) (folder, error) {
	if !NameRE.MatchString(name) {
		return folder{}, errors.New("No such VM")
	}
	for _, f := range m.dirs() {
		if filepath.Base(f.path) == name {
			if err := m.trusted(f.path); err != nil {
				return folder{}, err
			}
			return f, nil
		}
	}
	return folder{}, errors.New("No such VM (is its disk mounted?)")
}

// load returns the persistent domain XML, defining it from the folder copy if libvirt
// does not know it (after a reboot, or when its disk was mounted later).
func (m *Manager) load(name string) (*Node, folder, error) {
	f, err := m.find(name)
	if err != nil {
		return nil, f, err
	}
	if err := m.libvirtUp(); err != nil {
		return nil, f, err
	}
	dom, err := dumpXML(name, true)
	if err != nil {
		if err := m.defineFile(f); err != nil {
			return nil, f, err
		}
		if dom, err = dumpXML(name, true); err != nil {
			return nil, f, err
		}
	}
	return dom, f, nil
}

func (m *Manager) defineFile(f folder) error {
	data, err := os.ReadFile(filepath.Join(f.path, "domain.xml"))
	if err != nil {
		return err
	}
	dom, err := ParseXML(data)
	if err != nil {
		return err
	}
	if text(dom, "name") != filepath.Base(f.path) {
		return fmt.Errorf("%s/domain.xml names a different VM", f.path)
	}
	return m.define(dom, f.path, false)
}

// define hands the XML to libvirt and keeps the copy in the VM's folder.
func (m *Manager) define(dom *Node, dir string, validate bool) error {
	err := m.withXMLFile(dom.String(), func(path string) error {
		args := []string{"define", path}
		if validate {
			args = append(args, "--validate")
		}
		_, err := virsh(args...)
		return err
	})
	if err != nil {
		return err
	}
	return m.saveCopy(text(dom, "name"), dir)
}

func (m *Manager) saveCopy(name, dir string) error {
	out, err := virsh("dumpxml", "--inactive", "--security-info", name)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "domain.xml.tmp")
	if err := os.WriteFile(tmp, []byte(out), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "domain.xml"))
}

func (m *Manager) state(name string) string {
	switch s := domState(name); s {
	case "shut off", "":
		return "stopped"
	case "in shutdown":
		return "shutting down"
	case "pmsuspended":
		return "suspended"
	default:
		return s
	}
}

func (m *Manager) Running(name string) bool {
	s := m.state(name)
	return s != "stopped"
}

func (m *Manager) setBusy(name, what string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.busy[name]; b != "" && what != "" {
		return fmt.Errorf("%s is busy: %s.", name, b)
	}
	if what == "" {
		delete(m.busy, name)
	} else {
		m.busy[name] = what
	}
	return nil
}

// ---------------------------------------------------------------- create ---

// CreateInput is the New VM form; everything else is set in the hardware editor.
type CreateInput struct {
	Name     string         `json:"name"`
	Storage  string         `json:"storage"`
	OS       string         `json:"os"`
	CPUs     int            `json:"cpus"`
	Memory   int            `json:"memory"`
	DiskGB   int            `json:"disk_gb"`
	ISO      string         `json:"iso"`
	Network  string         `json:"network"`
	Firmware string         `json:"firmware"`
	IP       string         `json:"ip"`
	Options  *CreateOptions `json:"options,omitempty"`
}

// CreateOptions holds the independent hardware choices. Requests without options
// retain the legacy presets for older dashboard releases and API clients.
type CreateOptions struct {
	SecureBoot *bool  `json:"secure_boot,omitempty"`
	TPM        bool   `json:"tpm"`
	DiskBus    string `json:"disk_bus"`
	NICModel   string `json:"nic_model"`
	Clock      string `json:"clock"`
	Video      string `json:"video"`
	Sound      string `json:"sound"`
	HyperV     bool   `json:"hyperv"`
	Autostart  bool   `json:"autostart"`
}

// preset fills the hardware for a new VM.
func preset(in CreateInput, caps Caps) *Hardware {
	win := in.OS == "windows"
	mode := "maximum"
	if caps.KVM {
		mode = "host-passthrough"
	}
	hw := &Hardware{Name: in.Name, OS: "linux", Machine: "q35", Firmware: "bios", CPU: CPU{Sockets: 1, Cores: max(1, in.CPUs), Threads: 1, Mode: mode},
		Memory: in.Memory, Video: "virtio", Display: true, Sound: "none", USB: "qemu-xhci", Tablet: true, GuestAgent: true, Clock: "utc",
		Storage: in.Storage, HostDevs: []HostDev{}}
	if in.Firmware == "uefi" {
		hw.Firmware = "uefi"
	}
	diskBus, nicModel := "virtio", "virtio"
	if win {
		hw.OS = "windows"
	}
	if opt := in.Options; opt != nil {
		hw.SecureBoot = hw.Firmware == "uefi" && caps.SecureBoot
		if opt.SecureBoot != nil {
			hw.SecureBoot = *opt.SecureBoot
		}
		hw.TPM, hw.HyperV, hw.Autostart = opt.TPM, opt.HyperV, opt.Autostart
		if opt.DiskBus != "" {
			diskBus = opt.DiskBus
		}
		if opt.NICModel != "" {
			nicModel = opt.NICModel
		}
		if opt.Video != "" {
			hw.Video = opt.Video
		}
		if opt.Sound != "" {
			hw.Sound = opt.Sound
		}
		if opt.Clock != "" {
			hw.Clock = opt.Clock
		}
	} else if win {
		hw.Firmware, hw.SecureBoot, hw.TPM = "uefi", caps.SecureBoot, caps.TPM
		hw.Video, hw.Sound, hw.Clock, hw.HyperV = "vga", "ich9", "localtime", caps.KVM
		diskBus, nicModel = "sata", "e1000e" // legacy preset: Windows inbox drivers
	}
	hw.Disks = []Disk{{Device: "disk", Bus: diskBus, SizeGB: float64(in.DiskGB), Cache: "writeback", Discard: true, Boot: 1}}
	hw.Disks = append(hw.Disks, Disk{Device: "cdrom", Bus: "sata", ISO: in.ISO, Cache: "writeback", ReadOnly: true, Boot: 2})
	if in.Network != "none" {
		mode := in.Network
		if mode == "" {
			mode = "nat"
		}
		hw.NICs = []NIC{{Model: nicModel, Mode: mode, IP: in.IP, LinkUp: true, Forwards: []Forward{}}}
	} else {
		hw.NICs = []NIC{}
	}
	return hw
}

func (m *Manager) Create(in CreateInput) error {
	if err := m.blocked(); err != nil {
		return err
	}
	if err := m.libvirtUp(); err != nil {
		return err
	}
	caps := m.Capabilities()
	if !NameRE.MatchString(in.Name) || in.Name == "iso" {
		return errors.New(`Name: lowercase letters, digits and hyphens, up to 31 characters (not "iso").`)
	}
	if id, ok := storageID(in.Storage); ok {
		in.Storage = id
	}
	if !validStore(in.Storage) || !caps.Stores[in.Storage] {
		return errors.New("Choose available storage: RAM, or a disk with a Linux filesystem mounted under /mnt (Disks → Mount).")
	}
	if in.OS != "windows" {
		in.OS = "linux"
	}
	// Claim the name first, so two requests can't both create (or clone into) it.
	if err := m.setBusy(in.Name, "being created"); err != nil {
		return errors.New("A VM with this name is being created or changed.")
	}
	defer m.setBusy(in.Name, "")
	if _, err := m.find(in.Name); err == nil || definedNames()[in.Name] {
		return errors.New("A VM with this name already exists.")
	}
	root, err := m.StoreRoot(in.Storage)
	if err != nil {
		return err
	}
	limit := freeBytes(root) / gib
	if in.Storage == "ram" {
		limit = min(limit, caps.MemAvailable/2/gib)
	}
	limit = max(1, limit)
	if in.DiskGB < 1 || int64(in.DiskGB) > limit {
		return fmt.Errorf("Disk size: 1 to %d GiB on %s.", limit, storeName(in.Storage))
	}
	if in.Options == nil && in.OS == "windows" && in.DiskGB < 32 {
		return errors.New("Windows needs a disk of at least 32 GiB (Windows 11: 64 GiB).")
	}
	if in.Options == nil && in.OS == "windows" && in.Memory < 2048 {
		return errors.New("Windows needs at least 2048 MiB of memory (Windows 11: 4096 MiB).")
	}
	if in.CPUs < 1 || in.CPUs > caps.CPUs {
		return fmt.Errorf("CPUs: 1 to %d.", caps.CPUs)
	}
	if opt := in.Options; opt != nil {
		if in.Firmware != "" && in.Firmware != "bios" && in.Firmware != "uefi" {
			return errors.New("Firmware: BIOS or UEFI.")
		}
		if opt.SecureBoot != nil && *opt.SecureBoot && in.Firmware != "uefi" {
			return errors.New("Secure Boot requires UEFI firmware.")
		}
		if opt.HyperV && !caps.KVM {
			return errors.New("Hyper-V enlightenments require KVM on this server.")
		}
	}
	hw := preset(in, caps)
	if in.Options == nil || in.Options.Video == "" {
		hw.Video = m.videoFor(hw.Video)
	}
	if err := m.checkHardware(hw, caps, false); err != nil {
		return err
	}
	if err := m.checkNetwork(hw); err != nil {
		return err
	}
	if err := os.Mkdir(root, 0o711); err != nil && !os.IsExist(err) {
		return err
	}
	os.Chmod(root, 0o711)
	dir := filepath.Join(root, in.Name)
	if err := os.Mkdir(dir, 0o711); err != nil {
		return err
	}
	os.Chmod(dir, 0o711) // the agent's umask is 077
	fail := func(e error) error { os.RemoveAll(dir); return e }
	dom := skeleton(in.Name, caps.KVM)
	meta := &Meta{Storage: in.Storage, OS: hw.OS, Created: nowUnix(), NICs: map[string]*NICMeta{}, Firewall: Firewall{PolicyIn: "accept", PolicyOut: "accept", Rules: []Rule{}}}
	p, err := m.apply(dom, hw, dir, meta, caps, false)
	if err != nil {
		return fail(err)
	}
	m.assignNATIPs(dom, in.Name)
	for _, c := range p.create {
		if _, err := run(QEMUImg, "create", "-q", "-f", "qcow2", c.path, fmt.Sprintf("%dM", int64(c.gb*1024))); err != nil {
			return fail(err)
		}
		os.Chmod(c.path, 0o600)
	}
	if err := m.defineFilter(in.Name, readMeta(dom).Firewall); err != nil {
		return fail(err)
	}
	if err := m.define(dom, dir, false); err != nil {
		virsh("nwfilter-undefine", FilterName(in.Name))
		return fail(err)
	}
	m.syncNetworks()
	m.reconcileFirewall()
	log.Printf("Created VM %s on %s", in.Name, in.Storage)
	return nil
}

// --------------------------------------------------------------- editing ---

// Hardware returns the editable view of a VM.
func (m *Manager) Hardware(name string) (*Hardware, error) {
	dom, f, err := m.load(name)
	if err != nil {
		return nil, err
	}
	hw := m.hardware(dom)
	hw.Storage = f.kind
	return hw, nil
}

// SetHardware saves the hardware editor. While the VM runs, the new configuration is
// stored and applies at the next start (like a pending change); a disk grows at once.
func (m *Manager) SetHardware(name string, hw *Hardware) error {
	if err := m.setBusy(name, "saving"); err != nil {
		return err
	}
	defer m.setBusy(name, "")
	dom, f, err := m.load(name)
	if err != nil {
		return err
	}
	running := m.Running(name)
	caps := m.Capabilities()
	hw.Name, hw.Storage = name, f.kind
	if hw.OS != "windows" {
		hw.OS = "linux"
	}
	if err := m.checkHardware(hw, caps, running); err != nil {
		return err
	}
	if err := m.checkNetwork(hw); err != nil {
		return err
	}
	if len(snapshotNames(name)) > 0 {
		prev := m.hardware(dom)
		if disksChanged(prev.Disks, hw.Disks) {
			return errors.New("This VM has snapshots: delete them before adding, removing or resizing disks.")
		}
	}
	meta := readMeta(dom)
	p, err := m.apply(dom, hw, f.path, meta, caps, running)
	if err != nil {
		return err
	}
	m.assignNATIPs(dom, name)
	var created []string
	for _, c := range p.create {
		if _, err := run(QEMUImg, "create", "-q", "-f", "qcow2", c.path, fmt.Sprintf("%dM", int64(c.gb*1024))); err != nil {
			for _, x := range created {
				os.Remove(x)
			}
			return err
		}
		os.Chmod(c.path, 0o600)
		created = append(created, c.path)
	}
	if err := m.define(dom, f.path, false); err != nil {
		for _, x := range created {
			os.Remove(x)
		}
		return err
	}
	var errs []string
	for _, r := range p.resize {
		size := fmt.Sprintf("%dM", int64(r.gb*1024))
		if running {
			_, err = virsh("blockresize", name, r.target, strconv.FormatInt(int64(r.gb*1024), 10)+"M")
		} else {
			_, err = run(QEMUImg, "resize", "-q", r.path, size)
		}
		if err != nil {
			errs = append(errs, "Resizing "+r.target+": "+err.Error())
		}
	}
	for _, d := range p.deletes {
		if err := os.Remove(d); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	if err := m.defineFilter(name, readMeta(dom).Firewall); err != nil {
		errs = append(errs, "firewall: "+err.Error())
	}
	m.syncNetworks()
	m.reconcileFirewall() // port forwards
	if running {
		m.mu.Lock()
		m.pending[name] = true
		m.mu.Unlock()
	}
	if len(errs) > 0 {
		return errors.New("Saved, but: " + strings.Join(errs, "; "))
	}
	return nil
}

func disksChanged(a, b []Disk) bool {
	count := func(ds []Disk) []string {
		var out []string
		for _, d := range ds {
			if d.Device == "disk" {
				out = append(out, fmt.Sprintf("%s:%.2f", d.ID, d.SizeGB))
			}
		}
		return out
	}
	x, y := count(a), count(b)
	if len(x) != len(y) {
		return true
	}
	for i := range x {
		if x[i] != y[i] {
			return true
		}
	}
	return false
}

// XML returns the persistent domain XML for the editor.
func (m *Manager) XML(name string) (string, error) {
	dom, _, err := m.load(name)
	if err != nil {
		return "", err
	}
	return dom.String(), nil
}

// SetXML replaces the domain XML. libvirt validates it against its schema; the name,
// UUID and Valkyrie's metadata cannot be changed here.
func (m *Manager) SetXML(name, data string) error {
	if err := m.setBusy(name, "saving"); err != nil {
		return err
	}
	defer m.setBusy(name, "")
	old, f, err := m.load(name)
	if err != nil {
		return err
	}
	dom, err := ParseXML([]byte(data))
	if err != nil {
		return err
	}
	if dom.Name != "domain" {
		return errors.New("The root element must be <domain>.")
	}
	if text(dom, "name") != name {
		return errors.New("The name cannot be changed here (use Clone to make a copy under another name).")
	}
	if u := text(dom, "uuid"); u != "" && u != text(old, "uuid") {
		return errors.New("The UUID cannot be changed (it identifies the VM's TPM state).")
	}
	meta := readMeta(old)
	newMeta := readMeta(dom)
	newMeta.Storage, newMeta.Created = meta.Storage, meta.Created
	if metaNode(dom) == nil {
		newMeta = meta
	}
	writeMeta(dom, newMeta)
	if err := m.define(dom, f.path, true); err != nil {
		return err
	}
	dom2, _, _ := m.load(name)
	if dom2 != nil {
		if err := m.defineFilter(name, readMeta(dom2).Firewall); err != nil {
			return errors.New("Saved, but the firewall could not be updated: " + err.Error())
		}
	}
	m.syncNetworks()
	m.reconcileFirewall()
	if m.Running(name) {
		m.mu.Lock()
		m.pending[name] = true
		m.mu.Unlock()
	}
	return nil
}

// ChangeMedia swaps or ejects the ISO of a CD/DVD drive, also while the VM runs.
func (m *Manager) ChangeMedia(name, target, iso string) error {
	if err := m.setBusy(name, "changing media"); err != nil {
		return err
	}
	defer m.setBusy(name, "")
	dom, f, err := m.load(name)
	if err != nil {
		return err
	}
	hw := m.hardware(dom)
	found := false
	for i := range hw.Disks {
		if hw.Disks[i].ID == target && hw.Disks[i].Device == "cdrom" {
			hw.Disks[i].ISO, found = iso, true
		}
	}
	if !found {
		return errors.New("No such CD/DVD drive.")
	}
	path, err := m.ISOPath(iso)
	if err != nil {
		return err
	}
	if m.Running(name) {
		args := []string{"change-media", name, target, "--live", "--force"}
		if path == "" {
			args = append(args, "--eject")
		} else {
			args = append(args, path, "--update")
		}
		if _, err := virsh(args...); err != nil {
			return err
		}
	}
	for _, d := range dom.Find("devices").All("disk") {
		if t := d.Find("target"); t != nil && t.Attr("dev") == target {
			d.RemoveAll("source")
			if path != "" {
				d.Add(El("source", "file", path))
			}
		}
	}
	return m.define(dom, f.path, false)
}

// --------------------------------------------------------------- running ---

func (m *Manager) Start(name string) error {
	m.mu.Lock()
	stopping := m.stop
	m.mu.Unlock()
	if stopping {
		return errors.New("The server is shutting down.")
	}
	if m.GuardReady != nil {
		if err := m.GuardReady(name); err != nil {
			return err
		}
	}
	if err := m.setBusy(name, "starting"); err != nil {
		return err
	}
	defer m.setBusy(name, "")
	dom, f, err := m.load(name)
	if err != nil {
		return err
	}
	if m.Running(name) {
		return errors.New("Already running")
	}
	mem := memMiB(dom.Find("memory"))
	if need := int64(mem)*mib + 256*mib; meminfo()["MemAvailable"] < need {
		return fmt.Errorf("Not enough free RAM for %d MiB plus the host's 256 MiB reserve. Stop another VM or lower its memory.", mem)
	}
	// The VM type follows the host: KVM when /dev/kvm is usable, emulation otherwise.
	kvm := kvmUsable()
	if want := map[bool]string{true: "kvm", false: "qemu"}[kvm]; dom.Attr("type") != want {
		dom.SetAttr("type", want)
		if c := dom.Find("cpu"); c != nil && !kvm {
			if c.Attr("mode") == "host-passthrough" || c.Attr("mode") == "host-model" {
				c.Attrs = nil
				c.SetAttr("mode", "maximum")
				c.RemoveAll("model")
			}
			for _, f := range c.All("feature") {
				if n := f.Attr("name"); n == "vmx" || n == "svm" {
					c.Remove(f) // nested virtualization needs KVM
				}
			}
		}
		if err := m.define(dom, f.path, false); err != nil {
			return err
		}
	}
	if setTPMSource(dom, f.path) {
		if err := m.define(dom, f.path, false); err != nil {
			return err
		}
	}
	m.prepareFolder(f.path, dom)
	if err := m.netUp(name, dom); err != nil {
		return err
	}
	if _, err := virshT(120*time.Second, "start", name); err != nil {
		m.netDown(name, dom)
		if dom.Find("devices/tpm") != nil && (strings.Contains(strings.ToLower(err.Error()), "tpm") || strings.Contains(err.Error(), "swtpm")) {
			if tail := logTail("/var/log/swtpm/libvirt/qemu/"+name+"-swtpm.log", 3); tail != "" {
				err = fmt.Errorf("%v. TPM log: %s", err, tail)
			}
		}
		return err
	}
	m.mu.Lock()
	delete(m.errs, name)
	delete(m.pending, name)
	m.mu.Unlock()
	m.reconcileFirewall()
	log.Printf("Started VM %s (%s)", name, dom.Attr("type"))
	return nil
}

// prepareFolder lets QEMU (the qemu user) reach its files, and keeps the TPM state in
// the VM's folder: libvirt keeps it in /var/lib/libvirt/swtpm/<uuid>, which is in RAM.
func (m *Manager) prepareFolder(dir string, dom *Node) {
	for _, p := range []string{filepath.Dir(dir), dir} {
		if m.trusted(p) == nil {
			os.Chmod(p, 0o711)
		}
	}
	for _, d := range dom.Find("devices").All("disk") {
		if s := d.Find("source"); s != nil && s.Attr("file") != "" {
			p := filepath.Dir(s.Attr("file"))
			if st, err := os.Stat(p); err == nil && st.IsDir() && m.trusted(p) == nil {
				os.Chmod(p, 0o711) // ISO folders
			}
		}
	}
	if dom.Find("devices/tpm") != nil {
		fixLocalCA()
		uuid := text(dom, "uuid")
		state := filepath.Join(dir, "tpm")
		os.Mkdir(state, 0o711)
		os.Chmod(state, 0o711) // swtpm (its own user) passes through to tpm2/
		link := filepath.Join(m.Paths.SWTPM, uuid)
		if tpmSourceDir() {
			// libvirt keeps the state in <source type='dir'> itself: drop an old link.
			if st, err := os.Lstat(link); err == nil && st.Mode()&os.ModeSymlink != 0 {
				os.Remove(link)
			}
			return
		}
		os.MkdirAll(m.Paths.SWTPM, 0o711)
		if cur, err := os.Readlink(link); err != nil || cur != state {
			os.RemoveAll(link)
			if err := os.Symlink(state, link); err != nil {
				log.Printf("TPM state link for %s: %v", text(dom, "name"), err)
			}
		}
	}
}

// Power runs shutdown, reboot, force-off, reset, pause and resume.
func (m *Manager) Power(name, action string) error {
	if _, err := m.find(name); err != nil {
		return err
	}
	if !m.Running(name) {
		return errors.New("Not running")
	}
	var err error
	switch action {
	case "shutdown":
		_, err = virsh("shutdown", name, "--mode", "acpi")
	case "reboot":
		_, err = virsh("reboot", name, "--mode", "acpi")
	case "stop":
		_, err = virsh("destroy", name)
	case "reset":
		_, err = virsh("reset", name)
	case "pause":
		_, err = virsh("suspend", name)
	case "resume":
		_, err = virsh("resume", name)
	default:
		return errors.New("Unknown action")
	}
	if err == nil && action == "stop" {
		m.afterStop(name)
	}
	return err
}

// afterStop undoes host networking of a VM that is off.
func (m *Manager) afterStop(name string) {
	if dom, err := dumpXML(name, true); err == nil {
		m.netDown(name, dom)
	}
	m.mu.Lock()
	delete(m.pending, name)
	delete(m.cpu, name)
	m.mu.Unlock()
}

func (m *Manager) Delete(name, confirm string) ([]string, error) {
	if confirm != name {
		return nil, errors.New("Type the VM name to confirm deletion.")
	}
	f, err := m.find(name)
	if err != nil {
		return nil, err
	}
	if m.Running(name) {
		return nil, errors.New("Shut the VM down before deleting it.")
	}
	if err := m.setBusy(name, "deleting"); err != nil {
		return nil, err
	}
	defer m.setBusy(name, "")
	dom, _, _ := m.load(name)
	uuid := ""
	var kept []string // disks the VM used that live outside its folder (never deleted)
	if dom != nil {
		uuid = text(dom, "uuid")
		for _, d := range m.hardware(dom).Disks {
			if d.Device == "disk" && d.File != "" && !strings.HasPrefix(d.File, f.path+"/") {
				kept = append(kept, d.File)
			}
		}
		m.netDown(name, dom) // routed taps and their DHCP helper, if any were left
	}
	if definedNames()[name] {
		// Snapshot metadata goes too; their files are in the folder removed below.
		if _, err := virsh("undefine", name, "--nvram", "--snapshots-metadata", "--checkpoints-metadata"); err != nil {
			return nil, err
		}
	}
	virsh("nwfilter-undefine", FilterName(name))
	if err := os.RemoveAll(f.path); err != nil {
		return nil, err
	}
	// Older libvirt keeps TPM state through a link in /var/lib/libvirt/swtpm; its logs stay too.
	if uuid != "" && uuidRE.MatchString(uuid) {
		m.removeTPMLink(filepath.Join(m.Paths.SWTPM, uuid))
	}
	os.Remove(filepath.Join("/var/log/libvirt/qemu", name+".log"))
	os.Remove(filepath.Join("/var/log/swtpm/libvirt/qemu", name+"-swtpm.log"))
	m.mu.Lock()
	delete(m.errs, name)
	delete(m.cpu, name)
	m.mu.Unlock()
	m.syncNetworks()
	m.reconcileFirewall()
	log.Printf("Deleted VM %s (kept outside its folder: %v)", name, kept)
	return kept, nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// removeTPMLink removes a TPM state link that points into a Valkyrie VM folder.
func (m *Manager) removeTPMLink(link string) {
	target, err := os.Readlink(link)
	if err != nil || !strings.Contains(target, "/valkyrie-vms/") {
		return
	}
	os.Remove(link)
}

// cleanTPMLinks removes TPM state links of VMs that no longer exist (deleted by an older
// version). A link whose disk is not mounted right now is kept.
func (m *Manager) cleanTPMLinks() {
	entries, _ := os.ReadDir(m.Paths.SWTPM)
	for _, e := range entries {
		link := filepath.Join(m.Paths.SWTPM, e.Name())
		target, err := os.Readlink(link)
		if err != nil || !uuidRE.MatchString(e.Name()) {
			continue
		}
		vmdir := filepath.Dir(target) // <store>/valkyrie-vms/<vm>
		if _, err := os.Stat(filepath.Dir(vmdir)); err != nil {
			continue // its disk is not mounted now: keep the link
		}
		if _, err := os.Stat(vmdir); os.IsNotExist(err) {
			m.removeTPMLink(link)
		}
	}
}

// -------------------------------------------------------------------- ISOs ---

// isoUsers lists the VMs whose configuration points at an ISO file.
func (m *Manager) isoUsers(p string) []string {
	var users []string
	for _, f := range m.dirs() {
		data, _ := os.ReadFile(filepath.Join(f.path, "domain.xml"))
		if strings.Contains(string(data), "'"+p+"'") || strings.Contains(string(data), `"`+p+`"`) {
			users = append(users, filepath.Base(f.path))
		}
	}
	return users
}

func (m *Manager) DeleteISO(id string) error {
	if err := m.blocked(); err != nil {
		return err
	}
	p, err := m.ISOPath(id)
	if err != nil {
		return err
	}
	if users := m.isoUsers(p); len(users) > 0 {
		return errors.New("Eject the ISO first (Hardware → CD/DVD: none) from: " + strings.Join(users, ", "))
	}
	m.mu.Lock()
	moving := m.moves[id] != nil
	m.mu.Unlock()
	if moving {
		return errors.New("This ISO is being moved; wait until it finishes.")
	}
	done, err := m.writeTo(id[:strings.LastIndex(id, ":")])
	if err != nil {
		return err
	}
	defer done()
	return os.Remove(p)
}

// isoMode: libvirt gives QEMU access to an ISO by changing its owner, which the boot USB
// (read-only, or FAT without owners) does not allow, so ISOs there are readable by all.
// Installation media hold nothing secret.
func isoMode(kind string) os.FileMode {
	if kind == "usb" {
		return 0o644
	}
	return 0o600
}

// isoMove is an ISO being copied to another store.
type isoMove struct {
	to          string
	size, moved atomic.Int64
}

func (mv *isoMove) progress() int {
	if n := mv.size.Load(); n > 0 {
		return int(mv.moved.Load() * 100 / n)
	}
	return 0
}

type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n.Add(int64(n))
	return n, err
}

// MoveISO moves an ISO to another store in the background (ISOs() shows the progress).
// VMs using it must eject it first, because their configuration names the old path.
func (m *Manager) MoveISO(id, to string) error {
	if err := m.blocked(); err != nil {
		return err
	}
	src, err := m.ISOPath(id)
	if err != nil {
		return err
	}
	from, name := id[:strings.LastIndex(id, ":")], filepath.Base(src)
	if id2, ok := storageID(to); ok {
		to = id2
	}
	if to == from {
		return errors.New("The ISO is already there.")
	}
	ok := false
	for _, k := range m.isoKinds() {
		ok = ok || k == to
	}
	if !ok {
		return errors.New("Choose available storage to move the ISO to.")
	}
	if users := m.isoUsers(src); len(users) > 0 {
		return errors.New("Eject the ISO first (Hardware → CD/DVD: none) from: " + strings.Join(users, ", "))
	}
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	dir, err := m.ISOPrecheck(to, name, st.Size())
	if err != nil {
		return err
	}
	mv := &isoMove{to: to}
	mv.size.Store(st.Size())
	m.mu.Lock()
	if m.moves[id] != nil {
		m.mu.Unlock()
		return errors.New("This ISO is already being moved.")
	}
	m.moves[id] = mv
	m.mu.Unlock()
	go func() {
		err := m.moveISO(src, dir, name, from, to, mv)
		m.mu.Lock()
		delete(m.moves, id)
		m.mu.Unlock()
		if err != nil {
			log.Printf("ISO move %s → %s failed: %v", id, to, err)
			if m.Notify != nil {
				m.Notify("error", "", "Could not move "+name, err.Error())
			}
			return
		}
		log.Printf("ISO moved: %s → %s", id, to)
		if m.Notify != nil {
			m.Notify("ok", "", "Moved "+name, "Now on "+storeName(to)+".")
		}
	}()
	return nil
}

func (m *Manager) moveISO(src, dir, name, from, to string, mv *isoMove) error {
	doneTo, err := m.writeTo(to)
	if err != nil {
		return err
	}
	defer doneTo()
	doneFrom, err := m.writeTo(from)
	if err != nil {
		return err
	}
	defer doneFrom()
	os.Mkdir(filepath.Dir(dir), 0o711)
	os.Mkdir(dir, 0o711)
	os.Chmod(filepath.Dir(dir), 0o711)
	os.Chmod(dir, 0o711)
	if err := m.trusted(dir); err != nil {
		return err
	}
	final, tmp := filepath.Join(dir, name), filepath.Join(dir, name+".part")
	if _, err := os.Lstat(final); err == nil {
		return errors.New("An ISO with this name already exists there.")
	}
	if os.Link(src, final) == nil { // same filesystem
		os.Chmod(final, isoMode(to))
		mv.moved.Store(mv.size.Load())
		return os.Remove(src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, isoMode(to))
	if err != nil {
		return err
	}
	out.Chmod(isoMode(to))
	_, err = io.CopyBuffer(countWriter{out, &mv.moved}, in, make([]byte, 4<<20))
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Remove(src)
}

// UploadISO streams an ISO into the chosen storage.
func (m *Manager) UploadISO(kind, name string, length int64, body io.Reader) error {
	if err := m.blocked(); err != nil {
		return err
	}
	dir, err := m.ISOPrecheck(kind, name, length)
	if err != nil {
		return err
	}
	done, err := m.writeTo(kind)
	if err != nil {
		return err
	}
	defer done()
	os.Mkdir(filepath.Dir(dir), 0o711)
	os.Mkdir(dir, 0o711)
	os.Chmod(filepath.Dir(dir), 0o711)
	os.Chmod(dir, 0o711)
	if err := m.trusted(dir); err != nil {
		return err
	}
	final, tmp := filepath.Join(dir, name), filepath.Join(dir, name+".part")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, isoMode(kind))
	if err != nil {
		return err
	}
	f.Chmod(isoMode(kind))
	buf := make([]byte, 1<<20) // large writes: fewer system calls on slow disks
	n, err := io.CopyBuffer(f, io.LimitReader(body, length), buf)
	if err == nil && n != length {
		err = errors.New("Upload interrupted")
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	log.Printf("ISO uploaded: %s:%s (%d bytes)", kind, name, length)
	return nil
}

// --------------------------------------------------------------- listing ---

// VM is one card on the VM page and the overview. Network describes the first card
// (older pages and app discovery read it).
type VM struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Storage     string   `json:"storage"`
	State       string   `json:"state"`
	CPUs        int      `json:"cpus"`
	Memory      int      `json:"memory"`
	DiskGB      int      `json:"disk_gb"`
	DiskUsed    *int64   `json:"disk_used"`
	Firmware    string   `json:"firmware"`
	ISO         string   `json:"iso"`
	OS          string   `json:"os"`
	SecureBoot  bool     `json:"secure_boot"`
	TPM         bool     `json:"tpm"`
	Autostart   bool     `json:"autostart"`
	Network     NetView  `json:"network"`
	NICs        []NIC    `json:"nics"`
	HostDevs    int      `json:"hostdevs"`
	Firewall    bool     `json:"firewall"`
	Snapshots   int      `json:"snapshots"`
	Pending     bool     `json:"pending"`
	Busy        string   `json:"busy,omitempty"`
	Error       string   `json:"error"`
	Started     *float64 `json:"started,omitempty"`
	Accel       string   `json:"accel,omitempty"`
	CPU         *float64 `json:"cpu"`
	RSS         *int64   `json:"rss"`       // host memory the VM process holds (Windows touches all of it at boot)
	GuestMem    *int64   `json:"guest_mem"` // memory in use inside the guest (virtio balloon statistics), when the guest reports it
	IPs         []string `json:"ips"`
	// TCP ports listening inside the guest (from the guest agent); nil when the guest did not say.
	Listening      []int  `json:"listening"`
	ListeningState string `json:"listening_state,omitempty"` // ok, pending, unavailable // IPv4 first, then global IPv6`
}

type NetView struct {
	Mode     string    `json:"mode"`
	Forwards []Forward `json:"forwards"`
	IP       string    `json:"ip"`
}

type domStat struct {
	state int
	cpuNS float64
	rss   int64
	vcpus int
	// virtio balloon statistics from the guest (KiB; 0 = not reported)
	available, usable, unused int64
}

// guestUsed is the memory in use inside the guest: total minus what it could use without
// swapping (Linux "usable", counting caches as free), or minus completely unused memory.
func (s *domStat) guestUsed() int64 {
	switch {
	case s.available <= 0:
		return 0
	case s.usable > 0 && s.usable <= s.available:
		return (s.available - s.usable) * 1024
	case s.unused > 0 && s.unused <= s.available:
		return (s.available - s.unused) * 1024
	}
	return 0
}

// stats reads state, CPU time and memory of every running domain in one call.
func stats() map[string]*domStat {
	out := map[string]*domStat{}
	text, err := virshT(15*time.Second, "domstats", "--raw", "--state", "--cpu-total", "--balloon", "--vcpu", "--list-active")
	if err != nil {
		return out
	}
	var cur *domStat
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "Domain: "); ok {
			cur = &domStat{}
			out[strings.Trim(name, "'\"")] = cur
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || cur == nil {
			continue
		}
		f, _ := strconv.ParseFloat(v, 64)
		switch k {
		case "state.state":
			cur.state = int(f)
		case "cpu.time":
			cur.cpuNS = f
		case "balloon.rss":
			cur.rss = int64(f) * 1024
		case "balloon.available":
			cur.available = int64(f)
		case "balloon.usable":
			cur.usable = int64(f)
		case "balloon.unused":
			cur.unused = int64(f)
		case "vcpu.current":
			cur.vcpus = int(f)
		}
	}
	return out
}

func pidStart(name string) *float64 {
	for _, dir := range []string{"/run/libvirt/qemu", "/var/run/libvirt/qemu"} {
		if st, err := os.Stat(filepath.Join(dir, name+".pid")); err == nil {
			v := float64(st.ModTime().UnixNano()) / 1e9
			return &v
		}
	}
	return nil
}

func (m *Manager) List() []VM {
	out := []VM{}
	if m.libvirtUp() != nil {
		return out
	}
	st := stats()
	defined := definedNames()
	seen := map[string]bool{}
	for _, f := range m.dirs() {
		name := filepath.Base(f.path)
		if seen[name] {
			continue
		}
		seen[name] = true
		var dom *Node
		var err error
		if defined[name] {
			dom, err = dumpXML(name, true)
		} else {
			err = m.defineFile(f)
			if err == nil {
				dom, err = dumpXML(name, true)
			}
		}
		m.mu.Lock()
		errMsg, pend, busy := m.errs[name], m.pending[name], m.busy[name]
		m.mu.Unlock()
		if err != nil {
			out = append(out, VM{Name: name, Storage: f.kind, State: "error", Error: err.Error(), NICs: []NIC{}, IPs: []string{}})
			continue
		}
		hw := m.hardware(dom)
		v := VM{Name: name, Description: hw.Description, Storage: f.kind, State: "stopped", CPUs: hw.CPU.Sockets * hw.CPU.Cores * hw.CPU.Threads,
			Memory: hw.Memory, Firmware: hw.Firmware, OS: hw.OS, SecureBoot: hw.SecureBoot, TPM: hw.TPM, Autostart: hw.Autostart,
			NICs: hw.NICs, HostDevs: len(hw.HostDevs), Firewall: readMeta(dom).Firewall.Enabled, Snapshots: len(snapshotNames(name)),
			Pending: pend, Busy: busy, Error: errMsg, IPs: []string{}, Network: NetView{Mode: "none", Forwards: []Forward{}}}
		var used int64
		for _, d := range hw.Disks {
			if d.Device == "disk" {
				v.DiskGB += int(d.SizeGB + 0.5)
				used += d.Used
			} else if v.ISO == "" && d.ISO != "" {
				v.ISO = d.ISO
			}
		}
		v.DiskUsed = &used
		if len(hw.NICs) > 0 {
			n := hw.NICs[0]
			v.Network = NetView{Mode: n.Mode, Forwards: n.Forwards, IP: n.IP}
		}
		for _, n := range hw.NICs {
			if n.IP != "" && n.Mode == "routed" {
				v.IPs = append(v.IPs, n.IP)
			}
		}
		if s := st[name]; s != nil {
			v.State = map[int]string{1: "running", 2: "blocked", 3: "paused", 4: "shutting down", 7: "suspended"}[s.state]
			if v.State == "" {
				v.State = "running"
			}
			v.Started = pidStart(name)
			v.Accel = map[bool]string{true: "kvm", false: "tcg"}[dom.Attr("type") == "kvm"]
			rss := s.rss
			if rss > 0 {
				v.RSS = &rss
			}
			if g := s.guestUsed(); g > 0 {
				v.GuestMem = &g
			} else {
				m.balloonStats(name)
			}
			v.CPU = m.cpuPercent(name, s.cpuNS, max(1, s.vcpus))
			v.IPs = append(v.IPs, m.guestIPs(name, v.IPs)...)
			v.ListeningState = "unavailable"
			if hw.GuestAgent {
				ports, state := m.Listening(name)
				v.ListeningState = state
				if state == "ok" {
					v.Listening = ports
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (m *Manager) cpuPercent(name string, ns float64, vcpus int) *float64 {
	now := float64(time.Now().UnixNano()) / 1e9
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.cpu[name]
	if !ok || ns < prev[1] {
		m.cpu[name] = [3]float64{now, ns, -1}
		return nil
	}
	if now-prev[0] >= 2 {
		v := (ns - prev[1]) / 1e9 / (now - prev[0]) / float64(vcpus) * 100
		v = min(100, float64(int(v*10+0.5))/10)
		m.cpu[name] = [3]float64{now, ns, v}
		prev = m.cpu[name]
	}
	if prev[2] < 0 {
		return nil
	}
	v := prev[2]
	return &v
}

// guestIPs asks the DHCP leases of Valkyrie's networks and, with the guest agent, the
// guest itself: IPv4 addresses first, then global IPv6 (no link-local or loopback).
func (m *Manager) guestIPs(name string, known []string) []string {
	var v4, v6 []string
	seen := map[string]bool{}
	for _, ip := range known {
		seen[ip] = true
	}
	for _, src := range []string{"lease", "agent"} {
		out, err := virshT(5*time.Second, "domifaddr", name, "--source", src)
		if err != nil {
			continue
		}
		for _, ip := range parseIfAddr(out) {
			if seen[ip.String()] {
				continue
			}
			seen[ip.String()] = true
			if ip.To4() != nil {
				v4 = append(v4, ip.String())
			} else if len(v6) < 3 { // Windows also lists temporary privacy addresses
				v6 = append(v6, ip.String())
			}
		}
	}
	return append(v4, v6...)
}

// parseIfAddr reads "virsh domifaddr" output. Interface names can contain spaces
// ("Loopback Pseudo-Interface 1"), so the address follows the ipv4/ipv6 column.
func parseIfAddr(out string) []net.IP {
	var ips []net.IP
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if f[i] != "ipv4" && f[i] != "ipv6" {
				continue
			}
			addr, _, _ := strings.Cut(f[i+1], "/")
			ip := net.ParseIP(addr)
			if ip != nil && ip.IsGlobalUnicast() && !ip.IsLoopback() {
				ips = append(ips, ip)
			}
			break
		}
	}
	return ips
}

// balloonStats asks QEMU to collect the guest's memory statistics every 5 seconds (it
// is off by default). The guest needs the virtio balloon driver: built into Linux; on
// Windows the "Balloon" driver and service from the virtio-win guest tools.
func (m *Manager) balloonStats(name string) {
	m.mu.Lock()
	if m.balloon == nil {
		m.balloon = map[string]time.Time{}
	}
	last := m.balloon[name]
	if time.Since(last) < 2*time.Minute {
		m.mu.Unlock()
		return
	}
	m.balloon[name] = time.Now()
	m.mu.Unlock()
	virshT(5*time.Second, "dommemstat", name, "--period", "5", "--live")
}

// ------------------------------------------------------- boot and shutdown ---

// Prepare runs when the agent starts (after data disks are mounted): it waits for
// libvirt, creates Valkyrie's networks, defines every VM found on the disks and restores
// snapshot metadata, firewall filters and port forwards.
func (m *Manager) Prepare() {
	os.MkdirAll(m.Paths.Run, 0o755)
	os.Chmod(m.Paths.Run, 0o755)
	os.MkdirAll(m.Paths.Sockets(), 0o700)
	if err := m.MountRAMStore(); err != nil {
		log.Printf("RAM store: %v", err)
	}
	if _, err := os.Stat(Virsh); err != nil {
		return // vm component not installed
	}
	m.cleanTPMLinks()
	if err := LibvirtReady(90 * time.Second); err != nil {
		log.Printf("VMs: %v", err)
		return
	}
	m.lvMu.Lock()
	m.lvChecked = time.Time{}
	m.lvMu.Unlock()
	m.ensureNetworks()
	defined := definedNames()
	for _, f := range m.dirs() {
		name := filepath.Base(f.path)
		if !defined[name] || !m.Running(name) {
			if err := m.defineFile(f); err != nil {
				log.Printf("VM %s: %v", name, err)
				m.mu.Lock()
				m.errs[name] = err.Error()
				m.mu.Unlock()
				continue
			}
		}
		dom, err := dumpXML(name, true)
		if err != nil {
			continue
		}
		if err := m.defineFilter(name, readMeta(dom).Firewall); err != nil {
			m.mu.Lock()
			m.errs[name] = "Firewall: " + err.Error()
			m.mu.Unlock()
		}
		m.restoreSnapshots(name, f.path)
		if !m.Running(name) {
			m.netDown(name, dom)
		}
	}
	m.syncNetworks()
	m.reconcileFirewall()
	go m.watch()
}

// watch notices VMs that stopped by themselves (guest shutdown) and tidies their networking.
func (m *Manager) watch() {
	was := map[string]bool{}
	for {
		time.Sleep(5 * time.Second)
		m.mu.Lock()
		stopping := m.stop
		m.mu.Unlock()
		if stopping {
			return
		}
		m.refreshFirewall()
		now := map[string]bool{}
		for name := range stats() {
			now[name] = true
		}
		for name := range was {
			if !now[name] {
				log.Printf("VM stopped: %s", name)
				m.afterStop(name)
			}
		}
		was = now
	}
}

func (m *Manager) Autostart() {
	var waiting []string
	for _, f := range m.dirs() {
		if f.kind == "ram" {
			continue
		}
		name := filepath.Base(f.path)
		dom, _, err := m.load(name)
		if err != nil || !readMeta(dom).Autostart || m.Running(name) {
			continue
		}
		if m.GuardReady != nil && m.GuardReady(name) != nil {
			log.Printf("Autostart of %s: left to the Watchdog, which starts it when its dependency is up", name)
			continue
		}
		err = m.Start(name)
		if noLAN(err) {
			// At boot Wi-Fi (or DHCP) is often still connecting: VMs on the LAN wait for it.
			waiting = append(waiting, name)
			m.mu.Lock()
			m.errs[name] = "Waiting for the network (LAN IPv4 address) to start it…"
			m.mu.Unlock()
			log.Printf("Autostart of %s: waiting for the LAN to get an IPv4 address", name)
			continue
		}
		m.autostartFailed(name, err)
	}
	if len(waiting) == 0 {
		return
	}
	deadline := time.Now().Add(lanWait)
	for len(waiting) > 0 {
		time.Sleep(lanPoll)
		m.mu.Lock()
		stopping := m.stop
		m.mu.Unlock()
		if stopping {
			return
		}
		if _, err := uplink(); err != nil && time.Now().Before(deadline) {
			continue
		}
		left := waiting[:0]
		for _, name := range waiting {
			dom, _, err := m.load(name)
			if err != nil || !readMeta(dom).Autostart || m.Running(name) {
				m.mu.Lock() // started by hand, removed or autostart turned off meanwhile
				if strings.HasPrefix(m.errs[name], "Waiting for the network") {
					delete(m.errs, name)
				}
				m.mu.Unlock()
				continue
			}
			err = m.Start(name)
			if noLAN(err) && time.Now().Before(deadline) {
				left = append(left, name)
				continue
			}
			if noLAN(err) {
				err = fmt.Errorf("%w after waiting %s for the network (check Wi-Fi or the cable, then start it)", err, lanWait.Round(time.Second))
			}
			m.autostartFailed(name, err)
			if err == nil {
				log.Printf("Autostart of %s: started once the LAN was up", name)
			}
		}
		waiting = left
	}
}

// How long autostart waits for the LAN at boot, and how often it looks.
var lanWait, lanPoll = 3 * time.Minute, 3 * time.Second

func noLAN(err error) bool {
	return err != nil && (errors.Is(err, lan.ErrNoLAN) || strings.Contains(err.Error(), lan.ErrNoLAN.Error()))
}

// autostartFailed records the result of an autostart (nil clears the message).
func (m *Manager) autostartFailed(name string, err error) {
	m.mu.Lock()
	if err == nil {
		delete(m.errs, name)
	} else {
		m.errs[name] = "Autostart failed: " + err.Error()
	}
	m.mu.Unlock()
	if err == nil {
		return
	}
	log.Printf("Autostart of %s failed: %v", name, err)
	if m.Notify != nil {
		m.Notify("error", "vm-autostart-"+name, "VM "+name+" did not start after the reboot", err.Error())
	}
}

// StopAll asks every running VM to shut down, then forces the rest after 60 seconds.
// Used before the server powers off or reboots; a restart of the agent leaves VMs running.
func (m *Manager) StopAll() {
	m.mu.Lock()
	m.stop = true
	m.mu.Unlock()
	if m.libvirtUp() != nil {
		return
	}
	running := []string{}
	for name := range stats() {
		running = append(running, name)
		virsh("shutdown", name, "--mode", "acpi")
	}
	deadline := time.Now().Add(60 * time.Second)
	for _, name := range running {
		for m.Running(name) && time.Now().Before(deadline) {
			time.Sleep(time.Second)
		}
		if m.Running(name) {
			log.Printf("Forcing VM %s off", name)
			virsh("destroy", name)
		}
	}
}

// Console connects to a running VM's VNC socket (the caller relays the stream).
func (m *Manager) Console(name string) (net.Conn, error) {
	if _, err := m.find(name); err != nil {
		return nil, err
	}
	if !m.Running(name) {
		return nil, errors.New("Start the VM first.")
	}
	dom, err := dumpXML(name, false)
	if err != nil {
		return nil, err
	}
	g := dom.Find("devices/graphics")
	if g == nil || g.Attr("type") != "vnc" {
		return nil, errors.New("This VM has no display (Hardware → Display).")
	}
	sock := g.Attr("socket")
	if l := g.Find("listen"); sock == "" && l != nil {
		sock = l.Attr("socket")
	}
	if sock == "" {
		return nil, errors.New("The display does not use a local socket; set Hardware → Display again.")
	}
	return net.DialTimeout("unix", sock, 3*time.Second)
}

// libvirtVersion returns libvirt's major and minor version (0, 0 if unknown).
var lvVersion struct {
	once         sync.Once
	major, minor int
}

func libvirtVersion() (int, int) {
	lvVersion.once.Do(func() {
		out, err := virshT(10*time.Second, "version")
		if err != nil {
			lvVersion.once = sync.Once{} // try again next time
			return
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "library: libvirt") {
				f := strings.Fields(line)
				parts := strings.Split(f[len(f)-1], ".")
				if len(parts) >= 2 {
					lvVersion.major, _ = strconv.Atoi(parts[0])
					lvVersion.minor, _ = strconv.Atoi(parts[1])
				}
			}
		}
	})
	return lvVersion.major, lvVersion.minor
}

// tpmSourceDir: libvirt 10.10 and newer store the TPM state where <source type='dir'> says.
func tpmSourceDir() bool {
	major, minor := libvirtVersion()
	return major > 10 || (major == 10 && minor >= 10)
}

// setTPMSource points the TPM state at the VM's folder (newer libvirt); it reports a change.
func setTPMSource(dom *Node, dir string) bool {
	tpm := dom.Find("devices/tpm")
	if tpm == nil || !tpmSourceDir() {
		return false
	}
	b := tpm.Find("backend")
	if b == nil || b.Attr("type") != "emulator" {
		return false
	}
	want := filepath.Join(dir, "tpm", "tpm2")
	if src := b.Find("source"); src != nil && src.Attr("type") == "dir" && src.Attr("path") == want {
		return false
	}
	b.RemoveAll("source")
	b.Add(El("source", "type", "dir", "path", want))
	return true
}

func logTail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " ")
}

// fixLocalCA lets the TPM emulator's user write swtpm's certificate authority folder.
// On Alpine it is root's and, like all of /var, recreated in RAM at every boot; without
// write access swtpm_setup fails ("Need read/write rights on statedir").
func fixLocalCA() {
	const ca = "/var/lib/swtpm-localca"
	name := "qemu"
	if data, err := os.ReadFile("/etc/libvirt/qemu.conf"); err == nil {
		re := regexp.MustCompile(`(?m)^\s*swtpm_user\s*=\s*"([^"]+)"`)
		if mm := re.FindStringSubmatch(string(data)); mm != nil {
			name = mm[1]
		}
	}
	u, err := user.Lookup(name)
	if err != nil || name == "root" {
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.MkdirAll(ca, 0o750); err != nil {
		return
	}
	filepath.Walk(ca, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode()&os.ModeSymlink == 0 {
			os.Lchown(p, uid, gid)
		}
		return nil
	})
	os.Chmod(ca, 0o750)
}
