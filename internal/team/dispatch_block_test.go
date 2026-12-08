package team

import (
	"strings"
	"testing"
)

// 派发阻塞归因：按 ReadyTasks 的判定顺序说明首个就绪任务为什么没派出。
func TestDiagnoseDispatchBlockExplainsSilentPlannedTasks(t *testing.T) {
	team := testTeam()
	policy := DefaultPolicy()
	run := &Run{Tasks: []Task{
		{ID: "done", MemberID: "lead", Status: TaskCompleted},
		{ID: "impl", MemberID: "dev", Status: TaskPlanned, DependsOn: []string{"done"}, WriteLock: TaskWriteLockExclusive},
	}}
	locks := NewLockRegistry()
	cases := []struct {
		name     string
		policy   func(TeamPolicy) TeamPolicy
		inFlight int
		busy     map[string]bool
		cwd      map[string]string
		lock     bool
		code     string
	}{
		{"并发上限已满", nil, policy.MaxParallelTasks, nil, map[string]string{"impl": "/w"}, false, DispatchBlockCapacity},
		{"工作线被占用", nil, 0, map[string]bool{taskLeaseKey(run, &run.Tasks[1]): true}, map[string]string{"impl": "/w"}, false, DispatchBlockMemberBusy},
		{"工作目录解析不到", nil, 0, nil, map[string]string{}, false, DispatchBlockCwdUnresolved},
		{"写锁被占用", nil, 0, nil, map[string]string{"impl": "/w"}, true, DispatchBlockWriteLock},
		{"并发配置非法", func(p TeamPolicy) TeamPolicy { p.MaxParallelTasks = 0; return p }, 0, nil, nil, false, DispatchBlockInvalidPolicy},
	}
	for _, testCase := range cases {
		current := policy
		if testCase.policy != nil {
			current = testCase.policy(policy)
		}
		registry := locks
		if testCase.lock {
			registry = NewLockRegistry()
			registry.Acquire("/w", "other-run:writer")
		}
		block := diagnoseDispatchBlock(run, team, current, testCase.inFlight, testCase.busy, testCase.cwd, registry)
		if block.Code != testCase.code || block.Reason == "" {
			t.Fatalf("%s: 归因错误 %+v", testCase.name, block)
		}
	}
	if block := diagnoseDispatchBlock(run, team, policy, 0, nil, map[string]string{"impl": "/w"}, locks); block.Code != "" {
		t.Fatalf("可派发时不应有阻塞归因: %+v", block)
	}
	waiting := &Run{Tasks: []Task{
		{ID: "a", MemberID: "lead", Status: TaskRunning},
		{ID: "b", MemberID: "dev", Status: TaskPlanned, DependsOn: []string{"a"}},
	}}
	if block := diagnoseDispatchBlock(waiting, team, policy, policy.MaxParallelTasks, nil, nil, locks); block.Code != "" {
		t.Fatalf("依赖未释放属于正常等待，不归因为阻塞: %+v", block)
	}
}

// 写任务的工作目录解析不到：任务停在 planned，调度循环记下阻塞原因供「下一步」展示。
func TestDispatchBlockRecordedWhenWriteCwdUnresolved(t *testing.T) {
	h := newDispatchHarness(t)
	// 写锁键是团队项目目录：项目目录缺失时写任务无法加锁。
	h.team.ProjectCwd = ""
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	h.team = h.store.Team(h.team.ID)
	run := h.createRun(t, ModeSingle, []PlanTaskInput{
		{ID: "impl", MemberID: "dev", Prompt: "实现", WriteLock: TaskWriteLockExclusive},
	})
	waitFor(t, "阻塞归因", func() bool { return h.service.DispatchBlock(run.ID).Code == DispatchBlockCwdUnresolved })
	if task := h.taskOf(run.ID, "impl"); task.Status != TaskPlanned {
		t.Fatalf("任务应保持 planned: %s", task.Status)
	}
	if reason := h.service.DispatchBlock(run.ID).Reason; !strings.Contains(reason, "项目目录") {
		t.Fatalf("原因应说明工作目录解析不到: %q", reason)
	}
}
