package collector

import (
	"fmt"
	"sort"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/event"
)

// Sink receives records produced by parsers.
type Sink func([]event.Record)

// Options configures a Collector.
type Options struct {
	// FinalFlush flushes a file's parser (closing open tools as incomplete and
	// the open turn) once no new line has arrived for this long. It must be
	// far longer than any pause inside a turn, e.g. a permission prompt left
	// unanswered for hours. Zero or negative disables it.
	FinalFlush time.Duration
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
}

// fileState is the parser of one transcript file. A flushed parser is
// discarded; the next Poke that delivers lines creates a fresh one.
type fileState struct {
	adapter    adapter.Adapter
	parser     adapter.Parser
	lastActive time.Time // last Poke that delivered at least one line
}

// Collector tails transcript files and feeds their lines to adapter parsers.
// It is NOT goroutine-safe: a single loop must own it.
type Collector struct {
	adapters []adapter.Adapter
	sink     Sink
	opt      Options
	tail     *Tailer
	files    map[string]*fileState
}

// New returns a Collector dispatching paths to the first matching adapter.
func New(adapters []adapter.Adapter, sink Sink, opt Options) *Collector {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Collector{
		adapters: adapters,
		sink:     sink,
		opt:      opt,
		tail:     NewTailer(),
		files:    make(map[string]*fileState),
	}
}

func (c *Collector) adapterFor(path string) adapter.Adapter {
	for _, a := range c.adapters {
		if a.Match(path) {
			return a
		}
	}
	return nil
}

func (c *Collector) emit(recs []event.Record) {
	if len(recs) > 0 {
		c.sink(recs)
	}
}

// Poke reads the new complete lines of path and feeds them to its parser.
// Paths no adapter matches are ignored.
func (c *Collector) Poke(path string) error {
	a := c.adapterFor(path)
	if a == nil {
		return nil
	}
	lines, err := c.tail.Read(path)
	if err != nil {
		return fmt.Errorf("collector: read %s: %w", path, err)
	}
	if len(lines) == 0 {
		return nil
	}
	st := c.files[path]
	if st == nil || st.parser == nil {
		p, err := a.NewParser(path)
		if err != nil {
			return fmt.Errorf("collector: parser for %s: %w", path, err)
		}
		st = &fileState{adapter: a, parser: p}
		c.files[path] = st
	}
	now := c.opt.Now()
	st.lastActive = now
	var recs []event.Record
	for _, l := range lines {
		recs = append(recs, st.parser.Feed(l, now)...)
	}
	c.emit(recs)
	return nil
}

// FlushFile flushes and discards the parser of path, keeping its tail offset.
func (c *Collector) FlushFile(path string) {
	st := c.files[path]
	if st == nil {
		return
	}
	delete(c.files, path)
	c.emit(st.parser.Flush())
}

// FlushSession flushes every open file of the given agent session.
func (c *Collector) FlushSession(agent, sessionID string) {
	for _, path := range c.openPaths() {
		st := c.files[path]
		if st.adapter.Name() == agent && st.adapter.SessionOf(path) == sessionID {
			c.FlushFile(path)
		}
	}
}

// Tick runs parser.Tick for every open file and flushes files idle for at
// least FinalFlush.
func (c *Collector) Tick() {
	now := c.opt.Now()
	for _, path := range c.openPaths() {
		st := c.files[path]
		c.emit(st.parser.Tick(now))
		if c.opt.FinalFlush > 0 && now.Sub(st.lastActive) >= c.opt.FinalFlush {
			c.FlushFile(path)
		}
	}
}

// ImportFile reads path from the start with a fresh parser and, when flush
// is set, flushes it. Callers must not flush a file that may still be
// written to: the flush would export open tools as incomplete and close the
// turn early, and the ledger keeps those first versions.
func (c *Collector) ImportFile(path string, flush bool) error {
	c.tail.Forget(path)
	delete(c.files, path) // discard without flushing: lines are re-read below
	if err := c.Poke(path); err != nil {
		return err
	}
	if flush {
		c.FlushFile(path)
		return nil
	}
	if st := c.files[path]; st != nil {
		if r, ok := st.parser.(adapter.Releaser); ok {
			c.emit(r.Release())
		}
	}
	delete(c.files, path)
	return nil
}

// openPaths returns the paths with a live parser in sorted order.
func (c *Collector) openPaths() []string {
	paths := make([]string, 0, len(c.files))
	for p := range c.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}
