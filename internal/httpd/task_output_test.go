package httpd

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/claude"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestClaudeBackgroundTaskOutputServedByTaskIDWithoutStartingAgent(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	const sessionID = "claude-background-output"
	output := filepath.Join(t.TempDir(), "claude-501", "-work", sessionID, "tasks", "bout1.output")
	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, []byte("compiling\nok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	transcript := filepath.Join(root, "-work", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	launch := "Command running in background with ID: bout1. Output is being written to: " + output + ". You will be notified when it completes."
	events := []map[string]any{
		{"type": "user", "cwd": "/work", "message": map[string]any{"role": "user", "content": "后台构建"}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "bash-1", "name": "Bash", "input": map[string]any{"command": "make build"}}}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "bash-1", "content": launch}}}},
	}
	var lines []string
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(data))
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "agent-started")
	t.Setenv("ACP_HTTP_START_MARKER", marker)
	manager := acpruntime.NewCommand([]string{python, "-u", "-c",
		`import os; open(os.environ["ACP_HTTP_START_MARKER"], "w").write("started")`})
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object {
		row := jsoncompat.NewObject()
		row.Set("sessionId", sessionID)
		row.Set("cwd", "/work")
		return []*jsoncompat.Object{row}
	}
	reader := claude.NewTranscriptReader(root)
	manager.NativeTranscript = reader.Load
	manager.NativeReset = reader.Reset
	manager.NativeTaskOutput = reader.TaskOutput
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}
	t.Cleanup(manager.Close)

	page := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/"+sessionID+"/timeline?limit=20", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `"backgroundTaskId": "bout1"`) {
		t.Fatalf("timeline status=%d body=%s", page.Code, page.Body.String())
	}
	if strings.Contains(page.Body.String(), output) {
		t.Fatalf("timeline leaked the output path: %s", page.Body.String())
	}
	read := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/"+sessionID+"/task-output?task=bout1", "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `compiling\nok\n`) || strings.Contains(read.Body.String(), output) {
		t.Fatalf("task output status=%d body=%s", read.Code, read.Body.String())
	}
	for _, query := range []string{"task=other", "task=" + output} {
		if response := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/"+sessionID+"/task-output?"+query, ""); response.Code != http.StatusNotFound {
			t.Fatalf("%s status=%d body=%s", query, response.Code, response.Body.String())
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("task output read started the agent: %v", err)
	}
}
