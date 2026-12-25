package watchdog

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type mount struct{ Source, Type string }

func mountAt(path string) (mount, bool) {
	b, e := os.ReadFile("/proc/self/mountinfo")
	if e != nil {
		return mount{}, false
	}
	return parseMount(string(b), path)
}
func parseMount(data, path string) (mount, bool) {
	for _, line := range strings.Split(data, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		a, b := strings.Fields(before), strings.Fields(after)
		if len(a) < 5 || len(b) < 2 {
			continue
		}
		decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace
		if decode(a[4]) == path {
			return mount{decode(b[1]), b[0]}, true
		}
	}
	return mount{}, false
}
func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C"}
	return cmd.Run()
}
func accessible(ctx context.Context, path string) error {
	if e := run(ctx, "/bin/ls", "-A", "--", path); e != nil {
		return errors.New("Mounted directory cannot be read")
	}
	return nil
}
func trustedDir(path string, mode os.FileMode) error {
	if e := os.Mkdir(path, mode); e != nil && !os.IsExist(e) {
		return e
	}
	s, e := os.Lstat(path)
	if e != nil {
		return e
	}
	st, ok := s.Sys().(*syscall.Stat_t)
	if !s.IsDir() || !ok || st.Uid != 0 || s.Mode().Perm()&0022 != 0 {
		return errors.New("Unsafe mount directory (expected root-owned directory)")
	}
	return nil
}
func (m *Manager) smb(ctx context.Context, mon Monitor) error {
	r := mon.Check
	if c, e := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(r.Host, "445")); e != nil {
		return errors.New("SMB server unavailable on port 445")
	} else {
		c.Close()
	}
	client, e := exec.LookPath("smbclient")
	if e != nil {
		return errors.New("Install samba-client on Valkyrie")
	}
	helper := ""
	if r.Mount {
		if helper, e = exec.LookPath("mount.cifs"); e != nil {
			return errors.New("Install cifs-utils on Valkyrie")
		}
	}
	// Credentials are not passed in command arguments, logs, or HTTP responses.
	f, e := os.CreateTemp("/run", "valkyrie-smb-credentials-")
	if e != nil {
		return errors.New("Could not prepare SMB credentials")
	}
	defer os.Remove(f.Name())
	_, e = fmt.Fprintf(f, "username=%s\npassword=%s\ndomain=%s\n", r.Username, r.Secret, r.Domain)
	ce := f.Close()
	if e != nil || ce != nil {
		return errors.New("Could not prepare SMB credentials")
	}
	unc := "//" + r.Host + "/" + r.Share
	// An actual authenticated directory listing detects offline shares even if the mount
	// remains in mountinfo or cached directory entries are still readable.
	if e = run(ctx, client, unc, "-A", f.Name(), "-m", "SMB3", "-c", "ls"); e != nil {
		return errors.New("SMB authentication or share access failed")
	}
	if !r.Mount {
		return nil
	}
	target := filepath.Join(m.MountRoot, mon.ID)
	// Mounting is serialized with edits, deletes and unmounts (the check above ran without
	// the lock), and never done for a monitor that was changed or paused meanwhile.
	m.op.Lock()
	defer m.op.Unlock()
	if !m.current(mon) {
		return errors.New("Monitor changed during the check")
	}
	if existing, ok := mountAt(target); ok {
		if existing.Type != "cifs" || !strings.EqualFold(existing.Source, unc) {
			return errors.New("Unexpected filesystem already mounted at this path")
		}
		return accessible(ctx, target)
	}
	if e = trustedDir(m.MountRoot, 0755); e != nil {
		return errors.New("Could not safely create network mount root")
	}
	if e = trustedDir(target, 0755); e != nil {
		return errors.New("Could not safely create SMB mount folder")
	}
	entries, e := os.ReadDir(target)
	if e != nil || len(entries) > 0 {
		return errors.New("Mount folder is not empty; refusing to hide local files")
	}
	mode := "rw"
	if r.ReadOnly {
		mode = "ro"
	}
	// The kernel's default cache mode (strict): coherent with other clients through SMB
	// leases, and far faster than cache=none for large sequential reads such as media.
	// Whether the share is reachable is decided by the smbclient listing above, not by
	// cached data in the mount.
	opts := fmt.Sprintf("credentials=%s,vers=3.0,%s,uid=%d,gid=%d,file_mode=0660,dir_mode=0770,nosuid,nodev,noexec", f.Name(), mode, r.UID, r.GID)
	if e = run(ctx, helper, unc, target, "-o", opts); e != nil {
		return errors.New("SMB mount failed; check SMB3 support and cifs kernel module")
	}
	if existing, ok := mountAt(target); !ok || existing.Type != "cifs" || !strings.EqualFold(existing.Source, unc) {
		return errors.New("SMB mount not verified")
	}
	return accessible(ctx, target)
}
