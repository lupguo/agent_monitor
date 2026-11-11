package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderPlist(t *testing.T) {
	b, err := renderPlist("/opt/a&b/agent-monitor", "/Users/x/.agent-monitor/config.yaml", "/Users/x/.agent-monitor")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"<key>Label</key>\n\t<string>com.lupguo.agent-monitor</string>",
		"<string>/opt/a&amp;b/agent-monitor</string>\n\t\t<string>daemon</string>\n\t\t<string>--config</string>\n\t\t<string>/Users/x/.agent-monitor/config.yaml</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
		"<key>StandardOutPath</key>\n\t<string>/Users/x/.agent-monitor/launchd.log</string>",
		"<key>StandardErrorPath</key>\n\t<string>/Users/x/.agent-monitor/launchd.log</string>",
		"<key>SoftResourceLimits</key>\n\t<dict>\n\t\t<key>NumberOfFiles</key>\n\t\t<integer>65536</integer>",
		"<key>HardResourceLimits</key>\n\t<dict>\n\t\t<key>NumberOfFiles</key>\n\t\t<integer>65536</integer>",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing %q:\n%s", want, s)
		}
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		p := filepath.Join(t.TempDir(), "x.plist")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(plutil, "-lint", p).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint: %v: %s", err, out)
		}
	}
}
