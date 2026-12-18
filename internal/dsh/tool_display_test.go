package dsh

import (
	"strconv"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// toolLines wraps each (id, name, arguments, result) call in assistant and
// result frames, in one turn of a session rooted at /work.
func toolLines(calls [][4]string) []byte {
	lines := []string{
		`{"type":"session","version":4,"id":"s","createdAt":1,"cwd":"/work"}`,
		`{"type":"turn/start","seq":1,"time":1,"data":{"turn":1}}`,
	}
	for index, call := range calls {
		seq := strconv.Itoa(10 + index*2)
		block := jsoncompat.NewObject()
		block.Set("type", "tool-call")
		block.Set("id", call[0])
		block.Set("name", call[1])
		block.Set("arguments", call[2])
		lines = append(lines, `{"type":"assistant/message","seq":`+seq+`,"time":2,"data":{"message":{"content":[`+
			string(jsoncompat.EncodeCompact(block))+`]}}}`)
		text := jsoncompat.NewObject()
		text.Set("type", "text")
		text.Set("text", call[3])
		lines = append(lines, `{"type":"tool/result","seq":`+seq+`1,"time":3,"data":{"message":{"toolCallId":"`+call[0]+
			`","content":[`+string(jsoncompat.EncodeCompact(text))+`],"isError":false}}}`)
	}
	lines = append(lines, `{"type":"turn/end","seq":99,"time":4,"data":{"reason":{"kind":"completed"}}}`)
	return []byte(strings.Join(lines, "\n") + "\n")
}

func toolRows(t *testing.T, calls [][4]string) map[string]*jsoncompat.Object {
	t.Helper()
	snapshot := parseTranscript(fixtureSession, t.TempDir(), toolLines(calls), false)
	if snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot = %v", snapshot)
	}
	rows := map[string]*jsoncompat.Object{}
	for _, message := range turnMessages(t, snapshot.Turns[0]) {
		id, _ := message.MustGet("id").(string)
		rows[strings.TrimPrefix(id, "dsh-tool-")] = message
	}
	return rows
}

func wantFields(t *testing.T, row *jsoncompat.Object, want map[string]string) {
	t.Helper()
	if row == nil {
		t.Fatal("missing row")
	}
	for field, value := range want {
		if got, _ := row.MustGet(field).(string); got != value {
			t.Fatalf("%s = %q, want %q (row %s)", field, got, value, jsoncompat.EncodeCompact(row))
		}
	}
}

func changeList(t *testing.T, row *jsoncompat.Object) []*jsoncompat.Object {
	t.Helper()
	list, _ := row.MustGet("changes").(*jsoncompat.Array)
	changes := []*jsoncompat.Object{}
	for _, item := range arrItems(list) {
		if change, ok := item.(*jsoncompat.Object); ok {
			changes = append(changes, change)
		}
	}
	return changes
}

func TestTranscriptToolRowsCarryKindsAndCommandResults(t *testing.T) {
	rows := toolRows(t, [][4]string{
		{"ok", "bash", `{"description":"列出文件","command":"ls -la"}`, "a\nb"},
		{"bad", "bash", `{"description":"跑测试","command":"pytest"}`, "out\n[stderr]\nboom\n[exit code: 2]"},
		{"read", "read", `{"file_path":"/work/src/app.py","offset":250,"limit":180}`, "<content>"},
		{"grep", "grep", `{"pattern":"TODO","path":"/work/src"}`, "src/a.py:1"},
	})
	wantFields(t, rows["ok"], map[string]string{
		"toolKind": "execute", "title": "列出文件", "text": "ls -la", "output": "a\nb", "status": "completed",
	})
	if rows["ok"].MustGet("exitCode") != jsoncompat.Num(0) {
		t.Fatalf("ok exitCode = %v", rows["ok"].MustGet("exitCode"))
	}
	// The trailing marker becomes the exit badge instead of output text.
	wantFields(t, rows["bad"], map[string]string{"toolKind": "execute", "output": "out\n[stderr]\nboom"})
	if rows["bad"].MustGet("exitCode") != jsoncompat.Num(2) {
		t.Fatalf("bad exitCode = %v", rows["bad"].MustGet("exitCode"))
	}
	wantFields(t, rows["read"], map[string]string{"toolKind": "read", "title": "Read src/app.py (250 - 429)"})
	wantFields(t, rows["grep"], map[string]string{"toolKind": "search", "title": `grep "TODO" src`})
}

func TestTranscriptEditRowsCarryFileChanges(t *testing.T) {
	patch := "*** Begin Patch\n*** Update File: src/a.py\n@@ def run\n-old\n+new\n*** Add File: src/b.py\n+one\n+two\n*** End Patch"
	arguments := jsoncompat.NewObject()
	arguments.Set("input", patch)
	rows := toolRows(t, [][4]string{
		{"edit", "edit", `{"file_path":"/work/src/c.py","old_string":"x = 1","new_string":"x = 2"}`, "ok"},
		{"write", "write", `{"file_path":"/work/notes.md","content":"# hi"}`, "ok"},
		{"patch", "apply_patch", string(jsoncompat.EncodeCompact(arguments)), "Success."},
	})
	wantFields(t, rows["edit"], map[string]string{"toolKind": "edit", "title": "Edit src/c.py"})
	edit := changeList(t, rows["edit"])
	if len(edit) != 1 || edit[0].MustGet("path") != "/work/src/c.py" ||
		edit[0].MustGet("oldText") != "x = 1" || edit[0].MustGet("newText") != "x = 2" {
		t.Fatalf("edit changes = %s", jsoncompat.EncodeCompact(rows["edit"].MustGet("changes")))
	}
	wantFields(t, rows["write"], map[string]string{"toolKind": "edit", "title": "Write notes.md"})
	if write := changeList(t, rows["write"]); len(write) != 1 || write[0].MustGet("newText") != "# hi" {
		t.Fatalf("write changes = %s", jsoncompat.EncodeCompact(rows["write"].MustGet("changes")))
	}
	wantFields(t, rows["patch"], map[string]string{
		"toolKind": "edit", "title": "Edit 2 files", "text": "src/a.py\nsrc/b.py",
	})
	changes := changeList(t, rows["patch"])
	if len(changes) != 2 {
		t.Fatalf("patch changes = %d", len(changes))
	}
	if changes[0].MustGet("path") != "src/a.py" || changes[0].MustGet("diff") != "@@ def run\n-old\n+new" {
		t.Fatalf("update change = %s", jsoncompat.EncodeCompact(changes[0]))
	}
	if changes[1].MustGet("path") != "src/b.py" || changes[1].MustGet("diff") != "@@ -0,0 +1,2 @@\n+one\n+two" {
		t.Fatalf("add change = %s", jsoncompat.EncodeCompact(changes[1]))
	}
}

func TestTranscriptQuestionAndSubagentRows(t *testing.T) {
	question := `{"questions":[{"id":"next","header":"下一步","question":"先做哪步？","multi_select":false,"options":[{"label":"第 1 步"},{"label":"第 2 步"}]}]}`
	rows := toolRows(t, [][4]string{
		{"ask", "ask_user_question", question, `{"answers":[{"id":"next","selected":["第 1 步"]}]}`},
		{"sub", "subagent", `{"description":"审计批次 1","prompt":"逐个读取文件"}`, "完成"},
	})
	wantFields(t, rows["ask"], map[string]string{
		"title": questionToolTitle, "text": "先做哪步？\n· 第 1 步\n· 第 2 步", "output": "→ 第 1 步",
	})
	wantFields(t, rows["sub"], map[string]string{
		"kind": "subagent", "title": "审计批次 1", "text": "逐个读取文件",
		"subagentDescription": "审计批次 1", "subagentPrompt": "逐个读取文件",
	})
}
