package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const (
	testRun    = "wf_1a2b-3c"
	testScript = `export const meta = {
  name: 'plan-designs', // the run's name
  description: 'Draft and check the plans',
  phases: [
    { title: 'Design', detail: 'One agent per plan' },
    { title: "Verify" },
  ],
}
await phase('Design')
`
)

func workflowReceipt(task string) string {
	return "Workflow launched in background. Task ID: " + task + "\nSummary: Draft and check the plans\n" +
		"Transcript dir: /private/elsewhere\nScript file: /private/elsewhere.js\nRun ID: " + testRun + "\n\nYou will be notified."
}

func workflowResponse(task string) record {
	return record{"status": "async_launched", "taskId": task, "taskType": "local_workflow", "workflowName": "plan-designs",
		"runId": testRun, "summary": "Draft and check the plans", "transcriptDir": "/private/elsewhere", "scriptPath": "/private/elsewhere.js"}
}

func workflowLaunch(call, task string) []record {
	return []record{
		{"type": "user", "cwd": "/work", "message": record{"role": "user", "content": "出两份方案"}},
		toolUse(call, "Workflow", record{"script": testScript}),
		toolResult(call, workflowReceipt(task), workflowResponse(task)),
	}
}

func (f *backgroundFixture) runFile(name string) string {
	return filepath.Join(strings.TrimSuffix(f.path, ".jsonl"), "subagents", "workflows", testRun, name)
}

func (f *backgroundFixture) summaryFile() string {
	return filepath.Join(strings.TrimSuffix(f.path, ".jsonl"), "workflows", testRun+".json")
}

// startAgent writes what Claude Code keeps for a running agent: an opening
// record with the time of the person's message, the task, and one step.
func (f *backgroundFixture) startAgent(id, label string) {
	f.t.Helper()
	f.write(f.runFile("agent-"+id+".meta.json"), record{"agentType": "Explore", "description": label, "workflowPhase": "Design", "model": "claude-opus-5-6"})
	f.write(f.runFile("agent-"+id+".jsonl"),
		record{"type": "user", "timestamp": "2020-01-01T00:00:00Z", "message": record{"role": "user", "content": "[Workflow harness — user request] The person asked:\n  出两份方案"}},
		record{"type": "user", "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": record{"role": "user", "content": "[Workflow harness — computed task] Do this:\n  起草第" + label + "\n    - 缩进保留"}},
		agentStep(100, record{"type": "tool_use", "id": "t1", "name": "Read", "input": record{"file_path": "/work/a.md"}}))
}

func agentStep(tokens int, block record) record {
	return record{"type": "assistant", "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": record{"role": "assistant", "model": "routed-model",
		"usage": record{"input_tokens": tokens, "output_tokens": 5}, "content": []any{block}}}
}

func (f *backgroundFixture) append(path string, records ...record) {
	f.t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(encodeRecords(f.t, records)); err != nil {
		f.t.Fatal(err)
	}
}

func journalStart(id, label string) record {
	return record{"type": "started", "key": "k-" + id, "agentId": id, "label": label, "phase": "Design"}
}

func card(t *testing.T, row *jsoncompat.Object) *jsoncompat.Object {
	t.Helper()
	value, _ := row.MustGet("workflow").(*jsoncompat.Object)
	if value == nil {
		t.Fatalf("no workflow card in %s", jsoncompat.EncodeCompact(row))
	}
	return value
}

func (f *backgroundFixture) progress(task string) *jsoncompat.Object {
	f.t.Helper()
	result, err := f.reader.TaskOutput("session-bg", task, "", -1)
	if err != nil {
		f.t.Fatal(err)
	}
	return result.MustGet("workflow").(*jsoncompat.Object)
}

func items(t *testing.T, value *jsoncompat.Object, key string) []*jsoncompat.Object {
	t.Helper()
	list := []*jsoncompat.Object{}
	for _, item := range value.MustGet(key).(*jsoncompat.Array).Items {
		list = append(list, item.(*jsoncompat.Object))
	}
	return list
}

func TestWorkflowRunIsFollowedFromLaunchToEnd(t *testing.T) {
	for name, structured := range map[string]bool{"structured": true, "text receipt": false} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			script := filepath.Join(strings.TrimSuffix(f.path, ".jsonl"), "workflows", "scripts", "plan-designs-"+testRun+".js")
			if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(script, []byte(testScript), 0o600); err != nil {
				t.Fatal(err)
			}
			launch := workflowLaunch("call-1", "w1")
			if !structured {
				delete(launch[2], "toolUseResult")
			}
			row := f.rows(launch...)[0]
			wantRow(t, row, record{"status": "inProgress", "title": "Workflow", "text": "Draft and check the plans", "output": "", "backgroundTaskId": "w1"})
			if projected := string(jsoncompat.EncodeCompact(row)); strings.Contains(projected, "/private/") || strings.Contains(projected, "export const") {
				t.Fatalf("receipt or script shown: %s", projected)
			}
			if got := card(t, row).MustGet("name"); got != "plan-designs" {
				t.Fatalf("name=%v", got)
			}

			// Agents starting and ending refresh the row without a new record in
			// the main transcript.
			f.startAgent("a1", "一份")
			f.startAgent("a2", "二份")
			f.write(f.runFile("journal.jsonl"), record{"type": "launched"}, journalStart("a1", "一份"), journalStart("a2", "二份"),
				record{"type": "result", "key": "k-a1", "agentId": "a1", "result": record{"ok": true}})
			run := card(t, f.load()[0])
			if jsoncompat.PyStr(run.MustGet("agents")) != "2" || jsoncompat.PyStr(run.MustGet("done")) != "1" {
				t.Fatalf("card=%s", jsoncompat.EncodeCompact(run))
			}

			progress := f.progress("w1")
			phases, agents := items(t, progress, "phases"), items(t, progress, "agents")
			if progress.MustGet("status") != "running" || len(phases) != 2 || phases[1].MustGet("title") != "Verify" || len(agents) != 2 {
				t.Fatalf("progress=%s", jsoncompat.EncodeCompact(progress))
			}
			wantRow(t, agents[0], record{"id": "a1", "label": "一份", "phase": "Design", "type": "Explore", "model": "claude-opus-5-6", "state": "done", "lastTool": ""})
			if agents[1].MustGet("state") != "running" || !strings.Contains(agents[1].MustGet("lastTool").(string), "a.md") {
				t.Fatalf("running agent=%s", jsoncompat.EncodeCompact(agents[1]))
			}
			if started := outputInt(t, agents[1], "startedAt"); time.Since(time.UnixMilli(started)) > time.Minute {
				t.Fatalf("start taken from the relayed request: %v", time.UnixMilli(started))
			}
			if outputInt(t, progress, "tokens") != 210 || outputInt(t, progress, "toolCalls") != 2 {
				t.Fatalf("totals=%s", jsoncompat.EncodeCompact(progress))
			}
			// A second read only adds what is new.
			f.append(f.runFile("agent-a2.jsonl"), agentStep(300, record{"type": "tool_use", "id": "t2", "name": "Bash", "input": record{"command": "go test"}}))
			agents = items(t, f.progress("w1"), "agents")
			if outputInt(t, agents[1], "tokens") != 305 || outputInt(t, agents[1], "toolCalls") != 2 || outputInt(t, agents[0], "toolCalls") != 1 {
				t.Fatalf("second read=%s", jsoncompat.EncodeCompact(agents[1]))
			}

			f.write(f.summaryFile(), record{"runId": testRun, "taskId": "w1", "status": "completed", "durationMs": 65000, "totalTokens": 400, "totalToolCalls": 3,
				"phases": []any{record{"title": "Design"}, record{"title": "Verify"}},
				"workflowProgress": []any{record{"type": "workflow_phase", "title": "Design"},
					record{"type": "workflow_agent", "label": "一份", "phaseTitle": "Design", "agentId": "a1", "model": "claude-opus-5-6", "state": "done", "tokens": 100, "durationMs": 5000}}})
			row = f.load()[0]
			wantRow(t, row, record{"status": "completed", "output": ""})
			if got := outputInt(t, card(t, row), "durationMs"); got != 65000 {
				t.Fatalf("duration=%d", got)
			}
			progress = f.progress("w1")
			if progress.MustGet("status") != "completed" || outputInt(t, progress, "tokens") != 400 || len(f.reader.workflows) != 0 {
				t.Fatalf("end record=%s", jsoncompat.EncodeCompact(progress))
			}
		})
	}
}

// A new Claude Code process declares runs stopped that it did not start. The
// run's own files tell whether that is so.
func TestWorkflowLostNoticeYieldsToActivity(t *testing.T) {
	f := newBackgroundFixture(t)
	f.startAgent("a1", "一份")
	f.write(f.runFile("journal.jsonl"), journalStart("a1", "一份"))
	for _, name := range []string{"agent-a1.jsonl", "agent-a1.meta.json", "journal.jsonl"} {
		f.age(f.runFile(name), time.Minute)
	}
	lost := enqueued(notice("w1", "call-1", "stopped", "Workflow didn't finish before the previous session ended", ""))
	lost["timestamp"] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	records := append(workflowLaunch("call-1", "w1"), lost)
	row := f.rows(records...)[0]
	wantRow(t, row, record{"status": "cancelled", "output": workflowLostText})
	if state := items(t, f.progress("w1"), "agents")[0].MustGet("state"); state != "stopped" {
		t.Fatalf("agent of a stopped run is %v", state)
	}
	f.append(f.runFile("agent-a1.jsonl"), agentStep(200, record{"type": "text", "text": "继续"}))
	row = f.load()[0]
	wantRow(t, row, record{"status": "inProgress", "output": ""})
	snapshot, _, err := projectHistory(f.path, false, "", forkedSkillWatches{}, nil)
	if err != nil || len(snapshot.Background) != 1 {
		t.Fatalf("a run still going must keep its process: %+v err=%v", snapshot, err)
	}
	if f.progress("w1").MustGet("status") != "running" {
		t.Fatal("progress still says stopped")
	}
}

func TestWorkflowOutcomes(t *testing.T) {
	stop := toolResult("call-2", "stopped", record{"task_id": "w1", "message": "Successfully stopped task: w1"})
	for name, test := range map[string]struct {
		end            record
		status, output string
	}{
		"completed": {enqueued(notice("w1", "call-1", "completed", "Workflow finished", `{"plans":[]}`)), "completed", ""},
		"failed":    {enqueued(notice("w1", "call-1", "failed", "Workflow failed: boom", "")), "failed", "Workflow failed: boom"},
		"stopped":   {stop, "cancelled", backgroundStoppedNote},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBackgroundFixture(t)
			wantRow(t, f.rows(append(workflowLaunch("call-1", "w1"), test.end)...)[0], record{"status": test.status, "output": test.output})
			// The notice can be logged before the receipt.
			if name != "stopped" {
				launch := workflowLaunch("call-1", "w1")
				wantRow(t, f.rows(launch[0], launch[1], test.end, launch[2])[0], record{"status": test.status, "output": test.output})
			}
		})
	}
}

// A resumed run keeps its id and files: only the later call follows them.
func TestResumedWorkflowMovesToTheLaterCall(t *testing.T) {
	f := newBackgroundFixture(t)
	f.startAgent("a1", "一份")
	f.write(f.runFile("journal.jsonl"), journalStart("a1", "一份"))
	second := workflowLaunch("call-2", "w2")
	records := append(workflowLaunch("call-1", "w1"), second[1], second[2],
		enqueued(notice("w1", "call-1", "stopped", "Workflow didn't finish before the previous session ended", "")))
	rows := f.rows(records...)
	wantRow(t, rows[0], record{"status": "cancelled", "output": workflowResumedText, "backgroundTaskId": ""})
	wantRow(t, rows[1], record{"status": "inProgress", "backgroundTaskId": "w2"})
	if _, err := f.reader.TaskOutput("session-bg", "w1", "", -1); !errors.Is(err, ErrTaskOutputUnknown) {
		t.Fatalf("the earlier call must not claim the files: %v", err)
	}
	f.write(f.summaryFile(), record{"taskId": "w1", "status": "killed"})
	if row := f.load()[1]; row.MustGet("status") != "inProgress" {
		t.Fatalf("another task's end record settled the run: %s", jsoncompat.EncodeCompact(row))
	}
}

func TestWorkflowAgentLogCarriesTaskAndResult(t *testing.T) {
	f := newBackgroundFixture(t)
	f.startAgent("a1", "一份")
	f.write(f.runFile("journal.jsonl"), journalStart("a1", "一份"), record{"type": "result", "agentId": "a1", "result": record{"plan": "好"}})
	f.rows(workflowLaunch("call-1", "w1")...)
	log, err := f.reader.TaskOutput("session-bg", "w1", "a1", -1)
	if err != nil {
		t.Fatal(err)
	}
	if prompt := log.MustGet("prompt"); prompt != "起草第一份\n  - 缩进保留" {
		t.Fatalf("prompt=%q", prompt)
	}
	if result := log.MustGet("result"); result != "{\n  \"plan\": \"好\"\n}" {
		t.Fatalf("result=%q", result)
	}
	if text, _ := log.MustGet("text").(string); !strings.Contains(text, "a.md") {
		t.Fatalf("steps=%q", text)
	}
	next, err := f.reader.TaskOutput("session-bg", "w1", "a1", outputInt(t, log, "next"))
	if err != nil || next.MustGet("prompt") != nil {
		t.Fatalf("follow-up read=%v err=%v", next, err)
	}
	if missing, err := f.reader.TaskOutput("session-bg", "w1", "a9", -1); err != nil || missing.MustGet("gone") != true {
		t.Fatalf("an agent without a transcript has nothing to show: %v err=%v", missing, err)
	}
	for _, id := range []string{"../journal", "a1.meta"} {
		if _, err := f.reader.TaskOutput("session-bg", "w1", id, -1); err == nil {
			t.Fatalf("agent %q was served", id)
		}
	}
}

func TestMonitorReceiptIsNoWorkflow(t *testing.T) {
	if run := launchedWorkflow("/s.jsonl", jsoncompat.NewObject(), "Workflow launched", time.Now()); run != nil {
		t.Fatalf("run=%+v", run)
	}
	forged := "$ cat log\n" + workflowReceipt("w1")
	if run := launchedWorkflow("/s.jsonl", nil, forged, time.Now()); run != nil {
		t.Fatalf("quoted receipt taken for a launch: %+v", run)
	}
}

func TestScriptPhases(t *testing.T) {
	titles := func(script string) string {
		names := []string{}
		for _, phase := range scriptPhases(script) {
			names = append(names, phase.Title)
		}
		return strings.Join(names, "|")
	}
	for name, test := range map[string]struct{ script, want string }{
		"literal":       {testScript, "Design|Verify"},
		"json keys":     {`export const meta = {"phases":[{"title":"甲\u4e59"}], "n": 3, "on": true}`, "甲乙"},
		"no phases":     {`export const meta = {name: 'x'}`, ""},
		"computed":      {`export const meta = {phases: build()}`, ""},
		"no meta":       {`const phases = [{title: 'x'}]`, ""},
		"cut off":       {`export const meta = {phases: [{title: 'x'`, ""},
		"block comment": {"export const meta = { /* phases: [] */ phases: [{ title: `A` }] }", "A"},
	} {
		if got := titles(test.script); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

// The agent stores a file as a link and an image without a name. Both show as
// attachments under the names the person knows them by.
func TestUserAttachmentsKeepTheirNames(t *testing.T) {
	f := newBackgroundFixture(t)
	note := "<attached_files>\n- image 1: \"截屏.png\" at /up/截屏.png\n- file: \"说明 1.md\" at /up/说明 1.md\n</attached_files>"
	image := record{"type": "image", "source": record{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}
	link := record{"type": "text", "text": "[@%E8%AF%B4%E6%98%8E%201.md](file:///up/%E8%AF%B4%E6%98%8E%201.md)"}
	text := func(value string) record { return record{"type": "text", "text": value} }
	prompt := []any{text("看看这些"), text(note), image, link}
	f.write(f.path,
		record{"type": "user", "cwd": "/work", "message": record{"role": "user", "content": prompt}},
		record{"type": "assistant", "message": record{"role": "assistant", "content": []any{text("好")}}},
		record{"type": "attachment", "attachment": record{"type": "queued_command", "commandMode": "prompt", "origin": record{"kind": "human"}, "prompt": []any{text("再看"), link}}},
		record{"type": "user", "message": record{"role": "user", "content": []any{text("见 [@a](file:///up/a) 一行")}}})
	reader := NewTranscriptReader(filepath.Dir(filepath.Dir(f.path)), t.TempDir())
	snapshot, err := reader.Load("session-bg")
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	type shown struct{ text, files string }
	got := []shown{}
	for _, turn := range snapshot.Turns {
		for _, message := range items(t, turn, "messages") {
			if message.MustGet("role") != "user" {
				continue
			}
			names := []string{}
			if list, _ := message.MustGet("attachments").(*jsoncompat.Array); list != nil {
				for _, item := range list.Items {
					file := item.(*jsoncompat.Object)
					names = append(names, file.MustGet("type").(string)+":"+file.MustGet("name").(string))
				}
			}
			got = append(got, shown{message.MustGet("text").(string), strings.Join(names, "|")})
		}
	}
	want := []shown{{"看看这些", "localImage:截屏.png|file:说明 1.md"}, {"再看", "file:说明 1.md"}, {"见 [@a](file:///up/a) 一行", ""}}
	if len(got) != len(want) {
		t.Fatalf("messages=%+v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("message %d: %+v, want %+v", index, got[index], want[index])
		}
	}
	if snapshot.Title != "看看这些" {
		t.Errorf("title=%q", snapshot.Title)
	}
	if text, files := userContent("plain"); text != "plain" || files != nil {
		t.Errorf("string content: %q %v", text, files)
	}
}
