// Package acpview: the session view state machine mirroring AcpSessionView.
package acpview

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

// View mirrors AcpSessionView. now supplies begin_turn's startedAt ms.
//
// ModeOption names the dialect whose collaboration surface is a config
// option id instead of the modes object (dsh: collaboration_mode). For that
// dialect the modes object and the "mode" config option are permission
// presets and must never feed the collaboration slot (DshSessionView).
type View struct {
	SessionID  string
	Title      any
	Cwd        any
	Model      any
	Thinking   any
	Mode       any
	Status     string
	Turns      []*jsoncompat.Object
	Requests   []*jsoncompat.Object
	Commands   []*jsoncompat.Object
	Usage      any
	Now        func() float64
	ModeOption string
	// TimeRows stamps live rows with RowTimeKey, for agents whose finished
	// sub-agents are placed by time.
	TimeRows bool

	ordinal       int
	toolIndex     map[string]*jsoncompat.Object
	questionTools map[string]bool
	// questionInputs keeps each question call's input: the result update
	// usually omits it, and the answers are cut out of the result by question.
	questionInputs map[string]any
	planRevisions  planRevisions
	planStore      *planstore.Store
	planAgent      string
}

func NewView(sessionID string, title, cwd any, now func() float64) *View {
	return &View{SessionID: sessionID, Title: title, Cwd: cwd, Status: "idle",
		Now: now, toolIndex: map[string]*jsoncompat.Object{}, questionTools: map[string]bool{}, questionInputs: map[string]any{},
		planRevisions: planRevisions{}}
}

func questionTitle(value any) bool {
	title, _ := value.(string)
	title = strings.TrimSpace(title)
	return strings.EqualFold(title, "AskUserQuestion") || strings.EqualFold(title, "Asking user questions")
}

func permissionPlanInput(value any) *jsoncompat.Object {
	input := obj(value)
	if input == nil {
		return nil
	}
	plan, _ := input.MustGet("plan").(string)
	if strings.TrimSpace(plan) == "" {
		return nil
	}
	return input
}

func (v *View) nextID(prefix string) string {
	v.ordinal++
	return fmt.Sprintf("%s-%d", prefix, v.ordinal)
}

func (v *View) newTurn(id string, startedAt any) *jsoncompat.Object {
	turn := jsoncompat.NewObject()
	turn.Set("id", id)
	turn.Set("status", "inProgress")
	turn.Set("startedAt", startedAt)
	turn.Set("messages", &jsoncompat.Array{})
	turn.Set("actionable", false)
	turn.Set("error", nil)
	turn.Set("diff", nil)
	v.Turns = append(v.Turns, turn)
	return turn
}

func (v *View) currentTurn() *jsoncompat.Object {
	if len(v.Turns) == 0 {
		return nil
	}
	return v.Turns[len(v.Turns)-1]
}

func (v *View) assistantTurn() *jsoncompat.Object {
	if turn := v.currentTurn(); turn != nil {
		return turn
	}
	return v.newTurn(v.nextID("turn"), nil)
}

func messages(turn *jsoncompat.Object) *jsoncompat.Array {
	list, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if list == nil {
		list = &jsoncompat.Array{}
		turn.Set("messages", list)
	}
	return list
}

// assistantMessage mirrors _assistant_message: streamed chunks merge only
// within the same chunk identity (messageId); id-less chunks fall back to
// adjacency. A nil identity never matches another message's set identity.
func (v *View) assistantMessage(turn *jsoncompat.Object, kind string, role any,
	identity any, extra func(*jsoncompat.Object)) *jsoncompat.Object {
	list := messages(turn)
	if len(list.Items) > 0 {
		if last := obj(list.Items[len(list.Items)-1]); last != nil {
			if lastKind, _ := last.MustGet("kind").(string); lastKind == kind &&
				valueEqual(last.MustGet("chunkIdentity"), identity) {
				return last
			}
		}
	}
	message := jsoncompat.NewObject()
	message.Set("id", v.nextID(kind))
	message.Set("kind", kind)
	message.Set("text", "")
	message.Set("chunkIdentity", identity)
	message.Set("role", role)
	if extra != nil {
		extra(message)
	}
	list.Items = append(list.Items, message)
	return message
}

func valueEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	return string(jsoncompat.EncodeCompact(a)) == string(jsoncompat.EncodeCompact(b))
}

func conversationTitle(turns []*jsoncompat.Object) string {
	for _, turn := range turns {
		list, _ := turn.MustGet("messages").(*jsoncompat.Array)
		if list == nil {
			continue
		}
		for _, item := range list.Items {
			message, _ := item.(*jsoncompat.Object)
			if message == nil || message.MustGet("role") != "user" {
				continue
			}
			text, _ := message.MustGet("text").(string)
			if title := textutil.TitleFromText(text); title != "" {
				return title
			}
		}
	}
	return ""
}

// Snapshot mirrors AcpSessionView.snapshot.
func (v *View) Snapshot() *jsoncompat.Object {
	title := v.DisplayTitle()
	if title == "" {
		title = "未命名聊天"
	}
	turns := &jsoncompat.Array{}
	for _, turn := range v.Turns {
		turns.Items = append(turns.Items, jsoncompat.Clone(turn))
	}
	requests := &jsoncompat.Array{}
	for _, request := range v.Requests {
		requests.Items = append(requests.Items, jsoncompat.Clone(request))
	}
	snapshot := jsoncompat.NewObject()
	snapshot.Set("id", v.SessionID)
	snapshot.Set("title", title)
	snapshot.Set("cwd", v.Cwd)
	snapshot.Set("model", v.Model)
	snapshot.Set("latestModel", v.Model)
	snapshot.Set("provider", nil)
	snapshot.Set("effort", v.Thinking)
	snapshot.Set("connected", true)
	snapshot.Set("status", v.Status)
	snapshot.Set("collaborationMode", v.Mode)
	snapshot.Set("goal", nil)
	snapshot.Set("turns", turns)
	snapshot.Set("requests", requests)
	snapshot.Set("historyComplete", true)
	if v.Usage != nil {
		snapshot.Set("usage", jsoncompat.Clone(v.Usage))
	}
	return snapshot
}

func (v *View) DisplayTitle() string {
	title, _ := v.Title.(string)
	title = strings.TrimSpace(textutil.CleanTitle(title))
	if textutil.PlaceholderTitle(title) {
		if fallback := conversationTitle(v.Turns); fallback != "" {
			return fallback
		}
	}
	return title
}

// BeginTurn mirrors begin_turn.
func (v *View) BeginTurn(text string, attachments ...*jsoncompat.Object) *jsoncompat.Object {
	turn := v.newTurn(v.nextID("turn"), jsoncompat.Num(int(v.Now()*1000)))
	list := messages(turn)
	message := jsoncompat.NewObject()
	message.Set("id", v.nextID("user"))
	message.Set("kind", "userMessage")
	message.Set("role", "user")
	message.Set("text", text)
	attachmentList := &jsoncompat.Array{}
	for _, attachment := range attachments {
		if attachment != nil {
			attachmentList.Items = append(attachmentList.Items, jsoncompat.Clone(attachment))
		}
	}
	if len(attachmentList.Items) > 0 {
		message.Set("attachments", attachmentList)
	}
	list.Items = append(list.Items, message)
	v.Status = "active"
	v.stampRows()
	return turn
}

// SteerUser records a message the person typed while the turn was running.
// The agent took it inside the current turn, so the row joins that turn at
// its arrival position instead of ending it and starting a new one. Without a
// turn there is nothing to join; it reports false and leaves the view as is.
func (v *View) SteerUser(text string, attachments ...*jsoncompat.Object) bool {
	turn := v.currentTurn()
	if turn == nil || (text == "" && len(attachments) == 0) {
		return false
	}
	message := jsoncompat.NewObject()
	message.Set("id", v.nextID("user"))
	message.Set("kind", "userMessage")
	message.Set("role", "user")
	message.Set("text", text)
	attachmentList := &jsoncompat.Array{}
	for _, attachment := range attachments {
		if attachment != nil {
			attachmentList.Items = append(attachmentList.Items, jsoncompat.Clone(attachment))
		}
	}
	if len(attachmentList.Items) > 0 {
		message.Set("attachments", attachmentList)
	}
	message.Set("steered", true)
	messages(turn).Items = append(messages(turn).Items, message)
	v.stampRows()
	return true
}

// OnUpdate mirrors on_update (swallowing per-update failures like Python).
// 子 Agent 自己的输出（_meta.claudeCode.parentToolUseId 指向派发它的
// Agent 调用）不属于本会话的时间线：适配器的游标同样跳过它，原生转录
// 读取也跳过 parent_tool_use_id 事件。放进来会让子 Agent 的工具调用和
// 正文混进父会话的回合里。
func (v *View) OnUpdate(update *jsoncompat.Object) {
	if childUpdate(update) {
		return
	}
	kind, _ := update.MustGet("sessionUpdate").(string)
	v.apply(kind, update)
	v.stampRows()
}

// stampRows gives the newest rows of a live turn their arrival time. A turn
// replayed by session/load has no start time and its rows are not new, so they
// stay untimed instead of all claiming the moment of the replay.
func (v *View) stampRows() {
	turn := v.currentTurn()
	if !v.TimeRows || turn == nil || turn.MustGet("startedAt") == nil {
		return
	}
	items := messages(turn).Items
	for index := len(items) - 1; index >= 0; index-- {
		message := obj(items[index])
		if message == nil || message.MustGet(RowTimeKey) != nil {
			return
		}
		message.Set(RowTimeKey, jsoncompat.Num64(int64(v.Now()*1000)))
	}
}

// childUpdate 报告一条更新是否来自子 Agent（带非空 parentToolUseId）。
func childUpdate(update *jsoncompat.Object) bool {
	meta := obj(update.MustGet("_meta"))
	if meta == nil {
		return false
	}
	claudeCode := obj(meta.MustGet("claudeCode"))
	if claudeCode == nil {
		return false
	}
	parent, _ := claudeCode.MustGet("parentToolUseId").(string)
	return parent != ""
}

// EndTurn mirrors end_turn, with one deliberate widening over the Python
// original: budget stops and refusals mark the turn interrupted, not completed
// — the answer did not finish successfully, and the phone badge plus the
// team/Jev classifiers key off turn.status.
func (v *View) EndTurn(stopReason string) {
	if turn := v.currentTurn(); turn != nil {
		if status, _ := turn.MustGet("status").(string); status == "inProgress" {
			switch stopReason {
			case "cancelled", "refusal", "max_tokens", "max_turns", "max_turn_requests":
				turn.Set("status", "interrupted")
			default:
				turn.Set("status", "completed")
			}
			turn.Set("stopReason", stopReason)
		}
		settleCompaction(turn)
	}
	v.Status = "idle"
}

// FailTurn mirrors fail_turn.
func (v *View) FailTurn(message any) {
	if turn := v.currentTurn(); turn != nil {
		if status, _ := turn.MustGet("status").(string); status == "inProgress" {
			turn.Set("status", "failed")
			entry := jsoncompat.NewObject()
			entry.Set("id", v.nextID("error"))
			entry.Set("kind", "error")
			entry.Set("role", "error")
			entry.Set("text", jsoncompat.PyStr(message))
			messages(turn).Items = append(messages(turn).Items, entry)
		}
		settleCompaction(turn)
	}
	v.Status = "idle"
}

// FinishReplay mirrors finish_replay.
func (v *View) FinishReplay() {
	for _, turn := range v.Turns {
		if status, _ := turn.MustGet("status").(string); status == "inProgress" {
			turn.Set("status", "completed")
		}
	}
	v.Status = "idle"
}

// PermissionCard derives a permission card's subject fields from raw ACP
// session/request_permission params: the tool call's title, a command
// summary of its raw input, and whether kimi bridged an AskUserQuestion
// onto the request. Callers outside the view (e.g. the Jev approval hook)
// see the same wire params and need the same derivation.
func PermissionCard(params *jsoncompat.Object) (title, command string, question bool) {
	if params == nil {
		return "权限请求", "", false
	}
	toolCall := obj(truthyOr(params.MustGet("toolCall"), any(jsoncompat.NewObject())))
	title, _ = truthyOr(toolCall.MustGet("title"), "权限请求").(string)
	rawInput := toolCall.MustGet("rawInput")
	command = CommandSummary(rawInput)
	if permissionPlanInput(rawInput) != nil {
		command = ""
	}
	question = questionTitle(title) || QuestionSummary(rawInput) != ""
	return title, command, question
}

// AddPermission mirrors add_permission.
func (v *View) AddPermission(requestID string, params *jsoncompat.Object) {
	options := &jsoncompat.Array{}
	if list := arr(truthyOr(params.MustGet("options"), any(&jsoncompat.Array{}))); list != nil {
		for _, item := range list.Items {
			if option := obj(item); option != nil {
				entry := jsoncompat.NewObject()
				entry.Set("id", option.MustGet("optionId"))
				entry.Set("label", option.MustGet("name"))
				entry.Set("kind", option.MustGet("kind"))
				options.Items = append(options.Items, entry)
			}
		}
	}
	entryParams := jsoncompat.NewObject()
	titleText, command, isQuestion := PermissionCard(params)
	entryParams.Set("title", titleText)
	entryParams.Set("command", command)
	// kimi bridges its AskUserQuestion tool onto session/request_permission:
	// the question text rides in toolCall.content while the options are the
	// answer choices (plus a reject_once "Skip"). Flag it so the phone draws
	// a question card instead of a permission prompt.
	if isQuestion {
		entryParams.Set("question", true)
	}
	toolCall := obj(truthyOr(params.MustGet("toolCall"), any(jsoncompat.NewObject())))
	planInput := permissionPlanInput(toolCall.MustGet("rawInput"))
	kimiPlan := false
	if planInput == nil {
		planInput = kimiPlanInput(params, toolCall)
		kimiPlan = planInput != nil
	}
	if planInput != nil {
		content, _ := planInput.MustGet("plan").(string)
		entryParams.Set("planContent", content)
		planID := requestPlanID(toolCall, planInput, requestID)
		revision := v.trackPlan(planID, content)
		entryParams.Set("planId", planID)
		entryParams.Set("planVersion", jsoncompat.Num(revision.Number))
		entryParams.Set("planHash", revision.Hash)
		if revision.HasPrevious {
			entryParams.Set("previousPlanContent", revision.Previous)
		}
		if allowed, ok := planInput.Get("allowedPrompts"); ok {
			entryParams.Set("allowedPrompts", jsoncompat.Clone(allowed))
		}
	}
	text := flattenContentText(toolCall.MustGet("content"))
	// Kimi 的内容块只是计划文件路径+正文+固定请求语，正文即审阅对象。
	if (text == "" || kimiPlan) && planInput != nil {
		text, _ = planInput.MustGet("plan").(string)
	}
	if text != "" {
		entryParams.Set("text", text)
	}
	entryParams.Set("options", options)
	entry := jsoncompat.NewObject()
	entry.Set("id", requestID)
	entry.Set("method", "acp/requestPermission")
	entry.Set("supported", true)
	entry.Set("params", entryParams)
	v.replaceRequest(requestID, entry)
}

// AddInput mirrors add_input.
func (v *View) AddInput(requestID string, params *jsoncompat.Object) {
	schema := params.MustGet("requestedSchema")
	schemaObject, _ := schema.(*jsoncompat.Object)
	supported := FormSupported(schemaObject)
	entryParams := jsoncompat.NewObject()
	if supported {
		entryParams.Set("message", truthyOr(params.MustGet("message"), ""))
	} else {
		entryParams.Set("message", "此问题需要在桌面回答")
	}
	entry := jsoncompat.NewObject()
	entry.Set("id", requestID)
	entry.Set("method", "acp/requestInput")
	entry.Set("supported", supported)
	if supported {
		entryParams.Set("schema", schema)
	}
	entry.Set("params", entryParams)
	v.replaceRequest(requestID, entry)
}

func (v *View) replaceRequest(requestID string, entry *jsoncompat.Object) {
	kept := v.Requests[:0:0]
	for _, request := range v.Requests {
		if id, _ := request.MustGet("id").(string); id != requestID {
			kept = append(kept, request)
		}
	}
	v.Requests = append(kept, entry)
}

// AnnotateRequest attaches a Jev verdict to a pending card: assessment drives
// the phone's risk badge, recommend stars the matching option. It reports
// whether the card was still pending. Snapshots clone requests, so the
// in-place set never reaches an already-served view.
func (v *View) AnnotateRequest(requestID string, assessment *jsoncompat.Object, recommend string) bool {
	for _, request := range v.Requests {
		if id, _ := request.MustGet("id").(string); id != requestID {
			continue
		}
		request.Set("assessment", assessment)
		if recommend != "" {
			request.Set("recommend", recommend)
		}
		return true
	}
	return false
}

// MarkRequestOutcomeUnknown keeps the card visible but prevents another
// decision when the previous response may already have reached the agent.
func (v *View) MarkRequestOutcomeUnknown(requestID string) {
	for _, request := range v.Requests {
		if id, _ := request.MustGet("id").(string); id != requestID {
			continue
		}
		request.Set("supported", false)
		params, _ := request.MustGet("params").(*jsoncompat.Object)
		if params != nil {
			params.Set("message", "回应结果未知，请在原 Agent 会话核实；此请求不可再次提交")
		}
		return
	}
}

// RemovePermission mirrors remove_permission.
func (v *View) RemovePermission(requestID string) {
	kept := v.Requests[:0:0]
	for _, request := range v.Requests {
		if id, _ := request.MustGet("id").(string); id != requestID {
			kept = append(kept, request)
		}
	}
	v.Requests = kept
}

// ApplyConfig mirrors apply_config.
func (v *View) ApplyConfig(options *jsoncompat.Array, modes *jsoncompat.Object) {
	for _, optionValue := range orArray(options).Items {
		v.applyConfigOption(obj(optionValue))
	}
	// ModeOption dialects pass modes as permission presets (Python's
	// DshSessionView called apply_config with modes=None); currentModeId
	// must not overwrite the collaboration slot.
	if v.ModeOption != "" {
		return
	}
	if current := getDefault(modes, "currentModeId", nil); jsoncompat.Truthy(current) {
		v.Mode = current
	}
}

// isSubagentCall decides whether extracted metadata identifies a real
// subagent dispatch. A lone description is not enough: command tools
// (Claude/CodeBuddy Bash) carry {command, description} and must stay tool
// rows; a lone prompt is not enough either (WebFetch carries {url, prompt}).
func isSubagentCall(metadata *jsoncompat.Object) bool {
	if jsoncompat.Truthy(metadata.MustGet("subagentId")) || jsoncompat.Truthy(metadata.MustGet("subagentType")) {
		return true
	}
	return jsoncompat.Truthy(metadata.MustGet("subagentDescription")) && jsoncompat.Truthy(metadata.MustGet("subagentPrompt"))
}

// subagentText 用子 Agent 的任务正文替代工具入参 JSON。description 已经在
// 标题里，原始参数只会让正文变成一整段噪声（还会被 CommandSummary 截断），
// 前端的折叠预览也正是靠 prompt 与正文对齐来收起任务部分的。
func subagentText(metadata *jsoncompat.Object) string {
	if !isSubagentCall(metadata) {
		return ""
	}
	prompt, _ := metadata.MustGet("subagentPrompt").(string)
	return prompt
}

// subagentPromptEcho 报告工具输出是否只是子 Agent 提示词的回显：适配器把
// 提示词同时放进 rawInput 和 content（供客户端展示），正文已经是提示词，
// 再当作输出拼一份，进行中的行就会把整段提示词显示两遍。
func subagentPromptEcho(message *jsoncompat.Object, output string) bool {
	if output == "" || !isSubagentCall(message) {
		return false
	}
	prompt, _ := message.MustGet("subagentPrompt").(string)
	return strings.TrimSpace(output) == strings.TrimSpace(prompt)
}

func orArray(list *jsoncompat.Array) *jsoncompat.Array {
	if list == nil {
		return &jsoncompat.Array{}
	}
	return list
}

// SetMode mirrors set_mode.
func (v *View) SetMode(modeID any) { v.Mode = modeID }

func (v *View) applyConfigOption(option *jsoncompat.Object) {
	if option == nil {
		return
	}
	value := option.MustGet("currentValue")
	if value == nil {
		return
	}
	slot := truthyOr(option.MustGet("category"), option.MustGet("id"))
	slotText, _ := slot.(string)
	if v.ModeOption != "" {
		switch slotText {
		case "mode":
			// Permission preset, not the collaboration surface.
			return
		case v.ModeOption:
			v.Mode = value
			return
		}
	}
	switch slotText {
	case "model":
		v.Model = value
	case "thought_level", "thinking":
		v.Thinking = value
	case "mode":
		v.Mode = value
	}
}

func toolCommandText(value any) string {
	text, _ := value.(string)
	if index := strings.Index(text, "\n\n"); index >= 0 {
		return text[:index]
	}
	return text
}

// toolTitle applies the gateway display convention for command calls: the
// description labels the row, while rawInput.command remains its detail text.
func toolTitle(update *jsoncompat.Object) any {
	if rawInput := obj(update.MustGet("rawInput")); rawInput != nil {
		command, hasCommand := rawInput.MustGet("command").(string)
		description, hasDescription := rawInput.MustGet("description").(string)
		if hasCommand && strings.TrimSpace(command) != "" && hasDescription {
			if description = strings.TrimSpace(description); description != "" {
				return description
			}
		}
	}
	return update.MustGet("title")
}

// compactionToolTitle is the fixed title of claude-agent-acp's synthetic tool
// call: the presentation context compaction takes for clients that do not
// advertise the ACP compaction updates. It is not a tool call; the view folds
// it onto the compaction row the history projection already renders.
const compactionToolTitle = "Compact conversation"

// isCompactionToolCall recognizes that synthetic call. The wrapper names the
// tool in _meta; the title alone covers builds without the key.
func isCompactionToolCall(update *jsoncompat.Object, title string) bool {
	if meta := obj(update.MustGet("_meta")); meta != nil {
		if claudeCode := obj(meta.MustGet("claudeCode")); claudeCode != nil && claudeCode.MustGet("toolName") == "compact" {
			return true
		}
	}
	return title == compactionToolTitle
}

// compactionSource reads the trigger the wrapper reports in rawOutput on the
// terminal update, in the trigger vocabulary of history compaction rows. An
// idle compaction is one the adapter started on its own, so it is automatic.
func compactionSource(update *jsoncompat.Object) string {
	facts := obj(update.MustGet("rawOutput"))
	if facts == nil {
		return ""
	}
	switch facts.MustGet("trigger") {
	case "manual":
		return "manual"
	case "auto", "automatic", "idle":
		return "automatic"
	}
	return ""
}

// settleCompaction closes a compaction the agent never reported. A turn that
// ends without success interrupts it: claude-agent-acp's legacy tool call
// deliberately stays in_progress there. A completed turn leaves the row alone,
// since only the agent's terminal report says the compaction succeeded.
func settleCompaction(turn *jsoncompat.Object) {
	if status, _ := turn.MustGet("status").(string); status == "completed" {
		return
	}
	for _, item := range messages(turn).Items {
		message := obj(item)
		if message != nil && message.MustGet("kind") == "contextCompaction" && message.MustGet("status") == "inProgress" {
			message.Set("status", "interrupted")
		}
	}
}

// compactionRow appends the live compaction row for a synthetic tool call,
// keyed by call id so its later reports land on the same row.
func (v *View) compactionRow(callID string, update *jsoncompat.Object) {
	message := jsoncompat.NewObject()
	message.Set("id", v.nextID("tool"))
	message.Set("kind", "contextCompaction")
	message.Set("role", "activity")
	message.Set("title", "contextCompaction")
	message.Set("text", "")
	message.Set("output", "")
	message.Set("status", statusMap(getDefault(update, "status", nil)))
	updateCompaction(message, update)
	messages(v.assistantTurn()).Items = append(messages(v.assistantTurn()).Items, message)
	if callID != "" {
		v.toolIndex[callID] = message
	}
}

// updateCompaction applies one compaction report to its row: the status when
// the agent sends one, the trigger once it is known, and the failure text the
// wrapper puts in content as the row's readable body.
func updateCompaction(message, update *jsoncompat.Object) {
	if status := getDefault(update, "status", nil); jsoncompat.Truthy(status) {
		message.Set("status", statusMap(status))
	}
	if source := compactionSource(update); source != "" {
		message.Set("compactionSource", source)
	}
	if output := flattenContentText(update.MustGet("content")); output != "" {
		message.Set("output", output)
	}
}

// foldTerminalToolCall handles agents that report a result as a fresh
// tool_call with a new event id instead of tool_call_update. CodeBuddy carries
// the same command and description on both rows; only a unique pending match
// is safe to fold, so identical parallel calls remain separate.
func (v *View) foldTerminalToolCall(callID string, update *jsoncompat.Object) bool {
	status := statusMap(getDefault(update, "status", nil))
	if status != "completed" && status != "failed" {
		return false
	}
	if callID != "" && v.toolIndex[callID] != nil {
		v.apply("tool_call_update", update)
		return true
	}
	if callID == "" {
		return false
	}
	metadata := SubagentMeta(update.MustGet("rawInput"), "")
	description, _ := metadata.MustGet("subagentDescription").(string)
	command := CommandSummary(update.MustGet("rawInput"))
	prompt := subagentText(metadata)
	turn := v.currentTurn()
	if description == "" || command == "" && prompt == "" || turn == nil {
		return false
	}
	var pending *jsoncompat.Object
	for _, item := range messages(turn).Items {
		message := obj(item)
		if message == nil || message.MustGet("status") != "inProgress" ||
			message.MustGet("subagentDescription") != description {
			continue
		}
		// 与 apply 的正文取值保持一致：子 Agent 正文是完整任务 prompt，
		// 命令正文仍按首个空行截断比较。
		if prompt != "" {
			if message.MustGet("text") != prompt {
				continue
			}
		} else if toolCommandText(message.MustGet("text")) != command {
			continue
		}
		if pending != nil {
			return false
		}
		pending = message
	}
	if pending == nil {
		return false
	}
	v.toolIndex[callID] = pending
	v.apply("tool_call_update", update)
	return true
}

func (v *View) apply(kind string, update *jsoncompat.Object) {
	switch kind {
	case "user_message_chunk":
		turn := v.currentTurn()
		if turn != nil {
			for _, item := range messages(turn).Items {
				if message := obj(item); message != nil {
					if role, _ := message.MustGet("role").(string); role != "user" {
						if status, _ := turn.MustGet("status").(string); status == "inProgress" {
							turn.Set("status", "completed")
						}
						turn = nil
						break
					}
				}
			}
		}
		// kimi replays its <system-reminder> injections as user_message_chunk;
		// once stripped they carry no text and must not leave a blank bubble.
		// The turn close above still applies to empty chunks.
		text := Text(update.MustGet("content"))
		attachments := ContentAttachments(update.MustGet("content"))
		if text == "" && len(attachments) == 0 {
			break
		}
		if turn == nil {
			turn = v.newTurn(v.nextID("turn"), nil)
		}
		message := jsoncompat.NewObject()
		message.Set("id", v.nextID("user"))
		message.Set("kind", "userMessage")
		message.Set("role", "user")
		message.Set("text", text)
		for _, attachment := range attachments {
			appendAttachment(message, attachment)
		}
		messages(turn).Items = append(messages(turn).Items, message)
	case "agent_message_chunk":
		if text := Text(update.MustGet("content")); text != "" {
			message := v.assistantMessage(v.assistantTurn(), "agentMessage",
				"assistant", update.MustGet("messageId"),
				func(m *jsoncompat.Object) { m.Set("phase", "final") })
			previous, _ := message.MustGet("text").(string)
			message.Set("text", previous+text)
		}
		// Non-text blocks (persisted images, local resource links) become
		// row attachments the phone can preview; without this they used to
		// vanish entirely because Text() only reads the text field.
		for _, attachment := range ContentAttachments(update.MustGet("content")) {
			message := v.assistantMessage(v.assistantTurn(), "agentMessage",
				"assistant", update.MustGet("messageId"),
				func(m *jsoncompat.Object) { m.Set("phase", "final") })
			appendAttachment(message, attachment)
		}
	case "agent_thought_chunk":
		if text := Text(update.MustGet("content")); text != "" {
			message := v.assistantMessage(v.assistantTurn(), "agentThought",
				"activity", update.MustGet("messageId"),
				func(m *jsoncompat.Object) { m.Set("title", "思考摘要") })
			previous, _ := message.MustGet("text").(string)
			message.Set("text", previous+text)
		}
		for _, attachment := range ContentAttachments(update.MustGet("content")) {
			message := v.assistantMessage(v.assistantTurn(), "agentThought",
				"activity", update.MustGet("messageId"),
				func(m *jsoncompat.Object) { m.Set("title", "思考摘要") })
			appendAttachment(message, attachment)
		}
	case "tool_call":
		titleInput, _ := update.MustGet("title").(string)
		callID, _ := update.MustGet("toolCallId").(string)
		if v.foldTerminalToolCall(callID, update) {
			return
		}
		if isCompactionToolCall(update, titleInput) {
			v.compactionRow(callID, update)
			return
		}
		metadata := SubagentMeta(update.MustGet("rawInput"), titleInput)
		message := jsoncompat.NewObject()
		message.Set("id", v.nextID("tool"))
		message.Set("kind", "toolCall")
		message.Set("role", "activity")
		if toolKind, ok := update.MustGet("kind").(string); ok && toolKind != "" {
			message.Set("toolKind", toolKind)
		}
		message.Set("title", truthyOr(toolTitle(update),
			truthyOr(update.MustGet("kind"), "工具调用")))
		summary := QuestionSummary(update.MustGet("rawInput"))
		question := questionTitle(titleInput) || summary != ""
		if question && callID != "" {
			v.questionTools[callID] = true
			if summary != "" {
				v.questionInputs[callID] = update.MustGet("rawInput")
			}
		}
		text := summary
		if text == "" {
			text = CommandSummary(update.MustGet("rawInput"))
		}
		if prompt := subagentText(metadata); prompt != "" {
			text = prompt
		}
		message.Set("text", text)
		output := flattenContentText(update.MustGet("content"))
		if question {
			output = QuestionAnswers(update.MustGet("rawInput"), output)
		} else if subagentPromptEcho(metadata, output) {
			output = ""
		}
		message.Set("output", output)
		message.Set("status", statusMap(getDefault(update, "status", nil)))
		for _, key := range metadata.Keys() {
			value, _ := metadata.Get(key)
			message.Set(key, value)
		}
		if isSubagentCall(metadata) {
			message.Set("kind", "subagent")
		}
		appendContentAttachments(message, update.MustGet("content"))
		appendContentChanges(message, update.MustGet("content"), update.MustGet("rawInput"))
		messages(v.assistantTurn()).Items = append(messages(v.assistantTurn()).Items, message)
		if callID != "" {
			v.toolIndex[callID] = message
		}
	case "tool_call_update":
		callID, _ := update.MustGet("toolCallId").(string)
		message := v.toolIndex[callID]
		if message == nil || backgroundUpdate(message, callID, update) {
			return
		}
		if message.MustGet("kind") == "contextCompaction" {
			updateCompaction(message, update)
			return
		}
		if status := getDefault(update, "status", nil); jsoncompat.Truthy(status) {
			message.Set("status", statusMap(status))
		}
		if jsoncompat.Truthy(update.MustGet("backgroundTask")) {
			message.Set("backgroundTask", true)
			if summary, ok := update.MustGet("backgroundTaskSummary").(string); ok {
				message.Set("backgroundTaskSummary", summary)
			}
		}
		if toolKind, ok := update.MustGet("kind").(string); ok && toolKind != "" {
			message.Set("toolKind", toolKind)
		}
		if title := toolTitle(update); jsoncompat.Truthy(title) {
			message.Set("title", title)
		}
		fallbackTitle, _ := truthyOr(message.MustGet("title"), "").(string)
		metadata := SubagentMeta(update.MustGet("rawInput"),
			stringValue(truthyOr(update.MustGet("title"), fallbackTitle)))
		for _, key := range metadata.Keys() {
			value, _ := metadata.Get(key)
			message.Set(key, value)
		}
		if isSubagentCall(message) {
			message.Set("kind", "subagent")
		}
		summary := QuestionSummary(update.MustGet("rawInput"))
		if questionTitle(update.MustGet("title")) || summary != "" {
			v.questionTools[callID] = true
		}
		if summary != "" {
			message.Set("text", summary)
		} else if !v.questionTools[callID] {
			if command := CommandSummary(update.MustGet("rawInput")); command != "" {
				message.Set("text", command)
			}
		}
		if prompt := subagentText(message); prompt != "" {
			message.Set("text", prompt)
		}
		if v.questionTools[callID] {
			// 只显示回答本身；结果里给模型的说明不进卡片。
			input := update.MustGet("rawInput")
			if QuestionSummary(input) != "" {
				v.questionInputs[callID] = input
			} else {
				input = v.questionInputs[callID]
			}
			message.Set("output", QuestionAnswers(input, flattenContentText(update.MustGet("content"))))
		} else if output := flattenContentText(update.MustGet("content")); output != "" && !subagentPromptEcho(message, output) {
			message.Set("output", output)
		}
		appendContentAttachments(message, update.MustGet("content"))
		appendContentChanges(message, update.MustGet("content"), update.MustGet("rawInput"))
	case "plan_update":
		payload := obj(update.MustGet("plan"))
		if payload == nil {
			return
		}
		planID, _ := payload.MustGet("planId").(string)
		if planID == "" {
			return
		}
		content, _ := payload.MustGet("content").(string)
		v.trackPlan(planID, content)
		turn := v.assistantTurn()
		var plan *jsoncompat.Object
		for _, item := range messages(turn).Items {
			if message := obj(item); message != nil && message.MustGet("kind") == "plan" && message.MustGet("planId") == planID {
				plan = message
				break
			}
		}
		if plan == nil {
			plan = jsoncompat.NewObject()
			plan.Set("id", v.nextID("plan"))
			plan.Set("kind", "plan")
			plan.Set("role", "activity")
			plan.Set("title", "计划")
			plan.Set("planId", planID)
			messages(turn).Items = append(messages(turn).Items, plan)
		}
		plan.Set("text", content)
	case "plan_removed":
		planID, _ := update.MustGet("planId").(string)
		if planID == "" {
			return
		}
		for _, turn := range v.Turns {
			list := messages(turn)
			kept := list.Items[:0]
			for _, item := range list.Items {
				if message := obj(item); message != nil && message.MustGet("kind") == "plan" && message.MustGet("planId") == planID {
					continue
				}
				kept = append(kept, item)
			}
			list.Items = kept
		}
	case "plan":
		entries := &jsoncompat.Array{}
		if list := arr(truthyOr(update.MustGet("entries"), any(&jsoncompat.Array{}))); list != nil {
			for _, item := range list.Items {
				entry := jsoncompat.NewObject()
				if record := obj(item); record != nil {
					entry.Set("content", jsoncompat.PyStr(getDefault(record, "content", "")))
					status := "pending"
					if value := truthyOr(record.MustGet("status"), nil); value != nil {
						status = jsoncompat.PyStr(value)
					}
					entry.Set("status", status)
				} else {
					entry.Set("content", jsoncompat.PyStr(item))
					entry.Set("status", "pending")
				}
				entries.Items = append(entries.Items, entry)
			}
		}
		if len(entries.Items) == 0 {
			// The empty todo baseline is not content: never open a panel for
			// it; drop an existing one when the plan cleared.
			if turn := v.currentTurn(); turn != nil {
				list := messages(turn)
				kept := list.Items[:0]
				for _, item := range list.Items {
					if message := obj(item); message != nil {
						if kind, _ := message.MustGet("kind").(string); kind == "plan" {
							continue
						}
					}
					kept = append(kept, item)
				}
				list.Items = kept
			}
			return
		}
		turn := v.assistantTurn()
		var plan *jsoncompat.Object
		for _, item := range messages(turn).Items {
			if message := obj(item); message != nil {
				if messageKind, _ := message.MustGet("kind").(string); messageKind == "plan" {
					plan = message
					break
				}
			}
		}
		if plan == nil {
			plan = jsoncompat.NewObject()
			plan.Set("id", v.nextID("plan"))
			plan.Set("kind", "plan")
			plan.Set("role", "activity")
			plan.Set("title", "计划")
			messages(turn).Items = append(messages(turn).Items, plan)
		}
		plan.Set("entries", entries)
		texts := []string{}
		allCompleted := len(entries.Items) > 0
		for _, item := range entries.Items {
			entry := obj(item)
			status, _ := entry.MustGet("status").(string)
			content, _ := entry.MustGet("content").(string)
			mark, ok := planMarks[status]
			if !ok {
				mark = "○"
			}
			texts = append(texts, mark+" "+content)
			if status != "completed" {
				allCompleted = false
			}
		}
		plan.Set("text", joinLines(texts))
		if allCompleted {
			plan.Set("status", "completed")
		} else {
			plan.Set("status", nil)
		}
	case "usage_update":
		usage := jsoncompat.NewObject()
		usage.Set("used", update.MustGet("used"))
		usage.Set("size", update.MustGet("size"))
		v.Usage = usage
	case "session_info_update":
		if title, exists := update.Get("title"); exists {
			v.Title = title
		}
	case "available_commands_update":
		v.Commands = nil
		if list := arr(truthyOr(update.MustGet("availableCommands"),
			any(&jsoncompat.Array{}))); list != nil {
			for _, item := range list.Items {
				if command := obj(item); command != nil {
					if name, ok := command.MustGet("name").(string); ok && name != "" {
						v.Commands = append(v.Commands, command)
					}
				}
			}
		}
	case "current_mode_update":
		if v.ModeOption != "" {
			// Permission preset change, not a collaboration mode.
			return
		}
		if mode := getDefault(update, "currentModeId", nil); jsoncompat.Truthy(mode) {
			v.Mode = mode
		}
	case "config_option_update":
		if options := arr(update.MustGet("configOptions")); options != nil {
			for _, optionValue := range options.Items {
				v.applyConfigOption(obj(optionValue))
			}
		} else if option := obj(update.MustGet("configOption")); option != nil {
			v.applyConfigOption(option)
		}
	}
}

// flattenContentText flattens tool content to text while skipping blocks
// that become attachments or structured change entries: their JSON form is
// preview noise, and before media persistence their inline base64 flooded
// the output text.
func flattenContentText(content any) string {
	list := arr(content)
	if list == nil {
		return FlattenOutput(content)
	}
	kept := &jsoncompat.Array{}
	for _, item := range list.Items {
		block := obj(item)
		if blockAttachment(block) != nil || diffBlock(block) != nil || (block != nil && block.MustGet("type") == "image") {
			continue
		}
		kept.Items = append(kept.Items, item)
	}
	return FlattenOutput(kept)
}

// appendContentAttachments extracts previewable non-text blocks from a
// tool_call content array onto the tool row's message.
func appendContentAttachments(message *jsoncompat.Object, content any) {
	for _, attachment := range ContentAttachments(content) {
		appendAttachment(message, attachment)
	}
}

// ContentAttachments extracts local image/resource references from content
// blocks, including migration wrappers used in live and native history.
func ContentAttachments(content any) []*jsoncompat.Object {
	var result []*jsoncompat.Object
	switch value := content.(type) {
	case *jsoncompat.Array:
		for _, item := range value.Items {
			result = append(result, ContentAttachments(item)...)
		}
	case *jsoncompat.Object:
		if attachment := blockAttachment(value); attachment != nil {
			return []*jsoncompat.Object{attachment}
		}
		if kind, _ := value.MustGet("type").(string); kind == "image" || kind == "resource_link" {
			return nil
		}
		for _, key := range []string{"content", "message", "data"} {
			if nested, ok := value.Get(key); ok {
				result = append(result, ContentAttachments(nested)...)
			}
		}
	}
	return result
}

// blockAttachment converts one non-text content block into a row attachment:
// image blocks carry a gateway-persisted local path (acpruntime rewrites
// inline base64 before the view sees them); resource_link blocks reference
// local files. Text, remote and path-less blocks return nil.
func blockAttachment(block *jsoncompat.Object) *jsoncompat.Object {
	if block == nil {
		return nil
	}
	blockType, _ := block.MustGet("type").(string)
	switch blockType {
	case "image":
		path, _ := block.MustGet("path").(string)
		if path == "" {
			return nil
		}
		attachment := jsoncompat.NewObject()
		attachment.Set("type", "localImage")
		attachment.Set("path", path)
		attachment.Set("name", attachmentName(block, path))
		return attachment
	case "resource_link":
		uri, _ := block.MustGet("uri").(string)
		if uri == "" {
			return nil
		}
		path := localFilePath(uri)
		if path == "" {
			return nil
		}
		attachment := jsoncompat.NewObject()
		attachment.Set("type", "file")
		attachment.Set("path", path)
		attachment.Set("name", attachmentName(block, path))
		return attachment
	}
	return nil
}

func attachmentName(block *jsoncompat.Object, path string) string {
	if name, _ := block.MustGet("name").(string); name != "" {
		return name
	}
	return filepath.Base(path)
}

// localFilePath unwraps file:// URIs (the only resource links with a local
// preview); anything remote returns "".
func localFilePath(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return ""
	}
	if parsed.Host != "" && parsed.Host != "localhost" {
		return ""
	}
	if decoded, err := url.PathUnescape(parsed.Path); err == nil && decoded != "" {
		return decoded
	}
	return ""
}

// appendAttachment adds one attachment entry unless the message already
// carries the same path (streamed chunks may repeat a block).
func appendAttachment(message *jsoncompat.Object, attachment *jsoncompat.Object) {
	path, _ := attachment.MustGet("path").(string)
	list, _ := message.MustGet("attachments").(*jsoncompat.Array)
	if list == nil {
		list = &jsoncompat.Array{}
		message.Set("attachments", list)
	} else if path != "" {
		for _, item := range list.Items {
			if existing := obj(item); existing != nil {
				if existingPath, _ := existing.MustGet("path").(string); existingPath == path {
					return
				}
			}
		}
	}
	list.Items = append(list.Items, attachment)
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func statusMap(status any) any {
	if text, ok := status.(string); ok {
		if mapped, exists := toolStatus[text]; exists {
			return mapped
		}
	}
	return status
}

func joinLines(parts []string) string {
	result := ""
	for i, part := range parts {
		if i > 0 {
			result += "\n"
		}
		result += part
	}
	return result
}
