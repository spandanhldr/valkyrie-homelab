// Package state keeps the backend's small settings files (app card edits, discovered
// apps) on the boot USB. The backend writes them in RAM as valapi; the agent copies an
// allowlisted set to USB and restores them at boot, never following symbolic links.
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type File struct {
	Name  string
	Limit int64
	Kind  byte // '{' object or '[' array
}

var Files = []File{{"apps.json", 5 << 20, '{'}, {"discovered.json", 1 << 20, '['}, {"dashboard.json", 256 << 10, '{'}}

type Store struct {
	Dir    string   // RAM folder owned by the backend
	USB    string   // persistent copy, root only
	Legacy []string // older USB locations to migrate from
	UID    int
	GID    int
}

func Default(uid, gid int) *Store {
	return &Store{Dir: "/var/lib/valkyrie-api", USB: "/media/usb/valkyrie-api",
		Legacy: []string{"/media/usb/valkyrie-home"}, UID: uid, GID: gid}
}

func valid(b []byte, f File) bool {
	if int64(len(b)) > f.Limit || len(b) == 0 || !json.Valid(b) {
		return false
	}
	return bytes.TrimLeft(b, " \t\r\n")[0] == f.Kind
}

// readRegular reads a regular file without following a final symlink.
func readRegular(path string, limit int64) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, limit+1))
}

func atomic(path string, data []byte) error {
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Prepare creates the RAM folder for the backend and restores saved files into it.
func (s *Store) Prepare() error {
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(s.Dir)
	if err != nil || !st.IsDir() {
		return errors.New("state folder is not a directory")
	}
	if err := os.Chown(s.Dir, s.UID, s.GID); err != nil {
		return err
	}
	if err := os.Chmod(s.Dir, 0700); err != nil {
		return err
	}
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, f := range Files {
		var data []byte
		for _, src := range append([]string{s.USB}, s.Legacy...) {
			if b, err := readRegular(filepath.Join(src, f.Name), f.Limit); err == nil && valid(b, f) {
				data = b
				break
			}
		}
		if data == nil {
			continue
		}
		// O_EXCL + O_NOFOLLOW relative to the opened folder: never overwrite or follow links.
		fd, err := syscall.Openat(int(dir.Fd()), f.Name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
		if err != nil {
			continue
		}
		out := os.NewFile(uintptr(fd), f.Name)
		_, werr := out.Write(data)
		if werr == nil {
			werr = out.Chown(s.UID, s.GID)
		}
		out.Close()
		if werr != nil {
			log.Printf("Could not restore %s: %v", f.Name, werr)
		}
	}
	return nil
}

// Save copies changed, valid files to the USB.
func (s *Store) Save() {
	if err := os.MkdirAll(s.USB, 0700); err != nil {
		return
	}
	for _, f := range Files {
		b, err := readRegular(filepath.Join(s.Dir, f.Name), f.Limit)
		if err != nil || !valid(b, f) {
			continue
		}
		dst := filepath.Join(s.USB, f.Name)
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, b) {
			continue
		}
		if err := atomic(dst, b); err != nil {
			log.Printf("Could not save %s on USB: %v", f.Name, err)
		}
	}
}

func (s *Store) Run(stop <-chan struct{}, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			s.Save()
			return
		case <-t.C:
			s.Save()
		}
	}
}
