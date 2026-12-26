package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The libvirt domain XML is the source of truth. A copy lives in the VM's folder
// (domain.xml) so the VM comes back when its disk is mounted, even though libvirt's own
// state in /etc and /var is in RAM. Valkyrie's own settings (storage, NIC modes, port
// forwards, firewall) are kept inside the XML under <metadata><valkyrie:vm>.

const (
	NS        = "https://valkyrie.local/xmlns/vm/1"
	NATNet    = "valkyrie"
	NATBridge = "vkbr0"
	IntNet    = "valkyrie-internal"
	IntBridge = "vkbr1"
)

// ------------------------------------------------------------- the model ---

type Forward struct {
	Proto string `json:"proto"`
	Host  int    `json:"host"`
	Guest int    `json:"guest"`
}

type CPU struct {
	Sockets int    `json:"sockets"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
	Mode    string `json:"mode"`   // host-passthrough, host-model, maximum, custom
	Model   string `json:"model"`  // custom only
	Nested  bool   `json:"nested"` // expose VT-x/AMD-V so the guest can run its own VMs
}

type Disk struct {
	ID       string  `json:"id"`     // current target (vda, sdb…); "" for a new disk
	Target   string  `json:"target"` // after saving
	Device   string  `json:"device"` // disk, cdrom
	Bus      string  `json:"bus"`
	File     string  `json:"file"`    // host path (read only)
	ISO      string  `json:"iso"`     // cdrom: "store:name" or ""
	SizeGB   float64 `json:"size_gb"` // disk: virtual size; for a new disk, the size to create
	Used     int64   `json:"used"`
	Format   string  `json:"format"`
	Cache    string  `json:"cache"`
	IO       string  `json:"io"`
	Discard  bool    `json:"discard"`
	ReadOnly bool    `json:"readonly"`
	Boot     int     `json:"boot"`
	Serial   string  `json:"serial"`
}

type NIC struct {
	MAC      string    `json:"mac"` // "" for a new card
	Model    string    `json:"model"`
	Mode     string    `json:"mode"` // nat, bridge, routed, internal
	IP       string    `json:"ip"`   // routed: chosen; nat: assigned by Valkyrie
	Forwards []Forward `json:"forwards"`
	Firewall bool      `json:"firewall"`
	LinkUp   bool      `json:"link_up"`
	Boot     int       `json:"boot"`
}

type HostDev struct {
	Type    string `json:"type"`    // pci, usb
	Address string `json:"address"` // pci 0000:01:00.0
	Vendor  string `json:"vendor"`  // usb 0x046d
	Product string `json:"product"` // usb 0xc52b
	Name    string `json:"name"`    // display only
	Boot    int    `json:"boot"`
	ROMBar  bool   `json:"rombar"`
}

type Hardware struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	OS          string    `json:"os"`      // linux, windows (defaults and hints)
	Machine     string    `json:"machine"` // q35, pc
	Firmware    string    `json:"firmware"`
	SecureBoot  bool      `json:"secure_boot"`
	TPM         bool      `json:"tpm"`
	CPU         CPU       `json:"cpu"`
	Memory      int       `json:"memory"` // MiB
	Disks       []Disk    `json:"disks"`
	NICs        []NIC     `json:"nics"`
	HostDevs    []HostDev `json:"hostdevs"`
	Video       string    `json:"video"`
	Display     bool      `json:"display"`
	Sound       string    `json:"sound"`
	USB         string    `json:"usb"`
	Tablet      bool      `json:"tablet"`
	GuestAgent  bool      `json:"guest_agent"`
	HyperV      bool      `json:"hyperv"`
	Clock       string    `json:"clock"`
	BootMenu    bool      `json:"boot_menu"`
	Autostart   bool      `json:"autostart"`
	Storage     string    `json:"storage"` // read only
	// Edits only: disk IDs whose image files are deleted when the disk is removed.
	DeleteFiles []string `json:"delete_files,omitempty"`
}

type Rule struct {
	Enabled bool   `json:"enabled"`
	Dir     string `json:"dir"`    // in (to the VM), out (from the VM)
	Action  string `json:"action"` // accept, drop, reject
	Proto   string `json:"proto"`  // all, tcp, udp, icmp
	Port    string `json:"port"`   // "", "22", "8000-8100"
	Addr    string `json:"addr"`   // in: source, out: destination; IPv4 address or CIDR
	Comment string `json:"comment"`
}

type Firewall struct {
	Enabled   bool   `json:"enabled"`
	PolicyIn  string `json:"policy_in"`
	PolicyOut string `json:"policy_out"`
	AntiSpoof bool   `json:"antispoof"`
	Rules     []Rule `json:"rules"`
}

// Meta is what Valkyrie keeps inside the domain XML.
type Meta struct {
	Storage   string
	OS        string
	Autostart bool
	Created   int64
	NICs      map[string]*NICMeta // by MAC
	Firewall  Firewall
}

type NICMeta struct {
	Mode     string
	IP       string
	Forwards []Forward
	Firewall bool
}

// ------------------------------------------------------------- metadata ---

func metaNode(dom *Node) *Node {
	md := dom.Find("metadata")
	if md == nil {
		return nil
	}
	for _, c := range md.Children {
		if strings.HasSuffix(c.Name, ":vm") && c.Attr("xmlns:"+strings.TrimSuffix(c.Name, ":vm")) == NS {
			return c
		}
	}
	return nil
}

func readMeta(dom *Node) *Meta {
	m := &Meta{OS: "linux", NICs: map[string]*NICMeta{}, Firewall: Firewall{PolicyIn: "accept", PolicyOut: "accept", Rules: []Rule{}}}
	n := metaNode(dom)
	if n == nil {
		return m
	}
	p := strings.TrimSuffix(n.Name, "vm")
	for _, c := range n.Children {
		switch strings.TrimPrefix(c.Name, p) {
		case "storage":
			m.Storage = c.Text
		case "os":
			m.OS = c.Text
		case "autostart":
			m.Autostart = c.Text == "yes"
		case "created":
			m.Created, _ = strconv.ParseInt(c.Text, 10, 64)
		case "nic":
			nm := &NICMeta{Mode: c.Attr("mode"), IP: c.Attr("ip"), Firewall: c.Attr("firewall") == "yes", Forwards: []Forward{}}
			for _, f := range c.Children {
				h, _ := strconv.Atoi(f.Attr("host"))
				g, _ := strconv.Atoi(f.Attr("guest"))
				nm.Forwards = append(nm.Forwards, Forward{Proto: f.Attr("proto"), Host: h, Guest: g})
			}
			m.NICs[strings.ToLower(c.Attr("mac"))] = nm
		case "firewall":
			fw := Firewall{Enabled: c.Attr("enabled") == "yes", PolicyIn: c.Attr("in"), PolicyOut: c.Attr("out"), AntiSpoof: c.Attr("antispoof") == "yes", Rules: []Rule{}}
			for _, r := range c.Children {
				fw.Rules = append(fw.Rules, Rule{Enabled: r.Attr("enabled") != "no", Dir: r.Attr("dir"), Action: r.Attr("action"), Proto: r.Attr("proto"),
					Port: r.Attr("port"), Addr: r.Attr("addr"), Comment: r.Attr("comment")})
			}
			if fw.PolicyIn == "" {
				fw.PolicyIn = "accept"
			}
			if fw.PolicyOut == "" {
				fw.PolicyOut = "accept"
			}
			m.Firewall = fw
		}
	}
	return m
}

func writeMeta(dom *Node, m *Meta) {
	md := dom.Find("metadata")
	if md == nil {
		// libvirt keeps <metadata> after <description>/<title>; any position is accepted on define.
		md = &Node{Name: "metadata"}
		dom.Children = append([]*Node{md}, dom.Children...)
	}
	if old := metaNode(dom); old != nil {
		md.Remove(old)
	}
	yes := map[bool]string{true: "yes", false: "no"}
	v := El("valkyrie:vm", "xmlns:valkyrie", NS)
	v.Add(El("valkyrie:storage").WithText(m.Storage))
	v.Add(El("valkyrie:os").WithText(m.OS))
	v.Add(El("valkyrie:autostart").WithText(yes[m.Autostart]))
	v.Add(El("valkyrie:created").WithText(strconv.FormatInt(m.Created, 10)))
	macs := make([]string, 0, len(m.NICs))
	for mac := range m.NICs {
		macs = append(macs, mac)
	}
	sortStrings(macs)
	for _, mac := range macs {
		nm := m.NICs[mac]
		n := El("valkyrie:nic", "mac", mac, "mode", nm.Mode, "firewall", yes[nm.Firewall])
		if nm.IP != "" {
			n.SetAttr("ip", nm.IP)
		}
		for _, f := range nm.Forwards {
			n.Add(El("valkyrie:forward", "proto", f.Proto, "host", strconv.Itoa(f.Host), "guest", strconv.Itoa(f.Guest)))
		}
		v.Add(n)
	}
	fw := m.Firewall
	f := v.Add(El("valkyrie:firewall", "enabled", yes[fw.Enabled], "in", fw.PolicyIn, "out", fw.PolicyOut, "antispoof", yes[fw.AntiSpoof]))
	for _, r := range fw.Rules {
		f.Add(El("valkyrie:rule", "enabled", yes[r.Enabled], "dir", r.Dir, "action", r.Action, "proto", r.Proto, "port", r.Port, "addr", r.Addr, "comment", r.Comment))
	}
	md.Add(v)
}

// ------------------------------------------------------------- reading ---

func text(n *Node, path string) string {
	if c := n.Find(path); c != nil {
		return strings.TrimSpace(c.Text)
	}
	return ""
}

func bootOrder(n *Node) int {
	if b := n.Find("boot"); b != nil {
		v, _ := strconv.Atoi(b.Attr("order"))
		return v
	}
	return 0
}

func memMiB(n *Node) int {
	if n == nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(n.Text), 10, 64)
	switch strings.ToLower(n.Attr("unit")) {
	case "b", "bytes":
		v /= mib
	case "", "k", "kib":
		v /= 1024
	case "kb":
		v = v * 1000 / mib
	case "g", "gib":
		v *= 1024
	case "mb":
		v = v * 1000 * 1000 / mib
	}
	return int(v)
}

func machineKind(machine string) string {
	if strings.Contains(machine, "q35") {
		return "q35"
	}
	return "pc"
}

type imgInfo struct {
	Virtual int64 `json:"virtual-size"`
	Actual  int64 `json:"actual-size"`
	Format  string
}

func qemuImgInfo(path string) (imgInfo, error) {
	var i imgInfo
	out, err := run(QEMUImg, "info", "-U", "--output=json", path)
	if err != nil {
		return i, err
	}
	err = json.Unmarshal([]byte(out), &i)
	return i, err
}

// Hardware reads the editable view of a domain.
func (m *Manager) hardware(dom *Node) *Hardware {
	meta := readMeta(dom)
	hw := &Hardware{Name: text(dom, "name"), Description: text(dom, "description"), OS: meta.OS, Storage: meta.Storage,
		Autostart: meta.Autostart, Disks: []Disk{}, NICs: []NIC{}, HostDevs: []HostDev{}, Video: "none", Sound: "none", USB: "none", Clock: "utc"}
	hw.Memory = memMiB(dom.Find("memory"))
	if os := dom.Find("os"); os != nil {
		if t := os.Find("type"); t != nil {
			hw.Machine = machineKind(t.Attr("machine"))
		}
		hw.Firmware = "bios"
		if os.Find("loader") != nil || os.Attr("firmware") == "efi" {
			hw.Firmware = "uefi"
			hw.SecureBoot = os.Find("loader") != nil && os.Find("loader").Attr("secure") == "yes"
		}
		if bm := os.Find("bootmenu"); bm != nil {
			hw.BootMenu = bm.Attr("enable") == "yes"
		}
	}
	vcpus, _ := strconv.Atoi(text(dom, "vcpu"))
	hw.CPU = CPU{Sockets: 1, Cores: max(1, vcpus), Threads: 1, Mode: "host-passthrough"}
	if c := dom.Find("cpu"); c != nil {
		hw.CPU.Mode = c.Attr("mode")
		if hw.CPU.Mode == "" {
			hw.CPU.Mode = "custom"
		}
		if t := c.Find("topology"); t != nil {
			hw.CPU.Sockets, _ = strconv.Atoi(t.Attr("sockets"))
			hw.CPU.Cores, _ = strconv.Atoi(t.Attr("cores"))
			hw.CPU.Threads, _ = strconv.Atoi(t.Attr("threads"))
		}
		hw.CPU.Model = text(c, "model")
		hw.CPU.Nested = hw.CPU.Mode == "host-passthrough" && NestedHost() // implicit with passthrough
		for _, f := range c.All("feature") {
			if n := f.Attr("name"); n == "vmx" || n == "svm" {
				hw.CPU.Nested = f.Attr("policy") == "require" || f.Attr("policy") == "force"
			}
		}
	}
	if c := dom.Find("clock"); c != nil && c.Attr("offset") == "localtime" {
		hw.Clock = "localtime"
	}
	hw.HyperV = dom.Find("features/hyperv") != nil
	devs := dom.Find("devices")
	if devs == nil {
		devs = &Node{}
	}
	for _, d := range devs.All("disk") {
		device := d.Attr("device")
		if device != "disk" && device != "cdrom" {
			continue
		}
		t := d.Find("target")
		if t == nil {
			continue
		}
		disk := Disk{ID: t.Attr("dev"), Target: t.Attr("dev"), Device: device, Bus: t.Attr("bus"), Boot: bootOrder(d),
			ReadOnly: d.Find("readonly") != nil, Serial: text(d, "serial")}
		if src := d.Find("source"); src != nil {
			disk.File = src.Attr("file")
			if disk.File == "" {
				disk.File = src.Attr("dev")
			}
		}
		if dr := d.Find("driver"); dr != nil {
			disk.Format, disk.Cache, disk.IO = dr.Attr("type"), dr.Attr("cache"), dr.Attr("io")
			disk.Discard = dr.Attr("discard") == "unmap"
		}
		if device == "cdrom" {
			disk.ISO = m.isoRef(disk.File)
		} else if disk.File != "" {
			if info, err := qemuImgInfo(disk.File); err == nil {
				disk.SizeGB = float64(info.Virtual) / gib
				disk.Used = info.Actual
			}
		}
		hw.Disks = append(hw.Disks, disk)
	}
	for _, i := range devs.All("interface") {
		mac := ""
		if mn := i.Find("mac"); mn != nil {
			mac = strings.ToLower(mn.Attr("address"))
		}
		nic := NIC{MAC: mac, Model: "virtio", LinkUp: true, Boot: bootOrder(i), Forwards: []Forward{}}
		if mo := i.Find("model"); mo != nil {
			nic.Model = mo.Attr("type")
		}
		if l := i.Find("link"); l != nil && l.Attr("state") == "down" {
			nic.LinkUp = false
		}
		switch i.Attr("type") {
		case "bridge":
			nic.Mode = "bridge"
		case "ethernet":
			nic.Mode = "routed"
		case "network":
			nic.Mode = "nat"
			if s := i.Find("source"); s != nil && s.Attr("network") == IntNet {
				nic.Mode = "internal"
			}
		default:
			nic.Mode = i.Attr("type")
		}
		if nm := meta.NICs[mac]; nm != nil {
			nic.IP, nic.Forwards, nic.Firewall = nm.IP, nm.Forwards, nm.Firewall
		}
		nic.Firewall = nic.Firewall || i.Find("filterref") != nil
		hw.NICs = append(hw.NICs, nic)
	}
	for _, h := range devs.All("hostdev") {
		hd := HostDev{Type: h.Attr("type"), Boot: bootOrder(h), ROMBar: true}
		src := h.Find("source")
		if src == nil {
			continue
		}
		switch hd.Type {
		case "pci":
			if a := src.Find("address"); a != nil {
				hd.Address = pciAddr(a)
			}
			if r := h.Find("rom"); r != nil && r.Attr("bar") == "off" {
				hd.ROMBar = false
			}
		case "usb":
			if v := src.Find("vendor"); v != nil {
				hd.Vendor = v.Attr("id")
			}
			if p := src.Find("product"); p != nil {
				hd.Product = p.Attr("id")
			}
		}
		hw.HostDevs = append(hw.HostDevs, hd)
	}
	if v := devs.Find("video"); v != nil {
		if mo := v.Find("model"); mo != nil {
			hw.Video = mo.Attr("type")
		}
	}
	hw.Display = devs.Find("graphics") != nil
	if s := devs.Find("sound"); s != nil {
		hw.Sound = s.Attr("model")
	}
	for _, c := range devs.All("controller") {
		if c.Attr("type") == "usb" {
			hw.USB = c.Attr("model")
			if hw.USB == "" {
				hw.USB = "piix3-uhci"
			}
		}
	}
	for _, in := range devs.All("input") {
		hw.Tablet = hw.Tablet || in.Attr("type") == "tablet"
	}
	for _, ch := range devs.All("channel") {
		if t := ch.Find("target"); t != nil && t.Attr("name") == "org.qemu.guest_agent.0" {
			hw.GuestAgent = true
		}
	}
	hw.TPM = devs.Find("tpm") != nil
	return hw
}

func pciAddr(a *Node) string {
	h := func(s string, w int) string {
		v, _ := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 32)
		return fmt.Sprintf("%0*x", w, v)
	}
	return h(a.Attr("domain"), 4) + ":" + h(a.Attr("bus"), 2) + ":" + h(a.Attr("slot"), 2) + "." + h(a.Attr("function"), 1)
}

// ------------------------------------------------------------ validation ---

var (
	diskBuses  = map[string]bool{"virtio": true, "sata": true, "scsi": true, "ide": true, "usb": true}
	caches     = map[string]bool{"none": true, "writeback": true, "writethrough": true, "unsafe": true, "directsync": true}
	ios        = map[string]bool{"": true, "native": true, "threads": true, "io_uring": true}
	nicModels  = map[string]bool{"virtio": true, "e1000e": true, "e1000": true, "rtl8139": true, "vmxnet3": true}
	nicModes   = map[string]bool{"nat": true, "bridge": true, "routed": true, "internal": true}
	videos     = map[string]bool{"virtio": true, "qxl": true, "vga": true, "bochs": true, "ramfb": true, "none": true}
	sounds     = map[string]bool{"none": true, "ich9": true, "ich6": true, "ac97": true, "usb": true}
	usbs       = map[string]bool{"qemu-xhci": true, "nec-xhci": true, "ich9-ehci1": true, "none": true}
	cpuModes   = map[string]bool{"host-passthrough": true, "host-model": true, "maximum": true, "custom": true}
	macRE      = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
	pciRE      = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	usbIDRE    = regexp.MustCompile(`^0x[0-9a-f]{4}$`)
	cpuModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	serialRE   = regexp.MustCompile(`^[A-Za-z0-9_-]{0,20}$`)
)

// checkHardware cleans the model and refuses anything libvirt or the host cannot run.
func (m *Manager) checkHardware(hw *Hardware, caps Caps, running bool) error {
	if len(hw.Description) > 2000 {
		return errors.New("Description: up to 2000 characters.")
	}
	if hw.Machine != "q35" && hw.Machine != "pc" {
		return errors.New("Machine type: q35 or i440fx (pc).")
	}
	if hw.Firmware != "bios" && hw.Firmware != "uefi" {
		return errors.New("Firmware: BIOS or UEFI.")
	}
	if hw.Firmware == "uefi" && !caps.UEFI {
		return errors.New("UEFI firmware (ovmf) is not installed. Re-run the installer with the vm component.")
	}
	if hw.Firmware != "uefi" {
		hw.SecureBoot = false
	}
	if hw.SecureBoot && !caps.SecureBoot {
		return errors.New("Secure Boot firmware is not installed (package ovmf).")
	}
	if hw.SecureBoot && hw.Machine != "q35" {
		return errors.New("Secure Boot needs the q35 machine type.")
	}
	if hw.TPM && !caps.TPM {
		return errors.New("swtpm is not installed: re-run the installer with the vm component.")
	}
	c := &hw.CPU
	if c.Sockets < 1 || c.Cores < 1 || c.Threads < 1 || c.Sockets*c.Cores*c.Threads > caps.CPUs*4 || c.Sockets*c.Cores*c.Threads > 255 {
		return fmt.Errorf("CPUs: sockets × cores × threads must be 1 to %d.", min(255, caps.CPUs*4))
	}
	if !cpuModes[c.Mode] {
		return errors.New("CPU type: host-passthrough, host-model, maximum or a named model.")
	}
	if !caps.KVM && (c.Mode == "host-passthrough" || c.Mode == "host-model") {
		return errors.New("This CPU type needs KVM, which is not available: choose Maximum or a named model.")
	}
	if c.Nested && !caps.KVM {
		return errors.New("Nested virtualization needs KVM on this server (VT-x/AMD-V enabled in the BIOS).")
	}
	if c.Mode == "custom" {
		if !cpuModelRE.MatchString(c.Model) {
			return errors.New("CPU model: choose one from the list.")
		}
	} else {
		c.Model = ""
	}
	maxMem := max(256, int(caps.Memory/mib)-512)
	if hw.Memory < 128 || hw.Memory > maxMem {
		return fmt.Errorf("Memory: 128 to %d MiB (512 MiB stays for the host, which runs in RAM).", maxMem)
	}
	if !videos[hw.Video] || !sounds[hw.Sound] || !usbs[hw.USB] {
		return errors.New("Unknown video, sound or USB controller type.")
	}
	if caps.Libvirt && hw.Video != "none" && m.videoFor(hw.Video) != hw.Video {
		return fmt.Errorf("This server's QEMU has no %q display. Choose another one, or update the vm component with the installer (it adds Alpine's QEMU display packages).", hw.Video)
	}
	if hw.Clock != "utc" && hw.Clock != "localtime" {
		return errors.New("Clock: UTC or local time.")
	}
	if hw.Autostart && hw.Storage == "ram" {
		return errors.New("VMs in RAM are lost at reboot and cannot start automatically.")
	}
	if hw.USB == "none" && hw.Tablet {
		return errors.New("The USB tablet (mouse) needs a USB controller.")
	}
	if len(hw.Disks) > 24 || len(hw.NICs) > 8 || len(hw.HostDevs) > 16 {
		return errors.New("Up to 24 drives, 8 network cards and 16 host devices.")
	}
	boots := map[int]bool{}
	checkBoot := func(b int, what string) error {
		if b < 0 || b > 64 {
			return fmt.Errorf("%s: boot order 0 (no) to 64.", what)
		}
		if b > 0 && boots[b] {
			return fmt.Errorf("Boot order %d is used twice.", b)
		}
		boots[b] = true
		return nil
	}
	for i := range hw.Disks {
		d := &hw.Disks[i]
		what := fmt.Sprintf("Drive %d", i+1)
		if d.Device != "disk" && d.Device != "cdrom" {
			return fmt.Errorf("%s: disk or CD/DVD.", what)
		}
		if d.Bus == "ide" && hw.Machine == "q35" {
			d.Bus = "sata" // q35 has no IDE
		}
		if !diskBuses[d.Bus] || (d.Device == "cdrom" && d.Bus == "virtio") {
			return fmt.Errorf("%s: bus virtio, SATA, SCSI, IDE or USB (CD/DVD: not virtio).", what)
		}
		if d.Cache == "" {
			d.Cache = "writeback"
		}
		if !caches[d.Cache] || !ios[d.IO] {
			return fmt.Errorf("%s: unknown cache or I/O mode.", what)
		}
		if d.IO == "native" && d.Cache != "none" && d.Cache != "directsync" {
			return fmt.Errorf("%s: native I/O needs cache none or directsync.", what)
		}
		if !serialRE.MatchString(d.Serial) {
			return fmt.Errorf("%s: serial is up to 20 letters, digits, - or _.", what)
		}
		if err := checkBoot(d.Boot, what); err != nil {
			return err
		}
		if d.Device == "cdrom" {
			d.ReadOnly = true
			if d.ISO != "" {
				if _, err := m.ISOPath(d.ISO); err != nil {
					return fmt.Errorf("%s: %v", what, err)
				}
			}
		} else if d.ID == "" && (d.SizeGB < 1 || d.SizeGB > 65536) {
			return fmt.Errorf("%s: size 1 to 65536 GiB.", what)
		}
	}
	natIPs := map[string]bool{}
	for i := range hw.NICs {
		n := &hw.NICs[i]
		what := fmt.Sprintf("Network card %d", i+1)
		n.MAC = strings.ToLower(n.MAC)
		if n.MAC != "" && !macRE.MatchString(n.MAC) {
			return fmt.Errorf("%s: MAC address like 52:54:00:12:34:56.", what)
		}
		if !nicModels[n.Model] || !nicModes[n.Mode] {
			return fmt.Errorf("%s: unknown model or network mode.", what)
		}
		if n.Mode == "bridge" && !caps.Bridge {
			return errors.New("Bridge br0 does not exist. Create it with: doas sh vm/bridge.sh <ethernet-interface>")
		}
		if n.Mode != "nat" {
			n.Forwards = []Forward{}
		}
		if n.Mode != "routed" && n.Mode != "nat" {
			n.IP = ""
		}
		if n.Mode == "nat" && n.IP != "" {
			natIPs[n.IP] = true
		}
		if err := checkBoot(n.Boot, what); err != nil {
			return err
		}
	}
	for i := range hw.HostDevs {
		h := &hw.HostDevs[i]
		what := fmt.Sprintf("Host device %d", i+1)
		switch h.Type {
		case "pci":
			h.Address = strings.ToLower(h.Address)
			if !pciRE.MatchString(h.Address) {
				return fmt.Errorf("%s: PCI address like 0000:01:00.0.", what)
			}
			if !caps.IOMMU {
				return errors.New("PCI passthrough needs IOMMU: enable VT-d/AMD-Vi in the BIOS and IOMMU in the installer (vm component).")
			}
			if _, err := os.Stat("/sys/bus/pci/devices/" + h.Address); err != nil && !running {
				return fmt.Errorf("%s: no PCI device %s on this server.", what, h.Address)
			}
		case "usb":
			h.Vendor, h.Product = strings.ToLower(h.Vendor), strings.ToLower(h.Product)
			if !usbIDRE.MatchString(h.Vendor) || !usbIDRE.MatchString(h.Product) {
				return fmt.Errorf("%s: USB vendor and product IDs like 0x046d.", what)
			}
			if hw.USB == "none" {
				return errors.New("USB devices need a USB controller.")
			}
		default:
			return fmt.Errorf("%s: PCI or USB.", what)
		}
		if err := checkBoot(h.Boot, what); err != nil {
			return err
		}
	}
	return nil
}

// ------------------------------------------------------------- building ---

// skeleton is a new domain with the devices every Valkyrie VM has.
func skeleton(name string, kvm bool) *Node {
	typ := "qemu"
	if kvm {
		typ = "kvm"
	}
	return El("domain", "type", typ).With(
		El("name").WithText(name),
		El("metadata"),
		El("memory", "unit", "MiB").WithText("1024"),
		El("vcpu", "placement", "static").WithText("1"),
		El("os").With(El("type", "arch", "x86_64", "machine", "q35").WithText("hvm")),
		El("features").With(El("acpi"), El("apic")),
		El("clock", "offset", "utc"),
		El("on_poweroff").WithText("destroy"), El("on_reboot").WithText("restart"), El("on_crash").WithText("destroy"),
		El("pm").With(El("suspend-to-mem", "enabled", "no"), El("suspend-to-disk", "enabled", "no")),
		El("devices").With(
			El("memballoon", "model", "virtio").With(El("stats", "period", "5")),
			El("rng", "model", "virtio").With(El("backend", "model", "random").WithText("/dev/urandom")),
		),
	)
}

func targetPrefix(bus string) string {
	switch bus {
	case "virtio":
		return "vd"
	case "ide":
		return "hd"
	}
	return "sd"
}

func letters(i int) string { // 0 → a, 25 → z, 26 → aa
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('a'+(i-1)%26)) + s
	}
	return s
}

func setBoot(n *Node, order int) {
	n.RemoveAll("boot")
	if order > 0 {
		n.Add(El("boot", "order", strconv.Itoa(order)))
	}
}

func setElem(parent *Node, name string, on bool, build func() *Node) {
	have := parent.Find(name)
	switch {
	case on && have == nil:
		parent.Add(build())
	case !on && have != nil:
		parent.RemoveAll(name)
	}
}

// stripAddresses removes libvirt's device addresses so it assigns new ones (machine type
// or bus changes).
func stripAddresses(n *Node) {
	keep := n.Children[:0]
	for _, c := range n.Children {
		if c.Name == "address" && n.Name != "source" {
			continue
		}
		if c.Name == "controller" && (c.Attr("type") == "pci" || c.Attr("type") == "sata" || c.Attr("type") == "ide") {
			continue
		}
		stripAddresses(c)
		keep = append(keep, c)
	}
	n.Children = keep
}

// pending describes files to create, resize and delete once libvirt accepted the new XML.
type pending struct {
	create  []newDisk
	resize  []resizeDisk
	deletes []string
}
type newDisk struct {
	path string
	gb   float64
}
type resizeDisk struct {
	target, path string
	gb           float64
}

// apply writes the model into the domain XML. Elements Valkyrie does not manage are left
// alone, and managed devices are updated in place so their other settings survive.
func (m *Manager) apply(dom *Node, hw *Hardware, dir string, meta *Meta, caps Caps, running bool) (*pending, error) {
	p := &pending{}
	prev := m.hardware(dom)
	dom.RemoveAll("description")
	if hw.Description != "" {
		// <description> goes before <metadata> by convention; libvirt accepts any order.
		dom.Children = append([]*Node{El("description").WithText(hw.Description)}, dom.Children...)
	}
	mem := dom.Ensure("memory")
	mem.Attrs, mem.Text = nil, strconv.Itoa(hw.Memory)
	mem.SetAttr("unit", "MiB")
	cur := dom.Ensure("currentMemory")
	cur.Attrs, cur.Text = nil, strconv.Itoa(hw.Memory)
	cur.SetAttr("unit", "MiB")
	vcpu := dom.Ensure("vcpu")
	vcpu.Text = strconv.Itoa(hw.CPU.Sockets * hw.CPU.Cores * hw.CPU.Threads)
	vcpu.DelAttr("current")
	cpu := dom.Ensure("cpu")
	// Keep what the XML editor added (other features, NUMA, cache…); rebuild the rest.
	keep := []*Node{}
	for _, c := range cpu.Children {
		if c.Name == "model" || c.Name == "topology" || c.Name == "vendor" {
			continue
		}
		if c.Name == "feature" && (c.Attr("name") == "vmx" || c.Attr("name") == "svm") {
			continue
		}
		keep = append(keep, c)
	}
	cpu.Attrs, cpu.Children = nil, nil
	cpu.SetAttr("mode", hw.CPU.Mode)
	switch hw.CPU.Mode {
	case "host-passthrough":
		cpu.SetAttr("check", "none").SetAttr("migratable", "on")
	case "custom":
		cpu.SetAttr("match", "exact").SetAttr("check", "partial")
		cpu.Add(El("model", "fallback", "allow").WithText(hw.CPU.Model))
	}
	cpu.Add(El("topology", "sockets", strconv.Itoa(hw.CPU.Sockets), "dies", "1", "cores", strconv.Itoa(hw.CPU.Cores), "threads", strconv.Itoa(hw.CPU.Threads)))
	cpu.Children = append(cpu.Children, keep...)
	if flag := virtFlag(); flag != "" && caps.KVM {
		policy := "disable"
		if hw.CPU.Nested {
			policy = "require"
		}
		cpu.Add(El("feature", "policy", policy, "name", flag))
	}

	osn := dom.Ensure("os")
	typ := osn.Ensure("type")
	if machineKind(typ.Attr("machine")) != hw.Machine || typ.Attr("machine") == "" {
		typ.SetAttr("machine", hw.Machine)
		if prev.Machine != "" && prev.Machine != hw.Machine {
			stripAddresses(dom.Ensure("devices"))
		}
	}
	osn.RemoveAll("boot") // per-device boot order instead
	osn.DelAttr("firmware")
	osn.RemoveAll("firmware")
	if hw.Firmware == "uefi" {
		code, vars := OVMF()
		if hw.SecureBoot {
			code, vars = OVMFSecboot()
		}
		loader := osn.Ensure("loader")
		loader.Attrs, loader.Text = nil, code
		loader.SetAttr("readonly", "yes").SetAttr("type", "pflash")
		if hw.SecureBoot {
			loader.SetAttr("secure", "yes")
		}
		nv := osn.Ensure("nvram")
		nv.Attrs, nv.Text = nil, filepath.Join(dir, "nvram.fd")
		if vars != "" {
			nv.SetAttr("template", vars)
		}
		if prev.Firmware == "uefi" && prev.SecureBoot != hw.SecureBoot && !running {
			p.deletes = append(p.deletes, filepath.Join(dir, "nvram.fd")) // new keys: recreated from the template
		}
	} else {
		osn.RemoveAll("loader")
		osn.RemoveAll("nvram")
	}
	setElem(osn, "bootmenu", hw.BootMenu, func() *Node { return El("bootmenu", "enable", "yes", "timeout", "3000") })
	feat := dom.Ensure("features")
	setElem(feat, "acpi", true, func() *Node { return El("acpi") })
	setElem(feat, "apic", true, func() *Node { return El("apic") })
	setElem(feat, "smm", hw.SecureBoot, func() *Node { return El("smm", "state", "on") })
	feat.RemoveAll("hyperv")
	if hw.HyperV {
		hv := El("hyperv", "mode", "custom")
		for _, f := range []string{"relaxed", "vapic", "vpindex", "runtime", "synic", "stimer", "reset", "frequencies", "tlbflush", "ipi"} {
			hv.Add(El(f, "state", "on"))
		}
		hv.Add(El("spinlocks", "state", "on", "retries", "8191"))
		feat.Add(hv)
	}
	clock := dom.Ensure("clock")
	clock.Attrs, clock.Children = nil, nil
	clock.SetAttr("offset", hw.Clock)
	if hw.OS == "windows" || hw.HyperV {
		clock.With(El("timer", "name", "rtc", "tickpolicy", "catchup"), El("timer", "name", "pit", "tickpolicy", "delay"), El("timer", "name", "hpet", "present", "no"))
		if hw.HyperV {
			clock.Add(El("timer", "name", "hypervclock", "present", "yes"))
		}
	}
	devs := dom.Ensure("devices")

	// --- drives
	existing := map[string]*Node{}
	for _, d := range devs.All("disk") {
		if t := d.Find("target"); t != nil {
			existing[t.Attr("dev")] = d
		}
	}
	used := map[string]bool{}
	nextFile := 1
	fileFor := func() string {
		for {
			name := "disk.qcow2"
			if nextFile > 1 {
				name = fmt.Sprintf("disk-%d.qcow2", nextFile)
			}
			nextFile++
			path := filepath.Join(dir, name)
			if _, err := os.Lstat(path); os.IsNotExist(err) && !pathInDisks(devs, path) {
				return path
			}
		}
	}
	counters := map[string]int{}
	// libvirt derives drive addresses from disk target indices when omitted.
	// Track every bus receiving a new target so old controller slots cannot
	// collide with the targets we are assigning in this save.
	changedDriveBuses := map[string]bool{}
	var ordered []*Node
	for i := range hw.Disks {
		d := &hw.Disks[i]
		node := existing[d.ID]
		if d.ID != "" && node == nil {
			return nil, fmt.Errorf("Drive %s no longer exists: reload the page.", d.ID)
		}
		if node != nil {
			used[d.ID] = true
			if node.Attr("device") != d.Device {
				return nil, fmt.Errorf("Drive %s cannot change between disk and CD/DVD.", d.ID)
			}
		} else {
			node = El("disk", "type", "file", "device", d.Device)
			if d.Device == "disk" {
				path := fileFor()
				p.create = append(p.create, newDisk{path, d.SizeGB})
				node.Add(El("driver", "name", "qemu", "type", "qcow2"))
				node.Add(El("source", "file", path))
			} else {
				node.Add(El("driver", "name", "qemu", "type", "raw"))
			}
		}
		t := node.Ensure("target")
		pre := targetPrefix(d.Bus)
		target := pre + letters(counters[pre])
		counters[pre]++
		oldBus, oldTarget := t.Attr("bus"), t.Attr("dev")
		if oldBus != d.Bus {
			node.RemoveAll("address")
		}
		if oldBus != d.Bus || oldTarget != target || node.Find("address") == nil {
			changedDriveBuses[d.Bus] = true
		}
		t.Attrs = nil
		t.SetAttr("dev", target).SetAttr("bus", d.Bus)
		d.Target = target
		drv := node.Ensure("driver")
		drv.SetAttr("name", "qemu")
		drv.SetAttr("cache", d.Cache)
		if d.IO != "" {
			drv.SetAttr("io", d.IO)
		} else {
			drv.DelAttr("io")
		}
		if d.Device == "disk" && d.Discard {
			drv.SetAttr("discard", "unmap")
		} else {
			drv.DelAttr("discard")
		}
		if d.Device == "cdrom" {
			node.SetAttr("type", "file")
			node.RemoveAll("source")
			if d.ISO != "" {
				path, _ := m.ISOPath(d.ISO)
				node.Add(El("source", "file", path))
			}
		}
		setElem(node, "readonly", d.ReadOnly, func() *Node { return El("readonly") })
		node.RemoveAll("serial")
		if d.Serial != "" {
			node.Add(El("serial").WithText(d.Serial))
		}
		setBoot(node, d.Boot)
		// Grow a disk (shrinking would destroy data).
		if d.ID != "" && d.Device == "disk" {
			src := node.Find("source")
			if src != nil && src.Attr("file") != "" {
				old := 0.0
				for _, pd := range prev.Disks {
					if pd.ID == d.ID {
						old = pd.SizeGB
					}
				}
				if d.SizeGB > old+0.01 {
					if d.SizeGB > 65536 {
						return nil, fmt.Errorf("Drive %s: up to 65536 GiB.", d.ID)
					}
					p.resize = append(p.resize, resizeDisk{t.Attr("dev"), src.Attr("file"), d.SizeGB})
				} else if d.SizeGB < old-0.01 && d.SizeGB > 0 {
					return nil, fmt.Errorf("Drive %s: disks can grow but not shrink (%.0f GiB now).", d.ID, old)
				}
			}
		}
		ordered = append(ordered, node)
	}
	for id, node := range existing {
		if used[id] || (node.Attr("device") != "disk" && node.Attr("device") != "cdrom") {
			continue
		}
		devs.Remove(node)
		if src := node.Find("source"); src != nil && src.Attr("file") != "" && node.Attr("device") == "disk" {
			for _, del := range hw.DeleteFiles {
				if del == id {
					if running {
						return nil, errors.New("Shut the VM down before deleting a disk's file.")
					}
					if filepath.Dir(src.Attr("file")) != dir {
						return nil, fmt.Errorf("Drive %s: only files in the VM's folder are deleted. Remove it from the folder yourself.", id)
					}
					p.deletes = append(p.deletes, src.Attr("file"))
				}
			}
		}
	}
	// A drive address belongs to a controller slot, not just to the disk node.
	// Renaming sdb to sda while keeping its original SATA unit 1 would conflict
	// with a new sdb whose implicit address is also unit 1. Reset all managed
	// drive addresses on each affected bus together (including unchanged names,
	// which may have non-default slot assignments from an earlier edit).
	// Keep explicit addresses on untouched buses and PCI/USB addresses on
	// devices that did not change bus. libvirt assigns the new drive addresses.
	for _, node := range ordered {
		if changedDriveBuses[node.Find("target").Attr("bus")] {
			if a := node.Find("address"); a != nil && a.Attr("type") == "drive" {
				node.RemoveAll("address")
			}
		}
	}
	// Drives keep their order: remove them all and insert them where the first one was.
	devs.Remove(ordered...)
	insertDevices(devs, "disk", ordered)
	if hasBus(hw.Disks, "scsi") {
		found := false
		for _, c := range devs.All("controller") {
			found = found || (c.Attr("type") == "scsi" && c.Attr("model") == "virtio-scsi")
		}
		if !found {
			devs.Add(El("controller", "type", "scsi", "model", "virtio-scsi"))
		}
	}

	// --- network cards
	ifaces := map[string]*Node{}
	for _, i := range devs.All("interface") {
		if mn := i.Find("mac"); mn != nil {
			ifaces[strings.ToLower(mn.Attr("address"))] = i
		}
	}
	meta.NICs = map[string]*NICMeta{}
	var nicNodes []*Node
	for i := range hw.NICs {
		n := &hw.NICs[i]
		node := ifaces[n.MAC]
		if n.MAC == "" || node == nil {
			if n.MAC == "" {
				n.MAC = randomMAC()
			}
			node = El("interface").With(El("mac", "address", n.MAC))
		}
		delete(ifaces, n.MAC)
		node.Attrs = nil
		node.RemoveAll("source")
		node.RemoveAll("target")
		switch n.Mode {
		case "nat":
			node.SetAttr("type", "network").Add(El("source", "network", NATNet))
		case "internal":
			node.SetAttr("type", "network").Add(El("source", "network", IntNet))
		case "bridge":
			node.SetAttr("type", "bridge").Add(El("source", "bridge", Bridge))
		case "routed":
			node.SetAttr("type", "ethernet").Add(El("target", "dev", TapName(hw.Name+"/"+n.MAC), "managed", "no"))
		}
		mo := node.Ensure("model")
		mo.Attrs = nil
		mo.SetAttr("type", n.Model)
		node.RemoveAll("link")
		if !n.LinkUp {
			node.Add(El("link", "state", "down"))
		}
		node.RemoveAll("filterref")
		if n.Firewall {
			node.Add(El("filterref", "filter", FilterName(hw.Name)))
		}
		setBoot(node, n.Boot)
		meta.NICs[n.MAC] = &NICMeta{Mode: n.Mode, IP: n.IP, Forwards: n.Forwards, Firewall: n.Firewall}
		nicNodes = append(nicNodes, node)
	}
	for _, gone := range ifaces {
		devs.Remove(gone)
	}
	devs.Remove(nicNodes...)
	insertDevices(devs, "interface", nicNodes)

	// --- host devices
	var hostNodes []*Node
	oldHost := map[string]*Node{}
	for _, h := range devs.All("hostdev") {
		key := h.Attr("type") + ":"
		if src := h.Find("source"); src != nil {
			if a := src.Find("address"); a != nil && h.Attr("type") == "pci" {
				key += pciAddr(a)
			} else if v, pr := src.Find("vendor"), src.Find("product"); v != nil && pr != nil {
				key += v.Attr("id") + ":" + pr.Attr("id")
			}
		}
		oldHost[key] = h
	}
	for _, h := range hw.HostDevs {
		key := h.Type + ":" + h.Address
		if h.Type == "usb" {
			key = "usb:" + h.Vendor + ":" + h.Product
		}
		node := oldHost[key]
		delete(oldHost, key)
		if node == nil {
			node = El("hostdev", "mode", "subsystem", "type", h.Type, "managed", "yes")
			src := node.Add(El("source"))
			if h.Type == "pci" {
				dom, rest, _ := strings.Cut(h.Address, ":")
				bus, rest, _ := strings.Cut(rest, ":")
				slot, fn, _ := strings.Cut(rest, ".")
				src.Add(El("address", "domain", "0x"+dom, "bus", "0x"+bus, "slot", "0x"+slot, "function", "0x"+fn))
			} else {
				src.Add(El("vendor", "id", h.Vendor))
				src.Add(El("product", "id", h.Product))
			}
		}
		if h.Type == "pci" {
			node.RemoveAll("rom")
			if !h.ROMBar {
				node.Add(El("rom", "bar", "off"))
			}
		}
		setBoot(node, h.Boot)
		hostNodes = append(hostNodes, node)
	}
	for _, gone := range oldHost {
		devs.Remove(gone)
	}
	devs.Remove(hostNodes...)
	insertDevices(devs, "hostdev", hostNodes)

	// --- display, sound, USB, inputs, channels, TPM
	if v := devs.Find("video"); hw.Video == "none" {
		devs.RemoveAll("video")
	} else if v == nil || v.Find("model") == nil || v.Find("model").Attr("type") != hw.Video {
		devs.RemoveAll("video")
		mo := El("model", "type", hw.Video, "heads", "1", "primary", "yes")
		if hw.Video == "qxl" {
			mo.SetAttr("ram", "65536").SetAttr("vram", "65536").SetAttr("vgamem", "16384")
		}
		devs.Add(El("video").With(mo))
	}
	setElem(devs, "graphics", hw.Display, func() *Node {
		return El("graphics", "type", "vnc").With(El("listen", "type", "socket"))
	})
	if s := devs.Find("sound"); hw.Sound == "none" {
		devs.RemoveAll("sound")
	} else if s == nil || s.Attr("model") != hw.Sound {
		devs.RemoveAll("sound")
		devs.Add(El("sound", "model", hw.Sound))
	}
	var usbCtl *Node
	for _, c := range devs.All("controller") {
		if c.Attr("type") == "usb" {
			if usbCtl == nil && c.Attr("model") == hw.USB {
				usbCtl = c
				continue
			}
			devs.Remove(c)
		}
	}
	if usbCtl == nil {
		c := El("controller", "type", "usb", "model", hw.USB)
		if hw.USB == "qemu-xhci" || hw.USB == "nec-xhci" {
			c.SetAttr("ports", "15")
		}
		devs.Add(c)
	}
	for _, in := range devs.All("input") {
		if in.Attr("type") == "tablet" && !hw.Tablet {
			devs.Remove(in)
		}
	}
	if hw.Tablet && !hasInput(devs, "tablet") {
		devs.Add(El("input", "type", "tablet", "bus", "usb"))
	}
	var ga *Node
	for _, ch := range devs.All("channel") {
		if t := ch.Find("target"); t != nil && t.Attr("name") == "org.qemu.guest_agent.0" {
			ga = ch
		}
	}
	if ga != nil && !hw.GuestAgent {
		devs.Remove(ga)
	} else if ga == nil && hw.GuestAgent {
		devs.Add(El("channel", "type", "unix").With(El("target", "type", "virtio", "name", "org.qemu.guest_agent.0")))
	}
	if t := devs.Find("tpm"); t != nil && !hw.TPM {
		devs.RemoveAll("tpm")
	} else if t == nil && hw.TPM {
		model := "tpm-crb"
		if hw.Machine != "q35" {
			model = "tpm-tis"
		}
		devs.Add(El("tpm", "model", model).With(El("backend", "type", "emulator", "version", "2.0")))
	}

	meta.OS, meta.Autostart = hw.OS, hw.Autostart
	writeMeta(dom, meta)
	return p, nil
}

func pathInDisks(devs *Node, path string) bool {
	for _, d := range devs.All("disk") {
		if s := d.Find("source"); s != nil && s.Attr("file") == path {
			return true
		}
	}
	return false
}

func hasBus(disks []Disk, bus string) bool {
	for _, d := range disks {
		if d.Bus == bus {
			return true
		}
	}
	return false
}

func hasInput(devs *Node, typ string) bool {
	for _, in := range devs.All("input") {
		if in.Attr("type") == typ {
			return true
		}
	}
	return false
}

// insertDevices puts nodes after the last device of the same kind still present, or after
// the emulator/at the start, keeping libvirt's usual grouping.
func insertDevices(devs *Node, kind string, nodes []*Node) {
	if len(nodes) == 0 {
		return
	}
	pos := 0
	for i, c := range devs.Children {
		if c.Name == kind || c.Name == "emulator" || (kind != "disk" && (c.Name == "disk" || c.Name == "controller" || c.Name == "filesystem")) {
			pos = i + 1
		}
	}
	rest := append([]*Node(nil), devs.Children[pos:]...)
	devs.Children = append(append(devs.Children[:pos], nodes...), rest...)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func nowUnix() int64 { return time.Now().Unix() }

// virtFlag is the CPU feature that gives a guest hardware virtualization: vmx (Intel) or
// svm (AMD); "" on other CPUs.
func virtFlag() string {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	switch {
	case strings.Contains(string(data), "GenuineIntel"):
		return "vmx"
	case strings.Contains(string(data), "AuthenticAMD"):
		return "svm"
	}
	return ""
}

// NestedHost reports whether the KVM module lets guests run their own VMs.
func NestedHost() bool {
	for _, p := range []string{"/sys/module/kvm_intel/parameters/nested", "/sys/module/kvm_amd/parameters/nested"} {
		if b, err := os.ReadFile(p); err == nil {
			v := strings.TrimSpace(string(b))
			return v == "Y" || v == "1"
		}
	}
	return false
}
