package acpview

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
)

func nativeTestTurn(id, status, text string) *jsoncompat.Object {
	turn := jsoncompat.NewObject()
	turn.Set("id", id)
	turn.Set("status", status)
	message := jsoncompat.NewObject()
	message.Set("id", "u-"+id)
	message.Set("kind", "userMessage")
	message.Set("role", "user")
	message.Set("text", text)
	turn.Set("messages", &jsoncompat.Array{Items: []any{message}})
	turn.Set("actionable", false)
	return turn
}

func TestNativeSnapshotLastTurnInProgress(t *testing.T) {
	active := nativeTestTurn("a", "inProgress", "")
	done := nativeTestTurn("b", "completed", "")
	malformed := jsoncompat.NewObject()
	malformed.Set("status", true)
	for _, tc := range []struct {
		name     string
		snapshot *NativeSnapshot
		want     bool
	}{
		{"absent", nil, false},
		{"empty", &NativeSnapshot{}, false},
		{"missing tip", &NativeSnapshot{Turns: []*jsoncompat.Object{active, nil}}, false},
		{"missing status", &NativeSnapshot{Turns: []*jsoncompat.Object{jsoncompat.NewObject()}}, false},
		{"invalid status", &NativeSnapshot{Turns: []*jsoncompat.Object{malformed}}, false},
		{"settled tip", &NativeSnapshot{Turns: []*jsoncompat.Object{active, done}}, false},
		{"active tip", &NativeSnapshot{Turns: []*jsoncompat.Object{done, active}}, true},
	} {
		if got := tc.snapshot.LastTurnInProgress(); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestApplyNativeReplacesTurnsAndTitle(t *testing.T) {
	view := NewView("sess-1", nil, "/w", func() float64 { return 0 })
	view.BeginTurn("旧问题")
	if view.Status != "active" {
		t.Fatalf("begin status = %q", view.Status)
	}
	snapshot := &NativeSnapshot{Title: "真实标题", Turns: []*jsoncompat.Object{
		nativeTestTurn("t1", "completed", "第一问"),
		nativeTestTurn("t2", "inProgress", "第二问"),
	}}
	if !view.ApplyNative(snapshot) {
		t.Fatal("apply returned false")
	}
	if view.Title != "真实标题" {
		t.Fatalf("title = %v", view.Title)
	}
	if len(view.Turns) != 2 {
		t.Fatalf("turns = %d", len(view.Turns))
	}
	if view.Status != "active" {
		t.Fatalf("in-progress tip status = %q, want active", view.Status)
	}
	snapshot.Turns[1] = nativeTestTurn("t2", "completed", "第二问")
	if !view.ApplyNative(snapshot) || view.Status != "idle" {
		t.Fatalf("settled tip status = %q, want idle", view.Status)
	}
	if tip := view.TipTurn(); tip == nil || tip.MustGet("id") != "t2" {
		t.Fatalf("tip = %v", tip)
	}
}

func TestApplyNativeEmptyIsNoop(t *testing.T) {
	view := NewView("sess-1", nil, "/w", func() float64 { return 0 })
	view.BeginTurn("保留")
	if view.ApplyNative(&NativeSnapshot{Title: "别的"}) {
		t.Fatal("empty snapshot applied")
	}
	if view.Title != nil || view.Status != "active" {
		t.Fatalf("view mutated: title=%v status=%q", view.Title, view.Status)
	}
}

func TestSnapshotFallsBackToFirstUserMessage(t *testing.T) {
	view := NewView("sess-1", nil, "/w", func() float64 { return 0 })
	view.BeginTurn("<system-reminder>内部</system-reminder>\n  第一条  用户消息")
	if got := view.Snapshot().MustGet("title"); got != "第一条 用户消息" {
		t.Fatalf("fallback title = %v", got)
	}
	view.Title = "官方标题"
	view.BeginTurn("后续消息")
	if got := view.Snapshot().MustGet("title"); got != "官方标题" {
		t.Fatalf("official title was replaced: %v", got)
	}
}

func TestSessionInfoUpdateChangesTitle(t *testing.T) {
	view := NewView("sess-1", "旧标题", "/w", func() float64 { return 0 })
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "session_info_update")
	update.Set("title", "自动标题")
	view.OnUpdate(update)
	if view.Snapshot().MustGet("title") != "自动标题" {
		t.Fatalf("title = %v", view.Snapshot().MustGet("title"))
	}
	metadataOnly := jsoncompat.NewObject()
	metadataOnly.Set("sessionUpdate", "session_info_update")
	metadataOnly.Set("updatedAt", "2026-10-26T00:00:00Z")
	view.OnUpdate(metadataOnly)
	if view.Snapshot().MustGet("title") != "自动标题" {
		t.Fatal("metadata-only update changed the title")
	}
	update.Set("title", nil)
	view.OnUpdate(update)
	if view.Title != nil || view.Snapshot().MustGet("title") != "未命名聊天" {
		t.Fatalf("cleared title = %v", view.Snapshot().MustGet("title"))
	}
}

func TestUsageUpdate(t *testing.T) {
	view := NewView("sess-1", nil, "/w", func() float64 { return 0 })
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "usage_update")
	update.Set("used", jsoncompat.Num(12000))
	update.Set("size", jsoncompat.Num(960000))
	view.OnUpdate(update)
	update.Set("used", jsoncompat.Num(13000))
	view.OnUpdate(update)
	usage := view.Snapshot().MustGet("usage").(*jsoncompat.Object)
	if usage.MustGet("used").(json.Number).String() != "13000" || usage.MustGet("size").(json.Number).String() != "960000" {
		t.Fatalf("usage = %v", usage)
	}
}

func TestPlanUpdateAndRemoval(t *testing.T) {
	view := NewView("sess-1", nil, "/w", func() float64 { return 0 })
	view.BeginTurn("审阅计划")
	update := func(id, content string) *jsoncompat.Object {
		update := jsoncompat.NewObject()
		update.Set("sessionUpdate", "plan_update")
		plan := jsoncompat.NewObject()
		plan.Set("type", "markdown")
		plan.Set("planId", id)
		plan.Set("content", content)
		update.Set("plan", plan)
		return update
	}
	view.OnUpdate(update("plan-1", "旧内容"))
	view.OnUpdate(update("plan-2", "保留"))
	view.OnUpdate(update("plan-1", "新内容"))
	plans := func() []*jsoncompat.Object {
		turn := view.TipTurn()
		messages := turn.MustGet("messages").(*jsoncompat.Array)
		rows := []*jsoncompat.Object{}
		for _, item := range messages.Items {
			if message := item.(*jsoncompat.Object); message.MustGet("kind") == "plan" {
				rows = append(rows, message)
			}
		}
		return rows
	}
	rows := plans()
	if len(rows) != 2 || rows[0].MustGet("text") != "新内容" {
		t.Fatalf("plan update duplicated or did not replace: %v", rows)
	}
	removed := jsoncompat.NewObject()
	removed.Set("sessionUpdate", "plan_removed")
	view.OnUpdate(removed)
	if len(plans()) != 2 {
		t.Fatal("missing planId removed a plan")
	}
	removed.Set("planId", "plan-1")
	view.OnUpdate(removed)
	rows = plans()
	if len(rows) != 1 || rows[0].MustGet("planId") != "plan-2" {
		t.Fatalf("wrong plan removed: %v", rows)
	}
}

func TestAddPermissionSurfacesAskUserQuestion(t *testing.T) {
	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	params := jsoncompat.NewObject()
	toolCall := jsoncompat.NewObject()
	toolCall.Set("title", "Asking user questions")
	text := jsoncompat.NewObject()
	text.Set("type", "text")
	text.Set("text", "选 A 还是 B？")
	block := jsoncompat.NewObject()
	block.Set("type", "content")
	block.Set("content", text)
	toolCall.Set("content", &jsoncompat.Array{Items: []any{block}})
	params.Set("toolCall", toolCall)
	options := &jsoncompat.Array{}
	choice := jsoncompat.NewObject()
	choice.Set("optionId", "q0_opt_0")
	choice.Set("name", "选项 A")
	choice.Set("kind", "allow_once")
	skip := jsoncompat.NewObject()
	skip.Set("optionId", "q0_skip")
	skip.Set("name", "Skip")
	skip.Set("kind", "reject_once")
	options.Items = append(options.Items, choice, skip)
	params.Set("options", options)
	view.AddPermission("req-1", params)
	requests := view.Snapshot().MustGet("requests").(*jsoncompat.Array)
	if len(requests.Items) != 1 {
		t.Fatalf("question permission was not exposed: %s", jsoncompat.EncodeCompact(view.Snapshot()))
	}
	entryParams := requests.Items[0].(*jsoncompat.Object).MustGet("params").(*jsoncompat.Object)
	if entryParams.MustGet("question") != true {
		t.Fatalf("AskUserQuestion permission was not flagged: %s", jsoncompat.EncodeCompact(entryParams))
	}
	if text, _ := entryParams.MustGet("text").(string); text != "选 A 还是 B？" {
		t.Fatalf("question text was not surfaced, got %q", text)
	}
}

func TestAddPermissionSurfacesStructuredPlan(t *testing.T) {
	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	plan := "# 修复设计缺陷\n\n- 保持上下文"
	rawInput := jsoncompat.NewObject()
	rawInput.Set("plan", plan)
	allowed := jsoncompat.NewObject()
	allowed.Set("prompt", "run server tests")
	allowed.Set("tool", "Bash")
	rawInput.Set("allowedPrompts", &jsoncompat.Array{Items: []any{allowed}})
	toolCall := jsoncompat.NewObject()
	toolCall.Set("title", "Plan approval")
	toolCall.Set("toolCallId", "tool-plan")
	toolCall.Set("rawInput", rawInput)
	content := jsoncompat.NewObject()
	content.Set("type", "text")
	content.Set("text", plan)
	block := jsoncompat.NewObject()
	block.Set("type", "content")
	block.Set("content", content)
	toolCall.Set("content", &jsoncompat.Array{Items: []any{block}})
	params := jsoncompat.NewObject()
	params.Set("toolCall", toolCall)
	params.Set("options", &jsoncompat.Array{})
	view.AddPermission("req-plan", params)

	requests := view.Snapshot().MustGet("requests").(*jsoncompat.Array)
	entryParams := requests.Items[0].(*jsoncompat.Object).MustGet("params").(*jsoncompat.Object)
	if entryParams.MustGet("command") != "" {
		t.Fatalf("structured plan was exposed as a command: %s", jsoncompat.EncodeCompact(entryParams))
	}
	if entryParams.MustGet("text") != plan || entryParams.MustGet("planContent") != plan {
		t.Fatalf("plan text was not surfaced separately: %s", jsoncompat.EncodeCompact(entryParams))
	}
	if prompts := entryParams.MustGet("allowedPrompts").(*jsoncompat.Array); len(prompts.Items) != 1 {
		t.Fatalf("allowed prompts were not preserved: %s", jsoncompat.EncodeCompact(entryParams))
	}
	if entryParams.MustGet("planId") != "tool-plan" || entryParams.MustGet("planVersion").(json.Number).String() != "1" {
		t.Fatalf("plan version identity was not exposed: %s", jsoncompat.EncodeCompact(entryParams))
	}
	if hash, _ := entryParams.MustGet("planHash").(string); len(hash) != 64 {
		t.Fatalf("plan hash = %q", hash)
	}
}

func TestPlanRevisionsSurviveReplayAndExposePreviousContent(t *testing.T) {
	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	update := func(content string) {
		event := jsoncompat.NewObject()
		event.Set("sessionUpdate", "plan_update")
		plan := jsoncompat.NewObject()
		plan.Set("planId", "plan-1")
		plan.Set("content", content)
		event.Set("plan", plan)
		view.OnUpdate(event)
	}
	approve := func(requestID string) *jsoncompat.Object {
		rawInput := jsoncompat.NewObject()
		rawInput.Set("planId", "plan-1")
		rawInput.Set("plan", "second")
		toolCall := jsoncompat.NewObject()
		toolCall.Set("rawInput", rawInput)
		params := jsoncompat.NewObject()
		params.Set("toolCall", toolCall)
		view.AddPermission(requestID, params)
		requests := view.Snapshot().MustGet("requests").(*jsoncompat.Array)
		return requests.Items[len(requests.Items)-1].(*jsoncompat.Object).MustGet("params").(*jsoncompat.Object)
	}
	update("first")
	update("first")
	update("second")
	params := approve("req-1")
	if params.MustGet("planVersion").(json.Number).String() != "2" || params.MustGet("previousPlanContent") != "first" {
		t.Fatalf("plan revision = %s", jsoncompat.EncodeCompact(params))
	}
	replayed := approve("req-2")
	if replayed.MustGet("planVersion").(json.Number).String() != "2" || replayed.MustGet("planHash") != params.MustGet("planHash") {
		t.Fatalf("identical plan replay advanced revision: %s", jsoncompat.EncodeCompact(replayed))
	}
}

func TestPlanRevisionsRestoreFromStore(t *testing.T) {
	store, err := planstore.Open(filepath.Join(t.TempDir(), "acp-plans.json"))
	if err != nil {
		t.Fatal(err)
	}
	newStoredView := func(sessionID string) *View {
		view := NewView(sessionID, "Demo", "/work", func() float64 { return 1 })
		view.UsePlanStore(store, "kimi")
		return view
	}
	update := func(view *View, content string) {
		event := jsoncompat.NewObject()
		event.Set("sessionUpdate", "plan_update")
		plan := jsoncompat.NewObject()
		plan.Set("planId", "plan-1")
		plan.Set("content", content)
		event.Set("plan", plan)
		view.OnUpdate(event)
	}
	approve := func(view *View, content string) *jsoncompat.Object {
		rawInput := jsoncompat.NewObject()
		rawInput.Set("planId", "plan-1")
		rawInput.Set("plan", content)
		toolCall := jsoncompat.NewObject()
		toolCall.Set("rawInput", rawInput)
		params := jsoncompat.NewObject()
		params.Set("toolCall", toolCall)
		view.AddPermission("req-"+content, params)
		requests := view.Snapshot().MustGet("requests").(*jsoncompat.Array)
		return requests.Items[len(requests.Items)-1].(*jsoncompat.Object).MustGet("params").(*jsoncompat.Object)
	}

	view := newStoredView("session-1")
	update(view, "first")
	update(view, "second")
	rebuilt := newStoredView("session-1")
	update(rebuilt, "second")
	params := approve(rebuilt, "second")
	if params.MustGet("planVersion").(json.Number).String() != "2" || params.MustGet("previousPlanContent") != "first" {
		t.Fatalf("restored replay changed the revision or lost its diff: %s", jsoncompat.EncodeCompact(params))
	}
	update(rebuilt, "third")
	third := approve(rebuilt, "third")
	if third.MustGet("planVersion").(json.Number).String() != "3" || third.MustGet("previousPlanContent") != "second" {
		t.Fatalf("new content did not continue the persisted chain: %s", jsoncompat.EncodeCompact(third))
	}
	other := approve(newStoredView("session-2"), "second")
	if other.MustGet("planVersion").(json.Number).String() != "1" {
		t.Fatalf("plan history leaked across sessions: %s", jsoncompat.EncodeCompact(other))
	}
}

func TestToolCallRendersQuestionSummary(t *testing.T) {
	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	view.BeginTurn("问一下")
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "tool_call")
	update.Set("toolCallId", "tool-1")
	update.Set("title", "Asking user questions")
	question := jsoncompat.NewObject()
	question.Set("question", "选 A 还是 B？")
	question.Set("header", "偏好")
	question.Set("options", &jsoncompat.Array{Items: []any{
		optionLabel("A"), optionLabel("B")}})
	rawInput := jsoncompat.NewObject()
	rawInput.Set("questions", &jsoncompat.Array{Items: []any{question}})
	update.Set("rawInput", rawInput)
	text := jsoncompat.NewObject()
	text.Set("type", "text")
	text.Set("text", string(jsoncompat.EncodeCompact(rawInput)))
	block := jsoncompat.NewObject()
	block.Set("type", "content")
	block.Set("content", text)
	update.Set("content", &jsoncompat.Array{Items: []any{block}})
	view.OnUpdate(update)
	snapshot := view.Snapshot()
	turn := snapshot.MustGet("turns").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	messages := turn.MustGet("messages").(*jsoncompat.Array)
	var toolMessage *jsoncompat.Object
	for _, value := range messages.Items {
		if message := value.(*jsoncompat.Object); message.MustGet("kind") == "toolCall" {
			toolMessage = message
		}
	}
	if toolMessage == nil {
		t.Fatal("question tool call missing")
	}
	toolText, _ := toolMessage.MustGet("text").(string)
	for _, want := range []string{"选 A 还是 B？", "· A", "· B"} {
		if !strings.Contains(toolText, want) {
			t.Fatalf("tool text missing %q: %q", want, toolText)
		}
	}
	if output, _ := toolMessage.MustGet("output").(string); output != "" {
		t.Fatalf("question arguments leaked as raw JSON: %q", output)
	}

	result := jsoncompat.NewObject()
	result.Set("sessionUpdate", "tool_call_update")
	result.Set("toolCallId", "tool-1")
	result.Set("content", &jsoncompat.Array{Items: []any{block}})
	view.OnUpdate(result)
	if output, _ := toolMessage.MustGet("output").(string); output != "" {
		t.Fatalf("question result leaked as raw JSON: %q", output)
	}
}

// The person's answers stay on the question card; the instructions Claude
// appends for the model do not. The result update carries no rawInput, so
// the answers are cut out by the questions the call recorded.
func TestQuestionResultShowsOnlyTheAnswers(t *testing.T) {
	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	view.BeginTurn("问一下")
	ask := func(header, text string) *jsoncompat.Object {
		question := jsoncompat.NewObject()
		question.Set("question", text)
		question.Set("header", header)
		question.Set("options", &jsoncompat.Array{Items: []any{optionLabel("A"), optionLabel("B")}})
		return question
	}
	rawInput := jsoncompat.NewObject()
	rawInput.Set("questions", &jsoncompat.Array{Items: []any{ask("布局", "按钮放哪？"), ask("颜色", "用什么颜色？")}})
	call := jsoncompat.NewObject()
	call.Set("sessionUpdate", "tool_call")
	call.Set("toolCallId", "ask-1")
	call.Set("title", "AskUserQuestion")
	call.Set("rawInput", rawInput)
	view.OnUpdate(call)
	text := jsoncompat.NewObject()
	text.Set("type", "text")
	text.Set("text", `The user answered: "按钮放哪？"="都不怎么样, 换个思路", "用什么颜色？"="A". Read the answers carefully — they may request clarification, changes, or that you not proceed — and follow what they actually say.`)
	result := jsoncompat.NewObject()
	result.Set("sessionUpdate", "tool_call_update")
	result.Set("toolCallId", "ask-1")
	result.Set("status", "completed")
	result.Set("content", &jsoncompat.Array{Items: []any{text}})
	view.OnUpdate(result)
	turn := view.Snapshot().MustGet("turns").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	var output string
	for _, value := range turn.MustGet("messages").(*jsoncompat.Array).Items {
		if message := value.(*jsoncompat.Object); message.MustGet("kind") == "toolCall" {
			output, _ = message.MustGet("output").(string)
		}
	}
	if want := "布局 → 都不怎么样, 换个思路\n颜色 → A"; output != want {
		t.Fatalf("output=%q, want %q", output, want)
	}
	if got := QuestionAnswers(rawInput, `User has answered your questions: "按钮放哪？"="左栏". You can now continue with the user's answers in mind.`); got != "布局 → 左栏" {
		t.Fatalf("older result format=%q", got)
	}
}

func TestAddInputSupportsKimiQuestionForms(t *testing.T) {
	variant := func(value string) *jsoncompat.Object {
		entry := jsoncompat.NewObject()
		entry.Set("const", value)
		entry.Set("title", value)
		entry.Set("description", value+" 说明")
		return entry
	}
	single := jsoncompat.NewObject()
	single.Set("type", "string")
	single.Set("title", "Pick a color")
	single.Set("oneOf", &jsoncompat.Array{Items: []any{variant("Red"), variant("Green")}})
	multi := jsoncompat.NewObject()
	multi.Set("type", "array")
	multi.Set("title", "Pick features")
	multi.Set("minItems", 1)
	items := jsoncompat.NewObject()
	items.Set("anyOf", &jsoncompat.Array{Items: []any{variant("Auth"), variant("Uploads")}})
	multi.Set("items", items)
	properties := jsoncompat.NewObject()
	properties.Set("q0", single)
	properties.Set("q1", multi)
	schema := jsoncompat.NewObject()
	schema.Set("type", "object")
	schema.Set("properties", properties)
	schema.Set("required", &jsoncompat.Array{Items: []any{"q0", "q1"}})
	params := jsoncompat.NewObject()
	params.Set("message", "Pick a color\nPick features")
	params.Set("requestedSchema", schema)

	view := NewView("sess-1", "Demo", "/work", func() float64 { return 1 })
	view.AddInput("req-form", params)
	request := view.Snapshot().MustGet("requests").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	if supported, _ := request.MustGet("supported").(bool); !supported {
		t.Fatalf("Kimi question form was rejected: %s", jsoncompat.EncodeCompact(request))
	}
	content := jsoncompat.NewObject()
	content.Set("q0", "Green")
	content.Set("q1", &jsoncompat.Array{Items: []any{"Uploads", "Auth"}})
	validated, err := ValidateForm(schema, content)
	if err != nil {
		t.Fatalf("Kimi question answers were rejected: %v", err)
	}
	if validated.MustGet("q0") != "Green" {
		t.Fatalf("single-select answer = %v", validated.MustGet("q0"))
	}
}

func TestOpenCodeFormConstraints(t *testing.T) {
	text := jsoncompat.NewObject()
	text.Set("type", "string")
	text.Set("format", "uri")
	text.Set("pattern", "^https://")
	multi := jsoncompat.NewObject()
	multi.Set("type", "array")
	multi.Set("title", "功能")
	multi.Set("minItems", jsoncompat.Num(2))
	multi.Set("maxItems", jsoncompat.Num(2))
	variants := &jsoncompat.Array{}
	for _, label := range []string{"A", "B", "C"} {
		variant := jsoncompat.NewObject()
		variant.Set("const", label)
		variants.Items = append(variants.Items, variant)
	}
	items := jsoncompat.NewObject()
	items.Set("anyOf", variants)
	multi.Set("items", items)
	properties := jsoncompat.NewObject()
	properties.Set("homepage", text)
	properties.Set("features", multi)
	schema := jsoncompat.NewObject()
	schema.Set("type", "object")
	schema.Set("properties", properties)
	if !FormSupported(schema) {
		t.Fatal("OpenCode constraints must remain renderable")
	}
	content := jsoncompat.NewObject()
	content.Set("homepage", "https://example.com")
	content.Set("features", &jsoncompat.Array{Items: []any{"A", "B"}})
	if _, err := ValidateForm(schema, content); err != nil {
		t.Fatalf("valid OpenCode answers rejected: %v", err)
	}
	content.Set("features", &jsoncompat.Array{Items: []any{"A"}})
	if _, err := ValidateForm(schema, content); err == nil {
		t.Fatal("minItems was not enforced")
	}
	content.Set("features", &jsoncompat.Array{Items: []any{"A", "B", "C"}})
	if _, err := ValidateForm(schema, content); err == nil {
		t.Fatal("maxItems was not enforced")
	}
}

func optionLabel(label string) *jsoncompat.Object {
	option := jsoncompat.NewObject()
	option.Set("label", label)
	return option
}

func TestApplyNativeUsageKeepsLiveValue(t *testing.T) {
	usage := func(used int, extra ...string) *jsoncompat.Object {
		value := jsoncompat.NewObject()
		value.Set("used", jsoncompat.Num(used))
		value.Set("size", jsoncompat.Num(1000))
		for _, key := range extra {
			value.Set(key, true)
		}
		return value
	}
	snapshot := func(used int) *NativeSnapshot { return &NativeSnapshot{Usage: usage(used)} }
	view := &View{}
	if !view.ApplyNativeUsage(snapshot(100), nil) || view.Usage.(*jsoncompat.Object).MustGet("used") != jsoncompat.Num(100) {
		t.Fatalf("blank gauge not filled: %v", view.Usage)
	}
	if view.ApplyNativeUsage(snapshot(100), nil) {
		t.Fatal("unchanged transcript usage signalled a change")
	}
	if !view.ApplyNativeUsage(snapshot(200), nil) {
		t.Fatal("newer transcript usage was ignored")
	}
	view.Usage = usage(300, "stale")
	if !view.ApplyNativeUsage(snapshot(250), nil) || view.Usage.(*jsoncompat.Object).MustGet("stale") != nil {
		t.Fatalf("ledger replay not replaced: %v", view.Usage)
	}
	view.Usage = usage(0)
	if !view.ApplyNativeUsage(snapshot(250), nil) {
		t.Fatal("a used=0 load placeholder blocked the transcript count")
	}
	view.Usage = usage(400)
	if view.ApplyNativeUsage(snapshot(250), nil) || view.Usage.(*jsoncompat.Object).MustGet("used") != jsoncompat.Num(400) {
		t.Fatal("transcript usage overwrote a live usage_update")
	}
}

func TestApplyNativeUsageBorrowsWindow(t *testing.T) {
	usedOnly := &NativeSnapshot{Usage: NativeUsage(120000, 0)}
	if (&View{}).ApplyNativeUsage(usedOnly, nil) {
		t.Fatal("a count without any window was shown")
	}
	ledger := func() json.Number { return "1000000" }
	view := &View{}
	if !view.ApplyNativeUsage(usedOnly, ledger) {
		t.Fatal("agent window fallback unused")
	}
	got := view.Usage.(*jsoncompat.Object)
	if got.MustGet("size") != json.Number("1000000") || got.MustGet("estimated") != true {
		t.Fatalf("usage=%s", jsoncompat.EncodeCompact(got))
	}
	// The session's own last window beats the agent-wide fallback.
	own := jsoncompat.NewObject()
	own.Set("used", jsoncompat.Num(90000))
	own.Set("size", jsoncompat.Num(200000))
	own.Set("stale", true)
	view = &View{Usage: own}
	if !view.ApplyNativeUsage(usedOnly, ledger) || view.Usage.(*jsoncompat.Object).MustGet("size") != jsoncompat.Num(200000) {
		t.Fatalf("usage=%s", jsoncompat.EncodeCompact(view.Usage))
	}
}
