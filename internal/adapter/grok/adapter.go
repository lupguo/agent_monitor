// Package grok reads Grok CLI sessions
// (<data_dir>/sessions/<encoded-cwd>/<session-id>/updates.jsonl).
package grok

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

const (
	// AgentName is the agent tag and the id namespace of grok observations.
	AgentName = "grok"
	// ClientName is the client tag of grok sessions.
	ClientName = "grok"

	// transcriptName is the authoritative session log; other files of a
	// session directory (chat_history.jsonl, events.jsonl) are not read.
	transcriptName = "updates.jsonl"
)

type grokAdapter struct {
	dataDir string
}

// New returns the adapter watching <dataDir>/sessions.
func New(dataDir string) adapter.Adapter {
	return &grokAdapter{dataDir: dataDir}
}

// TranscriptPath returns the update log of session id under dataDir, whose
// group directory is the URL-encoded working directory.
func TranscriptPath(dataDir, cwd, id string) string {
	group := url.PathEscape(cwd)
	if escaped := strings.ReplaceAll(url.QueryEscape(cwd), "+", "%20"); escaped != "" {
		group = escaped
	}
	return filepath.Join(dataDir, "sessions", group, id, transcriptName)
}

// splitPath recognises <sessions>/<group>/<session-id>/updates.jsonl and
// returns the sessions root and the session id.
func splitPath(path string) (root, id string, ok bool) {
	p := filepath.Clean(path)
	if filepath.Base(p) != transcriptName {
		return "", "", false
	}
	dir := filepath.Dir(p)
	root = filepath.Dir(filepath.Dir(dir))
	if filepath.Base(root) != "sessions" {
		return "", "", false
	}
	id = filepath.Base(dir)
	if id == "" || id == "." || id == string(filepath.Separator) {
		return "", "", false
	}
	return root, id, true
}

// groupOf returns the encoded-cwd group directory of a session dir.
func groupOf(path string) string {
	return filepath.Base(filepath.Dir(filepath.Clean(path)))
}

func (a *grokAdapter) Name() string { return AgentName }

func (a *grokAdapter) Roots() []string { return []string{filepath.Join(a.dataDir, "sessions")} }

func (a *grokAdapter) Match(path string) bool {
	_, _, ok := splitPath(path)
	return ok
}

func (a *grokAdapter) SessionOf(path string) string {
	_, id, _ := splitPath(path)
	return id
}

func (a *grokAdapter) NewParser(path string) (adapter.Parser, error) {
	_, id, ok := splitPath(path)
	if !ok {
		return nil, fmt.Errorf("grok: not a session log path: %s", path)
	}
	return newParser(filepath.Dir(path), id), nil
}

// ParseHook reads the hook stdin envelope. Grok sends both camelCase and
// snake_case spellings of the top-level keys; hook_event_name carries the
// PascalCase event name and hookEventName its snake_case form.
func (a *grokAdapter) ParseHook(stdin []byte) (adapter.Signal, error) {
	var in struct {
		SessionID         string `json:"session_id"`
		SessionIDSnake    string `json:"sessionId"`
		TranscriptPath    string `json:"transcript_path"`
		TranscriptSnake   string `json:"transcriptPath"`
		Cwd               string `json:"cwd"`
		WorkspaceRoot     string `json:"workspaceRoot"`
		HookEventName     string `json:"hook_event_name"`
		HookEventCamel    string `json:"hookEventName"`
		PromptID          string `json:"promptId"`
		LastAssistantText string `json:"last_assistant_message"`
		Reason            string `json:"reason"`
	}
	if err := json.Unmarshal(stdin, &in); err != nil {
		return adapter.Signal{}, fmt.Errorf("grok: parse hook: %w", err)
	}
	sig := adapter.Signal{
		Agent:                AgentName,
		Event:                firstNonEmpty(in.HookEventName, in.HookEventCamel),
		SessionID:            firstNonEmpty(in.SessionID, in.SessionIDSnake),
		TranscriptPath:       firstNonEmpty(in.TranscriptPath, in.TranscriptSnake),
		Cwd:                  firstNonEmpty(in.Cwd, in.WorkspaceRoot),
		Reason:               in.Reason,
		LastAssistantMessage: in.LastAssistantText,
	}
	return sig, nil
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// cwdOf returns the working directory recorded in the session's summary.json,
// else the decoded group directory name (both absent for a session that
// never wrote a summary).
func cwdOf(sessionDir string) string {
	var s struct {
		Info struct {
			Cwd string `json:"cwd"`
		} `json:"info"`
	}
	if b, err := os.ReadFile(filepath.Join(sessionDir, "summary.json")); err == nil {
		if json.Unmarshal(b, &s) == nil && s.Info.Cwd != "" {
			return s.Info.Cwd
		}
	}
	group := groupOf(sessionDir)
	if dec, err := url.PathUnescape(group); err == nil && strings.HasPrefix(dec, "/") {
		return dec
	}
	return ""
}
