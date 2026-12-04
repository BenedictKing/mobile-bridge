package team

// auto_worktree.go 是 Lead 自选独立工作区（workspaceId:"auto"）的规划侧规则：
// 主控在派活时声明该任务需要独立 worktree，网关按任务供给一个确定性注册的
// 工作区与独立执行会话（执行侧见 runner.go 的自动供给段与
// WorkspaceProvisioner 端口）。默认关闭（TeamPolicy.AutoWorktree），只读/共享
// 工作区任务不受影响；自动供给绝不自动合并、推送或删除工作区。

import (
	"errors"
	"strings"
)

// errAutoWorktreeDisabled 是策略未开启时对 workspaceId:"auto" 的统一拒绝。
var errAutoWorktreeDisabled = errors.New("自动 worktree 未启用：请在团队策略中开启 autoWorktree，或改用已注册的工作区")

// AutoWorkspaceRequest 是计划/委派里请求自动 worktree 的保留值。
const AutoWorkspaceRequest = "auto"

// autoWorkspacePrefix 是自动供给工作区的注册键前缀，与用户手工注册的键区分：
// 自动键未注册表示「待供给」，用户键未注册仍是确定性错误。
const autoWorkspacePrefix = "auto-"

// maxAutoWorktreesPerRun 限制单 Run 的自动工作区数（防失控的松护栏；十几个
// 并行成员各自一个 worktree 在限额内）。超出按确定性错误处理，不静默降级为
// 共享工作区——那会把声明了隔离的写任务放进同一目录。
const maxAutoWorktreesPerRun = 16

// autoWorkspaceID 由任务 ID 派生稳定的工作区注册键（同一任务重放/重试得到
// 同一键，供给幂等）。任务 ID 已过成员 ID 正则，前缀后超长的截断到 64 字符。
func autoWorkspaceID(taskID string) string {
	id := autoWorkspacePrefix + taskID
	if len(id) > 64 {
		id = id[:64]
	}
	return id
}

// IsAutoWorkspaceTask 报告任务是否声明了自动供给的独立工作区。
func IsAutoWorkspaceTask(task *Task) bool {
	return task != nil && task.WorkspaceMode == WorkspaceIsolatedWorktree &&
		strings.HasPrefix(task.WorkspaceID, autoWorkspacePrefix)
}

// autoWorkspaceOwnerID returns the task whose provisioning key created this workspace.
// Directed follow-ups carry the original workspace ID and use that same session key.
func autoWorkspaceOwnerID(run *Run, task *Task) string {
	for i := range run.Tasks {
		candidate := &run.Tasks[i]
		if candidate.WorkspaceID == task.WorkspaceID && autoWorkspaceID(candidate.ID) == task.WorkspaceID {
			return candidate.ID
		}
	}
	return task.ID
}

// normalizeAutoWorkspace 把计划里的 workspaceId:"auto" 规范化为 isolated 任务
// 与确定性注册键；未请求自动供给时不改动输入。policy 关闭时返回错误。
func normalizeAutoWorkspace(policy TeamPolicy, taskID, workspaceMode, workspaceID string) (string, string, error) {
	if workspaceID != AutoWorkspaceRequest {
		return workspaceMode, workspaceID, nil
	}
	if !policy.AutoWorktree {
		return "", "", errAutoWorktreeDisabled
	}
	return WorkspaceIsolatedWorktree, autoWorkspaceID(taskID), nil
}

// countAutoWorkspaceTasks 统计 Run 内自动供给任务数（含已派发/终态：工作区
// 仍被证据引用，不能因任务结束就重新发放额度）。
func countAutoWorkspaceTasks(run *Run) int {
	count := 0
	if run == nil {
		return 0
	}
	for i := range run.Tasks {
		if IsAutoWorkspaceTask(&run.Tasks[i]) {
			count++
		}
	}
	return count
}
