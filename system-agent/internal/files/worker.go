package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ------------------------------------------------------------------ worker side ---

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error, account string) {
	status := 400
	msg := err.Error()
	switch {
	case errors.Is(err, ErrExists) || errors.Is(err, syscall.EEXIST):
		status, msg = 409, ErrExists.Error()
	case errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS):
		status, msg = 403, "Permission denied: "+account+" cannot change this item."
	case errors.Is(err, syscall.ENOTDIR):
		msg = "Not a folder"
	case errors.Is(err, syscall.ENOSPC):
		msg = "The drive is full."
	}
	reply(w, status, map[string]any{"ok": false, "error": msg})
}

type request struct {
	Path  string   `json:"path"`
	Name  string   `json:"name"`
	New   string   `json:"new"`
	Names []string `json:"names"`
	Dest  string   `json:"dest"`
}

// System areas the root helper never changes: the kernel's pseudo file systems, and the
// top-level folders of "/" themselves (their contents are allowed).
var pseudo = map[string]bool{"proc": true, "sys": true, "dev": true}

var ErrSystem = errors.New("Valkyrie does not change this in root mode: it is a top-level system folder or part of /proc, /sys or /dev.")

func top(rel string) string {
	p, _ := Parts(rel)
	if len(p) == 0 {
		return ""
	}
	return p[0]
}

// guard refuses root-mode changes to system areas. writes lists the folders written into;
// parents lists folders whose entries are deleted, renamed or moved away.
func (h *Home) guard(writes, parents []string) error {
	if !h.AsRoot {
		return nil
	}
	for _, w := range append(append([]string{}, writes...), parents...) {
		if pseudo[top(w)] {
			return ErrSystem
		}
	}
	for _, p := range parents {
		if c, _ := Clean(p); c == "" {
			return ErrSystem
		}
	}
	return nil
}

// Handler serves the worker's operations. It runs as the administrator account, or as
// root for "Open as root".
func (h *Home) Handler(account string) http.Handler {
	mux := http.NewServeMux()
	op := func(name string, fn func(r request) (any, error)) {
		mux.HandleFunc("POST /"+name, func(w http.ResponseWriter, req *http.Request) {
			var r request
			dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&r); err != nil || len(r.Names) > 5000 {
				reply(w, 400, map[string]any{"ok": false, "error": "Invalid request"})
				return
			}
			v, err := fn(r)
			if err != nil {
				fail(w, err, account)
				return
			}
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			reply(w, 200, v)
		})
	}
	op("list", func(r request) (any, error) { return h.List(r.Path) })
	op("mkdir", func(r request) (any, error) {
		if err := h.guard([]string{r.Path + "/" + r.Name}, nil); err != nil {
			return nil, err
		}
		return nil, h.Mkdir(r.Path, r.Name)
	})
	op("rename", func(r request) (any, error) {
		if err := h.guard(nil, []string{r.Path}); err != nil {
			return nil, err
		}
		return nil, h.Rename(r.Path, r.Name, r.New)
	})
	op("delete", func(r request) (any, error) {
		if err := h.guard(nil, []string{r.Path}); err != nil {
			return nil, err
		}
		return nil, h.Delete(r.Path, r.Names)
	})
	op("move", func(r request) (any, error) {
		if err := h.guard([]string{r.Dest}, []string{r.Path}); err != nil {
			return nil, err
		}
		return nil, h.Move(r.Path, r.Names, r.Dest)
	})
	op("copy", func(r request) (any, error) {
		if err := h.guard([]string{r.Dest}, nil); err != nil {
			return nil, err
		}
		return nil, h.Copy(r.Path, r.Names, r.Dest)
	})
	op("exists", func(r request) (any, error) {
		e, err := h.Exists(r.Path, r.Names)
		return map[string]any{"existing": e}, err
	})
	op("preview", func(r request) (any, error) { return h.Preview(r.Path) })
	op("stat", func(r request) (any, error) {
		kind, name, err := h.Stat(r.Path)
		return map[string]string{"kind": kind, "name": name}, err
	})
	mux.HandleFunc("GET /read", func(w http.ResponseWriter, req *http.Request) {
		rel := req.URL.Query().Get("path")
		f, size, err := h.Read(rel)
		if err != nil {
			fail(w, err, account)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base("/" + rel)}))
		io.Copy(w, f)
	})
	mux.HandleFunc("GET /zip", func(w http.ResponseWriter, req *http.Request) {
		rel := req.URL.Query().Get("path")
		if _, err := h.Dir(rel); err != nil {
			fail(w, err, account)
			return
		}
		name := path.Base("/" + rel)
		if name == "/" || name == "" {
			name = "filesystem"
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
		h.Zip(rel, w)
	})
	mux.HandleFunc("PUT /upload", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		mtime, _ := strconv.ParseInt(q.Get("mtime"), 10, 64)
		if req.ContentLength < 0 {
			reply(w, 411, map[string]any{"ok": false, "error": "Length required"})
			return
		}
		if err := h.guard([]string{q.Get("dir") + "/" + q.Get("name")}, nil); err != nil {
			fail(w, err, account)
			return
		}
		if err := h.Upload(q.Get("dir"), q.Get("name"), req.ContentLength, q.Get("replace") == "1", mtime, req.Body); err != nil {
			fail(w, err, account)
			return
		}
		reply(w, 200, map[string]bool{"ok": true})
	})
	return mux
}

// RunWorker is the entry point of `valkyrie-agent files-worker` (as the administrator) and
// `valkyrie-agent files-worker-root` (as root, only while root mode is unlocked).
// fd 3 is the listening socket; VALKYRIE_FILES_HOME names the administrator's home.
func RunWorker(asRoot bool) {
	if (os.Geteuid() == 0) != asRoot {
		log.Fatal("files worker started with the wrong user")
	}
	home := os.Getenv("VALKYRIE_FILES_HOME")
	if !path.IsAbs(home) {
		log.Fatal("VALKYRIE_FILES_HOME must be an absolute path")
	}
	h, err := OpenHome("/")
	if err != nil {
		log.Fatal(err)
	}
	h.HomeRel = strings.Trim(path.Clean(home), "/")
	h.AsRoot = asRoot
	ln, err := net.FileListener(os.NewFile(3, "listener"))
	if err != nil {
		log.Fatal(err)
	}
	syscall.Umask(0o022)
	account := os.Getenv("USER")
	if asRoot {
		account = "root"
	}
	srv := &http.Server{Handler: h.Handler(account), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.Serve(ln))
}

// ------------------------------------------------------------------- agent side ---

// Manager starts the worker as the administrator and forwards fixed operations to it.
type Manager struct {
	Account string
	Socket  string // private socket inside a root-only folder
	Exe     string
	AsRoot  bool // run the helper as root (Open as root)

	mu    sync.Mutex
	cmd   *exec.Cmd
	alive bool
	proxy *httputil.ReverseProxy
}

func NewManager(account string) *Manager {
	exe, _ := os.Executable()
	return &Manager{Account: account, Socket: "/run/valkyrie-agent/private/files.sock", Exe: exe}
}

// NewRootManager starts its helper as root; the agent only forwards to it while root
// mode is unlocked.
func NewRootManager(account string) *Manager {
	exe, _ := os.Executable()
	return &Manager{Account: account, Socket: "/run/valkyrie-agent/private/files-root.sock", Exe: exe, AsRoot: true}
}

func (m *Manager) start() error {
	if m.alive {
		return nil
	}
	u, err := user.Lookup(m.Account)
	if err != nil {
		return fmt.Errorf("administrator account %q not found", m.Account)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == 0 {
		return errors.New("the administrator account must not be root")
	}
	groups := []uint32{}
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil {
				groups = append(groups, uint32(n))
			}
		}
	}
	if err := os.MkdirAll(path.Dir(m.Socket), 0o700); err != nil {
		return err
	}
	os.Remove(m.Socket)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: m.Socket, Net: "unix"})
	if err != nil {
		return err
	}
	ln.SetUnlinkOnClose(false) // the socket file must stay for the worker
	f, err := ln.File()
	ln.Close() // the worker owns the listening socket from here on
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(m.Exe, "files-worker")
	cmd.Dir = u.HomeDir
	cmd.Env = []string{"HOME=" + u.HomeDir, "USER=" + m.Account, "LOGNAME=" + m.Account, "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "VALKYRIE_FILES_HOME=" + u.HomeDir}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}, Pdeathsig: syscall.SIGTERM}
	if m.AsRoot {
		cmd = exec.Command(m.Exe, "files-worker-root")
		cmd.Dir = "/"
		cmd.Env = []string{"HOME=/root", "USER=root", "LOGNAME=root", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "VALKYRIE_FILES_HOME=" + u.HomeDir}
		cmd.ExtraFiles = []*os.File{f}
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.cmd, m.alive = cmd, true
	go func() {
		cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.alive = false
		}
		m.mu.Unlock()
	}()
	if m.proxy == nil {
		target, _ := url.Parse("http://files")
		p := httputil.NewSingleHostReverseProxy(target)
		p.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", m.Socket)
		}, DisableKeepAlives: true}
		p.FlushInterval = -1
		p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			reply(w, 503, map[string]any{"ok": false, "error": "The file manager helper is not answering. Try again."})
		}
		m.proxy = p
	}
	return nil
}

// Forward sends one request to the worker at path op (with an optional query).
func (m *Manager) Forward(w http.ResponseWriter, r *http.Request, op string, query url.Values) {
	m.mu.Lock()
	err := m.start()
	p := m.proxy
	m.mu.Unlock()
	if err != nil {
		reply(w, 503, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	out := r.Clone(r.Context())
	out.URL = &url.URL{Path: "/" + op, RawQuery: query.Encode()}
	out.Header = http.Header{}
	for _, h := range []string{"Content-Type", "Content-Length"} {
		if v := r.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	out.ContentLength = r.ContentLength
	p.ServeHTTP(w, out)
}

// Stop ends the worker (agent shutdown).
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd != nil && m.cmd.Process != nil {
		m.cmd.Process.Signal(syscall.SIGTERM)
	}
}
