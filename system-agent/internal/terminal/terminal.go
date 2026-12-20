// Package terminal runs the administrator's shell (attached to a persistent tmux session)
// in a pseudo-terminal. The tmux server keeps running when the browser disconnects.
package terminal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"sync"
	"syscall"
	"unsafe"
)

const (
	FrameInput  = 0
	FrameResize = 1
	Session     = "valkyrie"
)

// openPTY opens a new pseudo-terminal pair without cgo.
func openPTY() (*os.File, *os.File, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if err := ioctl(master.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); err != nil {
		master.Close()
		return nil, nil, err
	}
	var n uint32
	if err := ioctl(master.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); err != nil {
		master.Close()
		return nil, nil, err
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func ioctl(fd, req, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); e != 0 {
		return e
	}
	return nil
}

func Resize(f *os.File, cols, rows uint16) error {
	ws := struct{ Row, Col, X, Y uint16 }{rows, cols, 0, 0}
	return ioctl(f.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
}

type Shell struct {
	PTY *os.File
	Cmd *exec.Cmd
}

type identity struct {
	name, home, shell string
	uid, gid          int
	groups            []uint32
}

func (id identity) cred() *syscall.Credential {
	return &syscall.Credential{Uid: uint32(id.uid), Gid: uint32(id.gid), Groups: id.groups}
}

func (id identity) env() []string {
	return []string{"HOME=" + id.home, "USER=" + id.name, "LOGNAME=" + id.name, "SHELL=" + id.shell,
		"TERM=xterm-256color", "COLORTERM=truecolor", "LANG=C.UTF-8", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
}

// lookup resolves the account; the browser terminal never runs as root.
func lookup(account string) (identity, error) {
	u, err := user.Lookup(account)
	if err != nil {
		return identity{}, fmt.Errorf("administrator account %q not found", account)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == 0 {
		return identity{}, errors.New("the browser terminal never runs as root; log in as the administrator")
	}
	groups := []uint32{}
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil {
				groups = append(groups, uint32(n))
			}
		}
	}
	return identity{name: account, home: u.HomeDir, shell: loginShell(account), uid: uid, gid: gid, groups: groups}, nil
}

// Start attaches to (or creates) the tmux session `session` (default "valkyrie") as account,
// inside a new PTY. Without tmux it runs the login shell.
func Start(account, session string, cols, rows uint16) (*Shell, error) {
	if session == "" {
		session = Session
	}
	if !NameRe.MatchString(session) {
		return nil, errors.New("invalid session name")
	}
	id, err := lookup(account)
	if err != nil {
		return nil, err
	}
	args := []string{id.shell, "-l"}
	if tmux, err := exec.LookPath("tmux"); err == nil {
		args = []string{tmux, "new-session", "-A", "-s", session}
	}
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	defer slave.Close()
	if cols > 0 && rows > 0 {
		Resize(master, cols, rows)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = id.home
	cmd.Env = id.env()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0, Credential: id.cred()}
	if err := cmd.Start(); err != nil {
		master.Close()
		return nil, err
	}
	return &Shell{PTY: master, Cmd: cmd}, nil
}

func loginShell(account string) string {
	data, err := os.ReadFile("/etc/passwd")
	if err == nil {
		for _, line := range splitLines(string(data)) {
			f := splitColon(line)
			if len(f) >= 7 && f[0] == account && f[6] != "" && !endsWith(f[6], "nologin") && !endsWith(f[6], "false") {
				return f[6]
			}
		}
	}
	return "/bin/sh"
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func splitColon(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func endsWith(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

// Serve connects a framed client stream to the session until either side ends.
// Client frames: 1 byte type, 2 bytes big-endian length, payload. Output is raw bytes.
func (s *Shell) Serve(client io.ReadWriter) {
	var once sync.Once
	done := make(chan struct{})
	stop := func() { once.Do(func() { close(done) }) }
	go func() {
		io.Copy(client, s.PTY)
		stop()
	}()
	go func() {
		defer stop()
		head := make([]byte, 3)
		buf := make([]byte, 65535)
		for {
			if _, err := io.ReadFull(client, head); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(head[1:]))
			if _, err := io.ReadFull(client, buf[:n]); err != nil {
				return
			}
			switch head[0] {
			case FrameInput:
				if _, err := s.PTY.Write(buf[:n]); err != nil {
					return
				}
			case FrameResize:
				if n == 4 {
					Resize(s.PTY, binary.BigEndian.Uint16(buf[:2]), binary.BigEndian.Uint16(buf[2:4]))
				}
			}
		}
	}()
	<-done
	// Closing the PTY ends this tmux client; the tmux session itself keeps running.
	s.PTY.Close()
	if s.Cmd.Process != nil {
		s.Cmd.Process.Signal(syscall.SIGHUP)
	}
	s.Cmd.Wait()
}
