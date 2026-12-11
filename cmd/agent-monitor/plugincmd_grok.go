package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

const (
	grokPluginName = "agent-monitor"
	grokTimeout    = 30 * time.Second
)

// findGrok returns the grok CLI: flagPath, else grok on PATH, else
// ~/.grok/bin/grok (its default install location).
func findGrok(flagPath string) (string, error) {
	if flagPath != "" {
		if isExecutable(flagPath) {
			return flagPath, nil
		}
		return "", fmt.Errorf("grok not found at %s", flagPath)
	}
	if p, err := exec.LookPath("grok"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		if p := filepath.Join(home, ".grok", "bin", "grok"); isExecutable(p) {
			return p, nil
		}
	}
	return "", errors.New("grok not found on PATH or in ~/.grok/bin: install the Grok CLI or pass --grok PATH")
}

// grokCLI runs the grok CLI.
type grokCLI struct {
	path    string
	timeout time.Duration
	env     []string // extra environment (GROK_HOME in tests), nil for the inherited one
}

// grokPlugin is one entry of `grok plugin list --json`.
type grokPlugin struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Source  string `json:"source"`
	// Status is "installed" for a loaded plugin; grok has no separate
	// enabled flag in its listing (a disabled plugin is left out of it).
	Status string `json:"status"`
}

func (p grokPlugin) enabled() bool { return p.Status == "installed" }

// run returns grok's combined output without color codes.
func (c grokCLI) run(args ...string) (string, error) {
	return c.exec(true, args...)
}

func (c grokCLI) exec(combined bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.path, args...)
	if c.env != nil {
		cmd.Env = append(os.Environ(), c.env...)
	}
	var b []byte
	var err error
	if combined {
		b, err = cmd.CombinedOutput()
	} else {
		b, err = cmd.Output()
	}
	out := strings.TrimSpace(ansiRE.ReplaceAllString(string(b), ""))
	if ctx.Err() != nil {
		return out, fmt.Errorf("`grok %s` timed out after %v", strings.Join(args, " "), c.timeout)
	}
	if err != nil {
		return out, fmt.Errorf("`grok %s` failed: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// find returns the installed plugin called name, or nil.
func (c grokCLI) find(name string) (*grokPlugin, error) {
	// stdout only: warnings on stderr must not break the JSON.
	out, err := c.exec(false, "plugin", "list", "--json")
	if err != nil {
		return nil, withOutput(err, out)
	}
	i := strings.Index(out, "[")
	if i < 0 {
		return nil, fmt.Errorf("unexpected `grok plugin list --json` output: %s", firstLine(out))
	}
	var list []grokPlugin
	if err := json.NewDecoder(strings.NewReader(out[i:])).Decode(&list); err != nil {
		return nil, fmt.Errorf("parse `grok plugin list --json`: %w", err)
	}
	for _, pl := range list {
		if pl.Name == name {
			pl := pl
			return &pl, nil
		}
	}
	return nil, nil
}

func (p *pluginRun) installGrok(flagPath string) int {
	path, err := findGrok(flagPath)
	if err != nil {
		return p.failGrok("find grok", err)
	}
	grok := grokCLI{path: path, timeout: grokTimeout}
	p.step("found grok: %s", path)
	if v, err := grok.run("--version"); err == nil {
		p.step("grok version: %s", firstLine(v))
	}

	configPath, err := filepath.Abs(p.configPath)
	if err != nil {
		return p.failGrok("load config", err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return p.failGrok("load config", err)
	}
	if cfg.Langfuse.PublicKey == "" || cfg.Langfuse.SecretKey == "" {
		return p.failGrok("check config", fmt.Errorf("langfuse public_key and secret_key are empty: set them in %s "+
			"(or LANGFUSE_PUBLIC_KEY/LANGFUSE_SECRET_KEY) first, see configs/agent-monitor.example.yaml", configPath))
	}
	if !cfg.Agents.Grok.Enabled {
		return p.failGrok("check config", fmt.Errorf("agents.grok.enabled is false in %s", configPath))
	}
	p.step("config: %s (langfuse %s)", configPath, cfg.Langfuse.Host)

	exe, err := p.deps.exe()
	if err != nil {
		return p.failGrok("stage plugin", err)
	}
	tmp, err := os.MkdirTemp("", "agent-monitor-grok-")
	if err != nil {
		return p.failGrok("stage plugin", err)
	}
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, grokPluginName)
	if err := stageGrokPlugin(stage, exe, configPath); err != nil {
		return p.failGrok("stage plugin", err)
	}
	if out, err := grok.run("plugin", "validate", stage); err != nil {
		return p.failGrok("grok plugin validate", withOutput(err, out))
	}

	existing, err := grok.find(grokPluginName)
	if err != nil {
		return p.failGrok("grok plugin list", err)
	}
	if existing != nil {
		if out, err := grok.run("plugin", "uninstall", grokPluginName); err != nil {
			return p.failGrok("grok plugin uninstall (previous version)", withOutput(err, out))
		}
	}
	if out, err := grok.run("plugin", "install", stage, "--trust"); err != nil {
		if existing != nil {
			err = fmt.Errorf("%w\n(the previous agent-monitor plugin was removed; fix the error and re-run install)", err)
		}
		return p.failGrok("grok plugin install", withOutput(err, out))
	}
	installed, err := grok.find(grokPluginName)
	if err != nil {
		return p.failGrok("verify install", err)
	}
	if installed == nil {
		return p.failGrok("verify install", errors.New("grok plugin list does not show agent-monitor after install"))
	}
	if !installed.enabled() {
		if out, err := grok.run("plugin", "enable", grokPluginName); err != nil {
			return p.failGrok("grok plugin enable", withOutput(err, out))
		}
		if installed, err = grok.find(grokPluginName); err != nil || installed == nil || !installed.enabled() {
			return p.failGrok("verify install", fmt.Errorf("agent-monitor is still not installed in grok (%v)", err))
		}
	}
	where := installed.Path
	if where == "" {
		where = grokPluginName
	}
	p.step("grok plugin installed: %s (version %s)", where, installed.Version)

	wasRunning := ipc.Ping(cfg.SocketPath(), 300*time.Millisecond)
	if err := p.deps.ensureDaemon(cfg, configPath); err != nil {
		return p.failGrok("start daemon", fmt.Errorf("%w; the plugin is installed, but nothing is uploaded until the daemon runs: "+
			"check %s or run `agent-monitor daemon install`", err, cfg.LogPath()))
	}
	p.step("daemon running (log: %s)", cfg.LogPath())
	if wasRunning {
		fmt.Fprintln(p.stdout, "note: the daemon was already running; if it was started by an agent-monitor build "+
			"without grok support, restart it with `agent-monitor daemon install` so it collects grok sessions.")
	}
	if !trustedForHooks(grok) {
		fmt.Fprintln(p.stdout, "note: grok runs a folder's hooks only after that folder is trusted; the first session in "+
			"a new folder may ask, or launch grok with --trust.")
	}
	fmt.Fprintln(p.stdout, "Done. Run a task with grok, then look for traces tagged agent:grok in Langfuse.")
	return 0
}

// trustedForHooks reports whether grok will run hook commands without asking
// for folder trust; an unreadable answer is treated as trusted so the note
// stays quiet.
func trustedForHooks(grok grokCLI) bool {
	out, err := grok.run("inspect", "--json")
	if err != nil {
		return true
	}
	var v struct {
		FolderTrust struct {
			Enabled *bool `json:"enabled"`
		} `json:"folder_trust"`
	}
	i := strings.Index(out, "{")
	if i < 0 || json.Unmarshal([]byte(out[i:]), &v) != nil {
		return true
	}
	return v.FolderTrust.Enabled == nil || !*v.FolderTrust.Enabled
}

func (p *pluginRun) uninstallGrok(flagPath string) int {
	path, err := findGrok(flagPath)
	if err != nil {
		return p.failGrok("find grok", err)
	}
	grok := grokCLI{path: path, timeout: grokTimeout}
	existing, err := grok.find(grokPluginName)
	if err != nil {
		return p.failGrok("grok plugin list", err)
	}
	if existing == nil {
		fmt.Fprintln(p.stdout, "agent-monitor plugin is not installed in grok; nothing to do")
		return 0
	}
	if out, err := grok.run("plugin", "uninstall", grokPluginName); err != nil {
		return p.failGrok("grok plugin uninstall", withOutput(err, out))
	}
	still, err := grok.find(grokPluginName)
	if err != nil {
		return p.failGrok("verify uninstall", err)
	}
	if still != nil {
		return p.failGrok("verify uninstall", errors.New("grok plugin list still lists agent-monitor"))
	}
	fmt.Fprintln(p.stdout, "agent-monitor plugin uninstalled from grok. The daemon keeps running for other agents; "+
		"stop it with `agent-monitor daemon stop` if nothing else uses it.")
	return 0
}

func (p *pluginRun) statusGrok(flagPath string) int {
	path, err := findGrok(flagPath)
	if err != nil {
		fmt.Fprintf(p.stdout, "grok: %v\n", err)
	} else {
		grok := grokCLI{path: path, timeout: grokTimeout}
		v, _ := grok.run("--version")
		fmt.Fprintf(p.stdout, "grok: %s (%s)\n", path, firstLine(v))
		switch pl, err := grok.find(grokPluginName); {
		case err != nil:
			fmt.Fprintf(p.stdout, "plugin: unknown (%v)\n", err)
		case pl == nil:
			fmt.Fprintln(p.stdout, "plugin: not installed")
		default:
			fmt.Fprintf(p.stdout, "plugin: installed, version %s, %s\n", pl.Version, pl.Path)
		}
	}
	daemon := "stopped"
	if cfg, err := config.Load(p.configPath); err == nil && ipc.Ping(cfg.SocketPath(), 300*time.Millisecond) {
		daemon = "running"
	}
	fmt.Fprintf(p.stdout, "daemon: %s\n", daemon)
	return 0
}

func (p *pluginRun) failGrok(step string, err error) int {
	fmt.Fprintf(p.stderr, "agent-monitor: plugin %s grok: %s: %v\n", p.action, step, err)
	return 1
}

// stageGrokPlugin writes the grok plugin into dir: plugin.json, hooks/hooks.json
// (grok reads it from the plugin root's hooks/ directory) and bin/agent-monitor
// copied from exe.
func stageGrokPlugin(dir, exe, configPath string) error {
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "hooks"), 0o755); err != nil {
		return err
	}
	manifest, err := json.MarshalIndent(map[string]string{
		"name":        grokPluginName,
		"version":     version,
		"description": "Stream Grok CLI sessions (turns, models, tools, MCP calls) to Langfuse via the local agent-monitor daemon",
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), append(manifest, '\n'), 0o644); err != nil {
		return err
	}
	hooks, err := grokHooksJSON(configPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "hooks", "hooks.json"), hooks, 0o644); err != nil {
		return err
	}
	return copyFile(exe, filepath.Join(dir, "bin", "agent-monitor"), 0o755)
}

// grokHooksJSON registers the hook on the events that mean "the session log
// grew" or "a session started". PreToolUse is left out on purpose: it gates
// the agent, and the hook has nothing to say about a call.
//
// The command is a program path under the plugin root, so it runs as given
// whatever folder grok was started in.
func grokHooksJSON(configPath string) ([]byte, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type group struct {
		Matcher string    `json:"matcher"`
		Hooks   []handler `json:"hooks"`
	}
	h := []handler{{
		Type:    "command",
		Command: `"${GROK_PLUGIN_ROOT}/bin/agent-monitor" hook --agent grok --config ` + shellQuote(configPath),
		Timeout: 5,
	}}
	spec := map[string]any{"hooks": map[string]any{
		"SessionStart":     h,
		"UserPromptSubmit": h,
		"PostToolUse":      []group{{Matcher: "*", Hooks: h}},
		"SubagentStop":     h,
		"Stop":             h,
		"SessionEnd":       h,
	}}
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
