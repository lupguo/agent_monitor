// Package collector tails transcript files, drives adapter parsers and
// discovers transcripts by scanning and watching the adapter roots.
package collector

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
)

// Tailer tracks a read offset per file and returns only complete lines.
type Tailer struct {
	offsets map[string]int64
}

// NewTailer returns a Tailer with no recorded offsets.
func NewTailer() *Tailer {
	return &Tailer{offsets: make(map[string]int64)}
}

// Read returns the complete lines (without the trailing newline) written to
// path since the previous Read. A trailing line without '\n' is left for a
// later Read. If the file shrank below the recorded offset it was truncated or
// replaced, and reading restarts at 0. A missing file yields nil, nil.
func (t *Tailer) Read(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := t.offsets[path]
	if st.Size() < off {
		off = 0
	}
	if st.Size() == off {
		t.offsets[path] = off
		return nil, nil
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		t.offsets[path] = off
		return nil, nil
	}
	t.offsets[path] = off + int64(end) + 1
	var lines [][]byte
	for _, l := range bytes.Split(buf[:end], []byte("\n")) {
		if len(l) > 0 {
			lines = append(lines, l)
		}
	}
	return lines, nil
}

// Forget drops the recorded offset so the next Read starts at 0.
func (t *Tailer) Forget(path string) {
	delete(t.offsets, path)
}
