package team

// admission_regressions_test.go 覆盖四层准入的运行期回归：重启收养恢复 AIMD
// 在途、立即结算不漏记在途、Run 用量与派发窗口同口径、阻塞归因变化落盘，
// 以及转发在入队前取得名额和写锁。

import (
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// captureTeamLog 捕获标准日志；不并行，避免修改进程级 log 输出时相互干扰。
func captureTeamLog(t *testing.T, fn func()) string {
	t.Helper()
	before := log.Writer()
	flags := log.Flags()
	file, err := os.CreateTemp(t.TempDir(), "team-log")
	if err != nil {
		t.Fatal(err)
	}
	log.SetOutput(file)
	t.Cleanup(func() {
		log.SetOutput(before)
		log.SetFlags(flags)
		_ = file.Close()
	})
	fn()
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestServiceProviderBucketKeyUsesDefaultModelPort(t *testing.T) {
	service := NewService(newMemStore(), nil, newFakeQueue(), &defaultModelResolver{fakeResolver: newFakeResolver(), model: "kimi-k2.5"})
	empty := &TeamMember{AgentKind: "kimi"}
	explicit := &TeamMember{AgentKind: "kimi", Model: "kimi-k2.5"}
	if service.providerBucketKey(empty) != "kimi:kimi-k2.5" ||
		service.providerBucketKey(explicit) != "kimi:kimi-k2.5" {
		t.Fatal("会话端口的默认模型应让空模型与显式默认模型同桶")
	}
}

type defaultModelResolver struct {
	*fakeResolver
	model string
}

func (p *defaultModelResolver) DefaultProviderModel(string) string { return p.model }

func TestAIMDIdleResetRestoresInitialWindowWithInFlight(t *testing.T) {
	clock := newAIMDClock()
	registry := newAIMDRegistry(clock.Now)
	registry.Touch("kimi:default", 6, 1)
	registry.OnFailure("kimi:default", 30*time.Second)
	registry.OnDispatch("kimi:default")
	if registry.Admit("kimi:default") {
		t.Fatal("冷却期内不应准入")
	}
	clock.Advance(6 * time.Minute)
	logs := captureTeamLog(t, func() {
		if !registry.Admit("kimi:default") {
			t.Error("长任务空闲后仍应按初始窗口准入，不能被压到 floor=1")
		}
	})
	state := bucketOf(t, registry, "kimi:default")
	if state.Window != 6 || state.InFlight != 1 || state.Reserved != 1 {
		t.Fatalf("空闲重置应恢复初始窗口并保留在途/预留: %+v", state)
	}
	for _, want := range []string{"kimi:default", "window", "inFlight", "reserved"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("空闲重置日志缺少 %q: %s", want, logs)
		}
	}
}

func TestAIMDIdleResetDoesNotShrinkBelowInFlight(t *testing.T) {
	clock := newAIMDClock()
	registry := newAIMDRegistry(clock.Now)
	registry.Touch("codex:", 2, 1)
	for i := 0; i < 3; i++ {
		registry.OnDispatch("codex:")
	}
	clock.Advance(6 * time.Minute)
	if registry.Admit("codex:") {
		t.Fatal("在途已超过初始窗口时仍不应超发")
	}
	if state := bucketOf(t, registry, "codex:"); state.Window != 3 {
		t.Fatalf("重置后的窗口不应低于当前在途: %+v", state)
	}
}

func TestAdoptWatcherRestoresProviderBucketInFlight(t *testing.T) {
	h := newDispatchHarness(t)
	run := forwardRunFixture("run-adopt")
	run.Tasks = []Task{{
		ID: "adopted", MemberID: "rev", Ordinal: 0, Status: TaskRunning,
		SubmissionID: uuid.NewString(), Prompt: "分析", SentText: "分析",
		ExecutionThreadID: "th_rev_adopted", DispatchSessionID: "s-rev",
	}}
	run.Threads = []ExecutionThread{{ID: "th_rev_adopted", MemberID: "rev", ProviderSessionID: "s-rev"}}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.queue.Enqueue("s-rev", run.Tasks[0].SubmissionID, "分析"); err != nil {
		t.Fatal(err)
	}
	state := h.service.stateFor(run.ID)
	state.mu.Lock()
	h.service.adoptWatchersLocked(state, h.team, run, policyOf(h.team))
	state.mu.Unlock()
	key := h.service.providerBucketKey(memberOf(h.team, "rev"))
	if state := bucketOf(t, h.service.AIMD, key); state.InFlight != 1 {
		t.Fatalf("收养后应恢复供应商桶在途: %+v", state)
	}
}

func TestAdoptWorkspaceWatcherRestoresProviderBucketInFlight(t *testing.T) {
	h := newDispatchHarness(t)
	path := t.TempDir()
	h.service.Workspaces = &stubWorkspaceAdapter{path: path}
	run := forwardRunFixture("run-adopt-iso")
	run.Tasks = []Task{{
		ID: "isolated", MemberID: "rev", Ordinal: 0, Status: TaskRunning,
		SubmissionID: uuid.NewString(), Prompt: "分析", SentText: "分析",
		ExecutionThreadID: "th_rev_isolated", DispatchSessionID: "s-rev",
		WorkspaceMode: WorkspaceIsolatedWorktree, WorkspaceID: "wt-adopt", BaseRevision: "stub-head",
	}}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	state := h.service.stateFor(run.ID)
	h.service.adoptWorkspaceWatchers(state, []isolatedAdoption{{task: *run.Tasks[0].Clone(), sessionID: "s-rev"}})
	key := h.service.providerBucketKey(memberOf(h.team, "rev"))
	if state := bucketOf(t, h.service.AIMD, key); state.InFlight != 1 {
		t.Fatalf("隔离工作区收养后也应恢复供应商桶在途: %+v", state)
	}
}

func TestAIMDAdoptedDispatchDoesNotConsumeReservation(t *testing.T) {
	registry := newAIMDRegistry(newAIMDClock().Now)
	registry.Touch("kimi:model", 2, 1)
	if !registry.Admit("kimi:model") {
		t.Fatal("首个准入应预留成功")
	}
	registry.onDispatch("kimi:model", false) // 收养任务没有本次预留。
	if state := bucketOf(t, registry, "kimi:model"); state.InFlight != 1 || state.Reserved != 1 {
		t.Fatalf("收养只应增加在途，不得吞掉其他派发的预留: %+v", state)
	}
}

func TestSpawnWatcherImmediateSettleReleasesInFlight(t *testing.T) {
	h := newDispatchHarness(t)
	run := forwardRunFixture("run-settle")
	run.Tasks = []Task{{ID: "done", MemberID: "rev", Status: TaskRunning, ExecutionThreadID: "th_rev_done"}}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	submissionID := uuid.NewString()
	text := "立即完成"
	if _, _, err := h.queue.Enqueue("s-rev", submissionID, text); err != nil {
		t.Fatal(err)
	}
	h.queue.setStatus("s-rev", submissionID, SubStatusAccepted, "")
	h.resolver.setSession("s-rev", newFakeSession("s-rev", h.team.ProjectCwd, turnCompleted(text, "完成")))
	state := h.service.stateFor(run.ID)
	dispatch := &taskDispatch{taskID: "done", sessionID: "s-rev", submissionID: submissionID,
		sentText: text, bucketKey: h.service.providerBucketKey(memberOf(h.team, "rev"))}
	state.mu.Lock()
	if !h.service.spawnWatcherLocked(state, dispatch, policyOf(h.team), time.Now()) {
		state.mu.Unlock()
		t.Fatal("测试 watcher 未启动")
	}
	exit := state.watchers["done"]
	state.mu.Unlock()
	select {
	case <-exit:
	case <-time.After(5 * time.Second):
		t.Fatal("立即结算的 watcher 未退出")
	}
	if state := bucketOf(t, h.service.AIMD, dispatch.bucketKey); state.InFlight != 0 || state.Reserved != 0 {
		t.Fatalf("立即结算后不得残留 AIMD 在途或预留: %+v", state)
	}
}

func TestRunSessionUsageMatchesDispatchWindow(t *testing.T) {
	team := testTeam()
	run := &Run{ID: "run-usage", TeamID: team.ID, Status: RunDispatching, Tasks: []Task{
		{ID: "lead", MemberID: "lead", Status: TaskRunning, ExecutionContext: ExecutionContextLeadControl},
		{ID: "dev", MemberID: "dev", Status: TaskDispatching},
		{ID: "queued", MemberID: "rev", Status: TaskPlanned},
	}}
	sibling := &Run{ID: "run-sibling", TeamID: team.ID, Status: RunDispatching, Tasks: []Task{
		{ID: "other", MemberID: "rev", Status: TaskRunning},
	}}
	store := newMemStore()
	if err := store.SaveTeam(team); err != nil {
		t.Fatal(err)
	}
	for _, row := range []*Run{run, sibling} {
		if err := store.SaveRun(row); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(store, nil, newFakeQueue(), newFakeResolver())
	service.teamRunPending[team.ID] = map[string]int{run.ID: 1}
	service.teamPending[team.ID] = 1
	usage := service.RunSessionUsage(run, team)
	want := RunSessionUsage{Opened: 0, InFlight: 2, Limit: team.Policy.MaxParallelTasks,
		LeadInFlight: 1, TeamInFlight: 4, GatewayLive: 4, GatewayLimit: service.MaxLiveSessions}
	if usage != want {
		t.Fatalf("Run 用量应与派发窗口同口径: got %+v want %+v", usage, want)
	}
	if got := RunSessions(run, team, 1); got.InFlight != 2 || got.LeadInFlight != 1 {
		t.Fatalf("纯函数入口应接受派发窗口并单列 Lead: %+v", got)
	}
}

func TestDispatchQuotaReasonsDistinguishProfileAndGateway(t *testing.T) {
	team := testTeam()
	team.Members[0].MaxSessions = 1
	store := newMemStore()
	if err := store.SaveRun(&Run{ID: "r", TeamID: team.ID, Status: RunDispatching,
		Tasks: []Task{{ID: "t", MemberID: "lead", Status: TaskRunning}}}); err != nil {
		t.Fatal(err)
	}
	service := &Service{store: store, MaxLiveSessions: 1}
	gate, block := service.sessionQuotaGate(team, map[string]int{})
	if gate(&Task{ID: "next", MemberID: "lead"}) || block.Code != DispatchBlockGatewayCapacity {
		t.Fatalf("网关上限应优先于能力档归因: %+v", block)
	}
	service.MaxLiveSessions = 0
	gate, block = service.sessionQuotaGate(team, map[string]int{"lead": 1})
	if gate(&Task{ID: "next", MemberID: "lead"}) || block.Code != DispatchBlockProfileCapacity {
		t.Fatalf("能力档上限应使用独立原因码: %+v", block)
	}
}

func TestAIMDAdmissionBlockReportsCooldownAndWindow(t *testing.T) {
	clock := newAIMDClock()
	registry := newAIMDRegistry(clock.Now)
	registry.Touch("kimi:model", 2, 1)
	registry.OnFailure("kimi:model", time.Minute)
	if registry.Admit("kimi:model") {
		t.Fatal("冷却期内不应准入")
	}
	block, ok := registry.AdmissionBlock("kimi:model")
	if !ok || block.Code != DispatchBlockProviderBucket || !strings.Contains(block.Reason, "冷却") {
		t.Fatalf("应归因供应商桶冷却: %+v ok=%v", block, ok)
	}
	clock.Advance(2 * time.Minute)
	if !registry.Admit("kimi:model") || registry.Admit("kimi:model") {
		t.Fatal("减容后的窗口 1 应恰好接纳一个预留后拒绝第二个")
	}
	block, ok = registry.AdmissionBlock("kimi:model")
	if !ok || block.Code != DispatchBlockProviderBucket || !strings.Contains(block.Reason, "窗口") {
		t.Fatalf("应归因供应商桶满窗: %+v ok=%v", block, ok)
	}
}

func TestDispatchBlockChangesJournaledOnce(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createRun(t, ModeSingle, []PlanTaskInput{{ID: "impl", MemberID: "dev", Prompt: "实现"}})
	state := h.service.stateFor(run.ID)
	blocks := []DispatchBlock{
		{Code: DispatchBlockProfileCapacity, Reason: "能力档已满"},
		{Code: DispatchBlockProfileCapacity, Reason: "能力档已满"},
		{Code: DispatchBlockGatewayCapacity, Reason: "网关已满"},
		{},
	}
	logs := captureTeamLog(t, func() {
		state.mu.Lock()
		for _, block := range blocks {
			h.service.setDispatchBlockLocked(state, block)
		}
		state.mu.Unlock()
	})
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	var changed []*Event
	for _, event := range events {
		if event.RunID == run.ID && event.Type == EventDispatchBlockChanged {
			changed = append(changed, event)
		}
	}
	if len(changed) != 3 {
		t.Fatalf("相同原因不重复落盘、变化与解除各落一次，实际 %d", len(changed))
	}
	if payloadString(changed[0].Payload, "code") != DispatchBlockProfileCapacity ||
		payloadString(changed[2].Payload, "code") != "" {
		t.Fatalf("阻塞变化载荷不符: %+v", changed)
	}
	if strings.Count(logs, "\" -> \""+DispatchBlockProfileCapacity+"\"") != 1 ||
		strings.Count(logs, "\" -> \""+DispatchBlockGatewayCapacity+"\"") != 1 {
		t.Fatalf("阻塞日志应按变化限频: %s", logs)
	}
	// 新事件只供审计，不改变 Run 投影；旧版本回放遇到未知事件应安全忽略。
	fresh := run.Clone()
	for _, event := range changed {
		applyJournalEventToRun(fresh, event)
	}
	if fresh.Status != run.Status || len(fresh.Tasks) != len(run.Tasks) {
		t.Fatalf("阻塞事件不应改变 Run 投影: %+v", fresh)
	}
}

func TestForwardAdmissionDefersWithoutCreatingSession(t *testing.T) {
	h := newForwardHarness(t)
	h.team.Policy.MaxParallelTasks = 1
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	run := forwardRunFixture("run-full")
	run.Tasks = append(run.Tasks, Task{ID: "writer", MemberID: "dev", Status: TaskRunning})
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	_, _, err := h.service.ForwardToMember(h.team, run, forwardRequest(uuid.NewString(), "analysis", "", "rev"))
	if !errors.Is(err, ErrForwardDeferred) {
		t.Fatalf("Run 名额已满时应延后转发: %v", err)
	}
	if got := h.provisioner.created(); got != 0 {
		t.Fatalf("准入前不得新建会话: %d", got)
	}
	if len(h.queue.entriesFor("s-rev")) != 0 {
		t.Fatal("准入被拒时不得直接入队")
	}
	if block := h.service.DispatchBlock(run.ID); block.Code != DispatchBlockCapacity {
		t.Fatalf("应记录可解释的阻塞原因: %+v", block)
	}
}

func TestForwardHoldsWriteLockUntilTurnSettles(t *testing.T) {
	h := newForwardHarness(t)
	run := h.saveForwardRun(t, forwardRunFixture("run-forward-lock"))
	req := forwardRequest(uuid.NewString(), "analysis", "", "rev")
	req.Note = "" // 验证缺省指派语不再要求成员继续写入。
	submissionID, _, err := h.service.ForwardToMember(h.team, run, req)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := h.queue.firstEntry("s-rev")
	if !ok || !strings.Contains(entry.text, "不得修改文件") {
		t.Fatalf("缺省转发应带只读约束: %+v ok=%v", entry, ok)
	}
	if holder := h.service.locks.Holder(h.team.ProjectCwd); holder == "" {
		t.Fatal("转发回合在途时必须持有项目写锁")
	}
	if live, _ := h.service.LiveSessionUsage(); live != 1 {
		t.Fatalf("转发在途应占网关名额: %d", live)
	}
	h.queue.setStatus("s-rev", submissionID, SubStatusAccepted, "")
	h.resolver.setSession("s-rev", newFakeSession("s-rev", h.team.ProjectCwd, turnCompleted(entry.text, "已读取")))
	waitFor(t, "转发结算释放名额", func() bool {
		live, _ := h.service.LiveSessionUsage()
		return live == 0 && h.service.locks.Holder(h.team.ProjectCwd) == ""
	})
}
