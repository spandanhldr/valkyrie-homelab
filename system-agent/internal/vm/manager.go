package vm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type running struct {
	cmd     *exec.Cmd
	started time.Time
	cleanup func()
	kvm     bool
	cfg     *Config
	cpu     [3]float64 // sample time, ticks, last value (-1 = unknown)
	reaping bool
	done    chan struct{}
}

type Manager struct {
	Paths Paths
	mu    sync.Mutex
	procs map[string]*running
	errs  map[string]string
	drop  []string // QEMU option that drops root, detected once
	stop  bool
}

func New() *Manager {
	return &Manager{Paths: DefaultPaths(), procs: map[string]*running{}, errs: map[string]string{}}
}

func (m *Manager) sockdir(name string) string { return filepath.Join(m.Paths.Sockets(), name) }

// Prepare creates the runtime folders, mounts the RAM store and removes stale networking.
func (m *Manager) Prepare() {
	os.MkdirAll(m.Paths.Run, 0o755)
	os.Chmod(m.Paths.Run, 0o755)
	os.MkdirAll(m.Paths.Sockets(), 0o700)
	if err := m.MountRAMStore(); err != nil {
		log.Printf("RAM store: %v", err)
	}
	CleanupStale()
}

// QMP sends one command to a running VM's control socket.
func (m *Manager) QMP(name, command string, timeout time.Duration) (json.RawMessage, error) {
	c, err := net.DialTimeout("unix", filepath.Join(m.sockdir(name), "qmp.sock"), timeout)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	r := bufio.NewReader(c)
	if _, err := r.ReadBytes('\n'); err != nil { // greeting
		return nil, err
	}
	for _, cmd := range []string{"qmp_capabilities", command} {
		if _, err := fmt.Fprintf(c, "{\"execute\":%q}\n", cmd); err != nil {
			return nil, err
		}
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return nil, err
			}
			var reply struct {
				Return json.RawMessage `json:"return"`
				Error  *struct {
					Desc string `json:"desc"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &reply) != nil {
				continue
			}
			if reply.Error != nil {
				return nil, errors.New(reply.Error.Desc)
			}
			if reply.Return != nil {
				if cmd == command {
					return reply.Return, nil
				}
				break
			}
		}
	}
	return nil, errors.New("no QMP reply")
}

// dropArgs asks QEMU which option drops root: QEMU 10 removed -runas for -run-with user=.
func (m *Manager) dropArgs() ([]string, error) {
	if m.drop != nil {
		return m.drop, nil
	}
	var msgs []string
	for _, args := range [][]string{{"-run-with", "user=" + VMUser}, {"-runas", VMUser}} {
		_, err := run(append(append([]string{QEMU}, args...), "-version")...)
		if err == nil {
			m.drop = args
			return args, nil
		}
		msgs = append(msgs, err.Error())
	}
	return nil, errors.New("QEMU cannot switch to the unprivileged valvm user, so VMs will not be started as root. QEMU said: " +
		strings.Join(msgs, " | ") + ". Check that the valvm account exists (re-run the installer with vm).")
}

const hyperv = "hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time,hv_vpindex,hv_synic,hv_stimer,hv_frequencies,hv_reset,hv_runtime,hv_tlbflush,hv_ipi"

// Command builds the full QEMU argument list. Nothing here comes from free text: names,
// paths and numbers were validated, and every path is inside the VM or ISO folder.
func (m *Manager) Command(c *Config, dir, sockdir string, netArgs []string) ([]string, bool, error) {
	kvm := kvmUsable()
	windows := c.OS == "windows"
	secure := c.Firmware == "uefi" && c.SecureBoot
	cpu := "max"
	if kvm {
		cpu = "host"
		if windows {
			cpu += "," + hyperv
		}
	}
	accel := "tcg"
	if kvm {
		accel = "kvm"
	}
	machine := "q35,accel=" + accel
	if secure {
		machine += ",smm=on"
	}
	disk := fmt.Sprintf("file=%s,format=qcow2,cache=writeback,discard=unmap", filepath.Join(dir, "disk.qcow2"))
	diskArgs := []string{"-drive", disk + ",if=virtio"}
	if windows { // SATA (AHCI): the Windows installer sees it without extra drivers
		diskArgs = []string{"-drive", disk + ",if=none,id=disk0", "-device", "ide-hd,drive=disk0,bus=ide.0,rotation_rate=1,bootindex=1"}
	}
	drop, err := m.dropArgs()
	if err != nil {
		return nil, false, err
	}
	cmd := []string{QEMU, "-name", fmt.Sprintf("guest=%s,process=vm-%s", c.Name, c.Name), "-machine", machine,
		"-cpu", cpu, "-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", c.CPUs, c.CPUs), "-m", strconv.Itoa(c.Memory),
		"-nodefaults", "-no-user-config", "-device", "VGA", "-device", "qemu-xhci", "-device", "usb-tablet"}
	cmd = append(cmd, diskArgs...)
	cmd = append(cmd, "-qmp", "unix:"+filepath.Join(sockdir, "qmp.sock")+",server=on,wait=off",
		"-vnc", "unix:"+filepath.Join(sockdir, "vnc.sock"), "-pidfile", filepath.Join(sockdir, "qemu.pid"))
	cmd = append(cmd, drop...)
	cmd = append(cmd, "-sandbox", "on,obsolete=deny,spawn=deny,resourcecontrol=deny")
	cmd = append(cmd, netArgs...)
	if windows {
		cmd = append(cmd, "-rtc", "base=localtime")
		if kvm {
			cmd = append(cmd, "-global", "kvm-pit.lost_tick_policy=discard")
		}
	}
	if c.TPM {
		cmd = append(cmd, "-chardev", "socket,id=chrtpm,path="+filepath.Join(sockdir, "tpm", "swtpm.sock"),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm", "-device", "tpm-tis,tpmdev=tpm0")
	}
	if c.Firmware == "uefi" {
		code, vars := OVMF()
		if secure {
			code, vars = OVMFSecboot()
		}
		if code == "" {
			if secure {
				return nil, false, errors.New("Secure Boot firmware is missing; reinstall ovmf.")
			}
			return nil, false, errors.New("UEFI firmware (ovmf) is missing.")
		}
		if secure {
			cmd = append(cmd, "-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		if vars != "" {
			cmd = append(cmd, "-drive", "if=pflash,format=raw,readonly=on,file="+code)
		}
		cmd = append(cmd, "-drive", "if=pflash,format=raw,file="+filepath.Join(dir, "efivars.fd"))
	}
	iso, err := m.ISOPath(c.ISO)
	if err != nil {
		return nil, false, err
	}
	if iso != "" {
		cmd = append(cmd, "-drive", "file="+iso+",media=cdrom,readonly=on,if=none,id=cd0",
			"-device", "ide-cd,drive=cd0,bus=ide.2,bootindex=0", "-boot", "menu=on")
	}
	return cmd, kvm, nil
}

func lookupVMUser() (int, int, error) {
	u, err := user.Lookup(VMUser)
	if err != nil {
		return 0, 0, errors.New("the valvm account is missing; re-run the installer with vm")
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return uid, gid, nil
}

// startTPM runs a per-VM software TPM 2.0 as valvm; state stays in the VM folder.
func (m *Manager) startTPM(dir, sockdir string) (*exec.Cmd, error) {
	if !isFile(SWTPM) {
		return nil, errors.New("swtpm is not installed. Re-run the installer with the vm component.")
	}
	uid, gid, err := lookupVMUser()
	if err != nil {
		return nil, err
	}
	// swtpm drops to valvm: let it pass through (not list) the root folders above its own.
	for _, p := range []string{filepath.Dir(dir), dir, filepath.Dir(sockdir), sockdir} {
		if err := m.trusted(p); err != nil {
			return nil, err
		}
		os.Chmod(p, 0o711)
	}
	state, sock := filepath.Join(dir, "tpm"), filepath.Join(sockdir, "tpm")
	for _, p := range []string{state, sock} {
		os.Mkdir(p, 0o700)
		os.Chown(p, uid, gid)
	}
	cmd := exec.Command(SWTPM, "socket", "--tpm2", "--tpmstate", "dir="+state+",mode=0600",
		"--ctrl", "type=unixio,path="+filepath.Join(sock, "swtpm.sock")+",mode=0600",
		"--log", "file="+filepath.Join(sock, "swtpm.log")+",level=1", "--terminate", "--runas", VMUser)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(filepath.Join(sock, "swtpm.sock")); err == nil {
			return cmd, nil
		}
		select {
		case <-exited:
			return nil, errors.New("The virtual TPM (swtpm) did not start.")
		case <-time.After(100 * time.Millisecond):
		}
	}
	cmd.Process.Kill()
	return nil, errors.New("The virtual TPM (swtpm) did not start.")
}

func (m *Manager) Running(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.procs[name]
	return ok
}

func (m *Manager) Start(name string) error {
	m.mu.Lock()
	if m.stop {
		m.mu.Unlock()
		return errors.New("The server is shutting down.")
	}
	if _, ok := m.procs[name]; ok {
		m.mu.Unlock()
		return errors.New("Already running")
	}
	c, dir, err := m.Load(name)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if need := int64(c.Memory)*mib + 256*mib; meminfo()["MemAvailable"] < need {
		m.mu.Unlock()
		return fmt.Errorf("Not enough free RAM for %d MiB plus the host's 256 MiB reserve. Stop another VM or lower its memory.", c.Memory)
	}
	sockdir := m.sockdir(name)
	os.RemoveAll(sockdir)
	if err := os.MkdirAll(sockdir, 0o700); err != nil {
		m.mu.Unlock()
		return err
	}
	netArgs, netDown, err := m.netUp(c, sockdir)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	var tpm *exec.Cmd
	if c.TPM {
		if tpm, err = m.startTPM(dir, sockdir); err != nil {
			netDown()
			m.mu.Unlock()
			return err
		}
	}
	cleanup := func() {
		if tpm != nil && tpm.Process != nil {
			tpm.Process.Signal(syscall.SIGTERM)
		}
		netDown()
	}
	args, kvm, err := m.Command(c, dir, sockdir, netArgs)
	if err != nil {
		cleanup()
		m.mu.Unlock()
		return err
	}
	logf, _ := os.OpenFile(filepath.Join(sockdir, "qemu.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Env = sockdir, []string{"PATH=/usr/bin:/bin"}
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		cleanup()
		m.mu.Unlock()
		return err
	}
	r := &running{cmd: cmd, started: time.Now(), cleanup: cleanup, kvm: kvm, cfg: c, cpu: [3]float64{-1, 0, -1}, done: make(chan struct{})}
	m.procs[name] = r
	delete(m.errs, name)
	m.mu.Unlock()
	go func() {
		err := cmd.Wait()
		logf.Close()
		m.reap(name, r)
		m.mu.Lock()
		if err != nil && !m.stop && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			m.errs[name] = fmt.Sprintf("Exited with code %d. %s", cmd.ProcessState.ExitCode(), logTail(filepath.Join(sockdir, "qemu.log"), 2))
		}
		m.mu.Unlock()
		close(r.done)
		log.Printf("VM stopped: %s", name)
	}()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(sockdir, "qmp.sock")); err == nil {
			log.Printf("Started VM %s (%s)", name, map[bool]string{true: "kvm", false: "tcg"}[kvm])
			return nil
		}
		select {
		case <-r.done:
			return errors.New("QEMU stopped: " + logTail(filepath.Join(sockdir, "qemu.log"), 3))
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

func logTail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "no output"
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if out := strings.Join(lines, " "); out != "" {
		return out
	}
	return "no output"
}

// reap undoes host networking, then forgets the VM.
func (m *Manager) reap(name string, r *running) {
	m.mu.Lock()
	if r.reaping {
		m.mu.Unlock()
		return
	}
	r.reaping = true
	m.mu.Unlock()
	r.cleanup()
	m.mu.Lock()
	if m.procs[name] == r {
		delete(m.procs, name)
	}
	m.mu.Unlock()
}

func (m *Manager) Shutdown(name string, force bool) error {
	m.mu.Lock()
	r, ok := m.procs[name]
	m.mu.Unlock()
	if !ok {
		return errors.New("Not running")
	}
	if !force {
		_, err := m.QMP(name, "system_powerdown", 5*time.Second)
		return err
	}
	r.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		r.cmd.Process.Kill()
		<-r.done
	}
	return nil
}

func (m *Manager) Reset(name string) error {
	if !m.Running(name) {
		return errors.New("Not running")
	}
	_, err := m.QMP(name, "system_reset", 5*time.Second)
	return err
}

func (m *Manager) Create(in Input) error {
	c, err := m.Validate(in, nil)
	if err != nil {
		return err
	}
	m.mu.Lock()
	for _, f := range m.dirs() {
		if filepath.Base(f.path) == c.Name {
			m.mu.Unlock()
			return errors.New("A VM with this name already exists.")
		}
	}
	base, err := m.StoreRoot(c.Storage)
	if err == nil {
		if err = os.Mkdir(base, 0o700); os.IsExist(err) {
			err = nil
		}
	}
	dir := filepath.Join(base, c.Name)
	if err == nil {
		err = os.Mkdir(dir, 0o700)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	fail := func(e error) error { os.RemoveAll(dir); return e }
	if _, err := run(QEMUImg, "create", "-q", "-f", "qcow2", filepath.Join(dir, "disk.qcow2"), strconv.Itoa(c.DiskGB)+"G"); err != nil {
		return fail(err)
	}
	if c.Firmware == "uefi" {
		code, vars := OVMF()
		if c.SecureBoot {
			code, vars = OVMFSecboot()
		}
		src := vars
		if src == "" {
			src = code
		}
		if err := copyFile(src, filepath.Join(dir, "efivars.fd")); err != nil {
			return fail(err)
		}
	}
	if err := save(c, dir); err != nil {
		return fail(err)
	}
	log.Printf("Created VM %s on %s", c.Name, c.Storage)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func (m *Manager) Edit(name string, in Input) error {
	if m.Running(name) {
		return errors.New("Shut the VM down before changing it.")
	}
	c, dir, err := m.Load(name)
	if err != nil {
		return err
	}
	in.Name, in.Storage = "", ""
	nc, err := m.Validate(in, c)
	if err != nil {
		return err
	}
	return save(nc, dir)
}

func (m *Manager) Delete(name, confirm string) error {
	if confirm != name {
		return errors.New("Type the VM name to confirm deletion.")
	}
	if m.Running(name) {
		return errors.New("Shut the VM down before deleting it.")
	}
	_, dir, err := m.Load(name)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.errs, name)
	m.mu.Unlock()
	log.Printf("Deleted VM %s", name)
	return nil
}

func (m *Manager) DeleteISO(id string) error {
	p, err := m.ISOPath(id)
	if err != nil {
		return err
	}
	var users []string
	for _, v := range m.List() {
		if v.ISO == id {
			users = append(users, v.Name)
		}
	}
	if len(users) > 0 {
		return errors.New("Detach the ISO first (Edit → Boot ISO: None) from: " + strings.Join(users, ", "))
	}
	return os.Remove(p)
}

// UploadISO streams an ISO into the chosen storage.
func (m *Manager) UploadISO(kind, name string, length int64, body io.Reader) error {
	dir, err := m.ISOPrecheck(kind, name, length)
	if err != nil {
		return err
	}
	os.Mkdir(filepath.Dir(dir), 0o700)
	os.Mkdir(dir, 0o700)
	if err := m.trusted(dir); err != nil {
		return err
	}
	final, tmp := filepath.Join(dir, name), filepath.Join(dir, name+".part")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(body, length))
	if err == nil && n != length {
		err = errors.New("Upload interrupted")
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	log.Printf("ISO uploaded: %s:%s (%d bytes)", kind, name, length)
	return nil
}

// ------------------------------------------------------------- listing ---

type VM struct {
	Name       string   `json:"name"`
	Storage    string   `json:"storage"`
	State      string   `json:"state"`
	CPUs       int      `json:"cpus"`
	Memory     int      `json:"memory"`
	DiskGB     int      `json:"disk_gb"`
	DiskUsed   *int64   `json:"disk_used"`
	Firmware   string   `json:"firmware"`
	ISO        string   `json:"iso"`
	OS         string   `json:"os"`
	SecureBoot bool     `json:"secure_boot"`
	TPM        bool     `json:"tpm"`
	Autostart  bool     `json:"autostart"`
	Network    Network  `json:"network"`
	Error      string   `json:"error"`
	Started    *float64 `json:"started,omitempty"`
	Accel      string   `json:"accel,omitempty"`
	CPU        *float64 `json:"cpu"`
	RSS        *int64   `json:"rss"`
}

var clkTck = 100.0 // Linux USER_HZ on x86-64 and arm64

func (m *Manager) usage(r *running) (*float64, *int64) {
	pid := r.cmd.Process.Pid
	stat, err1 := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	status, err2 := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	_, after, ok := strings.Cut(string(stat), ")")
	f := strings.Fields(after)
	if !ok || len(f) < 13 {
		return nil, nil
	}
	ut, _ := strconv.ParseFloat(f[11], 64)
	st, _ := strconv.ParseFloat(f[12], 64)
	ticks := ut + st
	var rss *int64
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			if fs := strings.Fields(line); len(fs) >= 2 {
				n, _ := strconv.ParseInt(fs[1], 10, 64)
				n *= 1024
				rss = &n
			}
		}
	}
	now := float64(time.Now().UnixNano()) / 1e9
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.cpu[0] < 0 {
		r.cpu = [3]float64{now, ticks, -1}
	} else if now-r.cpu[0] >= 2 {
		v := (ticks - r.cpu[1]) / clkTck / (now - r.cpu[0]) / float64(r.cfg.CPUs) * 100
		v = min(100, float64(int(v*10+0.5))/10)
		r.cpu = [3]float64{now, ticks, v}
	}
	if r.cpu[2] < 0 {
		return nil, rss
	}
	v := r.cpu[2]
	return &v, rss
}

func (m *Manager) List() []VM {
	out := []VM{}
	for _, f := range m.dirs() {
		c, err := readConfig(f.path)
		if err != nil {
			continue
		}
		name := filepath.Base(f.path)
		m.mu.Lock()
		r := m.procs[name]
		errMsg := m.errs[name]
		m.mu.Unlock()
		v := VM{Name: name, Storage: f.kind, State: "stopped", CPUs: c.CPUs, Memory: c.Memory, DiskGB: c.DiskGB, Firmware: c.Firmware,
			ISO: c.ISO, OS: c.OS, SecureBoot: c.SecureBoot, TPM: c.TPM, Autostart: c.Autostart, Network: c.Network, Error: errMsg}
		var st syscall.Stat_t
		if syscall.Stat(filepath.Join(f.path, "disk.qcow2"), &st) == nil {
			used := st.Blocks * 512
			v.DiskUsed = &used
		}
		if r != nil {
			started := float64(r.started.UnixNano()) / 1e9
			v.State, v.Started = "running", &started
			v.Accel = map[bool]string{true: "kvm", false: "tcg"}[r.kvm]
			v.CPU, v.RSS = m.usage(r)
			if raw, err := m.QMP(name, "query-status", time.Second); err == nil {
				var s struct {
					Status string `json:"status"`
				}
				if json.Unmarshal(raw, &s) == nil && s.Status != "" {
					v.State = s.Status
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (m *Manager) Autostart() {
	for _, f := range m.dirs() {
		if f.kind == "ram" {
			continue
		}
		c, err := readConfig(f.path)
		if err != nil || !c.Autostart {
			continue
		}
		name := filepath.Base(f.path)
		if err := m.Start(name); err != nil {
			m.mu.Lock()
			m.errs[name] = "Autostart failed: " + err.Error()
			m.mu.Unlock()
			log.Printf("Autostart of %s failed: %v", name, err)
		}
	}
}

// StopAll asks every guest to power off, then forces it after 60 seconds.
func (m *Manager) StopAll() {
	m.mu.Lock()
	m.stop = true
	list := map[string]*running{}
	for n, r := range m.procs {
		list[n] = r
	}
	m.mu.Unlock()
	for n := range list {
		m.QMP(n, "system_powerdown", 3*time.Second)
	}
	deadline := time.After(60 * time.Second)
	for n, r := range list {
		select {
		case <-r.done:
		case <-deadline:
			log.Printf("Forcing VM %s off", n)
			m.Shutdown(n, true)
		}
	}
}

// Console connects to a running VM's VNC socket (the caller relays the stream).
func (m *Manager) Console(name string) (net.Conn, error) {
	if !m.Running(name) {
		return nil, errors.New("Start the VM first.")
	}
	return net.DialTimeout("unix", filepath.Join(m.sockdir(name), "vnc.sock"), 3*time.Second)
}
