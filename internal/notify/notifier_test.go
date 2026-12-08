package notify

import (
	"strings"
	"testing"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

func newN(tail int) (*Notifier, *[]string) {
	var sent []string
	return &Notifier{
		ReplyChars: tail,
		Names:      func(string) string { return "proj" },
		Excluded:   func(string, string) bool { return false },
		Redact:     func(s string) string { return strings.ReplaceAll(s, "SECRET", "[R]") },
		Send:       func(c string) { sent = append(sent, c) },
	}, &sent
}

func stop(sid, msg string) adapter.Signal {
	return adapter.Signal{Event: "Stop", SessionID: sid, LastAssistantMessage: msg}
}

func note(sid, typ, msg string) adapter.Signal {
	return adapter.Signal{Event: "Notification", SessionID: sid, Cwd: "/r", NotificationType: typ, Message: msg}
}

func third(t *testing.T, sent []string) string {
	t.Helper()
	if len(sent) != 1 {
		t.Fatalf("sent %d: %q", len(sent), sent)
	}
	l := strings.SplitN(sent[0], "\n", 3)
	if len(l) != 3 {
		t.Fatalf("bad format %q", sent[0])
	}
	return l[2]
}

func TestLastRunesMultibyte(t *testing.T) {
	if got := LastRunes("你好世界", 2); got != "…世界" {
		t.Fatal(got)
	}
	if LastRunes("ab", 5) != "ab" || LastRunes("ab", 0) != "ab" {
		t.Fatal("passthrough")
	}
}

func TestFirstRunesMultibyte(t *testing.T) {
	if got := FirstRunes("你好世界", 2); got != "你好…" {
		t.Fatal(got)
	}
	if FirstRunes("ab", 5) != "ab" || FirstRunes("ab", 0) != "ab" {
		t.Fatal("passthrough")
	}
}

func TestNotifierIdleUsesReply(t *testing.T) {
	n, sent := newN(100)
	n.Handle(stop("s", "做完了，改了 3 个文件"))
	n.Handle(note("s", "idle_prompt", "waiting"))
	if len(*sent) != 1 || (*sent)[0] != "✅ 等待你的输入 | proj\n📁 /r\n做完了，改了 3 个文件" {
		t.Fatalf("%q", *sent)
	}
}

func TestNotifierTail(t *testing.T) {
	n, sent := newN(100)
	n.Handle(stop("s", strings.Repeat("a", 150)))
	n.Handle(note("s", "idle_prompt", ""))
	if got := third(t, *sent); got != "…"+strings.Repeat("a", 100) {
		t.Fatal(got)
	}
}

func TestNotifierHead(t *testing.T) {
	n, sent := newN(5)
	n.ReplySide = "head"
	n.Handle(stop("s", "SECRET"+strings.Repeat("b", 100)))
	n.Handle(note("s", "idle_prompt", ""))
	if got := third(t, *sent); got != "[R]bb…" {
		t.Fatal(got)
	}
}

func TestNotifierRedactBeforeTail(t *testing.T) {
	n, sent := newN(5)
	n.Handle(stop("s", strings.Repeat("x", 200)+"SECRET"+"yy"))
	n.Handle(note("s", "idle_prompt", ""))
	got := third(t, *sent)
	if got != "…[R]yy" || strings.Contains(got, "CRET") {
		t.Fatal(got)
	}
}

func TestNotifierFallbackToMessage(t *testing.T) {
	n, sent := newN(100)
	n.Handle(note("s", "idle_prompt", "Claude is waiting for your input"))
	if got := third(t, *sent); got != "Claude is waiting for your input" {
		t.Fatal(got)
	}
}

func TestNotifierPermission(t *testing.T) {
	n, sent := newN(100)
	n.Handle(stop("s", "reply"))
	n.Handle(note("s", "permission_prompt", "Claude needs your permission to use Bash"))
	if !strings.HasPrefix((*sent)[0], "🔔 需要你处理 | proj\n") {
		t.Fatalf("%q", *sent)
	}
	if got := third(t, *sent); got != "Claude needs your permission to use Bash" {
		t.Fatal(got)
	}
}

func TestNotifierClearsOnPrompt(t *testing.T) {
	for _, ev := range []string{"UserPromptSubmit", "SessionEnd"} {
		n, sent := newN(100)
		n.Handle(stop("s", "old"))
		n.Handle(adapter.Signal{Event: ev, SessionID: "s"})
		n.Handle(note("s", "idle_prompt", "msg"))
		if got := third(t, *sent); got != "msg" {
			t.Fatal(ev, got)
		}
	}
}

func TestNotifierPerSession(t *testing.T) {
	n, sent := newN(100)
	n.Handle(stop("s1", "A"))
	n.Handle(stop("s2", "B"))
	n.Handle(note("s2", "idle_prompt", ""))
	if got := third(t, *sent); got != "B" {
		t.Fatal(got)
	}
}

func TestNotifierIgnores(t *testing.T) {
	n, sent := newN(100)
	n.Handle(stop("s", "r"))
	n.Handle(adapter.Signal{Event: "SubagentStop", SessionID: "s", LastAssistantMessage: "z"})
	n.Handle(note("s", "auth_success", "x"))
	n.Excluded = func(string, string) bool { return true }
	n.Handle(note("s", "idle_prompt", "x"))
	n.Excluded = func(string, string) bool { return false }
	n2, sent2 := newN(100)
	n2.Handle(note("q", "idle_prompt", ""))
	if len(*sent) != 0 || len(*sent2) != 0 {
		t.Fatalf("%q %q", *sent, *sent2)
	}
}
