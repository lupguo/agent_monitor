package claudecode

import (
	"encoding/json"
	"testing"
)

func TestSpanName(t *testing.T) {
	cases := []struct {
		tool  string
		input string
		want  string
	}{
		{"Skill", `{"skill":"a:b"}`, "skill:a:b"},
		{"mcp__srv_x__do_it", `{}`, "mcp:srv_x/do_it"},
		{"Bash", `{}`, "tool:Bash"},
	}
	for _, c := range cases {
		if got := SpanName(c.tool, json.RawMessage(c.input)); got != c.want {
			t.Errorf("SpanName(%q, %s) = %q, want %q", c.tool, c.input, got, c.want)
		}
	}
}
