package vm

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// Each VM has one libvirt nwfilter, "valkyrie-vm-<name>", referenced by the network
// cards that have the firewall ticked. Changing the rules applies at once to running VMs.
// Direction "in" is traffic to the VM, "out" traffic from it. Rules carry no explicit
// connection state, so libvirt makes them stateful: replies to an accepted connection
// pass in the other direction. Whatever no rule accepts is dropped by libvirt.

func FilterName(vm string) string { return "valkyrie-vm-" + vm }

var portRE = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)

// CheckFirewall cleans and validates firewall settings.
func CheckFirewall(fw *Firewall) error {
	if fw.PolicyIn == "" {
		fw.PolicyIn = "accept"
	}
	if fw.PolicyOut == "" {
		fw.PolicyOut = "accept"
	}
	if (fw.PolicyIn != "accept" && fw.PolicyIn != "drop") || (fw.PolicyOut != "accept" && fw.PolicyOut != "drop") {
		return errors.New("Default policy: accept or drop.")
	}
	if len(fw.Rules) > 100 {
		return errors.New("Up to 100 firewall rules.")
	}
	if fw.Rules == nil {
		fw.Rules = []Rule{}
	}
	for i := range fw.Rules {
		r := &fw.Rules[i]
		what := fmt.Sprintf("Rule %d", i+1)
		if r.Dir != "in" && r.Dir != "out" {
			return fmt.Errorf("%s: direction in or out.", what)
		}
		if r.Action != "accept" && r.Action != "drop" && r.Action != "reject" {
			return fmt.Errorf("%s: action accept, drop or reject.", what)
		}
		if r.Proto != "all" && r.Proto != "tcp" && r.Proto != "udp" && r.Proto != "icmp" {
			return fmt.Errorf("%s: protocol all, TCP, UDP or ICMP.", what)
		}
		r.Port = strings.ReplaceAll(strings.TrimSpace(r.Port), ":", "-")
		if r.Port != "" {
			if r.Proto != "tcp" && r.Proto != "udp" {
				return fmt.Errorf("%s: ports need TCP or UDP.", what)
			}
			if !portRE.MatchString(r.Port) {
				return fmt.Errorf("%s: port like 22 or 8000-8100.", what)
			}
			a, b, _ := strings.Cut(r.Port, "-")
			lo, _ := strconv.Atoi(a)
			hi := lo
			if b != "" {
				hi, _ = strconv.Atoi(b)
			}
			if lo < 1 || hi > 65535 || hi < lo {
				return fmt.Errorf("%s: ports 1 to 65535.", what)
			}
		}
		r.Addr = strings.TrimSpace(r.Addr)
		if r.Addr != "" {
			if ip := net.ParseIP(r.Addr); ip != nil && ip.To4() != nil {
				r.Addr = ip.To4().String()
			} else if _, n, err := net.ParseCIDR(r.Addr); err == nil && n.IP.To4() != nil {
				r.Addr = n.String()
			} else {
				return fmt.Errorf("%s: IPv4 address or network like 192.168.1.0/24.", what)
			}
		}
		if len(r.Comment) > 100 || strings.ContainsAny(r.Comment, "\n\r") {
			return fmt.Errorf("%s: comment up to 100 characters on one line.", what)
		}
	}
	return nil
}

// filterXML builds the nwfilter. A disabled firewall is an empty filter (everything passes).
func filterXML(vm string, fw Firewall) string {
	f := El("filter", "name", FilterName(vm), "chain", "root")
	if !fw.Enabled {
		return f.String()
	}
	if fw.AntiSpoof {
		f.Add(El("filterref", "filter", "clean-traffic"))
	}
	// DHCP replies and ARP always pass, or the VM loses its address.
	f.Add(El("rule", "action", "accept", "direction", "in", "priority", "100").With(El("udp", "srcportstart", "67", "dstportstart", "68")))
	f.Add(El("rule", "action", "accept", "direction", "out", "priority", "100").With(El("udp", "srcportstart", "68", "dstportstart", "67")))
	for i, r := range fw.Rules {
		if !r.Enabled {
			continue
		}
		proto := r.Proto
		attrs := []string{}
		if r.Addr != "" {
			ip, mask := r.Addr, "32"
			if a, b, ok := strings.Cut(r.Addr, "/"); ok {
				ip, mask = a, b
			}
			if r.Dir == "in" {
				attrs = append(attrs, "srcipaddr", ip, "srcipmask", mask)
			} else {
				attrs = append(attrs, "dstipaddr", ip, "dstipmask", mask)
			}
		}
		if r.Port != "" {
			a, b, _ := strings.Cut(r.Port, "-")
			attrs = append(attrs, "dstportstart", a)
			if b != "" {
				attrs = append(attrs, "dstportend", b)
			}
		}
		// No explicit state: libvirt then adds the matching rule for replies itself.
		if r.Comment != "" {
			attrs = append(attrs, "comment", r.Comment)
		}
		f.Add(El("rule", "action", r.Action, "direction", r.Dir, "priority", strconv.Itoa(200+i)).With(El(proto, attrs...)))
	}
	for _, p := range []struct{ dir, policy string }{{"in", fw.PolicyIn}, {"out", fw.PolicyOut}} {
		if p.policy == "accept" {
			// No state: every packet in this direction passes (libvirt drops what no rule matches).
			f.Add(El("rule", "action", "accept", "direction", p.dir, "priority", "900").With(El("all")))
			f.Add(El("rule", "action", "accept", "direction", p.dir, "priority", "900").With(El("all-ipv6")))
		} else {
			// Replies to connections accepted in the other direction still pass.
			f.Add(El("rule", "action", "accept", "direction", p.dir, "priority", "900").With(El("all", "state", "ESTABLISHED,RELATED")))
			f.Add(El("rule", "action", "drop", "direction", p.dir, "priority", "1000").With(El("all")))
			f.Add(El("rule", "action", "drop", "direction", p.dir, "priority", "1000").With(El("all-ipv6")))
		}
	}
	return f.String()
}

// defineFilter (re)defines a VM's filter; libvirt updates running VMs at once. An
// existing filter keeps its UUID (libvirt refuses a redefinition with another one).
func (m *Manager) defineFilter(vm string, fw Firewall) error {
	x := filterXML(vm, fw)
	if out, err := virsh("nwfilter-dumpxml", FilterName(vm)); err == nil {
		if old, err := ParseXML([]byte(out)); err == nil {
			if u := text(old, "uuid"); u != "" {
				if n, err := ParseXML([]byte(x)); err == nil {
					n.Children = append([]*Node{El("uuid").WithText(u)}, n.Children...)
					x = n.String()
				}
			}
		}
	}
	return m.withXMLFile(x, func(p string) error {
		_, err := virsh("nwfilter-define", p)
		return err
	})
}

// Firewall returns a VM's firewall settings and which cards use it.
func (m *Manager) Firewall(name string) (Firewall, []NIC, error) {
	dom, _, err := m.load(name)
	if err != nil {
		return Firewall{}, nil, err
	}
	return readMeta(dom).Firewall, m.hardware(dom).NICs, nil
}

// SetFirewall saves the rules and which cards are filtered. Rules apply at once; adding
// or removing a card's filter applies at once too when libvirt can update the running card.
func (m *Manager) SetFirewall(name string, fw Firewall, cards map[string]bool) error {
	if err := CheckFirewall(&fw); err != nil {
		return err
	}
	if err := m.setBusy(name, "saving the firewall"); err != nil {
		return err
	}
	defer m.setBusy(name, "")
	dom, f, err := m.load(name)
	if err != nil {
		return err
	}
	meta := readMeta(dom)
	meta.Firewall = fw
	running := m.Running(name)
	var live []*Node
	for _, i := range dom.Find("devices").All("interface") {
		mn := i.Find("mac")
		if mn == nil {
			continue
		}
		mac := strings.ToLower(mn.Attr("address"))
		on, given := cards[mac]
		if !given {
			continue
		}
		had := i.Find("filterref") != nil
		i.RemoveAll("filterref")
		if on {
			i.Add(El("filterref", "filter", FilterName(name)))
		}
		if nm := meta.NICs[mac]; nm != nil {
			nm.Firewall = on
		}
		if running && had != on {
			live = append(live, i)
		}
	}
	writeMeta(dom, meta)
	if err := m.defineFilter(name, fw); err != nil {
		return err
	}
	if err := m.define(dom, f.path, false); err != nil {
		return err
	}
	var errs []string
	for _, i := range live {
		ldom, err := dumpXML(name, false)
		if err != nil {
			break
		}
		// Update the running card with the same device as libvirt knows it, plus the new filter.
		mac := i.Find("mac").Attr("address")
		for _, li := range ldom.Find("devices").All("interface") {
			if lm := li.Find("mac"); lm != nil && strings.EqualFold(lm.Attr("address"), mac) {
				li.RemoveAll("filterref")
				if i.Find("filterref") != nil {
					li.Add(El("filterref", "filter", FilterName(name)))
				}
				err := m.withXMLFile(li.String(), func(p string) error {
					_, err := virsh("update-device", name, p, "--live")
					return err
				})
				if err != nil {
					errs = append(errs, err.Error())
				}
			}
		}
	}
	if len(errs) > 0 {
		m.mu.Lock()
		m.pending[name] = true
		m.mu.Unlock()
		return errors.New("Saved. The rules are active; turning the firewall on or off for a card applies after the VM restarts (" + errs[0] + ")")
	}
	return nil
}
