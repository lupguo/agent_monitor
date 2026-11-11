// Package ipc carries hook signals to the daemon over a unix socket. Each
// connection carries one JSON-encoded Signal line answered by "ok\n".
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

// ErrRunning reports that another server already answers on the socket.
var ErrRunning = errors.New("ipc: daemon already running")

const (
	pingEvent   = "ping"
	maxLine     = 1 << 20
	connTimeout = 2 * time.Second
)

// Send delivers sig and waits for the server's acknowledgement, all within
// timeout.
func Send(socket string, sig adapter.Signal, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	conn, err := net.DialTimeout("unix", socket, timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	b, err := json.Marshal(sig)
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return err
	}
	resp, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err
	}
	if resp != "ok\n" {
		return fmt.Errorf("ipc: unexpected reply %q", resp)
	}
	return nil
}

// Ping reports whether a server answers on socket.
func Ping(socket string, timeout time.Duration) bool {
	return Send(socket, adapter.Signal{Event: pingEvent}, timeout) == nil
}

// Serve listens on socket and calls handle for every received signal except
// pings, until ctx is done. A socket file nobody answers on is treated as
// stale and replaced; a live one yields ErrRunning. handle may be called
// from several goroutines at once; the sender's acknowledgement waits for it.
func Serve(ctx context.Context, socket string, handle func(adapter.Signal)) error {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(socket); err == nil {
		if Ping(socket, 200*time.Millisecond) {
			return ErrRunning
		}
		if err := os.Remove(socket); err != nil {
			return fmt.Errorf("ipc: remove stale socket: %w", err)
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	_ = os.Chmod(socket, 0o600)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-stop:
		}
		l.Close() // also unlinks the socket file
	}()
	defer func() {
		close(stop)
		wg.Wait()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveConn(conn, handle)
		}()
	}
}

func serveConn(conn net.Conn, handle func(adapter.Signal)) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(connTimeout))
	r := bufio.NewReaderSize(conn, 4096)
	line, err := readLine(r)
	if err != nil {
		return
	}
	var sig adapter.Signal
	if err := json.Unmarshal(line, &sig); err != nil {
		return
	}
	if sig.Event != pingEvent {
		handle(sig)
	}
	_, _ = conn.Write([]byte("ok\n"))
}

// readLine reads one '\n'-terminated line of at most maxLine bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxLine {
			return nil, errors.New("ipc: line too long")
		}
		if err == nil {
			return buf, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}
