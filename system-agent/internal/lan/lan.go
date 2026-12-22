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
)

type Uplink struct {
	Dev     string
	IP      net.IP
	Net     *net.IPNet
	Gateway string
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
	return nil, errors.New("No active LAN IPv4 address")
}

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
	return selectUplink(routes, interfaces, func(name string) bool {
		_, err := os.Stat(filepath.Join("/sys/class/net", name, "device"))
		return name == "br0" || err == nil
	})
}
