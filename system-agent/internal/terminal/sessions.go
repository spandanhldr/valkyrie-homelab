package terminal

// Terminal tabs are the administrator's tmux sessions. tmux keeps one server per Unix
// account (/tmp/tmux-<uid>/default), so every command here runs as that account: the
// list is per user and the same from every browser and device.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// MaxSessions limits how many tabs (tmux sessions) the browser can create.
const MaxSessions = 12

// NameRe allows names that tmux accepts as plain targets (no ".", ":" or spaces).
var NameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// Info describes one session for the tab strip and its details panel.
type Info struct {
	Name     string `json:"name"`
	Created  int64  `json:"created"`  // Unix seconds
	Activity int64  `json:"activity"` // last input or output, Unix seconds
	Windows  int    `json:"windows"`
	Clients  int    `json:"clients"` // attached browsers, SSH logins and other tmux clients
	Command  string `json:"command"` // program in the active pane
	Path     string `json:"path"`    // working folder of the active pane
	PID      int    `json:"pid"`     // process of the active pane
}

// Error carries an HTTP status for the route.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Tmux runs tmux commands as Account. Run can be replaced in tests.
type Tmux struct {
	Account string
	Run     func(ctx context.Context, account string, args ...string) ([]byte, error)
}

const listFormat = "#{session_name}\t#{session_created}\t#{session_activity}\t#{session_windows}\t#{session_attached}\t#{pane_current_command}\t#{pane_current_path}\t#{pane_pid}"

func (t *Tmux) run(ctx context.Context, args ...string) ([]byte, error) {
	if t.Run != nil {
		return t.Run(ctx, t.Account, args...)
	}
	return RunAs(ctx, t.Account, args...)
}

// RunAs runs tmux with args as account (never root) and returns its output.
func RunAs(ctx context.Context, account string, args ...string) ([]byte, error) {
	id, err := lookup(account)
	if err != nil {
		return nil, err
	}
	bin, err := exec.LookPath("tmux")
	if err != nil {
		return nil, &Error{503, "tmux is not installed. Run the core installer again."}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = id.home
	cmd.Env = id.env()
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: id.cred()}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), errors.New(msg)
	}
	return out.Bytes(), nil
}

func noServer(err error) bool {
	m := err.Error()
	return strings.Contains(m, "no server running") || strings.Contains(m, "error connecting to") ||
		strings.Contains(m, "No such file or directory")
}

// List returns the account's sessions, oldest first. No tmux server means no sessions.
func (t *Tmux) List(ctx context.Context) ([]Info, error) {
	out, err := t.run(ctx, "list-sessions", "-F", listFormat)
	if err != nil {
		if noServer(err) {
			return []Info{}, nil
		}
		return nil, err
	}
	list := []Info{}
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 8 || f[0] == "" {
			continue
		}
		n := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
		list = append(list, Info{Name: f[0], Created: n(f[1]), Activity: n(f[2]), Windows: int(n(f[3])),
			Clients: int(n(f[4])), Command: f[5], Path: f[6], PID: int(n(f[7]))})
	}
	// Creation order keeps tabs where they were.
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && (list[j].Created < list[j-1].Created ||
			list[j].Created == list[j-1].Created && list[j].Name < list[j-1].Name); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	return list, nil
}

func (t *Tmux) find(ctx context.Context, name string) (*Info, []Info, error) {
	list, err := t.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], list, nil
		}
	}
	return nil, list, nil
}

// NextName returns "valkyrie" when there are no sessions, otherwise the first free "shell-N".
func NextName(list []Info) string {
	if len(list) == 0 {
		return Session
	}
	used := map[string]bool{}
	for _, s := range list {
		used[s.Name] = true
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("shell-%d", i); !used[n] {
			return n
		}
	}
}

// Create starts a detached session in the account's home folder. An empty name picks one.
func (t *Tmux) Create(ctx context.Context, name string) (string, error) {
	cur, list, err := t.find(ctx, name)
	if err != nil {
		return "", err
	}
	if name == "" {
		name = NextName(list)
	} else if !NameRe.MatchString(name) {
		return "", &Error{400, "Use 1-32 letters, digits, - or _ (starting with a letter or digit)."}
	} else if cur != nil {
		return "", &Error{409, "A session with that name already exists."}
	}
	if len(list) >= MaxSessions {
		return "", &Error{409, fmt.Sprintf("You already have %d sessions. Close one first.", MaxSessions)}
	}
	if _, err := t.run(ctx, "new-session", "-d", "-s", name); err != nil {
		return "", err
	}
	return name, nil
}

// Rename changes a session's name.
func (t *Tmux) Rename(ctx context.Context, name, to string) error {
	if !NameRe.MatchString(name) || !NameRe.MatchString(to) {
		return &Error{400, "Use 1-32 letters, digits, - or _ (starting with a letter or digit)."}
	}
	if name == to {
		return nil
	}
	cur, list, err := t.find(ctx, name)
	if err != nil {
		return err
	}
	if cur == nil {
		return &Error{404, "That session no longer exists."}
	}
	for _, s := range list {
		if s.Name == to {
			return &Error{409, "A session with that name already exists."}
		}
	}
	_, err = t.run(ctx, "rename-session", "-t", "="+name, to)
	return err
}

// Close ends a session and every program running in it.
func (t *Tmux) Close(ctx context.Context, name string) error {
	if !NameRe.MatchString(name) {
		return &Error{400, "Invalid session name."}
	}
	cur, _, err := t.find(ctx, name)
	if err != nil {
		return err
	}
	if cur == nil {
		return &Error{404, "That session no longer exists."}
	}
	_, err = t.run(ctx, "kill-session", "-t", "="+name)
	return err
}
