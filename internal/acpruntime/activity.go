package acpruntime

import (
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

// ActivitySnapshot is the lightweight list view; it does not clone the transcript.
type ActivitySnapshot struct {
	Connected                           bool
	Status, TurnID, TurnStatus, TurnKey string
	PendingRequests                     int
	Recency                             int64
}

func activityTurnKey(turn *jsoncompat.Object) string {
	if turn == nil {
		return ""
	}
	id, _ := turn.MustGet("id").(string)
	if id == "" {
		return ""
	}
	return id + ":" + jsoncompat.PyStr(turn.MustGet("startedAt"))
}

func (s *Session) baselineActivity() {
	s.mu.Lock()
	defer s.mu.Unlock()
	tip := s.View.TipTurn()
	switch turnStatusOf(tip) {
	case "completed", "failed", "interrupted":
		s.activityBaseline = activityTurnKey(tip)
	}
}

// Activity reports new turns after the initial replay. A terminal turn seen
// during load is history even if its synthetic id differs from the live id
// that was previously recorded. An active tip can still settle after load.
func (s *Session) Activity() ActivitySnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := ActivitySnapshot{Connected: !s.closed, Status: s.View.Status, PendingRequests: len(s.View.Requests)}
	if !s.lastInteraction.IsZero() {
		result.Recency = s.lastInteraction.UnixMilli()
	}
	tip := s.View.TipTurn()
	if key := activityTurnKey(tip); key != "" && key != s.activityBaseline {
		if s.activityEpoch == "" {
			s.activityEpoch = uuid.NewString()
		}
		result.TurnID, _ = tip.MustGet("id").(string)
		result.TurnStatus = turnStatusOf(tip)
		// ACP assigns synthetic turn ids. Scope activity keys to the handle so
		// a new live turn cannot collide with one from another connection.
		result.TurnKey = s.activityEpoch + ":" + key
	}
	return result
}
