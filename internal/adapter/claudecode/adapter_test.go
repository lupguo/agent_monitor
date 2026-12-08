package claudecode

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/event"
)

func TestMatchAndSession(t *testing.T) {
	a := New([]Dir{{Path: "/home/u/.claude", Client: "claude"}})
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

func TestParseHookNotification(t *testing.T) {
	a := New(nil)
	got, err := a.ParseHook([]byte(`{"session_id":"s1","cwd":"/r","hook_event_name":"Notification","notification_type":"idle_prompt","message":"Claude is waiting for your input"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := adapter.Signal{Agent: "claude-code", Event: "Notification", SessionID: "s1", Cwd: "/r", NotificationType: "idle_prompt", Message: "Claude is waiting for your input"}
	if got != want {
		t.Errorf("ParseHook = %+v, want %+v", got, want)
	}
}

func TestParseHookStopReplyHeadAndTail(t *testing.T) {
	a := New(nil)
	msg := "BEGIN" + strings.Repeat("好", 4500) + "END"
	in := `{"session_id":"s1","hook_event_name":"Stop","last_assistant_message":"` + msg + `"}`
	got, err := a.ParseHook([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	r := got.LastAssistantMessage
	if !utf8.ValidString(r) || utf8.RuneCountInString(r) != 2*adapter.MaxReplyRunes+3 ||
		!strings.HasPrefix(r, "BEGIN") || !strings.HasSuffix(r, "END") {
		t.Errorf("trim wrong: runes=%d valid=%v", utf8.RuneCountInString(r), utf8.ValidString(r))
	}
	short := strings.Repeat("好", 2*adapter.MaxReplyRunes)
	if adapter.TrimReply(short) != short {
		t.Error("reply within limit was trimmed")
	}
}

func TestParserClientFromConfigDir(t *testing.T) {
	a := New([]Dir{
		{Path: "/home/u/.claude", Client: "claude"},
		{Path: "/home/u/.claude-work", Client: "claude-work"},
		{Path: "/home/u/.legacy"}, // no client configured
	})
	cases := map[string]string{
		"/home/u/.claude/projects/-tmp-repo/s1.jsonl":                          "claude",
		"/home/u/.claude-work/projects/-tmp-repo/s1.jsonl":                     "claude-work",
		"/home/u/.claude-work/projects/-tmp-repo/s1/subagents/agent-aa1.jsonl": "claude-work",
		"/home/u/.legacy/projects/-tmp-repo/s1.jsonl":                          "",
		"/elsewhere/.claude/projects/-tmp-repo/s1.jsonl":                       "",
	}
	for path, want := range cases {
		p, err := a.NewParser(path)
		if err != nil {
			t.Fatal(err)
		}
		fixture := mainFixture
		if strings.Contains(path, "subagents") {
			fixture = subFixture
		}
		var recs []event.Record
		for i, line := range readLines(t, fixture) {
			recs = append(recs, p.Feed(line, baseNow.Add(time.Duration(i)*10*time.Millisecond))...)
		}
		recs = append(recs, p.Flush()...)
		if len(recs) == 0 {
			t.Fatalf("%s: no records", path)
		}
		for _, r := range recs {
			if r.Session.Client != want || r.Session.Agent != "claude-code" {
				t.Errorf("%s: %s session = %+v, want client %q", path, r.Obs.Key, r.Session, want)
			}
		}
	}
}
