package shares

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"valkyrie.local/system-agent/internal/lan"
)

type fake struct {
	calls  []string
	stdin  [][]byte
	failOn string
	group  string
	dir    string
}

func (f *fake) run(_ context.Context, in []byte, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	f.stdin = append(f.stdin, append([]byte(nil), in...))
	if f.failOn != "" && strings.HasPrefix(call, f.failOn) {
		return nil, errors.New("failed: " + call)
	}
	switch {
	case name == "addgroup" && len(args) == 2 && args[1] == Group:
		f.setGroup(append(f.members(), args[0]))
	case name == "deluser":
		out := []string{}
		for _, m := range f.members() {
			if m != args[0] {
				out = append(out, m)
			}
		}
		f.setGroup(out)
	case call == "rc-service samba status":
		return nil, errors.New("stopped")
	case name == "smbstatus":
		return []byte(`{"sessions":{"1":{"username":"alice","remote_machine":"192.168.1.20","session_dialect":"SMB3_11"}},
"tcons":{"7":{"service":"media","machine":"192.168.1.20","session_id":"1"},"8":{"service":"IPC$","machine":"x","session_id":"1"}},
"open_files":{"/mnt/a":{}}}`), nil
	}
	return nil, nil
}

func (f *fake) members() []string {
	data, _ := os.ReadFile(f.group)
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, Group+":") {
			p := strings.Split(l, ":")[3]
			if p == "" {
				return nil
			}
			return strings.Split(p, ",")
		}
	}
	return nil
}

func (f *fake) setGroup(m []string) {
	os.WriteFile(f.group, []byte("root:x:0:\n"+Group+":x:500:"+strings.Join(m, ",")+"\n"), 0o644)
}

func setup(t *testing.T) (*Manager, *fake, string) {
	d := t.TempDir()
	f := &fake{group: filepath.Join(d, "group"), dir: d}
	f.setGroup(nil)
	disk := filepath.Join(d, "mnt", "ssd")
	os.MkdirAll(filepath.Join(disk, "media"), 0o755)
	home := filepath.Join(d, "home", "admin")
	os.MkdirAll(home, 0o755)
	m := &Manager{Admin: "nobody-admin", StateFile: filepath.Join(d, "state", "shares.json"), Conf: filepath.Join(d, "smb.conf"),
		GroupFile: f.group, LAN: func() (*lan.Uplink, error) { return nil, errors.New("no LAN") }, Roots: []string{filepath.Join(d, "mnt"), home}, Run: f.run,
		LookPath: func(n string) (string, error) {
			if n == "lbu" {
				return "", errors.New("no lbu")
			}
			return "/usr/sbin/" + n, nil
		}}
	return m, f, d
}

func refused(err error) bool {
	var r *Refused
	return errors.As(err, &r)
}

func TestUsersAndShares(t *testing.T) {
	m, f, d := setup(t)
	ctx := context.Background()
	media := filepath.Join(d, "mnt", "ssd", "media")

	for _, bad := range []string{"root", "nobody", "nobody-admin", "Bad", "a b", "-x", strings.Repeat("a", 33)} {
		if err := m.CreateUser(ctx, bad, "long-enough-pw"); !refused(err) {
			t.Errorf("user %q: %v", bad, err)
		}
	}
	if err := m.CreateUser(ctx, "alice", "short"); !refused(err) {
		t.Fatal("short password accepted")
	}
	if err := m.CreateUser(ctx, "alice", "line\nbreak-pw"); !refused(err) {
		t.Fatal("password with newline accepted")
	}
	if err := m.CreateUser(ctx, "alice", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateUser(ctx, "bob", "battery staple"); err != nil {
		t.Fatal(err)
	}
	if got := m.Users(); strings.Join(got, ",") != "alice,bob" {
		t.Fatal(got)
	}
	// The password goes to smbpasswd on stdin, twice; never in the arguments.
	for i, c := range f.calls {
		if strings.HasPrefix(c, "smbpasswd -a -s alice") {
			if string(f.stdin[i]) != "correct horse\ncorrect horse\n" {
				t.Fatalf("stdin %q", f.stdin[i])
			}
		}
		if strings.Contains(c, "correct horse") {
			t.Fatal("password in arguments:", c)
		}
	}

	s := Share{Name: "media", Path: media, Comment: "Films", Access: map[string]string{"alice": "rw", "bob": "ro"}}
	if err := m.SaveShare(ctx, s, ""); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(m.Conf)
	for _, want := range []string{"[media]", "path = " + media, "valid users = alice bob", "write list = alice", "read only = yes",
		"force user = nobody-admin", "guest ok = no", "disable netbios = yes", "smb ports = 445", "follow symlinks = no",
		"map to guest = Never", "restrict anonymous = 2", "hosts allow = 127.0.0.1"} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("smb.conf lacks %q", want)
		}
	}
	joined := strings.Join(f.calls, "\n")
	for _, want := range []string{"testparm -s --suppress-prompt", "rc-update add samba default", "rc-service samba start"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q", want)
		}
	}

	// Validation.
	bad := []Share{
		{Name: "MEDIA", Path: media, Access: map[string]string{"alice": "rw"}},                 // duplicate, any case
		{Name: "homes", Path: media, Access: map[string]string{"alice": "rw"}},                 // reserved
		{Name: "x/y", Path: media, Access: map[string]string{"alice": "rw"}},                   // bad name
		{Name: "etc", Path: "/etc", Access: map[string]string{"alice": "rw"}},                  // outside the roots
		{Name: "all", Path: filepath.Join(d, "mnt"), Access: map[string]string{"alice": "rw"}}, // /mnt itself
		{Name: "gone", Path: filepath.Join(d, "mnt", "nope"), Access: map[string]string{"alice": "rw"}},
		{Name: "pct", Path: media + "%u", Access: map[string]string{"alice": "rw"}},
		{Name: "nobody", Path: media},                                        // no users, no guests
		{Name: "who", Path: media, Access: map[string]string{"carol": "rw"}}, // not a share user
		{Name: "mode", Path: media, Access: map[string]string{"alice": "admin"}},
		{Name: "cmt", Path: media, Comment: "a\nb", Access: map[string]string{"alice": "rw"}},
	}
	os.Symlink(media, filepath.Join(d, "mnt", "ssd", "link"))
	bad = append(bad, Share{Name: "link", Path: filepath.Join(d, "mnt", "ssd", "link"), Access: map[string]string{"alice": "rw"}})
	for _, b := range bad {
		if err := m.SaveShare(ctx, b, ""); !refused(err) {
			t.Errorf("share %+v: %v", b, err)
		}
	}

	// Guest share and rename.
	home := m.Roots[1]
	if err := m.SaveShare(ctx, Share{Name: "public", Path: home, Guest: true, Hidden: true}, ""); err != nil {
		t.Fatal(err)
	}
	conf, _ = os.ReadFile(m.Conf)
	for _, want := range []string{"[public]", "guest ok = yes", "browseable = no", "map to guest = Bad User", "restrict anonymous = 0"} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("guest smb.conf lacks %q", want)
		}
	}
	if err := m.SaveShare(ctx, Share{Name: "films", Path: media, Access: map[string]string{"alice": "rw"}}, "media"); err != nil {
		t.Fatal(err)
	}
	st := m.Status(ctx)
	if len(st.Shares) != 2 || st.Shares[0].Name != "films" || st.Shares[1].Name != "public" {
		t.Fatalf("%+v", st.Shares)
	}

	// A user who is the only one on a share cannot be deleted; others can.
	if err := m.DeleteUser(ctx, "alice"); !refused(err) {
		t.Fatal(err)
	}
	if err := m.DeleteUser(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteUser(ctx, "bob"); !refused(err) {
		t.Fatal("deleted twice")
	}
	if err := m.SetPassword(ctx, "root", "whatever-long"); !refused(err) {
		t.Fatal("password for a non-share user")
	}
	if err := m.SetPassword(ctx, "alice", "a new password"); err != nil {
		t.Fatal(err)
	}

	// testparm refusing the configuration changes nothing.
	f.failOn = "testparm"
	before, _ := os.ReadFile(m.Conf)
	if err := m.DeleteShare(ctx, "films"); err == nil {
		t.Fatal("testparm failure ignored")
	}
	after, _ := os.ReadFile(m.Conf)
	if string(before) != string(after) || len(m.Status(ctx).Shares) != 2 {
		t.Fatal("refused configuration was applied")
	}
	f.failOn = ""

	// Deleting every share stops Samba.
	m.DeleteShare(ctx, "films")
	if err := m.DeleteShare(ctx, "public"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "rc-service samba stop") {
		t.Fatal("samba not stopped with no shares")
	}
}

func TestStatusParsing(t *testing.T) {
	st := &Status{Clients: map[string]int{}}
	f := &fake{}
	out, _ := f.run(context.Background(), nil, "smbstatus", "--json")
	parseStatus(out, st)
	if st.Clients["media"] != 1 || len(st.Sessions) != 1 || st.Sessions[0].User != "alice" || st.Sessions[0].Protocol != "SMB3_11" || st.OpenFiles != 1 {
		t.Fatalf("%+v", st)
	}
	parseStatus([]byte("not json"), st)
}

func TestNotInstalled(t *testing.T) {
	m, _, d := setup(t)
	m.LookPath = func(string) (string, error) { return "", errors.New("missing") }
	err := m.SaveShare(context.Background(), Share{Name: "a", Path: filepath.Join(d, "mnt", "ssd", "media"), Guest: true}, "")
	if !refused(err) || !strings.Contains(err.Error(), "shares component") {
		t.Fatal(err)
	}
	if st := m.Status(context.Background()); st.Installed || len(st.Shares) != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestRefreshNetwork(t *testing.T) {
	m, f, _ := setup(t)
	ctx := context.Background()
	if err := os.WriteFile(m.Conf, []byte(m.Render(nil)), 0o644); err != nil {
		t.Fatal(err)
	}
	// A configuration from before IPv6 support: only IPv4 denied.
	old, _ := os.ReadFile(m.Conf)
	os.WriteFile(m.Conf, []byte(strings.Replace(string(old), "hosts deny = "+denyAll, "hosts deny = 0.0.0.0/0", 1)), 0o644)
	m.LAN = func() (*lan.Uplink, error) {
		_, subnet, _ := net.ParseCIDR("192.168.29.0/24")
		return &lan.Uplink{Net: subnet}, nil
	}
	if err := m.RefreshNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.Conf)
	if !strings.Contains(string(b), "hosts allow = 192.168.29.0/24 127.0.0.1 ::1\n") || !strings.Contains(string(b), "hosts deny = 0.0.0.0/0 ::/0\n") {
		t.Fatal(string(b))
	}
	n := len(f.calls)
	if err := m.RefreshNetwork(ctx); err != nil || len(f.calls) != n {
		t.Fatal("unchanged network should not reload", err)
	}
	m.LAN = func() (*lan.Uplink, error) { return nil, errors.New("no LAN") }
	if err := m.RefreshNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(m.Conf)
	if !strings.Contains(string(b), "hosts allow = 127.0.0.1 ::1\n") || strings.Contains(string(b), "192.168.29") {
		t.Fatal(string(b))
	}
	// Dual stack: the IPv6 networks on the LAN interface are allowed too; an IPv6-only LAN
	// works without any IPv4 address.
	_, v4, _ := net.ParseCIDR("192.168.29.0/24")
	_, ll, _ := net.ParseCIDR("fe80::/10")
	_, g, _ := net.ParseCIDR("2401:4900:1c5a:abcd::/64")
	for _, c := range []struct {
		up   *lan.Uplink
		want string
	}{
		{&lan.Uplink{Net: v4, Nets6: []*net.IPNet{ll, g}}, "192.168.29.0/24 fe80::/10 2401:4900:1c5a:abcd::/64 127.0.0.1 ::1"},
		{&lan.Uplink{Dev: "eth0", Nets6: []*net.IPNet{ll, g}}, "fe80::/10 2401:4900:1c5a:abcd::/64 127.0.0.1 ::1"},
	} {
		m.LAN = func() (*lan.Uplink, error) { return c.up, nil }
		if err := m.RefreshNetwork(ctx); err != nil {
			t.Fatal(err)
		}
		b, _ = os.ReadFile(m.Conf)
		if !strings.Contains(string(b), "hosts allow = "+c.want+"\n") {
			t.Fatal(string(b))
		}
	}
	// Samba's own check of who may connect, where testparm is installed.
	if tp, err := exec.LookPath("testparm"); err == nil {
		m.LAN = func() (*lan.Uplink, error) { return &lan.Uplink{Net: v4, Nets6: []*net.IPNet{ll, g}}, nil }
		m.RefreshNetwork(ctx)
		b, _ = os.ReadFile(m.Conf)
		os.WriteFile(m.Conf, append(b, "[s]\n   path = /tmp\n"...), 0o644) // a share to check against
		for ip, want := range map[string]string{"2401:4900:1c5a:abcd::77": "Allow", "fe80::1234": "Allow",
			"2401:4900:1c5a:ffff::1": "Deny", "2001:db8::1": "Deny", "10.0.0.5": "Deny", "::1": "Allow"} {
			out, _ := exec.Command(tp, "-s", m.Conf, "client", ip).CombinedOutput()
			if !strings.Contains(string(out), want+" connection from client ("+ip+")") {
				t.Errorf("%s: want %s\n%s", ip, want, out)
			}
		}
	}
}
