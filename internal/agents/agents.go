// Package agents builds the adapters enabled in the config.
package agents

import (
	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/adapter/claudecode"
	"github.com/lupguo/agent_monitor/internal/config"
)

// Enabled returns the adapters enabled in cfg.
func Enabled(cfg *config.Config) []adapter.Adapter {
	var out []adapter.Adapter
	if cfg.Agents.ClaudeCode.Enabled {
		out = append(out, claudecode.New(cfg.Agents.ClaudeCode.ConfigDirs))
	}
	return out
}
