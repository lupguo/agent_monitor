package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/agents"
	"github.com/lupguo/agent_monitor/internal/collector"
	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/event"
	"github.com/lupguo/agent_monitor/internal/ipc"
	"github.com/lupguo/agent_monitor/internal/notify"
	"github.com/lupguo/agent_monitor/internal/pipeline"
	"github.com/lupguo/agent_monitor/internal/repo"
	"github.com/lupguo/agent_monitor/internal/sender"
	"github.com/lupguo/agent_monitor/internal/sink/langfuse"
	"github.com/lupguo/agent_monitor/internal/statedir"
	"github.com/lupguo/agent_monitor/internal/store"
)

const (
	tickInterval  = 500 * time.Millisecond
	drainTimeout  = 5 * time.Second
	fileLimitWant = 65536
)

// shutdownEvent is the IPC event asking the daemon to stop gracefully; sent
// by `daemon stop|uninstall|install` to reach a hook-spawned daemon.
const shutdownEvent = "shutdown"

// errAlreadyRunning reports that another daemon holds the state dir.
var errAlreadyRunning = statedir.ErrLocked

// daemon is the running state of `agent-monitor daemon`. The run loop is the
// only goroutine touching coll and watcher roots.
type daemon struct {
	cfg      *config.Config
	log      *slog.Logger
	adapters []adapter.Adapter
	coll     *collector.Collector
	watcher  *collector.Watcher
	snd      *sender.Sender
	roots    []string
	notif    *notify.Notifier // nil when sapaude-msgs is off
}

func (d *daemon) match(path string) bool {
	for _, a := range d.adapters {
		if a.Match(path) {
			return true
		}
	}
	return false
}

// runDaemon runs the daemon until ctx is done or an IPC "shutdown" arrives,
// then drains the spool for at most drainTimeout. Open turns are not flushed
// on shutdown: they are rebuilt by replaying the files on the next start.
// Another daemon holding the state dir yields errAlreadyRunning, unless
// waitLock is set (launchd): then it waits for that daemon to exit.
func runDaemon(ctx context.Context, cfg *config.Config, log *slog.Logger, waitLock bool) error {
	if cfg.Langfuse.PublicKey == "" || cfg.Langfuse.SecretKey == "" {
		return errors.New("langfuse public_key and secret_key must be set (config or LANGFUSE_PUBLIC_KEY/LANGFUSE_SECRET_KEY)")
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	lock := statedir.Lock
	if waitLock {
		lock = func(dir string) (func(), error) { return statedir.LockWait(ctx, dir) }
	}
	unlock, err := lock(cfg.StateDir)
	if errors.Is(err, context.Canceled) {
		return nil // stopped while waiting for the lock
	}
	if err != nil {
		return err
	}
	defer unlock()

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	names := repo.NewResolver()
	pipe, err := pipeline.New(cfg, names.Name, repo.UserID(cfg.UserID))
	if err != nil {
		return fmt.Errorf("pipeline: %w", err)
	}

	for _, dir := range cfg.Agents.ClaudeCode.MissingClients() {
		log.Warn("claude_code config dir has no client name; its traces get no client: tag", "dir", dir,
			"fix", "use config_dirs: [{dir: <path>, client: <name>}]")
	}
	d := &daemon{cfg: cfg, log: log, adapters: agents.Enabled(cfg)}
	if m := cfg.SapaudeMsgs; m.Enabled && !m.Ready() {
		log.Warn("sapaude-msgs enabled but incomplete; notifications off", "missing", m.Missing())
	} else if m.Ready() {
		client := notify.NewClient(m)
		d.notif = &notify.Notifier{
			ReplySide:  m.ReplySide,
			ReplyChars: clampReplyChars(m.ReplyChars),
			Names:      names.Name,
			Excluded:   pipe.Excluded,
			Redact:     pipe.Redact,
			Send: func(content string) {
				go func() {
					nctx, cancel := context.WithTimeout(context.Background(), m.Timeout)
					defer cancel()
					if _, _, err := client.Send(nctx, content); err != nil {
						log.Warn("notify failed", "err", err)
						return
					}
					log.Debug("notify sent")
				}()
			},
		}
	}
	d.snd = &sender.Sender{
		Store:     st,
		Exporter:  langfuse.NewClient(cfg.Langfuse.Host, cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey, cfg.Export.Timeout),
		BatchSize: cfg.Export.BatchSize,
		MaxSpool:  cfg.Export.MaxSpool,
		Interval:  cfg.Export.FlushInterval,
		Log:       log,
	}
	sink := func(recs []event.Record) {
		recs = pipe.Process(recs)
		if len(recs) == 0 {
			return
		}
		items, err := langfuse.Encode(recs, cfg.Langfuse.Environment)
		if err != nil {
			log.Error("encode spans", "err", err)
			return
		}
		n, err := st.Enqueue(items)
		if err != nil {
			log.Error("enqueue spans", "err", err)
			return
		}
		if n > 0 {
			log.Debug("enqueued spans", "added", n, "records", len(recs))
			d.snd.Kick()
		}
	}
	d.coll = collector.New(d.adapters, sink, collector.Options{FinalFlush: cfg.Daemon.StartupLookback})
	for _, a := range d.adapters {
		d.roots = append(d.roots, a.Roots()...)
	}
	// Watch before the startup scan so writes in between are not missed.
	d.watcher, err = collector.NewWatcher(d.roots, cfg.Daemon.RescanInterval, d.match)
	if err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	defer d.watcher.Close()

	signals := make(chan adapter.Signal, 64)
	serveCtx, stopServe := context.WithCancel(ctx)
	defer stopServe()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- ipc.Serve(serveCtx, cfg.SocketPath(), func(s adapter.Signal) {
			select {
			case signals <- s:
			case <-serveCtx.Done():
			}
		})
	}()

	sendCtx, stopSend := context.WithCancel(context.Background())
	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		d.snd.Run(sendCtx)
	}()
	defer func() {
		stopSend()
		<-sendDone
		dctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		if err := d.snd.DrainAll(dctx); err != nil {
			log.Warn("shutdown drain incomplete", "err", err)
		}
	}()

	log.Info("daemon started", "version", version, "roots", d.roots, "socket", cfg.SocketPath())
	since := time.Now().Add(-cfg.Daemon.StartupLookback)
	for _, p := range collector.Scan(d.roots, since, d.match) {
		d.poke(p)
	}

	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info("daemon stopping")
			stopServe()
			<-serveErr
			return nil
		case err := <-serveErr:
			if ctx.Err() != nil {
				// ctx was cancelled and the server (on a derived ctx) won the race.
				log.Info("daemon stopping")
				return nil
			}
			if errors.Is(err, ipc.ErrRunning) {
				return errAlreadyRunning
			}
			return fmt.Errorf("ipc: %w", err)
		case p, ok := <-d.watcher.Events():
			if !ok {
				return errors.New("watcher closed")
			}
			d.poke(p)
		case s := <-signals:
			if s.Event == shutdownEvent {
				log.Info("daemon stopping", "reason", "shutdown request")
				stopServe()
				<-serveErr
				return nil
			}
			d.handleSignal(s)
		case <-tick.C:
			d.coll.Tick()
		}
	}
}

func (d *daemon) poke(path string) {
	if err := d.coll.Poke(path); err != nil {
		d.log.Warn("poke failed", "path", path, "err", err)
	}
}

func (d *daemon) handleSignal(s adapter.Signal) {
	d.log.Debug("signal", "agent", s.Agent, "event", s.Event, "session", s.SessionID)
	if s.Event == "drain" {
		d.snd.Kick()
		return
	}
	// Notifications cover Claude Code only: its event names and reply text.
	if d.notif != nil && s.Agent == "claude-code" {
		d.notif.Handle(s)
	}
	for _, a := range d.adapters {
		if o, ok := a.(adapter.SignalObserver); ok && a.Name() == s.Agent {
			o.ObserveSignal(s)
		}
	}
	if s.Event == "SessionStart" && s.TranscriptPath != "" && s.Agent == "claude-code" {
		d.ensureWatched(s.TranscriptPath)
	}
	if s.TranscriptPath != "" {
		d.poke(s.TranscriptPath)
	}
	if s.AgentTranscriptPath != "" {
		d.poke(s.AgentTranscriptPath)
		d.coll.FlushFile(s.AgentTranscriptPath)
	}
	if s.Event == "SessionEnd" {
		d.coll.FlushSession(s.Agent, s.SessionID)
	}
}

// ensureWatched adds the projects root of transcript (…/projects/<slug>/<sid>.jsonl)
// to the watcher unless an existing root already covers it.
func (d *daemon) ensureWatched(transcript string) {
	root := filepath.Dir(filepath.Dir(filepath.Clean(transcript)))
	if filepath.Base(root) != "projects" {
		return
	}
	for _, r := range d.roots {
		if within(root, r) {
			return
		}
	}
	if err := d.watcher.Add(root); err != nil {
		d.log.Warn("watch new root failed", "root", root, "err", err)
		return
	}
	d.roots = append(d.roots, root)
	d.log.Info("watching new root", "root", root)
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// raiseFileLimit lifts the soft RLIMIT_NOFILE to min(hard, 65536): on macOS
// every watched file and directory costs a kqueue descriptor, and launchd's
// default soft limit is 256.
func raiseFileLimit(log *slog.Logger) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		log.Warn("getrlimit NOFILE failed", "err", err)
		return
	}
	want := uint64(fileLimitWant)
	if lim.Max < want {
		want = lim.Max
	}
	if lim.Cur >= want {
		log.Info("file limit", "soft", lim.Cur, "hard", lim.Max)
		return
	}
	old := lim.Cur
	lim.Cur = want
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		log.Warn("raise file limit failed", "soft", old, "want", want, "hard", lim.Max, "err", err)
		return
	}
	log.Info("raised file limit", "from", old, "to", want, "hard", lim.Max)
}

// newLogger returns a slog logger appending to path at the given level.
func newLogger(path, level string) (*slog.Logger, func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: lv})), func() { f.Close() }, nil
}

// clampReplyChars caps reply_chars at adapter.MaxReplyRunes-100. The hook
// keeps MaxReplyRunes runes from each end of a long reply before redaction; a
// secret straddling the cut could lose part of itself and evade redaction, so
// the excerpt must never reach within 100 runes of the cut.
func clampReplyChars(n int) int {
	return min(n, adapter.MaxReplyRunes-100)
}
