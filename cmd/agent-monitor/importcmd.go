package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/importer"
)

// importOptions are the flags of `agent-monitor import`.
type importOptions = importer.Options

// runImport parses the historical transcripts and enqueues (and maybe uploads) their spans.
func runImport(ctx context.Context, w io.Writer, cfg *config.Config, opt importOptions) error {
	return importer.Run(ctx, w, cfg, opt)
}

type stringList []string

func (l *stringList) String() string     { return fmt.Sprint([]string(*l)) }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func importMain(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultPath(), "config file")
	var dirs stringList
	fs.Var(&dirs, "config-dir", "Claude Code config dir (repeatable; default: from config)")
	since := fs.String("since", "", "only files modified on/after this local date (YYYY-MM-DD)")
	opt := importOptions{}
	fs.StringVar(&opt.Repo, "repo", "", "only this repo name")
	fs.StringVar(&opt.Session, "session", "", "only this session id")
	fs.BoolVar(&opt.DryRun, "dry-run", false, "print counts, enqueue nothing")
	fs.BoolVar(&opt.Force, "force", false, "re-export spans already exported (may duplicate in Langfuse)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "agent-monitor: unexpected arguments %q\n", fs.Args())
		return 2
	}
	opt.ConfigDirs = dirs
	if *since != "" {
		t, err := time.ParseInLocation("2006-01-02", *since, time.Local)
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent-monitor: --since must be YYYY-MM-DD: %v\n", err)
			return 2
		}
		opt.Since = t
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	if err := runImport(context.Background(), os.Stdout, cfg, opt); err != nil {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	return 0
}
