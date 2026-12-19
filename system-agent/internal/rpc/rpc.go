// Package rpc is the agent's exact-route HTTP layer: every operation is registered
// explicitly with the peers allowed to call it. There is no prefix forwarding.
package rpc

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"valkyrie.local/system-agent/internal/peer"
)

type Role uint8

const (
	API  Role = 1 << iota // the unprivileged FastAPI backend (valapi)
	Root                  // root on this host (installer, OpenRC checks)
)

type Server struct {
	mux    *http.ServeMux
	APIUID uint32
}

func New(apiUID uint32) *Server { return &Server{mux: http.NewServeMux(), APIUID: apiUID} }

func (s *Server) role(r *http.Request) Role {
	uid, ok := peer.UID(r.Context())
	switch {
	case !ok:
		return 0
	case uid == 0:
		return Root
	case uid == s.APIUID:
		return API
	}
	return 0
}

// Handle registers a Go 1.22 pattern ("GET /v1/x/{name}"). Query strings are refused
// unless query is true, so a handler never sees parameters it did not ask for.
func (s *Server) Handle(pattern string, roles Role, query bool, h http.HandlerFunc) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if s.role(r)&roles == 0 {
			JSON(w, http.StatusForbidden, Error("This operation is not available to this client."))
			return
		}
		if (!query && r.URL.RawQuery != "") || r.URL.RawPath != "" || strings.Contains(r.URL.Path, "..") {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func Error(msg string) map[string]any { return map[string]any{"ok": false, "error": msg} }

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ReadJSON decodes one bounded JSON object and rejects unknown fields.
func ReadJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		return errors.New("expected JSON")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("invalid request")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid request")
	}
	return nil
}
