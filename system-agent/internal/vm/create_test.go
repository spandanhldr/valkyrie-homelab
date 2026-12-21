package vm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUnifiedCreationOptions(t *testing.T) {
	fakeFirmware(t)
	m := testManager(t)
	// Exercise the JSON contract from the new form, including an explicitly
	// unchecked Secure Boot box and Windows metadata without a forced preset.
	var in CreateInput
	if err := json.Unmarshal([]byte(`{"name":"win7","os":"windows","storage":"ram","cpus":2,"memory":1024,"disk_gb":20,"firmware":"bios","network":"nat","options":{"secure_boot":false,"tpm":true,"disk_bus":"sata","nic_model":"e1000","clock":"localtime","video":"vga","sound":"ich9","hyperv":false}}`), &in); err != nil {
		t.Fatal(err)
	}
	hw := preset(in, testCaps)
	if hw.OS != "windows" || hw.Firmware != "bios" || hw.SecureBoot || !hw.TPM || hw.HyperV ||
		hw.Disks[0].Bus != "sata" || hw.NICs[0].Model != "e1000" || hw.Clock != "localtime" ||
		hw.Video != "vga" || hw.Sound != "ich9" || hw.Memory != 1024 || hw.Disks[0].SizeGB != 20 {
		t.Fatalf("unexpected hardware: %+v", hw)
	}
	if err := m.checkHardware(hw, testCaps, false); err != nil {
		t.Fatal(err)
	}
	dom := skeleton(in.Name, true)
	meta := &Meta{Storage: "ram", NICs: map[string]*NICMeta{}, Firewall: Firewall{PolicyIn: "accept", PolicyOut: "accept"}}
	if _, err := m.apply(dom, hw, t.TempDir(), meta, testCaps, false); err != nil {
		t.Fatal(err)
	}
	xml := dom.String()
	for _, want := range []string{`<target dev="sda" bus="sata"/>`, `<model type="e1000"/>`, `<clock offset="localtime">`, `<tpm model="tpm-crb">`} {
		if !strings.Contains(xml, want) {
			t.Errorf("missing %s in %s", want, xml)
		}
	}
	if strings.Contains(xml, `secure="yes"`) || strings.Contains(xml, "<hyperv ") {
		t.Fatalf("unexpected Secure Boot or Hyper-V: %s", xml)
	}
}

func TestUnifiedFirmwareDefaults(t *testing.T) {
	fakeFirmware(t)
	m := testManager(t)
	in := CreateInput{Name: "modern", Storage: "ram", CPUs: 2, Memory: 2048, DiskGB: 20, Firmware: "uefi", Options: &CreateOptions{}}
	hw := preset(in, testCaps)
	if !hw.SecureBoot || hw.TPM || hw.Disks[0].Bus != "virtio" || hw.NICs[0].Model != "virtio" {
		t.Fatalf("unexpected default hardware: %+v", hw)
	}
	// The selected Secure Boot state must reach the generated libvirt XML.
	for _, secure := range []bool{true, false} {
		in.Options.SecureBoot = &secure
		hw := preset(in, testCaps)
		if err := m.checkHardware(hw, testCaps, false); err != nil {
			t.Fatal(err)
		}
		dom := skeleton(in.Name, true)
		meta := &Meta{Storage: "ram", NICs: map[string]*NICMeta{}, Firewall: Firewall{PolicyIn: "accept", PolicyOut: "accept"}}
		if _, err := m.apply(dom, hw, t.TempDir(), meta, testCaps, false); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(dom.String(), `secure="yes"`) != secure {
			t.Fatalf("Secure Boot state not reflected in XML: %s", dom.String())
		}
	}
	no := false
	in.Options.SecureBoot = &no
	if hw := preset(in, testCaps); hw.SecureBoot {
		t.Fatal("explicitly unchecked Secure Boot was ignored")
	}
	in.Options.SecureBoot = nil
	unavailable := testCaps
	unavailable.SecureBoot = false
	if hw := preset(in, unavailable); hw.SecureBoot {
		t.Fatal("Secure Boot enabled without host support")
	}
	yes := true
	in.Options.SecureBoot = &yes
	if err := m.checkHardware(preset(in, unavailable), unavailable, false); err == nil {
		t.Fatal("explicit unsupported Secure Boot was accepted")
	}
	in.Options.SecureBoot, in.Options.TPM = &no, true
	unavailable.TPM = false
	if err := m.checkHardware(preset(in, unavailable), unavailable, false); err == nil {
		t.Fatal("explicit unsupported TPM was accepted")
	}
	in.Options = &CreateOptions{}
	in.Firmware = "bios"
	in.Network = "none"
	if hw := preset(in, testCaps); hw.SecureBoot || len(hw.NICs) != 0 {
		t.Fatal("BIOS/no network choices were ignored")
	}
	// Old clients can still request their original Windows preset.
	in.Options, in.OS = nil, "windows"
	if hw := preset(in, testCaps); hw.Firmware != "uefi" || !hw.SecureBoot || !hw.TPM || hw.Disks[0].Bus != "sata" {
		t.Fatal("legacy Windows preset changed")
	}
}
