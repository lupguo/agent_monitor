// Package agents builds the adapters enabled in the config.
package agents

import (
	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/adapter/antigravity"
	"github.com/lupguo/agent_monitor/internal/adapter/claudecode"
	"github.com/lupguo/agent_monitor/internal/adapter/grok"
	"github.com/lupguo/agent_monitor/internal/config"
)

// Enabled returns the adapters enabled in cfg.
func Enabled(cfg *config.Config) []adapter.Adapter {
	var out []adapter.Adapter
	if cfg.Agents.ClaudeCode.Enabled {
		out = append(out, claudecode.New(ClaudeDirs(cfg.Agents.ClaudeCode.ConfigDirs)))
	}
	if ag := cfg.Agents.Antigravity; ag.Enabled {
		out = append(out, antigravity.New(ag.DataDir, antigravity.LoadWorkspaces(cfg.WorkspacesPath())))
	}
	if g := cfg.Agents.Grok; g.Enabled {
		out = append(out, grok.New(g.DataDir))
	}
	return out
}

// ClaudeDirs converts configured dirs into the Claude Code adapter's form.
func ClaudeDirs(dirs []config.ConfigDir) []claudecode.Dir {
	out := make([]claudecode.Dir, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, claudecode.Dir{Path: d.Dir, Client: d.Client})
	}
	return out
}
