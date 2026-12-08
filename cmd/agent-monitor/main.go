// Command agent-monitor streams coding-agent transcripts to Langfuse.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/lupguo/agent_monitor/internal/config"
)

// version is overridden at build time with -ldflags "-X main.version=…".
var version = "0.1.0-dev"

const usage = `usage: agent-monitor <command> [flags]

commands:
  daemon [--config P] [--wait-lock]
                                   run the daemon in the foreground; with
                                   --wait-lock wait for a running one to exit
  daemon install|uninstall|stop    manage the launchd agent
  hook --agent claude-code|antigravity [--config P]
                                   forward a hook event (reads stdin)
  import [--config P] [--config-dir D]... [--since YYYY-MM-DD] [--repo NAME]
         [--session ID] [--dry-run] [--force]
                                   upload historical sessions
  plugin install|uninstall|status antigravity [--config P] [--agy PATH]
                                   manage the agy (Antigravity CLI) hook plugin
  status [--config P]              show daemon and spool status
  notify test [--config P]         send a test message via sapaude-msgs
  version                          print the version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "hook":
		hookMain(args)
	case "daemon":
		os.Exit(daemonMain(args))
	case "import":
		os.Exit(importMain(args))
	case "plugin":
		os.Exit(pluginMain(args, os.Stdout, os.Stderr))
	case "status":
		os.Exit(statusMain(args))
	case "notify":
		os.Exit(notifyMain(args, os.Stdout, os.Stderr))
	case "version", "--version", "-v":
		fmt.Println("agent-monitor", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
}

// hookMain always exits 0 and writes nothing but the agent's expected
// reply (see writeHookAck), whatever happens.
func hookMain(args []string) {
	defer func() {
		_ = recover()
		writeHookAck(os.Stdout, hookAgentArg(args))
		os.Exit(0)
	}()
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agent := fs.String("agent", "", "")
	configPath := fs.String("config", config.DefaultPath(), "")
	if fs.Parse(args) != nil {
		return
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return
	}
	runHook(os.Stdin, cfg, *agent, spawnDaemon(*configPath))
}

// loadConfig parses --config plus any flags extra registers, then loads it.
func loadConfig(name string, args []string, extra ...func(*flag.FlagSet)) (*config.Config, string, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultPath(), "config file")
	for _, f := range extra {
		f(fs)
	}
	if err := fs.Parse(args); err != nil {
		return nil, "", nil, err
	}
	cfg, err := config.Load(*configPath)
	return cfg, *configPath, fs.Args(), err
}

func daemonMain(args []string) int {
	var sub string
	if len(args) > 0 && (args[0] == "install" || args[0] == "uninstall" || args[0] == "stop") {
		sub, args = args[0], args[1:]
	}
	var waitLock bool
	cfg, configPath, rest, err := loadConfig("daemon", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&waitLock, "wait-lock", false, "wait for a running daemon to exit instead of exiting (launchd)")
	})
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	if len(rest) > 0 {
		fmt.Fprintf(os.Stderr, "agent-monitor: unexpected arguments %q\n", rest)
		return 2
	}
	switch sub {
	case "install":
		err = daemonInstall(configPath, cfg.StateDir, cfg.SocketPath())
	case "uninstall":
		err = daemonUninstall(cfg.SocketPath())
	case "stop":
		err = daemonStop(cfg.SocketPath())
	default:
		err = daemonForeground(cfg, waitLock)
	}
	if errors.Is(err, errAlreadyRunning) {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	return 0
}

func daemonForeground(cfg *config.Config, waitLock bool) error {
	log, closeLog, err := newLogger(cfg.LogPath(), cfg.LogLevel)
	if err != nil {
		return err
	}
	defer closeLog()
	raiseFileLimit(log)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	err = runDaemon(ctx, cfg, log, waitLock)
	switch {
	case errors.Is(err, errAlreadyRunning):
		log.Info("another daemon is running; exiting")
	case err != nil:
		log.Error("daemon failed", "err", err)
	default:
		log.Info("daemon stopped")
	}
	return err
}

func statusMain(args []string) int {
	cfg, configPath, _, err := loadConfig("status", args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	if err := writeStatus(os.Stdout, cfg, configPath); err != nil {
		fmt.Fprintln(os.Stderr, "agent-monitor:", err)
		return 1
	}
	return 0
}
