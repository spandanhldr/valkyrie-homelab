package vm

import (
	"bufio"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// PCIDevice is a host PCI function that can be given to a VM.
type PCIDevice struct {
	Address  string   `json:"address"`
	Class    string   `json:"class"`
	Vendor   string   `json:"vendor"`
	Device   string   `json:"device"`
	Name     string   `json:"name"`
	Driver   string   `json:"driver"`
	Group    string   `json:"group"`    // IOMMU group ("" without IOMMU)
	Siblings []string `json:"siblings"` // other functions in the same group
	Host     bool     `json:"host"`     // used by the server itself (storage, the uplink, display)
	UsedBy   string   `json:"used_by"`  // VM that has it
}

type USBDevice struct {
	Vendor  string `json:"vendor"`
	Product string `json:"product"`
	Name    string `json:"name"`
	Bus     string `json:"bus"`
	UsedBy  string `json:"used_by"`
}

var classNames = map[string]string{"01": "Storage", "02": "Network", "03": "Display", "04": "Multimedia", "05": "Memory", "06": "Bridge",
	"07": "Communication", "08": "System", "09": "Input", "0c": "Serial bus (USB…)", "0d": "Wireless", "10": "Encryption", "11": "Signal processing", "12": "Accelerator"}

var (
	pciNamesOnce sync.Once
	pciNames     map[string]string // "vvvv" and "vvvv:dddd"
)

// loadPCINames reads pci.ids (hwdata-pci) for readable names, if installed.
func loadPCINames() {
	pciNames = map[string]string{}
	for _, p := range []string{"/usr/share/hwdata/pci.ids", "/usr/share/misc/pci.ids", "/usr/share/pci.ids"} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		vendor := ""
		for sc.Scan() {
			line := sc.Text()
			if line == "" || line[0] == '#' {
				continue
			}
			if strings.HasPrefix(line, "C ") {
				break // device classes follow
			}
			if line[0] != '\t' && len(line) > 6 {
				vendor = line[:4]
				pciNames[vendor] = strings.TrimSpace(line[4:])
			} else if strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "\t\t") && len(line) > 7 && vendor != "" {
				pciNames[vendor+":"+line[1:5]] = strings.TrimSpace(line[5:])
			}
		}
		f.Close()
		return
	}
}

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// usedBy maps "pci:<addr>" and "usb:<vendor>:<product>" to the VM that lists them.
func (m *Manager) usedBy() map[string]string {
	out := map[string]string{}
	for _, f := range m.dirs() {
		data, err := os.ReadFile(filepath.Join(f.path, "domain.xml"))
		if err != nil {
			continue
		}
		dom, err := ParseXML(data)
		if err != nil {
			continue
		}
		for _, h := range m.hardware(dom).HostDevs {
			if h.Type == "pci" {
				out["pci:"+h.Address] = filepath.Base(f.path)
			} else {
				out["usb:"+h.Vendor+":"+h.Product] = filepath.Base(f.path)
			}
		}
	}
	return out
}

// HostDevices lists PCI functions (with IOMMU groups) and USB devices.
func (m *Manager) HostDevices() ([]PCIDevice, []USBDevice) {
	pciNamesOnce.Do(loadPCINames)
	used := m.usedBy()
	hostDrivers := map[string]bool{"ahci": true, "nvme": true, "xhci_hcd": true, "ehci-pci": true, "pcieport": true, "i915": true, "amdgpu": true,
		"nouveau": true, "virtio-pci": true, "megaraid_sas": true, "mpt3sas": true, "ata_piix": true}
	uplinkDev := ""
	if up, err := uplink(); err == nil {
		if p, err := filepath.EvalSymlinks("/sys/class/net/" + up.Dev + "/device"); err == nil {
			uplinkDev = filepath.Base(p)
		}
	}
	pcis := []PCIDevice{}
	entries, _ := os.ReadDir("/sys/bus/pci/devices")
	for _, e := range entries {
		dir := filepath.Join("/sys/bus/pci/devices", e.Name())
		class := strings.TrimPrefix(readTrim(filepath.Join(dir, "class")), "0x")
		if len(class) < 2 || class[:2] == "06" { // host bridges, PCI bridges
			continue
		}
		vendor := strings.TrimPrefix(readTrim(filepath.Join(dir, "vendor")), "0x")
		device := strings.TrimPrefix(readTrim(filepath.Join(dir, "device")), "0x")
		d := PCIDevice{Address: e.Name(), Class: classNames[class[:2]], Vendor: vendor, Device: device, Siblings: []string{}}
		if d.Class == "" {
			d.Class = "Other"
		}
		d.Name = strings.TrimSpace(pciNames[vendor] + " " + pciNames[vendor+":"+device])
		if d.Name == "" {
			d.Name = vendor + ":" + device
		}
		if drv, err := os.Readlink(filepath.Join(dir, "driver")); err == nil {
			d.Driver = filepath.Base(drv)
		}
		if g, err := os.Readlink(filepath.Join(dir, "iommu_group")); err == nil {
			d.Group = filepath.Base(g)
			members, _ := os.ReadDir(filepath.Join(dir, "iommu_group", "devices"))
			for _, mem := range members {
				if mem.Name() != e.Name() {
					d.Siblings = append(d.Siblings, mem.Name())
				}
			}
		}
		d.Host = (hostDrivers[d.Driver] && d.Driver != "vfio-pci") || e.Name() == uplinkDev
		d.UsedBy = used["pci:"+e.Name()]
		pcis = append(pcis, d)
	}
	usbs := []USBDevice{}
	entries, _ = os.ReadDir("/sys/bus/usb/devices")
	for _, e := range entries {
		dir := filepath.Join("/sys/bus/usb/devices", e.Name())
		if strings.Contains(e.Name(), ":") || strings.HasPrefix(e.Name(), "usb") {
			continue // interfaces and root hubs
		}
		if readTrim(filepath.Join(dir, "bDeviceClass")) == "09" {
			continue // hubs
		}
		v, p := readTrim(filepath.Join(dir, "idVendor")), readTrim(filepath.Join(dir, "idProduct"))
		if v == "" || p == "" {
			continue
		}
		name := strings.TrimSpace(readTrim(filepath.Join(dir, "manufacturer")) + " " + readTrim(filepath.Join(dir, "product")))
		if name == "" {
			name = v + ":" + p
		}
		u := USBDevice{Vendor: "0x" + v, Product: "0x" + p, Name: name, Bus: e.Name()}
		u.UsedBy = used["usb:"+u.Vendor+":"+u.Product]
		usbs = append(usbs, u)
	}
	sort.Slice(pcis, func(i, j int) bool { return pcis[i].Address < pcis[j].Address })
	sort.Slice(usbs, func(i, j int) bool { return usbs[i].Bus < usbs[j].Bus })
	return pcis, usbs
}

// CPUModels lists the named CPU models libvirt can use on this host (cached).
func (m *Manager) CPUModels() []string {
	m.lvMu.Lock()
	cached := m.models
	m.lvMu.Unlock()
	if cached != nil {
		return cached
	}
	typ := "qemu"
	if kvmUsable() {
		typ = "kvm"
	}
	out, err := virsh("domcapabilities", "--virttype", typ)
	models := []string{}
	var videos map[string]bool
	if err == nil {
		if dom, err := ParseXML([]byte(out)); err == nil {
			// Alpine ships some QEMU devices as separate packages: list what this build has.
			if v := dom.Find("devices/video"); v != nil {
				for _, e := range v.All("enum") {
					if e.Attr("name") == "modelType" {
						videos = map[string]bool{}
						for _, val := range e.All("value") {
							videos[strings.TrimSpace(val.Text)] = true
						}
					}
				}
			}
			if cpu := dom.Find("cpu"); cpu != nil {
				for _, mode := range cpu.All("mode") {
					if mode.Attr("name") != "custom" {
						continue
					}
					for _, mo := range mode.All("model") {
						if mo.Attr("usable") == "yes" {
							models = append(models, strings.TrimSpace(mo.Text))
						}
					}
				}
			}
		}
	}
	sort.Strings(models)
	if err == nil {
		m.lvMu.Lock()
		m.models, m.videos = models, videos
		m.lvMu.Unlock()
	}
	return models
}

// videoFor returns want if this QEMU build offers it, else the closest model it does offer.
func (m *Manager) videoFor(want string) string {
	m.CPUModels() // fills the cache
	m.lvMu.Lock()
	videos := m.videos
	m.lvMu.Unlock()
	if want == "none" || videos == nil || videos[want] {
		return want
	}
	for _, alt := range []string{"virtio", "vga", "bochs", "qxl", "ramfb"} {
		if videos[alt] {
			m.lvMu.Lock()
			if !m.videoLogged[want] {
				if m.videoLogged == nil {
					m.videoLogged = map[string]bool{}
				}
				m.videoLogged[want] = true
				log.Printf("VMs: video model %s is not available in this QEMU build, using %s", want, alt)
			}
			m.lvMu.Unlock()
			return alt
		}
	}
	return want
}
