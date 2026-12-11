package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

const (
	// agyPluginName is the plugin's name and directory in agy.
	agyPluginName = "agent-monitor"
	agyTimeout    = 30 * time.Second
	daemonWait    = 3 * time.Second
	pluginUsage   = "usage: agent-monitor plugin install|uninstall|status antigravity|grok [--config P] [--agy PATH] [--grok PATH]\n"
)

// pluginDeps are the side effects `plugin` needs beyond the agy CLI,
// replaceable in tests.
type pluginDeps struct {
	exe          func() (string, error)                            // binary copied into the plugin
	ensureDaemon func(cfg *config.Config, configPath string) error // starts the daemon if needed
}

func pluginMain(args []string, stdout, stderr io.Writer) int {
	return runPlugin(args, stdout, stderr, pluginDeps{
		exe: os.Executable,
		ensureDaemon: func(cfg *config.Config, configPath string) error {
			return ensureDaemon(cfg, configPath, daemonWait)
		},
	})
}

func runPlugin(args []string, stdout, stderr io.Writer, deps pluginDeps) int {
	if len(args) < 2 {
		fmt.Fprint(stderr, pluginUsage)
		return 2
	}
	action, target := args[0], args[1]
	if action != "install" && action != "uninstall" && action != "status" {
		fmt.Fprintf(stderr, "agent-monitor: unknown plugin action %q\n%s", action, pluginUsage)
		return 2
	}
	if target != "antigravity" && target != "grok" {
		fmt.Fprintf(stderr, "agent-monitor: unknown plugin target %q (supported: antigravity, grok)\n%s", target, pluginUsage)
		return 2
	}
	fs := flag.NewFlagSet("plugin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", config.DefaultPath(), "config file")
	agyFlag := fs.String("agy", "", "path of the agy CLI (default: agy on PATH, then ~/.local/bin/agy)")
	grokFlag := fs.String("grok", "", "path of the grok CLI (default: grok on PATH, then ~/.grok/bin/grok)")
	if err := fs.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agent-monitor: unexpected arguments %q\n", fs.Args())
		return 2
	}
	p := &pluginRun{stdout: stdout, stderr: stderr, deps: deps, action: action, configPath: *configPath}
	if target == "grok" {
		switch action {
		case "install":
			return p.installGrok(*grokFlag)
		case "uninstall":
			return p.uninstallGrok(*grokFlag)
		default:
			return p.statusGrok(*grokFlag)
		}
	}
	switch action {
	case "install":
		return p.install(*agyFlag)
	case "uninstall":
		return p.uninstall(*agyFlag)
	default:
		return p.status(*agyFlag)
	}
}

type pluginRun struct {
	stdout, stderr io.Writer
	deps           pluginDeps
	action         string
	configPath     string
}

// fail reports which step failed and why; the user sees it directly.
func (p *pluginRun) fail(step string, err error) int {
	fmt.Fprintf(p.stderr, "agent-monitor: plugin %s antigravity: %s: %v\n", p.action, step, err)
	return 1
}

func (p *pluginRun) step(format string, a ...any) {
	fmt.Fprintf(p.stdout, "✔ "+format+"\n", a...)
}

func (p *pluginRun) install(agyFlag string) int {
	path, err := findAgy(agyFlag)
	if err != nil {
		return p.fail("find agy", err)
	}
	agy := agyCLI{path: path, timeout: agyTimeout}
	p.step("found agy: %s", path)

	configPath, err := filepath.Abs(p.configPath)
	if err != nil {
		return p.fail("load config", err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return p.fail("load config", err)
	}
	if cfg.Langfuse.PublicKey == "" || cfg.Langfuse.SecretKey == "" {
		return p.fail("check config", fmt.Errorf("langfuse public_key and secret_key are empty: set them in %s "+
			"(or LANGFUSE_PUBLIC_KEY/LANGFUSE_SECRET_KEY) first, see configs/agent-monitor.example.yaml", configPath))
	}
	if !cfg.Agents.Antigravity.Enabled {
		return p.fail("check config", fmt.Errorf("agents.antigravity.enabled is false in %s", configPath))
	}
	p.step("config: %s (langfuse %s)", configPath, cfg.Langfuse.Host)
	if os.Getenv("LANGFUSE_PUBLIC_KEY") != "" || os.Getenv("LANGFUSE_SECRET_KEY") != "" {
		fmt.Fprintln(p.stdout, "note: Langfuse keys from LANGFUSE_* environment variables are not seen by a daemon that an agy hook "+
			"starts; put them in the config file or run the daemon with `agent-monitor daemon install`.")
	}

	exe, err := p.deps.exe()
	if err != nil {
		return p.fail("stage plugin", err)
	}
	tmp, err := os.MkdirTemp("", "agent-monitor-agy-")
	if err != nil {
		return p.fail("stage plugin", err)
	}
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, agyPluginName)
	if err := stagePlugin(stage, exe, configPath); err != nil {
		return p.fail("stage plugin", err)
	}
	if out, err := agy.run("plugin", "validate", stage); err != nil {
		return p.fail("agy plugin validate", withOutput(err, out))
	}

	existing, err := agy.find(agyPluginName)
	if err != nil {
		return p.fail("agy plugin list", err)
	}
	if existing != nil {
		if out, err := agy.run("plugin", "uninstall", agyPluginName); err != nil {
			return p.fail("agy plugin uninstall (previous version)", withOutput(err, out))
		}
	}
	if out, err := agy.run("plugin", "install", stage); err != nil {
		if existing != nil {
			err = fmt.Errorf("%w\n(the previous agent-monitor plugin was removed; fix the error and re-run install)", err)
		}
		return p.fail("agy plugin install", withOutput(err, out))
	}
	installed, err := agy.find(agyPluginName)
	if err != nil {
		return p.fail("verify install", err)
	}
	if installed == nil {
		return p.fail("verify install", errors.New("agy plugin list does not show agent-monitor after install"))
	}
	if !installed.Enabled {
		if out, err := agy.run("plugin", "enable", agyPluginName); err != nil {
			return p.fail("agy plugin enable", withOutput(err, out))
		}
		if installed, err = agy.find(agyPluginName); err != nil || installed == nil || !installed.Enabled {
			return p.fail("verify install", fmt.Errorf("agent-monitor is still disabled in agy (%v)", err))
		}
	}
	where := installed.Path
	if where == "" {
		where = agyPluginName
	}
	p.step("agy plugin installed: %s", where)

	wasRunning := ipc.Ping(cfg.SocketPath(), 300*time.Millisecond)
	if err := p.deps.ensureDaemon(cfg, configPath); err != nil {
		return p.fail("start daemon", fmt.Errorf("%w; the plugin is installed, but nothing is uploaded until the daemon runs: "+
			"check %s or run `agent-monitor daemon install`", err, cfg.LogPath()))
	}
	p.step("daemon running (log: %s)", cfg.LogPath())
	if wasRunning {
		fmt.Fprintln(p.stdout, "note: the daemon was already running; if it was started by an agent-monitor build "+
			"without agy support, restart it with `agent-monitor daemon install` so it collects agy sessions.")
	}
	fmt.Fprintln(p.stdout, "Done. Run a task with agy, then look for traces tagged agent:antigravity in Langfuse.")
	return 0
}

func (p *pluginRun) uninstall(agyFlag string) int {
	path, err := findAgy(agyFlag)
	if err != nil {
		return p.fail("find agy", err)
	}
	agy := agyCLI{path: path, timeout: agyTimeout}
	existing, err := agy.find(agyPluginName)
	if err != nil {
		return p.fail("agy plugin list", err)
	}
	if existing == nil {
		fmt.Fprintln(p.stdout, "agent-monitor plugin is not installed in agy; nothing to do")
		return 0
	}
	if out, err := agy.run("plugin", "uninstall", agyPluginName); err != nil {
		return p.fail("agy plugin uninstall", withOutput(err, out))
	}
	// agy reports success even for plugins it does not have: check.
	still, err := agy.find(agyPluginName)
	if err != nil {
		return p.fail("verify uninstall", err)
	}
	if still != nil {
		return p.fail("verify uninstall", errors.New("agy plugin list still lists agent-monitor"))
	}
	fmt.Fprintln(p.stdout, "agent-monitor plugin uninstalled from agy. The daemon keeps running for other agents; "+
		"stop it with `agent-monitor daemon stop` if nothing else uses it.")
	return 0
}

func (p *pluginRun) status(agyFlag string) int {
	path, err := findAgy(agyFlag)
	if err != nil {
		fmt.Fprintf(p.stdout, "agy: %v\n", err)
	} else {
		agy := agyCLI{path: path, timeout: agyTimeout}
		v, _ := agy.run("--version")
		fmt.Fprintf(p.stdout, "agy: %s (%s)\n", path, firstLine(v))
		switch pl, err := agy.find(agyPluginName); {
		case err != nil:
			fmt.Fprintf(p.stdout, "plugin: unknown (%v)\n", err)
		case pl == nil:
			fmt.Fprintln(p.stdout, "plugin: not installed")
		default:
			state := "disabled"
			if pl.Enabled {
				state = "enabled"
			}
			fmt.Fprintf(p.stdout, "plugin: installed, %s, version %s, %s\n", state, pl.Version, pl.Path)
		}
	}
	daemon := "stopped"
	if cfg, err := config.Load(p.configPath); err == nil && ipc.Ping(cfg.SocketPath(), 300*time.Millisecond) {
		daemon = "running"
	}
	fmt.Fprintf(p.stdout, "daemon: %s\n", daemon)
	return 0
}

// findAgy returns the agy CLI: flagPath, else agy on PATH, else ~/.local/bin/agy
// (its default install location; `agy` is often only a shell alias).
func findAgy(flagPath string) (string, error) {
	if flagPath != "" {
		if isExecutable(flagPath) {
			return flagPath, nil
		}
		return "", fmt.Errorf("agy not found at %s", flagPath)
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		if p := filepath.Join(home, ".local", "bin", "agy"); isExecutable(p) {
			return p, nil
		}
	}
	return "", errors.New("agy not found on PATH or in ~/.local/bin: install the Antigravity CLI or pass --agy PATH")
}

func isExecutable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// agyCLI runs the agy CLI.
type agyCLI struct {
	path    string
	timeout time.Duration
}

type agyPlugin struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Version string `json:"version"`
	Path    string `json:"path"`
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// run returns agy's combined output without color codes.
func (c agyCLI) run(args ...string) (string, error) {
	return c.exec(true, args...)
}

func (c agyCLI) exec(combined bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.path, args...)
	var b []byte
	var err error
	if combined {
		b, err = cmd.CombinedOutput()
	} else {
		b, err = cmd.Output()
	}
	out := strings.TrimSpace(ansiRE.ReplaceAllString(string(b), ""))
	if ctx.Err() != nil {
		return out, fmt.Errorf("`agy %s` timed out after %v", strings.Join(args, " "), c.timeout)
	}
	if err != nil {
		return out, fmt.Errorf("`agy %s` failed: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// find returns the installed plugin called name, or nil.
func (c agyCLI) find(name string) (*agyPlugin, error) {
	// stdout only: banners and warnings on stderr must not break the JSON.
	out, err := c.exec(false, "plugin", "list", "--json")
	if err != nil {
		return nil, withOutput(err, out)
	}
	i := strings.Index(out, "[")
	if i < 0 {
		return nil, fmt.Errorf("unexpected `agy plugin list --json` output: %s", firstLine(out))
	}
	var list []agyPlugin
	if err := json.NewDecoder(strings.NewReader(out[i:])).Decode(&list); err != nil {
		return nil, fmt.Errorf("parse `agy plugin list --json`: %w", err)
	}
	for _, pl := range list {
		if pl.Name == name {
			return &pl, nil
		}
	}
	return nil, nil
}

// withOutput appends the CLI's output to err.
func withOutput(err error, out string) error {
	if out == "" {
		return err
	}
	return fmt.Errorf("%w\n%s", err, out)
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// stagePlugin writes the agy plugin into dir: plugin.json, hooks.json at the
// root (agy only reads it there) and bin/agent-monitor copied from exe.
func stagePlugin(dir, exe, configPath string) error {
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	manifest, err := json.MarshalIndent(map[string]string{
		"name":        agyPluginName,
		"version":     version,
		"description": "Stream Antigravity CLI sessions (turns, model calls, tools, sub-agents) to Langfuse via the local agent-monitor daemon",
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), append(manifest, '\n'), 0o644); err != nil {
		return err
	}
	hooks, err := hooksJSON(configPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "hooks.json"), hooks, 0o644); err != nil {
		return err
	}
	return copyFile(exe, filepath.Join(dir, "bin", "agent-monitor"), 0o755)
}

// hooksJSON registers the hook on the events that mean "the transcript
// grew" or "a session started". PreToolUse and PreInvocation are left out
// on purpose: their replies gate the agent, and an empty reply to
// PreToolUse denies the tool call.
func hooksJSON(configPath string) ([]byte, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type group struct {
		Matcher string    `json:"matcher"`
		Hooks   []handler `json:"hooks"`
	}
	h := []handler{{Type: "command", Command: "./bin/agent-monitor hook --agent antigravity --config " + shellQuote(configPath), Timeout: 5}}
	spec := map[string]any{agyPluginName: map[string]any{
		"SessionStart":   h,
		"PostInvocation": h,
		"PostToolUse":    []group{{Matcher: "*", Hooks: h}},
		"Stop":           h,
	}}
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// shellQuote quotes s for sh -c.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ensureDaemon starts the daemon unless it answers, then waits up to wait
// for it to answer.
func ensureDaemon(cfg *config.Config, configPath string, wait time.Duration) error {
	if ipc.Ping(cfg.SocketPath(), 300*time.Millisecond) {
		return nil
	}
	if err := spawnDaemon(configPath)(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if ipc.Ping(cfg.SocketPath(), 200*time.Millisecond) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the daemon did not answer within %v", wait)
}
