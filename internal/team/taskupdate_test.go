package team

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func taskUpdateRunFixture(targetStatus string) *Run {
	return &Run{ID: "run-update", TeamID: "team-1", Goal: "原任务", Mode: ModeSingle,
		Status: RunDispatching, Round: 1, Tasks: []Task{{
			ID: "target", MemberID: "dev", Prompt: "原正文", Status: targetStatus,
			WriteLock: TaskWriteLockNone,
		}}}
}

func saveTaskUpdateRun(t *testing.T, h *actionsExecHarness, run *Run) {
	t.Helper()
	bindDispatchSessions(run.Tasks)
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = h.service.Cancel(run.ID) })
}

func TestTaskUpdateEnqueueDependsOnOriginalAndReplays(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	saveTaskUpdateRun(t, h, run)
	opID := uuid.NewString()
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "enqueue", "补充验收", run.Version)
	if err != nil || result.Status != TaskUpdateAccepted || result.Task.Status != TaskPlanned ||
		result.Task.UpdateOf != "target" || result.Task.UpdateStrategy != "enqueue" ||
		len(result.Task.DependsOn) != 1 || result.Task.DependsOn[0] != "target" {
		t.Fatalf("enqueue 受理异常: %+v err=%v", result, err)
	}
	if findTaskIn(h.store.Run(run.ID), "target").Status != TaskRunning {
		t.Fatal("enqueue 不得停止原任务")
	}
	replay, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "enqueue", "补充验收", 999)
	if err != nil || !replay.Duplicate || replay.Task.ID != result.Task.ID {
		t.Fatalf("更新重放应绕过旧版本并幂等: %+v err=%v", replay, err)
	}
	if _, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "enqueue", "不同正文", run.Version); !errors.Is(err, ErrTaskUpdateConflict) {
		t.Fatalf("同操作异内容应冲突: %v", err)
	}
	if _, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), "enqueue", "另一更新", 999); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("新操作应校验期望版本: %v", err)
	}
	if got := len(h.store.Run(run.ID).Tasks); got != 2 {
		t.Fatalf("重放不得重复建 Task: %d", got)
	}

	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := &Run{ID: run.ID, TeamID: h.team.ID}
	for _, event := range events {
		applyJournalEventToRun(rebuilt, event)
	}
	task := findTaskUpdate(rebuilt, opID)
	if task == nil || task.Prompt != "补充验收" || task.UpdateStatus != TaskUpdateAccepted ||
		len(task.DependsOn) != 1 || task.DependsOn[0] != "target" {
		t.Fatalf("journal 重建丢失更新协议: %+v", task)
	}
}

func TestTaskUpdateInterruptQueuedStopsBeforeSuccessor(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	run.Tasks[0].SubmissionID = uuid.NewString()
	saveTaskUpdateRun(t, h, run)
	if _, _, err := h.queue.Enqueue("s-dev", run.Tasks[0].SubmissionID, "原任务"); err != nil {
		t.Fatal(err)
	}
	h.service.interruptAgentTurn = func(session Session, sentText string, _ TeamSubmission) error {
		t.Fatal("队列任务已确认撤销，不应再取消会话")
		return nil
	}
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), "interrupt", "改变实现方向", run.Version)
	if err != nil || result.Status != TaskUpdateAccepted || result.Task.UpdateStatus != TaskUpdateAccepted {
		t.Fatalf("确认撤销后应接受后继任务: %+v err=%v", result, err)
	}
	sub, _ := h.queue.Submission("s-dev", run.Tasks[0].SubmissionID)
	if sub.Status != SubStatusCancelled || findTaskIn(h.store.Run(run.ID), "target").Status != TaskStopped {
		t.Fatalf("原任务与队列都应停止: sub=%+v run=%+v", sub, h.store.Run(run.ID))
	}
}

func TestTaskUpdateInterruptUnknownNeverDispatchesSuccessor(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	run.Tasks[0].SubmissionID = uuid.NewString()
	saveTaskUpdateRun(t, h, run)
	if _, _, err := h.queue.Enqueue("s-dev", run.Tasks[0].SubmissionID, "原任务"); err != nil {
		t.Fatal(err)
	}
	h.queue.setStatus("s-dev", run.Tasks[0].SubmissionID, SubStatusUnknown, "未知")
	opID := uuid.NewString()
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "interrupt", "不要自动重发", run.Version)
	if err != nil || result.Status != TaskUpdateOutcomeUnknown || result.Task.Status != TaskOutcomeUnknown {
		t.Fatalf("停止未知应显式返回 outcome_unknown: %+v err=%v", result, err)
	}
	fresh := h.store.Run(run.ID)
	if findTaskIn(fresh, "target").Status != TaskRunning || fresh.Status != RunWaitingInput {
		t.Fatalf("未知不得停止事实或继续运行: %+v", fresh)
	}
	replay, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "interrupt", "不要自动重发", 999)
	if err != nil || !replay.Duplicate || replay.Status != TaskUpdateOutcomeUnknown || len(h.store.Run(run.ID).Tasks) != 2 {
		t.Fatalf("未知重放不得重发: %+v err=%v", replay, err)
	}
}

func TestTaskUpdateInterruptAdapterFailureAndConfirmedStop(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		stopErr    error
		wantStatus string
	}{
		{"停止超时", errors.New("timeout"), TaskUpdateOutcomeUnknown},
		{"适配器确认停止", nil, TaskUpdateAccepted},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			h := newActionsExecHarness(t)
			run := taskUpdateRunFixture(TaskRunning)
			run.Tasks[0].SubmissionID = uuid.NewString()
			run.Tasks[0].DispatchSessionID = "s-dev"
			saveTaskUpdateRun(t, h, run)
			if _, _, err := h.queue.Enqueue("s-dev", run.Tasks[0].SubmissionID, "原任务"); err != nil {
				t.Fatal(err)
			}
			h.queue.setStatus("s-dev", run.Tasks[0].SubmissionID, SubStatusAccepted, "")
			h.resolver.setSession("s-dev", newFakeSession("s-dev", h.team.ProjectCwd, turnInProgress("原任务")))
			h.service.interruptAgentTurn = func(session Session, sentText string, _ TeamSubmission) error { return testCase.stopErr }
			result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), "interrupt", "更新任务", run.Version)
			if err != nil || result.Status != testCase.wantStatus {
				t.Fatalf("停止结果异常: %+v err=%v", result, err)
			}
			if testCase.stopErr != nil && (h.store.Run(run.ID).Status != RunWaitingInput ||
				findTaskIn(h.store.Run(run.ID), "target").Status != TaskRunning) {
				t.Fatalf("失败/超时不得派发后继: %+v", h.store.Run(run.ID))
			}
			if testCase.stopErr == nil && findTaskIn(h.store.Run(run.ID), "target").Status != TaskStopped {
				t.Fatalf("确认停止后原任务应停止: %+v", h.store.Run(run.ID))
			}
		})
	}
}

func TestTaskUpdatePendingIntentAfterRestartParksWithoutResend(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	opID := uuid.NewString()
	run.Tasks = append(run.Tasks, Task{ID: "update-" + opID, MemberID: "dev", Prompt: "更新",
		Status: TaskUpdatePending, DependsOn: []string{"target"}, UpdateID: opID,
		UpdateOf: "target", UpdateStrategy: "interrupt", UpdateStatus: TaskUpdateInterruptPending})
	saveTaskUpdateRun(t, h, run)
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "interrupt", "更新", run.Version)
	if err != nil || result.Status != TaskUpdateOutcomeUnknown || h.store.Run(run.ID).Status != RunWaitingInput {
		t.Fatalf("崩溃遗留中断意图只能停靠为未知: %+v err=%v", result, err)
	}
}

func TestTaskUpdateConcurrentReplayIsIdempotent(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	saveTaskUpdateRun(t, h, run)
	opID := uuid.NewString()
	const callers = 8
	var wg sync.WaitGroup
	results := make(chan *TaskUpdateResult, callers)
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", opID, "enqueue", "并发补充", run.Version)
			if err != nil {
				errs <- err
			} else {
				results <- result
			}
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("并发同操作不应报错: %v", err)
	}
	accepted := 0
	for result := range results {
		if !result.Duplicate {
			accepted++
		}
	}
	if accepted != 1 || len(h.store.Run(run.ID).Tasks) != 2 {
		t.Fatalf("并发重放应只有一次落成: accepted=%d tasks=%d", accepted, len(h.store.Run(run.ID).Tasks))
	}
}

// 原任务已失败时排队更新会立即被级联终止：直接拒绝并说明出口，不再返回 accepted。
func TestTaskUpdateEnqueueRejectsFailedTarget(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskFailed)
	run.Tasks = append(run.Tasks, Task{ID: "other", MemberID: "rev", Prompt: "并行", Status: TaskRunning, WriteLock: TaskWriteLockNone})
	saveTaskUpdateRun(t, h, run)
	if _, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), "enqueue", "补充", run.Version); !errors.Is(err, ErrTaskUpdateConflict) {
		t.Fatalf("原任务失败时排队更新应被拒绝: %v", err)
	}
	if got := len(h.store.Run(run.ID).Tasks); got != 2 {
		t.Fatalf("拒绝时不得新建任务: %d", got)
	}
}

// 中断更新取代原任务：更新继承原任务的依赖，下游改为等待更新，而不是随原任务停止被级联终止。
func TestTaskUpdateInterruptRewiresDependencies(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	run.Tasks[0].DependsOn = []string{"design"}
	run.Tasks = append([]Task{{ID: "design", MemberID: "lead", Status: TaskCompleted, Result: "设计"}}, run.Tasks...)
	run.Tasks = append(run.Tasks, Task{ID: "review", MemberID: "rev", Prompt: "审查", Status: TaskPlanned, DependsOn: []string{"target"}, WriteLock: TaskWriteLockNone})
	run.Tasks[1].SubmissionID = uuid.NewString()
	saveTaskUpdateRun(t, h, run)
	if _, _, err := h.queue.Enqueue("s-dev", run.Tasks[1].SubmissionID, "原任务"); err != nil {
		t.Fatal(err)
	}
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), "interrupt", "改方向", run.Version)
	if err != nil || result.Status != TaskUpdateAccepted {
		t.Fatalf("中断更新应受理: %+v %v", result, err)
	}
	fresh := h.store.Run(run.ID)
	update := findTaskIn(fresh, result.Task.ID)
	if len(update.DependsOn) != 1 || update.DependsOn[0] != "design" {
		t.Fatalf("更新应继承原任务依赖，而不是依赖已停止的原任务: %v", update.DependsOn)
	}
	if review := findTaskIn(fresh, "review"); len(review.DependsOn) != 1 || review.DependsOn[0] != update.ID {
		t.Fatalf("下游应改为等待更新: %v", review.DependsOn)
	}
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := &Run{ID: run.ID, TeamID: h.team.ID, Tasks: []Task{{ID: "review", DependsOn: []string{"target"}}}}
	for _, event := range events {
		if event.Type == EventTaskDependsRewired {
			applyJournalEventToRun(rebuilt, event)
		}
	}
	if rebuilt.Tasks[0].DependsOn[0] != update.ID {
		t.Fatalf("依赖改写应可从 journal 重建: %v", rebuilt.Tasks[0].DependsOn)
	}
}

// 中断意图在确认前遇到重启：恢复时记为结果未知并停靠，不自动重发也不静默丢失。
func TestRecoverRunParksPendingInterruptUpdate(t *testing.T) {
	h := newActionsExecHarness(t)
	run := taskUpdateRunFixture(TaskRunning)
	opID := uuid.NewString()
	run.Tasks = append(run.Tasks, Task{ID: "update-" + opID, MemberID: "dev", Prompt: "更新",
		Status: TaskUpdatePending, DependsOn: []string{"target"}, UpdateID: opID,
		UpdateOf: "target", UpdateStrategy: "interrupt", UpdateStatus: TaskUpdateInterruptPending})
	saveTaskUpdateRun(t, h, run)
	if err := h.service.RecoverRun(run.ID); err != nil {
		t.Fatal(err)
	}
	fresh := h.store.Run(run.ID)
	if update := findTaskIn(fresh, "update-"+opID); update.UpdateStatus != TaskUpdateOutcomeUnknown || fresh.Status != RunWaitingInput {
		t.Fatalf("重启遗留的中断意图应停靠为结果未知: %+v / %s", update, fresh.Status)
	}
}

// ---- 更新沿用原任务的工作线（docs/team-member-profiles-design.md §3）----

// TestTaskUpdateInheritsTargetThread 排队更新与中断更新都沿用原任务的工作线：
// 更新由原任务同一能力档承接，同一会话里已有原任务的提示与进展；事实随
// task_planned / task_update_intent 落 journal，重建后不丢。
func TestTaskUpdateInheritsTargetThread(t *testing.T) {
	for _, strategy := range []string{"enqueue", "interrupt"} {
		t.Run(strategy, func(t *testing.T) {
			h := newActionsExecHarness(t)
			run := taskUpdateRunFixture(TaskRunning)
			run.Tasks[0].ExecutionThreadID = "th_dev_target"
			run.Tasks[0].DispatchSessionID = "s-dev"
			run.Threads = []ExecutionThread{{ID: "th_dev_target", MemberID: "dev", ProviderSessionID: "s-dev", SourceTaskID: "target"}}
			run.Tasks[0].SubmissionID = uuid.NewString()
			saveTaskUpdateRun(t, h, run)
			if _, _, err := h.queue.Enqueue("s-dev", run.Tasks[0].SubmissionID, "原任务"); err != nil {
				t.Fatal(err)
			}
			if strategy == "interrupt" {
				// 仍在队列：撤销即确认停止，不需要会话侧取消。
				h.service.interruptAgentTurn = func(session Session, sentText string, _ TeamSubmission) error {
					t.Fatal("队列任务已确认撤销，不应再取消会话")
					return nil
				}
			}
			result, err := h.service.UpdateTask(h.team.ID, run.ID, "target", uuid.NewString(), strategy, "更新说明", run.Version)
			if err != nil {
				t.Fatalf("更新应受理: %v", err)
			}
			update := findTaskIn(h.store.Run(run.ID), result.Task.ID)
			if update.ExecutionThreadID != "th_dev_target" {
				t.Fatalf("更新应沿用原任务的工作线 th_dev_target，实际 %q", update.ExecutionThreadID)
			}
			events, err := h.journal.Replay()
			if err != nil {
				t.Fatal(err)
			}
			rebuilt := &Run{ID: run.ID, TeamID: h.team.ID}
			for _, event := range events {
				applyJournalEventToRun(rebuilt, event)
			}
			if got := findTaskIn(rebuilt, result.Task.ID).ExecutionThreadID; got != "th_dev_target" {
				t.Fatalf("journal 重建应恢复更新任务的工作线，实际 %q", got)
			}
		})
	}
}

// TestTaskUpdateDispatchesToTargetSession 集成面：排队更新在原任务完成后派进
// 原任务的会话（不是另开一条工作线），并带原任务结果。
func TestTaskUpdateDispatchesToTargetSession(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createRun(t, ModeSingle, []PlanTaskInput{{ID: "dev1", MemberID: "dev", Prompt: "实现接口", WriteLock: TaskWriteLockNone}})
	first := h.waitForTaskSession(t, run.ID, "dev1", "原任务派发")
	opID := uuid.NewString()
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "dev1", opID, "enqueue", "补充验收条件", h.store.Run(run.ID).Version)
	if err != nil {
		t.Fatalf("排队更新应受理: %v", err)
	}
	h.completeSubmission("s-dev", first.submissionID, first.text, "接口已实现。")
	second := h.waitForTaskSession(t, run.ID, result.Task.ID, "更新任务派发")
	if second.threadID != first.threadID {
		t.Fatalf("更新应派进原任务的会话 %s，实际 %s", first.threadID, second.threadID)
	}
	if !strings.Contains(second.text, "接口已实现。") {
		t.Fatalf("排队更新应带原任务结果:\n%s", second.text)
	}
	update := h.taskOf(run.ID, result.Task.ID)
	if update.ExecutionThreadID != h.taskOf(run.ID, "dev1").ExecutionThreadID {
		t.Fatalf("更新与原任务应同属一条工作线: %q vs %q", update.ExecutionThreadID, h.taskOf(run.ID, "dev1").ExecutionThreadID)
	}
}

// TestTaskUpdateInterruptDispatchesToTargetSession 集成面：中断更新取代原任务
// 后派进原任务的会话——Agent 在同一会话里看得到被中断任务的提示与进展。
func TestTaskUpdateInterruptDispatchesToTargetSession(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createRun(t, ModeSingle, []PlanTaskInput{{ID: "dev1", MemberID: "dev", Prompt: "实现接口", WriteLock: TaskWriteLockNone}})
	first := h.waitForTaskSession(t, run.ID, "dev1", "原任务派发")
	result, err := h.service.UpdateTask(h.team.ID, run.ID, "dev1", uuid.NewString(), "interrupt", "改变实现方向", h.store.Run(run.ID).Version)
	if err != nil || result.Status != TaskUpdateAccepted {
		t.Fatalf("中断更新应受理: %+v err=%v", result, err)
	}
	second := h.waitForTaskSession(t, run.ID, result.Task.ID, "更新任务派发")
	if second.threadID != first.threadID {
		t.Fatalf("中断更新应派进被中断任务的会话 %s，实际 %s", first.threadID, second.threadID)
	}
	if findTaskIn(h.store.Run(run.ID), "dev1").Status != TaskStopped {
		t.Fatalf("原任务应已停止: %+v", findTaskIn(h.store.Run(run.ID), "dev1"))
	}
}
