package main

// File sharing (SMB): list, create/edit/delete shares and share users. Every change
// needs the administrator password; share-user passwords travel in their own field.

import (
	"errors"
	"log"
	"net/http"

	"valkyrie.local/system-agent/internal/rpc"
	"valkyrie.local/system-agent/internal/shares"
)

func sharesFail(w http.ResponseWriter, err error) {
	var r *shares.Refused
	if errors.As(err, &r) {
		rpc.JSON(w, 409, rpc.Error(r.Msg))
		return
	}
	log.Printf("shares: %v", err)
	rpc.JSON(w, 500, rpc.Error("Sharing: "+err.Error()))
}

func (a *Agent) ShareRoutes(s *rpc.Server) {
	s.Handle("GET /v1/shares", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		rpc.JSON(w, 200, a.Shares.Status(r.Context()))
	})
	s.Handle("POST /v1/shares/save", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Share    shares.Share `json:"share"`
			Old      string       `json:"old"`
			Password string       `json:"password"`
		}
		if !a.checked(w, r, 16<<10, &body, &body.Password) {
			return
		}
		if why := a.Migrate.Busy(); why != "" {
			rpc.JSON(w, 409, rpc.Error(why))
			return
		}
		if err := a.Shares.SaveShare(r.Context(), body.Share, body.Old); err != nil {
			sharesFail(w, err)
			return
		}
		log.Printf("shares: saved %q -> %s", body.Share.Name, body.Share.Path)
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/shares/delete", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		if why := a.Migrate.Busy(); why != "" {
			rpc.JSON(w, 409, rpc.Error(why))
			return
		}
		if err := a.Shares.DeleteShare(r.Context(), body.Name); err != nil {
			sharesFail(w, err)
			return
		}
		log.Printf("shares: deleted %q", body.Name)
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
	s.Handle("POST /v1/shares/users", rpc.API, false, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action   string `json:"action"` // create, password, delete
			Name     string `json:"name"`
			Secret   string `json:"secret"` // the share user's password
			Password string `json:"password"`
		}
		if !a.checked(w, r, 4096, &body, &body.Password) {
			return
		}
		secret := body.Secret
		body.Secret = ""
		var err error
		switch body.Action {
		case "create":
			err = a.Shares.CreateUser(r.Context(), body.Name, secret)
		case "password":
			err = a.Shares.SetPassword(r.Context(), body.Name, secret)
		case "delete":
			err = a.Shares.DeleteUser(r.Context(), body.Name)
		default:
			rpc.JSON(w, 400, rpc.Error("Unknown action."))
			return
		}
		if err != nil {
			sharesFail(w, err)
			return
		}
		log.Printf("shares: user %s %q", body.Action, body.Name)
		rpc.JSON(w, 200, map[string]bool{"ok": true})
	})
}
