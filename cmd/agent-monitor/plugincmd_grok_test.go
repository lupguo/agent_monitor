package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lupguo/agent_monitor/internal/config"
)

// fakeGrok is a shell stand-in for the grok CLI. It logs its arguments to
// calls.log and is steered by marker files in its directory: installed,
// validate_fail, install_fail, install_noop, uninstall_noop. A successful
// install copies the staged plugin to staged/.
const fakeGrok = `#!/bin/sh
D=$(cd "$(dirname "$0")" && pwd)
echo "$*" >> "$D/calls.log"
case "$1 $2" in
"plugin validate")
  if [ -f "$D/validate_fail" ]; then echo "Plugin manifest is invalid"; exit 1; fi
  echo "Plugin manifest is valid." ;;
"plugin list")
  if [ -f "$D/installed" ]; then
    printf '[{"status":"installed","name":"other","version":"1"},{"status":"installed","name":"agent-monitor","version":"0.2.0","path":"/p/agent-monitor"}]\n'
  else
    echo '[]'
  fi ;;
"plugin install")
  if [ -f "$D/install_fail" ]; then echo "Error: cannot install"; exit 1; fi
  rm -rf "$D/staged"; cp -R "$3" "$D/staged"
  [ -f "$D/install_noop" ] || echo true > "$D/installed"
  echo "Installed 1 plugin(s) from $3: agent-monitor" ;;
"plugin uninstall")
  [ -f "$D/uninstall_noop" ] || rm -f "$D/installed"
  echo "Uninstalled plugin agent-monitor" ;;
"plugin enable")
  echo true > "$D/installed" ;;
"inspect")
  echo '{"folder_trust":{"enabled":true}}' ;;
*)
  echo "grok 1.0.106 (f5c6f2a85b5a)" ;;
esac
`

type grokFixture struct {
	t          *testing.T
	dir        string
	grok       string
	configPath string
	daemonErr  error
	daemonRuns int
}

func newGrokFixture(t *testing.T, withKeys bool) *grokFixture {
	t.Setenv("LANGFUSE_PUBLIC_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")
	f := &grokFixture{t: t, dir: t.TempDir()}
	f.grok = filepath.Join(f.dir, "grok")
	if err := os.WriteFile(f.grok, []byte(fakeGrok), 0o755); err != nil {
		t.Fatal(err)
	}
	f.configPath = filepath.Join(t.TempDir(), "config.yaml")
	y := "state_dir: " + filepath.Dir(f.configPath) + "\n"
	if withKeys {
		y += "langfuse: {public_key: pk, secret_key: sk}\n"
	}
	if err := os.WriteFile(f.configPath, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *grokFixture) mark(name string) {
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte("true"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *grokFixture) run(args ...string) (code int, stdout, stderr string) {
	exe := filepath.Join(f.dir, "agent-monitor-binary")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	deps := pluginDeps{
		exe: func() (string, error) { return exe, nil },
		ensureDaemon: func(*config.Config, string) error {
			f.daemonRuns++
			return f.daemonErr
		},
	}
	var out, errOut strings.Builder
	code = runPlugin(append(args, "--grok", f.grok, "--config", f.configPath), &out, &errOut, deps)
	return code, out.String(), errOut.String()
}

// calls returns the grok invocations with the staging path masked.
func (f *grokFixture) calls() []string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		fields := strings.Fields(l)
		for i, s := range fields {
			if strings.Contains(s, "agent-monitor-grok-") {
				fields[i] = "<stage>"
			}
		}
		l = strings.Join(fields, " ")
		if fields[0] == "plugin" && len(fields) > 1 && (fields[1] == "validate" || fields[1] == "install") {
			l = "plugin " + fields[1] + " <stage>"
			if fields[1] == "install" {
				l += " --trust"
			}
		}
		out = append(out, l)
	}
	return out
}

func TestGrokInstallSuccess(t *testing.T) {
	f := newGrokFixture(t, true)
	code, out, errOut := f.run("install", "grok")
	if code != 0 {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
	want := []string{"--version", "plugin validate <stage>", "plugin list --json", "plugin install <stage> --trust", "plugin list --json", "inspect --json"}
	if got := strings.Join(f.calls(), ";"); got != strings.Join(want, ";") {
		t.Fatalf("calls %v\nwant %v", got, want)
	}
	if f.daemonRuns != 1 {
		t.Fatalf("ensureDaemon ran %d times", f.daemonRuns)
	}
	if !strings.Contains(out, "agent:grok") {
		t.Errorf("stdout %q", out)
	}

	staged := filepath.Join(f.dir, "staged")
	var manifest struct {
		Name    string
		Version string
	}
	b, _ := os.ReadFile(filepath.Join(staged, "plugin.json"))
	if json.Unmarshal(b, &manifest) != nil || manifest.Name != "agent-monitor" || manifest.Version == "" {
		t.Errorf("plugin.json %s", b)
	}
	hooks, _ := os.ReadFile(filepath.Join(staged, "hooks", "hooks.json"))
	hs := string(hooks)
	for _, s := range []string{`"SessionStart"`, `"UserPromptSubmit"`, `"PostToolUse"`, `"Stop"`, `"SessionEnd"`, `"SubagentStop"`,
		`"matcher": "*"`, `${GROK_PLUGIN_ROOT}/bin/agent-monitor` + `\" hook --agent grok --config '` + f.configPath + `'`} {
		if !strings.Contains(hs, s) {
			t.Errorf("hooks.json lacks %s:\n%s", s, hs)
		}
	}
	if strings.Contains(hs, "PreToolUse") {
		t.Errorf("hooks.json must not register PreToolUse")
	}
	if st, err := os.Stat(filepath.Join(staged, "bin", "agent-monitor")); err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("staged binary: %v", err)
	}
}

func TestGrokInstallReinstalls(t *testing.T) {
	f := newGrokFixture(t, true)
	f.mark("installed")
	if code, _, errOut := f.run("install", "grok"); code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	want := []string{"--version", "plugin validate <stage>", "plugin list --json", "plugin uninstall agent-monitor",
		"plugin install <stage> --trust", "plugin list --json", "inspect --json"}
	if got := strings.Join(f.calls(), ";"); got != strings.Join(want, ";") {
		t.Fatalf("calls %v\nwant %v", got, want)
	}
}

func TestGrokInstallFailures(t *testing.T) {
	for _, c := range []struct {
		name    string
		keys    bool
		marker  string
		grok    string
		daemon  error
		wantErr []string
	}{
		{name: "no grok", keys: true, grok: "/nonexistent/grok", wantErr: []string{"find grok", "grok not found"}},
		{name: "no keys", keys: false, wantErr: []string{"check config", "public_key"}},
		{name: "validate", keys: true, marker: "validate_fail", wantErr: []string{"grok plugin validate", "invalid"}},
		{name: "install", keys: true, marker: "install_fail", wantErr: []string{"grok plugin install", "cannot install"}},
		{name: "verify", keys: true, marker: "install_noop", wantErr: []string{"verify install", "does not show agent-monitor"}},
		{name: "daemon", keys: true, daemon: errors.New("no answer"), wantErr: []string{"start daemon", "no answer", "plugin is installed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGrokFixture(t, c.keys)
			if c.marker != "" {
				f.mark(c.marker)
			}
			if c.grok != "" {
				f.grok = c.grok
			}
			f.daemonErr = c.daemon
			code, _, errOut := f.run("install", "grok")
			if code != 1 {
				t.Fatalf("code %d stderr %s", code, errOut)
			}
			for _, w := range c.wantErr {
				if !strings.Contains(errOut, w) {
					t.Errorf("stderr lacks %q: %s", w, errOut)
				}
			}
		})
	}
}

func TestGrokInstallDisabledAgent(t *testing.T) {
	f := newGrokFixture(t, true)
	b, _ := os.ReadFile(f.configPath)
	if err := os.WriteFile(f.configPath, append(b, []byte("agents: {grok: {enabled: false}}\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := f.run("install", "grok")
	if code != 1 || !strings.Contains(errOut, "agents.grok.enabled") {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
}

func TestGrokUninstall(t *testing.T) {
	f := newGrokFixture(t, false)
	f.mark("installed")
	code, out, errOut := f.run("uninstall", "grok")
	if code != 0 || !strings.Contains(out, "uninstalled") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	if got := strings.Join(f.calls(), ";"); got != "plugin list --json;plugin uninstall agent-monitor;plugin list --json" {
		t.Fatalf("calls %s", got)
	}
}

func TestGrokUninstallNotInstalled(t *testing.T) {
	f := newGrokFixture(t, false)
	code, out, _ := f.run("uninstall", "grok")
	if code != 0 || !strings.Contains(out, "not installed") {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestGrokUninstallStillListed(t *testing.T) {
	f := newGrokFixture(t, false)
	f.mark("installed")
	f.mark("uninstall_noop")
	code, _, errOut := f.run("uninstall", "grok")
	if code != 1 || !strings.Contains(errOut, "still lists") {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
}

func TestGrokPluginStatus(t *testing.T) {
	f := newGrokFixture(t, false)
	f.mark("installed")
	code, out, _ := f.run("status", "grok")
	for _, w := range []string{"grok: " + f.grok, "1.0.106", "plugin: installed, version 0.2.0", "daemon: stopped"} {
		if !strings.Contains(out, w) {
			t.Errorf("status lacks %q:\n%s", w, out)
		}
	}
	if code != 0 {
		t.Fatalf("code %d", code)
	}
}
