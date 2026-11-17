// Package claudecode reads Claude Code transcripts
// (<config_dir>/projects/<slug>/<sessionId>.jsonl and sub-agent files).
package claudecode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

const agentName = "claude-code"

// Dir is a Claude Code config dir and the client name its sessions carry.
type Dir struct {
	Path   string
	Client string // "" when not configured
}

type claudeAdapter struct {
	configDirs []Dir
}

// New returns the Claude Code adapter watching <dir>/projects for each config dir.
func New(configDirs []Dir) adapter.Adapter {
	return &claudeAdapter{configDirs: configDirs}
}

// clientOf returns the client of the config dir whose projects tree holds path.
func (a *claudeAdapter) clientOf(path string) string {
	path = filepath.Clean(path)
	for _, d := range a.configDirs {
		root := filepath.Join(d.Path, "projects") + string(filepath.Separator)
		if strings.HasPrefix(path, root) {
			return d.Client
		}
	}
	return ""
}

func (a *claudeAdapter) Name() string { return agentName }

func (a *claudeAdapter) Roots() []string {
	roots := make([]string, 0, len(a.configDirs))
	for _, d := range a.configDirs {
		roots = append(roots, filepath.Join(d.Path, "projects"))
	}
	return roots
}

// pathInfo describes a transcript path.
type pathInfo struct {
	sessionID string
	agentID   string // non-empty for sub-agent files
}

// classify recognises main transcripts (projects/<slug>/<sid>.jsonl) and
// sub-agent transcripts (projects/<slug>/<sid>/subagents/agent-<id>.jsonl).
func classify(path string) (pathInfo, bool) {
	path = filepath.Clean(path)
	base := filepath.Base(path)
	name, ok := strings.CutSuffix(base, ".jsonl")
	if !ok || name == "" {
		return pathInfo{}, false
	}
	dir := filepath.Dir(path)
	if filepath.Base(filepath.Dir(dir)) == "projects" {
		return pathInfo{sessionID: name}, true
	}
	agentID, ok := strings.CutPrefix(name, "agent-")
	if !ok || agentID == "" || filepath.Base(dir) != "subagents" {
		return pathInfo{}, false
	}
	sessDir := filepath.Dir(dir)
	if filepath.Base(filepath.Dir(filepath.Dir(sessDir))) != "projects" {
		return pathInfo{}, false
	}
	return pathInfo{sessionID: filepath.Base(sessDir), agentID: agentID}, true
}

func (a *claudeAdapter) Match(path string) bool {
	_, ok := classify(path)
	return ok
}

func (a *claudeAdapter) SessionOf(path string) string {
	info, _ := classify(path)
	return info.sessionID
}

func (a *claudeAdapter) NewParser(path string) (adapter.Parser, error) {
	info, ok := classify(path)
	if !ok {
		return nil, fmt.Errorf("claudecode: not a transcript path: %s", path)
	}
	p := newParser(info.agentID)
	p.sess.Client = a.clientOf(path)
	if info.agentID == "" {
		return p, nil
	}
	p.metaPath = strings.TrimSuffix(path, ".jsonl") + ".meta.json"
	p.loadMeta()
	return p, nil
}

// loadMeta reads the sibling .meta.json unless it was already read; it may
// be written after the transcript, so it is retried when the agent root is
// built.
func (p *Parser) loadMeta() {
	if p.metaPath == "" || p.meta != (meta{}) {
		return
	}
	if b, err := os.ReadFile(p.metaPath); err == nil {
		_ = json.Unmarshal(b, &p.meta)
	}
}

func (a *claudeAdapter) ParseHook(stdin []byte) (adapter.Signal, error) {
	var in struct {
		SessionID            string `json:"session_id"`
		TranscriptPath       string `json:"transcript_path"`
		AgentTranscriptPath  string `json:"agent_transcript_path"`
		Cwd                  string `json:"cwd"`
		HookEventName        string `json:"hook_event_name"`
		Reason               string `json:"reason"`
		NotificationType     string `json:"notification_type"`
		Message              string `json:"message"`
		LastAssistantMessage string `json:"last_assistant_message"`
	}
	if err := json.Unmarshal(stdin, &in); err != nil {
		return adapter.Signal{}, fmt.Errorf("claudecode: parse hook: %w", err)
	}
	reply := in.LastAssistantMessage
	if r := []rune(reply); len(r) > adapter.MaxReplyRunes {
		reply = string(r[len(r)-adapter.MaxReplyRunes:])
	}
	return adapter.Signal{
		Agent:                agentName,
		Event:                in.HookEventName,
		SessionID:            in.SessionID,
		TranscriptPath:       in.TranscriptPath,
		AgentTranscriptPath:  in.AgentTranscriptPath,
		Cwd:                  in.Cwd,
		Reason:               in.Reason,
		NotificationType:     in.NotificationType,
		Message:              in.Message,
		LastAssistantMessage: reply,
	}, nil
}
