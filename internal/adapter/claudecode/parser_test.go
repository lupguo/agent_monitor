package claudecode

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/event"
)

var (
	mainFixture = filepath.Join("testdata", "projects", "-tmp-repo", "s1.jsonl")
	subFixture  = filepath.Join("testdata", "projects", "-tmp-repo", "s1", "subagents", "agent-aa1.jsonl")
	baseNow     = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, "2026-11-11T"+s+"Z")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func readLines(t *testing.T, path string) [][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func openParser(t *testing.T, path string) adapter.Parser {
	t.Helper()
	p, err := New([]Dir{{Path: "/unused"}}).NewParser(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// feedAll feeds every line of path with now advancing 10ms per line, then Flushes.
func feedAll(t *testing.T, path string) ([]event.Record, adapter.Parser) {
	t.Helper()
	p := openParser(t, path)
	var recs []event.Record
	now := baseNow
	for _, l := range readLines(t, path) {
		recs = append(recs, p.Feed(l, now)...)
		now = now.Add(10 * time.Millisecond)
	}
	recs = append(recs, p.Flush()...)
	return recs, p
}

func byKey(t *testing.T, recs []event.Record) map[string]event.Record {
	t.Helper()
	m := map[string]event.Record{}
	for _, r := range recs {
		if _, dup := m[r.Obs.Key]; dup {
			t.Errorf("duplicate record %q", r.Obs.Key)
		}
		m[r.Obs.Key] = r
	}
	return m
}

func keys(recs []event.Record) []string {
	var ks []string
	for _, r := range recs {
		ks = append(ks, r.Obs.Key)
	}
	return ks
}

func TestMainTurn(t *testing.T) {
	recs, p := feedAll(t, mainFixture)
	m := byKey(t, recs)

	want := []string{"gen:msg_1", "gen:msg_2", "gen:msg_3", "tool:toolu_1", "tool:toolu_2", "turn:p1"}
	if len(m) != len(want) {
		t.Fatalf("keys = %v, want %v", keys(recs), want)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing %q in %v", k, keys(recs))
		}
	}
	if last := recs[len(recs)-1].Obs.Key; last != "turn:p1" {
		t.Errorf("last record = %q, want turn:p1", last)
	}

	wantSess := event.Session{Agent: "claude-code", SessionID: "s1", Cwd: "/tmp/repo", GitBranch: "main"}
	for _, r := range recs {
		if r.TraceKey != "p1" || r.TraceName != "列出文件" {
			t.Errorf("%s: trace = %q/%q", r.Obs.Key, r.TraceKey, r.TraceName)
		}
		if r.Session != wantSess {
			t.Errorf("%s: session = %+v", r.Obs.Key, r.Session)
		}
	}

	g1 := m["gen:msg_1"].Obs
	if g1.Kind != event.KindGeneration || g1.Model != "claude-opus-5-5" || g1.Name != "claude-opus-5-5" {
		t.Errorf("gen1 kind/model/name = %q/%q/%q", g1.Kind, g1.Model, g1.Name)
	}
	wantUsage := map[string]int64{"input": 10, "output": 20, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 50, "total": 180}
	if !reflect.DeepEqual(g1.Usage, wantUsage) {
		t.Errorf("gen1 usage = %v", g1.Usage)
	}
	if g1.Metadata["thinking_tokens"] != "8" || g1.Metadata["context_tokens"] != "160" {
		t.Errorf("gen1 metadata = %v", g1.Metadata)
	}
	if g1.Metadata["message_id"] != "msg_1" || g1.Metadata["stop_reason"] != "tool_use" ||
		g1.Metadata["requested_model"] != "claude-opus-5-5[1m]" || g1.Metadata["claude_version"] != "2.1.0" {
		t.Errorf("gen1 metadata = %v", g1.Metadata)
	}
	if !g1.Start.Equal(ts(t, "10:00:00")) || !g1.End.Equal(ts(t, "10:00:03")) {
		t.Errorf("gen1 times = %v..%v", g1.Start, g1.End)
	}
	if want := []event.Part{{Role: "user", Category: event.CategoryPrompt, Text: "列出文件"}}; !reflect.DeepEqual(g1.Input, want) {
		t.Errorf("gen1 input = %+v", g1.Input)
	}
	wantOut := []event.Part{
		{Role: "assistant", Category: event.CategoryThinking, Text: "think"},
		{Role: "assistant", Category: event.CategoryToolInput, Text: `Bash {"command":"ls"}`},
	}
	if !reflect.DeepEqual(g1.Output, wantOut) {
		t.Errorf("gen1 output = %+v", g1.Output)
	}
	if g1.ParentKey != "turn:p1" {
		t.Errorf("gen1 parent = %q", g1.ParentKey)
	}

	t1 := m["tool:toolu_1"].Obs
	if t1.Kind != event.KindTool || t1.Name != "tool:Bash" || t1.ParentKey != "turn:p1" {
		t.Errorf("tool1 = %+v", t1)
	}
	if !t1.Start.Equal(ts(t, "10:00:03")) || !t1.End.Equal(ts(t, "10:00:04")) {
		t.Errorf("tool1 times = %v..%v", t1.Start, t1.End)
	}
	if len(t1.Output) != 1 || t1.Output[0].Text != "a.txt\nb.txt" || t1.Output[0].Category != event.CategoryToolOutput {
		t.Errorf("tool1 output = %+v", t1.Output)
	}
	if t1.Metadata["tool_use_id"] != "toolu_1" || t1.Metadata["tool_name"] != "Bash" || t1.Level != "" {
		t.Errorf("tool1 metadata/level = %v/%q", t1.Metadata, t1.Level)
	}

	g2 := m["gen:msg_2"].Obs
	if g2.Metadata["skill"] != "superpowers:brainstorming" {
		t.Errorf("gen2 metadata = %v", g2.Metadata)
	}
	if want := []event.Part{{Role: "tool", Category: event.CategoryToolOutput, Text: "[Bash] a.txt\nb.txt"}}; !reflect.DeepEqual(g2.Input, want) {
		t.Errorf("gen2 input = %+v", g2.Input)
	}

	t2 := m["tool:toolu_2"].Obs
	if t2.Name != "mcp:plugin_context7_context7/query-docs" || t2.Level != "ERROR" || t2.StatusMessage != "boom" {
		t.Errorf("tool2 = %q/%q/%q", t2.Name, t2.Level, t2.StatusMessage)
	}

	turn := m["turn:p1"].Obs
	if turn.Kind != event.KindTurn || turn.Name != "turn" || turn.ParentKey != "" {
		t.Errorf("turn kind/name/parent = %q/%q/%q", turn.Kind, turn.Name, turn.ParentKey)
	}
	if !turn.Start.Equal(ts(t, "10:00:00")) || !turn.End.Equal(ts(t, "10:00:09.5")) {
		t.Errorf("turn times = %v..%v", turn.Start, turn.End)
	}
	if want := []event.Part{{Role: "user", Category: event.CategoryPrompt, Text: "列出文件"}}; !reflect.DeepEqual(turn.Input, want) {
		t.Errorf("turn input = %+v", turn.Input)
	}
	if len(turn.Output) != 1 || turn.Output[0].Text != "有 a.txt 和 b.txt" {
		t.Errorf("turn output = %+v", turn.Output)
	}
	if want := []string{"mcp:plugin_context7_context7", "model:claude-opus-5-5", "skill:superpowers:brainstorming"}; !reflect.DeepEqual(turn.Tags, want) {
		t.Errorf("turn tags = %v", turn.Tags)
	}
	if turn.Metadata["duration_ms"] != "9500" || turn.Metadata["prompt_id"] != "p1" ||
		turn.Metadata["prompt_source"] != "typed" || turn.Metadata["entrypoint"] != "cli" ||
		turn.Metadata["permission_mode"] != "default" {
		t.Errorf("turn metadata = %v", turn.Metadata)
	}

	sk, ok := p.(interface{ Skipped() int })
	if !ok {
		t.Fatal("parser does not expose Skipped()")
	}
	if sk.Skipped() != 2 {
		t.Errorf("Skipped() = %d, want 2", sk.Skipped())
	}
}

func TestGenerationFinalizesOnNextMessage(t *testing.T) {
	lines := readLines(t, mainFixture)
	p := openParser(t, mainFixture)
	t0 := baseNow
	for _, l := range lines[:3] {
		if recs := p.Feed(l, t0); len(recs) != 0 {
			t.Fatalf("unexpected records while feeding: %v", keys(recs))
		}
	}
	if recs := p.Tick(t0.Add(10 * time.Second)); len(recs) != 0 {
		t.Fatalf("Tick(+10s) = %v, want none", keys(recs))
	}
	recs := p.Feed(lines[3], t0.Add(11*time.Second))
	if got := keys(recs); !reflect.DeepEqual(got, []string{"tool:toolu_1"}) {
		t.Fatalf("feed line 4 = %v, want [tool:toolu_1]", got)
	}
	recs = p.Feed(lines[4], t0.Add(12*time.Second))
	if got := keys(recs); !reflect.DeepEqual(got, []string{"gen:msg_1"}) {
		t.Fatalf("feed line 5 = %v, want [gen:msg_1]", got)
	}
	g := recs[0].Obs
	wantOut := []event.Part{
		{Role: "assistant", Category: event.CategoryThinking, Text: "think"},
		{Role: "assistant", Category: event.CategoryToolInput, Text: `Bash {"command":"ls"}`},
	}
	if !reflect.DeepEqual(g.Output, wantOut) {
		t.Errorf("gen output = %+v", g.Output)
	}
	if g.Usage["output"] != 20 || g.Usage["total"] != 180 {
		t.Errorf("gen usage = %v, want line 3 usage", g.Usage)
	}
}

func TestInterleavedToolResult(t *testing.T) {
	const c = `"sessionId":"s1","cwd":"/tmp/repo","gitBranch":"main"`
	lines := []string{
		`{"type":"user","uuid":"u1","promptId":"p1",` + c + `,"timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant",` + c + `,"timestamp":"2026-11-11T10:00:01Z","message":{"id":"msg_p","model":"m","content":[{"type":"tool_use","id":"toolu_a","name":"Read","input":{"f":"a"}}],"usage":{"input_tokens":1,"output_tokens":3}}}`,
		`{"type":"user",` + c + `,"timestamp":"2026-11-11T10:00:02Z","toolUseResult":{},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"A"}]}}`,
		`{"type":"assistant",` + c + `,"timestamp":"2026-11-11T10:00:03Z","message":{"id":"msg_p","model":"m","content":[{"type":"tool_use","id":"toolu_b","name":"Read","input":{"f":"b"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":9}}}`,
		`{"type":"user",` + c + `,"timestamp":"2026-11-11T10:00:04Z","toolUseResult":{},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_b","content":"B"}]}}`,
		`{"type":"assistant",` + c + `,"timestamp":"2026-11-11T10:00:05Z","message":{"id":"msg_q","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`,
	}
	p := openParser(t, mainFixture)
	var recs []event.Record
	for _, l := range lines {
		recs = append(recs, p.Feed([]byte(l), baseNow)...)
	}
	recs = append(recs, p.Flush()...)
	m := byKey(t, recs)

	gp, ok := m["gen:msg_p"]
	if !ok {
		t.Fatalf("missing gen:msg_p in %v", keys(recs))
	}
	wantOut := []event.Part{
		{Role: "assistant", Category: event.CategoryToolInput, Text: `Read {"f":"a"}`},
		{Role: "assistant", Category: event.CategoryToolInput, Text: `Read {"f":"b"}`},
	}
	if !reflect.DeepEqual(gp.Obs.Output, wantOut) {
		t.Errorf("gen:msg_p output = %+v", gp.Obs.Output)
	}
	if gp.Obs.Usage["output"] != 9 {
		t.Errorf("gen:msg_p usage = %v, want last line's", gp.Obs.Usage)
	}
	wantIn := []event.Part{
		{Role: "tool", Category: event.CategoryToolOutput, Text: "[Read] A"},
		{Role: "tool", Category: event.CategoryToolOutput, Text: "[Read] B"},
	}
	if got := m["gen:msg_q"].Obs.Input; !reflect.DeepEqual(got, wantIn) {
		t.Errorf("gen:msg_q input = %+v", got)
	}
	for _, k := range []string{"tool:toolu_a", "tool:toolu_b", "turn:p1"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q in %v", k, keys(recs))
		}
	}
}

func TestFlushIncompleteTool(t *testing.T) {
	lines := readLines(t, mainFixture)
	p := openParser(t, mainFixture)
	for _, l := range lines[:3] {
		p.Feed(l, baseNow)
	}
	recs := p.Flush()
	if got := keys(recs); !reflect.DeepEqual(got, []string{"gen:msg_1", "tool:toolu_1", "turn:p1"}) {
		t.Fatalf("Flush = %v", got)
	}
	tool := recs[1].Obs
	if tool.Level != "WARNING" || tool.StatusMessage != "incomplete: no tool_result" || !tool.End.Equal(ts(t, "10:00:03")) {
		t.Errorf("tool = %q/%q/%v", tool.Level, tool.StatusMessage, tool.End)
	}
}

func TestTurnWithoutGenerationNotEmitted(t *testing.T) {
	p := openParser(t, mainFixture)
	var recs []event.Record
	recs = append(recs, p.Feed([]byte(`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"s1","timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":"first"}}`), baseNow)...)
	recs = append(recs, p.Feed([]byte(`{"type":"user","uuid":"u2","promptId":"p2","sessionId":"s1","timestamp":"2026-11-11T10:00:05Z","message":{"role":"user","content":"second"}}`), baseNow)...)
	recs = append(recs, p.Flush()...)
	for _, r := range recs {
		if r.Obs.Kind == event.KindTurn {
			t.Errorf("unexpected turn record %q", r.Obs.Key)
		}
	}
}

func TestSubagent(t *testing.T) {
	recs, _ := feedAll(t, subFixture)
	m := byKey(t, recs)
	if len(m) != 2 {
		t.Fatalf("keys = %v", keys(recs))
	}
	g, ok := m["gen:msg_s1"]
	if !ok {
		t.Fatalf("missing gen:msg_s1 in %v", keys(recs))
	}
	if g.Obs.ParentKey != "agent:aa1" || g.TraceKey != "p1" || g.TraceName != "" {
		t.Errorf("gen = parent %q trace %q/%q", g.Obs.ParentKey, g.TraceKey, g.TraceName)
	}
	a, ok := m["agent:aa1"]
	if !ok {
		t.Fatalf("missing agent:aa1 in %v", keys(recs))
	}
	o := a.Obs
	if o.Kind != event.KindAgent || o.ParentKey != "tool:toolu_9" || o.Name != "agent:general-purpose" {
		t.Errorf("agent kind/parent/name = %q/%q/%q", o.Kind, o.ParentKey, o.Name)
	}
	if len(o.Input) != 1 || o.Input[0].Text != "review it" || len(o.Output) != 1 || o.Output[0].Text != "done" {
		t.Errorf("agent io = %+v / %+v", o.Input, o.Output)
	}
	if !o.Start.Equal(ts(t, "10:01:00")) || !o.End.Equal(ts(t, "10:01:05")) {
		t.Errorf("agent times = %v..%v", o.Start, o.End)
	}
	if a.TraceKey != "p1" || a.TraceName != "" {
		t.Errorf("agent trace = %q/%q", a.TraceKey, a.TraceName)
	}
}

// TestContinuationTurn pins R10: an assistant reply after a turn ended with
// no new prompt opens an implicit turn keyed by the assistant entry's uuid.
func TestContinuationTurn(t *testing.T) {
	const c = `"sessionId":"s1","cwd":"/tmp/repo","gitBranch":"main"`
	lines := []string{
		`{"type":"user","uuid":"u1","promptId":"p1",` + c + `,"timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","uuid":"a1",` + c + `,"timestamp":"2026-11-11T10:00:01Z","message":{"id":"msg_a","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"y1",` + c + `,"durationMs":1000,"timestamp":"2026-11-11T10:00:01.5Z"}`,
		`{"type":"user","uuid":"m1","isMeta":true,` + c + `,"timestamp":"2026-11-11T10:00:02Z","message":{"role":"user","content":"<local-command-stdout>x</local-command-stdout>"}}`,
		`{"type":"assistant","uuid":"a2",` + c + `,"timestamp":"2026-11-11T10:00:03Z","message":{"id":"msg_b","model":"m","content":[{"type":"tool_use","id":"toolu_c","name":"Bash","input":{"command":"ls"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"user","uuid":"u2",` + c + `,"timestamp":"2026-11-11T10:00:04Z","toolUseResult":{},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_c","content":"x"}]}}`,
		`{"type":"assistant","uuid":"a3",` + c + `,"timestamp":"2026-11-11T10:00:05Z","message":{"id":"msg_c","model":"m","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"y2",` + c + `,"durationMs":3000,"timestamp":"2026-11-11T10:00:05.5Z"}`,
	}
	p := openParser(t, mainFixture)
	var recs []event.Record
	for _, l := range lines {
		recs = append(recs, p.Feed([]byte(l), baseNow)...)
	}
	recs = append(recs, p.Flush()...)
	m := byKey(t, recs)
	for _, k := range []string{"gen:msg_b", "gen:msg_c", "tool:toolu_c"} {
		r, ok := m[k]
		if !ok {
			t.Fatalf("missing %q in %v", k, keys(recs))
		}
		if r.TraceKey != "a2" || r.Obs.ParentKey != "turn:a2" || r.TraceName != "(continuation)" {
			t.Errorf("%s: trace %q/%q parent %q", k, r.TraceKey, r.TraceName, r.Obs.ParentKey)
		}
	}
	root, ok := m["turn:a2"]
	if !ok {
		t.Fatalf("missing turn:a2 in %v", keys(recs))
	}
	if root.TraceKey != "a2" || root.Obs.Input != nil || !root.Obs.Start.Equal(ts(t, "10:00:03")) || !root.Obs.End.Equal(ts(t, "10:00:05.5")) {
		t.Errorf("turn:a2 = trace %q input %+v times %v..%v", root.TraceKey, root.Obs.Input, root.Obs.Start, root.Obs.End)
	}
	for _, r := range recs {
		if r.TraceKey == "" {
			t.Errorf("%s has empty TraceKey", r.Obs.Key)
		}
	}
}

// TestGenerationStart pins R12: a generation starts at the last user entry
// before it, not at entries written after the fact (attachments etc.), and
// never after its first line.
func TestGenerationStart(t *testing.T) {
	const c = `"sessionId":"s1","cwd":"/tmp/repo","gitBranch":"main"`
	t.Run("attachment after tool_result", func(t *testing.T) {
		lines := []string{
			`{"type":"user","uuid":"u1","promptId":"p1",` + c + `,"timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":"go"}}`,
			`{"type":"assistant","uuid":"a1",` + c + `,"timestamp":"2026-11-11T10:00:01Z","message":{"id":"msg_a","model":"m","content":[{"type":"tool_use","id":"toolu_a","name":"Read","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"user","uuid":"u2",` + c + `,"timestamp":"2026-11-11T10:00:02Z","toolUseResult":{},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"A"}]}}`,
			`{"type":"attachment","uuid":"at1",` + c + `,"timestamp":"2026-11-11T10:00:05Z","attachment":{"type":"x"}}`,
			`{"type":"file-history-delta",` + c + `,"timestamp":"2026-11-11T10:00:06Z"}`,
			`{"type":"assistant","uuid":"a2",` + c + `,"timestamp":"2026-11-11T10:00:03Z","message":{"id":"msg_b","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`,
		}
		p := openParser(t, mainFixture)
		var recs []event.Record
		for _, l := range lines {
			recs = append(recs, p.Feed([]byte(l), baseNow)...)
		}
		recs = append(recs, p.Flush()...)
		g := byKey(t, recs)["gen:msg_b"].Obs
		if !g.Start.Equal(ts(t, "10:00:02")) || !g.End.Equal(ts(t, "10:00:03")) {
			t.Errorf("gen:msg_b times = %v..%v, want 10:00:02..10:00:03", g.Start, g.End)
		}
	})
	t.Run("user entry later than first line", func(t *testing.T) {
		lines := []string{
			`{"type":"user","uuid":"u1","promptId":"p1",` + c + `,"timestamp":"2026-11-11T10:00:10Z","message":{"role":"user","content":"go"}}`,
			`{"type":"assistant","uuid":"a1",` + c + `,"timestamp":"2026-11-11T10:00:08Z","message":{"id":"msg_a","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`,
		}
		p := openParser(t, mainFixture)
		var recs []event.Record
		for _, l := range lines {
			recs = append(recs, p.Feed([]byte(l), baseNow)...)
		}
		recs = append(recs, p.Flush()...)
		g := byKey(t, recs)["gen:msg_a"].Obs
		if !g.Start.Equal(ts(t, "10:00:08")) {
			t.Errorf("gen:msg_a start = %v, want first line 10:00:08", g.Start)
		}
	})
}

// TestParserLeavesCutsToPipeline pins R13: the parser passes the trace name
// (one line, at most 500 runes) and the full error text on; the pipeline
// redacts them before cutting.
func TestParserLeavesCutsToPipeline(t *testing.T) {
	const c = `"sessionId":"s1","cwd":"/tmp/repo","gitBranch":"main"`
	prompt, _ := json.Marshal("第一行\n" + strings.Repeat("x", 600))
	errText, _ := json.Marshal(strings.Repeat("e", 300))
	lines := []string{
		`{"type":"user","uuid":"u1","promptId":"p1",` + c + `,"timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":` + string(prompt) + `}}`,
		`{"type":"assistant","uuid":"a1",` + c + `,"timestamp":"2026-11-11T10:00:01Z","message":{"id":"msg_a","model":"m","content":[{"type":"tool_use","id":"toolu_a","name":"Read","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"user","uuid":"u2",` + c + `,"timestamp":"2026-11-11T10:00:02Z","toolUseResult":{},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":` + string(errText) + `,"is_error":true}]}}`,
	}
	p := openParser(t, mainFixture)
	var recs []event.Record
	for _, l := range lines {
		recs = append(recs, p.Feed([]byte(l), baseNow)...)
	}
	tool := byKey(t, recs)["tool:toolu_a"]
	if want := "第一行 " + strings.Repeat("x", 496); tool.TraceName != want {
		t.Errorf("trace name = %q (%d runes), want %d runes", tool.TraceName, len([]rune(tool.TraceName)), len([]rune(want)))
	}
	if tool.Obs.StatusMessage != strings.Repeat("e", 300) {
		t.Errorf("status message %d runes, want full 300", len([]rune(tool.Obs.StatusMessage)))
	}
}

// TestSubagentMetaWrittenLate: Claude Code may write agent-<id>.meta.json
// after the transcript; the agent root still gets its type and parent tool.
func TestSubagentMetaWrittenLate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "projects", "-tmp-repo", "s1", "subagents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent-aa1.jsonl")
	p, err := New([]Dir{{Path: "/unused"}}).NewParser(path)
	if err != nil {
		t.Fatal(err)
	}
	var recs []event.Record
	for _, l := range readLines(t, subFixture) {
		recs = append(recs, p.Feed(l, baseNow)...)
	}
	meta, err := os.ReadFile(filepath.Join(filepath.Dir(subFixture), "agent-aa1.meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-aa1.meta.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	recs = append(recs, p.Flush()...)
	a, ok := byKey(t, recs)["agent:aa1"]
	if !ok {
		t.Fatalf("missing agent:aa1 in %v", keys(recs))
	}
	if a.Obs.Name != "agent:general-purpose" || a.Obs.ParentKey != "tool:toolu_9" {
		t.Errorf("agent root name/parent = %q/%q", a.Obs.Name, a.Obs.ParentKey)
	}
}
