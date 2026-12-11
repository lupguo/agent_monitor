package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

// testConfig returns defaults with a short temp state dir (unix socket paths
// must stay < 104 bytes on macOS).
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	dir, err := os.MkdirTemp("", "am")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg, err := config.Load(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = dir
	cfg.Agents.ClaudeCode.ConfigDirs = []config.ConfigDir{{Dir: filepath.Join(dir, "claude"), Client: "claude"}}
	cfg.Agents.Antigravity.DataDir = filepath.Join(dir, "agy")
	cfg.Agents.Grok.DataDir = filepath.Join(dir, "grok")
	return cfg
}

func hookJSON(event string) string {
	return `{"session_id":"s1","transcript_path":"/tmp/c/projects/-tmp-repo/s1.jsonl","cwd":"/tmp/repo","hook_event_name":"` + event + `"}`
}

func TestHookNoDaemon(t *testing.T) {
	cfg := testConfig(t)
	var spawned atomic.Int32
	spawn := func() error { spawned.Add(1); return nil }

	start := time.Now()
	runHook(strings.NewReader(hookJSON("SessionStart")), cfg, "claude-code", spawn)
	if d := time.Since(start); d >= 300*time.Millisecond {
		t.Fatalf("runHook took %v", d)
	}
	if n := spawned.Load(); n != 1 {
		t.Fatalf("spawn called %d times, want 1", n)
	}

	spawned.Store(0)
	runHook(strings.NewReader(hookJSON("PostToolUse")), cfg, "claude-code", spawn)
	if n := spawned.Load(); n != 0 {
		t.Fatalf("PostToolUse spawned %d times", n)
	}
}

func TestHookBadInputIsSilent(t *testing.T) {
	cfg := testConfig(t)
	spawn := func() error { panic("boom") }
	// Garbage, an unknown agent, and a panicking spawn must all return quietly.
	runHook(strings.NewReader("not json"), cfg, "claude-code", spawn)
	runHook(strings.NewReader(hookJSON("SessionStart")), cfg, "nope", spawn)
	runHook(strings.NewReader(hookJSON("SessionStart")), cfg, "claude-code", spawn)
	runHook(strings.NewReader(hookJSON("SessionStart")), nil, "claude-code", spawn)
}

// blockingReader never returns, like a terminal stdin nobody closes.
type blockingReader struct{}

func (blockingReader) Read([]byte) (int, error) { select {} }

func TestHookStdinDeadline(t *testing.T) {
	cfg := testConfig(t)
	start := time.Now()
	runHook(blockingReader{}, cfg, "claude-code", func() error { return nil })
	if d := time.Since(start); d >= 300*time.Millisecond {
		t.Fatalf("runHook took %v with blocked stdin", d)
	}
}

func TestHookDelivers(t *testing.T) {
	cfg := testConfig(t)
	got := make(chan adapter.Signal, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ipc.Serve(ctx, cfg.SocketPath(), func(s adapter.Signal) { got <- s }) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for !ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("server not up")
		}
		time.Sleep(5 * time.Millisecond)
	}

	spawned := false
	runHook(strings.NewReader(hookJSON("UserPromptSubmit")), cfg, "claude-code", func() error { spawned = true; return nil })
	select {
	case s := <-got:
		if s.SessionID != "s1" || s.TranscriptPath != "/tmp/c/projects/-tmp-repo/s1.jsonl" || s.Event != "UserPromptSubmit" {
			t.Fatalf("got %+v", s)
		}
	case <-time.After(time.Second):
		t.Fatal("signal not delivered")
	}
	if spawned {
		t.Fatal("spawned although daemon is running")
	}
}

func TestHookAck(t *testing.T) {
	var b strings.Builder
	writeHookAck(&b, "antigravity")
	if b.String() != "{}\n" {
		t.Fatalf("antigravity ack %q", b.String())
	}
	b.Reset()
	writeHookAck(&b, "claude-code")
	if b.Len() != 0 {
		t.Fatalf("claude-code ack %q", b.String())
	}
	for args, want := range map[string]string{
		"--agent antigravity --config x": "antigravity",
		"--config x -agent=antigravity":  "antigravity",
		"--config x":                     "",
		"--agent":                        "",
	} {
		if got := hookAgentArg(strings.Fields(args)); got != want {
			t.Errorf("hookAgentArg(%q)=%q want %q", args, got, want)
		}
	}
}

func TestHookAntigravityDelivers(t *testing.T) {
	cfg := testConfig(t)
	got := make(chan adapter.Signal, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ipc.Serve(ctx, cfg.SocketPath(), func(s adapter.Signal) { got <- s }) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for !ipc.Ping(cfg.SocketPath(), 100*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("server not up")
		}
		time.Sleep(5 * time.Millisecond)
	}
	in := `{"conversationId":"c1","cwd":"/w","hookEventName":"PostInvocation","transcriptPath":"/b/c1/.system_generated/logs/transcript_full.jsonl","workspacePaths":["/w"]}`
	runHook(strings.NewReader(in), cfg, "antigravity", func() error { return nil })
	select {
	case s := <-got:
		if s.Agent != "antigravity" || s.SessionID != "c1" || s.Cwd != "/w" || s.Event != "PostInvocation" {
			t.Fatalf("got %+v", s)
		}
	case <-time.After(time.Second):
		t.Fatal("signal not delivered")
	}
}
