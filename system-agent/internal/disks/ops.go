package disks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Op is one requested change. Confirm must repeat the disk's name for destructive ones.
type Op struct {
	Kind     string `json:"kind"`   // table, create, delete, resize, format, label, check, mount, unmount, wipe
	Device   string `json:"device"` // disk (table, create, wipe) or partition / whole-disk filesystem
	Table    string `json:"table"`  // gpt or dos (table)
	Start    int64  `json:"start"`  // bytes (create)
	Size     int64  `json:"size"`   // bytes (create, resize)
	FSType   string `json:"fstype"` // create, format
	Label    string `json:"label"`  // create, format, label
	Dir      string `json:"dir"`    // mount: name under /mnt
	Persist  bool   `json:"persist"`
	ReadOnly bool   `json:"read_only"`
	Repair   bool   `json:"repair"`
	Forget   bool   `json:"forget"`
	Confirm  string `json:"confirm"`
	// Partition table details (create, props).
	PartType string   `json:"part_type"` // GPT GUID or MBR code; "" = chosen from the filesystem
	Name     string   `json:"name"`      // GPT partition name
	Role     string   `json:"role"`      // MBR: primary, extended or logical
	Attrs    []string `json:"attrs"`     // GPT attributes (props)
	Boot     bool     `json:"boot"`      // MBR active flag (props)
}

var (
	FSTypes   = map[string]bool{"ext4": true, "xfs": true, "btrfs": true, "vfat": true, "exfat": true, "ntfs": true, "swap": true}
	destroys  = map[string]bool{"table": true, "delete": true, "resize": true, "format": true, "wipe": true}
	dirRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	labelRE   = regexp.MustCompile(`^[A-Za-z0-9 _.-]{0,32}$`)
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9 _.()+-]{0,36}$`)
	guidRE    = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	mbrRE     = regexp.MustCompile(`^[0-9A-Fa-f]{1,2}$`)
	gptAttrs  = map[string]bool{"RequiredPartition": true, "NoBlockIOProtocol": true, "LegacyBIOSBootable": true, "GUID:60": true, "GUID:62": true, "GUID:63": true}
	errFriend = func(msg string) error { return &Refused{msg} }
)

// Refused is a request the safeguards turned down (shown to the user as is).
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

// Job is the progress of the last operation.
type Job struct {
	Kind    string   `json:"kind"`
	Device  string   `json:"device"`
	Running bool     `json:"running"`
	Done    bool     `json:"done"`
	Error   string   `json:"error"`
	Steps   []string `json:"steps"`
	Output  string   `json:"output"`
}

type Manager struct {
	mu  sync.Mutex
	job Job
	// Lbu saves /etc to the boot USB (nil: skip, e.g. off Alpine).
	Lbu func(ctx context.Context) error
}

func (m *Manager) Status() Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.job
	j.Steps = append([]string{}, m.job.Steps...)
	return j
}

func (m *Manager) step(f string, a ...any) {
	m.mu.Lock()
	m.job.Steps = append(m.job.Steps, fmt.Sprintf(f, a...))
	m.mu.Unlock()
}

func (m *Manager) output(s string) {
	m.mu.Lock()
	m.job.Output += s
	if len(m.job.Output) > 64<<10 {
		m.job.Output = m.job.Output[len(m.job.Output)-64<<10:]
	}
	m.mu.Unlock()
}

// run executes one tool, records its output and fails on a non-zero exit (unless ok).
func (m *Manager) run(ctx context.Context, stdin string, okCodes []int, name string, args ...string) error {
	c, cancel := context.WithTimeout(ctx, 6*time.Hour) // checks and NTFS resizes of big disks are slow
	defer cancel()
	cmd := exec.CommandContext(c, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	m.output("$ " + name + " " + strings.Join(args, " ") + "\n")
	err := cmd.Run()
	m.output(buf.String())
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		for _, c := range okCodes {
			if ee.ExitCode() == c {
				return nil
			}
		}
		last := strings.TrimSpace(buf.String())
		if i := strings.LastIndex(last, "\n"); i >= 0 {
			last = last[i+1:]
		}
		if len(last) > 300 {
			last = last[:300]
		}
		return fmt.Errorf("%s failed: %s", name, last)
	}
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%s is not installed; re-run the core installer", name)
	}
	return fmt.Errorf("%s: %v", name, err)
}

type target struct {
	disk *Disk
	part *Part // nil for disk-level operations
}

func find(disks []Disk, name string) (target, bool) {
	for i := range disks {
		d := &disks[i]
		if d.Name == name {
			return target{disk: d, part: d.Whole}, true
		}
		for j := range d.Parts {
			if d.Parts[j].Name == name {
				return target{disk: d, part: &d.Parts[j]}, true
			}
		}
	}
	return target{}, false
}

func validType(t, table string) bool {
	if table == "gpt" {
		return guidRE.MatchString(t)
	}
	return mbrRE.MatchString(t) && !IsExtended(t) && strings.Trim(t, "0") != ""
}

// Check validates an operation against the current state of the disks.
func Check(disks []Disk, op *Op) (target, error) {
	if !ValidDevice(op.Device) {
		return target{}, errFriend("Unknown device.")
	}
	t, ok := find(disks, op.Device)
	if !ok {
		return t, errFriend("The device is gone; refresh the page.")
	}
	d := t.disk
	if d.Protected {
		return t, errFriend("This disk is protected: " + d.Reason)
	}
	if destroys[op.Kind] && op.Confirm != d.Name {
		return t, errFriend(fmt.Sprintf("Type the disk name %q to confirm.", d.Name))
	}
	mounted := func(p *Part) bool { return p != nil && (len(p.Mounts) > 0 || p.Swap || len(p.Holders) > 0) }
	if t.part != nil && t.part.Role == "extended" && op.Kind != "delete" && op.Kind != "props" {
		return t, errFriend(t.part.Name + " is an extended partition: a container for logical partitions.")
	}
	needPart := func() error {
		if t.part == nil {
			return errFriend("Choose a partition.")
		}
		return nil
	}
	switch op.Kind {
	case "table", "wipe":
		if t.part != nil && t.part != d.Whole {
			return t, errFriend("Choose the disk, not a partition.")
		}
		if d.InUse {
			return t, errFriend("Unmount every partition of " + d.Name + " first.")
		}
		if op.Kind == "table" && op.Table != "gpt" && op.Table != "dos" {
			return t, errFriend("Choose GPT or MBR.")
		}
	case "create":
		if t.part != nil && t.part != d.Whole {
			return t, errFriend("Choose the disk.")
		}
		if d.Table == "" {
			return t, errFriend("Create a partition table first.")
		}
		if op.FSType != "" && !FSTypes[op.FSType] {
			return t, errFriend("Unknown filesystem.")
		}
		if op.Start%MiB != 0 || op.Size < MiB || op.Size%MiB != 0 {
			return t, errFriend("Sizes are in whole MiB.")
		}
		if op.PartType != "" && !validType(op.PartType, d.Table) {
			return t, errFriend("Unknown partition type.")
		}
		if !nameRE.MatchString(op.Name) || (op.Name != "" && d.Table != "gpt") {
			return t, errFriend("Partition name: up to 36 letters, digits, spaces and . _ - ( ) + (GPT only).")
		}
		logical := false
		if d.Table == "dos" {
			primaries, ext := 0, false
			for _, q := range d.Parts {
				if q.Role != "logical" {
					primaries++
				}
				if q.Role == "extended" {
					ext = true
				}
			}
			switch op.Role {
			case "", "primary":
				op.Role = "primary"
			case "extended":
				if ext {
					return t, errFriend("There is already an extended partition.")
				}
				if op.FSType != "" || op.PartType != "" {
					return t, errFriend("An extended partition holds no filesystem.")
				}
			case "logical":
				if !ext {
					return t, errFriend("Create an extended partition first.")
				}
				logical = true
			default:
				return t, errFriend("Choose primary, extended or logical.")
			}
			if !logical && primaries >= 4 {
				return t, errFriend("An MBR disk holds at most 4 primary partitions. Use an extended partition with logical ones, or GPT.")
			}
		} else if op.Role != "" {
			return t, errFriend("Primary, extended and logical exist only on MBR disks.")
		}
		fits := false
		for _, g := range d.Free {
			if g.Logical == logical && op.Start >= g.Start && op.Start+op.Size <= g.Start+g.Size {
				fits = true
			}
		}
		if !fits {
			if logical {
				return t, errFriend("A logical partition must fit in the free space inside the extended partition.")
			}
			return t, errFriend("The new partition does not fit in the free space.")
		}
	case "delete":
		if err := needPart(); err != nil || t.part == d.Whole {
			return t, errFriend("Choose a partition.")
		}
		if t.part.Role == "extended" {
			for _, q := range d.Parts {
				if q.Role == "logical" {
					return t, errFriend("Delete the logical partitions inside it first.")
				}
			}
		}
		if mounted(t.part) {
			return t, errFriend("Unmount " + t.part.Name + " first.")
		}
	case "resize":
		if err := needPart(); err != nil || t.part == d.Whole {
			return t, errFriend("Choose a partition.")
		}
		if mounted(t.part) {
			return t, errFriend("Unmount " + t.part.Name + " first.")
		}
		if op.Size < MiB || op.Size%MiB != 0 {
			return t, errFriend("Sizes are in whole MiB.")
		}
		max := d.Size - t.part.Start
		if d.Table == "gpt" {
			max -= 33 * int64(d.Sector)
		}
		for _, p := range d.Parts {
			limit := p.Start
			if t.part.Role == "logical" && p.Role == "logical" {
				limit -= MiB // the next logical partition's boot record
			}
			if t.part.Role == "logical" && p.Role == "extended" {
				limit = p.Start + p.Size
				if limit <= t.part.Start {
					continue
				}
			} else if p.Start <= t.part.Start {
				continue
			}
			if limit-t.part.Start < max {
				max = limit - t.part.Start
			}
		}
		if op.Size > max {
			return t, errFriend(fmt.Sprintf("At most %d MiB fit here.", max/MiB))
		}
		shrink := op.Size < t.part.Size
		switch t.part.FSType {
		case "", "ext2", "ext3", "ext4", "ntfs", "btrfs":
		case "xfs":
			if shrink {
				return t, errFriend("XFS cannot shrink. Copy the data off, delete and recreate the partition.")
			}
		default:
			return t, errFriend("Resizing " + t.part.FSType + " is not supported. Copy the data off, delete and recreate the partition.")
		}
	case "format":
		if err := needPart(); err != nil {
			return t, err
		}
		if mounted(t.part) {
			return t, errFriend("Unmount " + t.part.Name + " first.")
		}
		if !FSTypes[op.FSType] {
			return t, errFriend("Choose a filesystem.")
		}
	case "props":
		if err := needPart(); err != nil || t.part == d.Whole {
			return t, errFriend("Choose a partition.")
		}
		if mounted(t.part) {
			return t, errFriend("Unmount " + t.part.Name + " first.")
		}
		if op.PartType != "" && (t.part.Role == "extended" || !validType(op.PartType, d.Table)) {
			return t, errFriend("Unknown partition type.")
		}
		if d.Table != "gpt" && (op.Name != "" || len(op.Attrs) > 0) {
			return t, errFriend("Names and these flags exist only on GPT disks.")
		}
		if d.Table == "gpt" && op.Boot {
			return t, errFriend("On GPT disks use the Legacy BIOS bootable flag.")
		}
		if !nameRE.MatchString(op.Name) {
			return t, errFriend("Partition name: up to 36 letters, digits, spaces and . _ - ( ) +.")
		}
		for _, a := range op.Attrs {
			if !gptAttrs[a] {
				return t, errFriend("Unknown flag.")
			}
		}
	case "label", "check":
		if err := needPart(); err != nil {
			return t, err
		}
		if t.part.FSType == "" {
			return t, errFriend("There is no filesystem.")
		}
		if mounted(t.part) && !(op.Kind == "label" && t.part.FSType == "btrfs") {
			return t, errFriend("Unmount " + t.part.Name + " first.")
		}
		if op.Kind == "check" && op.Repair && t.part.FSType == "btrfs" {
			return t, errFriend("Btrfs repair can make things worse; run 'btrfs check --repair' over SSH only after a backup. A read-only check is available.")
		}
	case "mount":
		if err := needPart(); err != nil {
			return t, err
		}
		if mounted(t.part) {
			return t, errFriend(t.part.Name + " is already mounted.")
		}
		if t.part.FSType == "" || t.part.FSType == "swap" {
			return t, errFriend("There is no filesystem to mount.")
		}
		if !dirRE.MatchString(op.Dir) {
			return t, errFriend("Folder name: lowercase letters, digits, '-' and '_' (it is created in /mnt).")
		}
		if op.Persist && t.part.UUID == "" {
			return t, errFriend("This filesystem has no UUID; it cannot be mounted at boot.")
		}
	case "unmount":
		if err := needPart(); err != nil {
			return t, err
		}
		if len(t.part.Mounts) == 0 && !(op.Forget && t.part.Persisted != "") {
			return t, errFriend(t.part.Name + " is not mounted.")
		}
		for _, mp := range t.part.Mounts {
			if !strings.HasPrefix(mp, "/mnt/") {
				return t, errFriend(mp + " is not a /mnt folder; unmount it over SSH.")
			}
		}
	default:
		return t, errFriend("Unknown operation.")
	}
	if op.Kind == "label" || op.Kind == "format" || op.Kind == "create" {
		if !labelRE.MatchString(op.Label) {
			return t, errFriend("Label: up to 32 letters, digits, spaces, '.', '-' or '_'.")
		}
	}
	return t, nil
}

// Start validates the operation against a fresh scan and runs it in the background.
func (m *Manager) Start(ctx context.Context, op Op) error {
	disks, err := Scan(ctx)
	if err != nil {
		return err
	}
	t, err := Check(disks, &op)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.job.Running {
		m.mu.Unlock()
		return errFriend("Another disk operation is still running.")
	}
	m.job = Job{Kind: op.Kind, Device: op.Device, Running: true, Steps: []string{}}
	m.mu.Unlock()
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
		defer cancel()
		err := m.do(bg, t, op)
		m.mu.Lock()
		m.job.Running, m.job.Done = false, err == nil
		if err != nil {
			m.job.Error = err.Error()
		}
		m.mu.Unlock()
	}()
	return nil
}

func sectors(bytes int64, d *Disk) string { return strconv.FormatInt(bytes/int64(d.Sector), 10) }

var partTypes = map[string][2]string{ // gpt, dos
	"linux": {"0FC63DAF-8483-4772-8E79-3D69D8477DE4", "83"},
	"data":  {"EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", "7"},
	"fat":   {"EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", "c"},
	"swap":  {"0657FD6D-A4AB-43C4-84E5-0933C84B4F4F", "82"},
}

func typeFor(fs, table string) string {
	kind := "linux"
	switch fs {
	case "vfat":
		kind = "fat"
	case "exfat", "ntfs":
		kind = "data"
	case "swap":
		kind = "swap"
	}
	if table == "gpt" {
		return partTypes[kind][0]
	}
	return partTypes[kind][1]
}

// reread makes the kernel (and mdev) show the new partition layout.
// reread tells the kernel about the new partition table: it compares the table with the
// partitions the kernel knows and adds, updates or removes each one by number (a whole-disk
// re-read fails while anything on the disk is in use, and partx -u stops at the first gap
// in the numbering).
func (m *Manager) reread(ctx context.Context, d *Disk) {
	table := map[int]bool{}
	entries, sector := ReadTable(ctx, d.Path)
	if sector == 0 {
		// No table (wiped) or it could not be read: only add and update, never remove here.
		_ = exec.CommandContext(ctx, "partx", "-a", d.Path).Run()
		_ = exec.CommandContext(ctx, "mdev", "-s").Run()
		return
	}
	for _, e := range entries {
		if n := trailingNumber(e.Node); n > 0 {
			table[n] = true
		}
	}
	kernel := map[int]bool{}
	subs, _ := os.ReadDir(filepath.Join(SysBlock, d.Name))
	for _, sub := range subs {
		if n := readInt(filepath.Join(SysBlock, d.Name, sub.Name(), "partition")); n > 0 {
			kernel[int(n)] = true
		}
	}
	px := func(action string, n int) {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		_ = exec.CommandContext(c, "partx", action, "--nr", strconv.Itoa(n), d.Path).Run()
	}
	for n := range kernel {
		if !table[n] {
			px("-d", n)
		}
	}
	for n := range table {
		if kernel[n] {
			px("-u", n)
		} else {
			px("-a", n)
		}
	}
	_ = exec.CommandContext(ctx, "mdev", "-s").Run()
	time.Sleep(300 * time.Millisecond)
}

func trailingNumber(s string) int {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	n, _ := strconv.Atoi(s[i:])
	return n
}

// waitNode waits up to 5 seconds for a device file to (re)appear.
func waitNode(ctx context.Context, path string) bool {
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

func (m *Manager) do(ctx context.Context, t target, op Op) error {
	d, p := t.disk, t.part
	switch op.Kind {
	case "table":
		m.step("Writing a new %s partition table on %s", map[string]string{"gpt": "GPT", "dos": "MBR"}[op.Table], d.Name)
		if err := m.run(ctx, "", nil, "wipefs", "-a", d.Path); err != nil {
			return err
		}
		if err := m.run(ctx, "label: "+op.Table+"\n", nil, "sfdisk", "--wipe", "always", "-q", d.Path); err != nil {
			return err
		}
		m.reread(ctx, d)
	case "wipe":
		m.step("Erasing partition table and filesystem signatures on %s", d.Name)
		for _, part := range d.Parts {
			_ = m.run(ctx, "", nil, "wipefs", "-a", part.Path)
		}
		if err := m.run(ctx, "", nil, "wipefs", "-a", d.Path); err != nil {
			return err
		}
		// The disk has no table now: remove its partitions from the kernel (none is in use).
		_ = m.run(ctx, "", []int{1}, "partx", "-d", d.Path)
		_ = exec.CommandContext(ctx, "mdev", "-s").Run()
	case "create":
		m.step("Creating a %d MiB partition on %s", op.Size/MiB, d.Name)
		typ := op.PartType
		if typ == "" {
			typ = typeFor(op.FSType, d.Table)
		}
		if op.Role == "extended" {
			typ = "5"
		}
		line := fmt.Sprintf("start=%s, size=%s, type=%s", sectors(op.Start, d), sectors(op.Size, d), typ)
		if d.Table == "gpt" && op.Name != "" {
			line += fmt.Sprintf(`, name="%s"`, op.Name)
		}
		before := map[int]bool{}
		for _, part := range d.Parts {
			before[part.Number] = true
		}
		if err := m.run(ctx, line+"\n", nil, "sfdisk", "--append", "-q", "--no-reread", d.Path); err != nil {
			return err
		}
		m.reread(ctx, d)
		if op.FSType == "" {
			return nil
		}
		// The kernel can take a few seconds to show a new partition (logical ones, USB disks).
		var created *Part
		for try := 0; try < 20 && created == nil; try++ {
			if try > 0 {
				time.Sleep(500 * time.Millisecond)
				if try%4 == 0 {
					m.reread(ctx, d)
				}
			}
			disks, _ := Scan(ctx)
			if t2, ok := find(disks, d.Name); ok {
				for i := range t2.disk.Parts {
					if q := &t2.disk.Parts[i]; !before[q.Number] && q.Start == op.Start {
						if _, err := os.Stat(q.Path); err == nil {
							created = q
						}
					}
				}
			}
		}
		if created == nil {
			return errors.New("The partition was created but the kernel does not show it yet; reconnect the disk or reboot, then format it.")
		}
		return m.format(ctx, created.Path, op.FSType, op.Label)
	case "delete":
		m.step("Deleting partition %s", p.Name)
		_ = m.run(ctx, "", nil, "wipefs", "-a", p.Path)
		if err := m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--delete", d.Path, strconv.Itoa(p.Number)); err != nil {
			return err
		}
		m.reread(ctx, d)
	case "format":
		if p != d.Whole && p.Number > 0 {
			_ = m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--part-type", d.Path, strconv.Itoa(p.Number), typeFor(op.FSType, d.Table))
			m.reread(ctx, d)
			if !waitNode(ctx, p.Path) {
				return errors.New(p.Name + " did not come back after the partition type change; reconnect the disk or reboot, then format again.")
			}
		}
		if err := m.run(ctx, "", nil, "wipefs", "-a", p.Path); err != nil {
			return err
		}
		return m.format(ctx, p.Path, op.FSType, op.Label)
	case "resize":
		return m.resize(ctx, d, p, op.Size)
	case "props":
		n := strconv.Itoa(p.Number)
		if op.PartType != "" && !strings.EqualFold(op.PartType, p.Type) {
			m.step("Setting the type of %s to %s", p.Name, TypeName(op.PartType))
			if err := m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--part-type", d.Path, n, op.PartType); err != nil {
				return err
			}
		}
		if d.Table == "gpt" {
			if op.Name != p.PartLabel {
				m.step("Naming %s “%s”", p.Name, op.Name)
				if err := m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--part-label", d.Path, n, op.Name); err != nil {
					return err
				}
			}
			attrs := strings.Join(op.Attrs, " ")
			if attrs != p.Attrs {
				m.step("Setting the flags of %s", p.Name)
				if err := m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--part-attrs", d.Path, n, attrs); err != nil {
					return err
				}
			}
		} else if op.Boot != p.Boot {
			which := n
			if !op.Boot {
				which = "-"
			}
			m.step(map[bool]string{true: "Marking %s bootable", false: "Removing the boot flag of %s"}[op.Boot], p.Name)
			if err := m.run(ctx, "", nil, "sfdisk", "-q", "--no-reread", "--activate", d.Path, which); err != nil {
				return err
			}
		}
		m.reread(ctx, d)
		if !waitNode(ctx, p.Path) {
			return errors.New(p.Name + " did not come back; reconnect the disk or reboot.")
		}
	case "label":
		m.step("Setting the label of %s", p.Name)
		return m.label(ctx, p, op.Label)
	case "check":
		if op.Repair {
			m.step("Checking and repairing %s (%s)", p.Name, p.FSType)
		} else {
			m.step("Checking %s (%s), read-only", p.Name, p.FSType)
		}
		return m.check(ctx, p, op.Repair)
	case "mount":
		return m.mount(ctx, p, op)
	case "unmount":
		for _, mp := range p.Mounts {
			m.step("Unmounting %s", mp)
			if err := m.run(ctx, "", nil, "umount", mp); err != nil {
				return fmt.Errorf("%v (stop the containers, VMs or shells using %s first)", err, mp)
			}
			_ = os.Remove(mp) // only removes an empty folder
		}
		if op.Forget && p.Persisted != "" {
			m.step("No longer mounting it at boot")
			if err := setFstab(p.UUID, p.Persisted, nil); err != nil {
				return err
			}
			return m.save(ctx)
		}
	}
	return nil
}

func (m *Manager) format(ctx context.Context, dev, fs, label string) error {
	m.step("Creating a %s filesystem on %s", fs, filepath.Base(dev))
	var args []string
	switch fs {
	case "ext4":
		args = []string{"mkfs.ext4", "-F", "-q", "-L", label, dev}
	case "xfs":
		args = []string{"mkfs.xfs", "-f", "-q", "-L", label, dev}
	case "btrfs":
		args = []string{"mkfs.btrfs", "-f", "-q", "-L", label, dev}
	case "vfat":
		l := strings.ToUpper(label)
		if len(l) > 11 {
			l = l[:11]
		}
		args = []string{"mkfs.vfat", "-F", "32", "-n", map[bool]string{true: "NO NAME", false: l}[l == ""], dev}
	case "exfat":
		args = []string{"mkfs.exfat", "-L", label, dev}
	case "ntfs":
		args = []string{"mkntfs", "-Q", "-F", "-L", label, dev}
	case "swap":
		args = []string{"mkswap", "-L", label, dev}
	}
	if label == "" && fs != "vfat" {
		// no empty -L argument
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-L" {
				args = append(args[:i], args[i+2:]...)
				break
			}
		}
	}
	return m.run(ctx, "", nil, args[0], args[1:]...)
}

func (m *Manager) label(ctx context.Context, p *Part, label string) error {
	switch p.FSType {
	case "ext2", "ext3", "ext4":
		return m.run(ctx, "", nil, "e2label", p.Path, label)
	case "vfat":
		return m.run(ctx, "", nil, "fatlabel", p.Path, strings.ToUpper(label))
	case "exfat":
		return m.run(ctx, "", nil, "exfatlabel", p.Path, label)
	case "ntfs":
		return m.run(ctx, "", nil, "ntfslabel", p.Path, label)
	case "xfs":
		if label == "" {
			label = "--"
		}
		return m.run(ctx, "", nil, "xfs_admin", "-L", label, p.Path)
	case "btrfs":
		return m.run(ctx, "", nil, "btrfs", "filesystem", "label", p.Path, label)
	case "swap":
		return m.run(ctx, "", nil, "swaplabel", "-L", label, p.Path)
	}
	return errFriend("Labels are not supported for " + p.FSType + ".")
}

func (m *Manager) check(ctx context.Context, p *Part, repair bool) error {
	switch p.FSType {
	case "ext2", "ext3", "ext4":
		if repair {
			return m.run(ctx, "", []int{1}, "e2fsck", "-f", "-y", p.Path)
		}
		return m.run(ctx, "", nil, "e2fsck", "-f", "-n", p.Path)
	case "vfat":
		if repair {
			return m.run(ctx, "", []int{1}, "fsck.vfat", "-a", "-w", p.Path)
		}
		return m.run(ctx, "", nil, "fsck.vfat", "-n", p.Path)
	case "exfat":
		if repair {
			return m.run(ctx, "", []int{1}, "fsck.exfat", "-y", p.Path)
		}
		return m.run(ctx, "", nil, "fsck.exfat", "-n", p.Path)
	case "xfs":
		if repair {
			return m.run(ctx, "", nil, "xfs_repair", p.Path)
		}
		return m.run(ctx, "", nil, "xfs_repair", "-n", p.Path)
	case "btrfs":
		if repair {
			return errFriend("Btrfs repair can make things worse; run 'btrfs check --repair' over SSH only after a backup. A read-only check is available.")
		}
		return m.run(ctx, "", nil, "btrfs", "check", "--readonly", p.Path)
	case "ntfs":
		if repair {
			return m.run(ctx, "", nil, "ntfsfix", p.Path)
		}
		return m.run(ctx, "", nil, "ntfsfix", "-n", p.Path)
	}
	return errFriend("Checking " + p.FSType + " is not supported.")
}

// withTemp mounts a filesystem privately (XFS and Btrfs are resized while mounted).
func (m *Manager) withTemp(ctx context.Context, p *Part, f func(dir string) error) error {
	dir, err := os.MkdirTemp("/run", "valkyrie-resize-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	if err := m.run(ctx, "", nil, "mount", "-t", p.FSType, p.Path, dir); err != nil {
		return err
	}
	ferr := f(dir)
	if err := m.run(ctx, "", nil, "umount", dir); err != nil && ferr == nil {
		ferr = err
	}
	return ferr
}

func (m *Manager) setPartSize(ctx context.Context, d *Disk, p *Part, size int64) error {
	m.step("Changing partition %s to %d MiB", p.Name, size/MiB)
	if err := m.run(ctx, ","+sectors(size, d)+"\n", nil, "sfdisk", "-q", "--no-reread", "-N", strconv.Itoa(p.Number), d.Path); err != nil {
		return err
	}
	m.reread(ctx, d)
	if !waitNode(ctx, p.Path) {
		return errors.New(p.Name + " did not come back after resizing; reconnect the disk or reboot, then check it.")
	}
	return nil
}

func (m *Manager) resize(ctx context.Context, d *Disk, p *Part, size int64) error {
	if size == p.Size {
		return errFriend("That is the current size.")
	}
	grow := size > p.Size
	kib := strconv.FormatInt(size/1024, 10) + "K"
	switch p.FSType {
	case "":
		return m.setPartSize(ctx, d, p, size)
	case "ext2", "ext3", "ext4":
		m.step("Checking the filesystem first")
		if err := m.run(ctx, "", []int{1}, "e2fsck", "-f", "-y", p.Path); err != nil {
			return err
		}
		if grow {
			if err := m.setPartSize(ctx, d, p, size); err != nil {
				return err
			}
			m.step("Growing the filesystem")
			return m.run(ctx, "", nil, "resize2fs", p.Path)
		}
		m.step("Shrinking the filesystem to %d MiB", size/MiB)
		if err := m.run(ctx, "", nil, "resize2fs", p.Path, kib); err != nil {
			return fmt.Errorf("%v (nothing was changed; the data probably does not fit)", err)
		}
		return m.setPartSize(ctx, d, p, size)
	case "ntfs":
		if grow {
			if err := m.setPartSize(ctx, d, p, size); err != nil {
				return err
			}
			m.step("Growing the filesystem")
			return m.run(ctx, "y\n", nil, "ntfsresize", "-f", p.Path)
		}
		m.step("Shrinking the filesystem to %d MiB", size/MiB)
		if err := m.run(ctx, "y\n", nil, "ntfsresize", "-f", "-s", strconv.FormatInt(size, 10), p.Path); err != nil {
			return fmt.Errorf("%v (nothing was changed; the data probably does not fit)", err)
		}
		return m.setPartSize(ctx, d, p, size)
	case "xfs":
		if err := m.setPartSize(ctx, d, p, size); err != nil {
			return err
		}
		m.step("Growing the filesystem")
		return m.withTemp(ctx, p, func(dir string) error { return m.run(ctx, "", nil, "xfs_growfs", dir) })
	case "btrfs":
		if grow {
			if err := m.setPartSize(ctx, d, p, size); err != nil {
				return err
			}
			m.step("Growing the filesystem")
			return m.withTemp(ctx, p, func(dir string) error { return m.run(ctx, "", nil, "btrfs", "filesystem", "resize", "max", dir) })
		}
		m.step("Shrinking the filesystem to %d MiB", size/MiB)
		if err := m.withTemp(ctx, p, func(dir string) error {
			return m.run(ctx, "", nil, "btrfs", "filesystem", "resize", strconv.FormatInt(size, 10), dir)
		}); err != nil {
			return fmt.Errorf("%v (nothing was changed; the data probably does not fit)", err)
		}
		return m.setPartSize(ctx, d, p, size)
	}
	return errFriend("Resizing " + p.FSType + " is not supported.")
}

func mountType(fs string) string {
	if fs == "ntfs" {
		return "ntfs3" // the kernel driver; ntfs-3g is not needed
	}
	return fs
}

func (m *Manager) mount(ctx context.Context, p *Part, op Op) error {
	dir := "/mnt/" + op.Dir
	for _, mt := range mounts() {
		if mt.point == dir {
			return errFriend(dir + " is already in use.")
		}
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return errFriend(dir + " is not empty; choose another folder name.")
	}
	m.step("Mounting %s at %s", p.Name, dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	opts := "defaults,nofail"
	if op.ReadOnly {
		opts = "ro,nofail"
	}
	if err := m.run(ctx, "", nil, "mount", "-t", mountType(p.FSType), "-o", strings.TrimSuffix(opts, ",nofail"), p.Path, dir); err != nil {
		_ = os.Remove(dir)
		return err
	}
	if op.Persist {
		m.step("Mounting it again at every boot")
		if err := setFstab(p.UUID, dir, &Entry{Spec: "UUID=" + p.UUID, Dir: dir, Type: mountType(p.FSType), Options: opts}); err != nil {
			return err
		}
		return m.save(ctx)
	}
	return nil
}

func (m *Manager) save(ctx context.Context) error {
	if m.Lbu == nil {
		return nil
	}
	m.step("Saving /etc/fstab to the boot USB")
	return m.Lbu(ctx)
}

// lbuMu: one lbu commit at a time for the whole agent. Two at once write the same
// temporary archive on the USB and one of them fails.
var lbuMu sync.Mutex

// LbuRun runs a command that saves the configuration (lbu commit); replaced in tests.
var LbuRun = func(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "lbu", "commit")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}
	return cmd.CombinedOutput()
}

// LbuRetryDelay is the pause before trying lbu commit again.
var LbuRetryDelay = 2 * time.Second

// LbuCommit saves /etc to the boot USB (Alpine's lbu commit; the agent's service keeps
// /media/usb writable). Every part of the agent saves through here, one at a time. lbu
// lists the files first and archives them after: a temporary file written and renamed in
// /etc meanwhile (settings saved by another service) makes tar, and so lbu, fail. That is
// transient, so a failed commit is tried twice more before giving up.
func (m *Manager) LbuCommit(ctx context.Context) error {
	lbuMu.Lock()
	defer lbuMu.Unlock()
	var out []byte
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		c, cancel := context.WithTimeout(ctx, 5*time.Minute)
		out, err = LbuRun(c)
		cancel()
		if err == nil {
			if attempt > 1 {
				log.Printf("lbu commit succeeded on attempt %d", attempt)
			}
			return nil
		}
		log.Printf("lbu commit attempt %d failed: %v: %s", attempt, err, strings.TrimSpace(string(out)))
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(LbuRetryDelay):
		}
	}
	detail := strings.TrimSpace(string(out))
	if detail == "" {
		detail = err.Error()
	}
	return fmt.Errorf("lbu failed: %s", detail)
}

// Smart returns smartctl's JSON report for a disk (nil if smartctl is missing).
func Smart(ctx context.Context, disks []Disk, name string) ([]byte, error) {
	t, ok := find(disks, name)
	if !ok || t.part != nil && t.part != t.disk.Whole {
		return nil, errFriend("Choose a disk.")
	}
	read := func(extra ...string) ([]byte, error) {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		args := append([]string{"-j", "-a"}, extra...)
		return exec.CommandContext(c, "smartctl", append(args, t.disk.Path)...).Output()
	}
	out, err := read()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errFriend("smartctl is not installed; re-run the core installer.")
	}
	// Disks in USB enclosures usually answer through SCSI-ATA translation; USB sticks never do.
	if t.disk.Transport == "usb" && !bytes.Contains(out, []byte(`"smart_status"`)) {
		if retry, _ := read("-d", "sat"); bytes.Contains(retry, []byte(`"smart_status"`)) {
			out = retry
		}
	}
	if len(out) == 0 {
		return nil, errFriend("No SMART data for this disk.")
	}
	return out, nil // smartctl's exit code is a bit mask of warnings; the JSON says it all
}
