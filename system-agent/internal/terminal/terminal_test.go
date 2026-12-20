package terminal

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func frame(t byte, p []byte) []byte {
	h := []byte{t, 0, 0}
	binary.BigEndian.PutUint16(h[1:], uint16(len(p)))
	return append(h, p...)
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestPTYFramesAndResize(t *testing.T) {
	master, slave, err := openPTY()
	if err != nil {
		t.Skip("no PTY support here:", err)
	}
	cmd := exec.Command("/bin/sh", "-c", "stty size; read line; echo got:$line")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	Resize(master, 120, 40)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	s := &Shell{PTY: master, Cmd: cmd}
	a, b := net.Pipe()
	go s.Serve(b)
	var out syncBuf
	go io.Copy(&out, a)
	time.Sleep(200 * time.Millisecond)
	a.Write(frame(FrameResize, []byte{0, 80, 0, 24}))
	a.Write(frame(FrameInput, []byte("hello\n")))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "got:hello") {
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "40 120") || !strings.Contains(out.String(), "got:hello") {
		t.Fatalf("output %q", out.String())
	}
	a.Close()
}

func TestRootRefused(t *testing.T) {
	if _, err := Start("root", "", 80, 24); err == nil {
		t.Fatal("terminal started as root")
	}
}
