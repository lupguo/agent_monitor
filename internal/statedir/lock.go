// Package statedir guards the agent-monitor state directory.
package statedir

import (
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
	f, err := os.OpenFile(filepath.Join(stateDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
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
