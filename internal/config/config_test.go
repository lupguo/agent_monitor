package config

import (
	"os"
	"path/filepath"
	"reflect"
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
	want := []ConfigDir{{Dir: filepath.Join(home, ".claude"), Client: "claude"}}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
	}
}

func TestLoadConfigDirsWithClient(t *testing.T) {
	home, _ := os.UserHomeDir()
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {dir: ~/.claude, client: claude}\n      - dir: ~/.tclaude\n        client: tclaude\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigDir{
		{Dir: filepath.Join(home, ".claude"), Client: "claude"},
		{Dir: filepath.Join(home, ".tclaude"), Client: "tclaude"},
	}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
	}
}

func TestLoadConfigDirWithoutClientDoesNotInheritDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {dir: /x/.tclaude}\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigDir{{Dir: "/x/.tclaude"}}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
	}
}

func TestLoadConfigDirMissingDirFails(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {client: tclaude}\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("want error for config_dirs entry without dir")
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
	// legacy plain-string form: dirs without a client name
	want := []ConfigDir{{Dir: filepath.Join(home, ".claude")}, {Dir: filepath.Join(home, ".tclaude")}}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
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

func TestResolveDirsKeepsConfiguredClient(t *testing.T) {
	cc := ClaudeCode{ConfigDirs: []ConfigDir{{Dir: "/h/.claude", Client: "claude"}, {Dir: "/h/.tclaude", Client: "tclaude"}}}
	got := cc.ResolveDirs([]string{"/h/.tclaude/", "/h/other"})
	want := []ConfigDir{{Dir: "/h/.tclaude", Client: "tclaude"}, {Dir: "/h/other"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveDirs = %+v, want %+v", got, want)
	}
}

func TestMissingClients(t *testing.T) {
	cc := ClaudeCode{ConfigDirs: []ConfigDir{{Dir: "/h/.claude", Client: "claude"}, {Dir: "/h/.legacy"}}}
	if got := cc.MissingClients(); !reflect.DeepEqual(got, []string{"/h/.legacy"}) {
		t.Fatalf("MissingClients = %v", got)
	}
}
