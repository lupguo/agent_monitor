package grok

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSplitPath(t *testing.T) {
	tests := []struct {
		path string
		root string
		id   string
		ok   bool
	}{
		{"/h/.grok/sessions/%2Ftmp/01a26419-32e3/updates.jsonl", "/h/.grok/sessions", "01a26419-32e3", true},
		{"/h/.grok/sessions/group-id/abc/updates.jsonl", "/h/.grok/sessions", "abc", true},
		{"/h/.grok/sessions/group-id/abc/chat_history.jsonl", "", "", false},
		{"/h/.grok/sessions/group-id/updates.jsonl", "", "", false},
		{"/h/.grok/updates.jsonl", "", "", false},
	}
	for _, tt := range tests {
		root, id, ok := splitPath(tt.path)
		if ok != tt.ok || root != tt.root || id != tt.id {
			t.Errorf("splitPath(%q) = %q, %q, %v; want %q, %q, %v", tt.path, root, id, ok, tt.root, tt.id, tt.ok)
		}
	}
}

func TestAdapterMatchAndSession(t *testing.T) {
	a := New("/h/.grok")
	p := "/h/.grok/sessions/%2Ftmp/sid-1/updates.jsonl"
	if !a.Match(p) {
		t.Fatalf("Match(%q) = false", p)
	}
	if a.SessionOf(p) != "sid-1" {
		t.Fatalf("SessionOf = %q", a.SessionOf(p))
	}
	if got := a.Roots(); len(got) != 1 || got[0] != "/h/.grok/sessions" {
		t.Fatalf("Roots = %v", got)
	}
	if a.Match("/h/.grok/sessions/%2Ftmp/sid-1/events.jsonl") {
		t.Fatal("events.jsonl must not match")
	}
}

func TestParseHook(t *testing.T) {
	a := New("/h/.grok")
	stdin := []byte(`{
		"cwd": "/private/tmp",
		"hookEventName": "session_end",
		"hook_event_name": "SessionEnd",
		"reason": "exit",
		"sessionId": "01a26419-32e3-7dc1-ad1e-6c0783fbe05e",
		"session_id": "01a26419-32e3-7dc1-ad1e-6c0783fbe05e",
		"transcriptPath": "/h/.grok/sessions/%2Fprivate%2Ftmp/01a26419-32e3-7dc1-ad1e-6c0783fbe05e/updates.jsonl",
		"transcript_path": "/h/.grok/sessions/%2Fprivate%2Ftmp/01a26419-32e3-7dc1-ad1e-6c0783fbe05e/updates.jsonl"
	}`)
	sig, err := a.ParseHook(stdin)
	if err != nil {
		t.Fatal(err)
	}
	if sig.Agent != AgentName || sig.Event != "SessionEnd" ||
		sig.SessionID != "01a26419-32e3-7dc1-ad1e-6c0783fbe05e" ||
		sig.Cwd != "/private/tmp" ||
		sig.TranscriptPath != "/h/.grok/sessions/%2Fprivate%2Ftmp/01a26419-32e3-7dc1-ad1e-6c0783fbe05e/updates.jsonl" {
		t.Fatalf("signal = %+v", sig)
	}
}

func TestParseHookSessionStartHasNoTranscript(t *testing.T) {
	a := New("/h/.grok")
	sig, err := a.ParseHook([]byte(`{"cwd":"/w","hookEventName":"session_start","hook_event_name":"SessionStart","sessionId":"s","session_id":"s","source":"new"}`))
	if err != nil {
		t.Fatal(err)
	}
	if sig.Event != "SessionStart" || sig.SessionID != "s" || sig.Cwd != "/w" || sig.TranscriptPath != "" {
		t.Fatalf("signal = %+v", sig)
	}
}

func TestCwdOf(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), []byte(`{"info":{"id":"s","cwd":"/Users/x/proj"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cwdOf(dir); got != "/Users/x/proj" {
		t.Fatalf("cwdOf = %q", got)
	}

	// Without a summary the group directory name carries the cwd.
	enc := filepath.Join(t.TempDir(), "%2FUsers%2Fx%2Fproj", "sid")
	if err := os.MkdirAll(enc, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := cwdOf(enc); got != "/Users/x/proj" {
		t.Fatalf("cwdOf(encoded) = %q", got)
	}
}
