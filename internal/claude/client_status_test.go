package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTerminalWaitingReadsOnlyLiveTerminalClients(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	waiting := terminalWaiting(filepath.Join(config, "projects"), func(pid int) bool { return pid != 9 })
	cases := []struct {
		name, body string
		want       bool
	}{
		{"terminal question", `{"pid":7,"sessionId":"s1","entrypoint":"cli","status":"waiting","waitingFor":"input needed"}`, true},
		{"terminal busy", `{"pid":7,"sessionId":"s1","entrypoint":"cli","status":"busy"}`, false},
		{"another session", `{"pid":7,"sessionId":"s2","entrypoint":"cli","status":"waiting"}`, false},
		{"started by the gateway", `{"pid":7,"sessionId":"s1","entrypoint":"sdk-ts","status":"waiting"}`, false},
		{"process gone", `{"pid":9,"sessionId":"s1","entrypoint":"cli","status":"waiting"}`, false},
		{"half written", `{"pid":7,"sessionId":"s1"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "7.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := waiting("s1"); got != tc.want {
				t.Fatalf("waiting=%v want %v", got, tc.want)
			}
		})
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if waiting("s1") {
		t.Fatal("a missing status directory must read as not waiting")
	}
}
