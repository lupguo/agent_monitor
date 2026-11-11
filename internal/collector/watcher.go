package collector

import (
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher reports transcript paths that may have new data. fsnotify is not
// recursive, so every directory under the roots is watched individually and
// directories created later are added as they appear. A periodic rescan
// catches anything the notifications missed, including roots created after
// the watcher started.
type Watcher struct {
	fsw    *fsnotify.Watcher
	match  func(string) bool
	rescan time.Duration
	events chan string
	done   chan struct{}
	wg     sync.WaitGroup

	mu      sync.Mutex
	roots   []string
	watched map[string]bool
}

// NewWatcher watches roots recursively and rescans them every rescan interval
// (no rescan when rescan <= 0). Roots that do not exist yet are retried on
// each rescan.
func NewWatcher(roots []string, rescan time.Duration, match func(string) bool) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{
		fsw:     fsw,
		match:   match,
		rescan:  rescan,
		events:  make(chan string, 256),
		done:    make(chan struct{}),
		watched: make(map[string]bool),
	}
	for _, r := range roots {
		if err := w.Add(r); err != nil {
			fsw.Close()
			return nil, err
		}
	}
	w.wg.Add(1)
	go w.loop()
	return w, nil
}

// Add watches another root. A root that does not exist yet is retried on
// rescan.
func (w *Watcher) Add(root string) error {
	w.mu.Lock()
	w.roots = append(w.roots, root)
	w.mu.Unlock()
	_, err := w.addTree(root)
	return err
}

// Events delivers matching paths on Write/Create and on rescan. It is closed
// by Close.
func (w *Watcher) Events() <-chan string { return w.events }

// Close stops watching and closes Events.
func (w *Watcher) Close() error {
	select {
	case <-w.done:
		return nil
	default:
	}
	close(w.done)
	err := w.fsw.Close()
	w.wg.Wait()
	close(w.events)
	return err
}

// addTree watches dir and every directory below it, returning the
// directories newly added. A missing dir is not an error.
func (w *Watcher) addTree(dir string) ([]string, error) {
	var added []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if p == dir {
				return err
			}
			return fs.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		w.mu.Lock()
		known := w.watched[p]
		w.mu.Unlock()
		if known {
			return nil
		}
		if err := w.fsw.Add(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return err
		}
		w.mu.Lock()
		w.watched[p] = true
		w.mu.Unlock()
		added = append(added, p)
		return nil
	})
	return added, err
}

func (w *Watcher) emit(path string) bool {
	select {
	case w.events <- path:
		return true
	case <-w.done:
		return false
	}
}

// emitTree emits every matching file under dir regardless of mtime: files
// may already exist in a directory by the time it is watched.
func (w *Watcher) emitTree(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !w.match(p) {
			return nil
		}
		if !w.emit(p) {
			return fs.SkipAll
		}
		return nil
	})
}

func (w *Watcher) loop() {
	defer w.wg.Done()
	var tick <-chan time.Time
	if w.rescan > 0 {
		t := time.NewTicker(w.rescan)
		defer t.Stop()
		tick = t.C
	}
	lastScan := time.Now()
	for {
		select {
		case <-w.done:
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.handle(ev)
		case _, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			// Missed notifications are recovered by the next rescan.
		case <-tick:
			start := time.Now()
			w.mu.Lock()
			roots := append([]string(nil), w.roots...)
			w.mu.Unlock()
			for _, r := range roots {
				_, _ = w.addTree(r)
			}
			for _, p := range Scan(roots, lastScan, w.match) {
				if !w.emit(p) {
					return
				}
			}
			lastScan = start
		}
	}
}

func (w *Watcher) handle(ev fsnotify.Event) {
	switch {
	case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
		w.mu.Lock()
		delete(w.watched, ev.Name)
		w.mu.Unlock()
	case ev.Has(fsnotify.Create):
		if added, _ := w.addTree(ev.Name); len(added) > 0 {
			w.emitTree(ev.Name)
			return
		}
		if w.match(ev.Name) {
			w.emit(ev.Name)
		}
	case ev.Has(fsnotify.Write):
		if w.match(ev.Name) {
			w.emit(ev.Name)
		}
	}
}
