package main

import (
	"io"
	"net/http"
	"time"

	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/vm"
)

func vmError(w http.ResponseWriter, err error) {
	rpc.JSON(w, 400, rpc.Error(err.Error()))
}

// VMRoutes exposes the VM manager. The backend never supplies paths or QEMU arguments.
func (a *Agent) VMRoutes(s *rpc.Server) {
	s.Handle("GET /v1/vms", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, map[string]any{"vms": a.VMs.List(), "isos": a.VMs.ISOs(), "caps": a.VMs.Capabilities(), "updated": time.Now().Unix()})
	})
	s.Handle("POST /v1/vms", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var in vm.Input
		if err := rpc.ReadJSON(w, r, 65536, &in); err != nil {
			vmError(w, err)
			return
		}
		if err := a.VMs.Create(in); err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/vms/{name}/{action}", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		name, action := r.PathValue("name"), r.PathValue("action")
		if !vm.NameRE.MatchString(name) {
			rpc.JSON(w, 404, rpc.Error("No such VM"))
			return
		}
		var err error
		switch action {
		case "start":
			err = a.VMs.Start(name)
		case "shutdown":
			err = a.VMs.Shutdown(name, false)
		case "stop":
			err = a.VMs.Shutdown(name, true)
		case "reset":
			err = a.VMs.Reset(name)
		case "edit":
			var in vm.Input
			if err = rpc.ReadJSON(w, r, 65536, &in); err == nil {
				err = a.VMs.Edit(name, in)
			}
		case "delete":
			var body struct {
				Confirm string `json:"confirm"`
			}
			if err = rpc.ReadJSON(w, r, 1024, &body); err == nil {
				err = a.VMs.Delete(name, body.Confirm)
			}
		default:
			rpc.JSON(w, 404, rpc.Error("Unknown action"))
			return
		}
		if err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/isos/check", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Store string `json:"store"`
			Name  string `json:"name"`
			Size  int64  `json:"size"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			vmError(w, err)
			return
		}
		if _, err := a.VMs.ISOPrecheck(body.Store, body.Name, body.Size); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/isos/delete", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			vmError(w, err)
			return
		}
		if err := a.VMs.DeleteISO(body.ID); err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("PUT /v1/isos/upload", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if len(q) != 2 || r.ContentLength < 0 {
			rpc.JSON(w, 400, rpc.Error("Invalid upload."))
			return
		}
		if err := a.VMs.UploadISO(q.Get("store"), q.Get("name"), r.ContentLength, r.Body); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	// The VM screen: after "101 Switching Protocols" the connection carries raw VNC bytes.
	// The backend wraps them in the browser's websocket.
	s.Handle("GET /v1/vms/{name}/vnc", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "vnc" || !vm.NameRE.MatchString(r.PathValue("name")) {
			rpc.JSON(w, 400, rpc.Error("Upgrade required"))
			return
		}
		conn, err := a.VMs.Console(r.PathValue("name"))
		if err != nil {
			vmError(w, err)
			return
		}
		splice(w, conn)
	})
}

// splice hijacks the HTTP connection and copies bytes both ways until either side closes.
func splice(w http.ResponseWriter, other io.ReadWriteCloser) {
	defer other.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		rpc.JSON(w, 500, rpc.Error("streaming unsupported"))
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	client.SetDeadline(time.Time{})
	io.WriteString(client, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: vnc\r\nConnection: Upgrade\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() {
		if n := buf.Reader.Buffered(); n > 0 {
			b, _ := buf.Reader.Peek(n)
			other.Write(b)
		}
		io.Copy(other, client)
		done <- struct{}{}
	}()
	go func() { io.Copy(client, other); done <- struct{}{} }()
	<-done
}
