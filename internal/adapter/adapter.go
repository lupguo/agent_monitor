// Package adapter defines the interface between agent-specific transcript
// readers and the agent-neutral pipeline.
package adapter

import (
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
)

// MaxReplyRunes bounds how much of an assistant reply a hook forwards (the
// tail is kept).
const MaxReplyRunes = 2000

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

// Adapter describes one agent's transcript layout and hook format.
type Adapter interface {
	Name() string
	Roots() []string
	Match(path string) bool
	SessionOf(path string) string
	NewParser(path string) (Parser, error)
	ParseHook(stdin []byte) (Signal, error)
}
