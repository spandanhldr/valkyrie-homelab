// Valkyrie system agent: the only privileged Valkyrie process. It serves a fixed set
// of operations to the unprivileged FastAPI backend over a private Unix socket.
// There is no generic command, path or Docker forwarding.
package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"syscall"
	"time"

	"valkyrie.local/system-agent/internal/auth"
	"valkyrie.local/system-agent/internal/deploy"
	"valkyrie.local/system-agent/internal/docker"
	"valkyrie.local/system-agent/internal/peer"
	"valkyrie.local/system-agent/internal/power"
	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/state"
)

const socketPath = "/run/valkyrie-agent/agent.sock"

type Agent struct {
	Auth    *auth.Verifier
	Docker  *docker.Client
	Power   *power.Controller
	History deploy.Paths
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
	s.Handle("GET /v1/deployments", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.History.Read())
	})
	s.Handle("POST /v1/power", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action   string `json:"action"`
			Password string `json:"password"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		pw := []byte(body.Password)
		defer clear(pw)
		if _, ok := power.Commands[body.Action]; !ok {
			rpc.JSON(w, 400, rpc.Error("Unknown power action."))
			return
		}
		if !a.Auth.Verify(r.Context(), pw) {
			rpc.JSON(w, 403, rpc.Error("Incorrect password, or too many attempts. Wait a minute and try again."))
			return
		}
		if err := a.Power.Do(context.WithoutCancel(r.Context()), body.Action); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
}

func main() {
	if os.Geteuid() != 0 {
		log.Fatal("agent requires root")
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
	a := &Agent{Auth: auth.New(), Docker: docker.New(), Power: power.New(), History: deploy.Default}
	go a.Docker.Run(ctx, 10*time.Second)
	saved := make(chan struct{})
	go func() { store.Run(ctx.Done(), 10*time.Second); close(saved) }()
	rs := rpc.New(uint32(uid))
	a.Routes(rs)
	server := &http.Server{Handler: rs, ConnContext: peer.ConnContext, ReadHeaderTimeout: 3 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(sctx)
	}()
	err = server.Serve(peer.Listener{UnixListener: ln, Allowed: map[uint32]bool{0: true, uint32(uid): true}})
	if err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-saved
}
