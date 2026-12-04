package team

import (
	"fmt"
	"strings"
	"testing"
)

// 意图已固定为追加到 run-a，run-a 随后结束且追加任务从未落账：释放意图并改为修订。
func TestRouterReleasesFollowUpIntentWhenTargetRunFinished(t *testing.T) {
	h := newRouterHarness(t)
	saveActiveAutoRun(t, h, "run-a", RunCompleted)
	h.acceptInput(t, "in-x", "还有一点")
	if err := h.service.inputs.MarkRoutingIntent(h.team.ID, "in-x", "follow_up", "run-a", ConversationTaskID("in-x"), ""); err != nil {
		t.Fatal(err)
	}
	// 同一轮内释放过时意图并立即重新决定（重启后路由轮询未必运行，不能等下一轮）。
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("应在本轮完成重新路由，实际 routed=%d", routed)
	}
	routed := h.service.inputs.Get(h.team.ID, "in-x")
	if routed.QueueStatus != InputRouted || routed.RouteStatus != "amend" || routed.ParentRunID != "run-a" || routed.WaitingReason != "" {
		t.Fatalf("释放后应重新决定为以已结束 Run 为父的修订: %+v", routed)
	}
}

// 追加任务已落账但 Run 随后结束（落账后崩溃的窗口）：按已完成路由确认，不重复创建。
func TestRouterConfirmsFollowUpAlreadyMaterializedInFinishedRun(t *testing.T) {
	h := newRouterHarness(t)
	taskID := ConversationTaskID("in-x")
	if err := h.store.SaveRun(&Run{ID: "run-a", TeamID: h.team.ID, Goal: "g", Mode: ModeSingle, AutoPlan: true, Status: RunCompleted, Round: 1,
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted}, {ID: taskID, MemberID: "lead", Status: TaskCompleted}}}); err != nil {
		t.Fatal(err)
	}
	h.acceptInput(t, "in-x", "还有一点")
	if err := h.service.inputs.MarkRoutingIntent(h.team.ID, "in-x", "follow_up", "run-a", taskID, ""); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	input := h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputRouted || input.TargetRunID != "run-a" {
		t.Fatalf("已落账的追加应确认 routed: %+v", input)
	}
	if h.store.Run("in-x") != nil {
		t.Fatal("不应再创建修订 Run")
	}
}

// 验证闸门窗口内不固定追加意图，避免按旧意图反复重试。
func TestRouterParksWithoutIntentWhileRunIsVerifying(t *testing.T) {
	h := newRouterHarness(t)
	saveActiveAutoRun(t, h, "run-a", RunReducing)
	h.acceptInput(t, "in-x", "补充")
	h.service.RoutePendingInputs(h.team.ID)
	input := h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputWaitingInput || input.RouteStatus != "" || !strings.Contains(input.WaitingReason, "正在验证") {
		t.Fatalf("验证中应无意图停靠: %+v", input)
	}
	run := h.store.Run("run-a")
	run.Status = RunWaitingInput
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	if got := h.service.inputs.Get(h.team.ID, "in-x"); got.QueueStatus != InputRouted || got.RouteStatus != "follow_up" {
		t.Fatalf("验证结束后应自动续接: %+v", got)
	}
}

// 活跃 Run 暂时拒绝追加（任务数到顶）时保留意图，不反复释放落账；Run 结束后自愈。
func TestRouterKeepsIntentWhileActiveRunTemporarilyRejects(t *testing.T) {
	h := newRouterHarness(t)
	run := &Run{ID: "run-a", TeamID: h.team.ID, Goal: "g", Mode: ModeSingle, AutoPlan: true, Status: RunDispatching, Round: 1}
	for i := 0; i < h.team.Policy.MaxTasksPerRun; i++ {
		run.Tasks = append(run.Tasks, Task{ID: fmt.Sprintf("t-%d", i), MemberID: "lead", Status: TaskCompleted})
	}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.acceptInput(t, "in-x", "补充")
	h.service.RoutePendingInputs(h.team.ID)
	first := h.service.inputs.Get(h.team.ID, "in-x")
	if first.QueueStatus != InputWaitingInput || first.RouteStatus != "follow_up" {
		t.Fatalf("活跃 Run 暂时拒绝时应保留意图停靠: %+v", first)
	}
	h.service.RoutePendingInputs(h.team.ID)
	if again := h.service.inputs.Get(h.team.ID, "in-x"); again.Version != first.Version {
		t.Fatalf("同一决定不应反复落账: %d → %d", first.Version, again.Version)
	}
	run = h.store.Run("run-a")
	run.Status = RunCompleted
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	if got := h.service.inputs.Get(h.team.ID, "in-x"); got.QueueStatus != InputRouted || got.RouteStatus != "amend" || got.ParentRunID != "run-a" {
		t.Fatalf("Run 结束后应自愈为修订: %+v", got)
	}
}
