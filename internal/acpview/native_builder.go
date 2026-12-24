package acpview

import (
	"fmt"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// NativeBuilder folds persisted user/assistant/tool events into the same turn
// shape used by live ACP updates. It has no transport or process side effects.
type NativeBuilder struct {
	view     *View
	agent    int
	awaiting bool
	// cut marks a turn whose reply never came (see Interrupt).
	cut       bool
	hasTurn   bool
	lastTitle string
}

func NewNativeBuilder(sessionID string) *NativeBuilder {
	return &NativeBuilder{view: NewView(sessionID, nil, nil, func() float64 { return 0 })}
}

func (b *NativeBuilder) User(text string, attachments ...*jsoncompat.Object) {
	if text == "" && len(attachments) == 0 {
		return
	}
	if b.hasTurn {
		b.view.EndTurn(b.settleReason())
	}
	b.view.BeginTurn(text, attachments...)
	b.hasTurn = true
	b.awaiting = true
	b.cut = false
}

// Interrupt records that the agent process went away while the turn was still
// owed a reply. The turn settles as interrupted once it is folded, unless
// later output shows it went on; a turn already answered keeps its outcome.
func (b *NativeBuilder) Interrupt() {
	if b.awaiting {
		b.awaiting, b.cut = false, true
	}
}

func (b *NativeBuilder) settleReason() string {
	if b.cut {
		return "cancelled"
	}
	return "end_turn"
}

// SteerUser records a message the person typed while the turn was running.
// The agent delivered it inside the current turn, so the row joins that turn
// at its arrival position instead of ending it and starting a new one.
func (b *NativeBuilder) SteerUser(text string, attachments ...*jsoncompat.Object) {
	if text == "" && len(attachments) == 0 {
		return
	}
	if b.view.currentTurn() == nil {
		b.User(text, attachments...)
		return
	}
	b.view.SteerUser(text, attachments...)
	b.hasTurn = true
}

// UserCommand starts a turn for a slash command the user ran in the agent's
// own client. The text stays the command as typed for clients that only read
// text; slashCommand carries name and args so the timeline can style it.
func (b *NativeBuilder) UserCommand(name, args string) {
	if name == "" {
		return
	}
	text := name
	if args != "" {
		text += " " + args
	}
	b.User(text)
	turn := b.view.currentTurn()
	if turn == nil {
		return
	}
	items := messages(turn).Items
	if len(items) == 0 {
		return
	}
	message, _ := items[len(items)-1].(*jsoncompat.Object)
	if message == nil {
		return
	}
	command := jsoncompat.NewObject()
	command.Set("name", name)
	if args != "" {
		command.Set("args", args)
	}
	message.Set("slashCommand", command)
}

func (b *NativeBuilder) Agent(text string) {
	if text == "" {
		return
	}
	content := jsoncompat.NewObject()
	content.Set("type", "text")
	content.Set("text", text)
	b.AgentContent(content)
}

// AgentContent preserves image attachments in native assistant messages.
func (b *NativeBuilder) AgentContent(content any) {
	if Text(content) == "" && len(ContentAttachments(content)) == 0 {
		return
	}
	b.agent++
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "agent_message_chunk")
	update.Set("messageId", fmt.Sprintf("native-agent-%d", b.agent))
	update.Set("content", content)
	b.view.OnUpdate(update)
	b.hasTurn = true
	b.awaiting, b.cut = false, false
}

func (b *NativeBuilder) Thought(text string) {
	if text == "" {
		return
	}
	b.agent++
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "agent_thought_chunk")
	update.Set("messageId", fmt.Sprintf("native-thought-%d", b.agent))
	content := jsoncompat.NewObject()
	content.Set("type", "text")
	content.Set("text", text)
	update.Set("content", content)
	b.view.OnUpdate(update)
	b.hasTurn = true
}

func (b *NativeBuilder) Tool(id, name string, input any) {
	b.TypedTool(id, name, "", input)
}

// TypedTool records a tool call with the ACP tool kind (execute, read, edit…)
// that a live adapter would report. Without the kind a rebuilt history row
// loses the command card, exit badge and file target the live row showed.
func (b *NativeBuilder) TypedTool(id, title, kind string, input any) {
	if id == "" {
		return
	}
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "tool_call")
	update.Set("toolCallId", id)
	update.Set("title", title)
	if kind != "" {
		update.Set("kind", kind)
	}
	update.Set("rawInput", input)
	update.Set("status", "in_progress")
	b.view.OnUpdate(update)
	b.hasTurn = true
	b.awaiting, b.cut = true, false
}

func (b *NativeBuilder) ToolResult(id string, content any, failed bool) {
	if id == "" {
		return
	}
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "tool_call_update")
	update.Set("toolCallId", id)
	if failed {
		update.Set("status", "failed")
	} else {
		update.Set("status", "completed")
	}
	if list, ok := content.(*jsoncompat.Array); ok {
		update.Set("content", list)
	} else {
		block := jsoncompat.NewObject()
		block.Set("type", "text")
		block.Set("text", Text(content))
		update.Set("content", &jsoncompat.Array{Items: []any{block}})
	}
	b.view.OnUpdate(update)
}

func (b *NativeBuilder) BackgroundTask(id, status, summary string) {
	if id == "" {
		return
	}
	content := jsoncompat.NewObject()
	content.Set("type", "text")
	content.Set("text", summary)
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "tool_call_update")
	update.Set("toolCallId", id)
	update.Set("status", status)
	update.Set("backgroundTask", true)
	update.Set("backgroundTaskSummary", summary)
	update.Set("content", &jsoncompat.Array{Items: []any{content}})
	b.view.OnUpdate(update)
}

// BackgroundAgent reports a sub-agent that runs beside the turn. Its row keeps
// the sub-agent's card; output, when known, is what the agent answered.
func (b *NativeBuilder) BackgroundAgent(id, status, output string) {
	if id == "" {
		return
	}
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", "tool_call_update")
	update.Set("toolCallId", id)
	update.Set("status", status)
	if output != "" {
		content := jsoncompat.NewObject()
		content.Set("type", "text")
		content.Set("text", output)
		update.Set("content", &jsoncompat.Array{Items: []any{content}})
	}
	b.view.OnUpdate(update)
}

// Workflow reports a run of many agents that goes on beside the turn. card is
// what the row shows about it (see workflowRow), output says why it failed, and
// taskID is as for BackgroundTaskSource.
func (b *NativeBuilder) Workflow(id, status, taskID string, card *jsoncompat.Object, output string) {
	message := b.view.toolIndex[id]
	if message == nil {
		return
	}
	workflowRow(message, card)
	message.Set("status", statusMap(status))
	message.Set("output", output)
	message.Set(backgroundKey, id)
	message.Set("backgroundTaskId", taskID)
}

// BackgroundTaskSource marks a row as background work, so a later read can
// update it in place (see View.SyncBackground). taskID, when its progress is
// readable, is the agent's own id a client asks the gateway with; where the
// progress lives stays server-side.
func (b *NativeBuilder) BackgroundTaskSource(id, taskID string) {
	message := b.view.toolIndex[id]
	if message == nil {
		return
	}
	message.Set(backgroundKey, id)
	if taskID != "" {
		message.Set("backgroundTaskId", taskID)
	}
}

// BeginBackgroundTask adds a task launched by the native client outside a tool call.
func (b *NativeBuilder) BeginBackgroundTask(id, summary string) {
	row := b.Activity("backgroundTask", "后台任务", "inProgress", summary)
	b.view.toolIndex[id] = row
	b.BackgroundTask(id, "in_progress", summary)
}

// Activity appends a settled, non-tool activity row (context compaction, local
// command output) to the current turn without changing whether a reply is due.
func (b *NativeBuilder) Activity(kind, title, status, text string) *jsoncompat.Object {
	if text == "" {
		return nil
	}
	turn := b.view.currentTurn()
	if turn == nil {
		turn = b.view.newTurn(b.view.nextID("turn"), nil)
	}
	message := jsoncompat.NewObject()
	message.Set("id", b.view.nextID("activity"))
	message.Set("kind", kind)
	message.Set("role", "activity")
	message.Set("title", title)
	message.Set("status", status)
	message.Set("text", text)
	messages(turn).Items = append(messages(turn).Items, message)
	b.hasTurn = true
	return message
}

func (b *NativeBuilder) SetModel(model string) {
	if model != "" {
		b.view.Model = model
	}
}

func (b *NativeBuilder) SetTitle(title string) {
	b.lastTitle = title
}

func (b *NativeBuilder) Title() string { return b.lastTitle }

func (b *NativeBuilder) HasTurns() bool { return b.hasTurn && len(b.view.Turns) > 0 }

func (b *NativeBuilder) End(reason string) {
	switch reason {
	case "failed", "blocked":
		if turn := b.view.currentTurn(); turn != nil {
			turn.Set("status", "failed")
		}
		b.view.Status = "idle"
	case "cancelled":
		b.view.EndTurn("cancelled")
	default:
		b.view.EndTurn("end_turn")
	}
	b.awaiting, b.cut = false, false
}

func (b *NativeBuilder) Snapshot(stale bool) *NativeSnapshot {
	if !b.hasTurn || len(b.view.Turns) == 0 {
		return nil
	}
	if b.awaiting && !stale {
		b.view.Status = "active"
	} else if b.awaiting {
		b.view.EndTurn("cancelled")
	} else {
		b.view.EndTurn(b.settleReason())
	}
	return &NativeSnapshot{Title: b.lastTitle, Model: b.view.Model, Turns: b.view.Turns}
}
