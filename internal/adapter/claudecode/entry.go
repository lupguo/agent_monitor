package claudecode

import "encoding/json"

// entry is one transcript line. Only fields the parser uses are decoded.
type entry struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	UUID             string          `json:"uuid"`
	PromptID         string          `json:"promptId"`
	SessionID        string          `json:"sessionId"`
	Cwd              string          `json:"cwd"`
	GitBranch        string          `json:"gitBranch"`
	Version          string          `json:"version"`
	Timestamp        string          `json:"timestamp"`
	IsMeta           bool            `json:"isMeta"`
	IsSidechain      bool            `json:"isSidechain"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	ToolUseResult    json.RawMessage `json:"toolUseResult"`
	Message          *message        `json:"message"`
	// api-request-shape: the system prompt and tool definitions of a shape.
	Shape     json.RawMessage `json:"shape"`
	ShapeHash string          `json:"shapeHash"`
	// api-request: one sent request; ShapeHash links it to its shape.
	ID          string         `json:"id"`
	QuerySource string         `json:"querySource"`
	Params      *requestParams `json:"params"`
	// api-request-blob: a message body referenced by a request tail.
	Hash                 string `json:"hash"`
	DurationMs           *int64 `json:"durationMs"`
	RequestedModel       string `json:"requestedModel"`
	AttributionSkill     string `json:"attributionSkill"`
	AttributionMcpServer string `json:"attributionMcpServer"`
	Entrypoint           string `json:"entrypoint"`
	PermissionMode       string `json:"permissionMode"`
	PromptSource         string `json:"promptSource"`
}

type message struct {
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	StopReason string          `json:"stop_reason"`
	Usage      *usage          `json:"usage"`
}

// requestParams are the model parameters of one api-request.
type requestParams struct {
	Model        string          `json:"model"`
	MaxTokens    int             `json:"max_tokens"`
	Thinking     json.RawMessage `json:"thinking"`
	Betas        []string        `json:"betas"`
	OutputConfig json.RawMessage `json:"output_config"`
}

type usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokensDetails      struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

// block is one element of a message content list.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// meta is the sibling agent-<id>.meta.json of a sub-agent transcript.
type meta struct {
	AgentType string `json:"agentType"`
	ToolUseID string `json:"toolUseId"`
}

// knownTypes are entry types Claude Code writes today. Others are counted as
// skipped; known types the parser does not use are ignored silently.
var knownTypes = map[string]bool{
	"user": true, "assistant": true, "system": true, "attachment": true,
	"summary": true, "mode": true, "ai-title": true, "custom-title": true,
	"last-prompt": true, "file-history-snapshot": true, "file-history-delta": true,
	"queue-operation": true, "atis-latch": true, "api-request": true,
	"api-request-shape": true, "api-request-blob": true,
	"permission-mode": true, "cost-state": true,
}

// blocks decodes content as a block list; a JSON string yields nil, false.
func blocks(content json.RawMessage) ([]block, bool) {
	var bs []block
	if err := json.Unmarshal(content, &bs); err != nil {
		return nil, false
	}
	return bs, true
}

// contentString decodes content as a JSON string.
func contentString(content json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(content, &s); err != nil {
		return "", false
	}
	return s, true
}

// contentText returns string content, or text blocks joined with "\n".
func contentText(content json.RawMessage) string {
	if s, ok := contentString(content); ok {
		return s
	}
	bs, _ := blocks(content)
	var out []byte
	first := true
	for _, b := range bs {
		if b.Type != "text" {
			continue
		}
		if !first {
			out = append(out, '\n')
		}
		out = append(out, b.Text...)
		first = false
	}
	return string(out)
}
