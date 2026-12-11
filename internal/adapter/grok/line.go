package grok

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sessionUpdate kinds of updates.jsonl this adapter reads.
const (
	updateUserMessage   = "user_message_chunk"
	updateAgentMessage  = "agent_message_chunk"
	updateAgentThought  = "agent_thought_chunk"
	updateToolCall      = "tool_call"
	updateToolCallState = "tool_call_update"
	updateTurnCompleted = "turn_completed"
)

// line is one line of updates.jsonl. timestamp_us is the precise write time;
// timestamp is its seconds part and the fallback for older files.
type line struct {
	Timestamp   int64  `json:"timestamp"`
	TimestampUS int64  `json:"timestamp_us"`
	Method      string `json:"method"`
	Params      struct {
		SessionID string     `json:"sessionId"`
		Update    update     `json:"update"`
		Meta      updateMeta `json:"_meta"`
	} `json:"params"`
}

// update is one session update. Fields a kind does not use stay zero.
type update struct {
	SessionUpdate string `json:"sessionUpdate"`

	// content is an object on message chunks ({type,text}) and an array of
	// the same on tool results; content is decoded into both shapes.
	Content content `json:"content"`

	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`

	PromptID   string `json:"prompt_id"`
	StopReason string `json:"stop_reason"`
	ElapsedMS  int64  `json:"elapsed_ms"`
	Usage      usage  `json:"usage"`

	Meta toolMeta `json:"_meta"`
}

// content holds the text of a message chunk or of a tool's result items.
type content struct {
	Text string
}

// UnmarshalJSON accepts a content object, an array of them, or null.
func (c *content) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	var items []part
	if b[0] == '[' {
		if err := json.Unmarshal(b, &items); err != nil {
			return err
		}
	} else {
		var one part
		if err := json.Unmarshal(b, &one); err != nil {
			return err
		}
		items = []part{one}
	}
	var sb strings.Builder
	for _, p := range items {
		sb.WriteString(p.text())
	}
	c.Text = sb.String()
	return nil
}

// part is one text item of a content object or array.
type part struct {
	Type    string `json:"type"`
	Content *part  `json:"content"`
	Text    string `json:"text"`
}

func (p part) text() string {
	if p.Content != nil && p.Content.Text != "" {
		return p.Content.Text
	}
	return p.Text
}

// updateMeta is the per-update envelope: the turn it belongs to, when it
// started streaming, and the tool a call ran.
type updateMeta struct {
	ModelID     string   `json:"modelId"`
	PromptIndex *int     `json:"promptIndex"`
	PromptID    string   `json:"promptId"`
	TurnStartMS int64    `json:"turnStartMs"`
	StreamMS    int64    `json:"streamStartMs"`
	UpdateType  string   `json:"updateType"`
	Tool        toolMeta `json:"x.ai/tool"`
}

// toolMeta is the tool a call ran.
type toolMeta struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
}

// usage is the per-turn token accounting of one turn_completed.
type usage struct {
	InputTokens         int64                 `json:"inputTokens"`
	OutputTokens        int64                 `json:"outputTokens"`
	TotalTokens         int64                 `json:"totalTokens"`
	CachedReadTokens    int64                 `json:"cachedReadTokens"`
	CacheCreationTokens int64                 `json:"cacheCreationTokens"`
	ReasoningTokens     int64                 `json:"reasoningTokens"`
	ModelCalls          int64                 `json:"modelCalls"`
	APIDurationMS       int64                 `json:"apiDurationMs"`
	CostUSDTicks        int64                 `json:"costUsdTicks"`
	ModelUsage          map[string]usageEntry `json:"modelUsage"`
}

// usageEntry is the share of a turn one model took.
type usageEntry struct {
	InputTokens         int64 `json:"inputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	TotalTokens         int64 `json:"totalTokens"`
	CachedReadTokens    int64 `json:"cachedReadTokens"`
	CacheCreationTokens int64 `json:"cacheCreationTokens"`
	ReasoningTokens     int64 `json:"reasoningTokens"`
	ModelCalls          int64 `json:"modelCalls"`
}

// at returns the write time of the line.
func (l *line) at() time.Time {
	if l.TimestampUS > 0 {
		return time.UnixMicro(l.TimestampUS)
	}
	if l.Timestamp > 0 {
		return time.Unix(l.Timestamp, 0)
	}
	return time.Time{}
}

// msTime converts a millisecond epoch stamp; 0 yields the zero time.
func msTime(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

// empty reports whether the update carries nothing this adapter reads.
func (u *update) known() bool {
	switch u.SessionUpdate {
	case updateUserMessage, updateAgentMessage, updateAgentThought,
		updateToolCall, updateToolCallState, updateTurnCompleted:
		return true
	}
	return false
}

// dominantModel returns the model that took most of a turn's tokens and the
// per-model totals as "model=tokens,..." for metadata.
func dominantModel(u usage) (model, summary string) {
	best := int64(-1)
	var pairs []string
	for name, e := range u.ModelUsage {
		pairs = append(pairs, name+"="+strconv.FormatInt(e.TotalTokens, 10))
		if e.TotalTokens > best {
			best, model = e.TotalTokens, name
		}
	}
	sort.Strings(pairs)
	return model, strings.Join(pairs, ",")
}
