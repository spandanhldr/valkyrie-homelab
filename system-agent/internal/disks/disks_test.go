package disks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSys builds /sys/block for: sda (boot USB, vfat mounted at /media/usb),
// sdb (GPT SSD: sdb1 ext4 at /mnt/ssd, sdb2 ext4, free space after), nvme0n1 (blank).
func fakeSys(t *testing.T) {
	root := t.TempDir()
	SysBlock = filepath.Join(root, "block")
	DevDir = "/dev"
	write := func(p, v string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(v+"\n"), 0o644)
	}
	disk := func(name, sectors, dev string) {
		b := filepath.Join(SysBlock, name)
		write(b+"/size", sectors)
		write(b+"/dev", dev)
		write(b+"/ro", "0")
		write(b+"/removable", "0")
		write(b+"/queue/logical_block_size", "512")
		write(b+"/queue/rotational", "0")
		write(b+"/device/model", "Test "+name)
	}
	part := func(disk, name, n, start, size, dev string) {
		b := filepath.Join(SysBlock, disk, name)
		write(b+"/partition", n)
		write(b+"/start", start)
		write(b+"/size", size)
		write(b+"/dev", dev)
		os.MkdirAll(b+"/holders", 0o755)
	}
	disk("sda", "62914560", "8:0")
	part("sda", "sda1", "1", "2048", "62912512", "8:1")
	disk("sdb", "1953525168", "8:16") // ~931 GiB
	part("sdb", "sdb1", "1", "2048", "1048576000", "8:17")
	part("sdb", "sdb2", "2", "1048578048", "209715200", "8:18")
	disk("nvme0n1", "1000215216", "259:0")
	disk("loop0", "100", "7:0") // ignored unless TestLoops
	os.MkdirAll(filepath.Join(SysBlock, "zram0"), 0o755)
	MountInfo = filepath.Join(root, "mountinfo")
	os.WriteFile(MountInfo, []byte(
		"22 1 0:21 / / rw - tmpfs tmpfs rw\n"+
			"30 22 8:1 / /media/usb rw,relatime - vfat /dev/sda1 rw\n"+
			"31 22 8:17 / /mnt/ssd rw,relatime - ext4 /dev/sdb1 rw\n"), 0o644)
	Swaps = filepath.Join(root, "swaps")
	os.WriteFile(Swaps, []byte("Filename Type Size Used Priority\n"), 0o644)
	Fstab = filepath.Join(root, "fstab")
	os.WriteFile(Fstab, []byte("/dev/cdrom /media/cdrom iso9660 noauto,ro 0 0\nUUID=u-sdb1 /mnt/ssd ext4 defaults,nofail 0 2\n"), 0o644)
	ReadTable = func(context.Context, string) ([]TableEntry, int) { return nil, 512 }
	Probe = func(_ context.Context, p string) map[string]string {
		return map[string]map[string]string{
			"/dev/sda":  {"PTTYPE": "dos"},
			"/dev/sda1": {"TYPE": "vfat", "LABEL": "ALPINE", "UUID": "u-sda1"},
			"/dev/sdb":  {"PTTYPE": "gpt"},
			"/dev/sdb1": {"TYPE": "ext4", "LABEL": "ssd", "UUID": "u-sdb1", "PART_ENTRY_NAME": "data"},
			"/dev/sdb2": {"TYPE": "ext4", "UUID": "u-sdb2"},
		}[p]
	}
}

func TestScanAndProtection(t *testing.T) {
	fakeSys(t)
	list, err := Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Name != "nvme0n1" || list[1].Name != "sda" || list[2].Name != "sdb" {
		t.Fatalf("%+v", list)
	}
	nvme, sda, sdb := list[0], list[1], list[2]
	if !sda.Protected || !strings.Contains(sda.Reason, "boots") {
		t.Errorf("boot USB not protected: %+v", sda)
	}
	if sdb.Protected || !sdb.InUse || sdb.Table != "gpt" || len(sdb.Parts) != 2 {
		t.Errorf("sdb %+v", sdb)
	}
	p1 := sdb.Parts[0]
	if p1.Number != 1 || p1.Start != MiB || p1.FSType != "ext4" || p1.Mounts[0] != "/mnt/ssd" || p1.Persisted != "/mnt/ssd" || p1.PartLabel != "data" {
		t.Errorf("sdb1 %+v", p1)
	}
	if len(sdb.Free) != 1 || sdb.Free[0].Start != (1048578048+209715200)*512 {
		t.Errorf("free %+v", sdb.Free)
	}
	if nvme.Table != "" || nvme.Whole != nil || nvme.InUse || nvme.Transport != "nvme" {
		t.Errorf("nvme %+v", nvme)
	}
}

func TestSafeguards(t *testing.T) {
	fakeSys(t)
	list, _ := Scan(context.Background())
	refused := func(op Op, want string) {
		t.Helper()
		if _, err := Check(list, &op); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want %q", op, err, want)
		}
	}
	allowed := func(op Op) {
		t.Helper()
		if _, err := Check(list, &op); err != nil {
			t.Errorf("%+v: %v", op, err)
		}
	}
	// The boot USB: nothing at all.
	for _, k := range []string{"table", "wipe", "format", "mount", "label", "check", "delete"} {
		refused(Op{Kind: k, Device: "sda1", Confirm: "sda", FSType: "ext4", Dir: "x"}, "protected")
		refused(Op{Kind: k, Device: "sda", Confirm: "sda", Table: "gpt"}, "protected")
	}
	// Destructive operations must name the disk.
	refused(Op{Kind: "format", Device: "sdb2", FSType: "ext4"}, `Type the disk name "sdb"`)
	refused(Op{Kind: "format", Device: "sdb2", FSType: "ext4", Confirm: "sdb2"}, `Type the disk name "sdb"`)
	allowed(Op{Kind: "format", Device: "sdb2", FSType: "xfs", Confirm: "sdb"})
	// Nothing changes a mounted partition; table changes need the whole disk unmounted.
	refused(Op{Kind: "format", Device: "sdb1", FSType: "ext4", Confirm: "sdb"}, "Unmount sdb1")
	refused(Op{Kind: "delete", Device: "sdb1", Confirm: "sdb"}, "Unmount sdb1")
	refused(Op{Kind: "table", Device: "sdb", Table: "gpt", Confirm: "sdb"}, "Unmount every partition")
	refused(Op{Kind: "wipe", Device: "sdb", Confirm: "sdb"}, "Unmount every partition")
	allowed(Op{Kind: "table", Device: "nvme0n1", Table: "gpt", Confirm: "nvme0n1"})
	// Creating partitions: inside free space, whole MiB, table needed.
	free := list[2].Free[0]
	allowed(Op{Kind: "create", Device: "sdb", Start: free.Start, Size: 10 * MiB, FSType: "ext4"})
	refused(Op{Kind: "create", Device: "sdb", Start: MiB, Size: 10 * MiB}, "does not fit")
	refused(Op{Kind: "create", Device: "sdb", Start: free.Start, Size: free.Size + MiB}, "does not fit")
	refused(Op{Kind: "create", Device: "nvme0n1", Start: MiB, Size: MiB}, "partition table first")
	// Resizing: space and filesystem support.
	allowed(Op{Kind: "resize", Device: "sdb2", Size: 200 * MiB, Confirm: "sdb"})
	refused(Op{Kind: "resize", Device: "sdb2", Size: list[2].Parts[1].Size + free.Size + 10*MiB, Confirm: "sdb"}, "At most")
	// Mounting.
	allowed(Op{Kind: "mount", Device: "sdb2", Dir: "media", Persist: true})
	refused(Op{Kind: "mount", Device: "sdb2", Dir: "../etc"}, "Folder name")
	refused(Op{Kind: "mount", Device: "sdb1", Dir: "x"}, "already mounted")
	refused(Op{Kind: "unmount", Device: "sdb2"}, "not mounted")
	allowed(Op{Kind: "unmount", Device: "sdb1", Forget: true})
	refused(Op{Kind: "format", Device: "../sda", FSType: "ext4"}, "Unknown device")
	refused(Op{Kind: "launch", Device: "sdb2"}, "Unknown operation")
	refused(Op{Kind: "label", Device: "sdb2", Label: "a;b"}, "Label")
}

func TestFstab(t *testing.T) {
	fakeSys(t)
	if err := setFstab("u-sdb2", "/mnt/media", &Entry{Spec: "UUID=u-sdb2", Dir: "/mnt/media", Type: "ext4", Options: "defaults,nofail"}); err != nil {
		t.Fatal(err)
	}
	// Replacing the same UUID or folder keeps a single line.
	setFstab("u-sdb2", "/mnt/films", &Entry{Spec: "UUID=u-sdb2", Dir: "/mnt/films", Type: "ext4", Options: "ro,nofail"})
	data, _ := os.ReadFile(Fstab)
	s := string(data)
	if strings.Count(s, "u-sdb2") != 1 || !strings.Contains(s, "UUID=u-sdb2 /mnt/films ext4 ro,nofail 0 2 # valkyrie-disks") ||
		!strings.Contains(s, "/dev/cdrom") || !strings.Contains(s, "UUID=u-sdb1 /mnt/ssd") {
		t.Fatal(s)
	}
	if p := Persisted(); len(p) != 1 || p[0].Dir != "/mnt/films" {
		t.Fatalf("%+v", p)
	}
	setFstab("u-sdb2", "/mnt/films", nil)
	data, _ = os.ReadFile(Fstab)
	if strings.Contains(string(data), "u-sdb2") || !strings.Contains(string(data), "/dev/cdrom") {
		t.Fatal(string(data))
	}
	if b, _ := os.ReadFile(Fstab + ".valkyrie-backup"); !strings.Contains(string(b), "u-sdb2") {
		t.Fatal("no backup")
	}
}

// TestLoopDevices runs every operation on two virtual disks. It needs root and the
// disk tools: VALKYRIE_DISK_INTEGRATION=1 go test ./internal/disks/ -run Loop -v
func TestLoopDevices(t *testing.T) {
	loopTest(t, "3G", testEverything)
}

func TestLoopTablesAndFlags(t *testing.T) {
	loopTest(t, "2G", testTablesAndFlags)
}

type loopKit struct {
	loop    string
	run     func(Op) Job
	refused func(Op, string)
	disk    func() Disk
	p       func(int) Part
	m       *Manager
}

func loopTest(t *testing.T, size string, body func(*testing.T, loopKit)) {
	if os.Getenv("VALKYRIE_DISK_INTEGRATION") != "1" || os.Geteuid() != 0 {
		t.Skip("set VALKYRIE_DISK_INTEGRATION=1 and run as root")
	}
	ReadTable, Probe = realReadTable, realProbe
	SysBlock, MountInfo, Swaps = "/sys/block", "/proc/self/mountinfo", "/proc/swaps"
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	exec.Command("truncate", "-s", size, img).Run()
	out, err := exec.Command("losetup", "-fP", "--show", img).Output()
	if err != nil {
		t.Fatal(err)
	}
	loop := filepath.Base(strings.TrimSpace(string(out)))
	defer exec.Command("losetup", "-d", "/dev/"+loop).Run()
	TestLoops[loop] = true
	defer delete(TestLoops, loop)
	Fstab = filepath.Join(dir, "fstab")
	os.WriteFile(Fstab, nil, 0o644)
	m := &Manager{}
	ctx := context.Background()
	run := func(op Op) Job {
		t.Helper()
		if err := m.Start(ctx, op); err != nil {
			t.Fatalf("%+v: %v", op, err)
		}
		for i := 0; i < 1200; i++ {
			if j := m.Status(); !j.Running {
				if j.Error != "" {
					t.Fatalf("%+v: %s\n%s", op, j.Error, j.Output)
				}
				return j
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("timeout")
		return Job{}
	}
	disk := func() Disk {
		list, _ := Scan(ctx)
		for _, d := range list {
			if d.Name == loop {
				return d
			}
		}
		t.Fatal("loop disk missing")
		return Disk{}
	}
	p := func(i int) Part { return disk().Parts[i] }
	refused := func(op Op, want string) {
		t.Helper()
		if err := m.Start(ctx, op); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%+v: got %v, want %q", op, err, want)
		}
	}
	body(t, loopKit{loop, run, refused, disk, p, m})
}

func testEverything(t *testing.T, k loopKit) {
	loop, run, refused, disk, p, m := k.loop, k.run, k.refused, k.disk, k.p, k.m
	ctx := context.Background()
	run(Op{Kind: "table", Device: loop, Table: "gpt", Confirm: loop})
	if d := disk(); d.Table != "gpt" || len(d.Parts) != 0 || len(d.Free) != 1 {
		t.Fatalf("%+v", d)
	}
	fsList := []string{"ext4", "ntfs", "xfs", "btrfs", "vfat", "exfat"}
	for _, fs := range fsList {
		g := disk().Free[0]
		run(Op{Kind: "create", Device: loop, Start: g.Start, Size: 400 * MiB, FSType: fs, Label: "t" + fs})
	}
	d := disk()
	if len(d.Parts) != len(fsList) {
		t.Fatalf("%+v", d.Parts)
	}
	for i, fs := range fsList {
		if d.Parts[i].FSType != fs || d.Parts[i].Size != 400*MiB {
			t.Errorf("part %d: %+v", i, d.Parts[i])
		}
	}
	// Layout: ext4, ntfs, xfs, btrfs, vfat, exfat, then free space.
	refused(Op{Kind: "resize", Device: p(4).Name, Size: 300 * MiB, Confirm: loop}, "not supported")
	refused(Op{Kind: "resize", Device: p(2).Name, Size: 300 * MiB, Confirm: loop}, "XFS cannot shrink")
	refused(Op{Kind: "resize", Device: p(2).Name, Size: 500 * MiB, Confirm: loop}, "At most 400 MiB")
	run(Op{Kind: "delete", Device: p(5).Name, Confirm: loop})
	run(Op{Kind: "delete", Device: p(4).Name, Confirm: loop})
	if len(disk().Parts) != 4 {
		t.Fatal("delete failed")
	}
	// Btrfs: grow into the freed space, then shrink.
	run(Op{Kind: "resize", Device: p(3).Name, Size: 700 * MiB, Confirm: loop})
	run(Op{Kind: "resize", Device: p(3).Name, Size: 500 * MiB, Confirm: loop})
	if p(3).Size != 500*MiB || p(3).FSType != "btrfs" {
		t.Fatalf("btrfs %+v", p(3))
	}
	// ext4 and NTFS: shrink, then grow back.
	for _, i := range []int{0, 1} {
		run(Op{Kind: "resize", Device: p(i).Name, Size: 300 * MiB, Confirm: loop})
		if p(i).Size != 300*MiB {
			t.Fatalf("shrink %+v", p(i))
		}
		run(Op{Kind: "resize", Device: p(i).Name, Size: 400 * MiB, Confirm: loop})
		if p(i).Size != 400*MiB {
			t.Fatalf("grow %+v", p(i))
		}
	}
	// A shrink below the data size fails before the partition is touched.
	exec.Command("sh", "-c", "mkdir -p /run/vt && mount /dev/"+p(0).Name+" /run/vt && head -c 200000000 /dev/zero > /run/vt/big && umount /run/vt").Run()
	if err := m.Start(ctx, Op{Kind: "resize", Device: p(0).Name, Size: 50 * MiB, Confirm: loop}); err != nil {
		t.Fatal(err)
	}
	for m.Status().Running {
		time.Sleep(50 * time.Millisecond)
	}
	if j := m.Status(); j.Error == "" || !strings.Contains(j.Error, "nothing was changed") || p(0).Size != 400*MiB {
		t.Fatalf("shrink below data: %+v / %+v", j, p(0))
	}
	// Labels, checks, format.
	run(Op{Kind: "label", Device: p(0).Name, Label: "renamed"})
	if p(0).Label != "renamed" {
		t.Fatalf("label %+v", p(0))
	}
	for i := 0; i < 4; i++ {
		run(Op{Kind: "check", Device: p(i).Name})
		if p(i).FSType != "btrfs" {
			run(Op{Kind: "check", Device: p(i).Name, Repair: true})
		}
	}
	refused(Op{Kind: "check", Device: p(3).Name, Repair: true}, "Btrfs repair")
	run(Op{Kind: "format", Device: p(1).Name, FSType: "ext4", Label: "fresh", Confirm: loop})
	if p(1).FSType != "ext4" || p(1).Label != "fresh" {
		t.Fatalf("format %+v", p(1))
	}
	// Mount at boot, then unmount and forget.
	run(Op{Kind: "mount", Device: p(0).Name, Dir: "valkyrie-test", Persist: true})
	if got := p(0); len(got.Mounts) != 1 || got.Mounts[0] != "/mnt/valkyrie-test" || got.Persisted != "/mnt/valkyrie-test" || got.FSSize == 0 {
		t.Fatalf("mount %+v", got)
	}
	refused(Op{Kind: "format", Device: p(0).Name, FSType: "ext4", Confirm: loop}, "Unmount")
	refused(Op{Kind: "wipe", Device: loop, Confirm: loop}, "Unmount every partition")
	run(Op{Kind: "unmount", Device: p(0).Name, Forget: true})
	if got := p(0); len(got.Mounts) != 0 || got.Persisted != "" {
		t.Fatalf("unmount %+v", got)
	}
	if _, err := os.Stat("/mnt/valkyrie-test"); err == nil {
		t.Error("empty mount folder left behind")
	}
	// XFS grows into the space of the deleted Btrfs partition; swap formats and relabels.
	run(Op{Kind: "delete", Device: p(3).Name, Confirm: loop})
	run(Op{Kind: "resize", Device: p(2).Name, Size: 700 * MiB, Confirm: loop})
	if got := p(2); got.Size != 700*MiB || got.FSType != "xfs" {
		t.Fatalf("xfs grow %+v", got)
	}
	run(Op{Kind: "format", Device: p(1).Name, FSType: "swap", Label: "sw", Confirm: loop})
	run(Op{Kind: "label", Device: p(1).Name, Label: "swap2"})
	if got := p(1); got.FSType != "swap" || got.Label != "swap2" {
		t.Fatalf("swap %+v", got)
	}
	// Wipe everything.
	run(Op{Kind: "wipe", Device: loop, Confirm: loop})
	if d := disk(); d.Table != "" || len(d.Parts) != 0 || d.Whole != nil {
		t.Fatalf("wipe %+v", d)
	}
}

func testTablesAndFlags(t *testing.T, k loopKit) {
	loop, run, refused, disk, p := k.loop, k.run, k.refused, k.disk, k.p
	// MBR: three primaries, an extended partition, logical partitions inside it.
	run(Op{Kind: "table", Device: loop, Table: "dos", Confirm: loop})
	for i := 0; i < 3; i++ {
		run(Op{Kind: "create", Device: loop, Start: disk().Free[0].Start, Size: 200 * MiB, FSType: "ext4"})
	}
	g := disk().Free[0]
	refused(Op{Kind: "create", Device: loop, Start: g.Start, Size: MiB, Role: "logical"}, "extended partition first")
	refused(Op{Kind: "create", Device: loop, Start: g.Start, Size: 100 * MiB, Role: "extended", FSType: "ext4"}, "holds no filesystem")
	run(Op{Kind: "create", Device: loop, Start: g.Start, Size: g.Size, Role: "extended"})
	d := disk()
	if len(d.Parts) != 4 || d.Parts[3].Role != "extended" || d.Parts[3].Size != g.Size || d.Parts[3].TypeName != "Extended" {
		t.Fatalf("extended %+v", d.Parts)
	}
	var lg Gap
	for _, x := range d.Free {
		if x.Logical {
			lg = x
		}
	}
	if lg.Size == 0 || lg.Start != g.Start+MiB {
		t.Fatalf("logical free space %+v", d.Free)
	}
	run(Op{Kind: "create", Device: loop, Start: lg.Start, Size: 300 * MiB, FSType: "xfs", Role: "logical"})
	for _, x := range disk().Free {
		if x.Logical {
			lg = x
		}
	}
	run(Op{Kind: "create", Device: loop, Start: lg.Start, Size: 200 * MiB, FSType: "vfat", Role: "logical"})
	d = disk()
	if len(d.Parts) != 6 || d.Parts[4].Role != "logical" || d.Parts[4].Number != 5 || d.Parts[4].FSType != "xfs" || d.Parts[5].FSType != "vfat" || d.Parts[5].Number != 6 {
		t.Fatalf("logical %+v", d.Parts)
	}
	refused(Op{Kind: "create", Device: loop, Start: lg.Start, Size: MiB, Role: "primary"}, "at most 4 primary")
	// Gaps in the numbering (no partition 3) must not hide new partitions from the kernel.
	run(Op{Kind: "delete", Device: d.Parts[2].Name, Confirm: loop})
	for _, x := range disk().Free {
		if x.Logical {
			lg = x
		}
	}
	run(Op{Kind: "create", Device: loop, Start: lg.Start, Size: 50 * MiB, FSType: "exfat", Role: "logical", Label: "gap"})
	if q := disk().Parts; len(q) != 6 || q[5].Label != "gap" || q[5].Number != 7 {
		t.Fatalf("after gap %+v", q)
	}
	run(Op{Kind: "delete", Device: disk().Parts[5].Name, Confirm: loop})
	run(Op{Kind: "create", Device: loop, Start: disk().Free[0].Start, Size: 200 * MiB, FSType: "ext4"})
	d = disk()
	refused(Op{Kind: "delete", Device: d.Parts[3].Name, Confirm: loop}, "logical partitions inside it first")
	refused(Op{Kind: "format", Device: d.Parts[3].Name, FSType: "ext4", Confirm: loop}, "extended partition")
	// A logical partition grows up to the end of the extended one only.
	ext := d.Parts[3]
	refused(Op{Kind: "resize", Device: d.Parts[5].Name, Size: ext.Start + ext.Size - d.Parts[5].Start + MiB, Confirm: loop}, "At most")
	// Boot flag (MBR) and partition type.
	run(Op{Kind: "props", Device: p(1).Name, Boot: true, PartType: "7"})
	if q := p(1); !q.Boot || q.TypeName != "Microsoft basic data (NTFS, exFAT)" {
		t.Fatalf("boot %+v", q)
	}
	run(Op{Kind: "props", Device: p(0).Name, Boot: true})
	if !p(0).Boot || p(1).Boot {
		t.Fatal("only one partition may be bootable")
	}
	run(Op{Kind: "props", Device: p(0).Name, Boot: false})
	if p(0).Boot {
		t.Fatal("boot flag not cleared")
	}
	refused(Op{Kind: "props", Device: p(0).Name, PartType: "5"}, "Unknown partition type")
	refused(Op{Kind: "props", Device: p(0).Name, Name: "x"}, "only on GPT")
	run(Op{Kind: "delete", Device: d.Parts[5].Name, Confirm: loop})
	run(Op{Kind: "delete", Device: d.Parts[4].Name, Confirm: loop})
	run(Op{Kind: "delete", Device: d.Parts[3].Name, Confirm: loop})
	if n := len(disk().Parts); n != 3 {
		t.Fatalf("%d partitions left", n)
	}
	// GPT: type, name and flags when creating and afterwards.
	run(Op{Kind: "table", Device: loop, Table: "gpt", Confirm: loop})
	efi := "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
	run(Op{Kind: "create", Device: loop, Start: disk().Free[0].Start, Size: 100 * MiB, FSType: "vfat", Label: "EFI", Name: "EFI system", PartType: efi})
	refused(Op{Kind: "create", Device: loop, Start: disk().Free[0].Start, Size: MiB, Role: "logical"}, "only on MBR")
	refused(Op{Kind: "create", Device: loop, Start: disk().Free[0].Start, Size: MiB, PartType: "83"}, "Unknown partition type")
	if q := p(0); q.TypeName != "EFI System" || q.PartLabel != "EFI system" || q.Label != "EFI" || q.FSType != "vfat" {
		t.Fatalf("gpt create %+v", q)
	}
	run(Op{Kind: "props", Device: p(0).Name, Name: "Boot (old)", Attrs: []string{"RequiredPartition", "LegacyBIOSBootable"}, PartType: "0FC63DAF-8483-4772-8E79-3D69D8477DE4"})
	if q := p(0); q.PartLabel != "Boot (old)" || q.Attrs != "RequiredPartition LegacyBIOSBootable" || q.TypeName != "Linux filesystem" || q.FSType != "vfat" {
		t.Fatalf("gpt props %+v", q)
	}
	run(Op{Kind: "props", Device: p(0).Name, Name: "Boot (old)", Attrs: nil})
	if p(0).Attrs != "" {
		t.Fatalf("flags not cleared %+v", p(0))
	}
	refused(Op{Kind: "props", Device: p(0).Name, Attrs: []string{"Everything"}}, "Unknown flag")
	refused(Op{Kind: "props", Device: p(0).Name, Name: `a"b`}, "Partition name")
	refused(Op{Kind: "props", Device: p(0).Name, Boot: true}, "Legacy BIOS bootable")
}
