package acpruntime

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func commandSession(cwd string, names ...string) *Session {
	view := &acpview.View{}
	for _, name := range names {
		command := jsoncompat.NewObject()
		command.Set("name", name)
		view.Commands = append(view.Commands, command)
	}
	return &Session{Cwd: cwd, View: view}
}

func skillNames(rows []*jsoncompat.Object) []string {
	names := []string{}
	for _, row := range rows {
		name, _ := row.MustGet("id").(string)
		names = append(names, name)
	}
	return names
}

// 只有该 Agent 内置名单里的命令被过滤，其余广播都是 Skill；kimi 的 skill:
// 前缀只从显示名上去掉。
func TestCommandSkillsHideOnlyTheAgentsOwnCommands(t *testing.T) {
	manager := New("")
	manager.BuiltinCommands = []string{"compact", "model"}
	rows := manager.CommandSkills(commandSession("/a", "model", "compact", "deploy", "skill:translate"))
	if got := skillNames(rows); len(got) != 2 || got[0] != "deploy" || got[1] != "skill:translate" {
		t.Fatalf("内置名单之外的命令应全部保留，got=%v", got)
	}
	if display := stringField(rows[1], "name"); display != "translate" {
		t.Fatalf("skill: 前缀应从显示名去掉，got=%q", display)
	}
	if rows := manager.CommandSkills(commandSession("/b", "model", "compact")); len(rows) != 0 {
		t.Fatalf("只广播控制命令的会话没有可选 Skill，got=%v", skillNames(rows))
	}
}

// 被动历史视图（OpenHistory）不启动 Agent、收不到命令广播；Skill 列表应沿用
// 同一 Agent 活跃会话最近广播的命令：同 cwd 优先，其次任意 cwd。
func TestCommandSkillsFallBackToLastAdvertisedCommands(t *testing.T) {
	manager := New("")
	manager.BuiltinCommands = []string{"compact", "goal"}
	if rows := manager.CommandSkills(commandSession("/a")); len(rows) != 0 {
		t.Fatalf("无任何广播时应为空，got=%v", skillNames(rows))
	}
	manager.CommandSkills(commandSession("/a", "deploy", "compact", "goal"))
	manager.CommandSkills(commandSession("/b", "review"))

	if got := skillNames(manager.CommandSkills(commandSession("/a"))); len(got) != 1 || got[0] != "deploy" {
		t.Fatalf("同 cwd 应复用 /a 的命令且过滤内置，got=%v", got)
	}
	if got := skillNames(manager.CommandSkills(commandSession("/c"))); len(got) != 1 || got[0] != "review" {
		t.Fatalf("未知 cwd 应复用最近一次广播，got=%v", got)
	}
	if got := skillNames(manager.CommandSkills(commandSession("/a", "own"))); len(got) != 1 || got[0] != "own" {
		t.Fatalf("会话自身广播优先，got=%v", got)
	}
	if name, err := manager.ResolveCommandSkill(commandSession("/b"), []string{"review"}); err != nil || name != "review" {
		t.Fatalf("历史视图首发应能解析兜底 Skill，name=%q err=%v", name, err)
	}
}
