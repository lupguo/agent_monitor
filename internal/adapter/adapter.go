// Package adapter defines the interface between agent-specific transcript
// readers and the agent-neutral pipeline.
package adapter

import (
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
)

// MaxReplyRunes bounds how much of each end of an assistant reply a hook
// forwards: longer replies keep only their first and last MaxReplyRunes runes.
const MaxReplyRunes = 2000

// TrimReply returns s unchanged if it has at most 2*MaxReplyRunes runes;
// otherwise its first and last MaxReplyRunes runes joined by "\n…\n".
func TrimReply(s string) string {
	r := []rune(s)
	if len(r) <= 2*MaxReplyRunes {
		return s
	}
	return string(r[:MaxReplyRunes]) + "\n…\n" + string(r[len(r)-MaxReplyRunes:])
}

// Signal is a parsed hook notification. It holds only strings so it stays
// comparable.
type Signal struct {
	Agent, Event, SessionID, TranscriptPath, AgentTranscriptPath, Cwd, Reason string
	NotificationType, Message, LastAssistantMessage                           string
}

// Parser turns transcript lines of one file into records.
type Parser interface {
	// Feed parses one complete line; now is the wall-clock time of the read.
	Feed(line []byte, now time.Time) []event.Record
	// Tick is reserved for time-based emission. It never finalizes
	// generations: lines of one message may be minutes apart.
	Tick(now time.Time) []event.Record
	// Flush emits everything still pending: the open generation, incomplete
	// tools and the open root.
	Flush() []event.Record
}

// SignalObserver is implemented by adapters that learn from hook signals of
// their agent (e.g. a working directory missing from the transcript). The
// daemon calls it from its run loop before reading the transcript.
type SignalObserver interface {
	ObserveSignal(Signal)
}

// Releaser is implemented by parsers that may hold lines back while waiting
// for context. Release emits what can be emitted now without closing open
// state; import calls it before dropping the parser of a live file.
type Releaser interface {
	Release() []event.Record
}

// Adapter describes one agent's transcript layout and hook format.
type Adapter interface {
	Name() string
	Roots() []string
	Match(path string) bool
	SessionOf(path string) string
	NewParser(path string) (Parser, error)
	ParseHook(stdin []byte) (Signal, error)
}
