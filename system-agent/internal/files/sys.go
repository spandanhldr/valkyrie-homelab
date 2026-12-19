package files

import (
	"os"
	"syscall"
	"unsafe"
)

func uintptrOf(b *byte) uintptr { return uintptr(unsafe.Pointer(b)) }

func utimensat(dir *os.File, name string, ts []syscall.Timespec) {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return
	}
	syscall.Syscall6(syscall.SYS_UTIMENSAT, dir.Fd(), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&ts[0])), atSymlinkNoFollow, 0, 0)
}

const atSymlinkNoFollow = 0x100
const oPath = 0x200000
