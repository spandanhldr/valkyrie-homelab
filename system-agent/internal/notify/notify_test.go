package notify

import (
	"path/filepath"
	"testing"
)

func TestStore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "n.json")
	s := New(p)
	s.Add(Item{Level: "warn", Title: "a", Key: "k"})
	s.Add(Item{Level: "bogus", Title: "b"})
	s.Add(Item{Level: "ok", Title: "c", Key: "k"}) // replaces a
	list, unread := s.List()
	if len(list) != 2 || unread != 2 || list[0].Title != "c" || list[1].Level != "info" {
		t.Fatalf("%+v %d", list, unread)
	}
	s.Act("read", list[0].ID)
	if _, unread = s.List(); unread != 1 {
		t.Fatal(unread)
	}
	again := New(p) // saved and loaded again (after a reboot)
	if l, u := again.List(); len(l) != 2 || u != 1 {
		t.Fatalf("%+v %d", l, u)
	}
	again.Add(Item{Title: "d"})
	if l, _ := again.List(); l[0].ID <= l[1].ID {
		t.Fatal("ids must keep growing after a restart")
	}
	again.Act("read", 0)
	again.Act("delete", list[1].ID)
	if l, u := again.List(); len(l) != 2 || u != 0 {
		t.Fatalf("%+v %d", l, u)
	}
	for i := 0; i < Max+5; i++ {
		again.Add(Item{Title: "x"})
	}
	if l, _ := again.List(); len(l) != Max {
		t.Fatal(len(l))
	}
	again.Act("clear", 0)
	if l, _ := again.List(); len(l) != 0 || again.Act("bogus", 0) {
		t.Fatal("clear")
	}
}
