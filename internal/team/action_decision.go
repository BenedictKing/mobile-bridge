package team

// action_decision.go 是 Lead 动作的用户确认入口：团队关闭自动派发时，
// delegate/request_context 动作停在 proposed（待确认预览）。用户可逐条批准
// （action_approved，执行闸门对该动作打开，调度循环下一轮执行并照常校验）
// 或拒绝（action_rejected，source=user）。Run 结束后预览作废，不再接受决定。

import (
	"errors"
	"fmt"
	"strings"
)

// ErrActionNotPending 表示动作已执行、已拒绝或已批准，不能再次决定（HTTP 409）。
var ErrActionNotPending = errors.New("动作已处理，请刷新")

// DecideAction 批准或拒绝一条待确认的 Lead 动作，返回最新 Run 快照。重复批准
// 同一动作幂等返回；拒绝可附原因（截断到 200 字）。
func (s *Service) DecideAction(runID, actionKey string, approve bool, reason string) (*Run, error) {
	if strings.TrimSpace(actionKey) == "" {
		return nil, fmt.Errorf("%w: 缺少动作标识", ErrNotFound)
	}
	state := s.stateFor(runID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var decisionErr error
	changed := false
	err := s.commitRun(runID, func(fresh *Run) ([]*Event, bool) {
		decisionErr, changed = nil, false
		if terminalRun(fresh.Status) {
			decisionErr = fmt.Errorf("%w: 当前状态 %s，未执行的动作预览已作废", ErrRunFinished, fresh.Status)
			return nil, false
		}
		var action *Action
		for i := range fresh.PendingActions {
			if fresh.PendingActions[i].ActionKey == actionKey {
				action = &fresh.PendingActions[i]
				break
			}
		}
		if action == nil {
			decisionErr = fmt.Errorf("%w: 动作 %s", ErrNotFound, actionKey)
			return nil, false
		}
		if action.Status != ActionStatusProposed {
			decisionErr = ErrActionNotPending
			return nil, false
		}
		if approve {
			if action.Approved {
				return nil, false // 重复批准：幂等。
			}
			action.Approved = true
			event := newEvent(fresh.ID, EventActionApproved, "user", map[string]any{
				"actionKey": actionKey, "taskId": action.SourceTaskID, "type": action.Type,
			})
			event.IdempotencyKey = actionKey + ":approved"
			changed = true
			return []*Event{event}, true
		}
		if action.Approved {
			decisionErr = ErrActionNotPending // 已批准待执行：不再允许改判。
			return nil, false
		}
		text := "用户拒绝执行"
		if trimmed := strings.TrimSpace(reason); trimmed != "" {
			text += "：" + truncateRunes(trimmed, 200)
		}
		action.Status, action.Reason = ActionStatusRejected, text
		event := newEvent(fresh.ID, EventActionRejected, "user", actionRejectedPayload(action, text))
		event.IdempotencyKey = actionKey
		return []*Event{event}, true
	})
	if err != nil {
		return nil, err
	}
	if decisionErr != nil {
		return nil, decisionErr
	}
	if changed {
		s.wakeLocked(state)
	}
	return s.store.Run(runID), nil
}
