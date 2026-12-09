package httpd

// team_run_sessions_test.go 覆盖 RunDetail 的会话用量投影（runSessionsProjection）：
// 在途数与派发窗口同口径，Lead 控制回合单列（「已开」只统计工作线会话），
// 团队级在途直接使用 team 包结果，HTTP 不重复累加。

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
)

func projectionInt(t *testing.T, object *jsoncompat.Object, key string) int {
	t.Helper()
	value, ok := jsonInt(object.MustGet(key))
	if !ok {
		t.Fatalf("投影缺少整数字段 %s: %s", key, jsoncompat.EncodeCompact(object))
	}
	return value
}

func TestTeamProvisionerDefaultProviderModelUsesMemoryCache(t *testing.T) {
	catalog := jsoncompat.NewObject()
	catalog.Set("defaultModel", "kimi-k2.5")
	provisioner := &teamExecutionSessionProvisioner{server: &Server{
		agentModels: &agentModelCache{entries: map[string]*jsoncompat.Object{"kimi": catalog}},
	}}
	if got := provisioner.DefaultProviderModel("kimi"); got != "kimi-k2.5" {
		t.Fatalf("默认模型应来自内存缓存: %q", got)
	}
	if got := provisioner.DefaultProviderModel("unknown"); got != "" {
		t.Fatalf("缓存未命中应返回空串: %q", got)
	}
}

func TestRunSessionsProjectionSeparatesLeadAndTeamInFlight(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	teamID := env.createTeamWithMembers(t,
		`[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member"}]`)
	teamRow := env.server.TeamStore.Team(teamID)
	run := &team.Run{ID: "run-main", TeamID: teamID, Goal: "目标", Status: team.RunPlanning,
		Tasks: []team.Task{
			{ID: "lead-1", MemberID: "lead", Status: team.TaskRunning, ExecutionContext: team.ExecutionContextLeadControl},
			{ID: "t-dev", MemberID: "dev", Status: team.TaskDispatching},
			{ID: "t-wait", MemberID: "dev", Status: team.TaskPlanned},
		},
		Threads: []team.ExecutionThread{
			{ID: "th_dev_t-dev", MemberID: "dev", ProviderSessionID: "sess-work"},
			{ID: "lead-control", MemberID: "lead", ExecutionContext: team.ExecutionContextLeadControl, ProviderSessionID: "sess-lead"},
		},
	}
	sibling := &team.Run{ID: "run-sibling", TeamID: teamID, Goal: "另一件事", Status: team.RunPlanning,
		Tasks: []team.Task{{ID: "s-1", MemberID: "dev", Status: team.TaskRunning}}}
	finished := &team.Run{ID: "run-old", TeamID: teamID, Goal: "已结束", Status: team.RunCompleted,
		Tasks: []team.Task{{ID: "o-1", MemberID: "dev", Status: team.TaskRunning}}}
	for _, row := range []*team.Run{run, sibling, finished} {
		if err := env.store.SaveRun(row); err != nil {
			t.Fatal(err)
		}
	}

	projection := (&handler{server: env.server}).runSessionsProjection(run, teamRow)
	if got := projectionInt(t, projection, "opened"); got != 1 {
		t.Fatalf("opened = %d，已开只统计工作线会话（不含主控）", got)
	}
	if got := projectionInt(t, projection, "inFlight"); got != 1 {
		t.Fatalf("inFlight = %d，应为扣除主控回合后的在途任务数", got)
	}
	if got := projectionInt(t, projection, "leadInFlight"); got != 1 {
		t.Fatalf("leadInFlight = %d，主控回合在途应单列", got)
	}
	if got := projectionInt(t, projection, "teamInFlight"); got != 3 {
		t.Fatalf("teamInFlight = %d，应为团队内各未结束 Run 的在途合计（含主控与派发窗口，不含已结束 Run）", got)
	}
	if got := projectionInt(t, projection, "limit"); got != teamRow.Policy.MaxParallelTasks {
		t.Fatalf("limit = %d", got)
	}
}
