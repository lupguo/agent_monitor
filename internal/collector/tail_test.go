package collector

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func lineStrings(ls [][]byte) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, string(l))
	}
	return out
}

func TestTailPartialLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.jsonl")
	if err := os.WriteFile(p, []byte("{a}\n{b"), 0o644); err != nil {
		t.Fatal(err)
	}
	tl := NewTailer()
	read := func(want ...string) {
		t.Helper()
		got, err := tl.Read(p)
		if err != nil {
			t.Fatal(err)
		}
		if g := lineStrings(got); !(len(g) == 0 && len(want) == 0) && !reflect.DeepEqual(g, want) {
			t.Fatalf("Read = %q, want %q", g, want)
		}
	}
	read("{a}")
	read() // partial line stays pending

	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("}\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	read("{b}")

	if err := os.WriteFile(p, []byte("{c}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read("{c}")
}

func TestTailMissingFile(t *testing.T) {
	got, err := NewTailer().Read(filepath.Join(t.TempDir(), "nope.jsonl"))
	if err != nil || got != nil {
		t.Fatalf("Read missing = %v, %v", got, err)
	}
}

func TestTailForget(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.jsonl")
	if err := os.WriteFile(p, []byte("{a}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tl := NewTailer()
	if got, _ := tl.Read(p); len(got) != 1 {
		t.Fatalf("first read = %q", lineStrings(got))
	}
	tl.Forget(p)
	if got, _ := tl.Read(p); !reflect.DeepEqual(lineStrings(got), []string{"{a}"}) {
		t.Fatalf("after Forget = %q", lineStrings(got))
	}
}
