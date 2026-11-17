package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/lupguo/agent_monitor/internal/notify"
	"github.com/lupguo/agent_monitor/internal/repo"
)

const notifyUsage = "usage: agent-monitor notify test [--config P]\n"

// notifyMain implements `agent-monitor notify test`.
func notifyMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "test" {
		fmt.Fprint(stderr, notifyUsage)
		return 2
	}
	cfg, _, _, err := loadConfig("notify", args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "agent-monitor:", err)
		return 1
	}
	s := cfg.SapaudeMsgs
	if !s.Ready() {
		fmt.Fprintf(stderr, "agent-monitor: sapaude-msgs not ready (enabled=%t, missing=%s)\n", s.Enabled, fmt.Sprint(s.Missing()))
		return 1
	}
	cwd, _ := os.Getwd()
	content := notify.Format("🧪 测试通知", repo.NewResolver().Name(cwd), cwd, "agent-monitor notify test")
	ctx, cancel := context.WithTimeout(context.Background(), s.Timeout)
	defer cancel()
	status, body, err := notify.NewClient(s).Send(ctx, content)
	if err != nil {
		fmt.Fprintln(stderr, "agent-monitor:", err)
		return 1
	}
	fmt.Fprintf(stdout, "status: %d\n%s\n", status, body)
	return 0
}
