package team

// redelivery_test.go 覆盖「重派是否重新注入首派上下文」的口径：工作线绑定
// 只说明重派会发到哪个会话，会话确实收到过本工作线的 prompt（task_running
// 事实，ExecutionThread.DeliveredSessionID）才说明里面已有上下文。首派已
// 记账但会话从未收到 prompt 时（队列发送失败后的受限重试、崩溃在记账与入队
// 之间），重派必须重新给到交接包、迁移转录、续用简报与侦察包。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// delegateContinuation 发起续轮并让 Lead 把任务委派给 dev：dev 在前情 Run 里
// 没有可续用的会话，首派是新建会话 + 交接包。返回 Run 与首派入账。
func delegateContinuation(t *testing.T, h *dispatchHarness, prior *Run) (*Run, fakeQueueEntry) {
	t.Helper()
	run, err := h.service.CreateConversationAmendRun(h.team, prior.ID, "continuation", "补上断点续传", nil)
	if err != nil {
		t.Fatal(err)
	}
	leadID, sent := h.waitForSubmission(t, "s-lead", "续轮主控")
	h.completeSubmission("s-lead", leadID, sent,
		`<team-actions>{"actions":[{"type":"delegate","sourceTaskId":"lead","round":1,"member":"dev","task":"实现断点续传","writeLock":"none"}]}</team-actions>`)
	entry := h.waitForTaskSession(t, run.ID, "lead-d1-0", "dev 任务派发")
	return h.store.Run(run.ID), entry
}

// rebuildRunFromJournal 用 journal 重建 Run（快照损坏后的恢复口径）。
func rebuildRunFromJournal(t *testing.T, h *dispatchHarness, runID string) *Run {
	t.Helper()
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	store := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	team := h.team.Clone()
	team.Version = 0
	if err := store.SaveTeam(team); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs.json"), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	store = LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	store.RebuildRunsFromJournal(events)
	rebuilt := store.Run(runID)
	if rebuilt == nil {
		t.Fatalf("journal 重建应恢复 Run %s", runID)
	}
	return rebuilt
}

// deliveredSessionOf 返回任务所在工作线在快照与 journal 重建里的送达会话。
func deliveredSessionOf(run *Run, taskID string) string {
	task := findTaskIn(run, taskID)
	if task == nil {
		return "<missing task>"
	}
	thread := findThreadIn(run, executionThreadIDForTask(task))
	if thread == nil {
		return "<missing thread>"
	}
	return thread.DeliveredSessionID
}

// failQueueSend 模拟队列发送失败：账本落 failed，会话里没有本任务的回合。
func failQueueSend(h *dispatchHarness, entry fakeQueueEntry, errText string) {
	h.queue.setStatus(entry.threadID, entry.submissionID, SubStatusFailed, errText)
}

// 首派已记账（thread_bound + dispatchSessionId）但队列发送失败：会话从未
// 收到 prompt，受限重试的重派必须重新注入交接包。
func TestRedeliveryReinjectsHandoffWhenSessionNeverReceivedPrompt(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	run, first := delegateContinuation(t, h, prior)
	if !strings.Contains(first.text, teamHandoffHeader) {
		t.Fatalf("首派到新会话应带交接包:\n%s", first.text)
	}
	failQueueSend(h, first, "connection reset by peer")
	second := h.waitForNthSubmission(t, first.threadID, 2, "瞬态失败后的重派")
	if second.submissionID == first.submissionID {
		t.Fatal("重派应使用新 attempt 的提交 ID")
	}
	if !strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("会话从未收到首派，重派必须重新注入交接包:\n%s", second.text)
	}

	// 重派送达并完成：工作线记下已送达的会话，journal 重建口径一致。
	h.completeSubmission(first.threadID, second.submissionID, second.text, "续传已完成。")
	waitFor(t, "重派完成任务", func() bool { return h.taskOf(run.ID, "lead-d1-0").Status == TaskCompleted })
	fresh := h.store.Run(run.ID)
	if got := deliveredSessionOf(fresh, "lead-d1-0"); got != first.threadID {
		t.Fatalf("回合可见后应记录送达会话 %s，实际 %q", first.threadID, got)
	}
	if rebuilt := deliveredSessionOf(rebuildRunFromJournal(t, h, run.ID), "lead-d1-0"); rebuilt != first.threadID {
		t.Fatalf("journal 重建的送达会话应与快照一致，实际 %q", rebuilt)
	}
	// 快照往返：送达标记随 team-runs.json 落盘再读回（线程是手工序列化）。
	dir := t.TempDir()
	disk := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	seedTeam, seedRun := h.team.Clone(), fresh.Clone()
	seedTeam.Version, seedRun.Version = 0, 0
	if err := disk.SaveTeam(seedTeam); err != nil {
		t.Fatal(err)
	}
	if err := disk.SaveRun(seedRun); err != nil {
		t.Fatal(err)
	}
	reloaded := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json")).Run(run.ID)
	if got := deliveredSessionOf(reloaded, "lead-d1-0"); got != first.threadID {
		t.Fatalf("送达会话应随快照持久化，实际 %q", got)
	}
}

// 会话确实收到过首派（回合可见后才失败）：重派沿用会话，不重复注入交接包。
func TestRedeliverySkipsHandoffWhenSessionAlreadyReceivedPrompt(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	run, first := delegateContinuation(t, h, prior)
	h.resolver.setSession(first.threadID, newFakeSession(first.threadID, "/tmp/dev",
		turnFailedView(first.text, "request timeout after 30s")))
	h.queue.setStatus(first.threadID, first.submissionID, SubStatusAccepted, "")
	second := h.waitForNthSubmission(t, first.threadID, 2, "瞬态失败后的重派")
	if strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("会话里已有首派上下文，重派不应重复注入交接包:\n%s", second.text)
	}
	if got := deliveredSessionOf(h.store.Run(run.ID), "lead-d1-0"); got != first.threadID {
		t.Fatalf("回合可见即应记录送达会话 %s，实际 %q", first.threadID, got)
	}
	if rebuilt := deliveredSessionOf(rebuildRunFromJournal(t, h, run.ID), "lead-d1-0"); rebuilt != first.threadID {
		t.Fatalf("journal 重建的送达会话应与快照一致，实际 %q", rebuilt)
	}
}

// 迁移：首派的压缩转录随队列发送失败一起丢失，重派必须重新迁移。
func TestRedeliveryReinjectsMigratedTranscript(t *testing.T) {
	h, prior := continuityFixture(t, 3*time.Hour, 80000, 200000, false)
	run, first, sessionID := runContinuation(t, h, prior)
	if sessionID == continuityOldSession || !strings.Contains(first.text, teamMigratedHeader) {
		t.Fatalf("前置：首派应是迁移到新会话，实际 %s:\n%s", sessionID, first.text)
	}
	failQueueSend(h, first, "connection reset by peer")
	second := h.waitForNthSubmission(t, sessionID, 2, "瞬态失败后的重派")
	if second.threadID != sessionID || !strings.Contains(second.text, teamMigratedHeader) ||
		!strings.Contains(second.text, "chunk.go 第 40 行起") || !strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("会话从未收到首派，重派必须重新注入交接包与迁移转录:\n%s", second.text)
	}
	if payload := continuityDispatchPayload(t, h, continuityExecutionTask(run).ID); payload["sessionContinuity"] != ContinuityMigrate {
		t.Fatalf("重派的派发事件应记录迁移: %+v", payload)
	}
}

// 续用：首派的增量简报随队列发送失败一起丢失，重派补同样的增量简报。
func TestRedeliveryReinjectsResumeBriefing(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	_, first, sessionID := runContinuation(t, h, prior)
	if sessionID != continuityOldSession || !strings.Contains(first.text, teamResumeHeader) {
		t.Fatalf("前置：首派应是续用旧会话，实际 %s:\n%s", sessionID, first.text)
	}
	failQueueSend(h, first, "connection reset by peer")
	second := h.waitForNthSubmission(t, sessionID, 2, "瞬态失败后的重派")
	if !strings.Contains(second.text, teamResumeHeader) || strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("会话从未收到首派，重派应补增量简报而不是裸提示词:\n%s", second.text)
	}
}

// 侦察包随主任务首派冻结；首派没送到会话时重派必须重新附带。
func TestRedeliveryReinjectsScoutPack(t *testing.T) {
	h, _ := scoutFixture(t)
	run, scoutSession, scoutEntry := startScoutedRun(t, h)
	pack := `摸清了。<team-context-pack>{"files":[{"path":"internal/upload/chunk.go","lines":"10-20","why":"分片写入"}],"tests":["go test ./internal/upload"],"confidence":"high"}</team-context-pack>`
	h.completeSubmission(scoutSession, scoutEntry.submissionID, scoutEntry.text, pack)
	main := waitForMainDispatch(t, h, run)
	if !strings.Contains(main.text, teamContextPackHead) {
		t.Fatalf("前置：首派应带侦察结果:\n%s", main.text)
	}
	failQueueSend(h, main, "connection reset by peer")
	second := h.waitForNthSubmission(t, main.threadID, 2, "瞬态失败后的重派")
	if !strings.Contains(second.text, teamContextPackHead) || !strings.Contains(second.text, "internal/upload/chunk.go:10-20") {
		t.Fatalf("会话从未收到首派，重派必须重新附带侦察包:\n%s", second.text)
	}
	scouts := 0
	for _, task := range h.store.Run(run.ID).Tasks {
		if task.ScoutFor == "lead-d1-0" {
			scouts++
		}
	}
	if scouts != 1 {
		t.Fatalf("重派不得再插一个侦察任务，实际侦察任务 %d 个", scouts)
	}
}

// 崩溃在记账与入队之间：重启对账按「账本确无条目」回 ready 重派，同一
// attempt 的重派必须给出与首派相同的上下文（交接包在、输入哈希不漂移）。
func TestRedeliveryAfterCrashBeforeEnqueueKeepsHandoffAndHash(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	run, first := delegateContinuation(t, h, prior)
	before := continuityDispatchPayload(t, h, "lead-d1-0")
	// 原服务不再派发（准入缝全拒）：重派只能来自下面的重启服务，账本归属可判定。
	h.service.Admission = admissionHook(func(*Task, *TeamMember, Session) bool { return false })
	// 模拟重启：新服务共享快照与 journal，但账本是空的（enqueue 未落盘）。
	ledger := newFakeQueue()
	restarted := NewService(h.store, h.journal, ledger, h.resolver)
	restarted.ExecutionSessions = h.service.ExecutionSessions
	restarted.waitSlice = 2 * time.Millisecond
	if err := restarted.RecoverRun(run.ID); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	var second fakeQueueEntry
	waitFor(t, "对账重派入队", func() bool {
		entries := ledger.entriesFor(first.threadID)
		if len(entries) == 0 {
			return false
		}
		second = entries[0]
		return true
	})
	if second.submissionID != first.submissionID {
		t.Fatalf("账本确无条目的重派应沿用同一 attempt 的提交 ID: %s vs %s", second.submissionID, first.submissionID)
	}
	if !strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("会话从未收到首派，对账重派必须重新注入交接包:\n%s", second.text)
	}
	after := continuityDispatchPayload(t, h, "lead-d1-0")
	if after["attempt"] != before["attempt"] || after["inputHash"] != before["inputHash"] {
		t.Fatalf("同一 attempt 的重派输入哈希不得漂移: 前=%+v 后=%+v", before, after)
	}
	// 对账重派仍未送达：重启对账（账本有序号、快照已落派发）不得再判哈希漂移。
	if rebuilt := deliveredSessionOf(rebuildRunFromJournal(t, h, run.ID), "lead-d1-0"); rebuilt != "" {
		t.Fatalf("会话从未收到 prompt，重建的工作线不应标记送达: %q", rebuilt)
	}
}

// 队列发送因额度失败：任务停靠、Run 等待用户；resume 后的重飞同样要把首派
// 丢掉的交接包补上（会话从头到尾没收到过 prompt）。
func TestRedeliveryAfterParkedResumeReinjectsHandoff(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	run, first := delegateContinuation(t, h, prior)
	failQueueSend(h, first, "账户额度不足，请充值后重试")
	waitFor(t, "Run 停靠", func() bool { return h.store.Run(run.ID).Status == RunWaitingInput })
	if task := h.taskOf(run.ID, "lead-d1-0"); task.Status != TaskStopped || task.Outcome != OutcomeQuota {
		t.Fatalf("前置：任务应停靠（quota）: %+v", task)
	}
	if _, err := h.service.Resume(run.ID); err != nil {
		t.Fatalf("resume 失败: %v", err)
	}
	second := h.waitForNthSubmission(t, first.threadID, 2, "停靠重飞")
	if !strings.Contains(second.text, teamHandoffHeader) {
		t.Fatalf("停靠重飞时会话仍未收到过 prompt，必须重新注入交接包:\n%s", second.text)
	}
}
