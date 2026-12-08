package team

// inputroute_test.go 覆盖输入路由器（docs/team-demand-queue-plan.md §4/§8
// 阶段 2）：无歧义输入自动派发（new_task/amend/follow_up）、多活跃 Run 停
// 靠 waiting_input、意图-确认顺序契约（routing 中间态）、崩溃恢复重泵对账、
// 优先输入先路由、工作项链接。

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// newRouterHarness 构造带输入账本的服务基座（复用 actions 执行基座——不启
// 动循环，手工泵路由）。
func newRouterHarness(t *testing.T) *actionsExecHarness {
	t.Helper()
	h := newActionsExecHarness(t)
	dir := t.TempDir()
	inputJournal, err := OpenJournal(filepath.Join(dir, "team-inputs.jsonl"))
	if err != nil {
		t.Fatalf("输入 journal 打开失败: %v", err)
	}
	t.Cleanup(func() { inputJournal.Close() })
	h.service.SetInputs(LoadInputLedger(filepath.Join(dir, "team-inputs.json"), inputJournal))
	return h
}

func (h *actionsExecHarness) acceptInput(t *testing.T, id, text string) {
	t.Helper()
	if _, _, err := h.service.inputs.Accept(h.team.ID, id, text, nil, "digest", 64); err != nil {
		t.Fatalf("输入受理失败: %v", err)
	}
}

// TestRouterCreatesInitialRunForFirstInput 首条输入 → new_task（runId=inputID
// 的 autoPlan Run），输入 routed + 工作项链接。
func TestRouterCreatesInitialRunForFirstInput(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-first", "给登录页补错误态")
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("应确认 1 条路由，实际 %d", routed)
	}
	input := h.service.inputs.Get(h.team.ID, "in-first")
	if input.QueueStatus != InputRouted || input.RouteStatus != "new_task" {
		t.Fatalf("输入应 routed/new_task: %+v", input)
	}
	run := h.store.Run("in-first")
	if run == nil || !run.AutoPlan || len(run.Tasks) != 1 || run.Tasks[0].MemberID != h.team.LeadID {
		t.Fatalf("应创建初始 autoPlan Run: %+v", run)
	}
	if len(input.RunIDs) != 1 || input.RunIDs[0] != "in-first" {
		t.Fatalf("RunIDs 应记录路由产物: %+v", input.RunIDs)
	}
	if len(input.WorkItems) != 1 || input.WorkItems[0].RunID != "in-first" ||
		input.WorkItems[0].TaskIDs[0] != "lead" || input.WorkItems[0].SourceRevision != 1 {
		t.Fatalf("工作项应链接 lead 任务: %+v", input.WorkItems)
	}
}

// TestRouterAppendsWithActiveRunAndAmendsAfterTerminal 第二条输入追加为活跃
// Run 的 Lead 任务（follow_up）；Run 终态后新输入走 amend（parentRunId 血缘）。
func TestRouterAppendsWithActiveRunAndAmendsAfterTerminal(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-1", "第一条")
	h.service.RoutePendingInputs(h.team.ID)
	h.acceptInput(t, "in-2", "补充要求")
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("第二条应路由，实际 %d", routed)
	}
	followUp := h.service.inputs.Get(h.team.ID, "in-2")
	if followUp.RouteStatus != "follow_up" || followUp.TargetTaskID != ConversationTaskID("in-2") {
		t.Fatalf("追加路由不符: %+v", followUp)
	}
	run := h.store.Run("in-1")
	if task := findTaskIn(run, ConversationTaskID("in-2")); task == nil || task.MemberID != h.team.LeadID {
		t.Fatalf("活跃 Run 应追加 Lead 任务: %+v", run.Tasks)
	}
	// 终态后：新输入 amend。
	_, _ = h.service.Cancel(run.ID)
	h.acceptInput(t, "in-3", "修订要求")
	h.service.RoutePendingInputs(h.team.ID)
	amend := h.service.inputs.Get(h.team.ID, "in-3")
	if amend.RouteStatus != "amend" {
		t.Fatalf("终态后应走 amend: %+v", amend)
	}
	if amendRun := h.store.Run("in-3"); amendRun == nil || amendRun.ParentRunID != "in-1" {
		t.Fatalf("amend Run 应保留血缘: %+v", amendRun)
	}
}

// TestRouterRetargetsParkedInput 多个活跃 Run 停靠时，用户选定归属 Run 后下一
// 轮追加到该 Run；另一条停靠输入可直接取消（尚未派发任何内容）。
func TestRouterRetargetsParkedInput(t *testing.T) {
	h := newRouterHarness(t)
	for _, id := range []string{"run-a", "run-b"} {
		if err := h.store.SaveRun(&Run{ID: id, TeamID: h.team.ID, Goal: "g", Mode: ModeSingle,
			AutoPlan: true, Status: RunDispatching, Round: 1,
			Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskRunning, Ordinal: 0}}}); err != nil {
			t.Fatal(err)
		}
	}
	h.acceptInput(t, "in-x", "补充给 B")
	h.acceptInput(t, "in-y", "不要了")
	h.service.RoutePendingInputs(h.team.ID)
	parked := h.service.inputs.Get(h.team.ID, "in-x")
	if parked.QueueStatus != InputWaitingInput {
		t.Fatalf("应先停靠: %+v", parked)
	}
	if _, _, err := h.service.inputs.Retarget(h.team.ID, "in-x", "op-retarget", "run-b", parked.Version); err != nil {
		t.Fatalf("选择归属失败: %v", err)
	}
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("选定归属后应路由一条，实际 %d", routed)
	}
	input := h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputRouted || input.RouteStatus != "follow_up" || input.TargetRunID != "run-b" {
		t.Fatalf("应追加到用户选择的 Run: %+v", input)
	}
	if findTaskIn(h.store.Run("run-b"), ConversationTaskID("in-x")) == nil {
		t.Fatal("run-b 应出现追加任务")
	}
	if _, _, err := h.service.inputs.Retarget(h.team.ID, "in-x", "op-again", "run-a", input.Version); !errors.Is(err, ErrInputNotQueued) {
		t.Fatalf("已路由的输入不得改选归属: %v", err)
	}
	other := h.service.inputs.Get(h.team.ID, "in-y")
	if _, _, err := h.service.inputs.Cancel(h.team.ID, "in-y", "op-cancel", other.Version); err != nil {
		t.Fatalf("停靠且未派发的输入应可取消: %v", err)
	}
	if got := h.service.inputs.Get(h.team.ID, "in-y"); got.QueueStatus != InputCancelled {
		t.Fatalf("取消后状态不符: %+v", got)
	}
}

// TestRouterParksOnMultipleActiveRuns 多个活跃 Run → waiting_input（原因可
// 见），收敛后重泵恢复。
func TestRouterParksOnMultipleActiveRuns(t *testing.T) {
	h := newRouterHarness(t)
	// 手工落两个活跃 Run（绕过会话化路径：直写快照）。
	for _, id := range []string{"run-a", "run-b"} {
		if err := h.store.SaveRun(&Run{ID: id, TeamID: h.team.ID, Goal: "g", Mode: ModeSingle,
			AutoPlan: true, Status: RunDispatching, Round: 1,
			Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskRunning, Ordinal: 0}}}); err != nil {
			t.Fatal(err)
		}
	}
	h.acceptInput(t, "in-x", "下一步做什么")
	h.service.RoutePendingInputs(h.team.ID)
	input := h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputWaitingInput || !strings.Contains(input.WaitingReason, "多个未结束的 Run") {
		t.Fatalf("应停靠并说明原因: %+v", input)
	}
	if h.store.Run("in-x") != nil {
		t.Fatal("停靠输入不得创建 Run")
	}
	// 收敛（取消其一）后重泵：恢复路由到剩余活跃 Run。
	if _, err := h.service.Cancel("run-b"); err != nil {
		t.Fatal(err)
	}
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("收敛后应恢复路由，实际 %d", routed)
	}
	input = h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputRouted || input.RouteStatus != "follow_up" || input.WaitingReason != "" {
		t.Fatalf("恢复路由后应清除停靠: %+v", input)
	}
}

// TestRouterPriorityOrdersRouting 「立即发送」的输入先路由（接受序在后）。
func TestRouterPriorityOrdersRouting(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-normal", "普通输入")
	h.acceptInput(t, "in-urgent", "紧急输入")
	if _, _, err := h.service.inputs.Prioritize(h.team.ID, "in-urgent", "op-prio", 1); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	urgent := h.service.inputs.Get(h.team.ID, "in-urgent")
	if urgent.QueueStatus != InputRouted || urgent.RunIDs[0] != "in-urgent" {
		t.Fatalf("优先输入应先路由为初始 Run: %+v", urgent)
	}
	// 普通输入随后追加到活跃 Run。
	normal := h.service.inputs.Get(h.team.ID, "in-normal")
	if normal.QueueStatus != InputRouted || normal.RouteStatus != "follow_up" {
		t.Fatalf("普通输入按序追加: %+v", normal)
	}
}

// TestRouterResumesRoutingAfterRestart 崩溃窗口（intent 已落、Run 未建成）
// 重启后重泵补齐：runID 确定性使对账幂等，输入终达 routed。
func TestRouterResumesRoutingAfterRestart(t *testing.T) {
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "team-inputs.jsonl")
	inputJournal, err := OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	ledger := LoadInputLedger(filepath.Join(dir, "team-inputs.json"), inputJournal)
	h := newActionsExecHarness(t)
	h.service.SetInputs(ledger)
	h.acceptInput(t, "in-crash", "崩溃前接受的输入")
	// 只落意图（模拟在 intent 与创建之间的崩溃）。
	if _, err := ledger.MarkRoutingIntent(ledger.Get(h.team.ID, "in-crash"), "new_task", "in-crash", "lead", ""); err != nil {
		t.Fatal(err)
	}
	inputJournal.Close()
	// 重启：新账本 + 新服务（同一 store/journal dataDir 语义）。
	reopened, err := OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	h2 := newActionsExecHarness(t)
	h2.service.SetInputs(LoadInputLedger(filepath.Join(dir, "team-inputs.json"), reopened))
	// 保存团队到第二个 store（不同 harness 各自内存 store）——直接把 run
	// 建在 h2 的 store 上。
	if err := h2.store.SaveTeam(h2.team); err != nil {
		t.Fatal(err)
	}
	if routed := h2.service.RoutePendingInputs(h2.team.ID); routed != 1 {
		t.Fatalf("重泵应补齐崩溃窗口，实际 %d", routed)
	}
	input := h2.service.inputs.Get(h2.team.ID, "in-crash")
	if input == nil || input.QueueStatus != InputRouted {
		t.Fatalf("崩溃窗口应补齐为 routed: %+v", input)
	}
	if run := h2.store.Run("in-crash"); run == nil || !run.AutoPlan {
		t.Fatalf("对账应建成初始 Run: %+v", run)
	}
}

// TestRouterHonorsRevisions 路由使用输入的当前修订正文（编辑后再路由）。
func TestRouterHonorsRevisions(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-rev", "初版")
	if _, _, err := h.service.inputs.Revise(h.team.ID, "in-rev", "op-r1", "修订后的正文", nil, 1); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	run := h.store.Run("in-rev")
	if run == nil || run.Goal != "修订后的正文" {
		t.Fatalf("路由应使用当前修订: %+v", run)
	}
	input := h.service.inputs.Get(h.team.ID, "in-rev")
	if input.WorkItems[0].SourceRevision != 2 {
		t.Fatalf("工作项应记录来源修订: %+v", input.WorkItems)
	}
}

func TestRouterReusesPersistedFollowUpIntentWhenActiveRunsChange(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-original", "原始任务")
	h.service.RoutePendingInputs(h.team.ID)
	h.acceptInput(t, "in-fixed", "固定追加目标")
	if _, err := h.service.inputs.MarkRoutingIntent(h.service.inputs.Get(h.team.ID, "in-fixed"), "follow_up", "in-original", ConversationTaskID("in-fixed"), ""); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveRun(&Run{ID: "run-other", TeamID: h.team.ID, Goal: "其他活跃 Run", Mode: ModeSingle,
		AutoPlan: true, Status: RunDispatching, Round: 1,
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskRunning}}}); err != nil {
		t.Fatal(err)
	}
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("已有意图不应因活跃 Run 增加而改派或停靠: %d", routed)
	}
	input := h.service.inputs.Get(h.team.ID, "in-fixed")
	if input.TargetRunID != "in-original" || findTaskIn(h.store.Run("in-original"), ConversationTaskID("in-fixed")) == nil {
		t.Fatalf("应落到原意图 Run: %+v", input)
	}
	if findTaskIn(h.store.Run("run-other"), ConversationTaskID("in-fixed")) != nil {
		t.Fatal("不得在另一活跃 Run 创建重复归属")
	}
}

func TestRouterKeepsPersistedAmendParent(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "run-parent", "父任务")
	h.service.RoutePendingInputs(h.team.ID)
	if _, err := h.service.Cancel("run-parent"); err != nil {
		t.Fatal(err)
	}
	h.acceptInput(t, "run-amend", "修订")
	if _, err := h.service.inputs.MarkRoutingIntent(h.service.inputs.Get(h.team.ID, "run-amend"), "amend", "run-amend", "lead", "run-parent"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveRun(&Run{ID: "run-newer-terminal", TeamID: h.team.ID, Goal: "更新的历史", Mode: ModeSingle,
		AutoPlan: true, Status: RunCompleted, Round: 1, ParentRunID: "run-parent",
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted}}}); err != nil {
		t.Fatal(err)
	}
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("固定父血缘的 amend 应落成: %d", routed)
	}
	if run := h.store.Run("run-amend"); run == nil || run.ParentRunID != "run-parent" {
		t.Fatalf("amend 不得改挂最新历史 Run: %+v", run)
	}
}

func TestRouterReconnectsCreatedRunBeforeConfirmation(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-after-create", "创建后崩溃")
	if _, err := h.service.inputs.MarkRoutingIntent(h.service.inputs.Get(h.team.ID, "in-after-create"), "new_task", "in-after-create", "lead", ""); err != nil {
		t.Fatal(err)
	}
	input := h.service.inputs.Get(h.team.ID, "in-after-create")
	if err := h.service.materializeRoute(h.team, input, "new_task", input.TargetRunID, input.TargetTaskID, ""); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenJournal(h.service.inputs.journal.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	_, _ = h.service.Cancel("in-after-create")
	restarted := NewService(h.store, h.journal, h.queue, h.resolver)
	restarted.ExecutionSessions = h.service.ExecutionSessions
	restarted.SetInputs(LoadInputLedger(h.service.inputs.snapshotPath, journal))
	if routed := restarted.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("创建后确认前崩溃应由重泵确认: %d", routed)
	}
	if got := restarted.Inputs().Get(h.team.ID, "in-after-create"); got.QueueStatus != InputRouted {
		t.Fatalf("应对账到 routed: %+v", got)
	}
	restarted.RoutePendingInputs(h.team.ID)
	if run := h.store.Run("in-after-create"); run == nil || len(run.Tasks) != 1 {
		t.Fatalf("重复重泵不得重复创建 Run/Task: %+v", run)
	}
}

func TestRouterExplicitFollowUpUsesOriginalExecutionThread(t *testing.T) {
	h := newRouterHarness(t)
	h.acceptInput(t, "in-direct", "初始需求")
	h.service.RoutePendingInputs(h.team.ID)
	run := h.store.Run("in-direct")
	run.Tasks = append(run.Tasks, Task{ID: "dev-task", MemberID: "dev", Status: TaskCompleted,
		Prompt: "端到端实现", ExecutionContext: "", Result: "已完成"})
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.acceptInput(t, "in-follow", "补上错误态")
	h.service.inputs.mu.Lock()
	h.service.inputs.inputs["in-follow"].ExplicitTarget = true
	h.service.inputs.inputs["in-follow"].TargetRunID = run.ID
	h.service.inputs.inputs["in-follow"].TargetTaskID = "dev-task"
	h.service.inputs.mu.Unlock()
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatal("显式追问应完成路由")
	}
	fresh := h.store.Run(run.ID)
	followUp := findTaskIn(fresh, ConversationTaskID("in-follow"))
	if followUp == nil || followUp.MemberID != "dev" || followUp.ExecutionContext != "" || len(followUp.DependsOn) != 0 {
		t.Fatalf("已完成任务的追问应直达原成员线程: %+v", followUp)
	}
	input := h.service.inputs.Get(h.team.ID, "in-follow")
	if input.TargetTaskID != ConversationTaskID("in-follow") || input.SourceTaskID != "dev-task" {
		t.Fatalf("路由应同时保留新任务与原始来源血缘: %+v", input)
	}
}

func TestRouterExplicitFollowUpSupportsPipelineRun(t *testing.T) {
	h := newRouterHarness(t)
	run := &Run{ID: "run-pipeline-follow", TeamID: h.team.ID, Mode: ModePipeline,
		Status: RunDispatching, Tasks: []Task{{ID: "delivery", MemberID: "dev", Status: TaskCompleted}}}
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	h.acceptInput(t, "in-pipeline-follow", "继续处理边界情况")
	h.service.inputs.mu.Lock()
	input := h.service.inputs.inputs["in-pipeline-follow"]
	input.ExplicitTarget = true
	input.TargetRunID = run.ID
	input.TargetTaskID = "delivery"
	h.service.inputs.mu.Unlock()
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatal("显式计划中的任务追问也应直达执行成员")
	}
	followUp := findTaskIn(h.store.Run(run.ID), ConversationTaskID("in-pipeline-follow"))
	if followUp == nil || followUp.MemberID != "dev" {
		t.Fatalf("显式计划追问应保留原执行成员: %+v", followUp)
	}
}

// 已固定追加意图、但目标 Run 的任务名额已满而停靠的输入（N10）：目标还没落成，界面给出的
// 撤销与取消都必须可执行；取消后不再占待处理名额。目标一旦落成（任务已建、确认未落账），
// 撤销与取消都拒绝，投影同样不给按钮。
func TestRouterParkedIntentCancellableUntilMaterialized(t *testing.T) {
	h := newRouterHarness(t)
	h.team.Policy.MaxTasksPerRun = 1
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	h.team = h.store.Team(h.team.ID)
	if err := h.store.SaveRun(&Run{ID: "run-full", TeamID: h.team.ID, Goal: "g", Mode: ModeSingle,
		AutoPlan: true, Status: RunDispatching, Round: 1,
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskRunning}}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"in-cap", "in-made"} {
		h.acceptInput(t, id, "补充要求 "+id)
	}
	h.service.RoutePendingInputs(h.team.ID)
	parked := h.service.inputs.Get(h.team.ID, "in-cap")
	if parked.QueueStatus != InputWaitingInput || parked.RouteStatus != "follow_up" || !strings.Contains(parked.WaitingReason, "上限") {
		t.Fatalf("前置：应带追加意图停靠在任务上限: %+v", parked)
	}
	if !h.service.InputRouteRevocable(parked) || !h.service.InputCancellable(parked) {
		t.Fatal("目标未落成的停靠输入应可撤销、可取消")
	}
	if _, _, err := h.service.CancelInput(h.team.ID, "in-cap", "op-cancel-cap", parked.Version); err != nil {
		t.Fatalf("目标未落成的停靠输入应可取消: %v", err)
	}
	if got := h.service.inputs.Get(h.team.ID, "in-cap"); got.QueueStatus != InputCancelled {
		t.Fatalf("取消后状态不符: %+v", got)
	}

	// 另一条：模拟追加任务已建好、确认尚未落账（崩溃窗口）。
	made := h.service.inputs.Get(h.team.ID, "in-made")
	run := h.store.Run("run-full")
	run.Tasks = append(run.Tasks, Task{ID: made.TargetTaskID, MemberID: "lead", Prompt: made.Text, Status: TaskPlanned, Ordinal: 1})
	if err := h.store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if h.service.InputRouteRevocable(made) || h.service.InputCancellable(made) {
		t.Fatal("目标已落成时不应给撤销或取消")
	}
	if _, _, err := h.service.CancelInput(h.team.ID, "in-made", "op-cancel-made", made.Version); !errors.Is(err, ErrInputNotQueued) {
		t.Fatalf("目标已落成时取消应被拒: %v", err)
	}
	if _, _, err := h.service.RevokeInputRoute(h.team.ID, "in-made", "op-revoke-made", made.Version); !errors.Is(err, ErrInputNotQueued) {
		t.Fatalf("目标已落成时撤销应被拒: %v", err)
	}
}

// 用户选定的归属 Run 已结束（N13）：候选只有未结束的 Run，停靠等重选会无路可走；
// 与未指定目标的追加一致，以选定的 Run 为父 Run 修订。
func TestRouterAmendsWhenSelectedRunEnded(t *testing.T) {
	h := newRouterHarness(t)
	for _, id := range []string{"run-a", "run-b"} {
		if err := h.store.SaveRun(&Run{ID: id, TeamID: h.team.ID, Goal: "g", Mode: ModeSingle,
			AutoPlan: true, Status: RunDispatching, Round: 1,
			Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskRunning}}}); err != nil {
			t.Fatal(err)
		}
	}
	h.acceptInput(t, "in-x", "补充给 B")
	h.service.RoutePendingInputs(h.team.ID)
	parked := h.service.inputs.Get(h.team.ID, "in-x")
	if _, _, err := h.service.inputs.Retarget(h.team.ID, "in-x", "op-retarget", "run-b", parked.Version); err != nil {
		t.Fatalf("选择归属失败: %v", err)
	}
	ended := h.store.Run("run-b")
	ended.Status = RunCancelled
	if err := h.store.SaveRun(ended); err != nil {
		t.Fatal(err)
	}
	if routed := h.service.RoutePendingInputs(h.team.ID); routed != 1 {
		t.Fatalf("选定 Run 结束后应改为修订并路由，实际 %d: %+v", routed, h.service.inputs.Get(h.team.ID, "in-x"))
	}
	input := h.service.inputs.Get(h.team.ID, "in-x")
	if input.QueueStatus != InputRouted || input.RouteStatus != "amend" {
		t.Fatalf("应以选定的 Run 修订: %+v", input)
	}
	if amend := h.store.Run("in-x"); amend == nil || amend.ParentRunID != "run-b" {
		t.Fatalf("修订 Run 的父 Run 应是用户选定的 Run: %+v", amend)
	}
}
