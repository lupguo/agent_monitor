package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

func TestRenderPlist(t *testing.T) {
	b, err := renderPlist("/opt/a&b/agent-monitor", "/Users/x/.agent-monitor/config.yaml", "/Users/x/.agent-monitor")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"<key>Label</key>\n\t<string>com.lupguo.agent-monitor</string>",
		"<string>/opt/a&amp;b/agent-monitor</string>\n\t\t<string>daemon</string>\n\t\t<string>--wait-lock</string>\n\t\t<string>--config</string>\n\t\t<string>/Users/x/.agent-monitor/config.yaml</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
		"<key>StandardOutPath</key>\n\t<string>/Users/x/.agent-monitor/launchd.log</string>",
		"<key>StandardErrorPath</key>\n\t<string>/Users/x/.agent-monitor/launchd.log</string>",
		"<key>SoftResourceLimits</key>\n\t<dict>\n\t\t<key>NumberOfFiles</key>\n\t\t<integer>65536</integer>",
		"<key>HardResourceLimits</key>\n\t<dict>\n\t\t<key>NumberOfFiles</key>\n\t\t<integer>65536</integer>",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing %q:\n%s", want, s)
		}
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		p := filepath.Join(t.TempDir(), "x.plist")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(plutil, "-lint", p).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint: %v: %s", err, out)
		}
	}
}

// TestStopSendsShutdown pins R14: stop and uninstall also reach a daemon
// that launchd does not manage (one spawned by the hook).
func TestStopSendsShutdown(t *testing.T) {
	launchctlCalls := 0
	old := launchctl
	launchctl = func(args ...string) error { launchctlCalls++; return nil }
	defer func() { launchctl = old }()
	t.Setenv("HOME", t.TempDir()) // uninstall removes the plist under HOME
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = devnull // uninstall prints the removed path
	defer func() { os.Stdout = stdout; devnull.Close() }()

	cfg := testConfig(t)
	var mu sync.Mutex
	var events []string
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- ipc.Serve(ctx, cfg.SocketPath(), func(s adapter.Signal) {
			mu.Lock()
			events = append(events, s.Event)
			mu.Unlock()
		})
	}()
	defer func() { cancel(); <-served }()
	for deadline := time.Now().Add(2 * time.Second); !ipc.Ping(cfg.SocketPath(), 100*time.Millisecond); {
		if time.Now().After(deadline) {
			t.Fatal("test server not up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := daemonStop(cfg.SocketPath()); err != nil {
		t.Fatal(err)
	}
	if err := daemonUninstall(cfg.SocketPath()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0] != "shutdown" || events[1] != "shutdown" {
		t.Fatalf("events = %q, want two shutdowns", events)
	}
	if launchctlCalls != 2 {
		t.Fatalf("launchctl calls = %d, want 2", launchctlCalls)
	}
}
