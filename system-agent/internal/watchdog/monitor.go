// Package watchdog is Valkyrie's general monitor: it checks things (network endpoints,
// containers, VMs, services, disks, mounts, SMB shares, custom commands), keeps a week of
// history, and acts when they go down or come back: a notification, a webhook, restarting
// containers, projects, VMs or services, or keeping dependent apps stopped while a
// dependency is down (a guard). It runs inside the trusted local agent.
package watchdog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/docker"
	"valkyrie.local/system-agent/internal/vm"
)

const (
	MountRoot   = "/mnt/valkyrie-network"
	MaxMonitors = 64
	maxTargets  = 10
)

var (
	idRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
	hostRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
	shareRE   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 ._$-]{0,79}$`)
	serviceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	deviceRE  = regexp.MustCompile(`^(sd[a-z]{1,2}|nvme[0-9]+n[0-9]+|vd[a-z]{1,2}|hd[a-z]|mmcblk[0-9]+)$`)
	statusRE  = regexp.MustCompile(`^[1-5][0-9]{2}(-[1-5][0-9]{2})?(,[1-5][0-9]{2}(-[1-5][0-9]{2})?){0,9}$`)
)

// Kinds of checks, in the order the page offers them.
var Kinds = []string{"http", "tcp", "ping", "dns", "container", "vm", "service", "disk_space", "smart", "mount", "smb", "command"}

// Target is something a monitor acts on.
type Target struct {
	Kind    string `json:"kind"` // project, container, vm, service
	Name    string `json:"name"`
	Storage string `json:"storage,omitempty"` // project: where it is saved
}

func (t Target) Key() string { return t.Kind + ":" + t.Name + ":" + t.Storage }

func (t Target) Label() string {
	return map[string]string{"project": "Docker project", "container": "container", "vm": "VM", "service": "service"}[t.Kind] + " " + t.Name
}

// Check is what a monitor tests. Only the fields of its kind are used.
type Check struct {
	Kind string `json:"kind"`
	// Network
	Host     string `json:"host,omitempty"`     // tcp, ping, smb
	Port     int    `json:"port,omitempty"`     // tcp
	URL      string `json:"url,omitempty"`      // http
	Method   string `json:"method,omitempty"`   // http: GET (default) or HEAD
	Status   string `json:"status,omitempty"`   // http: accepted codes, "200-399" (default)
	Keyword  string `json:"keyword,omitempty"`  // http: the page must contain it
	MaxMS    int    `json:"max_ms,omitempty"`   // http, tcp, ping: slower counts as down (0 = no limit)
	Insecure bool   `json:"insecure,omitempty"` // http: accept any certificate
	Follow   bool   `json:"follow,omitempty"`   // http: follow redirects
	Record   string `json:"record,omitempty"`   // dns: A or AAAA (default: either)
	Server   string `json:"server,omitempty"`   // dns: ask this server instead of the system's
	Expect   string `json:"expect,omitempty"`   // dns: the answer must include this address
	// Valkyrie items
	Name    string `json:"name,omitempty"`    // dns (host name), container, vm, service
	Healthy bool   `json:"healthy,omitempty"` // container: its health check must pass too
	Path    string `json:"path,omitempty"`    // mount, disk_space
	FreePct int    `json:"free_pct,omitempty"`
	FreeGB  int    `json:"free_gb,omitempty"`
	Device  string `json:"device,omitempty"` // smart
	// SMB
	Share    string `json:"share,omitempty"`
	Username string `json:"username,omitempty"`
	Domain   string `json:"domain,omitempty"`
	Secret   string `json:"secret,omitempty"` // never returned by the API
	ReadOnly bool   `json:"read_only,omitempty"`
	UID      int    `json:"uid,omitempty"`
	GID      int    `json:"gid,omitempty"`
	Mount    bool   `json:"mount,omitempty"` // mount it at /mnt/valkyrie-network/<id>
	// Custom
	Command string `json:"command,omitempty"` // run as the administrator account; exit 0 = up
}

// Webhook sends down and up messages to a chat or push service.
type Webhook struct {
	Kind string `json:"kind"`          // "" (none), json, ntfy, discord, gotify
	URL  string `json:"url,omitempty"` // holds tokens: never returned by the API
}

// Monitor is one saved watchdog.
type Monitor struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Group        string   `json:"group,omitempty"`
	Enabled      bool     `json:"enabled"`
	Interval     int      `json:"interval"`      // seconds between checks
	Timeout      int      `json:"timeout"`       // seconds one check may take
	FailAfter    int      `json:"fail_after"`    // failed checks in a row before it is down
	RecoverAfter int      `json:"recover_after"` // good checks in a row before it is up again
	Check        Check    `json:"check"`
	Notify       bool     `json:"notify"` // dashboard bell
	Webhook      Webhook  `json:"webhook"`
	Guard        []Target `json:"guard"`         // kept stopped while down, started when up
	Restart      []Target `json:"restart"`       // restarted when it goes down
	RestartLimit int      `json:"restart_limit"` // restarts per hour before giving up
}

func safeText(s string, n int) bool { return len(s) <= n && !strings.ContainsAny(s, "\r\n\x00") }
func validHost(s string) bool       { return hostRE.MatchString(s) || net.ParseIP(s) != nil }

// Defaults fills in what an older page or the API left out.
func (m *Monitor) Defaults() {
	if m.Timeout == 0 {
		m.Timeout = max(1, min(10, m.Interval-1)) // always shorter than the interval
	}
	if m.FailAfter == 0 {
		m.FailAfter = 2
	}
	if m.RecoverAfter == 0 {
		m.RecoverAfter = 1
	}
	if m.RestartLimit == 0 {
		m.RestartLimit = 3
	}
	if m.Guard == nil {
		m.Guard = []Target{}
	}
	if m.Restart == nil {
		m.Restart = []Target{}
	}
	if m.Check.Kind == "http" {
		if m.Check.Method == "" {
			m.Check.Method = "GET"
		}
		if m.Check.Status == "" {
			m.Check.Status = "200-399"
		}
	}
}

func validTarget(t Target, guard bool) error {
	switch t.Kind {
	case "project":
		if !compose.ProjectRE.MatchString(t.Name) || t.Storage == "" || t.Storage == "ram" || !safeText(t.Storage, 80) {
			return errors.New("Choose a saved Docker project that is not kept in RAM.")
		}
	case "container":
		if !docker.ValidName(t.Name) || t.Storage != "" {
			return errors.New("Invalid container name.")
		}
	case "vm":
		if !vm.NameRE.MatchString(t.Name) || t.Storage != "" {
			return errors.New("Invalid VM name.")
		}
	case "service":
		if guard {
			return errors.New("Services can be restarted, not guarded: Alpine starts them at boot by itself.")
		}
		if !serviceRE.MatchString(t.Name) || t.Name == "valkyrie-agent" || t.Storage != "" {
			return errors.New("Choose a service other than valkyrie-agent.")
		}
	default:
		return errors.New("Unknown target type.")
	}
	return nil
}

// Validate checks a monitor completely; the secret and webhook URL must be filled in.
func (m Monitor) Validate() error {
	if !idRE.MatchString(m.ID) {
		return errors.New("Use an ID of lower-case letters, digits, _ or - (up to 48).")
	}
	if strings.TrimSpace(m.Name) == "" || !safeText(m.Name, 100) || !safeText(m.Group, 40) {
		return errors.New("Enter a name (up to 100 characters) and a group of up to 40.")
	}
	if m.Interval < 10 || m.Interval > 3600 {
		return errors.New("Check every 10 to 3600 seconds.")
	}
	if m.Timeout < 1 || m.Timeout > 60 || m.Timeout >= m.Interval {
		return errors.New("The timeout must be 1 to 60 seconds and shorter than the interval.")
	}
	if m.FailAfter < 1 || m.FailAfter > 20 || m.RecoverAfter < 1 || m.RecoverAfter > 20 {
		return errors.New("Down after and up after must be 1 to 20 checks.")
	}
	if m.RestartLimit < 1 || m.RestartLimit > 20 {
		return errors.New("Allow 1 to 20 restarts per hour.")
	}
	if len(m.Guard) > maxTargets || len(m.Restart) > maxTargets {
		return fmt.Errorf("At most %d targets each.", maxTargets)
	}
	seen := map[string]bool{}
	for _, t := range m.Guard {
		if err := validTarget(t, true); err != nil {
			return err
		}
		seen[t.Key()] = true
	}
	for _, t := range m.Restart {
		if err := validTarget(t, false); err != nil {
			return err
		}
		if seen[t.Key()] {
			return errors.New(t.Label() + " is both guarded and restarted: choose one.")
		}
		seen[t.Key()] = true
	}
	switch m.Webhook.Kind {
	case "":
		if m.Webhook.URL != "" {
			return errors.New("Choose the webhook's service.")
		}
	case "json", "ntfy", "discord", "gotify":
		u, err := url.Parse(m.Webhook.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(m.Webhook.URL) > 512 || !safeText(m.Webhook.URL, 512) {
			return errors.New("Enter the webhook as an http(s) URL without a user name or password in it.")
		}
	default:
		return errors.New("Unknown webhook service.")
	}
	return m.Check.validate()
}

func validPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && safeText(p, 512)
}

func (c Check) validate() error {
	maxMS := c.MaxMS >= 0 && c.MaxMS <= 60000
	switch c.Kind {
	case "http":
		u, err := url.Parse(c.URL)
		if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || len(c.URL) > 512 || !safeText(c.URL, 512) {
			return errors.New("Enter an http:// or https:// address without a user name or password in it.")
		}
		if c.Method != "GET" && c.Method != "HEAD" {
			return errors.New("Use GET or HEAD.")
		}
		if !statusRE.MatchString(c.Status) {
			return errors.New("Accepted status codes look like 200-299,301 (up to ten).")
		}
		if !safeText(c.Keyword, 200) || (c.Keyword != "" && c.Method == "HEAD") {
			return errors.New("A keyword needs GET and at most 200 characters.")
		}
		if !maxMS {
			return errors.New("The response time limit is 0 to 60000 ms.")
		}
	case "tcp":
		if !validHost(c.Host) || c.Port < 1 || c.Port > 65535 || !maxMS {
			return errors.New("Enter a host name or IP address and a port (1-65535).")
		}
	case "ping":
		if !validHost(c.Host) || !maxMS {
			return errors.New("Enter a host name or IP address.")
		}
	case "dns":
		if !hostRE.MatchString(c.Name) || (c.Record != "" && c.Record != "A" && c.Record != "AAAA") {
			return errors.New("Enter the name to look up, and A, AAAA or either.")
		}
		if c.Server != "" && net.ParseIP(c.Server) == nil {
			return errors.New("The DNS server must be an IP address.")
		}
		if c.Expect != "" && net.ParseIP(c.Expect) == nil {
			return errors.New("The expected answer must be an IP address.")
		}
	case "container":
		if !docker.ValidName(c.Name) {
			return errors.New("Choose a container.")
		}
	case "vm":
		if !vm.NameRE.MatchString(c.Name) {
			return errors.New("Choose a VM.")
		}
	case "service":
		if !serviceRE.MatchString(c.Name) {
			return errors.New("Choose a service.")
		}
	case "disk_space":
		if !validPath(c.Path) || (c.FreePct == 0) == (c.FreeGB == 0) || c.FreePct < 0 || c.FreePct > 99 || c.FreeGB < 0 || c.FreeGB > 1000000 {
			return errors.New("Choose a mounted folder and either a minimum free percentage (1-99) or free space in GB.")
		}
	case "smart":
		if !deviceRE.MatchString(c.Device) {
			return errors.New("Choose a disk.")
		}
	case "mount":
		if !validPath(c.Path) || c.Path == "/" {
			return errors.New("Enter an absolute mount point (not /).")
		}
	case "smb":
		// mount.cifs takes host names or IPv4 addresses in a UNC path.
		if !hostRE.MatchString(c.Host) || !shareRE.MatchString(c.Share) || strings.TrimSpace(c.Username) == "" || !safeText(c.Username, 128) ||
			!safeText(c.Domain, 128) || !safeText(c.Secret, 512) || c.Secret == "" {
			return errors.New("SMB needs a host name or IPv4 address, a share, a user name and a password.")
		}
		if c.Mount && (c.UID < 1 || c.UID > 65535 || c.GID < 1 || c.GID > 65535) {
			return errors.New("Mounting needs a user and group ID of 1-65535 (not root).")
		}
	case "command":
		if strings.TrimSpace(c.Command) == "" || len(c.Command) > 1000 || strings.ContainsRune(c.Command, 0) {
			return errors.New("Enter a command of up to 1000 characters.")
		}
	default:
		return errors.New("Unknown check type.")
	}
	return nil
}

// Summary says in a few words what a check tests (the list and notifications).
func (c Check) Summary() string {
	switch c.Kind {
	case "http":
		s := c.Method + " " + c.URL + " → " + c.Status
		if c.Keyword != "" {
			s += ` containing "` + c.Keyword + `"`
		}
		return s
	case "tcp":
		return "TCP " + net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	case "ping":
		return "Ping " + c.Host
	case "dns":
		s := "DNS " + c.Name
		if c.Record != "" {
			s += " " + c.Record
		}
		if c.Expect != "" {
			s += " = " + c.Expect
		}
		return s
	case "container":
		if c.Healthy {
			return "Container " + c.Name + " running and healthy"
		}
		return "Container " + c.Name + " running"
	case "vm":
		return "VM " + c.Name + " running"
	case "service":
		return "Service " + c.Name + " started"
	case "disk_space":
		if c.FreePct > 0 {
			return fmt.Sprintf("%s keeps at least %d%% free", c.Path, c.FreePct)
		}
		return fmt.Sprintf("%s keeps at least %d GB free", c.Path, c.FreeGB)
	case "smart":
		return "SMART health of " + c.Device
	case "mount":
		return c.Path + " mounted"
	case "smb":
		return "SMB //" + c.Host + "/" + c.Share
	case "command":
		return "Command: " + c.Command
	}
	return c.Kind
}

// ------------------------------------------------------------- saved file ---

type file struct {
	Version  int       `json:"version"`
	Monitors []Monitor `json:"monitors"`
}

// rule is the first Watchdog's format (one dependency guarding one project).
type rule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Enabled  bool   `json:"enabled"`
	Interval int    `json:"interval"`
	Project  string `json:"project"`
	Storage  string `json:"storage"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	URL      string `json:"url"`
	Path     string `json:"path"`
	Share    string `json:"share"`
	Username string `json:"username"`
	Domain   string `json:"domain"`
	Secret   string `json:"secret"`
	ReadOnly bool   `json:"read_only"`
	UID      int    `json:"uid"`
	GID      int    `json:"gid"`
}

// convert turns an old rule into a monitor that behaves the same: down after one failed
// check, up after one good one, the project guarded, a notification on changes.
func convert(r rule) Monitor {
	m := Monitor{ID: r.ID, Name: r.Name, Enabled: r.Enabled, Interval: r.Interval, FailAfter: 1, RecoverAfter: 1,
		Notify: true, Guard: []Target{}, Restart: []Target{}, RestartLimit: 3,
		Check: Check{Kind: r.Kind, Host: r.Host, Port: r.Port, URL: r.URL, Path: r.Path, Share: r.Share, Username: r.Username,
			Domain: r.Domain, Secret: r.Secret, ReadOnly: r.ReadOnly, UID: r.UID, GID: r.GID}}
	switch r.Kind {
	case "http":
		m.Check.Method, m.Check.Status = "GET", "200-299" // the old check accepted 2xx only
	case "smb":
		m.Check.Mount = true
	}
	if r.Project != "" {
		m.Guard = []Target{{Kind: "project", Name: r.Project, Storage: r.Storage}}
	}
	return m
}

// readFile reads the saved monitors, converting the first Watchdog's rules.
func readFile(path string) ([]Monitor, bool, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []Monitor{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out []Monitor
	converted := false
	if t := strings.TrimSpace(string(b)); strings.HasPrefix(t, "[") {
		var rules []rule
		if err := json.Unmarshal(b, &rules); err != nil {
			return nil, false, err
		}
		for _, r := range rules {
			out = append(out, convert(r))
		}
		converted = true
	} else {
		var f file
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, false, err
		}
		if f.Version != 2 {
			return nil, false, fmt.Errorf("unknown watchdog file version %d", f.Version)
		}
		out = f.Monitors
	}
	if len(out) > MaxMonitors {
		return nil, false, errors.New("too many monitors")
	}
	seen := map[string]bool{}
	for i := range out {
		out[i].Defaults()
		if err := out[i].Validate(); err != nil {
			return nil, false, fmt.Errorf("monitor %s: %v", out[i].ID, err)
		}
		if seen[out[i].ID] {
			return nil, false, errors.New("duplicate monitor ID " + out[i].ID)
		}
		seen[out[i].ID] = true
	}
	if out == nil {
		out = []Monitor{}
	}
	return out, converted, nil
}
