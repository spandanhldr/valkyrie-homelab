// Package storage lists the data disks that Docker projects and VMs can be kept on:
// every partition mounted directly under /mnt from a real block device (SSD, HDD,
// NVMe, USB disk...). A disk is usable when it is writable, has a Linux filesystem
// (ext4, XFS or Btrfs: Docker and QEMU need Unix permissions) and its mount point is
// owned by root and not writable by others.
package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

var (
	nameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	linuxFS = map[string]bool{"ext4": true, "xfs": true, "btrfs": true}
)

// Disk is one mounted data disk. ID is what callers store ("disk:<folder>").
type Disk struct {
	ID        string `json:"id"`
	Name      string `json:"name"`   // folder under /mnt
	Mount     string `json:"mount"`  // /mnt/<name>
	Device    string `json:"device"` // nvme0n1p1
	FSType    string `json:"fstype"`
	Model     string `json:"model"`
	Size      int64  `json:"size"`
	Free      int64  `json:"free"`
	Available bool   `json:"available"`
	Reason    string `json:"reason"` // why it cannot be used
}

type Finder struct {
	Root       string // /mnt
	Mounts     string // /proc/mounts
	Sys        string // /sys/class/block
	Owner      uint32 // root
	AllowLoops bool   // tests only: loop devices count as disks
}

func Default() Finder {
	return Finder{Root: "/mnt", Mounts: "/proc/mounts", Sys: "/sys/class/block"}
}

// IDFor turns a stored storage kind into a disk ID; "ssd" is the name used before
// disks were listed by name and means /mnt/ssd.
func IDFor(kind string) (string, bool) {
	if kind == "ssd" {
		return "disk:ssd", true
	}
	if name, ok := strings.CutPrefix(kind, "disk:"); ok && nameRE.MatchString(name) {
		return kind, true
	}
	return "", false
}

func unescape(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// List returns the mounted data disks, usable or not, sorted by folder name.
func (f Finder) List() []Disk {
	data, err := os.ReadFile(f.Mounts)
	if err != nil {
		return []Disk{}
	}
	seen := map[string]bool{}
	out := []Disk{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasPrefix(fields[0], "/dev/") {
			continue
		}
		point := unescape(fields[1])
		if filepath.Dir(point) != filepath.Clean(f.Root) {
			continue
		}
		name := filepath.Base(point)
		dev := filepath.Base(fields[0])
		if !nameRE.MatchString(name) || seen[point] || (strings.HasPrefix(dev, "loop") && !f.AllowLoops) {
			continue
		}
		seen[point] = true
		d := Disk{ID: "disk:" + name, Name: name, Mount: point, Device: dev, FSType: fields[2], Model: f.model(dev)}
		var st syscall.Statfs_t
		if syscall.Statfs(point, &st) == nil {
			d.Size, d.Free = int64(st.Blocks)*int64(st.Bsize), int64(st.Bavail)*int64(st.Bsize)
		}
		rw := false
		for _, o := range strings.Split(fields[3], ",") {
			rw = rw || o == "rw"
		}
		switch {
		case !linuxFS[d.FSType]:
			d.Reason = fmt.Sprintf("%s has no Linux permissions; use ext4, XFS or Btrfs (Disks → Format)", d.FSType)
		case !rw:
			d.Reason = "mounted read-only"
		default:
			if err := f.Trusted(point); err != nil {
				d.Reason = err.Error()
			} else {
				d.Available = true
			}
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// model names the physical disk a partition is on ("Samsung SSD 980").
func (f Finder) model(dev string) string {
	if f.Sys == "" {
		return ""
	}
	disk := dev
	if _, err := os.Stat(filepath.Join(f.Sys, dev, "partition")); err == nil {
		if real, err := filepath.EvalSymlinks(filepath.Join(f.Sys, dev)); err == nil {
			disk = filepath.Base(filepath.Dir(real))
		}
	}
	read := func(p string) string {
		b, _ := os.ReadFile(filepath.Join(f.Sys, disk, "device", p))
		return strings.TrimSpace(string(b))
	}
	vendor := read("vendor")
	if strings.HasPrefix(vendor, "0x") || vendor == "ATA" {
		vendor = ""
	}
	return strings.Join(strings.Fields(vendor+" "+read("model")), " ")
}

// Find returns a usable disk by ID (or the old name "ssd").
func (f Finder) Find(kind string) (Disk, error) {
	id, ok := IDFor(kind)
	if !ok {
		return Disk{}, errors.New("unknown storage")
	}
	for _, d := range f.List() {
		if d.ID == id {
			if !d.Available {
				return d, fmt.Errorf("%s: %s", d.Mount, d.Reason)
			}
			return d, nil
		}
	}
	return Disk{}, fmt.Errorf("no disk is mounted at %s", filepath.Join(f.Root, strings.TrimPrefix(id, "disk:")))
}

// Trusted refuses symlinks and folders not owned by root or writable by others.
func (f Finder) Trusted(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if st.Mode()&os.ModeSymlink != 0 || !ok || sys.Uid != f.Owner || st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("expected root ownership and no group or public writes on %s", path)
	}
	return nil
}

// Label is how a disk is shown: "nvme0n1p1 · Samsung SSD 980 (/mnt/data)".
func (d Disk) Label() string {
	s := d.Device
	if d.Model != "" {
		s += " · " + d.Model
	}
	return s + " (" + d.Mount + ")"
}
