package docker

// Container management: details, logs, lifecycle actions, removal and editing.
//
// Editing a container works by "duplicate and replace": the agent reads the container's full
// configuration, applies the edited fields (everything else, such as health checks,
// sysctls or log settings, is kept), creates a new container and only then removes the
// old one. If anything fails, the old container gets its name back and is restarted.
// Callers pass container names that were validated here; requests to Docker are built
// in this file only.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	nameRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	imageRE   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@+-]{0,254}$`)
	netRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	capRE     = regexp.MustCompile(`^(ALL|(CAP_)?[A-Z][A-Z_]{1,40})$`)
	envKeyRE  = regexp.MustCompile(`^[^=\x00]{1,256}$`)
	hostRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,62}$`)
	userRE    = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{0,64}$`)
	extraRE   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}:[0-9a-fA-F.:]{2,45}$|^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}:host-gateway$`)
	dnsRE     = regexp.MustCompile(`^[0-9a-fA-F.:]{2,45}$`)
	restarts  = map[string]bool{"no": true, "always": true, "unless-stopped": true, "on-failure": true}
	mountKind = map[string]bool{"bind": true, "volume": true, "tmpfs": true}
	// Actions is the fixed set of lifecycle operations (no password needed: nothing is lost).
	Actions = map[string]bool{"start": true, "stop": true, "restart": true, "kill": true, "pause": true, "unpause": true}
)

// ValidName reports whether s is a container name this package accepts.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// DockerError is a refusal from Docker, with its own message (shown to the user).
type DockerError struct {
	Status  int
	Message string
}

func (e *DockerError) Error() string { return e.Message }

func dockerError(status int, body []byte) error {
	var m struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &m)
	msg := Clip(strings.TrimSpace(m.Message), 400)
	if msg == "" {
		msg = fmt.Sprintf("Docker refused the request (%d).", status)
	}
	return &DockerError{Status: status, Message: msg}
}

// call sends one request to Docker and returns the status and body (up to limit bytes).
func (c *Client) call(ctx context.Context, method, p string, q url.Values, body any, limit int64) (int, []byte, error) {
	u := "http://docker" + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.Long.Do(req)
	if err != nil {
		return 0, nil, errors.New("Docker is not answering.")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return 0, nil, errors.New("Docker connection broke.")
	}
	if int64(len(data)) > limit {
		return 0, nil, errors.New("Docker response too large.")
	}
	return res.StatusCode, data, nil
}

func (c *Client) ok(ctx context.Context, method, p string, q url.Values, body any) ([]byte, error) {
	st, data, err := c.call(ctx, method, p, q, body, 4<<20)
	if err != nil {
		return nil, err
	}
	if st >= 300 && st != 304 {
		return nil, dockerError(st, data)
	}
	return data, nil
}

// ------------------------------------------------------------------ inspect ---

type inspect struct {
	ID      string `json:"Id"`
	Name    string
	Created string
	Image   string
	State   struct {
		Status       string
		Running      bool
		Paused       bool
		Restarting   bool
		ExitCode     int
		StartedAt    string
		FinishedAt   string
		Health       *struct{ Status string }
		RestartCount int
	}
	RestartCount int
	Config       struct {
		Hostname   string
		User       string
		Env        []string
		Cmd        []string
		Entrypoint []string
		Image      string
		WorkingDir string
		Labels     map[string]string
		Tty        bool
		OpenStdin  bool
	}
	HostConfig struct {
		NetworkMode   string
		PortBindings  map[string][]struct{ HostIp, HostPort string }
		RestartPolicy struct {
			Name              string
			MaximumRetryCount int
		}
		Privileged bool
		CapAdd     []string
		CapDrop    []string
		Devices    []struct{ PathOnHost, PathInContainer, CgroupPermissions string }
		Memory     int64
		NanoCpus   int64
		ExtraHosts []string
		Dns        []string
	}
	Mounts []struct {
		Type        string
		Name        string
		Source      string
		Destination string
		RW          bool
	}
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress  string
			Gateway    string
			MacAddress string
			Aliases    []string
			IPAMConfig map[string]any
			Links      []string
			DriverOpts map[string]string
		}
	}
}

type Port struct {
	Host   int    `json:"host"` // 0: Docker picks a free port
	HostIP string `json:"host_ip"`
	Guest  int    `json:"guest"`
	Proto  string `json:"proto"`
}

type Mount struct {
	Type     string `json:"type"` // bind, volume or tmpfs
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// Spec is everything the edit form can change.
type Spec struct {
	Name           string            `json:"name"`
	Image          string            `json:"image"`
	Cmd            []string          `json:"cmd"`
	Entrypoint     []string          `json:"entrypoint"`
	WorkingDir     string            `json:"working_dir"`
	User           string            `json:"user"`
	Hostname       string            `json:"hostname"`
	Env            []string          `json:"env"`
	Labels         map[string]string `json:"labels"`
	Ports          []Port            `json:"ports"`
	Mounts         []Mount           `json:"mounts"`
	Network        string            `json:"network"`
	Networks       []string          `json:"networks"`
	Restart        string            `json:"restart"`
	RestartRetries int               `json:"restart_retries"`
	Privileged     bool              `json:"privileged"`
	CapAdd         []string          `json:"cap_add"`
	CapDrop        []string          `json:"cap_drop"`
	Devices        []string          `json:"devices"`
	MemoryMB       int64             `json:"memory_mb"`
	CPUs           float64           `json:"cpus"`
	TTY            bool              `json:"tty"`
	Stdin          bool              `json:"stdin"`
	ExtraHosts     []string          `json:"extra_hosts"`
	DNS            []string          `json:"dns"`
}

type NetInfo struct {
	Name    string `json:"name"`
	IP      string `json:"ip"`
	Gateway string `json:"gateway"`
	MAC     string `json:"mac"`
}

type Detail struct {
	Name      string    `json:"name"`
	ID        string    `json:"id"`
	Image     string    `json:"image"`
	ImageID   string    `json:"image_id"`
	Created   string    `json:"created"`
	Status    string    `json:"status"`
	Running   bool      `json:"running"`
	Paused    bool      `json:"paused"`
	StartedAt string    `json:"started_at"`
	Finished  string    `json:"finished_at"`
	ExitCode  int       `json:"exit_code"`
	Health    string    `json:"health"`
	Restarts  int       `json:"restart_count"`
	Project   string    `json:"project"`
	Service   string    `json:"service"`
	Networks  []NetInfo `json:"networks"`
	Spec      Spec      `json:"spec"`
}

func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func (c *Client) inspectRaw(ctx context.Context, name string) (*inspect, map[string]any, error) {
	if !ValidName(name) {
		return nil, nil, &DockerError{Status: 400, Message: "Invalid container name."}
	}
	data, err := c.ok(ctx, "GET", "/containers/"+name+"/json", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	var in inspect
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, nil, errors.New("Unexpected answer from Docker.")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // keep large integers (memory, nano CPUs) exact
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, nil, errors.New("Unexpected answer from Docker.")
	}
	return &in, raw, nil
}

func specOf(in *inspect) Spec {
	s := Spec{Name: strings.TrimPrefix(in.Name, "/"), Image: in.Config.Image, Cmd: in.Config.Cmd, Entrypoint: in.Config.Entrypoint,
		WorkingDir: in.Config.WorkingDir, User: in.Config.User, Env: in.Config.Env, Labels: in.Config.Labels,
		Network: in.HostConfig.NetworkMode, Restart: in.HostConfig.RestartPolicy.Name, RestartRetries: in.HostConfig.RestartPolicy.MaximumRetryCount,
		Privileged: in.HostConfig.Privileged, CapAdd: in.HostConfig.CapAdd, CapDrop: in.HostConfig.CapDrop,
		MemoryMB: in.HostConfig.Memory / (1 << 20), CPUs: float64(in.HostConfig.NanoCpus) / 1e9,
		TTY: in.Config.Tty, Stdin: in.Config.OpenStdin, ExtraHosts: in.HostConfig.ExtraHosts, DNS: in.HostConfig.Dns}
	// Docker sets the hostname to the short ID unless one was chosen.
	if in.Config.Hostname != short(in.ID) {
		s.Hostname = in.Config.Hostname
	}
	if s.Restart == "" {
		s.Restart = "no"
	}
	if s.Network == "" || s.Network == "default" {
		s.Network = "bridge"
	}
	keys := make([]string, 0, len(in.HostConfig.PortBindings))
	for k := range in.HostConfig.PortBindings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		guest, proto, _ := strings.Cut(k, "/")
		g, err := strconv.Atoi(guest)
		if err != nil {
			continue
		}
		for _, b := range in.HostConfig.PortBindings[k] {
			h, _ := strconv.Atoi(b.HostPort)
			s.Ports = append(s.Ports, Port{Host: h, HostIP: b.HostIp, Guest: g, Proto: proto})
		}
	}
	for _, m := range in.Mounts {
		src := m.Source
		if m.Type == "volume" {
			src = m.Name
		}
		if m.Type == "tmpfs" {
			src = ""
		}
		s.Mounts = append(s.Mounts, Mount{Type: m.Type, Source: src, Target: m.Destination, ReadOnly: !m.RW})
	}
	for _, d := range in.HostConfig.Devices {
		v := d.PathOnHost + ":" + d.PathInContainer
		if d.CgroupPermissions != "" && d.CgroupPermissions != "rwm" {
			v += ":" + d.CgroupPermissions
		}
		s.Devices = append(s.Devices, v)
	}
	for n := range in.NetworkSettings.Networks {
		if n != s.Network {
			s.Networks = append(s.Networks, n)
		}
	}
	sort.Strings(s.Networks)
	return s
}

// Inspect returns the details and editable configuration of one container.
func (c *Client) Inspect(ctx context.Context, name string) (*Detail, error) {
	in, _, err := c.inspectRaw(ctx, name)
	if err != nil {
		return nil, err
	}
	d := &Detail{Name: strings.TrimPrefix(in.Name, "/"), ID: short(in.ID), Image: in.Config.Image, ImageID: short(in.Image),
		Created: in.Created, Status: in.State.Status, Running: in.State.Running, Paused: in.State.Paused,
		StartedAt: in.State.StartedAt, Finished: in.State.FinishedAt, ExitCode: in.State.ExitCode, Restarts: in.RestartCount,
		Project: in.Config.Labels["com.docker.compose.project"], Service: in.Config.Labels["com.docker.compose.service"],
		Networks: []NetInfo{}, Spec: specOf(in)}
	if in.State.Health != nil {
		d.Health = in.State.Health.Status
	}
	names := make([]string, 0, len(in.NetworkSettings.Networks))
	for n := range in.NetworkSettings.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := in.NetworkSettings.Networks[n]
		d.Networks = append(d.Networks, NetInfo{Name: n, IP: e.IPAddress, Gateway: e.Gateway, MAC: e.MacAddress})
	}
	return d, nil
}

// --------------------------------------------------------------------- logs ---

type LogLine struct {
	Time   string `json:"t"`
	Stream string `json:"s"` // out or err
	Text   string `json:"x"`
}

// Logs returns up to tail lines, only those after since (RFC 3339 time) when it is set.
func (c *Client) Logs(ctx context.Context, name string, tail int, since string) ([]LogLine, error) {
	in, _, err := c.inspectRaw(ctx, name)
	if err != nil {
		return nil, err
	}
	if tail < 1 || tail > 5000 {
		tail = 500
	}
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}, "tail": {strconv.Itoa(tail)}}
	var after time.Time
	if since != "" {
		t, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			return nil, &DockerError{Status: 400, Message: "Invalid time."}
		}
		after = t
		q.Set("since", strconv.FormatInt(t.Unix(), 10))
	}
	st, data, err := c.call(ctx, "GET", "/containers/"+name+"/logs", q, nil, 8<<20)
	if err != nil {
		return nil, err
	}
	if st != 200 {
		return nil, dockerError(st, data)
	}
	lines := ParseLogs(data, in.Config.Tty)
	if !after.IsZero() {
		kept := lines[:0]
		for _, l := range lines {
			if t, err := time.Parse(time.RFC3339Nano, l.Time); err == nil && t.After(after) {
				kept = append(kept, l)
			}
		}
		lines = kept
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines, nil
}

// ParseLogs splits Docker's log stream (multiplexed unless the container has a TTY)
// into lines with their timestamps.
func ParseLogs(data []byte, tty bool) []LogLine {
	out := []LogLine{}
	add := func(stream string, chunk []byte) {
		sc := bufio.NewScanner(bytes.NewReader(chunk))
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			ts, text, ok := strings.Cut(line, " ")
			if !ok {
				ts, text = line, ""
			}
			if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
				ts, text = "", line
			}
			out = append(out, LogLine{Time: ts, Stream: stream, Text: Clip(strings.ToValidUTF8(text, "�"), 4000)})
		}
	}
	if tty {
		add("out", data)
		return out
	}
	// Frames: 1 byte stream (1 stdout, 2 stderr), 3 zero bytes, 4 bytes big-endian size.
	var cur bytes.Buffer
	curStream := ""
	flush := func() {
		if cur.Len() > 0 {
			add(curStream, cur.Bytes())
			cur.Reset()
		}
	}
	for len(data) >= 8 {
		stream := "out"
		if data[0] == 2 {
			stream = "err"
		}
		size := int(binary.BigEndian.Uint32(data[4:8]))
		if size > len(data)-8 {
			size = len(data) - 8
		}
		if stream != curStream {
			flush()
			curStream = stream
		}
		cur.Write(data[8 : 8+size])
		data = data[8+size:]
	}
	flush()
	return out
}

// ---------------------------------------------------------------- lifecycle ---

func (c *Client) Action(ctx context.Context, name, action string) error {
	if !ValidName(name) || !Actions[action] {
		return &DockerError{Status: 400, Message: "Unknown action."}
	}
	if c.GuardReady != nil && (action == "start" || action == "restart" || action == "unpause") {
		if err := c.GuardReady(name); err != nil {
			return &DockerError{Status: 409, Message: err.Error()}
		}
	}
	q := url.Values{}
	if action == "stop" || action == "restart" {
		q.Set("t", "10")
	}
	_, err := c.ok(ctx, "POST", "/containers/"+name+"/"+action, q, nil)
	return err
}

func (c *Client) Remove(ctx context.Context, name string, volumes bool) error {
	if !ValidName(name) {
		return &DockerError{Status: 400, Message: "Invalid container name."}
	}
	q := url.Values{"force": {"1"}, "v": {"0"}}
	if volumes {
		q.Set("v", "1")
	}
	_, err := c.ok(ctx, "DELETE", "/containers/"+name, q, nil)
	return err
}

// Networks lists network names; Images lists local image tags (for the edit form).
func (c *Client) Networks(ctx context.Context) ([]string, error) {
	var in []struct{ Name string }
	data, err := c.ok(ctx, "GET", "/networks", nil, nil)
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range in {
		out = append(out, Clip(n.Name, 128))
	}
	sort.Strings(out)
	return out, nil
}

func (c *Client) Images(ctx context.Context) ([]string, error) {
	var in []struct{ RepoTags []string }
	data, err := c.ok(ctx, "GET", "/images/json", nil, nil)
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, i := range in {
		for _, t := range i.RepoTags {
			if t != "<none>:<none>" && len(out) < 500 {
				out = append(out, Clip(t, 255))
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// ------------------------------------------------------------------ editing ---

func (s *Spec) Validate() error {
	bad := func(msg string) error { return &DockerError{Status: 400, Message: msg} }
	if !ValidName(s.Name) {
		return bad("Name: letters, digits, '.', '-' and '_' (start with a letter or digit).")
	}
	if !imageRE.MatchString(s.Image) {
		return bad("Image: enter an image such as nginx:latest.")
	}
	if len(s.Cmd) > 100 || len(s.Entrypoint) > 100 || len(s.Env) > 500 || len(s.Labels) > 200 || len(s.Ports) > 100 ||
		len(s.Mounts) > 100 || len(s.Networks) > 20 || len(s.Devices) > 50 || len(s.CapAdd) > 50 || len(s.CapDrop) > 50 ||
		len(s.ExtraHosts) > 50 || len(s.DNS) > 10 {
		return bad("Too many entries.")
	}
	total := 0
	for _, v := range append(append([]string{}, s.Cmd...), s.Entrypoint...) {
		total += len(v)
		if strings.ContainsRune(v, 0) {
			return bad("Command: invalid character.")
		}
	}
	for _, e := range s.Env {
		k, _, _ := strings.Cut(e, "=")
		total += len(e)
		if !envKeyRE.MatchString(k) || strings.ContainsRune(e, 0) {
			return bad("Environment: each entry needs a name (NAME=value).")
		}
	}
	for k, v := range s.Labels {
		total += len(k) + len(v)
		if k == "" || len(k) > 256 || strings.ContainsRune(k+v, 0) {
			return bad("Labels: invalid label.")
		}
	}
	if total > 256<<10 {
		return bad("Command, environment and labels are too large.")
	}
	if s.WorkingDir != "" && (!path.IsAbs(s.WorkingDir) || len(s.WorkingDir) > 255) {
		return bad("Working folder: use an absolute path such as /app.")
	}
	if !userRE.MatchString(s.User) {
		return bad("User: a name or uid[:gid].")
	}
	if s.Hostname != "" && !hostRE.MatchString(s.Hostname) {
		return bad("Hostname: letters, digits, '.' and '-'.")
	}
	seen := map[string]bool{}
	for _, p := range s.Ports {
		if p.Guest < 1 || p.Guest > 65535 || p.Host < 0 || p.Host > 65535 || (p.Proto != "tcp" && p.Proto != "udp" && p.Proto != "sctp") ||
			(p.HostIP != "" && !dnsRE.MatchString(p.HostIP)) {
			return bad("Ports: container port 1-65535, host port 0-65535 (0 = any free), tcp, udp or sctp.")
		}
		key := fmt.Sprintf("%s|%d|%s", p.HostIP, p.Host, p.Proto)
		if p.Host > 0 && seen[key] {
			return bad(fmt.Sprintf("Ports: host port %d is used twice.", p.Host))
		}
		seen[key] = true
	}
	targets := map[string]bool{}
	for _, m := range s.Mounts {
		if !mountKind[m.Type] || !path.IsAbs(m.Target) || len(m.Target) > 4096 || targets[path.Clean(m.Target)] {
			return bad("Volumes: each needs a type and a unique absolute container path.")
		}
		targets[path.Clean(m.Target)] = true
		switch m.Type {
		case "bind":
			if !path.IsAbs(m.Source) || len(m.Source) > 4096 || strings.ContainsRune(m.Source, 0) {
				return bad("Volumes: a host folder must be an absolute path.")
			}
		case "volume":
			if m.Source != "" && !netRE.MatchString(m.Source) {
				return bad("Volumes: invalid volume name.")
			}
		}
	}
	if !restarts[s.Restart] || s.RestartRetries < 0 || s.RestartRetries > 1000 {
		return bad("Restart policy: no, always, unless-stopped or on-failure.")
	}
	mode := s.Network
	if after, ok := strings.CutPrefix(mode, "container:"); ok {
		mode = after
	}
	if !netRE.MatchString(mode) {
		return bad("Network: invalid network.")
	}
	for _, n := range s.Networks {
		if !netRE.MatchString(n) || n == s.Network || n == "host" || n == "none" {
			return bad("Networks: invalid extra network.")
		}
	}
	if (s.Network == "host" || s.Network == "none" || strings.HasPrefix(s.Network, "container:")) && len(s.Networks) > 0 {
		return bad("Networks: extra networks need a bridge or user network.")
	}
	for _, c := range append(append([]string{}, s.CapAdd...), s.CapDrop...) {
		if !capRE.MatchString(c) {
			return bad("Capabilities: names such as NET_ADMIN.")
		}
	}
	for _, d := range s.Devices {
		parts := strings.Split(d, ":")
		if len(parts) < 1 || len(parts) > 3 || !strings.HasPrefix(parts[0], "/dev/") || (len(parts) > 1 && !path.IsAbs(parts[1])) ||
			(len(parts) == 3 && strings.Trim(parts[2], "rwm") != "") {
			return bad("Devices: /dev/host-path[:/container-path[:rwm]].")
		}
	}
	if s.MemoryMB < 0 || (s.MemoryMB > 0 && s.MemoryMB < 6) || s.MemoryMB > 1<<22 || s.CPUs < 0 || s.CPUs > 1024 {
		return bad("Resources: memory 0 (no limit) or at least 6 MB; CPUs 0 (no limit) or more.")
	}
	for _, h := range s.ExtraHosts {
		if !extraRE.MatchString(h) {
			return bad("Extra hosts: name:IP, for example db.local:192.168.1.20.")
		}
	}
	for _, d := range s.DNS {
		if !dnsRE.MatchString(d) {
			return bad("DNS: IP addresses only.")
		}
	}
	return nil
}

func strList(v []string) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// CreateBody turns the old configuration plus the edited spec into a create request.
// Fields the form does not show are kept as they were.
func CreateBody(raw map[string]any, old *inspect, s Spec) (map[string]any, error) {
	cfg, ok1 := raw["Config"].(map[string]any)
	host, ok2 := raw["HostConfig"].(map[string]any)
	if !ok1 || !ok2 {
		return nil, errors.New("Unexpected answer from Docker.")
	}
	cfg = clone(cfg)
	host = clone(host)
	cfg["Image"] = s.Image
	cfg["Cmd"] = strList(s.Cmd)
	cfg["Entrypoint"] = strList(s.Entrypoint)
	cfg["WorkingDir"] = s.WorkingDir
	cfg["User"] = s.User
	cfg["Env"] = strList(s.Env)
	cfg["Tty"] = s.TTY
	cfg["OpenStdin"] = s.Stdin
	cfg["StdinOnce"] = false
	cfg["AttachStdin"], cfg["AttachStdout"], cfg["AttachStderr"] = false, false, false
	if s.Labels == nil {
		s.Labels = map[string]string{}
	}
	cfg["Labels"] = s.Labels
	delete(cfg, "Hostname")
	delete(cfg, "Domainname")
	if s.Hostname != "" {
		cfg["Hostname"] = s.Hostname
	}
	delete(cfg, "Volumes") // the image's own volumes still apply
	exposed := map[string]any{}
	if old, ok := cfg["ExposedPorts"].(map[string]any); ok {
		for k, v := range old {
			exposed[k] = v
		}
	}
	bindings := map[string][]map[string]string{}
	for _, p := range s.Ports {
		k := fmt.Sprintf("%d/%s", p.Guest, p.Proto)
		exposed[k] = map[string]any{}
		hp := ""
		if p.Host > 0 {
			hp = strconv.Itoa(p.Host)
		}
		bindings[k] = append(bindings[k], map[string]string{"HostIp": p.HostIP, "HostPort": hp})
	}
	cfg["ExposedPorts"] = exposed
	host["PortBindings"] = bindings
	host["Binds"] = nil
	mounts := []map[string]any{}
	for _, m := range s.Mounts {
		item := map[string]any{"Type": m.Type, "Target": m.Target, "ReadOnly": m.ReadOnly}
		if m.Type != "tmpfs" && m.Source != "" {
			item["Source"] = m.Source
		}
		mounts = append(mounts, item)
	}
	host["Mounts"] = mounts
	host["NetworkMode"] = s.Network
	host["RestartPolicy"] = map[string]any{"Name": s.Restart, "MaximumRetryCount": map[bool]int{true: s.RestartRetries}[s.Restart == "on-failure"]}
	host["Privileged"] = s.Privileged
	host["CapAdd"] = strList(s.CapAdd)
	host["CapDrop"] = strList(s.CapDrop)
	devices := []map[string]string{}
	for _, d := range s.Devices {
		parts := strings.Split(d, ":")
		in, perm := parts[0], "rwm"
		if len(parts) > 1 {
			in = parts[1]
		}
		if len(parts) > 2 {
			perm = parts[2]
		}
		devices = append(devices, map[string]string{"PathOnHost": parts[0], "PathInContainer": in, "CgroupPermissions": perm})
	}
	host["Devices"] = devices
	mem := s.MemoryMB << 20
	if mem != old.HostConfig.Memory {
		host["MemorySwap"] = 0 // let Docker pick the default for the new limit
	}
	host["Memory"] = mem
	host["NanoCpus"] = int64(s.CPUs * 1e9)
	host["ExtraHosts"] = strList(s.ExtraHosts)
	host["Dns"] = strList(s.DNS)
	cfg["HostConfig"] = host
	// The first network is joined at creation, the others right after.
	if ep := endpoint(old, s.Network); ep != nil {
		cfg["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{s.Network: ep}}
	}
	return cfg, nil
}

// endpoint keeps aliases and fixed addresses the container had on a network.
func endpoint(old *inspect, network string) map[string]any {
	switch network {
	case "bridge", "host", "none", "default":
		return nil
	}
	if strings.HasPrefix(network, "container:") {
		return nil
	}
	ep := map[string]any{}
	if e, ok := old.NetworkSettings.Networks[network]; ok {
		aliases := []string{}
		for _, a := range e.Aliases {
			if a != short(old.ID) && a != strings.TrimPrefix(old.Name, "/") {
				aliases = append(aliases, a)
			}
		}
		if len(aliases) > 0 {
			ep["Aliases"] = aliases
		}
		if len(e.IPAMConfig) > 0 {
			ep["IPAMConfig"] = e.IPAMConfig
		}
		if len(e.Links) > 0 {
			ep["Links"] = e.Links
		}
		if len(e.DriverOpts) > 0 {
			ep["DriverOpts"] = e.DriverOpts
		}
	}
	return ep
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ------------------------------------------------------------------- jobs ----

// Job is the progress of the last edit or removal, shown while it runs.
type Job struct {
	Container string   `json:"container"`
	Kind      string   `json:"kind"`
	Running   bool     `json:"running"`
	Phase     string   `json:"phase"`
	Error     string   `json:"error"`
	Done      bool     `json:"done"`
	Steps     []string `json:"steps"`
	Result    string   `json:"result"` // name of the container afterwards
}

type Manager struct {
	C  *Client
	mu sync.Mutex
	j  Job
}

func (m *Manager) Status() Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.j
	j.Steps = append([]string{}, m.j.Steps...)
	return j
}

func (m *Manager) step(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.j.Phase = fmt.Sprintf(format, args...)
	m.j.Steps = append(m.j.Steps, m.j.Phase)
}

func (m *Manager) begin(name, kind string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.j.Running {
		return &DockerError{Status: 409, Message: "Another container change is still running."}
	}
	m.j = Job{Container: name, Kind: kind, Running: true, Phase: "Starting", Steps: []string{}}
	return nil
}

func (m *Manager) finish(result string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.j.Running, m.j.Done, m.j.Result = false, err == nil, result
	if err != nil {
		m.j.Error = err.Error()
		m.j.Phase = "Failed"
	} else {
		m.j.Phase = "Done"
	}
	m.j.Steps = append(m.j.Steps, m.j.Phase)
}

// Update validates the spec, then rebuilds the container in the background.
func (m *Manager) Update(ctx context.Context, name string, s Spec, pull bool) error {
	if err := s.Validate(); err != nil {
		return err
	}
	old, raw, err := m.C.inspectRaw(ctx, name)
	if err != nil {
		return err
	}
	body, err := CreateBody(raw, old, s)
	if err != nil {
		return err
	}
	if err := m.begin(name, "edit"); err != nil {
		return err
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		m.finish(s.Name, m.recreate(bg, old, body, s, pull))
	}()
	return nil
}

func (m *Manager) recreate(ctx context.Context, old *inspect, body map[string]any, s Spec, pull bool) error {
	c := m.C
	oldName := strings.TrimPrefix(old.Name, "/")
	if _, err := c.ok(ctx, "GET", "/images/"+s.Image+"/json", nil, nil); err != nil || pull {
		m.step("Pulling %s", s.Image)
		if err := c.Pull(ctx, s.Image); err != nil {
			return fmt.Errorf("Pull failed: %v", err)
		}
	}
	wasRunning := old.State.Running || old.State.Restarting
	if old.State.Paused {
		m.step("Resuming %s", oldName)
		_, _ = c.ok(ctx, "POST", "/containers/"+old.ID+"/unpause", nil, nil)
	}
	if wasRunning {
		m.step("Stopping %s", oldName)
		if _, err := c.ok(ctx, "POST", "/containers/"+old.ID+"/stop", url.Values{"t": {"10"}}, nil); err != nil {
			return fmt.Errorf("Could not stop the container: %v", err)
		}
	}
	keep := oldName + "-valkyrie-old"
	rollback := func(cause error) error {
		m.step("Restoring the previous container")
		_, _ = c.ok(context.WithoutCancel(ctx), "POST", "/containers/"+old.ID+"/rename", url.Values{"name": {oldName}}, nil)
		if wasRunning {
			_, _ = c.ok(context.WithoutCancel(ctx), "POST", "/containers/"+old.ID+"/start", nil, nil)
		}
		return fmt.Errorf("%v The previous container was restored.", cause)
	}
	if _, err := c.ok(ctx, "POST", "/containers/"+old.ID+"/rename", url.Values{"name": {keep}}, nil); err != nil {
		if wasRunning {
			_, _ = c.ok(ctx, "POST", "/containers/"+old.ID+"/start", nil, nil)
		}
		return fmt.Errorf("Could not rename the old container: %v", err)
	}
	m.step("Creating %s", s.Name)
	data, err := c.ok(ctx, "POST", "/containers/create", url.Values{"name": {s.Name}}, body)
	if err != nil {
		return rollback(fmt.Errorf("Docker refused the new settings: %v.", strings.TrimSuffix(err.Error(), ".")))
	}
	var created struct {
		ID string `json:"Id"`
	}
	_ = json.Unmarshal(data, &created)
	if !idRE.MatchString(created.ID) {
		return rollback(errors.New("Docker returned no container."))
	}
	discard := func() {
		_, _ = c.ok(context.WithoutCancel(ctx), "DELETE", "/containers/"+created.ID, url.Values{"force": {"1"}}, nil)
	}
	for _, n := range s.Networks {
		m.step("Joining network %s", n)
		ep := endpoint(old, n)
		if ep == nil {
			ep = map[string]any{}
		}
		if _, err := c.ok(ctx, "POST", "/networks/"+n+"/connect", nil, map[string]any{"Container": created.ID, "EndpointConfig": ep}); err != nil {
			discard()
			return rollback(fmt.Errorf("Could not join network %s: %v", n, err))
		}
	}
	if wasRunning {
		m.step("Starting %s", s.Name)
		if _, err := c.ok(ctx, "POST", "/containers/"+created.ID+"/start", nil, nil); err != nil {
			discard()
			return rollback(fmt.Errorf("The new container did not start: %v", err))
		}
	}
	m.step("Removing the previous container")
	// Anonymous volumes are reused by the new container: never delete volumes here.
	if _, err := c.ok(ctx, "DELETE", "/containers/"+old.ID, url.Values{"force": {"1"}, "v": {"0"}}, nil); err != nil {
		m.step("Could not remove %s (%v); remove it yourself", keep, err)
	}
	return nil
}

// Pull downloads an image and returns Docker's error, if any, from the progress stream.
func (c *Client) Pull(ctx context.Context, image string) error {
	if !imageRE.MatchString(image) {
		return errors.New("invalid image")
	}
	q := url.Values{"fromImage": {image}}
	if !strings.Contains(image, "@") {
		slash := strings.LastIndex(image, "/")
		if i := strings.LastIndex(image, ":"); i > slash {
			q.Set("fromImage", image[:i])
			q.Set("tag", image[i+1:])
		} else {
			q.Set("tag", "latest")
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://docker/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := c.Long.Do(req)
	if err != nil {
		return errors.New("Docker is not answering.")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		data, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return dockerError(res.StatusCode, data)
	}
	dec := json.NewDecoder(res.Body)
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err == io.EOF {
			return nil
		} else if err != nil {
			return errors.New("Pull interrupted.")
		}
		if msg.Error != "" {
			return errors.New(Clip(msg.Error, 300))
		}
	}
}

// Delete removes a container as a background job (so the page can show it).
func (m *Manager) Delete(ctx context.Context, name string, volumes bool) error {
	if !ValidName(name) {
		return &DockerError{Status: 400, Message: "Invalid container name."}
	}
	if err := m.begin(name, "remove"); err != nil {
		return err
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		m.step("Removing %s", name)
		m.finish("", m.C.Remove(bg, name, volumes))
	}()
	return nil
}

// Bulk runs one action on several containers in a row as a background job. Each
// container is tried even if an earlier one failed; the job lists what failed.
func (m *Manager) Bulk(ctx context.Context, names []string, action string, volumes bool) error {
	if len(names) == 0 || len(names) > 100 {
		return &DockerError{Status: 400, Message: "Choose 1 to 100 containers."}
	}
	seen := map[string]bool{}
	for _, n := range names {
		if !ValidName(n) || seen[n] {
			return &DockerError{Status: 400, Message: "Invalid container name."}
		}
		seen[n] = true
	}
	if !Actions[action] && action != "remove" {
		return &DockerError{Status: 400, Message: "Unknown action."}
	}
	if err := m.begin(strings.Join(names, ", "), action); err != nil {
		return err
	}
	verb := map[string]string{"start": "Starting", "stop": "Stopping", "restart": "Restarting", "kill": "Killing",
		"pause": "Pausing", "unpause": "Resuming", "remove": "Removing"}[action]
	go func() {
		var failed []string
		for _, n := range names {
			m.step("%s %s", verb, n)
			c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			var err error
			if action == "remove" {
				err = m.C.Remove(c, n, volumes)
			} else {
				err = m.C.Action(c, n, action)
			}
			cancel()
			if err != nil {
				failed = append(failed, n+": "+err.Error())
				m.step("%s failed: %v", n, err)
			}
		}
		var err error
		if len(failed) > 0 {
			err = fmt.Errorf("%d of %d failed. %s", len(failed), len(names), strings.Join(failed, "; "))
		}
		m.finish("", err)
	}()
	return nil
}

// DisableRestart changes only Docker's restart policy; it does not recreate the
// container or change its data. Guarded projects are started by Watchdog.
func (c *Client) DisableRestart(ctx context.Context, name string) error {
	if !ValidName(name) {
		return errors.New("Invalid container name.")
	}
	_, err := c.ok(ctx, "POST", "/containers/"+name+"/update", nil, map[string]any{"RestartPolicy": map[string]any{"Name": "no", "MaximumRetryCount": 0}})
	return err
}

// StopForWatchdog uses Docker's configured stop grace period, rather than the
// interactive action's ten-second timeout.
func (c *Client) StopForWatchdog(ctx context.Context, name string) error {
	if !ValidName(name) {
		return errors.New("Invalid container name.")
	}
	_, err := c.ok(ctx, "POST", "/containers/"+name+"/stop", nil, nil)
	return err
}
