package terminal

import (
	"context"
	"errors"
	"os"
	"os/user"
	"strings"
	"testing"
)

type fakeTmux struct {
	lines []string
	calls [][]string
	err   error
}

func (f *fakeTmux) run(_ context.Context, account string, args ...string) ([]byte, error) {
	if account != "bubun" {
		return nil, errors.New("wrong account " + account)
	}
	f.calls = append(f.calls, args)
	if args[0] == "list-sessions" {
		if f.err != nil {
			return nil, f.err
		}
		return []byte(strings.Join(f.lines, "\n") + "\n"), nil
	}
	return nil, nil
}

func TestSessionsList(t *testing.T) {
	f := &fakeTmux{lines: []string{
		"shell-2\t200\t250\t1\t0\tvim\t/home/bubun/src\t42",
		"valkyrie\t100\t300\t2\t1\tsh\t/home/bubun\t40",
		"broken line",
	}}
	tm := &Tmux{Account: "bubun", Run: f.run}
	list, err := tm.List(context.Background())
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %+v", err, list)
	}
	if list[0].Name != "valkyrie" || list[0].Clients != 1 || list[0].Windows != 2 || list[1].Command != "vim" || list[1].Path != "/home/bubun/src" || list[1].PID != 42 {
		t.Fatalf("%+v", list)
	}
	// No tmux server yet: an empty list, not an error.
	f.err = errors.New("no server running on /tmp/tmux-1000/default")
	if list, err := tm.List(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
	f.err = errors.New("error connecting to /tmp/tmux-1000/default (No such file or directory)")
	if list, err := tm.List(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
}

func TestSessionsChange(t *testing.T) {
	f := &fakeTmux{lines: []string{"valkyrie\t100\t300\t1\t1\tsh\t/h\t1", "shell-2\t200\t300\t1\t0\tsh\t/h\t2"}}
	tm := &Tmux{Account: "bubun", Run: f.run}
	ctx := context.Background()
	if n, err := tm.Create(ctx, ""); err != nil || n != "shell-3" {
		t.Fatal(n, err)
	}
	if got := strings.Join(f.calls[len(f.calls)-1], " "); got != "new-session -d -s shell-3" {
		t.Fatal(got)
	}
	status := func(err error) int {
		var te *Error
		if errors.As(err, &te) {
			return te.Status
		}
		return 0
	}
	for name, want := range map[string]int{"valkyrie": 409, "a b": 400, "-x": 400, "x:y": 400, "a.b": 400, strings.Repeat("a", 33): 400} {
		if _, err := tm.Create(ctx, name); status(err) != want {
			t.Fatalf("create %q: %v", name, err)
		}
	}
	if err := tm.Rename(ctx, "shell-2", "build"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls[len(f.calls)-1], " "); got != "rename-session -t =shell-2 build" {
		t.Fatal(got)
	}
	if err := tm.Rename(ctx, "shell-2", "valkyrie"); status(err) != 409 {
		t.Fatal(err)
	}
	if err := tm.Rename(ctx, "gone", "x"); status(err) != 404 {
		t.Fatal(err)
	}
	if err := tm.Close(ctx, "shell-2"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls[len(f.calls)-1], " "); got != "kill-session -t =shell-2" {
		t.Fatal(got)
	}
	if err := tm.Close(ctx, "gone"); status(err) != 404 {
		t.Fatal(err)
	}
	if n := NextName(nil); n != Session {
		t.Fatal(n)
	}
	// Limit.
	f.lines = nil
	for i := 0; i < MaxSessions; i++ {
		f.lines = append(f.lines, "s"+string(rune('a'+i))+"\t1\t1\t1\t0\tsh\t/h\t1")
	}
	if _, err := tm.Create(ctx, ""); status(err) != 409 {
		t.Fatal(err)
	}
}

// Real tmux as a normal account. Run as root with VALKYRIE_TMUX_USER=<account>.
func TestSessionsTmux(t *testing.T) {
	account := os.Getenv("VALKYRIE_TMUX_USER")
	if account == "" || os.Geteuid() != 0 {
		t.Skip("set VALKYRIE_TMUX_USER and run as root")
	}
	if _, err := user.Lookup(account); err != nil {
		t.Skip(err)
	}
	tm := &Tmux{Account: account}
	ctx := context.Background()
	RunAs(ctx, account, "kill-server")
	defer RunAs(ctx, account, "kill-server")
	if list, err := tm.List(ctx); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if n, err := tm.Create(ctx, "test-a"); err != nil || n != "test-a" {
		t.Fatal(n, err)
	}
	// A prefix of an existing name is a different session.
	if n, err := tm.Create(ctx, "test"); err != nil || n != "test" {
		t.Fatal(n, err)
	}
	if err := tm.Close(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	list, err := tm.List(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "test-a" || list[0].Windows != 1 || list[0].PID == 0 || list[0].Path == "" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := tm.Rename(ctx, "test-a", "renamed"); err != nil {
		t.Fatal(err)
	}
	if list, _ := tm.List(ctx); len(list) != 1 || list[0].Name != "renamed" {
		t.Fatalf("%+v", list)
	}
}
