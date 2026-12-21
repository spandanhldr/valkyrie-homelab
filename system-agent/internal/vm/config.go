// Package vm manages QEMU/KVM virtual machines through libvirt. libvirt runs QEMU as the
// unprivileged qemu user with its seccomp sandbox; the agent builds and checks the domain
// XML, keeps a copy with each VM's disks, and adds Valkyrie's networking and firewall.
package vm

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"valkyrie.local/system-agent/internal/storage"
)

var (
	NameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	ISORE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}\.iso$`)
)

const (
	Bridge         = "br0"
	ramShare       = 0.5
	gib            = 1 << 30
	mib            = 1 << 20
	maxISO   int64 = 64 * gib
)

var reservedPorts = map[int]bool{22: true, 80: true, 443: true, 445: true, 5353: true, 9443: true, 9444: true, 9445: true, 9446: true, 9447: true}

// Paths groups every host location the manager touches (overridable in tests).
type Paths struct {
	Run       string         // /run/valkyrie-vms
	Disks     storage.Finder // data disks mounted under /mnt
	NoVNC     string
	Mounts    string
	LANIPFile string
	SWTPM     string // libvirt's TPM state folder (per-VM links into the VM folders)
	USB       string // the boot USB (/media/usb): ISOs only
	Owner     uint32
}

func DefaultPaths() Paths {
	return Paths{Run: "/run/valkyrie-vms", Disks: storage.Default(), NoVNC: "/usr/share/novnc", Mounts: "/proc/mounts",
		LANIPFile: "/etc/valkyrie-install/ip", SWTPM: "/var/lib/libvirt/swtpm", USB: "/media/usb"}
}

func (p Paths) Sockets() string  { return filepath.Join(p.Run, "sock") }
func (p Paths) RAMStore() string { return filepath.Join(p.Run, "ramstore") }

func look(name string, fallback string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return fallback
}

var (
	QEMU    = look("qemu-system-x86_64", "/usr/bin/qemu-system-x86_64")
	QEMUImg = look("qemu-img", "/usr/bin/qemu-img")
	SWTPM   = look("swtpm", "/usr/bin/swtpm")
	IP      = firstExisting("/sbin/ip", "/usr/sbin/ip", "/bin/ip", "/usr/bin/ip")
)

func firstExisting(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return paths[0]
}

var ovmf = [][2]string{
	{"/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/OVMF_VARS.fd"},
	{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"},
	{"/usr/share/ovmf/x64/OVMF_CODE.fd", "/usr/share/ovmf/x64/OVMF_VARS.fd"},
	{"/usr/share/OVMF/OVMF.fd", ""}, {"/usr/share/ovmf/OVMF.fd", ""},
}

// Secure Boot firmware with Microsoft's keys enrolled (Windows 11).
var ovmfSecboot = [][2]string{
	{"/usr/share/OVMF/OVMF_CODE.secboot.fd", "/usr/share/OVMF/OVMF_VARS.ms.fd"},
	{"/usr/share/OVMF/OVMF_CODE_4M.secboot.fd", "/usr/share/OVMF/OVMF_VARS_4M.ms.fd"},
	{"/usr/share/OVMF/OVMF_CODE.secboot.fd", "/usr/share/OVMF/OVMF_VARS.secboot.fd"},
	{"/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd", "/usr/share/edk2/ovmf/OVMF_VARS.secboot.fd"},
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func firmware(list [][2]string) (string, string) {
	for _, f := range list {
		if isFile(f[0]) && (f[1] == "" || isFile(f[1])) {
			return f[0], f[1]
		}
	}
	return "", ""
}

func OVMF() (string, string)        { return firmware(ovmf) }
func OVMFSecboot() (string, string) { return firmware(ovmfSecboot) }

// run executes a fixed command and returns stdout (error carries stderr's tail).
func run(args ...string) (string, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: %v", filepath.Base(args[0]), err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			msg := strings.TrimSpace(stderr.String() + stdout.String())
			if len(msg) > 300 {
				msg = msg[len(msg)-300:]
			}
			return stdout.String(), fmt.Errorf("%s failed: %s", filepath.Base(args[0]), msg)
		}
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		return "", fmt.Errorf("%s timed out", filepath.Base(args[0]))
	}
	return stdout.String(), nil
}

func (m *Manager) trusted(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	sys := st.Sys().(*syscall.Stat_t)
	if st.Mode()&os.ModeSymlink != 0 || sys.Uid != m.Paths.Owner || st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("expected root ownership and no group or public writes on %s", path)
	}
	return nil
}

func (m *Manager) mounts() [][]string {
	data, _ := os.ReadFile(m.Paths.Mounts)
	var out [][]string
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) >= 4 {
			out = append(out, f)
		}
	}
	return out
}

func (m *Manager) mounted(path string) bool {
	for _, f := range m.mounts() {
		if f[1] == path {
			return true
		}
	}
	return false
}

func meminfo() map[string]int64 {
	out := map[string]int64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(v)
		if len(fields) > 0 {
			n, _ := strconv.ParseInt(fields[0], 10, 64)
			out[k] = n * 1024
		}
	}
	return out
}

func freeBytes(path string) int64 {
	for {
		if _, err := os.Stat(path); err == nil || path == "/" {
			break
		}
		path = filepath.Dir(path)
	}
	var s syscall.Statfs_t
	if syscall.Statfs(path, &s) != nil {
		return 0
	}
	return int64(s.Bavail) * s.Bsize
}

func human(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(n)
	for i, u := range units {
		if f < 1024 || i == len(units)-1 {
			if i < 2 {
				return fmt.Sprintf("%d %s", int64(f), u)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return ""
}

func (m *Manager) RAMStoreSize() int64 {
	size := int64(float64(meminfo()["MemTotal"]) * ramShare)
	if size < gib {
		size = gib
	}
	return size / mib * mib
}

// MountRAMStore mounts the RAM disk used for RAM VMs and ISOs (/run is far too small).
func (m *Manager) MountRAMStore() error {
	target := m.Paths.RAMStore()
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	if !m.mounted(target) {
		if _, err := run("mount", "-t", "tmpfs", "-o", fmt.Sprintf("size=%dm,mode=0711,nosuid,nodev,noexec", m.RAMStoreSize()/mib),
			"valkyrie-vm-ram", target); err != nil {
			return err
		}
	}
	return os.Chmod(target, 0o711) // QEMU (the qemu user) passes through to its VM folder
}

// StoreRoot returns the validated folder for VMs on the chosen storage.
func (m *Manager) StoreRoot(kind string) (string, error) {
	switch kind {
	case "usb":
		mnt, err := m.usbMount()
		if err != nil {
			return "", err
		}
		base := filepath.Join(mnt[1], "valkyrie-vms")
		if _, err := os.Lstat(base); err == nil {
			if err := m.trusted(base); err != nil {
				return "", err
			}
		}
		return base, nil
	case "ram":
		base := m.Paths.RAMStore()
		if !m.mounted(base) {
			return "", errors.New("RAM storage is not mounted. Restart the agent: doas rc-service valkyrie-agent restart")
		}
		return base, m.trusted(base)
	default:
		if _, ok := storage.IDFor(kind); !ok {
			break
		}
		d, err := m.disks().Find(kind)
		if err != nil {
			return "", err
		}
		base := filepath.Join(d.Mount, "valkyrie-vms")
		if _, err := os.Lstat(base); err == nil {
			if err := m.trusted(base); err != nil {
				return "", err
			}
		}
		return base, nil
	}
	return "", errors.New("Unknown storage")
}

func (m *Manager) disks() storage.Finder {
	f := m.Paths.Disks
	f.Owner, f.Mounts = m.Paths.Owner, m.Paths.Mounts
	return f
}

// StoreOption is one place VMs and ISOs can be kept.
type StoreOption struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Free      int64  `json:"free"`
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	ISOOnly   bool   `json:"iso_only"` // the boot USB: installation media, never VM disks
	MaxFile   int64  `json:"max_file,omitempty"`
}

// usbFS are the boot USB filesystems ISOs can be kept on (QEMU only reads them).
var usbFS = map[string]bool{"vfat": true, "exfat": true, "ext4": true}

// fat32Max is the largest file FAT32 can hold.
const fat32Max = 4*gib - 1

// usbMount returns the boot USB's /proc/mounts line (device, mount, type, options).
func (m *Manager) usbMount() ([]string, error) {
	if m.Paths.USB == "" {
		return nil, errors.New("No boot USB.")
	}
	for _, f := range m.mounts() {
		if f[1] == m.Paths.USB && strings.HasPrefix(f[0], "/dev/") {
			if !usbFS[f[2]] {
				return nil, fmt.Errorf("%s is %s; ISOs need FAT32, exFAT or ext4", m.Paths.USB, f[2])
			}
			return f, nil
		}
	}
	return nil, fmt.Errorf("the boot USB is not mounted at %s", m.Paths.USB)
}

// usbWritable makes the boot USB writable for one change and puts it back the way it
// was once the last writer is done (Alpine keeps it read-only; lbu commit does the same).
func (m *Manager) usbWritable() (func(), error) {
	f, err := m.usbMount()
	if err != nil {
		return nil, err
	}
	m.usbMu.Lock()
	defer m.usbMu.Unlock()
	if m.usbWriters == 0 {
		rw := false
		for _, o := range strings.Split(f[3], ",") {
			rw = rw || o == "rw"
		}
		m.usbRemounted = false
		if !rw {
			if _, err := run("mount", "-o", "remount,rw", f[1]); err != nil {
				return nil, fmt.Errorf("could not make the boot USB writable: %v", err)
			}
			m.usbRemounted = true
		}
	}
	m.usbWriters++
	var once sync.Once
	return func() {
		once.Do(func() {
			m.usbMu.Lock()
			defer m.usbMu.Unlock()
			m.usbWriters--
			if m.usbWriters == 0 && m.usbRemounted {
				syscall.Sync()
				if _, err := run("mount", "-o", "remount,ro", f[1]); err != nil {
					log.Printf("Boot USB left writable: %v", err)
				}
				m.usbRemounted = false
			}
		})
	}, nil
}

// writeTo prepares a store for writing ISOs: the boot USB is remounted if needed.
func (m *Manager) writeTo(kind string) (func(), error) {
	if kind == "usb" {
		return m.usbWritable()
	}
	return func() {}, nil
}

// StoreOptions lists RAM and every data disk mounted under /mnt, usable or not.
func (m *Manager) StoreOptions() []StoreOption {
	ram := StoreOption{ID: "ram", Label: "RAM (temporary: gone after a reboot)", Free: freeBytes(m.Paths.RAMStore())}
	if _, err := m.StoreRoot("ram"); err != nil {
		ram.Reason = err.Error()
	} else {
		ram.Available = true
	}
	out := []StoreOption{}
	for _, d := range m.disks().List() {
		o := StoreOption{ID: d.ID, Label: d.Label(), Free: d.Free, Available: d.Available, Reason: d.Reason}
		if o.Available {
			if _, err := m.StoreRoot(d.ID); err != nil {
				o.Available, o.Reason = false, err.Error()
			}
		}
		out = append(out, o)
	}
	if m.Paths.USB != "" {
		usb := StoreOption{ID: "usb", Label: "Boot USB (" + m.Paths.USB + ")", ISOOnly: true}
		if f, err := m.usbMount(); err != nil {
			usb.Reason = err.Error()
		} else {
			usb.Free = freeBytes(m.Paths.USB)
			if f[2] == "vfat" {
				usb.MaxFile = fat32Max
			}
			if _, err := m.StoreRoot("usb"); err != nil {
				usb.Reason = err.Error()
			} else {
				usb.Available = true
			}
		}
		out = append(out, usb)
	}
	return append(out, ram)
}

// isoKinds lists the usable stores that can hold ISOs (VM stores and the boot USB).
func (m *Manager) isoKinds() []string {
	out := []string{}
	for _, o := range m.StoreOptions() {
		if o.Available {
			out = append(out, o.ID)
		}
	}
	return out
}

// storeKinds lists the usable stores; VMs and ISOs are looked up on each.
func (m *Manager) storeKinds() []string {
	out := []string{}
	for _, o := range m.StoreOptions() {
		if o.Available && !o.ISOOnly {
			out = append(out, o.ID)
		}
	}
	return out
}

func (m *Manager) StoresAvailable() map[string]bool {
	out := map[string]bool{}
	for _, o := range m.StoreOptions() {
		out[o.ID] = o.Available && !o.ISOOnly
	}
	return out
}

// storeName is how a store is named in messages.
func storeName(kind string) string {
	if d, ok := strings.CutPrefix(kind, "disk:"); ok {
		return "/mnt/" + d
	}
	if kind == "ssd" {
		return "/mnt/ssd"
	}
	if kind == "usb" {
		return "the boot USB"
	}
	return strings.ToUpper(kind)
}

func storageID(kind string) (string, bool) { return storage.IDFor(kind) }

func validStore(kind string) bool {
	_, ok := storage.IDFor(kind)
	return kind == "ram" || ok
}

// validISOStore also accepts the boot USB.
func validISOStore(kind string) bool { return kind == "usb" || validStore(kind) }

type Caps struct {
	CreateOptions    bool            `json:"create_options"` // unified VM creation form supported
	CreateAutostart  bool            `json:"create_autostart"` // Autostart option supported when creating a VM
	KVM              bool            `json:"kvm"`
	CPUVirt          bool            `json:"cpu_virt"`
	IOMMU            bool            `json:"iommu"`
	CPUs             int             `json:"cpus"`
	Memory           int64           `json:"memory"`
	MemAvailable     int64           `json:"mem_available"`
	Stores           map[string]bool `json:"stores"`
	StoreList        []StoreOption   `json:"store_list"`
	Bridge           bool            `json:"bridge"`
	UEFI             bool            `json:"uefi"`
	Console          bool            `json:"console"`
	SecureBoot       bool            `json:"secure_boot"`
	TPM              bool            `json:"tpm"`
	QEMU             bool            `json:"qemu"`
	Libvirt          bool            `json:"libvirt"`
	Nested           bool            `json:"nested"` // kvm module allows nested virtualization
	LibvirtError     string          `json:"libvirt_error,omitempty"`
	Net              NetInfo         `json:"net"`
}

type NetInfo struct {
	Uplink   *string `json:"uplink"`
	Wireless bool    `json:"wireless"`
	Subnet   *string `json:"subnet"`
	HostIP   *string `json:"host_ip"`
	Gateway  *string `json:"gateway"`
}

func kvmUsable() bool { return syscall.Access("/dev/kvm", 6) == nil }

func (m *Manager) Capabilities() Caps {
	list := m.StoreOptions()
	c := Caps{CreateOptions: true, CreateAutostart: true, KVM: kvmUsable(), CPUs: runtime.NumCPU(), Stores: map[string]bool{}, StoreList: list}
	for _, o := range list {
		c.Stores[o.ID] = o.Available && !o.ISOOnly
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "flags") {
				for _, f := range strings.Fields(line) {
					c.CPUVirt = c.CPUVirt || f == "vmx" || f == "svm"
				}
				break
			}
		}
	}
	if entries, err := os.ReadDir("/sys/class/iommu"); err == nil && len(entries) > 0 {
		c.IOMMU = true
	}
	mem := meminfo()
	c.Memory, c.MemAvailable = mem["MemTotal"], mem["MemAvailable"]
	_, err := os.Stat("/sys/class/net/" + Bridge + "/bridge")
	c.Bridge = err == nil
	code, _ := OVMF()
	sb, _ := OVMFSecboot()
	c.UEFI, c.SecureBoot = code != "", sb != ""
	c.Console = isFile(filepath.Join(m.Paths.NoVNC, "core", "rfb.js"))
	c.TPM, c.QEMU = isFile(SWTPM), isFile(QEMU)
	c.Nested = c.KVM && NestedHost()
	if err := m.libvirtUp(); err != nil {
		c.LibvirtError = err.Error()
	} else {
		c.Libvirt = true
	}
	if up, err := uplink(); err == nil {
		dev, subnet, host := up.Dev, up.Net.String(), up.IP.String()
		c.Net = NetInfo{Uplink: &dev, Subnet: &subnet, HostIP: &host}
		if up.Gateway != "" {
			gw := up.Gateway
			c.Net.Gateway = &gw
		}
		_, err := os.Stat("/sys/class/net/" + dev + "/wireless")
		c.Net.Wireless = err == nil
	}
	return c
}

// folder is one VM's directory on a store.
type folder struct{ kind, path string }

// dirs lists VM folders (with a domain.xml) on every available store.
func (m *Manager) dirs() []folder {
	var out []folder
	for _, k := range m.storeKinds() {
		base, err := m.StoreRoot(k)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if NameRE.MatchString(e.Name()) && e.Name() != "iso" && isFile(filepath.Join(base, e.Name(), "domain.xml")) {
				out = append(out, folder{k, filepath.Join(base, e.Name())})
			}
		}
	}
	return out
}

// ---------------------------------------------------------------- ISOs ---

type ISO struct {
	ID       string `json:"id"`
	Store    string `json:"store"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Moving   string `json:"moving,omitempty"` // store it is being moved to
	Progress int    `json:"progress,omitempty"`
}

func (m *Manager) isoDir(kind string) (string, error) {
	base, err := m.StoreRoot(kind)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "iso"), nil
}

func (m *Manager) ISOs() []ISO {
	out := []ISO{}
	for _, k := range m.isoKinds() {
		dir, err := m.isoDir(k)
		if err != nil {
			continue
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !ISORE.MatchString(e.Name()) || !e.Type().IsRegular() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, ISO{ID: k + ":" + e.Name(), Store: k, Name: e.Name(), Size: info.Size()})
		}
	}
	m.mu.Lock()
	for i := range out {
		if mv := m.moves[out[i].ID]; mv != nil {
			out[i].Moving, out[i].Progress = mv.to, mv.progress()
		}
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ISOPath resolves a "store:name" reference ("" means no ISO).
func (m *Manager) ISOPath(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	i := strings.LastIndex(ref, ":") // "ram:x.iso", "disk:data:x.iso" or the older "ssd:x.iso"
	if i < 0 {
		return "", errors.New("Invalid ISO")
	}
	kind, name := ref[:i], ref[i+1:]
	if !validISOStore(kind) || !ISORE.MatchString(name) {
		return "", errors.New("Invalid ISO")
	}
	dir, err := m.isoDir(kind)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, name)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("ISO not found: " + name)
	}
	return p, nil
}

// ISOPrecheck validates an upload before any byte is sent.
func (m *Manager) ISOPrecheck(kind, name string, length int64) (string, error) {
	if !validISOStore(kind) || !ISORE.MatchString(name) {
		return "", errors.New("Use a file name ending in .iso (letters, digits, dot, dash, underscore).")
	}
	dir, err := m.isoDir(kind)
	if err != nil {
		return "", err
	}
	if length <= 0 || length > maxISO {
		return "", errors.New("ISO must be under 64 GiB.")
	}
	if kind == "usb" {
		if f, err := m.usbMount(); err == nil && f[2] == "vfat" && length > fat32Max {
			return "", fmt.Errorf("The boot USB is FAT32, which cannot hold a file of 4 GiB or more; this ISO is %s. Keep it on a disk, or reformat the USB as exFAT when you next rebuild it.", human(length))
		}
	}
	reserve := int64(256 * mib)
	switch kind {
	case "ram":
		reserve = 512 * mib
	case "usb":
		reserve = 64 * mib // room for lbu commit and the package cache
	}
	free := freeBytes(filepath.Dir(dir))
	if length+reserve > free {
		where := storeName(kind)
		if kind == "ram" {
			where = fmt.Sprintf("RAM storage (capped at %s, half of the server memory)", human(m.RAMStoreSize()))
		}
		return "", fmt.Errorf("Not enough space in %s: this ISO needs %s, %s is free.", where, human(length), human(max(0, free-reserve)))
	}
	if kind == "ram" {
		if avail := meminfo()["MemAvailable"]; length+gib > avail {
			return "", fmt.Errorf("Not enough free memory: this ISO needs %s plus 1 GiB for the host, %s is available. Stop VMs or containers, or use a disk.", human(length), human(avail))
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
		return "", errors.New("An ISO with this name already exists. Delete it first or rename the file.")
	}
	return dir, nil
}

func randomMAC() string {
	var b [3]byte
	rand.Read(b[:])
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2])
}

// isoRef turns a host path back into "store:name" for the page ("" if it is not a known ISO).
func (m *Manager) isoRef(path string) string {
	if path == "" {
		return ""
	}
	for _, k := range m.isoKinds() {
		if dir, err := m.isoDir(k); err == nil && filepath.Dir(path) == dir && ISORE.MatchString(filepath.Base(path)) {
			return k + ":" + filepath.Base(path)
		}
	}
	return "file:" + path
}
