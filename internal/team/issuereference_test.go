package team

import (
	"strings"
	"testing"
)

// seedReferencedIssue 建一个事项并把种子输入路由到 runID，使事项关联该 Run。
func seedReferencedIssue(t *testing.T, h *actionsExecHarness, runID string) string {
	t.Helper()
	ledger := h.service.inputs
	if _, _, err := ledger.AcceptWithIssueRouting(h.team.ID, "seed", "修复抽取覆盖", nil, "policy", 64, true); err != nil {
		t.Fatal(err)
	}
	proposal, violations := ExtractIssueProposal(`<team-issues>{"inputId":"seed","revision":1,"segments":[{"action":"create","newIssueTitle":"抽取覆盖修复","source":"full"}]}</team-issues>`)
	if len(violations) != 0 {
		t.Fatal(violations)
	}
	linked, _, err := ledger.ApplyIssueProposal(h.team.ID, "seed-proposal", proposal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.MarkRoutingIntent(ledger.Get(h.team.ID, "seed"), "follow_up", runID, ConversationTaskID("seed"), ""); err != nil {
		t.Fatal(err)
	}
	if err := ledger.MarkRouted(h.team.ID, "seed", "follow_up", runID, ConversationTaskID("seed")); err != nil {
		t.Fatal(err)
	}
	return linked.IssueLinks[0].IssueID
}

func saveActiveAutoRun(t *testing.T, h *actionsExecHarness, id, status string) {
	t.Helper()
	if err := h.store.SaveRun(&Run{ID: id, TeamID: h.team.ID, Goal: "g", Mode: ModeSingle, AutoPlan: true, Status: status, Round: 1,
		Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted, Ordinal: 0}}}); err != nil {
		t.Fatal(err)
	}
}

func TestReferencedIssueRoutesToItsActiveRunInsteadOfParking(t *testing.T) {
	h := newRouterHarness(t)
	saveActiveAutoRun(t, h, "run-a", RunWaitingInput)
	saveActiveAutoRun(t, h, "run-b", RunWaitingInput)
	issueID := seedReferencedIssue(t, h, "run-a")
	if _, _, err := h.service.inputs.AcceptWithOptions(h.team.ID, "reply", "这里还漏了图片文档", nil, "policy", 64,
		InputAcceptOptions{IssueRouting: true, ReferencedIssueID: issueID}); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	input := h.service.inputs.Get(h.team.ID, "reply")
	if input.ReferencedIssueID != issueID || input.QueueStatus != InputRouted || input.RouteStatus != "follow_up" || input.TargetRunID != "run-a" {
		t.Fatalf("引用事项的消息应续接该事项的 Run，而不是因多个活跃 Run 停靠: %+v", input)
	}
	briefing := h.service.inputs.IssueAssociationBriefing(h.team.ID, "reply")
	if !strings.Contains(briefing, "选中了 issueId="+issueID) {
		t.Fatalf("归类提示应告诉主控用户引用的事项:\n%s", briefing)
	}
}

func TestReferencedIssueAmendsItsOwnFinishedRunNotTheUnrelatedActiveOne(t *testing.T) {
	h := newRouterHarness(t)
	saveActiveAutoRun(t, h, "run-done", RunCompleted)
	issueID := seedReferencedIssue(t, h, "run-done")
	saveActiveAutoRun(t, h, "run-other", RunWaitingInput)
	if _, _, err := h.service.inputs.AcceptWithOptions(h.team.ID, "reply", "结果还有问题", nil, "policy", 64,
		InputAcceptOptions{IssueRouting: true, ReferencedIssueID: issueID}); err != nil {
		t.Fatal(err)
	}
	h.service.RoutePendingInputs(h.team.ID)
	input := h.service.inputs.Get(h.team.ID, "reply")
	if input.RouteStatus != "amend" || input.ParentRunID != "run-done" {
		t.Fatalf("事项的 Run 已结束时应以它为父 Run 修订，不得追加到无关的活跃 Run: %+v", input)
	}
}

func TestUnknownReferencedIssueIsIgnored(t *testing.T) {
	h := newRouterHarness(t)
	input, _, err := h.service.inputs.AcceptWithOptions(h.team.ID, "reply", "你好", nil, "policy", 64,
		InputAcceptOptions{IssueRouting: true, ReferencedIssueID: "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if input.ReferencedIssueID != "" {
		t.Fatalf("不存在的事项引用应被忽略: %+v", input)
	}
}

func TestNewIssueStartsIndependentRunAndCannotLinkOldIssue(t *testing.T) {
	h := newRouterHarness(t)
	saveActiveAutoRun(t, h, "old", RunWaitingInput)
	oldIssue := seedReferencedIssue(t, h, "old")
	l := h.service.inputs
	input, _, err := l.AcceptWithOptions(h.team.ID, "independent", "独立事项", nil, "policy", 64, InputAcceptOptions{NewIssue: true})
	if err != nil {
		t.Fatal(err)
	}
	if h.service.RoutePendingInputs(h.team.ID) != 1 {
		t.Fatal("独立事项应直接路由，不等待已有 Run")
	}
	got := h.store.Run(input.ID)
	if got == nil || got.ParentRunID != "" || findTaskIn(h.store.Run("old"), ConversationTaskID(input.ID)) != nil {
		t.Fatalf("新事项继承了旧 Run：%+v", got)
	}
	replayed := LoadInputLedger("", l.journal)
	if !replayed.Get(h.team.ID, input.ID).NewIssue {
		t.Fatal("journal 重建后丢失新事项选择")
	}
	proposal := &IssueProposal{InputID: input.ID, Revision: 1, Segments: []IssueProposalSegment{{Action: IssueSegmentLink, IssueID: oldIssue, Source: "full"}}}
	if _, _, err := replayed.ApplyIssueProposal(h.team.ID, "wrong-link", proposal); err == nil || !strings.Contains(err.Error(), "用户选择了新事项") {
		t.Fatalf("主控不得把新事项塞回旧事项：%v", err)
	}
}
