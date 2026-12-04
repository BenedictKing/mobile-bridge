package httpd

import (
	"errors"
	"net/http"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
)

const codexTeamMemberOnly = "Codex 仅支持普通成员角色"

func (s *Server) codexTeamMemberSupported() bool {
	return codex.CLISupported() && s.Codex != nil && s.Creations != nil && s.Queue != nil
}

// Only threads created for teams are resolved as Codex team sessions.
func (s *Server) teamCodexSession(id string) *creationEntry {
	if !s.codexTeamMemberSupported() || !s.Codex.IsCLI(id) || s.hiddenSession(id) {
		return nil
	}
	return s.Creations.teamCodexTarget(id)
}

func (s *Server) createTeamCodexSession(requestID, cwd, title string) (string, int, error) {
	id, err := s.Codex.CreateConversation(cwd, title)
	if err != nil {
		// An uncertain create keeps its claim, as with ordinary Codex chats.
		return "", http.StatusConflict, err
	}
	if err := s.Creations.complete(requestID, id); err != nil {
		return "", http.StatusServiceUnavailable, err
	}
	s.Codex.RegisterCLI(id, cwd)
	return id, 0, nil
}

type teamCodexSession struct {
	bridge *codex.Bridge
	id     string
}

func (s teamCodexSession) Snapshot() *jsoncompat.Object {
	state, _, connected, _ := s.bridge.Snapshot(s.id)
	if state == nil {
		return jsoncompat.NewObject()
	}
	return model.NormalizeState(state, connected)
}

func (s teamCodexSession) Sequence() int {
	sequence, _, _ := s.bridge.Revision(s.id)
	return sequence
}

func (s teamCodexSession) WaitAfter(sequence int, timeout time.Duration) {
	current, changed, _ := s.bridge.Revision(s.id)
	if current != sequence {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-changed:
	case <-timer.C:
	}
}

func (s teamCodexSession) CancelTurnWithin(turnID string, timeout time.Duration) error {
	if _, err := s.bridge.Interrupt(s.id, turnID); err != nil {
		return err
	}
	if timeout <= 0 {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		sequence := s.Sequence()
		turns, _ := s.Snapshot().MustGet("turns").(*jsoncompat.Array)
		if turns != nil {
			for _, item := range turns.Items {
				turn, _ := item.(*jsoncompat.Object)
				if turn != nil && stringField(turn, "id") == turnID {
					switch stringField(turn, "status") {
					case "completed", "failed", "interrupted":
						return nil
					}
				}
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errors.New("上一任务仍在停止，请稍后重试")
		}
		s.WaitAfter(sequence, remaining)
	}
}

func (s teamCodexSession) Respond(requestID string, response *jsoncompat.Object, commandIDs ...string) error {
	_, err := s.bridge.Respond(s.id, requestID, response, commandIDs...)
	return err
}
