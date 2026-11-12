package collector

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/adapter/claudecode"
	"github.com/lupguo/agent_monitor/internal/event"
	"github.com/lupguo/agent_monitor/internal/sink/langfuse"
	"github.com/lupguo/agent_monitor/internal/store"
)

const fixtureRoot = "../adapter/claudecode/testdata"

// fixture copies the claudecode testdata tree into a temp config dir and
// returns the config dir plus the main and sub-agent transcript paths.
func fixture(t *testing.T) (dir, mainPath, subPath string) {
	t.Helper()
	dir = t.TempDir()
	err := filepath.WalkDir(fixtureRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fixtureRoot, p)
		dst := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(dir, "projects", "-tmp-repo")
	return dir, filepath.Join(proj, "s1.jsonl"), filepath.Join(proj, "s1", "subagents", "agent-aa1.jsonl")
}

// fixtureLines returns the lines of the main fixture, each with its newline.
func fixtureLines(t *testing.T, mainPath string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.SplitAfter(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
}

func writeLines(t *testing.T, path string, lines [][]byte, appendMode bool) {
	t.Helper()
	flag := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if appendMode {
		flag = os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, flag, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if !bytes.HasSuffix(l, []byte("\n")) {
			l = append(append([]byte(nil), l...), '\n')
		}
		if _, err := f.Write(l); err != nil {
			t.Fatal(err)
		}
	}
}

type recorder struct{ recs []event.Record }

func (r *recorder) sink(recs []event.Record) { r.recs = append(r.recs, recs...) }

func (r *recorder) keys() []string {
	ks := make([]string, 0, len(r.recs))
	for _, rec := range r.recs {
		ks = append(ks, rec.Obs.Key)
	}
	return ks
}

func (r *recorder) reset() { r.recs = nil }

func sortedEq(got, want []string) bool {
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if len(g) != len(w) {
		return false
	}
	for i := range g {
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

func adapters(dir string) []adapter.Adapter {
	return []adapter.Adapter{claudecode.New([]claudecode.Dir{{Path: dir}})}
}

func TestCollectorStreams(t *testing.T) {
	dir, mainPath, _ := fixture(t)
	lines := fixtureLines(t, mainPath)
	writeLines(t, mainPath, lines[:4], false)

	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour})
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	if got := rec.keys(); !sortedEq(got, []string{"tool:toolu_1"}) {
		t.Fatalf("after lines 1-4: %q", got)
	}

	rec.reset()
	writeLines(t, mainPath, lines[4:], true)
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	want := []string{"gen:msg_1", "gen:msg_2", "gen:msg_3", "tool:toolu_2", "turn:p1"}
	if got := rec.keys(); !sortedEq(got, want) {
		t.Fatalf("after rest: %q, want %q", got, want)
	}
}

func TestPokeIgnoresUnmatched(t *testing.T) {
	dir, _, _ := fixture(t)
	other := filepath.Join(dir, "notes.txt")
	writeLines(t, other, [][]byte{[]byte("hello")}, false)
	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour})
	if err := c.Poke(other); err != nil {
		t.Fatal(err)
	}
	if len(rec.recs) != 0 {
		t.Fatalf("unexpected records %q", rec.keys())
	}
}

func TestFinalFlush(t *testing.T) {
	dir, mainPath, _ := fixture(t)
	lines := fixtureLines(t, mainPath)
	writeLines(t, mainPath, lines[:3], false)

	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour, Now: func() time.Time { return now }})
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	if len(rec.recs) != 0 {
		t.Fatalf("before idle: %q", rec.keys())
	}

	// Idle well past the old 1h idle flush but below FinalFlush: nothing.
	now = now.Add(23 * time.Hour)
	c.Tick()
	if len(rec.recs) != 0 {
		t.Fatalf("flushed before FinalFlush: %q", rec.keys())
	}

	now = now.Add(time.Hour)
	c.Tick()
	m := map[string]event.Record{}
	for _, r := range rec.recs {
		m[r.Obs.Key] = r
	}
	tool, ok := m["tool:toolu_1"]
	if !ok {
		t.Fatalf("missing tool:toolu_1 in %q", rec.keys())
	}
	if tool.Obs.Level != "WARNING" {
		t.Errorf("tool:toolu_1 should be marked incomplete, level %q", tool.Obs.Level)
	}
	if _, ok := m["turn:p1"]; !ok {
		t.Fatalf("missing turn:p1 in %q", rec.keys())
	}

	// A second idle Tick must not re-emit anything.
	rec.reset()
	now = now.Add(48 * time.Hour)
	c.Tick()
	if len(rec.recs) != 0 {
		t.Fatalf("re-emitted after flush: %q", rec.keys())
	}
}

// TestLongPauseMidTurn pins R10: a pause over an hour inside a turn (e.g. a
// permission prompt) must not cut the turn short.
func TestLongPauseMidTurn(t *testing.T) {
	dir, mainPath, _ := fixture(t)
	lines := fixtureLines(t, mainPath)
	writeLines(t, mainPath, lines[:3], false)

	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour, Now: func() time.Time { return now }})
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 61; i++ {
		now = now.Add(time.Minute)
		c.Tick()
	}
	if len(rec.recs) != 0 {
		t.Fatalf("emitted during pause: %q", rec.keys())
	}
	writeLines(t, mainPath, lines[3:], true)
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	want := []string{"gen:msg_1", "gen:msg_2", "gen:msg_3", "tool:toolu_1", "tool:toolu_2", "turn:p1"}
	if got := rec.keys(); !sortedEq(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, r := range rec.recs {
		if r.TraceKey != "p1" || r.Obs.Kind != event.KindTurn && r.Obs.ParentKey != "turn:p1" {
			t.Errorf("%s: trace %q parent %q", r.Obs.Key, r.TraceKey, r.Obs.ParentKey)
		}
		switch r.Obs.Key {
		case "tool:toolu_1":
			if r.Obs.Level != "" {
				t.Errorf("tool:toolu_1 level %q, want normal", r.Obs.Level)
			}
		case "turn:p1":
			if end := time.Date(2026, 11, 11, 10, 0, 9, 500e6, time.UTC); !r.Obs.End.Equal(end) {
				t.Errorf("turn end %v, want %v", r.Obs.End, end)
			}
		}
	}
}

func TestFlushFileFreshParserKeepsOffset(t *testing.T) {
	dir, mainPath, _ := fixture(t)
	lines := fixtureLines(t, mainPath)
	writeLines(t, mainPath, lines[:4], false)
	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour})
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	c.FlushFile(mainPath)
	rec.reset()

	writeLines(t, mainPath, lines[4:], true)
	if err := c.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	for _, r := range rec.recs {
		if r.Obs.Key == "tool:toolu_1" || r.Obs.Key == "gen:msg_1" {
			t.Errorf("re-read already consumed line: %s", r.Obs.Key)
		}
	}
}

func TestReplayNoDuplicates(t *testing.T) {
	dir, mainPath, subPath := fixture(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	added := 0
	var sinkErr error
	sink := func(recs []event.Record) {
		items, err := langfuse.Encode(recs, "test")
		if err != nil {
			sinkErr = err
			return
		}
		n, err := st.Enqueue(items)
		if err != nil {
			sinkErr = err
			return
		}
		added += n
	}

	a := New(adapters(dir), sink, Options{FinalFlush: 24 * time.Hour})
	for _, p := range []string{mainPath, subPath} {
		if err := a.ImportFile(p, true); err != nil {
			t.Fatal(err)
		}
	}
	if sinkErr != nil {
		t.Fatal(sinkErr)
	}
	if added == 0 {
		t.Fatal("first pass enqueued nothing")
	}
	queued, err := st.Next(1000)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(queued))
	for _, it := range queued {
		ids = append(ids, it.SpanID)
	}
	if err := st.Ack(ids); err != nil {
		t.Fatal(err)
	}

	added = 0
	b := New(adapters(dir), sink, Options{FinalFlush: 24 * time.Hour})
	for _, p := range []string{mainPath, subPath} {
		if err := b.ImportFile(p, true); err != nil {
			t.Fatal(err)
		}
	}
	if sinkErr != nil {
		t.Fatal(sinkErr)
	}
	if added != 0 {
		t.Fatalf("replay added %d spans, want 0", added)
	}
}

func TestFlushSession(t *testing.T) {
	dir, mainPath, subPath := fixture(t)
	rec := &recorder{}
	c := New(adapters(dir), rec.sink, Options{FinalFlush: 24 * time.Hour})
	for _, p := range []string{mainPath, subPath} {
		if err := c.Poke(p); err != nil {
			t.Fatal(err)
		}
	}
	c.FlushSession("claude-code", "s1")
	found := false
	for _, k := range rec.keys() {
		if k == "agent:aa1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("agent:aa1 not emitted: %q", rec.keys())
	}
	rec.reset()
	c.FlushSession("claude-code", "s1")
	if len(rec.recs) != 0 {
		t.Fatalf("second FlushSession re-emitted %q", rec.keys())
	}
}

// TestRestartMidTurn pins Review Focus 3 for a daemon restart in the middle
// of a turn: the replay adds nothing already exported, and the turn still
// completes once the rest of it is written.
func TestRestartMidTurn(t *testing.T) {
	dir, mainPath, _ := fixture(t)
	lines := fixtureLines(t, mainPath)
	writeLines(t, mainPath, lines[:4], false)

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// sink enqueues each record on its own and records the keys actually added.
	var added []string
	var sinkErr error
	sink := func(recs []event.Record) {
		for _, r := range recs {
			items, err := langfuse.Encode([]event.Record{r}, "test")
			if err != nil {
				sinkErr = err
				return
			}
			n, err := st.Enqueue(items)
			if err != nil {
				sinkErr = err
				return
			}
			if n > 0 {
				added = append(added, r.Obs.Key)
			}
		}
	}
	ackAll := func() {
		t.Helper()
		queued, err := st.Next(1000)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(queued))
		for _, it := range queued {
			ids = append(ids, it.SpanID)
		}
		if err := st.Ack(ids); err != nil {
			t.Fatal(err)
		}
	}

	a := New(adapters(dir), sink, Options{FinalFlush: 24 * time.Hour})
	if err := a.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	if sinkErr != nil {
		t.Fatal(sinkErr)
	}
	if !sortedEq(added, []string{"tool:toolu_1"}) {
		t.Fatalf("collector A added %q", added)
	}
	ackAll()

	// Restart: a fresh collector replays the file from offset 0.
	added = nil
	b := New(adapters(dir), sink, Options{FinalFlush: 24 * time.Hour})
	if err := b.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	if sinkErr != nil {
		t.Fatal(sinkErr)
	}
	if len(added) != 0 {
		t.Fatalf("replay of lines 1-4 added %q, want nothing", added)
	}

	writeLines(t, mainPath, lines[4:], true)
	if err := b.Poke(mainPath); err != nil {
		t.Fatal(err)
	}
	if sinkErr != nil {
		t.Fatal(sinkErr)
	}
	want := []string{"gen:msg_1", "gen:msg_2", "gen:msg_3", "tool:toolu_2", "turn:p1"}
	if !sortedEq(added, want) {
		t.Fatalf("after rest of turn added %q, want %q", added, want)
	}
}
