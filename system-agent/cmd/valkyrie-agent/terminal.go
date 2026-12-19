package main

import (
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
		sess, err := terminal.Start(a.Admin, uint16(cols), uint16(rows))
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
}
