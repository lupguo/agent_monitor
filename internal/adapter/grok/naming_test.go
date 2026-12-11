package grok

import (
	"encoding/json"
	"testing"
)

func TestSpanName(t *testing.T) {
	tests := []struct {
		tool string
		args string
		want string
	}{
		{"run_terminal_command", `{"command":"ls"}`, "tool:run_terminal_command"},
		{"read_file", `{"file_path":"/x"}`, "tool:read_file"},
		{"use_tool", `{"tool":"github__create_issue","arguments":{}}`, "mcp:github/create_issue"},
		{"use_tool", `{"name":"linear__save_issue"}`, "mcp:linear/save_issue"},
		{"use_tool", `{"tool":"plain_tool"}`, "tool:use_tool"},
		{"use_tool", `{}`, "tool:use_tool"},
		{"skill", `{"skill":"commit"}`, "skill:commit"},
		{"skill", `{"name":"code-review"}`, "skill:code-review"},
		{"skill", `{}`, "tool:skill"},
		{"Skill", `{"skill":"x"}`, "skill:x"},
	}
	for _, tt := range tests {
		if got := spanName(tt.tool, json.RawMessage(tt.args)); got != tt.want {
			t.Errorf("spanName(%q, %s) = %q, want %q", tt.tool, tt.args, got, tt.want)
		}
	}
}

func TestNamingSplitsAtFirstDoubleUnderscore(t *testing.T) {
	server, name, ok := mcpOf("use_tool", json.RawMessage(`{"tool":"my_server__a__b"}`))
	if !ok || server != "my_server" || name != "a__b" {
		t.Fatalf("mcpOf = %q, %q, %v", server, name, ok)
	}
}

func TestSpawnedSession(t *testing.T) {
	text := `{"session_id":"01a26419-92c7-7500-b5ed-efcd31d77afd","ok":true}`
	if got := spawnedSession(text); got != "01a26419-92c7-7500-b5ed-efcd31d77afd" {
		t.Fatalf("spawnedSession = %q", got)
	}
	if got := spawnedSession("no id here"); got != "" {
		t.Fatalf("spawnedSession = %q", got)
	}
}
