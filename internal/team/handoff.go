package team

// handoff.go 是冷启动会话的交接包（docs/team-context-economy-study.md §5）：
// 网关新建或换新的工作线会话没有任何前情，首个任务附带一份由
// 账本确定性拼装的有界前情，减少新会话重复查找上下文。纯函数、零模型调用；
// 取材由 Service.handoffSource 锁外读取快照，结果随首次派发冻结进 SentText。

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const teamHandoffHeader = "[Team handoff]"

const handoffTruncatedNote = "\n（交接包已按字节上限截断）\n"

const handoffIntro = "你在团队的新会话中接手工作。以下是网关从团队账本整理的前情，用来减少重复查找；摘要可能截断，代码也可能已被其他成员修改，修改前请读取相关文件并以工作区实际内容为准，不要推断缺失细节。"

// 各段独立 rune 上限，合计约 8000：目标与关键文件优先保留，旧轮次最先舍弃。
const (
	handoffGoalRunes     = 1000
	handoffFilesRunes    = 1500
	handoffFailureRunes  = 1000
	handoffCurrentRunes  = 1500
	handoffPriorRunes    = 2400
	handoffCommandRunes  = 600
	handoffMaxPriorRuns  = 8
	handoffTasksPerRun   = 3
	handoffResultRunes   = 360
	handoffMaxFiles      = 40
	handoffMaxCommands   = 10
	handoffMaxFailures   = 8
	handoffFailureRunes1 = 200
)

// HandoffIssue 是与当前 Run 关联的事项：标题与用户原话区间。
type HandoffIssue struct {
	Title      string
	SourceText string
}

// HandoffSource 是交接包的取材：关联事项与本 Run 之外的前情 Run（旧→新）。
type HandoffSource struct {
	Issues    []HandoffIssue
	PriorRuns []*Run
}

// BuildHandoffPack 拼装 task 的交接包。没有任何前情（首轮、无已完成工作、
// 无文件记录）时返回空串：只有目标不值得额外注入，任务正文已经足够。
func BuildHandoffPack(run *Run, task *Task, source HandoffSource) string {
	prior := source.PriorRuns
	if len(prior) > handoffMaxPriorRuns {
		prior = prior[len(prior)-handoffMaxPriorRuns:]
	}
	return buildContextPack(run, task, prior, teamHandoffHeader, handoffIntro, handoffGoal(run, source.Issues), false)
}

// BuildResumeBriefing 是续用旧执行会话时的增量简报：会话里已有 fromRun 及
// 之前的全部上下文，只列之后的新增情况（之后的前轮与本 Run 已完成的工作）。
// 与交接包不同，即使没有新增工作也返回简报：会话需要知道本轮的新目标。
func BuildResumeBriefing(run *Run, task *Task, source HandoffSource, fromRunID string, idle time.Duration) string {
	var since time.Time
	var newer []*Run
	for _, previous := range source.PriorRuns {
		if previous.ID == fromRunID {
			since = previous.CreatedAt
		}
	}
	for _, previous := range source.PriorRuns {
		if previous.ID != fromRunID && previous.CreatedAt.After(since) {
			newer = append(newer, previous)
		}
	}
	if len(newer) > handoffMaxPriorRuns {
		newer = newer[len(newer)-handoffMaxPriorRuns:]
	}
	intro := fmt.Sprintf("本会话上次参与 run=%s（%s前结束），之前的对话上下文仍然有效，下面只列之后的新增情况。其他成员可能已修改代码，动手前请重新读取相关文件。", fromRunID, continuityIdleText(idle))
	goal := ""
	if text := strings.TrimSpace(RunGoalScopeText(run)); text != "" {
		goal = "本 Run 用户目标：" + boundedContinuationText(text, 600)
	}
	return buildContextPack(run, task, newer, teamResumeHeader, intro, goal, true)
}

// buildContextPack 是交接包与续用简报的共用拼装：目标、关键文件、失败与否决、
// 本 Run 已完成、前轮记录与已执行命令，各段独立限长。always=false 时没有
// 任何前情返回空串。
func buildContextPack(run *Run, task *Task, prior []*Run, header, intro, goal string, always bool) string {
	if run == nil || task == nil {
		return ""
	}
	skip := map[string]bool{task.ID: true}
	for _, id := range task.DependsOn {
		skip[id] = true // 依赖结果已由 BuildTaskContext 注入
	}
	// 同批独立任务不属于前情；在取结果正文、文件、失败和命令之前统一过滤。
	currentRun := *run
	if peers := handoffBatchPeers(run, task); len(peers) > 0 {
		currentRun.Tasks = make([]Task, 0, len(run.Tasks))
		for _, item := range run.Tasks {
			if !peers[item.ID] {
				currentRun.Tasks = append(currentRun.Tasks, item)
			}
		}
	}
	current := handoffRunTasks(&currentRun, skip)
	allRuns := append(append([]*Run{}, prior...), &currentRun)
	files := handoffFiles(allRuns)
	if !always && len(current) == 0 && len(files) == 0 && !handoffHasPriorWork(prior) {
		return ""
	}

	var builder strings.Builder
	// 前导空行：前一段简报常以 Markdown 列表结尾，紧贴会被渲染成列表项的延续。
	builder.WriteString("\n" + header + "\n" + intro + "\n")
	writeSection := func(title, body string, limit int) {
		if body = strings.TrimSpace(body); body != "" {
			builder.WriteString("\n" + title + "\n" + truncateRunes(body, limit) + "\n")
		}
	}
	writeSection("目标：", goal, handoffGoalRunes)
	writeSection("关键文件（前情改动过，按次数排序）：", strings.Join(files, "\n"), handoffFilesRunes)
	writeSection("失败与否决：", strings.Join(handoffFailures(allRuns), "\n"), handoffFailureRunes)
	writeSection("本 Run 已完成：", handoffTaskLines(current, handoffCurrentRunes), handoffCurrentRunes)
	writeSection("前轮记录（旧→新）：", handoffPriorBlocks(prior), handoffPriorRunes)
	writeSection("已执行命令：", strings.Join(handoffCommands(allRuns), "\n"), handoffCommandRunes)
	return builder.String()
}

// handoffGoal 列出关联事项与本 Run 目标。本 Run 的输入同时是事项链接原话与
// Run 目标，原话与目标相同的链接不重复列出；同一事项的多条原话合并为一行。
func handoffGoal(run *Run, issues []HandoffIssue) string {
	goal := strings.TrimSpace(RunGoalScopeText(run))
	var lines []string
	lineOf := map[string]int{}
	for _, issue := range issues {
		title := truncateRunes(strings.TrimSpace(issue.Title), 120)
		text := strings.TrimSpace(issue.SourceText)
		if text == goal {
			text = ""
		}
		index, seen := lineOf[title]
		if !seen {
			lineOf[title] = len(lines)
			lines = append(lines, "事项「"+title+"」")
			index = len(lines) - 1
		}
		if text != "" {
			separator := "："
			if strings.Contains(lines[index], "：") {
				separator = "；"
			}
			lines[index] += separator + boundedContinuationText(text, 300)
		}
	}
	if goal != "" {
		lines = append(lines, "本 Run 用户目标："+boundedContinuationText(goal, 600))
	}
	return strings.Join(lines, "\n")
}

// handoffRunTasks 选出一个 Run 中可作为前情的已完成任务（按 Ordinal）：
// 执行结果与汇总；Lead 控制回复不算前情。
func handoffRunTasks(run *Run, skip map[string]bool) []*Task {
	var picked []*Task
	for i := range run.Tasks {
		task := &run.Tasks[i]
		// Lead 控制回复多为沟通与派发，不含可交接的工作事实，不计入。
		if skip[task.ID] || task.Status != TaskCompleted || task.IssueClassificationOnly || IsScoutTask(task) ||
			(task.ExecutionContext == ExecutionContextLeadControl && !task.Reduction) || handoffResult(task) == "" {
			continue
		}
		picked = append(picked, task)
	}
	sort.SliceStable(picked, func(a, b int) bool { return picked[a].Ordinal < picked[b].Ordinal })
	return picked
}

// handoffBatchPeers 返回与 task 出自同一 Lead 动作块（同源任务、同轮）、
// 又不在其依赖闭包内的其它任务。先完成的无关任务不是排队任务的前情。
func handoffBatchPeers(run *Run, task *Task) map[string]bool {
	type batch struct {
		source string
		round  int
	}
	derived := map[string]batch{}
	for i := range run.PendingActions {
		action := &run.PendingActions[i]
		if id := ActionDerivedTaskID(action); id != "" {
			derived[id] = batch{source: action.SourceTaskID, round: action.Round}
		}
	}
	own, ok := derived[task.ID]
	if !ok {
		return nil
	}
	peers := map[string]bool{}
	for id, other := range derived {
		if id != task.ID && other == own {
			peers[id] = true
		}
	}
	if len(peers) == 0 {
		return nil
	}
	dependencies := append([]string(nil), task.DependsOn...)
	seen := map[string]bool{}
	for len(dependencies) > 0 {
		id := dependencies[len(dependencies)-1]
		dependencies = dependencies[:len(dependencies)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		delete(peers, id)
		if dependency := findTaskIn(run, id); dependency != nil {
			dependencies = append(dependencies, dependency.DependsOn...)
		}
	}
	return peers
}

func handoffResult(task *Task) string {
	text := task.Result
	if task.ResultDetail != nil && task.ResultDetail.Result != "" {
		text = task.ResultDetail.Result
	}
	return stripTeamEnvelope(ResultDisplayText(text))
}

// handoffTaskLine 取结果的首尾：Agent 的结果正文常以过程叙述开头、以结论
// 收尾（回合内多段 assistant 文本拼接），只取开头会丢掉结论。
func handoffTaskLine(task *Task) string {
	text := strings.Join(strings.Fields(handoffResult(task)), " ")
	if runes := []rune(text); len(runes) > handoffResultRunes {
		head := handoffResultRunes / 3
		text = string(runes[:head]) + " … " + string(runes[len(runes)-(handoffResultRunes-head):])
	}
	return fmt.Sprintf("- task=%s 成员=%s：%s", task.ID, task.MemberID, text)
}

// handoffTaskLines 从最新往前收行直到预算用完，再按原顺序输出。
func handoffTaskLines(tasks []*Task, limit int) string {
	var kept []string
	used := 0
	for i := len(tasks) - 1; i >= 0; i-- {
		line := handoffTaskLine(tasks[i])
		if used+len([]rune(line))+1 > limit {
			break
		}
		used += len([]rune(line)) + 1
		kept = append([]string{line}, kept...)
	}
	return strings.Join(kept, "\n")
}

func handoffHasPriorWork(runs []*Run) bool {
	for _, run := range runs {
		if len(handoffRunTasks(run, nil)) > 0 {
			return true
		}
	}
	return false
}

// handoffPriorBlocks 每个前轮一块（状态、目标、最近几条结果），从最新往前收
// 到预算为止，旧轮次先舍弃。
func handoffPriorBlocks(runs []*Run) string {
	var kept []string
	used := 0
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		tasks := handoffRunTasks(run, nil)
		if len(tasks) > handoffTasksPerRun {
			tasks = tasks[len(tasks)-handoffTasksPerRun:]
		}
		block := fmt.Sprintf("run=%s status=%s 目标：%s", run.ID, run.Status,
			truncateRunes(strings.Join(strings.Fields(run.Goal), " "), 160))
		for _, task := range tasks {
			block += "\n  " + handoffTaskLine(task)
		}
		if used+len([]rune(block))+1 > handoffPriorRunes {
			break
		}
		used += len([]rune(block)) + 1
		kept = append([]string{block}, kept...)
	}
	return strings.Join(kept, "\n")
}

// handoffFiles 聚合各 Run 已完成任务的 TouchedPaths：按出现次数降序，次数相同
// 按最近出现排在前。
func handoffFiles(runs []*Run) []string {
	count := map[string]int{}
	last := map[string]int{}
	sequence := 0
	for _, run := range runs {
		for i := range run.Tasks {
			task := &run.Tasks[i]
			if task.Status != TaskCompleted || task.ResultDetail == nil {
				continue
			}
			for _, path := range task.ResultDetail.TouchedPaths {
				if path = strings.TrimSpace(path); path != "" && !looksLikeShellCommand(path) {
					sequence++
					count[path]++
					last[path] = sequence
				}
			}
		}
	}
	paths := make([]string, 0, len(count))
	for path := range count {
		paths = append(paths, path)
	}
	sort.Slice(paths, func(a, b int) bool {
		if count[paths[a]] != count[paths[b]] {
			return count[paths[a]] > count[paths[b]]
		}
		return last[paths[a]] > last[paths[b]]
	})
	if len(paths) > handoffMaxFiles {
		paths = paths[:handoffMaxFiles]
	}
	for i, path := range paths {
		if count[path] > 1 {
			paths[i] = fmt.Sprintf("- %s（×%d）", path, count[path])
		} else {
			paths[i] = "- " + path
		}
	}
	return paths
}

// looksLikeShellCommand 识别旧账本里被误记为改动路径的命令原文（标题探针
// 曾把含 apply/write 字样的命令当作编辑工具，见 reducer.toolCategory）。
func looksLikeShellCommand(path string) bool {
	return strings.HasPrefix(path, "cd ") || strings.ContainsAny(path, "\n|;<>&$`") ||
		strings.Contains(path, " -")
}

// handoffCommands 取最近执行过的命令（去重，最新在前）。
func handoffCommands(runs []*Run) []string {
	var commands []string
	seen := map[string]bool{}
	for r := len(runs) - 1; r >= 0; r-- {
		tasks := runs[r].Tasks
		for i := len(tasks) - 1; i >= 0; i-- {
			detail := tasks[i].ResultDetail
			if detail == nil || detail.CommandSummary == "" {
				continue
			}
			summary := strings.TrimSuffix(detail.CommandSummary, activityTruncMark)
			for _, command := range strings.Split(summary, "；") {
				command = strings.TrimSpace(command)
				if command == "" || seen[command] {
					continue
				}
				seen[command] = true
				commands = append(commands, "- "+truncateRunes(command, 160))
				if len(commands) == handoffMaxCommands {
					return commands
				}
			}
		}
	}
	return commands
}

// handoffFailures 列出前情里的负面事实：未成功结束的 Run、失败或停止的任务、
// 未通过的审查与被拒绝的动作。最新在前，避免新会话重走已被否决的路。
func handoffFailures(runs []*Run) []string {
	var lines []string
	add := func(line string) bool {
		lines = append(lines, "- "+truncateRunes(strings.Join(strings.Fields(line), " "), handoffFailureRunes1))
		return len(lines) == handoffMaxFailures
	}
	for r := len(runs) - 1; r >= 0; r-- {
		run := runs[r]
		for i := len(run.Tasks) - 1; i >= 0; i-- {
			task := &run.Tasks[i]
			switch {
			case task.Status == TaskFailed || task.Status == TaskStopped:
				reason := handoffFirstNonEmpty(task.Error, task.StopReason, task.Outcome)
				if reason != "" && add(fmt.Sprintf("task=%s 成员=%s %s：%s", task.ID, task.MemberID, task.Status, reason)) {
					return lines
				}
			case task.ResultDetail != nil && task.ResultDetail.ReviewVerdict == ReviewVerdictFailed:
				if add(fmt.Sprintf("审查未通过 task=%s：%s", task.ID, handoffResult(task))) {
					return lines
				}
			}
		}
		for i := len(run.PendingActions) - 1; i >= 0; i-- {
			action := &run.PendingActions[i]
			if action.Status == ActionStatusRejected && action.Reason != "" &&
				add(fmt.Sprintf("被拒动作（%s → %s）：%s", action.Type, action.Member, action.Reason)) {
				return lines
			}
		}
		if run.StopReason != "" && run.Status != RunCompleted &&
			add(fmt.Sprintf("run=%s %s：%s", run.ID, run.Status, run.StopReason)) {
			return lines
		}
	}
	return lines
}

func handoffFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// truncateUTF8Bytes 按字节上限截断，保证不切断多字节字符。
func truncateUTF8Bytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := 0
	for index := range text {
		if index > limit {
			break
		}
		cut = index
	}
	return text[:cut]
}
