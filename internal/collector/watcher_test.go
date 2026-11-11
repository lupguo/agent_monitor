package collector

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func isJSONL(p string) bool { return filepath.Ext(p) == ".jsonl" }

func TestScanOrderAndSince(t *testing.T) {
	dir, mainPath, subPath := fixture(t)
	old := filepath.Join(filepath.Dir(mainPath), "old.jsonl")
	writeLines(t, old, [][]byte{[]byte("{}")}, false)
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	m := adapters(dir)[0]
	got := Scan([]string{filepath.Join(dir, "projects"), filepath.Join(dir, "missing")}, time.Now().Add(-24*time.Hour), m.Match)
	idx := map[string]int{}
	for i, p := range got {
		idx[p] = i
	}
	mi, ok1 := idx[mainPath]
	si, ok2 := idx[subPath]
	if !ok1 || !ok2 {
		t.Fatalf("Scan = %q, missing main or sub", got)
	}
	if mi > si {
		t.Errorf("main after sub-agent: %q", got)
	}
	if _, ok := idx[old]; ok {
		t.Errorf("old file included: %q", got)
	}
}

func TestWatcherNewNestedFile(t *testing.T) {
	root := t.TempDir()
	w, err := NewWatcher([]string{root}, time.Hour, isJSONL)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sub, "x.jsonl")
	writeLines(t, target, [][]byte{[]byte("{}")}, false)

	deadline := time.After(2 * time.Second)
	for {
		select {
		case p := <-w.Events():
			if p == target {
				return
			}
		case <-deadline:
			t.Fatal("no event for nested file within 2s")
		}
	}
}

func TestWatcherRescanFindsLateRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "projects")
	w, err := NewWatcher([]string{root}, 100*time.Millisecond, isJSONL)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "y.jsonl")
	writeLines(t, target, [][]byte{[]byte("{}")}, false)

	deadline := time.After(2 * time.Second)
	for {
		select {
		case p := <-w.Events():
			if p == target {
				return
			}
		case <-deadline:
			t.Fatal("no event for file under late root within 2s")
		}
	}
}
