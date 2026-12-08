package team

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 暂停与停靠后的派发、超时与重试预算（N17/N18/N28），以及结果未知任务的写锁（N19）。

// 停靠任务经 resume 重派换新 attempt，但这不是失败重试：之后的一次瞬断
// 仍在受限重试预算内（MaxTaskRetries=1），不会直接 failed。
func TestParkedRedispatchDoesNotConsumeRetryBudget(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createRun(t, ModeSingle, nil)
	firstSub, sentText := h.waitForSubmission(t, "s-lead", "lead 任务")
	h.resolver.setSession("s-lead", newFakeSession("s-lead", "/tmp/lead",
		turnFailedView(sentText, "账户额度不足，请充值后重试")))
	h.queue.setStatus("s-lead", firstSub, SubStatusAccepted, "")
	waitFor(t, "run 停靠", func() bool { return h.store.Run(run.ID).Status == RunWaitingInput })
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	var secondSub string
	waitFor(t, "停靠任务重派", func() bool {
		entries := h.queue.entriesFor("s-lead")
		if len(entries) >= 2 {
			secondSub = entries[1].submissionID
			return true
		}
		return false
	})
	if task := h.taskOf(run.ID, "lead"); task.Attempt != 2 || task.ParkedRedispatches != 1 {
		t.Fatalf("停靠重派应记 attempt=2、parkedRedispatches=1: %+v", task)
	}
	dispatches := aimdEventOf(t, h.journal, run.ID, EventTaskDispatching)
	if last := dispatches[len(dispatches)-1]; last["parkedRedispatches"] != json.Number("1") {
		t.Fatalf("派发事实应携带 parkedRedispatches 供 journal 重建: %+v", last)
	}
	h.resolver.setSession("s-lead", newFakeSession("s-lead", "/tmp/lead",
		turnFailedView(sentText, "connection reset by peer")))
	h.queue.setStatus("s-lead", secondSub, SubStatusAccepted, "")
	waitFor(t, "瞬断进入受限重试", func() bool {
		task := h.taskOf(run.ID, "lead")
		return task.Status == TaskFailed || task.Attempt == 3
	})
	if task := h.taskOf(run.ID, "lead"); task.Status == TaskFailed {
		t.Fatalf("停靠重派不应占用重试预算，瞬断应重试而非失败: %+v", task)
	}
}

// 暂停期间在途任务的超时不计时；resume 后从当前时刻重新起算。
func TestPauseFreezesTaskTimeout(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.Policy.TaskTimeoutSecs = 1
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	run := h.createRun(t, ModeSingle, nil)
	submissionID, sentText := h.waitForSubmission(t, "s-lead", "lead 任务")
	h.service.cancelAgentTurn = func(Session, string, TeamSubmission) bool { return true }
	h.queue.setStatus("s-lead", submissionID, SubStatusAccepted, "")
	h.resolver.setSession("s-lead", newFakeSession("s-lead", "/tmp/lead", turnInProgress(sentText)))
	waitFor(t, "任务 running", func() bool { return h.taskOf(run.ID, "lead").Status == TaskRunning })
	if _, err := h.service.Pause(run.ID); err != nil {
		t.Fatalf("pause 失败: %v", err)
	}
	if waitForSoft(1500*time.Millisecond, "暂停期间任务超时", func() bool {
		return h.taskOf(run.ID, "lead").Status == TaskFailed
	}) {
		t.Fatal("暂停期间任务超时不得触发")
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	if waitForSoft(300*time.Millisecond, "resume 后立即超时", func() bool {
		return h.taskOf(run.ID, "lead").Status == TaskFailed
	}) {
		t.Fatal("resume 后任务超时应从当前时刻重新起算")
	}
	waitFor(t, "resume 后照常超时", func() bool { return h.taskOf(run.ID, "lead").Status == TaskFailed })
}

// 已进入派发池、停在锁外慢 I/O 的任务：期间 Run 被暂停，记账复查放弃派发，
// 任务保持未派发；resume 后由循环恰好派发一次。
func TestPauseDuringDispatchWindowAbandonsDispatch(t *testing.T) {
	h := newDispatchHarness(t)
	h.resolver.setSession("s-lead", newFakeSession("s-lead", "/tmp/lead"))
	entered, release := make(chan struct{}, 1), make(chan struct{})
	h.service.Admission = admissionHook(func(task *Task, member *TeamMember, session Session) bool {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return true
	})
	run := h.createRun(t, ModeSingle, nil)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("派发 worker 未到达准入缝")
	}
	if _, err := h.service.Pause(run.ID); err != nil {
		t.Fatalf("pause 失败: %v", err)
	}
	close(release)
	waitFor(t, "派发 worker 收尾", func() bool {
		h.service.mu.Lock()
		state := h.service.runs[run.ID]
		h.service.mu.Unlock()
		if state == nil {
			return false
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		return !state.pendingDispatch["lead"]
	})
	if entries := h.queue.entriesFor("s-lead"); len(entries) != 0 {
		t.Fatalf("暂停后不应入队: %+v", entries)
	}
	if task := h.taskOf(run.ID, "lead"); task.Status != TaskPlanned && task.Status != TaskReady {
		t.Fatalf("任务应保持未派发: %+v", task)
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	h.waitForSubmission(t, "s-lead", "resume 后派发")
	if entries := h.queue.entriesFor("s-lead"); len(entries) != 1 {
		t.Fatalf("resume 后应恰好派发一次: %+v", entries)
	}
}

// unknownExclusive 让 run 的独占写任务 taskID 落 outcome_unknown（账本未知 +
// 会话空闲且无本任务 turn），run 停 waiting_input。
func unknownExclusive(t *testing.T, h *dispatchHarness, runID, sessionID, taskID, label string) {
	t.Helper()
	sub, _ := h.waitForSubmission(t, sessionID, label)
	h.queue.setStatus(sessionID, sub, SubStatusUnknown, "")
	h.resolver.setSession(sessionID, newFakeSession(sessionID, "/shared-ws"))
	waitFor(t, taskID+" 结果未知", func() bool { return h.taskOf(runID, taskID).Status == TaskOutcomeUnknown })
	waitFor(t, "run 停靠", func() bool { return h.store.Run(runID).Status == RunWaitingInput })
}

// 结果未知的回合可能仍在写目录：写锁保留到用户处理，其他 Run 的同目录写任务
// 不得并发派发；resume 后 Run 直接折叠终局时锁随之释放。
func TestUnknownOutcomeKeepsWriteLockUntilRunFinishes(t *testing.T) {
	h := newDispatchHarness(t)
	h.resolver.setCwd("s-lead", "/shared-ws")
	h.resolver.setCwd("s-dev", "/shared-ws")
	run1 := h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "w1", MemberID: "lead", Prompt: "独占写入一", WriteLock: TaskWriteLockExclusive},
	})
	unknownExclusive(t, h, run1.ID, "s-lead", "w1", "w1 派发")
	if holder := h.service.locks.Holder(h.team.ProjectCwd); holder != "w1" {
		t.Fatalf("结果未知的任务应保留写锁，实际持有者 %q", holder)
	}
	h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "w2", MemberID: "dev", Prompt: "独占写入二", WriteLock: TaskWriteLockExclusive},
	})
	if waitForSoft(300*time.Millisecond, "w2 抢先派发", func() bool {
		_, ok := h.queue.firstEntry("s-dev")
		return ok
	}) {
		t.Fatal("结果未知的任务持锁期间，同目录写任务不得派发")
	}
	if _, err := h.service.Resume(run1.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	h.waitForSubmission(t, "s-dev", "run1 终局后 w2 派发")
	waitFor(t, "w2 持锁", func() bool { return h.service.locks.Holder(h.team.ProjectCwd) == "w2" })
}

// 用户核查后继续本 Run：循环重启即释放结果未知任务保留的锁，本 Run 后续的
// 同目录写任务不会被自己的旧锁挡住。
func TestResumeReleasesUnknownTaskLockForOwnRun(t *testing.T) {
	h := newDispatchHarness(t)
	h.resolver.setCwd("s-lead", "/shared-ws")
	h.resolver.setCwd("s-dev", "/shared-ws")
	run := h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "w1", MemberID: "lead", Prompt: "独占写入一", WriteLock: TaskWriteLockExclusive},
		{ID: "w2", MemberID: "dev", Prompt: "独占写入二", WriteLock: TaskWriteLockExclusive},
	})
	unknownExclusive(t, h, run.ID, "s-lead", "w1", "w1 派发")
	if _, ok := h.queue.firstEntry("s-dev"); ok {
		t.Fatal("w1 持锁期间 w2 不应派发")
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	h.waitForSubmission(t, "s-dev", "resume 后 w2 派发")
	waitFor(t, "w2 持锁", func() bool { return h.service.locks.Holder(h.team.ProjectCwd) == "w2" })
}

func TestRecoveryRestoresUnknownTaskWorkspaceLock(t *testing.T) {
	h := newDispatchHarness(t)
	// 共享写任务的锁键是团队项目目录（能力档成员不绑定会话）。
	cwd := h.team.ProjectCwd
	task := Task{
		ID: "unknown-writer", MemberID: "dev", Status: TaskOutcomeUnknown,
		SubmissionID: uuid.NewString(), DispatchSessionID: "s-dev", SentText: "still writing",
		Attempt: 1, WriteLock: TaskWriteLockExclusive,
	}
	run := inflightRun(task)
	run.ID, run.TeamID, run.Status, run.StopReason = "restart-lock", h.team.ID, RunWaitingInput, "发送结果未知，需人工对账"
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.resolver.setSession("s-dev", newFakeSession("s-dev", cwd, turnInProgress("still writing")))
	if _, _, err := h.queue.Enqueue("s-dev", task.SubmissionID, task.SentText); err != nil {
		t.Fatal(err)
	}
	h.queue.setStatus("s-dev", task.SubmissionID, SubStatusUnknown, "")
	if err := h.service.RecoverRun(run.ID); err != nil {
		t.Fatal(err)
	}
	if h.taskOf(run.ID, task.ID).Status != TaskOutcomeUnknown {
		t.Fatal("重启恢复不得更改结果未知任务")
	}
	if h.service.locks.Acquire(cwd, taskLockKey("other-run", "other-task")) {
		t.Fatal("仍可能写入的未知任务恢复后必须保护同一工作区")
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatal(err)
	}
	if !h.service.locks.Acquire(cwd, taskLockKey("other-run", "other-task")) {
		t.Fatal("用户核查后继续应释放守卫")
	}
}

func TestUnknownTaskWithoutCwdBlocksTeamWrites(t *testing.T) {
	h := newDispatchHarness(t)
	task := Task{
		ID: "unknown-writer", MemberID: "dev", Status: TaskOutcomeUnknown,
		DispatchSessionID: "s-dev", WriteLock: TaskWriteLockExclusive,
	}
	run := inflightRun(task)
	run.TeamID = h.team.ID
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	// 团队没有项目目录时无法定位共享写任务的工作区。
	h.team.ProjectCwd = ""
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	if err := h.service.RecoverAll(); err != nil {
		t.Fatal(err)
	}
	if h.service.locks.acquire(h.team.ID, "/repo", "other-task") {
		t.Fatal("无法定位未知写任务时必须阻止该团队的新写派发")
	}
	if !h.service.locks.acquire("different-team", "/unrelated", "other-task") {
		t.Fatal("目录未知的守卫不应冻结其他团队")
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatal(err)
	}
	if !h.service.locks.acquire(h.team.ID, "/repo", "other-task") {
		t.Fatal("恢复的团队级守卫应在用户核查后释放")
	}
}

func TestUnknownACPSubmissionDoesNotMatchTurnByText(t *testing.T) {
	const text = "same text from an older ACP attempt"
	session := newFakeSession("s-dev", "/tmp/dev", turnCompleted(text, "stale result"))
	submission := TeamSubmission{Status: SubStatusUnknown, ReceiptRequired: true}
	if turn := matchSubmissionTurn(session, session.Snapshot(), text, submission); turn != nil {
		t.Fatalf("unknown ACP submission matched an older turn by text: %v", turn)
	}
}
