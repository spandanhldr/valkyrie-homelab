// Package sysinfo collects the dashboard's detailed, live view of the server: CPU per
// core, where memory goes, disks and their I/O, GPU use per process and network
// interfaces, each with the processes behind it. It reads /proc and /sys as root (other
// users' disk I/O, GPU clients and sockets are not visible to the unprivileged API).
//
// Rates (CPU %, bytes per second) compare two readings: the previous request for the same
// part when it is recent, otherwise two readings half a second apart.
package sysinfo

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const hz = 100 // USER_HZ on Linux

type Sampler struct {
	Proc       string
	Sys        string
	Containers func() map[string]string // Docker container ID → name
	mu         sync.Mutex
	prev       map[string]*snap
	users      map[int]string
	usersAt    time.Time
	names      map[string]string
	namesAt    time.Time
}

func New() *Sampler { return &Sampler{Proc: "/proc", Sys: "/sys", prev: map[string]*snap{}} }

var Parts = map[string]bool{"cpu": true, "memory": true, "storage": true, "gpu": true, "network": true}

// Details returns the live details of one part.
func (s *Sampler) Details(part string) (any, error) {
	if !Parts[part] {
		return nil, errors.New("unknown part")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.prev[part]
	if old == nil || time.Since(old.at) > 15*time.Second || time.Since(old.at) < 300*time.Millisecond {
		old = s.take(part)
		time.Sleep(500 * time.Millisecond)
	}
	cur := s.take(part)
	s.prev[part] = cur
	dt := cur.at.Sub(old.at).Seconds()
	switch part {
	case "cpu":
		return s.cpu(old, cur, dt), nil
	case "memory":
		return s.memory(old, cur, dt), nil
	case "storage":
		return s.storage(old, cur, dt), nil
	case "gpu":
		return s.gpu(old, cur, dt), nil
	}
	return s.network(old, cur, dt), nil
}

// ---------------------------------------------------------------- snapshots ---

type snap struct {
	at    time.Time
	procs map[int]*proc
	stat  cpuStat
	disks map[string]disk
	nets  map[string][2]uint64 // interface → rx, tx bytes
	ctrs  map[string][2]uint64 // container → rx, tx bytes
	gpu   map[string]gpuClient // client key → engine ns
}

func (s *Sampler) take(part string) *snap {
	sn := &snap{at: time.Now()}
	switch part {
	case "cpu", "memory":
		sn.procs = s.procs(false)
		sn.stat = s.cpuStat()
	case "storage":
		sn.procs = s.procs(true)
		sn.disks = s.diskstats()
	case "gpu":
		sn.procs = s.procs(false)
		sn.gpu = s.gpuClients(sn.procs)
	case "network":
		sn.procs = s.procs(false)
		sn.nets = s.netdev(filepath.Join(s.Proc, "net/dev"))
		sn.ctrs = s.containerNet(sn.procs)
	}
	return sn
}

// ---------------------------------------------------------------- processes ---

type proc struct {
	PID     int     `json:"pid"`
	Name    string  `json:"name"`
	User    string  `json:"user"`
	Group   string  `json:"group"` // Docker: name, VM: name, Valkyrie, Docker engine, Libvirt, Kernel, System
	Cmd     string  `json:"cmd"`
	State   string  `json:"state"`
	Threads int     `json:"threads"`
	RSS     uint64  `json:"rss"`
	CPU     float64 `json:"cpu"` // % of the whole CPU (all cores)
	Read    float64 `json:"read"`
	Write   float64 `json:"write"`
	VRAM    uint64  `json:"vram,omitempty"`
	GPU     float64 `json:"gpu,omitempty"`
	ticks   uint64
	rb, wb  uint64
	ppid    int
	ctr     string
	kernel  bool
}

var ctrRE = regexp.MustCompile(`(?:docker[-/]|/docker/)([0-9a-f]{64})`)

func (s *Sampler) procs(withIO bool) map[int]*proc {
	out := map[int]*proc{}
	entries, _ := os.ReadDir(s.Proc)
	users := s.userNames()
	names := s.containerNames()
	page := uint64(os.Getpagesize())
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(s.Proc, e.Name())
		stat, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		p := parseStat(stat)
		if p == nil {
			continue
		}
		p.PID = pid
		p.RSS *= page
		if st, err := os.Stat(dir); err == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok {
				p.User = users[int(sys.Uid)]
				if p.User == "" {
					p.User = strconv.Itoa(int(sys.Uid))
				}
			}
		}
		if cmd, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil && len(cmd) > 0 {
			c := strings.TrimSpace(string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '})))
			if len(c) > 400 {
				c = c[:400] + "…"
			}
			p.Cmd = c
		} else {
			p.kernel = p.ppid == 2 || pid == 2
		}
		if cg, err := os.ReadFile(filepath.Join(dir, "cgroup")); err == nil {
			if m := ctrRE.FindSubmatch(cg); m != nil {
				p.ctr = string(m[1])
			}
		}
		p.Group = group(p, names)
		if withIO {
			if io, err := os.ReadFile(filepath.Join(dir, "io")); err == nil {
				p.rb, p.wb = parseIO(io)
			}
		}
		out[pid] = p
	}
	return out
}

// parseStat reads /proc/<pid>/stat: the name is in parentheses and may contain spaces.
func parseStat(b []byte) *proc {
	i, j := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if i < 0 || j < i || j+2 >= len(b) {
		return nil
	}
	f := strings.Fields(string(b[j+2:]))
	if len(f) < 22 {
		return nil
	}
	num := func(k int) uint64 { v, _ := strconv.ParseUint(f[k], 10, 64); return v }
	ppid, _ := strconv.Atoi(f[1])
	th, _ := strconv.Atoi(f[17])
	return &proc{Name: string(b[i+1 : j]), State: f[0], ppid: ppid, ticks: num(11) + num(12), Threads: th, RSS: num(21)}
}

func parseIO(b []byte) (r, w uint64) {
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, ": ")
		n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		if ok && k == "read_bytes" {
			r = n
		} else if ok && k == "write_bytes" {
			w = n
		}
	}
	return
}

var guestRE = regexp.MustCompile(`-name\s+guest=([^,\s]+)`)

func group(p *proc, names map[string]string) string {
	switch {
	case p.kernel:
		return "Kernel"
	case p.ctr != "":
		if n := names[p.ctr]; n != "" {
			return "Docker: " + n
		}
		return "Docker: " + p.ctr[:12]
	case strings.HasPrefix(p.Name, "qemu"):
		if m := guestRE.FindStringSubmatch(p.Cmd); m != nil {
			return "VM: " + m[1]
		}
		return "VMs"
	case strings.Contains(p.Cmd, "/valkyrie-vms/") && p.Name == "swtpm":
		if i := strings.Index(p.Cmd, "/valkyrie-vms/"); i >= 0 {
			rest := p.Cmd[i+len("/valkyrie-vms/"):]
			if k := strings.IndexByte(rest, '/'); k > 0 {
				return "VM: " + rest[:k]
			}
		}
		return "VMs"
	case strings.HasPrefix(p.Name, "valkyrie") || p.User == "valapi" || p.User == "valhome" || strings.Contains(p.Cmd, "/etc/valkyrie-"):
		return "Valkyrie"
	case p.Name == "dockerd" || p.Name == "containerd" || strings.HasPrefix(p.Name, "containerd-shim") || p.Name == "docker-proxy":
		return "Docker engine"
	case p.Name == "libvirtd" || p.Name == "virtlogd" || p.Name == "dnsmasq" && strings.Contains(p.Cmd, "libvirt"):
		return "Libvirt"
	}
	return "System"
}

func (s *Sampler) userNames() map[int]string {
	if s.users != nil && time.Since(s.usersAt) < time.Minute {
		return s.users
	}
	m := map[int]string{0: "root"}
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) > 2 {
				if id, err := strconv.Atoi(f[2]); err == nil {
					m[id] = f[0]
				}
			}
		}
	}
	s.users, s.usersAt = m, time.Now()
	return m
}

func (s *Sampler) containerNames() map[string]string {
	if s.names != nil && time.Since(s.namesAt) < 10*time.Second {
		return s.names
	}
	s.names, s.namesAt = map[string]string{}, time.Now()
	if s.Containers != nil {
		if m := s.Containers(); m != nil {
			s.names = m
		}
	}
	return s.names
}

// rates fills CPU % and I/O rates from two readings.
func rates(old, cur map[int]*proc, dt float64, ncpu int) {
	if dt <= 0 || ncpu <= 0 {
		return
	}
	for pid, p := range cur {
		o := old[pid]
		if o == nil || o.ticks > p.ticks {
			continue
		}
		p.CPU = round1(float64(p.ticks-o.ticks) / hz / dt * 100 / float64(ncpu))
		if p.rb >= o.rb && p.wb >= o.wb {
			p.Read, p.Write = float64(p.rb-o.rb)/dt, float64(p.wb-o.wb)/dt
		}
	}
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// top returns at most n processes, largest key first (kernel threads only for CPU).
func top(m map[int]*proc, n int, key func(*proc) float64, kernel bool) []*proc {
	list := make([]*proc, 0, len(m))
	for _, p := range m {
		if (!p.kernel || kernel) && key(p) > 0 {
			list = append(list, p)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if key(list[i]) != key(list[j]) {
			return key(list[i]) > key(list[j])
		}
		return list[i].PID < list[j].PID
	})
	if len(list) > n {
		list = list[:n]
	}
	return list
}

type Group struct {
	Name  string  `json:"name"`
	CPU   float64 `json:"cpu"`
	Mem   uint64  `json:"mem"`
	Read  float64 `json:"read"`
	Write float64 `json:"write"`
	Procs int     `json:"procs"`
}

func groups(m map[int]*proc) []Group {
	by := map[string]*Group{}
	for _, p := range m {
		g := by[p.Group]
		if g == nil {
			g = &Group{Name: p.Group}
			by[p.Group] = g
		}
		g.CPU += p.CPU
		g.Mem += p.RSS
		g.Read += p.Read
		g.Write += p.Write
		g.Procs++
	}
	out := make([]Group, 0, len(by))
	for _, g := range by {
		g.CPU = round1(g.CPU)
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mem > out[j].Mem })
	return out
}

// ---------------------------------------------------------------------- CPU ---

type cpuStat struct {
	total, idle []uint64 // index 0: all CPUs, then each CPU
	ctxt, intr  uint64
	running     int
}

func (s *Sampler) cpuStat() cpuStat {
	var c cpuStat
	b, _ := os.ReadFile(filepath.Join(s.Proc, "stat"))
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch {
		case strings.HasPrefix(f[0], "cpu") && len(f) >= 8:
			var tot uint64
			for _, v := range f[1:] {
				n, _ := strconv.ParseUint(v, 10, 64)
				tot += n
			}
			idle, _ := strconv.ParseUint(f[4], 10, 64)
			iow, _ := strconv.ParseUint(f[5], 10, 64)
			c.total, c.idle = append(c.total, tot), append(c.idle, idle+iow)
		case f[0] == "ctxt":
			c.ctxt, _ = strconv.ParseUint(f[1], 10, 64)
		case f[0] == "intr":
			c.intr, _ = strconv.ParseUint(f[1], 10, 64)
		case f[0] == "procs_running":
			c.running, _ = strconv.Atoi(f[1])
		}
	}
	return c
}

func busy(old, cur cpuStat, i int) float64 {
	if i >= len(old.total) || i >= len(cur.total) {
		return 0
	}
	t, id := float64(cur.total[i]-old.total[i]), float64(cur.idle[i]-old.idle[i])
	if t <= 0 {
		return 0
	}
	return round1(100 * (t - id) / t)
}

type Core struct {
	ID    int     `json:"id"`
	Usage float64 `json:"usage"`
	MHz   int     `json:"mhz"`
}

type Sensor struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

func (s *Sampler) cpu(old, cur *snap, dt float64) any {
	n := len(cur.stat.total) - 1
	rates(old.procs, cur.procs, dt, n)
	cores := make([]Core, 0, n)
	for i := 0; i < n; i++ {
		mhz := readInt(filepath.Join(s.Sys, fmt.Sprintf("devices/system/cpu/cpu%d/cpufreq/scaling_cur_freq", i))) / 1000
		cores = append(cores, Core{ID: i, Usage: busy(old.stat, cur.stat, i+1), MHz: int(mhz)})
	}
	load := []float64{0, 0, 0}
	if b, err := os.ReadFile(filepath.Join(s.Proc, "loadavg")); err == nil {
		f := strings.Fields(string(b))
		for i := 0; i < 3 && i < len(f); i++ {
			load[i], _ = strconv.ParseFloat(f[i], 64)
		}
	}
	threads := 0
	for _, p := range cur.procs {
		threads += p.Threads
	}
	model, physical := cpuModel(filepath.Join(s.Proc, "cpuinfo"))
	return map[string]any{
		"model": model, "physical": physical, "logical": n, "usage": busy(old.stat, cur.stat, 0), "cores": cores, "load": load,
		"procs": len(cur.procs), "threads": threads, "running": cur.stat.running, "uptime": uptime(s.Proc),
		"ctxt": round1(float64(cur.stat.ctxt-old.stat.ctxt) / dt), "intr": round1(float64(cur.stat.intr-old.stat.intr) / dt),
		"temps": s.sensors([]string{"k10temp", "coretemp", "zenpower", "cpu_thermal", "acpitz"}),
		"top":   top(cur.procs, 25, func(p *proc) float64 { return p.CPU }, true), "groups": groups(cur.procs),
	}
}

func cpuModel(path string) (string, int) {
	b, _ := os.ReadFile(path)
	model, cores := "", map[string]bool{}
	phys, core := "", ""
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, ":")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case !ok && l == "":
			if core != "" {
				cores[phys+"/"+core] = true
			}
			phys, core = "", ""
		case k == "model name" && model == "":
			model = v
		case k == "physical id":
			phys = v
		case k == "core id":
			core = v
		}
	}
	return model, len(cores)
}

func uptime(procDir string) float64 {
	b, _ := os.ReadFile(filepath.Join(procDir, "uptime"))
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// sensors lists temperatures of the hwmon chips with one of the given names (all if nil).
func (s *Sampler) sensors(chips []string) []Sensor {
	out := []Sensor{}
	dirs, _ := filepath.Glob(filepath.Join(s.Sys, "class/hwmon/hwmon*"))
	for _, d := range dirs {
		name := strings.TrimSpace(readStr(filepath.Join(d, "name")))
		want := chips == nil
		for _, c := range chips {
			want = want || name == c
		}
		if !want {
			continue
		}
		inputs, _ := filepath.Glob(filepath.Join(d, "temp*_input"))
		sort.Strings(inputs)
		for _, in := range inputs {
			v := readInt(in)
			if v <= 0 {
				continue
			}
			label := strings.TrimSpace(readStr(strings.TrimSuffix(in, "_input") + "_label"))
			if label == "" {
				label = name + " " + strings.TrimSuffix(strings.TrimPrefix(filepath.Base(in), "temp"), "_input")
			}
			out = append(out, Sensor{Label: label, Value: round1(float64(v) / 1000)})
		}
	}
	return out
}

// ------------------------------------------------------------------- memory ---

func (s *Sampler) memory(old, cur *snap, dt float64) any {
	rates(old.procs, cur.procs, dt, max(1, len(cur.stat.total)-1))
	mi := meminfo(filepath.Join(s.Proc, "meminfo"))
	tmpfs := []map[string]any{}
	for _, m := range mounts(filepath.Join(s.Proc, "self/mounts")) {
		if m.fs != "tmpfs" && m.fs != "ramfs" && m.fs != "devtmpfs" {
			continue
		}
		var st syscall.Statfs_t
		if syscall.Statfs(m.dir, &st) != nil || st.Blocks == 0 {
			continue
		}
		used := (st.Blocks - st.Bfree) * uint64(st.Bsize)
		if used < 1<<20 && m.dir != "/" {
			continue
		}
		tmpfs = append(tmpfs, map[string]any{"mount": m.dir, "used": used, "size": st.Blocks * uint64(st.Bsize)})
	}
	sort.Slice(tmpfs, func(i, j int) bool { return tmpfs[i]["used"].(uint64) > tmpfs[j]["used"].(uint64) })
	return map[string]any{
		"meminfo": mi, "modules": s.Memory(), "tmpfs": tmpfs, "groups": groups(cur.procs),
		"top": top(cur.procs, 25, func(p *proc) float64 { return float64(p.RSS) }, false),
	}
}

// meminfo returns /proc/meminfo in bytes.
func meminfo(path string) map[string]uint64 {
	out := map[string]uint64{}
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(f[0], 10, 64)
		if len(f) > 1 && f[1] == "kB" {
			n *= 1024
		}
		out[k] = n
	}
	return out
}

// ------------------------------------------------------------------ storage ---

type disk struct {
	rd, wr, rs, ws, ticks uint64 // completed reads/writes, sectors read/written, ms busy
}

type mount struct{ dev, dir, fs string }

func mounts(path string) []mount {
	var out []mount
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 {
			out = append(out, mount{dev: f[0], dir: strings.ReplaceAll(f[1], `\040`, " "), fs: f[2]})
		}
	}
	return out
}

func (s *Sampler) diskstats() map[string]disk {
	out := map[string]disk{}
	b, _ := os.ReadFile(filepath.Join(s.Proc, "diskstats"))
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 14 {
			continue
		}
		n := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
		out[f[2]] = disk{rd: n(3), rs: n(5), wr: n(7), ws: n(9), ticks: n(12)}
	}
	return out
}

func (s *Sampler) storage(old, cur *snap, dt float64) any {
	rates(old.procs, cur.procs, dt, 1)
	type mnt struct {
		Mount string `json:"mount"`
		Dev   string `json:"device"`
		FS    string `json:"fs"`
		Size  uint64 `json:"size"`
		Used  uint64 `json:"used"`
		Free  uint64 `json:"free"`
		RAM   bool   `json:"ram"`
	}
	skip := map[string]bool{"proc": true, "sysfs": true, "devpts": true, "cgroup": true, "cgroup2": true, "securityfs": true, "debugfs": true,
		"tracefs": true, "mqueue": true, "bpf": true, "pstore": true, "configfs": true, "fusectl": true, "hugetlbfs": true, "devtmpfs": true,
		"binfmt_misc": true, "nsfs": true, "squashfs": true, "overlay": true, "efivarfs": true, "autofs": true, "rpc_pipefs": true}
	var ms []mnt
	seen := map[string]bool{}
	for _, m := range mounts(filepath.Join(s.Proc, "self/mounts")) {
		if skip[m.fs] || seen[m.dir] || strings.HasPrefix(m.dir, "/var/lib/docker/") || strings.HasPrefix(m.dir, "/run/docker/") ||
			strings.HasPrefix(m.dir, "/sys/") || strings.HasPrefix(m.dir, "/proc/") || m.dir == "/dev/shm" || m.dir == "/dev" {
			continue
		}
		var st syscall.Statfs_t
		if syscall.Statfs(m.dir, &st) != nil || st.Blocks == 0 {
			continue
		}
		ram := m.fs == "tmpfs" || m.fs == "ramfs"
		size, free := st.Blocks*uint64(st.Bsize), st.Bavail*uint64(st.Bsize)
		used := (st.Blocks - st.Bfree) * uint64(st.Bsize)
		if ram && used < 1<<20 && m.dir != "/" {
			continue
		}
		seen[m.dir] = true
		ms = append(ms, mnt{m.dir, m.dev, m.fs, size, used, free, ram})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Mount < ms[j].Mount })
	type dsk struct {
		Name   string  `json:"name"`
		Model  string  `json:"model"`
		Size   uint64  `json:"size"`
		Read   float64 `json:"read"`
		Write  float64 `json:"write"`
		RIOPS  float64 `json:"riops"`
		WIOPS  float64 `json:"wiops"`
		Busy   float64 `json:"busy"`
		RTotal uint64  `json:"read_total"`
		WTotal uint64  `json:"write_total"`
	}
	var ds []dsk
	for name, c := range cur.disks {
		if _, whole := os.Stat(filepath.Join(s.Sys, "block", name)); whole != nil {
			continue // a partition
		}
		if strings.HasPrefix(name, "loop") && c.rd+c.wr == 0 || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "dm-") && c.rd+c.wr == 0 {
			continue
		}
		o, ok := old.disks[name]
		d := dsk{Name: name, Model: strings.TrimSpace(readStr(filepath.Join(s.Sys, "block", name, "device/model"))),
			Size: uint64(readInt(filepath.Join(s.Sys, "block", name, "size"))) * 512, RTotal: c.rs * 512, WTotal: c.ws * 512}
		if ok && dt > 0 && c.rs >= o.rs && c.ws >= o.ws {
			d.Read, d.Write = float64(c.rs-o.rs)*512/dt, float64(c.ws-o.ws)*512/dt
			d.RIOPS, d.WIOPS = round1(float64(c.rd-o.rd)/dt), round1(float64(c.wr-o.wr)/dt)
			d.Busy = round1(min(100, float64(c.ticks-o.ticks)/(dt*10)))
		}
		if d.Size == 0 {
			continue // an empty zram or card reader slot
		}
		ds = append(ds, d)
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Name < ds[j].Name })
	return map[string]any{"mounts": ms, "disks": ds, "groups": groups(cur.procs),
		"top": top(cur.procs, 25, func(p *proc) float64 { return p.Read + p.Write }, true)}
}

// ---------------------------------------------------------------------- GPU ---

type gpuClient struct {
	pid  int
	pdev string
	vram uint64
	ns   uint64
}

// gpuClients reads the DRM clients from /proc/<pid>/fdinfo (amdgpu, i915, xe, nouveau…).
func (s *Sampler) gpuClients(procs map[int]*proc) map[string]gpuClient {
	out := map[string]gpuClient{}
	for pid := range procs {
		fds := filepath.Join(s.Proc, strconv.Itoa(pid), "fd")
		entries, err := os.ReadDir(fds)
		if err != nil {
			continue
		}
		for _, e := range entries {
			t, err := os.Readlink(filepath.Join(fds, e.Name()))
			if err != nil || !strings.HasPrefix(t, "/dev/dri/") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.Proc, strconv.Itoa(pid), "fdinfo", e.Name()))
			if err != nil {
				continue
			}
			if id, c, ok := parseFdinfo(b); ok {
				c.pid = pid
				out[c.pdev+"/"+id] = c
			}
		}
	}
	return out
}

func parseFdinfo(b []byte) (string, gpuClient, bool) {
	var c gpuClient
	id := ""
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case k == "drm-client-id":
			id = v
		case k == "drm-pdev":
			c.pdev = v
		case k == "drm-memory-vram" || k == "drm-resident-vram0" || k == "drm-total-vram":
			f := strings.Fields(v)
			if len(f) > 0 {
				n, _ := strconv.ParseUint(f[0], 10, 64)
				if len(f) > 1 {
					switch f[1] {
					case "KiB":
						n <<= 10
					case "MiB":
						n <<= 20
					case "GiB":
						n <<= 30
					}
				}
				if n > c.vram {
					c.vram = n
				}
			}
		case strings.HasPrefix(k, "drm-engine-") && !strings.HasPrefix(k, "drm-engine-capacity"):
			f := strings.Fields(v)
			if len(f) > 0 {
				n, _ := strconv.ParseUint(f[0], 10, 64)
				c.ns += n
			}
		}
	}
	return id, c, id != ""
}

func (s *Sampler) gpu(old, cur *snap, dt float64) any {
	type card struct {
		Card     string   `json:"card"`
		Name     string   `json:"name"`
		Driver   string   `json:"driver"`
		PCI      string   `json:"pci"`
		Busy     int64    `json:"busy"`
		VRAM     int64    `json:"vram_used"`
		VRAMMax  int64    `json:"vram_total"`
		GTT      int64    `json:"gtt_used"`
		GTTMax   int64    `json:"gtt_total"`
		SCLK     string   `json:"sclk"`
		MCLK     string   `json:"mclk"`
		Power    float64  `json:"power"`
		PowerCap float64  `json:"power_cap"`
		Fan      int64    `json:"fan"`
		Temps    []Sensor `json:"temps"`
		Procs    []*proc  `json:"procs"`
	}
	var cards []card
	devs, _ := filepath.Glob(filepath.Join(s.Sys, "class/drm/card[0-9]*"))
	for _, d := range devs {
		if strings.Contains(filepath.Base(d), "-") {
			continue // a connector (card0-HDMI-A-1)
		}
		dev := filepath.Join(d, "device")
		drv, _ := os.Readlink(filepath.Join(dev, "driver"))
		pci, _ := filepath.EvalSymlinks(dev)
		c := card{Card: filepath.Base(d), Driver: filepath.Base(drv), PCI: filepath.Base(pci), Busy: -1, VRAM: -1, VRAMMax: -1, GTT: -1, GTTMax: -1, Fan: -1, Temps: []Sensor{}}
		c.Name = strings.TrimSpace(readStr(filepath.Join(dev, "product_name")))
		c.Busy = readIntOr(filepath.Join(dev, "gpu_busy_percent"), -1)
		c.VRAM, c.VRAMMax = readIntOr(filepath.Join(dev, "mem_info_vram_used"), -1), readIntOr(filepath.Join(dev, "mem_info_vram_total"), -1)
		c.GTT, c.GTTMax = readIntOr(filepath.Join(dev, "mem_info_gtt_used"), -1), readIntOr(filepath.Join(dev, "mem_info_gtt_total"), -1)
		c.SCLK, c.MCLK = activeLevel(filepath.Join(dev, "pp_dpm_sclk")), activeLevel(filepath.Join(dev, "pp_dpm_mclk"))
		if c.SCLK == "" {
			if f := readInt(filepath.Join(d, "gt_act_freq_mhz")); f > 0 {
				c.SCLK = fmt.Sprintf("%dMhz", f)
			}
		}
		hw, _ := filepath.Glob(filepath.Join(dev, "hwmon/hwmon*"))
		for _, h := range hw {
			if p := readInt(filepath.Join(h, "power1_average")); p > 0 {
				c.Power = round1(float64(p) / 1e6)
			} else if p := readInt(filepath.Join(h, "power1_input")); p > 0 {
				c.Power = round1(float64(p) / 1e6)
			}
			if p := readInt(filepath.Join(h, "power1_cap")); p > 0 {
				c.PowerCap = round1(float64(p) / 1e6)
			}
			c.Fan = readIntOr(filepath.Join(h, "fan1_input"), -1)
			ins, _ := filepath.Glob(filepath.Join(h, "temp*_input"))
			sort.Strings(ins)
			for _, in := range ins {
				if v := readInt(in); v > 0 {
					label := strings.TrimSpace(readStr(strings.TrimSuffix(in, "_input") + "_label"))
					if label == "" {
						label = strings.TrimSuffix(filepath.Base(in), "_input")
					}
					c.Temps = append(c.Temps, Sensor{label, round1(float64(v) / 1000)})
				}
			}
		}
		// Processes using this card, with VRAM and engine time as % of the interval.
		per := map[int]*proc{}
		for key, cl := range cur.gpu {
			if cl.pdev != "" && cl.pdev != c.PCI {
				continue
			}
			p := cur.procs[cl.pid]
			if p == nil {
				continue
			}
			q := per[cl.pid]
			if q == nil {
				cp := *p
				q = &cp
				per[cl.pid] = q
			}
			q.VRAM += cl.vram
			if o, ok := old.gpu[key]; ok && dt > 0 && cl.ns >= o.ns {
				q.GPU = round1(q.GPU + float64(cl.ns-o.ns)/(dt*1e9)*100)
			}
		}
		for _, p := range per {
			c.Procs = append(c.Procs, p)
		}
		sort.Slice(c.Procs, func(i, j int) bool {
			if c.Procs[i].GPU != c.Procs[j].GPU {
				return c.Procs[i].GPU > c.Procs[j].GPU
			}
			return c.Procs[i].VRAM > c.Procs[j].VRAM
		})
		if c.Procs == nil {
			c.Procs = []*proc{}
		}
		cards = append(cards, c)
	}
	if cards == nil {
		cards = []card{}
	}
	return map[string]any{"cards": cards}
}

// activeLevel returns the line marked * in an amdgpu pp_dpm_* file ("1: 1800Mhz *" → "1800Mhz").
func activeLevel(path string) string {
	for _, l := range strings.Split(readStr(path), "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), "*") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				return f[1]
			}
		}
	}
	return ""
}

// ------------------------------------------------------------------ network ---

func (s *Sampler) netdev(path string) map[string][2]uint64 {
	out := map[string][2]uint64{}
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(l, ":")
		f := strings.Fields(rest)
		if !ok || len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		out[strings.TrimSpace(name)] = [2]uint64{rx, tx}
	}
	return out
}

// containerNet reads each container's traffic from inside its network namespace, once per
// namespace (containers sharing one are counted once).
func (s *Sampler) containerNet(procs map[int]*proc) map[string][2]uint64 {
	out := map[string][2]uint64{}
	seen := map[string]bool{}
	pids := make([]int, 0, len(procs))
	for pid := range procs {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	host, _ := os.Readlink(filepath.Join(s.Proc, "1/ns/net"))
	for _, pid := range pids {
		p := procs[pid]
		if !strings.HasPrefix(p.Group, "Docker: ") {
			continue
		}
		ns, err := os.Readlink(filepath.Join(s.Proc, strconv.Itoa(pid), "ns/net"))
		if err != nil || ns == host || seen[ns] {
			continue
		}
		seen[ns] = true
		var rx, tx uint64
		for ifc, v := range s.netdev(filepath.Join(s.Proc, strconv.Itoa(pid), "net/dev")) {
			if ifc != "lo" {
				rx, tx = rx+v[0], tx+v[1]
			}
		}
		name := strings.TrimPrefix(p.Group, "Docker: ")
		o := out[name]
		out[name] = [2]uint64{o[0] + rx, o[1] + tx}
	}
	return out
}

func (s *Sampler) network(old, cur *snap, dt float64) any {
	rate := func(o, c [2]uint64) (float64, float64) {
		if dt <= 0 || c[0] < o[0] || c[1] < o[1] {
			return 0, 0
		}
		return float64(c[0]-o[0]) / dt, float64(c[1]-o[1]) / dt
	}
	taps := s.vmTaps(cur.procs)
	type ifc struct {
		Name   string   `json:"name"`
		Kind   string   `json:"kind"`
		Owner  string   `json:"owner"`
		State  string   `json:"state"`
		Speed  int64    `json:"speed"`
		MTU    int64    `json:"mtu"`
		MAC    string   `json:"mac"`
		Addrs  []string `json:"addrs"`
		RX     float64  `json:"rx"`
		TX     float64  `json:"tx"`
		RXT    uint64   `json:"rx_total"`
		TXT    uint64   `json:"tx_total"`
		Errors int64    `json:"errors"`
		Drops  int64    `json:"drops"`
	}
	var list []ifc
	sys := filepath.Join(s.Sys, "class/net")
	for name, c := range cur.nets {
		d := filepath.Join(sys, name)
		i := ifc{Name: name, Kind: kind(d, name), State: strings.TrimSpace(readStr(filepath.Join(d, "operstate"))),
			Speed: readIntOr(filepath.Join(d, "speed"), -1), MTU: readInt(filepath.Join(d, "mtu")),
			MAC: strings.TrimSpace(readStr(filepath.Join(d, "address"))), RXT: c[0], TXT: c[1], Addrs: []string{}, Owner: taps[name]}
		i.RX, i.TX = rate(old.nets[name], c)
		i.Errors = readInt(filepath.Join(d, "statistics/rx_errors")) + readInt(filepath.Join(d, "statistics/tx_errors"))
		i.Drops = readInt(filepath.Join(d, "statistics/rx_dropped")) + readInt(filepath.Join(d, "statistics/tx_dropped"))
		if nif, err := net.InterfaceByName(name); err == nil {
			if as, err := nif.Addrs(); err == nil {
				for _, a := range as {
					i.Addrs = append(i.Addrs, a.String())
				}
			}
		}
		list = append(list, i)
	}
	order := map[string]int{"physical": 0, "wireless": 0, "bond": 1, "vlan": 1, "bridge": 2, "vm": 3, "docker": 4, "virtual": 5, "loopback": 6}
	sort.Slice(list, func(a, b int) bool {
		if order[list[a].Kind] != order[list[b].Kind] {
			return order[list[a].Kind] < order[list[b].Kind]
		}
		return list[a].Name < list[b].Name
	})
	type ctr struct {
		Name string  `json:"name"`
		RX   float64 `json:"rx"`
		TX   float64 `json:"tx"`
		RXT  uint64  `json:"rx_total"`
		TXT  uint64  `json:"tx_total"`
	}
	ctrs := []ctr{}
	for name, c := range cur.ctrs {
		r, t := rate(old.ctrs[name], c)
		ctrs = append(ctrs, ctr{name, r, t, c[0], c[1]})
	}
	sort.Slice(ctrs, func(a, b int) bool {
		return ctrs[a].RX+ctrs[a].TX > ctrs[b].RX+ctrs[b].TX || ctrs[a].RX+ctrs[a].TX == ctrs[b].RX+ctrs[b].TX && ctrs[a].Name < ctrs[b].Name
	})
	states, listen, perProc := s.sockets(cur.procs)
	return map[string]any{"interfaces": list, "containers": ctrs, "tcp": states, "listening": listen, "connections": perProc}
}

func kind(dir, name string) string {
	switch {
	case name == "lo":
		return "loopback"
	case exists(filepath.Join(dir, "bridge")):
		return "bridge"
	case exists(filepath.Join(dir, "wireless")) || exists(filepath.Join(dir, "phy80211")):
		return "wireless"
	case exists(filepath.Join(dir, "bonding")):
		return "bond"
	case strings.HasPrefix(name, "veth"):
		return "docker"
	case strings.HasPrefix(name, "vnet") || strings.HasPrefix(name, "vv") || strings.HasPrefix(name, "macvtap"):
		return "vm"
	case exists(filepath.Join(dir, "device")):
		return "physical"
	case strings.Contains(name, "."):
		return "vlan"
	}
	return "virtual"
}

// vmTaps maps tap devices to VM names: QEMU holds /dev/net/tun open with "iff: vnet3".
func (s *Sampler) vmTaps(procs map[int]*proc) map[string]string {
	out := map[string]string{}
	for pid, p := range procs {
		if !strings.HasPrefix(p.Group, "VM: ") {
			continue
		}
		infos, _ := filepath.Glob(filepath.Join(s.Proc, strconv.Itoa(pid), "fdinfo/*"))
		for _, f := range infos {
			b, err := os.ReadFile(f)
			if err != nil || !bytes.Contains(b, []byte("iff:")) {
				continue
			}
			for _, l := range strings.Split(string(b), "\n") {
				if k, v, ok := strings.Cut(l, ":"); ok && k == "iff" {
					out[strings.TrimSpace(v)] = strings.TrimPrefix(p.Group, "VM: ")
				}
			}
		}
	}
	return out
}

var tcpStates = map[string]string{"01": "established", "02": "syn_sent", "03": "syn_recv", "04": "fin_wait1", "05": "fin_wait2",
	"06": "time_wait", "07": "close", "08": "close_wait", "09": "last_ack", "0A": "listen", "0B": "closing"}

type Listen struct {
	Proto   string `json:"proto"`
	Addr    string `json:"addr"`
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	Process string `json:"process"`
	Group   string `json:"group"`
}

type ConnCount struct {
	PID     int    `json:"pid"`
	Process string `json:"process"`
	Group   string `json:"group"`
	Count   int    `json:"count"`
}

// sockets summarises TCP states, lists listening sockets with their process and counts
// established connections per process (socket inodes matched through /proc/<pid>/fd).
func (s *Sampler) sockets(procs map[int]*proc) (map[string]int, []Listen, []ConnCount) {
	owner := map[string]int{}
	for pid := range procs {
		fds := filepath.Join(s.Proc, strconv.Itoa(pid), "fd")
		entries, err := os.ReadDir(fds)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if t, err := os.Readlink(filepath.Join(fds, e.Name())); err == nil && strings.HasPrefix(t, "socket:[") {
				owner[t[8:len(t)-1]] = pid
			}
		}
	}
	states := map[string]int{}
	var listen []Listen
	conns := map[int]int{}
	seenL := map[string]bool{}
	for _, f := range []struct{ file, proto string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		file, err := os.Open(filepath.Join(s.Proc, "net", f.file))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(file)
		sc.Scan()
		for sc.Scan() {
			x := strings.Fields(sc.Text())
			if len(x) < 10 {
				continue
			}
			st, inode := x[3], x[9]
			addr, port := hexAddr(x[1])
			if f.proto == "tcp" {
				states[tcpStates[st]]++
				if st == "01" {
					conns[owner[inode]]++
				}
			}
			if (f.proto == "tcp" && st == "0A") || (f.proto == "udp" && st == "07" && x[2] == strings.Repeat("0", len(x[2])-5)+":0000") {
				key := f.proto + addr + strconv.Itoa(port)
				if seenL[key] {
					continue
				}
				seenL[key] = true
				l := Listen{Proto: f.proto, Addr: addr, Port: port, PID: owner[inode]}
				if p := procs[l.PID]; p != nil {
					l.Process, l.Group = p.Name, p.Group
				}
				listen = append(listen, l)
			}
		}
		file.Close()
	}
	sort.Slice(listen, func(i, j int) bool {
		if listen[i].Port != listen[j].Port {
			return listen[i].Port < listen[j].Port
		}
		return listen[i].Proto < listen[j].Proto
	})
	per := []ConnCount{}
	for pid, n := range conns {
		c := ConnCount{PID: pid, Count: n}
		if p := procs[pid]; p != nil {
			c.Process, c.Group = p.Name, p.Group
		} else {
			c.Process = "(kernel or another namespace)"
		}
		per = append(per, c)
	}
	sort.Slice(per, func(i, j int) bool {
		return per[i].Count > per[j].Count || per[i].Count == per[j].Count && per[i].PID < per[j].PID
	})
	if len(per) > 20 {
		per = per[:20]
	}
	if listen == nil {
		listen = []Listen{}
	}
	return states, listen, per
}

// hexAddr decodes /proc/net/tcp's "0100007F:0050" (IPv4) or 32-hex-digit IPv6 addresses.
func hexAddr(s string) (string, int) {
	h, p, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0
	}
	port, _ := strconv.ParseUint(p, 16, 16)
	b := make([]byte, len(h)/2)
	for i := range b {
		v, _ := strconv.ParseUint(h[2*i:2*i+2], 16, 8)
		b[i] = byte(v)
	}
	// The kernel prints each 32-bit word in host (little-endian) order.
	for i := 0; i+4 <= len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	ip := net.IP(b)
	if len(b) == 16 && ip.To4() != nil && ip.IsUnspecified() {
		return "::", int(port)
	}
	return ip.String(), int(port)
}

// ------------------------------------------------------------------- helpers ---

func readStr(p string) string { b, _ := os.ReadFile(p); return string(b) }

func readInt(p string) int64 {
	v, _ := strconv.ParseInt(strings.TrimSpace(readStr(p)), 10, 64)
	return v
}

func readIntOr(p string, def int64) int64 {
	b, err := os.ReadFile(p)
	if err != nil {
		return def
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return def
	}
	return v
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
