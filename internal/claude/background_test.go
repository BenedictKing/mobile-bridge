package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const agentReceipt = "Async agent launched successfully. (This tool result is internal metadata)\nagentId: a1b2c3 (internal ID - do not mention to user.)\nThe agent is working in the background."

type record = map[string]any

func toolUse(id, name string, input record) record {
	return record{"type": "assistant", "message": record{"role": "assistant", "content": []any{record{"type": "tool_use", "id": id, "name": name, "input": input}}}}
}

func toolResult(id, text string, response any) record {
	event := record{"type": "user", "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": record{"role": "user", "content": []any{record{"type": "tool_result", "tool_use_id": id, "content": []any{record{"type": "text", "text": text}}}}}}
	if response != nil {
		event["toolUseResult"] = response
	}
	return event
}

func notice(task, call, status, summary, result string) string {
	text := "<task-notification>\n<task-id>" + task + "</task-id>\n"
	if call != "" {
		text += "<tool-use-id>" + call + "</tool-use-id>\n"
	}
	text += "<output-file>/private/tmp/secret.output</output-file>\n"
	if status != "" {
		text += "<status>" + status + "</status>\n"
	}
	text += "<summary>" + summary + "</summary>\n"
	if result != "" {
		text += "<result>" + result + "</result>\n"
	}
	return text + "</task-notification>"
}

func enqueued(text string) record {
	return record{"type": "queue-operation", "operation": "enqueue", "content": text}
}

func absorbed(text string) record {
	return record{"type": "attachment", "attachment": record{"type": "queued_command", "commandMode": "task-notification",
		"origin": record{"kind": "task-notification"}, "prompt": text}}
}

func delivered(text string) record {
	return record{"type": "user", "origin": record{"kind": "task-notification"}, "message": record{"role": "user", "content": text}}
}

func agentLaunch() []record {
	return []record{
		{"type": "user", "cwd": "/work", "message": record{"role": "user", "content": "并行整理"}},
		toolUse("call-1", "Agent", record{"description": "整理材料", "prompt": "整理第一项", "subagent_type": "fork"}),
		toolResult("call-1", agentReceipt, record{"isAsync": true, "status": "async_launched", "agentId": "a1b2c3"}),
	}
}

func commandLaunch(receipt string, response any) []record {
	return []record{
		{"type": "user", "cwd": "/work", "message": record{"role": "user", "content": "跑门禁"}},
		toolUse("call-1", "Bash", record{"command": "make check", "description": "运行门禁"}),
		toolResult("call-1", receipt, response),
	}
}

type backgroundFixture struct {
	t      *testing.T
	path   string
	reader *historyReader
}

func newBackgroundFixture(t *testing.T) *backgroundFixture {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "project", "session-bg.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return &backgroundFixture{t: t, path: path, reader: NewTranscriptReader(root)}
}

func encodeRecords(t *testing.T, records []record) string {
	t.Helper()
	var out strings.Builder
	for _, event := range records {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(append(data, '\n'))
	}
	return out.String()
}

func (f *backgroundFixture) write(path string, records ...record) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(encodeRecords(f.t, records)), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *backgroundFixture) age(path string, by time.Duration) {
	f.t.Helper()
	at := time.Now().Add(-by)
	if err := os.Chtimes(path, at, at); err != nil {
		f.t.Fatal(err)
	}
}

// rows writes the transcript and returns its activity rows.
func (f *backgroundFixture) rows(records ...record) []*jsoncompat.Object {
	f.t.Helper()
	f.write(f.path, records...)
	f.reader.Reset("session-bg")
	return f.load()
}

func (f *backgroundFixture) load() []*jsoncompat.Object {
	f.t.Helper()
	snapshot, err := f.reader.Load("session-bg")
	if err != nil || snapshot == nil {
		f.t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	rows := []*jsoncompat.Object{}
	for _, turn := range snapshot.Turns {
		for _, item := range turn.MustGet("messages").(*jsoncompat.Array).Items {
			if row := item.(*jsoncompat.Object); row.MustGet("role") == "activity" {
				rows = append(rows, row)
			} else if text, _ := row.MustGet("text").(string); strings.Contains(text, "<task-notification>") {
				f.t.Fatalf("notification shown as a message: %s", text)
			}
		}
	}
	return rows
}

func wantRow(t *testing.T, row *jsoncompat.Object, fields record) {
	t.Helper()
	for key, want := range fields {
		if got := row.MustGet(key); got != want {
			t.Fatalf("%s=%v, want %v in %s", key, got, want, jsoncompat.EncodeCompact(row))
		}
	}
}

func TestBackgroundAgentStaysRunningUntilItsNotification(t *testing.T) {
	f := newBackgroundFixture(t)
	running := f.rows(agentLaunch()...)
	wantRow(t, running[0], record{"kind": "subagent", "status": "inProgress", "title": "整理材料", "backgroundTaskId": "a1b2c3", "output": ""})
	if text := string(jsoncompat.EncodeCompact(running[0])); strings.Contains(text, "agentId:") {
		t.Fatalf("launch receipt leaked: %s", text)
	}
	done := notice("a1b2c3", "call-1", "completed", `Agent "整理材料" finished`, "三份材料已完成")
	for name, tail := range map[string][]record{
		"own turn":           {enqueued(done), delivered(done)},
		"absorbed mid-turn":  {enqueued(done), absorbed(done)},
		"attachment only":    {absorbed(done)},
		"user record only":   {delivered(done)},
		"not yet delivered":  {enqueued(done)},
		"without tool usage": {delivered(notice("a1b2c3", "", "completed", "finished", "三份材料已完成"))},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			rows := f.rows(append(agentLaunch(), tail...)...)
			if len(rows) != 1 {
				t.Fatalf("rows=%d", len(rows))
			}
			wantRow(t, rows[0], record{"kind": "subagent", "status": "completed", "title": "整理材料", "output": "三份材料已完成", "backgroundTask": nil})
		})
	}
}

func TestBackgroundAgentOutcomes(t *testing.T) {
	for name, test := range map[string]struct {
		text   string
		status string
		output string
	}{
		"failed":  {notice("a1b2c3", "call-1", "failed", "Agent failed: API Error", ""), "failed", "Agent failed: API Error"},
		"stopped": {notice("a1b2c3", "", "stopped", "didn't finish before the previous session ended", ""), "cancelled", "didn't finish before the previous session ended"},
		"waiting": {notice("a1b2c3", "call-1", "completed", `Agent "x" is waiting on its own background work`, "interim"), "inProgress", ""},
		"several tasks": {"<task-notification>\n<task-id>zzz</task-id>\n<task-id>a1b2c3</task-id>\n<status>stopped</status>\n<summary>2 agents</summary>\n</task-notification>",
			"cancelled", "2 agents"},
		"other task quoting the id": {notice("zzz", "", "completed", "see <task-id>a1b2c3</task-id>", ""), "inProgress", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			wantRow(t, f.rows(append(agentLaunch(), enqueued(test.text))...)[0], record{"status": test.status, "output": test.output})
		})
	}
}

func TestResumedAgentRunsAgainDespiteLateDelivery(t *testing.T) {
	f := newBackgroundFixture(t)
	first := notice("a1b2c3", "call-1", "completed", "finished", "初稿")
	events := append(agentLaunch(), enqueued(first),
		toolUse("call-2", "SendMessage", record{"to": "a1b2c3", "message": "再改一版"}),
		toolResult("call-2", "Resuming agent", record{"success": true, "message": "Resuming agent", "resumedAgentId": "a1b2c3"}),
		absorbed(first))
	rows := f.rows(events...)
	wantRow(t, rows[0], record{"kind": "subagent", "status": "inProgress"})
	// The second notification names the SendMessage call; the agent's own card
	// takes the result and the message row stays what it was.
	second := notice("a1b2c3", "call-2", "completed", "finished", "第二版")
	rows = f.rows(append(events, enqueued(second), delivered(second))...)
	wantRow(t, rows[0], record{"status": "completed", "output": "第二版"})
	wantRow(t, rows[1], record{"status": "completed", "backgroundTask": nil})
}

func TestBackgroundCommandLaunchVariants(t *testing.T) {
	output := "/private/tmp/claude-501/-work/session-bg/tasks/b1.output"
	for name, test := range map[string]struct {
		receipt  string
		response any
		task     any
	}{
		"timeout":           {"partial\nCommand did not complete within its 120s timeout and was moved to the background (ID: b1). Output is being written to: " + output + ". You", record{"backgroundTaskId": "b1"}, "b1"},
		"message arrived":   {"Command was moved to the background (ID: b1) so that a message", record{"backgroundTaskId": "b1", "backgroundOutputPath": output}, "b1"},
		"no output file":    {"Command running in background with ID: b1", record{"backgroundTaskId": "b1"}, nil},
		"unstructured":      {"Command running in background with ID: b1. Output is being written to: " + output + ".", nil, "b1"},
		"foreign file path": {"Command running in background with ID: b1", record{"backgroundTaskId": "b1", "backgroundOutputPath": "/etc/passwd"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			wantRow(t, f.rows(commandLaunch(test.receipt, test.response)...)[0],
				record{"backgroundTask": true, "status": "inProgress", "title": "运行门禁", "backgroundTaskId": test.task})
		})
	}
	// A command that prints a receipt launched nothing.
	quoted := "history.go: \nCommand running in background with ID: b1"
	for name, response := range map[string]any{"structured": record{"stdout": quoted}, "unstructured": nil} {
		t.Run("quoted receipt "+name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			wantRow(t, f.rows(commandLaunch(quoted, response)...)[0], record{"backgroundTask": nil, "status": "completed"})
		})
	}
}

func TestBackgroundCommandSettlesWithoutItsOwnTurn(t *testing.T) {
	launch := commandLaunch("Command running in background with ID: b1", record{"backgroundTaskId": "b1"})
	done := notice("b1", "call-1", "completed", "Background command completed (exit code 0)", "")
	killed := notice("b1", "call-1", "killed", "was stopped after reaching its background time limit", "")
	stop := []record{toolUse("call-2", "TaskStop", record{"task_id": "b1"}),
		toolResult("call-2", "stopped", record{"message": "Successfully stopped task: b1 (make check)", "task_id": "b1", "task_type": "local_bash"})}
	for name, test := range map[string]struct {
		events []record
		status string
	}{
		"absorbed":           {append(append([]record{}, launch...), enqueued(done), absorbed(done)), "completed"},
		"before the receipt": {append(append([]record{}, launch[:2]...), enqueued(done), launch[2], absorbed(done)), "completed"},
		"time limit":         {append(append([]record{}, launch...), enqueued(killed)), "cancelled"},
		"TaskStop":           {append(append([]record{}, launch...), stop...), "cancelled"},
		"progress notice":    {append(append([]record{}, launch...), enqueued(notice("b1", "", "", "appears to be waiting for input", ""))), "inProgress"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			wantRow(t, f.rows(test.events...)[0], record{"backgroundTask": true, "status": test.status})
		})
	}
}

func TestSnapshotListsUnfinishedBackgroundWork(t *testing.T) {
	f := newBackgroundFixture(t)
	read := func(records ...record) []acpview.BackgroundWork {
		t.Helper()
		f.write(f.path, records...)
		f.reader.Reset("session-bg")
		snapshot, err := f.reader.Load("session-bg")
		if err != nil || snapshot == nil {
			t.Fatalf("snapshot=%v err=%v", snapshot, err)
		}
		return snapshot.Background
	}
	launch := agentLaunch()
	if open := read(launch...); len(open) != 1 || !open[0].Until.IsZero() || time.Since(open[0].StartedAt) > time.Minute {
		t.Fatalf("running agent: %+v", open)
	}
	done := enqueued(notice("a1b2c3", "call-1", "completed", "finished", "好了"))
	if open := read(append(launch, done)...); len(open) != 0 {
		t.Fatalf("finished agent: %+v", open)
	}
	resumed := toolResult("call-2", "Resuming agent", record{"resumedAgentId": "a1b2c3"})
	if open := read(append(launch, done, toolUse("call-2", "SendMessage", record{}), resumed)...); len(open) != 1 {
		t.Fatalf("resumed agent: %+v", open)
	}
	launch[2]["timestamp"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	f.write(f.path, launch...)
	f.age(f.path, time.Hour)
	f.reader.Reset("session-bg")
	snapshot, err := f.reader.Load("session-bg")
	if err != nil || len(snapshot.Background) != 1 || time.Until(snapshot.Background[0].Until).Round(time.Minute) != time.Hour {
		t.Fatalf("silent agent: %+v err=%v", snapshot, err)
	}
	skill := record{"type": "system", "subtype": "local_command", "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"content": `<forked-skill-launch>{"agentId":"s1","skillName":"check"}</forked-skill-launch>`}
	if open := read(launch[0], skill); len(open) != 1 || !open[0].Until.IsZero() {
		t.Fatalf("background skill: %+v", open)
	}
}

// A Monitor wakes the model from inside the agent's process, so it counts as
// open work until it ends, is stopped, or reaches its own time limit.
func TestSnapshotListsArmedMonitors(t *testing.T) {
	f := newBackgroundFixture(t)
	arm := []record{{"type": "user", "cwd": "/work", "message": record{"role": "user", "content": "盯着日志"}}, toolUse("call-1", "Monitor", record{"command": "tail -f run.log"}),
		toolResult("call-1", "Monitor started (task m1)", record{"taskId": "m1", "timeoutMs": 900000, "persistent": false})}
	event := enqueued("<task-notification>\n<task-id>m1</task-id>\n<summary>Monitor event</summary>\n<event>50%</event>\n</task-notification>")
	ended := enqueued(notice("m1", "call-1", "completed", "Monitor stream ended", ""))
	stop := toolResult("call-2", "stopped", record{"task_id": "m1", "message": "Successfully stopped task: m1"})
	for name, test := range map[string]struct {
		records []record
		open    int
	}{
		"armed":                {arm, 1},
		"reported an event":    {append(arm[:3:3], event), 1},
		"ended":                {append(arm[:3:3], ended), 0},
		"ended before receipt": {[]record{arm[0], arm[1], ended, arm[2]}, 0},
		"stopped by the model": {append(arm[:3:3], toolUse("call-2", "TaskStop", record{"task_id": "m1"}), stop), 0},
	} {
		f.write(f.path, test.records...)
		f.reader.Reset("session-bg")
		snapshot, err := f.reader.Load("session-bg")
		if err != nil || snapshot == nil || len(snapshot.Background) != test.open {
			t.Fatalf("%s: snapshot=%+v err=%v", name, snapshot, err)
		}
		for _, work := range snapshot.Background {
			if work.Until.Sub(work.StartedAt) != 15*time.Minute {
				t.Fatalf("%s: %+v", name, work)
			}
		}
	}
}

func TestQuietMainTranscriptDoesNotDoubtAWorkingAgent(t *testing.T) {
	f := newBackgroundFixture(t)
	events := agentLaunch()
	events[2]["timestamp"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	events = append(events, record{"type": "assistant", "message": record{"role": "assistant", "content": []any{record{"type": "text", "text": "已在后台进行"}}}})
	child := agentTranscriptPath(f.path, "a1b2c3")
	f.write(child, toolUse("step", "Bash", record{"command": "make"}))
	f.write(f.path, events...)
	f.age(f.path, time.Hour)
	wantRow(t, f.load()[0], record{"status": "inProgress"})
	// More steps only prove it is alive; they do not refold the transcript.
	f.write(child, toolUse("step", "Bash", record{"command": "make"}), toolUse("next", "Bash", record{"command": "make test"}))
	if snapshot, err := f.reader.Load("session-bg"); snapshot != nil || err != nil {
		t.Fatalf("unchanged session was refolded: %v, %v", snapshot, err)
	}
	f.age(child, agentStaleAfter+time.Minute)
	f.reader.Reset("session-bg")
	wantRow(t, f.load()[0], record{"status": "outcome_unknown"})
	if snapshot, err := f.reader.Load("session-bg"); snapshot != nil || err != nil {
		t.Fatalf("doubtful task was refolded without news: %v, %v", snapshot, err)
	}
	f.age(child, 0)
	wantRow(t, f.load()[0], record{"status": "inProgress"})
}

func TestAgentLogReadsStepsIncrementally(t *testing.T) {
	f := newBackgroundFixture(t)
	f.rows(agentLaunch()...)
	missing, err := f.reader.TaskOutput("session-bg", "a1b2c3", "", -1)
	if err != nil || outputField(t, missing, "gone") != true {
		t.Fatalf("agent without a transcript yet: %v, %v", missing, err)
	}
	child := agentTranscriptPath(f.path, "a1b2c3")
	steps := []record{
		{"type": "fork-context-ref", "agentId": "a1b2c3"},
		toolUse("call-1", "Agent", record{"description": "整理材料", "prompt": "整理第一项"}),
		toolResult("call-1", "Fork started", nil),
		{"type": "assistant", "message": record{"content": []any{record{"type": "thinking", "thinking": "私下推理"}, record{"type": "text", "text": "先看目录"}}}},
		toolUse("step-1", "Bash", record{"command": "ls -la", "description": "列出目录"}),
		toolResult("step-1", "\x1b[31m1\x1b[0m\n2\n3\n4\n5\n6\n7\n8", nil),
	}
	f.write(child, steps...)
	first, err := f.reader.TaskOutput("session-bg", "a1b2c3", "", -1)
	if err != nil {
		t.Fatal(err)
	}
	text := outputField(t, first, "text").(string)
	for _, want := range []string{"先看目录\n", "▸ 列出目录\n  $ ls -la\n", "  └ 1\n    2\n", "… +2\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	for _, hidden := range []string{"整理材料", "Fork started", "私下推理", "\x1b", child} {
		if strings.Contains(text, hidden) {
			t.Fatalf("%q must not be shown:\n%s", hidden, text)
		}
	}
	// A record still being written waits for its newline.
	next := outputInt(t, first, "next")
	file, err := os.OpenFile(child, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	line := encodeRecords(t, []record{toolUse("step-2", "Read", record{"file_path": "/work/a.md"})})
	for index, part := range []string{line[:20], line[20:]} {
		if _, err := file.WriteString(part); err != nil {
			t.Fatal(err)
		}
		chunk, err := f.reader.TaskOutput("session-bg", "a1b2c3", "", next)
		if err != nil || outputInt(t, chunk, "offset") != next || outputField(t, chunk, "more") != false {
			t.Fatalf("chunk=%v err=%v", chunk, err)
		}
		if got := outputField(t, chunk, "text").(string); strings.Contains(got, "▸ Read") != (index == 1) {
			t.Fatalf("part %d text=%q", index, got)
		}
	}
	if _, err := f.reader.TaskOutput("other-session", "a1b2c3", "", -1); err == nil {
		t.Fatal("agent log must stay scoped to its session")
	}
}

func TestAgentLogTailSkipsOversizedRecordsAndRefusesLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-a1.jsonl")
	image := record{"type": "user", "message": record{"content": []any{record{"type": "tool_result", "tool_use_id": "x",
		"content": []any{record{"type": "image", "source": record{"data": strings.Repeat("A", 2*agentLogChunk)}}}}}}}
	content := encodeRecords(t, []record{toolUse("old", "Bash", record{"command": "echo old"}), toolUse("shot", "Bash", record{"command": "echo shot"}), image})
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	source := taskSource{path: path, agent: true}
	tail, err := readAgentLog(source, "a1", -1)
	if err != nil || !strings.Contains(outputField(t, tail, "text").(string), "echo shot") || outputInt(t, tail, "next") != int64(len(content)) {
		t.Fatalf("tail=%v err=%v", tail, err)
	}
	// Reading forward advances past a record larger than one chunk.
	offset, seen := int64(0), ""
	for reads := 0; offset < int64(len(content)); reads++ {
		chunk, err := readAgentLog(source, "a1", offset)
		if err != nil || reads > 5 {
			t.Fatalf("read %d: %v %v", reads, chunk, err)
		}
		seen, offset = seen+outputField(t, chunk, "text").(string), outputInt(t, chunk, "next")
	}
	if !strings.Contains(seen, "echo old") || !strings.Contains(seen, "echo shot") {
		t.Fatalf("forward text=%q", seen)
	}
	link := filepath.Join(filepath.Dir(path), "agent-link.jsonl")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if _, err := readAgentLog(taskSource{path: link, agent: true}, "link", -1); err == nil {
		t.Fatal("a linked transcript must be refused")
	}
}
