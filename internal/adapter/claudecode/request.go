package claudecode

import (
	"bytes"
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
)

// shapeSpec is the decoded api-request-shape: the system prompt and tool
// definitions sent with every request of that shape.
type shapeSpec struct {
	system   []event.Part
	tools    []event.Part // one part per tool definition
	names    []string
	sysChars int
}

// parseShape decodes a shape entry. Unknown fields are ignored, so a newer
// Claude Code version still yields whatever it understands.
func parseShape(raw json.RawMessage) *shapeSpec {
	var s struct {
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	sp := &shapeSpec{}
	for _, p := range s.System {
		if p.Text == "" {
			continue
		}
		sp.system = append(sp.system, event.Part{Role: "system", Category: event.CategorySystem, Text: p.Text})
		sp.sysChars += len([]rune(p.Text))
	}
	for _, t := range s.Tools {
		var head struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(t, &head)
		sp.names = append(sp.names, head.Name)
		sp.tools = append(sp.tools, event.Part{Role: "tool", Category: event.CategoryTools, Text: compactJSON(t)})
	}
	return sp
}

// handleShape stores a shape for the requests that reference it.
func (p *Parser) handleShape(e *entry) []event.Record {
	if e.ShapeHash == "" || len(e.Shape) == 0 {
		return nil
	}
	if _, ok := p.shapes[e.ShapeHash]; ok {
		return nil
	}
	if sp := parseShape(e.Shape); sp != nil {
		p.shapes[e.ShapeHash] = sp
	}
	return nil
}

// handleRequest emits one request span per trace carrying the system prompt
// and tool definitions. A repeated shape in the same trace is skipped.
func (p *Parser) handleRequest(e *entry, t time.Time) []event.Record {
	c := p.ctx()
	if c.traceKey == "" {
		return nil
	}
	key := "req:" + e.ShapeHash
	if e.ShapeHash == "" {
		key = "req:" + e.ID
	}
	if dedup := c.traceKey + "|" + key; p.reqEmitted[dedup] {
		return nil
	} else {
		p.reqEmitted[dedup] = true
	}

	start := t
	if start.IsZero() {
		start = p.lastTS
	}
	sp := p.shapes[e.ShapeHash]
	model, md := requestMeta(e, sp)
	obs := event.Observation{
		Kind: event.KindRequest, Key: key, ParentKey: c.parentKey,
		Start: start, End: start, Name: "request", Metadata: md,
	}
	if model != "" {
		obs.Name = "request: " + model
	}
	if sp != nil {
		obs.Input, obs.Output = sp.system, sp.tools
	}
	return []event.Record{p.record(c, obs)}
}

// requestMeta builds a request span's metadata and model name.
func requestMeta(e *entry, sp *shapeSpec) (string, map[string]string) {
	md := map[string]string{}
	putIf(md, "shape_hash", e.ShapeHash)
	putIf(md, "request_id", e.ID)
	putIf(md, "query_source", e.QuerySource)
	model := ""
	if pr := e.Params; pr != nil {
		model = pr.Model
		if pr.MaxTokens > 0 {
			md["max_tokens"] = strconv.Itoa(pr.MaxTokens)
		}
		putJSON(md, "thinking", pr.Thinking)
		putJSON(md, "output_config", pr.OutputConfig)
		if len(pr.Betas) > 0 {
			md["betas"] = strings.Join(pr.Betas, ",")
		}
	}
	putIf(md, "request_model", model)
	if sp != nil {
		md["system_chars"] = strconv.Itoa(sp.sysChars)
		md["tools_count"] = strconv.Itoa(len(sp.tools))
		md["tools_names"] = strings.Join(sp.names, ",")
	}
	return model, md
}

// handleBlob feeds a system message body into the next generation's input.
// Claude Code writes hook context and plugin instructions as system messages,
// not as transcript entries. Token-reminder noise is skipped.
func (p *Parser) handleBlob(e *entry) []event.Record {
	if e.Hash != "" {
		if p.seenBlobs[e.Hash] {
			return nil
		}
		p.seenBlobs[e.Hash] = true
	}
	m := e.Message
	if m == nil || m.Role != "system" {
		return nil
	}
	text := contentText(m.Content)
	if text == "" || isTokenReminder(text) {
		return nil
	}
	p.pendingInput = append(p.pendingInput, event.Part{Role: "system", Category: event.CategorySystem, Text: text})
	return nil
}

func isTokenReminder(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "<total_tokens>")
}

var skillDirMarker = "Base directory for this skill:"

// injectedSkill returns the skill name of an isMeta user message that loads
// a skill body ("Base directory for this skill: …/skills/<name>"), or "".
func injectedSkill(text string) string {
	_, rest, ok := strings.Cut(text, skillDirMarker)
	if !ok {
		return ""
	}
	rest = strings.TrimSpace(rest)
	dir := strings.Fields(rest)
	if len(dir) == 0 {
		return ""
	}
	p := strings.TrimRight(dir[0], "/")
	p = strings.TrimSuffix(p, "/SKILL.md")
	name := path.Base(p)
	if name == "." || name == "/" || name == "" {
		return ""
	}
	return name
}

// handleMeta handles an isMeta user message: skill bodies become their own
// span, other injected context still feeds the next generation's input.
func (p *Parser) handleMeta(e *entry, t time.Time) []event.Record {
	m := e.Message
	if m == nil {
		return nil
	}
	text := contentText(m.Content)
	if text == "" {
		return nil
	}
	part := event.Part{Role: "system", Category: event.CategorySystem, Text: text}
	p.pendingInput = append(p.pendingInput, part)

	name := injectedSkill(text)
	c := p.ctx()
	if name == "" || c.traceKey == "" || e.UUID == "" {
		return nil
	}
	obs := event.Observation{
		Kind:      event.KindSkill,
		Key:       "skill:" + e.UUID,
		ParentKey: c.parentKey,
		Name:      "skill: " + name,
		Start:     t,
		End:       t,
		Input:     []event.Part{part},
		Metadata:  map[string]string{"skill": name, "source": "injected"},
	}
	return []event.Record{p.record(c, obs)}
}

// putJSON records raw JSON under k unless it is empty or null.
func putJSON(m map[string]string, k string, raw json.RawMessage) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return
	}
	m[k] = compactJSON(raw)
}
