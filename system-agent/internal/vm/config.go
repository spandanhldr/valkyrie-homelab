// Package vm manages QEMU/KVM virtual machines. QEMU itself drops to the unprivileged
// valvm account inside a seccomp sandbox; its control (QMP) and console (VNC) sockets
// live in root-only folders. The caller only ever supplies validated settings.
package vm

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"valkyrie.local/system-agent/internal/storage"
)

var (
	NameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	ISORE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}\.iso$`)
)

const (
	VMUser         = "valvm"
	Bridge         = "br0"
	ramShare       = 0.5
	gib            = 1 << 30
	mib            = 1 << 20
	maxISO   int64 = 64 * gib
)

var reservedPorts = map[int]bool{22: true, 80: true, 443: true, 5353: true, 9443: true, 9444: true, 9445: true, 9446: true, 9447: true}

type Forward struct {
	Proto string `json:"proto"`
	Host  int    `json:"host"`
	Guest int    `json:"guest"`
}

type Network struct {
	Mode     string    `json:"mode"`
	Forwards []Forward `json:"forwards"`
	IP       string    `json:"ip"`
}

// Config is stored as vm.json in the VM's folder (same format as the earlier manager).
type Config struct {
	Name       string  `json:"name"`
	Created    int64   `json:"created"`
	MAC        string  `json:"mac"`
	DiskGB     int     `json:"disk_gb"`
	OS         string  `json:"os"`
	Firmware   string  `json:"firmware"`
	SecureBoot bool    `json:"secure_boot,omitempty"`
	TPM        bool    `json:"tpm,omitempty"`
	CPUs       int     `json:"cpus"`
	Memory     int     `json:"memory"`
	Autostart  bool    `json:"autostart"`
	ISO        string  `json:"iso"`
	Network    Network `json:"network"`
	Storage    string  `json:"-"`
}

// Paths groups every host location the manager touches (overridable in tests).
type Paths struct {
	Run       string         // /run/valkyrie-vms
	Disks     storage.Finder // data disks mounted under /mnt
	NoVNC     string
	Mounts    string
	LANIPFile string
	Owner     uint32
}

func DefaultPaths() Paths {
	return Paths{Run: "/run/valkyrie-vms", Disks: storage.Default(), NoVNC: "/usr/share/novnc", Mounts: "/proc/mounts",
		LANIPFile: "/etc/valkyrie-install/ip"}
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
		if _, err := run("mount", "-t", "tmpfs", "-o", fmt.Sprintf("size=%dm,mode=0700,nosuid,nodev,noexec", m.RAMStoreSize()/mib),
			"valkyrie-vm-ram", target); err != nil {
			return err
		}
	}
	return os.Chmod(target, 0o700)
}

// StoreRoot returns the validated folder for VMs on the chosen storage.
func (m *Manager) StoreRoot(kind string) (string, error) {
	switch kind {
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

func slicesContains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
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
	return append(out, ram)
}

// storeKinds lists the usable stores; VMs and ISOs are looked up on each.
func (m *Manager) storeKinds() []string {
	out := []string{}
	for _, o := range m.StoreOptions() {
		if o.Available {
			out = append(out, o.ID)
		}
	}
	return out
}

func (m *Manager) StoresAvailable() map[string]bool {
	out := map[string]bool{}
	for _, o := range m.StoreOptions() {
		out[o.ID] = o.Available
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
	return strings.ToUpper(kind)
}

func validStore(kind string) bool {
	_, ok := storage.IDFor(kind)
	return kind == "ram" || ok
}

type Caps struct {
	KVM          bool            `json:"kvm"`
	CPUVirt      bool            `json:"cpu_virt"`
	IOMMU        bool            `json:"iommu"`
	CPUs         int             `json:"cpus"`
	Memory       int64           `json:"memory"`
	MemAvailable int64           `json:"mem_available"`
	Stores       map[string]bool `json:"stores"`
	StoreList    []StoreOption   `json:"store_list"`
	Bridge       bool            `json:"bridge"`
	UEFI         bool            `json:"uefi"`
	Console      bool            `json:"console"`
	SecureBoot   bool            `json:"secure_boot"`
	TPM          bool            `json:"tpm"`
	QEMU         bool            `json:"qemu"`
	Net          NetInfo         `json:"net"`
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
	c := Caps{KVM: kvmUsable(), CPUs: runtime.NumCPU(), Stores: map[string]bool{}, StoreList: list}
	for _, o := range list {
		c.Stores[o.ID] = o.Available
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

type folder struct{ kind, path string }

// dirs lists saved VMs on every available storage.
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
			if NameRE.MatchString(e.Name()) && e.Name() != "iso" && isFile(filepath.Join(base, e.Name(), "vm.json")) {
				out = append(out, folder{k, filepath.Join(base, e.Name())})
			}
		}
	}
	return out
}

func readConfig(dir string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, "vm.json"))
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.Network.Mode == "" {
		c.Network.Mode = "nat"
	}
	if c.Firmware == "" {
		c.Firmware = "bios"
	}
	if c.OS == "" {
		c.OS = "linux"
	}
	if c.Network.Forwards == nil {
		c.Network.Forwards = []Forward{}
	}
	return &c, nil
}

func (m *Manager) Load(name string) (*Config, string, error) {
	for _, f := range m.dirs() {
		if filepath.Base(f.path) == name {
			if err := m.trusted(f.path); err != nil {
				return nil, "", err
			}
			c, err := readConfig(f.path)
			if err != nil {
				return nil, "", err
			}
			c.Name, c.Storage = name, f.kind
			return c, f.path, nil
		}
	}
	return nil, "", errors.New("No such VM")
}

func save(c *Config, dir string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "vm.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "vm.json"))
}

// ---------------------------------------------------------------- ISOs ---

type ISO struct {
	ID    string `json:"id"`
	Store string `json:"store"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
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
	for _, k := range m.storeKinds() {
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
	if !validStore(kind) || !ISORE.MatchString(name) {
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
	if !validStore(kind) || !ISORE.MatchString(name) {
		return "", errors.New("Use a file name ending in .iso (letters, digits, dot, dash, underscore).")
	}
	dir, err := m.isoDir(kind)
	if err != nil {
		return "", err
	}
	if length <= 0 || length > maxISO {
		return "", errors.New("ISO must be under 64 GiB.")
	}
	reserve := int64(256 * mib)
	if kind == "ram" {
		reserve = 512 * mib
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

// Input is what the dashboard sends for create and edit.
type Input struct {
	Name      string   `json:"name"`
	Storage   string   `json:"storage"`
	DiskGB    *int     `json:"disk_gb"`
	OS        string   `json:"os"`
	Firmware  string   `json:"firmware"`
	CPUs      *int     `json:"cpus"`
	Memory    *int     `json:"memory"`
	Autostart *bool    `json:"autostart"`
	ISO       *string  `json:"iso"`
	Network   *Network `json:"network"`
}

// Validate returns a clean config from user input (existing is nil when creating).
func (m *Manager) Validate(in Input, existing *Config) (*Config, error) {
	caps := m.Capabilities()
	var c Config
	if existing != nil {
		c = *existing
	} else {
		if !NameRE.MatchString(in.Name) || in.Name == "iso" {
			return nil, errors.New(`Name: lowercase letters, digits and hyphens, up to 31 characters (not "iso").`)
		}
		if id, ok := storage.IDFor(in.Storage); ok {
			in.Storage = id
		}
		if !validStore(in.Storage) || !caps.Stores[in.Storage] {
			return nil, errors.New("Choose available storage: RAM, or a disk with a Linux filesystem mounted under /mnt (Disks → Mount).")
		}
		c = Config{Name: in.Name, Storage: in.Storage, Created: time.Now().Unix(), MAC: randomMAC()}
		disk := 0
		if in.DiskGB != nil {
			disk = *in.DiskGB
		}
		root, _ := m.StoreRoot(in.Storage)
		limit := freeBytes(root) / gib
		if in.Storage == "ram" {
			limit = min(limit, caps.MemAvailable/2/gib)
		}
		limit = max(1, limit)
		if disk < 1 || int64(disk) > limit || disk > 16384 {
			return nil, fmt.Errorf("Disk size: 1 to %d GiB on %s.", limit, storeName(in.Storage))
		}
		c.DiskGB = disk
		c.OS = "linux"
		if in.OS == "windows" {
			c.OS = "windows"
		}
		c.Firmware = "bios"
		if in.Firmware == "uefi" || c.OS == "windows" {
			c.Firmware = "uefi"
		}
		if c.Firmware == "uefi" && !caps.UEFI {
			if c.OS == "windows" {
				return nil, errors.New("UEFI firmware (ovmf) is not installed. Re-run the installer with the vm component.")
			}
			return nil, errors.New("UEFI firmware (ovmf) is not installed. Re-run the installer or choose BIOS.")
		}
		if c.OS == "windows" {
			if disk < 32 {
				return nil, errors.New("Windows needs a disk of at least 32 GiB (Windows 11: 64 GiB).")
			}
			c.SecureBoot, c.TPM = caps.SecureBoot, caps.TPM
		}
		c.CPUs, c.Memory = 1, 1024
		c.Network = Network{Mode: "nat", Forwards: []Forward{}}
	}
	if in.CPUs != nil {
		c.CPUs = *in.CPUs
	}
	if in.Memory != nil {
		c.Memory = *in.Memory
	}
	if c.CPUs < 1 || c.CPUs > caps.CPUs {
		return nil, fmt.Errorf("CPUs: 1 to %d.", caps.CPUs)
	}
	maxMem := max(256, int(caps.Memory/mib)-1024)
	if c.Memory < 128 || c.Memory > maxMem {
		return nil, fmt.Errorf("Memory: 128 to %d MiB (1 GiB stays reserved for the host, which runs in RAM).", maxMem)
	}
	if c.OS == "windows" && c.Memory < 2048 {
		return nil, errors.New("Windows needs at least 2048 MiB of memory (Windows 11: 4096 MiB).")
	}
	if in.Autostart != nil {
		c.Autostart = *in.Autostart
	}
	if c.Autostart && c.Storage == "ram" {
		return nil, errors.New("VMs in RAM are lost at reboot and cannot start automatically.")
	}
	if in.ISO != nil {
		if *in.ISO != "" && *in.ISO != c.ISO { // a missing, already-attached ISO must not block other edits
			if _, err := m.ISOPath(*in.ISO); err != nil {
				return nil, err
			}
		}
		c.ISO = *in.ISO
	}
	netIn := c.Network
	if in.Network != nil {
		netIn = *in.Network
	}
	clean := Network{Mode: netIn.Mode, Forwards: []Forward{}}
	if clean.Mode == "" {
		clean.Mode = "nat"
	}
	others := map[string]*Config{}
	for _, f := range m.dirs() {
		if n := filepath.Base(f.path); n != c.Name {
			if oc, err := readConfig(f.path); err == nil {
				others[n] = oc
			}
		}
	}
	switch clean.Mode {
	case "nat":
		seen := map[string]bool{}
		if len(netIn.Forwards) > 16 {
			netIn.Forwards = netIn.Forwards[:16]
		}
		for _, f := range netIn.Forwards {
			key := f.Proto + ":" + strconv.Itoa(f.Host)
			if (f.Proto != "tcp" && f.Proto != "udp") || f.Host < 1024 || f.Host > 65535 || f.Guest < 1 || f.Guest > 65535 || reservedPorts[f.Host] || seen[key] {
				return nil, fmt.Errorf("Port forward %d: use a free host port from 1024 to 65535 (not 9443, 9444, 9445, 9446 or 9447).", f.Host)
			}
			seen[key] = true
			clean.Forwards = append(clean.Forwards, f)
		}
		for n, oc := range others {
			for _, f := range oc.Network.Forwards {
				if seen[f.Proto+":"+strconv.Itoa(f.Host)] {
					return nil, fmt.Errorf("A port forward is already used by VM %s.", n)
				}
			}
		}
	case "bridge":
		if !caps.Bridge {
			return nil, errors.New("Bridge br0 does not exist. Create it with: doas sh vm/bridge.sh <ethernet-interface>")
		}
	case "routed":
		if caps.Net.Subnet == nil {
			return nil, errors.New("No network uplink found.")
		}
		_, subnet, _ := net.ParseCIDR(*caps.Net.Subnet)
		ip := net.ParseIP(netIn.IP).To4()
		if ip == nil {
			return nil, errors.New("LAN IP: enter a free address in " + *caps.Net.Subnet)
		}
		bcast := make(net.IP, 4)
		for i := range bcast {
			bcast[i] = subnet.IP.To4()[i] | ^subnet.Mask[i]
		}
		gw := ""
		if caps.Net.Gateway != nil {
			gw = *caps.Net.Gateway
		}
		if !subnet.Contains(ip) || ip.Equal(subnet.IP) || ip.Equal(bcast) || ip.String() == *caps.Net.HostIP || ip.String() == gw {
			return nil, fmt.Errorf("LAN IP must be a free address in %s, not the server or router.", subnet)
		}
		for n, oc := range others {
			if oc.Network.IP == ip.String() {
				return nil, fmt.Errorf("%s is already assigned to VM %s.", ip, n)
			}
		}
		clean.IP = ip.String()
	case "none":
	default:
		return nil, errors.New("Unknown network mode.")
	}
	c.Network = clean
	return &c, nil
}
