package main

// Updates (Alpine packages, by hand or on a schedule) and the dashboard's notifications.
// Installing updates and changing the schedules need the administrator password.

import (
	"context"
	"net/http"

	"valkyrie.local/system-agent/internal/notify"
	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/sysinfo"
	"valkyrie.local/system-agent/internal/updates"
)

// reply answers {"ok":true} or the error for the page.
func reply(w http.ResponseWriter, err error) {
	if err != nil {
		rpc.JSON(w, 400, rpc.Error(err.Error()))
		return
	}
	rpc.JSON(w, 200, map[string]bool{"ok": true})
}

func (a *Agent) UpdateRoutes(s *rpc.Server) {
	s.Handle("GET /v1/updates", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Updates.Status())
	})
	s.Handle("POST /v1/updates/check", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct{}
		if err := rpc.ReadJSON(w, r, 64, &body); err != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		reply(w, a.Updates.StartCheck(context.Background(), false))
	})
	s.Handle("POST /v1/updates/run", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mode     string `json:"mode"`
			Reboot   bool   `json:"reboot"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		reply(w, a.Updates.Apply(context.Background(), body.Mode, body.Reboot, "manual"))
	})
	s.Handle("POST /v1/updates/settings", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Settings updates.Settings `json:"settings"`
			Password string           `json:"password"`
		}
		if !a.checked(w, r, 8192, &body, &body.Password) {
			return
		}
		reply(w, a.Updates.SetSettings(r.Context(), body.Settings))
	})
	// Live details behind the Overview cards (?part=cpu|memory|storage|gpu|network).
	s.Handle("GET /v1/system/details", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		part := r.URL.Query().Get("part")
		if !sysinfo.Parts[part] || len(r.URL.Query()) != 1 {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		v, err := a.Sys.Details(part)
		if err != nil {
			rpc.JSON(w, 500, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, v)
	})
	// The installed memory modules and their speed: only root may read them from the firmware.
	s.Handle("GET /v1/system/memory", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Sys.Memory())
	})
	s.Handle("GET /v1/notifications", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		items, unread := a.Notes.List()
		rpc.JSON(w, 200, map[string]any{"items": items, "unread": unread})
	})
	s.Handle("POST /v1/notifications", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"` // read (id, or 0 for all), delete, clear
			ID     int64  `json:"id"`
		}
		if err := rpc.ReadJSON(w, r, 256, &body); err != nil || !a.Notes.Act(body.Action, body.ID) {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
}

// note returns a notification function for one part of the server.
func (a *Agent) note(source, link string) func(level, key, title, body string) {
	return func(level, key, title, body string) {
		a.Notes.Add(notify.Item{Level: level, Source: source, Key: key, Title: title, Body: body, Link: link})
	}
}
