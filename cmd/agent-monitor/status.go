package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
	"github.com/lupguo/agent_monitor/internal/ipc"
	"github.com/lupguo/agent_monitor/internal/store"
)

// writeStatus prints daemon liveness, spool counts and paths.
func writeStatus(w io.Writer, cfg *config.Config, configPath string) error {
	state := "stopped"
	if ipc.Ping(cfg.SocketPath(), 300*time.Millisecond) {
		state = "running"
	}
	var stats store.Stats
	if _, err := os.Stat(cfg.DBPath()); err == nil {
		st, err := store.Open(cfg.DBPath())
		if err != nil {
			return err
		}
		stats, err = st.Stats()
		st.Close()
		if err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "daemon: %s\nqueued: %d\nexported: %d\nconfig: %s\nstate: %s\n",
		state, stats.Queued, stats.Exported, configPath, cfg.StateDir)
	return err
}
