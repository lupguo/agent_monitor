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

// fakeAgy is a shell stand-in for the agy CLI. It logs its arguments to
// calls.log and is steered by marker files in its directory: installed
// (content true|false = enabled), validate_fail, install_fail,
// install_disabled, uninstall_noop. A successful install copies the staged
// plugin to staged/.
const fakeAgy = `#!/bin/sh
D=$(cd "$(dirname "$0")" && pwd)
echo "$*" >> "$D/calls.log"
case "$1 $2" in
"plugin validate")
  if [ -f "$D/validate_fail" ]; then echo "Validation failed: bad hooks"; exit 1; fi
  echo "Validation passed" ;;
"plugin list")
  if [ -f "$D/installed" ]; then
    printf '[{"name":"agy-hud","enabled":true},{"name":"agent-monitor","enabled":%s,"version":"x","path":"/p/agent-monitor"}]\n' "$(cat "$D/installed")"
  else
    echo '[{"name":"agy-hud","enabled":true}]'
  fi ;;
"plugin install")
  if [ -f "$D/install_fail" ]; then echo "Error: install target is broken"; exit 1; fi
  rm -rf "$D/staged"; cp -R "$3" "$D/staged"
  if [ -f "$D/install_disabled" ]; then echo false > "$D/installed"; else echo true > "$D/installed"; fi
  echo "installed" ;;
"plugin uninstall")
  [ -f "$D/uninstall_noop" ] || rm -f "$D/installed"
  echo "Uninstalled plugin \"$3\"" ;;
"plugin enable")
  echo true > "$D/installed" ;;
*)
  echo 1.5.16 ;;
esac
`

type pluginFixture struct {
	t          *testing.T
	dir        string // fake agy dir
	agy        string
	configPath string
	daemonErr  error
	daemonRuns int
}

func newPluginFixture(t *testing.T, withKeys bool) *pluginFixture {
	t.Setenv("LANGFUSE_PUBLIC_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")
	f := &pluginFixture{t: t, dir: t.TempDir()}
	f.agy = filepath.Join(f.dir, "agy")
	if err := os.WriteFile(f.agy, []byte(fakeAgy), 0o755); err != nil {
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

func (f *pluginFixture) mark(name, content string) {
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *pluginFixture) run(args ...string) (code int, stdout, stderr string) {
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
	code = runPlugin(append(args, "--agy", f.agy, "--config", f.configPath), &out, &errOut, deps)
	return code, out.String(), errOut.String()
}

func (f *pluginFixture) calls() []string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		// Drop the temp staging path so assertions stay stable.
		fields := strings.Fields(l)
		if len(fields) == 3 && (fields[1] == "validate" || fields[1] == "install") {
			l = fields[0] + " " + fields[1] + " <stage>"
		}
		out = append(out, l)
	}
	return out
}

func TestInstallSuccess(t *testing.T) {
	f := newPluginFixture(t, true)
	code, out, errOut := f.run("install", "antigravity")
	if code != 0 {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
	want := []string{"plugin validate <stage>", "plugin list --json", "plugin install <stage>", "plugin list --json"}
	if got := f.calls(); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("calls %v want %v", got, want)
	}
	if f.daemonRuns != 1 {
		t.Fatalf("ensureDaemon ran %d times", f.daemonRuns)
	}
	if !strings.Contains(out, "agent:antigravity") {
		t.Errorf("stdout %q", out)
	}
	staged := filepath.Join(f.dir, "staged")
	var manifest struct{ Name string }
	b, _ := os.ReadFile(filepath.Join(staged, "plugin.json"))
	if json.Unmarshal(b, &manifest) != nil || manifest.Name != "agent-monitor" {
		t.Errorf("plugin.json %s", b)
	}
	hooks, _ := os.ReadFile(filepath.Join(staged, "hooks.json"))
	hs := string(hooks)
	for _, s := range []string{`"SessionStart"`, `"PostInvocation"`, `"PostToolUse"`, `"Stop"`, `"matcher": "*"`,
		"./bin/agent-monitor hook --agent antigravity --config '" + f.configPath + "'"} {
		if !strings.Contains(hs, s) {
			t.Errorf("hooks.json lacks %s:\n%s", s, hs)
		}
	}
	for _, s := range []string{"PreToolUse", "PreInvocation"} {
		if strings.Contains(hs, s) {
			t.Errorf("hooks.json must not register %s", s)
		}
	}
	if st, err := os.Stat(filepath.Join(staged, "bin", "agent-monitor")); err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("staged binary: %v", err)
	}
}

func TestInstallReinstalls(t *testing.T) {
	f := newPluginFixture(t, true)
	f.mark("installed", "true")
	if code, _, errOut := f.run("install", "antigravity"); code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	want := []string{"plugin validate <stage>", "plugin list --json", "plugin uninstall agent-monitor", "plugin install <stage>", "plugin list --json"}
	if got := f.calls(); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("calls %v", got)
	}
}

func TestInstallEnablesDisabled(t *testing.T) {
	f := newPluginFixture(t, true)
	f.mark("install_disabled", "")
	if code, _, errOut := f.run("install", "antigravity"); code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := strings.Join(f.calls(), ";"); !strings.Contains(got, "plugin enable agent-monitor") {
		t.Fatalf("calls %s", got)
	}
}

func TestInstallFailures(t *testing.T) {
	for _, c := range []struct {
		name    string
		keys    bool
		marker  string
		agy     string
		daemon  error
		wantErr []string
	}{
		{name: "no agy", keys: true, agy: "/nonexistent/agy", wantErr: []string{"find agy", "agy not found"}},
		{name: "no keys", keys: false, wantErr: []string{"check config", "public_key"}},
		{name: "validate", keys: true, marker: "validate_fail", wantErr: []string{"agy plugin validate", "bad hooks"}},
		{name: "install", keys: true, marker: "install_fail", wantErr: []string{"agy plugin install", "install target is broken"}},
		{name: "daemon", keys: true, daemon: errors.New("no answer"), wantErr: []string{"start daemon", "no answer", "plugin is installed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newPluginFixture(t, c.keys)
			if c.marker != "" {
				f.mark(c.marker, "")
			}
			if c.agy != "" {
				f.agy = c.agy
			}
			f.daemonErr = c.daemon
			code, _, errOut := f.run("install", "antigravity")
			if code != 1 {
				t.Fatalf("code %d", code)
			}
			for _, w := range c.wantErr {
				if !strings.Contains(errOut, w) {
					t.Errorf("stderr lacks %q: %s", w, errOut)
				}
			}
		})
	}
}

func TestInstallDisabledAgent(t *testing.T) {
	f := newPluginFixture(t, true)
	b, _ := os.ReadFile(f.configPath)
	if err := os.WriteFile(f.configPath, append(b, []byte("agents: {antigravity: {enabled: false}}\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := f.run("install", "antigravity")
	if code != 1 || !strings.Contains(errOut, "agents.antigravity.enabled") {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
}

func TestUninstall(t *testing.T) {
	f := newPluginFixture(t, false)
	f.mark("installed", "true")
	code, out, errOut := f.run("uninstall", "antigravity")
	if code != 0 || !strings.Contains(out, "uninstalled") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	if got := strings.Join(f.calls(), ";"); got != "plugin list --json;plugin uninstall agent-monitor;plugin list --json" {
		t.Fatalf("calls %s", got)
	}
}

func TestUninstallNotInstalled(t *testing.T) {
	f := newPluginFixture(t, false)
	code, out, _ := f.run("uninstall", "antigravity")
	if code != 0 || !strings.Contains(out, "not installed") {
		t.Fatalf("code %d out %q", code, out)
	}
	if got := strings.Join(f.calls(), ";"); got != "plugin list --json" {
		t.Fatalf("calls %s", got)
	}
}

func TestUninstallStillListed(t *testing.T) {
	f := newPluginFixture(t, false)
	f.mark("installed", "true")
	f.mark("uninstall_noop", "")
	code, _, errOut := f.run("uninstall", "antigravity")
	if code != 1 || !strings.Contains(errOut, "still lists") {
		t.Fatalf("code %d stderr %s", code, errOut)
	}
}

func TestPluginStatus(t *testing.T) {
	f := newPluginFixture(t, false)
	f.mark("installed", "true")
	code, out, _ := f.run("status", "antigravity")
	for _, w := range []string{"agy: " + f.agy, "1.5.16", "plugin: installed, enabled", "daemon: stopped"} {
		if !strings.Contains(out, w) {
			t.Errorf("status lacks %q:\n%s", w, out)
		}
	}
	if code != 0 {
		t.Fatalf("code %d", code)
	}
}

func TestPluginUsage(t *testing.T) {
	f := newPluginFixture(t, true)
	for _, args := range [][]string{{"install", "codex"}, {"frobnicate", "antigravity"}} {
		if code, _, errOut := f.run(args...); code != 2 || errOut == "" {
			t.Errorf("%v: code %d stderr %q", args, code, errOut)
		}
	}
	var out, errOut strings.Builder
	if code := runPlugin(nil, &out, &errOut, pluginDeps{}); code != 2 || !strings.Contains(errOut.String(), "usage") {
		t.Errorf("no args: code %d stderr %q", code, errOut.String())
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/a b/it's.yaml"); got != `'/a b/it'\''s.yaml'` {
		t.Fatalf("got %s", got)
	}
}
