package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestTranscriptReaderFollowsForkedSkill(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "project", "session-forked")
	path := base + ".jsonl"
	child := filepath.Join(base, "subagents", "agent-a123.jsonl")
	if err := os.MkdirAll(filepath.Dir(child), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := fmt.Sprintf(`{"type":"user","cwd":"/work","message":{"role":"user","content":"/model-update demo"}}
{"type":"system","subtype":"local_command","timestamp":%q,"content":"<local-command-stdout>Running in the background as @model-update</local-command-stdout>\n<forked-skill-launch>{\"agentId\":\"a123\",\"skillName\":\"model-update\"}</forked-skill-launch>"}
`, time.Now().Add(-historyStaleAfter-time.Minute).Format(time.RFC3339Nano))
	write(path, main)
	write(child, `{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"tool_use","input":{"description":"Inspecting pricing coverage","file_path":"/private/file"}}]}}
`)
	reader := NewTranscriptReader(root)
	var rowID any
	check := func(status, summary string, count int) {
		t.Helper()
		snapshot, err := reader.Load("session-forked")
		if err != nil || snapshot == nil || len(snapshot.Turns) != count {
			t.Fatalf("snapshot=%v, error=%v, want %d turns", snapshot, err, count)
		}
		rows := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items
		if len(rows) != 2 {
			t.Fatalf("want user and task rows: %s", jsoncompat.EncodeCompact(snapshot.Turns[0]))
		}
		row := rows[1].(*jsoncompat.Object)
		if rowID == nil {
			rowID = row.MustGet("id")
		}
		if row.MustGet("id") != rowID || row.MustGet("backgroundTask") != true ||
			row.MustGet("status") != status || row.MustGet("backgroundTaskSummary") != summary {
			t.Fatalf("task=%s", jsoncompat.EncodeCompact(row))
		}
	}
	check("inProgress", "@model-update · Inspecting pricing coverage", 1)
	if snapshot, err := reader.Load("session-forked"); snapshot != nil || err != nil {
		t.Fatalf("unchanged read=%v, %v", snapshot, err)
	}
	write(child, `{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"Running tests"}]}}
`)
	check("inProgress", "@model-update · Running tests", 1)
	old := time.Now().Add(-historyStaleAfter - time.Second)
	if err := os.Chtimes(child, old, old); err != nil {
		t.Fatal(err)
	}
	check("outcome_unknown", "@model-update · Running tests", 1)
	write(path, main+`{"type":"user","message":{"role":"user","content":"Another question"}}
{"type":"queue-operation","operation":"enqueue","content":"<task-notification>\n<task-id>a123</task-id>\n<status>completed</status>\n<summary>Agent finished</summary>\n</task-notification>"}
{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"<task-notification>\n<task-id>a123</task-id>\n<status>completed</status>\n<summary>Agent finished</summary>\n</task-notification>"}}
`)
	check("completed", "@model-update · Agent finished", 2)
}
