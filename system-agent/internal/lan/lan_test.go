package lan

import (
	"strings"
	"testing"
)

func nic(name, ip string, prefix int) iface {
	return iface{Name: name, Flags: []string{"UP"}, Addresses: []address{
		{Family: "inet", Local: ip, PrefixLen: prefix, Scope: "global"},
	}}
}

func TestLiveUplink(t *testing.T) {
	physical := func(name string) bool { return name == "eth0" }
	for _, tc := range []struct {
		IP, subnet string
	}{
		{"192.168.1.100", "192.168.1.0/24"},
		{"192.168.29.42", "192.168.29.0/24"},
	} {
		up, err := selectUplink([]route{{Dev: "eth0"}}, []iface{
			nic("docker0", "172.17.0.1", 16), nic("eth0", tc.IP, 24),
		}, physical)
		if err != nil || up.IP.String() != tc.IP || up.Net.String() != tc.subnet {
			t.Fatalf("%+v %v, want %s %s", up, err, tc.IP, tc.subnet)
		}
	}
	up, err := selectUplink(nil, []iface{nic("eth0", "192.168.1.20", 24)}, physical)
	if err != nil || up.IP.String() != "192.168.1.20" {
		t.Fatalf("LAN without default route: %+v %v", up, err)
	}
	for _, i := range []iface{nic("docker0", "172.17.0.1", 16), nic("eth0", "192.168.1.20", 0)} {
		if _, err := selectUplink(nil, []iface{i}, physical); err == nil {
			t.Fatal("accepted non-LAN interface or unrestricted subnet")
		}
	}
}

func nic6(name string, addrs ...address6) iface6 {
	return iface6{Name: name, Flags: []string{"UP"}, Addresses: addrs}
}

func a6(ip string, prefix int, scope string) address6 {
	return address6{address: address{Family: "inet6", Local: ip, PrefixLen: prefix, Scope: scope}}
}

func TestIPv6Networks(t *testing.T) {
	routes := []route6{
		{Dst: "2401:4900:1c5a:abcd::/64", Dev: "wlan0"},
		{Dst: "fd12:3456:789a::/64", Dev: "wlan0"},
		{Dst: "fe80::/64", Dev: "wlan0"},
		{Dst: "fe80::/64", Dev: "docker0"},
		{Dst: "2401:4900:1c5a:abcd::99", Dev: "wlan0"}, // a single address (DHCPv6)
		{Dst: "default", Dev: "wlan0", Gateway: "fe80::1"},
		{Dst: "2000::/3", Dev: "wlan0", Gateway: "fe80::1"}, // routed elsewhere, not on the LAN
		{Dst: "::/0", Dev: "wlan0"},                         // never everything
		{Dst: "fd00:dead::/64", Dev: "docker0"},
	}
	ifaces := []iface6{
		nic6("wlan0", a6("2401:4900:1c5a:abcd::5", 64, "global"), a6("fe80::5", 64, "link")),
		nic6("docker0", a6("fe80::42", 64, "link")),
	}
	var got []string
	for _, n := range selectNets6(routes, ifaces, "wlan0") {
		got = append(got, n.String())
	}
	want := "fe80::/10 2401:4900:1c5a:abcd::/64 fd12:3456:789a::/64 2401:4900:1c5a:abcd::99/128"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v\nwant %s", got, want)
	}
	// No usable IPv6 address on the interface (or only one still being checked): none.
	tent := a6("2401::5", 64, "global")
	tent.Tentative = true
	for _, i := range [][]iface6{{nic6("wlan0")}, {nic6("wlan0", tent)}} {
		if n := selectNets6(routes, i, "wlan0"); n != nil {
			t.Fatal("networks without a usable address", n)
		}
	}
	// IPv6-only LAN: the default route's interface, never a container bridge.
	phys := func(n string) bool { return n == "wlan0" || n == "eth0" }
	if d := select6(routes, ifaces, phys); d != "wlan0" {
		t.Fatal(d)
	}
	if d := select6([]route6{{Dst: "default", Dev: "docker0"}}, []iface6{nic6("docker0", a6("2001:db8::1", 64, "global"))}, phys); d != "" {
		t.Fatal("container bridge chosen", d)
	}
	if d := select6(nil, []iface6{nic6("eth0", a6("fe80::1", 64, "link"))}, phys); d != "" {
		t.Fatal("link-local only is not a LAN uplink", d)
	}
}
