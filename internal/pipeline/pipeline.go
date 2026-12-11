package pipeline

import (
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/event"
)

const (
	traceNameRunes     = 60
	statusMessageRunes = 200
)

// Pipeline enriches, filters, redacts and truncates records.
type Pipeline struct {
	cfg    *config.Config
	names  func(cwd string) string
	userID string
	red    *Redactor
	paths  []string
}

func New(cfg *config.Config, names func(cwd string) string, userID string) (*Pipeline, error) {
	red, err := NewRedactor(cfg.Redact)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	var paths []string
	for _, p := range cfg.Exclude.Paths {
		if home != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
			p = home + p[1:]
		}
		paths = append(paths, p)
	}
	return &Pipeline{cfg: cfg, names: names, userID: userID, red: red, paths: paths}, nil
}

// Excluded reports whether the repo or cwd matches the exclude config.
func (p *Pipeline) Excluded(repo, cwd string) bool {
	for _, g := range p.cfg.Exclude.Repos {
		if ok, _ := path.Match(g, repo); ok {
			return true
		}
	}
	for _, g := range p.paths {
		if pre, ok := strings.CutSuffix(g, "/**"); ok {
			if cwd == pre || strings.HasPrefix(cwd, pre+"/") {
				return true
			}
		} else if ok, _ := path.Match(g, cwd); ok {
			return true
		}
	}
	return false
}

func (p *Pipeline) limit(c event.Category) int {
	t := p.cfg.Truncate
	switch c {
	case event.CategoryPrompt:
		return t.Prompt
	case event.CategoryAssistant:
		return t.Assistant
	case event.CategoryThinking:
		return t.Thinking
	case event.CategoryToolInput:
		return t.ToolInput
	case event.CategoryToolOutput:
		return t.ToolOutput
	case event.CategorySystem:
		return t.System
	case event.CategoryTools:
		return t.Tools
	}
	return 0
}

// Process returns the enriched, non-excluded, redacted, truncated records.
func (p *Pipeline) Process(recs []event.Record) []event.Record {
	out := make([]event.Record, 0, len(recs))
	for _, rec := range recs {
		rec.Repo = p.names(rec.Session.Cwd)
		rec.UserID = p.userID
		if p.Excluded(rec.Repo, rec.Session.Cwd) {
			continue
		}
		meta := make(map[string]string, len(rec.Obs.Metadata))
		for k, v := range rec.Obs.Metadata {
			meta[k] = v
		}
		maxOrig := map[event.Category]int{}
		proc := func(in []event.Part) []event.Part {
			if in == nil {
				return nil
			}
			res := make([]event.Part, len(in))
			for i, part := range in {
				s := p.red.Apply(part.Text)
				s, n, tr := Truncate(s, p.limit(part.Category))
				if tr && n > maxOrig[part.Category] {
					maxOrig[part.Category] = n
				}
				part.Text = s
				res[i] = part
			}
			return res
		}
		rec.Obs.Input = proc(rec.Obs.Input)
		rec.Obs.Output = proc(rec.Obs.Output)
		// Redact before cutting so a secret at the cut is never half-kept.
		rec.TraceName = firstRunes(p.red.Apply(rec.TraceName), traceNameRunes)
		rec.Obs.StatusMessage = firstRunes(p.red.Apply(rec.Obs.StatusMessage), statusMessageRunes)
		for c, n := range maxOrig {
			meta["truncated_"+string(c)] = strconv.Itoa(n)
		}
		if len(meta) > 0 {
			rec.Obs.Metadata = meta
		}
		out = append(out, rec)
	}
	return out
}

// Redact applies the configured secret redaction to s.
func (p *Pipeline) Redact(s string) string { return p.red.Apply(s) }
