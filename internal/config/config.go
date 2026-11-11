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

type ClaudeCode struct {
	Enabled    bool     `yaml:"enabled"`
	ConfigDirs []string `yaml:"config_dirs"`
}

type Truncate struct {
	Prompt     int `yaml:"prompt"`
	Assistant  int `yaml:"assistant"`
	Thinking   int `yaml:"thinking"`
	ToolInput  int `yaml:"tool_input"`
	ToolOutput int `yaml:"tool_output"`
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

type Config struct {
	Langfuse Langfuse `yaml:"langfuse"`
	UserID   string   `yaml:"user_id"`
	Agents   struct {
		ClaudeCode ClaudeCode `yaml:"claude_code"`
	} `yaml:"agents"`
	Truncate Truncate `yaml:"truncate"`
	Redact   Redact   `yaml:"redact"`
	Exclude  Exclude  `yaml:"exclude"`
	Export   Export   `yaml:"export"`
	Daemon   Daemon   `yaml:"daemon"`
	StateDir string   `yaml:"state_dir"`
	LogLevel string   `yaml:"log_level"`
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

func defaults() *Config {
	c := &Config{}
	c.Langfuse = Langfuse{Host: "http://localhost:3000", Environment: "dev"}
	c.Agents.ClaudeCode = ClaudeCode{Enabled: true, ConfigDirs: []string{"~/.claude"}}
	c.Truncate = Truncate{Prompt: 4000, Assistant: 4000, Thinking: 2000, ToolInput: 2000, ToolOutput: 2000}
	c.Redact.Enabled = true
	c.Export = Export{BatchSize: 100, FlushInterval: time.Second, Timeout: 10 * time.Second, MaxSpool: 100000}
	c.Daemon = Daemon{IdleFlush: time.Hour, StartupLookback: 24 * time.Hour, RescanInterval: 10 * time.Second}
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
	c.StateDir = expand(c.StateDir)
	for i, d := range c.Agents.ClaudeCode.ConfigDirs {
		c.Agents.ClaudeCode.ConfigDirs[i] = expand(d)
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
