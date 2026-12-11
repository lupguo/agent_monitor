package claudecode

import (
	"bytes"
	"encoding/json"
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
	traceNameRunes   = 500
	syntheticModel   = "<synthetic>"
	continuationName = "(continuation)"
)

// recCtx is the trace placement shared by observations of one turn/agent.
type recCtx struct {
	traceKey, traceName, parentKey string
}

type genState struct {
	id                                              string
	ctx                                             recCtx
	start, end                                      time.Time
	model, stopReason                               string
	requestedModel, skill, mcpServer, claudeVersion string
	usage                                           *usage
	input, output                                   []event.Part
}

type toolState struct {
	id, name string
	input    json.RawMessage
	start    time.Time
	ctx      recCtx
}

type turnState struct {
	key, name, prompt string
	start             time.Time
	gens              int
	lastText          string
	tags              map[string]bool
	metadata          map[string]string
}

// Parser is the transcript state machine for one main or sub-agent file.
type Parser struct {
	agentID  string // non-empty for sub-agent files
	meta     meta
	metaPath string // sibling agent-<id>.meta.json of a sub-agent file

	skipped int
	sess    event.Session

	lastTS     time.Time // last entry timestamp seen
	lastUserTS time.Time // last user entry (prompt or tool_result) timestamp seen

	pendingInput []event.Part
	gen          *genState
	emittedGens  map[string]bool
	tools        map[string]*toolState
	toolOrder    []string
	toolNames    map[string]string

	// Request shapes: the system prompt and tool definitions of each
	// api-request-shape, and the "trace|key" pairs already emitted for them.
	shapes     map[string]*shapeSpec
	reqEmitted map[string]bool
	seenBlobs  map[string]bool

	turn *turnState // main files only

	// sub-agent root
	agentSeen     bool
	agentDone     bool
	agentTraceKey string
	agentStart    time.Time
	agentInput    string
	agentLastText string
}

var _ adapter.Parser = (*Parser)(nil)

func newParser(agentID string) *Parser {
	return &Parser{
		agentID:     agentID,
		sess:        event.Session{Agent: agentName},
		emittedGens: map[string]bool{},
		tools:       map[string]*toolState{},
		toolNames:   map[string]string{},
		shapes:      map[string]*shapeSpec{},
		reqEmitted:  map[string]bool{},
		seenBlobs:   map[string]bool{},
	}
}

// Skipped counts malformed lines and entries of unknown type.
func (p *Parser) Skipped() int { return p.skipped }

func (p *Parser) Feed(line []byte, now time.Time) []event.Record {
	var e entry
	if err := json.Unmarshal(line, &e); err != nil {
		p.skipped++
		return nil
	}
	if !knownTypes[e.Type] {
		p.skipped++
		return nil
	}
	p.updateSession(&e)
	t := parseTS(e.Timestamp)
	if p.agentID != "" {
		p.trackAgent(&e, t)
	}

	var out []event.Record
	if e.Type == "assistant" {
		out = p.handleAssistant(&e, t)
	} else {
		// Non-assistant entries never finalize the open generation: tool
		// results of parallel tool calls are written between lines of one
		// message. They feed the next generation's input instead.
		switch e.Type {
		case "user":
			out = append(out, p.handleUser(&e, t)...)
		case "api-request-shape":
			out = append(out, p.handleShape(&e)...)
		case "api-request":
			out = append(out, p.handleRequest(&e, t)...)
		case "api-request-blob":
			out = append(out, p.handleBlob(&e)...)
		case "system":
			if e.Subtype == "turn_duration" && p.turn != nil {
				if e.DurationMs != nil {
					p.turn.metadata["duration_ms"] = strconv.FormatInt(*e.DurationMs, 10)
				}
				end := t
				if end.IsZero() {
					end = p.lastTS
				}
				out = append(out, p.finalizeGen()...)
				out = append(out, p.closeTurn(end)...)
			}
		}
		// Only user entries mark when a request is sent: attachments,
		// file-history deltas etc. are written after the fact.
		if e.Type == "user" && !t.IsZero() {
			p.lastUserTS = t
		}
	}
	if !t.IsZero() {
		p.lastTS = t
	}
	return out
}

// Tick does not finalize generations; it is reserved for time-based emission.
func (p *Parser) Tick(now time.Time) []event.Record { return nil }

func (p *Parser) Flush() []event.Record {
	out := p.finalizeGen()
	for _, id := range p.toolOrder {
		ts, ok := p.tools[id]
		if !ok {
			continue
		}
		obs := p.toolObs(ts, p.lastTS)
		obs.Level = "WARNING"
		obs.StatusMessage = "incomplete: no tool_result"
		out = append(out, p.record(ts.ctx, obs))
	}
	p.tools = map[string]*toolState{}
	p.toolOrder = nil
	if p.agentID == "" {
		out = append(out, p.closeTurn(p.lastTS)...)
	} else if p.agentSeen && !p.agentDone {
		p.agentDone = true
		out = append(out, p.agentRecord())
	}
	return out
}

func (p *Parser) updateSession(e *entry) {
	if e.SessionID != "" {
		p.sess.SessionID = e.SessionID
	}
	if e.Cwd != "" {
		p.sess.Cwd = e.Cwd
	}
	if e.GitBranch != "" {
		p.sess.GitBranch = e.GitBranch
	}
}

func (p *Parser) trackAgent(e *entry, t time.Time) {
	if e.Type != "user" && e.Type != "assistant" && e.Type != "system" && e.Type != "attachment" {
		return
	}
	if !p.agentSeen {
		p.agentSeen = true
		p.agentTraceKey = e.PromptID
		p.agentStart = t
	}
	if p.agentStart.IsZero() {
		p.agentStart = t
	}
}

// ctx returns the trace placement for observations created now.
func (p *Parser) ctx() recCtx {
	if p.agentID != "" {
		return recCtx{traceKey: p.subTraceKey(), parentKey: "agent:" + p.agentID}
	}
	if p.turn == nil {
		return recCtx{}
	}
	return recCtx{traceKey: p.turn.key, traceName: p.turn.name, parentKey: "turn:" + p.turn.key}
}

func (p *Parser) subTraceKey() string {
	if p.agentTraceKey != "" {
		return p.agentTraceKey
	}
	return "agent:" + p.agentID
}

func (p *Parser) record(c recCtx, obs event.Observation) event.Record {
	return event.Record{Session: p.sess, TraceKey: c.traceKey, TraceName: c.traceName, Obs: obs}
}

func (p *Parser) handleAssistant(e *entry, t time.Time) []event.Record {
	m := e.Message
	if m == nil {
		return nil
	}
	var out []event.Record
	if p.gen != nil && p.gen.id != m.ID {
		out = p.finalizeGen()
	}
	p.ensureTurn(e, t)
	// A line for a generation that was already emitted cannot be re-emitted;
	// its tools and text still count.
	emitted := p.gen == nil && p.emittedGens[m.ID]
	if p.gen == nil && !emitted {
		start := p.lastUserTS
		if start.IsZero() || (!t.IsZero() && start.After(t)) {
			start = t
		}
		p.gen = &genState{id: m.ID, ctx: p.ctx(), start: start, input: p.pendingInput}
		p.pendingInput = nil
		if p.turn != nil {
			p.turn.gens++
		}
	}
	g := p.gen
	if g != nil {
		g.end = t
		g.model = m.Model
		g.stopReason = m.StopReason
		g.usage = m.Usage
		setIf(&g.requestedModel, e.RequestedModel)
		setIf(&g.skill, e.AttributionSkill)
		setIf(&g.mcpServer, e.AttributionMcpServer)
		setIf(&g.claudeVersion, e.Version)
	}
	p.addTag("skill:", e.AttributionSkill)
	p.addTag("mcp:", e.AttributionMcpServer)

	bs, _ := blocks(m.Content)
	for _, b := range bs {
		var part *event.Part
		switch b.Type {
		case "text":
			part = &event.Part{Role: "assistant", Category: event.CategoryAssistant, Text: b.Text}
			p.setLastText(b.Text)
		case "thinking":
			if b.Thinking != "" {
				part = &event.Part{Role: "assistant", Category: event.CategoryThinking, Text: b.Thinking}
			}
		case "tool_use":
			part = &event.Part{Role: "assistant", Category: event.CategoryToolInput, Text: b.Name + " " + compactJSON(b.Input)}
			p.openTool(b, t)
		}
		if part != nil && g != nil {
			g.output = append(g.output, *part)
		}
	}
	return out
}

func (p *Parser) setLastText(s string) {
	if s == "" {
		return
	}
	if p.turn != nil {
		p.turn.lastText = s
	}
	if p.agentID != "" {
		p.agentLastText = s
	}
}

func (p *Parser) addTag(prefix, v string) {
	if v != "" && p.turn != nil {
		p.turn.tags[prefix+v] = true
	}
}

func (p *Parser) openTool(b block, t time.Time) {
	if b.ID == "" {
		return
	}
	p.toolNames[b.ID] = b.Name
	if _, open := p.tools[b.ID]; !open {
		p.toolOrder = append(p.toolOrder, b.ID)
	}
	p.tools[b.ID] = &toolState{id: b.ID, name: b.Name, input: b.Input, start: t, ctx: p.ctx()}
	if server, _, ok := splitMCP(b.Name); ok {
		p.addTag("mcp:", server)
	}
	p.addTag("skill:", skillOf(b.Name, b.Input))
}

func (p *Parser) finalizeGen() []event.Record {
	g := p.gen
	if g == nil {
		return nil
	}
	p.gen = nil
	p.emittedGens[g.id] = true

	obs := event.Observation{
		Kind:      event.KindGeneration,
		Key:       "gen:" + g.id,
		ParentKey: g.ctx.parentKey,
		Start:     g.start,
		End:       g.end,
		Input:     g.input,
		Output:    g.output,
		Model:     g.model,
		Metadata:  map[string]string{"message_id": g.id},
	}
	if obs.Model == syntheticModel {
		obs.Model = ""
		obs.Level = "WARNING"
	}
	obs.Name = obs.Model
	if obs.Name == "" {
		obs.Name = "generation"
	}
	p.addTag("model:", obs.Model)

	md := obs.Metadata
	putIf(md, "stop_reason", g.stopReason)
	putIf(md, "requested_model", g.requestedModel)
	putIf(md, "skill", g.skill)
	putIf(md, "mcp_server", g.mcpServer)
	putIf(md, "claude_version", g.claudeVersion)
	if u := g.usage; u != nil {
		obs.Usage = map[string]int64{
			"input":                       u.InputTokens,
			"output":                      u.OutputTokens,
			"cache_read_input_tokens":     u.CacheReadInputTokens,
			"cache_creation_input_tokens": u.CacheCreationInputTokens,
			"total":                       u.InputTokens + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens,
		}
		md["context_tokens"] = strconv.FormatInt(u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens, 10)
		if n := u.OutputTokensDetails.ThinkingTokens; n > 0 {
			md["thinking_tokens"] = strconv.FormatInt(n, 10)
		}
	}
	return []event.Record{p.record(g.ctx, obs)}
}

func (p *Parser) handleUser(e *entry, t time.Time) []event.Record {
	m := e.Message
	if m == nil {
		return nil
	}
	bs, isList := blocks(m.Content)
	hasResult := false
	for _, b := range bs {
		if b.Type == "tool_result" {
			hasResult = true
			break
		}
	}

	if p.agentID == "" && isTurnStart(e, isList, hasResult) {
		out := p.finalizeGen()
		out = append(out, p.closeTurn(p.lastTS)...)
		p.startTurn(e, t, contentText(m.Content))
		return out
	}
	if hasResult {
		p.ensureTurn(e, t)
		var out []event.Record
		for _, b := range bs {
			if b.Type != "tool_result" {
				continue
			}
			text := contentText(b.Content)
			name := p.toolNames[b.ToolUseID]
			if name == "" {
				name = "unknown"
			}
			p.pendingInput = append(p.pendingInput, event.Part{Role: "tool", Category: event.CategoryToolOutput, Text: "[" + name + "] " + text})
			out = append(out, p.closeTool(b, t, text)...)
		}
		return out
	}
	if e.IsMeta {
		return p.handleMeta(e, t)
	}
	if p.agentID != "" {
		if text := contentText(m.Content); text != "" {
			p.pendingInput = append(p.pendingInput, event.Part{Role: "user", Category: event.CategoryPrompt, Text: text})
			if p.agentInput == "" {
				p.agentInput = text
			}
		}
	}
	return nil
}

func isTurnStart(e *entry, isList, hasResult bool) bool {
	if e.IsMeta || e.IsSidechain || e.IsCompactSummary {
		return false
	}
	if len(e.ToolUseResult) > 0 && !bytes.Equal(e.ToolUseResult, []byte("null")) {
		return false
	}
	if isList {
		return !hasResult
	}
	_, isString := contentString(e.Message.Content)
	return isString
}

func (p *Parser) startTurn(e *entry, t time.Time, prompt string) {
	key := e.PromptID
	if key == "" {
		key = e.UUID
	}
	md := map[string]string{}
	putIf(md, "prompt_id", e.PromptID)
	putIf(md, "prompt_source", e.PromptSource)
	putIf(md, "entrypoint", e.Entrypoint)
	putIf(md, "permission_mode", e.PermissionMode)
	p.turn = &turnState{
		key:      key,
		name:     traceName(prompt),
		prompt:   prompt,
		start:    t,
		tags:     map[string]bool{},
		metadata: md,
	}
	p.pendingInput = append([]event.Part{{Role: "user", Category: event.CategoryPrompt, Text: prompt}}, p.pendingInput...)
}

// ensureTurn opens an implicit turn in a main file when e needs one but none
// is open: the model replied after a turn ended without a new prompt (e.g.
// after a local command), or the parser was recreated mid-turn. It is keyed
// by e's uuid so a replay yields the same keys.
func (p *Parser) ensureTurn(e *entry, t time.Time) {
	if p.agentID != "" || p.turn != nil || e.UUID == "" {
		return
	}
	p.turn = &turnState{
		key:      e.UUID,
		name:     continuationName,
		start:    t,
		tags:     map[string]bool{},
		metadata: map[string]string{},
	}
}

func (p *Parser) closeTurn(end time.Time) []event.Record {
	tr := p.turn
	if tr == nil {
		return nil
	}
	p.turn = nil
	p.pendingInput = nil
	if tr.gens == 0 {
		return nil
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
		Input:    promptInput(tr.prompt),
		Output:   assistantOutput(tr.lastText),
		Metadata: tr.metadata,
		Tags:     tags,
	}
	return []event.Record{p.record(recCtx{traceKey: tr.key, traceName: tr.name}, obs)}
}

func (p *Parser) closeTool(b block, t time.Time, text string) []event.Record {
	ts, ok := p.tools[b.ToolUseID]
	if !ok {
		return nil
	}
	delete(p.tools, b.ToolUseID)
	obs := p.toolObs(ts, t)
	obs.Output = []event.Part{{Role: "tool", Category: event.CategoryToolOutput, Text: text}}
	if b.IsError {
		obs.Level = "ERROR"
		obs.StatusMessage = text // the pipeline redacts, then cuts it
	}
	return []event.Record{p.record(ts.ctx, obs)}
}

func (p *Parser) toolObs(ts *toolState, end time.Time) event.Observation {
	return event.Observation{
		Kind:      event.KindTool,
		Key:       "tool:" + ts.id,
		ParentKey: ts.ctx.parentKey,
		Name:      SpanName(ts.name, ts.input),
		Start:     ts.start,
		End:       end,
		Input:     []event.Part{{Role: "assistant", Category: event.CategoryToolInput, Text: compactJSON(ts.input)}},
		Metadata:  map[string]string{"tool_use_id": ts.id, "tool_name": ts.name},
	}
}

func (p *Parser) agentRecord() event.Record {
	p.loadMeta()
	parent := "turn:" + p.subTraceKey()
	if p.meta.ToolUseID != "" {
		parent = "tool:" + p.meta.ToolUseID
	}
	name := "agent:subagent"
	if p.meta.AgentType != "" {
		name = "agent:" + p.meta.AgentType
	}
	var input []event.Part
	if p.agentInput != "" {
		input = []event.Part{{Role: "user", Category: event.CategoryPrompt, Text: p.agentInput}}
	}
	obs := event.Observation{
		Kind:      event.KindAgent,
		Key:       "agent:" + p.agentID,
		ParentKey: parent,
		Name:      name,
		Start:     p.agentStart,
		End:       p.lastTS,
		Input:     input,
		Output:    assistantOutput(p.agentLastText),
	}
	return p.record(recCtx{traceKey: p.subTraceKey()}, obs)
}

func promptInput(text string) []event.Part {
	if text == "" {
		return nil
	}
	return []event.Part{{Role: "user", Category: event.CategoryPrompt, Text: text}}
}

func assistantOutput(text string) []event.Part {
	if text == "" {
		return nil
	}
	return []event.Part{{Role: "assistant", Category: event.CategoryAssistant, Text: text}}
}

func parseTS(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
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

func traceName(prompt string) string {
	s := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(prompt)
	return firstRunes(s, traceNameRunes)
}

func firstRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

func setIf(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func putIf(m map[string]string, k, v string) {
	if v != "" {
		m[k] = v
	}
}
