package store

import (
	"path/filepath"
	"reflect"
	"testing"
)

func open(t *testing.T, p string) *Store {
	t.Helper()
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func ids(items []Item) []string {
	var o []string
	for _, i := range items {
		o = append(o, i.SpanID)
	}
	return o
}

func TestStoreDedup(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "sub", "s.db"))
	n, err := s.Enqueue([]Item{{"a", []byte("1")}, {"a", []byte("1")}, {"b", []byte("2")}})
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if err := s.Ack([]string{"a"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Enqueue([]Item{{"a", []byte("1")}}); n != 0 {
		t.Fatalf("re-enqueue exported: %d", n)
	}
	st, _ := s.Stats()
	if st != (Stats{Queued: 1, Exported: 1}) {
		t.Fatalf("%+v", st)
	}
}

func TestStoreTrim(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	s.Enqueue([]Item{{"a", []byte("1")}, {"b", []byte("2")}, {"c", []byte("3")}})
	d, err := s.Trim(2)
	if err != nil || d != 1 {
		t.Fatalf("d=%d err=%v", d, err)
	}
	got, _ := s.Next(10)
	if !reflect.DeepEqual(ids(got), []string{"b", "c"}) {
		t.Fatalf("%v", ids(got))
	}
	if got2, _ := s.Next(1); len(got2) != 1 {
		t.Fatal("Next removed items")
	}
}

func TestStoreTwoHandles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.db")
	a, b := open(t, p), open(t, p)
	if _, err := a.Enqueue([]Item{{"x", []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Next(10)
	if err != nil || len(got) != 1 || got[0].SpanID != "x" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestStoreDrop(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	s.Enqueue([]Item{{"a", []byte("1")}})
	s.Drop([]string{"a"})
	st, _ := s.Stats()
	if st != (Stats{}) {
		t.Fatalf("%+v", st)
	}
}
