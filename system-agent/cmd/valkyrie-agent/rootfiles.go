package main

// "Open as root" in the file manager. The administrator password unlocks root mode for
// 15 minutes without use (at most 1 hour). The page keeps the token in memory only, and
// sends it with every root operation; the Backend API passes it on in X-Valkyrie-Root.
// The root helper process runs only while root mode is unlocked. Every root operation is
// written to the agent log.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"valkyrie.local/system-agent/internal/files"
	"valkyrie.local/system-agent/internal/rpc"
)

const (
	rootIdle = 15 * time.Minute
	rootMax  = time.Hour
)

type RootFiles struct {
	Files *files.Manager

	mu     sync.Mutex
	hash   [32]byte
	active bool
	idle   time.Time // locks when this passes without use
	until  time.Time // locks at this time regardless
	now    func() time.Time
}

func (rf *RootFiles) clock() time.Time {
	if rf.now != nil {
		return rf.now()
	}
	return time.Now()
}

// Unlock starts a new root session (ending any earlier one) and returns its token.
func (rf *RootFiles) Unlock() (string, time.Time) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	rf.mu.Lock()
	defer rf.mu.Unlock()
	now := rf.clock()
	rf.hash, rf.active, rf.idle, rf.until = sha256.Sum256([]byte(token)), true, now.Add(rootIdle), now.Add(rootMax)
	return token, rf.until
}

// check reports whether token belongs to the current, unexpired session; touch extends
// the idle timer.
func (rf *RootFiles) check(token string, touch bool) (bool, time.Time) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	now := rf.clock()
	if !rf.active || token == "" {
		return false, time.Time{}
	}
	if now.After(rf.idle) || now.After(rf.until) {
		rf.expireLocked("timed out")
		return false, time.Time{}
	}
	h := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(h[:], rf.hash[:]) != 1 {
		return false, time.Time{}
	}
	if touch {
		rf.idle = now.Add(rootIdle)
		if rf.idle.After(rf.until) {
			rf.idle = rf.until
		}
	}
	return true, rf.idle
}

func (rf *RootFiles) expireLocked(why string) {
	if rf.active {
		log.Printf("files: root mode locked (%s)", why)
	}
	rf.active = false
	rf.hash = [32]byte{}
	if rf.Files != nil {
		rf.Files.Stop()
	}
}

// Lock ends root mode now.
func (rf *RootFiles) Lock(why string) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	rf.expireLocked(why)
}

// Watch locks root mode when it times out, even if the page is gone.
func (rf *RootFiles) Watch(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			rf.Lock("agent stopping")
			return
		case <-t.C:
			rf.mu.Lock()
			now := rf.clock()
			if rf.active && (now.After(rf.idle) || now.After(rf.until)) {
				rf.expireLocked("timed out")
			}
			rf.mu.Unlock()
		}
	}
}

func lockedReply(w http.ResponseWriter) {
	rpc.JSON(w, http.StatusLocked, map[string]any{"ok": false, "locked": true,
		"error": "Root mode is locked. Choose Open as root and enter your password again."})
}

// Forward sends one root operation to the root helper after checking the token.
func (rf *RootFiles) Forward(w http.ResponseWriter, r *http.Request, op string, q url.Values) {
	if ok, _ := rf.check(r.Header.Get("X-Valkyrie-Root"), true); !ok {
		lockedReply(w)
		return
	}
	what := ""
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
		if err != nil || len(body) > 1<<20 {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		var d struct {
			Path, Name, New, Dest string
			Names                 []string
		}
		json.Unmarshal(body, &d)
		what = describe(d.Path, d.Name, d.New, d.Dest, d.Names)
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	} else {
		what = describe(q.Get("path")+q.Get("dir"), q.Get("name"), "", "", nil)
	}
	if op != "list" && op != "stat" && op != "exists" {
		log.Printf("files root: %s %s", op, what)
	}
	rf.Files.Forward(w, r, op, q)
}

func describe(p, name, newName, dest string, names []string) string {
	parts := []string{"/" + strings.Trim(p, "/")}
	if name != "" {
		parts = append(parts, "name="+name)
	}
	if newName != "" {
		parts = append(parts, "new="+newName)
	}
	if len(names) > 0 {
		shown := names
		if len(shown) > 5 {
			shown = shown[:5]
		}
		parts = append(parts, "names="+strings.Join(shown, ","))
		if len(names) > 5 {
			parts = append(parts, "(+more)")
		}
	}
	if dest != "" {
		parts = append(parts, "dest=/"+strings.Trim(dest, "/"))
	}
	return strings.Join(parts, " ")
}

// RootRoutes: unlock (password), lock and status of root mode.
func (a *Agent) RootRoutes(s *rpc.Server) {
	s.Handle("POST /v1/files/root/unlock", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		token, until := a.Root.Unlock()
		log.Printf("files: root mode unlocked (ends by %s at the latest)", until.Format("15:04"))
		rpc.JSON(w, 200, map[string]any{"token": token, "until": until.Unix(), "idle": int(rootIdle.Seconds())})
	})
	s.Handle("POST /v1/files/root/lock", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		a.Root.Lock("locked from the file manager")
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("GET /v1/files/root/status", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		ok, idle := a.Root.check(r.Header.Get("X-Valkyrie-Root"), false)
		if !ok {
			rpc.JSON(w, 200, map[string]any{"active": false})
			return
		}
		a.Root.mu.Lock()
		until := a.Root.until
		a.Root.mu.Unlock()
		rpc.JSON(w, 200, map[string]any{"active": true, "idle": idle.Unix(), "until": until.Unix()})
	})
}
