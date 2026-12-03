package team

import (
	"encoding/json"
	"strings"
	"testing"
)

// scope_test.go 覆盖任务三要素：显式计划与 Lead 委派两条入口、规范化拒绝、
// 输入指纹、快照/Clone/journal 重建，以及派发简报文案。

func TestTaskScopeSurvivesPlanHashSnapshotAndRebuild(t *testing.T) {
	inputs := pipelinePlan()
	inputs[1].OwnedPaths = []string{" internal/team/ ", "internal/team/", "internal/httpd/teams.go"}
	inputs[1].ForbiddenPaths = []string{"web/"}
	inputs[1].DoneWhen = " go test ./internal/team 通过 "
	plan, err := ParsePlan(testTeam(), "目标", ModePipeline, "", inputs)
	if err != nil {
		t.Fatalf("合法三要素不应拒绝: %v", err)
	}
	task := findTaskIn(&Run{Tasks: plan.Tasks}, "implement")
	if len(task.OwnedPaths) != 2 || task.OwnedPaths[0] != "internal/team/" || task.DoneWhen != "go test ./internal/team 通过" {
		t.Fatalf("三要素应去空白并去重: %+v", task)
	}
	// 快照序列化 + Clone 保留，且切片不共享底层数组。
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Task
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.DoneWhen != task.DoneWhen || len(decoded.ForbiddenPaths) != 1 {
		t.Fatalf("快照往返丢失三要素: %s", raw)
	}
	clone := task.Clone()
	clone.OwnedPaths[0] = "changed"
	if task.OwnedPaths[0] == "changed" {
		t.Fatal("Clone 必须深拷贝路径切片")
	}
	// 创建事实入账 → journal 重建恢复同样字段。
	payload := map[string]any{"taskId": task.ID, "memberId": task.MemberID, "prompt": task.Prompt}
	addTaskScopePayload(payload, task)
	rebuilt := &Run{ID: "r", TeamID: "team-1", Status: RunDispatching}
	applyJournalEventToRun(rebuilt, &Event{RunID: "r", Type: EventTaskPlanned, Payload: payload})
	got := findTaskIn(rebuilt, task.ID)
	if got == nil || got.DoneWhen != task.DoneWhen || len(got.OwnedPaths) != 2 || got.ForbiddenPaths[0] != "web/" {
		t.Fatalf("journal 重建丢失三要素: %+v", got)
	}
	// 同一 prompt 改完成条件/边界必须改变输入指纹（amend 不得复用旧结果）。
	base := InputHashFor(task, "digest", "")
	other := task.Clone()
	other.DoneWhen = "增加回归测试"
	if InputHashFor(other, "digest", "") == base {
		t.Fatal("完成条件变化必须改变 inputHash")
	}
	other = task.Clone()
	other.ForbiddenPaths = nil
	if InputHashFor(other, "digest", "") == base {
		t.Fatal("禁改范围变化必须改变 inputHash")
	}
}

func TestTaskScopeRejectsEscapesAndNonDelegateActions(t *testing.T) {
	inputs := pipelinePlan()
	inputs[1].OwnedPaths = []string{"../outside"}
	if _, err := ParsePlan(testTeam(), "目标", ModePipeline, "", inputs); err == nil || !strings.Contains(err.Error(), "..") {
		t.Fatalf("路径穿越必须拒绝: %v", err)
	}
	inputs = pipelinePlan()
	inputs[1].ForbiddenPaths = []string{"/etc"}
	if _, err := ParsePlan(testTeam(), "目标", ModePipeline, "", inputs); err == nil {
		t.Fatal("绝对路径必须拒绝")
	}
	run := batchDepsRunFixture()
	inner := actionJSON(`{"type":"delegate","sourceTaskId":"lead","round":1,"member":"dev","task":"实现","ownedPaths":["internal/team/"],"forbiddenPaths":["web/"],"doneWhen":"测试通过"}`)
	actions, violations := ParseLeadActions("<team-actions>"+inner+"</team-actions>", testTeam(), run, testTeam().Policy)
	if len(violations) != 0 || len(actions) != 1 {
		t.Fatalf("delegate 三要素应合法: %v", violations)
	}
	task := buildActionTask(run, testTeam(), &actions[0])
	if task.DoneWhen != "测试通过" || len(task.OwnedPaths) != 1 || !strings.Contains(TaskScopeBriefing(&task), "不得修改：web/") {
		t.Fatalf("派生任务未携带三要素: %+v", task)
	}
	bad := actionJSON(`{"type":"summarize","sourceTaskId":"lead","round":1,"ownedPaths":["internal/team/"]}`)
	if _, violations := ParseLeadActions("<team-actions>"+bad+"</team-actions>", testTeam(), run, testTeam().Policy); len(violations) == 0 {
		t.Fatal("非 delegate 动作携带三要素必须拒绝")
	}
	bad = actionJSON(`{"type":"delegate","sourceTaskId":"lead","round":1,"member":"dev","task":"实现","ownedPaths":"internal/team/"}`)
	if _, violations := ParseLeadActions("<team-actions>"+bad+"</team-actions>", testTeam(), run, testTeam().Policy); len(violations) == 0 {
		t.Fatal("路径范围必须是字符串数组")
	}
}

func TestTaskScopeBriefingOnlyWhenDeclared(t *testing.T) {
	if TaskScopeBriefing(&Task{Prompt: "普通任务"}) != "" {
		t.Fatal("未声明三要素不应追加边界段")
	}
	text := TaskScopeBriefing(&Task{OwnedPaths: []string{"internal/team/"}, DoneWhen: "测试通过"})
	for _, want := range []string{"[Task scope]", "负责路径", "完成条件：测试通过", "不是文件系统隔离"} {
		if !strings.Contains(text, want) {
			t.Fatalf("边界段缺少 %q: %s", want, text)
		}
	}
}
