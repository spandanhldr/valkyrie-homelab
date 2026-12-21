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

// VMRoutes exposes the VM manager. The backend never supplies paths or QEMU arguments;
// only the XML editor (password-checked) passes libvirt XML, which libvirt validates.
func (a *Agent) VMRoutes(s *rpc.Server) {
	ok := func(w http.ResponseWriter, err error) {
		if err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	}
	name := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		n := r.PathValue("name")
		if !vm.NameRE.MatchString(n) {
			rpc.JSON(w, 404, rpc.Error("No such VM"))
			return "", false
		}
		return n, true
	}
	s.Handle("GET /v1/vms", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, map[string]any{"vms": a.VMs.List(), "isos": a.VMs.ISOs(), "caps": a.VMs.Capabilities(), "job": a.VMs.JobStatus(),
			"updated": time.Now().Unix()})
	})
	s.Handle("GET /v1/vms/job", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.VMs.JobStatus())
	})
	s.Handle("POST /v1/vms", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var in vm.CreateInput
		if err := rpc.ReadJSON(w, r, 65536, &in); err != nil {
			vmError(w, err)
			return
		}
		ok(w, a.VMs.Create(in))
	})
	s.Handle("POST /v1/vms/{name}/{action}", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		switch action := r.PathValue("action"); action {
		case "start":
			ok(w, a.VMs.Start(n))
		case "shutdown", "reboot", "stop", "reset", "pause", "resume":
			ok(w, a.VMs.Power(n, action))
		case "delete":
			var body struct {
				Confirm string `json:"confirm"`
			}
			if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
				vmError(w, err)
				return
			}
			kept, err := a.VMs.Delete(n, body.Confirm)
			if err != nil {
				vmError(w, err)
				return
			}
			rpc.JSON(w, 200, map[string]any{"ok": true, "kept": kept})
		default:
			rpc.JSON(w, 404, rpc.Error("Unknown action"))
		}
	})
	s.Handle("GET /v1/vms/{name}/hardware", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		hw, err := a.VMs.Hardware(n)
		if err != nil {
			vmError(w, err)
			return
		}
		pci, usb := a.VMs.HostDevices()
		rpc.JSON(w, 200, map[string]any{"hardware": hw, "running": a.VMs.Running(n), "cpu_models": a.VMs.CPUModels(), "pci": pci, "usb": usb,
			"isos": a.VMs.ISOs(), "caps": a.VMs.Capabilities()})
	})
	s.Handle("POST /v1/vms/{name}/hardware", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var hw vm.Hardware
		if err := rpc.ReadJSON(w, r, 256*1024, &hw); err != nil {
			vmError(w, err)
			return
		}
		ok(w, a.VMs.SetHardware(n, &hw))
	})
	s.Handle("GET /v1/vms/{name}/xml", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		x, err := a.VMs.XML(n)
		if err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]string{"xml": x})
	})
	// Raw XML can point a VM at any host file or device, so it needs the password.
	s.Handle("POST /v1/vms/{name}/xml", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var body struct {
			XML      string `json:"xml"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 1<<20+4096, &body, &body.Password) {
			return
		}
		ok(w, a.VMs.SetXML(n, body.XML))
	})
	s.Handle("GET /v1/vms/{name}/firewall", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		fw, nics, err := a.VMs.Firewall(n)
		if err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"firewall": fw, "nics": nics})
	})
	s.Handle("POST /v1/vms/{name}/firewall", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var body struct {
			Firewall vm.Firewall     `json:"firewall"`
			Cards    map[string]bool `json:"cards"`
		}
		if err := rpc.ReadJSON(w, r, 128*1024, &body); err != nil {
			vmError(w, err)
			return
		}
		ok(w, a.VMs.SetFirewall(n, body.Firewall, body.Cards))
	})
	s.Handle("GET /v1/vms/{name}/snapshots", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		list, err := a.VMs.Snapshots(n)
		if err != nil {
			vmError(w, err)
			return
		}
		rpc.JSON(w, 200, map[string]any{"snapshots": list, "running": a.VMs.Running(n)})
	})
	s.Handle("POST /v1/vms/{name}/snapshots", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var body struct {
			Action      string `json:"action"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Memory      bool   `json:"memory"` // accepted for older pages; running VMs always save memory
		}
		if err := rpc.ReadJSON(w, r, 4096, &body); err != nil {
			vmError(w, err)
			return
		}
		switch body.Action {
		case "create":
			ok(w, a.VMs.CreateSnapshot(n, body.Name, body.Description))
		case "revert":
			ok(w, a.VMs.RevertSnapshot(n, body.Name))
		case "delete":
			ok(w, a.VMs.DeleteSnapshot(n, body.Name))
		default:
			rpc.JSON(w, 400, rpc.Error("Unknown action"))
		}
	})
	s.Handle("POST /v1/vms/{name}/media", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var body struct {
			Target string `json:"target"`
			ISO    string `json:"iso"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			vmError(w, err)
			return
		}
		ok(w, a.VMs.ChangeMedia(n, body.Target, body.ISO))
	})
	s.Handle("POST /v1/vms/{name}/clone", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		n, good := name(w, r)
		if !good {
			return
		}
		var body struct {
			Name    string `json:"name"`
			Storage string `json:"storage"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			vmError(w, err)
			return
		}
		ok(w, a.VMs.Clone(n, body.Name, body.Storage))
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
	s.Handle("POST /v1/isos/move", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
			To string `json:"to"`
		}
		if err := rpc.ReadJSON(w, r, 1024, &body); err != nil {
			vmError(w, err)
			return
		}
		if err := a.VMs.MoveISO(body.ID, body.To); err != nil {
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
			b, _ := buf.Peek(n)
			other.Write(b)
		}
		io.Copy(other, client)
		done <- struct{}{}
	}()
	go func() { io.Copy(client, other); done <- struct{}{} }()
	<-done
}
