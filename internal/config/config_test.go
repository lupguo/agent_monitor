package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	home, _ := os.UserHomeDir()
	c, err := Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if c.Truncate.Prompt != 4000 || c.Export.FlushInterval != time.Second || c.Daemon.IdleFlush != time.Hour {
		t.Fatalf("bad defaults: %+v", c)
	}
	if c.StateDir != filepath.Join(home, ".agent-monitor") {
		t.Fatalf("StateDir=%q", c.StateDir)
	}
}

func TestLoadOverridesAndExpands(t *testing.T) {
	home, _ := os.UserHomeDir()
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "state_dir: ~/x\nagents:\n  claude_code:\n    config_dirs: [~/.claude, ~/.tclaude]\ntruncate:\n  prompt: 10\nexport:\n  flush_interval: 250ms\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != filepath.Join(home, "x") {
		t.Fatalf("StateDir=%q", c.StateDir)
	}
	want := []string{filepath.Join(home, ".claude"), filepath.Join(home, ".tclaude")}
	got := c.Agents.ClaudeCode.ConfigDirs
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ConfigDirs=%v", got)
	}
	if c.Truncate.Prompt != 10 || c.Truncate.Assistant != 4000 {
		t.Fatalf("truncate=%+v", c.Truncate)
	}
	if c.Export.FlushInterval != 250*time.Millisecond {
		t.Fatalf("flush=%v", c.Export.FlushInterval)
	}
	if c.SocketPath() != filepath.Join(home, "x", "agent-monitor.sock") ||
		c.DBPath() != filepath.Join(home, "x", "state.db") ||
		c.LogPath() != filepath.Join(home, "x", "daemon.log") {
		t.Fatal("bad paths")
	}
}

func TestEnvOverridesKeys(t *testing.T) {
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-env")
	c, err := Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if c.Langfuse.SecretKey != "sk-env" {
		t.Fatalf("got %q", c.Langfuse.SecretKey)
	}
}
