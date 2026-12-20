package compose

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"valkyrie.local/system-agent/internal/storage"
)

func manager(t *testing.T) (*Manager, string, *[][]string) {
	d := t.TempDir()
	os.Chmod(d, 0o755)
	usb := filepath.Join(d, "usb")
	os.Mkdir(usb, 0o755)
	os.WriteFile(filepath.Join(usb, "odin.apkovl.tar.gz"), []byte("x"), 0o600)
	mounts := filepath.Join(d, "mounts")
	os.WriteFile(mounts, []byte("/dev/sdb1 "+usb+" vfat rw,relatime 0 0\n"), 0o600)
	m := New("odin")
	m.Owner = uint32(os.Getuid())
	m.Mounts = mounts
	m.Storages["ram"] = Storage{Kind: "ram", Base: filepath.Join(d, "ram")}
	m.Storages["usb"] = Storage{Kind: "usb", Mount: usb, Base: filepath.Join(usb, "valkyrie-stacks"), FS: []string{"vfat"}, Require: "odin.apkovl.tar.gz"}
	m.Disks = storage.Finder{Root: filepath.Join(d, "mnt"), Mounts: mounts}
	calls := &[][]string{}
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		*calls = append(*calls, args)
		script := "echo ok"
		if strings.Contains(strings.Join(args, " "), "bad.yaml") {
			script = "echo broken; exit 3"
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Dir = dir
		return cmd
	}
	return m, d, calls
}

func wait(m *Manager) Status {
	for i := 0; i < 200 && m.Status().Running; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	return m.Status()
}

func TestStorageChecks(t *testing.T) {
	m, d, _ := manager(t)
	got := m.Available()
	if !got["ram"] || !got["usb"] || got["ssd"] {
		t.Fatalf("available: %v", got)
	}
	os.Remove(filepath.Join(d, "usb", "odin.apkovl.tar.gz"))
	if m.Available()["usb"] {
		t.Fatal("USB without the boot archive accepted")
	}
	os.WriteFile(filepath.Join(d, "usb", "odin.apkovl.tar.gz"), []byte("x"), 0o600)
	os.Chmod(filepath.Join(d, "usb"), 0o777)
	if m.Available()["usb"] {
		t.Fatal("world-writable mount accepted")
	}
}

func TestDeployAndRestore(t *testing.T) {
	m, d, calls := manager(t)
	for _, bad := range []Request{{Project: "../x", Storage: "ram", YAML: []byte("a: 1")}, {Project: "x", Storage: "nfs", YAML: []byte("a")},
		{Project: "x", Storage: "ram", Restore: true, YAML: []byte("a")}, {Project: "x", Storage: "ram", YAML: []byte("  ")},
		{Project: "x", Storage: "ssd", YAML: []byte("a: 1")}} {
		if m.Start(bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := m.Start(Request{Project: "web", Storage: "usb", Restore: true, YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(Request{Project: "web2", Storage: "ram", YAML: []byte("x")}); err == nil && m.Status().Running {
		t.Error("second deploy started while running")
	}
	s := wait(m)
	folder := filepath.Join(d, "usb", "valkyrie-stacks", "web")
	if s.Phase != "Installed" || s.Done != 3 {
		t.Fatalf("status %+v", s)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "compose.yaml")); string(b) != "services: {}" {
		t.Fatal("compose.yaml not saved")
	}
	if _, err := os.Stat(filepath.Join(folder, ".restore")); err != nil {
		t.Fatal("restore marker missing")
	}
	if _, err := os.Stat(filepath.Join(folder, "upload.tmp.yaml")); err == nil {
		t.Fatal("temporary file left behind")
	}
	if len(*calls) < 3 || (*calls)[0][len((*calls)[0])-2] != "config" || (*calls)[2][9] != "up" {
		t.Fatalf("calls %v", *calls)
	}
	// Same name on other storage is refused.
	if err := m.Start(Request{Project: "web", Storage: "ram", YAML: []byte("x")}); err == nil {
		t.Fatal("duplicate project accepted")
	}
	*calls = nil
	m.RestoreAll()
	if len(*calls) != 2 || m.Status().Phase != "Installed" { // config + up; pull skipped
		t.Fatalf("restore calls %v status %+v", *calls, m.Status())
	}
	m.Blocked = func() string { return "shutting down" }
	if err := m.Start(Request{Project: "other", Storage: "ram", YAML: []byte("x")}); err == nil || !strings.Contains(err.Error(), "shutting") {
		t.Fatalf("blocked: %v", err)
	}
}

func TestFailedValidationKeepsOldFile(t *testing.T) {
	m, d, _ := manager(t)
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo invalid; exit 3")
	}
	folder := filepath.Join(d, "ram", "app")
	os.MkdirAll(folder, 0o700)
	os.Chmod(filepath.Join(d, "ram"), 0o700)
	os.WriteFile(filepath.Join(folder, "compose.yaml"), []byte("old"), 0o600)
	if err := m.Start(Request{Project: "app", Storage: "ram", YAML: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	s := wait(m)
	if s.Phase != "Validate failed" || !strings.Contains(s.Output, "invalid") {
		t.Fatalf("%+v", s)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "compose.yaml")); string(b) != "old" {
		t.Fatal("invalid upload replaced the saved file")
	}
}

func TestDataDisks(t *testing.T) {
	m, d, calls := manager(t)
	mnt := filepath.Join(d, "mnt")
	for _, n := range []string{"data", "ssd", "photos", "ro", "portainer-usb"} {
		os.MkdirAll(filepath.Join(mnt, n), 0o755)
	}
	usb := filepath.Join(d, "usb")
	os.WriteFile(m.Mounts, []byte("/dev/sdb1 "+usb+" vfat rw 0 0\n"+
		"/dev/nvme0n1p1 "+mnt+"/data ext4 rw,relatime 0 0\n"+
		"/dev/sda2 "+mnt+"/ssd xfs rw 0 0\n"+
		"/dev/sdc1 "+mnt+"/photos exfat rw 0 0\n"+
		"/dev/sdd1 "+mnt+"/ro ext4 ro 0 0\n"+
		"/dev/loop0 "+mnt+"/portainer-usb ext4 rw 0 0\n"+
		"/dev/sde1 "+mnt+"/deep/er ext4 rw 0 0\n"), 0o600)
	opts := map[string]Option{}
	for _, o := range m.Options() {
		opts[o.ID] = o
	}
	if len(opts) != 6 || !opts["disk:data"].Available || !opts["disk:ssd"].Available || opts["disk:photos"].Available ||
		!strings.Contains(opts["disk:photos"].Reason, "exfat has no Linux permissions") || opts["disk:ro"].Available {
		t.Fatalf("%+v", opts)
	}
	if _, ok := opts["disk:portainer-usb"]; ok {
		t.Fatal("loop device listed")
	}
	if !strings.Contains(opts["disk:data"].Label, "nvme0n1p1") {
		t.Fatalf("label %q", opts["disk:data"].Label)
	}
	// Install on a named disk; the old name "ssd" still means /mnt/ssd.
	if err := m.Start(Request{Project: "media", Storage: "disk:data", Restore: true, YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Installed" {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(filepath.Join(mnt, "data", "valkyrie-stacks", "media", ".restore")); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(Request{Project: "old", Storage: "ssd", YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	wait(m)
	if _, err := os.Stat(filepath.Join(mnt, "ssd", "valkyrie-stacks", "old", "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"disk:photos", "disk:ro", "disk:portainer-usb", "disk:../etc", "disk:nothere"} {
		if m.Start(Request{Project: "x", Storage: bad, YAML: []byte("a: 1")}) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if err := m.Start(Request{Project: "media", Storage: "disk:ssd", YAML: []byte("a: 1")}); err == nil || !strings.Contains(err.Error(), "/mnt/data") {
		t.Fatalf("duplicate on another disk: %v", err)
	}
	// Restore at boot finds projects on every disk.
	*calls = nil
	m.RestoreAll()
	wait(m)
	joined := ""
	for _, c := range *calls {
		joined += strings.Join(c, " ") + "\n"
	}
	if !strings.Contains(joined, "-p media") || strings.Contains(joined, "-p old") {
		t.Fatalf("restore calls:\n%s", joined)
	}
}
