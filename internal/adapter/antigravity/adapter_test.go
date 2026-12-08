package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMatch(t *testing.T) {
	a := New("/d", nil)
	ok := "/d/brain/c1/.system_generated/logs/transcript_full.jsonl"
	for p, want := range map[string]bool{
		ok: true,
		"/d/brain/c1/.system_generated/logs/transcript.jsonl":               false,
		"/d/brain/c1/.system_generated/steps/2/output.txt":                  false,
		"/d/brain/c1/.system_generated/logs/chunks/transcript_full/0.jsonl": false,
		"/d/other/c1/.system_generated/logs/transcript_full.jsonl":          false,
	} {
		if got := a.Match(p); got != want {
			t.Errorf("Match(%s)=%v want %v", p, got, want)
		}
	}
	if got := a.SessionOf(ok); got != "c1" {
		t.Errorf("SessionOf=%q", got)
	}
	if got := a.Roots(); len(got) != 1 || got[0] != "/d/brain" {
		t.Errorf("Roots=%v", got)
	}
	if got := TranscriptPath("/d", "c1"); got != ok {
		t.Errorf("TranscriptPath=%q", got)
	}
}

func TestParseHook(t *testing.T) {
	in := `{"artifactDirectoryPath":"/b/c1","conversationId":"c1","cwd":"/w","error":"","hookEventName":"Stop","lastUserInput":"hi","modelName":"m","terminationReason":"NO_TOOL_CALL","transcriptPath":"/b/c1/.system_generated/logs/transcript_full.jsonl","workspacePaths":["/w"]}`
	s, err := New("/d", nil).ParseHook([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if s.Agent != AgentName || s.Event != "Stop" || s.SessionID != "c1" || s.Cwd != "/w" || s.Reason != "NO_TOOL_CALL" ||
		s.TranscriptPath != "/b/c1/.system_generated/logs/transcript_full.jsonl" {
		t.Fatalf("signal=%+v", s)
	}
	s, _ = New("/d", nil).ParseHook([]byte(`{"conversationId":"c1","workspacePaths":["/ws"]}`))
	if s.Cwd != "/ws" {
		t.Fatalf("cwd fallback=%q", s.Cwd)
	}
	if _, err := New("/d", nil).ParseHook([]byte("{")); err == nil {
		t.Fatal("want error")
	}
}

func TestUserRequest(t *testing.T) {
	c := "<USER_REQUEST>\n  fix the test\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>"
	if got := userRequest(c); got != "fix the test" {
		t.Fatalf("got %q", got)
	}
	if got := userRequest("  plain "); got != "plain" {
		t.Fatalf("got %q", got)
	}
}

func TestToolTimesAndStrip(t *testing.T) {
	c := "Created At: 2026-11-24T18:31:33+08:00\nCompleted At: 2026-11-24T18:31:43+08:00\nCreated At: 2026-11-24T18:31:33+08:00\nCompleted At: 2026-11-24T18:31:43+08:00\nCommand exited with code 0.\nhi"
	s, e := toolTimes(c)
	if !s.Equal(time.Date(2026, 11, 24, 10, 31, 33, 0, time.UTC)) || !e.Equal(time.Date(2026, 11, 24, 10, 31, 43, 0, time.UTC)) {
		t.Fatalf("times %v %v", s, e)
	}
	if got := stripTimes(c); got != "Command exited with code 0.\nhi" {
		t.Fatalf("strip %q", got)
	}
	if s, e := toolTimes("Created At: 2026-11-24T18:31:33+08:00\nTool is running"); s.IsZero() || !e.IsZero() {
		t.Fatalf("running %v %v", s, e)
	}
}

func TestSkillName(t *testing.T) {
	args := json.RawMessage(`{"Path":"/Users/x/.gemini/config/plugins/superpowers/skills/using-superpowers/SKILL.md"}`)
	if got := skillName("read_file", args); got != "using-superpowers" {
		t.Fatalf("got %q", got)
	}
	if got := skillName("view_file", json.RawMessage(`{"AbsolutePath":"/a/skills/tdd/SKILL.md"}`)); got != "tdd" {
		t.Fatalf("got %q", got)
	}
	if got := skillName("read_file", json.RawMessage(`{"Path":"/a/README.md"}`)); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := skillName("run_command", args); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestSenderAndMessageBody(t *testing.T) {
	c := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-24T05:49:00Z sender=2a2299c3-d841-4fe7-ada1-7254c9e1de72 priority=MESSAGE_PRIORITY_HIGH content=You are a reviewer.\nDo it.\n</SYSTEM_MESSAGE>"
	if got := senderOf(c); got != "2a2299c3-d841-4fe7-ada1-7254c9e1de72" {
		t.Fatalf("sender %q", got)
	}
	if got := messageBody(c); got != "You are a reviewer.\nDo it." {
		t.Fatalf("body %q", got)
	}
	if senderOf("Reminder: work efficiently") != "" {
		t.Fatal("no sender expected")
	}
}

func TestLineFlexibleNumbers(t *testing.T) {
	var l line
	if err := json.Unmarshal([]byte(`{"step_index":"3","input_tokens":"10","output_tokens":2}`), &l); err != nil {
		t.Fatal(err)
	}
	if l.StepIndex != 3 || l.InputTokens != 10 || l.OutputTokens != 2 {
		t.Fatalf("%+v", l)
	}
}

func TestWorkspacesPersist(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ws.json")
	w := LoadWorkspaces(p)
	if err := w.Record("c1", "/w1"); err != nil {
		t.Fatal(err)
	}
	if err := w.Record("c1", "/w1"); err != nil { // unchanged: no rewrite needed
		t.Fatal(err)
	}
	if got := LoadWorkspaces(p).Get("c1"); got != "/w1" {
		t.Fatalf("reloaded %q", got)
	}
	if err := os.WriteFile(p, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadWorkspaces(p).Get("c1"); got != "" {
		t.Fatalf("corrupt file gave %q", got)
	}
	var nilW *Workspaces
	if nilW.Get("c1") != "" || nilW.Record("c1", "/x") != nil {
		t.Fatal("nil Workspaces must be inert")
	}
}

func TestCwdFromHistory(t *testing.T) {
	data := t.TempDir()
	h := strings.Join([]string{
		`{"display":"/help","workspace":"/old","conversationId":"c1"}`,
		`{"display":"x","workspace":"/other","conversationId":"c2"}`,
		`{"display":"y","workspace":"/new","conversationId":"c1"}`,
		`not json`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(data, "history.jsonl"), []byte(h), 0o600); err != nil {
		t.Fatal(err)
	}
	a := New(data, LoadWorkspaces("")).(*agyAdapter)
	if got := a.cwdOf(filepath.Join(data, "brain"), "c1"); got != "/new" {
		t.Fatalf("history cwd %q", got)
	}
	_ = a.ws.Record("c1", "/hooked")
	if got := a.cwdOf(filepath.Join(data, "brain"), "c1"); got != "/hooked" {
		t.Fatalf("hook cwd should win, got %q", got)
	}
}
