package antigravity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/event"
)

var t0 = time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func ts(sec int) string { return at(sec).Format(time.RFC3339) }

// local renders sec as agy's "Created At" style local time (+08:00).
func local(sec int) string {
	return at(sec).In(time.FixedZone("", 8*3600)).Format(time.RFC3339)
}

func jsonLine(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func userInput(step, sec int, text string) string {
	return jsonLine(map[string]any{"step_index": step, "source": "USER_EXPLICIT", "type": "USER_INPUT", "status": "DONE",
		"created_at": ts(sec), "content": "<USER_REQUEST>\n" + text + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: x\n</ADDITIONAL_METADATA>"})
}

type tc struct {
	name string
	args string
}

func planner(step, sec int, model string, in, cache, out int, content string, tools ...tc) string {
	m := map[string]any{"step_index": step, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": ts(sec), "model": model, "input_tokens": in, "cache_read_tokens": cache, "output_tokens": out}
	if content != "" {
		m["content"] = content
	}
	if len(tools) > 0 {
		var calls []map[string]any
		for _, t := range tools {
			calls = append(calls, map[string]any{"name": t.name, "args": json.RawMessage(t.args)})
		}
		m["tool_calls"] = calls
		m["thinking"] = "thinking about it"
	}
	return jsonLine(m)
}

func result(step, sec, done int, status, body string) string {
	c := "Created At: " + local(sec) + "\nCompleted At: " + local(done) + "\nCreated At: " + local(sec) + "\nCompleted At: " + local(done) + "\n" + body
	return jsonLine(map[string]any{"step_index": step, "source": "MODEL", "type": "GENERIC", "status": status, "created_at": ts(sec), "content": c})
}

func sysMsg(step, sec int, content string) string {
	return jsonLine(map[string]any{"step_index": step, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": "DONE", "created_at": ts(sec), "content": content})
}

func childPrompt(parent, prompt string) string {
	return "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=x sender=" + parent + " priority=MESSAGE_PRIORITY_HIGH content=" + prompt + "\n</SYSTEM_MESSAGE>"
}

// env is a fake agy data dir.
type env struct {
	t    *testing.T
	data string
	a    *agyAdapter
}

func newEnv(t *testing.T) *env {
	data := t.TempDir()
	return &env{t: t, data: data, a: New(data, LoadWorkspaces("")).(*agyAdapter)}
}

func (e *env) brain() string { return filepath.Join(e.data, "brain") }

// write (re)writes the transcript of cid and returns its path.
func (e *env) write(cid string, lines ...string) string {
	p := TranscriptPath(e.data, cid)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) link(parent, child string, spawnStep int, typeName, role string) {
	p := filepath.Join(e.brain(), parent, ".system_generated", "subagents", child+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	body := fmt.Sprintf(`{"conversationId":%q,"subagentDescriptor":{"typeName":%q,"role":%q},"state":"SUBAGENT_STATE_ALIVE","spawnStepIndex":%d,"workspaceUris":["file:///ws/%s"]}`,
		child, typeName, role, spawnStep, parent)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) parser(cid string) adapter.Parser {
	p, err := e.a.NewParser(TranscriptPath(e.data, cid))
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// feed feeds every line of the transcript of cid to p.
func (e *env) feed(p adapter.Parser, cid string, now time.Time) []event.Record {
	b, err := os.ReadFile(TranscriptPath(e.data, cid))
	if err != nil {
		e.t.Fatal(err)
	}
	var out []event.Record
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		out = append(out, p.Feed([]byte(l), now)...)
	}
	return out
}

func byKey(t *testing.T, recs []event.Record) map[string]event.Record {
	t.Helper()
	m := map[string]event.Record{}
	for _, r := range recs {
		if _, dup := m[r.Obs.Key]; dup {
			t.Fatalf("duplicate record %s", r.Obs.Key)
		}
		m[r.Obs.Key] = r
	}
	return m
}

func must(t *testing.T, m map[string]event.Record, key string) event.Record {
	t.Helper()
	r, ok := m[key]
	if !ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		t.Fatalf("missing %s; have %v", key, keys)
	}
	return r
}

func texts(ps []event.Part) string {
	var s []string
	for _, p := range ps {
		s = append(s, string(p.Category)+":"+p.Text)
	}
	return strings.Join(s, " | ")
}

func basicConv(e *env) {
	e.write("c1",
		userInput(0, 0, "list files"),
		planner(1, 1, "gemini-x", 13230, 0, 357, "", tc{"read_file", `{"Path":"/r/README.md"}`}, tc{"run_command", `{"CommandLine":"ls"}`}),
		result(2, 5, 6, "DONE", "file body"),
		result(3, 6, 8, "DONE", "Command exited with code 0."),
		planner(4, 8, "gemini-x", 100, 13231, 20, "done"),
	)
}

func TestTurnGenTool(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	basicConv(e)
	p := e.parser("c1")
	m := byKey(t, e.feed(p, "c1", at(11)))
	if len(m) != 5 {
		t.Fatalf("want 5 records, got %d", len(m))
	}
	g := must(t, m, "gen:c1#1")
	wantUsage := map[string]int64{"input": 13230, "output": 357, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0, "total": 13587}
	if fmt.Sprint(g.Obs.Usage) != fmt.Sprint(wantUsage) {
		t.Errorf("usage=%v", g.Obs.Usage)
	}
	if g.Obs.Kind != event.KindGeneration || g.Obs.Name != "gemini-x" || g.Obs.Model != "gemini-x" || g.Obs.ParentKey != "turn:c1#0" ||
		!g.Obs.Start.Equal(at(1)) || !g.Obs.End.Equal(at(5)) || g.Obs.Metadata["context_tokens"] != "13230" {
		t.Errorf("gen1=%+v", g.Obs)
	}
	if g.TraceKey != "c1#0" || g.TraceName != "list files" || g.Session.SessionID != "c1" || g.Session.Cwd != "/repo" ||
		g.Session.Agent != AgentName || g.Session.Client != ClientName {
		t.Errorf("gen1 record=%+v", g)
	}
	if got := texts(g.Obs.Input); !strings.Contains(got, "prompt:<USER_REQUEST>") {
		t.Errorf("gen1 input=%s", got)
	}
	if got := texts(g.Obs.Output); got != `thinking:thinking about it | tool_input:read_file {"Path":"/r/README.md"} | tool_input:run_command {"CommandLine":"ls"}` {
		t.Errorf("gen1 output=%s", got)
	}
	tool := must(t, m, "tool:c1#2")
	if tool.Obs.Name != "tool:read_file" || tool.Obs.ParentKey != "turn:c1#0" || !tool.Obs.Start.Equal(at(5)) || !tool.Obs.End.Equal(at(6)) ||
		texts(tool.Obs.Output) != "tool_output:file body" || texts(tool.Obs.Input) != `tool_input:{"Path":"/r/README.md"}` ||
		tool.Obs.Metadata["tool_name"] != "read_file" || tool.Obs.Level != "" {
		t.Errorf("tool2=%+v", tool.Obs)
	}
	if must(t, m, "tool:c1#3").Obs.Name != "tool:run_command" {
		t.Error("tool3 name")
	}
	g2 := must(t, m, "gen:c1#4")
	if got := texts(g2.Obs.Input); got != "tool_output:[read_file] file body | tool_output:[run_command] Command exited with code 0." {
		t.Errorf("gen2 input=%s", got)
	}
	if !g2.Obs.End.Equal(at(11)) {
		t.Errorf("final gen end=%v want wall clock", g2.Obs.End)
	}
	turn := must(t, m, "turn:c1#0")
	if turn.Obs.Kind != event.KindTurn || turn.Obs.Name != "turn" || texts(turn.Obs.Output) != "assistant:done" ||
		texts(turn.Obs.Input) != "prompt:list files" || !turn.Obs.Start.Equal(at(0)) || !turn.Obs.End.Equal(at(11)) ||
		strings.Join(turn.Obs.Tags, ",") != "model:gemini-x" {
		t.Errorf("turn=%+v", turn.Obs)
	}
}

func TestToolError(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	e.write("c1",
		userInput(0, 0, "go"),
		planner(1, 1, "m", 1, 0, 1, "", tc{"run_command", `{"CommandLine":"x"}`}),
		jsonLine(map[string]any{"step_index": 2, "type": "GENERIC", "status": "ERROR", "created_at": ts(2),
			"content": "Encountered error in step execution: tool call denied"}),
	)
	m := byKey(t, e.feed(e.parser("c1"), "c1", at(3)))
	tool := must(t, m, "tool:c1#2")
	if tool.Obs.Level != "ERROR" || tool.Obs.StatusMessage != "Encountered error in step execution: tool call denied" ||
		!tool.Obs.Start.Equal(at(1)) || !tool.Obs.End.Equal(at(2)) {
		t.Fatalf("tool=%+v", tool.Obs)
	}
}

func TestFollowUpLoopJoinsTurn(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	basicConv(e)
	p := e.parser("c1")
	first := byKey(t, e.feed(p, "c1", at(11)))
	must(t, first, "turn:c1#0")
	// A background task reports back after the loop ended.
	more := []string{
		sysMsg(5, 60, "[Message] sender=c1/task-3 content=task finished"),
		planner(6, 60, "gemini-x", 10, 0, 5, "all good"),
		userInput(7, 100, "next question"),
		planner(8, 101, "gemini-y", 10, 0, 5, "answer"),
	}
	var recs []event.Record
	for _, l := range more {
		recs = append(recs, p.Feed([]byte(l), at(200))...)
	}
	m := byKey(t, recs)
	g := must(t, m, "gen:c1#6")
	if g.TraceKey != "c1#0" || g.Obs.ParentKey != "turn:c1#0" || g.TraceName != "list files" {
		t.Errorf("follow-up gen not in first turn: %+v", g)
	}
	if !strings.Contains(texts(g.Obs.Input), "prompt:[Message] sender=c1/task-3") {
		t.Errorf("follow-up input=%s", texts(g.Obs.Input))
	}
	if _, again := m["turn:c1#0"]; again {
		t.Error("turn root emitted twice")
	}
	if r := must(t, m, "turn:c1#7"); r.TraceName != "next question" {
		t.Errorf("second turn=%+v", r)
	}

	// A conversation whose first step is not a user input opens a continuation turn.
	e.write("c2", sysMsg(0, 0, "hello"), planner(1, 1, "m", 1, 0, 1, "hi"))
	_ = e.a.ws.Record("c2", "/repo")
	c := byKey(t, e.feed(e.parser("c2"), "c2", at(2)))
	if r := must(t, c, "turn:c2#0"); r.TraceName != "(continuation)" {
		t.Errorf("continuation=%+v", r)
	}
}

func TestFlushIncompleteTool(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	e.write("c1", userInput(0, 0, "go"), planner(1, 1, "m", 1, 0, 1, "", tc{"run_command", `{}`}))
	p := e.parser("c1")
	if recs := e.feed(p, "c1", at(2)); len(recs) != 0 {
		t.Fatalf("nothing final yet, got %d", len(recs))
	}
	m := byKey(t, p.Flush())
	tool := must(t, m, "tool:c1#1.0")
	if tool.Obs.Level != "WARNING" || tool.Obs.StatusMessage != "incomplete: no tool result" {
		t.Errorf("tool=%+v", tool.Obs)
	}
	must(t, m, "gen:c1#1")
	must(t, m, "turn:c1#0")
}

func TestSkillSpan(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	e.write("c1",
		userInput(0, 0, "go"),
		planner(1, 1, "m", 1, 0, 1, "", tc{"read_file", `{"Path":"/p/skills/brainstorming/SKILL.md"}`}),
		result(2, 2, 3, "DONE", "skill text"),
		planner(3, 3, "m", 1, 0, 1, "ok"),
	)
	m := byKey(t, e.feed(e.parser("c1"), "c1", at(4)))
	if n := must(t, m, "tool:c1#2").Obs.Name; n != "skill:brainstorming" {
		t.Errorf("name=%s", n)
	}
	if tags := strings.Join(must(t, m, "turn:c1#0").Obs.Tags, ","); tags != "model:m,skill:brainstorming" {
		t.Errorf("tags=%s", tags)
	}
}

func TestFinalGenWallClockCap(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	e.write("c1", userInput(0, 0, "go"), planner(1, 1, "m", 1, 0, 1, "ok"))
	m := byKey(t, e.feed(e.parser("c1"), "c1", at(1).Add(11*time.Minute)))
	if g := must(t, m, "gen:c1#1"); !g.Obs.End.Equal(at(1)) {
		t.Errorf("end=%v want start", g.Obs.End)
	}
}

func TestBadLineSkipped(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c1", "/repo")
	e.write("c1", userInput(0, 0, "go"))
	p := e.parser("c1")
	if recs := p.Feed([]byte("{not json"), at(1)); len(recs) != 0 {
		t.Fatal("bad line produced records")
	}
	if recs := e.feed(p, "c1", at(1)); len(recs) != 0 {
		t.Fatal("unexpected records")
	}
}

func TestHoldUntilCwdKnown(t *testing.T) {
	e := newEnv(t)
	basicConv(e)
	p := e.parser("c1")
	if recs := e.feed(p, "c1", at(11)); len(recs) != 0 {
		t.Fatalf("records before cwd known: %d", len(recs))
	}
	if recs := p.Tick(at(12)); len(recs) != 0 {
		t.Fatal("tick released without cwd")
	}
	_ = e.a.ws.Record("c1", "/repo")
	recs := p.Tick(at(13))
	if len(recs) != 5 || recs[0].Session.Cwd != "/repo" {
		t.Fatalf("released %d records, cwd %q", len(recs), recs[0].Session.Cwd)
	}
}

func TestHoldReleasesAfterTimeout(t *testing.T) {
	e := newEnv(t)
	basicConv(e)
	p := e.parser("c1")
	e.feed(p, "c1", at(11))
	if recs := p.Tick(at(11).Add(14 * time.Second)); len(recs) != 0 {
		t.Fatal("released too early")
	}
	recs := p.Tick(at(11).Add(16 * time.Second))
	if len(recs) != 5 || recs[0].Session.Cwd != "" {
		t.Fatalf("released %d, cwd %q", len(recs), recs[0].Session.Cwd)
	}
}

func TestFlushReleasesHeld(t *testing.T) {
	e := newEnv(t)
	basicConv(e)
	p := e.parser("c1")
	e.feed(p, "c1", at(11))
	m := byKey(t, p.Flush())
	must(t, m, "turn:c1#0")
	must(t, m, "gen:c1#4")
}

func TestReleaseKeepsOpenState(t *testing.T) {
	e := newEnv(t)
	e.write("c1", userInput(0, 0, "go"), planner(1, 1, "m", 1, 0, 1, "", tc{"run_command", `{}`}))
	p := e.parser("c1").(*Parser)
	e.feed(p, "c1", at(2))
	if recs := p.Release(); len(recs) != 0 {
		t.Fatalf("open tool/gen must stay open, got %d records", len(recs))
	}
	if !p.resolved || len(p.tools) != 1 || p.gen == nil {
		t.Fatalf("resolved=%v tools=%d gen=%v", p.resolved, len(p.tools), p.gen != nil)
	}

	// A finished loop is emitted by Release, ending at its read time.
	e.write("c2", userInput(0, 0, "go"), planner(1, 1, "m", 1, 0, 1, "ok"))
	q := e.parser("c2").(*Parser)
	e.feed(q, "c2", at(3))
	m := byKey(t, q.Release())
	if g := must(t, m, "gen:c2#1"); !g.Obs.End.Equal(at(3)) {
		t.Errorf("end=%v want read time", g.Obs.End)
	}
	must(t, m, "turn:c2#0")
}

func TestHeldLinesKeepReadTime(t *testing.T) {
	e := newEnv(t)
	e.write("c1", userInput(0, 0, "go"), planner(1, 1, "m", 1, 0, 1, "ok"))
	p := e.parser("c1")
	e.feed(p, "c1", at(2))
	m := byKey(t, p.Tick(at(30)))
	if g := must(t, m, "gen:c1#1"); !g.Obs.End.Equal(at(2)) {
		t.Errorf("end=%v want read time %v", g.Obs.End, at(2))
	}
}
