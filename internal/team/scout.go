package team

// scout.go 是侦察 Agent 的上下文预取（docs/team-context-economy-study.md §11）：
// 新建执行会话去做写任务时，主对话要花大量调用自己找相关代码。团队配置了
// role=scout 的成员（通常绑定便宜/快速模型）时，网关先插入一个只读侦察任务，
// 用新开的侦察会话摸清相关文件与行范围，主任务等侦察结束（成败均可）后派发，
// 网关校验侦察结果（路径存在、行号不越界）再随首派冻结进 SentText。
//
// 侦察是网关自动决策，Lead 与用户都不参与：成员表不向 Lead 列出侦察成员，
// 也不允许 Lead 委派它。侦察只报事实不给方案；近期命中率持续偏低时自动停用。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// RoleScout 是只读侦察成员角色。
const RoleScout = "scout"

const (
	scoutTaskPrefix     = "scout-"
	scoutPackOpen       = "<team-context-pack>"
	scoutPackClose      = "</team-context-pack>"
	scoutTargetRunes    = 6000
	scoutMaxFiles       = 12
	scoutMaxItems       = 8
	scoutItemRunes      = 200
	scoutMaxFileBytes   = 4 << 20
	scoutHitThreshold   = 0.3
	scoutHitWindow      = 3
	teamContextPackHead = "[Team context pack]"
)

// IsScoutTask 报告任务是否为网关插入的侦察任务。
func IsScoutTask(task *Task) bool { return task != nil && task.ScoutFor != "" }

// scoutMember 返回团队启用的侦察成员（Lead 除外）。
func (t *Team) scoutMember() *TeamMember {
	if t == nil {
		return nil
	}
	for i := range t.Members {
		member := &t.Members[i]
		if member.Enabled && member.Role == RoleScout && member.ID != t.LeadID {
			return member
		}
	}
	return nil
}

// scoutCandidate 判定主任务是否应先侦察：写任务首次派发到新建的执行会话，
// 且团队有侦察成员、近期命中率没有持续偏低。续用旧会话（已有上下文）、
// 审查、顾问、分类、汇总与 Swarm 任务不侦察。
func (s *Service) scoutCandidate(team *Team, run *Run, task *Task, continuity sessionContinuity) *TeamMember {
	scout := team.scoutMember()
	if scout == nil || task == nil || IsScoutTask(task) || task.ScoutTaskID != "" || continuity.resumed() ||
		!TakesWriteLock(task) || task.DispatchSessionID != "" || task.IssueClassificationOnly || task.Reduction ||
		task.WorkspaceMode == WorkspaceIsolatedWorktree || IsAutoWorkspaceTask(task) || run.Swarm != nil ||
		task.MemberID == scout.ID || IsReviewTask(team, task) || IsAdvisorTask(team, task) {
		return nil
	}
	if s.scoutDisabledReason(team.ID) != "" {
		return nil
	}
	return scout
}

// insertScoutTask 在主任务前插入侦察任务并设软依赖；主任务本轮不派发。
// 返回 false 表示主任务已被并发处理或已有侦察（调用方照常派发）。
func (s *Service) insertScoutTask(state *runState, run *Run, main *Task, scout *TeamMember) bool {
	scoutID := scoutTaskPrefix + main.ID
	inserted := false
	err := s.commitRun(run.ID, func(fresh *Run) ([]*Event, bool) {
		inserted = false
		current := findTaskIn(fresh, main.ID)
		if current == nil || (current.Status != TaskPlanned && current.Status != TaskReady) ||
			current.ScoutTaskID != "" || findTaskIn(fresh, scoutID) != nil || runHaltsDispatch(fresh.Status) {
			return nil, false
		}
		prompt := scoutPrompt(current)
		task := Task{
			ID: scoutID, MemberID: scout.ID, Prompt: prompt, InstructionsHead: InstructionsHead(prompt),
			Ordinal: len(fresh.Tasks), Status: TaskPlanned, WriteLock: TaskWriteLockNone,
			ScoutFor: current.ID, ExecutionThreadID: "th_scout_" + current.ID,
		}
		fresh.Tasks = append(fresh.Tasks, task)
		current = findTaskIn(fresh, main.ID)
		current.ScoutTaskID = scoutID
		inserted = true
		return []*Event{newEvent(fresh.ID, EventTaskPlanned, "runner", map[string]any{
			"taskId": scoutID, "memberId": scout.ID, "prompt": prompt,
			"instructionsHead": task.InstructionsHead, "writeLock": TaskWriteLockNone, "scoutTask": goValue(task),
		})}, true
	})
	if err != nil || !inserted {
		return false
	}
	state.mu.Lock()
	s.wakeLocked(state)
	state.mu.Unlock()
	return true
}

func scoutPrompt(main *Task) string {
	target := truncateRunes(TaskScopeBriefing(main)+main.Prompt, scoutTargetRunes)
	return "[Team scout]\n你是团队的侦察成员。另一位成员接下来要完成下方的目标任务，你先替它摸清相关代码的位置，让它少花调用去查找。\n" +
		"规则：只读，不修改任何文件，不执行会改变状态的命令；只报告事实（文件与行范围、符号、项目约定、相关测试），不要给出改法或方案；找不到的写进 notFound，不要猜测。\n" +
		"输出：正文只写一两句概况，然后附且只附一个机器块（路径相对于当前工作目录，files 最多 " + strconv.Itoa(scoutMaxFiles) + " 条，按相关度排序）：\n" +
		scoutPackOpen + "\n" +
		`{"files":[{"path":"相对路径","lines":"起-止","why":"一句话"}],"symbols":[{"name":"符号","path":"相对路径"}],"conventions":["约定"],"tests":["测试命令"],"notFound":["没找到的东西"],"confidence":"high|medium|low"}` + "\n" +
		scoutPackClose + "\n[Target task]\n" + target
}

// scoutPack 是侦察输出契约（只接受这些字段，其余忽略）。
type scoutPack struct {
	Files []struct {
		Path  string `json:"path"`
		Lines string `json:"lines"`
		Why   string `json:"why"`
	} `json:"files"`
	Symbols []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"symbols"`
	Conventions []string `json:"conventions"`
	Tests       []string `json:"tests"`
	NotFound    []string `json:"notFound"`
	Confidence  string   `json:"confidence"`
}

// parseScoutPack 取结果里最后一个 team-context-pack 块并解码。
func parseScoutPack(text string) (*scoutPack, bool) {
	end := strings.LastIndex(text, scoutPackClose)
	if end < 0 {
		return nil, false
	}
	start := strings.LastIndex(text[:end], scoutPackOpen)
	if start < 0 {
		return nil, false
	}
	var pack scoutPack
	if json.Unmarshal([]byte(strings.TrimSpace(text[start+len(scoutPackOpen):end])), &pack) != nil {
		return nil, false
	}
	return &pack, true
}

// scoutBriefing 是校验后的侦察结果：渲染文本、保留的文件与丢弃条目数。
type scoutBriefing struct {
	text    string
	files   []string
	dropped int
}

// renderScoutPack 校验侦察结果并渲染（锁外 I/O：stat 与数行）。路径必须是
// cwd 内存在的普通文件，行范围越界时只保留路径；不合格条目丢弃并计数。
func renderScoutPack(scout *Task, cwd string) scoutBriefing {
	if scout == nil || scout.Status != TaskCompleted || cwd == "" {
		return scoutBriefing{}
	}
	pack, ok := parseScoutPack(handoffResult(scout))
	if !ok {
		return scoutBriefing{}
	}
	var out scoutBriefing
	var files, symbols []string
	for _, file := range pack.Files {
		if len(files) == scoutMaxFiles {
			break
		}
		rel, lines, valid := validateScoutPath(cwd, file.Path, file.Lines)
		if !valid {
			out.dropped++
			continue
		}
		line := "- " + rel
		if lines != "" {
			line += ":" + lines
		}
		if why := strings.Join(strings.Fields(file.Why), " "); why != "" {
			line += " — " + truncateRunes(why, scoutItemRunes)
		}
		files = append(files, line)
		// 同一文件的多段行范围在简报里分条列出；文件清单（统计用）按路径去重。
		if !slices.Contains(out.files, rel) {
			out.files = append(out.files, rel)
		}
	}
	for _, symbol := range pack.Symbols {
		name := strings.TrimSpace(symbol.Name)
		if name == "" || len(symbols) == scoutMaxItems {
			continue
		}
		line := "- " + truncateRunes(name, scoutItemRunes)
		if symbol.Path != "" {
			rel, _, valid := validateScoutPath(cwd, symbol.Path, "")
			if !valid {
				out.dropped++
				continue
			}
			line += "（" + rel + "）"
		}
		symbols = append(symbols, line)
	}
	if len(files) == 0 && len(symbols) == 0 && len(pack.NotFound) == 0 {
		return out
	}
	var builder strings.Builder
	builder.WriteString("\n" + teamContextPackHead + "\n")
	builder.WriteString(fmt.Sprintf("以下是侦察成员 %s 整理的导航线索，不是结论；修改前请读取所列片段并以实际文件为准。\n", scout.MemberID))
	section := func(title string, lines []string) {
		if len(lines) > 0 {
			builder.WriteString("\n" + title + "\n" + strings.Join(lines, "\n") + "\n")
		}
	}
	section("相关文件：", files)
	section("符号：", symbols)
	section("项目约定：", scoutList(pack.Conventions))
	section("相关测试：", scoutList(pack.Tests))
	section("未找到：", scoutList(pack.NotFound))
	confidence := strings.TrimSpace(pack.Confidence)
	if confidence == "" {
		confidence = "未标注"
	}
	builder.WriteString(fmt.Sprintf("\n置信度：%s（网关已核对路径存在", truncateRunes(confidence, 20)))
	if out.dropped > 0 {
		builder.WriteString(fmt.Sprintf("，丢弃 %d 条无效条目", out.dropped))
	}
	builder.WriteString("）\n")
	out.text = builder.String()
	return out
}

func scoutList(items []string) []string {
	var lines []string
	for _, item := range items {
		if item = strings.Join(strings.Fields(item), " "); item != "" && len(lines) < scoutMaxItems {
			lines = append(lines, "- "+truncateRunes(item, scoutItemRunes))
		}
	}
	return lines
}

// validateScoutPath 校验侦察给出的路径：相对于 cwd、不越出 cwd、是存在的普通
// 文件；lines 形如 "起-止" 或单行，越界或格式不对时返回空行范围。
func validateScoutPath(cwd, path, lines string) (string, string, bool) {
	path = strings.TrimSpace(path)
	if path == "" || looksLikeShellCommand(path) {
		return "", "", false
	}
	rel := relativeToCwd(path, cwd)
	if filepath.IsAbs(rel) {
		return "", "", false
	}
	rel = filepath.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	info, err := os.Stat(filepath.Join(cwd, rel))
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false
	}
	start, end, ok := parseLineRange(lines)
	if !ok || info.Size() > scoutMaxFileBytes {
		return filepath.ToSlash(rel), "", true
	}
	if count := countLines(filepath.Join(cwd, rel)); end > count {
		return filepath.ToSlash(rel), "", true
	}
	if start == end {
		return filepath.ToSlash(rel), strconv.Itoa(start), true
	}
	return filepath.ToSlash(rel), fmt.Sprintf("%d-%d", start, end), true
}

func parseLineRange(text string) (int, int, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, 0, false
	}
	parts := strings.SplitN(text, "-", 2)
	start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || start < 1 {
		return 0, 0, false
	}
	end := start
	if len(parts) == 2 {
		if end, err = strconv.Atoi(strings.TrimSpace(parts[1])); err != nil || end < start {
			return 0, 0, false
		}
	}
	return start, end, true
}

func countLines(path string) int {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), scoutMaxFileBytes)
	count := 0
	for scanner.Scan() {
		count++
	}
	return count
}

// scoutDisabledReason 在团队最近 scoutHitWindow 个有改动记录的侦察主任务
// 命中率都低于阈值时返回停用原因（命中率=主任务改动文件中出现在侦察
// files 里的比例）。不需要用户调参；之后的任务不再侦察。
func (s *Service) scoutDisabledReason(teamID string) string {
	runs := s.store.RunsByTeam(teamID)
	var ratios []float64
	for r := len(runs) - 1; r >= 0 && len(ratios) < scoutHitWindow; r-- {
		run := runs[r]
		for i := len(run.Tasks) - 1; i >= 0 && len(ratios) < scoutHitWindow; i-- {
			if ratio, ok := scoutHitRatio(run, &run.Tasks[i]); ok {
				ratios = append(ratios, ratio)
			}
		}
	}
	if len(ratios) < scoutHitWindow {
		return ""
	}
	for _, ratio := range ratios {
		if ratio >= scoutHitThreshold {
			return ""
		}
	}
	return fmt.Sprintf("最近 %d 次侦察命中率都低于 %d%%", scoutHitWindow, int(scoutHitThreshold*100))
}

// scoutHitRatio 计算一个已完成主任务的侦察命中率；没有侦察或没有改动记录时
// ok=false。
func scoutHitRatio(run *Run, main *Task) (float64, bool) {
	if main.ScoutTaskID == "" || main.Status != TaskCompleted || main.ResultDetail == nil || len(main.ResultDetail.TouchedPaths) == 0 {
		return 0, false
	}
	scout := findTaskIn(run, main.ScoutTaskID)
	if scout == nil || scout.Status != TaskCompleted {
		return 0, false
	}
	pack, ok := parseScoutPack(handoffResult(scout))
	if !ok {
		return 0, true
	}
	return scoutHits(scoutPackPaths(pack), main.ResultDetail.TouchedPaths), true
}

func scoutPackPaths(pack *scoutPack) []string {
	paths := make([]string, 0, len(pack.Files))
	for _, file := range pack.Files {
		paths = append(paths, filepath.ToSlash(filepath.Clean(strings.TrimSpace(file.Path))))
	}
	return paths
}

// scoutHits 返回改动文件中出现在侦察文件里的比例（侦察路径可能是绝对路径，
// 按后缀匹配）。
func scoutHits(scoutFiles, touched []string) float64 {
	if len(touched) == 0 {
		return 0
	}
	hits := 0
	for _, path := range touched {
		for _, candidate := range scoutFiles {
			if candidate == path || strings.HasSuffix(candidate, "/"+path) {
				hits++
				break
			}
		}
	}
	return float64(hits) / float64(len(touched))
}

// scoutCwd 是侦察任务的工作目录：与主任务相同——隔离工作区任务用其
// worktree，其余用团队项目目录。
func (s *Service) scoutCwd(team *Team, run *Run, scout *Task) string {
	main := findTaskIn(run, scout.ScoutFor)
	if main == nil || team == nil {
		return ""
	}
	if main.WorkspaceMode == WorkspaceIsolatedWorktree && s.Workspaces != nil {
		if path, err := s.Workspaces.Resolve(main.WorkspaceID); err == nil {
			return path
		}
		return ""
	}
	return team.ProjectCwd
}
