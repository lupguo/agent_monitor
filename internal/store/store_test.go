package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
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

func TestStoreForget(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	s.Enqueue([]Item{{"a", []byte("1")}, {"b", []byte("2")}})
	if err := s.Ack([]string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Enqueue([]Item{{"a", []byte("1")}}); n != 0 {
		t.Fatalf("exported span re-enqueued: %d", n)
	}
	if err := s.Forget([]string{"a"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Enqueue([]Item{{"a", []byte("1")}, {"b", []byte("2")}}); n != 1 {
		t.Fatalf("enqueued %d after Forget(a), want 1", n)
	}
	if st, _ := s.Stats(); st != (Stats{Queued: 1, Exported: 1}) {
		t.Fatalf("%+v", st)
	}
}

func TestStoreConcurrentHandles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.db")
	a, b := open(t, p), open(t, p)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for h, s := range []*Store{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if _, err := s.Enqueue([]Item{{fmt.Sprintf("h%d-%d", h, i), []byte("x")}}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if st, _ := a.Stats(); st.Queued != 400 {
		t.Fatalf("queued %d, want 400", st.Queued)
	}
}
