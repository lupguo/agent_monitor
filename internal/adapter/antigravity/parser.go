package antigravity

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
	traceNameRunes   = 500
	continuationName = "(continuation)"
	incompleteTool   = "incomplete: no tool result"
)

// recCtx is the trace placement shared by observations of one turn/agent.
type recCtx struct {
	traceKey, traceName, parentKey string
}

// heldLine is a line read before placement, with its read time.
type heldLine struct {
	b   []byte
	now time.Time
}

type turnState struct {
	key, name, prompt string
	start             time.Time
	gens              int
	lastText          string
	tags              map[string]bool
	emitted           bool
}

type genState struct {
	key            string
	step           int
	ctx            recCtx
	start          time.Time
	model          string
	in, cache, out int64
	input, output  []event.Part
}

type toolState struct {
	name          string
	args          json.RawMessage
	planStep, idx int
	start         time.Time
	ctx           recCtx
}

// Parser is the transcript state machine of one conversation. Until it knows
// where the conversation goes (a sub-agent's parent turn, a main
// conversation's working directory) it holds raw lines and emits nothing.
type Parser struct {
	a          *agyAdapter
	brain, cid string

	resolved  bool
	held      []heldLine
	holdSince time.Time
	child     *placement // nil for a main conversation
	sess      event.Session

	skipped      int
	seg          segmenter
	turn         *turnState // main conversations only
	pendingInput []event.Part
	gen          *genState    // generation waiting for the next step as its end
	tools        []*toolState // tool calls of the last reply awaiting results, in order
	lastTS       time.Time

	// sub-agent root
	agentStart    time.Time
	agentInput    string
	agentLastText string
	agentEmitted  bool
}

var _ adapter.Parser = (*Parser)(nil)

func newParser(a *agyAdapter, brain, cid string) *Parser {
	return &Parser{
		a:     a,
		brain: brain,
		cid:   cid,
		sess:  event.Session{Agent: AgentName, SessionID: cid, Client: ClientName},
	}
}

// Skipped counts malformed lines and steps of unknown type.
func (p *Parser) Skipped() int { return p.skipped }

func (p *Parser) Feed(b []byte, now time.Time) []event.Record {
	if p.resolved {
		return p.feed(b, now)
	}
	p.held = append(p.held, heldLine{b: bytes.Clone(b), now: now})
	if p.holdSince.IsZero() {
		p.holdSince = now
	}
	return p.resolve(now, false)
}

// Tick retries the placement of held lines.
func (p *Parser) Tick(now time.Time) []event.Record {
	if p.resolved || len(p.held) == 0 {
		return nil
	}
	return p.resolve(now, false)
}

// Release emits the held lines of a conversation whose working directory is
// still unknown, without closing open state. A possible sub-agent whose
// placement is pending stays held: placing it elsewhere would change its
// span ids. Import calls it before discarding the parser of a live file.
func (p *Parser) Release() []event.Record {
	if p.resolved || len(p.held) == 0 {
		return nil
	}
	if _, _, err := p.a.placementOf(p.brain, p.cid, 0); err != nil {
		return nil
	}
	return p.resolve(time.Time{}, true)
}

func (p *Parser) Flush() []event.Record {
	var out []event.Record
	if !p.resolved && len(p.held) > 0 {
		out = p.resolve(time.Time{}, true)
	}
	if p.gen != nil {
		out = append(out, p.finalizeGen(p.lastTS)...)
	}
	out = append(out, p.incompleteTools()...)
	if p.child == nil {
		out = append(out, p.closeTurn()...)
	} else if !p.agentEmitted && !p.agentStart.IsZero() {
		out = append(out, p.agentRecord(p.lastTS))
	}
	return out
}

// resolve places the conversation and replays the held lines. A possible
// sub-agent waits for its link while live (giving up early would emit its
// steps under other span ids than a later replay); a main conversation waits
// at most cwdWait for its working directory. force places it as well as it
// can now.
func (p *Parser) resolve(now time.Time, force bool) []event.Record {
	pl, isChild, err := p.a.placementOf(p.brain, p.cid, 0)
	switch {
	case err == nil && isChild:
		p.child = &pl
		p.sess.SessionID = pl.root
		p.sess.Cwd = pl.cwd
	case err != nil && !force:
		return nil
	default:
		cwd := p.a.cwdOf(p.brain, p.cid)
		if cwd == "" && !force && now.Sub(p.holdSince) < cwdWait {
			return nil
		}
		p.sess.Cwd = cwd
	}
	p.resolved = true
	held := p.held
	p.held = nil
	var out []event.Record
	for _, h := range held {
		out = append(out, p.feed(h.b, h.now)...)
	}
	return out
}

func (p *Parser) feed(b []byte, now time.Time) []event.Record {
	var l line
	if err := json.Unmarshal(b, &l); err != nil {
		p.skipped++
		return nil
	}
	t := parseTS(l.CreatedAt)
	var out []event.Record
	// A pending generation ends when the next step starts.
	if p.gen != nil {
		out = append(out, p.finalizeGen(t)...)
	}
	if p.child == nil {
		if key, started := p.seg.next(p.cid, &l); started {
			out = append(out, p.closeTurn()...)
			p.startTurn(key, &l, t)
		}
	} else if p.agentStart.IsZero() {
		p.agentStart = t
	}
	switch l.Type {
	case typeUserInput:
		p.pendingInput = append(p.pendingInput, event.Part{Role: "user", Category: event.CategoryPrompt, Text: l.Content})
	case typeSystem:
		if p.child != nil && p.agentInput == "" {
			p.agentInput = messageBody(l.Content)
		}
		p.pendingInput = append(p.pendingInput, event.Part{Role: "system", Category: event.CategoryPrompt, Text: l.Content})
	case typeGeneric:
		out = append(out, p.handleResult(&l, t)...)
	case typePlanner:
		out = append(out, p.handlePlanner(&l, t, now)...)
	default:
		p.skipped++
	}
	if !t.IsZero() {
		p.lastTS = t
	}
	return out
}

// ctx returns the trace placement for observations created now.
func (p *Parser) ctx() recCtx {
	if p.child != nil {
		return recCtx{traceKey: p.child.traceKey, parentKey: "agent:" + p.cid}
	}
	if p.turn == nil {
		return recCtx{}
	}
	return recCtx{traceKey: p.turn.key, traceName: p.turn.name, parentKey: "turn:" + p.turn.key}
}

func (p *Parser) record(c recCtx, obs event.Observation) event.Record {
	return event.Record{Session: p.sess, TraceKey: c.traceKey, TraceName: c.traceName, Obs: obs}
}

func (p *Parser) startTurn(key string, l *line, t time.Time) {
	tr := &turnState{key: key, name: continuationName, start: t, tags: map[string]bool{}}
	if l.Type == typeUserInput {
		tr.prompt = userRequest(l.Content)
		tr.name = traceName(tr.prompt)
	}
	p.turn = tr
}

// closeTurn emits the current turn's root unless it was already emitted
// when its first loop ended.
func (p *Parser) closeTurn() []event.Record {
	tr := p.turn
	p.turn = nil
	if tr == nil {
		return nil
	}
	return p.turnRecord(tr, p.lastTS)
}

func (p *Parser) turnRecord(tr *turnState, end time.Time) []event.Record {
	if tr.emitted || tr.gens == 0 {
		return nil
	}
	tr.emitted = true
	if end.Before(tr.start) {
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
		Metadata: map[string]string{"conversation_id": p.cid},
		Tags:     tags,
	}
	return []event.Record{p.record(recCtx{traceKey: tr.key, traceName: tr.name}, obs)}
}

func (p *Parser) addTag(prefix, v string) {
	if v != "" && p.turn != nil {
		p.turn.tags[prefix+v] = true
	}
}

func (p *Parser) setLastText(s string) {
	if p.child != nil {
		p.agentLastText = s
	} else if p.turn != nil {
		p.turn.lastText = s
	}
}

func (p *Parser) handlePlanner(l *line, t, now time.Time) []event.Record {
	out := p.incompleteTools()
	c := p.ctx()
	g := &genState{
		key:   fmt.Sprintf("gen:%s", stepKey(p.cid, l.step())),
		step:  l.step(),
		ctx:   c,
		start: t,
		model: l.Model,
		in:    int64(l.InputTokens),
		cache: int64(l.CacheReadTokens),
		out:   int64(l.OutputTokens),
		input: p.pendingInput,
	}
	p.pendingInput = nil
	if l.Thinking != "" {
		g.output = append(g.output, event.Part{Role: "assistant", Category: event.CategoryThinking, Text: l.Thinking})
	}
	if l.Content != "" {
		g.output = append(g.output, event.Part{Role: "assistant", Category: event.CategoryAssistant, Text: l.Content})
		p.setLastText(l.Content)
	}
	for i, tc := range l.ToolCalls {
		g.output = append(g.output, event.Part{Role: "assistant", Category: event.CategoryToolInput, Text: tc.Name + " " + compactJSON(tc.Args)})
		p.tools = append(p.tools, &toolState{name: tc.Name, args: tc.Args, planStep: l.step(), idx: i, start: t, ctx: c})
		p.addTag("skill:", skillName(tc.Name, tc.Args))
	}
	if p.turn != nil {
		p.turn.gens++
	}
	p.addTag("model:", l.Model)
	p.gen = g
	if !l.endsLoop() {
		return out
	}
	end := wallClockEnd(t, now)
	out = append(out, p.finalizeGen(end)...)
	if p.child != nil {
		if !p.agentEmitted {
			out = append(out, p.agentRecord(end))
		}
	} else if p.turn != nil {
		out = append(out, p.turnRecord(p.turn, end)...)
	}
	return out
}

// wallClockEnd ends a loop's final generation at the time its line was read,
// which is when agy wrote it, unless that read is a late replay.
func wallClockEnd(start, now time.Time) time.Time {
	if !now.IsZero() && !now.Before(start) && now.Sub(start) <= wallClockMax {
		return now
	}
	return start
}

func (p *Parser) finalizeGen(end time.Time) []event.Record {
	g := p.gen
	if g == nil {
		return nil
	}
	p.gen = nil
	if end.IsZero() || end.Before(g.start) {
		end = g.start
	}
	obs := event.Observation{
		Kind:      event.KindGeneration,
		Key:       g.key,
		ParentKey: g.ctx.parentKey,
		Name:      g.model,
		Start:     g.start,
		End:       end,
		Input:     g.input,
		Output:    g.output,
		Model:     g.model,
		Usage: map[string]int64{
			"input":                       g.in,
			"output":                      g.out,
			"cache_read_input_tokens":     g.cache,
			"cache_creation_input_tokens": 0,
			"total":                       g.in + g.out + g.cache,
		},
		Metadata: map[string]string{
			"step_index":      strconv.Itoa(g.step),
			"conversation_id": p.cid,
			"context_tokens":  strconv.FormatInt(g.in+g.cache, 10),
		},
	}
	if obs.Name == "" {
		obs.Name = "generation"
	}
	return []event.Record{p.record(g.ctx, obs)}
}

// handleResult pairs a tool result with the oldest open call of the last
// reply: agy writes the results of a reply's calls in call order.
func (p *Parser) handleResult(l *line, t time.Time) []event.Record {
	text := stripTimes(l.Content)
	var ts *toolState
	if len(p.tools) > 0 {
		ts, p.tools = p.tools[0], p.tools[1:]
	}
	name := "unknown"
	if ts != nil {
		name = ts.name
	}
	p.pendingInput = append(p.pendingInput, event.Part{Role: "tool", Category: event.CategoryToolOutput, Text: "[" + name + "] " + text})
	if ts == nil {
		return nil
	}
	start, end := toolTimes(l.Content)
	if start.IsZero() {
		start = ts.start
	}
	if end.IsZero() {
		end = t
	}
	if end.Before(start) {
		end = start
	}
	obs := p.toolObs(ts, fmt.Sprintf("tool:%s", stepKey(p.cid, l.step())), start, end)
	obs.Output = []event.Part{{Role: "tool", Category: event.CategoryToolOutput, Text: text}}
	obs.Metadata["step_index"] = strconv.Itoa(l.step())
	switch l.Status {
	case "ERROR":
		obs.Level = "ERROR"
		obs.StatusMessage = text // the pipeline redacts, then cuts it
	case "RUNNING":
		obs.Metadata["status"] = "RUNNING"
	}
	if ts.name == "invoke_subagent" {
		if id := spawnedSubagent(l.Content); id != "" {
			obs.Metadata["subagent_conversation_id"] = id
		}
	}
	return []event.Record{p.record(ts.ctx, obs)}
}

// incompleteTools emits the open tool calls that never got a result.
func (p *Parser) incompleteTools() []event.Record {
	var out []event.Record
	for _, ts := range p.tools {
		end := p.lastTS
		if end.Before(ts.start) {
			end = ts.start
		}
		obs := p.toolObs(ts, fmt.Sprintf("tool:%s.%d", stepKey(p.cid, ts.planStep), ts.idx), ts.start, end)
		obs.Level = "WARNING"
		obs.StatusMessage = incompleteTool
		out = append(out, p.record(ts.ctx, obs))
	}
	p.tools = nil
	return out
}

func (p *Parser) toolObs(ts *toolState, key string, start, end time.Time) event.Observation {
	return event.Observation{
		Kind:      event.KindTool,
		Key:       key,
		ParentKey: ts.ctx.parentKey,
		Name:      spanName(ts.name, ts.args),
		Start:     start,
		End:       end,
		Input:     []event.Part{{Role: "assistant", Category: event.CategoryToolInput, Text: compactJSON(ts.args)}},
		Metadata:  map[string]string{"tool_name": ts.name, "conversation_id": p.cid},
	}
}

func (p *Parser) agentRecord(end time.Time) event.Record {
	p.agentEmitted = true
	c := p.child
	if end.Before(p.agentStart) {
		end = p.agentStart
	}
	name := "agent:subagent"
	if c.typeName != "" {
		name = "agent:" + c.typeName
	}
	md := map[string]string{"conversation_id": p.cid, "parent_conversation_id": c.parentCID}
	if c.role != "" {
		md["role"] = c.role
	}
	obs := event.Observation{
		Kind:      event.KindAgent,
		Key:       "agent:" + p.cid,
		ParentKey: fmt.Sprintf("tool:%s", stepKey(c.parentCID, c.spawnStep)),
		Name:      name,
		Start:     p.agentStart,
		End:       end,
		Input:     parts("user", event.CategoryPrompt, p.agentInput),
		Output:    parts("assistant", event.CategoryAssistant, p.agentLastText),
		Metadata:  md,
	}
	return p.record(recCtx{traceKey: c.traceKey}, obs)
}

// spanName is "skill:<name>" for a call that loads a SKILL.md, else "tool:<name>".
func spanName(tool string, args json.RawMessage) string {
	if s := skillName(tool, args); s != "" {
		return "skill:" + s
	}
	return "tool:" + tool
}

func parts(role string, c event.Category, text string) []event.Part {
	if text == "" {
		return nil
	}
	return []event.Part{{Role: role, Category: c, Text: text}}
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
	if r := []rune(s); len(r) > traceNameRunes {
		return string(r[:traceNameRunes])
	}
	return s
}
