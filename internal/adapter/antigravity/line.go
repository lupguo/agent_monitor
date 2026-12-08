package antigravity

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Step types of a transcript line.
const (
	typeUserInput = "USER_INPUT"
	typePlanner   = "PLANNER_RESPONSE"
	typeGeneric   = "GENERIC"
	typeSystem    = "SYSTEM_MESSAGE"
)

// flexInt accepts a JSON number or a quoted number (protojson int64).
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	*f = flexInt(n)
	return err
}

// line is one transcript step.
type line struct {
	StepIndex       flexInt    `json:"step_index"`
	Source          string     `json:"source"`
	Type            string     `json:"type"`
	Status          string     `json:"status"`
	CreatedAt       string     `json:"created_at"`
	Content         string     `json:"content"`
	Model           string     `json:"model"`
	Thinking        string     `json:"thinking"`
	InputTokens     flexInt    `json:"input_tokens"`
	CacheReadTokens flexInt    `json:"cache_read_tokens"`
	OutputTokens    flexInt    `json:"output_tokens"`
	ToolCalls       []toolCall `json:"tool_calls"`
}

type toolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

func (l *line) step() int { return int(l.StepIndex) }

// endsLoop reports whether l is a model reply without tool calls, which ends
// the agent loop.
func (l *line) endsLoop() bool { return l.Type == typePlanner && len(l.ToolCalls) == 0 }

func parseTS(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	return t
}

// userRequest returns the text inside <USER_REQUEST>, or the whole content.
func userRequest(content string) string {
	if _, rest, ok := strings.Cut(content, "<USER_REQUEST>"); ok {
		if req, _, ok := strings.Cut(rest, "</USER_REQUEST>"); ok {
			return strings.TrimSpace(req)
		}
	}
	return strings.TrimSpace(content)
}

const (
	createdPrefix   = "Created At:"
	completedPrefix = "Completed At:"
)

// toolTimes returns the first "Created At" / "Completed At" times of a tool
// result; either is zero when missing.
func toolTimes(content string) (start, end time.Time) {
	for l := range strings.SplitSeq(content, "\n") {
		switch {
		case strings.HasPrefix(l, createdPrefix):
			if start.IsZero() {
				start = parseTS(strings.TrimPrefix(l, createdPrefix))
			}
		case strings.HasPrefix(l, completedPrefix):
			if end.IsZero() {
				end = parseTS(strings.TrimPrefix(l, completedPrefix))
			}
		default:
			return start, end
		}
	}
	return start, end
}

// stripTimes drops the leading "Created At" / "Completed At" lines.
func stripTimes(content string) string {
	rest := content
	for {
		l, after, found := strings.Cut(rest, "\n")
		if !strings.HasPrefix(l, createdPrefix) && !strings.HasPrefix(l, completedPrefix) {
			return rest
		}
		if !found {
			return ""
		}
		rest = after
	}
}

var skillPath = regexp.MustCompile(`/skills/([^/]+)/SKILL\.md$`)

// skillName returns the skill whose SKILL.md a file-read tool call loads, or "".
func skillName(tool string, args json.RawMessage) string {
	if tool != "read_file" && tool != "view_file" {
		return ""
	}
	var in struct {
		Path         string `json:"Path"`
		AbsolutePath string `json:"AbsolutePath"`
	}
	_ = json.Unmarshal(args, &in)
	for _, p := range []string{in.Path, in.AbsolutePath} {
		if m := skillPath.FindStringSubmatch(p); m != nil {
			return m[1]
		}
	}
	return ""
}

var senderRE = regexp.MustCompile(`\[Message\][^\n]*?\bsender=([0-9A-Za-z-]+)(?:\s|$)`)

// senderOf returns the conversation id in a message's "sender=" field, or ""
// (task senders such as "<cid>/task-3" do not match).
func senderOf(content string) string {
	if m := senderRE.FindStringSubmatch(content); m != nil {
		return m[1]
	}
	return ""
}

// messageBody returns the text after "content=" of a [Message] system
// message, without the closing tag; content itself when it is not one.
func messageBody(content string) string {
	_, msg, ok := strings.Cut(content, "[Message]")
	if !ok {
		return strings.TrimSpace(content)
	}
	_, body, ok := strings.Cut(msg, " content=")
	if !ok {
		return strings.TrimSpace(content)
	}
	body, _, _ = strings.Cut(body, "</SYSTEM_MESSAGE>")
	return strings.TrimSpace(body)
}

var subagentIDRE = regexp.MustCompile(`"conversationId":\s*"([0-9A-Za-z-]+)"`)

// spawnedSubagent returns the conversation id an invoke_subagent result reports.
func spawnedSubagent(content string) string {
	if m := subagentIDRE.FindStringSubmatch(content); m != nil {
		return m[1]
	}
	return ""
}
