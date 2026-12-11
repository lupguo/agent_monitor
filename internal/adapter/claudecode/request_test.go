package claudecode

import (
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
)

// feedLines feeds raw transcript lines to a parser for the main fixture path.
func feedLines(t *testing.T, lines ...string) []event.Record {
	t.Helper()
	p := openParser(t, mainFixture)
	var recs []event.Record
	now := baseNow
	for _, l := range lines {
		recs = append(recs, p.Feed([]byte(l), now)...)
		now = now.Add(10 * time.Millisecond)
	}
	recs = append(recs, p.Flush()...)
	return recs
}

const (
	promptLine = `{"type":"user","uuid":"u1","sessionId":"s1","promptId":"p1","cwd":"/r","timestamp":"2026-11-11T12:00:00Z","message":{"role":"user","content":"列出文件"}}`

	shapeLine = `{"type":"api-request-shape","sessionId":"s1","shapeHash":"sh1","shape":{"system":[{"type":"text","text":"SYS-A"},{"type":"text","text":"SYS-B"}],"tools":[{"name":"Bash","description":"run"},{"name":"Read","description":"read"}]}}`

	requestLine = `{"type":"api-request","id":"r1","sessionId":"s1","shapeHash":"sh1","querySource":"repl_main_thread","timestamp":"2026-11-11T12:00:01Z","params":{"model":"m1","max_tokens":8192,"thinking":{"type":"enabled"}}}`

	assistantLine = `{"type":"assistant","uuid":"a1","sessionId":"s1","message":{"id":"msg1","model":"m1","role":"assistant","content":[{"type":"text","text":"ok"}]},"timestamp":"2026-11-11T12:00:02Z"}`

	turnEndLine = `{"type":"system","subtype":"turn_duration","sessionId":"s1","durationMs":1000,"timestamp":"2026-11-11T12:00:03Z"}`
)

func TestRequestSpanCarriesSystemAndTools(t *testing.T) {
	recs := feedLines(t, promptLine, shapeLine, requestLine, assistantLine, turnEndLine)
	m := byKey(t, recs)

	r, ok := m["req:sh1"]
	if !ok {
		t.Fatalf("missing request span; keys=%v", keys(recs))
	}
	o := r.Obs
	if o.Kind != event.KindRequest {
		t.Errorf("kind = %q", o.Kind)
	}
	if o.ParentKey != "turn:p1" || r.TraceKey != "p1" {
		t.Errorf("placement = %q trace=%q", o.ParentKey, r.TraceKey)
	}
	if o.Name != "request: m1" {
		t.Errorf("name = %q", o.Name)
	}
	if len(o.Input) != 2 || o.Input[0].Text != "SYS-A" || o.Input[0].Category != event.CategorySystem {
		t.Errorf("input = %+v", o.Input)
	}
	if len(o.Output) != 2 || !strings.Contains(o.Output[0].Text, `"name":"Bash"`) ||
		o.Output[0].Category != event.CategoryTools {
		t.Errorf("output = %+v", o.Output)
	}
	for k, want := range map[string]string{
		"tools_count":   "2",
		"tools_names":   "Bash,Read",
		"system_chars":  "10",
		"request_model": "m1",
		"shape_hash":    "sh1",
		"request_id":    "r1",
		"max_tokens":    "8192",
	} {
		if got := o.Metadata[k]; got != want {
			t.Errorf("metadata[%s] = %q, want %q", k, got, want)
		}
	}
}

func TestRequestSpanEmittedOncePerTrace(t *testing.T) {
	second := `{"type":"api-request","id":"r2","sessionId":"s1","shapeHash":"sh1","timestamp":"2026-11-11T12:00:02Z","params":{"model":"m1"}}`
	recs := feedLines(t, promptLine, shapeLine, requestLine, second, assistantLine, turnEndLine)
	n := 0
	for _, r := range recs {
		if r.Obs.Key == "req:sh1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("request span emitted %d times, want 1", n)
	}
}

func TestSystemBlobFeedsGenerationInput(t *testing.T) {
	blob := `{"type":"api-request-blob","sessionId":"s1","hash":"h1","message":{"role":"system","content":"AI314 宪法"}}`
	noise := `{"type":"api-request-blob","sessionId":"s1","hash":"h2","message":{"role":"system","content":"<total_tokens>\n123 tokens left\n</total_tokens>"}}`
	recs := feedLines(t, promptLine, blob, noise, assistantLine, turnEndLine)
	m := byKey(t, recs)
	g := m["gen:msg1"].Obs
	var joined []string
	for _, p := range g.Input {
		joined = append(joined, p.Text)
	}
	got := strings.Join(joined, "|")
	if !strings.Contains(got, "AI314 宪法") {
		t.Errorf("generation input = %q", got)
	}
	if strings.Contains(got, "tokens left") {
		t.Errorf("token reminder kept: %q", got)
	}
	if g.Input[len(g.Input)-1].Category != event.CategorySystem {
		t.Errorf("system part category = %q", g.Input[len(g.Input)-1].Category)
	}
}

func TestInjectedSkillBecomesSkillSpan(t *testing.T) {
	skill := `{"type":"user","uuid":"sk1","sessionId":"s1","promptId":"p1","isMeta":true,"timestamp":"2026-11-11T12:00:00.500Z","message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /x/skills/brainstorming"}]}}`
	recs := feedLines(t, promptLine, skill, assistantLine, turnEndLine)
	m := byKey(t, recs)
	r, ok := m["skill:sk1"]
	if !ok {
		t.Fatalf("missing skill span; keys=%v", keys(recs))
	}
	if r.Obs.Kind != event.KindSkill || r.Obs.Name != "skill: brainstorming" {
		t.Errorf("skill = %+v", r.Obs)
	}
	if r.Obs.ParentKey != "turn:p1" || r.TraceKey != "p1" {
		t.Errorf("placement = %q/%q", r.Obs.ParentKey, r.TraceKey)
	}
	if len(r.Obs.Input) != 1 || !strings.Contains(r.Obs.Input[0].Text, "Base directory") {
		t.Errorf("input = %+v", r.Obs.Input)
	}
	if r.Obs.Metadata["skill"] != "brainstorming" {
		t.Errorf("metadata = %v", r.Obs.Metadata)
	}
}

func TestMetaContextStillFeedsGenerationInput(t *testing.T) {
	meta := `{"type":"user","uuid":"m1x","sessionId":"s1","promptId":"p1","isMeta":true,"timestamp":"2026-11-11T12:00:00.500Z","message":{"role":"user","content":"项目约定：使用 gofmt"}}`
	recs := feedLines(t, promptLine, meta, assistantLine, turnEndLine)
	m := byKey(t, recs)
	var got string
	for _, p := range m["gen:msg1"].Obs.Input {
		got += p.Text + "|"
	}
	if !strings.Contains(got, "项目约定") {
		t.Errorf("generation input = %q", got)
	}
}

func TestRequestSpanWithoutShapeStillEmitted(t *testing.T) {
	req := `{"type":"api-request","id":"r9","sessionId":"s1","shapeHash":"missing","timestamp":"2026-11-11T12:00:01Z","params":{"model":"m2"}}`
	recs := feedLines(t, promptLine, req, assistantLine, turnEndLine)
	m := byKey(t, recs)
	r, ok := m["req:missing"]
	if !ok {
		t.Fatalf("missing request span; keys=%v", keys(recs))
	}
	if len(r.Obs.Input) != 0 || len(r.Obs.Output) != 0 {
		t.Errorf("unexpected content: %+v", r.Obs)
	}
	if r.Obs.Metadata["request_model"] != "m2" || r.Obs.Metadata["tools_count"] != "" {
		t.Errorf("metadata = %v", r.Obs.Metadata)
	}
}

func TestSameShapeAcrossTurnsEmitsOneSpanPerTrace(t *testing.T) {
	secondPrompt := `{"type":"user","uuid":"u2","sessionId":"s1","promptId":"p2","cwd":"/r","timestamp":"2026-11-11T12:01:00Z","message":{"role":"user","content":"再来"}}`
	secondReq := `{"type":"api-request","id":"r2","sessionId":"s1","shapeHash":"sh1","timestamp":"2026-11-11T12:01:01Z","params":{"model":"m1"}}`
	secondAsst := `{"type":"assistant","uuid":"a2","sessionId":"s1","message":{"id":"msg2","model":"m1","role":"assistant","content":[{"type":"text","text":"ok"}]},"timestamp":"2026-11-11T12:01:02Z"}`
	recs := feedLines(t, promptLine, shapeLine, requestLine, assistantLine, turnEndLine,
		secondPrompt, secondReq, secondAsst, turnEndLine)
	var traces []string
	for _, r := range recs {
		if r.Obs.Key == "req:sh1" {
			traces = append(traces, r.TraceKey)
		}
	}
	if len(traces) != 2 || traces[0] == traces[1] {
		t.Fatalf("request traces = %v, want one per turn", traces)
	}
}
