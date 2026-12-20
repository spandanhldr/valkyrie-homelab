package files

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// openat2(2): every path is resolved by the kernel inside the folder the helper was
// opened on. With RESOLVE_BENEATH it refuses anything that leaves it (".." or symlinks);
// with RESOLVE_IN_ROOT (used when that folder is "/") absolute symlinks such as
// /bin/sh -> /bin/busybox resolve normally. /proc "magic" links are never followed.
const (
	sysOpenat2          = 437
	resolveBeneath      = 0x08
	resolveInRoot       = 0x10
	resolveNoMagiclinks = 0x02
)

type openHow struct {
	Flags   uint64
	Mode    uint64
	Resolve uint64
}

func openat2(dirfd int, path string, flags int, mode uint32, resolve uint64) (int, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	how := openHow{Flags: uint64(flags | syscall.O_CLOEXEC), Mode: uint64(mode), Resolve: resolve | resolveNoMagiclinks}
	fd, _, errno := syscall.Syscall6(sysOpenat2, uintptr(dirfd), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
	if errno != 0 {
		if errno == syscall.EXDEV {
			return -1, ErrOutside
		}
		return -1, errno
	}
	return int(fd), nil
}

var (
	ErrOutside = errors.New("That location is outside the folders this file manager can open.")
	ErrName    = errors.New(`Names cannot be empty, "." or "..", or contain / or control characters.`)
	ErrPath    = errors.New("Invalid path")
)

// Name validates one path component.
func Name(n string) (string, error) {
	if n == "" || n == "." || n == ".." || len(n) > 255 || strings.ContainsAny(n, "/\\") {
		return "", ErrName
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return "", ErrName
		}
	}
	return n, nil
}

// Parts splits a path relative to the helper's top folder ("" is that folder) into
// validated components.
func Parts(rel string) ([]string, error) {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return nil, nil
	}
	if len(rel) > 4096 {
		return nil, ErrPath
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if _, err := Name(p); err != nil {
			return nil, ErrPath
		}
	}
	return parts, nil
}

func Clean(rel string) (string, error) {
	p, err := Parts(rel)
	return strings.Join(p, "/"), err
}

// Home is an open handle on the helper's top folder: "/" for the file manager (the
// kernel's normal permissions then decide what the account may read or change).
type Home struct {
	FD      int
	Path    string // absolute path of the top folder
	HomeRel string // the administrator's home folder, relative to Path ("home/<admin>")
	AsRoot  bool   // the helper runs as root ("Open as root"): system areas are guarded
}

func OpenHome(path string) (*Home, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &Home{FD: fd, Path: path}, nil
}

func (h *Home) resolve() uint64 {
	if h.Path == "/" {
		return resolveInRoot
	}
	return resolveBeneath
}

// Open resolves rel beneath home. rel "" opens home itself.
func (h *Home) Open(rel string, flags int, mode uint32) (*os.File, error) {
	clean, err := Clean(rel)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		clean = "."
	}
	fd, err := openat2(h.FD, clean, flags, mode, h.resolve())
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, errors.New("Not found: /" + strings.Trim(rel, "/"))
		}
		return nil, err
	}
	return os.NewFile(uintptr(fd), clean), nil
}

// Dir opens a folder beneath home.
func (h *Home) Dir(rel string) (*os.File, error) {
	return h.Open(rel, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
}

// Proc returns a /proc path for name inside an opened folder. It refers to that exact
// folder even if paths change meanwhile; name is a single validated component.
func Proc(dir *os.File, name string) string {
	p := "/proc/self/fd/" + itoa(int(dir.Fd()))
	if name != "" {
		p += "/" + name
	}
	return p
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
