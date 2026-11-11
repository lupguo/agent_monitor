package claudecode

import (
	"encoding/json"
	"strings"
)

// SpanName maps a tool call to its span name: "skill:<skill>" for the Skill
// tool, "mcp:<server>/<tool>" for MCP tools, "tool:<Name>" otherwise.
func SpanName(toolName string, input json.RawMessage) string {
	if s := skillOf(toolName, input); s != "" {
		return "skill:" + s
	}
	if server, tool, ok := splitMCP(toolName); ok {
		return "mcp:" + server + "/" + tool
	}
	return "tool:" + toolName
}

// skillOf returns the skill invoked by a Skill tool call, or "".
func skillOf(toolName string, input json.RawMessage) string {
	if toolName != "Skill" {
		return ""
	}
	var in struct {
		Skill string `json:"skill"`
	}
	_ = json.Unmarshal(input, &in)
	return in.Skill
}

// splitMCP splits "mcp__<server>__<tool>" at the last "__".
func splitMCP(toolName string) (server, tool string, ok bool) {
	rest, found := strings.CutPrefix(toolName, "mcp__")
	if !found {
		return "", "", false
	}
	i := strings.LastIndex(rest, "__")
	if i <= 0 || i+2 >= len(rest) {
		return "", "", false
	}
	return rest[:i], rest[i+2:], true
}
