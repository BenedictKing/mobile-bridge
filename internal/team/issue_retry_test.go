package team

import (
	"errors"
	"path/filepath"
	"testing"
)

// 归类失败可以重新归类：回到待归类、记录重试次数、以新的归类 Run 标识交给主控；
// 再次失败是新事实，不被首次失败的幂等键吞掉。重放后状态一致。
func TestIssueAssociationRetryAfterFailure(t *testing.T) {
	dir := t.TempDir()
	journal, err := OpenJournal(filepath.Join(dir, "team-inputs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	snapshot := filepath.Join(dir, "team-inputs.json")
	ledger := LoadInputLedger(snapshot, journal)
	input, _, err := ledger.AcceptWithIssueRouting("team-1", "input-retry", "原始请求", nil, "policy", 64, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.RetryIssueAssociation("team-1", input.ID, "op-early", input.Version); !errors.Is(err, ErrInputNotQueued) {
		t.Fatalf("未失败的消息不能重新归类: %v", err)
	}
	failed, _, err := ledger.FailIssueAssociation("team-1", input.ID, "主控未提交提案")
	if err != nil {
		t.Fatal(err)
	}
	retried, duplicate, err := ledger.RetryIssueAssociation("team-1", input.ID, "op-retry", failed.Version)
	if err != nil || duplicate || retried.AssociationStatus != IssueAssociationPending || retried.AssociationAttempt != 1 || retried.AssociationReason != "" {
		t.Fatalf("重新归类应回到待归类并记录次数: %+v dup=%v err=%v", retried, duplicate, err)
	}
	if _, duplicate, err := ledger.RetryIssueAssociation("team-1", input.ID, "op-retry", failed.Version); err != nil || !duplicate {
		t.Fatalf("同一操作重放应幂等: dup=%v err=%v", duplicate, err)
	}
	if got := ClassificationRunID(input.ID, retried.AssociationAttempt); got == input.ID || classificationInputID(got) != input.ID {
		t.Fatalf("重新归类应使用新的归类 Run 标识并能还原输入: %s", got)
	}
	again, duplicate, err := ledger.FailIssueAssociation("team-1", input.ID, "再次失败")
	if err != nil || duplicate || again.AssociationStatus != IssueAssociationFailed || again.AssociationReason != "再次失败" {
		t.Fatalf("重新归类后的失败应如实记录: %+v dup=%v err=%v", again, duplicate, err)
	}
	restored := LoadInputLedger(snapshot, journal).Get("team-1", input.ID)
	if restored == nil || restored.AssociationStatus != IssueAssociationFailed || restored.AssociationAttempt != 1 {
		t.Fatalf("重放后状态应一致: %+v", restored)
	}
}

// 需要澄清的消息可以标记已澄清，不再停在「需要澄清」。
func TestIssueClarificationCanBeResolved(t *testing.T) {
	ledger := LoadInputLedger(filepath.Join(t.TempDir(), "team-inputs.json"), nil)
	input, _, err := ledger.AcceptWithIssueRouting("team-1", "input-clarify", "帮我改一下那个", nil, "policy", 64, true)
	if err != nil {
		t.Fatal(err)
	}
	proposal := &IssueProposal{InputID: input.ID, Revision: 1, Segments: []IssueProposalSegment{{Action: IssueSegmentClarify, Reason: "需要确认要改哪里", Source: "full"}}}
	clarify, _, err := ledger.ApplyIssueProposal("team-1", "clarify", proposal)
	if err != nil || clarify.AssociationStatus != IssueAssociationClarification {
		t.Fatalf("前置：应处于需要澄清: %+v %v", clarify, err)
	}
	resolved, _, err := ledger.ResolveIssueClarification("team-1", input.ID, "op-resolve", clarify.Version)
	if err != nil || resolved.AssociationStatus == IssueAssociationClarification || resolved.AssociationReason == "" {
		t.Fatalf("标记已澄清后应离开需要澄清: %+v %v", resolved, err)
	}
}

// 归类专用 Run 的主控任务按 Run 标识还原输入（含重新归类的标识）。
func TestClassificationRunMapsBackToInput(t *testing.T) {
	run := &Run{ID: ClassificationRunID("input-x", 2), AutoPlan: true, Tasks: []Task{{ID: "lead", IssueClassificationOnly: true}}}
	if got := issueInputIDForLeadTask(run, &run.Tasks[0]); got != "input-x" {
		t.Fatalf("重新归类 Run 应映射回原输入: %q", got)
	}
}
