package grok

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/event"
)

const (
	// traceNameRunes bounds the raw trace name handed to the pipeline, which
	// redacts it and then cuts it to its display length.
	traceNameRunes = 500
	// continuationName names a turn whose prompt text never arrived.
	continuationName = "(continuation)"
	// incompleteTool marks a tool call that never reported a result.
	incompleteTool = "incomplete: no tool result"
	// maxPending bounds the prompt text held before a turn's first identified
	// line; a session whose models never name their turn keeps one buffer.
	maxPending = 256 * 1024
)

// recCtx is the trace placement shared by observations of one turn.
type recCtx struct {
	traceKey, traceName, parentKey string
}

// turnState is one agent loop: the user prompt submitted and its answer.
type turnState struct {
	key, prompt string
	start       time.Time
	lastText    string
	input       []event.Part // what the turn's model calls read: prompt and tool results
	parts       []event.Part // what the model wrote across the turn's model calls
	tags        map[string]bool
	emitted     bool
}

// toolState is one tool call while it waits for its result.
type toolState struct {
	name  string
	args  json.RawMessage
	ctx   recCtx
	start time.Time
}

// Parser turns the lines of one session's updates.jsonl into records.
//
// A turn is identified by the _meta.promptId of its lines; the user message
// chunk that opens it carries no such id, so it is held until the next line
// names the turn. One generation per turn carries the totals of its
// turn_completed, because grok records no per-call usage.
type Parser struct {
	dir     string
	id      string
	sess    event.Session
	cwd     string
	skipped int

	turn      *turnState
	pending   []event.Part // held user text, awaiting a promptId
	lastTS    time.Time
	tools     map[string]*toolState
	toolOrder []string
	emitted   map[string]bool // tool call ids whose span was emitted
}

var _ adapter.Parser = (*Parser)(nil)

func newParser(dir, id string) *Parser {
	cwd := cwdOf(dir)
	return &Parser{
		dir:     dir,
		id:      id,
		cwd:     cwd,
		sess:    event.Session{Agent: AgentName, SessionID: id, Client: ClientName, Cwd: cwd},
		tools:   map[string]*toolState{},
		emitted: map[string]bool{},
	}
}

// Skipped counts malformed and unknown lines.
func (p *Parser) Skipped() int { return p.skipped }

func (p *Parser) Feed(b []byte, now time.Time) []event.Record {
	var l line
	if err := json.Unmarshal(b, &l); err != nil {
		p.skipped++
		return nil
	}
	if !l.Params.Update.known() {
		return nil
	}
	t := l.at()
	if t.IsZero() {
		t = now
	}
	var out []event.Record
	switch l.Params.Update.SessionUpdate {
	case updateUserMessage:
		p.pending = append(p.pending, event.Part{Role: "user", Category: event.CategoryPrompt, Text: l.Params.Update.Content.Text})
		p.trimPending()
	case updateAgentMessage, updateAgentThought:
		if r := p.openTurn(&l, t); r != nil {
			out = append(out, *r)
		}
		if p.turn != nil {
			p.turn.parts = append(p.turn.parts, event.Part{
				Role:     "assistant",
				Category: categoryOf(l.Params.Update.SessionUpdate),
				Text:     l.Params.Update.Content.Text,
			})
			if l.Params.Update.SessionUpdate == updateAgentMessage {
				p.turn.lastText = l.Params.Update.Content.Text
			}
		}
	case updateToolCall:
		if r := p.openTurn(&l, t); r != nil {
			out = append(out, *r)
		}
		out = append(out, p.startTool(&l, t)...)
	case updateToolCallState:
		if r := p.openTurn(&l, t); r != nil {
			out = append(out, *r)
		}
		out = append(out, p.updateTool(&l, t)...)
	case updateTurnCompleted:
		out = append(out, p.completeTurn(&l, t)...)
	}
	if !t.IsZero() {
		p.lastTS = t
	}
	return out
}

// Tick is reserved for time-based emission; grok writes a completion line
// for every turn, so nothing needs emitting on a clock.
func (p *Parser) Tick(time.Time) []event.Record { return nil }

// Flush closes what is open: open tools, the open turn and its generation.
func (p *Parser) Flush() []event.Record {
	var out []event.Record
	out = append(out, p.incompleteTools()...)
	if p.turn != nil {
		out = append(out, p.closeTurn(p.lastTS)...)
	}
	return out
}

func (p *Parser) trimPending() {
	size := 0
	for _, part := range p.pending {
		size += len(part.Text)
	}
	for size > maxPending && len(p.pending) > 1 {
		size -= len(p.pending[0].Text)
		p.pending = p.pending[1:]
	}
}

func categoryOf(kind string) event.Category {
	if kind == updateAgentThought {
		return event.CategoryThinking
	}
	return event.CategoryAssistant
}

// openTurn starts the turn a line names, when it names one and no turn is
// open yet. It returns the turn root of a turn that was still open, which a
// new prompt closes.
func (p *Parser) openTurn(l *line, t time.Time) *event.Record {
	key := p.turnKey(l)
	if key == "" || (p.turn != nil && p.turn.key == key) {
		return nil
	}
	var closed []event.Record
	if p.turn != nil {
		closed = p.closeTurn(t)
		p.clearTools()
	}
	start := msTime(l.Params.Meta.TurnStartMS)
	if start.IsZero() {
		start = t
	}
	p.turn = &turnState{key: key, prompt: promptOf(p.pending), start: start, input: p.pending, parts: nil, tags: map[string]bool{}}
	p.pending = nil
	if p.turn.prompt == "" {
		p.turn.prompt = continuationName
	}
	if len(closed) == 0 {
		return nil
	}
	return &closed[0]
}

// turnKey returns the key of the turn a line belongs to: its promptId, else
// the prompt index the update names.
func (p *Parser) turnKey(l *line) string {
	if id := firstNonEmpty(l.Params.Meta.PromptID, l.Params.Update.PromptID); id != "" {
		return id
	}
	if i := l.Params.Meta.PromptIndex; i != nil {
		return "prompt-" + strconv.Itoa(*i)
	}
	return ""
}

// ctx returns the trace placement of the open turn.
func (p *Parser) ctx(l *toolMeta) recCtx {
	if p.turn == nil {
		return recCtx{}
	}
	return recCtx{traceKey: p.turn.key, traceName: p.turn.prompt, parentKey: "turn:" + p.turn.key}
}

func (p *Parser) record(c recCtx, obs event.Observation) event.Record {
	return event.Record{Session: p.sess, TraceKey: c.traceKey, TraceName: c.traceName, Obs: obs}
}

// startTool records a tool call and emits nothing yet: its result, or the
// end of the turn, emits its span.
func (p *Parser) startTool(l *line, t time.Time) []event.Record {
	u := &l.Params.Update
	id := u.ToolCallID
	if id == "" {
		id = fmt.Sprintf("%s-tool-%d", p.turn.key, len(p.tools))
	}
	name := firstNonEmpty(u.Meta.Name, u.Title, u.Kind)
	if p.tools[id] == nil {
		p.toolOrder = append(p.toolOrder, id)
	}
	p.tools[id] = &toolState{name: name, args: u.RawInput, ctx: p.ctx(nil), start: t}
	if p.turn != nil {
		p.turn.tags["tool:"+name] = true
	}
	return nil
}

// updateTool emits the span of a tool call that completed or failed.
func (p *Parser) updateTool(l *line, t time.Time) []event.Record {
	u := &l.Params.Update
	ts := p.tools[u.ToolCallID]
	if ts == nil || p.emitted[u.ToolCallID] {
		return nil
	}
	switch u.Status {
	case "completed", "failed", "error", "cancelled":
	default:
		return nil
	}
	p.emitted[u.ToolCallID] = true
	delete(p.tools, u.ToolCallID)
	obs := p.toolObs(ts, u.ToolCallID, ts.start, t)
	if out := outputText(u); out != "" {
		obs.Output = []event.Part{{Role: "tool", Category: event.CategoryToolOutput, Text: out}}
		if p.turn != nil {
			p.turn.input = append(p.turn.input, event.Part{Role: "tool", Category: event.CategoryToolOutput, Text: out})
		}
	}
	if u.Status != "completed" {
		obs.Level = "ERROR"
		obs.StatusMessage = firstNonEmpty(outputText(u), u.Status)
	}
	if ts.name == "spawn_subagent" {
		if id := spawnedSession(outputText(u)); id != "" {
			obs.Metadata["subagent_session_id"] = id
		}
	}
	return []event.Record{p.record(ts.ctx, obs)}
}

// outputText is the text a tool result reports: the model-facing shell text
// when present, else the content items.
func outputText(u *update) string {
	if len(u.RawOutput) > 0 {
		var out struct {
			OutputForPrompt string `json:"output_for_prompt"`
		}
		if json.Unmarshal(u.RawOutput, &out) == nil && out.OutputForPrompt != "" {
			return out.OutputForPrompt
		}
	}
	return u.Content.Text
}

// completeTurn emits the turn's generation and root, closing its open tools.
func (p *Parser) completeTurn(l *line, t time.Time) []event.Record {
	if p.turn == nil {
		if r := p.openTurn(l, t); r != nil {
			// A turn completing without any line that named it: emit both.
			return append([]event.Record{*r}, p.completeTurn(l, t)...)
		}
		return nil
	}
	if key := p.turnKey(l); key != "" && key != p.turn.key {
		p.clearTools()
	}
	u := l.Params.Update.Usage
	out := p.incompleteTools()
	model, models := dominantModel(u)
	if model == "" {
		model = l.Params.Meta.ModelID
	}
	gen := event.Observation{
		Kind:      event.KindGeneration,
		Key:       "gen:" + p.turn.key,
		ParentKey: "turn:" + p.turn.key,
		Name:      model,
		Start:     p.turn.start,
		End:       t,
		Input:     p.turn.input,
		Output:    p.turn.parts,
		Model:     model,
		Usage: map[string]int64{
			"input":                       u.InputTokens,
			"output":                      u.OutputTokens,
			"cache_read_input_tokens":     u.CachedReadTokens,
			"cache_creation_input_tokens": u.CacheCreationTokens,
			"total":                       u.TotalTokens,
		},
		Metadata: map[string]string{
			"turn":             p.turn.key,
			"model_calls":      strconv.FormatInt(u.ModelCalls, 10),
			"reasoning_tokens": strconv.FormatInt(u.ReasoningTokens, 10),
			"stop_reason":      l.Params.Update.StopReason,
		},
	}
	if models != "" {
		gen.Metadata["models"] = models
	}
	if u.CostUSDTicks > 0 {
		gen.Metadata["cost_usd_ticks"] = strconv.FormatInt(u.CostUSDTicks, 10)
	}
	if u.APIDurationMS > 0 {
		gen.Metadata["api_duration_ms"] = strconv.FormatInt(u.APIDurationMS, 10)
	}
	if gen.Name == "" {
		gen.Name = "generation"
	}
	out = append(out, p.record(recCtx{traceKey: p.turn.key, traceName: p.turn.prompt}, gen))
	out = append(out, p.closeTurn(t)...)
	return out
}

// closeTurn emits the root span of the open turn unless it was already
// emitted, and drops the turn.
func (p *Parser) closeTurn(end time.Time) []event.Record {
	tr := p.turn
	if tr == nil {
		return nil
	}
	p.turn = nil
	if tr.emitted {
		return nil
	}
	if end.IsZero() || end.Before(tr.start) {
		end = tr.start
	}
	tags := make([]string, 0, len(tr.tags))
	for tag := range tr.tags {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	obs := event.Observation{
		Kind:     event.KindTurn,
		Key:      "turn:" + tr.key,
		Name:     "turn",
		Start:    tr.start,
		End:      end,
		Input:    parts("user", event.CategoryPrompt, tr.prompt),
		Output:   parts("assistant", event.CategoryAssistant, tr.lastText),
		Metadata: map[string]string{"session_id": p.id},
		Tags:     tags,
	}
	return []event.Record{p.record(recCtx{traceKey: tr.key, traceName: tr.prompt}, obs)}
}

// incompleteTools emits the calls that never reported a result.
func (p *Parser) incompleteTools() []event.Record {
	var out []event.Record
	for _, id := range p.toolOrder {
		ts := p.tools[id]
		if ts == nil || p.emitted[id] {
			continue
		}
		p.emitted[id] = true
		end := p.lastTS
		if end.Before(ts.start) {
			end = ts.start
		}
		obs := p.toolObs(ts, id, ts.start, end)
		obs.Level = "WARNING"
		obs.StatusMessage = incompleteTool
		out = append(out, p.record(ts.ctx, obs))
	}
	p.clearTools()
	return out
}

func (p *Parser) clearTools() {
	p.tools = map[string]*toolState{}
	p.toolOrder = nil
}

func (p *Parser) toolObs(ts *toolState, id string, start, end time.Time) event.Observation {
	return event.Observation{
		Kind:      event.KindTool,
		Key:       "tool:" + id,
		ParentKey: ts.ctx.parentKey,
		Name:      spanName(ts.name, ts.args),
		Start:     start,
		End:       end,
		Input:     parts("assistant", event.CategoryToolInput, compactJSON(ts.args)),
		Metadata:  map[string]string{"tool_name": ts.name},
	}
}

func parts(role string, c event.Category, text string) []event.Part {
	if text == "" {
		return nil
	}
	return []event.Part{{Role: role, Category: c, Text: text}}
}

// promptOf joins the held user text of a prompt for use as its trace name.
func promptOf(pending []event.Part) string {
	var b strings.Builder
	for _, part := range pending {
		b.WriteString(part.Text)
	}
	s := strings.TrimSpace(b.String())
	if r := []rune(s); len(r) > traceNameRunes {
		s = string(r[:traceNameRunes])
	}
	return s
}

func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}
