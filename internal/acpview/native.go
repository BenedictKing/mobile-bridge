package acpview

import "github.com/BenedictKing/mobile-bridge/internal/jsoncompat"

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
	// Usage is the context usage ({used,size}) the store itself records, when
	// the reader can derive it; nil leaves the gauge to live updates/ledger.
	Usage *jsoncompat.Object
}

// nativeUsageSource tags a gauge value read from the agent's transcript so a
// later transcript read may refresh it while a live usage_update is kept.
const nativeUsageSource = "transcript"

// ApplyNativeUsage folds the transcript's context usage into the view. A live
// usage_update stays authoritative; the transcript value only fills a blank
// gauge, replaces a ledger replay (stale) or refreshes an earlier transcript
// reading, so a reopened chat shows its real context instead of "—".
func (v *View) ApplyNativeUsage(snapshot *NativeSnapshot) bool {
	if v == nil || snapshot == nil || snapshot.Usage == nil {
		return false
	}
	if v.Usage != nil {
		current, _ := v.Usage.(*jsoncompat.Object)
		if current == nil || (current.MustGet("stale") != true && current.MustGet("source") != nativeUsageSource) {
			return false
		}
	}
	usage, _ := jsoncompat.Clone(snapshot.Usage).(*jsoncompat.Object)
	if usage == nil {
		return false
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
