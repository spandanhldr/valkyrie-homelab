// Package notify keeps the dashboard's notifications: what the server did on its own
// (updates, restores after a reboot, failures) for the bell in the top bar. The list is
// kept in /etc/valkyrie-agent, so it is saved with the system configuration (lbu) and
// survives a reboot; at most Max entries are kept, oldest first out.
package notify

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const Max = 200

type Item struct {
	ID     int64  `json:"id"`
	Time   int64  `json:"time"`
	Level  string `json:"level"`  // info, ok, warn, error
	Source string `json:"source"` // updates, docker, vms, …
	Title  string `json:"title"`
	Body   string `json:"body"`
	Link   string `json:"link"` // dashboard page, e.g. #updates
	Key    string `json:"key"`  // a newer item with the same key replaces the older one
	Read   bool   `json:"read"`
}

type Store struct {
	Path string
	mu   sync.Mutex
	list []Item
	next int64
	Now  func() time.Time
}

func New(path string) *Store {
	s := &Store{Path: path, Now: time.Now}
	if b, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(b, &s.list) != nil {
			s.list = nil
		}
	}
	for _, it := range s.list {
		s.next = max(s.next, it.ID)
	}
	return s
}

var levels = map[string]bool{"info": true, "ok": true, "warn": true, "error": true}

// Add records a notification.
func (s *Store) Add(it Item) {
	if !levels[it.Level] {
		it.Level = "info"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if it.Key != "" {
		kept := s.list[:0]
		for _, old := range s.list {
			if old.Key != it.Key {
				kept = append(kept, old)
			}
		}
		s.list = kept
	}
	s.next++
	it.ID, it.Time, it.Read = s.next, s.Now().Unix(), false
	s.list = append(s.list, it)
	if len(s.list) > Max {
		s.list = append([]Item(nil), s.list[len(s.list)-Max:]...)
	}
	s.saveLocked()
	log.Printf("Notification (%s): %s", it.Level, it.Title)
}

// List returns the notifications, newest first, and how many are unread.
func (s *Store) List() ([]Item, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Item, 0, len(s.list))
	unread := 0
	for i := len(s.list) - 1; i >= 0; i-- {
		out = append(out, s.list[i])
		if !s.list[i].Read {
			unread++
		}
	}
	return out, unread
}

// Act applies read (one id, or all with id 0), delete (one id) or clear.
func (s *Store) Act(action string, id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch action {
	case "read":
		for i := range s.list {
			if id == 0 || s.list[i].ID == id {
				s.list[i].Read = true
			}
		}
	case "delete":
		kept := s.list[:0]
		for _, it := range s.list {
			if it.ID != id {
				kept = append(kept, it)
			}
		}
		s.list = kept
	case "clear":
		s.list = nil
	default:
		return false
	}
	s.saveLocked()
	return true
}

func (s *Store) saveLocked() {
	if s.Path == "" {
		return
	}
	b, _ := json.Marshal(s.list)
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		os.Remove(tmp)
		return
	}
	os.Rename(tmp, s.Path)
}
