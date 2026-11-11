// Package pipeline applies enrichment, exclusion, redaction and truncation.
package pipeline

import "fmt"

// Truncate shortens s to roughly max runes keeping head and tail.
func Truncate(s string, max int) (string, int, bool) {
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s, len(r), false
	}
	head := max * 2 / 3
	tail := max - head
	n := len(r) - head - tail
	return string(r[:head]) + fmt.Sprintf("…[truncated %d chars]…", n) + string(r[len(r)-tail:]), len(r), true
}
