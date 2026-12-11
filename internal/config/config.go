// Package config loads agent-monitor configuration from YAML with defaults.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Langfuse struct {
	Host        string `yaml:"host"`
	PublicKey   string `yaml:"public_key"`
	SecretKey   string `yaml:"secret_key"`
	Environment string `yaml:"environment"`
}

// ConfigDir is one Claude Code config directory and the client name its
// sessions are tagged with (client:<name>), which tells forks sharing the
// claude-code transcript format apart.
type ConfigDir struct {
	Dir    string `yaml:"dir"`
	Client string `yaml:"client"`
}

// UnmarshalYAML also accepts the legacy plain-path form, which has no client.
func (d *ConfigDir) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*d = ConfigDir{}
		return n.Decode(&d.Dir)
	}
	type plain ConfigDir
	return n.Decode((*plain)(d))
}

type ClaudeCode struct {
	Enabled    bool        `yaml:"enabled"`
	ConfigDirs []ConfigDir `yaml:"config_dirs"`
}

// Antigravity configures the Antigravity CLI (agy) adapter. DataDir is the
// CLI's app data dir, holding brain/<conversationId>/… transcripts.
type Antigravity struct {
	Enabled bool   `yaml:"enabled"`
	DataDir string `yaml:"data_dir"`
}

// Grok configures the Grok CLI adapter. DataDir is the CLI's home directory,
// holding sessions/<encoded-cwd>/<session-id>/updates.jsonl.
type Grok struct {
	Enabled bool   `yaml:"enabled"`
	DataDir string `yaml:"data_dir"`
}

type Truncate struct {
	Prompt     int `yaml:"prompt"`
	Assistant  int `yaml:"assistant"`
	Thinking   int `yaml:"thinking"`
	ToolInput  int `yaml:"tool_input"`
	ToolOutput int `yaml:"tool_output"`
	// System and Tools default to 0 (unlimited): the system prompt and tool
	// definitions are reported in full unless the user lowers them.
	System int `yaml:"system"`
	Tools  int `yaml:"tools"`
}

type RedactRule struct {
	Name    string `yaml:"name"`
	Pattern string `yaml:"pattern"`
	Replace string `yaml:"replace"`
}

type Redact struct {
	Enabled        bool         `yaml:"enabled"`
	DisableBuiltin []string     `yaml:"disable_builtin"`
	Extra          []RedactRule `yaml:"extra"`
}

type Exclude struct {
	Repos []string `yaml:"repos"`
	Paths []string `yaml:"paths"`
}

type Export struct {
	BatchSize     int           `yaml:"batch_size"`
	FlushInterval time.Duration `yaml:"flush_interval"`
	Timeout       time.Duration `yaml:"timeout"`
	MaxSpool      int           `yaml:"max_spool"`
}

type Daemon struct {
	IdleFlush       time.Duration `yaml:"idle_flush"`
	StartupLookback time.Duration `yaml:"startup_lookback"`
	RescanInterval  time.Duration `yaml:"rescan_interval"`
}

// SapaudeMsgs configures push notifications to the local sapaude-msgs service.
type SapaudeMsgs struct {
	Enabled    bool          `yaml:"enabled"`
	URL        string        `yaml:"url"`
	Token      string        `yaml:"token"`
	ChannelID  string        `yaml:"channel_id"`
	MUID       int64         `yaml:"muid"`
	ReplySide  string        `yaml:"reply_side"`  // "head" or "tail"
	ReplyChars int           `yaml:"reply_chars"` // runes of the reply to keep
	Timeout    time.Duration `yaml:"timeout"`
}

// Missing lists the yaml names of required settings that are empty.
func (s SapaudeMsgs) Missing() []string {
	var out []string
	if s.URL == "" {
		out = append(out, "url")
	}
	if s.Token == "" {
		out = append(out, "token")
	}
	if s.ChannelID == "" {
		out = append(out, "channel_id")
	}
	if s.MUID == 0 {
		out = append(out, "muid")
	}
	return out
}

// Ready reports whether notifications are enabled and fully configured.
func (s SapaudeMsgs) Ready() bool { return s.Enabled && len(s.Missing()) == 0 }

type Config struct {
	Langfuse Langfuse `yaml:"langfuse"`
	UserID   string   `yaml:"user_id"`
	Agents   struct {
		ClaudeCode  ClaudeCode  `yaml:"claude_code"`
		Antigravity Antigravity `yaml:"antigravity"`
		Grok        Grok        `yaml:"grok"`
	} `yaml:"agents"`
	Truncate Truncate `yaml:"truncate"`
	Redact   Redact   `yaml:"redact"`
	Exclude  Exclude  `yaml:"exclude"`
	Export   Export   `yaml:"export"`
	Daemon   Daemon   `yaml:"daemon"`

	SapaudeMsgs SapaudeMsgs `yaml:"sapaude-msgs"`

	StateDir string `yaml:"state_dir"`
	LogLevel string `yaml:"log_level"`
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

// expand replaces a leading ~ with the user's home directory.
func expand(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// ResolveDirs turns ad-hoc dir paths (e.g. `import --config-dir`) into
// ConfigDirs, taking each client from the configured entry with the same path.
func (cc ClaudeCode) ResolveDirs(dirs []string) []ConfigDir {
	out := make([]ConfigDir, 0, len(dirs))
	for _, d := range dirs {
		cd := ConfigDir{Dir: filepath.Clean(expand(d))}
		for _, c := range cc.ConfigDirs {
			if filepath.Clean(c.Dir) == cd.Dir {
				cd.Client = c.Client
				break
			}
		}
		out = append(out, cd)
	}
	return out
}

// MissingClients lists configured Claude Code dirs that have no client name.
func (cc ClaudeCode) MissingClients() []string {
	var out []string
	for _, d := range cc.ConfigDirs {
		if d.Client == "" {
			out = append(out, d.Dir)
		}
	}
	return out
}

func defaults() *Config {
	c := &Config{}
	c.Langfuse = Langfuse{Host: "http://localhost:3000", Environment: "dev"}
	c.Agents.ClaudeCode = ClaudeCode{Enabled: true, ConfigDirs: []ConfigDir{{Dir: "~/.claude", Client: "claude"}}}
	c.Agents.Antigravity = Antigravity{Enabled: true, DataDir: "~/.gemini/antigravity-cli"}
	c.Agents.Grok = Grok{Enabled: true, DataDir: "~/.grok"}
	c.Truncate = Truncate{Prompt: 4000, Assistant: 4000, Thinking: 2000, ToolInput: 2000, ToolOutput: 2000}
	c.Redact.Enabled = true
	c.Export = Export{BatchSize: 100, FlushInterval: time.Second, Timeout: 10 * time.Second, MaxSpool: 100000}
	c.Daemon = Daemon{IdleFlush: time.Hour, StartupLookback: 24 * time.Hour, RescanInterval: 10 * time.Second}
	c.SapaudeMsgs = SapaudeMsgs{URL: "http://127.0.0.1:8089/api/v1/messages", ReplySide: "tail", ReplyChars: 100, Timeout: 5 * time.Second}
	c.StateDir = "~/.agent-monitor"
	c.LogLevel = "info"
	return c
}

// DefaultPath returns ~/.agent-monitor/config.yaml.
func DefaultPath() string {
	return filepath.Join(home(), ".agent-monitor", "config.yaml")
}

// Load reads path over built-in defaults. A missing file yields defaults.
func Load(path string) (*Config, error) {
	c := defaults()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err == nil {
		if err := yaml.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	switch c.SapaudeMsgs.ReplySide {
	case "":
		c.SapaudeMsgs.ReplySide = "tail"
	case "head", "tail":
	default:
		return nil, fmt.Errorf("config %s: sapaude-msgs.reply_side must be head or tail, got %q", path, c.SapaudeMsgs.ReplySide)
	}
	if c.SapaudeMsgs.ReplyChars <= 0 {
		c.SapaudeMsgs.ReplyChars = 100
	}
	if c.SapaudeMsgs.Timeout <= 0 {
		c.SapaudeMsgs.Timeout = 5 * time.Second
	}
	c.StateDir = expand(c.StateDir)
	c.Agents.Antigravity.DataDir = expand(c.Agents.Antigravity.DataDir)
	c.Agents.Grok.DataDir = expand(c.Agents.Grok.DataDir)
	for i, d := range c.Agents.ClaudeCode.ConfigDirs {
		if d.Dir == "" {
			return nil, fmt.Errorf("config %s: agents.claude_code.config_dirs[%d]: dir is required", path, i)
		}
		c.Agents.ClaudeCode.ConfigDirs[i].Dir = expand(d.Dir)
	}
	if v := os.Getenv("LANGFUSE_HOST"); v != "" {
		c.Langfuse.Host = v
	}
	if v := os.Getenv("LANGFUSE_PUBLIC_KEY"); v != "" {
		c.Langfuse.PublicKey = v
	}
	if v := os.Getenv("LANGFUSE_SECRET_KEY"); v != "" {
		c.Langfuse.SecretKey = v
	}
	return c, nil
}

func (c *Config) SocketPath() string { return filepath.Join(c.StateDir, "agent-monitor.sock") }
func (c *Config) DBPath() string     { return filepath.Join(c.StateDir, "state.db") }
func (c *Config) LogPath() string    { return filepath.Join(c.StateDir, "daemon.log") }

// WorkspacesPath is where the daemon records the working directory of each
// Antigravity conversation, learned from hook signals.
func (c *Config) WorkspacesPath() string {
	return filepath.Join(c.StateDir, "antigravity-workspaces.json")
}
