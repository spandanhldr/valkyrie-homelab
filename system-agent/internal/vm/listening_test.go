package vm

import (
	"fmt"
	"testing"
)

func TestParseNetstatAnyLanguage(t *testing.T) {
	out := `
Aktive Verbindungen

  Proto  Lokale Adresse         Remoteadresse          Status
  TCP    0.0.0.0:135            0.0.0.0:0              ABHÖREN
  TCP    0.0.0.0:8080           0.0.0.0:0              ABHÖREN
  TCP    127.0.0.1:9050         0.0.0.0:0              ABHÖREN
  TCP    192.168.1.100:139      0.0.0.0:0              ABHÖREN
  TCP    192.168.1.100:49710    20.42.65.92:443        HERGESTELLT
  TCP    [::]:3389              [::]:0                 ABHÖREN
  TCP    [::1]:5000             [::]:0                 ABHÖREN
  UDP    0.0.0.0:5353           *:*
`
	if got := fmt.Sprint(parseNetstat(out)); got != "[135 139 3389 8080]" {
		t.Fatal(got)
	}
}

func TestParseProcNet(t *testing.T) {
	out := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0CEA 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 100 0 0 10 0
   2: 6401A8C0:0016 0201A8C0:D2F0 01 00000000:00000000 00:00000000 00000000     0        0 3 1 0000000000000000 100 0 0 10 0
  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:2382 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:1388 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 5 1 0000000000000000 100 0 0 10 0
`
	// 0.0.0.0:8080 and [::]:9090 listen; 127.0.0.1:3306 and [::1]:5000 are local only; :22 is a connection.
	if got := fmt.Sprint(parseProcNet(out)); got != "[8080 9090]" {
		t.Fatal(got)
	}
}
