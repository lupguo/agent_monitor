// Package importer uploads historical coding-agent sessions (`agent-monitor import`).
package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/agents"
	"github.com/lupguo/agent_monitor/internal/collector"
	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/event"
	"github.com/lupguo/agent_monitor/internal/ipc"
	"github.com/lupguo/agent_monitor/internal/pipeline"
	"github.com/lupguo/agent_monitor/internal/repo"
	"github.com/lupguo/agent_monitor/internal/sender"
	"github.com/lupguo/agent_monitor/internal/sink/langfuse"
	"github.com/lupguo/agent_monitor/internal/statedir"
	"github.com/lupguo/agent_monitor/internal/store"
)

const (
	progressEvery = 500
	pingTimeout   = 300 * time.Millisecond
)

// Options are the flags of `agent-monitor import`.
type Options struct {
	ConfigDirs []string  // overrides the configured Claude Code config dirs when non-empty
	Since      time.Time // file mtime lower bound; zero means all files
	Repo       string    // keep only records of this repo name
	Session    string    // keep only records of this session id
	DryRun     bool
	Force      bool
}

// Run parses the historical transcripts and enqueues their spans. Without a
// running daemon it also uploads them; otherwise it hands the spool to the daemon.
func Run(ctx context.Context, w io.Writer, cfg *config.Config, opt Options) error {
	if len(opt.ConfigDirs) > 0 {
		c := *cfg
		c.Agents.ClaudeCode.ConfigDirs = cfg.Agents.ClaudeCode.ResolveDirs(opt.ConfigDirs)
		cfg = &c
	}
	if !opt.DryRun && (cfg.Langfuse.PublicKey == "" || cfg.Langfuse.SecretKey == "") {
		return errors.New("langfuse public_key and secret_key must be set (config or LANGFUSE_PUBLIC_KEY/LANGFUSE_SECRET_KEY)")
	}
	adapters := agents.Enabled(cfg)
	if len(adapters) == 0 {
		return errors.New("no agents enabled in config")
	}
	pipe, err := pipeline.New(cfg, repo.NewResolver().Name, repo.UserID(cfg.UserID))
	if err != nil {
		return fmt.Errorf("pipeline: %w", err)
	}

	var recs []event.Record
	coll := collector.New(adapters, func(rs []event.Record) {
		for _, r := range pipe.Process(rs) {
			if opt.Repo != "" && r.Repo != opt.Repo {
				continue
			}
			if opt.Session != "" && r.Session.SessionID != opt.Session {
				continue
			}
			recs = append(recs, r)
		}
	}, collector.Options{})
	var roots []string
	for _, a := range adapters {
		roots = append(roots, a.Roots()...)
	}
	match := func(p string) bool {
		for _, a := range adapters {
			if a.Match(p) {
				return true
			}
		}
		return false
	}
	files := collector.Scan(roots, opt.Since, match)
	for _, p := range files {
		if err := coll.ImportFile(p, finished(p, cfg.Daemon.IdleFlush)); err != nil {
			fmt.Fprintf(os.Stderr, "agent-monitor: skipping %s: %v\n", p, err)
		}
	}

	if opt.DryRun {
		printDryRun(w, len(files), recs)
		return nil
	}
	if len(recs) == 0 {
		fmt.Fprintf(w, "scanned %d files; nothing to import\n", len(files))
		return nil
	}
	items, err := langfuse.Encode(recs, cfg.Langfuse.Environment)
	if err != nil {
		return fmt.Errorf("encode spans: %w", err)
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	if opt.Force {
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.SpanID
		}
		if err := st.Forget(ids); err != nil {
			return fmt.Errorf("forget exported spans: %w", err)
		}
		fmt.Fprintln(w, "warning: --force re-exports spans already in Langfuse; it may show duplicates")
	}
	n, err := st.Enqueue(items)
	if err != nil {
		return fmt.Errorf("enqueue spans: %w", err)
	}
	fmt.Fprintf(w, "scanned %d files; %d spans, %d new\n", len(files), len(items), n)

	if ipc.Ping(cfg.SocketPath(), pingTimeout) {
		return handOffToDaemon(w, cfg, n)
	}
	// No daemon: be the single sender by holding the daemon's state-dir lock.
	unlock, err := statedir.Lock(cfg.StateDir)
	if errors.Is(err, statedir.ErrLocked) {
		return handOffToDaemon(w, cfg, n) // a daemon started meanwhile
	}
	if err != nil {
		return err
	}
	defer unlock()
	snd := &sender.Sender{
		Store:     st,
		Exporter:  langfuse.NewClient(cfg.Langfuse.Host, cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey, cfg.Export.Timeout),
		BatchSize: cfg.Export.BatchSize,
	}
	return drainWithProgress(ctx, w, st, snd)
}

// finished reports whether path has not been written to for idle, so its
// session is over and its open tools and turn may be flushed. A live file
// is only fed: the daemon completes it from the transcript later.
func finished(path string, idle time.Duration) bool {
	if idle <= 0 {
		return true
	}
	st, err := os.Stat(path)
	return err == nil && time.Since(st.ModTime()) >= idle
}

func handOffToDaemon(w io.Writer, cfg *config.Config, n int) error {
	// Best effort: a daemon that is still starting drains on its own timer.
	_ = ipc.Send(cfg.SocketPath(), adapter.Signal{Event: "drain"}, time.Second)
	fmt.Fprintf(w, "queued %d spans; daemon will upload\n", n)
	return nil
}

func drainWithProgress(ctx context.Context, w io.Writer, st *store.Store, snd *sender.Sender) error {
	sent, lastReported := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		stats, err := st.Stats()
		if err != nil {
			return err
		}
		if stats.Queued == 0 {
			break
		}
		n, err := snd.DrainOnce(ctx)
		sent += n
		if sent/progressEvery > lastReported/progressEvery {
			fmt.Fprintf(w, "uploaded %d spans, %d remaining\n", sent, stats.Queued-n)
			lastReported = sent
		}
		if err != nil {
			fmt.Fprintf(w, "uploaded %d spans before failing; the rest stay spooled\n", sent)
			return fmt.Errorf("upload: %w", err)
		}
	}
	fmt.Fprintf(w, "uploaded %d spans\n", sent)
	return nil
}

func printDryRun(w io.Writer, files int, recs []event.Record) {
	type counts struct {
		repo               string
		turns, gens, tools int
	}
	var order []string
	per := map[string]*counts{}
	var tot counts
	for _, r := range recs {
		c := per[r.Session.SessionID]
		if c == nil {
			c = &counts{repo: r.Repo}
			per[r.Session.SessionID] = c
			order = append(order, r.Session.SessionID)
		}
		switch r.Obs.Kind {
		case event.KindTurn:
			c.turns++
			tot.turns++
		case event.KindGeneration:
			c.gens++
			tot.gens++
		case event.KindTool:
			c.tools++
			tot.tools++
		}
	}
	fmt.Fprintf(w, "scanned %d files (dry run; nothing enqueued)\n", files)
	for _, id := range order {
		c := per[id]
		fmt.Fprintf(w, "session %s repo %s turns %d generations %d tools %d\n", id, c.repo, c.turns, c.gens, c.tools)
	}
	fmt.Fprintf(w, "total: sessions %d spans %d turns %d generations %d tools %d\n",
		len(order), len(recs), tot.turns, tot.gens, tot.tools)
}
