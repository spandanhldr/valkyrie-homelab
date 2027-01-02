package sysinfo

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Module is one installed memory module, as the server's firmware describes it.
type Module struct {
	Slot  string `json:"slot"`
	Type  string `json:"type"`  // "DDR4"; empty when the firmware does not say
	Size  uint64 `json:"size"`  // bytes
	Speed int    `json:"speed"` // the speed it runs at, in MT/s; 0 when unknown
}

// Memory is what the firmware says about the installed memory. Speed is the slowest module's:
// all modules run at one speed.
type Memory struct {
	Speed   int      `json:"speed"`
	Modules []Module `json:"modules"`
}

// Memory reads the firmware's hardware table (SMBIOS). Only root may read it, and it cannot
// change while the server runs. Without one (many VMs and ARM boards) the result is empty.
func (s *Sampler) Memory() Memory {
	out := Memory{Modules: []Module{}}
	f, err := os.Open(filepath.Join(s.Sys, "firmware/dmi/tables/DMI"))
	if err != nil {
		return out
	}
	defer f.Close()
	table, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return out
	}
	out.Modules = parseModules(table)
	for _, m := range out.Modules {
		if m.Speed > 0 && (out.Speed == 0 || m.Speed < out.Speed) {
			out.Speed = m.Speed
		}
	}
	return out
}

// Memory types of SMBIOS structure 17 ("Memory Device", DMTF DSP0134).
var memoryTypes = map[byte]string{0x12: "DDR", 0x13: "DDR2", 0x18: "DDR3", 0x1A: "DDR4", 0x1B: "LPDDR", 0x1C: "LPDDR2",
	0x1D: "LPDDR3", 0x1E: "LPDDR4", 0x22: "DDR5", 0x23: "LPDDR5"}

// parseModules walks the SMBIOS structures: a header (type, length, handle), the fixed part,
// then text strings ended by an empty one. Older firmware has shorter structures, so each
// field is read only when it is there.
func parseModules(b []byte) []Module {
	out := []Module{}
	for len(b) >= 4 && len(out) < 256 {
		kind, size := b[0], int(b[1])
		if size < 4 || size > len(b) {
			break
		}
		d := b[:size]
		end := strings.Index(string(b[size:]), "\x00\x00")
		if end < 0 {
			break
		}
		text := strings.Split(string(b[size:size+end]), "\x00")
		b = b[size+end+2:]
		if kind == 127 { // end of table
			break
		}
		if kind != 17 || size < 0x15 {
			continue
		}
		word := func(at int) int {
			if at+2 > size {
				return 0
			}
			return int(binary.LittleEndian.Uint16(d[at:]))
		}
		long := func(at int) int {
			if at+4 > size {
				return 0
			}
			return int(binary.LittleEndian.Uint32(d[at:]) & 0x7fffffff)
		}
		m := Module{Type: memoryTypes[d[0x12]]}
		switch n := word(0x0C); {
		case n == 0 || n == 0xFFFF: // empty slot, or unknown
			continue
		case n == 0x7FFF: // too large for this field
			m.Size = uint64(long(0x1C)) << 20
		case n&0x8000 != 0:
			m.Size = uint64(n&0x7FFF) << 10
		default:
			m.Size = uint64(n) << 20
		}
		m.Speed = word(0x20) // configured speed: what it runs at, not the most it could
		if m.Speed == 0xFFFF {
			m.Speed = long(0x58)
		}
		if i := int(d[0x10]); i > 0 && i <= len(text) {
			m.Slot = strings.Map(func(r rune) rune {
				if r < 32 || r > 126 {
					return -1
				}
				return r
			}, strings.TrimSpace(text[i-1]))
			m.Slot = m.Slot[:min(len(m.Slot), 40)]
		}
		out = append(out, m)
	}
	return out
}
