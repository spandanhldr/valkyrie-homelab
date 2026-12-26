package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/watchdog"
)

// --------------------------------------------------------------- targets ---
// What a monitor can act on: Docker projects and containers, VMs and Alpine services.

func active(state string) bool {
	return state == "running" || state == "restarting" || state == "paused"
}

func (a *Agent) containersOf(ctx context.Context, t watchdog.Target) ([]string, bool, error) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := a.Docker.List(c)
	if err != nil {
		return nil, false, errors.New("Docker is not answering")
	}
	var names []string
	running := false
	for _, x := range list {
		if (t.Kind == "project" && x.Project == t.Name) || (t.Kind == "container" && x.Name == t.Name) {
			names = append(names, x.Name)
			running = running || active(x.State)
		}
	}
	return names, running, nil
}

func (a *Agent) targetRunning(ctx context.Context, t watchdog.Target) (bool, error) {
	switch t.Kind {
	case "project", "container":
		_, running, err := a.containersOf(ctx, t)
		return running, err
	case "vm":
		return a.VMs.Running(t.Name), nil
	case "service":
		return rcService(ctx, t.Name, "status") == nil, nil
	}
	return false, errors.New("unknown target")
}

func (a *Agent) targetStart(ctx context.Context, t watchdog.Target) error {
	switch t.Kind {
	case "project":
		return a.Compose.Act(t.Name, t.Storage, "start")
	case "container":
		return a.Docker.Action(ctx, t.Name, "start")
	case "vm":
		return a.VMs.Start(t.Name)
	case "service":
		return rcService(ctx, t.Name, "start")
	}
	return errors.New("unknown target")
}

func (a *Agent) targetStop(ctx context.Context, t watchdog.Target) error {
	switch t.Kind {
	case "project", "container":
		// Docker's configured grace period for each running container; nothing is removed.
		names, _, err := a.containersOf(ctx, t)
		if err != nil {
			return err
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		for _, n := range names {
			if err := a.Docker.StopForWatchdog(c, n); err != nil {
				return err
			}
		}
		return nil
	case "vm":
		return a.VMs.ShutdownWait(t.Name, 2*time.Minute)
	case "service":
		return rcService(ctx, t.Name, "stop")
	}
	return errors.New("unknown target")
}

func (a *Agent) targetRestart(ctx context.Context, t watchdog.Target) error {
	switch t.Kind {
	case "project", "container":
		names, running, err := a.containersOf(ctx, t)
		if err != nil {
			return err
		}
		if !running {
			return a.targetStart(ctx, t)
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		for _, n := range names {
			if err := a.Docker.Action(c, n, "restart"); err != nil {
				return err
			}
		}
		return nil
	case "vm":
		if !a.VMs.Running(t.Name) {
			return a.VMs.Start(t.Name)
		}
		return a.VMs.Power(t.Name, "reboot")
	case "service":
		return rcService(ctx, t.Name, "restart")
	}
	return errors.New("unknown target")
}

// targetPrepare: a newly guarded container must not be started again by Docker itself (its
// restart policy) after a Docker or server restart, only by the Watchdog.
func (a *Agent) targetPrepare(ctx context.Context, t watchdog.Target) error {
	if t.Kind != "project" && t.Kind != "container" {
		return nil
	}
	names, _, err := a.containersOf(ctx, t)
	if err != nil {
		return errors.New("Docker must be running to add this guard")
	}
	for _, n := range names {
		if err := a.Docker.DisableRestart(ctx, n); err != nil {
			return errors.New("could not turn off Docker's automatic restart for " + n)
		}
	}
	return nil
}

func (a *Agent) targetExists(t watchdog.Target) error {
	switch t.Kind {
	case "project":
		return a.Compose.ProjectExists(t.Name, t.Storage)
	case "container":
		names, _, err := a.containersOf(context.Background(), t)
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return errors.New("no such container")
		}
	case "vm":
		for _, v := range a.VMs.List() {
			if v.Name == t.Name {
				return nil
			}
		}
		return errors.New("no such VM")
	case "service":
		if _, err := os.Stat("/etc/init.d/" + t.Name); err != nil {
			return errors.New("no such service")
		}
	}
	return nil
}

func rcService(ctx context.Context, name, action string) error {
	c, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(c, "/sbin/rc-service", name, action)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

var diskRE = regexp.MustCompile(`^(sd[a-z]{1,2}|nvme[0-9]+n[0-9]+|vd[a-z]{1,2}|hd[a-z]|mmcblk[0-9]+)$`)

// watchdogTargets lists what the editor offers: things to check and things to act on.
func (a *Agent) watchdogTargets(ctx context.Context) map[string]any {
	type named struct {
		Name    string `json:"name"`
		Storage string `json:"storage,omitempty"`
		Label   string `json:"label,omitempty"`
		State   string `json:"state,omitempty"`
		Project string `json:"project,omitempty"`
	}
	projects, containers, vms, services, disks, mounts := []named{}, []named{}, []named{}, []string{}, []named{}, []string{}
	list, _ := a.Compose.Projects()
	for _, p := range list {
		if p.Storage != "ram" {
			projects = append(projects, named{Name: p.Name, Storage: p.Storage, Label: p.Label})
		}
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	if cs, err := a.Docker.List(c); err == nil {
		for _, x := range cs {
			containers = append(containers, named{Name: x.Name, State: x.State, Project: x.Project})
		}
	}
	cancel()
	for _, v := range a.VMs.List() {
		vms = append(vms, named{Name: v.Name, State: v.State})
	}
	// Services of the default runlevel and Valkyrie's own (not the agent: it would end
	// itself), not boot-time ones.
	boot := map[string]bool{}
	for _, lvl := range []string{"sysinit", "boot", "shutdown"} {
		es, _ := os.ReadDir("/etc/runlevels/" + lvl)
		for _, e := range es {
			boot[e.Name()] = true
		}
	}
	es, _ := os.ReadDir("/etc/init.d")
	for _, e := range es {
		n := e.Name()
		if !boot[n] && n != "valkyrie-agent" && !strings.HasPrefix(n, "functions") && !strings.HasSuffix(n, ".sh") {
			services = append(services, n)
		}
	}
	sort.Strings(services)
	bs, _ := os.ReadDir("/sys/block")
	for _, b := range bs {
		if diskRE.MatchString(b.Name()) {
			model, _ := os.ReadFile(filepath.Join("/sys/block", b.Name(), "device/model"))
			disks = append(disks, named{Name: b.Name(), Label: strings.TrimSpace(string(model))})
		}
	}
	if b, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) > 2 && (f[1] == "/" || f[1] == "/media/usb" || strings.HasPrefix(f[1], "/mnt/")) {
				mounts = append(mounts, strings.ReplaceAll(f[1], `\040`, " "))
			}
		}
	}
	return map[string]any{"projects": projects, "containers": containers, "vms": vms, "services": services, "disks": disks,
		"mounts": mounts, "admin": a.Admin, "kinds": watchdog.Kinds, "nodes": watchdog.NodeTypes}
}

// ---------------------------------------------------------------- routes ---

func (a *Agent) WatchdogRoutes(s *rpc.Server) {
	s.Handle("GET /v1/watchdog", rpc.API, false, func(w http.ResponseWriter, r *http.Request) { rpc.JSON(w, 200, a.Watchdog.Snapshot()) })
	s.Handle("GET /v1/watchdog/targets", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.watchdogTargets(r.Context()))
	})
	s.Handle("GET /v1/watchdog/history", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if len(q) != 2 {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		h, err := a.Watchdog.History(q.Get("id"), q.Get("range"))
		if err != nil {
			rpc.JSON(w, 404, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, h)
	})
	s.Handle("POST /v1/watchdog/save", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Monitor  watchdog.Monitor `json:"monitor"`
			Old      string           `json:"old"`
			Password string           `json:"password"`
		}
		if !a.checked(w, r, 262144, &b, &b.Password) {
			return
		}
		reply(w, a.Watchdog.Save(r.Context(), b.Monitor, b.Old))
	})
	// Trying a check or an action node runs it (a command too), so it needs the password.
	s.Handle("POST /v1/watchdog/test", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Monitor  watchdog.Monitor `json:"monitor"`
			Node     string           `json:"node"`
			Flow     string           `json:"flow"` // test the whole workflow: auto, up or down
			Password string           `json:"password"`
		}
		if !a.checked(w, r, 262144, &b, &b.Password) {
			return
		}
		if b.Flow != "" {
			lg, err := a.Watchdog.TestFlow(r.Context(), b.Monitor, b.Flow)
			if err != nil {
				rpc.JSON(w, 400, rpc.Error(err.Error()))
				return
			}
			rpc.JSON(w, 200, map[string]any{"ok": true, "run": lg})
			return
		}
		if b.Node != "" {
			rpc.JSON(w, 200, a.Watchdog.TestNode(r.Context(), b.Monitor, b.Node))
			return
		}
		res, err := a.Watchdog.Test(r.Context(), b.Monitor)
		if err != nil {
			rpc.JSON(w, 400, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, res)
	})
	// Running a saved workflow's branch by hand (it may restart or stop things).
	s.Handle("POST /v1/watchdog/run", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			ID       string `json:"id"`
			Branch   string `json:"branch"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 2048, &b, &b.Password) {
			return
		}
		lg, err := a.Watchdog.RunNow(b.ID, b.Branch)
		if err != nil {
			rpc.JSON(w, 400, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, map[string]any{"ok": true, "run": lg.ID})
	})
	for _, op := range []string{"delete", "unmount"} {
		op := op
		s.Handle("POST /v1/watchdog/"+op, rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
			var b struct {
				ID       string `json:"id"`
				Password string `json:"password"`
			}
			if !a.checked(w, r, 2048, &b, &b.Password) {
				return
			}
			if op == "delete" {
				reply(w, a.Watchdog.Delete(r.Context(), b.ID))
			} else {
				reply(w, a.Watchdog.Unmount(r.Context(), b.ID))
			}
		})
	}
	s.Handle("POST /v1/watchdog/check", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			ID string `json:"id"`
		}
		if rpc.ReadJSON(w, r, 512, &b) != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		reply(w, a.Watchdog.CheckNow(b.ID))
	})
}
