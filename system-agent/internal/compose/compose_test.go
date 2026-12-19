package compose

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	m.Storages["ssd"] = Storage{Kind: "ssd", Mount: filepath.Join(d, "ssd"), Base: filepath.Join(d, "ssd", "stacks"), FS: []string{"ext4"}}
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
