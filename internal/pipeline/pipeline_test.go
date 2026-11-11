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
	cfg := &config.Config{Redact: config.Redact{Enabled: true}, Truncate: config.Truncate{ToolOutput: 30}}
	p, err := New(cfg, func(string) string { return "r" }, "u")
	if err != nil {
		t.Fatal(err)
	}
	txt := strings.Repeat("a", 20) + "AKIAABCDEFGHIJKLMNOP" + strings.Repeat("b", 20)
	in := []event.Record{{Obs: event.Observation{Output: []event.Part{{Category: event.CategoryToolOutput, Text: txt}}}}}
	out := p.Process(in)
	got := out[0].Obs.Output[0].Text
	if strings.Contains(got, "AKIA") || !strings.Contains(got, "…[truncated") {
		t.Fatalf("got %q", got)
	}
	if out[0].Obs.Metadata["truncated_tool_output"] == "" {
		t.Error("missing truncated metadata")
	}
	if in[0].Obs.Metadata != nil || in[0].Obs.Output[0].Text != txt {
		t.Error("input mutated")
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
