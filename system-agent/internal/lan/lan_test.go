package lan

import "testing"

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
