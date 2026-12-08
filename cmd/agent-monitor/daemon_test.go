package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/adapter/antigravity"
	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
	"github.com/lupguo/agent_monitor/internal/statedir"
)

var discardLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// daemonConfig returns a test config with keys and an existing projects dir.
func daemonConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Langfuse.Host = "http://127.0.0.1:1" // nothing is exported in these tests
	cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = "pk", "sk"
	if err := os.MkdirAll(filepath.Join(cfg.Agents.ClaudeCode.ConfigDirs[0].Dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func waitUp(t *testing.T, socket string, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ipc.Ping(socket, 100*time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("daemon exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon not up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitDone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDaemon: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

// TestDaemonShutdownSignal pins R14: an IPC "shutdown" stops the daemon
// gracefully, as SIGTERM does.
func TestDaemonShutdownSignal(t *testing.T) {
	cfg := daemonConfig(t)
	done := make(chan error, 1)
	go func() { done <- runDaemon(context.Background(), cfg, discardLog, false) }()
	waitUp(t, cfg.SocketPath(), done)
	if err := ipc.Send(cfg.SocketPath(), adapter.Signal{Event: "shutdown"}, time.Second); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	if ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		t.Fatal("socket still answering after shutdown")
	}
}

// TestDaemonWaitLock pins R14: with waitLock the daemon waits for the
// state-dir lock instead of exiting, then runs normally.
func TestDaemonWaitLock(t *testing.T) {
	cfg := daemonConfig(t)
	unlock, err := statedir.Lock(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, discardLog, true) }()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("waiting daemon exited while the lock was held: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		t.Fatal("daemon serving while another holds the lock")
	}
	unlock()
	waitUp(t, cfg.SocketPath(), done)
	cancel()
	waitDone(t, done)
}

// TestDaemonWaitLockCancelled: a daemon still waiting for the lock stops on
// SIGTERM (ctx) instead of hanging.
func TestDaemonWaitLockCancelled(t *testing.T) {
	cfg := daemonConfig(t)
	unlock, err := statedir.Lock(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, discardLog, true) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("waiting daemon ignored cancellation")
	}
}

// fakeLangfuse records the names of the spans it receives.
type fakeLangfuse struct {
	mu    sync.Mutex
	names map[string]int
}

func (f *fakeLangfuse) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/public/otel/v1/traces" || r.Header.Get("Content-Type") != "application/x-protobuf" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b, _ := io.ReadAll(r.Body)
	var req collectorpb.ExportTraceServiceRequest
	if err := proto.Unmarshal(b, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	for _, rs := range req.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				f.names[s.Name]++
			}
		}
	}
	f.mu.Unlock()
}

func (f *fakeLangfuse) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.names[name] > 0
}

func TestDaemonExportsNewTranscript(t *testing.T) {
	fake := &fakeLangfuse{names: map[string]int{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	cfg := testConfig(t)
	cfg.Langfuse.Host = srv.URL
	cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = "pk", "sk"
	cfg.UserID = "tester"
	cfg.Export.FlushInterval = 100 * time.Millisecond
	claudeDir := cfg.Agents.ClaudeCode.ConfigDirs[0].Dir
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, discardLog, false) }()
	deadline := time.Now().Add(3 * time.Second)
	for !ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon not up: %v", <-done)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A second daemon on the same state dir refuses to start.
	if err := runDaemon(context.Background(), cfg, discardLog, false); err != errAlreadyRunning {
		t.Fatalf("second daemon: %v, want errAlreadyRunning", err)
	}

	// A transcript appearing in a new project dir is picked up by the watcher.
	src, err := os.ReadFile("../../internal/adapter/claudecode/testdata/projects/-tmp-repo/s1.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(claudeDir, "projects", "-tmp-repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(proj, "s1.jsonl")
	if err := os.WriteFile(transcript, src, 0o644); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for !(fake.has("turn") && fake.has("tool:Bash")) {
		if time.Now().After(deadline) {
			fake.mu.Lock()
			t.Fatalf("spans not exported in time; got %v", fake.names)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Signals are accepted while running.
	if err := ipc.Send(cfg.SocketPath(), adapter.Signal{Agent: "claude-code", Event: "SessionEnd",
		SessionID: "s1", TranscriptPath: transcript}, time.Second); err != nil {
		t.Fatal(err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDaemon: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		t.Fatal("socket still answering after stop")
	}
}

func TestDaemonRequiresKeys(t *testing.T) {
	cfg := testConfig(t)
	cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = "", ""
	if err := runDaemon(context.Background(), cfg, discardLog, false); err == nil {
		t.Fatal("want error without Langfuse keys")
	}
}

func TestWithin(t *testing.T) {
	cases := []struct {
		path, dir string
		want      bool
	}{
		{"/a/projects", "/a/projects", true},
		{"/a/projects/x", "/a/projects", true},
		{"/a/projectsx", "/a/projects", false},
		{"/b/projects", "/a/projects", false},
	}
	for _, c := range cases {
		if got := within(c.path, c.dir); got != c.want {
			t.Errorf("within(%q,%q)=%v", c.path, c.dir, got)
		}
	}
}

func TestDaemonNotifiesOnIdle(t *testing.T) {
	bodies := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies <- b.Content
	}))
	defer srv.Close()
	cfg := daemonConfig(t)
	cfg.SapaudeMsgs = config.SapaudeMsgs{Enabled: true, URL: srv.URL, Token: "t", ChannelID: "c", MUID: 1, ReplySide: "tail", ReplyChars: 100, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, discardLog, false) }()
	waitUp(t, cfg.SocketPath(), done)

	cwd := t.TempDir()
	stop := adapter.Signal{Agent: "claude-code", Event: "Stop", SessionID: "s1", Cwd: cwd, LastAssistantMessage: "done X"}
	if err := ipc.Send(cfg.SocketPath(), stop, time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-bodies:
		t.Fatalf("Stop must not notify, got %q", c)
	case <-time.After(300 * time.Millisecond):
	}
	idle := adapter.Signal{Agent: "claude-code", Event: "Notification", SessionID: "s1", Cwd: cwd, NotificationType: "idle_prompt"}
	if err := ipc.Send(cfg.SocketPath(), idle, time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-bodies:
		if !strings.HasPrefix(c, "✅ 等待你的输入 | ") || !strings.HasSuffix(c, "\ndone X") {
			t.Fatalf("content = %q", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no notification received")
	}
	cancel()
	waitDone(t, done)
}

func TestClampReplyChars(t *testing.T) {
	for in, want := range map[int]int{100: 100, 1900: 1900, 5000: 1900} {
		if got := clampReplyChars(in); got != want {
			t.Fatalf("clampReplyChars(%d)=%d want %d", in, got, want)
		}
	}
}

func TestDaemonExportsAntigravity(t *testing.T) {
	fake := &fakeLangfuse{names: map[string]int{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := testConfig(t)
	cfg.Langfuse.Host = srv.URL
	cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = "pk", "sk"
	cfg.Export.FlushInterval = 100 * time.Millisecond
	cfg.Agents.ClaudeCode.Enabled = false
	transcript := antigravity.TranscriptPath(cfg.Agents.Antigravity.DataDir, "c1")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, discardLog, false) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for !ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("daemon not up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	now := time.Now().UTC()
	ts := func(sec int) string { return now.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + ts(0) + `","content":"<USER_REQUEST>\nsay hi\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(1) + `","model":"gemini-x","input_tokens":10,"cache_read_tokens":0,"output_tokens":3,"tool_calls":[{"name":"run_command","args":{"CommandLine":"echo hi"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"` + ts(2) + `","content":"Command exited with code 0.\nhi"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts(3) + `","model":"gemini-x","input_tokens":5,"cache_read_tokens":10,"output_tokens":1,"content":"OK"}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	if err := ipc.Send(cfg.SocketPath(), adapter.Signal{Agent: "antigravity", Event: "Stop", SessionID: "c1",
		Cwd: cwd, TranscriptPath: transcript}, time.Second); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for !(fake.has("turn") && fake.has("tool:run_command") && fake.has("gemini-x")) {
		if time.Now().After(deadline) {
			fake.mu.Lock()
			t.Fatalf("spans not exported in time; got %v", fake.names)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := antigravity.LoadWorkspaces(cfg.WorkspacesPath()).Get("c1"); got != cwd {
		t.Fatalf("workspace recorded %q want %q", got, cwd)
	}
}
