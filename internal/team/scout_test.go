package team

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scoutFixture 给测试团队加一个侦察成员，并把 Lead 会话的工作目录换成含真实
// 文件的临时目录（侦察路径校验需要文件存在）。侦察成员自己的会话开在别处，
// 用来验证侦察在主任务目录里进行。
func scoutFixture(t *testing.T) (*dispatchHarness, string) {
	t.Helper()
	h := newDispatchHarness(t)
	h.team.Policy.AutoDispatch = true
	h.team.Members = append(h.team.Members, TeamMember{ID: "scout", AgentKind: "claude", Role: RoleScout, Enabled: true})
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "internal", "upload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "internal", "upload", "chunk.go"), []byte(strings.Repeat("line\n", 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	// 侦察在团队项目目录里进行（与主任务相同），而不是侦察成员自己的目录。
	h.team.ProjectCwd = project
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	h.team = h.store.Team(h.team.ID)
	h.service.ExecutionSessions = &fakeExecutionSessionProvisioner{resolver: h.resolver, sessions: map[string]string{}}
	return h, project
}

// startScoutedRun 让 Lead 自委派一个写任务，返回 Run 与侦察会话收到的派发。
func startScoutedRun(t *testing.T, h *dispatchHarness) (*Run, string, fakeQueueEntry) {
	t.Helper()
	run, err := h.service.CreateConversationRun(h.team, "input-1", "给上传接口补断点续传", nil)
	if err != nil {
		t.Fatal(err)
	}
	leadID, sent := h.waitForSubmission(t, "s-lead", "主控回合")
	h.completeSubmission("s-lead", leadID, sent,
		`<team-actions>{"actions":[{"type":"delegate","sourceTaskId":"lead","round":1,"member":"lead","task":"实现断点续传","writeLock":"exclusive"}]}</team-actions>`)
	scoutSession := "s-scout-execution-" + run.ID + "-lead-d1-0" // 工作线 th_scout_<主任务>
	entry, found := h.waitForEntry(t, scoutSession, "侦察会话收到任务")
	if !found {
		t.Fatalf("写任务首派前应先插入侦察任务: %+v", h.store.Run(run.ID).Tasks)
	}
	return run, scoutSession, entry
}

func waitForMainDispatch(t *testing.T, h *dispatchHarness, run *Run) fakeQueueEntry {
	t.Helper()
	entry, found := h.waitForEntry(t, "s-lead-execution-"+run.ID, "主任务派发")
	if !found {
		t.Fatalf("侦察结束后主任务应派发: %+v", h.store.Run(run.ID).Tasks)
	}
	return entry
}

func TestScoutRunsBeforeColdWriteTaskAndFeedsValidatedPack(t *testing.T) {
	h, project := scoutFixture(t)
	run, scoutSession, scoutEntry := startScoutedRun(t, h)
	if !strings.Contains(scoutEntry.text, "[Team scout]") || !strings.Contains(scoutEntry.text, "实现断点续传") {
		t.Fatalf("侦察任务应带侦察协议与目标任务:\n%s", scoutEntry.text)
	}
	if cwd := h.resolver.Cwd(scoutSession); cwd != project {
		t.Fatalf("侦察必须在主任务的项目目录进行，实际 %q", cwd)
	}
	if _, found := h.queue.firstEntry("s-lead-execution-" + run.ID); found {
		t.Fatal("侦察结束前主任务不得派发")
	}
	pack := `摸清了。<team-context-pack>{"files":[` +
		`{"path":"internal/upload/chunk.go","lines":"10-20","why":"分片写入"},` +
		`{"path":"internal/upload/missing.go","lines":"1-2","why":"不存在"},` +
		`{"path":"../outside.go","why":"越界"},` +
		`{"path":"` + filepath.Join(project, "internal/upload/chunk.go") + `","lines":"40-999","why":"绝对路径且行号越界"}],` +
		`"tests":["go test ./internal/upload"],"notFound":["没找到续传状态存储"],"confidence":"medium","advice":"应该这样改"}</team-context-pack>`
	h.completeSubmission(scoutSession, scoutEntry.submissionID, scoutEntry.text, pack)
	main := waitForMainDispatch(t, h, run)
	for _, want := range []string{teamContextPackHead, "internal/upload/chunk.go:10-20 — 分片写入", "go test ./internal/upload",
		"没找到续传状态存储", "丢弃 2 条无效条目", "不是结论"} {
		if !strings.Contains(main.text, want) {
			t.Fatalf("主任务应收到校验后的侦察结果（缺 %q）:\n%s", want, main.text)
		}
	}
	for _, unwanted := range []string{"missing.go", "outside.go", "40-999", "应该这样改"} {
		if strings.Contains(main.text, unwanted) {
			t.Fatalf("无效条目与契约外字段不得进入主任务（%q）:\n%s", unwanted, main.text)
		}
	}

	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	fresh := h.store.Run(run.ID)
	stats := ComputeRunStats(events, fresh, h.team.Policy, time.Now())
	if stats.Context.ScoutFiles != 1 {
		t.Fatalf("统计应记录主任务收到的侦察文件数: %+v", stats.Context)
	}
	dir := t.TempDir()
	rebuildTeam := h.team.Clone()
	rebuildTeam.Version = 0
	if err := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json")).SaveTeam(rebuildTeam); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runs.json"), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	rebuilt := LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	rebuilt.RebuildRunsFromJournal(events)
	restored := rebuilt.Run(run.ID)
	if restored == nil {
		t.Fatal("journal 重建应恢复 Run")
	}
	scout := findTaskIn(restored, scoutTaskPrefix+"lead-d1-0")
	if scout == nil || scout.ScoutFor != "lead-d1-0" || findTaskIn(restored, "lead-d1-0").ScoutTaskID != scout.ID {
		t.Fatalf("journal 重建应恢复侦察任务与主任务的软依赖: %+v", restored.Tasks)
	}
}

func TestScoutFailureDoesNotBlockMainTaskOrFailRun(t *testing.T) {
	h, _ := scoutFixture(t)
	run, scoutSession, scoutEntry := startScoutedRun(t, h)
	h.queue.setStatus(scoutSession, scoutEntry.submissionID, SubStatusFailed, "侦察会话崩溃")
	main := waitForMainDispatch(t, h, run)
	if strings.Contains(main.text, teamContextPackHead) {
		t.Fatal("侦察失败时主任务照常派发，不带侦察结果")
	}
	fresh := h.store.Run(run.ID)
	tasks := append([]Task{}, fresh.Tasks...)
	for i := range tasks {
		if !IsScoutTask(&tasks[i]) {
			tasks[i].Status = TaskCompleted
		}
	}
	if status, _ := FoldRunStatus(tasks, fresh.Mode, fresh.CollectPolicy); status != RunCompleted {
		t.Fatalf("失败的侦察不应让 Run 失败，实际 %q", status)
	}
}

func TestScoutMemberHiddenFromLeadAndNotDelegable(t *testing.T) {
	h, _ := scoutFixture(t)
	if briefing := BuildLeadBriefing(h.team, &Run{AutoPlan: true}, &Task{MemberID: "lead"}, h.team.Policy); strings.Contains(briefing, "id=scout") {
		t.Fatalf("Lead 成员表不应列出侦察成员:\n%s", briefing)
	}
	run := &Run{ID: "r", TeamID: h.team.ID, AutoPlan: true, Tasks: []Task{{ID: "lead", MemberID: "lead", Status: TaskCompleted}}}
	payload, _ := decodeActionPayload(`{"actions":[{"type":"delegate","sourceTaskId":"lead","round":1,"member":"scout","task":"帮我找文件"}]}`)
	if _, violations := ValidateActions(payload, h.team, run, h.team.Policy); !strings.Contains(strings.Join(violations, ";"), "侦察成员") {
		t.Fatalf("委派给侦察成员应被拒绝: %v", violations)
	}
}

func TestRenderScoutPackValidatesPaths(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "a.go"), []byte("1\n2\n3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scout := &Task{ID: "scout-x", MemberID: "scout", Status: TaskCompleted, Result: `<team-context-pack>{"files":[` +
		`{"path":"a.go","lines":"2-3"},{"path":"a.go","lines":"2-9"},{"path":"cd x && cat a.go"},{"path":"/etc/hosts"}]}</team-context-pack>`}
	brief := renderScoutPack(scout, project)
	if !strings.Contains(brief.text, "- a.go:2-3") || strings.Contains(brief.text, "2-9") || brief.dropped != 2 || len(brief.files) != 1 {
		t.Fatalf("行号越界只保留路径，命令串与 cwd 外路径丢弃，文件清单按路径去重: dropped=%d files=%v\n%s", brief.dropped, brief.files, brief.text)
	}
	if empty := renderScoutPack(&Task{Status: TaskCompleted, Result: "没有机器块"}, project); empty.text != "" {
		t.Fatal("没有机器块时不注入任何内容")
	}
}

func TestScoutAutoDisablesAfterConsecutiveLowHitRates(t *testing.T) {
	h, _ := scoutFixture(t)
	for i, hit := range []bool{false, false, false} {
		main := completedTask("main", "lead", "完成", "internal/upload/chunk.go")
		main.ScoutTaskID = "scout-main"
		path := "internal/other.go"
		if hit {
			path = "internal/upload/chunk.go"
		}
		scout := completedTask("scout-main", "scout", `<team-context-pack>{"files":[{"path":"`+path+`"}]}</team-context-pack>`)
		scout.ScoutFor = "main"
		if err := h.store.SaveRun(&Run{ID: fmt.Sprintf("r%d", i), TeamID: h.team.ID, Status: RunCompleted, CreatedAt: time.Now().Add(time.Duration(i) * time.Minute),
			Tasks: []Task{main, scout}}); err != nil {
			t.Fatal(err)
		}
	}
	if reason := h.service.scoutDisabledReason(h.team.ID); !strings.Contains(reason, "命中率") {
		t.Fatalf("连续 3 次命中率过低应自动停用侦察: %q", reason)
	}
	if h.service.scoutCandidate(h.team, &Run{}, &Task{ID: "t", MemberID: "lead", WriteLock: TaskWriteLockExclusive}, sessionContinuity{}) != nil {
		t.Fatal("停用后写任务不再侦察")
	}
}
