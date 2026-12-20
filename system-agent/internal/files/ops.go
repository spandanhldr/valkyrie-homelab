// Package files implements the file manager's operations. They run in a helper process
// that has dropped to the administrator account (like an SFTP login) and works on the
// whole file system with that account's normal permissions. A second helper runs as
// root only while "Open as root" is unlocked with the password; it refuses to touch the
// top-level system folders and the kernel's pseudo file systems. Every path is resolved
// by the kernel (openat2), and a mount point is never deleted with what is inside it.
package files

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	Reserve      = 256 << 20 // always keep this much free (home is usually RAM)
	PreviewLimit = 1 << 20
	MaxItems     = 20000
	MaxUpload    = 64 << 30
)

type Entry struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Link  bool   `json:"link"`
	Size  *int64 `json:"size"`
	MTime int64  `json:"mtime"`
	Mode  string `json:"mode"`
}

type Storage struct {
	Free   uint64 `json:"free"`
	Total  uint64 `json:"total"`
	FSType string `json:"fstype"`
	RAM    bool   `json:"ram"`
}

type Listing struct {
	Path     string  `json:"path"`
	Entries  []Entry `json:"entries"`
	Home     string  `json:"home"` // administrator's home folder, relative to "/"
	Storage  Storage `json:"storage"`
	Writable bool    `json:"writable"`
	Root     bool    `json:"root"` // listed by the root helper
}

// fstatat stats name inside dir via an O_PATH handle (portable across architectures).
func fstatat(dir *os.File, name string, follow bool) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	flags := oPath | syscall.O_CLOEXEC
	if !follow {
		flags |= syscall.O_NOFOLLOW
	}
	fd, err := syscall.Openat(int(dir.Fd()), name, flags, 0)
	if err != nil {
		return st, err
	}
	defer syscall.Close(fd)
	err = syscall.Fstat(fd, &st)
	return st, err
}

func modeString(m uint32) string {
	return (fs.FileMode(m&0o777) | modeType(m)).String()
}

func modeType(m uint32) fs.FileMode {
	switch m & syscall.S_IFMT {
	case syscall.S_IFDIR:
		return fs.ModeDir
	case syscall.S_IFLNK:
		return fs.ModeSymlink
	case syscall.S_IFREG:
		return 0
	}
	return fs.ModeIrregular
}

func (h *Home) storage(dir *os.File, rel string) Storage {
	var s syscall.Statfs_t
	out := Storage{}
	if syscall.Fstatfs(int(dir.Fd()), &s) == nil {
		out.Free, out.Total = s.Bavail*uint64(s.Bsize), s.Blocks*uint64(s.Bsize)
	}
	full := path.Join(h.Path, rel)
	best := ""
	if data, err := os.ReadFile("/proc/mounts"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 3 {
				continue
			}
			target := strings.ReplaceAll(f[1], `\040`, " ")
			if (full == target || strings.HasPrefix(full, strings.TrimRight(target, "/")+"/")) && len(target) >= len(best) {
				best, out.FSType = target, f[2]
			}
		}
	}
	out.RAM = out.FSType == "tmpfs" || out.FSType == "ramfs" || out.FSType == "rootfs"
	return out
}

func (h *Home) List(rel string) (*Listing, error) {
	clean, err := Clean(rel)
	if err != nil {
		return nil, err
	}
	dir, err := h.Dir(clean)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(MaxItems)
	if err != nil && err != io.EOF {
		return nil, err
	}
	out := &Listing{Path: clean, Entries: make([]Entry, 0, len(names)), Home: h.HomeRel, Storage: h.storage(dir, clean), Root: h.AsRoot}
	out.Writable = syscall.Faccessat(int(dir.Fd()), ".", 2, 0) == nil
	for _, n := range names {
		lst, err := fstatat(dir, n, false)
		if err != nil {
			continue
		}
		e := Entry{Name: n, MTime: lst.Mtim.Sec, Mode: modeString(lst.Mode)}
		st := lst
		if lst.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			e.Link = true
			if st, err = fstatat(dir, n, true); err != nil {
				e.Type = "broken"
				out.Entries = append(out.Entries, e)
				continue
			}
			e.MTime = st.Mtim.Sec
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			e.Type = "dir"
		case syscall.S_IFREG:
			e.Type = "file"
			size := st.Size
			e.Size = &size
		default:
			e.Type = "other"
		}
		out.Entries = append(out.Entries, e)
	}
	return out, nil
}

func exists(dir *os.File, name string) bool {
	_, err := fstatat(dir, name, false)
	return err == nil
}

func (h *Home) Mkdir(rel, name string) error {
	if _, err := Name(name); err != nil {
		return err
	}
	dir, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Mkdirat(int(dir.Fd()), name, 0o755); err != nil {
		if err == syscall.EEXIST {
			return ErrExists
		}
		return err
	}
	return nil
}

var ErrExists = errors.New("An item with that name already exists.")

const renameNoReplace = 1

func renameat2(olddir *os.File, oldname string, newdir *os.File, newname string, flags uint) error {
	a, err := syscall.BytePtrFromString(oldname)
	if err != nil {
		return err
	}
	b, err := syscall.BytePtrFromString(newname)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(sysRenameat2, olddir.Fd(), uintptrOf(a), newdir.Fd(), uintptrOf(b), uintptr(flags), 0)
	if errno != 0 {
		if errno == syscall.EEXIST || errno == syscall.ENOTEMPTY {
			return ErrExists
		}
		return errno
	}
	return nil
}

func (h *Home) Rename(rel, name, newName string) error {
	if _, err := Name(name); err != nil {
		return err
	}
	if _, err := Name(newName); err != nil {
		return err
	}
	dir, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	if !exists(dir, name) {
		return errors.New("Not found: " + name)
	}
	return renameat2(dir, name, dir, newName, renameNoReplace)
}

func (h *Home) Delete(rel string, names []string) error {
	dir, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, n := range names {
		if _, err := Name(n); err != nil {
			return err
		}
		st, err := fstatat(dir, n, false)
		if err != nil {
			return errors.New("Not found: " + n)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
			if m := mountInside(dir, n); m != "" {
				return fmt.Errorf("%s holds a mounted file system (%s). Unmount it first (Disks page); nothing was deleted.", n, m)
			}
			// RemoveAll uses unlinkat/openat internally and never follows symlinks.
			if err := os.RemoveAll(Proc(dir, n)); err != nil {
				return err
			}
		} else if err := syscall.Unlinkat(int(dir.Fd()), n); err != nil {
			return err
		}
	}
	return nil
}

// mountInside returns a mount point at or below the folder name inside dir, if any.
// Deleting such a folder would erase a whole disk (or a system file system).
func mountInside(dir *os.File, name string) string {
	parent, err := os.Readlink(Proc(dir, ""))
	if err != nil {
		return "unknown location"
	}
	target := path.Join(parent, name)
	data, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return "mount table unreadable"
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		m := strings.ReplaceAll(f[1], `\040`, " ")
		if m == target || strings.HasPrefix(m, target+"/") {
			return m
		}
	}
	return ""
}

func into(src, dst []string, name string) bool {
	full := append(append([]string{}, src...), name)
	if len(dst) < len(full) {
		return false
	}
	for i := range full {
		if dst[i] != full[i] {
			return false
		}
	}
	return true
}

// realInto also catches moves into a folder reached through a symlink.
func realInto(src *os.File, name string, dst *os.File) bool {
	a, err1 := os.Readlink(Proc(src, ""))
	b, err2 := os.Readlink(Proc(dst, ""))
	if err1 != nil || err2 != nil {
		return true
	}
	a = path.Join(a, name)
	return b == a || strings.HasPrefix(b, a+"/")
}

func (h *Home) Move(rel string, names []string, dest string) error {
	sp, err := Parts(rel)
	if err != nil {
		return err
	}
	dp, err := Parts(dest)
	if err != nil {
		return err
	}
	src, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := h.Dir(dest)
	if err != nil {
		return errors.New("Destination is not a folder")
	}
	defer dst.Close()
	for _, n := range names {
		if _, err := Name(n); err != nil {
			return err
		}
		if !exists(src, n) {
			return errors.New("Not found: " + n)
		}
		if into(sp, dp, n) || realInto(src, n, dst) {
			return fmt.Errorf("Cannot move %q into itself.", n)
		}
		if exists(dst, n) {
			return fmt.Errorf("%q already exists in the destination.", n)
		}
	}
	for _, n := range names {
		if err := renameat2(src, n, dst, n, renameNoReplace); err != nil {
			if err == syscall.EXDEV {
				return errors.New("Moving between drives is not supported. Copy, then delete.")
			}
			return err
		}
	}
	return nil
}

func free(dir *os.File) uint64 {
	var s syscall.Statfs_t
	if syscall.Fstatfs(int(dir.Fd()), &s) != nil {
		return 0
	}
	return s.Bavail * uint64(s.Bsize)
}

func ensureSpace(dir *os.File, need uint64) error {
	if need+Reserve > free(dir) {
		return errors.New("Not enough space; keeping 256 MB free for the server.")
	}
	return nil
}

func openChild(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := syscall.Openat(int(dir.Fd()), name, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, mode)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// Copy copies ordinary files and folders. It never follows or copies symbolic links,
// never overwrites, and checks free space first.
func (h *Home) Copy(rel string, names []string, dest string) error {
	sp, err := Parts(rel)
	if err != nil {
		return err
	}
	dp, err := Parts(dest)
	if err != nil {
		return err
	}
	src, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := h.Dir(dest)
	if err != nil {
		return errors.New("Destination is not a folder")
	}
	defer dst.Close()
	items := 0
	var size func(dir *os.File, name string, depth int) (uint64, error)
	size = func(dir *os.File, name string, depth int) (uint64, error) {
		items++
		if items > MaxItems || depth > 64 {
			return 0, errors.New("Copy is limited to 20,000 items and 64 folder levels per operation.")
		}
		st, err := fstatat(dir, name, false)
		if err != nil {
			return 0, err
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFREG:
			return uint64(st.Size), nil
		case syscall.S_IFDIR:
			sub, err := openChild(dir, name, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
			if err != nil {
				return 0, err
			}
			defer sub.Close()
			kids, err := sub.Readdirnames(-1)
			if err != nil {
				return 0, err
			}
			var total uint64
			for _, k := range kids {
				n, err := size(sub, k, depth+1)
				if err != nil {
					return 0, err
				}
				total += n
			}
			return total, nil
		}
		return 0, errors.New("Copy supports ordinary files and folders only (no symbolic links or special files).")
	}
	var total uint64
	for _, n := range names {
		if _, err := Name(n); err != nil {
			return err
		}
		if into(sp, dp, n) || realInto(src, n, dst) {
			return errors.New("Cannot copy a folder into itself.")
		}
		if exists(dst, n) {
			return fmt.Errorf("%q already exists in the destination.", n)
		}
		s, err := size(src, n, 0)
		if err != nil {
			return err
		}
		total += s
	}
	if err := ensureSpace(dst, total); err != nil {
		return err
	}
	var one func(a, b *os.File, name string) error
	one = func(a, b *os.File, name string) error {
		st, err := fstatat(a, name, false)
		if err != nil {
			return err
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
			from, err := openChild(a, name, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
			if err != nil {
				return err
			}
			defer from.Close()
			if err := syscall.Mkdirat(int(b.Fd()), name, 0o700); err != nil {
				return err
			}
			to, err := openChild(b, name, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
			if err == nil {
				defer to.Close()
				var kids []string
				if kids, err = from.Readdirnames(-1); err == nil {
					for _, k := range kids {
						if err = one(from, to, k); err != nil {
							break
						}
					}
				}
			}
			if err != nil {
				os.RemoveAll(Proc(b, name))
			}
			return err
		}
		in, err := openChild(a, name, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer in.Close()
		if fi, err := in.Stat(); err != nil || !fi.Mode().IsRegular() {
			return errors.New("Source is not an ordinary file.")
		}
		out, err := openChild(b, name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL, 0o600|(st.Mode&0o100))
		if err != nil {
			return err
		}
		_, err = io.Copy(spaceWriter{out, b}, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			syscall.Unlinkat(int(b.Fd()), name)
		}
		return err
	}
	done := []string{}
	for _, n := range names {
		if err := one(src, dst, n); err != nil {
			for _, d := range done {
				os.RemoveAll(Proc(dst, d))
			}
			return err
		}
		done = append(done, n)
	}
	return nil
}

// spaceWriter refuses to fill the disk below the reserve while writing.
type spaceWriter struct {
	f   *os.File
	dir *os.File
}

func (w spaceWriter) Write(p []byte) (int, error) {
	if err := ensureSpace(w.dir, uint64(len(p))); err != nil {
		return 0, err
	}
	return w.f.Write(p)
}

func (h *Home) Exists(rel string, names []string) ([]string, error) {
	dir, err := h.Dir(rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	out := []string{}
	for _, n := range names {
		if _, err := Name(n); err == nil && exists(dir, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

type Preview struct {
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

func (h *Home) Preview(rel string) (*Preview, error) {
	f, err := h.Open(rel, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("Not a file")
	}
	if st.Size() > PreviewLimit {
		return &Preview{Kind: "large"}, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, PreviewLimit))
	if err != nil {
		return nil, err
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 || !utf8.Valid(data) {
		return &Preview{Kind: "binary"}, nil
	}
	return &Preview{Kind: "text", Text: string(data)}, nil
}

// Stat reports whether rel is a file or a folder (for download tickets).
func (h *Home) Stat(rel string) (string, string, error) {
	f, err := h.Open(rel, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	name := path.Base("/" + rel)
	if rel == "" || name == "/" {
		name = "home"
	}
	switch {
	case st.IsDir():
		return "dir", name, nil
	case st.Mode().IsRegular():
		return "file", name, nil
	}
	return "", "", errors.New("Not a file or folder")
}

// Read opens a regular file for download.
func (h *Home) Read(rel string) (*os.File, int64, error) {
	f, err := h.Open(rel, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, 0, errors.New("Not a file")
	}
	return f, st.Size(), nil
}

// Zip streams a folder as an uncompressed zip, skipping symbolic links and special files.
// Whatever is left out (unreadable, links, special files, nesting deeper than 64) is listed
// in NOT-INCLUDED.txt at the end of the zip, so an incomplete download is never silent.
func (h *Home) Zip(rel string, w io.Writer) error {
	dir, err := h.Dir(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	base := path.Base("/" + rel)
	if rel == "" {
		base = "home"
	}
	z := zip.NewWriter(w)
	var skipped []string
	skip := func(name, why string) {
		if len(skipped) < 10000 {
			skipped = append(skipped, name+"  ("+why+")")
		}
	}
	var walk func(d *os.File, prefix string, depth int) error
	walk = func(d *os.File, prefix string, depth int) error {
		if depth > 64 {
			skip(prefix, "folders nested too deep")
			return nil
		}
		names, err := d.Readdirnames(-1)
		if err != nil {
			skip(prefix, "folder could not be read")
			return nil
		}
		sort.Strings(names)
		for _, n := range names {
			st, err := fstatat(d, n, false)
			if err != nil {
				skip(prefix+n, "could not be read")
				continue
			}
			switch st.Mode & syscall.S_IFMT {
			case syscall.S_IFDIR:
				sub, err := openChild(d, n, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
				if err != nil {
					skip(prefix+n+"/", "no permission")
					continue
				}
				err = walk(sub, prefix+n+"/", depth+1)
				sub.Close()
				if err != nil {
					return err
				}
			case syscall.S_IFREG:
				f, err := openChild(d, n, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
				if err != nil {
					skip(prefix+n, "no permission")
					continue
				}
				hdr := &zip.FileHeader{Name: prefix + n, Method: zip.Store, Modified: time.Unix(st.Mtim.Sec, 0)}
				hdr.SetMode(fs.FileMode(st.Mode & 0o777))
				out, err := z.CreateHeader(hdr)
				if err == nil {
					_, err = io.Copy(out, f)
				}
				f.Close()
				if err != nil {
					return err // the client went away
				}
			case syscall.S_IFLNK:
				skip(prefix+n, "symbolic link")
			default:
				skip(prefix+n, "special file")
			}
		}
		return nil
	}
	if err := walk(dir, base+"/", 0); err != nil {
		return err
	}
	if len(skipped) > 0 {
		out, err := z.Create(base + "/NOT-INCLUDED.txt")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(out, "These were not included in the download:\n\n"+strings.Join(skipped, "\n")+"\n"); err != nil {
			return err
		}
	}
	return z.Close()
}

// Upload writes body to dir/name. Folder uploads pass "photos/2024/a.jpg": missing
// folders are created; nothing is followed through a symbolic link.
func (h *Home) Upload(dirRel, name string, length int64, replace bool, mtime int64, body io.Reader) error {
	parts, err := Parts(name)
	if err != nil || len(parts) == 0 {
		return errors.New("Missing or invalid file name")
	}
	if length < 0 || length > MaxUpload {
		return errors.New("Files must be under 64 GiB.")
	}
	dir, err := h.Dir(dirRel)
	if err != nil {
		return err
	}
	defer func() { dir.Close() }()
	for _, p := range parts[:len(parts)-1] {
		if err := syscall.Mkdirat(int(dir.Fd()), p, 0o755); err != nil && err != syscall.EEXIST {
			return err
		}
		next, err := openChild(dir, p, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			return errors.New("Refusing to upload through a symbolic link or file.")
		}
		dir.Close()
		dir = next
	}
	final := parts[len(parts)-1]
	if st, err := fstatat(dir, final, false); err == nil {
		if !replace || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
			return ErrExists
		}
	}
	if err := ensureSpace(dir, uint64(length)); err != nil {
		return fmt.Errorf("Not enough space: %d MiB needed, %d MiB free.", length>>20, int64(free(dir)-min(free(dir), Reserve))>>20)
	}
	var rnd [4]byte
	rand.Read(rnd[:])
	short := final
	if len(short) > 200 {
		short = short[:200]
	}
	tmp := "." + short + "." + hex.EncodeToString(rnd[:]) + ".part"
	out, err := openChild(dir, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(body, length))
	if err == nil && n != length {
		err = errors.New("Upload interrupted")
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && mtime > 0 {
		ts := []syscall.Timespec{syscall.NsecToTimespec(mtime * 1e6), syscall.NsecToTimespec(mtime * 1e6)}
		utimensat(dir, tmp, ts)
	}
	if err == nil {
		if replace {
			err = syscall.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), final)
		} else {
			err = renameat2(dir, tmp, dir, final, renameNoReplace)
		}
	}
	if err != nil {
		syscall.Unlinkat(int(dir.Fd()), tmp)
	}
	return err
}
