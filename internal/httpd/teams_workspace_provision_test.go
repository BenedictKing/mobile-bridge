package httpd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/team"
)

func TestWorkspaceProvisionCreatesReusesAndNeverOverwrites(t *testing.T) {
	main, _ := newGitWorktreeFixture(t, "seed")
	registry := NewTeamWorkspaceRegistry(filepath.Join(t.TempDir(), "team-workspaces.json"))
	run := &team.Run{ID: "run-auto", TeamID: "team-1"}
	task := &team.Task{ID: "impl", WorkspaceMode: team.WorkspaceIsolatedWorktree, WorkspaceID: "auto-impl"}

	path, err := registry.Provision(run, task, main)
	if err != nil {
		t.Fatalf("自动供给失败: %v", err)
	}
	if err := validateTeamWorktree(path); err != nil {
		t.Fatalf("副本不是合法 worktree: %v", err)
	}
	head, err := registry.HeadRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	base, err := registry.HeadRevision(main)
	if err != nil || head != base {
		t.Fatalf("副本基线应等于主区 HEAD: %s vs %s (%v)", head, base, err)
	}
	// 主区未提交改动不带入副本。
	if err := os.WriteFile(filepath.Join(main, "dirty.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, "dirty.txt")); !os.IsNotExist(err) {
		t.Fatal("主区未提交改动不应出现在自动副本里")
	}
	// 幂等：重复供给返回同一目录，副本里的产出保留。
	if err := os.WriteFile(filepath.Join(path, "work.txt"), []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := registry.Provision(run, task, main)
	if err != nil || again != path {
		t.Fatalf("重复供给应复用同一目录: %s vs %s (%v)", again, path, err)
	}
	if _, err := os.Stat(filepath.Join(path, "work.txt")); err != nil {
		t.Fatal("重复供给不得清空副本产出")
	}
	// 注册表丢失（崩溃窗口）：目录仍在，只补登记，不重建。
	if err := saveTeamWorkspaceRegistry(registry.registryPath, map[string]teamWorkspaceEntry{}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Provision(run, task, main); err != nil {
		t.Fatalf("注册表丢失后应按目录补登记: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "work.txt")); err != nil {
		t.Fatal("补登记不得重建副本")
	}
	// 非自动任务与非 git 主区：确定性拒绝。
	if _, err := registry.Provision(run, &team.Task{ID: "x", WorkspaceMode: team.WorkspaceShared}, main); err == nil {
		t.Fatal("非自动任务不应走自动供给")
	}
	other := &team.Task{ID: "other", WorkspaceMode: team.WorkspaceIsolatedWorktree, WorkspaceID: "auto-other"}
	if _, err := registry.Provision(run, other, t.TempDir()); err == nil {
		t.Fatal("主区非 git 仓库应确定性失败")
	}
	// 目标目录被普通文件占用：报错，不覆盖。
	blocked := &team.Task{ID: "blocked", WorkspaceMode: team.WorkspaceIsolatedWorktree, WorkspaceID: "auto-blocked"}
	occupied := filepath.Join(filepath.Dir(registry.registryPath), "team-workspaces", "auto-blocked")
	if err := os.MkdirAll(occupied, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Provision(run, blocked, main); err == nil {
		t.Fatal("目录被占用且非 worktree 时必须拒绝，不得覆盖")
	}
}

// 清理后反注册：同一 workspaceId 可以再次供给，并检出原分支上已提交的产出。
func TestWorkspaceCleanupUnregistersSoSameIDCanProvisionAgain(t *testing.T) {
	main, _ := newGitWorktreeFixture(t, "seed")
	registry := NewTeamWorkspaceRegistry(filepath.Join(t.TempDir(), "team-workspaces.json"))
	run := &team.Run{ID: "run-auto", TeamID: "team-1"}
	task := &team.Task{ID: "impl", WorkspaceMode: team.WorkspaceIsolatedWorktree, WorkspaceID: "auto-impl"}
	path, err := registry.Provision(run, task, main)
	if err != nil {
		t.Fatalf("自动供给失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "work.txt"), []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "work.txt"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-m", "work"}} {
		if _, err := gitWorkspaceOutput(path, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.Cleanup("auto-impl"); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	entries, err := loadTeamWorkspaceRegistry(registry.registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := entries["auto-impl"]; ok {
		t.Fatal("清理成功后登记项应删除")
	}
	again, err := registry.Provision(run, task, main)
	if err != nil {
		t.Fatalf("清理后同一工作区应能再次供给: %v", err)
	}
	if _, err := os.Stat(filepath.Join(again, "work.txt")); err != nil {
		t.Fatal("再次供给应检出原分支上已提交的产出")
	}
	// 删除失败时登记项保留。
	if err := os.WriteFile(filepath.Join(again, "dirty.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := registry.Cleanup("auto-impl"); err == nil {
		t.Fatal("脏工作区清理应失败")
	}
	if entries, _ := loadTeamWorkspaceRegistry(registry.registryPath); entries["auto-impl"].Path == "" {
		t.Fatal("清理失败时登记项应保留")
	}
}
