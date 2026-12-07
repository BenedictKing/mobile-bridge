package team

// action_decision.go 是 Lead 动作的用户确认入口：团队关闭自动派发时，
// delegate/request_context 动作停在 proposed（待确认预览）。用户可逐条批准
// （action_approved，执行闸门对该动作打开，调度循环下一轮执行并照常校验）
// 或拒绝（action_rejected，source=user）。Run 结束后预览作废，不再接受决定。
// 全部任务结束时仍有待确认提议，Run 停靠 waiting_input 等用户决定（不收尾为
// completed，否则一个什么都没执行的 Run 也能被确认达成）；决定后自动续跑。

import (
	"errors"
	"fmt"
	"log"
	"strings"
)

// actionsAwaitingApprovalStopReason 是待确认提议停靠的原因（RunWaitingAction 据此给出
// 「批准或拒绝」的下一步，DecideAction 据此续跑）。
const actionsAwaitingApprovalStopReason = "主控提议的动作等待确认：批准后执行，全部拒绝后收尾"

// hasUnapprovedPreviewActions 报告是否有闸门关闭、等待用户确认的 delegate/request_context 提议。
func hasUnapprovedPreviewActions(run *Run, policy TeamPolicy) bool {
	if run == nil {
		return false
	}
	for i := range run.PendingActions {
		action := &run.PendingActions[i]
		if action.Status == ActionStatusProposed && !actionGateOpen(policy, action) &&
			(action.Type == ActionTypeDelegate || action.Type == ActionTypeRequestContext) {
			return true
		}
	}
	return false
}

// parkForActionApprovalLocked 在 fold 判 completed 但仍有待确认提议时停靠 Run（调用方
// 持有 state.mu）；返回是否已处于该停靠。
func (s *Service) parkForActionApprovalLocked(run *Run) bool {
	if err := s.commitRun(run.ID, func(fresh *Run) ([]*Event, bool) {
		if terminalRun(fresh.Status) || fresh.Status == RunPaused || fresh.Status == RunWaitingInput {
			return nil, false
		}
		fresh.Status, fresh.StopReason = RunWaitingInput, actionsAwaitingApprovalStopReason
		return []*Event{newEvent(fresh.ID, EventRunWaitingInput, "runner", map[string]any{"stopReason": fresh.StopReason})}, true
	}); err != nil {
		log.Printf("team run %s 待确认提议停靠记账失败，下轮重试: %v", run.ID, err)
		return false
	}
	fresh := s.store.Run(run.ID)
	return fresh != nil && fresh.Status == RunWaitingInput
}

// actionDecisionResumes 报告该停靠是否在用户决定提议后自动续跑：待确认提议停靠，
// 以及旧版本落盘的「自动派发关闭」目标停靠（当时批准提议没有任何反馈）。
func actionDecisionResumes(stopReason string) bool {
	return stopReason == actionsAwaitingApprovalStopReason || stopReason == GoalLoopStopPrefix+goalLoopAutoDispatchOffReason
}

// resumeAfterActionDecisionLocked 在用户决定提议后续跑待确认停靠的 Run：有已批准待执行
// 的动作，或已没有待确认提议时恢复调度（后者由 fold 正常收尾）。调用方持有 state.mu。
func (s *Service) resumeAfterActionDecisionLocked(state *runState, runID string) {
	run := s.store.Run(runID)
	if run == nil || run.Status != RunWaitingInput || !actionDecisionResumes(run.StopReason) {
		return
	}
	policy := policyOf(s.store.Team(run.TeamID))
	if !hasRunnableProposedActions(run, policy) && hasUnapprovedPreviewActions(run, policy) {
		return
	}
	resumed := false
	if err := s.commitRun(runID, func(fresh *Run) ([]*Event, bool) {
		if fresh.Status != RunWaitingInput || !actionDecisionResumes(fresh.StopReason) {
			return nil, false
		}
		fresh.Status, fresh.StopReason = RunDispatching, ""
		resumed = true
		return nil, true // 纯状态推进：续跑事实由动作执行与终局事件记账。
	}); err != nil {
		log.Printf("team run %s 提议决定后续跑失败: %v", runID, err)
		return
	}
	if resumed {
		s.resetStallClockLocked(state)
		s.startLoopLocked(state)
	}
}

// ErrActionNotPending 表示动作已执行、已拒绝或已批准，不能再次决定（HTTP 409）。
var ErrActionNotPending = errors.New("动作已处理，请刷新")

// ResumeActionApprovalParks 在团队开启自动派发后续跑「等待确认提议」停靠的 Run：提议
// 闸门已打开，不再需要逐条批准；若不续跑，界面既没有「继续」也没有批准按钮。
// 只处理该停靠本身，旧版本的「自动派发关闭」目标停靠仍由用户点继续重新评估。
func (s *Service) ResumeActionApprovalParks(teamID string) {
	for _, run := range s.store.RunsByTeam(teamID) {
		if run.Status != RunWaitingInput || run.StopReason != actionsAwaitingApprovalStopReason {
			continue
		}
		state := s.stateFor(run.ID)
		state.mu.Lock()
		s.resumeAfterActionDecisionLocked(state, run.ID)
		state.mu.Unlock()
	}
}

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
	s.resumeAfterActionDecisionLocked(state, runID)
	return s.store.Run(runID), nil
}
