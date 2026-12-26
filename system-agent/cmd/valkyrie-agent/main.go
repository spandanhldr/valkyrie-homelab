// Valkyrie system agent: the only privileged Valkyrie process. It serves a fixed set
// of operations to the unprivileged FastAPI backend over a private Unix socket.
// There is no generic command, path or Docker forwarding.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"valkyrie.local/system-agent/internal/auth"
	"valkyrie.local/system-agent/internal/compose"
	"valkyrie.local/system-agent/internal/disks"
	"valkyrie.local/system-agent/internal/docker"
	"valkyrie.local/system-agent/internal/files"
	"valkyrie.local/system-agent/internal/launcher"
	"valkyrie.local/system-agent/internal/migrate"
	"valkyrie.local/system-agent/internal/notify"
	"valkyrie.local/system-agent/internal/peer"
	"valkyrie.local/system-agent/internal/power"
	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/shares"
	"valkyrie.local/system-agent/internal/state"
	"valkyrie.local/system-agent/internal/storage"
	"valkyrie.local/system-agent/internal/sysinfo"
	"valkyrie.local/system-agent/internal/updates"
	"valkyrie.local/system-agent/internal/vm"
	"valkyrie.local/system-agent/internal/watchdog"
)

const socketPath = "/run/valkyrie-agent/agent.sock"

type Agent struct {
	Auth     *auth.Verifier
	Docker   *docker.Client
	Boxes    *docker.Manager
	Disks    *disks.Manager
	Power    *power.Controller
	Compose  *compose.Manager
	Files    *files.Manager
	Root     *RootFiles
	VMs      *vm.Manager
	Shares   *shares.Manager
	Updates  *updates.Manager
	Notes    *notify.Store
	Sys      *sysinfo.Sampler
	Migrate  *migrate.Manager
	Admin    string
	Watchdog *watchdog.Manager
}

// password reads a JSON body with a password field and checks it with PAM.
func (a *Agent) checked(w http.ResponseWriter, r *http.Request, limit int64, body any, password *string) bool {
	if err := rpc.ReadJSON(w, r, limit, body); err != nil {
		rpc.JSON(w, 400, rpc.Error("Invalid request."))
		return false
	}
	pw := []byte(*password)
	defer clear(pw)
	*password = ""
	if !a.Auth.Verify(r.Context(), pw) {
		rpc.JSON(w, 403, rpc.Error("Incorrect password, or too many attempts. Wait a minute and try again."))
		return false
	}
	return true
}

func (a *Agent) Routes(s *rpc.Server) {
	s.Handle("GET /v1/health", rpc.API|rpc.Root, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, map[string]any{"version": 2, "ok": true})
	})
	// Raw password body (bounded); used by the HTTPS gateway's sign-in, via the backend.
	s.Handle("POST /internal/verify", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		p, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512))
		defer clear(p)
		if err != nil {
			rpc.JSON(w, 400, map[string]bool{"ok": false})
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": a.Auth.Verify(r.Context(), p)})
	})
	s.Handle("GET /v1/docker/containers", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		items, err := a.Docker.List(r.Context())
		if err != nil {
			rpc.JSON(w, 503, map[string]any{"available": false, "containers": []docker.Container{}})
			return
		}
		rpc.JSON(w, 200, map[string]any{"available": true, "containers": items})
	})
	s.Handle("POST /v1/power", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action   string `json:"action"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 1024, &body, &body.Password) {
			return
		}
		if _, ok := power.Commands[body.Action]; !ok {
			rpc.JSON(w, 400, rpc.Error("Unknown power action."))
			return
		}
		if err := a.Power.Do(context.WithoutCancel(r.Context()), body.Action); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
}

// dockerFail reports a Docker refusal with Docker's own message.
func dockerFail(w http.ResponseWriter, err error) {
	var de *docker.DockerError
	if errors.As(err, &de) {
		status := de.Status
		if status < 400 || status > 499 {
			status = 502
		}
		rpc.JSON(w, status, rpc.Error(de.Message))
		return
	}
	rpc.JSON(w, 503, rpc.Error(err.Error()))
}

// ContainerRoutes manage single containers. Viewing, logs and start/stop/restart need the
// signed-in session only; editing (which can give a container full control of the host)
// and removal need the administrator password every time.
func (a *Agent) ContainerRoutes(s *rpc.Server) {
	name := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		n := r.PathValue("name")
		if !docker.ValidName(n) {
			rpc.JSON(w, 400, rpc.Error("Invalid container name."))
			return "", false
		}
		return n, true
	}
	s.Handle("GET /v1/docker/containers/{name}", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		if n, ok := name(w, r); ok {
			d, err := a.Docker.Inspect(r.Context(), n)
			if err != nil {
				dockerFail(w, err)
				return
			}
			rpc.JSON(w, 200, d)
		}
	})
	s.Handle("GET /v1/docker/containers/{name}/logs", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		n, ok := name(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		for k, v := range q {
			if len(v) != 1 || (k != "tail" && k != "since") {
				rpc.JSON(w, 400, rpc.Error("Invalid request."))
				return
			}
		}
		tail, _ := strconv.Atoi(q.Get("tail"))
		lines, err := a.Docker.Logs(r.Context(), n, tail, q.Get("since"))
		if err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"lines": lines})
	})
	s.Handle("POST /v1/docker/containers/{name}/action", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, ok := name(w, r)
		if !ok {
			return
		}
		var body struct {
			Action string `json:"action"`
		}
		if rpc.ReadJSON(w, r, 256, &body) != nil || !docker.Actions[body.Action] {
			rpc.JSON(w, 400, rpc.Error("Unknown action."))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		if err := a.Docker.Action(ctx, n, body.Action); err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/docker/containers/{name}/update", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, ok := name(w, r)
		if !ok {
			return
		}
		var body struct {
			Spec     docker.Spec `json:"spec"`
			Pull     bool        `json:"pull"`
			Password string      `json:"password"`
		}
		if !a.checked(w, r, 512<<10, &body, &body.Password) {
			return
		}
		if err := a.Boxes.Update(r.Context(), n, body.Spec, body.Pull); err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/docker/containers/{name}/remove", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, ok := name(w, r)
		if !ok {
			return
		}
		var body struct {
			Volumes  bool   `json:"volumes"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 2048, &body, &body.Password) {
			return
		}
		if err := a.Boxes.Delete(r.Context(), n, body.Volumes); err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	// Several containers at once; removal needs the password (checked once for all).
	s.Handle("POST /v1/docker/bulk", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Names    []string `json:"names"`
			Action   string   `json:"action"`
			Volumes  bool     `json:"volumes"`
			Password string   `json:"password"`
		}
		if err := rpc.ReadJSON(w, r, 16<<10, &body); err != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		pw := []byte(body.Password)
		defer clear(pw)
		body.Password = ""
		if body.Action == "remove" && !a.Auth.Verify(r.Context(), pw) {
			rpc.JSON(w, 403, rpc.Error("Incorrect password, or too many attempts. Wait a minute and try again."))
			return
		}
		if err := a.Boxes.Bulk(r.Context(), body.Names, body.Action, body.Volumes); err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	s.Handle("GET /v1/docker/job", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Boxes.Status())
	})
	s.Handle("GET /v1/docker/networks", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		nets, err := a.Docker.Networks(r.Context())
		if err != nil {
			dockerFail(w, err)
			return
		}
		imgs, err := a.Docker.Images(r.Context())
		if err != nil {
			dockerFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"networks": nets, "images": imgs})
	})
}

// DiskRoutes: listing and SMART need the session; every change needs the password,
// and destructive ones also the disk's name (checked in package disks).
func (a *Agent) DiskRoutes(s *rpc.Server) {
	refuse := func(w http.ResponseWriter, err error) {
		var r *disks.Refused
		if errors.As(err, &r) {
			rpc.JSON(w, 409, rpc.Error(r.Msg))
			return
		}
		rpc.JSON(w, 500, rpc.Error("Could not read the disks."))
	}
	s.Handle("GET /v1/disks", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		list, err := disks.Scan(r.Context())
		if err != nil {
			refuse(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"disks": list, "part_types": disks.PartTypes})
	})
	s.Handle("GET /v1/disks/{name}/smart", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !disks.ValidDevice(name) {
			rpc.JSON(w, 400, rpc.Error("Unknown disk."))
			return
		}
		list, err := disks.Scan(r.Context())
		if err == nil {
			var out []byte
			if out, err = disks.Smart(r.Context(), list, name); err == nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(200)
				w.Write(out)
				return
			}
		}
		refuse(w, err)
	})
	s.Handle("POST /v1/disks/op", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			disks.Op
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		if why := a.Migrate.Busy(); why != "" {
			rpc.JSON(w, 409, rpc.Error(why))
			return
		}
		if err := a.Disks.Start(r.Context(), body.Op); err != nil {
			refuse(w, err)
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	s.Handle("GET /v1/disks/job", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Disks.Status())
	})
}

func (a *Agent) ComposeRoutes(s *rpc.Server) {
	s.Handle("GET /v1/compose/storage", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, map[string]any{"storages": a.Compose.Options()})
	})
	s.Handle("GET /v1/compose/status", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Compose.Status())
	})
	// Installing Compose projects can give containers full control of the host, so it
	// needs the administrator password every time, checked here.
	s.Handle("POST /v1/compose/deploy", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Project  string `json:"project"`
			Storage  string `json:"storage"`
			Restore  bool   `json:"restore"`
			YAML     string `json:"yaml"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, compose.MaxYAML+8192, &body, &body.Password) {
			return
		}
		req := compose.Request{Project: body.Project, Storage: body.Storage, Restore: body.Restore, YAML: []byte(body.YAML)}
		if err := a.Compose.Start(req); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	// Projects saved on RAM, the boot USB and data disks, with their containers.
	s.Handle("GET /v1/compose/projects", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		list, dockerOK := a.Compose.Projects()
		rpc.JSON(w, 200, map[string]any{"projects": list, "docker": dockerOK})
	})
	// start, down and delete run the project's compose file (or remove its data), so they
	// need the password like an install; stop and the restore flag do not.
	s.Handle("POST /v1/compose/projects/action", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Project  string        `json:"project"`
			Storage  string        `json:"storage"`
			Action   string        `json:"action"`
			Password string        `json:"password"`
			Projects []compose.Ref `json:"projects"` // delete only: several at once
			Purge    bool          `json:"purge"`    // delete only: volumes and images too
		}
		if err := rpc.ReadJSON(w, r, 16384, &body); err != nil || !compose.ProjectActions[body.Action] ||
			(len(body.Projects) > 0 && body.Action != "delete") {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		pw := []byte(body.Password)
		defer clear(pw)
		body.Password = ""
		if (body.Action == "start" || body.Action == "down" || body.Action == "delete") && !a.Auth.Verify(r.Context(), pw) {
			rpc.JSON(w, 403, rpc.Error("Incorrect password, or too many attempts. Wait a minute and try again."))
			return
		}
		var err error
		if body.Action == "delete" {
			refs := body.Projects
			if len(refs) == 0 {
				refs = []compose.Ref{{Project: body.Project, Storage: body.Storage}}
			}
			err = a.Compose.Delete(refs, body.Purge)
		} else {
			err = a.Compose.Act(body.Project, body.Storage, body.Action)
		}
		if err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
}

// FileRoutes forwards file manager operations to the helper running as the administrator,
// and the same operations under /v1/files/root/ to the root helper while root mode is
// unlocked (see rootfiles.go).
func (a *Agent) FileRoutes(s *rpc.Server) {
	a.fileOps(s, "/v1/files/", a.Files.Forward)
	a.fileOps(s, "/v1/files/root/", a.Root.Forward)
	a.RootRoutes(s)
}

func (a *Agent) fileOps(s *rpc.Server, prefix string, forward func(http.ResponseWriter, *http.Request, string, url.Values)) {
	for _, op := range []string{"list", "mkdir", "rename", "delete", "move", "copy", "exists", "preview", "stat"} {
		op := op
		s.Handle("POST "+prefix+op, rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
			forward(w, r, op, nil)
		})
	}
	pathQuery := func(r *http.Request, keys ...string) (url.Values, bool) {
		q := r.URL.Query()
		out := url.Values{}
		for k, v := range q {
			if len(v) != 1 || !slices.Contains(keys, k) {
				return nil, false
			}
			out.Set(k, v[0])
		}
		return out, true
	}
	for _, op := range []string{"read", "zip"} {
		op := op
		s.Handle("GET "+prefix+op, rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
			q, ok := pathQuery(r, "path")
			if !ok {
				rpc.JSON(w, 400, rpc.Error("Invalid request."))
				return
			}
			forward(w, r, op, q)
		})
	}
	s.Handle("PUT "+prefix+"upload", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		q, ok := pathQuery(r, "dir", "name", "replace", "mtime")
		if !ok || r.ContentLength < 0 {
			rpc.JSON(w, 400, rpc.Error("Invalid upload."))
			return
		}
		forward(w, r, "upload", q)
	})
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "files-worker" || os.Args[1] == "files-worker-root") {
		files.RunWorker(os.Args[1] == "files-worker-root")
		return
	}
	admin := flag.String("admin", "", "administrator account: files and terminal run as this user, its password unlocks actions (required)")
	flag.Parse()
	if os.Geteuid() != 0 {
		log.Fatal("agent requires root")
	}
	if *admin == "" || *admin == "root" {
		log.Fatal("-admin <account> is required (set VALKYRIE_ADMIN in /etc/conf.d/valkyrie-agent)")
	}
	account, err := user.Lookup("valapi")
	if err != nil {
		log.Fatal(err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		log.Fatal("invalid API uid")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid == 0 {
		log.Fatal("invalid API gid")
	}
	store := state.Default(int(uid), gid)
	if err := store.Prepare(); err != nil {
		log.Printf("State folder: %v", err)
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			log.Fatal("refusing unexpected socket path")
		}
		if err = os.Remove(socketPath); err != nil {
			log.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		log.Fatal(err)
	}
	syscall.Umask(0077)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		log.Fatal(err)
	}
	if err = os.Chown(socketPath, 0, gid); err != nil {
		log.Fatal(err)
	}
	if err = os.Chmod(socketPath, 0660); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	a := &Agent{Auth: auth.New(*admin), Docker: docker.New(), Power: power.New(), Compose: compose.New(host),
		Files: files.NewManager(*admin), VMs: vm.New(), Admin: *admin}
	a.Root = &RootFiles{Files: files.NewRootManager(*admin)}
	a.Shares = shares.New(*admin)
	go a.Root.Watch(ctx)
	a.Boxes = &docker.Manager{C: a.Docker}
	a.Disks = &disks.Manager{}
	if _, err := exec.LookPath("lbu"); err == nil {
		a.Disks.Lbu = a.Disks.LbuCommit
		a.Shares.Lbu = a.Disks.LbuCommit // one lbu commit at a time for the whole agent
	}
	// Only for tests on virtual disks: VALKYRIE_DISK_TEST_LOOPS=loop0,loop1
	for _, l := range strings.Split(os.Getenv("VALKYRIE_DISK_TEST_LOOPS"), ",") {
		if strings.HasPrefix(l, "loop") && disks.ValidDevice(l) {
			disks.TestLoops[l] = true
		}
	}
	if len(disks.TestLoops) > 0 {
		a.Compose.Disks.AllowLoops, a.VMs.Paths.Disks.AllowLoops = true, true
	}
	defer a.Files.Stop()
	defer a.Root.Lock("agent stopping")
	// Disks kept mounted at boot first: VM disks and Compose projects may live on them.
	disks.MountPersisted(ctx, log.Printf)
	// VM setup waits for libvirtd (up to 90 s at boot): never let it delay sign-in or the dashboard.
	watchdogReady := make(chan struct{}) // VM autostart must know which VMs the Watchdog guards
	go func() {
		a.VMs.Prepare()
		<-watchdogReady
		a.VMs.Autostart()
	}()
	// Runs the release saved on the boot USB, and new ones the installer leaves there.
	l := launcher.New()
	homepageDone := make(chan struct{})
	go func() { l.Run(ctx); close(homepageDone) }()
	defer func() { <-homepageDone }()
	// A disk migration stops and moves Docker projects, VMs and shares: nothing else may
	// change them (or reboot) meanwhile, and it waits for other work to finish.
	a.Migrate = migrate.New()
	a.Migrate.Disks = func() []storage.Disk {
		f := a.Compose.Disks
		f.Owner = 0
		return f.List()
	}
	a.Migrate.Compose, a.Migrate.VMs, a.Migrate.Shares = a.Compose, a.VMs, a.Shares
	a.Migrate.Other = func() string {
		for _, why := range []string{a.Power.Pending(), a.Compose.Busy()} {
			if why != "" {
				return why
			}
		}
		if a.Disks.Status().Running {
			return "A disk operation is running."
		}
		if a.VMs.JobStatus().Running {
			return "A VM job (snapshot or clone) is running."
		}
		if a.Updates != nil && a.Updates.Status().Running {
			return "Updates are being installed."
		}
		return ""
	}
	first := func(fs ...func() string) func() string {
		return func() string {
			for _, f := range fs {
				if why := f(); why != "" {
					return why
				}
			}
			return ""
		}
	}
	a.Power.Busy = first(a.Compose.Busy, a.Migrate.Busy)
	a.Compose.Blocked = first(a.Power.Pending, a.Migrate.Busy)
	a.VMs.Blocked = a.Migrate.Busy
	// Notifications (the bell) and updates: settings, history and the list are in
	// /etc/valkyrie-agent, saved with the system configuration (lbu).
	a.Notes = notify.New("/etc/valkyrie-agent/notifications.json")
	a.Compose.Notify = a.note("docker", "#docker")
	a.Migrate.Notify = a.note("disks", "#disks")
	if a.Disks.Lbu != nil {
		a.Migrate.Lbu = func() error { return a.Disks.Lbu(context.Background()) }
	}
	a.VMs.Notify = a.note("vms", "#vms")
	a.Updates = updates.New()
	a.Updates.Notify = a.note("updates", "#updates")
	a.Updates.Lbu = a.Disks.Lbu
	a.Updates.Reboot = func(ctx context.Context) error { return a.Power.Do(ctx, "reboot") }
	a.Updates.Busy = first(a.Power.Pending, a.Compose.Busy, a.Migrate.Busy)
	if u := os.Getenv("VALKYRIE_TEST_SECDB"); strings.HasPrefix(u, "http://127.0.0.1:") { // tests only
		a.Updates.Secdb = u
	}
	a.Sys = sysinfo.New()
	a.Sys.Containers = func() map[string]string {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		list, err := a.Docker.List(c)
		if err != nil {
			return nil
		}
		m := map[string]string{}
		for _, x := range list {
			m[x.ID] = x.Name
		}
		return m
	}
	a.Updates.Load()
	go a.Updates.Run(ctx)
	a.Migrate.Recover() // before restores: removes the partial copy of an interrupted migration
	go a.Shares.WatchNetwork(ctx, func() bool { return a.Migrate.Busy() != "" })
	a.Watchdog = watchdog.New()
	a.Watchdog.Lbu = a.Disks.Lbu
	a.Watchdog.List = a.Docker.List
	a.Watchdog.VMRunning = a.VMs.Running
	a.Watchdog.CommandUser = *admin
	a.Watchdog.TargetRunning, a.Watchdog.TargetStart, a.Watchdog.TargetStop = a.targetRunning, a.targetStart, a.targetStop
	a.Watchdog.TargetRestart, a.Watchdog.TargetPrepare, a.Watchdog.TargetExists = a.targetRestart, a.targetPrepare, a.targetExists
	a.Watchdog.StopBlocked = a.Migrate.Busy
	a.Watchdog.Busy = first(a.Compose.Busy, a.Migrate.Busy, a.Power.Pending)
	a.Watchdog.Notify = a.note("watchdog", "#watchdog")
	if err := a.Watchdog.Load(); err != nil {
		log.Fatalf("Watchdog configuration: %v", err)
	}
	// Guarded apps start only when their dependency is up: Compose projects (also at the
	// boot restore), containers and VMs (also VM autostart).
	a.Compose.Guarded = a.Watchdog.Guarded
	a.Compose.GuardReady = a.Watchdog.Ready
	a.Migrate.Guarded = a.Watchdog.Guarded
	a.Docker.GuardReady = a.Watchdog.ContainerReady
	a.VMs.GuardReady = a.Watchdog.VMReady
	close(watchdogReady)
	wdDone := make(chan struct{})
	go func() { defer close(wdDone); a.Compose.RestoreAll(); a.Watchdog.Run(ctx) }()
	go a.Docker.Run(ctx, 10*time.Second)
	saved := make(chan struct{})
	go func() { store.Run(ctx.Done(), 10*time.Second); close(saved) }()
	rs := rpc.New(uint32(uid))
	a.Routes(rs)
	a.ComposeRoutes(rs)
	a.ContainerRoutes(rs)
	a.DiskRoutes(rs)
	a.FileRoutes(rs)
	a.VMRoutes(rs)
	a.TerminalRoutes(rs)
	a.ShareRoutes(rs)
	a.UpdateRoutes(rs)
	a.MigrateRoutes(rs)
	a.WatchdogRoutes(rs)
	server := &http.Server{Handler: rs, ConnContext: peer.ConnContext, ReadHeaderTimeout: 3 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	go func() {
		<-ctx.Done()
		// VMs run under libvirt and keep running while the agent restarts (an update).
		// Before the server powers off or reboots they get up to 60 seconds to shut down.
		if a.Power.Pending() != "" || systemStopping() {
			a.VMs.StopAll()
		}
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(sctx)
	}()
	err = server.Serve(peer.Listener{UnixListener: ln, Allowed: map[uint32]bool{0: true, uint32(uid): true}})
	if err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-saved
	// The Watchdog saves its history and each monitor's state (RAM and boot USB) when it
	// stops, so a reboot neither loses the week of history nor repeats handled outages.
	select {
	case <-wdDone:
	case <-time.After(10 * time.Second):
		log.Print("watchdog: history not saved in time")
	}
}

// systemStopping reports whether OpenRC is switching to the shutdown or reboot runlevel
// (a poweroff or reboot typed over SSH rather than from the dashboard).
func systemStopping() bool {
	b, err := os.ReadFile("/run/openrc/softlevel")
	if err != nil {
		return false
	}
	level := strings.TrimSpace(string(b))
	return level == "shutdown" || level == "reboot" || level == "single"
}
