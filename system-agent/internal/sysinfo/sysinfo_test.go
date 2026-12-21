package sysinfo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseStat(t *testing.T) {
	p := parseStat([]byte("1234 (my (weird) name) S 1 1234 1234 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 7 0 100 1000000 512 18446744073709551615"))
	if p == nil || p.Name != "my (weird) name" || p.State != "S" || p.ppid != 1 || p.ticks != 300 || p.Threads != 7 || p.RSS != 512 {
		t.Fatalf("%+v", p)
	}
	if parseStat([]byte("garbage")) != nil {
		t.Fatal("garbage parsed")
	}
}

func TestFdinfoAndGroups(t *testing.T) {
	id, c, ok := parseFdinfo([]byte("pos:\t0\nflags:\t02100002\ndrm-driver:\tamdgpu\ndrm-pdev:\t0000:03:00.0\ndrm-client-id:\t42\n" +
		"drm-memory-vram:\t20480 KiB\ndrm-memory-gtt:\t2048 KiB\ndrm-engine-gfx:\t1500000000 ns\ndrm-engine-compute:\t500000000 ns\n"))
	if !ok || id != "42" || c.pdev != "0000:03:00.0" || c.vram != 20480<<10 || c.ns != 2e9 {
		t.Fatalf("%s %+v", id, c)
	}
	names := map[string]string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "jellyfin"}
	for _, tc := range []struct {
		p    proc
		want string
	}{
		{proc{Name: "qemu-system-x86", Cmd: "/usr/bin/qemu-system-x86_64 -name guest=win11,debug-threads=on -S"}, "VM: win11"},
		{proc{Name: "jellyfin", ctr: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}, "Docker: jellyfin"},
		{proc{Name: "swtpm", Cmd: "swtpm socket --tpmstate dir=/mnt/data/valkyrie-vms/win11/tpm/tpm2"}, "VM: win11"},
		{proc{Name: "valkyrie-agent"}, "Valkyrie"},
		{proc{Name: "agent", Cmd: "/etc/valkyrie-agent/agent -admin bob"}, "Valkyrie"},
		{proc{Name: "python3", User: "valhome", Cmd: "python3 manage.py"}, "Valkyrie"},
		{proc{Name: "chrome", Cmd: "chrome --host-resolver-rules=MAP valkyrie.local 1.2.3.4"}, "System"},
		{proc{Name: "dockerd"}, "Docker engine"},
		{proc{Name: "kworker/0:1", kernel: true}, "Kernel"},
		{proc{Name: "sshd", Cmd: "sshd: admin"}, "System"},
	} {
		if g := group(&tc.p, names); g != tc.want {
			t.Errorf("%s: %q, want %q", tc.p.Name, g, tc.want)
		}
	}
}

func TestHexAddr(t *testing.T) {
	if a, p := hexAddr("0100007F:0050"); a != "127.0.0.1" || p != 80 {
		t.Fatal(a, p)
	}
	if a, p := hexAddr("00000000000000000000000000000000:01BB"); a != "::" || p != 443 {
		t.Fatal(a, p)
	}
	if a, _ := hexAddr("0000000000000000FFFF00000100A8C0:0016"); a != "192.168.0.1" {
		t.Fatal(a)
	}
}

// Every part runs against this machine's /proc and /sys without failing and gives JSON.
func TestLiveParts(t *testing.T) {
	s := New()
	for part := range Parts {
		v, err := s.Details(part)
		if err != nil {
			t.Fatal(part, err)
		}
		if _, err := json.Marshal(v); err != nil {
			t.Fatal(part, err)
		}
	}
	v, _ := s.Details("cpu")
	if m := v.(map[string]any); m["logical"].(int) < 1 || len(m["cores"].([]Core)) < 1 {
		t.Fatalf("cpu: %+v", m["logical"])
	}
	if _, err := s.Details("bogus"); err == nil {
		t.Fatal("unknown part accepted")
	}
}

// An AMD card described the way amdgpu does in sysfs.
func TestAMDCard(t *testing.T) {
	sys := t.TempDir()
	dev := filepath.Join(sys, "devices/pci0000:00/0000:03:00.0")
	w := func(p, v string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w(filepath.Join(dev, "gpu_busy_percent"), "37\n")
	w(filepath.Join(dev, "mem_info_vram_used"), "1073741824\n")
	w(filepath.Join(dev, "mem_info_vram_total"), "8589934592\n")
	w(filepath.Join(dev, "pp_dpm_sclk"), "0: 500Mhz\n1: 2100Mhz *\n")
	w(filepath.Join(dev, "pp_dpm_mclk"), "0: 96Mhz *\n1: 1000Mhz\n")
	w(filepath.Join(dev, "hwmon/hwmon3/power1_average"), "45000000\n")
	w(filepath.Join(dev, "hwmon/hwmon3/temp1_input"), "52000\n")
	w(filepath.Join(dev, "hwmon/hwmon3/temp1_label"), "edge\n")
	os.MkdirAll(filepath.Join(sys, "class/drm/card0"), 0o755)
	os.MkdirAll(filepath.Join(sys, "class/drm/card0-HDMI-A-1"), 0o755)
	os.MkdirAll(filepath.Join(sys, "bus/pci/drivers/amdgpu"), 0o755)
	os.Symlink(dev, filepath.Join(sys, "class/drm/card0/device"))
	os.Symlink(filepath.Join(sys, "bus/pci/drivers/amdgpu"), filepath.Join(dev, "driver"))
	s := New()
	s.Sys = sys
	procs := map[int]*proc{7: {PID: 7, Name: "ollama", Group: "Docker: ollama"}}
	old := &snap{procs: procs, gpu: map[string]gpuClient{"0000:03:00.0/1": {pid: 7, pdev: "0000:03:00.0", ns: 1e9}}}
	cur := &snap{procs: procs, gpu: map[string]gpuClient{"0000:03:00.0/1": {pid: 7, pdev: "0000:03:00.0", ns: 1.5e9, vram: 512 << 20}}}
	b, _ := json.Marshal(s.gpu(old, cur, 1))
	got := string(b)
	for _, want := range []string{`"card":"card0"`, `"driver":"amdgpu"`, `"busy":37`, `"vram_total":8589934592`, `"sclk":"2100Mhz"`, `"mclk":"96Mhz"`,
		`"power":45`, `"label":"edge","value":52`, `"name":"ollama"`, `"gpu":50`, `"vram":536870912`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "HDMI") {
		t.Error("connector listed as a card")
	}
}
