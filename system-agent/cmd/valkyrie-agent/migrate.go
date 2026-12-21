package main

import (
	"net/http"

	"valkyrie.local/system-agent/internal/rpc"

	"valkyrie.local/system-agent/internal/migrate"
	"valkyrie.local/system-agent/internal/storage"
)

// MigrateRoutes: moving everything from one data disk to another (Disks page).
func (a *Agent) MigrateRoutes(s *rpc.Server) {
	s.Handle("GET /v1/migrate", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, map[string]any{"status": a.Migrate.Status(), "history": a.Migrate.History()})
	})
	s.Handle("GET /v1/migrate/plan", rpc.API, true, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		src, dst := q.Get("source"), q.Get("target")
		if len(q) != 2 || !diskID(src) || !diskID(dst) {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		p, err := a.Migrate.Plan(src, dst)
		if err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 200, p)
	})
	s.Handle("POST /v1/migrate/start", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Source   string `json:"source"`
			Target   string `json:"target"`
			Checksum bool   `json:"checksum"`
			Accept   bool   `json:"accept"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		if !diskID(body.Source) || !diskID(body.Target) {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		if err := a.Migrate.Start(migrate.Options{Source: body.Source, Target: body.Target, Checksum: body.Checksum, Accept: body.Accept}); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/migrate/delete-old", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID       string `json:"id"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 1024, &body, &body.Password) {
			return
		}
		if err := a.Migrate.DeleteOld(body.ID); err != nil {
			rpc.JSON(w, 409, rpc.Error(err.Error()))
			return
		}
		rpc.JSON(w, 202, map[string]bool{"ok": true})
	})
}

func diskID(s string) bool {
	id, ok := storage.IDFor(s)
	return ok && id == s
}
