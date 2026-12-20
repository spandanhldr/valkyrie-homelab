package vm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// libvirt is driven through virsh (the agent uses the Go standard library only). Every
// argument is built here from validated values; nothing is passed through a shell.

const URI = "qemu:///system"

var Virsh = look("virsh", "/usr/bin/virsh")

// virshT runs virsh with a time limit and returns stdout. Errors carry libvirt's message
// without the "error:" noise.
func virshT(timeout time.Duration, args ...string) (string, error) {
	cmd := exec.Command(Virsh, append([]string{"-q", "-c", URI}, args...)...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LIBVIRT_DEFAULT_URI=" + URI}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("virsh: %v (is the vm component installed?)", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return stdout.String(), errors.New(cleanVirshError(stderr.String() + stdout.String()))
		}
		return stdout.String(), nil
	case <-time.After(timeout):
		cmd.Process.Kill()
		<-done
		return "", fmt.Errorf("virsh %s timed out", args[0])
	}
}

func virsh(args ...string) (string, error) { return virshT(90*time.Second, args...) }

func cleanVirshError(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "error: ")
		if line == "" || strings.HasPrefix(line, "Failed to define domain from") {
			continue
		}
		out = append(out, line)
	}
	msg := strings.Join(out, " ")
	if len(msg) > 600 {
		msg = msg[:600] + "…"
	}
	if msg == "" {
		msg = "libvirt refused the request"
	}
	return msg
}

// withXMLFile writes data to a private temporary file for commands that read XML from a file.
func (m *Manager) withXMLFile(data string, fn func(path string) error) error {
	dir := filepath.Join(m.Paths.Run, "tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "x-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(data); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return fn(f.Name())
}

// LibvirtReady waits until libvirtd answers.
func LibvirtReady(wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		_, err := virshT(10*time.Second, "version")
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("libvirt is not running. Start it with: doas rc-service libvirtd start (or re-run the installer with the vm component)")
		}
		time.Sleep(2 * time.Second)
	}
}

// domState returns libvirt's state word ("running", "shut off", "paused", …) or "" if unknown.
func domState(name string) string {
	out, err := virshT(10*time.Second, "domstate", name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func dumpXML(name string, inactive bool) (*Node, error) {
	args := []string{"dumpxml", "--security-info", name}
	if inactive {
		args = append(args, "--inactive")
	}
	out, err := virsh(args...)
	if err != nil {
		return nil, err
	}
	return ParseXML([]byte(out))
}

func definedNames() map[string]bool {
	out, err := virsh("list", "--all", "--name")
	names := map[string]bool{}
	if err != nil {
		return names
	}
	for _, n := range strings.Fields(out) {
		names[n] = true
	}
	return names
}
