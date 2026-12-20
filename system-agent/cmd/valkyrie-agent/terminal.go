package main

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/terminal"
)

// TerminalRoutes: after "101 Switching Protocols" the connection carries terminal frames.
func (a *Agent) TerminalRoutes(s *rpc.Server) {
	s.Handle("GET /v1/terminal", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "valkyrie-pty" {
			rpc.JSON(w, 400, rpc.Error("Upgrade required"))
			return
		}
		cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
		rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
		if cols < 2 || cols > 1000 || rows < 2 || rows > 500 {
			cols, rows = 100, 30
		}
		name := r.URL.Query().Get("session")
		if name != "" && !terminal.NameRe.MatchString(name) {
			rpc.JSON(w, 400, rpc.Error("Invalid session name."))
			return
		}
		sess, err := terminal.Start(a.Admin, name, uint16(cols), uint16(rows))
		if err != nil {
			rpc.JSON(w, 503, rpc.Error(err.Error()))
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			sess.PTY.Close()
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			sess.PTY.Close()
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Time{})
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: valkyrie-pty\r\nConnection: Upgrade\r\n\r\n")
		sess.Serve(struct {
			io.Reader
			io.Writer
		}{buf.Reader, conn})
	})

	// Tabs: the administrator's tmux sessions.
	tm := &terminal.Tmux{Account: a.Admin}
	s.Handle("GET /v1/terminal/sessions", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		list, err := tm.List(r.Context())
		if err != nil {
			terminalFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"sessions": list, "account": a.Admin, "max": terminal.MaxSessions, "now": time.Now().Unix()})
	})
	s.Handle("POST /v1/terminal/sessions", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		name, err := tm.Create(r.Context(), body.Name)
		if err != nil {
			terminalFail(w, err)
			return
		}
		rpc.JSON(w, 201, map[string]string{"name": name})
	})
	s.Handle("POST /v1/terminal/sessions/{name}/rename", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		if err := tm.Rename(r.Context(), r.PathValue("name"), body.Name); err != nil {
			terminalFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]string{"name": body.Name})
	})
	s.Handle("POST /v1/terminal/sessions/{name}/close", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		if err := tm.Close(r.Context(), r.PathValue("name")); err != nil {
			terminalFail(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
}

func terminalFail(w http.ResponseWriter, err error) {
	var te *terminal.Error
	if errors.As(err, &te) {
		rpc.JSON(w, te.Status, rpc.Error(te.Message))
		return
	}
	rpc.JSON(w, 503, rpc.Error(err.Error()))
}
