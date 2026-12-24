package claude

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/BenedictKing/mobile-bridge/internal/lifecycle"
)

// clientStatus is the subset of <config>/sessions/<pid>.json the gateway
// reads. Claude Code keeps one file per running process.
type clientStatus struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	Entrypoint string `json:"entrypoint"`
	Status     string `json:"status"`
}

// TerminalWaiting returns a probe for "a terminal has this session open and is
// waiting for the person there" (a question or a permission prompt). Claude
// Code writes the question to the transcript only once it is answered, so this
// status file is the only trace a reader outside that terminal gets. Processes
// the gateway started carry another entrypoint: their questions already arrive
// as cards. Unreadable files read as "not waiting".
func TerminalWaiting(projectsRoot string) func(sessionID string) bool {
	return terminalWaiting(projectsRoot, lifecycle.ProcessAlive)
}

func terminalWaiting(projectsRoot string, alive func(pid int) bool) func(sessionID string) bool {
	pattern := filepath.Join(filepath.Dir(projectsRoot), "sessions", "*.json")
	return func(sessionID string) bool {
		if sessionID == "" {
			return false
		}
		paths, _ := filepath.Glob(pattern)
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var client clientStatus
			if json.Unmarshal(raw, &client) != nil {
				continue
			}
			if client.SessionID == sessionID && client.Entrypoint == "cli" && client.Status == "waiting" && alive(client.PID) {
				return true
			}
		}
		return false
	}
}
