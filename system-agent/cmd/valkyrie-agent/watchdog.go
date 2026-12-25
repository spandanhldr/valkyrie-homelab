package main

import (
	"net/http"
	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/watchdog"
)

func (a *Agent) WatchdogRoutes(s *rpc.Server) {
	s.Handle("GET /v1/watchdog", rpc.API, false, func(w http.ResponseWriter, r *http.Request) { rpc.JSON(w, 200, a.Watchdog.Snapshot()) })
	s.Handle("POST /v1/watchdog/save", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Rule     watchdog.Rule `json:"rule"`
			Old      string        `json:"old"`
			Password string        `json:"password"`
		}
		if !a.checked(w, r, 16384, &b, &b.Password) {
			return
		}
		reply(w, a.Watchdog.Save(r.Context(), b.Rule, b.Old))
	})
	s.Handle("POST /v1/watchdog/delete", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			ID       string `json:"id"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 2048, &b, &b.Password) {
			return
		}
		reply(w, a.Watchdog.Delete(r.Context(), b.ID))
	})
	s.Handle("POST /v1/watchdog/unmount", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			ID       string `json:"id"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 2048, &b, &b.Password) {
			return
		}
		reply(w, a.Watchdog.Unmount(r.Context(), b.ID))
	})

	s.Handle("POST /v1/watchdog/check", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			ID string `json:"id"`
		}
		if rpc.ReadJSON(w, r, 512, &b) != nil {
			rpc.JSON(w, 400, rpc.Error("Invalid request."))
			return
		}
		reply(w, a.Watchdog.CheckNow(b.ID))
	})
}
