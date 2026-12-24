package acpview

import (
	"bytes"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// backgroundKey holds the launching tool call's id on rows whose work runs
// beside the turn. Live rows and rows rebuilt from the transcript carry the
// same id, which is how SyncBackground pairs them. The timeline does not
// forward it.
const backgroundKey = "backgroundCallId"

// BackgroundLaunchNote is what a command card says while its command runs on.
const BackgroundLaunchNote = "命令已转入后台，Claude 将在完成后继续。"

// backgroundUpdate folds a live claude-agent-acp update of a call that only
// launched background work. The adapter reports such a call as completed the
// moment the launch succeeds; the structured tool response, sent separately
// and in either order, tells that the work itself goes on. It reports whether
// the update was consumed.
func backgroundUpdate(message *jsoncompat.Object, callID string, update *jsoncompat.Object) bool {
	meta := obj(update.MustGet("_meta"))
	if meta == nil {
		return false
	}
	claudeCode := obj(meta.MustGet("claudeCode"))
	if claudeCode == nil {
		return false
	}
	if message.MustGet(backgroundKey) != nil {
		// The launch receipt says nothing about the work; its outcome comes
		// from the transcript.
		return true
	}
	response := obj(claudeCode.MustGet("toolResponse"))
	if response == nil {
		return false
	}
	switch {
	case response.MustGet("taskType") == "local_workflow",
		claudeCode.MustGet("toolName") == "Workflow" && response.MustGet("status") == "async_launched":
		// Some adapter versions forward only the status; the transcript read
		// fills in the rest.
		card := jsoncompat.NewObject()
		name, _ := response.MustGet("workflowName").(string)
		description, _ := response.MustGet("summary").(string)
		card.Set("name", name)
		card.Set("description", description)
		workflowRow(message, card)
		message.Set("output", "")
	case response.MustGet("isAsync") == true:
		message.Set("output", "")
	case jsoncompat.Truthy(response.MustGet("backgroundTaskId")):
		message.Set("backgroundTask", true)
		message.Set("backgroundTaskSummary", BackgroundLaunchNote)
	default:
		return false
	}
	message.Set(backgroundKey, callID)
	message.Set("status", "inProgress")
	return true
}

// workflowRow turns a tool row into the card of a workflow run. The call's
// input is a whole script, so the row shows the run's description instead.
func workflowRow(message, card *jsoncompat.Object) {
	message.Set("title", "Workflow")
	message.Set("text", card.MustGet("description"))
	message.Set("workflow", card)
}

// backgroundRows visits every row whose work runs beside its turn.
func backgroundRows(turns []*jsoncompat.Object, visit func(key string, row *jsoncompat.Object)) {
	for _, turn := range turns {
		if turn == nil {
			continue
		}
		list, _ := turn.MustGet("messages").(*jsoncompat.Array)
		if list == nil {
			continue
		}
		for _, item := range list.Items {
			row := obj(item)
			if row == nil {
				continue
			}
			if key, _ := row.MustGet(backgroundKey).(string); key != "" {
				visit(key, row)
			}
		}
	}
}

// BackgroundOpen reports whether some background work has no outcome yet.
func (v *View) BackgroundOpen() bool {
	open := false
	backgroundRows(v.Turns, func(_ string, row *jsoncompat.Object) {
		status, _ := row.MustGet("status").(string)
		open = open || status == "inProgress" || status == "outcome_unknown"
	})
	return open
}

// SyncBackground copies the state of background work from a transcript read
// onto the rows already shown. Background work outlives its turn, so this
// applies even while the live view, not the transcript, owns the conversation.
func (v *View) SyncBackground(snapshot *NativeSnapshot) bool {
	if v == nil || snapshot == nil {
		return false
	}
	latest := map[string]*jsoncompat.Object{}
	backgroundRows(snapshot.Turns, func(key string, row *jsoncompat.Object) { latest[key] = row })
	if len(latest) == 0 {
		return false
	}
	changed := false
	backgroundRows(v.Turns, func(key string, row *jsoncompat.Object) {
		source := latest[key]
		if source == nil {
			return
		}
		fields := []string{"status", "output", "backgroundTask", "backgroundTaskSummary", "backgroundTaskId"}
		if source.MustGet("workflow") != nil {
			fields = append(fields, "title", "text", "workflow")
		}
		for _, field := range fields {
			value, ok := source.Get(field)
			if !ok {
				continue
			}
			if current, exists := row.Get(field); exists && sameValue(current, value) {
				continue
			}
			row.Set(field, value)
			changed = true
		}
	})
	return changed
}

// sameValue compares scalars directly and objects by content: every transcript
// read builds its objects anew.
func sameValue(a, b any) bool {
	left, right := obj(a), obj(b)
	if left == nil || right == nil {
		return a == b
	}
	return bytes.Equal(jsoncompat.EncodeCompact(left), jsoncompat.EncodeCompact(right))
}
