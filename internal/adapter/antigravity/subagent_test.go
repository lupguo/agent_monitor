package antigravity

import (
	"testing"
	"time"
)

// parentConv writes a root conversation p that spawns child c at step 3.
func parentConv(e *env) {
	e.write("p",
		userInput(0, 0, "review the code"),
		planner(1, 1, "m", 1, 0, 1, "", tc{"run_command", `{"CommandLine":"make"}`}),
		result(2, 2, 3, "DONE", "built"),
		planner(3, 3, "m", 1, 0, 1, "", tc{"invoke_subagent", `{"Prompt":"review"}`}),
		result(4, 4, 5, "DONE", "Created the following subagent:\n{\n  \"conversationId\":  \"c\",\n  \"workspaceUris\":  []\n}"),
		planner(5, 5, "m", 1, 0, 1, "waiting for the reviewer"),
	)
}

func childConv(e *env, cid, parent string) {
	e.write(cid,
		sysMsg(0, 6, childPrompt(parent, "You are a reviewer.")),
		planner(1, 6, "claude-x", 50, 0, 9, "", tc{"read_file", `{"Path":"/r/a.go"}`}),
		result(2, 7, 8, "DONE", "package a"),
		planner(3, 8, "claude-x", 60, 50, 10, "LGTM"),
	)
}

func TestChildPlacedUnderParentTool(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("p", "/repo")
	parentConv(e)
	e.link("p", "c", 4, "research", "Senior Reviewer")
	childConv(e, "c", "p")
	m := byKey(t, e.feed(e.parser("c"), "c", at(9)))
	ag := must(t, m, "agent:c")
	if ag.Obs.ParentKey != "tool:p#4" || ag.Obs.Name != "agent:research" || ag.Obs.Metadata["role"] != "Senior Reviewer" ||
		ag.Obs.Metadata["parent_conversation_id"] != "p" || texts(ag.Obs.Input) != "prompt:You are a reviewer." ||
		texts(ag.Obs.Output) != "assistant:LGTM" || !ag.Obs.Start.Equal(at(6)) || !ag.Obs.End.Equal(at(9)) {
		t.Errorf("agent=%+v", ag.Obs)
	}
	for _, k := range []string{"agent:c", "gen:c#1", "tool:c#2", "gen:c#3"} {
		r := must(t, m, k)
		if r.Session.SessionID != "p" || r.TraceKey != "p#0" || r.Session.Cwd != "/repo" {
			t.Errorf("%s placed at session=%q trace=%q cwd=%q", k, r.Session.SessionID, r.TraceKey, r.Session.Cwd)
		}
	}
	if g := must(t, m, "gen:c#1"); g.Obs.ParentKey != "agent:c" || g.Obs.Model != "claude-x" {
		t.Errorf("child gen=%+v", g.Obs)
	}
	if _, ok := m["turn:c#0"]; ok {
		t.Error("child must not emit its own turn")
	}
}

func TestGrandchild(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("p", "/repo")
	parentConv(e)
	e.link("p", "c", 4, "research", "r")
	e.write("c",
		sysMsg(0, 6, childPrompt("p", "do it")),
		planner(1, 6, "m", 1, 0, 1, "", tc{"invoke_subagent", `{}`}),
		result(2, 7, 7, "DONE", "Created the following subagent"),
		planner(3, 8, "m", 1, 0, 1, "ok"),
	)
	e.link("c", "g", 2, "self", "helper")
	childConv(e, "g", "c")
	m := byKey(t, e.feed(e.parser("g"), "g", at(9)))
	ag := must(t, m, "agent:g")
	if ag.Session.SessionID != "p" || ag.TraceKey != "p#0" || ag.Obs.ParentKey != "tool:c#2" || ag.Session.Cwd != "/repo" {
		t.Errorf("grandchild=%+v", ag)
	}
}

func TestChildWaitsForLink(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("p", "/repo")
	parentConv(e)
	childConv(e, "c", "p")
	p := e.parser("c")
	if recs := e.feed(p, "c", at(9)); len(recs) != 0 {
		t.Fatalf("records before link: %d", len(recs))
	}
	if recs := p.Tick(at(9).Add(time.Hour)); len(recs) != 0 {
		t.Fatal("child must keep waiting for its link while live")
	}
	e.link("p", "c", 4, "research", "r")
	m := byKey(t, p.Tick(at(9).Add(time.Hour+time.Second)))
	if ag := must(t, m, "agent:c"); ag.TraceKey != "p#0" || ag.Session.SessionID != "p" {
		t.Errorf("agent=%+v", ag)
	}
}

func TestChildFallbackOnFlush(t *testing.T) {
	e := newEnv(t)
	childConv(e, "c", "p") // no parent, no link
	p := e.parser("c")
	e.feed(p, "c", at(9))
	m := byKey(t, p.Flush())
	g := must(t, m, "gen:c#1")
	if g.Session.SessionID != "c" || g.TraceKey != "c#0" || g.Obs.ParentKey != "turn:c#0" {
		t.Errorf("fallback gen=%+v", g)
	}
	if r := must(t, m, "turn:c#0"); r.TraceName != "(continuation)" {
		t.Errorf("fallback turn=%+v", r)
	}
}

func TestInvokeSubagentMetadata(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("p", "/repo")
	parentConv(e)
	m := byKey(t, e.feed(e.parser("p"), "p", at(6)))
	tool := must(t, m, "tool:p#4")
	if tool.Obs.Name != "tool:invoke_subagent" || tool.Obs.Metadata["subagent_conversation_id"] != "c" {
		t.Errorf("tool=%+v", tool.Obs)
	}
}

func TestTurnKeyAt(t *testing.T) {
	e := newEnv(t)
	parentConv(e)
	e.write("q", userInput(0, 0, "a"), planner(1, 1, "m", 1, 0, 1, "x"), sysMsg(2, 2, "follow-up"), userInput(3, 3, "b"), planner(4, 4, "m", 1, 0, 1, "y"))
	for _, c := range []struct {
		cid  string
		step int
		want string
	}{{"p", 4, "p#0"}, {"q", 2, "q#0"}, {"q", 4, "q#3"}} {
		got, ok := turnKeyAt(TranscriptPath(e.data, c.cid), c.cid, c.step)
		if !ok || got != c.want {
			t.Errorf("turnKeyAt(%s,%d)=%q,%v want %q", c.cid, c.step, got, ok, c.want)
		}
	}
	if _, ok := turnKeyAt(TranscriptPath(e.data, "q"), "q", 99); ok {
		t.Error("missing step must not be found")
	}
}

func TestSenderWithoutParentIsMain(t *testing.T) {
	e := newEnv(t)
	_ = e.a.ws.Record("c", "/repo")
	childConv(e, "c", "gone") // sender conversation does not exist here
	m := byKey(t, e.feed(e.parser("c"), "c", at(9)))
	if g := must(t, m, "gen:c#1"); g.Session.SessionID != "c" || g.TraceKey != "c#0" {
		t.Errorf("gen=%+v", g)
	}
}
