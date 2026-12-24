package acpview

import (
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func cardParams(title string, rawInput *jsoncompat.Object) *jsoncompat.Object {
	toolCall := jsoncompat.NewObject()
	toolCall.Set("title", title)
	toolCall.Set("rawInput", rawInput)
	params := jsoncompat.NewObject()
	params.Set("toolCall", toolCall)
	return params
}

func TestPermissionCardExtractsSubject(t *testing.T) {
	rawInput := jsoncompat.NewObject()
	rawInput.Set("command", "cargo test")
	title, command, question := PermissionCard(cardParams("Bash", rawInput))
	if title != "Bash" || command != "cargo test" || question {
		t.Fatalf("subject = %q %q %v", title, command, question)
	}

	// kimi bridges AskUserQuestion onto request_permission: a questions array
	// in rawInput flags the card even under a plain tool title.
	choice := jsoncompat.NewObject()
	choice.Set("question", "选 A 还是 B？")
	choice.Set("options", &jsoncompat.Array{Items: []any{optionLabel("A"), optionLabel("B")}})
	questionInput := jsoncompat.NewObject()
	questionInput.Set("questions", &jsoncompat.Array{Items: []any{choice}})
	_, _, question = PermissionCard(cardParams("Bash", questionInput))
	if !question {
		t.Fatal("questions rawInput should flag the card as a question")
	}

	if title, command, question = PermissionCard(jsoncompat.NewObject()); title != "权限请求" || command != "" || question {
		t.Fatalf("empty params subject = %q %q %v", title, command, question)
	}
	if title, command, question = PermissionCard(nil); title != "权限请求" || command != "" || question {
		t.Fatalf("nil params subject = %q %q %v", title, command, question)
	}
}

// 预算停靠（max_tokens / max_turns / max_turn_requests）的回答是截断的：
// 徽标必须落 interrupted，绝不能显示为已完成（audit：stopReason 映射偏宽）。
func TestEndTurnClassifiesBudgetStopsAsInterrupted(t *testing.T) {
	for _, reason := range []string{"max_tokens", "max_turns", "max_turn_requests"} {
		view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
		view.BeginTurn("跑完测试")
		view.EndTurn(reason)
		turn, _ := view.Snapshot().MustGet("turns").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
		if status, _ := turn.MustGet("status").(string); status != "interrupted" {
			t.Fatalf("stopReason=%s status=%q，应为 interrupted", reason, status)
		}
		if recorded, _ := turn.MustGet("stopReason").(string); recorded != reason {
			t.Fatalf("stopReason 应原样保留，got=%q", recorded)
		}
	}
	// 正常收尾保持原口径；拒绝与取消都不是成功完成。
	for reason, want := range map[string]string{"end_turn": "completed", "refusal": "interrupted", "cancelled": "interrupted"} {
		view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
		view.BeginTurn("跑完测试")
		view.EndTurn(reason)
		turn, _ := view.Snapshot().MustGet("turns").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
		if status, _ := turn.MustGet("status").(string); status != want {
			t.Fatalf("stopReason=%s status=%q，应为 %s", reason, status, want)
		}
	}
}

// CodeBuddy may send a terminal tool_call with a fresh event id and extra
// command metadata; it still folds into the unique pending row.
func TestTerminalToolCallFoldsIntoUniquePendingCall(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("检查文件")
	input := `{"command":"ls","description":"List files"}`
	pendingInput := `{"command":"ls\n\n trailing event metadata","description":"List files"}`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"event-start","title":"Bash","status":"in_progress","rawInput":`+pendingInput+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"event-result","title":"`+"`ls`"+` · completed","status":"completed","rawInput":`+input+`,"content":[{"type":"text","text":"files"}]}`))

	turn := view.Turns[0]
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 2 {
		t.Fatalf("user + folded tool rows = %d, want 2: %s", len(messages.Items), jsoncompat.EncodeCompact(turn))
	}
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("id") != "tool-3" || message.MustGet("status") != "completed" ||
		message.MustGet("output") != "files" || message.MustGet("title") != "List files" {
		t.Fatalf("terminal tool call did not update the pending row: %s", jsoncompat.EncodeCompact(message))
	}
}

// 子 Agent 正文是任务 prompt；终态 tool_call 用新事件 id 上报时仍按 prompt
// 折叠进唯一的在途行，不产生重复子 Agent。
func TestTerminalSubagentCallFoldsIntoUniquePendingCall(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("写剧本")
	input := `{"description":"写剧本","prompt":"第一行\n\n第二行","subagent_type":"general-purpose"}`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"event-start","title":"Agent","status":"in_progress","rawInput":`+input+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"event-result","title":"Agent","status":"completed","rawInput":`+input+`,"content":[{"type":"text","text":"已完成"}]}`))

	turn := view.Turns[0]
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 2 {
		t.Fatalf("user + folded subagent rows = %d, want 2: %s", len(messages.Items), jsoncompat.EncodeCompact(turn))
	}
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("status") != "completed" || message.MustGet("output") != "已完成" ||
		message.MustGet("text") != "第一行\n\n第二行" {
		t.Fatalf("终态子 Agent 调用应更新在途行: %s", jsoncompat.EncodeCompact(message))
	}
}

func TestToolCallUsesDescriptionAsTitleAndKeepsCommand(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("检查测试")
	input := `{"command":"head -20 tests/test_timeline.js","description":"查看现有测试文件结构"}`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Bash","status":"in_progress","rawInput":`+input+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","title":"Bash","status":"completed","rawInput":`+input+`}`))

	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("title") != "查看现有测试文件结构" {
		t.Fatalf("tool title = %q, want rawInput.description", message.MustGet("title"))
	}
	if message.MustGet("text") != "head -20 tests/test_timeline.js" {
		t.Fatalf("tool detail = %q, want rawInput.command", message.MustGet("text"))
	}
	if message.MustGet("status") != "completed" {
		t.Fatalf("tool status = %q, want completed", message.MustGet("status"))
	}
}

func TestToolCallWithoutDescriptionKeepsAgentTitle(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("检查文件")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Bash","rawInput":{"command":"ls","description":"  "}}`))

	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("title") != "Bash" {
		t.Fatalf("blank description must keep agent title, got %q", message.MustGet("title"))
	}
}

// claude-agent-acp 以合成工具调用「Compact conversation」上报上下文压缩：
// 它归一成压缩行，终态报告落在同一行，并带上边界给出的触发方式。
func TestCompactionToolCallBecomesCompactionRow(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("/compact")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"compact-1","title":"Compact conversation","kind":"think","status":"in_progress","_meta":{"claudeCode":{"toolName":"compact"}}}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("kind") != "contextCompaction" || message.MustGet("role") != "activity" ||
		message.MustGet("status") != "inProgress" || message.MustGet("title") != "contextCompaction" {
		t.Fatalf("压缩中: %s", jsoncompat.EncodeCompact(message))
	}
	if message.MustGet("compactionSource") != nil {
		t.Fatalf("开场报告不带触发方式: %s", jsoncompat.EncodeCompact(message))
	}

	// 成功：先报终态，压缩边界随后才补触发方式与 token 数。
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"compact-1","status":"completed","_meta":{"claudeCode":{"toolName":"compact"}}}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"compact-1","rawOutput":{"trigger":"manual","preTokens":234689,"durationMs":100641},"_meta":{"claudeCode":{"toolName":"compact"}}}`))
	view.EndTurn("end_turn")
	messages, _ = view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 2 {
		t.Fatalf("各次报告应更新同一行，got %d 行: %s", len(messages.Items), jsoncompat.EncodeCompact(view.Turns[0]))
	}
	message, _ = messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("status") != "completed" || message.MustGet("compactionSource") != "manual" ||
		message.MustGet("output") != "" {
		t.Fatalf("已完成: %s", jsoncompat.EncodeCompact(message))
	}
}

func TestCompactionToolCallFailureKeepsReasonOnRow(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("/compact")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"compact-1","title":"Compact conversation","kind":"think","status":"in_progress"}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"compact-1","status":"failed","content":[{"type":"text","text":"Compaction failed: prompt is too long"}],"rawOutput":{"error":"prompt is too long"}}`))
	message := compactionRowOf(t, view)
	if message.MustGet("status") != "failed" || message.MustGet("output") != "Compaction failed: prompt is too long" {
		t.Fatalf("失败原因应留在压缩行: %s", jsoncompat.EncodeCompact(message))
	}
}

// 开场状态可能缺席：首帧即终态时仍生成压缩行，不落到普通工具行。
func TestTerminalCompactionToolCallWithoutOpening(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("继续")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"compact-1","title":"Compact conversation","kind":"think","status":"completed","rawOutput":{"trigger":"auto","preTokens":470000,"postTokens":18000}}`))
	message := compactionRowOf(t, view)
	if message.MustGet("kind") != "contextCompaction" || message.MustGet("status") != "completed" ||
		message.MustGet("compactionSource") != "automatic" {
		t.Fatalf("终态首帧: %s", jsoncompat.EncodeCompact(message))
	}
}

// 压缩中被打断：合成工具调用不会收到终态，回合结束时记为已中断；
// 正常结束的回合不据此推断成功。
func TestCompactionRowSettlesWithUnsuccessfulTurn(t *testing.T) {
	for _, end := range []struct {
		name string
		run  func(*View)
	}{
		{"cancelled", func(view *View) { view.EndTurn("cancelled") }},
		{"failed", func(view *View) { view.FailTurn("connection closed") }},
	} {
		view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
		view.BeginTurn("/compact")
		view.OnUpdate(notification(t,
			`{"sessionUpdate":"tool_call","toolCallId":"compact-1","title":"Compact conversation","kind":"think","status":"in_progress"}`))
		end.run(view)
		if message := compactionRowOf(t, view); message.MustGet("status") != "interrupted" {
			t.Fatalf("%s: 压缩行 = %s，应为 interrupted", end.name, jsoncompat.EncodeCompact(message))
		}
	}

	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("/compact")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"compact-1","title":"Compact conversation","kind":"think","status":"in_progress"}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"compact-1","status":"completed"}`))
	view.BeginTurn("继续")
	view.EndTurn("cancelled")
	turns, _ := view.Snapshot().MustGet("turns").(*jsoncompat.Array)
	first, _ := turns.Items[0].(*jsoncompat.Object)
	messages, _ := first.MustGet("messages").(*jsoncompat.Array)
	if message, _ := messages.Items[1].(*jsoncompat.Object); message.MustGet("status") != "completed" {
		t.Fatalf("已报告完成的压缩不随后续回合改写: %s", jsoncompat.EncodeCompact(message))
	}
}

// 只有合成的压缩调用才归一；claude-agent-acp 转发的普通工具调用仍是工具行。
func TestRegularClaudeCodeToolCallStaysToolRow(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("检查文件")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Bash","kind":"execute","status":"in_progress","rawInput":{"command":"ls"},"_meta":{"claudeCode":{"toolName":"Bash"}}}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","text":"file"}],"_meta":{"claudeCode":{"toolName":"Bash"}}}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("kind") != "toolCall" || message.MustGet("title") != "Bash" ||
		message.MustGet("status") != "completed" || message.MustGet("compactionSource") != nil {
		t.Fatalf("普通工具行被改写: %s", jsoncompat.EncodeCompact(message))
	}
}

// compactionRowOf 返回当前回合里唯一的压缩行。
func compactionRowOf(t *testing.T, view *View) *jsoncompat.Object {
	t.Helper()
	turn := view.Turns[len(view.Turns)-1]
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	for _, item := range messages.Items {
		message, _ := item.(*jsoncompat.Object)
		if message != nil && message.MustGet("kind") == "contextCompaction" {
			return message
		}
	}
	t.Fatalf("当前回合没有压缩行: %s", jsoncompat.EncodeCompact(turn))
	return nil
}

func TestTerminalToolCallDoesNotMergeAmbiguousParallelCalls(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("并行检查")
	input := `{"command":"ls","description":"List files"}`
	for _, id := range []string{"start-1", "start-2"} {
		view.OnUpdate(notification(t,
			`{"sessionUpdate":"tool_call","toolCallId":"`+id+`","title":"Bash","status":"in_progress","rawInput":`+input+`}`))
	}
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"result","title":"`+"`ls`"+` · completed","status":"completed","rawInput":`+input+`}`))

	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 4 {
		t.Fatalf("ambiguous terminal call must stay separate; rows = %d, want 4", len(messages.Items))
	}
}

// kimi injects <system-reminder> prompts and replays them as
// user_message_chunk; stripped to empty they must not leave blank user
// bubbles, but they still close a trailing agent turn.
func TestUserReminderChunkLeavesNoBlankRow(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("第一轮")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"agent_message_chunk","messageId":"m-1","content":{"type":"text","text":"回答"}}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"<system-reminder>内部提醒</system-reminder>"}}`))
	snapshot := view.Snapshot()
	turns, _ := snapshot.MustGet("turns").(*jsoncompat.Array)
	if len(turns.Items) != 1 {
		t.Fatalf("reminder chunk must not open a new turn: %d turns", len(turns.Items))
	}
	turn, _ := turns.Items[0].(*jsoncompat.Object)
	if status, _ := turn.MustGet("status").(string); status != "completed" {
		t.Fatalf("reminder chunk must close the agent turn, status=%q", status)
	}
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	for _, item := range messages.Items {
		message, _ := item.(*jsoncompat.Object)
		if text, _ := message.MustGet("text").(string); text == "" {
			t.Fatalf("blank row survived: %+v", message)
		}
	}

	// The real user message after the reminder still lands in a fresh turn.
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"继续处理"}}`))
	snapshot = view.Snapshot()
	turns, _ = snapshot.MustGet("turns").(*jsoncompat.Array)
	if len(turns.Items) != 2 {
		t.Fatalf("real user chunk should open a new turn: %d turns", len(turns.Items))
	}
	turn, _ = turns.Items[1].(*jsoncompat.Object)
	messages, _ = turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 1 {
		t.Fatalf("new turn should hold exactly the user row: %d", len(messages.Items))
	}
	message, _ := messages.Items[0].(*jsoncompat.Object)
	if text, _ := message.MustGet("text").(string); text != "继续处理" {
		t.Fatalf("user text = %q", text)
	}
}

func TestToolCallPreservesStructuredExecuteKind(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("运行测试")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-execute","title":"Bash","kind":"execute","status":"in_progress","rawInput":{"command":"go test ./..."}}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("toolKind") != "execute" {
		t.Fatalf("execute 工具类型应进入时间线投影: %s", jsoncompat.EncodeCompact(message))
	}
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-execute","kind":"execute","status":"completed"}`))
	if message.MustGet("toolKind") != "execute" || message.MustGet("status") != "completed" {
		t.Fatalf("更新后工具类型与状态应保留: %s", jsoncompat.EncodeCompact(message))
	}
}

func TestSubagentTextIsPromptRatherThanRawInputJSON(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("写剧本")
	input := `{"description":"写剧本","prompt":"第一行\n第二行","subagent_type":"general-purpose"}`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Agent","status":"in_progress","rawInput":`+input+`}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("text") != "第一行\n第二行" {
		t.Fatalf("子 Agent 正文应为任务 prompt 而非入参 JSON: %s", jsoncompat.EncodeCompact(message))
	}
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","rawInput":`+input+`,"content":"启动回执"}`))
	if message.MustGet("text") != "第一行\n第二行" || message.MustGet("output") != "启动回执" {
		t.Fatalf("更新后正文仍应为 prompt，结果为工具输出: %s", jsoncompat.EncodeCompact(message))
	}
}

func TestOnlySubagentDispatchesAreClassifiedAsSubagents(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"bash with description", `{"command":"ls","description":"List files"}`, "toolCall"},
		{"webfetch prompt", `{"url":"https://example.com","prompt":"summarize"}`, "toolCall"},
		{"agent without type", `{"description":"Find routes","prompt":"search the repo"}`, "subagent"},
		{"agent with type", `{"description":"Find routes","prompt":"search","subagent_type":"Explore"}`, "subagent"},
		{"agent id", `{"agentId":"sa-1"}`, "subagent"},
	}
	for _, tc := range cases {
		view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
		view.BeginTurn("检查")
		view.OnUpdate(notification(t,
			`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"Tool","status":"in_progress","rawInput":`+tc.input+`}`))
		view.OnUpdate(notification(t,
			`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","rawInput":`+tc.input+`}`))
		messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
		message, _ := messages.Items[1].(*jsoncompat.Object)
		if message.MustGet("kind") != tc.want {
			t.Errorf("%s: kind = %v, want %s", tc.name, message.MustGet("kind"), tc.want)
		}
	}
}

// 适配器把子 Agent 的提示词同时放进 rawInput 与 content。content 只是回显：
// 再当作输出拼进正文，进行中的行会把整段提示词显示两遍；真正的结果仍要保留。
func TestSubagentPromptEchoIsNotOutput(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("派发")
	input := `{"description":"纠正口径","prompt":"第一行\n第二行","subagent_type":"general-purpose","run_in_background":true}`
	echo := `[{"type":"content","content":{"type":"text","text":"第一行\n第二行"}}]`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-1","title":"纠正口径","kind":"think","status":"pending","rawInput":`+input+`,"content":`+echo+`}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	message, _ := messages.Items[1].(*jsoncompat.Object)
	if message.MustGet("kind") != "subagent" || message.MustGet("text") != "第一行\n第二行" || message.MustGet("output") != "" {
		t.Fatalf("提示词回显不应成为输出: %s", jsoncompat.EncodeCompact(message))
	}
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"in_progress","content":`+echo+`}`))
	if message.MustGet("output") != "" {
		t.Fatalf("进行中的更新再次回显提示词，也不应成为输出: %s", jsoncompat.EncodeCompact(message))
	}
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"已修正"}}]}`))
	if message.MustGet("output") != "已修正" || message.MustGet("status") != "completed" {
		t.Fatalf("子 Agent 的结果应作为输出保留: %s", jsoncompat.EncodeCompact(message))
	}
}

// 子 Agent 自己的工具调用与正文（parentToolUseId 指向派发它的调用）不进父会话
// 的回合；父会话自己的更新照常处理。
func TestChildAgentUpdatesStayOutOfParentTurn(t *testing.T) {
	view := NewView("sess-1", "标题", "/work", func() float64 { return 0 })
	view.BeginTurn("派发")
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-agent","title":"补齐网关","status":"pending","rawInput":{"description":"补齐网关","prompt":"做 A3","subagent_type":"general-purpose"}}`))
	child := `"_meta":{"claudeCode":{"toolName":"Skill","parentToolUseId":"call-agent"}}`
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call","toolCallId":"call-skill","title":"Load skill: claude-api","status":"pending","rawInput":{"skill":"claude-api"},`+child+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"tool_call_update","toolCallId":"call-skill","status":"completed",`+child+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"agent_message_chunk","messageId":"child-1","content":{"type":"text","text":"子 Agent 的话"},`+child+`}`))
	view.OnUpdate(notification(t,
		`{"sessionUpdate":"agent_message_chunk","messageId":"root-1","content":{"type":"text","text":"父会话的话"},"_meta":{"claudeCode":{"parentToolUseId":null}}}`))
	messages, _ := view.Turns[0].MustGet("messages").(*jsoncompat.Array)
	encoded := string(jsoncompat.EncodeCompact(messages))
	if len(messages.Items) != 3 {
		t.Fatalf("父回合应只有用户消息、子 Agent 派发与父会话正文: %s", encoded)
	}
	for _, leaked := range []string{"Load skill", "子 Agent 的话"} {
		if strings.Contains(encoded, leaked) {
			t.Fatalf("子 Agent 的更新不应进入父回合（%s）: %s", leaked, encoded)
		}
	}
	if !strings.Contains(encoded, "父会话的话") {
		t.Fatalf("父会话自己的正文应保留: %s", encoded)
	}
}
