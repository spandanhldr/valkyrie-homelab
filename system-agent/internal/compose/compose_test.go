package compose

import (
	"context"
	"fmt"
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
	m.RetryDelay = time.Millisecond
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
	if len(*calls) != 3 || (*calls)[0][0] != "info" || m.Status().Phase != "Installed" { // docker info, then config + up; pull skipped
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
	// A new project that never validated leaves no empty folder behind.
	if err := m.Start(Request{Project: "fresh", Storage: "ram", YAML: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	wait(m)
	if _, err := os.Stat(filepath.Join(d, "ram", "fresh")); !os.IsNotExist(err) {
		t.Fatalf("empty folder left: %v", err)
	}
}

func TestDataDisks(t *testing.T) {
	m, d, calls := manager(t)
	mnt := filepath.Join(d, "mnt")
	for _, n := range []string{"data", "ssd", "photos", "ro", "image-file"} {
		os.MkdirAll(filepath.Join(mnt, n), 0o755)
	}
	usb := filepath.Join(d, "usb")
	os.WriteFile(m.Mounts, []byte("/dev/sdb1 "+usb+" vfat rw 0 0\n"+
		"/dev/nvme0n1p1 "+mnt+"/data ext4 rw,relatime 0 0\n"+
		"/dev/sda2 "+mnt+"/ssd xfs rw 0 0\n"+
		"/dev/sdc1 "+mnt+"/photos exfat rw 0 0\n"+
		"/dev/sdd1 "+mnt+"/ro ext4 ro 0 0\n"+
		"/dev/loop0 "+mnt+"/image-file ext4 rw 0 0\n"+
		"/dev/sde1 "+mnt+"/deep/er ext4 rw 0 0\n"), 0o600)
	opts := map[string]Option{}
	for _, o := range m.Options() {
		opts[o.ID] = o
	}
	if len(opts) != 6 || !opts["disk:data"].Available || !opts["disk:ssd"].Available || opts["disk:photos"].Available ||
		!strings.Contains(opts["disk:photos"].Reason, "exfat has no Linux permissions") || opts["disk:ro"].Available {
		t.Fatalf("%+v", opts)
	}
	if _, ok := opts["disk:image-file"]; ok {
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
	for _, bad := range []string{"disk:photos", "disk:ro", "disk:image-file", "disk:../etc", "disk:nothere"} {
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

// The restore flag follows the upload even when the first start fails, and a failed boot
// restore is retried.
func TestRestoreFlagAndRetries(t *testing.T) {
	m, d, calls := manager(t)
	ups := 0
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		*calls = append(*calls, args)
		script := "echo ok"
		if args[len(args)-1] == "120" { // up -d --wait --wait-timeout 120
			ups++
			if ups <= 2 {
				script = "echo airflow-init exited 1; exit 1"
			}
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	}
	if err := m.Start(Request{Project: "airflow", Storage: "usb", Restore: true, YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Start services failed" {
		t.Fatalf("%+v", s)
	}
	folder := filepath.Join(d, "usb", "valkyrie-stacks", "airflow")
	if _, err := os.Stat(filepath.Join(folder, ".restore")); err != nil {
		t.Fatal("restore flag missing after a failed first start")
	}
	m.RestoreAll() // fails once more, then starts
	if ups != 3 || m.Status().Phase != "Installed" {
		t.Fatalf("ups %d status %+v", ups, m.Status())
	}
	// Uploading again without the tick removes the flag.
	if err := m.Start(Request{Project: "airflow", Storage: "usb", YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	wait(m)
	if _, err := os.Stat(filepath.Join(folder, ".restore")); err == nil {
		t.Fatal("restore flag kept without the tick")
	}
}

func TestRestoreGivesUpWithoutDocker(t *testing.T) {
	m, d, _ := manager(t)
	folder := filepath.Join(d, "usb", "valkyrie-stacks", "web")
	os.MkdirAll(folder, 0o700)
	os.Chmod(filepath.Join(d, "usb", "valkyrie-stacks"), 0o700)
	os.WriteFile(filepath.Join(folder, "compose.yaml"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(folder, ".restore"), nil, 0o600)
	m.DockerWait = 0
	ups := 0
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		if args[0] != "info" {
			ups++
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 1")
	}
	m.RestoreAll()
	if ups != 0 || m.Status().Phase != "Restore failed" {
		t.Fatalf("ups %d %+v", ups, m.Status())
	}
}

func TestProjects(t *testing.T) {
	m, d, calls := manager(t)
	if err := m.Start(Request{Project: "web", Storage: "usb", YAML: []byte("services: {}")}); err != nil {
		t.Fatal(err)
	}
	wait(m)
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		*calls = append(*calls, args)
		script := "echo ok"
		if args[0] == "ps" {
			script = `printf 'web\trunning\nweb\texited\n\trunning\nother\trunning\n'`
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Dir = dir
		return cmd
	}
	os.MkdirAll(filepath.Join(d, "ram", "tmpapp"), 0o700)
	os.Chmod(filepath.Join(d, "ram"), 0o700)
	os.WriteFile(filepath.Join(d, "ram", "tmpapp", "compose.yaml"), []byte("x"), 0o600)
	list, ok := m.Projects()
	if !ok || len(list) != 2 || list[0].Name != "tmpapp" || list[0].Storage != "ram" {
		t.Fatalf("%v %+v", ok, list)
	}
	list = list[1:]
	if !ok || len(list) != 1 || list[0].Name != "web" || list[0].Storage != "usb" || list[0].Containers != 2 || list[0].Running != 1 || list[0].Restore {
		t.Fatalf("%v %+v", ok, list)
	}
	if err := m.Act("web", "usb", "restore-on"); err != nil {
		t.Fatal(err)
	}
	if list, _ := m.Projects(); list[1].Name != "web" || !list[1].Restore {
		t.Fatal("restore-on")
	}
	for _, bad := range [][3]string{{"../x", "usb", "stop"}, {"web", "ram", "stop"}, {"web", "usb", "rm -rf"}, {"web", "nfs", "stop"}, {"nope", "usb", "start"}} {
		if m.Act(bad[0], bad[1], bad[2]) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if err := m.Act("web", "usb", "restore-off"); err != nil {
		t.Fatal(err)
	}
	if err := m.Act("web", "usb", "start"); err != nil { // not marked for restore
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Installed" {
		t.Fatalf("start without the restore flag: %+v", s)
	}
	*calls = nil
	if err := m.Act("web", "usb", "stop"); err != nil {
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Stopped" || strings.Join((*calls)[0], " ") != "compose --ansi never --progress plain -p web -f compose.yaml stop" {
		t.Fatalf("%+v %v", s, *calls)
	}
	folder := filepath.Join(d, "usb", "valkyrie-stacks", "web")
	os.MkdirAll(filepath.Join(folder, "data"), 0o700)
	if err := m.Act("web", "usb", "delete"); err != nil {
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Deleted" {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(folder); err == nil {
		t.Fatal("folder kept")
	}
}

func TestDeleteManyWithPurge(t *testing.T) {
	m, d, calls := manager(t)
	for _, n := range []string{"one", "two"} {
		if err := m.Start(Request{Project: n, Storage: "usb", YAML: []byte("services: {}")}); err != nil {
			t.Fatal(err)
		}
		wait(m)
	}
	*calls = nil
	m.Command = func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		*calls = append(*calls, args)
		script := "true"
		if len(args) > 2 && args[len(args)-2] == "config" {
			script = "echo img/" + filepath.Base(dir) + ":1"
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Dir = dir
		return cmd
	}
	if m.Delete([]Ref{{"one", "usb"}, {"one", "usb"}}, true) == nil {
		t.Fatal("duplicate accepted")
	}
	if m.Delete([]Ref{{"one", "usb"}, {"../x", "usb"}}, true) == nil {
		t.Fatal("bad name accepted")
	}
	if err := m.Delete([]Ref{{"one", "usb"}, {"two", "usb"}}, true); err != nil {
		t.Fatal(err)
	}
	if s := wait(m); s.Phase != "Deleted" || s.Done != 2 {
		t.Fatalf("%+v", s)
	}
	joined := fmt.Sprint(*calls)
	for _, want := range []string{"down --remove-orphans --volumes", "image rm img/one:1", "image rm img/two:1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	for _, n := range []string{"one", "two"} {
		if _, err := os.Stat(filepath.Join(d, "usb", "valkyrie-stacks", n)); !os.IsNotExist(err) {
			t.Errorf("%s folder kept: %v", n, err)
		}
	}
}

func TestWatchdogSkipsBootRestoreAndGatesStart(t *testing.T) {
	m, _, calls := manager(t)
	if e := m.Start(Request{Project: "movie", Storage: "usb", YAML: []byte("services: {}"), Restore: true}); e != nil {
		t.Fatal(e)
	}
	wait(m)
	m.Guarded = func(p, s string) bool { return p == "movie" }
	m.GuardReady = func(p, s string) error { return fmt.Errorf("dependency offline") }
	*calls = nil
	m.RestoreAll()
	if len(*calls) != 0 {
		t.Fatal("guarded restore started", *calls)
	}
	if e := m.Act("movie", "usb", "start"); e == nil {
		t.Fatal("manual Compose start bypassed guard")
	}
	m.GuardReady = func(p, s string) error { return nil }
	if e := m.Act("movie", "usb", "start"); e != nil {
		t.Fatal(e)
	}
	s := wait(m)
	if s.Phase != "Installed" {
		t.Fatal(s)
	}
	found := false
	for _, call := range *calls {
		if strings.Contains(strings.Join(call, " "), ".watchdog-") && strings.Contains(strings.Join(call, " "), "up -d") {
			found = true
		}
	}
	if !found {
		t.Fatal("no restart override", *calls)
	}
}
