package sysinfo

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// device builds an SMBIOS "Memory Device" structure of the given length.
func device(length, size, speed, max int, kind byte, slot string) []byte {
	d := make([]byte, length)
	d[0], d[1], d[0x10], d[0x12] = 17, byte(length), 1, kind
	binary.LittleEndian.PutUint16(d[0x0C:], uint16(size))
	if length >= 0x17 {
		binary.LittleEndian.PutUint16(d[0x15:], uint16(max))
	}
	if length >= 0x22 {
		binary.LittleEndian.PutUint16(d[0x20:], uint16(speed))
	}
	return append(append(d, slot...), 0, 0)
}

func join(parts ...[]byte) (out []byte) {
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestMemoryModules(t *testing.T) {
	bios := append([]byte{0, 5, 0, 0, 1}, "Vendor\x00Version\x00\x00"...)
	bare := []byte{32, 4, 1, 0, 0, 0} // a structure without text
	end := []byte{127, 4, 2, 0, 0, 0}
	big := device(0x5C, 0x7FFF, 0xFFFF, 0xFFFF, 0x22, "DIMM 2")
	binary.LittleEndian.PutUint32(big[0x1C:], 48<<10)
	binary.LittleEndian.PutUint32(big[0x58:], 70000)
	table := join(bios, bare, device(0x28, 8192, 2667, 3200, 0x1A, "DIMM 0"), device(0x28, 0, 0, 0, 2, "EMPTY"), big,
		device(0x1B, 2048, 0, 1333, 0x18, "OLD\x01"), device(0x15, 0x8200, 0, 0, 0x99, ""), end, device(0x28, 8192, 1, 1, 0x1A, "after the end"))
	want := []Module{{"DIMM 0", "DDR4", 8 << 30, 2667}, {"DIMM 2", "DDR5", 48 << 30, 70000}, {"OLD", "DDR3", 2 << 30, 0}, {"", "", 512 << 10, 0}}
	if got := parseModules(table); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// Cut off or damaged anywhere: never a panic, and only whole modules.
	for i := range table {
		if got := parseModules(table[:i]); len(got) > len(want) {
			t.Fatalf("cut at %d: %+v", i, got)
		}
		bad := append([]byte{}, table...)
		bad[i] ^= 0xFF
		parseModules(bad)
	}

	s := New()
	s.Sys = t.TempDir()
	if m := s.Memory(); m.Speed != 0 || m.Modules == nil || len(m.Modules) != 0 { // no firmware table
		t.Fatalf("%+v", m)
	}
	dir := filepath.Join(s.Sys, "firmware/dmi/tables")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "DMI"), table, 0o400); err != nil {
		t.Fatal(err)
	}
	if m := s.Memory(); m.Speed != 2667 || len(m.Modules) != 4 {
		t.Fatalf("%+v", m)
	}
}
