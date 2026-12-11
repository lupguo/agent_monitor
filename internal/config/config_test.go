package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	wantMsgs := SapaudeMsgs{URL: "http://127.0.0.1:8089/api/v1/messages", ReplySide: "tail", ReplyChars: 100, Timeout: 5 * time.Second}
	if c.SapaudeMsgs != wantMsgs {
		t.Fatalf("SapaudeMsgs=%+v", c.SapaudeMsgs)
	}
	wantAgy := Antigravity{Enabled: true, DataDir: filepath.Join(home, ".gemini", "antigravity-cli")}
	if c.Agents.Antigravity != wantAgy {
		t.Fatalf("Antigravity=%+v", c.Agents.Antigravity)
	}
	if c.WorkspacesPath() != filepath.Join(home, ".agent-monitor", "antigravity-workspaces.json") {
		t.Fatalf("WorkspacesPath=%q", c.WorkspacesPath())
	}
}

func TestLoadAntigravity(t *testing.T) {
	home, _ := os.UserHomeDir()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("agents: {antigravity: {enabled: false, data_dir: ~/x}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Antigravity{Enabled: false, DataDir: filepath.Join(home, "x")}); c.Agents.Antigravity != want {
		t.Fatalf("Antigravity=%+v", c.Agents.Antigravity)
	}
}

func TestLoadConfigDirsWithClient(t *testing.T) {
	home, _ := os.UserHomeDir()
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {dir: ~/.claude, client: claude}\n      - dir: ~/.claude-work\n        client: claude-work\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigDir{
		{Dir: filepath.Join(home, ".claude"), Client: "claude"},
		{Dir: filepath.Join(home, ".claude-work"), Client: "claude-work"},
	}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
	}
}

func TestLoadConfigDirWithoutClientDoesNotInheritDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {dir: /x/.claude-work}\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigDir{{Dir: "/x/.claude-work"}}
	if got := c.Agents.ClaudeCode.ConfigDirs; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigDirs=%+v", got)
	}
}

func TestLoadConfigDirMissingDirFails(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "agents:\n  claude_code:\n    config_dirs:\n      - {client: claude-work}\n"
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
	y := "state_dir: ~/x\nagents:\n  claude_code:\n    config_dirs: [~/.claude, ~/.claude-work]\ntruncate:\n  prompt: 10\nexport:\n  flush_interval: 250ms\n"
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
	want := []ConfigDir{{Dir: filepath.Join(home, ".claude")}, {Dir: filepath.Join(home, ".claude-work")}}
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
	cc := ClaudeCode{ConfigDirs: []ConfigDir{{Dir: "/h/.claude", Client: "claude"}, {Dir: "/h/.claude-work", Client: "claude-work"}}}
	got := cc.ResolveDirs([]string{"/h/.claude-work/", "/h/other"})
	want := []ConfigDir{{Dir: "/h/.claude-work", Client: "claude-work"}, {Dir: "/h/other"}}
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

func TestLoadSapaudeMsgs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := "sapaude-msgs: {enabled: true, token: t, channel_id: c, muid: 12345, reply_side: head, reply_chars: 50}\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	m := c.SapaudeMsgs
	if !m.Enabled || m.Token != "t" || m.ChannelID != "c" || m.MUID != 12345 || m.ReplySide != "head" || m.ReplyChars != 50 {
		t.Fatalf("SapaudeMsgs=%+v", m)
	}
	if m.URL != "http://127.0.0.1:8089/api/v1/messages" {
		t.Fatalf("URL=%q", m.URL)
	}
}

func TestSapaudeMsgsReady(t *testing.T) {
	full := SapaudeMsgs{Enabled: true, URL: "http://x", Token: "t", ChannelID: "c", MUID: 1}
	noToken := full
	noToken.Token = ""
	disabled := full
	disabled.Enabled = false
	tests := []struct {
		name    string
		in      SapaudeMsgs
		missing []string
		ready   bool
	}{
		{"full", full, nil, true},
		{"no token", noToken, []string{"token"}, false},
		{"empty", SapaudeMsgs{}, []string{"url", "token", "channel_id", "muid"}, false},
		{"no url", SapaudeMsgs{Token: "t", ChannelID: "c", MUID: 1}, []string{"url"}, false},
		{"disabled", disabled, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in.Missing()
			if len(got) != len(tc.missing) || (len(got) > 0 && !reflect.DeepEqual(got, tc.missing)) {
				t.Fatalf("Missing()=%v want %v", got, tc.missing)
			}
			if r := tc.in.Ready(); r != tc.ready {
				t.Fatalf("Ready()=%v want %v", r, tc.ready)
			}
		})
	}
}

func TestLoadSapaudeMsgsZeroValuesGetDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("sapaude-msgs: {reply_chars: 0, timeout: 0s}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.SapaudeMsgs.ReplySide != "tail" || c.SapaudeMsgs.ReplyChars != 100 || c.SapaudeMsgs.Timeout != 5*time.Second {
		t.Fatalf("SapaudeMsgs=%+v", c.SapaudeMsgs)
	}
}

func TestLoadSapaudeMsgsBadReplySide(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("sapaude-msgs: {reply_side: middle}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "reply_side") {
		t.Fatalf("err = %v", err)
	}
}

func TestTruncateSystemAndToolsDefaultUnlimited(t *testing.T) {
	c, err := Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if c.Truncate.System != 0 || c.Truncate.Tools != 0 {
		t.Fatalf("system=%d tools=%d, want 0/0", c.Truncate.System, c.Truncate.Tools)
	}
}

func TestLoadTruncateSystemAndTools(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("truncate: {system: 100, tools: 200}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Truncate.System != 100 || c.Truncate.Tools != 200 {
		t.Fatalf("system=%d tools=%d", c.Truncate.System, c.Truncate.Tools)
	}
}
