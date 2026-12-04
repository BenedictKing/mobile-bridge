package team

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

// auto_worktree_test.go 覆盖 Lead 自选 worktree：规划/委派的 auto 规范化与
// 策略开关、单 Run 上限，以及派发主体的真实供给（自动建副本 + 独立执行会话
// + 基线落账）。真实 git 仓库由 worktree_test.go 的 fixture 提供。

// autoTestWorkspaces 在真实 git 主区上实现 WorkspaceProvisioner（内存注册表
// 复用 gitTestWorkspaceAdapter），记录供给次数以验证幂等。
type autoTestWorkspaces struct {
	// 供给在派发 goroutine 中执行，测试主 goroutine 读 calls/paths：统一加锁。
	mu      sync.Mutex
	adapter *gitTestWorkspaceAdapter
	main    string
	root    string
	calls   int
	tt      *testing.T
}

func (a *autoTestWorkspaces) Resolve(id string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.adapter.Resolve(id)
}
func (a *autoTestWorkspaces) HeadRevision(path string) (string, error) {
	return a.adapter.HeadRevision(path)
}
func (a *autoTestWorkspaces) Diff(path, base string) ([]WorkspaceDiff, bool, error) {
	return a.adapter.Diff(path, base)
}
func (a *autoTestWorkspaces) Cleanup(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.adapter.Cleanup(id)
}

func (a *autoTestWorkspaces) Provision(run *Run, task *Task, baseCwd string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !IsAutoWorkspaceTask(task) {
		return "", errors.New("非自动工作区任务")
	}
	if path := a.adapter.paths[task.WorkspaceID]; path != "" {
		return path, nil
	}
	a.calls++
	path := filepath.Join(a.root, task.WorkspaceID)
	teamWorktreeGit(a.tt, baseCwd, "worktree", "add", "-q", path, "-b", "team/"+task.WorkspaceID)
	a.adapter.paths[task.WorkspaceID] = path
	return path, nil
}

func TestAutoWorktreePlanAndDelegateRequirePolicy(t *testing.T) {
	teamRow := testTeam()
	input := []PlanTaskInput{{ID: "iso", MemberID: "dev", Prompt: "写", WorkspaceID: AutoWorkspaceRequest}}
	if _, err := ParsePlan(teamRow, "目标", ModePipeline, "", input); err == nil {
		t.Fatal("策略关闭时 auto 必须拒绝")
	}
	teamRow.Policy.AutoWorktree = true
	plan, err := ParsePlan(teamRow, "目标", ModePipeline, "", input)
	if err != nil {
		t.Fatalf("策略开启后 auto 应合法: %v", err)
	}
	task := plan.Tasks[0]
	if task.WorkspaceMode != WorkspaceIsolatedWorktree || task.WorkspaceID != "auto-iso" || !IsAutoWorkspaceTask(&task) {
		t.Fatalf("auto 应规范化为确定性 isolated 键: %+v", task)
	}
	run := batchDepsRunFixture()
	inner := actionJSON(`{"type":"delegate","sourceTaskId":"lead","round":1,"member":"dev","task":"实现","workspaceId":"auto"}`)
	if _, violations := ParseLeadActions("<team-actions>"+inner+"</team-actions>", testTeam(), run, testTeam().Policy); len(violations) == 0 {
		t.Fatal("策略关闭时 delegate auto 必须拒绝")
	}
	actions, violations := ParseLeadActions("<team-actions>"+inner+"</team-actions>", teamRow, run, teamRow.Policy)
	if len(violations) != 0 {
		t.Fatalf("策略开启后 delegate auto 应合法: %v", violations)
	}
	derived := buildActionTask(run, teamRow, &actions[0])
	if !IsAutoWorkspaceTask(&derived) {
		t.Fatalf("派生任务应声明自动工作区: %+v", derived)
	}
}

func TestAutoWorktreeDispatchProvisionsSessionAndBaseline(t *testing.T) {
	h, adapter, worktree, head := newWorktreeHarness(t)
	auto := &autoTestWorkspaces{adapter: adapter, main: filepath.Join(filepath.Dir(worktree), "main"),
		root: filepath.Join(filepath.Dir(worktree), "auto"), tt: t}
	h.service.Workspaces = auto
	sessions := &fakeExecutionSessionProvisioner{resolver: h.resolver, sessions: map[string]string{}}
	h.service.ExecutionSessions = sessions
	h.team.Policy.AutoWorktree = true
	h.team.ProjectCwd = auto.main
	// 派发主体从 store 重读团队：策略与主区目录必须落回 store。
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	run := h.createRun(t, ModePipeline, []PlanTaskInput{{
		ID: "iso", MemberID: "dev", Prompt: "在自动工作区实现", WorkspaceID: AutoWorkspaceRequest, WriteLock: TaskWriteLockExclusive,
	}})

	// 独立执行会话（provisionRunID=run.ID+"-"+task.ID）收到派发，成员原会话不用。
	sessionID := "s-dev-execution-" + run.ID + "-iso"
	_, _ = h.waitForSubmission(t, sessionID, "自动 worktree 任务派发")
	task := h.taskOf(run.ID, "iso")
	if task.WorkspaceID != "auto-iso" || task.BaseRevision != head {
		t.Fatalf("auto 任务应绑定确定性工作区与主区 HEAD: %+v", task)
	}
	auto.mu.Lock()
	path, calls := adapter.paths["auto-iso"], auto.calls
	auto.mu.Unlock()
	if path == "" || calls != 1 {
		t.Fatalf("自动供给应恰好一次: calls=%d path=%q", calls, path)
	}
	waitFor(t, "自动 worktree 写锁", func() bool { return h.service.locks.Holder(path) == "iso" })
	if got := h.resolver.Cwd(sessionID); got != path {
		t.Fatalf("执行会话应开在自动副本里: %q 期望 %q", got, path)
	}
	if _, _, err := h.service.FollowUpConversationRun(h.team, run.ID, "follow-up", "补齐错误态", nil, "iso"); err != nil {
		t.Fatal(err)
	}
	original := h.queue.entriesFor(sessionID)[0]
	h.completeSubmission(sessionID, original.submissionID, original.text, "已实现")
	h.waitForNthSubmission(t, sessionID, 2, "定向追问进入原自动 worktree 执行会话")
	follow := h.taskOf(run.ID, "follow-up")
	if follow.ExecutionThreadID != task.ExecutionThreadID || follow.WorkspaceID != task.WorkspaceID || follow.DispatchSessionID != sessionID {
		t.Fatalf("追问没有复用原任务的线程、会话和工作区: %+v", follow)
	}
	auto.mu.Lock()
	calls = auto.calls
	auto.mu.Unlock()
	if calls != 1 || sessions.calls != 1 {
		t.Fatalf("追问不应重新供给: worktrees=%d sessions=%d", calls, sessions.calls)
	}
}

var _ WorkspaceProvisioner = (*autoTestWorkspaces)(nil)
