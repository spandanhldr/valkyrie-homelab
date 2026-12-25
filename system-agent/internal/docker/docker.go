// Package docker talks to the local Docker Engine. The inventory (docker.go) is a
// sanitized read-only view for the overview; container management (manage.go) is a
// fixed set of operations on validated container names.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const Socket = "/var/run/docker.sock"

type Binding struct {
	Host  int    `json:"host"`
	Guest int    `json:"guest"`
	Proto string `json:"proto"`
	// Local is true for ports published on loopback only (not reachable from the LAN).
	Local bool `json:"local,omitempty"`
}

type Container struct {
	ID       string    `json:"-"`
	Name     string    `json:"name"`
	Image    string    `json:"image"`
	State    string    `json:"state"`
	Status   string    `json:"status"`
	Project  string    `json:"project"`
	Ports    []Binding `json:"ports"`
	CPU      *float64  `json:"cpu"`
	Mem      *int64    `json:"mem"`
	MemLimit *int64    `json:"mem_limit"`
}

type raw struct {
	ID     string `json:"Id"`
	Names  []string
	Image  string
	State  string
	Status string
	Labels map[string]string
	Ports  []struct {
		IP          string
		PrivatePort int
		PublicPort  int
		Type        string
	}
}

var idRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func Clip(s string, n int) string {
	if !utf8.ValidString(s) {
		return ""
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func Sanitize(in []raw) []Container {
	out := make([]Container, 0, len(in))
	if len(in) > 200 {
		in = in[:200]
	}
	for _, c := range in {
		if len(c.Names) == 0 {
			continue
		}
		name := Clip(strings.TrimPrefix(c.Names[0], "/"), 80)
		if name == "" {
			continue
		}
		item := Container{Name: name, Image: Clip(c.Image, 120), State: Clip(c.State, 20), Status: Clip(c.Status, 60),
			Project: Clip(c.Labels["com.docker.compose.project"], 60), Ports: []Binding{}}
		if idRE.MatchString(c.ID) {
			item.ID = c.ID
		}
		seen := map[Binding]bool{}
		for _, p := range c.Ports {
			if p.PublicPort < 1 || p.PublicPort > 65535 || p.PrivatePort < 1 || p.PrivatePort > 65535 || (p.Type != "tcp" && p.Type != "udp") {
				continue
			}
			b := Binding{Host: p.PublicPort, Guest: p.PrivatePort, Proto: p.Type}
			if ip := net.ParseIP(p.IP); ip != nil && ip.IsLoopback() {
				b.Local = true
			}
			if !seen[b] && len(item.Ports) < 12 {
				item.Ports = append(item.Ports, b)
				seen[b] = true
			}
		}
		out = append(out, item)
	}
	return out
}

// Client wraps the Docker socket. Requests are built here; callers pass no paths.
type Client struct {
	HTTP *http.Client
	Long *http.Client // management requests: no overall timeout (stop, pull, logs)
	// GuardReady refuses starting a container the Watchdog guards while its dependency is down.
	GuardReady func(name string) error
	mu         sync.Mutex
	stats      map[string]usage
}

type usage struct {
	cpu, mem, limit float64
	at              time.Time
}

func New() *Client {
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", Socket)
	}}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{HTTP: &http.Client{Timeout: 8 * time.Second, CheckRedirect: noRedirect, Transport: transport},
		Long: &http.Client{CheckRedirect: noRedirect, Transport: transport}, stats: map[string]usage{}}
}

func (c *Client) get(ctx context.Context, path string, query url.Values, limit int64, v any) error {
	u := "http://docker" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("Docker unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return errors.New("Docker response too large")
	}
	return json.Unmarshal(body, v)
}

// List returns all containers (running and stopped) with the last sampled usage.
func (c *Client) List(ctx context.Context) ([]Container, error) {
	var in []raw
	if err := c.get(ctx, "/containers/json", url.Values{"all": {"1"}}, 4<<20, &in); err != nil {
		return nil, err
	}
	out := Sanitize(in)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range out {
		u, ok := c.stats[out[i].ID]
		if ok && out[i].State == "running" && time.Since(u.at) < time.Minute {
			cpu, mem, limit := round1(u.cpu), int64(u.mem), int64(u.limit)
			out[i].CPU, out[i].Mem = &cpu, &mem
			if limit > 0 {
				out[i].MemLimit = &limit
			}
		}
	}
	return out, nil
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

type statsJSON struct {
	CPUStats    cpuStats `json:"cpu_stats"`
	PreCPUStats cpuStats `json:"precpu_stats"`
	MemoryStats struct {
		Usage float64            `json:"usage"`
		Limit float64            `json:"limit"`
		Stats map[string]float64 `json:"stats"`
	} `json:"memory_stats"`
}

type cpuStats struct {
	CPUUsage struct {
		Total  float64   `json:"total_usage"`
		PerCPU []float64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System float64 `json:"system_cpu_usage"`
	Online float64 `json:"online_cpus"`
}

// Usage computes CPU % and memory the way `docker stats` does.
func Usage(s statsJSON) (cpu, mem, limit float64) {
	cpuDelta := s.CPUStats.CPUUsage.Total - s.PreCPUStats.CPUUsage.Total
	sysDelta := s.CPUStats.System - s.PreCPUStats.System
	online := s.CPUStats.Online
	if online == 0 {
		online = float64(len(s.CPUStats.CPUUsage.PerCPU))
	}
	if cpuDelta > 0 && sysDelta > 0 {
		cpu = cpuDelta / sysDelta * online * 100
	}
	mem = s.MemoryStats.Usage
	if v, ok := s.MemoryStats.Stats["inactive_file"]; ok && v < mem { // cgroup v2
		mem -= v
	} else if v, ok := s.MemoryStats.Stats["total_inactive_file"]; ok && v < mem { // cgroup v1
		mem -= v
	}
	return cpu, mem, s.MemoryStats.Limit
}

// Sample refreshes usage for running containers (at most 8 requests at a time).
func (c *Client) Sample(ctx context.Context) {
	list, err := c.List(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	fresh := map[string]usage{}
	var mu sync.Mutex
	for _, ct := range list {
		if ct.State != "running" || ct.ID == "" {
			continue
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var s statsJSON
			if err := c.get(ctx, "/containers/"+id+"/stats", url.Values{"stream": {"false"}}, 1<<20, &s); err != nil {
				return
			}
			cpu, mem, limit := Usage(s)
			mu.Lock()
			fresh[id] = usage{cpu, mem, limit, time.Now()}
			mu.Unlock()
		}(ct.ID)
	}
	wg.Wait()
	c.mu.Lock()
	c.stats = fresh
	c.mu.Unlock()
}

// Run samples every interval until ctx ends.
func (c *Client) Run(ctx context.Context, interval time.Duration) {
	for {
		sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		c.Sample(sctx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
