package team

import (
	"errors"
	"strings"
	"testing"
)

// failingReplacementProvisioner 在换新会话（键带 "#旧会话"）时报错。
type failingReplacementProvisioner struct{ *fakeProvisioner }

func (p failingReplacementProvisioner) EnsureExecutionSession(teamID, key string, member *TeamMember, cwd string) (string, error) {
	if strings.Contains(key, "#") {
		return "", errors.New("create failed")
	}
	return p.fakeProvisioner.EnsureExecutionSession(teamID, key, member, cwd)
}

func TestDispatchReplacesLostWorkLineSession(t *testing.T) {
	for _, resolveErr := range []error{
		errors.New("Session not found"),
		errors.New("Internal error: zcode resume failed: project.session-lineage-invalid"),
	} {
		t.Run(resolveErr.Error(), func(t *testing.T) {
			h := newActionsExecHarness(t)
			h.resolver.setUnopenable("s-dev", resolveErr)
			run := &Run{ID: "run-ex", TeamID: h.team.ID, Status: RunDispatching, Tasks: []Task{{
				ID: "task", MemberID: "dev", Prompt: "继续执行", Status: TaskPlanned, WriteLock: TaskWriteLockNone,
			}}}
			state := h.saveExecRun(t, run)
			h.service.executeDispatch(state, h.team, h.team.Policy, h.team.ID, run.ID, "task", "dev", "")

			entry, ok := h.queue.firstEntry("s-dev-2")
			if !ok || !strings.Contains(entry.text, "继续执行") {
				t.Fatalf("工作线会话丢失后应换新会话派发: %+v", entry)
			}
			if len(h.queue.entriesFor("s-dev")) != 0 {
				t.Fatal("不得继续向已丢失的会话派发")
			}
			if thread := findThreadIn(h.store.Run(run.ID), executionThreadIDForTask(&run.Tasks[0])); thread == nil || thread.ProviderSessionID != "s-dev-2" {
				t.Fatalf("工作线应绑定到新会话: %+v", thread)
			}
		})
	}
}

func TestLostSessionReplacementFailureFallsBackToLeadTriage(t *testing.T) {
	h := newActionsExecHarness(t)
	h.service.ExecutionSessions = failingReplacementProvisioner{newFakeProvisioner(h.resolver)}
	h.resolver.setUnopenable("s-dev", errors.New("Session not found"))
	run := execRunFixture()
	run.Tasks = append(run.Tasks, Task{
		ID: "dev-task", MemberID: "dev", Prompt: "继续执行", Status: TaskPlanned, WriteLock: TaskWriteLockNone,
	})
	state := h.saveExecRun(t, run)
	h.service.executeDispatch(state, h.team, h.team.Policy, h.team.ID, run.ID, "dev-task", "dev", "")
	if task := findTaskIn(h.store.Run(run.ID), "dev-task"); task.Status != TaskFailed {
		t.Fatalf("换新会话失败应落原任务失败: %+v", task)
	}
	h.service.passFold(state)
	if triage := findTaskIn(h.store.Run(run.ID), "lead-triage-1"); triage == nil {
		t.Fatal("换新会话失败后应交给 Lead 分诊")
	}
	if len(h.queue.entriesFor("s-dev")) != 0 {
		t.Fatal("不得向已丢失的会话派发")
	}
}

func TestSessionRecreationMatchIsSpecific(t *testing.T) {
	if !sessionRecreationNeeded(errors.New("session/load: Session not found")) {
		t.Fatal("明确的会话缺失应触发恢复")
	}
	if sessionRecreationNeeded(errors.New("permission denied")) || sessionRecreationNeeded(nil) {
		t.Fatal("其他打开失败不得触发会话重建")
	}
	// zcode 后端已清理会话（ACP SDK 包成 Internal error，details 由 acp.go 拼回）。
	if !sessionRecreationNeeded(errors.New("Internal error: ⚠ 会话 x 已被后端清理，该线程无法恢复——请新建会话")) ||
		!sessionRecreationNeeded(errors.New("Internal error: ⚠ session x no longer exists in the backend")) {
		t.Fatal("后端已清理的会话属确定缺失，应触发恢复")
	}
	if !sessionRecreationNeeded(errors.New("Internal error: zcode resume failed: project.session-lineage-invalid")) {
		t.Fatal("zcode 血缘链损坏属确定无法恢复，应触发团队成员会话重建")
	}
	if sessionRecreationNeeded(errors.New("Internal error")) {
		t.Fatal("空泛的 Internal error 不得触发会话重建")
	}
}

func TestDispatchRecoversEmptyLeadControlSession(t *testing.T) {
	// 从未发过消息的主控会话在网关重启后 load 不回来（Claude: Resource not
	// found，不在 sessionRecreationNeeded 词表内）：必须换新后派发，而不是
	// 当成「暂时打不开」交给队列无限重试。
	h := newActionsExecHarness(t)
	h.resolver.setUnopenable("s-lead", errors.New("Resource not found"))
	h.resolver.setSession("s-lead-2", newFakeSession("s-lead-2", h.team.ProjectCwd))
	h.resolver.setCwd("s-lead-2", h.team.ProjectCwd)
	h.service.recoverLeadSession = func(teamID, sessionID string) (string, bool, error) {
		if teamID != h.team.ID || sessionID != "s-lead" {
			t.Fatalf("恢复入参不符: %s %s", teamID, sessionID)
		}
		return "s-lead-2", true, nil
	}
	run := &Run{ID: "run-ex", TeamID: h.team.ID, Status: RunDispatching, Tasks: []Task{{
		ID: "lead", MemberID: "lead", Prompt: "规划", Status: TaskPlanned, WriteLock: TaskWriteLockNone,
		ExecutionContext: ExecutionContextLeadControl,
	}}}
	state := h.saveExecRun(t, run)
	h.service.executeDispatch(state, h.team, h.team.Policy, h.team.ID, run.ID, "lead", "lead", "")
	if entry, ok := h.queue.firstEntry("s-lead-2"); !ok || !strings.Contains(entry.text, "规划") {
		t.Fatalf("主控会话换新后应派发到新会话: %+v", entry)
	}
	if len(h.queue.entriesFor("s-lead")) != 0 {
		t.Fatal("不得向失效的主控会话派发")
	}
}

func TestDispatchKeepsLeadControlSessionWhenNotRecoverable(t *testing.T) {
	// 有转录的主控会话暂时打不开（桌面持有、冷启动）不属于空会话失效：
	// replaced=false 时维持原路径，绝不换绑丢上下文。
	h := newActionsExecHarness(t)
	h.resolver.setUnopenable("s-lead", errors.New("此会话正在桌面 App 中打开"))
	called := false
	h.service.recoverLeadSession = func(string, string) (string, bool, error) { called = true; return "", false, nil }
	run := &Run{ID: "run-ex", TeamID: h.team.ID, Status: RunDispatching, Tasks: []Task{{
		ID: "lead", MemberID: "lead", Prompt: "规划", Status: TaskPlanned, WriteLock: TaskWriteLockNone,
		ExecutionContext: ExecutionContextLeadControl,
	}}}
	state := h.saveExecRun(t, run)
	h.service.executeDispatch(state, h.team, h.team.Policy, h.team.ID, run.ID, "lead", "lead", "")
	if !called {
		t.Fatal("主控会话打不开时应先询问是否为空会话失效")
	}
	if task := findTaskIn(h.store.Run(run.ID), "lead"); task.Status == TaskFailed {
		t.Fatalf("非空会话暂时打不开不应让任务失败: %+v", task)
	}
}
