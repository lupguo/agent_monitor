package ipc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

// tempSocket returns a socket path short enough for macOS (< 104 bytes).
func tempSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "am")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

func waitPing(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !Ping(sock, 100*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("server never answered ping")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startServe(t *testing.T, sock string, handle func(adapter.Signal)) (cancel func(), done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	go func() { ch <- Serve(ctx, sock, handle) }()
	waitPing(t, sock)
	return cancel, ch
}

func TestServeSendRoundTrip(t *testing.T) {
	sock := tempSocket(t)
	got := make(chan adapter.Signal, 4)
	cancel, done := startServe(t, sock, func(s adapter.Signal) { got <- s })

	want := adapter.Signal{Agent: "claude-code", Event: "SessionStart", SessionID: "s1",
		TranscriptPath: "/x/projects/p/s1.jsonl", Cwd: "/tmp/repo"}
	if err := Send(sock, want, time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != want {
			t.Fatalf("got %+v, want %+v", s, want)
		}
	case <-time.After(time.Second):
		t.Fatal("handler not called")
	}
	if !Ping(sock, time.Second) {
		t.Fatal("ping false while serving")
	}
	select {
	case s := <-got:
		t.Fatalf("ping reached handler: %+v", s)
	default:
	}

	if err := Serve(context.Background(), sock, func(adapter.Signal) {}); !errors.Is(err, ErrRunning) {
		t.Fatalf("second Serve: %v, want ErrRunning", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve after cancel: %v", err)
	}
	if Ping(sock, 100*time.Millisecond) {
		t.Fatal("ping true after cancel")
	}

	// Leave a stale socket file behind (as after a crash) and serve again.
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}
	cancel2, done2 := startServe(t, sock, func(s adapter.Signal) { got <- s })
	if err := Send(sock, want, time.Second); err != nil {
		t.Fatal(err)
	}
	<-got
	cancel2()
	if err := <-done2; err != nil {
		t.Fatal(err)
	}
}

func TestSendNoServer(t *testing.T) {
	sock := tempSocket(t)
	start := time.Now()
	if err := Send(sock, adapter.Signal{Event: "x"}, 150*time.Millisecond); err == nil {
		t.Fatal("want error")
	}
	if Ping(sock, 150*time.Millisecond) {
		t.Fatal("ping true without server")
	}
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}
