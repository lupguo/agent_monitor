package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRepoName(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git missing")
	}
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	r := NewResolver()

	withRemote := filepath.Join(tmp, "dirname")
	os.Mkdir(withRemote, 0o755)
	run(t, withRemote, "init", "-q")
	run(t, withRemote, "remote", "add", "origin", "git@github.com:lupguo/agent_monitor.git")
	if got := r.Name(withRemote); got != "agent_monitor" {
		t.Errorf("remote: %q", got)
	}

	my := filepath.Join(tmp, "myrepo")
	os.Mkdir(my, 0o755)
	run(t, my, "init", "-q")
	run(t, my, "commit", "-q", "--allow-empty", "-m", "i")
	if got := r.Name(my); got != "myrepo" {
		t.Errorf("noremote: %q", got)
	}

	wt := filepath.Join(tmp, "wt1")
	run(t, my, "worktree", "add", "-q", wt)
	if got := r.Name(wt); got != "myrepo" {
		t.Errorf("worktree: %q", got)
	}

	plain := filepath.Join(tmp, "plain")
	os.Mkdir(plain, 0o755)
	if got := r.Name(plain); got != "plain" {
		t.Errorf("plain: %q", got)
	}
	if got := r.Name("/does/not/exist/zzz"); got != "zzz" {
		t.Errorf("missing: %q", got)
	}
}

func TestUserIDConfigured(t *testing.T) {
	if UserID("me@x") != "me@x" {
		t.Fatal("configured should win")
	}
}

// TestGitTimeout: a hung git (e.g. a credential or network prompt) must not
// stall the pipeline; resolution falls back after gitTimeout.
func TestGitTimeout(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec /bin/sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("USER", "fallback")
	old := gitTimeout
	gitTimeout = 100 * time.Millisecond
	defer func() { gitTimeout = old }()

	cwd := filepath.Join(t.TempDir(), "myrepo")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if got := NewResolver().Name(cwd); got != "myrepo" {
		t.Errorf("Name = %q, want myrepo", got)
	}
	if got := UserID(""); got != "fallback" {
		t.Errorf("UserID = %q, want fallback", got)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v; git was not timed out", d)
	}
}
