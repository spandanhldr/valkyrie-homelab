package vm

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Listening TCP ports inside a running guest, asked through the QEMU guest agent, so the
// dashboard can find web apps in a VM without guessing port numbers. The agent runs one
// fixed, read-only command (Windows: netstat; Linux: it reads /proc/net/tcp and tcp6) and
// nothing from a request. Results are cached for a minute and refreshed in the background.

type listenCache struct {
	tried   bool // asked at least once
	at      time.Time
	ports   []int
	ok      bool // the guest answered (false: no guest agent, or guest-exec not allowed)
	running bool
}

const listenTTL = 60 * time.Second

// Listening returns the cached ports and "ok", "pending" (first answer not in yet) or
// "unavailable" (no guest agent, or it does not allow running the command); it refreshes
// the ports in the background when they are older than a minute.
func (m *Manager) Listening(name string) ([]int, string) {
	m.mu.Lock()
	if m.listen == nil {
		m.listen = map[string]*listenCache{}
	}
	c := m.listen[name]
	if c == nil {
		c = &listenCache{}
		m.listen[name] = c
	}
	stale := time.Since(c.at) > listenTTL && !c.running
	if stale {
		c.running = true
	}
	ports, state := c.ports, "unavailable"
	if c.ok {
		state = "ok"
	} else if !c.tried {
		state = "pending"
	}
	m.mu.Unlock()
	if stale {
		go func() {
			ports, err := guestListening(name)
			m.mu.Lock()
			c.at, c.running, c.ok, c.tried = time.Now(), false, err == nil, true
			if err == nil {
				c.ports = ports
			}
			m.mu.Unlock()
		}()
	}
	return ports, state
}

func agentCmd(name string, timeout time.Duration, cmd any) (json.RawMessage, error) {
	b, _ := json.Marshal(cmd)
	out, err := virshT(timeout, "qemu-agent-command", name, string(b))
	if err != nil {
		return nil, err
	}
	var r struct {
		Return json.RawMessage `json:"return"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, err
	}
	return r.Return, nil
}

func guestListening(name string) ([]int, error) {
	raw, err := agentCmd(name, 5*time.Second, map[string]any{"execute": "guest-get-osinfo"})
	if err != nil {
		return nil, err
	}
	var os struct {
		ID string `json:"id"`
	}
	json.Unmarshal(raw, &os)
	windows := os.ID == "mswindows"
	var args map[string]any
	if windows {
		args = map[string]any{"path": "netstat.exe", "arg": []string{"-an"}, "capture-output": true}
	} else {
		args = map[string]any{"path": "/bin/cat", "arg": []string{"/proc/net/tcp", "/proc/net/tcp6"}, "capture-output": true}
	}
	raw, err = agentCmd(name, 5*time.Second, map[string]any{"execute": "guest-exec", "arguments": args})
	if err != nil {
		return nil, err
	}
	var pid struct {
		PID int `json:"pid"`
	}
	if json.Unmarshal(raw, &pid) != nil || pid.PID == 0 {
		return nil, errors.New("guest-exec gave no process")
	}
	for range 20 {
		time.Sleep(250 * time.Millisecond)
		raw, err = agentCmd(name, 5*time.Second, map[string]any{"execute": "guest-exec-status", "arguments": map[string]any{"pid": pid.PID}})
		if err != nil {
			return nil, err
		}
		var st struct {
			Exited bool   `json:"exited"`
			Out    string `json:"out-data"`
		}
		if json.Unmarshal(raw, &st) != nil || !st.Exited {
			continue
		}
		data, _ := base64.StdEncoding.DecodeString(st.Out)
		if windows {
			return parseNetstat(string(data)), nil
		}
		return parseProcNet(string(data)), nil
	}
	return nil, errors.New("the guest did not answer in time")
}

// reachable: a socket on every address, or on a non-loopback one.
func reachable(ip net.IP) bool { return ip != nil && !ip.IsLoopback() }

// parseNetstat reads Windows "netstat -an". The state column is translated in other
// languages, so listening sockets are recognised by their remote end, which is port 0.
func parseNetstat(out string) []int {
	set := map[int]bool{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || !strings.EqualFold(f[0], "TCP") || !(strings.HasSuffix(f[2], ":0") || f[2] == "*:*") {
			continue
		}
		host, port, err := net.SplitHostPort(f[1])
		if err != nil {
			continue
		}
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			continue
		}
		if ip := net.ParseIP(strings.Trim(host, "[]")); reachable(ip) {
			set[p] = true
		}
	}
	return sorted(set)
}

// parseProcNet reads Linux /proc/net/tcp and tcp6: state 0A is LISTEN.
func parseProcNet(out string) []int {
	set := map[int]bool{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != "0A" {
			continue
		}
		addr, port, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		p, err := strconv.ParseInt(port, 16, 32)
		b, err2 := hex.DecodeString(addr)
		if err != nil || err2 != nil || p < 1 || (len(b) != 4 && len(b) != 16) {
			continue
		}
		// The kernel prints each 32-bit word in host (little-endian) order.
		for i := 0; i+4 <= len(b); i += 4 {
			b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
		}
		if reachable(net.IP(b)) {
			set[int(p)] = true
		}
	}
	return sorted(set)
}

func sorted(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}
