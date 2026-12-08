package notify

import "github.com/lupguo/agent_monitor/internal/adapter"

const (
	TitleIdle   = "✅ 等待你的输入"
	TitleAction = "🔔 需要你处理"
)

// FirstRunes returns s unchanged if n<=0 or s has at most n runes; otherwise
// the first n runes followed by "…".
func FirstRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// LastRunes returns s unchanged if n<=0 or s has at most n runes; otherwise
// "…" followed by the last n runes.
func LastRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

// Format builds the three-line notification text.
func Format(title, project, cwd, body string) string {
	return title + " | " + project + "\n📁 " + cwd + "\n" + body
}

// Notifier turns hook signals into notification messages. Handle must be
// called from a single goroutine; it takes no locks.
type Notifier struct {
	ReplySide  string // "head" keeps the first ReplyChars runes; otherwise the last
	ReplyChars int
	Names      func(cwd string) string
	Excluded   func(repo, cwd string) bool
	Redact     func(string) string
	Send       func(content string) // caller makes this asynchronous

	replies map[string]string // sessionID -> last assistant reply (untruncated)
}

// Handle processes one signal.
func (n *Notifier) Handle(s adapter.Signal) {
	switch s.Event {
	case "Stop":
		if s.LastAssistantMessage != "" {
			if n.replies == nil {
				n.replies = map[string]string{}
			}
			n.replies[s.SessionID] = s.LastAssistantMessage
		}
	case "UserPromptSubmit", "SessionEnd":
		delete(n.replies, s.SessionID)
	case "Notification":
		var title string
		switch s.NotificationType {
		case "idle_prompt":
			title = TitleIdle
		case "permission_prompt", "elicitation_dialog":
			title = TitleAction
		default:
			return
		}
		project := n.Names(s.Cwd)
		if n.Excluded(project, s.Cwd) {
			return
		}
		body := ""
		if reply, ok := n.replies[s.SessionID]; ok && s.NotificationType == "idle_prompt" {
			body = n.excerpt(n.Redact(reply))
		} else {
			body = n.Redact(s.Message)
		}
		if body == "" {
			return
		}
		n.Send(Format(title, project, s.Cwd, body))
	}
}

func (n *Notifier) excerpt(s string) string {
	if n.ReplySide == "head" {
		return FirstRunes(s, n.ReplyChars)
	}
	return LastRunes(s, n.ReplyChars)
}
