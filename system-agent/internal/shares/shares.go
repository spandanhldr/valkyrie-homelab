// Package shares manages SMB file shares (Samba) for the LAN.
//
// The list of shares is kept in State (JSON); smb.conf is generated from it in full and
// checked with testparm before it replaces the running one. Share users are Linux
// accounts in the "valshare" group without a shell or home folder; their Samba
// passwords are set with smbpasswd (on stdin). Every share accesses files as the
// administrator account (force user), so files created over the network belong to the
// administrator; who may connect, and whether read-only or read-write, is set per share.
// Shares may only point at folders under /mnt (data disks) or the administrator's home.
package shares

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"valkyrie.local/system-agent/internal/lan"
)

const Group = "valshare"

// Share is one SMB share. Access maps a share user to "rw" or "ro".
type Share struct {
	Name    string            `json:"name"`
	Path    string            `json:"path"`
	Comment string            `json:"comment"`
	Access  map[string]string `json:"access"`
	Guest   bool              `json:"guest"`  // anyone on the LAN may read, without a password
	Hidden  bool              `json:"hidden"` // not listed when browsing the server
}

type User struct {
	Name   string   `json:"name"`
	Shares []string `json:"shares"`
}

type Session struct {
	User     string `json:"user"`
	Machine  string `json:"machine"`
	Protocol string `json:"protocol"`
	Share    string `json:"share,omitempty"`
}

type Status struct {
	Installed bool           `json:"installed"`
	Running   bool           `json:"running"`
	Shares    []Share        `json:"shares"`
	Users     []User         `json:"users"`
	Sessions  []Session      `json:"sessions"`
	Clients   map[string]int `json:"clients"` // share name -> connected clients
	OpenFiles int            `json:"open_files"`
	Host      string         `json:"host"`
	Allowed   string         `json:"allowed"` // networks that may connect
	Roots     []string       `json:"roots"`   // [0]: the disks folder (/mnt, only below it); then the administrator's home
	Error     string         `json:"error,omitempty"`
}

// Refused is an error meant for the user (HTTP 409).
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }
func refuse(format string, a ...any) error {
	return &Refused{fmt.Sprintf(format, a...)}
}

type Manager struct {
	Admin     string
	StateFile string                      // /etc/valkyrie-shares/shares.json
	Conf      string                      // /etc/samba/smb.conf
	GroupFile string                      // /etc/group
	LAN       func() (*lan.Uplink, error) // live LAN address (overridable in tests)
	Roots     []string
	Run       func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
	LookPath  func(string) (string, error)
	Lbu       func(context.Context) error // set by the agent: one lbu commit at a time

	mu           sync.Mutex
	networkDirty bool
}

func New(admin string) *Manager {
	home := "/home/" + admin
	if u, err := user.Lookup(admin); err == nil && u.HomeDir != "" {
		home = u.HomeDir
	}
	return &Manager{Admin: admin, StateFile: "/etc/valkyrie-shares/shares.json", Conf: "/etc/samba/smb.conf",
		GroupFile: "/etc/group", LAN: lan.DetectLAN, Roots: []string{"/mnt", home},
		Run: run, LookPath: exec.LookPath}
}

func run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return out.Bytes(), fmt.Errorf("%s: %v %s", name, err, msg)
	}
	return out.Bytes(), nil
}

var (
	shareRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,31}$`)
	userRE   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	reserved = map[string]bool{"global": true, "homes": true, "printers": true, "print$": true, "ipc$": true}
)

// ValidPassword: Samba passwords travel on stdin, one per line.
func ValidPassword(p string) bool {
	return len(p) >= 8 && len(p) <= 128 && !strings.ContainsAny(p, "\x00\r\n")
}

func (m *Manager) Installed() bool {
	_, err := m.LookPath("smbd")
	return err == nil
}

func (m *Manager) load() ([]Share, error) {
	data, err := os.ReadFile(m.StateFile)
	if errors.Is(err, os.ErrNotExist) {
		return []Share{}, nil
	}
	if err != nil {
		return nil, err
	}
	var st struct {
		Shares []Share `json:"shares"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if st.Shares == nil {
		st.Shares = []Share{}
	}
	return st.Shares, nil
}

func (m *Manager) save(list []Share) error {
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	data, _ := json.MarshalIndent(map[string]any{"shares": list}, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.StateFile), 0o755); err != nil {
		return err
	}
	return atomic(m.StateFile, append(data, '\n'), 0o644)
}

func atomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Users lists the share users (members of the valshare group).
func (m *Manager) Users() []string {
	data, err := os.ReadFile(m.GroupFile)
	if err != nil {
		return []string{}
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 4 && f[0] == Group {
			out := []string{}
			for _, u := range strings.Split(f[3], ",") {
				if u = strings.TrimSpace(u); userRE.MatchString(u) {
					out = append(out, u)
				}
			}
			sort.Strings(out)
			return out
		}
	}
	return []string{}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// CheckPath returns the cleaned path if it is an existing folder under an allowed root,
// with no symbolic link anywhere in it.
func (m *Manager) CheckPath(p string) (string, error) {
	if !filepath.IsAbs(p) || strings.ContainsAny(p, "\x00\r\n%\\\"") {
		return "", refuse("Choose a folder by its full path, for example /mnt/ssd/media.")
	}
	clean := filepath.Clean(p)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", refuse("Folder %s does not exist.", clean)
	}
	if real != clean {
		return "", refuse("%s goes through a symbolic link; share the real folder %s instead.", clean, real)
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return "", refuse("%s is not a folder.", clean)
	}
	for i, root := range m.Roots {
		root = filepath.Clean(root)
		if clean == root && i == 0 {
			continue // the disks folder itself (/mnt) holds every disk: share a disk or a folder on one
		}
		if clean == root || strings.HasPrefix(clean, root+"/") {
			return clean, nil
		}
	}
	return "", refuse("Shares can only be folders on a data disk (/mnt/…) or in your home folder (%s).", m.Roots[len(m.Roots)-1])
}

func (m *Manager) validate(s *Share, list []Share, old string) error {
	s.Name = strings.TrimSpace(s.Name)
	if !shareRE.MatchString(s.Name) || reserved[strings.ToLower(s.Name)] {
		return refuse("Share names use 1-32 letters, digits, spaces, '.', '-' or '_', and start with a letter or digit.")
	}
	for _, x := range list {
		if strings.EqualFold(x.Name, s.Name) && !strings.EqualFold(x.Name, old) {
			return refuse("A share named %s already exists.", x.Name)
		}
	}
	p, err := m.CheckPath(s.Path)
	if err != nil {
		return err
	}
	s.Path = p
	s.Comment = strings.TrimSpace(s.Comment)
	if len(s.Comment) > 100 || strings.ContainsAny(s.Comment, "\x00\r\n%\\") {
		return refuse("The description may have up to 100 characters, without '%%' or '\\'.")
	}
	users := m.Users()
	if s.Access == nil {
		s.Access = map[string]string{}
	}
	for u, mode := range s.Access {
		if !contains(users, u) {
			return refuse("%s is not a share user.", u)
		}
		if mode != "rw" && mode != "ro" {
			return refuse("Access for %s must be read-only or read-write.", u)
		}
	}
	if len(s.Access) == 0 && !s.Guest {
		return refuse("Give at least one share user access, or allow guests to read.")
	}
	return nil
}

// allowed returns the active LAN networks: the IPv4 subnet and the IPv6 networks on the
// same interface (link-local fe80::/10 and the router's prefixes), or an IPv6-only LAN.
// Without a LAN, only the server itself is allowed, rather than opening the share to
// every private address range.
func (m *Manager) allowed() string {
	detect := m.LAN
	if detect == nil {
		detect = lan.DetectLAN
	}
	up, err := detect()
	if err != nil || up == nil {
		return ""
	}
	var nets []string
	if up.Net != nil {
		nets = append(nets, up.Net.String())
	}
	for _, n := range up.Nets6 {
		nets = append(nets, n.String())
	}
	return strings.Join(nets, " ")
}

// denyAll: every address not allowed, IPv4 and IPv6. With "0.0.0.0/0" alone Samba lets in
// any IPv6 client (an address in neither list is allowed).
const denyAll = "0.0.0.0/0 ::/0"

func (m *Manager) allowedHosts() string {
	if nets := m.allowed(); nets != "" {
		return nets + " 127.0.0.1 ::1"
	}
	return "127.0.0.1 ::1"
}

// RefreshNetwork adjusts only a Valkyrie-managed Samba configuration. Do not
// save every DHCP renewal to USB, start a stopped service, or touch share data.
func (m *Manager) RefreshNetwork(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := os.ReadFile(m.Conf)
	if err != nil || !bytes.HasPrefix(old, []byte("# Managed by the Valkyrie system agent")) {
		return nil
	}
	// Change only the host ACL, preserving every share and other setting.
	rule := regexp.MustCompile(`(?m)^   hosts allow = .*$`)
	if !rule.Match(old) {
		return errors.New("Managed Samba configuration has no hosts allow line")
	}
	next := rule.ReplaceAll(old, []byte("   hosts allow = "+m.allowedHosts()))
	// Configurations written before IPv6 support denied only IPv4.
	next = regexp.MustCompile(`(?m)^   hosts deny = .*$`).ReplaceAll(next, []byte("   hosts deny = "+denyAll))
	if !bytes.Equal(old, next) {
		tmp := m.Conf + ".valkyrie-network"
		if err := os.WriteFile(tmp, next, 0o644); err != nil {
			return err
		}
		defer os.Remove(tmp)
		if _, err := m.Run(ctx, nil, "testparm", "-s", "--suppress-prompt", tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, m.Conf); err != nil {
			return err
		}
		m.networkDirty = true
	}
	if m.networkDirty {
		if _, err := m.Run(ctx, nil, "rc-service", "samba", "status"); err == nil {
			if _, err := m.Run(ctx, nil, "smbcontrol", "smbd", "reload-config"); err != nil {
				return err
			}
		}
		m.networkDirty = false
	}
	return nil
}

func (m *Manager) WatchNetwork(ctx context.Context, blocked func() bool) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if !blocked() {
			if err := m.RefreshNetwork(ctx); err != nil {
				log.Printf("SMB LAN update: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) adminGroup() string {
	if u, err := user.Lookup(m.Admin); err == nil {
		if g, err := user.LookupGroupId(u.Gid); err == nil {
			return g.Name
		}
	}
	return m.Admin
}

// Render produces the complete smb.conf.
func (m *Manager) Render(list []Share) string {
	var b strings.Builder
	guest := false
	for _, s := range list {
		guest = guest || s.Guest
	}
	fmt.Fprintf(&b, `# Managed by the Valkyrie system agent from %s.
# Changes made here are replaced: use the Shares page of the dashboard.
[global]
   server string = Valkyrie
   workgroup = WORKGROUP
   server role = standalone server
   security = user
   passdb backend = tdbsam
   disable netbios = yes
   smb ports = 445
   server min protocol = SMB2_10
   hosts allow = %s
   hosts deny = %s
   map to guest = %s
   guest account = nobody
   restrict anonymous = %s
   access based share enum = yes
   follow symlinks = no
   wide links = no
   unix extensions = no
   load printers = no
   printing = bsd
   printcap name = /dev/null
   disable spoolss = yes
   usershare max shares = 0
   log file = /var/log/samba/log.%%m
   max log size = 200
`, m.StateFile, m.allowedHosts(), denyAll, map[bool]string{true: "Bad User", false: "Never"}[guest], map[bool]string{true: "0", false: "2"}[guest])
	for _, s := range list {
		var rw, ro []string
		for u, mode := range s.Access {
			if mode == "rw" {
				rw = append(rw, u)
			} else {
				ro = append(ro, u)
			}
		}
		sort.Strings(rw)
		sort.Strings(ro)
		fmt.Fprintf(&b, "\n[%s]\n   path = %s\n", s.Name, s.Path)
		if s.Comment != "" {
			fmt.Fprintf(&b, "   comment = %s\n", s.Comment)
		}
		fmt.Fprintf(&b, "   browseable = %s\n   force user = %s\n   force group = %s\n   create mask = 0664\n   directory mask = 0775\n   read only = yes\n",
			map[bool]string{true: "no", false: "yes"}[s.Hidden], m.Admin, m.adminGroup())
		if s.Guest {
			b.WriteString("   guest ok = yes\n")
		} else {
			fmt.Fprintf(&b, "   guest ok = no\n   valid users = %s\n", strings.Join(append(append([]string{}, rw...), ro...), " "))
		}
		if len(rw) > 0 {
			fmt.Fprintf(&b, "   write list = %s\n", strings.Join(rw, " "))
		}
	}
	return b.String()
}

// apply writes and checks smb.conf, then reloads or starts/stops Samba and saves to the boot USB.
func (m *Manager) apply(ctx context.Context, list []Share) error {
	conf := m.Render(list)
	if err := os.MkdirAll(filepath.Dir(m.Conf), 0o755); err != nil {
		return err
	}
	tmp := m.Conf + ".valkyrie-new"
	if err := os.WriteFile(tmp, []byte(conf), 0o644); err != nil {
		return err
	}
	if _, err := m.Run(ctx, nil, "testparm", "-s", "--suppress-prompt", tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("the generated Samba configuration was refused (%v); nothing changed", err)
	}
	// Keep a copy of a configuration that Valkyrie did not write.
	if old, err := os.ReadFile(m.Conf); err == nil && !bytes.HasPrefix(old, []byte("# Managed by the Valkyrie system agent")) {
		if _, err := os.Stat(m.Conf + ".before-valkyrie"); errors.Is(err, os.ErrNotExist) {
			os.WriteFile(m.Conf+".before-valkyrie", old, 0o644)
		}
	}
	if err := os.Rename(tmp, m.Conf); err != nil {
		return err
	}
	if err := m.save(list); err != nil {
		return err
	}
	if len(list) > 0 {
		m.Run(ctx, nil, "rc-update", "add", "samba", "default")
		if _, err := m.Run(ctx, nil, "rc-service", "samba", "status"); err != nil {
			if _, err := m.Run(ctx, nil, "rc-service", "samba", "start"); err != nil {
				return fmt.Errorf("Samba did not start: %v", err)
			}
		} else {
			m.Run(ctx, nil, "smbcontrol", "smbd", "reload-config")
		}
	} else {
		m.Run(ctx, nil, "rc-service", "samba", "stop")
		m.Run(ctx, nil, "rc-update", "del", "samba", "default")
	}
	return m.persist(ctx)
}

func (m *Manager) persist(ctx context.Context) error {
	if _, err := m.LookPath("lbu"); err != nil {
		return nil
	}
	if m.Lbu != nil { // the agent's shared, serialized lbu commit
		if err := m.Lbu(ctx); err != nil {
			return fmt.Errorf("saved, but lbu commit failed (run doas lbu commit): %v", err)
		}
		return nil
	}
	if _, err := m.Run(ctx, nil, "lbu", "commit"); err != nil {
		return fmt.Errorf("saved, but lbu commit failed (run doas lbu commit): %v", err)
	}
	return nil
}

func (m *Manager) needInstalled() error {
	if !m.Installed() {
		return refuse("File sharing is not installed. Run the installer over SSH and tick the shares component.")
	}
	return nil
}

// SaveShare adds a share, or replaces the share named old.
func (m *Manager) SaveShare(ctx context.Context, s Share, old string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.needInstalled(); err != nil {
		return err
	}
	list, err := m.load()
	if err != nil {
		return err
	}
	if old != "" {
		found := false
		for _, x := range list {
			found = found || strings.EqualFold(x.Name, old)
		}
		if !found {
			return refuse("Share %s no longer exists.", old)
		}
	}
	if err := m.validate(&s, list, old); err != nil {
		return err
	}
	out := []Share{}
	for _, x := range list {
		if old == "" || !strings.EqualFold(x.Name, old) {
			out = append(out, x)
		}
	}
	return m.apply(ctx, append(out, s))
}

func (m *Manager) DeleteShare(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.load()
	if err != nil {
		return err
	}
	out := []Share{}
	for _, x := range list {
		if !strings.EqualFold(x.Name, name) {
			out = append(out, x)
		}
	}
	if len(out) == len(list) {
		return refuse("Share %s no longer exists.", name)
	}
	return m.apply(ctx, out)
}

func (m *Manager) checkNewUser(name string) error {
	if !userRE.MatchString(name) || name == "root" || name == m.Admin || name == "nobody" {
		return refuse("User names use 1-32 lowercase letters, digits, '-' or '_', start with a letter, and cannot be root, nobody or the administrator.")
	}
	if _, err := user.Lookup(name); err == nil {
		return refuse("%s is already an account on this server. Choose another name for the share user.", name)
	}
	return nil
}

func (m *Manager) smbPassword(ctx context.Context, name, secret string, add bool) error {
	args := []string{"-s", name}
	if add {
		args = []string{"-a", "-s", name}
	}
	in := []byte(secret + "\n" + secret + "\n")
	defer clear(in)
	_, err := m.Run(ctx, in, "smbpasswd", args...)
	return err
}

// CreateUser adds a share user: a Linux account without shell or home, and its Samba password.
func (m *Manager) CreateUser(ctx context.Context, name, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.needInstalled(); err != nil {
		return err
	}
	if err := m.checkNewUser(name); err != nil {
		return err
	}
	if !ValidPassword(secret) {
		return refuse("The share password needs 8-128 characters (no line breaks).")
	}
	// BusyBox: the account (no password, shell or home), then membership of valshare,
	// which is how share users are recognised (/etc/group).
	if _, err := m.Run(ctx, nil, "adduser", "-D", "-H", "-h", "/var/empty", "-s", "/sbin/nologin",
		"-g", "Valkyrie share user", name); err != nil {
		return err
	}
	undo := func() { m.Run(ctx, nil, "deluser", name); m.Run(ctx, nil, "delgroup", name) }
	if _, err := m.Run(ctx, nil, "addgroup", name, Group); err != nil {
		undo()
		return err
	}
	if err := m.smbPassword(ctx, name, secret, true); err != nil {
		undo()
		return err
	}
	return m.persist(ctx)
}

func (m *Manager) isShareUser(name string) error {
	if !userRE.MatchString(name) || !contains(m.Users(), name) {
		return refuse("%s is not a share user.", name)
	}
	return nil
}

func (m *Manager) SetPassword(ctx context.Context, name, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.isShareUser(name); err != nil {
		return err
	}
	if !ValidPassword(secret) {
		return refuse("The share password needs 8-128 characters (no line breaks).")
	}
	if err := m.smbPassword(ctx, name, secret, false); err != nil {
		return err
	}
	return m.persist(ctx)
}

// DeleteUser removes the user from every share, from Samba and from the system.
func (m *Manager) DeleteUser(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.isShareUser(name); err != nil {
		return err
	}
	list, err := m.load()
	if err != nil {
		return err
	}
	for _, s := range list {
		if _, ok := s.Access[name]; ok && len(s.Access) == 1 && !s.Guest {
			return refuse("%s is the only user of share %s. Give someone else access or delete the share first.", name, s.Name)
		}
	}
	changed := false
	for i := range list {
		if _, ok := list[i].Access[name]; ok {
			delete(list[i].Access, name)
			changed = true
		}
	}
	if changed && m.Installed() {
		if err := m.apply(ctx, list); err != nil {
			return err
		}
	}
	if m.Installed() {
		m.Run(ctx, nil, "smbpasswd", "-x", name)
	}
	if _, err := m.Run(ctx, nil, "deluser", name); err != nil {
		return err
	}
	m.Run(ctx, nil, "delgroup", name) // its own group, if BusyBox left it
	return m.persist(ctx)
}

// Status returns the shares, users and current connections.
func (m *Manager) Status(ctx context.Context) Status {
	m.mu.Lock()
	list, err := m.load()
	m.mu.Unlock()
	host, _ := os.Hostname()
	st := Status{Installed: m.Installed(), Shares: list, Sessions: []Session{}, Clients: map[string]int{},
		Host: strings.ToLower(strings.Split(host, ".")[0]) + ".local", Allowed: m.allowed(), Roots: m.Roots}
	if err != nil {
		st.Error = "The share list could not be read: " + err.Error()
		st.Shares = []Share{}
	}
	for _, u := range m.Users() {
		user := User{Name: u, Shares: []string{}}
		for _, s := range st.Shares {
			if _, ok := s.Access[u]; ok {
				user.Shares = append(user.Shares, s.Name)
			}
		}
		st.Users = append(st.Users, user)
	}
	if st.Users == nil {
		st.Users = []User{}
	}
	if !st.Installed {
		return st
	}
	if _, err := m.Run(ctx, nil, "rc-service", "samba", "status"); err == nil {
		st.Running = true
	}
	if st.Running {
		if out, err := m.Run(ctx, nil, "smbstatus", "--json"); err == nil {
			parseStatus(out, &st)
		}
	}
	return st
}

// parseStatus reads `smbstatus --json` (Samba 4.16 and newer).
func parseStatus(out []byte, st *Status) {
	var raw struct {
		Sessions map[string]struct {
			Username      string `json:"username"`
			RemoteMachine string `json:"remote_machine"`
			Hostname      string `json:"hostname"`
			Dialect       string `json:"session_dialect"`
		} `json:"sessions"`
		Tcons map[string]struct {
			Service string `json:"service"`
			Machine string `json:"machine"`
			Session string `json:"session_id"`
		} `json:"tcons"`
		OpenFiles map[string]json.RawMessage `json:"open_files"`
	}
	if json.Unmarshal(out, &raw) != nil {
		return
	}
	for _, t := range raw.Tcons {
		if strings.EqualFold(t.Service, "IPC$") {
			continue
		}
		st.Clients[t.Service]++
		s := Session{Machine: t.Machine, Share: t.Service}
		if ses, ok := raw.Sessions[t.Session]; ok {
			s.User, s.Protocol = ses.Username, ses.Dialect
			if ses.RemoteMachine != "" {
				s.Machine = ses.RemoteMachine
			}
		}
		st.Sessions = append(st.Sessions, s)
	}
	sort.Slice(st.Sessions, func(i, j int) bool {
		return st.Sessions[i].Share+st.Sessions[i].User < st.Sessions[j].Share+st.Sessions[j].User
	})
	st.OpenFiles = len(raw.OpenFiles)
}
