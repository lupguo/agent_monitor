// Package statedir guards the agent-monitor state directory.
package statedir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrLocked reports that another process (a daemon) holds the state dir.
var ErrLocked = errors.New("daemon already running")

// Lock takes an exclusive lock on <stateDir>/daemon.lock so that two senders
// (e.g. launchd plus a hook spawn, or a daemon plus an import) never drain the
// same spool. The returned func releases it.
func Lock(stateDir string) (func(), error) {
	f, err := openLock(stateDir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock state dir: %w", err)
	}
	return func() { f.Close() }, nil
}

// LockWait is Lock, but blocks until the lock is free instead of failing
// with ErrLocked. If ctx ends first it returns ctx.Err(); a lock acquired
// after that is released at once.
func LockWait(ctx context.Context, stateDir string) (func(), error) {
	f, err := openLock(stateDir)
	if err != nil {
		return nil, err
	}
	got := make(chan error, 1)
	go func() {
		var err error
		for {
			if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); !errors.Is(err, syscall.EINTR) {
				break
			}
		}
		got <- err
	}()
	select {
	case err := <-got:
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock state dir: %w", err)
		}
		return func() { f.Close() }, nil
	case <-ctx.Done():
		go func() {
			<-got
			f.Close()
		}()
		return nil, ctx.Err()
	}
}

func openLock(stateDir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(stateDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
}
