package vm

import (
	"os"
	"path/filepath"
	"testing"
)

// The XML read back from libvirt includes explicit drive addresses. Reusing
// those while rebuilding sequential target names can collide with implicit
// addresses assigned to newly inserted disks or CDs.
func TestDriveAddressesAfterLayoutChange(t *testing.T) {
	m := testManager(t)
	isoDir := filepath.Join(m.Paths.RAMStore(), "iso")
	if err := os.MkdirAll(isoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"installer.iso", "drivers.iso"} {
		if err := os.WriteFile(filepath.Join(isoDir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, bus, oldTarget string
		first, add           bool
	}{
		{"append after sdb", "sata", "sdb", false, true},
		{"insert before sdb", "sata", "sdb", true, true},
		{"append after non-default sda slot", "sata", "sda", false, true},
		{"unchanged custom slot", "sata", "sda", false, false},
		{"append SCSI", "scsi", "sdb", false, true},
		{"append IDE", "ide", "hdb", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hw := preset(CreateInput{Name: "win7", CPUs: 2, Memory: 1024, DiskGB: 64, Storage: "ram", ISO: "ram:installer.iso", Network: "none"}, testCaps)
			hw.Disks[1].Bus = tc.bus
			if tc.bus == "ide" {
				hw.Machine = "pc"
			}
			dom := skeleton("win7", true)
			meta := &Meta{Storage: "ram", NICs: map[string]*NICMeta{}}
			if _, err := m.apply(dom, hw, dir, meta, testCaps, false); err != nil {
				t.Fatal(err)
			}
			disks := dom.Find("devices").All("disk")
			// Model the existing VirtIO system disk and CD with libvirt's
			// explicit addresses, as after switching the disk from SATA.
			pci := El("address", "type", "pci", "domain", "0x0000", "bus", "0x03", "slot", "0x00", "function", "0x0")
			disks[0].Add(pci)
			disks[1].Find("target").SetAttr("dev", tc.oldTarget)
			slot := El("address", "type", "drive", "controller", "0", "bus", "0", "target", "0", "unit", "1")
			disks[1].Add(slot)
			edit := m.hardware(dom)
			if tc.add {
				d := Disk{Device: "cdrom", Bus: tc.bus, ISO: "ram:drivers.iso", Cache: "writeback", ReadOnly: true}
				if tc.first {
					edit.Disks = []Disk{edit.Disks[0], d, edit.Disks[1]}
				} else {
					edit.Disks = append(edit.Disks, d)
				}
			}
			if err := m.checkHardware(edit, testCaps, false); err != nil {
				t.Fatal(err)
			}
			p, err := m.apply(dom, edit, dir, readMeta(dom), testCaps, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.create)+len(p.resize)+len(p.deletes) != 0 {
				t.Fatalf("editing CD drives must not change disk files: %+v", p)
			}
			disks = dom.Find("devices").All("disk")
			wantCount := 2
			if tc.add {
				wantCount++
			}
			if len(disks) != wantCount {
				t.Fatalf("got %d drives, want %d", len(disks), wantCount)
			}
			if disks[0].Find("address") != pci || disks[0].Find("target").Attr("dev") != "vda" ||
				disks[0].Find("source").Attr("file") != filepath.Join(dir, "disk.qcow2") || bootOrder(disks[0]) != 1 {
				t.Fatal("VirtIO system disk, address, source or boot order changed")
			}
			for i, d := range disks[1:] {
				wantTarget := targetPrefix(tc.bus) + letters(i)
				wantISO, wantBoot := "installer.iso", 2
				if tc.add && ((tc.first && i == 0) || (!tc.first && i == 1)) {
					wantISO, wantBoot = "drivers.iso", 0
				}
				if d.Find("target").Attr("dev") != wantTarget || d.Find("target").Attr("bus") != tc.bus ||
					d.Find("source").Attr("file") != filepath.Join(isoDir, wantISO) || bootOrder(d) != wantBoot {
					t.Fatalf("wrong CD target, source or boot order: %s", d.String())
				}
				if tc.add && d.Find("address") != nil {
					t.Fatalf("stale explicit drive slot remains: %s", d.String())
				}
				if !tc.add && d.Find("address") != slot {
					t.Fatal("unmodified drive slot was not preserved")
				}
			}
		})
	}
}
