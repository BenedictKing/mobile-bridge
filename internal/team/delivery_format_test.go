package team

import (
	"strings"
	"testing"
)

// 复核轮只核对修复：同一 workflow 已有审查判定不通过时，新审查带复核约束与
// 上一轮结论；首轮、其他 workflow 与通过的旧审查都不触发。
func TestReReviewBriefingNarrowsScopeToFixes(t *testing.T) {
	team := reviewTestTeam()
	first := Task{ID: "rev-1", MemberID: "rev", WorkflowID: "w", Ordinal: 2, Status: TaskCompleted,
		ResultDetail: &TaskResult{ReviewVerdict: ReviewVerdictFailed, Result: "1. 阻塞：空指针"}}
	second := Task{ID: "rev-2", MemberID: "rev", WorkflowID: "w", Ordinal: 4, Status: TaskPlanned}
	run := &Run{ID: "r", Tasks: []Task{first, second}}
	got := BuildReviewBriefing(team, run, &run.Tasks[1])
	for _, want := range []string{"[Team re-review]", "上一轮审查（任务 rev-1）", "视为已结案", "不列「建议」", "[上一轮审查结论]\n1. 阻塞：空指针"} {
		if !strings.Contains(got, want) {
			t.Fatalf("复核约束缺少 %q:\n%s", want, got)
		}
	}
	// 上一轮结论已作为依赖上下文注入时不重复附上。
	run.Tasks[1].DependsOn = []string{"rev-1"}
	if got := BuildReviewBriefing(team, run, &run.Tasks[1]); strings.Contains(got, "[上一轮审查结论]") || !strings.Contains(got, "[Team re-review]") {
		t.Fatalf("依赖已含上一轮结论时不应重复附上:\n%s", got)
	}
	for name, mutate := range map[string]func(*Run){
		"首轮":          func(run *Run) { run.Tasks = run.Tasks[1:] },
		"其他 workflow": func(run *Run) { run.Tasks[0].WorkflowID = "other" },
		"上一轮通过":       func(run *Run) { run.Tasks[0].ResultDetail.ReviewVerdict = ReviewVerdictPassed },
	} {
		run := &Run{ID: "r", Tasks: []Task{first, second}}
		run.Tasks[0].ResultDetail = &TaskResult{ReviewVerdict: ReviewVerdictFailed}
		mutate(run)
		task := &run.Tasks[len(run.Tasks)-1]
		if got := BuildReviewBriefing(team, run, task); strings.Contains(got, "[Team re-review]") {
			t.Fatalf("%s不应进入复核轮:\n%s", name, got)
		}
	}
}

// 交付格式只给普通执行任务；Lead、评审、修复、汇总任务各有协议，不叠加。
func TestMemberDeliveryBriefingOnlyForPlainMembers(t *testing.T) {
	team := reviewTestTeam()
	run := &Run{ID: "r"}
	if got := BuildMemberBriefing(team, run, &Task{ID: "impl", MemberID: "dev"}); got != memberDeliveryBriefing {
		t.Fatalf("普通成员应收到交付格式:\n%s", got)
	}
	for name, task := range map[string]*Task{
		"Lead":     {ID: "lead", MemberID: "lead"},
		"评审":       {ID: "rev-1", MemberID: "rev"},
		"汇总":       {ID: "sum", MemberID: "dev", Reduction: true},
		"动作修复":     {ID: actionRepairPrefix + "x-1", MemberID: "dev"},
		"审查修复":     {ID: reviewRepairPrefix + "x-1", MemberID: "rev"},
		"侦察":       {ID: "scout", MemberID: "dev", ScoutFor: "impl"},
		"Issue 归类": {ID: "cls", MemberID: "dev", IssueClassificationOnly: true},
		"广播分支":     {ID: "draft-dev", MemberID: "dev", BroadcastGroup: "draft"},
	} {
		if got := BuildMemberBriefing(team, run, task); got != "" {
			t.Fatalf("%s 任务不应叠加成员交付格式:\n%s", name, got)
		}
	}
	advisor := advisorTeam()
	got := BuildMemberBriefing(advisor, &Run{ID: "r", Goal: "原话"}, &Task{ID: "adv-1", MemberID: "adv"})
	for _, want := range []string{"结论（三五句）", "「查过」或「推测」", "需要用户拍板的", "没查到的"} {
		if !strings.Contains(got, want) {
			t.Fatalf("顾问返回格式缺少 %q:\n%s", want, got)
		}
	}
}

// 越界写入：编辑过的文件落在禁改范围（路径或目录前缀）内时进入交付事实。
func TestForbiddenPathHitsSurfaceInDelivery(t *testing.T) {
	task := Task{ID: "impl", MemberID: "dev", Status: TaskCompleted, ForbiddenPaths: []string{"internal/auth", "go.mod"},
		ResultDetail: &TaskResult{TouchedPaths: []string{"internal/auth/token.go", "internal/authz/x.go", "web/app.js", "go.mod"}}}
	if hits := ForbiddenPathHits(&task); strings.Join(hits, ",") != "internal/auth/token.go,go.mod" {
		t.Fatalf("禁改命中应按路径或目录前缀匹配，不误伤同前缀目录: %v", hits)
	}
	run := &Run{ID: "r", Tasks: []Task{task}}
	got := BuildDeliveryBriefing(reviewTestTeam(), run)
	if !strings.Contains(got, "任务 impl 改动了禁改范围内的文件（internal/auth/token.go、go.mod）") {
		t.Fatalf("交付事实应提示越界写入:\n%s", got)
	}
	if !strings.Contains(got, "关键结论出自哪个成员") {
		t.Fatalf("交付事实应要求汇总注明出处:\n%s", got)
	}
	run.Tasks[0].ResultDetail.TouchedPaths = []string{"web/app.js"}
	if got := BuildDeliveryBriefing(reviewTestTeam(), run); strings.Contains(got, "禁改范围") {
		t.Fatal("没有越界写入时不应提示")
	}
}
