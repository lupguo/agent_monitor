//go:build e2e

// Package e2e imports the synthetic Claude Code fixture into a real Langfuse
// (deploy/langfuse-dev) and reads it back through the public API.
//
//	AM_E2E_HOST        default http://localhost:3000
//	AM_E2E_PUBLIC_KEY  default pk-lf-agentmonitor-dev
//	AM_E2E_SECRET_KEY  default sk-lf-agentmonitor-dev
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/importer"
)

const (
	fixtureDir     = "../../internal/adapter/claudecode/testdata/projects"
	fixtureSession = "s1"
	pollTimeout    = 120 * time.Second
	pollInterval   = 2 * time.Second
)

var wantNames = []string{"turn", "tool:Bash", "mcp:plugin_context7_context7/query-docs", "agent:general-purpose"}

const wantModel = "claude-opus-5-5"

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// observation is the subset of a /api/public/v2/observations item we check.
type observation struct {
	ID      string `json:"id"`
	TraceID string `json:"traceId"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Model   string `json:"model"`
}

func TestImportReachesLangfuse(t *testing.T) {
	host := strings.TrimRight(env("AM_E2E_HOST", "http://localhost:3000"), "/")
	pk := env("AM_E2E_PUBLIC_KEY", "pk-lf-agentmonitor-dev")
	sk := env("AM_E2E_SECRET_KEY", "sk-lf-agentmonitor-dev")
	if err := checkHealth(host); err != nil {
		t.Fatalf("Langfuse at %s is not healthy (start deploy/langfuse-dev first): %v", host, err)
	}

	sessionID := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude")
	copyFixture(t, filepath.Join(claudeDir, "projects"), sessionID)

	cfg, err := config.Load(filepath.Join(root, "missing.yaml")) // defaults
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = filepath.Join(root, "state")
	cfg.Agents.ClaudeCode.Enabled = true
	cfg.Agents.Antigravity.Enabled = false
	cfg.Agents.ClaudeCode.ConfigDirs = []config.ConfigDir{{Dir: claudeDir, Client: wantClient}}
	cfg.Langfuse.Host, cfg.Langfuse.PublicKey, cfg.Langfuse.SecretKey = host, pk, sk
	cfg.Langfuse.Environment = "e2e"

	var out bytes.Buffer
	if err := importer.Run(context.Background(), &out, cfg, importer.Options{Session: sessionID}); err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	t.Logf("import output:\n%s", out.String())
	if !strings.Contains(out.String(), "uploaded") {
		t.Fatalf("import did not upload:\n%s", out.String())
	}

	obs := pollObservations(t, host, pk, sk, sessionID)
	traces := map[string]bool{}
	names := map[string]bool{}
	hasGen := false
	for _, o := range obs {
		traces[o.TraceID] = true
		names[o.Name] = true
		if o.Type == "GENERATION" && o.Model == wantModel {
			hasGen = true
		}
	}
	if len(traces) != 1 {
		t.Errorf("session %s spans %d traces, want 1: %v", sessionID, len(traces), traces)
	}
	for _, n := range wantNames {
		if !names[n] {
			t.Errorf("no observation named %q; got %v", n, names)
		}
	}
	if !hasGen {
		t.Errorf("no GENERATION with model %q in %+v", wantModel, obs)
	}
	for id := range traces {
		tags, client, err := traceClient(host, pk, sk, id)
		if err != nil {
			t.Fatalf("read trace %s: %v", id, err)
		}
		if !contains(tags, wantClientTag) || !contains(tags, "agent:claude-code") || client != wantClient {
			t.Errorf("trace %s tags = %v client = %q, want %q, agent:claude-code and client %q",
				id, tags, client, wantClientTag, wantClient)
		}
	}
}

const (
	wantClient    = "e2e-client"
	wantClientTag = "client:" + wantClient
)

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// traceClient reads the trace tags and client metadata off one observation of
// the trace through the v2 read path (the v1 traces endpoint is not fed by
// OTLP ingestion in Langfuse v4).
func traceClient(host, pk, sk, traceID string) ([]string, string, error) {
	q := url.Values{"traceId": {traceID}, "fields": {"core,metadata"}, "limit": {"1"}}
	req, err := http.NewRequest(http.MethodGet, host+"/api/public/v2/observations?"+q.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	req.SetBasicAuth(pk, sk)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %s", resp.Status)
	}
	var page struct {
		Data []struct {
			Metadata struct {
				Client string   `json:"client"`
				Tags   []string `json:"attributes.langfuse.trace.tags"`
			} `json:"metadata"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return nil, "", err
	}
	if len(page.Data) == 0 {
		return nil, "", fmt.Errorf("no observations")
	}
	m := page.Data[0].Metadata
	return m.Tags, m.Client, nil
}

func checkHealth(host string) error {
	resp, err := http.Get(host + "/api/public/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %s", resp.Status)
	}
	return nil
}

// copyFixture copies the Task 2 fixture tree to dst, renaming session s1 to id
// in file names and content, and dates the files 2h back.
func copyFixture(t *testing.T, dst, id string) {
	t.Helper()
	err := filepath.WalkDir(fixtureDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fixtureDir, p)
		parts := strings.Split(rel, string(filepath.Separator))
		for i, s := range parts {
			if s == fixtureSession {
				parts[i] = id
			} else if s == fixtureSession+".jsonl" {
				parts[i] = id + ".jsonl"
			}
		}
		target := filepath.Join(dst, filepath.Join(parts...))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		b = bytes.ReplaceAll(b, []byte(`"sessionId":"`+fixtureSession+`"`), []byte(`"sessionId":"`+id+`"`))
		if err := os.WriteFile(target, b, 0o644); err != nil {
			return err
		}
		// A finished session: import does not flush files touched within
		// daemon.idle_flush, which may still be live.
		old := time.Now().Add(-2 * time.Hour)
		return os.Chtimes(target, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// pollObservations reads the session's observations from the Langfuse v4
// real-time read path until every expected name is present or pollTimeout
// passes, and returns the last result.
func pollObservations(t *testing.T, host, pk, sk, sessionID string) []observation {
	t.Helper()
	deadline := time.Now().Add(pollTimeout)
	for {
		obs, err := listObservations(host, pk, sk, sessionID)
		if err != nil {
			t.Logf("list observations: %v", err)
		} else if complete(obs) || time.Now().After(deadline) {
			return obs
		}
		if time.Now().After(deadline) {
			t.Fatalf("observations of session %s not readable within %s: %v", sessionID, pollTimeout, err)
		}
		time.Sleep(pollInterval)
	}
}

func complete(obs []observation) bool {
	seen := map[string]bool{}
	for _, o := range obs {
		seen[o.Name] = true
		if o.Type == "GENERATION" && o.Model == wantModel {
			seen["generation"] = true
		}
	}
	for _, n := range append(wantNames, "generation") {
		if !seen[n] {
			return false
		}
	}
	return true
}

func listObservations(host, pk, sk, sessionID string) ([]observation, error) {
	var all []observation
	cursor := ""
	for {
		q := url.Values{"sessionId": {sessionID}, "fields": {"core,basic,model"}, "limit": {"1000"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		req, err := http.NewRequest(http.MethodGet, host+"/api/public/v2/observations?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(pk, sk)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data []observation `json:"data"`
			Meta struct {
				Cursor string `json:"cursor"`
			} `json:"meta"`
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("status %s", resp.Status)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.Meta.Cursor == "" {
			return all, nil
		}
		cursor = page.Meta.Cursor
	}
}
