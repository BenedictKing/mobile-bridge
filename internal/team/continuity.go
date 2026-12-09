package team

// continuity.go 是独立执行会话的连续性决策（docs/team-context-economy-study.md
// §6）：新 Run 的执行任务首次派发前，按事项 → 修订链找上一轮同成员做同类
// 工作的执行会话，再按旧会话的状态选择策略：
//
//   - 仍在进行（有在途回合，或被其他未结束 Run 的线程占用）→ 新建 + 交接包；
//   - 刚结束不久（提示缓存大致仍热）且上下文占用不高 → 直接续用，只补增量简报；
//   - 闲置已久但历史很短 → 续用（重读代价小，保留完整上下文）；
//   - 闲置已久且历史长、或占用过高 → 网关迁移：新建会话，注入交接包与旧会话的
//     压缩转录（复用迁移的 main 范围提取，零模型调用）。
//
// 续用只发生在团队自建的执行会话之间，不动成员私人会话；同一 provider 会话
// 同时只归一个未结束 Run 的一条线程（claimSession 原子校验 + 账本线程绑定）。

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// 会话连续性模式，随 task_dispatching 落账（sessionContinuity）。
const (
	ContinuityNew     = "new"
	ContinuityResume  = "resume"
	ContinuityMigrate = "migrate"
)

// SessionContinuityOff 关闭续用与迁移：执行任务一律新建会话（交接包照常）。
const SessionContinuityOff = "off"

const (
	// continuityWarmWindow 是提示缓存大致仍热的闲置上限；超过后续用要按原价
	// 重读整段历史。各家缓存时长不同（数分钟到一小时），取保守的中间值。
	continuityWarmWindow = 30 * time.Minute
	// continuityMaxUsageRatio 以上的会话不续用：剩余窗口小，很快会触发压缩。
	continuityMaxUsageRatio = 0.6
	// continuityColdResumeTokens 以内的历史即使缓存已冷也值得续用。
	continuityColdResumeTokens = 50000
	// continuityTranscriptRunes 是迁移注入的旧会话转录上限（保留尾部）。
	continuityTranscriptRunes = 12000
)

const teamResumeHeader = "[Team resume]"
const teamMigratedHeader = "[Team migrated context]"

// sessionContinuity 是一次首派的连续性决策。Mode 为空等同 new（未评估）。
type sessionContinuity struct {
	Mode       string
	SessionID  string // resume：续用的会话；migrate：迁移来源会话
	FromRunID  string
	Idle       time.Duration
	Reason     string
	Transcript string // migrate：已截断的旧会话转录
}

func (c sessionContinuity) resumed() bool { return c.Mode == ContinuityResume }

// continuityCandidate 是上一轮可接续的执行线程。
type continuityCandidate struct {
	run    *Run
	thread ExecutionThread
	rank   int
}

// continuityEligibleTask 判定任务能否参与续用（当前任务与候选来源任务同一
// 口径）：审查保持独立判断，自动 worktree 随工作区清理，Swarm 写任务与隔离
// 工作区各有专属会话，分类、汇总与 Lead 控制回合不是执行工作。其余任务都在
// 工作线会话里执行，均可续用上一轮同能力档的会话。
func continuityEligibleTask(team *Team, run *Run, task *Task) bool {
	if task == nil || task.IssueClassificationOnly || task.Reduction || IsAutoWorkspaceTask(task) ||
		task.WorkspaceMode == WorkspaceIsolatedWorktree || len(task.ReviewOf) > 0 ||
		task.ReviewRole == reviewRoleReview || task.ExecutionContext == ExecutionContextLeadControl {
		return false
	}
	if run != nil && run.Swarm != nil {
		return false
	}
	if team != nil && (IsReviewTask(team, task) || IsAdvisorTask(team, task)) {
		return false
	}
	return true
}

// continuityCandidates 在前情 Run 中找同能力档、且 Agent、模型与强度均匹配的
// 工作线，按亲和度（同 workflow > 同执行上下文 > 其它）再按新近排序。
func continuityCandidates(team *Team, prior []*Run, task *Task, member *TeamMember) []continuityCandidate {
	settings := member.executionSettings()
	var candidates []continuityCandidate
	for _, previous := range prior {
		for _, thread := range previous.Threads {
			if thread.MemberID != task.MemberID || thread.ProviderSessionID == "" ||
				thread.AgentKind != member.AgentKind || thread.ProfileSettings == nil || *thread.ProfileSettings != *settings {
				continue
			}
			source := findTaskIn(previous, thread.SourceTaskID)
			if !continuityEligibleTask(team, previous, source) || source.MemberID != thread.MemberID {
				continue
			}
			rank := 0
			if task.WorkflowID != "" && source.WorkflowID == task.WorkflowID {
				rank = 2
			} else if source.ExecutionContext == task.ExecutionContext {
				rank = 1
			}
			candidates = append(candidates, continuityCandidate{run: previous, thread: thread, rank: rank})
		}
	}
	sort.SliceStable(candidates, func(a, b int) bool {
		if candidates[a].rank != candidates[b].rank {
			return candidates[a].rank > candidates[b].rank
		}
		return candidates[a].run.CreatedAt.After(candidates[b].run.CreatedAt)
	})
	return candidates
}

// planSessionContinuity 为 task 的首次派发选择连续性策略（锁外 I/O：会话
// 解析、快照、转录提取）。返回 resume 时会话已被认领给 (run, threadID)。
func (s *Service) planSessionContinuity(team *Team, run *Run, task *Task, member *TeamMember, cwd string, now time.Time) sessionContinuity {
	fresh := sessionContinuity{Mode: ContinuityNew}
	if team == nil || member == nil || team.Policy.SessionContinuity == SessionContinuityOff ||
		!continuityEligibleTask(team, run, task) {
		return fresh
	}
	threadID := executionThreadIDForTask(task)
	for _, candidate := range continuityCandidates(team, s.handoffSource(run).PriorRuns, task, member) {
		sessionID := candidate.thread.ProviderSessionID
		if s.sessionHeldElsewhere(team.ID, sessionID, run.ID, threadID) {
			continue // 正被其他未结束的 Run 使用：换下一个候选
		}
		fresh.FromRunID, fresh.SessionID = candidate.run.ID, sessionID
		return s.decideContinuity(fresh, candidate, run, threadID, cwd, now)
	}
	return fresh
}

func (s *Service) decideContinuity(decision sessionContinuity, candidate continuityCandidate, run *Run, threadID, cwd string, now time.Time) sessionContinuity {
	sessionID := decision.SessionID
	newSession := func(reason string) sessionContinuity {
		return sessionContinuity{Mode: ContinuityNew, FromRunID: decision.FromRunID, Idle: decision.Idle, Reason: reason}
	}
	if !terminalRun(candidate.run.Status) {
		return newSession("上一轮执行会话所在的 Run 仍在进行")
	}
	if sessionCwd := s.resolver.Cwd(sessionID); sessionCwd != "" && filepath.Clean(sessionCwd) != filepath.Clean(cwd) {
		return newSession("上一轮执行会话的工作目录已变化")
	}
	_, session, err := s.resolver.Resolve(sessionID)
	if err != nil || session == nil {
		return newSession("上一轮执行会话无法打开")
	}
	// Resolve 可能刚把会话打开（重启后未加载）：打开前 Cwd 查不到而跳过的比对
	// 在这里复查——工作目录不同的旧会话里 Agent 会在别的目录干活，写锁却按
	// 任务目录记。打开后仍查不到目录时无从比对，维持原判。
	if sessionCwd := s.resolver.Cwd(sessionID); sessionCwd != "" && filepath.Clean(sessionCwd) != filepath.Clean(cwd) {
		return newSession("上一轮执行会话的工作目录已变化")
	}
	snapshot := session.Snapshot()
	lastTurn, running := snapshotLastTurn(snapshot)
	if running {
		return newSession("上一轮执行会话仍有进行中的回合")
	}
	lastActive := continuityLastActive(candidate.run, candidate.thread)
	if lastTurn.After(lastActive) {
		lastActive = lastTurn // 用户在 Run 结束后手动继续过该会话
	}
	if !lastActive.IsZero() && now.After(lastActive) {
		decision.Idle = now.Sub(lastActive)
	}
	used, size := snapshotUsage(snapshot)
	idleText := continuityIdleText(decision.Idle)
	switch {
	case size > 0 && float64(used)/float64(size) >= continuityMaxUsageRatio:
		decision.Mode, decision.Reason = ContinuityMigrate, fmt.Sprintf("上一轮会话上下文占用 %d%%", used*100/size)
	case decision.Idle <= continuityWarmWindow:
		decision.Mode, decision.Reason = ContinuityResume, "上一轮会话"+idleText+"前结束，提示缓存大致仍热"
	case used > 0 && used <= continuityColdResumeTokens:
		decision.Mode, decision.Reason = ContinuityResume, fmt.Sprintf("上一轮会话闲置%s，但历史仅约 %d tokens", idleText, used)
	default:
		decision.Mode, decision.Reason = ContinuityMigrate, "上一轮会话闲置"+idleText+"，提示缓存已冷"
	}
	if decision.Mode == ContinuityResume {
		if !s.claimSession(run.TeamID, sessionID, run.ID, threadID) {
			return newSession("上一轮执行会话刚被其他任务认领")
		}
		return decision
	}
	if s.Transcripts == nil {
		return newSession(decision.Reason + "；网关未装配转录提取，改为新建会话")
	}
	transcript, _, err := s.Transcripts.BoundedTranscript(sessionID, "main")
	if err != nil || strings.TrimSpace(transcript) == "" {
		return newSession(decision.Reason + "；旧会话转录不可用，改为新建会话")
	}
	decision.Transcript = tailRunes(strings.TrimSpace(transcript), continuityTranscriptRunes)
	return decision
}

// continuityLastActive 估计上一轮会话的最后活动时间：终态 Run 的最后更新
// 时间约等于其结束时间（任务不单独记录结束时刻）。
func continuityLastActive(run *Run, _ ExecutionThread) time.Time {
	return run.UpdatedAt
}

// sessionHeldElsewhere 报告会话是否被其他未结束 Run 的线程绑定或认领
// （本 Run 的同一线程不算）。
func (s *Service) sessionHeldElsewhere(teamID, sessionID, runID, threadID string) bool {
	for _, holder := range s.sessionHolders(teamID, sessionID) {
		if holder != [2]string{runID, threadID} {
			return true
		}
	}
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	return s.claimHeldLocked(sessionID, runID, threadID)
}

// sessionHolders 列出绑定该会话的未结束 Run 线程（runID, threadID）。
func (s *Service) sessionHolders(teamID, sessionID string) [][2]string {
	var holders [][2]string
	for _, run := range s.store.RunsByTeam(teamID) {
		if terminalRun(run.Status) {
			continue
		}
		for _, thread := range run.Threads {
			if thread.ProviderSessionID == sessionID {
				holders = append(holders, [2]string{run.ID, thread.ID})
			}
		}
	}
	return holders
}

// claimSession 原子地校验并认领会话；认领随 Run 结束自然失效（惰性判定）。
func (s *Service) claimSession(teamID, sessionID, runID, threadID string) bool {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.claimHeldLocked(sessionID, runID, threadID) {
		return false
	}
	for _, holder := range s.sessionHolders(teamID, sessionID) {
		if holder != [2]string{runID, threadID} {
			return false
		}
	}
	if s.sessionClaims == nil {
		s.sessionClaims = map[string][2]string{}
	}
	s.sessionClaims[sessionID] = [2]string{runID, threadID}
	return true
}

func (s *Service) claimHeldLocked(sessionID, runID, threadID string) bool {
	claim, ok := s.sessionClaims[sessionID]
	if !ok || claim == [2]string{runID, threadID} {
		return false
	}
	if holder := s.store.Run(claim[0]); holder == nil || terminalRun(holder.Status) {
		delete(s.sessionClaims, sessionID)
		return false
	}
	return true
}

// releaseSessionClaim 归还本 Run 这条线程对会话的认领：认领后最终没有把任务
// 发到该会话（续用的旧会话打不开而被换新）时调用，否则其它 Run 要等本 Run
// 结束才能续用它。只归还属于自己的认领，空会话 ID 不做任何事。
func (s *Service) releaseSessionClaim(sessionID, runID, threadID string) {
	if sessionID == "" {
		return
	}
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if claim, ok := s.sessionClaims[sessionID]; ok && claim == [2]string{runID, threadID} {
		delete(s.sessionClaims, sessionID)
	}
}

// snapshotLastTurn 返回快照最后一个回合的开始时间与是否仍在进行。
func snapshotLastTurn(snapshot *jsoncompat.Object) (time.Time, bool) {
	if snapshot == nil {
		return time.Time{}, false
	}
	turns, _ := snapshot.MustGet("turns").(*jsoncompat.Array)
	if turns == nil || len(turns.Items) == 0 {
		return time.Time{}, false
	}
	last, _ := turns.Items[len(turns.Items)-1].(*jsoncompat.Object)
	if last == nil {
		return time.Time{}, false
	}
	started := time.Time{}
	if ms, ok := jsonNumber(last.MustGet("startedAt")); ok && ms > 0 {
		started = time.UnixMilli(int64(ms))
	}
	return started, turnStatus(last) == "inProgress"
}

// snapshotUsage 返回 Agent 上报的上下文占用（tokens）；未上报时为 0。
func snapshotUsage(snapshot *jsoncompat.Object) (used, size int) {
	if snapshot == nil {
		return 0, 0
	}
	usage, _ := snapshot.MustGet("usage").(*jsoncompat.Object)
	if usage == nil {
		return 0, 0
	}
	u, _ := jsonNumber(usage.MustGet("used"))
	z, _ := jsonNumber(usage.MustGet("size"))
	return int(u), int(z)
}

func jsonNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case float64:
		return number, true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case string:
		parsed, err := strconv.ParseFloat(number, 64)
		return parsed, err == nil
	}
	return 0, false
}

func continuityIdleText(idle time.Duration) string {
	switch {
	case idle < time.Minute:
		return "不到 1 分钟"
	case idle < time.Hour:
		return fmt.Sprintf("约 %d 分钟", int(idle.Minutes()))
	case idle < 48*time.Hour:
		return fmt.Sprintf("约 %d 小时", int(idle.Hours()))
	}
	return fmt.Sprintf("约 %d 天", int(idle.Hours()/24))
}

// tailRunes 保留文本最后 limit 个 rune（迁移转录偏向最近的对话）。
func tailRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return "（更早的记录已省略）\n" + string(runes[len(runes)-limit:])
}

// buildMigratedContext 渲染迁移的旧会话转录块，随交接包一起冻结进 SentText。
func buildMigratedContext(continuity sessionContinuity) string {
	if continuity.Mode != ContinuityMigrate || continuity.Transcript == "" {
		return ""
	}
	return "\n" + teamMigratedHeader + "\n" +
		fmt.Sprintf("以下是你在上一轮执行会话（run=%s，%s前结束）的压缩对话记录，由网关迁移而来，用来替代重读整段旧历史。记录可能截断，代码也可能已被修改，动手前请读取相关文件确认。\n", continuity.FromRunID, continuityIdleText(continuity.Idle)) +
		continuity.Transcript + "\n"
}
