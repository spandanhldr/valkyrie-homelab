package vm

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

type Uplink struct {
	Dev     string
	IP      net.IP
	Net     *net.IPNet
	Gateway string
}

// uplink returns the interface, address and gateway of the default IPv4 route.
func uplink() (*Uplink, error) {
	out, err := run(IP, "-4", "route", "show", "default")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(out)
	u := &Uplink{}
	for i := 0; i+1 < len(f); i++ {
		switch f[i] {
		case "dev":
			if u.Dev == "" {
				u.Dev = f[i+1]
			}
		case "via":
			if u.Gateway == "" {
				u.Gateway = f[i+1]
			}
		}
	}
	if u.Dev == "" {
		return nil, errors.New("No default route")
	}
	iface, err := net.InterfaceByName(u.Dev)
	if err != nil {
		return nil, err
	}
	addrs, _ := iface.Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			u.IP = ipn.IP.To4()
			u.Net = &net.IPNet{IP: ipn.IP.Mask(ipn.Mask), Mask: ipn.Mask}
			return u, nil
		}
	}
	return nil, errors.New("No IPv4 address on " + u.Dev)
}

func (m *Manager) lanIP() string {
	if b, err := os.ReadFile(m.Paths.LANIPFile); err == nil {
		if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil {
			return ip.String()
		}
	}
	if u, err := uplink(); err == nil {
		return u.IP.String()
	}
	return "127.0.0.1"
}

func TapName(name string) string {
	h := sha1.Sum([]byte(name))
	return "vv" + hex.EncodeToString(h[:])[:10]
}

var tapRE = regexp.MustCompile(`^vv[0-9a-f]{10}$`)

func sysctl(key string, value string) error {
	return os.WriteFile("/proc/sys/"+strings.ReplaceAll(key, ".", "/"), []byte(value), 0o644)
}

// firewall allows VM traffic in DOCKER-USER (Docker sets FORWARD to DROP) or FORWARD.
func firewall(action string, rule ...string) {
	ipt, err := exec.LookPath("iptables")
	if err != nil {
		return
	}
	chain := "FORWARD"
	if _, err := run(ipt, "-n", "-L", "DOCKER-USER"); err == nil {
		chain = "DOCKER-USER"
	}
	_, err = run(append([]string{ipt, "-C", chain}, rule...)...)
	exists := err == nil
	switch {
	case action == "add" && !exists:
		if _, err := run(append([]string{ipt, "-I", chain}, rule...)...); err != nil {
			log.Printf("firewall: %v", err)
		}
	case action == "del" && exists:
		run(append([]string{ipt, "-D", chain}, rule...)...)
	}
}

// netUp prepares host networking and returns QEMU arguments and a cleanup function.
func (m *Manager) netUp(c *Config, sockdir string) ([]string, func(), error) {
	model := "virtio-net-pci"
	if c.OS == "windows" { // Windows has an inbox driver for Intel e1000e but none for virtio
		model = "e1000e"
	}
	device := []string{"-device", fmt.Sprintf("%s,netdev=n0,mac=%s", model, c.MAC)}
	nothing := func() {}
	switch c.Network.Mode {
	case "none":
		return nil, nothing, nil
	case "nat":
		ip := m.lanIP()
		netdev := "user,id=n0"
		for _, f := range c.Network.Forwards {
			netdev += fmt.Sprintf(",hostfwd=%s:%s:%d-:%d", f.Proto, ip, f.Host, f.Guest)
		}
		return append([]string{"-netdev", netdev}, device...), nothing, nil
	}
	tap := TapName(c.Name)
	run(IP, "link", "del", tap)
	if _, err := run(IP, "tuntap", "add", "dev", tap, "mode", "tap", "user", VMUser); err != nil {
		return nil, nil, err
	}
	vhost := ""
	if _, err := os.Stat("/dev/vhost-net"); err == nil {
		vhost = ",vhost=on"
	}
	args := append([]string{"-netdev", fmt.Sprintf("tap,id=n0,ifname=%s,script=no,downscript=no%s", tap, vhost)}, device...)
	delTap := func() { run(IP, "link", "del", tap) }
	if c.Network.Mode == "bridge" {
		if _, err := run(IP, "link", "set", tap, "master", Bridge, "up"); err != nil {
			delTap()
			return nil, nil, err
		}
		if b, err := os.ReadFile("/proc/sys/net/bridge/bridge-nf-call-iptables"); err == nil && strings.TrimSpace(string(b)) == "1" {
			firewall("add", "-i", Bridge, "-o", Bridge, "-j", "ACCEPT")
		}
		return args, delTap, nil
	}
	// Routed LAN IP with proxy ARP: works over Wi-Fi, where a layer-2 bridge cannot.
	up, err := uplink()
	if err != nil {
		delTap()
		return nil, nil, err
	}
	prefix, _ := up.Net.Mask.Size()
	vmIP := c.Network.IP
	steps := [][]string{
		{IP, "addr", "add", fmt.Sprintf("%s/%d", up.IP, prefix), "dev", tap, "noprefixroute"},
		{IP, "link", "set", tap, "up"},
		{IP, "route", "replace", vmIP + "/32", "dev", tap},
	}
	for _, s := range steps {
		if _, err := run(s...); err != nil {
			delTap()
			return nil, nil, err
		}
	}
	sysctl("net.ipv4.ip_forward", "1")
	sysctl("net.ipv4.conf."+up.Dev+".proxy_arp", "1")
	sysctl("net.ipv4.conf."+tap+".proxy_arp", "1")
	sysctl("net.ipv4.conf."+tap+".rp_filter", "0")
	firewall("add", "-i", tap, "-j", "ACCEPT")
	firewall("add", "-o", tap, "-j", "ACCEPT")
	router := up.Gateway
	if router == "" {
		router = up.IP.String()
	}
	mask := net.IP(up.Net.Mask).String()
	logf, _ := os.OpenFile(filepath.Join(sockdir, "dhcp.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	dhcp := exec.Command("dnsmasq", "-k", "--conf-file=/dev/null", "--port=0", "--interface="+tap, "--bind-interfaces",
		"--except-interface=lo", fmt.Sprintf("--dhcp-range=%s,%s,%s,12h", vmIP, vmIP, mask),
		fmt.Sprintf("--dhcp-host=%s,%s", c.MAC, vmIP), "--dhcp-option=option:router,"+router,
		"--dhcp-option=option:dns-server,"+router, "--dhcp-leasefile="+filepath.Join(sockdir, "dhcp.leases"), "--log-facility=-")
	dhcp.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	dhcp.Stderr = logf
	dhcp.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := dhcp.Start(); err != nil {
		log.Printf("dnsmasq for %s: %v", c.Name, err)
		dhcp = nil
	} else {
		go dhcp.Wait()
	}
	cleanup := func() {
		if dhcp != nil && dhcp.Process != nil {
			dhcp.Process.Signal(syscall.SIGTERM)
		}
		if logf != nil {
			logf.Close()
		}
		firewall("del", "-i", tap, "-j", "ACCEPT")
		firewall("del", "-o", tap, "-j", "ACCEPT")
		run(IP, "route", "del", vmIP+"/32", "dev", tap)
		delTap()
	}
	return args, cleanup, nil
}

// CleanupStale removes taps and firewall rules left over after a crash or power cut.
func CleanupStale() {
	if entries, err := os.ReadDir("/sys/class/net"); err == nil {
		for _, e := range entries {
			if tapRE.MatchString(e.Name()) {
				run(IP, "link", "del", e.Name())
			}
		}
	}
	ipt, err := exec.LookPath("iptables")
	if err != nil {
		return
	}
	rule := regexp.MustCompile(`^-A (\S+) -([io]) (vv[0-9a-f]{10}) -j ACCEPT$`)
	for _, chain := range []string{"DOCKER-USER", "FORWARD"} {
		out, err := run(ipt, "-S", chain)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			if m := rule.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				run(ipt, "-D", m[1], "-"+m[2], m[3], "-j", "ACCEPT")
			}
		}
	}
}
