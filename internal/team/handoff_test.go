package team

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func completedTask(id, member, result string, paths ...string) Task {
	task := Task{ID: id, MemberID: member, Status: TaskCompleted, Result: result,
		ResultDetail: &TaskResult{Result: result, TouchedPaths: paths}}
	return task
}

func TestHandoffPackIsEmptyWithoutPriorWork(t *testing.T) {
	run := &Run{ID: "run-1", Goal: "实现功能", Tasks: []Task{{ID: "lead", Status: TaskCompleted, ExecutionContext: ExecutionContextLeadControl, Result: "收到"}}}
	if pack := BuildHandoffPack(run, &Task{ID: "lead-d1-0"}, HandoffSource{}); pack != "" {
		t.Fatalf("只有目标没有可交接工作时不应注入交接包: %s", pack)
	}
}

func TestHandoffPackAggregatesFilesFailuresAndPriorRuns(t *testing.T) {
	prior := &Run{ID: "run-0", TeamID: "t", Status: RunWaitingInput, StopReason: "等待用户确认", CreatedAt: time.Now().Add(-time.Hour),
		Goal: "给上传接口补进度显示",
		Tasks: []Task{
			completedTask("run-0-impl", "dev", "<team-actions>{\"actions\":[]}</team-actions>实现完成", "a.go", "b.go"),
			{ID: "run-0-review", MemberID: "rev", Status: TaskCompleted, Result: "存在边界问题", ResultDetail: &TaskResult{Result: "存在边界问题", ReviewVerdict: ReviewVerdictFailed}},
			{ID: "run-0-bad", MemberID: "dev", Status: TaskFailed, Error: "测试超时"},
		},
		PendingActions: []Action{{Type: "delegate", Member: "dev", Status: ActionStatusRejected, Reason: "缺少 plan 依赖"}},
	}
	run := &Run{ID: "run-1", TeamID: "t", Goal: "继续完成上传接口",
		Tasks: []Task{
			completedTask("run-1-plan", "lead", "计划已定", "a.go", "c.go"),
			completedTask("run-1-dep", "dev", "依赖结果", "dep.go"),
			{ID: "lead-d2-0", DependsOn: []string{"run-1-dep"}},
		}}
	pack := BuildHandoffPack(run, &run.Tasks[2], HandoffSource{
		Issues:    []HandoffIssue{{Title: "上传接口", SourceText: "上传时要有进度条"}},
		PriorRuns: []*Run{prior},
	})
	for _, want := range []string{"[Team handoff]", "上传接口", "上传时要有进度条", "a.go（×2）", "c.go", "run-1-plan", "run-0-impl",
		"审查未通过 task=run-0-review", "task=run-0-bad", "被拒动作", "等待用户确认", "不要推断缺失细节"} {
		if !strings.Contains(pack, want) {
			t.Fatalf("交接包缺少 %q:\n%s", want, pack)
		}
	}
	for _, unwanted := range []string{"依赖结果", "team-actions", "leadControlInstruction"} {
		if strings.Contains(pack, unwanted) {
			t.Fatalf("依赖结果与动作块不应重复进入交接包（%q）:\n%s", unwanted, pack)
		}
	}
	if indexA, indexC := strings.Index(pack, "a.go（×2）"), strings.Index(pack, "c.go"); indexA > indexC {
		t.Fatalf("改动次数多的文件应排在前: %s", pack)
	}
	if len([]rune(pack)) > 9000 {
		t.Fatalf("交接包应保持有界，实际 %d rune", len([]rune(pack)))
	}
}

func TestHandoffPackStaysBoundedWithManyRuns(t *testing.T) {
	var prior []*Run
	for i := 0; i < 30; i++ {
		prior = append(prior, &Run{ID: "run-" + strings.Repeat("x", 50), Status: RunCompleted, CreatedAt: time.Now().Add(time.Duration(i) * time.Minute),
			Goal:  strings.Repeat("目标", 400),
			Tasks: []Task{completedTask("t", "dev", strings.Repeat("结果", 800), strings.Repeat("p", 200))}})
	}
	pack := BuildHandoffPack(&Run{ID: "cur", Tasks: []Task{{ID: "n"}}}, &Task{ID: "n"}, HandoffSource{PriorRuns: prior})
	if pack == "" || len([]rune(pack)) > 9000 {
		t.Fatalf("交接包应在有大量前情时仍有界，实际 %d rune", len([]rune(pack)))
	}
}

func TestHandoffEntersDispatchOnceAndFreezesIntoSentText(t *testing.T) {
	h := newDispatchHarness(t)
	h.team.Policy.AutoDispatch = true
	if err := h.store.SaveTeam(h.team); err != nil {
		t.Fatal(err)
	}
	provisioner := &fakeExecutionSessionProvisioner{resolver: h.resolver, sessions: map[string]string{}}
	h.service.ExecutionSessions = provisioner
	// 前一轮已完成部分实现，留下文件与失败记录。
	prior := &Run{ID: "prior", TeamID: h.team.ID, Goal: "实现上传接口", Status: RunCompleted, CreatedAt: time.Now().Add(-time.Hour),
		Tasks: []Task{
			completedTask("prior-impl", "dev", "完成了分片上传", "internal/upload/chunk.go", "internal/upload/chunk.go"),
			{ID: "prior-bad", MemberID: "dev", Status: TaskFailed, Error: "并发测试偶发失败"},
		}}
	if err := h.store.SaveRun(prior); err != nil {
		t.Fatal(err)
	}
	run, err := h.service.CreateConversationAmendRun(h.team, prior.ID, "continuation", "补上断点续传", nil)
	if err != nil {
		t.Fatal(err)
	}
	leadID, sent := h.waitForSubmission(t, "s-lead", "续轮主控")
	h.completeSubmission("s-lead", leadID, sent,
		`<team-actions>{"actions":[{"type":"delegate","sourceTaskId":"lead","round":1,"member":"lead","task":"实现断点续传并补充测试","writeLock":"exclusive"}]}</team-actions>`)

	executionID := "s-lead-execution-" + run.ID
	delegated, found := h.waitForEntry(t, executionID, "Lead 独立执行会话收到任务")
	if !found {
		t.Fatal("Lead 自委派任务应进入独立执行会话")
	}
	if !strings.Contains(delegated.text, "[Team handoff]") || !strings.Contains(delegated.text, "internal/upload/chunk.go") ||
		!strings.Contains(delegated.text, "并发测试偶发失败") {
		t.Fatalf("冷启动执行会话必须收到交接包: %s", delegated.text)
	}
	if strings.Contains(delegated.text, "[Team handoff][Team handoff]") {
		t.Fatal("交接包不得重复注入")
	}
	fresh := h.store.Run(run.ID)
	var execution *Task
	for i := range fresh.Tasks {
		if fresh.Tasks[i].ExecutionContext == ExecutionContextLeadRun {
			execution = &fresh.Tasks[i]
		}
	}
	if execution == nil || execution.SentText != delegated.text || h.service.sentTextFor(fresh, execution, h.team.Policy) != delegated.text {
		t.Fatalf("交接包必须随首次派发冻结进 SentText，重放不漂移: execution=%+v\nsent=%q", execution, delegated.text)
	}
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	stats := ComputeRunStats(events, fresh, h.team.Policy, time.Now())
	if stats.Context.HandoffChars <= 0 {
		t.Fatalf("统计应记录交接包字符数: %+v", stats.Context)
	}
	seen := map[string]int{}
	for _, stat := range stats.Tasks {
		seen[stat.TaskID] = stat.Context.ExplorationCalls
	}
	// 已完成的 Lead 回合没有工具调用，记录为 0；在途的执行任务没有记录，为 -1。
	if seen["lead"] != 0 || seen["lead-d1-0"] != -1 || stats.Context.ExplorationCalls != 0 {
		t.Fatalf("探索记录应区分「没有探索」与「无记录」: %+v", seen)
	}
}

func TestExplorationCallsCountReadOnlyToolsBeforeFirstEdit(t *testing.T) {
	turn := jsoncompat.NewObject()
	turn.Set("id", "turn-1")
	turn.Set("status", "completed")
	turn.Set("stopReason", "end_turn")
	messages := &jsoncompat.Array{}
	for _, title := range []string{"Read", "Grep", "TodoWrite", "Bash", "Edit", "Read"} {
		message := jsoncompat.NewObject()
		message.Set("kind", "toolCall")
		message.Set("role", "activity")
		message.Set("title", title)
		messages.Items = append(messages.Items, message)
	}
	reply := jsoncompat.NewObject()
	reply.Set("kind", "agentMessage")
	reply.Set("role", "assistant")
	reply.Set("text", "完成")
	messages.Items = append(messages.Items, reply)
	turn.Set("messages", messages)
	result := ExtractResult("s", turn, 1000)
	if result.ExplorationCalls != 3 {
		t.Fatalf("第一次编辑前应有 3 次只读调用（todo 不计，编辑后不计）: %+v", result)
	}
	encoded, err := json.Marshal(&result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"explorationCalls":3`) {
		t.Fatalf("探索调用数应随结果持久化: %s", encoded)
	}
}

func TestHandoffSourceFollowsIssueLinkedRuns(t *testing.T) {
	h := newRouterHarness(t)
	issueID := seedReferencedIssue(t, h, "run-a")
	ledger := h.service.inputs
	if _, _, err := ledger.AcceptWithIssueRouting(h.team.ID, "follow", "再补一个边界用例", nil, "policy", 64, true); err != nil {
		t.Fatal(err)
	}
	proposal, violations := ExtractIssueProposal(`<team-issues>{"inputId":"follow","revision":1,"segments":[{"action":"link","issueId":"` + issueID + `","source":"full"}]}</team-issues>`)
	if len(violations) != 0 {
		t.Fatal(violations)
	}
	if _, _, err := ledger.ApplyIssueProposal(h.team.ID, "follow-proposal", proposal); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.MarkRoutingIntent(ledger.Get(h.team.ID, "follow"), "new_task", "run-b", "lead", ""); err != nil {
		t.Fatal(err)
	}
	if err := ledger.MarkRouted(h.team.ID, "follow", "new_task", "run-b", "lead"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, run := range []*Run{
		{ID: "run-a", TeamID: h.team.ID, Goal: "修复抽取覆盖", Status: RunCompleted, CreatedAt: now.Add(-time.Hour),
			Tasks: []Task{completedTask("run-a-impl", "dev", "修好了抽取", "extract.go")}},
		{ID: "run-b", TeamID: h.team.ID, Goal: "再补一个边界用例", Status: RunDispatching, CreatedAt: now},
	} {
		if err := h.store.SaveRun(run); err != nil {
			t.Fatal(err)
		}
	}
	source := h.service.handoffSource(h.store.Run("run-b"))
	if len(source.PriorRuns) != 1 || source.PriorRuns[0].ID != "run-a" {
		t.Fatalf("应经事项找到前情 Run 且排除自身: %+v", source.PriorRuns)
	}
	texts := map[string]bool{}
	for _, issue := range source.Issues {
		if issue.Title != "抽取覆盖修复" {
			t.Fatalf("事项标题错误: %+v", source.Issues)
		}
		texts[issue.SourceText] = true
	}
	if !texts["修复抽取覆盖"] || !texts["再补一个边界用例"] {
		t.Fatalf("应带上事项每条链接的用户原话: %+v", source.Issues)
	}
	pack := BuildHandoffPack(h.store.Run("run-b"), &Task{ID: "run-b-impl"}, source)
	if !strings.Contains(pack, "extract.go") || !strings.Contains(pack, "run-a-impl") {
		t.Fatalf("经事项定位的前情应进入交接包: %s", pack)
	}
}

func TestHandoffSourceParentChainStopsOnCycleAndForeignTeam(t *testing.T) {
	h := newRouterHarness(t)
	now := time.Now()
	for _, run := range []*Run{
		{ID: "foreign", TeamID: "other-team", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "p1", TeamID: h.team.ID, ParentRunID: "foreign", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "p2", TeamID: h.team.ID, ParentRunID: "p1", CreatedAt: now.Add(-time.Hour)},
		{ID: "cur", TeamID: h.team.ID, ParentRunID: "p2", CreatedAt: now},
		{ID: "loop-a", TeamID: h.team.ID, ParentRunID: "loop-b", CreatedAt: now.Add(-time.Hour)},
		{ID: "loop-b", TeamID: h.team.ID, ParentRunID: "loop-a", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "loop-cur", TeamID: h.team.ID, ParentRunID: "loop-a", CreatedAt: now},
	} {
		if err := h.store.SaveRun(run); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(runs []*Run) string {
		var out []string
		for _, run := range runs {
			out = append(out, run.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(h.service.handoffSource(h.store.Run("cur")).PriorRuns); got != "p1,p2" {
		t.Fatalf("修订链应旧→新且丢弃跨团队 Run: %s", got)
	}
	if got := ids(h.service.handoffSource(h.store.Run("loop-cur")).PriorRuns); got != "loop-b,loop-a" {
		t.Fatalf("修订链遇环应停止: %s", got)
	}
}

func TestComposeShrinksOversizedHandoffAndSkipsReduction(t *testing.T) {
	task := Task{ID: "impl", MemberID: "dev", Prompt: "实现功能"}
	run := &Run{ID: "r", Tasks: []Task{task}}
	huge := teamHandoffHeader + "\n" + strings.Repeat("前情", promptHardLimit)
	composed := composeTaskDispatchMessageWithHandoff(nil, run, &run.Tasks[0], TeamPolicy{}, "", huge)
	if len(composed.text) > promptHardLimit || !strings.Contains(composed.text, "交接包已按字节上限截断") ||
		!strings.Contains(composed.text, "实现功能") || composed.handoffChars <= 0 {
		t.Fatalf("超限交接包应只收缩自身并保留任务原文: len=%d chars=%d", len(composed.text), composed.handoffChars)
	}
	reduction := Task{ID: "sum", MemberID: "dev", Prompt: "汇总", Reduction: true}
	composed = composeTaskDispatchMessageWithHandoff(nil, &Run{ID: "r", Tasks: []Task{reduction}}, &reduction, TeamPolicy{}, "", "[Team handoff]\nx")
	if strings.Contains(composed.text, teamHandoffHeader) || composed.handoffChars != 0 {
		t.Fatalf("汇总任务不接收交接包: %q chars=%d", composed.text, composed.handoffChars)
	}
}

// Claude 的命令类工具 title 就是命令原文；带 toolKind 时必须按结构化类型
// 归类，命令里的 apply/write 字样不能把整条命令误记为改动路径。
func TestToolKindOverridesTitleProbes(t *testing.T) {
	turn := jsoncompat.NewObject()
	messages := &jsoncompat.Array{}
	add := func(title, toolKind, text string) {
		message := jsoncompat.NewObject()
		message.Set("kind", "toolCall")
		message.Set("role", "activity")
		message.Set("title", title)
		if toolKind != "" {
			message.Set("toolKind", toolKind)
		}
		message.Set("text", text)
		messages.Items = append(messages.Items, message)
	}
	command := "cd services/api && cat src/lib/apply-decisions.ts"
	add(command, "execute", command)
	add("grep TODO src", "search", "")
	add("Edit src/a.ts", "edit", "src/a.ts")
	turn.Set("messages", messages)
	result := ExtractResult("s", turn, 1000)
	if len(result.TouchedPaths) != 1 || result.TouchedPaths[0] != "src/a.ts" {
		t.Fatalf("命令不应被记为改动路径: %+v", result.TouchedPaths)
	}
	if !strings.Contains(result.CommandSummary, "apply-decisions.ts") {
		t.Fatalf("toolKind=execute 应记入命令摘要: %q", result.CommandSummary)
	}
	if result.ExplorationCalls != 2 {
		t.Fatalf("含 apply 的命令与 grep TODO 都是编辑前的探索: %d", result.ExplorationCalls)
	}
}

func TestHandoffFilesDropLegacyCommandPaths(t *testing.T) {
	run := &Run{ID: "r", Tasks: []Task{
		completedTask("done", "dev", "完成", "cd services/api && read -r -d '' SCRIPT <<'EOF' || true", "src/lib/backfill-diff.ts"),
		{ID: "next"},
	}}
	pack := BuildHandoffPack(run, &run.Tasks[1], HandoffSource{})
	if !strings.Contains(pack, "src/lib/backfill-diff.ts") || strings.Contains(pack, "read -r") {
		t.Fatalf("旧账本里误记的命令串不应进入关键文件: %s", pack)
	}
}

func TestExtractResultRelativizesAbsoluteEditPathsInsideCwd(t *testing.T) {
	turn := jsoncompat.NewObject()
	messages := &jsoncompat.Array{}
	for _, path := range []string{"/repo/app/src/a.ts", "/elsewhere/b.ts", "/repo/app/../escape.ts"} {
		message := jsoncompat.NewObject()
		message.Set("kind", "toolCall")
		message.Set("role", "activity")
		message.Set("title", "Edit")
		message.Set("toolKind", "edit")
		message.Set("text", path)
		messages.Items = append(messages.Items, message)
	}
	turn.Set("messages", messages)
	result := ExtractResultInCwd("s", "/repo/app", turn, 1000)
	if len(result.TouchedPaths) != 1 || result.TouchedPaths[0] != "src/a.ts" {
		t.Fatalf("只有 cwd 内的绝对路径折算为相对路径: %+v", result.TouchedPaths)
	}
	if !strings.Contains(result.FileSummary, "/repo/app/src/a.ts") {
		t.Fatalf("展示用文件摘要保持原样: %q", result.FileSummary)
	}
}

func TestHandoffGoalDedupesRunInputAndKeepsResultConclusion(t *testing.T) {
	long := "我会先核实仓库。" + strings.Repeat("过程叙述", 200) + "结论：两个项目都需要适配。"
	run := &Run{ID: "r", Goal: "继续核对入口", Tasks: []Task{completedTask("done", "dev", long), {ID: "next"}}}
	pack := BuildHandoffPack(run, &run.Tasks[1], HandoffSource{Issues: []HandoffIssue{
		{Title: "集成评估", SourceText: "这几个能否用上"},
		{Title: "集成评估", SourceText: "继续核对入口"},
	}})
	if strings.Count(pack, "继续核对入口") != 1 || strings.Count(pack, "事项「集成评估」") != 1 || !strings.Contains(pack, "这几个能否用上") {
		t.Fatalf("本 Run 输入不应在事项原话与目标里重复，同一事项合并一行:\n%s", pack)
	}
	if !strings.Contains(pack, "结论：两个项目都需要适配。") || !strings.Contains(pack, "我会先核实仓库") {
		t.Fatalf("长结果应保留首尾，结论在尾部:\n%s", pack)
	}
}

func TestHandoffPackStartsWithBlankLineToLeaveMarkdownList(t *testing.T) {
	run := &Run{ID: "r", Tasks: []Task{completedTask("done", "dev", "完成", "a.go"), {ID: "next"}}}
	if pack := BuildHandoffPack(run, &run.Tasks[1], HandoffSource{}); !strings.HasPrefix(pack, "\n"+teamHandoffHeader) {
		t.Fatalf("交接包必须以空行开头，避免接在额度列表后被渲染成列表延续: %q", pack[:40])
	}
}

// TestHandoffPackSkipsSameBatchPeers：同一 Lead 动作块派出的并行任务互不为
// 前情。无依赖的同批任务不占正文或工具记录的篇幅，依赖和更早批次仍保留。
func TestHandoffPackSkipsSameBatchPeers(t *testing.T) {
	peer := completedTask("lead-d2-0", "dev", "同批无关摘要", "unrelated-peer.go")
	peer.ResultDetail.CommandSummary = "go test ./unrelated_peer"
	dependency := completedTask("lead-d2-3", "dev", "直接依赖的正文", "dependency.go")
	dependency.DependsOn = []string{"lead-d2-2"}
	run := &Run{ID: "run-1", TeamID: "t", Goal: "并行阅读三个文件",
		Tasks: []Task{
			completedTask("lead-d1-0", "dev", "早一批的调研结论", "notes.md"),
			peer,
			{ID: "lead-d2-1", MemberID: "dev", Status: TaskFailed, Error: "同批无关失败"},
			completedTask("lead-d2-2", "dev", "传递依赖的发现", "ancestor.go"),
			dependency,
			{ID: "lead-d2-4", MemberID: "dev", DependsOn: []string{dependency.ID}},
		}}
	for index := 0; index < 5; index++ {
		run.PendingActions = append(run.PendingActions, Action{Type: ActionTypeDelegate, SourceTaskID: "lead", Round: 2,
			ActionKey: ActionKey("t", "run-1", "lead", 2, index), Status: ActionStatusExecuted})
	}
	pack := BuildHandoffPack(run, &run.Tasks[5], HandoffSource{})
	for _, want := range []string{"早一批的调研结论", "notes.md", "dependency.go", "ancestor.go"} {
		if !strings.Contains(pack, want) {
			t.Fatalf("相关前情 %q 应进入交接包:\n%s", want, pack)
		}
	}
	for _, unwanted := range []string{"同批无关摘要", "unrelated-peer.go", "go test ./unrelated_peer", "同批无关失败", "直接依赖的正文"} {
		if strings.Contains(pack, unwanted) {
			t.Fatalf("无关或已注入的前情 %q 不应进入交接包:\n%s", unwanted, pack)
		}
	}
}
