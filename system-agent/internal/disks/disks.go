// Package disks lists block devices and runs disk operations (partition tables,
// partitions, filesystems, mounts) with fixed commands on validated targets.
//
// Safeguards, checked again on the server before every operation:
//   - The disk Valkyrie boots from, any disk holding /, /boot or swap, any disk used by
//     LVM, RAID or encryption, and read-only disks are protected: nothing changes them.
//   - Nothing changes a mounted partition (except growing XFS/Btrfs, which the agent
//     mounts privately), and partition-table changes need every partition unmounted.
//   - Destructive operations name the disk they are meant for; a mismatch is refused.
//   - Shrinking always shrinks the filesystem first, so a failed shrink changes nothing.
//
// Devices are read from sysfs and probed with blkid, so no udev is needed (Alpine's
// diskless setup uses mdev).
package disks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Paths can be changed by tests.
var (
	SysBlock  = "/sys/block"
	SysClass  = "/sys/class/block"
	MountInfo = "/proc/self/mountinfo"
	Swaps     = "/proc/swaps"
	DevDir    = "/dev"
	// TestLoops lists loop devices (e.g. "loop0") shown as disks, for testing only.
	TestLoops = map[string]bool{}
)

const MiB = 1 << 20

var diskRE = regexp.MustCompile(`^(sd[a-z]{1,3}|vd[a-z]{1,3}|xvd[a-z]{1,3}|hd[a-z]|nvme[0-9]{1,3}n[0-9]{1,3}|mmcblk[0-9]{1,3})$`)

// ValidDevice reports whether s is a disk or partition name this package handles.
func ValidDevice(s string) bool {
	return regexp.MustCompile(`^(sd[a-z]{1,3}|vd[a-z]{1,3}|xvd[a-z]{1,3}|hd[a-z]|nvme[0-9]{1,3}n[0-9]{1,3}|mmcblk[0-9]{1,3}|loop[0-9]{1,3})(p?[0-9]{1,3})?$`).MatchString(s)
}

type Part struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Number    int      `json:"number"`
	Start     int64    `json:"start"`
	Size      int64    `json:"size"`
	FSType    string   `json:"fstype"`
	Label     string   `json:"label"`
	UUID      string   `json:"uuid"`
	PartLabel string   `json:"partlabel"`
	Mounts    []string `json:"mounts"`
	Swap      bool     `json:"swap"`
	Holders   []string `json:"holders"` // LVM, RAID or encryption on top of it
	FSSize    int64    `json:"fs_size"`
	FSUsed    int64    `json:"fs_used"`
	Persisted string   `json:"persisted"` // mount point kept at boot by Valkyrie
	Type      string   `json:"type"`      // partition type: GPT GUID or MBR hex code
	TypeName  string   `json:"type_name"`
	Attrs     string   `json:"attrs"` // GPT attributes as sfdisk names them
	Boot      bool     `json:"boot"`  // MBR active flag
	Role      string   `json:"role"`  // MBR: primary, extended or logical
}

type Gap struct {
	Start   int64 `json:"start"`
	Size    int64 `json:"size"`
	Logical bool  `json:"logical"` // inside the MBR extended partition
}

type Disk struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Model      string `json:"model"`
	Serial     string `json:"serial"`
	Transport  string `json:"transport"`
	Size       int64  `json:"size"`
	Sector     int    `json:"sector"`
	Rotational bool   `json:"rotational"`
	Removable  bool   `json:"removable"`
	ReadOnly   bool   `json:"read_only"`
	Table      string `json:"table"` // gpt, dos or "" (none)
	// A filesystem directly on the disk (no partition table).
	Whole     *Part  `json:"whole"`
	Parts     []Part `json:"parts"`
	Free      []Gap  `json:"free"`
	Protected bool   `json:"protected"`
	Reason    string `json:"reason"`
	InUse     bool   `json:"in_use"` // something on it is mounted, swap or held
}

func read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readInt(p string) int64 {
	n, _ := strconv.ParseInt(read(p), 10, 64)
	return n
}

type mount struct {
	dev, point, source string
}

func mounts() []mount {
	f, err := os.Open(MountInfo)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []mount
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		sep := -1
		for i, x := range fields {
			if x == "-" {
				sep = i
				break
			}
		}
		if len(fields) < 5 || sep < 0 || sep+2 >= len(fields) {
			continue
		}
		out = append(out, mount{dev: fields[2], point: unescape(fields[4]), source: unescape(fields[sep+2])})
	}
	return out
}

func unescape(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

func swaps() map[string]bool {
	out := map[string]bool{}
	f, err := os.Open(Swaps)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fields := strings.Fields(sc.Text()); len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
			out[filepath.Base(fields[0])] = true
		}
	}
	return out
}

// TableEntry is one line of the partition table as sfdisk reads it.
type TableEntry struct {
	Node     string `json:"node"`
	Start    int64  `json:"start"`
	Size     int64  `json:"size"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Attrs    string `json:"attrs"`
	Bootable bool   `json:"bootable"`
}

// ReadTable returns the partition table (sizes in sectors) as sfdisk reads it.
// A disk without a partition table, or a failed read, returns sector size 0.
var ReadTable = realReadTable

func realReadTable(ctx context.Context, path string) ([]TableEntry, int) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sfdisk", "-J", path).Output()
	if err != nil {
		return nil, 0
	}
	var t struct {
		PartitionTable struct {
			SectorSize int          `json:"sectorsize"`
			Partitions []TableEntry `json:"partitions"`
		} `json:"partitiontable"`
	}
	if json.Unmarshal(out, &t) != nil {
		return nil, 0
	}
	return t.PartitionTable.Partitions, t.PartitionTable.SectorSize
}

// IsExtended reports an MBR extended partition (a container for logical partitions).
func IsExtended(typ string) bool {
	switch strings.ToLower(strings.TrimPrefix(typ, "0x")) {
	case "5", "f", "85":
		return true
	}
	return false
}

// Probe runs blkid on a device (low-level probe, no cache).
var Probe = realProbe

func realProbe(ctx context.Context, path string) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "blkid", "-p", "-o", "export", path).Output()
	return parseExport(out)
}

func parseExport(out []byte) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = strings.Trim(v, `"`)
		}
	}
	return m
}

func transport(name string) string {
	if strings.HasPrefix(name, "nvme") {
		return "nvme"
	}
	if strings.HasPrefix(name, "mmcblk") {
		return "sd card"
	}
	if strings.HasPrefix(name, "loop") {
		return "loop (test)"
	}
	link, _ := filepath.EvalSymlinks(filepath.Join(SysBlock, name))
	switch {
	case strings.Contains(link, "/usb"):
		return "usb"
	case strings.Contains(link, "/virtio"):
		return "virtio"
	case strings.Contains(link, "/ata"):
		return "sata"
	}
	return ""
}

// Scan lists disks with their partitions, free space and protection.
func Scan(ctx context.Context) ([]Disk, error) {
	entries, err := os.ReadDir(SysBlock)
	if err != nil {
		return nil, err
	}
	ms := mounts()
	sw := swaps()
	kept := persisted()
	disks := []Disk{}
	for _, e := range entries {
		name := e.Name()
		if !diskRE.MatchString(name) && !TestLoops[name] {
			continue
		}
		base := filepath.Join(SysBlock, name)
		if readInt(filepath.Join(base, "size")) == 0 {
			continue // empty card reader, ejected device
		}
		d := Disk{Name: name, Path: filepath.Join(DevDir, name), Size: readInt(filepath.Join(base, "size")) * 512,
			Sector: int(readInt(filepath.Join(base, "queue/logical_block_size"))), Rotational: read(filepath.Join(base, "queue/rotational")) == "1",
			Removable: read(filepath.Join(base, "removable")) == "1", ReadOnly: read(filepath.Join(base, "ro")) == "1",
			Transport: transport(name), Parts: []Part{}, Free: []Gap{}}
		if d.Sector == 0 {
			d.Sector = 512
		}
		vendor := read(filepath.Join(base, "device/vendor"))
		if strings.HasPrefix(vendor, "0x") || vendor == "ATA" {
			vendor = "" // a PCI vendor ID (virtio) or the generic ATA vendor says nothing
		}
		d.Model = strings.Join(strings.Fields(vendor+" "+read(filepath.Join(base, "device/model"))), " ")
		d.Serial = read(filepath.Join(base, "device/serial"))
		info := Probe(ctx, d.Path)
		d.Table = info["PTTYPE"]
		subs, _ := os.ReadDir(base)
		for _, s := range subs {
			pbase := filepath.Join(base, s.Name())
			if _, err := os.Stat(filepath.Join(pbase, "partition")); err != nil {
				continue
			}
			p := Part{Name: s.Name(), Path: filepath.Join(DevDir, s.Name()), Number: int(readInt(filepath.Join(pbase, "partition"))),
				Start: readInt(filepath.Join(pbase, "start")) * 512, Size: readInt(filepath.Join(pbase, "size")) * 512}
			fill(ctx, &p, pbase, ms, sw, kept)
			d.Parts = append(d.Parts, p)
		}
		if d.Table != "" {
			entries, sector := ReadTable(ctx, d.Path)
			if sector == 0 {
				sector = d.Sector
			}
			for i := range d.Parts {
				q := &d.Parts[i]
				for _, e := range entries {
					if e.Node != q.Path {
						continue
					}
					q.Start, q.Size = e.Start*int64(sector), e.Size*int64(sector)
					q.Type, q.Attrs, q.Boot = e.Type, e.Attrs, e.Bootable
					if e.Name != "" {
						q.PartLabel = e.Name
					}
				}
				q.TypeName = TypeName(q.Type)
				if d.Table == "dos" {
					switch {
					case IsExtended(q.Type):
						q.Role, q.FSType, q.Label, q.UUID = "extended", "", "", ""
					case q.Number > 4:
						q.Role = "logical"
					default:
						q.Role = "primary"
					}
				}
			}
		}
		sort.Slice(d.Parts, func(i, j int) bool { return d.Parts[i].Start < d.Parts[j].Start })
		if d.Table == "" && len(d.Parts) == 0 {
			if info["TYPE"] != "" || mountedDev(base, ms) {
				w := Part{Name: name, Path: d.Path, Size: d.Size}
				fill(ctx, &w, base, ms, sw, kept)
				d.Whole = &w
			}
		} else if d.Table != "" {
			d.Free = gaps(d)
		}
		protect(&d, ms)
		disks = append(disks, d)
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Name < disks[j].Name })
	return disks, nil
}

func mountedDev(sys string, ms []mount) bool {
	dev := read(filepath.Join(sys, "dev"))
	for _, m := range ms {
		if m.dev == dev {
			return true
		}
	}
	return false
}

func fill(ctx context.Context, p *Part, sys string, ms []mount, sw map[string]bool, kept map[string]string) {
	info := Probe(ctx, p.Path)
	p.FSType, p.Label, p.UUID, p.PartLabel = info["TYPE"], info["LABEL"], info["UUID"], info["PART_ENTRY_NAME"]
	dev := read(filepath.Join(sys, "dev"))
	p.Mounts = []string{}
	for _, m := range ms {
		if m.dev == dev || m.source == p.Path {
			p.Mounts = append(p.Mounts, m.point)
		}
	}
	sort.Strings(p.Mounts)
	p.Swap = sw[p.Name]
	holders, _ := os.ReadDir(filepath.Join(sys, "holders"))
	p.Holders = []string{}
	for _, h := range holders {
		p.Holders = append(p.Holders, h.Name())
	}
	if len(p.Mounts) > 0 {
		var st syscall.Statfs_t
		if syscall.Statfs(p.Mounts[0], &st) == nil {
			p.FSSize = int64(st.Blocks) * int64(st.Bsize)
			p.FSUsed = int64(st.Blocks-st.Bfree) * int64(st.Bsize)
		}
	}
	if p.UUID != "" {
		p.Persisted = kept["UUID="+p.UUID]
	}
}

// gaps lists unallocated space of at least 1 MiB, aligned to 1 MiB. On MBR disks the
// free space inside the extended partition is listed separately (Logical), already
// leaving the 1 MiB each logical partition needs before it for its boot record.
func gaps(d Disk) []Gap {
	last := d.Size
	if d.Table == "gpt" {
		last -= 33 * int64(d.Sector) // backup GPT
	}
	out := []Gap{}
	scan := func(from, to int64, parts []Part, before int64, logical bool) {
		cur := from
		add := func(end int64) {
			start := (cur + MiB - 1) / MiB * MiB
			if logical {
				start += MiB // the new logical partition's boot record goes before it
			}
			end = end / MiB * MiB
			if end-start >= MiB {
				out = append(out, Gap{Start: start, Size: end - start, Logical: logical})
			}
		}
		for _, p := range parts {
			if p.Start-before > cur {
				add(p.Start - before)
			}
			if e := p.Start + p.Size; e > cur {
				cur = e
			}
		}
		add(to)
	}
	var top, logical []Part
	var ext *Part
	for i := range d.Parts {
		switch d.Parts[i].Role {
		case "logical":
			logical = append(logical, d.Parts[i])
		case "extended":
			ext = &d.Parts[i]
			top = append(top, d.Parts[i])
		default:
			top = append(top, d.Parts[i])
		}
	}
	scan(MiB, last, top, 0, false)
	if ext != nil {
		scan(ext.Start, ext.Start+ext.Size, logical, MiB, true)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// System mount points: a disk holding one of these is never changed from here.
var systemPoints = []string{"/", "/boot", "/media/usb", "/.modloop", "/usr", "/var", "/etc"}

func protect(d *Disk, ms []mount) {
	all := d.Parts
	if d.Whole != nil {
		all = append(all, *d.Whole)
	}
	for _, p := range all {
		if len(p.Mounts) > 0 || p.Swap || len(p.Holders) > 0 {
			d.InUse = true
		}
		for _, m := range p.Mounts {
			for _, s := range systemPoints {
				if m == s || strings.HasPrefix(m, s+"/") && s != "/" {
					d.Protected = true
					d.Reason = "Valkyrie runs from this disk (" + m + ")."
					if m == "/media/usb" {
						d.Reason = "Valkyrie boots from this disk; it holds its configuration (/media/usb)."
					}
				}
			}
		}
		if p.Swap {
			d.Protected, d.Reason = true, "Swap is active on "+p.Name+"."
		}
		if len(p.Holders) > 0 {
			d.Protected, d.Reason = true, p.Name+" is used by LVM, RAID or encryption ("+strings.Join(p.Holders, ", ")+"); manage it over SSH."
		}
	}
	// Boot media are also mounted under /media/<device> by Alpine.
	for _, m := range ms {
		if strings.HasPrefix(m.point, "/media/") && (m.source == d.Path || strings.HasPrefix(m.source, d.Path) && isPartOf(d, m.source)) {
			if _, err := os.Stat(filepath.Join(m.point, ".alpine-release")); err == nil {
				d.Protected, d.Reason = true, "Alpine boots from this disk."
			}
		}
	}
	if d.ReadOnly {
		d.Protected, d.Reason = true, "The disk is read-only."
	}
}

func isPartOf(d *Disk, source string) bool {
	for _, p := range d.Parts {
		if p.Path == source {
			return true
		}
	}
	return false
}

// ----------------------------------------------------------------- fstab ---

var Fstab = "/etc/fstab"

const marker = "# valkyrie-disks"

// persisted maps "UUID=..." to the mount point Valkyrie keeps at boot.
func persisted() map[string]string {
	out := map[string]string{}
	data, _ := os.ReadFile(Fstab)
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
			out[f[0]] = f[1]
		}
	}
	return out
}

// Entry is one mount kept at boot.
type Entry struct {
	Spec, Dir, Type, Options string
}

// Persisted returns the mounts Valkyrie added to /etc/fstab.
func Persisted() []Entry {
	var out []Entry
	data, _ := os.ReadFile(Fstab)
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasSuffix(strings.TrimSpace(line), marker) {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 4 && !strings.HasPrefix(f[0], "#") {
			out = append(out, Entry{Spec: f[0], Dir: f[1], Type: f[2], Options: f[3]})
		}
	}
	return out
}

// setFstab replaces any line for the same UUID or mount point; e == nil only removes.
func setFstab(uuid, dir string, e *Entry) error {
	data, err := os.ReadFile(Fstab)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var keep []string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && !strings.HasPrefix(f[0], "#") && ((uuid != "" && f[0] == "UUID="+uuid) || f[1] == dir) {
			continue
		}
		if line != "" || len(keep) > 0 {
			keep = append(keep, line)
		}
	}
	if e != nil {
		keep = append(keep, strings.Join([]string{e.Spec, e.Dir, e.Type, e.Options, "0", "2", marker}, " "))
	}
	if len(data) > 0 {
		_ = os.WriteFile(Fstab+".valkyrie-backup", data, 0o644)
	}
	tmp := Fstab + ".valkyrie-new"
	if err := os.WriteFile(tmp, []byte(strings.Join(keep, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, Fstab)
}

// MountPersisted mounts Valkyrie's boot-time mounts that are missing (called at agent
// start, before Compose projects and VMs, because the boot USB holds no empty folders).
func MountPersisted(ctx context.Context, logf func(string, ...any)) {
	have := map[string]bool{}
	for _, m := range mounts() {
		have[m.point] = true
	}
	for _, e := range Persisted() {
		if have[e.Dir] || !strings.HasPrefix(e.Dir, "/mnt/") {
			continue
		}
		_ = os.MkdirAll(e.Dir, 0o755)
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		out, err := exec.CommandContext(c, "mount", e.Dir).CombinedOutput()
		cancel()
		if err != nil {
			logf("disks: could not mount %s: %s", e.Dir, bytes.TrimSpace(out))
		} else {
			logf("disks: mounted %s", e.Dir)
		}
	}
}

// PartTypes are the partition types offered on the page: GPT GUID, MBR code, name.
var PartTypes = []struct {
	GPT  string `json:"gpt"`
	MBR  string `json:"mbr"`
	Name string `json:"name"`
}{
	{"0FC63DAF-8483-4772-8E79-3D69D8477DE4", "83", "Linux filesystem"},
	{"0657FD6D-A4AB-43C4-84E5-0933C84B4F4F", "82", "Linux swap"},
	{"E6D6D379-F507-44C2-A23C-238F2A3DF928", "8e", "Linux LVM"},
	{"A19D880F-05FC-4D3B-A006-743F0F84911E", "fd", "Linux RAID"},
	{"933AC7E1-2EB4-4F13-B844-0E14E2AEF915", "", "Linux home"},
	{"4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709", "", "Linux root (x86-64)"},
	{"BC13C2FF-59E6-4262-A352-B275FD6F7172", "ea", "Linux extended boot"},
	{"C12A7328-F81F-11D2-BA4B-00A0C93EC93B", "ef", "EFI System"},
	{"21686148-6449-6E6F-744E-656564454649", "", "BIOS boot"},
	{"EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", "7", "Microsoft basic data (NTFS, exFAT)"},
	{"", "c", "FAT32 (LBA)"},
	{"E3C9E316-0B5C-4DB8-817D-F92DF00215AE", "", "Microsoft reserved"},
	{"DE94BBA4-06D1-4D40-A16A-BFD50179D6AC", "27", "Windows recovery"},
	{"48465300-0000-11AA-AA11-00306543ECAC", "af", "Apple HFS+"},
	{"7C3457EF-0000-11AA-AA11-00306543ECAC", "", "Apple APFS"},
	{"516E7CB6-6ECF-11D6-8FF8-00022D09712B", "a5", "FreeBSD data"},
	{"", "5", "Extended"},
}

// TypeName names a partition type (GUID or MBR code), or returns it unchanged.
func TypeName(t string) string {
	c := strings.ToLower(strings.TrimPrefix(t, "0x"))
	for _, p := range PartTypes {
		if strings.EqualFold(p.GPT, t) || (p.MBR != "" && p.MBR == c) {
			return p.Name
		}
	}
	if c == "f" || c == "85" {
		return "Extended"
	}
	if c == "b" {
		return "FAT32"
	}
	return t
}
