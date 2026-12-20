package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"valkyrie.local/system-agent/internal/storage"
)

func testManager(t *testing.T) *Manager {
	d := t.TempDir()
	os.Chmod(d, 0o755)
	m := New()
	m.Paths = Paths{Run: filepath.Join(d, "run"), Disks: storage.Finder{Root: filepath.Join(d, "mnt")}, Mounts: filepath.Join(d, "mounts"),
		LANIPFile: filepath.Join(d, "ip"), Owner: uint32(os.Getuid())}
	os.MkdirAll(m.Paths.RAMStore(), 0o700)
	os.WriteFile(m.Paths.Mounts, []byte("valkyrie-vm-ram "+m.Paths.RAMStore()+" tmpfs rw 0 0\n"), 0o600)
	os.WriteFile(m.Paths.LANIPFile, []byte("192.168.1.100\n"), 0o600)
	m.drop = []string{"-run-with", "user=valvm"}
	return m
}

func ptr[T any](v T) *T { return &v }

func TestValidate(t *testing.T) {
	m := testManager(t)
	good := Input{Name: "web", Storage: "ram", DiskGB: ptr(1), CPUs: ptr(1), Memory: ptr(512)}
	c, err := m.Validate(good, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Firmware != "bios" || c.Network.Mode != "nat" || !strings.HasPrefix(c.MAC, "52:54:00:") {
		t.Fatalf("%+v", c)
	}
	bad := []Input{
		{Name: "../x", Storage: "ram", DiskGB: ptr(1)},
		{Name: "iso", Storage: "ram", DiskGB: ptr(1)},
		{Name: "x", Storage: "ssd", DiskGB: ptr(1)}, // SSD not mounted
		{Name: "x", Storage: "ram", DiskGB: ptr(0)},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), CPUs: ptr(9999)},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Memory: ptr(64)},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Autostart: ptr(true)},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), ISO: ptr("ram:../../etc/shadow.iso")},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), ISO: ptr("ram:missing.iso")},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Network: &Network{Mode: "nat", Forwards: []Forward{{"tcp", 9446, 80}}}},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Network: &Network{Mode: "nat", Forwards: []Forward{{"tcp", 80, 80}}}},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Network: &Network{Mode: "nat", Forwards: []Forward{{"sctp", 8080, 80}}}},
		{Name: "x", Storage: "ram", DiskGB: ptr(1), Network: &Network{Mode: "macvtap"}},
	}
	for _, in := range bad {
		if _, err := m.Validate(in, nil); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
	// A forward already used by another VM is refused.
	base := m.Paths.RAMStore()
	os.Mkdir(filepath.Join(base, "other"), 0o700)
	save(&Config{Name: "other", CPUs: 1, Memory: 512, Network: Network{Mode: "nat", Forwards: []Forward{{"tcp", 8080, 80}}}}, filepath.Join(base, "other"))
	in := good
	in.Network = &Network{Mode: "nat", Forwards: []Forward{{"tcp", 8080, 80}}}
	if _, err := m.Validate(in, nil); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("duplicate forward: %v", err)
	}
}

func TestLoadKeepsOldFormat(t *testing.T) {
	m := testManager(t)
	dir := filepath.Join(m.Paths.RAMStore(), "test")
	os.Mkdir(dir, 0o700)
	// vm.json as written by the earlier Python manager.
	os.WriteFile(filepath.Join(dir, "vm.json"), []byte(`{"name":"test","created":1,"mac":"52:54:00:aa:bb:cc","disk_gb":20,"os":"windows","firmware":"uefi","secure_boot":true,"tpm":true,"cpus":2,"memory":4096,"autostart":false,"iso":"ssd:win11.iso","network":{"mode":"nat","forwards":[{"proto":"tcp","host":3389,"guest":3389}],"ip":""}}`), 0o600)
	c, d, err := m.Load("test")
	if err != nil || d != dir || c.OS != "windows" || !c.TPM || c.Storage != "ram" || c.Network.Forwards[0].Host != 3389 {
		t.Fatalf("%v %+v", err, c)
	}
	list := m.List()
	if len(list) != 1 || list[0].State != "stopped" || list[0].ISO != "ssd:win11.iso" {
		t.Fatalf("%+v", list)
	}
}

func TestCommand(t *testing.T) {
	m := testManager(t)
	isoDir := filepath.Join(m.Paths.RAMStore(), "iso")
	os.Mkdir(isoDir, 0o700)
	os.WriteFile(filepath.Join(isoDir, "alpine.iso"), []byte("x"), 0o600)
	c := &Config{Name: "web", CPUs: 2, Memory: 1024, Firmware: "bios", OS: "linux", ISO: "ram:alpine.iso", MAC: "52:54:00:01:02:03"}
	args, _, err := m.Command(c, "/vms/web", "/run/s/web", []string{"-netdev", "user,id=n0"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"-run-with user=valvm", "-sandbox on,obsolete=deny,spawn=deny,resourcecontrol=deny",
		"file=/vms/web/disk.qcow2,format=qcow2", "-vnc unix:/run/s/web/vnc.sock", "file=" + filepath.Join(isoDir, "alpine.iso") + ",media=cdrom",
		"-smp 2,sockets=1,cores=2,threads=1", "-m 1024", "-nodefaults"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	c.ISO = "ram:gone.iso"
	if _, _, err := m.Command(c, "/vms/web", "/run/s/web", nil); err == nil {
		t.Error("missing ISO accepted")
	}
	c.ISO, c.OS = "", "windows"
	args, _, _ = m.Command(c, "/vms/web", "/run/s/web", nil)
	if j := strings.Join(args, " "); !strings.Contains(j, "ide-hd,drive=disk0") || !strings.Contains(j, "-rtc base=localtime") {
		t.Errorf("windows profile: %s", j)
	}
}

func TestISOPrecheck(t *testing.T) {
	m := testManager(t)
	for _, c := range []struct {
		kind, name string
		size       int64
	}{{"ram", "../x.iso", 10}, {"ram", "x.img", 10}, {"nfs", "x.iso", 10}, {"ram", "x.iso", 0}, {"ram", "x.iso", 65 << 30}, {"ssd", "x.iso", 10}} {
		if _, err := m.ISOPrecheck(c.kind, c.name, c.size); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if err := m.UploadISO("ram", "small.iso", 3, strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if isos := m.ISOs(); len(isos) != 1 || isos[0].ID != "ram:small.iso" || isos[0].Size != 3 {
		t.Fatalf("%+v", isos)
	}
	if err := m.UploadISO("ram", "short.iso", 10, strings.NewReader("abc")); err == nil {
		t.Fatal("short upload accepted")
	}
	if err := m.DeleteISO("ram:small.iso"); err != nil {
		t.Fatal(err)
	}
}

func TestTapName(t *testing.T) {
	if n := TapName("web"); !tapRE.MatchString(n) || len(n) > 15 {
		t.Fatalf("bad tap name %q", n)
	}
}

func TestDiskStores(t *testing.T) {
	m := testManager(t)
	mnt := m.Paths.Disks.Root
	for _, n := range []string{"ssd", "media", "stick"} {
		os.MkdirAll(filepath.Join(mnt, n), 0o755)
	}
	os.WriteFile(m.Paths.Mounts, []byte("valkyrie-vm-ram "+m.Paths.RAMStore()+" tmpfs rw 0 0\n"+
		"/dev/sda1 "+mnt+"/ssd ext4 rw 0 0\n/dev/nvme0n1p1 "+mnt+"/media xfs rw 0 0\n/dev/sdb1 "+mnt+"/stick vfat rw 0 0\n"), 0o600)
	caps := m.Capabilities()
	if !caps.Stores["ram"] || !caps.Stores["disk:ssd"] || !caps.Stores["disk:media"] || caps.Stores["disk:stick"] || len(caps.StoreList) != 4 {
		t.Fatalf("%+v", caps.Stores)
	}
	// A VM on a named disk; ISOs keep working with the old "ssd:" references.
	if err := m.Create(Input{Name: "nas", Storage: "disk:media", DiskGB: ptr(1)}); err != nil && !strings.Contains(err.Error(), "qemu-img") {
		t.Fatal(err)
	}
	if err := m.Create(Input{Name: "bad", Storage: "disk:stick", DiskGB: ptr(1)}); err == nil {
		t.Fatal("VM on a FAT disk accepted")
	}
	iso := filepath.Join(mnt, "ssd", "valkyrie-vms", "iso")
	os.MkdirAll(iso, 0o755)
	os.WriteFile(filepath.Join(iso, "alpine.iso"), []byte("x"), 0o644)
	for _, ref := range []string{"ssd:alpine.iso", "disk:ssd:alpine.iso"} {
		if p, err := m.ISOPath(ref); err != nil || p != filepath.Join(iso, "alpine.iso") {
			t.Errorf("%s: %q %v", ref, p, err)
		}
	}
	if _, err := m.ISOPath("disk:../x:alpine.iso"); err == nil {
		t.Error("bad store accepted")
	}
	found := false
	for _, i := range m.ISOs() {
		found = found || i.ID == "disk:ssd:alpine.iso"
	}
	if !found {
		t.Errorf("%+v", m.ISOs())
	}
	if _, err := m.ISOPrecheck("disk:media", "new.iso", 10); err != nil {
		t.Error(err)
	}
}
