package claude

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// taskOutputFile creates <tmp>/claude-501/<project>/<session>/tasks/<task>.output.
func taskOutputFile(t *testing.T, session, task, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude-501", "-work-project", session, "tasks", task+".output")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func outputField(t *testing.T, result *jsoncompat.Object, key string) any {
	t.Helper()
	if result == nil {
		t.Fatal("nil task output")
	}
	value, _ := result.Get(key)
	return value
}

func outputInt(t *testing.T, result *jsoncompat.Object, key string) int64 {
	t.Helper()
	number, ok := outputField(t, result, key).(json.Number)
	if !ok {
		t.Fatalf("%s is not a number: %s", key, jsoncompat.EncodeCompact(result))
	}
	value, err := number.Int64()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestBackgroundOutputPathRequiresClaudeTaskLayout(t *testing.T) {
	valid := "/private/tmp/claude-501/-Users-me-project/0f1e/tasks/b6k5oyxcl.output"
	launch := "Command running in background with ID: b6k5oyxcl. Output is being written to: " + valid + ". You will be notified when it completes."
	if got := backgroundOutputPath(nil, launch, "b6k5oyxcl"); got != valid {
		t.Fatalf("valid launch path=%q", got)
	}
	for name, path := range map[string]string{
		"other task":     "/private/tmp/claude-501/-Users-me-project/0f1e/tasks/other.output",
		"not tasks dir":  "/private/tmp/claude-501/-Users-me-project/0f1e/logs/b6k5oyxcl.output",
		"foreign root":   "/private/tmp/evil/-Users-me-project/0f1e/tasks/b6k5oyxcl.output",
		"relative":       "claude-501/-Users-me-project/0f1e/tasks/b6k5oyxcl.output",
		"parent escapes": "/private/tmp/claude-501/x/../../etc/tasks/b6k5oyxcl.output",
		"too shallow":    "/claude-501/0f1e/tasks/b6k5oyxcl.output",
	} {
		if taskOutputPathValid(path, "b6k5oyxcl") {
			t.Errorf("%s accepted: %s", name, path)
		}
	}
	if taskOutputPathValid("/tmp/claude-501/p/s/tasks/a b.output", "a b") {
		t.Error("task id with a space accepted")
	}
	if backgroundOutputPath(nil, "Command running in background with ID: b6k5oyxcl", "b6k5oyxcl") != "" {
		t.Error("launch without an output file must not record one")
	}
}

func TestReadTaskOutputFollowsAppendsAndHoldsBackPartialWrites(t *testing.T) {
	path := taskOutputFile(t, "session", "b1", "第一行\n\x1b[32mok\x1b[0m\n")
	first, err := readTaskOutput(path, "b1", -1)
	if err != nil {
		t.Fatal(err)
	}
	if outputField(t, first, "text") != "第一行\nok\n" || outputInt(t, first, "offset") != 0 ||
		outputField(t, first, "clipped") != false || outputField(t, first, "more") != false {
		t.Fatalf("first read=%s", jsoncompat.EncodeCompact(first))
	}
	next := outputInt(t, first, "next")
	// A writer caught mid-character and mid-escape: neither half is served.
	partial := append([]byte("继续"), []byte("完")[:2]...)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(partial); err != nil {
		t.Fatal(err)
	}
	held, err := readTaskOutput(path, "b1", next)
	if err != nil {
		t.Fatal(err)
	}
	if outputField(t, held, "text") != "继续" || outputInt(t, held, "next") != next+int64(len("继续")) || outputField(t, held, "more") != false {
		t.Fatalf("partial character leaked: %s", jsoncompat.EncodeCompact(held))
	}
	if _, err := file.Write(append([]byte("完")[2:], []byte("\x1b[3")...)); err != nil {
		t.Fatal(err)
	}
	escape, err := readTaskOutput(path, "b1", outputInt(t, held, "next"))
	if err != nil {
		t.Fatal(err)
	}
	if outputField(t, escape, "text") != "完" {
		t.Fatalf("partial escape leaked: %s", jsoncompat.EncodeCompact(escape))
	}
	if _, err := file.Write([]byte("1m红\x1b[0m\n[exited with code 0]\n")); err != nil {
		t.Fatal(err)
	}
	file.Close()
	done, err := readTaskOutput(path, "b1", outputInt(t, escape, "next"))
	if err != nil {
		t.Fatal(err)
	}
	if outputField(t, done, "text") != "红\n[exited with code 0]\n" {
		t.Fatalf("completed escape not stripped: %s", jsoncompat.EncodeCompact(done))
	}
	// A rewritten (shorter) file restarts from its tail instead of erroring.
	if err := os.WriteFile(path, []byte("重来\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	restart, err := readTaskOutput(path, "b1", outputInt(t, done, "next"))
	if err != nil || outputField(t, restart, "text") != "重来\n" || outputInt(t, restart, "offset") != 0 {
		t.Fatalf("restart=%s err=%v", jsoncompat.EncodeCompact(restart), err)
	}
}

func TestReadTaskOutputTailStartsOnWholeLineAndPagesForward(t *testing.T) {
	line := strings.Repeat("输", 30) + "\n"
	content := strings.Repeat(line, (taskOutputChunk*2)/len(line)+3)
	path := taskOutputFile(t, "session", "big", content)
	tail, err := readTaskOutput(path, "big", -1)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := outputField(t, tail, "text").(string)
	if outputField(t, tail, "clipped") != true || !strings.HasPrefix(text, strings.Repeat("输", 30)) || !strings.HasSuffix(content, text) ||
		outputInt(t, tail, "next") != int64(len(content)) || outputField(t, tail, "more") != false {
		t.Fatalf("tail offset=%d clipped=%v prefix=%q", outputInt(t, tail, "offset"), outputField(t, tail, "clipped"), text[:min(len(text), 12)])
	}
	page, err := readTaskOutput(path, "big", 0)
	if err != nil {
		t.Fatal(err)
	}
	if outputField(t, page, "more") != true || outputInt(t, page, "next") > taskOutputChunk || outputField(t, page, "clipped") != false {
		t.Fatalf("forward page=%d more=%v", outputInt(t, page, "next"), outputField(t, page, "more"))
	}
}

func TestReadTaskOutputRejectsLinksAndReportsRemovedFiles(t *testing.T) {
	path := taskOutputFile(t, "session", "gone", "x\n")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	gone, err := readTaskOutput(path, "gone", -1)
	if err != nil || outputField(t, gone, "gone") != true {
		t.Fatalf("removed file=%s err=%v", jsoncompat.EncodeCompact(gone), err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, path); err != nil {
		t.Skip(err)
	}
	if _, err := readTaskOutput(path, "gone", -1); !errors.Is(err, ErrTaskOutputUnknown) {
		t.Fatalf("symlinked output must be refused: %v", err)
	}
}

func TestTranscriptReaderServesBackgroundOutputByTaskID(t *testing.T) {
	root := t.TempDir()
	const id = "session-background-output"
	output := taskOutputFile(t, id, "bout1", "building\nok\n")
	transcript := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	launch := "Command running in background with ID: bout1. Output is being written to: " + output + ". You will be notified when it completes."
	events := []map[string]any{
		{"type": "user", "cwd": "/work", "message": map[string]any{"role": "user", "content": "后台构建"}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "bash-1", "name": "Bash", "input": map[string]any{"command": "make build", "run_in_background": true}}}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "bash-1", "content": []any{map[string]any{"type": "text", "text": launch}}}}}},
	}
	lines := make([]string, 0, len(events))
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
	reader := NewTranscriptReader(root)
	snapshot, err := reader.Load(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	tool := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items[1].(*jsoncompat.Object)
	if tool.MustGet("backgroundTask") != true || tool.MustGet("backgroundTaskId") != "bout1" {
		t.Fatalf("background row lacks its task id: %s", jsoncompat.EncodeCompact(tool))
	}
	if projected := string(jsoncompat.EncodeCompact(snapshot.Turns[0])); strings.Contains(projected, output) {
		t.Fatalf("output path leaked into the conversation: %s", projected)
	}
	result, err := reader.TaskOutput(id, "bout1", "", -1)
	if err != nil || outputField(t, result, "text") != "building\nok\n" {
		t.Fatalf("task output=%v err=%v", result, err)
	}
	if _, err := reader.TaskOutput(id, "other", "", -1); !errors.Is(err, ErrTaskOutputUnknown) {
		t.Fatalf("unknown task: %v", err)
	}
	if _, err := reader.TaskOutput("another-session", "bout1", "", -1); !errors.Is(err, ErrTaskOutputUnknown) {
		t.Fatalf("task output must stay scoped to its session: %v", err)
	}
}
