package grok

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
)

// newSessionDir makes a session directory holding summary.json so the parser
// resolves the working directory.
func newSessionDir(t *testing.T, cwd string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "%2Fprivate%2Ftmp", "sid")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := `{"info":{"id":"sid","cwd":"` + cwd + `"}}`
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), []byte(sum), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// feedLines feeds every non-empty line of data to p, returning the records.
func feedLines(t *testing.T, p *Parser, data string, now time.Time) []event.Record {
	t.Helper()
	var out []event.Record
	for _, l := range strings.Split(strings.TrimSpace(data), "\n") {
		if l == "" {
			continue
		}
		out = append(out, p.Feed([]byte(l), now)...)
	}
	return out
}

func byKey(recs []event.Record) map[string]event.Record {
	m := map[string]event.Record{}
	for _, r := range recs {
		m[r.Obs.Key] = r
	}
	return m
}

// fixtureParser loads the real headless session: one prompt, one shell tool
// call, one turn.
func fixtureParser(t *testing.T) *Parser {
	t.Helper()
	dir := newSessionDir(t, "/private/tmp")
	b, err := os.ReadFile("testdata/updates_single.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := newParser(dir, "01a26419-92c7-7500-b5ed-efcd31d77afd")
	recs := feedLines(t, p, string(b), time.Unix(1796975734, 0))
	recs = append(recs, p.Flush()...)
	m := byKey(recs)
	if len(m) != 3 {
		t.Fatalf("got %d records, want turn+generation+tool: %v", len(m), keys(m))
	}
	return p
}

func keys(m map[string]event.Record) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestFixtureTurn(t *testing.T) {
	dir := newSessionDir(t, "/private/tmp")
	b, err := os.ReadFile("testdata/updates_single.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := newParser(dir, "01a26419-92c7-7500-b5ed-efcd31d77afd")
	recs := feedLines(t, p, string(b), time.Unix(1796975734, 0))
	recs = append(recs, p.Flush()...)
	m := byKey(recs)

	tr, ok := m["turn:b16fd153-c424-4ad0-a92a-87e89999819f"]
	if !ok {
		t.Fatalf("no turn record: %v", keys(m))
	}
	if tr.TraceKey != "b16fd153-c424-4ad0-a92a-87e89999819f" || tr.TraceName == "" {
		t.Fatalf("turn placement = %+v", tr)
	}
	if tr.Session.Agent != AgentName || tr.Session.SessionID != "01a26419-92c7-7500-b5ed-efcd31d77afd" {
		t.Fatalf("session = %+v", tr.Session)
	}
	if tr.Session.Cwd != "/private/tmp" {
		t.Fatalf("cwd = %q", tr.Session.Cwd)
	}
	if len(tr.Obs.Tags) == 0 || tr.Obs.Tags[0] != "tool:run_terminal_command" {
		t.Fatalf("tags = %v", tr.Obs.Tags)
	}

	g, ok := m["gen:b16fd153-c424-4ad0-a92a-87e89999819f"]
	if !ok {
		t.Fatalf("no generation record: %v", keys(m))
	}
	if g.Obs.Model != "grok-4.7-build" {
		t.Fatalf("model = %q", g.Obs.Model)
	}
	if g.Obs.Usage["input"] != 33736 || g.Obs.Usage["output"] != 89 ||
		g.Obs.Usage["cache_read_input_tokens"] != 26880 || g.Obs.Usage["total"] != 33825 {
		t.Fatalf("usage = %+v", g.Obs.Usage)
	}
	if g.Obs.Metadata["model_calls"] != "2" || g.Obs.Metadata["reasoning_tokens"] != "36" {
		t.Fatalf("metadata = %+v", g.Obs.Metadata)
	}
	if g.Obs.ParentKey != "turn:b16fd153-c424-4ad0-a92a-87e89999819f" {
		t.Fatalf("generation parent = %q", g.Obs.ParentKey)
	}

	tool, ok := m["tool:call-8b24b522-959a-463d-addf-5c98175b7c13-0"]
	if !ok {
		t.Fatalf("no tool record: %v", keys(m))
	}
	if tool.Obs.Name != "tool:run_terminal_command" {
		t.Fatalf("tool name = %q", tool.Obs.Name)
	}
	if tool.Obs.ParentKey != "turn:b16fd153-c424-4ad0-a92a-87e89999819f" {
		t.Fatalf("tool parent = %q", tool.Obs.ParentKey)
	}
	if got := tool.Obs.Output; len(got) == 0 || !strings.Contains(got[0].Text, "probe-hello") {
		t.Fatalf("tool output = %+v", got)
	}
	if tool.Obs.Level != "" {
		t.Fatalf("level = %q", tool.Obs.Level)
	}
}

func TestToolEmitsOnce(t *testing.T) {
	dir := newSessionDir(t, "/w")
	p := newParser(dir, "sid")
	now := time.Unix(1796975734, 0)
	data := `
{"timestamp_us":1796975728000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}}}
{"timestamp_us":1796975731000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"running"}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975731000001,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"read_file","rawInput":{"file_path":"/x"},"_meta":{"x.ai/tool":{"name":"read_file"}}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975732000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"FILE"}}]},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975732000001,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"FILE"}}]},"_meta":{"promptId":"p1"}}}
`
	m := byKey(feedLines(t, p, data, now))
	if len(m) != 1 {
		t.Fatalf("records = %v", keys(m))
	}
	rec := m["tool:c1"]
	if rec.Obs.ParentKey != "turn:p1" || rec.Obs.Name != "tool:read_file" {
		t.Fatalf("tool = %+v", rec.Obs)
	}
	if len(rec.Obs.Output) == 0 || rec.Obs.Output[0].Text != "FILE" {
		t.Fatalf("output = %+v", rec.Obs.Output)
	}
}

func TestIncompleteToolOnFlush(t *testing.T) {
	dir := newSessionDir(t, "/w")
	p := newParser(dir, "sid")
	now := time.Unix(1796975734, 0)
	data := `
{"timestamp_us":1796975728000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}}}
{"timestamp_us":1796975731000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"running"}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975731000001,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"grep","rawInput":{"pattern":"x"},"_meta":{"x.ai/tool":{"name":"grep"}}},"_meta":{"promptId":"p1"}}}
`
	m := byKey(append(feedLines(t, p, data, now), p.Flush()...))
	tool, ok := m["tool:c1"]
	if !ok {
		t.Fatalf("no incomplete tool: %v", keys(m))
	}
	if tool.Obs.Level != "WARNING" || tool.Obs.StatusMessage != incompleteTool {
		t.Fatalf("tool = %+v", tool.Obs)
	}
	if _, ok := m["turn:p1"]; !ok {
		t.Fatalf("no turn on flush: %v", keys(m))
	}
	if _, ok := m["gen:p1"]; ok {
		t.Fatalf("a turn without turn_completed must have no generation: %v", keys(m))
	}
}

func TestPromptIndexFallback(t *testing.T) {
	dir := newSessionDir(t, "/w")
	p := newParser(dir, "sid")
	now := time.Unix(1796975734, 0)
	idx := 2
	_ = idx
	data := `
{"timestamp_us":1796975728000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}}}
{"timestamp_us":1796975731000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}},"_meta":{"promptIndex":2}}}
`
	m := byKey(feedLines(t, p, data, now))
	if _, ok := m["turn:prompt-2"]; ok {
		t.Fatalf("turn root must wait for turn_completed: %v", keys(m))
	}
	// A turn opening alone emits nothing; the root arrives at completion.
	if len(m) != 0 {
		t.Fatalf("records = %v", keys(m))
	}
	p.Flush()
}

func TestMCPAndSkillNaming(t *testing.T) {
	dir := newSessionDir(t, "/w")
	p := newParser(dir, "sid")
	now := time.Unix(1796975734, 0)
	data := `
{"timestamp_us":1796975728000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"x"}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975731000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call","toolCallId":"m1","title":"use_tool","rawInput":{"tool":"github__create_issue","arguments":{}},"_meta":{"x.ai/tool":{"name":"use_tool"}}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975731000001,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call","toolCallId":"s1","title":"skill","rawInput":{"skill":"commit"},"_meta":{"x.ai/tool":{"name":"skill"}}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975732000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call_update","toolCallId":"m1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"ok"}}]},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975732000001,"params":{"sessionId":"sid","update":{"sessionUpdate":"tool_call_update","toolCallId":"s1","status":"failed","content":[{"type":"content","content":{"type":"text","text":"boom"}}]},"_meta":{"promptId":"p1"}}}
`
	m := byKey(feedLines(t, p, data, now))
	if got := m["tool:m1"].Obs.Name; got != "mcp:github/create_issue" {
		t.Fatalf("mcp name = %q", got)
	}
	if got := m["tool:s1"].Obs; got.Name != "skill:commit" || got.Level != "ERROR" || got.StatusMessage != "boom" {
		t.Fatalf("skill = %+v", got)
	}
}

func TestTwoTurnsTwoTraces(t *testing.T) {
	dir := newSessionDir(t, "/w")
	p := newParser(dir, "sid")
	now := time.Unix(1796975734, 0)
	data := `
{"timestamp_us":1796975728000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"first"}}}}
{"timestamp_us":1796975731000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"one"}},"_meta":{"promptId":"p1"}}}
{"timestamp_us":1796975732000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"turn_completed","prompt_id":"p1","usage":{"inputTokens":10,"outputTokens":2,"totalTokens":12,"modelCalls":1,"modelUsage":{"m":{"totalTokens":12}}}}}}
{"timestamp_us":1796975738000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"second"}}}}
{"timestamp_us":1796975739000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"two"}},"_meta":{"promptId":"p2"}}}
{"timestamp_us":1796975740000000,"params":{"sessionId":"sid","update":{"sessionUpdate":"turn_completed","prompt_id":"p2","usage":{"inputTokens":20,"outputTokens":4,"totalTokens":24,"modelCalls":2,"modelUsage":{"m":{"totalTokens":24}}}}}}
`
	m := byKey(feedLines(t, p, data, now))
	for _, k := range []string{"turn:p1", "gen:p1", "turn:p2", "gen:p2"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing %s: %v", k, keys(m))
		}
	}
	if m["turn:p1"].Obs.Input[0].Text != "first" || m["turn:p2"].Obs.Input[0].Text != "second" {
		t.Fatalf("prompts = %q / %q", m["turn:p1"].Obs.Input[0].Text, m["turn:p2"].Obs.Input[0].Text)
	}
	if m["gen:p1"].Obs.Usage["total"] != 12 || m["gen:p2"].Obs.Usage["total"] != 24 {
		t.Fatalf("usage = %+v / %+v", m["gen:p1"].Obs.Usage, m["gen:p2"].Obs.Usage)
	}
}

func TestBadJSONSkipped(t *testing.T) {
	p := newParser(t.TempDir(), "sid")
	if recs := p.Feed([]byte("not json"), time.Now()); len(recs) != 0 {
		t.Fatalf("records = %v", recs)
	}
	if p.Skipped() != 1 {
		t.Fatalf("skipped = %d", p.Skipped())
	}
}
