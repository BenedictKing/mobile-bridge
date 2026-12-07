package team

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 收尾守卫：Run 不得在没有真实完成证据时收尾为 completed。

// 自动派发关闭：主控提议等用户确认，Run 停靠；批准后续跑并处理该动作。
func TestUnapprovedPreviewParksRunUntilApproved(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createAutoPlanRun(t)
	submissionID, sentText := h.waitForSubmission(t, "s-lead", "lead 任务")
	h.completeSubmission("s-lead", submissionID, sentText, leadActionReply(validDelegateInner))
	waitFor(t, "停靠等确认", func() bool {
		fresh := h.store.Run(run.ID)
		return fresh.Status == RunWaitingInput && fresh.StopReason == actionsAwaitingApprovalStopReason
	})
	if action := RunWaitingAction(h.store.Run(run.ID), PolicyOf(h.store.Team(h.store.Run(run.ID).TeamID))); action.Kind != "approve_actions" {
		t.Fatalf("下一步应为批准或拒绝提议: %+v", action)
	}
	key := h.store.Run(run.ID).PendingActions[0].ActionKey
	if _, err := h.service.DecideAction(run.ID, key, true, ""); err != nil {
		t.Fatalf("批准失败: %v", err)
	}
	// 批准后续跑，动作进入执行流（执行与校验由动作执行段负责，这里只验证停靠解除）。
	waitFor(t, "批准后动作被执行流处理", func() bool {
		fresh := h.store.Run(run.ID)
		return fresh.PendingActions[0].Status != ActionStatusProposed && fresh.StopReason != actionsAwaitingApprovalStopReason
	})
}

// 待确认提议停靠期间开启自动派发：提议闸门已开，Run 自动续跑执行提议，
// 不会停在既无「继续」也无批准按钮的状态。
func TestEnablingAutoDispatchResumesActionApprovalPark(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createAutoPlanRun(t)
	submissionID, sentText := h.waitForSubmission(t, "s-lead", "lead 任务")
	h.completeSubmission("s-lead", submissionID, sentText, leadActionReply(validDelegateInner))
	waitFor(t, "停靠等确认", func() bool {
		return h.store.Run(run.ID).StopReason == actionsAwaitingApprovalStopReason
	})
	teamRow := h.store.Team(h.store.Run(run.ID).TeamID)
	teamRow.Policy.AutoDispatch = true
	if err := h.store.SaveTeam(teamRow); err != nil {
		t.Fatal(err)
	}
	h.service.ResumeActionApprovalParks(teamRow.ID)
	waitFor(t, "开启自动派发后续跑执行提议", func() bool {
		fresh := h.store.Run(run.ID)
		return fresh.PendingActions[0].Status != ActionStatusProposed && fresh.StopReason != actionsAwaitingApprovalStopReason
	})
}

// 全部拒绝后不再有待确认提议：续跑并正常收尾。
func TestRejectedPreviewsLetRunFinish(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createAutoPlanRun(t)
	submissionID, sentText := h.waitForSubmission(t, "s-lead", "lead 任务")
	h.completeSubmission("s-lead", submissionID, sentText, "尚未实施，请批准后再执行。\n"+leadActionReply(validDelegateInner))
	waitFor(t, "停靠等确认", func() bool { return h.store.Run(run.ID).Status == RunWaitingInput })
	key := h.store.Run(run.ID).PendingActions[0].ActionKey
	if _, err := h.service.DecideAction(run.ID, key, false, "不需要"); err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	waitFor(t, "拒绝后收尾", func() bool { return terminalRun(h.store.Run(run.ID).Status) })
	finished := h.store.Run(run.ID)
	outcome := h.service.GoalOutcome(finished, RunGoalScope(finished))
	if outcome.CanConfirm || outcome.Result != nil || !strings.Contains(outcome.Reason, "派发提议未执行") {
		t.Fatalf("未执行的派发提议不是可验收结果：%+v", outcome)
	}
}

// 闸门结果在执行态落账（暂停续跑窗口里结算，或停靠后追加任务又跑完）：未通过
// 的结果不得被 fold 收尾为 completed，要重新验证。
func TestFoldReverifiesFailedResultLandedOutsideGate(t *testing.T) {
	for _, testCase := range []struct {
		name, exit, want string
	}{
		{"复验通过后完成", "0", RunCompleted},
		{"复验仍失败则停靠", "3", RunWaitingInput},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			h, _ := newVerifyHarness(t)
			t.Setenv("VERIFY_EXIT", testCase.exit)
			run := &Run{
				ID: uuid.NewString(), TeamID: h.team.ID, Goal: "闸门窗口", Status: RunDispatching, Mode: ModeSingle, Round: 1,
				Tasks:         []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Result: "完成"}},
				VerifyCommand: []string{"make", "check"},
				Verify:        &VerifyResult{ExitCode: 2, FinishedAt: time.Now()},
			}
			if err := h.store.SaveRun(run); err != nil {
				t.Fatal(err)
			}
			h.service.passFold(h.service.stateFor(run.ID))
			if fresh := h.store.Run(run.ID); fresh.Status == RunCompleted && fresh.Verify != nil && fresh.Verify.ExitCode == 2 {
				t.Fatal("未通过的验证结果不得收尾为 completed")
			}
			waitFor(t, "复验结论", func() bool { return h.store.Run(run.ID).Status == testCase.want })
			if got := len(verifyEventsOf(t, h.journal, run.ID)); got != 1 {
				t.Fatalf("应重新执行一次验证，实际 run_verify %d 条", got)
			}
		})
	}
}

// Swarm 候选检查未通过时，超时路径停靠说明原因，不收尾为 completed。
func TestExpireRunParksUnpassedSwarm(t *testing.T) {
	h := newDispatchHarness(t)
	run := &Run{
		ID: "run-swarm", TeamID: h.team.ID, Goal: "实现", Status: RunDispatching, Mode: ModeSingle, Round: 1,
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Result: "完成"}},
		Swarm: &SwarmState{Status: "blocked", Reason: "独立审查未取得有效裁决"},
	}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	finished, _ := h.service.expireRun(h.service.stateFor(run.ID))
	fresh := h.store.Run(run.ID)
	if !finished || fresh.Status != RunWaitingInput || !strings.Contains(fresh.StopReason, "独立审查未取得有效裁决") {
		t.Fatalf("Swarm 未通过应停靠并说明原因: finished=%v %s/%s", finished, fresh.Status, fresh.StopReason)
	}
	if action := RunWaitingAction(fresh, PolicyOf(h.store.Team(fresh.TeamID))); action.ReasonCode != "swarm_unpassed" {
		t.Fatalf("下一步应指向 Swarm 阻塞: %+v", action)
	}
}

// resume 不得在验证未通过、Swarm 未通过或仍有未决提议时直接收尾为 completed。
func TestPlanResumeLeavesGuardedCompletionToLoop(t *testing.T) {
	base := func() *Run {
		return &Run{Status: RunWaitingInput, Mode: ModeSingle,
			Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted}}}
	}
	verify := base()
	verify.VerifyCommand, verify.Verify = []string{"make", "check"}, &VerifyResult{ExitCode: 1}
	swarm := base()
	swarm.Swarm = &SwarmState{Status: "blocked"}
	proposed := base()
	proposed.PendingActions = []Action{{Type: ActionTypeDelegate, Status: ActionStatusProposed}}
	for name, run := range map[string]*Run{"verify": verify, "swarm": swarm, "proposed": proposed} {
		transitions, ok := PlanResume(run)
		if !ok {
			t.Fatalf("%s: resume 应可执行", name)
		}
		for _, transition := range transitions {
			if transition.Kind == TransitionRunStatus && transition.Status == RunCompleted {
				t.Fatalf("%s: resume 不得直接收尾为 completed", name)
			}
		}
	}
	if transitions, _ := PlanResume(base()); len(transitions) == 0 || transitions[len(transitions)-1].Status != RunCompleted {
		t.Fatalf("无守卫条件时 resume 照常收尾: %+v", transitions)
	}
}

// Swarm 评测预算已用尽：任务全部结束后立即停靠并指向修订，不再显示「执行中」直到超时；
// 检查受阻（blocked）仍保持执行态，以便在 Swarm 面板复验。
func TestFoldParksSwarmWithExhaustedBudget(t *testing.T) {
	h := newDispatchHarness(t)
	for _, testCase := range []struct {
		status string
		parked bool
	}{{"budget_exhausted", true}, {"blocked", false}} {
		run := &Run{
			ID: "run-swarm-" + testCase.status, TeamID: h.team.ID, Goal: "实现", Status: RunDispatching, Mode: ModeSingle, Round: 1,
			Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Result: "完成"}},
			Swarm: &SwarmState{Status: testCase.status, Reason: "执行链评测预算已用尽"},
		}
		if err := h.store.SaveRun(run); err != nil {
			t.Fatal(err)
		}
		h.service.passFold(h.service.stateFor(run.ID))
		fresh := h.store.Run(run.ID)
		if testCase.parked {
			if fresh.Status != RunWaitingInput || strings.Contains(fresh.StopReason, "运行超时") || !strings.Contains(fresh.StopReason, swarmUnpassedStopReason) {
				t.Fatalf("预算用尽应立即停靠且不称超时: %s/%s", fresh.Status, fresh.StopReason)
			}
			if action := RunWaitingAction(fresh, PolicyOf(h.store.Team(fresh.TeamID))); action.ReasonCode != "swarm_budget_exhausted" || action.Kind != "revise" {
				t.Fatalf("预算用尽只能修订: %+v", action)
			}
		} else if fresh.Status != RunDispatching {
			t.Fatalf("检查受阻应保持执行态以便复验: %s", fresh.Status)
		}
	}
}
