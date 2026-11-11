package pipeline

import (
	"strings"
	"testing"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/event"
)

func TestTruncateRunes(t *testing.T) {
	out, n, tr := Truncate(strings.Repeat("中", 10), 6)
	if out != "中中中中…[truncated 4 chars]…中中" || n != 10 || !tr {
		t.Fatalf("%q %d %v", out, n, tr)
	}
	out, n, tr = Truncate("abc", 0)
	if out != "abc" || n != 3 || tr {
		t.Fatal(out, n, tr)
	}
}

func TestRedactBuiltin(t *testing.T) {
	r, err := NewRedactor(config.Redact{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"key AKIAABCDEFGHIJKLMNOP":                "key [REDACTED:aws_access_key]",
		"x sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa": "x [REDACTED:anthropic_key]",
		"password=hunter22":                       "password=[REDACTED]",
		"a\n-----BEGIN RSA PRIVATE KEY-----\nMIIB\nxyz\n-----END RSA PRIVATE KEY-----\nb": "a\n[REDACTED:private_key]\nb",
	}
	for in, want := range cases {
		if got := r.Apply(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	r2, _ := NewRedactor(config.Redact{Enabled: true, DisableBuiltin: []string{"aws_access_key"}})
	if got := r2.Apply("AKIAABCDEFGHIJKLMNOP"); got != "AKIAABCDEFGHIJKLMNOP" {
		t.Errorf("disabled still redacted: %q", got)
	}
	r3, _ := NewRedactor(config.Redact{Enabled: true, Extra: []config.RedactRule{{Name: "corp", Pattern: `CORP-\d+`}}})
	if got := r3.Apply("id CORP-123"); got != "id [REDACTED:corp]" {
		t.Errorf("extra: %q", got)
	}
	r4, _ := NewRedactor(config.Redact{Enabled: false})
	if got := r4.Apply("password=hunter22"); got != "password=hunter22" {
		t.Errorf("disabled: %q", got)
	}
}

func TestRedactBeforeTruncate(t *testing.T) {
	const key = "AKIAABCDEFGHIJKLMNOP"
	cfg := &config.Config{Redact: config.Redact{Enabled: true}, Truncate: config.Truncate{ToolOutput: 30}}
	p, err := New(cfg, func(string) string { return "r" }, "u")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, text string
		must       []string // substrings that must appear
		mustNot    []string // substrings (key fragments) that must not appear
	}{
		// key straddles the head cut (head = 20 runes)
		{"head-straddle", strings.Repeat("a", 15) + key + strings.Repeat("b", 30),
			[]string{"…[truncated"}, []string{"AKIA", "ABCDE"}},
		// marker lands inside the kept head
		{"marker-in-head", strings.Repeat("a", 5) + key + strings.Repeat("b", 30),
			[]string{"…[truncated", "[REDACTED:"}, []string{"AKIA", "ABCDE"}},
		// key straddles the tail start (tail = last 10 runes); marker ends in tail
		{"tail-straddle", strings.Repeat("a", 30) + key,
			[]string{"…[truncated", "_key]"}, []string{"KLMNOP", "HIJK"}},
	}
	for _, c := range cases {
		in := []event.Record{{Obs: event.Observation{Output: []event.Part{{Category: event.CategoryToolOutput, Text: c.text}}}}}
		out := p.Process(in)
		got := out[0].Obs.Output[0].Text
		for _, m := range c.must {
			if !strings.Contains(got, m) {
				t.Errorf("%s: %q missing %q", c.name, got, m)
			}
		}
		for _, m := range c.mustNot {
			if strings.Contains(got, m) {
				t.Errorf("%s: %q leaks %q", c.name, got, m)
			}
		}
		if out[0].Obs.Metadata["truncated_tool_output"] == "" {
			t.Errorf("%s: missing truncated metadata", c.name)
		}
		if in[0].Obs.Metadata != nil || in[0].Obs.Output[0].Text != c.text {
			t.Errorf("%s: input mutated", c.name)
		}
	}
}

func TestProcessEnrichAndExclude(t *testing.T) {
	cfg := &config.Config{Exclude: config.Exclude{Repos: []string{"secret-*"}, Paths: []string{"/priv/**"}}}
	names := func(cwd string) string {
		if cwd == "/w/s" {
			return "secret-repo"
		}
		return "agent_monitor"
	}
	p, err := New(cfg, names, "me@x")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(cwd string) event.Record { return event.Record{Session: event.Session{Cwd: cwd}} }
	out := p.Process([]event.Record{mk("/w/s"), mk("/w/o"), mk("/priv/a/b")})
	if len(out) != 1 || out[0].Repo != "agent_monitor" || out[0].UserID != "me@x" {
		t.Fatalf("%+v", out)
	}
}
