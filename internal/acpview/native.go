package acpview

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// NativeSnapshot is one read of an agent's own session store:
// the visible conversation as view-shaped turns plus the session
// title. It is applied wholesale so the view never has to reconcile two
// sources by message id.
type NativeSnapshot struct {
	Title  string
	Model  any
	Effort any
	Turns  []*jsoncompat.Object
	// TurnOrigins preserves provider provenance in turn order for reconciliation.
	TurnOrigins []string
	// Usage is the context usage the store itself records: "used", plus
	// "size" when the store knows the model's window. nil leaves the gauge to
	// live updates and the ledger.
	Usage *jsoncompat.Object
	// Background lists work that runs beside the turns and has no outcome
	// yet. The agent's process owns it: closing the process cuts it off.
	Background []BackgroundWork
	// Questions lists what the agent's own client is waiting for the person to
	// answer or approve right now (see NewDesktopQuestion and NewDesktopPlan).
	// Only that client can take the answer.
	Questions []*jsoncompat.Object
}

// BackgroundWork is one piece of unfinished background work.
type BackgroundWork struct {
	StartedAt time.Time
	// Until is when the work can no longer be running, even if nothing reports
	// its end. Zero means it showed a recent sign of life.
	Until time.Time
}

// RowTimeKey holds a message's own time (epoch ms). It places rows that arrive
// from another source, such as finished sub-agents, inside the conversation;
// the timeline projection does not copy it to clients.
const RowTimeKey = "at"

// MethodDesktopQuestion marks a request card that shows a question, or a plan
// to approve, put to the person by the agent's own client. It is display-only: the gateway holds no channel to
// that client, so the card carries no request the agent would accept a reply to.
const MethodDesktopQuestion = "desktop/question"

// NewDesktopQuestion builds the display-only card for an AskUserQuestion input,
// or nil when the input holds no readable question.
func NewDesktopQuestion(id string, input any) *jsoncompat.Object {
	root := obj(input)
	if root == nil {
		return nil
	}
	list := arr(root.MustGet("questions"))
	if list == nil {
		return nil
	}
	text := func(from *jsoncompat.Object, key string) string {
		value, _ := from.MustGet(key).(string)
		return strings.TrimSpace(value)
	}
	questions := &jsoncompat.Array{}
	for _, value := range list.Items {
		source := obj(value)
		if source == nil {
			continue
		}
		title, header := text(source, "question"), text(source, "header")
		if title == "" {
			title, header = header, ""
		}
		if title == "" {
			continue
		}
		options := &jsoncompat.Array{}
		if choices := arr(source.MustGet("options")); choices != nil {
			for _, value := range choices.Items {
				choice := obj(value)
				if choice == nil || text(choice, "label") == "" {
					continue
				}
				option := jsoncompat.NewObject()
				option.Set("label", text(choice, "label"))
				option.Set("description", text(choice, "description"))
				options.Items = append(options.Items, option)
			}
		}
		question := jsoncompat.NewObject()
		question.Set("header", header)
		question.Set("question", title)
		question.Set("multiSelect", source.MustGet("multiSelect") == true)
		question.Set("options", options)
		questions.Items = append(questions.Items, question)
	}
	if len(questions.Items) == 0 {
		return nil
	}
	params := jsoncompat.NewObject()
	params.Set("question", true)
	params.Set("questions", questions)
	return desktopCard(id, params)
}

// NewDesktopPlan builds the display-only card for a plan waiting for approval,
// or nil when the ExitPlanMode input holds no plan text.
func NewDesktopPlan(id string, input any) *jsoncompat.Object {
	plan := permissionPlanInput(input)
	if plan == nil {
		return nil
	}
	params := jsoncompat.NewObject()
	params.Set("planContent", plan.MustGet("plan"))
	if allowed := arr(plan.MustGet("allowedPrompts")); allowed != nil && len(allowed.Items) > 0 {
		params.Set("allowedPrompts", jsoncompat.Clone(allowed))
	}
	return desktopCard(id, params)
}

func desktopCard(id string, params *jsoncompat.Object) *jsoncompat.Object {
	card := jsoncompat.NewObject()
	card.Set("id", id)
	card.Set("method", MethodDesktopQuestion)
	card.Set("supported", false)
	card.Set("params", params)
	return card
}

// SyncQuestions makes the desktop question cards match a store read, leaving
// the agent's own requests alone. It reports whether any card changed.
func (v *View) SyncQuestions(snapshot *NativeSnapshot) bool {
	if v == nil || snapshot == nil {
		return false
	}
	kept, shown := []*jsoncompat.Object{}, []*jsoncompat.Object{}
	for _, request := range v.Requests {
		if request.MustGet("method") == MethodDesktopQuestion {
			shown = append(shown, request)
		} else {
			kept = append(kept, request)
		}
	}
	same := len(shown) == len(snapshot.Questions)
	for index := 0; same && index < len(shown); index++ {
		same = valueEqual(shown[index], snapshot.Questions[index])
	}
	if same {
		return false
	}
	for _, question := range snapshot.Questions {
		if cloned, _ := jsoncompat.Clone(question).(*jsoncompat.Object); cloned != nil {
			kept = append(kept, cloned)
		}
	}
	v.Requests = kept
	return true
}

// nativeUsageSource tags a gauge value read from the agent's transcript so a
// later transcript read may refresh it while a live usage_update is kept.
const nativeUsageSource = "transcript"

// ApplyNativeUsage folds the transcript's context usage into the view. A live
// usage_update stays authoritative; the transcript value only fills a blank
// gauge, replaces a ledger replay (stale), a used=0 placeholder some agents
// send on load, or an earlier transcript reading — so a reopened chat shows
// its real context instead of "—". A transcript without a window borrows the
// session's last known size, else fallbackSize (the agent's latest recorded
// window); a borrowed size marks the value estimated.
func (v *View) ApplyNativeUsage(snapshot *NativeSnapshot, fallbackSize func() json.Number) bool {
	if v == nil || snapshot == nil || snapshot.Usage == nil || !positiveNumber(snapshot.Usage.MustGet("used"), true) {
		return false
	}
	current, _ := v.Usage.(*jsoncompat.Object)
	if v.Usage != nil {
		if current == nil {
			return false
		}
		replaceable := current.MustGet("stale") == true || current.MustGet("source") == nativeUsageSource ||
			!positiveNumber(current.MustGet("used"), false)
		if !replaceable {
			return false
		}
	}
	usage, _ := jsoncompat.Clone(snapshot.Usage).(*jsoncompat.Object)
	if usage == nil {
		return false
	}
	if !positiveNumber(usage.MustGet("size"), false) {
		var size any
		if current != nil && positiveNumber(current.MustGet("size"), false) {
			size = current.MustGet("size")
		} else if fallbackSize != nil {
			if fallback := fallbackSize(); positiveNumber(fallback, false) {
				size = fallback
			}
		}
		if size == nil {
			return false
		}
		usage.Set("size", size)
		usage.Set("estimated", true)
	}
	usage.Delete("stale")
	usage.Set("source", nativeUsageSource)
	if current, _ := v.Usage.(*jsoncompat.Object); current != nil &&
		string(jsoncompat.EncodeCompact(current)) == string(jsoncompat.EncodeCompact(usage)) {
		return false
	}
	v.Usage = usage
	return true
}

// positiveNumber reports a usable gauge number: > 0, or >= 0 with allowZero.
func positiveNumber(value any, allowZero bool) bool {
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	parsed, err := number.Float64()
	if err != nil {
		return false
	}
	return parsed > 0 || (allowZero && parsed == 0)
}

// LastTurnInProgress reports whether the final entry in the native snapshot is running.
func (s *NativeSnapshot) LastTurnInProgress() bool {
	if s == nil || len(s.Turns) == 0 {
		return false
	}
	last := s.Turns[len(s.Turns)-1]
	return last != nil && last.MustGet("status") == "inProgress"
}

// ApplyNative replaces the visible turns with a native snapshot and mirrors
// the tip's status onto the view. A snapshot without turns is a no-op so
// pollers do not signal empty sessions.
func (v *View) ApplyNative(snapshot *NativeSnapshot) bool {
	if v == nil || snapshot == nil || len(snapshot.Turns) == 0 {
		return false
	}
	turns := make([]*jsoncompat.Object, 0, len(snapshot.Turns))
	for _, turn := range snapshot.Turns {
		if turn == nil {
			continue
		}
		cloned, _ := jsoncompat.Clone(turn).(*jsoncompat.Object)
		if cloned != nil {
			turns = append(turns, cloned)
		}
	}
	if len(turns) == 0 {
		return false
	}
	if snapshot.Title != "" {
		v.Title = snapshot.Title
	}
	if snapshot.Model != nil && snapshot.Model != "" {
		v.Model = snapshot.Model
	}
	if snapshot.Effort != nil && snapshot.Effort != "" {
		v.Thinking = snapshot.Effort
	}
	v.Turns = turns
	v.Status = "idle"
	if status, _ := turns[len(turns)-1].MustGet("status").(string); status == "inProgress" {
		v.Status = "active"
	}
	return true
}

// TipTurn returns the last turn without cloning it.
func (v *View) TipTurn() *jsoncompat.Object {
	if v == nil {
		return nil
	}
	return v.currentTurn()
}

// NativeUsage builds a NativeSnapshot.Usage. A size <= 0 omits the window so
// the runtime can borrow one; a negative count yields nil.
func NativeUsage(used, size int64) *jsoncompat.Object {
	if used < 0 {
		return nil
	}
	usage := jsoncompat.NewObject()
	usage.Set("used", jsoncompat.Num64(used))
	if size > 0 {
		usage.Set("size", jsoncompat.Num64(size))
	}
	return usage
}

// NumberSum adds the integer fields of object named by keys; ok reports
// whether any of them was a number.
func NumberSum(object *jsoncompat.Object, keys ...string) (sum int64, ok bool) {
	if object == nil {
		return 0, false
	}
	for _, key := range keys {
		number, isNumber := object.MustGet(key).(json.Number)
		if !isNumber {
			continue
		}
		if value, err := number.Int64(); err == nil {
			sum += value
			ok = true
		}
	}
	return sum, ok
}
