package team

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestGoalOutcomeLabel(t *testing.T) {
	for _, test := range []struct{ status, want string }{
		{"unassessed", "尚未评估"},
		{"pending_verification", "待验证"},
		{"pending_confirmation", "结果待确认"},
		{"partial", "部分达成"},
		{"unsatisfied", "未达成"},
		{"satisfied", "目标已达成"},
		{"cancelled", "已取消"},
		{"unknown", ""},
	} {
		if got := GoalOutcomeLabel(test.status); got != test.want {
			t.Errorf("GoalOutcomeLabel(%q) = %q, want %q", test.status, got, test.want)
		}
	}
}

func TestGoalRecordForChangedScopeInvalidatesOnlyCurrentAssessment(t *testing.T) {
	oldScope := NewGoalScope("issue-1", "调查功能 A")
	newScope := NewGoalScope("issue-1", "调查功能 A，并验证边界条件")
	old := &GoalRecord{
		Scope: oldScope,
		Contract: GoalContract{Revision: 4, Criteria: []GoalCriterion{
			{ID: "original", Text: oldScope.Text, State: "met", EvidenceRefs: []GoalEvidenceRef{{Kind: "task_result", RunID: "old-run", BundleHash: "old-bundle"}}},
			{ID: "extra", Text: "保留的追加条件", State: "met", EvidenceRefs: []GoalEvidenceRef{{Kind: "user_assessment", RunID: "old-run", BundleHash: "old-bundle"}}},
		}},
		EvidenceHash: "old-bundle", WorkspaceHead: "old-head", WorkspaceDiff: "old-diff",
		AssessedBy: "user", AssessedAt: time.Now(), Reason: "旧范围已核对", Closed: true,
		Operations: map[string]string{"old-operation": "fingerprint"},
	}

	current := goalRecordForScope(old, newScope)
	if current == old || current.Scope.Hash != newScope.Hash || current.Contract.Revision != old.Contract.Revision {
		t.Fatalf("scope transition did not create a current projection: %+v", current)
	}
	if current.AssessedBy != "" || !current.AssessedAt.IsZero() || current.Closed || current.Reason != "" ||
		current.EvidenceHash != "" || current.WorkspaceHead != "" || current.WorkspaceDiff != "" {
		t.Fatalf("old scope confirmation or workspace evidence leaked: %+v", current)
	}
	if len(current.Contract.Criteria) != 2 || current.Contract.Criteria[0].Text != newScope.Text ||
		current.Contract.Criteria[1].Text != "保留的追加条件" {
		t.Fatalf("contract definitions were not preserved: %+v", current.Contract.Criteria)
	}
	for _, criterion := range current.Contract.Criteria {
		if criterion.State != "unknown" || len(criterion.EvidenceRefs) != 0 {
			t.Fatalf("criterion %s retained old assessment: %+v", criterion.ID, criterion)
		}
	}
	if current.Operations["old-operation"] != "fingerprint" {
		t.Fatal("idempotent operation history was lost")
	}
	if old.Scope.Hash != oldScope.Hash || old.Contract.Criteria[0].State != "met" ||
		old.AssessedBy != "user" || !old.Closed || old.EvidenceHash != "old-bundle" {
		t.Fatal("reading a changed scope mutated the persisted historical record")
	}
}

func goalRun() *Run {
	return &Run{ID: "goal-run", TeamID: "team-1", Goal: "说明现有过滤能力与限制", Status: RunCompleted,
		Tasks: []Task{{ID: "answer", MemberID: "dev", Status: TaskCompleted, Attempt: 1,
			Result: "已调查，当前只有逐 Key 白名单。", ResultDetail: &TaskResult{SessionID: "original", TurnID: "turn-1", Result: "已调查，当前只有逐 Key 白名单。"}}}}
}

func goalRequest(run *Run, scope GoalScope, action string) GoalReviewRequest {
	out := EvaluateGoal(run, testTeam(), scope)
	return GoalReviewRequest{ID: uuid.NewString(), Version: run.Version, GoalRevision: out.Contract.Revision,
		ScopeHash: scope.Hash, EvidenceHash: out.EvidenceHash, Action: action, Reason: "已查看结果并核对原始要求"}
}

func answerContract(scope GoalScope) *GoalContract {
	c := DefaultGoalContract(scope)
	c.DeliverableKind = "answer"
	c.Verify = GoalCheck{Requirement: "not_required", Reason: "仅咨询，不执行代码或配置"}
	c.Review = GoalCheck{Requirement: "not_required", Reason: "用户直接核对回答"}
	return &c
}

func TestCompletedExecutionNeverImpliesSatisfiedGoal(t *testing.T) {
	run := goalRun()
	scope := RunGoalScope(run)
	if out := EvaluateGoal(run, testTeam(), scope); out.Status != "pending_confirmation" || !out.CanConfirm {
		t.Fatalf("执行结束不能自行证明目标达成: %+v", out)
	}
	run.Tasks[0].Result = ""
	run.Tasks[0].ResultDetail = nil
	if out := EvaluateGoal(run, testTeam(), scope); out.Status != "unassessed" || out.Result != nil {
		t.Fatalf("空结果不能交付: %+v", out)
	}
}

func TestGoalCanBeConfirmedWithoutDefiningAnAcceptanceForm(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	request := goalRequest(run, scope, "assess")
	request.Reason = ""
	request.States = map[string]string{"original": "met"}
	fresh, err := h.service.ReviewGoal(run.ID, scope, request)
	if err != nil {
		t.Fatal(err)
	}
	out := EvaluateGoal(fresh, h.team, scope)
	if out.Status != "satisfied" || out.AssessedBy != "user" || out.Contract.Criteria[0].Text != scope.Text {
		t.Fatalf("直接确认必须保留原始要求和用户判断: %+v", out)
	}
	if out.Contract.DeliverableKind != "result" || out.Contract.Verify.Requirement != "auto" || out.Contract.Review.Requirement != "auto" {
		t.Fatalf("默认配置应跟随执行事实，无需用户填写: %+v", out.Contract)
	}
	duplicate, err := h.service.ReviewGoal(run.ID, scope, request)
	if err != nil || duplicate.Version != fresh.Version || len(h.queue.calls) != 0 {
		t.Fatalf("直接确认仍须幂等，且不得派发任务: %v", err)
	}
	request.ID = uuid.NewString()
	if _, err := h.service.ReviewGoal(run.ID, scope, request); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("旧页面确认仍应拒绝: %v", err)
	}
}

func TestAutomaticGoalSettingsRetainLegacyCriteriaAndRequiredChecks(t *testing.T) {
	run := goalRun()
	scope := RunGoalScope(run)
	contract := DefaultGoalContract(scope)
	contract.DeliverableKind, contract.Verify.Requirement = "unspecified", "unspecified"
	contract.Review.Requirement = "required"
	contract.Criteria = append(contract.Criteria, GoalCriterion{ID: "extra", Text: "保留额外要求", State: "unknown"})
	run.Goals = map[string]*GoalRecord{scope.ID: {Scope: scope, Contract: contract}}
	out := EvaluateGoal(run, testTeam(), scope)
	if out.Contract.DeliverableKind != "result" || out.Contract.Verify.Requirement != "auto" || out.Contract.Review.Requirement != "required" || len(out.Contract.Criteria) != 2 || out.CanConfirm {
		t.Fatalf("兼容旧记录不能抹去明确约定或自动确认: %+v", out)
	}
}

func TestGoalReviewPersistsWithoutDispatchAndReplaysIdempotently(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	assess := goalRequest(run, scope, "assess")
	assess.States = map[string]string{"original": "met"}
	fresh, err := h.service.ReviewGoal(run.ID, scope, assess)
	if err != nil {
		t.Fatal(err)
	}
	out := EvaluateGoal(fresh, h.team, scope)
	if out.Status != "satisfied" || fresh.Status != RunCompleted || out.Result.SessionID != "original" {
		t.Fatalf("目标判定或执行状态有误: %+v", out)
	}
	duplicate, err := h.service.ReviewGoal(run.ID, scope, assess)
	if err != nil || duplicate.Version != fresh.Version {
		t.Fatalf("重复确认不应重复记账: %+v %v", duplicate, err)
	}
	assess.Reason = "不同内容"
	if _, err = h.service.ReviewGoal(run.ID, scope, assess); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("操作 ID 冲突应拒绝: %v", err)
	}
	if len(h.queue.calls) != 0 {
		t.Fatal("目标确认不能派发任务")
	}
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := goalRun()
	for _, event := range events {
		applyJournalEventToRun(rebuilt, event)
	}
	if EvaluateGoal(rebuilt, h.team, scope).Status != "satisfied" {
		t.Fatal("journal 重放丢失目标确认")
	}
	copy := fresh.Clone()
	copy.Goals[scope.ID].Contract.Criteria[0].Text = "改写"
	if fresh.Goals[scope.ID].Contract.Criteria[0].Text != scope.Text {
		t.Fatal("Clone 不能共享条件切片")
	}
	raw, err := json.Marshal(fresh)
	if err != nil {
		t.Fatal(err)
	}
	var restored Run
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if EvaluateGoal(&restored, h.team, scope).Status != "satisfied" {
		t.Fatal("快照往返不能丢失确认与证据绑定")
	}
}

func TestGoalAssessmentRejectsMissingChecksAndStaleEvidence(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	_ = h.store.SaveRun(run)
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	define.Contract.Verify.Requirement = "required"
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	if out := EvaluateGoal(run, h.team, scope); out.Status != "pending_verification" || out.CanConfirm {
		t.Fatalf("未配置检查不能当作通过: %+v", out)
	}
	assess := goalRequest(run, scope, "assess")
	assess.States = map[string]string{"original": "met"}
	if _, err = h.service.ReviewGoal(run.ID, scope, assess); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("缺证据应拒绝全部达成: %v", err)
	}
	assess.States["original"] = "unmet"
	run, err = h.service.ReviewGoal(run.ID, scope, assess)
	if err != nil {
		t.Fatal(err)
	}
	if EvaluateGoal(run, h.team, scope).Status != "unsatisfied" {
		t.Fatal("检查未通过仍应允许记录不满足项")
	}
	stale := goalRequest(run, scope, "assess")
	stale.States = map[string]string{"original": "unmet"}
	run.Tasks[0].Result = "新结果"
	_ = h.store.SaveRun(run)
	if _, err = h.service.ReviewGoal(run.ID, scope, stale); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("旧页面应发生版本冲突: %v", err)
	}
	changed := h.store.Run(run.ID)
	if out := EvaluateGoal(changed, h.team, scope); out.AssessedBy != "" || out.Contract.Criteria[0].State != "unknown" {
		t.Fatalf("旧确认不能套用新结果: %+v", out)
	}
}

func TestAutomaticGoalChecksDoNotWaiveFailedOrMissingVerification(t *testing.T) {
	run := goalRun()
	run.VerifyCommand = []string{"make", "test"}
	for _, verify := range []*VerifyResult{nil, {ExitCode: 1}, {ExitCode: 0}} {
		run.Verify = verify
		out := EvaluateGoal(run, testTeam(), RunGoalScope(run))
		if out.CanConfirm || out.Status != "pending_verification" || out.Contract.Verify.Requirement != "required" {
			t.Fatalf("自动配置不能跳过未执行、失败或缺少版本身份的验证: %+v", out)
		}
	}
	run.VerifyCommand = nil
	run.Verify = &VerifyResult{ExitCode: 1}
	if out := EvaluateGoal(run, testTeam(), RunGoalScope(run)); out.CanConfirm || out.Contract.Verify.Status != "failed" {
		t.Fatalf("已有失败证据不能因命令缺失而被忽略: %+v", out)
	}
}

func TestVerificationEnvironmentFailureIsUnknown(t *testing.T) {
	run := goalRun()
	run.VerifyCommand = []string{"make", "test"}
	run.Verify = &VerifyResult{ExitCode: -1, OutputHead: "无法解析 Lead 会话的工作目录，验证命令未执行"}
	out := EvaluateGoal(run, testTeam(), RunGoalScope(run))
	if out.Contract.Verify.Status != "unknown" || out.Contract.Verify.Reason != run.Verify.OutputHead || out.CanConfirm {
		t.Fatalf("环境失败应保留原因并标记 unknown: %+v", out.Contract.Verify)
	}
	run.Verify.OutputHead = ""
	if check, _ := goalCheckEvidence(run, testTeam(), DefaultGoalContract(RunGoalScope(run))); check.Status != "unknown" || check.Reason == "" {
		t.Fatalf("无输出的环境失败也应说明检查方向: %+v", check)
	}
	run.Verify.ExitCode = 1
	if check, _ := goalCheckEvidence(run, testTeam(), DefaultGoalContract(RunGoalScope(run))); check.Status != "failed" {
		t.Fatalf("命令明确返回非零退出码仍是代码失败: %+v", check)
	}
}

func TestCancelledRunHasNoPendingGoalAssessment(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	run.Status, run.StopReason = RunCancelled, "用户取消运行"
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	out := EvaluateGoal(run, h.team, scope)
	if out.Status != "cancelled" || out.CanConfirm || out.Result == nil || out.ExecutionStatus != RunCancelled {
		t.Fatalf("取消只保留已有结果，不要求填写验收: %+v", out)
	}
	request := goalRequest(run, scope, "assess")
	request.States = map[string]string{"original": "unmet"}
	if _, err := h.service.ReviewGoal(run.ID, scope, request); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("取消的 Run 不应接受新的结果评估: %v", err)
	}
}

func TestGoalScopeAndPartialAssessmentRemainIndependent(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	_ = h.store.SaveRun(run)
	run = h.store.Run(run.ID)
	scope := NewGoalScope("issue-a", "实现分组白名单并验证")
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	define.Contract.Criteria = append(define.Contract.Criteria, GoalCriterion{ID: "analysis", Text: "完成调查"})
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	request := goalRequest(run, scope, "assess")
	request.States = map[string]string{"original": "unmet", "analysis": "met"}
	run, err = h.service.ReviewGoal(run.ID, scope, request)
	if err != nil {
		t.Fatal(err)
	}
	if EvaluateGoal(run, h.team, scope).Status != "partial" {
		t.Fatal("只完成调查应为部分达成")
	}
	if EvaluateGoal(run, h.team, NewGoalScope("issue-b", "另一个要求")).Status == "satisfied" {
		t.Fatal("不能跨事项应用确认")
	}
	if out := EvaluateGoal(run, h.team, NewGoalScope("issue-a", "新修订目标")); out.Status == "partial" || out.AssessedBy != "" {
		t.Fatal("目标修订后旧评估应失效")
	}
	define = goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	if _, err = h.service.ReviewGoal(run.ID, scope, define); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("不能删去原有条件: %v", err)
	}
}

func TestGoalRequiredEvidenceTracksCurrentWorkspace(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.ProjectCwd = "/workspace"
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	fingerprint := &fakeFingerprint{head: "commit", diff: "diff"}
	h.service.Fingerprints = fingerprint
	run := goalRun()
	run.VerifyCommand = []string{"go", "test", "./..."}
	run.Verify = &VerifyResult{ExitCode: 0, HeadRevision: "commit", DiffHash: "diff"}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	define.Contract.Verify = GoalCheck{Requirement: "required"}
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	confirm := goalRequest(run, scope, "assess")
	confirm.States = map[string]string{"original": "met"}
	run, err = h.service.ReviewGoal(run.ID, scope, confirm)
	if err != nil {
		t.Fatal(err)
	}
	if h.service.GoalOutcome(run, scope).Status != "satisfied" {
		t.Fatal("匹配当前版本的证据应可确认")
	}
	fingerprint.diff = "external-edit"
	if out := h.service.GoalOutcome(run, scope); out.Status != "satisfied" || out.WorkspaceChange == nil ||
		out.WorkspaceChange.ConfirmedHead != "commit" || out.WorkspaceChange.CurrentDiff != "external-edit" {
		t.Fatalf("外部改动只提示版本变化，不回退用户确认: %+v", out)
	}
	confirm = goalRequest(run, scope, "assess")
	confirm.States = map[string]string{"original": "met"}
	if _, err = h.service.ReviewGoal(run.ID, scope, confirm); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("旧版本检查不能确认当前目标: %v", err)
	}
}

func TestGoalReviewFailureLeavesSnapshotAndExecutionUnchanged(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	request := goalRequest(run, scope, "define")
	request.Contract = answerContract(scope)
	if err := h.journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.ReviewGoal(run.ID, scope, request); err == nil {
		t.Fatal("journal 写失败必须返回错误")
	}
	fresh := h.store.Run(run.ID)
	if fresh.Version != run.Version || len(fresh.Goals) != 0 || fresh.Status != RunCompleted {
		t.Fatal("未落账事实不能修改快照或重开执行")
	}
}

func TestGoalReviewKeepsFailureFromAnotherReviewBranch(t *testing.T) {
	run := goalRun()
	run.Tasks = append(run.Tasks,
		Task{ID: "review-a", MemberID: "rev", Review: reviewFlag(true), ReviewOf: []string{"a"}, Status: TaskCompleted, HeadRevision: "h", DiffHash: "d", ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictFailed}},
		Task{ID: "review-b", MemberID: "rev", Review: reviewFlag(true), ReviewOf: []string{"b"}, Status: TaskCompleted, HeadRevision: "h", DiffHash: "d", ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictPassed}})
	scope := RunGoalScope(run)
	contract := *answerContract(scope)
	contract.Review.Requirement = "required"
	run.Goals = map[string]*GoalRecord{scope.ID: {Scope: scope, Contract: contract}}
	if out := EvaluateGoal(run, testTeam(), scope); out.Contract.Review.Status != "failed" || out.CanConfirm {
		t.Fatalf("另一分支通过不能盖掉失败裁决: %+v", out)
	}
}

func TestWaitingActionsIdentifyTheirActualBlocker(t *testing.T) {
	cases := []struct {
		run        Run
		code, kind string
	}{
		{Run{Tasks: []Task{{Status: TaskOutcomeUnknown, SentText: "原文", SubmissionID: "sub-1"}}}, "outcome_unknown", "recheck"},
		// 无法自动核查（从未派发 / 主控控制回合）：只给人工确认的下一步，不给无效的核查入口。
		{Run{Tasks: []Task{{Status: TaskOutcomeUnknown}}}, "outcome_unknown_manual", "inspect"},
		{Run{AutoPlan: true, Tasks: []Task{{Status: TaskOutcomeUnknown, SentText: "原文", SubmissionID: "sub-1", ExecutionContext: ExecutionContextLeadControl}}}, "outcome_unknown_manual", "inspect"},
		{Run{Tasks: []Task{{Status: TaskStopped, Outcome: "quota"}}}, "quota", "configure"},
		{Run{StopReason: "verify_failed: exit 1"}, "verification_failed", "verify"},
		{Run{PendingQuestions: []PendingQuestion{{Status: QuestionStatusOpen}}}, "question", "answer"},
		{Run{}, "blocked", "inspect"},
		{Run{Tasks: []Task{{Status: TaskStopped, Outcome: OutcomeMemberDisabled}}}, "member_disabled", "configure"},
		{Run{Tasks: []Task{{Status: TaskStopped, Outcome: OutcomeWorkspaceUnresolvable}}}, "workspace_unresolvable", "inspect"},
		{Run{Tasks: []Task{{Status: TaskStopped, StopReason: workspaceLostStopReason}}}, "workspace_lost", "revise"},
		// 重启对账的记录不一致：继续不会修复，指向修订 Run。
		{Run{StopReason: "任务 impl 输入哈希与派发记录不一致，需修订计划"}, "recovery_drift", "revise"},
		{Run{StopReason: "对账发现计划外任务 ghost，需人工确认"}, "recovery_drift", "revise"},
		// 目标循环停靠按原因给出可执行的下一步：到上限只能修订，自动派发关闭去设置，其余按主控阻塞处理。
		{Run{Status: RunWaitingInput, StopReason: GoalLoopStopPrefix + goalLoopTaskCapReason, Planning: &GoalPlanningState{MaxIterations: 3}, Tasks: make([]Task, DefaultPolicy().MaxTasksPerRun)}, "goal_loop_capped", "revise"},
		{Run{Status: RunWaitingInput, StopReason: GoalLoopStopPrefix + goalLoopIterationCapReason, Planning: &GoalPlanningState{Iteration: 3, MaxIterations: 3}}, "goal_loop_capped", "revise"},
		// 评估回合里因轮次用尽被强制 blocked：停靠文案是主控的阻塞项，但 Resume 同样拒绝，不能给「继续」。
		{Run{Status: RunWaitingInput, StopReason: GoalLoopStopPrefix + "缺少凭据；达到目标续做轮次上限或连续两轮没有可验证进展", Planning: &GoalPlanningState{Status: "blocked", Iteration: 3, MaxIterations: 3}}, "goal_loop_capped", "revise"},
		// 已到上限又有结果未知的任务：继续同样被拒，上限优先（核查入口由界面按任务单独给出）。
		{Run{Status: RunWaitingInput, StopReason: GoalLoopStopPrefix + goalLoopIterationCapReason, Planning: &GoalPlanningState{Iteration: 3, MaxIterations: 3}, Tasks: []Task{{Status: TaskOutcomeUnknown, SentText: "原文", SubmissionID: "sub-1"}}}, "goal_loop_capped", "revise"},
		// 停靠后调高了任务上限：Resume 会重新评估，不再指向修订。
		{Run{Status: RunWaitingInput, StopReason: GoalLoopStopPrefix + goalLoopTaskCapReason, Planning: &GoalPlanningState{Iteration: 1, MaxIterations: 3}, Tasks: make([]Task, 2)}, "goal_loop_cap_raised", "resume"},
		{Run{StopReason: GoalLoopStopPrefix + goalLoopAutoDispatchOffReason}, "auto_dispatch_off", "configure"},
		{Run{StopReason: GoalLoopStopPrefix + "缺少生产库只读凭据"}, "goal_blocked", "inspect"},
		{Run{StopReason: actionsAwaitingApprovalStopReason, PendingActions: []Action{{Type: ActionTypeDelegate, Status: ActionStatusProposed}}}, "actions_pending", "approve_actions"},
	}
	for _, scenario := range cases {
		action := RunWaitingAction(&scenario.run, DefaultPolicy())
		if action.ReasonCode != scenario.code || action.Kind != scenario.kind || action.Actor != "user" {
			t.Fatalf("等待原因误分类: %+v", action)
		}
		if strings.HasPrefix(action.Reason, GoalLoopStopPrefix) {
			t.Fatalf("展示给用户的原因不得带 goal_loop 前缀: %+v", action)
		}
	}
	// 待确认提议停靠后开启了自动派发：闸门已开，下一步是继续，而不是已不存在的批准按钮。
	autoDispatch := DefaultPolicy()
	autoDispatch.AutoDispatch = true
	parked := Run{StopReason: actionsAwaitingApprovalStopReason, PendingActions: []Action{{Type: ActionTypeDelegate, Status: ActionStatusProposed}}}
	if action := RunWaitingAction(&parked, autoDispatch); action.ReasonCode != "actions_ready" || action.Kind != "resume" {
		t.Fatalf("开启自动派发后应可继续: %+v", action)
	}
}

func TestConcurrentGoalConfirmationIsRecordedOnce(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	request := goalRequest(run, scope, "assess")
	request.States = map[string]string{"original": "met"}
	var wg sync.WaitGroup
	errorsFound := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := h.service.ReviewGoal(run.ID, scope, request); errorsFound <- err }()
	}
	wg.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("条件定义与确认应各落账一次: %d", len(events))
	}
	if len(h.queue.calls) != 0 {
		t.Fatal("确认不能重发消息")
	}
}

// 未声明 reviewOf 的审查：派发时已绑定全工作区版本的 passed 有效；未绑定的
// 按未取得结论处理并说明原因；过期结论说明需要重新审查。
func TestGoalReviewWithoutReviewOfUsesWorkspaceBinding(t *testing.T) {
	scope := RunGoalScope(goalRun())
	bound := goalRun()
	bound.Tasks = append(bound.Tasks, Task{ID: "review", MemberID: "rev", Status: TaskCompleted, HeadRevision: "h", DiffHash: "d",
		ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictPassed}})
	if _, review := goalCheckEvidence(bound, testTeam(), DefaultGoalContract(scope)); review.Status != "passed" || review.TaskID != "" {
		t.Fatalf("已绑定版本的审查通过应有效: %+v", review)
	}
	unbound := goalRun()
	unbound.Tasks = append(unbound.Tasks, Task{ID: "review", MemberID: "rev", Status: TaskCompleted,
		ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictPassed}})
	if _, review := goalCheckEvidence(unbound, testTeam(), DefaultGoalContract(scope)); review.Status != "unknown" || !strings.Contains(review.Reason, "未绑定工作区版本") || review.TaskID != "review" {
		t.Fatalf("未绑定版本的通过不能作为证据，且要说明原因: %+v", review)
	}
	stale := goalRun()
	stale.Tasks = append(stale.Tasks, Task{ID: "review", MemberID: "rev", Status: TaskCompleted, HeadRevision: "h", DiffHash: "d",
		ReviewVerdictStale: true, ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictPassed}})
	if _, review := goalCheckEvidence(stale, testTeam(), DefaultGoalContract(scope)); review.Status != "stale" || !strings.Contains(review.Reason, "重新审查") {
		t.Fatalf("过期结论应提示重新审查: %+v", review)
	}
}

// 未正常完成的执行不沿用完成态文案：说明真实状态与后续出口。
func TestGoalReasonFollowsExecutionStatus(t *testing.T) {
	failed := goalRun()
	failed.Status, failed.StopReason = RunFailed, "任务 answer 失败"
	// Reason 是可翻译的固定文案，停止原因单独放在 StopReason，不拼进句子（否则英文界面显示中文，Run 页还会重复一遍）。
	if out := EvaluateGoal(failed, testTeam(), RunGoalScope(failed)); out.Reason != "本次执行未正常完成，已有结果保留；可在团队聊天发送补充需求继续，或关闭追踪。" || out.StopReason != "任务 answer 失败" || out.CanConfirm {
		t.Fatalf("失败执行的原因应说明未正常完成，停止原因单列: %+v", out)
	}
	waiting := goalRun()
	waiting.Status, waiting.StopReason = RunWaitingInput, "预算已用完"
	if out := EvaluateGoal(waiting, testTeam(), RunGoalScope(waiting)); out.Reason != "执行等待处理，处理后再核对结果。" || out.StopReason != "预算已用完" {
		t.Fatalf("停靠执行的原因应为固定文案，停止原因单列: %+v", out)
	}
	running := goalRun()
	running.Status = RunDispatching
	if out := EvaluateGoal(running, testTeam(), RunGoalScope(running)); out.Reason != "执行尚未结束，结束后再核对结果。" {
		t.Fatalf("执行中的原因应说明尚未结束: %q", out.Reason)
	}
}

// 已取消的执行关闭追踪后显示「已关闭」，不被「已取消」盖掉。
func TestCancelledRunShowsClosedAfterClose(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	run.Status = RunCancelled
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	request := goalRequest(run, scope, "close")
	request.Reason = "不再需要"
	fresh, err := h.service.ReviewGoal(run.ID, scope, request)
	if err != nil {
		t.Fatal(err)
	}
	if out := EvaluateGoal(fresh, h.team, scope); !out.Closed || out.Label != "已关闭" || out.Reason != "不再需要" {
		t.Fatalf("取消后关闭追踪应显示已关闭: %+v", out)
	}
}

// 带规划的 Run：结果卡展示规划验收条件（不含原始要求），界面在此基础上补充条件时
// 不应被「必须保留原始要求」拒绝；网关把原始要求补在首位，原始要求仍不可改写。
func TestDefineOnPlannedRunKeepsOriginalCriterion(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	run.Planning = &GoalPlanningState{Version: 1, Status: "complete", Iteration: 1, MaxIterations: 3,
		Criteria: []PlanningCriterion{{ID: "delivery", Text: "完整交付"}},
		Checks:   []PlanningCheck{{ID: "delivery", State: "met", EvidenceTaskIDs: []string{"answer"}}}}
	_ = h.store.SaveRun(run)
	run = h.store.Run(run.ID)
	scope := RunGoalScope(run)
	projected := EvaluateGoal(run, h.team, scope).Contract
	if len(projected.Criteria) == 0 || projected.Criteria[0].ID == "original" {
		t.Fatalf("前置：结果卡应展示规划验收条件: %+v", projected.Criteria)
	}
	define := goalRequest(run, scope, "define")
	contract := projected
	contract.Criteria = append(append([]GoalCriterion{}, projected.Criteria...), GoalCriterion{ID: "user-2", Text: "补充：附上回归测试"})
	define.Contract = &contract
	updated, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatalf("在规划条件基础上补充验收条件应成功: %v", err)
	}
	criteria := updated.Goals[scope.ID].Contract.Criteria
	if len(criteria) != 3 || criteria[0].ID != "original" || criteria[0].Text != scope.Text || criteria[2].ID != "user-2" {
		t.Fatalf("原始要求应补在首位并保留规划与补充条件: %+v", criteria)
	}
	tampered := goalRequest(updated, scope, "define")
	altered := updated.Goals[scope.ID].Contract
	altered.Criteria = append([]GoalCriterion{{ID: "original", Text: "被改写的要求"}}, altered.Criteria[1:]...)
	tampered.Contract = &altered
	if _, err := h.service.ReviewGoal(run.ID, scope, tampered); !errors.Is(err, ErrGoalReviewInvalid) {
		t.Fatalf("原始要求仍不可改写: %v", err)
	}
}

// N25：规划检查覆盖整条 Run。规划未完成时，别的事项已满足的条件不能把
// 尚未评估的事项标成「部分达成」；本事项自己的评估仍按自己的条件计算。
func TestIssueScopeProgressIgnoresOtherIssuesPlanningChecks(t *testing.T) {
	h := newDispatchHarness(t)
	run := goalRun()
	run.Status = RunWaitingInput
	run.Planning = &GoalPlanningState{Version: 1, Status: "in_progress", Iteration: 1, MaxIterations: 3,
		Criteria: []PlanningCriterion{{ID: "delivery", Text: "完整交付"}, {ID: "docs", Text: "补文档"}},
		Checks:   []PlanningCheck{{ID: "delivery", State: "met", EvidenceTaskIDs: []string{"answer"}}, {ID: "docs", State: "unmet"}}}
	_ = h.store.SaveRun(run)
	run = h.store.Run(run.ID)
	if out := EvaluateGoal(run, h.team, RunGoalScope(run)); out.Status != "partial" || out.CanConfirm {
		t.Fatalf("Run 范围仍按规划检查计为部分达成: %+v", out)
	}
	scope := NewGoalScope("issue-b", "另一个事项")
	if out := EvaluateGoal(run, h.team, scope); out.Status != "unassessed" || out.CanConfirm {
		t.Fatalf("未评估的事项不能借用整条 Run 的已满足条件: %+v", out)
	}
	define := goalRequest(run, scope, "define")
	define.Contract = answerContract(scope)
	define.Contract.Criteria = append(define.Contract.Criteria, GoalCriterion{ID: "analysis", Text: "完成调查"})
	run, err := h.service.ReviewGoal(run.ID, scope, define)
	if err != nil {
		t.Fatal(err)
	}
	assess := goalRequest(run, scope, "assess")
	assess.States = map[string]string{"original": "unmet", "analysis": "unmet"}
	if run, err = h.service.ReviewGoal(run.ID, scope, assess); err != nil {
		t.Fatal(err)
	}
	if out := EvaluateGoal(run, h.team, scope); out.Status != "unsatisfied" {
		t.Fatalf("本事项条件全未满足应为未达成: %+v", out)
	}
}
