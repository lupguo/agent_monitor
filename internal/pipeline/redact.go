package pipeline

import (
	"fmt"
	"regexp"

	"github.com/lupguo/agent_monitor/internal/config"
)

type rule struct {
	name string
	re   *regexp.Regexp
	repl string
}

type builtin struct{ name, pattern, repl string }

var builtins = []builtin{
	{"private_key", `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`, ""},
	{"anthropic_key", `sk-ant-[A-Za-z0-9_\-]{20,}`, ""},
	{"langfuse_key", `sk-lf-[A-Za-z0-9\-]{8,}`, ""},
	{"openai_key", `sk-[A-Za-z0-9_\-]{20,}`, ""},
	{"github_token", `gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,}`, ""},
	{"aws_access_key", `AKIA[0-9A-Z]{16}`, ""},
	{"jwt", `eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`, ""},
	{"kv_secret", `(?i)((?:password|passwd|secret|token|api[_-]?key|access[_-]?key)["']?\s*[:=]\s*["']?)([^\s"',;]{6,})`, "${1}[REDACTED]"},
}

// Redactor replaces secrets in text.
type Redactor struct{ rules []rule }

// NewRedactor builds a Redactor; a disabled config yields a no-op one.
func NewRedactor(cfg config.Redact) (*Redactor, error) {
	r := &Redactor{}
	if !cfg.Enabled {
		return r, nil
	}
	disabled := map[string]bool{}
	for _, n := range cfg.DisableBuiltin {
		disabled[n] = true
	}
	add := func(name, pattern, repl string) error {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("redact rule %q: %w", name, err)
		}
		if repl == "" {
			repl = "[REDACTED:" + name + "]"
		}
		r.rules = append(r.rules, rule{name, re, repl})
		return nil
	}
	for _, b := range builtins {
		if disabled[b.name] {
			continue
		}
		if err := add(b.name, b.pattern, b.repl); err != nil {
			return nil, err
		}
	}
	for _, e := range cfg.Extra {
		if err := add(e.Name, e.Pattern, e.Replace); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Apply redacts s.
func (r *Redactor) Apply(s string) string {
	for _, ru := range r.rules {
		s = ru.re.ReplaceAllString(s, ru.repl)
	}
	return s
}
