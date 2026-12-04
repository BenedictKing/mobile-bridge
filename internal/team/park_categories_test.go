package team

import (
	"strings"
	"testing"
)

// 停靠分类：每种停靠的「继续 / 聊天 / 批准 / 核查」出口都与界面引导一致。

// 执行环境未就绪的停靠任务：继续时重新派发，不把 Run 收尾为 stopped。
func TestResumeRearmsWorkspaceUnresolvableTask(t *testing.T) {
	run := &Run{Status: RunWaitingInput, Mode: ModeSingle, Tasks: []Task{
		{ID: "review", MemberID: "rev", Status: TaskStopped, Outcome: OutcomeWorkspaceUnresolvable},
	}}
	transitions, ok := PlanResume(run)
	if !ok {
		t.Fatal("resume 应可执行")
	}
	rearmed := false
	for _, transition := range transitions {
		if transition.Kind == TransitionRunStatus {
			t.Fatalf("不得收尾 Run: %+v", transition)
		}
		rearmed = rearmed || transition.TaskID == "review" && transition.Status == TaskReady
	}
	if !rearmed {
		t.Fatalf("执行环境停靠的任务应重臂为 ready: %+v", transitions)
	}
}

func planningParkRun(h *dispatchHarness, actions ...Action) *Run {
	return &Run{
		ID: "run-plan", TeamID: h.team.ID, Goal: "完整交付", Status: RunDispatching, Mode: ModeSingle, AutoPlan: true, Round: 1,
		Tasks:          []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Result: "规划完成", ExecutionContext: ExecutionContextLeadControl}},
		Planning:       &GoalPlanningState{Status: "running", Criteria: []PlanningCriterion{{ID: "all", Text: "完整交付"}}, MaxIterations: 3},
		PendingActions: actions,
	}
}

// 自动派发关闭 + 有规划：有待确认提议时等批准（不空转评估）；没有提议时照常评估。
func TestGoalFeedbackWithAutoDispatchOff(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.Policy.AutoDispatch = false
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	pending := planningParkRun(h, Action{Type: ActionTypeDelegate, Member: "dev", Task: "实现", ActionKey: "k1", Status: ActionStatusProposed})
	if err := h.store.SaveRun(pending); err != nil {
		t.Fatal(err)
	}
	state := h.service.stateFor(pending.ID)
	state.mu.Lock()
	handled := h.service.ensureGoalFeedbackLocked(state, h.store.Run(pending.ID))
	state.mu.Unlock()
	fresh := h.store.Run(pending.ID)
	if !handled || fresh.Status != RunWaitingInput || fresh.StopReason != actionsAwaitingApprovalStopReason {
		t.Fatalf("有待确认提议时应停靠等批准: %s/%q", fresh.Status, fresh.StopReason)
	}
	if findTaskIn(fresh, "lead-goal-check-1") != nil || fresh.Planning.Iteration != 0 {
		t.Fatal("提议未执行前不得空转评估、消耗评估轮次")
	}

	idle := planningParkRun(h)
	idle.ID = "run-plan-idle"
	if err := h.store.SaveRun(idle); err != nil {
		t.Fatal(err)
	}
	state = h.service.stateFor(idle.ID)
	state.mu.Lock()
	h.service.ensureGoalFeedbackLocked(state, h.store.Run(idle.ID))
	state.mu.Unlock()
	if findTaskIn(h.store.Run(idle.ID), "lead-goal-check-1") == nil {
		t.Fatal("没有待确认提议时应照常创建目标评估")
	}
}

// 旧版本「自动派发关闭」目标停靠：批准提议后自动续跑（原先批准没有任何反馈）。
func TestApprovalResumesLegacyAutoDispatchOffPark(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.Policy.AutoDispatch = false
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	run := planningParkRun(h, Action{Type: ActionTypeDelegate, Member: "dev", Task: "实现", ActionKey: "k1", Status: ActionStatusProposed})
	run.Status, run.StopReason = RunWaitingInput, GoalLoopStopPrefix+goalLoopAutoDispatchOffReason
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.DecideAction(run.ID, "k1", true, ""); err != nil {
		t.Fatal(err)
	}
	if fresh := h.store.Run(run.ID); fresh.StopReason == run.StopReason && fresh.Status == RunWaitingInput {
		t.Fatalf("批准后应续跑: %s/%q", fresh.Status, fresh.StopReason)
	}
}

// 聊天消息只追加任务，不解除需要用户先处理的停靠；可续做的停靠照常续跑。
func TestFollowUpKeepsBlockingParks(t *testing.T) {
	h := newDispatchHarness(t)
	quota := &Run{ID: "run-quota", TeamID: h.team.ID, Goal: "实现", Mode: ModeSingle, AutoPlan: true, Round: 1,
		Status: RunWaitingInput, StopReason: "任务 lead 停靠：账号额度或余额不足，任务已停靠（处理账号或配置后可继续）",
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskStopped, Outcome: OutcomeQuota}}}
	if err := h.store.SaveRun(quota); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.service.FollowUpConversationRun(h.team, quota.ID, "input-1", "再看看", nil); err != nil {
		t.Fatal(err)
	}
	fresh := h.store.Run(quota.ID)
	if fresh.Status != RunWaitingInput || fresh.StopReason != quota.StopReason || findTaskIn(fresh, "input-1") == nil {
		t.Fatalf("额度停靠应保留、消息作为任务追加: %s/%q", fresh.Status, fresh.StopReason)
	}

	verify := &Run{ID: "run-verify", TeamID: h.team.ID, Goal: "实现", Mode: ModeSingle, AutoPlan: true, Round: 1,
		Status: RunWaitingInput, StopReason: StopReasonVerifyFailed + "（退出码 1）",
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Result: "完成"}}}
	if err := h.store.SaveRun(verify); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.service.FollowUpConversationRun(h.team, verify.ID, "input-2", "修一下验证", nil); err != nil {
		t.Fatal(err)
	}
	if status := h.store.Run(verify.ID).Status; status == RunWaitingInput {
		t.Fatal("验证失败停靠可由补充需求续做")
	}
}

// 机器前缀换成中文说明。
func TestDisplayStopReasonTranslatesMachinePrefixes(t *testing.T) {
	for raw, want := range map[string]string{
		"verify_failed（退出码 7）":           "验证未通过（退出码 7）",
		budgetStopReason(10, 10):         "预算已用完（任务派发数已达预算上限",
		GoalLoopStopPrefix + "目标阻塞：缺少权限": "目标阻塞：缺少权限",
	} {
		if got := DisplayStopReason(raw); !strings.HasPrefix(got, want) {
			t.Fatalf("%q → %q，期望前缀 %q", raw, got, want)
		}
	}
	if ids := RecheckableTaskIDs(&Run{Tasks: []Task{{ID: "a", Status: TaskOutcomeUnknown}}}); len(ids) != 0 {
		t.Fatalf("从未派发的任务不可核查: %v", ids)
	}
}

// 「结果待核查」终局落事件：通知按「等待处理」发出，journal 重建能还原终局。
func TestOutcomeUnknownRunEmitsTerminalEvent(t *testing.T) {
	if kind := RunNotificationKindOfStatus(RunOutcomeUnknown); kind != "waiting_input" {
		t.Fatalf("结果待核查应按等待处理通知: %q", kind)
	}
	run := &Run{ID: "run-u", Status: RunDispatching}
	applyJournalEventToRun(run, newEvent("run-u", EventRunOutcomeUnknown, "runner", map[string]any{}))
	if run.Status != RunOutcomeUnknown {
		t.Fatalf("重建应还原结果待核查终局: %s", run.Status)
	}
}
