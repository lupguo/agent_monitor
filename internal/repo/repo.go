// Package repo resolves a working directory to a repository name and user id.
package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// Resolver resolves repo names, caching per cwd.
type Resolver struct {
	mu    sync.Mutex
	cache map[string]string
}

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

func git(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func resolve(cwd string) string {
	if st, err := os.Stat(cwd); err == nil && st.IsDir() {
		if u := git(cwd, "remote", "get-url", "origin"); u != "" {
			u = strings.TrimRight(u, "/")
			if i := strings.LastIndexAny(u, "/:\\"); i >= 0 {
				u = u[i+1:]
			}
			if u = strings.TrimSuffix(u, ".git"); u != "" {
				return u
			}
		}
		if cd := git(cwd, "rev-parse", "--git-common-dir"); cd != "" {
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
	if out, err := exec.Command("git", "config", "--global", "user.email").Output(); err == nil {
		if e := strings.TrimSpace(string(out)); e != "" {
			return e
		}
	}
	return os.Getenv("USER")
}
