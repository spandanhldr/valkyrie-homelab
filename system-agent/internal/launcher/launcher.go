// Package launcher keeps the Django frontend running. The installer's homepage component
// packs the local homepage/ folder into a release zip and leaves it as incoming.zip on the
// boot USB; the launcher checks it before switching to it, keeps the last two good
// releases there, and runs Django as the valhome account. Nothing is downloaded, and
// nothing from a release ever runs as root.
package launcher

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Launcher struct {
	Work    string // /run/valkyrie-home
	USB     string // /media/usb/valkyrie-home: current.zip, previous.zip, incoming.zip
	LogFile string // /var/log/valkyrie-home.log (Django output and launcher events)
	User    string
	Addr    string
	Python  string

	events *log.Logger
	proc   *exec.Cmd
	exited chan struct{}
	rev    string
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

func New() *Launcher {
	return &Launcher{Work: "/run/valkyrie-home", USB: "/media/usb/valkyrie-home",
		LogFile: "/var/log/valkyrie-home.log", User: "valhome", Addr: "127.0.0.1:80", Python: "/usr/bin/python3"}
}

func (l *Launcher) event(format string, args ...any) {
	if l.events != nil {
		l.events.Printf(format, args...)
	}
	log.Printf("homepage: "+format, args...)
}

// Unpack extracts a release zip into dir, refusing links, absolute or ".." paths.
func Unpack(data []byte, dir string) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	var total uint64
	for _, f := range z.File {
		total += f.UncompressedSize64
	}
	if total > 32<<20 {
		return "", errors.New("release exceeds 32 MiB unpacked")
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	// The agent runs with umask 077; the release must be readable by the homepage account.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	os.Chmod(dir, 0o755)
	mkdirs := func(p string) {
		for d := p; d != dir && strings.HasPrefix(d, dir); d = filepath.Dir(d) {
			defer os.Chmod(d, 0o755)
		}
		os.MkdirAll(p, 0o755)
	}
	for _, f := range z.File {
		name := filepath.Clean(f.Name)
		if filepath.IsAbs(f.Name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(f.Name, "\\") ||
			f.Mode()&os.ModeSymlink != 0 || f.Mode()&os.ModeType&^os.ModeDir != 0 {
			return "", errors.New("invalid release entry: " + f.Name)
		}
		target := filepath.Join(dir, name)
		if f.FileInfo().IsDir() {
			mkdirs(target)
			continue
		}
		mkdirs(filepath.Dir(target))
		r, err := f.Open()
		if err != nil {
			return "", err
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
		if err == nil {
			_, err = io.Copy(out, io.LimitReader(r, int64(f.UncompressedSize64)+1))
			out.Chmod(0o644)
			out.Close()
		}
		r.Close()
		if err != nil {
			return "", err
		}
	}
	if !shaRE.MatchString(z.Comment) {
		return "", errors.New("release has no revision")
	}
	return z.Comment, nil
}

func (l *Launcher) stop() {
	if l.proc == nil {
		return
	}
	syscall.Kill(-l.proc.Process.Pid, syscall.SIGTERM)
	select {
	case <-l.exited:
	case <-time.After(6 * time.Second):
		syscall.Kill(-l.proc.Process.Pid, syscall.SIGKILL)
		<-l.exited
	}
	l.proc, l.rev = nil, ""
}

func (l *Launcher) running() bool {
	if l.proc == nil {
		return false
	}
	select {
	case <-l.exited:
		return false
	default:
		return true
	}
}

func (l *Launcher) healthy() bool {
	c := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/", "/favicon.ico"} {
		req, _ := http.NewRequest("GET", "http://"+l.Addr+path, nil)
		req.Host = "localhost"
		res, err := c.Do(req)
		if err != nil {
			return false
		}
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		res.Body.Close()
		if res.StatusCode != 200 {
			return false
		}
	}
	return true
}

// launch unpacks a release and starts Django as the unprivileged account.
func (l *Launcher) launch(data []byte) error {
	app := filepath.Join(l.Work, "app")
	rev, err := Unpack(data, app)
	if err != nil {
		return err
	}
	u, err := user.Lookup(l.User)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == 0 {
		return errors.New("refusing to run the homepage as root")
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp", l.Addr)
	if err != nil {
		return err
	}
	f, err := ln.(*net.TCPListener).File()
	ln.Close()
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(l.Python, "-IBu", "main.py")
	cmd.Dir = app
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "HOME_FD=3"}
	cmd.ExtraFiles = []*os.File{f}
	logf, _ := os.OpenFile(l.LogFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}}
	if err := cmd.Start(); err != nil {
		if logf != nil {
			logf.Close()
		}
		return err
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); logf.Close(); close(exited) }()
	l.proc, l.exited = cmd, exited
	for i := 0; i < 40; i++ {
		time.Sleep(time.Second)
		if !l.running() {
			break
		}
		if l.healthy() {
			l.rev = rev
			l.event("Healthy homepage %s", rev)
			return nil
		}
	}
	l.stop()
	return errors.New("homepage health check failed")
}

// Incoming is the file name the installer writes a new release to; Rejected names the
// revision of the last release that failed its health check (the old one keeps running).
const (
	Incoming = "incoming.zip"
	Rejected = "rejected"
)

func atomic(path string, data []byte) error {
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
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

// Run keeps the frontend up until ctx ends.
func (l *Launcher) Run(ctx context.Context) {
	if f, err := os.OpenFile(l.LogFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640); err == nil {
		l.events = log.New(f, "", 0)
		defer f.Close()
	}
	os.MkdirAll(l.Work, 0o755)
	os.Chmod(l.Work, 0o755)
	os.MkdirAll(l.USB, 0o700)
	current, backup := filepath.Join(l.USB, "current.zip"), filepath.Join(l.USB, "previous.zip")
	incoming := filepath.Join(l.USB, Incoming)
	defer l.stop()
	for {
		if !l.running() {
			for _, p := range []string{current, backup} {
				data, err := os.ReadFile(p)
				if err != nil {
					continue
				}
				if err := l.launch(data); err != nil {
					l.event("Cached release failed: %v", err)
					continue
				}
				if p == backup {
					atomic(current, data)
				}
				break
			}
		}
		// A new release from the installer (homepage component).
		if blob, err := os.ReadFile(incoming); err == nil {
			os.Remove(incoming)
			l.update(blob, current, backup)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (l *Launcher) update(blob []byte, current, backup string) {
	z, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		return
	}
	candidate := z.Comment
	old, _ := os.ReadFile(current)
	l.stop()
	if err := l.launch(blob); err != nil {
		l.event("Rejecting release %s %v", candidate, err)
		os.WriteFile(filepath.Join(l.USB, Rejected), []byte(candidate+"\n"), 0o644)
		if old != nil {
			if err := l.launch(old); err != nil {
				l.event("Cached release failed: %v", err)
			}
		}
		return
	}
	if old != nil {
		atomic(backup, old)
	}
	if err := atomic(current, blob); err == nil {
		os.Remove(filepath.Join(l.USB, Rejected))
		l.event("Saved on USB %s", l.rev)
	}
}
