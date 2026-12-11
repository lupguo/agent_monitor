package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/adapter/antigravity"
	"github.com/lupguo/agent_monitor/internal/adapter/claudecode"
	"github.com/lupguo/agent_monitor/internal/adapter/grok"
	"github.com/lupguo/agent_monitor/internal/agents"
	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

const (
	hookStdinMax      = 1 << 20
	hookStdinDeadline = 100 * time.Millisecond
	hookSendTimeout   = 150 * time.Millisecond
)

// hookAdapter returns the adapter that parses hook input for agent, or nil.
func hookAdapter(cfg *config.Config, agent string) adapter.Adapter {
	switch agent {
	case "claude-code":
		return claudecode.New(agents.ClaudeDirs(cfg.Agents.ClaudeCode.ConfigDirs))
	case antigravity.AgentName:
		return antigravity.New(cfg.Agents.Antigravity.DataDir, nil)
	case grok.AgentName:
		return grok.New(cfg.Agents.Grok.DataDir)
	}
	return nil
}

// writeHookAck writes the reply agent expects on stdout. Antigravity reads
// every hook's stdout as JSON and must get an empty object: a missing
// "decision" would deny tool calls. Claude Code gets nothing.
func writeHookAck(w io.Writer, agent string) {
	if agent == antigravity.AgentName {
		_, _ = io.WriteString(w, "{}\n")
	}
}

// hookAgentArg returns the value of --agent/-agent in args without parsing
// the other flags, so the reply is right even when flag parsing fails.
func hookAgentArg(args []string) string {
	for i, a := range args {
		for _, p := range []string{"--agent", "-agent"} {
			if a == p && i+1 < len(args) {
				return args[i+1]
			}
			if v, ok := strings.CutPrefix(a, p+"="); ok {
				return v
			}
		}
	}
	return ""
}

// runHook forwards one hook invocation to the daemon. If the daemon does not
// answer a SessionStart, spawn is called to start it. It never fails, never
// panics and never writes output: the agent must not notice it.
func runHook(stdin io.Reader, cfg *config.Config, agent string, spawn func() error) {
	defer func() { _ = recover() }()
	if cfg == nil {
		return
	}
	a := hookAdapter(cfg, agent)
	if a == nil {
		return
	}
	in, ok := readWithDeadline(stdin, hookStdinMax, hookStdinDeadline)
	if !ok {
		return
	}
	sig, err := a.ParseHook(in)
	if err != nil {
		return
	}
	if err := ipc.Send(cfg.SocketPath(), sig, hookSendTimeout); err != nil && sig.Event == "SessionStart" {
		_ = spawn()
	}
}

// readWithDeadline reads r to EOF (at most max bytes) unless that takes
// longer than d. A reader still blocked at the deadline is abandoned.
func readWithDeadline(r io.Reader, max int64, d time.Duration) ([]byte, bool) {
	ch := make(chan []byte, 1)
	go func() {
		defer func() { _ = recover() }()
		b, _ := io.ReadAll(io.LimitReader(r, max))
		ch <- b
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case b := <-ch:
		return b, true
	case <-t.C:
		return nil, false
	}
}

// spawnDaemon starts `<this binary> daemon --config configPath` detached in
// its own session with stdio on /dev/null, without waiting for it.
func spawnDaemon(configPath string) func() error {
	return func() error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(exe, "daemon", "--config", configPath)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		// nil Stdin/Stdout/Stderr connect to the null device.
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
}
