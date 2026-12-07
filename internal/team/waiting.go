package team

import "strings"

type WaitingAction struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	ReasonCode string `json:"reasonCode"`
	Actor      string `json:"actor"`
	Reason     string `json:"reason"`
}

// RunWaitingAction 给出 waiting_input Run 的下一步。能否「继续」与 Resume 共用同一判定
// （goalLoopRequiresAmend 等），不按停靠文案另行推断，避免界面给出必然被拒的继续。
func RunWaitingAction(run *Run, policy TeamPolicy) WaitingAction {
	action := WaitingAction{Kind: "inspect", Label: "查看阻塞原因", ReasonCode: "blocked", Actor: "user", Reason: DisplayStopReason(run.StopReason)}
	set := func(kind, label, code string) WaitingAction {
		action.Kind, action.Label, action.ReasonCode = kind, label, code
		return action
	}
	// 目标续做到上限（任务数或评估轮次，含评估回合里被强制 blocked 的情形）：Resume 必然
	// 拒绝，先于其余原因判定——即便同时有结果未知的任务，「继续」也恢复不了。
	if goalLoopRequiresAmend(run, policy) {
		return set("revise", "在团队聊天发送补充需求，启动修订 Run", "goal_loop_capped")
	}
	for _, task := range run.Tasks {
		if task.Status == TaskOutcomeUnknown {
			if len(RecheckableTaskIDs(run)) > 0 {
				return set("recheck", "核查原会话结果", "outcome_unknown")
			}
			// 主控控制回合或从未派发的任务无法自动核查：只能人工确认后继续或取消。
			return set("inspect", "打开原会话确认结果后，继续（不再重发）或取消", "outcome_unknown_manual")
		}
	}
	for _, question := range run.PendingQuestions {
		if question.Status == QuestionStatusOpen {
			return set("answer", "回答成员提出的问题", "question")
		}
	}
	if strings.HasPrefix(run.StopReason, "budget_exhausted") {
		return set("resume", "追加预算后继续", "budget")
	}
	if strings.HasPrefix(run.StopReason, StopReasonVerifyFailed) {
		if run.Verify != nil && run.Verify.ExitStatus() == "unknown" {
			return set("verify", "检查验证环境并重新验证", "verification_unknown")
		}
		return set("verify", "查看验证失败并重新验证", "verification_failed")
	}
	if run.StopReason == actionsAwaitingApprovalStopReason {
		// 停靠后开启了自动派发：提议闸门已打开，不再需要逐条批准，继续即执行。
		if !hasUnapprovedPreviewActions(run, policy) {
			return set("resume", "继续执行主控提议的动作", "actions_ready")
		}
		return set("approve_actions", "批准或拒绝主控提议的动作", "actions_pending")
	}
	if strings.Contains(run.StopReason, swarmUnpassedStopReason) {
		// 评测预算或期限已用尽：契约已冻结不能原地追加，继续只会再次停靠。
		if swarmBudgetExhausted(run) {
			return set("revise", "创建修订 Run 并在新契约中放宽评测预算", "swarm_budget_exhausted")
		}
		return set("inspect", "处理 Swarm 检查阻塞后继续", "swarm_unpassed")
	}
	// 重启对账发现的记录不一致（输入哈希漂移、计划外任务）不会靠继续自动
	// 修复：漂移任务已 stopped，继续只会按现状收尾。明确指向修订 Run。
	if strings.Contains(run.StopReason, "输入哈希与派发记录不一致") || strings.Contains(run.StopReason, "对账发现计划外任务") {
		return set("revise", "创建修订 Run 重新执行", "recovery_drift")
	}
	if strings.HasPrefix(run.StopReason, GoalLoopStopPrefix) {
		// 目标循环停靠：按原因给出可直接执行的下一步，而不是泛化的「查看阻塞原因」。
		// 真正到上限的情形已在开头按 goalLoopRequiresAmend 判定；这里的上限文案只剩
		// 「停靠后调高了任务上限」一种，Resume 会重新评估。
		switch DisplayStopReason(run.StopReason) {
		case goalLoopTaskCapReason, goalLoopIterationCapReason:
			return set("resume", "上限已调整，继续重新评估", "goal_loop_cap_raised")
		case goalLoopAutoDispatchOffReason:
			return set("configure", "在团队设置开启自动派发后继续", "auto_dispatch_off")
		}
		return set("inspect", "按主控列出的阻塞处理后继续", "goal_blocked")
	}
	for _, task := range run.Tasks {
		if task.Status != TaskStopped {
			continue
		}
		switch task.Outcome {
		case "auth":
			return set("configure", "处理成员认证后继续", "authentication")
		case "quota":
			return set("configure", "处理成员额度后继续", "quota")
		case "not_configured":
			return set("configure", "配置成员后继续", "configuration")
		case OutcomeMemberDisabled:
			return set("configure", "在团队设置让成员重新上线后继续", "member_disabled")
		case OutcomeWorkspaceUnresolvable:
			return set("inspect", "处理执行环境问题后继续", "workspace_unresolvable")
		}
		if task.StopReason == workspaceLostStopReason {
			// 继续不会重建丢失的工作区（绝不自动新建 worktree），依赖它的任务会被
			// 终止；需先恢复工作区，或创建修订 Run 重新执行。
			return set("revise", "恢复工作区或创建修订 Run", "workspace_lost")
		}
	}
	return action
}
