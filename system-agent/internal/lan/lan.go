// Package lan finds the current IPv4 uplink, never a cached DHCP lease.
package lan

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type Uplink struct {
	Dev     string
	IP      net.IP
	Net     *net.IPNet
	Gateway string
	Nets6   []*net.IPNet // IPv6 networks on Dev (DetectLAN only), fe80::/10 first
}

type route struct {
	Dev     string `json:"dev"`
	Gateway string `json:"gateway"`
	Source  string `json:"prefsrc"`
	Metric  int    `json:"metric"`
}

type address struct {
	Family    string `json:"family"`
	Local     string `json:"local"`
	PrefixLen int    `json:"prefixlen"`
	Scope     string `json:"scope"`
}

type iface struct {
	Name      string    `json:"ifname"`
	Flags     []string  `json:"flags"`
	Addresses []address `json:"addr_info"`
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func selectUplink(routes []route, interfaces []iface, physical func(string) bool) (*Uplink, error) {
	candidates := map[string][]Uplink{}
	for _, i := range interfaces {
		if !contains(i.Flags, "UP") || contains(i.Flags, "LOOPBACK") {
			continue
		}
		for _, a := range i.Addresses {
			ip := net.ParseIP(a.Local).To4()
			if a.Family != "inet" || a.Scope != "global" || ip == nil || ip.IsLoopback() ||
				ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() || a.PrefixLen < 1 || a.PrefixLen > 32 {
				continue
			}
			mask := net.CIDRMask(a.PrefixLen, 32)
			candidates[i.Name] = append(candidates[i.Name], Uplink{Dev: i.Name, IP: ip, Net: &net.IPNet{IP: ip.Mask(mask), Mask: mask}})
		}
	}
	sort.SliceStable(routes, func(i, j int) bool { return routes[i].Metric < routes[j].Metric })
	for _, r := range routes {
		addrs := candidates[r.Dev]
		if len(addrs) == 0 || !physical(r.Dev) {
			continue
		}
		chosen := addrs[0]
		for _, a := range addrs {
			if a.IP.String() == r.Source {
				chosen = a
				break
			}
		}
		chosen.Gateway = r.Gateway
		return &chosen, nil
	}
	// Disconnected from the Internet but still on a LAN: prefer an actual
	// adapter (or the configured LAN bridge), never a Docker/guest bridge.
	for _, i := range interfaces {
		if addrs := candidates[i.Name]; len(addrs) > 0 && physical(i.Name) {
			return &addrs[0], nil
		}
	}
	return nil, ErrNoLAN
}

// ErrNoLAN: no adapter has an IPv4 address yet (for example Wi-Fi still connecting at boot).
var ErrNoLAN = errors.New("No active LAN IPv4 address")

func Detect() (*Uplink, error) {
	var routes []route
	var interfaces []iface
	// iproute2 is installed by the core component. This only queries the kernel.
	out, err := exec.Command("ip", "-j", "-4", "route", "show", "default").Output()
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(out, &routes); err != nil {
		return nil, err
	}
	out, err = exec.Command("ip", "-j", "-4", "addr", "show").Output()
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(out, &interfaces); err != nil {
		return nil, err
	}
	return selectUplink(routes, interfaces, physicalDev)
}

// ---------------------------------------------------------------------- IPv6 ---

type route6 struct {
	Dst     string `json:"dst"`
	Dev     string `json:"dev"`
	Gateway string `json:"gateway"`
	Metric  int    `json:"metric"`
}

// usable6 reports addresses a LAN client can reach: global, unique local and link-local,
// not still being checked for duplicates (tentative) or found duplicate.
func usable6(a address, flags map[string]bool) bool {
	ip := net.ParseIP(a.Local)
	return a.Family == "inet6" && ip != nil && ip.To4() == nil && !ip.IsLoopback() && !ip.IsMulticast() &&
		!ip.IsUnspecified() && (a.Scope == "global" || a.Scope == "link") && !flags["tentative"] && !flags["dadfailed"]
}

// selectNets6 returns the IPv6 networks directly on dev (from its on-link routes, not
// from address prefix lengths: DHCPv6 hands out /128 addresses) when dev has a usable
// IPv6 address. Link-local fe80::/10 is always included then.
func selectNets6(routes []route6, interfaces []iface6, dev string) []*net.IPNet {
	has := false
	for _, i := range interfaces {
		if i.Name != dev {
			continue
		}
		for _, a := range i.Addresses {
			has = has || usable6(a.address, a.flagSet())
		}
	}
	if !has {
		return nil
	}
	_, ll, _ := net.ParseCIDR("fe80::/10")
	out := []*net.IPNet{ll}
	seen := map[string]bool{ll.String(): true}
	for _, r := range routes {
		if r.Dev != dev || r.Gateway != "" || r.Dst == "" || r.Dst == "default" {
			continue
		}
		dst := r.Dst
		if !strings.Contains(dst, "/") {
			dst += "/128"
		}
		_, n, err := net.ParseCIDR(dst)
		if err != nil || n.IP.To4() != nil || n.IP.IsMulticast() || n.IP.IsLinkLocalUnicast() {
			continue
		}
		if ones, _ := n.Mask.Size(); ones < 16 { // never a whole address range
			continue
		}
		if !seen[n.String()] {
			seen[n.String()] = true
			out = append(out, n)
		}
	}
	return out
}

type address6 struct {
	address
	Tentative bool `json:"tentative"`
	DADFailed bool `json:"dadfailed"`
}

func (a address6) flagSet() map[string]bool {
	return map[string]bool{"tentative": a.Tentative, "dadfailed": a.DADFailed}
}

type iface6 struct {
	Name      string     `json:"ifname"`
	Flags     []string   `json:"flags"`
	Addresses []address6 `json:"addr_info"`
}

// select6 picks the LAN interface when there is no IPv4 LAN: the lowest-metric IPv6
// default route on a real adapter (or br0) with a global address.
func select6(routes []route6, interfaces []iface6, physical func(string) bool) string {
	global := map[string]bool{}
	for _, i := range interfaces {
		if !contains(i.Flags, "UP") || contains(i.Flags, "LOOPBACK") {
			continue
		}
		for _, a := range i.Addresses {
			if a.Scope == "global" && usable6(a.address, a.flagSet()) {
				global[i.Name] = true
			}
		}
	}
	sort.SliceStable(routes, func(i, j int) bool { return routes[i].Metric < routes[j].Metric })
	for _, r := range routes {
		if r.Dst == "default" && global[r.Dev] && physical(r.Dev) {
			return r.Dev
		}
	}
	names := make([]string, 0, len(global))
	for n := range global {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if physical(n) {
			return n
		}
	}
	return ""
}

func ipJSON(v any, args ...string) error {
	out, err := exec.Command("ip", append([]string{"-j"}, args...)...).Output()
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

func physicalDev(name string) bool {
	_, err := os.Stat(filepath.Join("/sys/class/net", name, "device"))
	return name == "br0" || err == nil
}

// DetectLAN finds the LAN for services clients connect to (SMB): the IPv4 uplink with the
// IPv6 networks on the same interface, or an IPv6-only LAN (IP and Net are nil then).
func DetectLAN() (*Uplink, error) {
	var routes []route6
	var ifaces []iface6
	up, err := Detect()
	if ipJSON(&routes, "-6", "route", "show") != nil || ipJSON(&ifaces, "-6", "addr", "show") != nil {
		return up, err // no IPv6 in this kernel: IPv4 only
	}
	if err == nil {
		up.Nets6 = selectNets6(routes, ifaces, up.Dev)
		return up, nil
	}
	dev := select6(routes, ifaces, physicalDev)
	if dev == "" {
		return nil, err
	}
	return &Uplink{Dev: dev, Nets6: selectNets6(routes, ifaces, dev)}, nil
}
