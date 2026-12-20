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
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Networking
//
//   nat       libvirt network "valkyrie" (vkbr0, 10.73.0.0/24) in "open" mode: libvirt runs
//             DHCP/DNS but adds no firewall rules; Valkyrie adds masquerading and port
//             forwards itself (chains VKVM-*), so forwards work with any libvirt firewall
//             backend and next to Docker.
//   internal  libvirt network "valkyrie-internal" (vkbr1, 10.74.0.0/24): VMs and the host
//             only, never routed elsewhere.
//   bridge    br0 (vm/bridge.sh): the VM is a device on the LAN. Ethernet only.
//   routed    a tap with proxy ARP and a /32 route: the VM gets a LAN address you choose,
//             also over Wi-Fi.

const (
	natSubnet = "10.73.0"
	intSubnet = "10.74.0"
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

func TapName(key string) string {
	h := sha1.Sum([]byte(key))
	return "vv" + hex.EncodeToString(h[:])[:10]
}

var tapRE = regexp.MustCompile(`^vv[0-9a-f]{10}$`)

func sysctl(key string, value string) error {
	return os.WriteFile("/proc/sys/"+strings.ReplaceAll(key, ".", "/"), []byte(value), 0o644)
}

// qemuUser is the account libvirt runs QEMU as (qemu.conf), the owner of routed taps.
func qemuUser() string {
	if data, err := os.ReadFile("/etc/libvirt/qemu.conf"); err == nil {
		re := regexp.MustCompile(`(?m)^\s*user\s*=\s*"([^"]+)"`)
		if mm := re.FindStringSubmatch(string(data)); mm != nil {
			return mm[1]
		}
	}
	for _, u := range []string{"qemu", "libvirt-qemu"} {
		if _, err := run("id", u); err == nil {
			return u
		}
	}
	return "root"
}

// ------------------------------------------------------------ validation ---

// others returns every other VM's metadata (for duplicate checks).
func (m *Manager) others(name string) map[string]*Meta {
	out := map[string]*Meta{}
	for _, f := range m.dirs() {
		n := filepath.Base(f.path)
		if n == name {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.path, "domain.xml"))
		if err != nil {
			continue
		}
		if dom, err := ParseXML(data); err == nil {
			out[n] = readMeta(dom)
		}
	}
	return out
}

func (m *Manager) checkNetwork(hw *Hardware) error {
	caps := m.Capabilities()
	others := m.others(hw.Name)
	seen := map[string]bool{}
	ips := map[string]bool{}
	for i := range hw.NICs {
		n := &hw.NICs[i]
		switch n.Mode {
		case "nat":
			if len(n.Forwards) > 32 {
				return errors.New("Up to 32 port forwards per network card.")
			}
			clean := []Forward{}
			for _, f := range n.Forwards {
				key := f.Proto + ":" + strconv.Itoa(f.Host)
				if (f.Proto != "tcp" && f.Proto != "udp") || f.Host < 1024 || f.Host > 65535 || f.Guest < 1 || f.Guest > 65535 || reservedPorts[f.Host] || seen[key] {
					return fmt.Errorf("Port forward %d: use a free host port from 1024 to 65535 (not 9443 to 9447), once per protocol.", f.Host)
				}
				seen[key] = true
				clean = append(clean, f)
			}
			n.Forwards = clean
		case "routed":
			if caps.Net.Subnet == nil {
				return errors.New("No network uplink found for a routed address.")
			}
			_, subnet, _ := net.ParseCIDR(*caps.Net.Subnet)
			ip := net.ParseIP(n.IP).To4()
			if ip == nil {
				return errors.New("Routed LAN IP: enter a free address in " + *caps.Net.Subnet)
			}
			bcast := make(net.IP, 4)
			for i := range bcast {
				bcast[i] = subnet.IP.To4()[i] | ^subnet.Mask[i]
			}
			gw := ""
			if caps.Net.Gateway != nil {
				gw = *caps.Net.Gateway
			}
			if !subnet.Contains(ip) || ip.Equal(subnet.IP) || ip.Equal(bcast) || ip.String() == *caps.Net.HostIP || ip.String() == gw || ips[ip.String()] {
				return fmt.Errorf("Routed LAN IP must be a free address in %s, not the server or router.", subnet)
			}
			ips[ip.String()] = true
			n.IP = ip.String()
		}
	}
	for other, meta := range others {
		for _, nm := range meta.NICs {
			for _, f := range nm.Forwards {
				if seen[f.Proto+":"+strconv.Itoa(f.Host)] {
					return fmt.Errorf("Port %d/%s is already forwarded to VM %s.", f.Host, f.Proto, other)
				}
			}
			if nm.Mode == "routed" && ips[nm.IP] {
				return fmt.Errorf("%s is already assigned to VM %s.", nm.IP, other)
			}
		}
	}
	return nil
}

// assignNATIPs gives every NAT card a fixed address (DHCP reservation) so port forwards
// have a target.
func (m *Manager) assignNATIPs(dom *Node, name string) {
	meta := readMeta(dom)
	taken := map[string]bool{}
	for _, om := range m.others(name) {
		for _, nm := range om.NICs {
			if nm.Mode == "nat" && nm.IP != "" {
				taken[nm.IP] = true
			}
		}
	}
	changed := false
	macs := make([]string, 0, len(meta.NICs))
	for mac := range meta.NICs {
		macs = append(macs, mac)
	}
	sortStrings(macs)
	for _, mac := range macs {
		nm := meta.NICs[mac]
		if nm.Mode != "nat" {
			continue
		}
		valid := strings.HasPrefix(nm.IP, natSubnet+".") && !taken[nm.IP]
		if valid {
			last, _ := strconv.Atoi(strings.TrimPrefix(nm.IP, natSubnet+"."))
			valid = last >= 10 && last <= 99
		}
		if !valid {
			nm.IP = ""
			for i := 10; i <= 99; i++ {
				ip := fmt.Sprintf("%s.%d", natSubnet, i)
				if !taken[ip] {
					nm.IP = ip
					break
				}
			}
			changed = true
		}
		taken[nm.IP] = true
	}
	if changed {
		writeMeta(dom, meta)
	}
}

// ------------------------------------------------------------ libvirt nets ---

func netXML(name, bridge, subnet string, open bool) string {
	fwd := ""
	if open {
		fwd = "<forward mode='open'/>"
	}
	return fmt.Sprintf(`<network>
  <name>%s</name>
  %s
  <bridge name='%s' stp='on' delay='0'/>
  <ip address='%s.1' netmask='255.255.255.0'>
    <dhcp><range start='%s.100' end='%s.254'/></dhcp>
  </ip>
</network>`, name, fwd, bridge, subnet, subnet, subnet)
}

// ensureNetworks defines and starts Valkyrie's two libvirt networks.
func (m *Manager) ensureNetworks() {
	for _, n := range []struct {
		name, bridge, subnet string
		open                 bool
	}{{NATNet, NATBridge, natSubnet, true}, {IntNet, IntBridge, intSubnet, false}} {
		if _, err := virsh("net-info", n.name); err != nil {
			err := m.withXMLFile(netXML(n.name, n.bridge, n.subnet, n.open), func(p string) error {
				_, err := virsh("net-define", p)
				return err
			})
			if err != nil {
				log.Printf("VM network %s: %v", n.name, err)
				continue
			}
		}
		if out, _ := virsh("net-info", n.name); !strings.Contains(out, "Active:         yes") && !regexp.MustCompile(`Active:\s+yes`).MatchString(out) {
			if _, err := virsh("net-start", n.name); err != nil {
				log.Printf("VM network %s: %v", n.name, err)
			}
		}
	}
}

// syncNetworks makes the DHCP reservations of the NAT network match the VMs.
func (m *Manager) syncNetworks() {
	want := map[string]string{} // mac → ip
	names := map[string]string{}
	for name, meta := range m.others("") {
		for mac, nm := range meta.NICs {
			if nm.Mode == "nat" && nm.IP != "" {
				want[mac], names[mac] = nm.IP, name
			}
		}
	}
	out, err := virsh("net-dumpxml", NATNet, "--inactive")
	if err != nil {
		return
	}
	cur, err := ParseXML([]byte(out))
	if err != nil {
		return
	}
	have := map[string]string{}
	if d := cur.Find("ip/dhcp"); d != nil {
		for _, h := range d.All("host") {
			have[strings.ToLower(h.Attr("mac"))] = h.Attr("ip")
		}
	}
	active := false
	if info, _ := virsh("net-info", NATNet); regexp.MustCompile(`Active:\s+yes`).MatchString(info) {
		active = true
	}
	update := func(op, mac, ip, name string) {
		host := fmt.Sprintf("<host mac='%s' ip='%s'/>", mac, ip)
		if name != "" && op == "add-last" {
			host = fmt.Sprintf("<host mac='%s' name='%s' ip='%s'/>", mac, name, ip)
		}
		args := []string{"net-update", NATNet, op, "ip-dhcp-host", host, "--config"}
		if active {
			args = append(args, "--live")
		}
		if _, err := virsh(args...); err != nil {
			log.Printf("NAT reservation %s %s: %v", mac, ip, err)
		}
	}
	for mac, ip := range have {
		if want[mac] != ip {
			update("delete", mac, ip, "")
		}
	}
	// libvirt matches reservations by host name too, so a VM with several NAT cards gives
	// its name to one card only (the lowest MAC, so it stays the same between runs).
	macs := make([]string, 0, len(want))
	for mac := range want {
		macs = append(macs, mac)
	}
	sort.Strings(macs)
	named := map[string]bool{}
	for _, mac := range macs {
		name := names[mac]
		if named[name] {
			name = ""
		}
		named[names[mac]] = true
		if have[mac] != want[mac] {
			update("add-last", mac, want[mac], name)
		}
	}
}

// ------------------------------------------------------------ routed taps ---

// netUp prepares what libvirt does not manage: networks being up, and routed taps.
func (m *Manager) netUp(name string, dom *Node) error {
	m.ensureNetworks()
	meta := readMeta(dom)
	for _, i := range dom.Find("devices").All("interface") {
		if i.Attr("type") != "ethernet" {
			continue
		}
		mac := ""
		if mn := i.Find("mac"); mn != nil {
			mac = strings.ToLower(mn.Attr("address"))
		}
		t := i.Find("target")
		nm := meta.NICs[mac]
		if t == nil || nm == nil || nm.Mode != "routed" || !tapRE.MatchString(t.Attr("dev")) {
			continue // a hand-written ethernet interface: libvirt handles it
		}
		if err := m.routedUp(name, t.Attr("dev"), mac, nm.IP); err != nil {
			m.netDown(name, dom)
			return err
		}
	}
	return nil
}

func (m *Manager) routedUp(name, tap, mac, vmIP string) error {
	run(IP, "link", "del", tap)
	if _, err := run(IP, "tuntap", "add", "dev", tap, "mode", "tap", "user", qemuUser()); err != nil {
		return err
	}
	up, err := uplink()
	if err != nil {
		run(IP, "link", "del", tap)
		return err
	}
	prefix, _ := up.Net.Mask.Size()
	for _, s := range [][]string{
		{IP, "addr", "add", fmt.Sprintf("%s/%d", up.IP, prefix), "dev", tap, "noprefixroute"},
		{IP, "link", "set", tap, "up"},
		{IP, "route", "replace", vmIP + "/32", "dev", tap},
	} {
		if _, err := run(s...); err != nil {
			run(IP, "link", "del", tap)
			return err
		}
	}
	sysctl("net.ipv4.ip_forward", "1")
	sysctl("net.ipv4.conf."+up.Dev+".proxy_arp", "1")
	sysctl("net.ipv4.conf."+tap+".proxy_arp", "1")
	sysctl("net.ipv4.conf."+tap+".rp_filter", "0")
	router := up.Gateway
	if router == "" {
		router = up.IP.String()
	}
	dir := filepath.Join(m.Paths.Sockets(), tap)
	os.MkdirAll(dir, 0o700)
	logf, _ := os.OpenFile(filepath.Join(dir, "dhcp.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	dhcp := exec.Command("dnsmasq", "-k", "--conf-file=/dev/null", "--port=0", "--interface="+tap, "--bind-interfaces",
		"--except-interface=lo", fmt.Sprintf("--dhcp-range=%s,%s,%s,12h", vmIP, vmIP, net.IP(up.Net.Mask).String()),
		fmt.Sprintf("--dhcp-host=%s,%s", mac, vmIP), "--dhcp-option=option:router,"+router,
		"--dhcp-option=option:dns-server,"+router, "--dhcp-leasefile="+filepath.Join(dir, "dhcp.leases"), "--log-facility=-",
		"--pid-file="+filepath.Join(dir, "dnsmasq.pid"))
	dhcp.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	dhcp.Stderr = logf
	dhcp.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := dhcp.Start(); err != nil {
		log.Printf("dnsmasq for %s: %v", name, err)
	} else {
		go func() { dhcp.Wait(); logf.Close() }()
	}
	return nil
}

// netDown removes routed taps and their DHCP servers (safe to call more than once).
func (m *Manager) netDown(name string, dom *Node) {
	for _, i := range dom.Find("devices").All("interface") {
		t := i.Find("target")
		if i.Attr("type") != "ethernet" || t == nil || !tapRE.MatchString(t.Attr("dev")) {
			continue
		}
		tap := t.Attr("dev")
		dir := filepath.Join(m.Paths.Sockets(), tap)
		if b, err := os.ReadFile(filepath.Join(dir, "dnsmasq.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		run(IP, "link", "del", tap) // also removes its address and route
		os.RemoveAll(dir)
	}
}

// ------------------------------------------------------- host firewall rules ---

var iptablesMissing bool

func ipt(args ...string) error {
	path, err := exec.LookPath("iptables")
	if err != nil {
		if !iptablesMissing {
			log.Printf("iptables is not installed: VM port forwards and NAT are unavailable")
			iptablesMissing = true
		}
		return err
	}
	_, err = run(append([]string{path, "-w", "5"}, args...)...)
	return err
}

func chain(table, name string, jumpsFrom ...string) {
	if ipt("-t", table, "-n", "-L", name) != nil {
		ipt("-t", table, "-N", name)
	}
	ipt("-t", table, "-F", name)
	for _, from := range jumpsFrom {
		if ipt("-t", table, "-n", "-L", from) != nil {
			continue // DOCKER-USER exists only while Docker runs
		}
		if ipt("-t", table, "-C", from, "-j", name) != nil {
			ipt("-t", table, "-I", from, "1", "-j", name)
		}
	}
}

// reconcileFirewall rebuilds Valkyrie's VM chains from the VMs' settings: forwarding for
// the VM networks (Docker sets FORWARD to DROP), masquerading and port forwards.
func (m *Manager) reconcileFirewall() {
	if _, err := exec.LookPath("iptables"); err != nil {
		return
	}
	sysctl("net.ipv4.ip_forward", "1")
	chain("filter", "VKVM-FWD", "FORWARD", "DOCKER-USER")
	for _, r := range [][]string{
		{"-i", IntBridge, "-o", IntBridge, "-j", "ACCEPT"},
		{"-i", IntBridge, "-j", "REJECT"}, {"-o", IntBridge, "-j", "REJECT"},
		{"-i", NATBridge, "-j", "ACCEPT"}, {"-o", NATBridge, "-j", "ACCEPT"},
		{"-i", "vv+", "-j", "ACCEPT"}, {"-o", "vv+", "-j", "ACCEPT"},
	} {
		ipt(append([]string{"-t", "filter", "-A", "VKVM-FWD"}, r...)...)
	}
	if b, err := os.ReadFile("/proc/sys/net/bridge/bridge-nf-call-iptables"); err == nil && strings.TrimSpace(string(b)) == "1" {
		ipt("-t", "filter", "-A", "VKVM-FWD", "-i", Bridge, "-o", Bridge, "-j", "ACCEPT")
	}
	chain("nat", "VKVM-POST", "POSTROUTING")
	ipt("-t", "nat", "-A", "VKVM-POST", "-s", natSubnet+".0/24", "!", "-d", natSubnet+".0/24", "-j", "MASQUERADE")
	chain("nat", "VKVM-PRE", "PREROUTING", "OUTPUT")
	lan := m.lanIP()
	for name, meta := range m.others("") {
		for _, nm := range meta.NICs {
			if nm.Mode != "nat" || nm.IP == "" {
				continue
			}
			for _, f := range nm.Forwards {
				err := ipt("-t", "nat", "-A", "VKVM-PRE", "-d", lan, "-p", f.Proto, "--dport", strconv.Itoa(f.Host),
					"-m", "comment", "--comment", "valkyrie vm "+name, "-j", "DNAT", "--to-destination", fmt.Sprintf("%s:%d", nm.IP, f.Guest))
				if err != nil {
					log.Printf("Port forward %d for %s: %v", f.Host, name, err)
				}
			}
		}
	}
	// Leftovers of the earlier QEMU-only manager.
	CleanupStale()
}

// CleanupStale removes single ACCEPT rules for taps left by the earlier manager.
func CleanupStale() {
	path, err := exec.LookPath("iptables")
	if err != nil {
		return
	}
	rule := regexp.MustCompile(`^-A (\S+) -([io]) (vv[0-9a-f]{10}) -j ACCEPT$`)
	for _, ch := range []string{"DOCKER-USER", "FORWARD"} {
		out, err := run(path, "-S", ch)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			if mm := rule.FindStringSubmatch(strings.TrimSpace(line)); mm != nil {
				run(path, "-D", mm[1], "-"+mm[2], mm[3], "-j", "ACCEPT")
			}
		}
	}
}
