package httpd

// teams_workspace_provision.go 是自动 worktree 供给（auto_worktree.go +
// WorkspaceProvisioner 端口）：Lead 在 delegate 里写 workspaceId:"auto" 后，
// 派发主体在锁外调用 Provision。实现挂在 TeamWorkspaceRegistry 上，与手工
// 注册共用同一份注册表和互斥锁——注册表只有一个事实来源，main 无需额外
// 装配。
//
// 纪律：
//   - 幂等：注册表已有且目录有效 → 直接返回；目录已在（崩溃窗口/重放）且是
//     合法 worktree → 只补登记，不重建、不删除；目录被占用但不是 worktree
//     → 报错，绝不覆盖用户文件。
//   - 基线：从主工作区 HEAD 切分支 team/<workspaceID>。主区未提交改动不会
//     被带入新副本（这是特性，不是缺陷）；主区不是 git 仓库时确定性失败。
//   - 不自动合并、不推送、不删除分支或工作区；清理仍走 Cleanup（不带
//     --force，脏区拒绝）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/team"
)

// Provision 实现 team.WorkspaceProvisioner：为自动工作区任务创建或找回
// worktree，返回其绝对路径。调用方在派发池工作体内执行（锁外慢 I/O）。
func (r *TeamWorkspaceRegistry) Provision(run *team.Run, task *team.Task, baseCwd string) (string, error) {
	if !team.IsAutoWorkspaceTask(task) {
		return "", fmt.Errorf("只有 workspaceId:auto 的任务支持自动供给")
	}
	if strings.TrimSpace(baseCwd) == "" {
		return "", fmt.Errorf("主工作区目录为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := loadTeamWorkspaceRegistry(r.registryPath)
	if err != nil {
		return "", err
	}
	id := task.WorkspaceID
	if entry, exists := entries[id]; exists && strings.TrimSpace(entry.Path) != "" {
		if err := validateTeamWorktree(entry.Path); err != nil {
			// 已登记副本丢失/损坏属于需要人工核查的事实：不自动删了重建，
			// 那会丢掉副本里可能存在的未提交产出。
			return "", fmt.Errorf("工作区 %s 已登记但不可用，请人工核查：%v", id, err)
		}
		return entry.Path, nil
	}
	if _, err := gitWorkspaceOutput(baseCwd, "rev-parse", "--show-toplevel"); err != nil {
		return "", fmt.Errorf("主工作区不是 git 仓库：%v", err)
	}
	path := filepath.Join(filepath.Dir(r.registryPath), "team-workspaces", id)
	if _, err := os.Stat(path); err == nil {
		// 崩溃窗口：目录已建但注册未落。只接受合法 worktree，绝不覆盖。
		if err := validateTeamWorktree(path); err != nil {
			return "", fmt.Errorf("目标目录已存在且不是有效 worktree，未覆盖：%s", path)
		}
	} else {
		branch := "team/" + id
		if _, err := gitWorkspaceOutput(baseCwd, "rev-parse", "--verify", "refs/heads/"+branch); err == nil {
			// 分支已存在（上次创建到一半）：直接检出，不重建分支。
			if _, err := gitWorkspaceOutput(baseCwd, "worktree", "add", path, branch); err != nil {
				return "", err
			}
		} else if _, err := gitWorkspaceOutput(baseCwd, "worktree", "add", "-b", branch, path, "HEAD"); err != nil {
			return "", err
		}
	}
	createdBy := "auto"
	if run != nil {
		createdBy = "auto:" + run.ID + "/" + task.ID
	}
	entries[id] = teamWorkspaceEntry{Path: path, CreatedAt: time.Now().Format(time.RFC3339), CreatedBy: createdBy}
	if err := saveTeamWorkspaceRegistry(r.registryPath, entries); err != nil {
		return "", err
	}
	return path, nil
}

// Cleanup 在注册表互斥下删除 worktree，并在成功后反注册：登记项不删，同一
// workspaceId 之后再供给会被当成「已登记但不可用」拒绝。分支 team/<id>
// 保留，再次供给检出该分支，已提交的产出不丢。删除失败（脏区、分离 HEAD）
// 时登记项原样保留。
func (r *TeamWorkspaceRegistry) Cleanup(workspaceID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.teamWorkspaceAdapter.Cleanup(workspaceID); err != nil {
		return err
	}
	entries, err := loadTeamWorkspaceRegistry(r.registryPath)
	if err != nil {
		return err
	}
	delete(entries, workspaceID)
	return saveTeamWorkspaceRegistry(r.registryPath, entries)
}
