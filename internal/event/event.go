// Package event is the agent-neutral observation model produced by adapters
// and consumed by the pipeline and sinks.
package event

import "time"

// Category classifies a Part for truncation and redaction.
type Category string

const (
	CategoryPrompt     Category = "prompt"
	CategoryAssistant  Category = "assistant"
	CategoryThinking   Category = "thinking"
	CategoryToolInput  Category = "tool_input"
	CategoryToolOutput Category = "tool_output"
	// CategorySystem is injected system context: the system prompt, hook
	// context and skill bodies that Claude Code sends as messages.
	CategorySystem Category = "system"
	// CategoryTools is a tool definition sent with a request.
	CategoryTools Category = "tools"
)

// Part is one piece of observation input or output.
type Part struct {
	Role     string
	Category Category
	Text     string
}

// Kind is the observation type.
type Kind string

const (
	KindTurn       Kind = "turn"
	KindGeneration Kind = "generation"
	KindTool       Kind = "tool"
	KindAgent      Kind = "agent"
	// KindRequest carries the system prompt and tool definitions of one
	// request shape; duplicated shapes are emitted once per trace.
	KindRequest Kind = "request"
	// KindSkill is a skill body injected into the conversation.
	KindSkill Kind = "skill"
)

// Observation is one span: a turn root, an LLM generation, a tool call, or a
// sub-agent root.
type Observation struct {
	Kind Kind
	// Keys: "turn:<traceKey>", "gen:<message.id>", "tool:<tool_use_id>", "agent:<agentId>".
	Key, ParentKey, Name string
	Start, End           time.Time
	Input, Output        []Part
	Model                string
	Usage                map[string]int64 // input, output, cache_read_input_tokens, cache_creation_input_tokens, total
	Level                string           // "" == DEFAULT; "WARNING" / "ERROR"
	StatusMessage        string
	Metadata             map[string]string
	Tags                 []string // extra trace tags (turn root only)
}

// Session identifies the agent session an observation belongs to.
type Session struct {
	Agent, SessionID, Cwd, GitBranch string
	// Client names the concrete client build (e.g. a claude-code fork); ""
	// when not configured. It is a tag only and never part of span ids.
	Client string
}

// Record is an Observation together with its session and trace context.
type Record struct {
	Session   Session
	TraceKey  string
	TraceName string // "" when unknown (sub-agent files)
	Obs       Observation
	Repo      string // filled by pipeline
	UserID    string // filled by pipeline
}
