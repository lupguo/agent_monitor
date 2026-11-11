package claudecode

import (
	"reflect"
	"testing"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

func TestMatchAndSession(t *testing.T) {
	a := New([]string{"/home/u/.claude"})
	if a.Name() != "claude-code" {
		t.Errorf("Name() = %q", a.Name())
	}
	if want := []string{"/home/u/.claude/projects"}; !reflect.DeepEqual(a.Roots(), want) {
		t.Errorf("Roots() = %v", a.Roots())
	}
	main := "/home/u/.claude/projects/-tmp-repo/s1.jsonl"
	sub := "/home/u/.claude/projects/-tmp-repo/s1/subagents/agent-aa1.jsonl"
	for _, p := range []string{main, sub} {
		if !a.Match(p) {
			t.Errorf("Match(%q) = false", p)
		}
		if got := a.SessionOf(p); got != "s1" {
			t.Errorf("SessionOf(%q) = %q", p, got)
		}
	}
	for _, p := range []string{
		"/home/u/.claude/projects/-tmp-repo/s1/subagents/agent-aa1.meta.json",
		"/home/u/.claude/projects/-tmp-repo/memory/x.md",
		"/home/u/.claude/projects/-tmp-repo/memory/x.jsonl",
	} {
		if a.Match(p) {
			t.Errorf("Match(%q) = true", p)
		}
	}
}

func TestParseHook(t *testing.T) {
	a := New(nil)
	got, err := a.ParseHook([]byte(`{"session_id":"s1","transcript_path":"/p","hook_event_name":"SessionEnd","reason":"exit"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := adapter.Signal{Agent: "claude-code", Event: "SessionEnd", SessionID: "s1", TranscriptPath: "/p", Reason: "exit"}
	if got != want {
		t.Errorf("ParseHook = %+v, want %+v", got, want)
	}
	if _, err := a.ParseHook([]byte("not json")); err == nil {
		t.Error("ParseHook(not json) err = nil")
	}
}
