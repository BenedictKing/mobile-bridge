package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestTranscriptReaderBuildsNativeTurnsAndList(t *testing.T) {
	root := t.TempDir()
	const id = "session-1"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"summary","summary":"历史标题"}
{"type":"user","cwd":"/work","message":{"role":"user","content":"第一问"}}
{"type":"assistant","message":{"role":"assistant","model":"claude-test","content":[{"type":"thinking","thinking":"想一想"},{"type":"text","text":"先扫描"},{"type":"tool_use","id":"tu1","name":"list","input":{"path":"/w"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"3 files"}]}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"答完了"}]}}
{"type":"user","isSidechain":true,"message":{"role":"user","content":"子会话不能混入"}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	read := TranscriptReader(root)
	snapshot, err := read(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if snapshot.Title != "历史标题" || snapshot.Model != "claude-test" || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	turn := snapshot.Turns[0]
	if status, _ := turn.MustGet("status").(string); status != "completed" {
		t.Fatalf("status=%q", status)
	}
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 5 {
		t.Fatalf("messages=%d, want user/thought/text/tool/text", len(messages.Items))
	}
	if encoded := string(jsoncompat.EncodeCompact(turn)); !strings.Contains(encoded, "3 files") || strings.Contains(encoded, "子会话") {
		t.Fatalf("turn=%s", encoded)
	}
	if again, err := read(id); err != nil || again != nil {
		t.Fatalf("unchanged read=%v err=%v", again, err)
	}
	rows := ListSessions(root)
	if len(rows) != 1 || rows[0].MustGet("cwd") != "/work" || rows[0].MustGet("title") != "历史标题" {
		t.Fatalf("rows=%v", rows)
	}
}

// Claude Code writes typed prompts as plain-string content; the display cleanup
// must apply to it just as it does to block content.
func TestTranscriptReaderCleansStringUserContent(t *testing.T) {
	root := t.TempDir()
	const id = "session-pasted"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	prompt := "\n\n<pasted_content id=\"aa3a\">\n\n➜  repo git:(main) git push\n ! [rejected]        main -> main (fetch first)\n</pasted_content id=\"aa3a\">\n\n"
	line, _ := json.Marshal(map[string]any{"type": "user", "cwd": "/work", "message": map[string]any{"role": "user", "content": prompt}})
	content := string(line) + "\n" + `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"好"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	messages := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array)
	text, _ := messages.Items[0].(*jsoncompat.Object).MustGet("text").(string)
	if strings.Contains(text, "pasted_content") || !strings.Contains(text, "git push") || !strings.Contains(text, "[rejected]") {
		t.Fatalf("user text=%q", text)
	}
}

func TestTranscriptReaderSettlesInterruptedTail(t *testing.T) {
	root := t.TempDir()
	const id = "session-interrupted"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// A turn is awaiting a tool result when the user interrupts and exits:
	// Claude Code appends the literal interrupt echo and nothing after it.
	content := `{"type":"user","cwd":"/work","message":{"role":"user","content":"继续"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 99"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	read := TranscriptReader(root)
	snapshot, err := read(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if len(snapshot.Turns) != 2 {
		t.Fatalf("turns=%d", len(snapshot.Turns))
	}
	for index, turn := range snapshot.Turns {
		if status, _ := turn.MustGet("status").(string); status != "interrupted" {
			t.Fatalf("turn %d status=%q, want interrupted", index, status)
		}
	}
	if snapshot.LastTurnInProgress() {
		t.Fatal("interrupted tail must not read as active")
	}
	marker := snapshot.Turns[1].MustGet("messages").(*jsoncompat.Array)
	if len(marker.Items) != 1 || marker.Items[0].(*jsoncompat.Object).MustGet("text") != "[Request interrupted by user]" {
		t.Fatalf("marker turn=%v", marker)
	}
}

func TestTranscriptReaderRendersLocalCompactCommand(t *testing.T) {
	root := t.TempDir()
	const id = "session-local-command"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// Claude Code writes a native /compact as: boundary, summary, caveat,
	// command echo, stdout echo. A later harness write (an orphaned
	// background-task notice on resume) can keep the file fresh.
	content := `{"type":"user","cwd":"/work","message":{"role":"user","content":"修复回补"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"已修复"}]}}
{"type":"system","subtype":"compact_boundary","content":"Conversation compacted","compactMetadata":{"trigger":"manual","preTokens":188562,"postTokens":11527}}
{"type":"user","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"message":{"role":"user","content":"This session is being continued from a previous conversation."}}
{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}
{"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>\n            <command-message>compact</command-message>\n            <command-args></command-args>"}}
{"type":"user","message":{"role":"user","content":"<local-command-stdout>\u001b[2mCompacted (ctrl+o to see full summary)\u001b[22m</local-command-stdout>"}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if snapshot.LastTurnInProgress() {
		t.Fatal("local command output must not read as an active turn")
	}
	if snapshot.Title != "修复回补" || len(snapshot.Turns) != 2 {
		t.Fatalf("title=%q turns=%d", snapshot.Title, len(snapshot.Turns))
	}
	tip := snapshot.Turns[1]
	if status, _ := tip.MustGet("status").(string); status != "completed" {
		t.Fatalf("tip status=%q, want completed", status)
	}
	rows := tip.MustGet("messages").(*jsoncompat.Array).Items
	want := [][3]string{
		{"user", "userMessage", "/compact"},
		{"activity", "contextCompaction", "This session is being continued from a previous conversation."},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows=%s", jsoncompat.EncodeCompact(tip))
	}
	for index, row := range rows {
		message := row.(*jsoncompat.Object)
		got := [3]string{}
		got[0], _ = message.MustGet("role").(string)
		got[1], _ = message.MustGet("kind").(string)
		got[2], _ = message.MustGet("text").(string)
		if got != want[index] {
			t.Fatalf("row %d=%v, want %v", index, got, want[index])
		}
	}
	if source := rows[1].(*jsoncompat.Object).MustGet("compactionSource"); source != "manual" {
		t.Fatalf("compactionSource=%v, want manual", source)
	}
}

// Skill commands put <command-message> before <command-name>; the record
// must still read as the command, styled through slashCommand.
func TestTranscriptReaderRendersSkillCommand(t *testing.T) {
	root := t.TempDir()
	const id = "session-skill-command"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","cwd":"/work","origin":{"kind":"human"},"message":{"role":"user","content":"<command-message>doctor</command-message>\n<command-name>/doctor</command-name>\n<command-args>prompt-audit</command-args>"}}
{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /tmp/doctor"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"审计报告"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	rows := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items
	user := rows[0].(*jsoncompat.Object)
	command, _ := user.MustGet("slashCommand").(*jsoncompat.Object)
	if user.MustGet("text") != "/doctor prompt-audit" || command == nil || command.MustGet("name") != "/doctor" || command.MustGet("args") != "prompt-audit" {
		t.Fatalf("user=%s", jsoncompat.EncodeCompact(user))
	}
	if len(rows) != 2 || rows[1].(*jsoncompat.Object).MustGet("text") != "审计报告" {
		t.Fatalf("rows=%s", jsoncompat.EncodeCompact(snapshot.Turns[0]))
	}
}

func TestTranscriptReaderKeepsAutoCompactionInRunningTurn(t *testing.T) {
	root := t.TempDir()
	const id = "session-auto-compact"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","cwd":"/work","message":{"role":"user","content":"跑测试"}}
{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"Summary of earlier work."}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"继续"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	rows := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items
	if len(rows) != 3 || rows[1].(*jsoncompat.Object).MustGet("kind") != "contextCompaction" {
		t.Fatalf("turn=%s", jsoncompat.EncodeCompact(snapshot.Turns[0]))
	}
}

func TestTranscriptReaderProjectsBackgroundTaskLifecycle(t *testing.T) {
	root := t.TempDir()
	const id = "session-background-task"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	events := []map[string]any{
		{"type": "user", "uuid": "u1", "parentUuid": "root", "cwd": "/work", "message": map[string]any{"role": "user", "content": "跑完整门禁"}},
		{"type": "assistant", "uuid": "a1", "parentUuid": "u1", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "bash-use-1", "name": "Bash", "input": map[string]any{"command": "GOFLAGS=-p=2 make check"}}}}},
		{"type": "user", "uuid": "u2", "parentUuid": "a1", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "bash-use-1", "content": []any{map[string]any{"type": "text", "text": "Command running in background with ID: task-123"}}}}}},
		{"type": "user", "uuid": "u3", "parentUuid": "u2", "origin": map[string]any{"kind": "task-notification", "producer": "session-task", "runId": "run-1"}, "message": map[string]any{"role": "user", "content": "<task-notification>\n<task-id>task-123</task-id>\n<tool-use-id>bash-use-1</tool-use-id>\n<output-file>/private/tmp/private-output</output-file>\n<status>completed</status>\n<summary>Background command completed (exit code 0)</summary>\n</task-notification>"}},
	}
	lines := make([]string, 0, len(events))
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(data))
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(strings.Join(lines[:3], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	running, _, err := readHistory(path, false, "")
	if err != nil || running == nil {
		t.Fatalf("running snapshot=%v err=%v", running, err)
	}
	tool := running.Turns[0].MustGet("messages").(*jsoncompat.Array).Items[1].(*jsoncompat.Object)
	if tool.MustGet("backgroundTask") != true || tool.MustGet("status") != "inProgress" {
		t.Fatalf("background launch not visible: %s", jsoncompat.EncodeCompact(tool))
	}
	stale, _, err := readHistory(path, true, "")
	if err != nil || stale == nil {
		t.Fatalf("stale snapshot=%v err=%v", stale, err)
	}
	staleTool := stale.Turns[0].MustGet("messages").(*jsoncompat.Array).Items[1].(*jsoncompat.Object)
	if staleTool.MustGet("status") != "outcome_unknown" {
		t.Fatalf("missing completion must become unknown: %s", jsoncompat.EncodeCompact(staleTool))
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := readHistory(path, false, "")
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	messages := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 2 {
		t.Fatalf("want original prompt and updated Bash row: %s", jsoncompat.EncodeCompact(messages))
	}
	status := messages.Items[1].(*jsoncompat.Object)
	if status.MustGet("role") != "activity" || status.MustGet("backgroundTask") != true || status.MustGet("status") != "completed" {
		t.Fatalf("background task completed projection=%s", jsoncompat.EncodeCompact(status))
	}
	text, _ := status.MustGet("backgroundTaskSummary").(string)
	if !strings.Contains(text, "exit code 0") || strings.Contains(text, "/private/tmp") {
		t.Fatalf("unsafe or incomplete summary %q", text)
	}
	projected := string(jsoncompat.EncodeCompact(snapshot.Turns[0]))
	if strings.Contains(projected, "<task-notification>") || strings.Contains(projected, "task-123") {
		t.Fatalf("raw notification leaked into conversation: %s", projected)
	}
}

func TestTranscriptReaderSettlesStaleTailAfterSixMinutes(t *testing.T) {
	root := t.TempDir()
	const id = "session-stale"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","cwd":"/work","message":{"role":"user","content":"继续实现"}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-6*time.Minute - time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	read := TranscriptReader(root)
	active, err := read(id)
	if err != nil || active == nil || !active.LastTurnInProgress() {
		t.Fatalf("first transcript read should retain the active tail: snapshot=%v err=%v", active, err)
	}
	settled, err := read(id)
	if err != nil || settled == nil || settled.LastTurnInProgress() {
		t.Fatalf("unchanged transcript older than six minutes should settle: snapshot=%v err=%v", settled, err)
	}
	if status, _ := settled.Turns[len(settled.Turns)-1].MustGet("status").(string); status != "interrupted" {
		t.Fatalf("stale tail status=%q, want interrupted", status)
	}
}

func TestSessionListerReparsesOnlyChangedTranscripts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "project", "session-cached.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(title string, at time.Time) {
		t.Helper()
		content := `{"type":"summary","summary":"` + title + `"}
{"type":"user","cwd":"/work","message":{"role":"user","content":"问"}}
`
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	titleOf := func(rows []*jsoncompat.Object) any {
		t.Helper()
		if len(rows) != 1 {
			t.Fatalf("rows=%v", rows)
		}
		return rows[0].MustGet("title")
	}
	lister := NewSessionLister(root)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	write("标题甲", at)
	if title := titleOf(lister.List()); title != "标题甲" {
		t.Fatalf("title=%v", title)
	}
	// 同长度内容且 mtime 不变：签名未变，应直接命中缓存而不重新解析。
	write("标题乙", at)
	if title := titleOf(lister.List()); title != "标题甲" {
		t.Fatalf("签名未变却重新解析了: title=%v", title)
	}
	write("标题乙", at.Add(time.Second))
	if title := titleOf(lister.List()); title != "标题乙" {
		t.Fatalf("签名变化后应重新解析: title=%v", title)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if rows := lister.List(); len(rows) != 0 || len(lister.entries) != 0 {
		t.Fatalf("已删除会话不应残留: rows=%v entries=%d", rows, len(lister.entries))
	}
}

func TestReadHistoryDerivesContextUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	assistant := func(model string, input, cacheRead int) string {
		return `{"type":"assistant","message":{"role":"assistant","model":"` + model + `","content":[{"type":"text","text":"答复"}],"usage":{"input_tokens":` +
			strconv.Itoa(input) + `,"cache_creation_input_tokens":100,"cache_read_input_tokens":` + strconv.Itoa(cacheRead) + `,"output_tokens":50}}}`
	}
	user := `{"type":"user","message":{"role":"user","content":"问题"}}`
	sidechain := `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","model":"m","content":[],"usage":{"input_tokens":999999}}}`
	boundary := `{"type":"system","subtype":"compact_boundary","compactMetadata":{"preTokens":526336,"postTokens":23068}}`
	cases := []struct {
		name  string
		lines []string
		want  int64
	}{
		{"last main response", []string{user, assistant("m", 10, 1000), assistant("m", 20, 2000), sidechain, assistant("<synthetic>", 0, 0)}, 2170},
		{"compaction keeps post tokens", []string{user, assistant("m", 20, 2000), boundary}, 23068},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			snapshot, _, err := readHistory(path, false, "")
			if err != nil || snapshot == nil || snapshot.Usage == nil {
				t.Fatalf("snapshot=%v err=%v", snapshot, err)
			}
			if got := snapshot.Usage.MustGet("used"); got != jsoncompat.Num64(tc.want) {
				t.Fatalf("used=%v want %d", got, tc.want)
			}
			if _, hasSize := snapshot.Usage.Get("size"); hasSize {
				t.Fatal("claude transcript invented a window")
			}
		})
	}
}

// A message typed while the turn runs is stored as a queued_command
// attachment. It joins the running turn as a steered user row; agent peers and
// task notifications using the same attachment type stay hidden.
func TestTranscriptReaderShowsSteeredPromptInRunningTurn(t *testing.T) {
	root := t.TempDir()
	const id = "session-steer"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","message":{"role":"user","content":"检查问题"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"queue-operation","operation":"enqueue","content":"发送会重复"}
{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"发送会重复"}],"commandMode":"prompt","origin":{"kind":"human"},"humanTurn":true}}
{"type":"attachment","attachment":{"type":"queued_command","prompt":"来自其他会话","commandMode":"prompt","origin":{"kind":"peer"}}}
{"type":"attachment","attachment":{"type":"queued_command","prompt":"<task-notification>done</task-notification>","commandMode":"task-notification"}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"a.txt"},{"type":"text","text":"The user sent a new message while you were working:\n发送会重复"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"收到"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if len(snapshot.Turns) != 1 {
		t.Fatalf("turns=%d, want the steer to stay inside the running turn", len(snapshot.Turns))
	}
	messages, _ := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array)
	var users []string
	steered := 0
	for _, value := range messages.Items {
		message, _ := value.(*jsoncompat.Object)
		if message.MustGet("role") != "user" {
			continue
		}
		text, _ := message.MustGet("text").(string)
		users = append(users, text)
		if message.MustGet("steered") == true {
			steered++
		}
	}
	if strings.Join(users, "|") != "检查问题|发送会重复" || steered != 1 {
		t.Fatalf("users=%q steered=%d", users, steered)
	}
	if encoded := string(jsoncompat.EncodeCompact(messages)); strings.Contains(encoded, "来自其他会话") || strings.Contains(encoded, "task-notification") {
		t.Fatalf("hidden attachments leaked: %s", encoded)
	}
}

// Newer Claude Code writes a steered prompt as a plain human user record that
// lands between a tool result and the model's answer to it. It joins the
// running turn; a prompt after the model answered still starts a new turn, and
// the origin-less interrupt marker keeps cancelling.
func TestTranscriptReaderTreatsMidTurnHumanRecordAsSteer(t *testing.T) {
	root := t.TempDir()
	const id = "session-steer-plain"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","message":{"role":"user","content":"检查问题"},"origin":{"kind":"human"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"a.txt"}]}}
{"type":"queue-operation","operation":"enqueue"}
{"type":"queue-operation","operation":"dequeue"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"插话不显示"}]},"origin":{"kind":"human"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"pwd"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu2","content":"rejected","is_error":true}]}}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"换个方向"}]},"origin":{"kind":"human"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"好"}]}}
{"type":"user","message":{"role":"user","content":"下一个问题"},"origin":{"kind":"human"}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	var turns []string
	for _, turn := range snapshot.Turns {
		messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
		var users []string
		for _, value := range messages.Items {
			message, _ := value.(*jsoncompat.Object)
			if message.MustGet("role") != "user" {
				continue
			}
			text, _ := message.MustGet("text").(string)
			if message.MustGet("steered") == true {
				text = "+" + text
			}
			users = append(users, text)
		}
		turns = append(turns, strings.Join(users, ","))
	}
	want := "检查问题,+插话不显示|[Request interrupted by user for tool use]|换个方向|下一个问题"
	if got := strings.Join(turns, "|"); got != want {
		t.Fatalf("turns=%q, want %q", got, want)
	}
}

// A conversation rebuilt from the transcript after a gateway restart must keep
// the ACP tool kind and title claude-agent-acp reported live; otherwise Bash
// rows lose their command card and Read rows lose their file target.
func TestTranscriptReaderKeepsLiveToolKindsAndTitles(t *testing.T) {
	root := t.TempDir()
	const id = "session-tool-kinds"
	path := filepath.Join(root, "project", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","cwd":"/work","message":{"role":"user","content":"检查"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git status","description":"Show working tree status"}},{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"/work/web/app.js","offset":10,"limit":5}},{"type":"tool_use","id":"t3","name":"Edit","input":{"file_path":"/tmp/x.css","old_string":"a","new_string":"b"}},{"type":"tool_use","id":"t4","name":"Grep","input":{"pattern":"toolKind","path":"internal"}},{"type":"tool_use","id":"t5","name":"mcp__custom__tool","input":{}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"clean"},{"type":"tool_result","tool_use_id":"t2","content":"code"},{"type":"tool_result","tool_use_id":"t3","content":"ok"},{"type":"tool_result","tool_use_id":"t4","content":"hits"},{"type":"tool_result","tool_use_id":"t5","content":"done"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"好了"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(root)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	type tool struct{ kind, title string }
	var got []tool
	for _, item := range snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items {
		message := item.(*jsoncompat.Object)
		if message.MustGet("kind") != "toolCall" {
			continue
		}
		kind, _ := message.MustGet("toolKind").(string)
		title, _ := message.MustGet("title").(string)
		got = append(got, tool{kind, title})
	}
	want := []tool{
		{"execute", "Show working tree status"},
		{"read", "Read web/app.js (10 - 14)"},
		{"edit", "Edit /tmp/x.css"},
		{"search", `grep "toolKind" internal`},
		{"", "mcp__custom__tool"},
	}
	if len(got) != len(want) {
		t.Fatalf("tools=%v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("tool %d=%+v, want %+v", index, got[index], want[index])
		}
	}
}

func TestLocalCommandOutputDropsTerminalOnlyHints(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"<local-command-stdout>\x1b[2mCompacted (ctrl+o to see full summary)\x1b[22m</local-command-stdout>", "Compacted"},
		{"<local-command-stdout>Compacted PostCompact [callback] completed successfully</local-command-stdout>", "Compacted PostCompact [callback] completed successfully"},
		{"<local-command-stdout>Set model to \x1b[1mopus\x1b[22m</local-command-stdout>", "Set model to opus"},
	} {
		if got, _, ok := localCommandOutput(tc.raw); !ok || got != tc.want {
			t.Fatalf("localCommandOutput(%q)=%q,%v want %q", tc.raw, got, ok, tc.want)
		}
	}
}

// Resuming a session whose last turn was never answered makes Claude Code
// write a placeholder reply. It is not an answer: the row is dropped, the turn
// it cut short reads as interrupted, and "<synthetic>" never becomes the model.
func TestReadHistoryDropsResumePlaceholder(t *testing.T) {
	const (
		user        = `{"type":"user","message":{"role":"user","content":"问题"}}`
		call        = `{"type":"assistant","message":{"role":"assistant","model":"m-1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`
		result      = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
		answer      = `{"type":"assistant","message":{"role":"assistant","model":"m-1","content":[{"type":"text","text":"答复"}]}}`
		placeholder = `{"type":"assistant","isApiErrorMessage":false,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}}`
		apiError    = `{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 503"}]}}`
		next        = `{"type":"user","origin":{"kind":"human"},"message":{"role":"user","content":"继续"}}`
	)
	cases := []struct {
		name     string
		lines    []string
		statuses []string
		contains string
	}{
		{"unanswered tool result", []string{user, call, result, placeholder}, []string{"interrupted"}, ""},
		{"next message opens its own turn", []string{user, call, result, placeholder, next, answer}, []string{"interrupted", "completed"}, "答复"},
		{"terminal carries on", []string{user, call, result, placeholder, answer}, []string{"completed"}, "答复"},
		{"answered turn keeps its outcome", []string{user, answer, placeholder}, []string{"completed"}, "答复"},
		{"api error stays visible", []string{user, call, result, apiError}, []string{"completed"}, "API Error: 503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			snapshot, _, err := readHistory(path, false, "")
			if err != nil || snapshot == nil {
				t.Fatalf("snapshot=%v err=%v", snapshot, err)
			}
			if snapshot.Model == nil || snapshot.Model != "m-1" {
				t.Fatalf("model=%v", snapshot.Model)
			}
			text := ""
			statuses := []string{}
			for _, turn := range snapshot.Turns {
				statuses = append(statuses, jsoncompat.PyStr(turn.MustGet("status")))
				text += string(jsoncompat.EncodeCompact(turn))
			}
			if strings.Join(statuses, ",") != strings.Join(tc.statuses, ",") {
				t.Fatalf("statuses=%v want %v", statuses, tc.statuses)
			}
			if strings.Contains(text, "No response requested") || !strings.Contains(text, tc.contains) {
				t.Fatalf("turns=%s", text)
			}
		})
	}
}
