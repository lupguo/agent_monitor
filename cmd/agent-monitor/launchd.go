package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/lupguo/agent_monitor/deploy/launchd"
	"github.com/lupguo/agent_monitor/internal/adapter"
	"github.com/lupguo/agent_monitor/internal/ipc"
)

const shutdownTimeout = 150 * time.Millisecond

const launchdLabel = "com.lupguo.agent-monitor"

// plistParams are the values substituted into the launchd plist.
type plistParams struct {
	Label, Binary, Config, Log string
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// renderPlist renders the launchd agent plist for the given binary, config
// file and state dir (all absolute paths).
func renderPlist(binary, configPath, stateDir string) ([]byte, error) {
	t, err := template.New("plist").Funcs(template.FuncMap{"xml": xmlEscape}).Parse(launchd.PlistTemplate)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, plistParams{
		Label:  launchdLabel,
		Binary: binary,
		Config: configPath,
		Log:    filepath.Join(stateDir, "launchd.log"),
	})
	return buf.Bytes(), err
}

func plistPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", launchdLabel+".plist"), nil
}

func guiDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// launchctl runs launchctl; a variable so tests never touch the real session.
var launchctl = func(args ...string) error {
	out, err := exec.Command("launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

// requestShutdown asks a running daemon to stop (best effort). This reaches
// a hook-spawned daemon that launchctl does not manage.
func requestShutdown(socket string) {
	_ = ipc.Send(socket, adapter.Signal{Event: shutdownEvent}, shutdownTimeout)
}

// daemonInstall writes the plist and (re)loads it into the user's GUI domain.
// A daemon already running outside launchd is asked to stop; the launchd one
// (--wait-lock) takes over once it has released the state dir.
func daemonInstall(configPath, stateDir, socket string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	body, err := renderPlist(exe, absConfig, stateDir)
	if err != nil {
		return err
	}
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		return err
	}
	_ = launchctl("bootout", guiDomain()+"/"+launchdLabel) // not loaded is fine
	requestShutdown(socket)
	if err := launchctl("bootstrap", guiDomain(), p); err != nil {
		return err
	}
	fmt.Println("installed", p)
	return nil
}

// daemonStop unloads the agent, which also stops the daemon, and asks a
// daemon running outside launchd to stop.
func daemonStop(socket string) error {
	err := launchctl("bootout", guiDomain()+"/"+launchdLabel)
	requestShutdown(socket)
	return err
}

// daemonUninstall unloads the agent and removes its plist.
func daemonUninstall(socket string) error {
	stopErr := daemonStop(socket)
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if stopErr != nil {
		fmt.Fprintln(os.Stderr, "warning:", stopErr)
	}
	fmt.Println("uninstalled", p)
	return nil
}
