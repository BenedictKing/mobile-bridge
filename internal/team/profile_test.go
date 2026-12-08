package team

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// profile_test.go 覆盖能力档重构的核心行为（docs/team-member-profiles-design.md）：
// 同能力档并行开会话、Run 内续用、能力档与网关名额、Lead 简报的能力档成员表。

// 同一能力档的多条独立任务并行派发，各开一条工作线、各用一个会话。
func TestProfileTasksRunInParallelWithOwnSessions(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.Policy.MaxParallelTasks = 12
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	const count = 6
	plan := make([]PlanTaskInput, 0, count)
	for i := 0; i < count; i++ {
		plan = append(plan, PlanTaskInput{ID: fmt.Sprintf("part-%d", i), MemberID: "dev", Prompt: fmt.Sprintf("处理第 %d 部分", i), WriteLock: TaskWriteLockNone})
	}
	run := h.createRun(t, ModePipeline, plan)

	sessions := map[string]string{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(sessions) < count {
		for i := range run.Tasks {
			_ = i
		}
		fresh := h.store.Run(run.ID)
		for _, task := range fresh.Tasks {
			if task.DispatchSessionID != "" {
				sessions[task.ID] = task.DispatchSessionID
			}
		}
		if len(sessions) < count {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if len(sessions) != count {
		t.Fatalf("同能力档的 %d 条独立任务应全部并行派发，实际 %d 条: %+v", count, len(sessions), sessions)
	}
	unique := map[string]bool{}
	for _, session := range sessions {
		unique[session] = true
	}
	if len(unique) != count {
		t.Fatalf("每条任务应有自己的会话，实际会话 %v", sessions)
	}
	if h.provisioner.created() != count {
		t.Fatalf("应为 %d 条工作线各建一个会话，实际 %d", count, h.provisioner.created())
	}
	fresh := h.store.Run(run.ID)
	if len(fresh.Threads) != count {
		t.Fatalf("应登记 %d 条工作线，实际 %+v", count, fresh.Threads)
	}
}

// Run 内续用：后续任务续用依赖的同能力档任务的工作线（直接依赖或传递依赖），
// 不新建会话；与它并行的另一条后续任务各开新工作线。
func TestInRunReuseFollowsDependencyClosure(t *testing.T) {
	team := testTeam()
	plan := func(deps map[string][]string, members map[string]string) *Run {
		run := &Run{ID: "run-1", TeamID: team.ID}
		for _, id := range []string{"plan", "impl", "verify", "side", "review"} {
			run.Tasks = append(run.Tasks, Task{ID: id, MemberID: members[id], Status: TaskPlanned, DependsOn: deps[id]})
		}
		for i := range run.Tasks {
			if thread := inheritDependencyThread(run, team, &run.Tasks[i]); thread != "" {
				run.Tasks[i].ExecutionThreadID = thread
			}
		}
		return run
	}
	members := map[string]string{"plan": "lead", "impl": "dev", "verify": "lead", "side": "lead", "review": "rev"}
	// Lead：计划 → dev 实现 → Lead 核验（只直接依赖实现）：核验经传递依赖续用计划的会话。
	run := plan(map[string][]string{"plan": nil, "impl": {"plan"}, "verify": {"impl"}, "side": nil, "review": {"impl"}}, members)
	thread := func(id string) string {
		task := findTaskIn(run, id)
		return executionThreadIDForTask(task)
	}
	if thread("verify") != thread("plan") || thread("plan") != "th_lead_plan" {
		t.Fatalf("核验应续用计划的工作线: plan=%s verify=%s", thread("plan"), thread("verify"))
	}
	if thread("side") != "th_lead_side" {
		t.Fatalf("与计划无关的 Lead 任务应各开工作线，实际 %s", thread("side"))
	}
	if thread("impl") != "th_dev_impl" {
		t.Fatalf("实现是 dev 的首条工作线，实际 %s", thread("impl"))
	}
	if thread("review") != "th_rev_review" {
		t.Fatalf("审查保持独立会话，不得续用被审任务的工作线，实际 %s", thread("review"))
	}
	// 两条后续任务依赖同一前序：第一条续用，第二条各开新线（一线程同时只接一个后续任务）。
	run = plan(map[string][]string{"plan": nil, "impl": {"plan"}, "verify": {"plan"}, "side": {"plan"}, "review": nil}, members)
	if thread("verify") != "th_lead_plan" || thread("side") != "th_lead_side" || thread("impl") != "th_dev_impl" {
		t.Fatalf("同一前序只被一条后续任务接续: plan=%s verify=%s side=%s impl=%s", thread("plan"), thread("verify"), thread("side"), thread("impl"))
	}
	// 前序任务还在运行时也可以续用：依赖关系保证它先结束。
	run = plan(map[string][]string{"plan": nil, "verify": {"plan"}, "side": {"plan"}, "review": nil}, members)
	run.Tasks[0].Status = TaskRunning
	run.Tasks[1].Status, run.Tasks[2].Status = TaskPlanned, TaskPlanned
	run.Tasks[1].ExecutionThreadID, run.Tasks[2].ExecutionThreadID = "", ""
	for i := range run.Tasks {
		if thread := inheritDependencyThread(run, team, &run.Tasks[i]); thread != "" {
			run.Tasks[i].ExecutionThreadID = thread
		}
	}
	if got := executionThreadIDForTask(findTaskIn(run, "verify")); got != "th_lead_plan" {
		t.Fatalf("前序在途不应阻止续用，实际 %s", got)
	}
}

// Run 内续用经真实派发生效：同能力档的依赖链在同一会话里先后执行，工作线
// 只建一次；并行任务不等待彼此。
func TestInRunReuseDispatchesOnTheSameSession(t *testing.T) {
	h := newDispatchHarness(t)
	run := h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "t1", MemberID: "dev", Prompt: "先实现", WriteLock: TaskWriteLockNone},
		{ID: "t2", MemberID: "dev", Prompt: "再补测试", DependsOn: []string{"t1"}, WriteLock: TaskWriteLockNone},
		{ID: "t3", MemberID: "dev", Prompt: "更新文档", DependsOn: []string{"t2"}, WriteLock: TaskWriteLockNone},
		{ID: "other", MemberID: "dev", Prompt: "独立调查", WriteLock: TaskWriteLockNone},
	})
	first := h.waitForTaskSession(t, run.ID, "t1", "t1 派发")
	h.completeSubmission(first.threadID, first.submissionID, first.text, "第一段完成。")
	second := h.waitForTaskSession(t, run.ID, "t2", "t2 派发")
	if second.threadID != first.threadID {
		t.Fatalf("依赖链应续用同一会话: %s → %s", first.threadID, second.threadID)
	}
	h.completeSubmission(second.threadID, second.submissionID, second.text, "第二段完成。")
	third := h.waitForTaskSession(t, run.ID, "t3", "t3 派发")
	if third.threadID != first.threadID {
		t.Fatalf("传递依赖也应续用同一会话: %s → %s", first.threadID, third.threadID)
	}
	// 「独立调查」与 t1 无依赖：另一条工作线，且不必等依赖链走完。
	other := h.waitForTaskSession(t, run.ID, "other", "独立调查派发")
	if other.threadID == first.threadID {
		t.Fatalf("无依赖的并行任务不得挤进同一条工作线: %s", other.threadID)
	}
	if h.provisioner.created() != 2 {
		t.Fatalf("三条依赖链任务共用一个会话、独立任务一个，应建 2 个，实际 %d", h.provisioner.created())
	}
}

// 能力档上限：dev 同时最多 1 个在途，超出的任务排队，名额空出后自动派发；
// 其他能力档不受影响。
func TestProfileSessionCapQueuesExcessTasks(t *testing.T) {
	h := newDispatchHarness(t)
	for i := range h.team.Members {
		if h.team.Members[i].ID == "dev" {
			h.team.Members[i].MaxSessions = 1
		}
	}
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	run := h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "d1", MemberID: "dev", Prompt: "dev 一", WriteLock: TaskWriteLockNone},
		{ID: "d2", MemberID: "dev", Prompt: "dev 二", WriteLock: TaskWriteLockNone},
		{ID: "r1", MemberID: "rev", Prompt: "rev 一", WriteLock: TaskWriteLockNone},
	})
	first := h.waitForTaskSession(t, run.ID, "d1", "dev 首个任务")
	h.waitForTaskSession(t, run.ID, "r1", "rev 任务不受 dev 上限影响")
	time.Sleep(50 * time.Millisecond)
	if task := h.taskOf(run.ID, "d2"); task.Status != TaskPlanned {
		t.Fatalf("能力档在途已满时第二个任务应保持 planned，实际 %s", task.Status)
	}
	h.completeSubmission(first.threadID, first.submissionID, first.text, "完成。")
	h.waitForTaskSession(t, run.ID, "d2", "名额空出后排队任务自动派发")
}

// 网关总上限：所有团队加起来同时在用的会话数不超过 MaxLiveSessions。
func TestGatewayLiveSessionCapAppliesAcrossTeams(t *testing.T) {
	h := newDispatchHarness(t)
	h.service.MaxLiveSessions = 1
	second := &Team{
		ID: "team-2", Name: "二队", LeadID: "alpha", LeadSessionID: "s-alpha", ProjectCwd: h.team.ProjectCwd, Policy: h.team.Policy,
		Members: []TeamMember{{ID: "alpha", AgentKind: "claude", Role: RoleLead, Enabled: true}},
	}
	if err := h.store.SaveTeam(second); err != nil {
		t.Fatal(err)
	}
	h.resolver.setSession("s-alpha", newFakeSession("s-alpha", h.team.ProjectCwd))
	runA := h.createRun(t, ModePipeline, []PlanTaskInput{
		{ID: "a", MemberID: "dev", Prompt: "一队任务", WriteLock: TaskWriteLockNone},
	})
	runB, err := h.service.CreateRun(second, "", "二队目标", ModeSingle, "", nil, nil, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var first, queued *Run
	var firstEntry fakeQueueEntry
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && first == nil {
		for _, run := range []*Run{runA, runB} {
			for _, task := range h.store.Run(run.ID).Tasks {
				if task.DispatchSessionID != "" {
					first = run
					firstEntry = h.queue.entriesFor(task.DispatchSessionID)[0]
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if first == nil {
		t.Fatal("总上限为 1 时应有一个任务派发")
	}
	queued = runB
	if first.ID == runB.ID {
		queued = runA
	}
	time.Sleep(50 * time.Millisecond)
	for _, task := range h.store.Run(queued.ID).Tasks {
		if task.DispatchSessionID != "" {
			t.Fatalf("网关在用会话已达上限，另一团队的任务应排队，实际派发了 %+v", task)
		}
	}
	h.completeSubmission(firstEntry.threadID, firstEntry.submissionID, firstEntry.text, "完成。")
	for _, task := range h.store.Run(queued.ID).Tasks {
		h.waitForTaskSession(t, queued.ID, task.ID, "名额释放后排队任务派发")
	}
}

// Lead 简报的成员表是能力档表：模型、强度、能力说明与并发上限都写进去，
// 并说明同一能力档可以并行派发。
func TestLeadBriefingListsCapabilityProfiles(t *testing.T) {
	team := testTeam()
	for i := range team.Members {
		switch team.Members[i].ID {
		case "dev":
			team.Members[i].Model, team.Members[i].Effort, team.Members[i].Note, team.Members[i].MaxSessions = "glm-5.3", "low", "便宜快速，适合查找与批量改动", 4
		case "rev":
			team.Members[i].Model, team.Members[i].Effort = "kimi-k2.5", "high"
		}
	}
	policy := DefaultPolicy()
	policy.AutoDispatch = true
	briefing := BuildLeadBriefing(team, &Run{AutoPlan: true}, &Task{ID: "lead", MemberID: "lead"}, policy)
	for _, want := range []string{
		"agent=codex · model=glm-5.3 · effort=low · role=member", "能力说明=便宜快速，适合查找与批量改动", "同时最多 4 个任务",
		"model=kimi-k2.5 · effort=high", "同一能力档可同时承担多个任务", "相互独立的子任务应在同一动作块里并行派出",
		"同时最多 8 个任务在途（超出的排队）", "单个动作块最多 24 条动作", "整个 Run 最多 40 条任务",
		// 线上验证：只说「超限排队」时主控把 12 个任务全堆在一个上限为 4 的档上。
		"把多出的任务分给能力说明同样合适的其它档",
		"合适的档有多个时优先选便宜快速的",
	} {
		if !strings.Contains(briefing, want) {
			t.Fatalf("Lead 简报缺少 %q:\n%s", want, briefing)
		}
	}
	if strings.Contains(briefing, "id=rev · name=rev · agent=zcode · model=kimi-k2.5 · effort=high · role=reviewer · 同时最多") {
		t.Fatal("未设置并发上限的能力档不应显示上限")
	}
}

// TestRunSessionsCountsWorkLinesAndInFlight：已开会话按工作线去重、不含 Lead
// 控制会话；在途只在非终态 Run 中计数；上限取 maxParallelTasks。
func TestRunSessionsCountsWorkLinesAndInFlight(t *testing.T) {
	policy := DefaultPolicy()
	policy.MaxParallelTasks = 12
	run := &Run{ID: "r", Status: RunDispatching,
		Threads: []ExecutionThread{
			{ID: "th_lead_control", ExecutionContext: ExecutionContextLeadControl, ProviderSessionID: "control"},
			{ID: "th_a_1", ProviderSessionID: "s1"},
			{ID: "th_a_2", ProviderSessionID: "s2"},
			{ID: "th_a_3", ProviderSessionID: "s2"}, // 续用同一会话
			{ID: "th_b_1"},                          // 尚未绑定会话
		},
		Tasks: []Task{{ID: "a", Status: TaskRunning}, {ID: "b", Status: TaskDispatching}, {ID: "c", Status: TaskCompleted}, {ID: "d", Status: TaskPlanned}},
	}
	if got := RunSessions(run, policy); got != (RunSessionUsage{Opened: 2, InFlight: 2, Limit: 12}) {
		t.Fatalf("运行中用量不对: %+v", got)
	}
	run.Status = RunFailed
	if got := RunSessions(run, policy); got.InFlight != 0 || got.Opened != 2 {
		t.Fatalf("终态 Run 不应再计在途: %+v", got)
	}
}

func TestStoreLiveTaskCountSkipsTerminalRuns(t *testing.T) {
	dir := t.TempDir()
	store := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	team := &Team{ID: "team", Name: "t", LeadID: "lead", Members: []TeamMember{{ID: "lead", AgentKind: "kimi", Role: RoleLead, Enabled: true}}}
	if err := store.SaveTeam(team); err != nil {
		t.Fatal(err)
	}
	for _, run := range []*Run{
		{ID: "live", TeamID: "team", Status: RunDispatching, Tasks: []Task{{ID: "a", Status: TaskRunning}, {ID: "b", Status: TaskDispatching}, {ID: "c", Status: TaskCompleted}}},
		{ID: "done", TeamID: "team", Status: RunFailed, Tasks: []Task{{ID: "a", Status: TaskRunning}}},
	} {
		if err := store.SaveRun(run); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.LiveTaskCount(); got != 2 {
		t.Fatalf("在途应只计非终态 Run 的 dispatching/running: %d", got)
	}
}

// TestBuildCapacityBriefingShowsFreeSlots：名额快照逐档列出在途 / 上限 / 空位，
// 满额档标注已满，未设上限的档写「不限」，侦察与停用成员不列；没有任何档设上限时不输出。
func TestBuildCapacityBriefingShowsFreeSlots(t *testing.T) {
	team := testTeam()
	team.Members = append(team.Members, TeamMember{ID: "scout", AgentKind: "codex", Role: RoleScout, Enabled: true, MaxSessions: 2})
	if got := BuildCapacityBriefing(team, map[string]int{"dev": 3}, 3, 24); got != "" {
		t.Fatalf("没有设上限的档时不应输出名额快照:\n%s", got)
	}
	for i := range team.Members {
		switch team.Members[i].ID {
		case "dev":
			team.Members[i].MaxSessions = 4
		case "rev":
			team.Members[i].MaxSessions = 2
		}
	}
	got := BuildCapacityBriefing(team, map[string]int{"dev": 1, "rev": 3, "lead": 1}, 5, 24)
	for _, want := range []string{
		"[Capacity snapshot]",
		"- id=dev：在途 1 / 上限 4，空位 3\n",
		"- id=rev：在途 3 / 上限 2，空位 0（已满）\n",
		"- id=lead：在途 1，不限\n",
		"网关所有团队在途 5 / 上限 24。",
		"超出部分要排队",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("名额快照缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "id=scout") || strings.Contains(got, "id=ghost") {
		t.Fatalf("侦察与停用成员不应列出:\n%s", got)
	}
	if strings.Contains(BuildCapacityBriefing(team, nil, 0, 0), "网关所有团队") {
		t.Fatal("网关不限上限时不应显示网关在途行")
	}
}

// TestCapacityBriefingCountsTeamInFlightExcludingSelf：服务侧计数与派发名额同
// 口径——团队所有非终态 Run 的在途任务加派发窗口，并扣掉 Lead 本回合自己。
func TestCapacityBriefingCountsTeamInFlightExcludingSelf(t *testing.T) {
	dir := t.TempDir()
	store := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	team := testTeam()
	for i := range team.Members {
		if team.Members[i].ID == "dev" {
			team.Members[i].MaxSessions = 4
		}
	}
	if err := store.SaveTeam(team); err != nil {
		t.Fatal(err)
	}
	for _, run := range []*Run{
		{ID: "a", TeamID: team.ID, Status: RunDispatching, Tasks: []Task{{ID: "t1", MemberID: "dev", Status: TaskRunning}, {ID: "t2", MemberID: "dev", Status: TaskCompleted}}},
		{ID: "b", TeamID: team.ID, Status: RunDispatching, Tasks: []Task{{ID: "t1", MemberID: "dev", Status: TaskDispatching}}},
		{ID: "c", TeamID: team.ID, Status: RunFailed, Tasks: []Task{{ID: "t1", MemberID: "dev", Status: TaskRunning}}},
	} {
		if err := store.SaveRun(run); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(store, nil, nil, nil)
	service.MaxLiveSessions = 24
	// 派发窗口：dev 还有 1 个在路上，Lead 本回合自己也登记在窗口里。
	service.teamMemberPending[team.ID] = map[string]int{
		pendingLeaseKey("dev", "dev"):   1,
		pendingLeaseKey("lead", "lead"): 1,
	}
	service.teamPending[team.ID] = 2
	got := service.capacityBriefing(team, &Task{ID: "lead-1", MemberID: "lead"})
	for _, want := range []string{
		"- id=dev：在途 3 / 上限 4，空位 1\n",
		"- id=lead：在途 0，不限\n",
		"网关所有团队在途 3 / 上限 24。",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("名额快照缺少 %q:\n%s", want, got)
		}
	}
}
