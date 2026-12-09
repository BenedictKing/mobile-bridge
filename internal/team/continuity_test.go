package team

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type stubContinuityTranscripts struct{ text string }

func (s stubContinuityTranscripts) BoundedTranscript(string, string) (string, bool, error) {
	return s.text, false, nil
}

const continuityOldSession = "s-lead-execution-old"

// continuityFixture 建一个已结束的上一轮 Run：Lead 自委派的执行线程绑定在
// continuityOldSession，并按参数设置旧会话的闲置时长、上下文占用与回合状态。
func continuityFixture(t *testing.T, idle time.Duration, used, size int, running bool) (*dispatchHarness, *Run) {
	t.Helper()
	h := newDispatchHarness(t)
	h.team.Policy.AutoDispatch = true
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	h.service.ExecutionSessions = &fakeExecutionSessionProvisioner{resolver: h.resolver, sessions: map[string]string{}}
	h.service.Transcripts = stubContinuityTranscripts{text: "用户：实现上传接口\n助手：已完成分片上传，chunk.go 第 40 行起"}
	ended := time.Now().Add(-idle)
	impl := completedTask("prior-impl", "lead", "完成了分片上传", "internal/upload/chunk.go")
	impl.ExecutionContext = ExecutionContextLeadRun
	impl.ExecutionThreadID = "th_lead_execution"
	impl.DispatchSessionID = continuityOldSession
	prior := &Run{ID: "prior", TeamID: h.team.ID, Goal: "实现上传接口", Status: RunCompleted,
		CreatedAt: ended.Add(-time.Hour), UpdatedAt: ended, Tasks: []Task{impl},
		Threads: []ExecutionThread{{ID: "th_lead_execution", MemberID: "lead", ExecutionContext: ExecutionContextLeadRun,
			AgentKind: "kimi", ProviderSessionID: continuityOldSession, ProfileSettings: memberOf(h.team, "lead").executionSettings(),
			SourceTaskID: "prior-impl", CreatedAt: ended, UpdatedAt: ended}}}
	if err := h.store.SaveRun(prior); err != nil {
		t.Fatal(err)
	}
	h.resolver.setCwd(continuityOldSession, h.team.ProjectCwd)
	h.resolver.setSession(continuityOldSession, newFakeSession(continuityOldSession, h.team.ProjectCwd, func(view *acpview.View) {
		turn := view.BeginTurn("旧任务")
		if !running {
			turn.Set("status", "completed")
		}
		if size > 0 {
			usage := jsoncompat.NewObject()
			usage.Set("used", jsoncompat.Num(used))
			usage.Set("size", jsoncompat.Num(size))
			view.Usage = usage
		}
	}))
	return h, prior
}

// runContinuation 发起续轮并让 Lead 自委派一个执行任务，返回该任务收到的派发。
func runContinuation(t *testing.T, h *dispatchHarness, prior *Run) (*Run, fakeQueueEntry, string) {
	t.Helper()
	run, err := h.service.CreateConversationAmendRun(h.team, prior.ID, "continuation", "补上断点续传", nil)
	if err != nil {
		t.Fatal(err)
	}
	leadID, sent := h.waitForSubmission(t, "s-lead", "续轮主控")
	h.completeSubmission("s-lead", leadID, sent,
		`<team-actions>{"actions":[{"type":"delegate","sourceTaskId":"lead","round":1,"member":"lead","task":"实现断点续传","writeLock":"exclusive"}]}</team-actions>`)
	for _, sessionID := range []string{continuityOldSession, "s-lead-execution-" + run.ID} {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if entry, ok := h.queue.firstEntry(sessionID); ok {
				return h.store.Run(run.ID), entry, sessionID
			}
			fresh := h.store.Run(run.ID)
			if task := continuityExecutionTask(fresh); task != nil && task.DispatchSessionID != "" && task.DispatchSessionID != sessionID {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Fatalf("执行任务没有派发: %+v", h.store.Run(run.ID).Tasks)
	return nil, fakeQueueEntry{}, ""
}

func continuityExecutionTask(run *Run) *Task {
	for i := range run.Tasks {
		if run.Tasks[i].ExecutionContext == ExecutionContextLeadRun {
			return &run.Tasks[i]
		}
	}
	return nil
}

func continuityStats(t *testing.T, h *dispatchHarness, run *Run) ContextStat {
	t.Helper()
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	return ComputeRunStats(events, run, h.team.Policy, time.Now()).Context
}

func TestContinuityResumesRecentlyFinishedSession(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	run, entry, sessionID := runContinuation(t, h, prior)
	if sessionID != continuityOldSession {
		t.Fatalf("刚结束、占用低的旧会话应直接续用，实际派发到 %s", sessionID)
	}
	if !strings.Contains(entry.text, teamResumeHeader) || strings.Contains(entry.text, teamHandoffHeader) ||
		!strings.Contains(entry.text, "run=prior") {
		t.Fatalf("续用只发增量简报，不发交接包:\n%s", entry.text)
	}
	thread := findThreadIn(run, continuityExecutionTask(run).ExecutionThreadID)
	if thread == nil || thread.ResumedFromRunID != "prior" || thread.ProviderSessionID != continuityOldSession {
		t.Fatalf("线程应记录续用来源: %+v", thread)
	}
	if stats := continuityStats(t, h, run); stats.Resumed != 1 || stats.Migrated != 0 {
		t.Fatalf("统计应记录一次续用: %+v", stats)
	}
}

func TestContinuityMigratesLongIdleLargeSession(t *testing.T) {
	h, prior := continuityFixture(t, 3*time.Hour, 80000, 200000, false)
	run, entry, sessionID := runContinuation(t, h, prior)
	if sessionID == continuityOldSession {
		t.Fatal("闲置已久且历史长的会话不应续用（缓存已冷，要按原价重读整段历史）")
	}
	if !strings.Contains(entry.text, teamMigratedHeader) || !strings.Contains(entry.text, "chunk.go 第 40 行起") ||
		!strings.Contains(entry.text, teamHandoffHeader) {
		t.Fatalf("迁移应注入交接包与旧会话压缩转录:\n%s", entry.text)
	}
	if stats := continuityStats(t, h, run); stats.Migrated != 1 || stats.Resumed != 0 {
		t.Fatalf("统计应记录一次迁移: %+v", stats)
	}
}

func TestContinuityResumesLongIdleShortSession(t *testing.T) {
	h, prior := continuityFixture(t, 3*time.Hour, 40000, 200000, false)
	if _, _, sessionID := runContinuation(t, h, prior); sessionID != continuityOldSession {
		t.Fatalf("历史很短时即使缓存已冷也应续用，实际 %s", sessionID)
	}
}

func TestContinuityMigratesWarmButFullSession(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 150000, 200000, false)
	if _, entry, sessionID := runContinuation(t, h, prior); sessionID == continuityOldSession || !strings.Contains(entry.text, teamMigratedHeader) {
		t.Fatalf("占用过高的会话应迁移而非续用: %s", sessionID)
	}
}

func TestContinuityLeavesInProgressSessionAlone(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, true)
	run, entry, sessionID := runContinuation(t, h, prior)
	if sessionID == continuityOldSession || strings.Contains(entry.text, teamMigratedHeader) || !strings.Contains(entry.text, teamHandoffHeader) {
		t.Fatalf("仍在进行的旧会话既不续用也不迁移，只新建 + 交接包: %s\n%s", sessionID, entry.text)
	}
	if stats := continuityStats(t, h, run); stats.Resumed+stats.Migrated != 0 {
		t.Fatalf("统计不应记成续用或迁移: %+v", stats)
	}
	payload := continuityDispatchPayload(t, h, continuityExecutionTask(run).ID)
	if payload["sessionContinuity"] != ContinuityNew || payload["continuityFromRunId"] != "prior" ||
		!strings.Contains(payloadString(payload, "continuityReason"), "进行中") {
		t.Fatalf("应找到上一轮会话并因仍在进行而新建: %+v", payload)
	}
}

func TestContinuitySkipsSessionHeldByAnotherActiveRun(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	other := &Run{ID: "other", TeamID: h.team.ID, Status: RunDispatching, CreatedAt: time.Now(),
		Threads: []ExecutionThread{{ID: "th_lead_execution", MemberID: "lead", ProviderSessionID: continuityOldSession}}}
	if err := h.store.SaveRun(other); err != nil {
		t.Fatal(err)
	}
	run, _, sessionID := runContinuation(t, h, prior)
	if sessionID == continuityOldSession {
		t.Fatal("被其他未结束 Run 占用的会话不得续用")
	}
	if payload := continuityDispatchPayload(t, h, continuityExecutionTask(run).ID); payload["continuityFromRunId"] != nil {
		t.Fatalf("被占用的候选应直接跳过: %+v", payload)
	}
}

func TestContinuityPolicyOffAlwaysCreatesNewSession(t *testing.T) {
	h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
	h.team.Policy.SessionContinuity = SessionContinuityOff
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	if _, entry, sessionID := runContinuation(t, h, prior); sessionID == continuityOldSession || !strings.Contains(entry.text, teamHandoffHeader) {
		t.Fatalf("关闭续用后应新建会话并发交接包: %s", sessionID)
	}
}

func TestContinuityStartsNewSessionIfProfileSettingsDoNotMatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*TeamMember, *ExecutionThread)
	}{
		{"model changed", func(member *TeamMember, thread *ExecutionThread) {
			thread.ProfileSettings.Model = "old-model"
			member.Model = "new-model"
		}},
		{"effort changed", func(member *TeamMember, thread *ExecutionThread) {
			thread.ProfileSettings.Effort = "high"
			member.Effort = "low"
		}},
		{"reset to agent defaults", func(_ *TeamMember, thread *ExecutionThread) {
			thread.ProfileSettings.Model = "old-model"
		}},
		{"legacy binding with unknown settings", func(_ *TeamMember, thread *ExecutionThread) {
			thread.ProfileSettings = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
			member := memberOf(h.team, "lead")
			tc.change(member, &prior.Threads[0])
			if err := h.store.SaveTeam(h.team); err != nil {
				t.Fatal(err)
			}
			if err := h.store.SaveRun(prior); err != nil {
				t.Fatal(err)
			}
			run, entry, sessionID := runContinuation(t, h, prior)
			if sessionID == continuityOldSession || !strings.Contains(entry.text, "internal/upload/chunk.go") ||
				strings.Contains(entry.text, teamResumeHeader) {
				t.Fatalf("应按新设置创建会话并发送前情，实际会话 %s:\n%s", sessionID, entry.text)
			}
			thread := findThreadIn(run, continuityExecutionTask(run).ExecutionThreadID)
			if thread == nil || thread.ProfileSettings == nil || *thread.ProfileSettings != *member.executionSettings() {
				t.Fatalf("新会话未记录能力档设置: %+v", thread)
			}
		})
	}
}

func TestContinuityClaimIsExclusiveAcrossThreads(t *testing.T) {
	h := newDispatchHarness(t)
	if err := h.store.SaveRun(&Run{ID: "r1", TeamID: h.team.ID, Status: RunDispatching}); err != nil {
		t.Fatal(err)
	}
	if !h.service.claimSession(h.team.ID, "s-x", "r1", "th-a") || !h.service.claimSession(h.team.ID, "s-x", "r1", "th-a") {
		t.Fatal("同一线程重复认领应幂等成功")
	}
	if h.service.claimSession(h.team.ID, "s-x", "r1", "th-b") {
		t.Fatal("同一会话不得被第二条线程认领")
	}
	run := h.store.Run("r1")
	run.Status = RunCompleted
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if !h.service.claimSession(h.team.ID, "s-x", "r2", "th-c") {
		t.Fatal("认领随 Run 结束失效")
	}
}

func continuityDispatchPayload(t *testing.T, h *dispatchHarness, taskID string) map[string]any {
	t.Helper()
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == EventTaskDispatching && payloadString(event.Payload, "taskId") == taskID {
			return event.Payload
		}
	}
	t.Fatalf("没有找到 %s 的派发事件", taskID)
	return nil
}

// lazyCwdResolver 模拟重启后的会话解析：会话打开前查不到工作目录（Cwd 返回
// 空串——live 句柄与 list 缓存都没有），Resolve 打开后才查得到。
type lazyCwdResolver struct {
	SessionResolver
	mu     sync.Mutex
	opened map[string]bool
}

func (r *lazyCwdResolver) Resolve(threadID string) (bool, Session, error) {
	known, session, err := r.SessionResolver.Resolve(threadID)
	if session != nil {
		r.mu.Lock()
		r.opened[threadID] = true
		r.mu.Unlock()
	}
	return known, session, err
}

func (r *lazyCwdResolver) Cwd(threadID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.opened[threadID] {
		return ""
	}
	return r.SessionResolver.Cwd(threadID)
}

// TestContinuityRechecksCwdAfterOpeningSession 旧会话的工作目录在打开前查不到
// 时，打开后必须复查：目录已不同的旧会话不得续用（Agent 会在另一个目录里
// 干活，写锁却按任务目录记）；目录一致的照常续用。
func TestContinuityRechecksCwdAfterOpeningSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		oldCwd   string
		wantOld  bool
		wantText string
	}{
		{"打开后得知目录不同", "/tmp/另一个项目", false, teamHandoffHeader},
		{"打开后目录一致", "", true, teamResumeHeader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, prior := continuityFixture(t, 5*time.Minute, 40000, 200000, false)
			if tc.oldCwd != "" {
				h.resolver.setCwd(continuityOldSession, tc.oldCwd)
			}
			h.service.resolver = &lazyCwdResolver{SessionResolver: h.resolver, opened: map[string]bool{}}
			run, entry, sessionID := runContinuation(t, h, prior)
			if resumed := sessionID == continuityOldSession; resumed != tc.wantOld {
				t.Fatalf("续用旧会话=%v，期望 %v（会话 %s）", resumed, tc.wantOld, sessionID)
			}
			if !strings.Contains(entry.text, tc.wantText) {
				t.Fatalf("派发文本应含 %q:\n%s", tc.wantText, entry.text)
			}
			if tc.wantOld {
				return
			}
			payload := continuityDispatchPayload(t, h, continuityExecutionTask(run).ID)
			if !strings.Contains(payloadString(payload, "continuityReason"), "工作目录已变化") {
				t.Fatalf("应因工作目录变化而新建会话: %+v", payload)
			}
		})
	}
}
