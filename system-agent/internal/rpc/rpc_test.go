package rpc

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"valkyrie.local/system-agent/internal/peer"
)

func TestRolesAndQueries(t *testing.T) {
	s := New(1000)
	s.Handle("GET /v1/x", API, false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	s.Handle("GET /v1/q", API, true, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	s.Handle("GET /v1/root", Root, false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	call := func(uid int, path string) int {
		r := httptest.NewRequest("GET", path, nil)
		if uid >= 0 {
			r = r.WithContext(peer.WithUID(r.Context(), uint32(uid)))
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	cases := []struct {
		uid  int
		path string
		want int
	}{
		{1000, "/v1/x", 204}, {-1, "/v1/x", 403}, {1001, "/v1/x", 403}, {0, "/v1/x", 403},
		{1000, "/v1/x?a=1", 404}, {1000, "/v1/q?a=1", 204}, {0, "/v1/root", 204}, {1000, "/v1/root", 403},
		{1000, "/v1/nothing", 404},
	}
	for _, c := range cases {
		if got := call(c.uid, c.path); got != c.want {
			t.Errorf("uid %d %s: got %d want %d", c.uid, c.path, got, c.want)
		}
	}
}
