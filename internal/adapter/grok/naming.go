package grok

import (
	"encoding/json"
	"regexp"
	"strings"
)

// spanName maps a tool call to its span name: "skill:<name>" for a skill
// load, "mcp:<server>/<tool>" for an MCP call routed through use_tool, and
// "tool:<name>" otherwise.
func spanName(tool string, args json.RawMessage) string {
	if s := skillOf(tool, args); s != "" {
		return "skill:" + s
	}
	if server, name, ok := mcpOf(tool, args); ok {
		return "mcp:" + server + "/" + name
	}
	return "tool:" + tool
}

// skillOf returns the skill a call loads, or "".
func skillOf(tool string, args json.RawMessage) string {
	// Grok invokes skills through a skill tool; its input names the skill.
	switch strings.ToLower(tool) {
	case "skill", "use_skill", "load_skill", "invoke_skill":
	default:
		return ""
	}
	var in struct {
		Skill string `json:"skill"`
		Name  string `json:"name"`
	}
	if len(args) > 0 && json.Unmarshal(args, &in) == nil {
		if in.Skill != "" {
			return in.Skill
		}
		if in.Name != "" {
			return in.Name
		}
	}
	return ""
}

// mcpOf splits an MCP call made through the use_tool meta-tool into its
// server and tool, both "" and false for any other call.
func mcpOf(tool string, args json.RawMessage) (server, name string, ok bool) {
	if tool != "use_tool" {
		return "", "", false
	}
	var in struct {
		Tool string `json:"tool"`
		Name string `json:"name"`
	}
	if len(args) > 0 && json.Unmarshal(args, &in) == nil {
		if in.Tool != "" {
			name = in.Tool
		} else if in.Name != "" {
			name = in.Name
		}
	}
	if name == "" {
		return "", "", false
	}
	server, rest, found := strings.Cut(name, "__")
	if !found || server == "" || rest == "" {
		return "", "", false
	}
	return server, rest, true
}

// spawnedSessionRE matches the conversation id a spawn_subagent result
// reports.
var spawnedSessionRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// spawnedSession returns the session id a spawn_subagent result reports, or "".
func spawnedSession(text string) string { return spawnedSessionRE.FindString(text) }
