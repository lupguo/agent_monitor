// Package antigravity reads Antigravity CLI (agy) transcripts
// (<data_dir>/brain/<conversationId>/.system_generated/logs/transcript_full.jsonl).
package antigravity

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lupguo/agent_monitor/internal/adapter"
)

const (
	// AgentName is the agent tag and the id namespace of agy observations.
	AgentName = "antigravity"
	// ClientName is the client tag of agy sessions.
	ClientName = "agy"

	// cwdWait bounds how long a conversation's lines are held while its
	// working directory is unknown; the cwd is not part of any span id, so
	// releasing without it only costs the repo name.
	cwdWait = 15 * time.Second
	// wallClockMax bounds the read time used as the end of a loop's final
	// generation; older reads (replays, imports) end it at its start.
	wallClockMax = 10 * time.Minute
	// maxDepth bounds the sub-agent parent chain.
	maxDepth = 8

	transcriptName = "transcript_full.jsonl"
)

type agyAdapter struct {
	dataDir string
	ws      *Workspaces
}

var _ adapter.SignalObserver = (*agyAdapter)(nil)

// New returns the adapter watching <dataDir>/brain. ws records the working
// directory of each conversation learned from hooks; it may be nil.
func New(dataDir string, ws *Workspaces) adapter.Adapter {
	return &agyAdapter{dataDir: dataDir, ws: ws}
}

// TranscriptPath returns the transcript of conversation cid under dataDir.
func TranscriptPath(dataDir, cid string) string {
	return transcriptIn(filepath.Join(dataDir, "brain"), cid)
}

func transcriptIn(brain, cid string) string {
	return filepath.Join(brain, cid, ".system_generated", "logs", transcriptName)
}

// splitPath recognises <brain>/<cid>/.system_generated/logs/transcript_full.jsonl.
func splitPath(path string) (brain, cid string, ok bool) {
	path = filepath.Clean(path)
	logs := filepath.Dir(path)
	gen := filepath.Dir(logs)
	conv := filepath.Dir(gen)
	brain = filepath.Dir(conv)
	if filepath.Base(path) != transcriptName || filepath.Base(logs) != "logs" ||
		filepath.Base(gen) != ".system_generated" || filepath.Base(brain) != "brain" {
		return "", "", false
	}
	cid = filepath.Base(conv)
	return brain, cid, cid != "" && cid != "." && cid != string(filepath.Separator)
}

func (a *agyAdapter) Name() string { return AgentName }

func (a *agyAdapter) Roots() []string { return []string{filepath.Join(a.dataDir, "brain")} }

func (a *agyAdapter) Match(path string) bool {
	_, _, ok := splitPath(path)
	return ok
}

func (a *agyAdapter) SessionOf(path string) string {
	_, cid, _ := splitPath(path)
	return cid
}

func (a *agyAdapter) NewParser(path string) (adapter.Parser, error) {
	brain, cid, ok := splitPath(path)
	if !ok {
		return nil, fmt.Errorf("antigravity: not a transcript path: %s", path)
	}
	return newParser(a, brain, cid), nil
}

func (a *agyAdapter) ParseHook(stdin []byte) (adapter.Signal, error) {
	var in struct {
		ConversationID    string   `json:"conversationId"`
		TranscriptPath    string   `json:"transcriptPath"`
		Cwd               string   `json:"cwd"`
		WorkspacePaths    []string `json:"workspacePaths"`
		HookEventName     string   `json:"hookEventName"`
		TerminationReason string   `json:"terminationReason"`
	}
	if err := json.Unmarshal(stdin, &in); err != nil {
		return adapter.Signal{}, fmt.Errorf("antigravity: parse hook: %w", err)
	}
	cwd := in.Cwd
	if cwd == "" && len(in.WorkspacePaths) > 0 {
		cwd = in.WorkspacePaths[0]
	}
	return adapter.Signal{
		Agent:          AgentName,
		Event:          in.HookEventName,
		SessionID:      in.ConversationID,
		TranscriptPath: in.TranscriptPath,
		Cwd:            cwd,
		Reason:         in.TerminationReason,
	}, nil
}

// ObserveSignal records the working directory a hook reports.
func (a *agyAdapter) ObserveSignal(s adapter.Signal) {
	if s.SessionID != "" && s.Cwd != "" {
		_ = a.ws.Record(s.SessionID, s.Cwd)
	}
}

// cwdOf returns the working directory of cid: from hooks, else from the
// CLI's prompt history, else "".
func (a *agyAdapter) cwdOf(brain, cid string) string {
	if cwd := a.ws.Get(cid); cwd != "" {
		return cwd
	}
	return historyCwd(filepath.Join(filepath.Dir(brain), "history.jsonl"), cid)
}

// historyCwd returns the workspace of the last history entry of cid.
func historyCwd(path, cid string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	cwd := ""
	for sc.Scan() {
		var e struct {
			Workspace      string `json:"workspace"`
			ConversationID string `json:"conversationId"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.ConversationID == cid && e.Workspace != "" {
			cwd = e.Workspace
		}
	}
	return cwd
}
