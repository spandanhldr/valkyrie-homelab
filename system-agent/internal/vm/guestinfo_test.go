package vm

import (
	"fmt"
	"testing"
)

func TestParseIfAddrWindows(t *testing.T) {
	out := ` Name                          MAC address          Protocol     Address
-------------------------------------------------------------------------------
 Ethernet                      52:54:00:50:78:51    ipv6         2401:4900:1c2a:8e1::5/64
 -                             -                    ipv6         fe80::1c3d:2a4b:9e/64
 -                             -                    ipv4         192.168.1.100/24
 Ethernet 2                    52:54:00:aa:bb:cc    ipv4         10.73.0.10/24
 Loopback Pseudo-Interface 1                        ipv6         ::1/128
 -                             -                    ipv4         127.0.0.1/8
`
	got := fmt.Sprint(parseIfAddr(out))
	if got != "[2401:4900:1c2a:8e1::5 192.168.1.100 10.73.0.10]" {
		t.Fatal(got)
	}
}

func TestGuestUsed(t *testing.T) {
	for _, c := range []struct {
		s    domStat
		want int64
	}{
		{domStat{available: 8 << 20, usable: 6 << 20, unused: 5 << 20}, 2 << 30}, // Linux: caches count as free
		{domStat{available: 8 << 20, unused: 5 << 20}, 3 << 30},                  // Windows balloon service
		{domStat{rss: 8 << 30}, 0},                                               // no statistics from the guest
		{domStat{available: 8 << 20, unused: 9 << 20}, 0},
	} {
		if got := c.s.guestUsed(); got != c.want {
			t.Errorf("%+v: %d", c.s, got)
		}
	}
}
