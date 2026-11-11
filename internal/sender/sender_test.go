package sender

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/lupguo/agent_monitor/internal/store"
)

type fakeExp struct {
	fails int
	err   error
	calls atomic.Int32
	got   int
}

func (f *fakeExp) Export(_ context.Context, sp []*tracepb.Span) error {
	c := int(f.calls.Add(1))
	if c <= f.fails {
		return f.err
	}
	f.got += len(sp)
	return nil
}

type permErr struct{}

func (permErr) Error() string   { return "perm" }
func (permErr) Permanent() bool { return true }

func setup(t *testing.T, ids ...string) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var items []store.Item
	for _, id := range ids {
		b, _ := proto.Marshal(&tracepb.Span{Name: id})
		items = append(items, store.Item{SpanID: id, Payload: b})
	}
	st.Enqueue(items)
	return st
}

func TestSenderRetryThenAck(t *testing.T) {
	st := setup(t, "a", "b", "c")
	ex := &fakeExp{fails: 2, err: errors.New("down")}
	s := &Sender{Store: st, Exporter: ex, BatchSize: 10}
	for i := 0; i < 2; i++ {
		if _, err := s.DrainOnce(context.Background()); err == nil {
			t.Fatal("want error")
		}
		if q, _ := st.Stats(); q.Queued != 3 {
			t.Fatalf("queued %d", q.Queued)
		}
	}
	n, err := s.DrainOnce(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if q, _ := st.Stats(); q != (store.Stats{Queued: 0, Exported: 3}) {
		t.Fatalf("%+v", q)
	}
}

func TestSenderPermanentDrops(t *testing.T) {
	st := setup(t, "a", "b")
	s := &Sender{Store: st, Exporter: &fakeExp{fails: 9, err: permErr{}}, BatchSize: 10}
	if _, err := s.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.Stats(); q != (store.Stats{}) {
		t.Fatalf("%+v", q)
	}
}

func TestSenderBadPayloadDropped(t *testing.T) {
	st := setup(t, "a")
	st.Enqueue([]store.Item{{SpanID: "bad", Payload: []byte{0xff, 0xff, 0xff}}})
	ex := &fakeExp{}
	s := &Sender{Store: st, Exporter: ex, BatchSize: 10}
	n, err := s.DrainOnce(context.Background())
	if err != nil || n != 1 || ex.got != 1 {
		t.Fatalf("n=%d err=%v got=%d", n, err, ex.got)
	}
	if q, _ := st.Stats(); q != (store.Stats{Exported: 1}) {
		t.Fatalf("%+v", q)
	}
}

func TestDrainAllAndRun(t *testing.T) {
	st := setup(t, "a", "b", "c")
	ex := &fakeExp{}
	s := &Sender{Store: st, Exporter: ex, BatchSize: 2}
	if err := s.DrainAll(context.Background()); err != nil || ex.got != 3 {
		t.Fatalf("err=%v got=%d", err, ex.got)
	}

	st2 := setup(t, "x", "y")
	ex2 := &fakeExp{fails: 1, err: errors.New("down")}
	s2 := &Sender{Store: st2, Exporter: ex2, BatchSize: 10, Interval: time.Millisecond,
		MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond, MaxSpool: 100}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s2.Run(ctx); close(done) }()
	s2.Kick()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if q, _ := st2.Stats(); q.Exported == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}
	if q, _ := st2.Stats(); q != (store.Stats{Exported: 2}) {
		t.Fatalf("%+v", q)
	}
}

type authErr struct{}

func (authErr) Error() string     { return "langfuse status 401" }
func (authErr) AuthFailure() bool { return true }

// levelRecorder is a slog handler recording the levels of logged records.
type levelRecorder struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (h *levelRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *levelRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.levels = append(h.levels, r.Level)
	h.mu.Unlock()
	return nil
}
func (h *levelRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *levelRecorder) WithGroup(string) slog.Handler      { return h }

// TestSenderAuthFailureKeepsSpool: rejected credentials are retried (the
// spool is kept until the keys are fixed) and logged at error level.
func TestSenderAuthFailureKeepsSpool(t *testing.T) {
	st := setup(t, "a", "b")
	h := &levelRecorder{}
	s := &Sender{Store: st, Exporter: &fakeExp{fails: 1 << 30, err: authErr{}}, BatchSize: 10,
		Log: slog.New(h), MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, Interval: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	if stats, _ := st.Stats(); stats.Queued != 2 {
		t.Fatalf("queued = %d, want 2 kept", stats.Queued)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	hasError := false
	for _, l := range h.levels {
		hasError = hasError || l == slog.LevelError
	}
	if !hasError {
		t.Fatalf("levels %v, want an error-level log", h.levels)
	}
}
