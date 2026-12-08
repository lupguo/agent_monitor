package antigravity

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// segmenter assigns transcript steps to turns. A user input starts a turn;
// every other step belongs to the current one, including the loops agy runs
// after a turn's loop ended (a background task or sub-agent reporting back),
// so one request stays one trace. Only a conversation that does not start
// with a user input opens a continuation turn at its first step.
type segmenter struct{ key string }

// next returns the turn key of l and whether l starts that turn.
func (s *segmenter) next(cid string, l *line) (key string, started bool) {
	if l.Type == typeUserInput || s.key == "" {
		s.key = stepKey(cid, l.step())
		return s.key, true
	}
	return s.key, false
}

// stepKey is "<cid>#<step>", unique across the conversations of a session.
func stepKey(cid string, step int) string { return fmt.Sprintf("%s#%d", cid, step) }

// turnKeyAt returns the key of the turn holding step in the transcript of cid.
func turnKeyAt(path, cid string, step int) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var s segmenter
	for {
		b, err := r.ReadBytes('\n')
		if err != nil {
			return "", false // a partial last line is not complete yet
		}
		var l line
		if json.Unmarshal(b, &l) != nil {
			continue
		}
		key, _ := s.next(cid, &l)
		if l.step() == step {
			return key, true
		}
	}
}

// readFirstLine returns the first complete line of path.
func readFirstLine(path string) (*line, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("no complete line yet")
		}
		return nil, err
	}
	var l line
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// placement locates a sub-agent conversation inside its root's trace.
type placement struct {
	root      string // root conversation id: the Langfuse session
	traceKey  string // the root turn the sub-agent was spawned in
	parentCID string // the conversation that spawned it
	spawnStep int    // step of the invoke_subagent result in parentCID
	typeName  string
	role      string
	cwd       string
}

// link is brain/<parent>/.system_generated/subagents/<child>.json.
type link struct {
	SubagentDescriptor struct {
		TypeName string `json:"typeName"`
		Role     string `json:"role"`
	} `json:"subagentDescriptor"`
	SpawnStepIndex int      `json:"spawnStepIndex"`
	WorkspaceURIs  []string `json:"workspaceUris"`
}

// errPending means cid may be a sub-agent whose link or parent step is not
// on disk yet.
var errPending = errors.New("antigravity: sub-agent placement pending")

// placementOf reports whether cid is a sub-agent and, if so, where it goes.
// errPending asks the caller to retry later.
func (a *agyAdapter) placementOf(brain, cid string, depth int) (placement, bool, error) {
	if depth > maxDepth {
		return placement{}, false, nil
	}
	first, err := readFirstLine(transcriptIn(brain, cid))
	if err != nil {
		return placement{}, false, errPending
	}
	if first.Type != typeSystem {
		return placement{}, false, nil
	}
	parent := senderOf(first.Content)
	if parent == "" || parent == cid {
		return placement{}, false, nil
	}
	b, err := os.ReadFile(filepath.Join(brain, parent, ".system_generated", "subagents", cid+".json"))
	if err != nil {
		// agy writes the parent's transcript before the child starts: no
		// parent transcript means the sender is not a conversation here.
		if _, serr := os.Stat(transcriptIn(brain, parent)); errors.Is(serr, os.ErrNotExist) {
			return placement{}, false, nil
		}
		return placement{}, false, errPending
	}
	var lk link
	if err := json.Unmarshal(b, &lk); err != nil {
		return placement{}, false, errPending
	}
	pl := placement{
		parentCID: parent,
		spawnStep: lk.SpawnStepIndex,
		typeName:  lk.SubagentDescriptor.TypeName,
		role:      lk.SubagentDescriptor.Role,
	}
	pp, parentIsChild, err := a.placementOf(brain, parent, depth+1)
	if err != nil {
		return placement{}, false, err
	}
	if parentIsChild {
		pl.root, pl.traceKey, pl.cwd = pp.root, pp.traceKey, pp.cwd
	} else {
		key, ok := turnKeyAt(transcriptIn(brain, parent), parent, lk.SpawnStepIndex)
		if !ok {
			return placement{}, false, errPending
		}
		pl.root, pl.traceKey, pl.cwd = parent, key, a.cwdOf(brain, parent)
	}
	if pl.cwd == "" && len(lk.WorkspaceURIs) > 0 {
		pl.cwd = strings.TrimPrefix(lk.WorkspaceURIs[0], "file://")
	}
	return pl, true, nil
}
