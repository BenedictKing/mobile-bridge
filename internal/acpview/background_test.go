package acpview

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func liveUpdate(t *testing.T, view *View, raw string) {
	t.Helper()
	value, err := jsoncompat.Unmarshal([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	view.OnUpdate(value.(*jsoncompat.Object))
}

const (
	liveAgentCall     = `{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"整理材料","kind":"think","status":"pending","rawInput":{"description":"整理材料","prompt":"整理第一项","subagent_type":"fork"},"_meta":{"claudeCode":{"toolName":"Agent"}}}`
	liveAgentReceipt  = `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"Async agent launched successfully."}}],"_meta":{"claudeCode":{"toolName":"Agent"}}}`
	liveAgentResponse = `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","_meta":{"claudeCode":{"toolName":"Agent","toolResponse":{"isAsync":true,"status":"async_launched","agentId":"a1"}}}}`
)

func liveRow(view *View) *jsoncompat.Object {
	list := messages(view.currentTurn())
	return obj(list.Items[len(list.Items)-1])
}

func TestLiveAsyncAgentIsNotCompletedByItsReceipt(t *testing.T) {
	for name, updates := range map[string][]string{
		"response last":  {liveAgentReceipt, liveAgentResponse},
		"response first": {liveAgentResponse, liveAgentReceipt},
	} {
		t.Run(name, func(t *testing.T) {
			view := NewView("s", nil, nil, func() float64 { return 0 })
			view.BeginTurn("并行整理")
			liveUpdate(t, view, liveAgentCall)
			for _, update := range updates {
				liveUpdate(t, view, update)
			}
			view.EndTurn("end_turn")
			row := liveRow(view)
			if row.MustGet("status") != "inProgress" || row.MustGet("kind") != "subagent" || row.MustGet("output") != "" || !view.BackgroundOpen() {
				t.Fatalf("row=%s", jsoncompat.EncodeCompact(row))
			}
			// The turn is over and the live view keeps owning it; the outcome
			// still reaches the row from the transcript.
			builder := NewNativeBuilder("s")
			builder.User("并行整理")
			builder.TypedTool("call-1", "整理材料", "think", nil)
			builder.BackgroundAgent("call-1", "completed", "三份材料已完成")
			builder.BackgroundTaskSource("call-1", "a1")
			snapshot := builder.Snapshot(false)
			if !view.SyncBackground(snapshot) || view.SyncBackground(snapshot) {
				t.Fatal("sync must report exactly the first change")
			}
			if row.MustGet("status") != "completed" || row.MustGet("output") != "三份材料已完成" || row.MustGet("backgroundTaskId") != "a1" || view.BackgroundOpen() {
				t.Fatalf("synced row=%s", jsoncompat.EncodeCompact(row))
			}
		})
	}
}

func TestLiveForegroundResultsStillComplete(t *testing.T) {
	view := NewView("s", nil, nil, func() float64 { return 0 })
	view.BeginTurn("整理")
	liveUpdate(t, view, liveAgentCall)
	liveUpdate(t, view, `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","_meta":{"claudeCode":{"toolName":"Agent","toolResponse":{"status":"completed","agentId":"a1"}}}}`)
	liveUpdate(t, view, `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"完成"}}],"_meta":{"claudeCode":{"toolName":"Agent"}}}`)
	if row := liveRow(view); row.MustGet("status") != "completed" || row.MustGet("output") != "完成" || view.BackgroundOpen() {
		t.Fatalf("row=%s", jsoncompat.EncodeCompact(row))
	}
}

func TestLiveBackgroundCommandShowsAsRunningTask(t *testing.T) {
	view := NewView("s", nil, nil, func() float64 { return 0 })
	view.BeginTurn("跑门禁")
	liveUpdate(t, view, `{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"make check","kind":"execute","status":"pending","rawInput":{"command":"make check"}}`)
	liveUpdate(t, view, `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","_meta":{"claudeCode":{"toolName":"Bash","toolResponse":{"stdout":"","backgroundTaskId":"b1"}}}}`)
	liveUpdate(t, view, `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","_meta":{"claudeCode":{"toolName":"Bash"}}}`)
	if row := liveRow(view); row.MustGet("status") != "inProgress" || row.MustGet("backgroundTask") != true || row.MustGet("title") != "make check" {
		t.Fatalf("row=%s", jsoncompat.EncodeCompact(row))
	}
}

func TestLiveWorkflowShowsItsDescriptionNotItsScript(t *testing.T) {
	const receipt = `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"Workflow launched in background. Task ID: w1"}}],"_meta":{"claudeCode":{"toolName":"Workflow"}}}`
	for name, response := range map[string]string{
		"full response": `{"status":"async_launched","taskId":"w1","taskType":"local_workflow","workflowName":"plan-designs","runId":"wf_1","summary":"起草方案"}`,
		"markers only":  `{"status":"async_launched","isAsync":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			view := NewView("s", nil, nil, func() float64 { return 0 })
			view.BeginTurn("出方案")
			liveUpdate(t, view, `{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Workflow","kind":"other","status":"pending","rawInput":{"script":"export const meta = {}"},"_meta":{"claudeCode":{"toolName":"Workflow"}}}`)
			liveUpdate(t, view, `{"sessionUpdate":"tool_call_update","toolCallId":"call-1","_meta":{"claudeCode":{"toolName":"Workflow","toolResponse":`+response+`}}}`)
			liveUpdate(t, view, receipt)
			row := liveRow(view)
			if row.MustGet("status") != "inProgress" || obj(row.MustGet("workflow")) == nil || row.MustGet("output") != "" || row.MustGet("text") == "export const meta = {}" {
				t.Fatalf("row=%s", jsoncompat.EncodeCompact(row))
			}

			snapshot := func(status string, done int) *NativeSnapshot {
				builder := NewNativeBuilder("s")
				builder.User("出方案")
				builder.TypedTool("call-1", "Workflow", "other", nil)
				card := jsoncompat.NewObject()
				card.Set("name", "plan-designs")
				card.Set("description", "起草方案")
				card.Set("done", jsoncompat.Num(done))
				builder.Workflow("call-1", status, "w1", card, "")
				return builder.Snapshot(false)
			}
			if !view.SyncBackground(snapshot("in_progress", 1)) || view.SyncBackground(snapshot("in_progress", 1)) {
				t.Fatal("an unchanged card read again is no change")
			}
			if row.MustGet("text") != "起草方案" || row.MustGet("backgroundTaskId") != "w1" || !view.BackgroundOpen() {
				t.Fatalf("synced row=%s", jsoncompat.EncodeCompact(row))
			}
			if !view.SyncBackground(snapshot("in_progress", 2)) || !view.SyncBackground(snapshot("completed", 2)) || view.BackgroundOpen() {
				t.Fatalf("finished row=%s", jsoncompat.EncodeCompact(row))
			}
		})
	}
}
