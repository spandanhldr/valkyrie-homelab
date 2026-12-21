package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"valkyrie.local/system-agent/internal/storage"
)

func testManager(t *testing.T) *Manager {
	d := t.TempDir()
	os.Chmod(d, 0o755)
	m := New()
	m.Paths = Paths{Run: filepath.Join(d, "run"), Disks: storage.Finder{Root: filepath.Join(d, "mnt")}, Mounts: filepath.Join(d, "mounts"),
		LANIPFile: filepath.Join(d, "ip"), SWTPM: filepath.Join(d, "swtpm"), Owner: uint32(os.Getuid())}
	os.MkdirAll(m.Paths.RAMStore(), 0o711)
	os.WriteFile(m.Paths.Mounts, []byte("valkyrie-vm-ram "+m.Paths.RAMStore()+" tmpfs rw 0 0\n"), 0o600)
	os.WriteFile(m.Paths.LANIPFile, []byte("192.168.1.100\n"), 0o600)
	return m
}

// The tests also run on the server during installation (alpine/core/setup.sh): they must
// never ask the machine's own libvirt anything, whatever it has installed.
func TestMain(m *testing.M) {
	Virsh = "/nonexistent/virsh"
	os.Exit(m.Run())
}

func TestXMLRoundTrip(t *testing.T) {
	src := `<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>
  <name>web</name>
  <metadata><valkyrie:vm xmlns:valkyrie="https://valkyrie.local/xmlns/vm/1"><valkyrie:storage>ram</valkyrie:storage></valkyrie:vm>
    <other:keep xmlns:other="urn:x"><other:a b="1 &amp; 2"/></other:keep></metadata>
  <devices><disk type='file' device='disk'><source file='/a b/c&lt;d.qcow2'/><target dev='vda' bus='virtio'/><custom-thing x='y'/></disk></devices>
  <qemu:commandline><qemu:arg value='-foo'/></qemu:commandline>
</domain>`
	n, err := ParseXML([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	out := n.String()
	for _, want := range []string{`xmlns:qemu="http://libvirt.org/schemas/domain/qemu/1.0"`, `<qemu:arg value="-foo"/>`, `<other:a b="1 &amp; 2"/>`,
		`file="/a b/c&lt;d.qcow2"`, `<custom-thing x="y"/>`, `<valkyrie:storage>ram</valkyrie:storage>`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	again, err := ParseXML([]byte(out))
	if err != nil || again.String() != out {
		t.Fatalf("not stable: %v", err)
	}
	if readMeta(n).Storage != "ram" {
		t.Fatal("metadata")
	}
	for _, bad := range []string{`<!DOCTYPE x [<!ENTITY a "b">]><domain/>`, `<a><b></a>`, `<a/><b/>`, ``} {
		if _, err := ParseXML([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLetters(t *testing.T) {
	for i, want := range map[int]string{0: "a", 25: "z", 26: "aa", 27: "ab"} {
		if got := letters(i); got != want {
			t.Errorf("%d: %s", i, got)
		}
	}
}

var testCaps = Caps{KVM: true, CPUs: 8, Memory: 16 << 30, UEFI: true, SecureBoot: true, TPM: true, IOMMU: true, Bridge: true, Stores: map[string]bool{"ram": true}}

// fakeFirmware points the OVMF lists at empty files (CI has no ovmf package).
func fakeFirmware(t *testing.T) {
	d := t.TempDir()
	for _, f := range []string{"CODE.fd", "VARS.fd", "CODE.secboot.fd", "VARS.ms.fd"} {
		os.WriteFile(filepath.Join(d, f), nil, 0o600)
	}
	oldA, oldB := ovmf, ovmfSecboot
	ovmf = [][2]string{{filepath.Join(d, "CODE.fd"), filepath.Join(d, "VARS.fd")}}
	ovmfSecboot = [][2]string{{filepath.Join(d, "CODE.secboot.fd"), filepath.Join(d, "VARS.ms.fd")}}
	t.Cleanup(func() { ovmf, ovmfSecboot = oldA, oldB })
}

func TestApplyAndRead(t *testing.T) {
	fakeFirmware(t)
	m := testManager(t)
	dir := t.TempDir()
	hw := preset(CreateInput{Name: "win", OS: "windows", CPUs: 4, Memory: 8192, DiskGB: 64, Storage: "ram"}, testCaps)
	if err := m.checkHardware(hw, testCaps, false); err != nil {
		t.Fatal(err)
	}
	dom := skeleton("win", true)
	meta := &Meta{Storage: "ram", NICs: map[string]*NICMeta{}, Firewall: Firewall{PolicyIn: "accept", PolicyOut: "accept"}}
	p, err := m.apply(dom, hw, dir, meta, testCaps, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.create) != 1 || p.create[0].path != filepath.Join(dir, "disk.qcow2") || p.create[0].gb != 64 {
		t.Fatalf("create %+v", p.create)
	}
	x := dom.String()
	for _, want := range []string{`<loader readonly="yes" type="pflash" secure="yes">`, `<nvram template=`, `<smm state="on"/>`,
		`<target dev="sda" bus="sata"/>`, `<target dev="sdb" bus="sata"/>`, `<model type="e1000e"/>`, `<tpm model="tpm-crb">`,
		`<hyperv mode="custom">`, `<clock offset="localtime">`, `<boot order="1"/>`, `<input type="tablet" bus="usb"/>`,
		`<source network="valkyrie"/>`, `<topology sockets="1" dies="1" cores="4" threads="1"/>`, `<memory unit="MiB">8192</memory>`} {
		if !strings.Contains(x, want) {
			t.Errorf("missing %s", want)
		}
	}
	// Reading it back gives the same model; a user's own element survives later edits.
	dom.Find("devices").Add(El("watchdog", "model", "itco", "action", "reset"))
	got := m.hardware(dom)
	if got.OS != "windows" || got.Firmware != "uefi" || !got.SecureBoot || !got.TPM || got.CPU.Cores != 4 || got.Memory != 8192 ||
		len(got.Disks) != 2 || got.Disks[0].Bus != "sata" || got.Disks[1].Device != "cdrom" || len(got.NICs) != 1 || got.NICs[0].Mode != "nat" {
		t.Fatalf("%+v", got)
	}
	mac := got.NICs[0].MAC
	// Edit: virtio disk, second NIC on the internal network, CPU topology, no TPM.
	got.Disks[0].ID, got.Disks[0].Bus, got.Disks[0].SizeGB = "sda", "virtio", 0
	got.Disks = append(got.Disks, Disk{Device: "disk", Bus: "scsi", SizeGB: 10, Cache: "none", IO: "native"})
	got.NICs = append(got.NICs, NIC{Model: "virtio", Mode: "internal", LinkUp: true})
	got.CPU = CPU{Sockets: 2, Cores: 2, Threads: 2, Mode: "host-model"}
	got.TPM, got.SecureBoot = false, false
	if err := m.checkHardware(got, testCaps, false); err != nil {
		t.Fatal(err)
	}
	p, err = m.apply(dom, got, dir, readMeta(dom), testCaps, false)
	if err != nil {
		t.Fatal(err)
	}
	x = dom.String()
	for _, want := range []string{`<target dev="vda" bus="virtio"/>`, `<target dev="sdb" bus="scsi"/>`, `<controller type="scsi" model="virtio-scsi"/>`,
		`<source network="valkyrie-internal"/>`, `<watchdog model="itco" action="reset"/>`, `<vcpu placement="static">8</vcpu>`, `address="` + mac + `"`} {
		if !strings.Contains(x, want) {
			t.Errorf("after edit, missing %s", want)
		}
	}
	if strings.Contains(x, "<tpm") || strings.Contains(x, "secure=") || strings.Contains(x, "<smm") {
		t.Error("TPM or Secure Boot left over")
	}
	if len(p.create) != 1 || p.create[0].path != filepath.Join(dir, "disk-2.qcow2") || len(p.deletes) != 1 {
		t.Fatalf("pending %+v (Secure Boot change recreates nvram)", p)
	}
	// Removing a disk can delete its file only inside the VM folder.
	got = m.hardware(dom)
	got.Disks = got.Disks[1:]
	got.DeleteFiles = []string{"vda"}
	p, err = m.apply(dom, got, dir, readMeta(dom), testCaps, false)
	if err != nil || len(p.deletes) != 1 || p.deletes[0] != filepath.Join(dir, "disk.qcow2") {
		t.Fatalf("%v %+v", err, p)
	}
	if _, err := m.apply(dom.Clone(), got, dir, readMeta(dom), testCaps, true); err != nil {
		t.Fatal(err)
	}
}

func TestCheckHardware(t *testing.T) {
	m := testManager(t)
	good := func() *Hardware {
		return preset(CreateInput{Name: "x", CPUs: 2, Memory: 1024, DiskGB: 10, Storage: "ram"}, testCaps)
	}
	noKVM := testCaps
	noKVM.KVM = false
	cases := map[string]func(h *Hardware){
		"cpu topology":       func(h *Hardware) { h.CPU.Sockets = 0 },
		"too many cpus":      func(h *Hardware) { h.CPU.Cores = 999 },
		"cpu model":          func(h *Hardware) { h.CPU.Mode, h.CPU.Model = "custom", "a b; rm" },
		"memory":             func(h *Hardware) { h.Memory = 64 },
		"bus":                func(h *Hardware) { h.Disks[0].Bus = "nvme0" },
		"cdrom virtio":       func(h *Hardware) { h.Disks[1].Bus = "virtio" },
		"cache":              func(h *Hardware) { h.Disks[0].Cache = "fast" },
		"native io":          func(h *Hardware) { h.Disks[0].IO = "native" },
		"serial":             func(h *Hardware) { h.Disks[0].Serial = "a b" },
		"duplicate boot":     func(h *Hardware) { h.Disks[1].Boot = 1 },
		"iso path":           func(h *Hardware) { h.Disks[1].ISO = "ram:../../etc/shadow.iso" },
		"mac":                func(h *Hardware) { h.NICs[0].MAC = "zz" },
		"nic mode":           func(h *Hardware) { h.NICs[0].Mode = "macvtap" },
		"pci address":        func(h *Hardware) { h.HostDevs = []HostDev{{Type: "pci", Address: "../../x"}} },
		"usb id":             func(h *Hardware) { h.HostDevs = []HostDev{{Type: "usb", Vendor: "046d", Product: "x"}} },
		"video":              func(h *Hardware) { h.Video = "voodoo" },
		"tablet without usb": func(h *Hardware) { h.USB = "none" },
		"autostart in ram":   func(h *Hardware) { h.Autostart = true },
		"secure boot pc":     func(h *Hardware) { h.Firmware, h.SecureBoot, h.Machine = "uefi", true, "pc" },
	}
	for name, change := range cases {
		h := good()
		change(h)
		if err := m.checkHardware(h, testCaps, false); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	h := good()
	if err := m.checkHardware(h, noKVM, false); err == nil {
		t.Error("host-passthrough without KVM accepted")
	}
	h.CPU.Mode = "maximum"
	if err := m.checkHardware(h, noKVM, false); err != nil {
		t.Error(err)
	}
	// IDE on q35 becomes SATA.
	h = good()
	h.Disks[1].Bus = "ide"
	if err := m.checkHardware(h, testCaps, false); err != nil || h.Disks[1].Bus != "sata" {
		t.Fatal(err, h.Disks[1].Bus)
	}
}

func TestFirewall(t *testing.T) {
	fw := Firewall{Enabled: true, PolicyIn: "drop", PolicyOut: "accept", AntiSpoof: true, Rules: []Rule{
		{Enabled: true, Dir: "in", Action: "accept", Proto: "tcp", Port: "22", Addr: "192.168.1.0/24", Comment: "ssh from LAN"},
		{Enabled: true, Dir: "in", Action: "accept", Proto: "tcp", Port: "8000:8100"},
		{Enabled: false, Dir: "in", Action: "accept", Proto: "udp", Port: "53"},
		{Enabled: true, Dir: "out", Action: "reject", Proto: "all", Addr: "10.0.0.5"},
	}}
	if err := CheckFirewall(&fw); err != nil {
		t.Fatal(err)
	}
	x := filterXML("web", fw)
	for _, want := range []string{`name="valkyrie-vm-web"`, `<filterref filter="clean-traffic"/>`,
		`<tcp srcipaddr="192.168.1.0" srcipmask="24" dstportstart="22" comment="ssh from LAN"/>`,
		`dstportstart="8000" dstportend="8100"`, `<rule action="reject" direction="out" priority="203">`, `<all dstipaddr="10.0.0.5" dstipmask="32"/>`,
		`<all state="ESTABLISHED,RELATED"/>`, `<rule action="drop" direction="in" priority="1000">`, `<all-ipv6/>`} {
		if !strings.Contains(x, want) {
			t.Errorf("missing %s in\n%s", want, x)
		}
	}
	if strings.Contains(x, "53") {
		t.Error("disabled rule present")
	}
	if off := filterXML("web", Firewall{}); strings.Contains(off, "<rule") {
		t.Error("disabled firewall has rules")
	}
	for _, bad := range []Rule{{Dir: "up", Action: "accept", Proto: "tcp"}, {Dir: "in", Action: "allow", Proto: "tcp"},
		{Dir: "in", Action: "accept", Proto: "icmp", Port: "22"}, {Dir: "in", Action: "accept", Proto: "tcp", Port: "70000"},
		{Dir: "in", Action: "accept", Proto: "tcp", Addr: "evil"}, {Dir: "in", Action: "accept", Proto: "tcp", Comment: "a\nb"}} {
		f := Firewall{Rules: []Rule{bad}}
		if CheckFirewall(&f) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestMetaRoundTrip(t *testing.T) {
	dom := skeleton("x", false)
	m := &Meta{Storage: "disk:data", OS: "windows", Autostart: true, Created: 5,
		NICs:     map[string]*NICMeta{"52:54:00:aa:bb:cc": {Mode: "nat", IP: "10.73.0.10", Forwards: []Forward{{"tcp", 2222, 22}}, Firewall: true}},
		Firewall: Firewall{Enabled: true, PolicyIn: "drop", PolicyOut: "accept", Rules: []Rule{{Enabled: true, Dir: "in", Action: "accept", Proto: "tcp", Port: "22", Comment: `a "b" <c>`}}}}
	writeMeta(dom, m)
	writeMeta(dom, m) // replaces, never duplicates
	back, err := ParseXML([]byte(dom.String()))
	if err != nil {
		t.Fatal(err)
	}
	got := readMeta(back)
	nm := got.NICs["52:54:00:aa:bb:cc"]
	if got.Storage != "disk:data" || got.OS != "windows" || !got.Autostart || nm == nil || nm.IP != "10.73.0.10" || len(nm.Forwards) != 1 ||
		!got.Firewall.Enabled || got.Firewall.Rules[0].Comment != `a "b" <c>` || strings.Count(dom.String(), "valkyrie:vm ") != 1 {
		t.Fatalf("%+v %+v", got, nm)
	}
}

func TestISOPaths(t *testing.T) {
	m := testManager(t)
	dir := filepath.Join(m.Paths.RAMStore(), "iso")
	os.MkdirAll(dir, 0o711)
	os.WriteFile(filepath.Join(dir, "x.iso"), []byte("x"), 0o600)
	if p, err := m.ISOPath("ram:x.iso"); err != nil || p != filepath.Join(dir, "x.iso") || m.isoRef(p) != "ram:x.iso" {
		t.Fatal(p, err)
	}
	for _, bad := range []string{"ram:../x.iso", "ram:x", "nope:x.iso", "ram:missing.iso"} {
		if _, err := m.ISOPath(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if m.isoRef("/etc/passwd") != "file:/etc/passwd" {
		t.Error("unknown file")
	}
}

func TestNestedAndKeptCPUFeatures(t *testing.T) {
	flag := virtFlag()
	if flag == "" {
		t.Skip("neither Intel nor AMD")
	}
	m := testManager(t)
	dom := skeleton("n", true)
	hw := preset(CreateInput{Name: "n", CPUs: 2, Memory: 1024, DiskGB: 5, Storage: "ram"}, testCaps)
	hw.CPU.Nested = true
	meta := &Meta{Storage: "ram", NICs: map[string]*NICMeta{}}
	if _, err := m.apply(dom, hw, t.TempDir(), meta, testCaps, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dom.String(), `<feature policy="require" name="`+flag+`"/>`) || !m.hardware(dom).CPU.Nested {
		t.Fatal(dom.Find("cpu").String())
	}
	// A feature added in the XML editor survives; nested off disables the flag.
	dom.Find("cpu").Add(El("feature", "policy", "require", "name", "pdpe1gb"))
	hw = m.hardware(dom)
	hw.CPU.Nested = false
	if _, err := m.apply(dom, hw, t.TempDir(), readMeta(dom), testCaps, false); err != nil {
		t.Fatal(err)
	}
	x := dom.Find("cpu").String()
	if !strings.Contains(x, `name="pdpe1gb"`) || !strings.Contains(x, `<feature policy="disable" name="`+flag+`"/>`) || strings.Count(x, `name="`+flag+`"`) != 1 {
		t.Fatal(x)
	}
	noKVM := testCaps
	noKVM.KVM = false
	hw.CPU.Nested, hw.CPU.Mode = true, "maximum"
	if m.checkHardware(hw, noKVM, false) == nil {
		t.Fatal("nested without KVM accepted")
	}
}

// A QEMU build without the virtio display (Alpine before its display packages are added):
// new VMs fall back to a model it has, and choosing virtio is refused with a clear message.
func TestVideoFallback(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "virsh")
	caps := `<domainCapabilities><cpu><mode name='custom'><model usable='yes'>qemu64</model></mode></cpu>` +
		`<devices><video supported='yes'><enum name='modelType'><value>vga</value><value>bochs</value><value>ramfb</value></enum></video></devices></domainCapabilities>`
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncat <<'EOF'\n"+caps+"\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := Virsh
	Virsh = fake
	defer func() { Virsh = old }()
	m := testManager(t)
	if v := m.videoFor("virtio"); v != "vga" {
		t.Fatalf("fallback %q", v)
	}
	hw := preset(CreateInput{Name: "v", CPUs: 1, Memory: 512, DiskGB: 1, Storage: "ram"}, testCaps)
	if err := m.checkHardware(hw, testCaps, false); err != nil {
		t.Fatalf("without libvirt in use the display is not checked: %v", err)
	}
	live := testCaps
	live.Libvirt = true
	if err := m.checkHardware(hw, live, false); err == nil || !strings.Contains(err.Error(), `no "virtio" display`) {
		t.Fatalf("got %v", err)
	}
	hw.Video = "vga"
	if err := m.checkHardware(hw, live, false); err != nil {
		t.Fatal(err)
	}
}

// The boot USB holds ISOs (never VM disks); ISOs move between stores in the background.
func TestUSBISOsAndMove(t *testing.T) {
	m := testManager(t)
	usb := filepath.Join(filepath.Dir(m.Paths.Run), "usb")
	os.MkdirAll(usb, 0o755)
	m.Paths.USB = usb
	f, _ := os.OpenFile(m.Paths.Mounts, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("/dev/sdz1 " + usb + " vfat rw,relatime 0 0\n")
	f.Close()

	var opt *StoreOption
	for _, o := range m.StoreOptions() {
		if o.ID == "usb" {
			opt = &o
		}
	}
	if opt == nil || !opt.Available || !opt.ISOOnly || opt.MaxFile != fat32Max {
		t.Fatalf("usb option: %+v", opt)
	}
	if m.StoresAvailable()["usb"] || m.Capabilities().Stores["usb"] {
		t.Fatal("VMs may not be created on the boot USB")
	}
	if _, err := m.ISOPrecheck("usb", "big.iso", 5*gib); err == nil || !strings.Contains(err.Error(), "FAT32") {
		t.Fatal("4 GiB FAT32 limit:", err)
	}
	if err := m.UploadISO("usb", "small.iso", 5, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if isos := m.ISOs(); len(isos) != 1 || isos[0].ID != "usb:small.iso" {
		t.Fatalf("%+v", isos)
	}
	p, err := m.ISOPath("usb:small.iso")
	if err != nil || m.isoRef(p) != "usb:small.iso" {
		t.Fatal(p, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o644 { // QEMU reads it without an owner change
		t.Fatal("mode", st.Mode())
	}
	if err := m.MoveISO("usb:small.iso", "usb"); err == nil {
		t.Fatal("moved onto itself")
	}
	if err := m.MoveISO("usb:small.iso", "disk:nope"); err == nil {
		t.Fatal("moved to a missing disk")
	}
	if err := m.MoveISO("usb:small.iso", "ram"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		m.mu.Lock()
		n := len(m.moves)
		m.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	isos := m.ISOs()
	if len(isos) != 1 || isos[0].ID != "ram:small.iso" || isos[0].Moving != "" {
		t.Fatalf("after move: %+v", isos)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Paths.RAMStore(), "iso", "small.iso")); string(b) != "hello" {
		t.Fatal("content", string(b))
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("source kept")
	}
	if err := m.DeleteISO("ram:small.iso"); err != nil || len(m.ISOs()) != 0 {
		t.Fatal(err)
	}
}
