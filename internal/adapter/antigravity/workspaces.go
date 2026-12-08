package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Workspaces maps conversation ids to the working directory agy hooks
// reported, persisted as a JSON object so replays after a restart and
// imports know it too. A nil *Workspaces records nothing.
type Workspaces struct {
	mu   sync.Mutex
	path string // "" keeps the map in memory only
	m    map[string]string
}

// LoadWorkspaces reads path; a missing or unreadable file yields an empty map.
func LoadWorkspaces(path string) *Workspaces {
	w := &Workspaces{path: path, m: map[string]string{}}
	if path == "" {
		return w
	}
	if b, err := os.ReadFile(path); err == nil {
		var m map[string]string
		if json.Unmarshal(b, &m) == nil && m != nil {
			w.m = m
		}
	}
	return w
}

// Get returns the recorded working directory of cid, or "".
func (w *Workspaces) Get(cid string) string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.m[cid]
}

// Record stores cwd for cid and rewrites the file when the value changed.
func (w *Workspaces) Record(cid, cwd string) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m[cid] == cwd {
		return nil
	}
	w.m[cid] = cwd
	if w.path == "" {
		return nil
	}
	b, err := json.Marshal(w.m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(w.path), ".workspaces-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), w.path)
}
