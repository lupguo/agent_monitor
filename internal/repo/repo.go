// Package repo resolves a working directory to a repository name and user id.
package repo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Resolver resolves repo names, caching per cwd.
type Resolver struct {
	mu    sync.Mutex
	cache map[string]string
}

// gitTimeout bounds each git call.
var gitTimeout = 2 * time.Second

func NewResolver() *Resolver { return &Resolver{cache: map[string]string{}} }

// Name returns the repo name for cwd (cached).
func (r *Resolver) Name(cwd string) string {
	r.mu.Lock()
	if n, ok := r.cache[cwd]; ok {
		r.mu.Unlock()
		return n
	}
	r.mu.Unlock()
	n := resolve(cwd)
	r.mu.Lock()
	r.cache[cwd] = n
	r.mu.Unlock()
	return n
}

// git runs git with gitTimeout and returns its trimmed stdout, or "" on any
// failure.
func git(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func resolve(cwd string) string {
	if st, err := os.Stat(cwd); err == nil && st.IsDir() {
		if u := git("-C", cwd, "remote", "get-url", "origin"); u != "" {
			u = strings.TrimRight(u, "/")
			if i := strings.LastIndexAny(u, "/:\\"); i >= 0 {
				u = u[i+1:]
			}
			if u = strings.TrimSuffix(u, ".git"); u != "" {
				return u
			}
		}
		if cd := git("-C", cwd, "rev-parse", "--git-common-dir"); cd != "" {
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(cwd, cd)
			}
			cd = filepath.Clean(cd)
			dir := cd
			if filepath.Base(cd) == ".git" {
				dir = filepath.Dir(cd)
			}
			if b := filepath.Base(dir); b != "." && b != string(filepath.Separator) {
				return b
			}
		}
	}
	return filepath.Base(cwd)
}

// UserID returns configured, else git global user.email, else $USER.
func UserID(configured string) string {
	if configured != "" {
		return configured
	}
	if e := git("config", "--global", "user.email"); e != "" {
		return e
	}
	return os.Getenv("USER")
}
