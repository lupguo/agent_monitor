package main

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/statedir"
	"github.com/lupguo/agent_monitor/internal/store"
)

func (f *fakeLangfuse) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.names {
		n += c
	}
	return n
}

// importFixture copies the Task 2 fixture tree into a temp config dir, dates
// the files 2h back (finished sessions) and points a fresh test config at a
// fake Langfuse.
func importFixture(t *testing.T) (*config.Config, *fakeLangfuse) {
	t.Helper()
	fake := &fakeLangfuse{names: map[string]int{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := testConfig(t)
	cfg.Langfuse.Host = srv.URL
	cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = "pk", "sk"
	src := "../../internal/adapter/claudecode/testdata/projects"
	dst := filepath.Join(cfg.Agents.ClaudeCode.ConfigDirs[0].Dir, "projects")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, rel), b, 0o644); err != nil {
			return err
		}
		old := time.Now().Add(-2 * time.Hour)
		return os.Chtimes(filepath.Join(dst, rel), old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, fake
}

// TestImportLiveFileNotFlushed pins R11: a transcript written to within
// daemon.idle_flush may be a live session, so import must not flush it
// (no incomplete tool, no early turn root); an older one is flushed.
func TestImportLiveFileNotFlushed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		age   time.Duration
		flush bool
	}{{"live", 0, false}, {"old", 2 * time.Hour, true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, fake := importFixture(t)
			proj := filepath.Join(cfg.Agents.ClaudeCode.ConfigDirs[0].Dir, "projects", "-tmp-repo")
			if err := os.RemoveAll(filepath.Join(proj, "s1")); err != nil {
				t.Fatal(err)
			}
			main := filepath.Join(proj, "s1.jsonl")
			b, err := os.ReadFile(main)
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.SplitAfter(b, []byte("\n"))
			if err := os.WriteFile(main, bytes.Join(lines[:3], nil), 0o644); err != nil {
				t.Fatal(err)
			}
			mt := time.Now().Add(-tc.age)
			if err := os.Chtimes(main, mt, mt); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := runImport(context.Background(), &out, cfg, importOptions{}); err != nil {
				t.Fatal(err)
			}
			if got := fake.has("tool:Bash"); got != tc.flush {
				t.Errorf("incomplete tool:Bash exported = %v, want %v (%v)", got, tc.flush, fake.names)
			}
			if got := fake.has("turn"); got != tc.flush {
				t.Errorf("turn root exported = %v, want %v (%v)", got, tc.flush, fake.names)
			}
		})
	}
}

func TestImportUploadsOnce(t *testing.T) {
	cfg, fake := importFixture(t)
	var out bytes.Buffer
	if err := runImport(context.Background(), &out, cfg, importOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := fake.total(); got != 8 {
		t.Fatalf("first import: %d spans, want 8 (%v)\n%s", got, fake.names, out.String())
	}
	out.Reset()
	if err := runImport(context.Background(), &out, cfg, importOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := fake.total(); got != 8 {
		t.Fatalf("second import: %d spans total, want still 8", got)
	}
}

func TestImportForceReexports(t *testing.T) {
	cfg, fake := importFixture(t)
	for _, force := range []bool{false, true} {
		var out bytes.Buffer
		if err := runImport(context.Background(), &out, cfg, importOptions{Force: force}); err != nil {
			t.Fatal(err)
		}
		if force && !bytes.Contains(out.Bytes(), []byte("duplicates")) {
			t.Fatalf("no duplicate warning: %s", out.String())
		}
	}
	if got := fake.total(); got != 16 {
		t.Fatalf("%d spans, want 16 after --force", got)
	}
}

func TestImportDryRun(t *testing.T) {
	cfg, fake := importFixture(t)
	var out bytes.Buffer
	if err := runImport(context.Background(), &out, cfg, importOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"s1", "generations 4"} {
		if !bytes.Contains(out.Bytes(), []byte(want)) {
			t.Fatalf("output lacks %q:\n%s", want, out.String())
		}
	}
	if fake.total() != 0 {
		t.Fatal("dry run uploaded spans")
	}
	if _, err := os.Stat(cfg.DBPath()); err == nil {
		st, err := store.Open(cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if s, _ := st.Stats(); s.Queued != 0 {
			t.Fatalf("queued %d, want 0", s.Queued)
		}
	}
}

func TestImportSessionFilter(t *testing.T) {
	cfg, fake := importFixture(t)
	if err := runImport(context.Background(), io.Discard, cfg, importOptions{Session: "nope"}); err != nil {
		t.Fatal(err)
	}
	if fake.total() != 0 {
		t.Fatalf("uploaded %d spans for unknown session", fake.total())
	}
}

func TestImportHeldLockDoesNotDrain(t *testing.T) {
	cfg, fake := importFixture(t)
	unlock, err := statedir.Lock(cfg.StateDir) // simulates a daemon that is up but not yet answering
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var out bytes.Buffer
	if err := runImport(context.Background(), &out, cfg, importOptions{}); err != nil {
		t.Fatal(err)
	}
	if fake.total() != 0 {
		t.Fatal("import sent spans while another process held the lock")
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if s, _ := st.Stats(); s.Queued != 8 {
		t.Fatalf("queued %d, want 8\n%s", s.Queued, out.String())
	}
}
