package collector

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Scan walks roots and returns the files accepted by match whose mtime is at
// or after since. Missing roots are skipped. A main transcript <sid>.jsonl is
// ordered before the files under its <sid>/ directory (sub-agents).
func Scan(roots []string, since time.Time, match func(string) bool) []string {
	var out []string
	seen := make(map[string]bool)
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() && p != root {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() || seen[p] || !match(p) {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().Before(since) {
				return nil
			}
			seen[p] = true
			out = append(out, p)
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return scanLess(out[i], out[j]) })
	return out
}

// scanLess compares paths component-wise after trimming the .jsonl
// extension, so "<dir>/s1.jsonl" sorts before "<dir>/s1/subagents/...".
func scanLess(a, b string) bool {
	ca := strings.Split(filepath.ToSlash(strings.TrimSuffix(a, ".jsonl")), "/")
	cb := strings.Split(filepath.ToSlash(strings.TrimSuffix(b, ".jsonl")), "/")
	for i := 0; i < len(ca) && i < len(cb); i++ {
		if ca[i] != cb[i] {
			return ca[i] < cb[i]
		}
	}
	if len(ca) != len(cb) {
		return len(ca) < len(cb)
	}
	return a < b
}
