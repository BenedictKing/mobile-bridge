package team

// forward.go 是成员间显式转发的 I/O 编排（§7 阶段二工作项 4）：把一个成员
// 的有界结果——Run 内 completed 任务的 TaskResult（含 §6.5 两份摘要与截断
// 标记），或按 scope 裁剪的会话转录——经 §7.1 信封注入另一成员的会话队列。
// 转发是会话级旁路消息：不创建 Task、不进调度依赖图，但同样占四层并发名额
// 与共享目录写锁；目标成员会话原 timeline 可见全文。顺序硬性规定（§3.1
// 原则 4）：准入预留 → 先 journal 记账（task_forwarded 事件带幂等键）再
// Enqueue（mode=queue，同 id 同内容幂等）；同 requestID 重放零副作用。

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

// EventTaskForwarded 是成员间转发的 journal 事件类型（§10.3 事件表的阶段二
// 增量；无 taskId——转发不是任务）。
const EventTaskForwarded = "task_forwarded"

// forwardNoteDefault 是转发请求未携带 Note 时的缺省指派语。转发本身没有任务
// 的 writeLock 声明，保守按只读处理；虽然准入期间持项目写锁，指令也必须明确
// 不再默认要求成员继续写文件。
const forwardNoteDefault = "请阅读上述内容并只返回所需信息；本轮仅做只读分析，不得修改文件或执行写入操作"

// forwardTimeLayout 是信封时间行的格式（RFC3339，§7.1「必须标明来源、时间
// 和截断信息」）。
const forwardTimeLayout = time.RFC3339

// ErrForwardRunFinished 表示目标 Run 已终态，拒绝转发（§12 阶段二验收：
// Run 结束后不再产生新的成员消息）。HTTP 侧映射 409。
var ErrForwardRunFinished = errors.New("运行已结束，不能转发")

// ErrForwardRule 表示转交会形成成员回环或超过同一链路的转交上限。
// 自动 request_context 命中后必须拒绝动作并停靠找人，不能按瞬态错误重试。
var ErrForwardRule = errors.New("转发违反团队协作约定")

// ErrForwardDeferred 表示本轮资源名额或写锁不可用，转发保持 proposed，由
// 调度循环按等待片重试。调用方不能把它当作永久性拒绝，更不能绕过准入直接入队。
var ErrForwardDeferred = errors.New("转发暂缓：资源名额或写锁不可用")

// maxForwardChainHops 是同一条成员转交链允许的最大转发次数。
const maxForwardChainHops = 3

// ForwardRequest 描述一次成员间显式转发。来源二选一：SourceTaskID（该 Run
// 内 completed 任务的结果）或 SourceSessionID+Scope（按 scope 裁剪的会话
// 转录）；RequestID 是幂等键的组成部分（必填 UUID）。ActionKey 非空表示
// 本转发是 request_context 动作的执行（阶段三 actions-exec）：task_forwarded
// 事件 payload 增载该键——journal 重建据此把对应动作置 executed
// （markRebuildActionExecuted）；它不参与幂等身份比对（身份仍是 RequestID）。
type ForwardRequest struct {
	RequestID       string
	SourceTaskID    string
	SourceSessionID string
	Scope           string // 会话转录裁剪范围（仅会话源有意义）
	TargetMemberID  string
	Note            string // 指派语；缺省「请参考上述内容继续处理」
	ActionKey       string // 动作执行凭据（仅 request_context 动作携带）
}

// ForwardIdempotencyKey 生成转发的稳定幂等键（§8.2 变体）：
// team:{teamID}:run:{runID}:forward:{requestID}。
func ForwardIdempotencyKey(teamID, runID, requestID string) string {
	return fmt.Sprintf("team:%s:run:%s:forward:%s", teamID, runID, requestID)
}

// ForwardSubmissionID 从幂等键确定性派生 submissionID（TaskSubmissionID 的
// 同款 uuid5 模式）：同一转发请求重算恒等，网络重试不会重复注入。
func ForwardSubmissionID(teamID, runID, requestID string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL,
		[]byte("mobile-bridge:"+ForwardIdempotencyKey(teamID, runID, requestID))).String()
}

// forwardTranscript 是锁外预取的会话转录（composeForward 的会话源正文）。
type forwardTranscript struct {
	text      string
	truncated bool
}

// ForwardToMember 把一个成员的有界结果注入另一成员的会话队列（§7）。
//
//   - 来源与上限：SourceTaskID 取该 Run 内 completed 任务的 TaskResult
//     （Result + 两份摘要 + 截断标记）；SourceSessionID 经 TranscriptSource
//     按 scope 裁剪（未装配时报 ErrTranscriptUnavailable）。两类源正文都先
//     剥 <team-actions> 动作块（BuildTaskContext 的同族义务：Lead 结果里的
//     动作信封绝不由转发走私进下游——下游可执行的动作只来自编排器的正式
//     派发）。正文按 policy.MaxContextChars（rune）截断，合成全文再按账本
//     100000 字节硬上限兜底收缩（正文减半，与 BuildTaskContext 的
//     shrinkOldest 同思路）；
//   - 信封（§7.1 版式）：[Team context] 头 + 来源成员/来源任务（或来源会话）
//   - 时间行（RFC3339）+ 截断提示 + 正文 + [Assigned task] 头 + Note；
//   - 幂等：submissionID 由幂等键确定性派生；同 requestID 重放先查 journal
//     与账本，已转发过则零副作用返回 duplicate=true。崩溃窗口（journal 已落、
//     入队未达）只补入队、不重复记账；时间串固化于 payload（recordedAt），
//     补投/并发抢先记账后的重组与首次入队字节全等（时间行参与内容身份，
//     现取时间会被账本按「同一消息标识不能用于不同内容」拒绝，评审遗留③）；
//   - 记账：先 journal（task_forwarded，IdempotencyKey=幂等键，payload 带固化的
//     recordedAt）后 Enqueue（mode=queue，派发时机交给既有 3s worker 与
//     settle 钩子）。
//
// 并发形态：转录提取（resolveACP 冷探测可达 15s）与幂等快查都在 run 锁外
// 执行；记账+入队段短暂持有 state.mu（与 Cancel/Resume 同惯例，本地磁盘
// I/O）。run 已终态时拒绝（ErrForwardRunFinished）。
func (s *Service) ForwardToMember(team *Team, run *Run, req ForwardRequest) (string, bool, error) {
	// ① 请求校验（无锁）。
	if team == nil || run == nil {
		return "", false, errors.New("team 或 run 不能为 nil")
	}
	if _, err := uuid.Parse(req.RequestID); err != nil {
		return "", false, errors.New("转发请求标识无效")
	}
	if (req.SourceTaskID == "") == (req.SourceSessionID == "") {
		return "", false, errors.New("转发来源必须且只能二选一：来源任务或来源会话")
	}
	if req.SourceTaskID != "" && req.Scope != "" {
		return "", false, errors.New("任务来源不支持 scope")
	}
	member := memberOf(team, req.TargetMemberID)
	if member == nil {
		return "", false, fmt.Errorf("目标成员不存在：%s", req.TargetMemberID)
	}
	submissionID := ForwardSubmissionID(team.ID, run.ID, req.RequestID)
	idempotencyKey := ForwardIdempotencyKey(team.ID, run.ID, req.RequestID)

	// ② 幂等快查（无锁；journal 是本地磁盘读）：同 id 重放在记账与入队都
	// 已完成时零副作用返回——不做转录提取、不碰 run 锁。来源与目标必须与
	// 已记账事实一致（creations 账本「同一创建请求不能用于不同内容」的同款
	// 语义；Note 是指派语，不参与身份比对）。
	// recordedAt 非空表示 journal 已有记账事实（崩溃窗口/重放）：补投的内容
	// 必须复用 payload 固化的时间串——时间行参与内容身份，现取时间会重组出
	// 与首次不同的字节，同 submissionID 入队被账本按「同一消息标识不能用于
	// 不同内容」拒绝（评审遗留③）。
	recordedAt := ""
	recorded := s.forwardRecorded(run.ID, idempotencyKey)
	if recorded != nil {
		if payloadString(recorded.Payload, "sourceTaskId") != req.SourceTaskID ||
			payloadString(recorded.Payload, "sourceSessionId") != req.SourceSessionID ||
			payloadString(recorded.Payload, "targetMemberId") != req.TargetMemberID {
			return "", false, errors.New("同一转发请求不能用于不同内容")
		}
	}
	// 已完成入队的幂等重放直接返回，不再申请新租约；recorded 一定带
	// sessionId，因此这里不需要选择或创建会话。
	if recorded != nil {
		if sessionID := payloadString(recorded.Payload, "sessionId"); sessionID != "" {
			if _, ok := s.queue.Submission(sessionID, submissionID); ok {
				return submissionID, true, nil
			}
		}
	}
	// 准入先于建会话：直到 Enqueue 成功并交给转发 watcher 之前，失败出口都
	// 归还预留与写锁；已有账本条目但崩溃前未入队的重放走同一闭环。
	lease, err := s.reserveForward(team, run, req, member)
	if err != nil {
		return "", false, err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			lease.release()
		}
	}()
	targetSessionID, err := s.forwardTargetSession(team, run, member, req.RequestID, recorded)
	if err != nil {
		return "", false, err
	}
	if recorded != nil {
		if _, ok := s.queue.Submission(targetSessionID, submissionID); ok {
			return submissionID, true, nil
		}
		// 崩溃窗口（journal 已落、入队未达）：落入 ③④ 补投（duplicate=true）。
		recordedAt = payloadString(recorded.Payload, "recordedAt")
	}

	// ③ 会话源转录提取（无锁——绝不占 run 锁）。任务源正文通常在 ④ 里从
	// run 快照读取；request_context 遇到已截断结果时续读来源会话的原始转录，
	// 不让下游只能根据二手摘要猜测。
	var transcript *forwardTranscript
	if req.ActionKey != "" && req.SourceTaskID != "" && s.Transcripts != nil {
		if source := findTaskIn(run, req.SourceTaskID); source != nil && source.ResultDetail != nil &&
			source.ResultDetail.Truncated && source.ResultDetail.SessionID != "" {
			text, truncated, err := s.Transcripts.BoundedTranscript(source.ResultDetail.SessionID, "")
			if err != nil {
				return "", false, fmt.Errorf("原始转录提取失败: %w", err)
			}
			if strings.TrimSpace(text) != "" {
				transcript = &forwardTranscript{text: text, truncated: truncated}
			}
		}
	}
	if req.SourceSessionID != "" {
		if s.Transcripts == nil {
			return "", false, ErrTranscriptUnavailable
		}
		text, truncated, err := s.Transcripts.BoundedTranscript(req.SourceSessionID, req.Scope)
		if err != nil {
			return "", false, fmt.Errorf("会话转录提取失败: %w", err)
		}
		if strings.TrimSpace(text) == "" {
			return "", false, errors.New("来源会话没有可转发的转录内容")
		}
		transcript = &forwardTranscript{text: text, truncated: truncated}
	}

	// ④ 记账与入队（state.mu 串行，与 Cancel/Resume 同惯例）。
	state := s.stateFor(run.ID)
	state.mu.Lock()
	defer state.mu.Unlock()
	fresh := s.store.Run(run.ID)
	if fresh == nil {
		return "", false, fmt.Errorf("%w: run=%s", ErrNotFound, run.ID)
	}
	if terminalRun(fresh.Status) {
		return "", false, fmt.Errorf("%w: 当前状态 %s", ErrForwardRunFinished, fresh.Status)
	}
	// ②③ 间隙被并发同 id 请求抢先记账：不再重复记账，只保证补投。记账唯一
	// 写入路径就是本函数（state.mu 串行），取锁后 journal 里的事实不再变化——
	// 先复取 payload 的 recordedAt 再合成，重组内容与首次入队字节全等。
	alreadyRecorded := recordedAt != ""
	if !alreadyRecorded {
		if recorded := s.forwardRecorded(fresh.ID, idempotencyKey); recorded != nil {
			recordedAt = payloadString(recorded.Payload, "recordedAt")
			alreadyRecorded = true
		}
	}
	if !alreadyRecorded {
		if err := s.forwardChainViolation(team, fresh, req); err != nil {
			return "", false, err
		}
	}
	contextText, note, truncated, at, err := s.composeForward(team, fresh, req, transcript, recordedAt)
	if err != nil {
		return "", false, err
	}
	if alreadyRecorded {
		// 只补入队（账本幂等，同 id 同内容零副作用；内容与首次字节全等）。
		sentText := ComposeTaskMessage(contextText, note)
		if _, _, err := s.queue.Enqueue(targetSessionID, submissionID, sentText); err != nil {
			return "", false, fmt.Errorf("转发入队失败: %w", err)
		}
		s.startForwardWatch(state, lease, targetSessionID, submissionID, sentText, false)
		handedOff = true
		return submissionID, true, nil
	}
	payload := map[string]any{
		"targetMemberId": req.TargetMemberID,
		"sessionId":      targetSessionID,
		"submissionId":   submissionID,
		"recordedAt":     at,
		"contextChars":   jsoncompat.Num(len([]rune(contextText))),
		"truncated":      truncated,
	}
	if sourceMemberID := forwardSourceMember(team, fresh, req.SourceTaskID, req.SourceSessionID); sourceMemberID != "" {
		payload["sourceMemberId"] = sourceMemberID
	}
	if req.SourceTaskID != "" {
		payload["sourceTaskId"] = req.SourceTaskID
	} else {
		payload["sourceSessionId"] = req.SourceSessionID
	}
	if req.ActionKey != "" {
		payload["actionKey"] = req.ActionKey
	}
	event := newEvent(fresh.ID, EventTaskForwarded, "user", payload)
	event.IdempotencyKey = idempotencyKey
	if forwardOpensThread(team, fresh, targetSessionID) {
		// 转发新开的会话登记为目标能力档在本 Run 的工作线（与转发事实同批
		// 落账）：再次转发给同一成员时 forwardTargetSession 能找回这条线，
		// 不再另开冷会话丢掉上一次转发的上下文。
		threadID := "th_" + member.ID + "_forward_" + req.RequestID
		if err := s.commitRun(fresh.ID, func(run *Run) ([]*Event, bool) {
			events := []*Event{event}
			if findThreadIn(run, threadID) == nil {
				now := time.Now()
				bound := ExecutionThread{ID: threadID, MemberID: member.ID, AgentKind: member.AgentKind,
					ProviderSessionID: targetSessionID, ProfileSettings: member.executionSettings(), CreatedAt: now, UpdatedAt: now}
				run.Threads = append(run.Threads, bound)
				events = append(events, bound.bindingEvent(run.ID))
			}
			return events, true
		}); err != nil {
			return "", false, fmt.Errorf("转发记账失败: %w", err)
		}
	} else {
		if err := s.journal.Append(event); err != nil {
			return "", false, fmt.Errorf("转发记账失败: %w", err)
		}
		s.emit(event)
	}
	// 先记账后入队（§3.1 原则 4）：崩溃在两者之间由上方重放路径补投。
	sentText := ComposeTaskMessage(contextText, note)
	status, duplicate, err := s.queue.Enqueue(targetSessionID, submissionID, sentText)
	if err != nil {
		return "", false, fmt.Errorf("转发入队失败（账本状态 %s）: %w", status, err)
	}
	s.startForwardWatch(state, lease, targetSessionID, submissionID, sentText, false)
	handedOff = true
	return submissionID, duplicate, nil
}

// composeForward 组装转发信封（调用方持有 state.mu；会话源转录已在锁外
// 预取）。recordedAt 非空表示复用已记账 payload 的时间串（重放/并发补投
// 必须与首次入队字节全等，见 ForwardToMember ④）——时间行参与内容身份，
// 现取现记会破坏「同 id 同内容」的账本幂等；空串则现取当前时间并作为
// recordedAt 返回，供调用方固化进 journal payload。返回 [Team context] 段、
// 指派语、是否发生截断与生效的时间串。
func (s *Service) composeForward(team *Team, run *Run, req ForwardRequest, transcript *forwardTranscript, recordedAt string) (string, string, bool, string, error) {
	var headerLines []string
	var body string
	truncated := false
	if req.SourceTaskID != "" {
		task := findTaskIn(run, req.SourceTaskID)
		if task == nil {
			return "", "", false, "", fmt.Errorf("来源任务不存在：%s", req.SourceTaskID)
		}
		if task.Status != TaskCompleted {
			return "", "", false, "", fmt.Errorf("来源任务尚未完成：%s", req.SourceTaskID)
		}
		detail := task.ResultDetail
		if detail == nil {
			detail = &TaskResult{Result: task.Result}
		}
		// 先剥 <team-actions> 动作块（BuildTaskContext 注入依赖结果前的同族
		// 义务，context.go）：Lead 结果里的动作信封绝不由转发走私进下游——
		// 下游可执行的动作只来自编排器的正式派发。转发目标是 Lead 时回显
		// 信封会以新 sourceTaskId 产生新的合法 ActionKey 并在 autoDispatch
		// 下被执行。只剥成对块；孤立标记是普通文本，无副作用。
		if transcript != nil {
			body = stripActionBlocks(transcript.text)
			truncated = transcript.truncated
		} else {
			body = stripActionBlocks(detail.Result)
			if detail.FileSummary != "" {
				body += "\n变更文件：" + detail.FileSummary
			}
			if detail.CommandSummary != "" {
				body += "\n执行命令：" + detail.CommandSummary
			}
			if detail.Truncated {
				body += "\n（结果过长，已截断）"
				truncated = true
			}
		}
		if strings.TrimSpace(body) == "" {
			return "", "", false, "", fmt.Errorf("来源任务没有可转发的结果内容：%s", req.SourceTaskID)
		}
		headerLines = []string{"来源成员：" + task.MemberID, "来源任务：" + task.ID}
		if detail.SessionID != "" {
			headerLines = append(headerLines, "来源会话："+detail.SessionID)
		}
	} else {
		// 会话源同样剥动作块（Lead 会话转录里的动作信封与任务结果同源，
		// 走私路径与防护同条）。
		body = stripActionBlocks(transcript.text)
		if strings.TrimSpace(body) == "" {
			return "", "", false, "", errors.New("来源会话没有可转发的转录内容")
		}
		truncated = transcript.truncated
		headerLines = []string{"来源会话：" + req.SourceSessionID}
	}
	policy := policyOf(team)
	if maxChars := policy.MaxContextChars; maxChars > 0 && len([]rune(body)) > maxChars {
		body = truncateRunes(body, maxChars)
		truncated = true
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = forwardNoteDefault
	}
	at := recordedAt
	if at == "" {
		at = time.Now().Format(forwardTimeLayout)
	}
	headerLines = append(headerLines,
		"时间："+at,
		contextTruncationNote)
	contextText := teamContextHeader + "\n" + strings.Join(headerLines, "\n") + "\n\n" + body + "\n\n"
	// 账本字节硬上限兜底（与派发预检共享 promptHardLimit）：正文减半收缩，
	// 正文清零仍超限（Note 本身过长等）则确定性报错。
	for len(ComposeTaskMessage(contextText, note)) > promptHardLimit {
		if body == "" {
			return "", "", false, "", fmt.Errorf("转发内容过长：合成消息超过账本上限 %d 字节", promptHardLimit)
		}
		body = truncateRunes(body, len([]rune(body))/2)
		truncated = true
		contextText = teamContextHeader + "\n" + strings.Join(headerLines, "\n") + "\n\n" + body + "\n\n"
	}
	return contextText, note, truncated, at, nil
}

// forwardRecorded 返回 journal 里该幂等键的转发记账事件（无则 nil；跨重启
// 仍可判定）。转发是低频用户操作，全量重放扫描可接受——与恢复路径共用
// Journal.Replay 的读法。
func (s *Service) forwardRecorded(runID, idempotencyKey string) *Event {
	events, err := s.journal.Replay()
	if err != nil {
		return nil
	}
	for _, event := range events {
		if event == nil || event.RunID != runID || event.Type != EventTaskForwarded {
			continue
		}
		if event.IdempotencyKey == idempotencyKey {
			return event
		}
	}
	return nil
}

// forwardChainViolation 在记账前检查成员转交链。转发不是 DAG 任务，因此
// 回环与链长必须单独由 task_forwarded 事实约束；历史事件缺少
// sourceMemberId 时按来源任务/会话回补，外部会话则作为新链起点。
func (s *Service) forwardChainViolation(team *Team, run *Run, req ForwardRequest) error {
	source := forwardSourceMember(team, run, req.SourceTaskID, req.SourceSessionID)
	if source == "" {
		return nil
	}
	if source == req.TargetMemberID {
		return fmt.Errorf("%w：成员 %s 不能把自己接手的内容再次转交给自己", ErrForwardRule, source)
	}
	events, err := s.journal.Replay()
	if err != nil {
		return fmt.Errorf("转发链读取失败: %w", err)
	}
	edges := map[string][]string{}
	for _, event := range events {
		if event == nil || event.RunID != run.ID || event.Type != EventTaskForwarded {
			continue
		}
		from := payloadString(event.Payload, "sourceMemberId")
		if from == "" {
			from = forwardSourceMember(team, run,
				payloadString(event.Payload, "sourceTaskId"), payloadString(event.Payload, "sourceSessionId"))
		}
		to := payloadString(event.Payload, "targetMemberId")
		if from != "" && to != "" {
			edges[from] = append(edges[from], to)
		}
	}
	if forwardPathExists(edges, req.TargetMemberID, source, map[string]bool{}) {
		return fmt.Errorf("%w：成员 %s 已参与当前转交链，禁止再回环到 %s", ErrForwardRule, req.TargetMemberID, source)
	}
	if forwardChainDepth(edges, source, map[string]bool{}) >= maxForwardChainHops {
		return fmt.Errorf("%w：同一转交链最多 %d 次，已停止自动转交，请由用户明确接手", ErrForwardRule, maxForwardChainHops)
	}
	return nil
}

func forwardSourceMember(team *Team, run *Run, sourceTaskID, sourceSessionID string) string {
	if sourceTaskID != "" {
		if task := findTaskIn(run, sourceTaskID); task != nil {
			return task.MemberID
		}
		return ""
	}
	if sourceSessionID == "" || team == nil {
		return ""
	}
	if sourceSessionID == team.LeadSessionID {
		return team.LeadID
	}
	for _, thread := range run.Threads {
		if thread.ProviderSessionID == sourceSessionID {
			return thread.MemberID
		}
	}
	return ""
}

// forwardOpensThread 判断转发的目标会话是否尚未登记为本 Run 的工作线
// （Lead 控制会话不是工作线）。
func forwardOpensThread(team *Team, run *Run, sessionID string) bool {
	if sessionID == "" || sessionID == team.LeadSessionID {
		return false
	}
	for _, thread := range run.Threads {
		if thread.ProviderSessionID == sessionID {
			return false
		}
	}
	return true
}

// forwardTargetSession 选择转发的目标会话（锁外慢 I/O，可能新建会话）：已记账
// 的转发沿用记账时的会话（重放与首次入队同一会话）；目标是 Lead 时用团队控制
// 会话；否则用该能力档在本 Run 最近的工作线会话；都没有则新开一条转发工作线。
func (s *Service) forwardTargetSession(team *Team, run *Run, member *TeamMember, requestID string, recorded *Event) (string, error) {
	if recorded != nil {
		if sessionID := payloadString(recorded.Payload, "sessionId"); sessionID != "" {
			return sessionID, nil
		}
	}
	if member.ID == team.LeadID {
		if team.LeadSessionID == "" {
			return "", errors.New("团队缺少 Lead 控制会话")
		}
		return team.LeadSessionID, nil
	}
	var latest *ExecutionThread
	for i := range run.Threads {
		thread := &run.Threads[i]
		if thread.MemberID == member.ID && thread.ProviderSessionID != "" &&
			(latest == nil || thread.UpdatedAt.After(latest.UpdatedAt)) {
			latest = thread
		}
	}
	if latest != nil {
		return latest.ProviderSessionID, nil
	}
	if s.ExecutionSessions == nil || team.ProjectCwd == "" {
		return "", errors.New("目标成员在本 Run 没有会话，且网关无法为它新建会话")
	}
	return s.ExecutionSessions.EnsureExecutionSession(team.ID, run.ID+"/th_"+member.ID+"_forward_"+requestID, member, team.ProjectCwd)
}

// forwardLease 是一次转发的资源租约：四层名额 + 项目写锁。它先经 reserve
// 建立，成功入队后交 watcher；任一出错路径在 watcher 接管前对称归还。
type forwardLease struct {
	service      *Service
	state        *runState
	key          string
	teamID       string
	runID        string
	memberKey    string
	cwd          string
	bucketKey    string
	aimdReserved bool
	once         sync.Once
}

func (l *forwardLease) release() {
	if l == nil || l.service == nil || l.state == nil {
		return
	}
	l.once.Do(func() {
		s, state := l.service, l.state
		state.mu.Lock()
		delete(state.forwards, l.key)
		s.releaseTaskLockLocked(state, l.key)
		state.mu.Unlock()
		// 与 passDispatch 的登记严格对称。先删内存占用再减全局计数只会让
		// 短暂读数偏大，不会超发；最后唤醒，让等待中的任务立即看到空位。
		s.teamPendingDelta(l.teamID, -1)
		s.teamMemberPendingDelta(l.teamID, l.memberKey, -1)
		s.teamRunPendingDelta(l.teamID, l.runID, -1)
		if l.aimdReserved {
			s.AIMD.Abandon(l.bucketKey)
			l.aimdReserved = false
		}
		state.mu.Lock()
		s.wakeLocked(state)
		state.mu.Unlock()
	})
}

// reserveForward 按真实派发顺序检查 Run/能力档/网关名额、共享目录写锁与
// AIMD 桶，并在创建/选择会话之前占位。锁序与 passDispatch 一致 state.mu→s.mu。
func (s *Service) reserveForward(team *Team, run *Run, req ForwardRequest, member *TeamMember) (*forwardLease, error) {
	state := s.stateFor(run.ID)
	key := "forward:" + req.RequestID
	memberKey := pendingLeaseKey(member.ID, "th_"+member.ID+"_forward_"+req.RequestID)
	lease := &forwardLease{service: s, state: state, key: key, teamID: team.ID, runID: run.ID, memberKey: memberKey, cwd: team.ProjectCwd}
	deferBlock := DispatchBlock{}
	defer func() {
		if deferBlock.Code != "" {
			state.mu.Lock()
			s.setDispatchBlockLocked(state, deferBlock)
			state.mu.Unlock()
		}
	}()
	fail := func() (*forwardLease, error) {
		return nil, fmt.Errorf("%w: %s", ErrForwardDeferred, deferBlock.Reason)
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	if state.forwards[key] {
		deferBlock = DispatchBlock{Code: DispatchBlockThreadBusy, Reason: "同一转发正在执行，完成后自动继续"}
		return fail()
	}
	fresh := s.store.Run(run.ID)
	if fresh == nil {
		return nil, fmt.Errorf("%w: run=%s", ErrNotFound, run.ID)
	}
	if terminalRun(fresh.Status) {
		return nil, fmt.Errorf("%w: 当前状态 %s", ErrForwardRunFinished, fresh.Status)
	}
	policy := runDispatchPolicy(team, fresh)
	if policy.MaxParallelTasks < 1 {
		deferBlock = DispatchBlock{Code: DispatchBlockInvalidPolicy, Reason: "团队并发上限配置无效，转发暂缓"}
		return fail()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	inFlight := s.teamPending[team.ID]
	profileInFlight := map[string]int{}
	for _, sibling := range s.store.RunsByTeam(team.ID) {
		if terminalRun(sibling.Status) {
			continue
		}
		for i := range sibling.Tasks {
			if sibling.Tasks[i].Status != TaskDispatching && sibling.Tasks[i].Status != TaskRunning {
				continue
			}
			inFlight++
			profileInFlight[sibling.Tasks[i].MemberID]++
		}
	}
	for key, pending := range s.teamMemberPending[team.ID] {
		if pending > 0 {
			memberID, _ := splitPendingLeaseKey(key)
			profileInFlight[memberID] += pending
		}
	}
	if inFlight >= policy.MaxParallelTasks {
		deferBlock = DispatchBlock{Code: DispatchBlockCapacity,
			Reason: fmt.Sprintf("团队并发上限 %d 已满，转发在名额空出后自动执行", policy.MaxParallelTasks)}
		return fail()
	}
	probe := &Task{ID: key, MemberID: member.ID}
	claim, quotaBlock := s.sessionQuotaGate(team, profileInFlight)
	if !claim(probe) {
		deferBlock = *quotaBlock
		return fail()
	}
	if lease.cwd == "" {
		deferBlock = DispatchBlock{Code: DispatchBlockCwdUnresolved,
			Reason: "团队缺少项目目录，转发无法取得写锁：请先配置团队的项目空间"}
		return fail()
	}
	if s.locks.teamBlocked(team.ID) {
		deferBlock = DispatchBlock{Code: DispatchBlockWriteLock,
			Reason: "团队有待核实的写任务，转发暂缓以避免并发写入"}
		return fail()
	}
	if !s.locks.Acquire(lease.cwd, taskLockKey(run.ID, key)) {
		deferBlock = DispatchBlock{Code: DispatchBlockWriteLock,
			Reason: fmt.Sprintf("工作目录 %s 的写锁被任务 %s 占用，转发暂缓", lease.cwd, s.locks.Holder(lease.cwd))}
		return fail()
	}
	state.taskCwds[key] = lease.cwd

	if s.AIMD != nil {
		lease.bucketKey = s.providerBucketKey(member)
		s.AIMD.Touch(lease.bucketKey, policy.MaxProviderConcurrency, policy.MinParallelTasks)
		if !s.AIMD.Admit(lease.bucketKey) {
			s.releaseTaskLockLocked(state, key)
			if block, ok := s.AIMD.AdmissionBlock(lease.bucketKey); ok {
				deferBlock = block
			} else {
				deferBlock = DispatchBlock{Code: DispatchBlockProviderBucket, Reason: "供应商桶暂不可用，转发暂缓"}
			}
			return fail()
		}
		lease.aimdReserved = lease.bucketKey != ""
	}
	s.registerForwardLeaseLocked(state, lease)
	return lease, nil
}

// registerForwardLeaseLocked 登记转发占用的 Run/能力档/网关窗口。调用方持有
// state.mu 与 s.mu；正常准入和重启收养共用，确保归还路径严格对称。
func (s *Service) registerForwardLeaseLocked(state *runState, lease *forwardLease) {
	if state.forwards == nil {
		state.forwards = map[string]bool{}
	}
	state.forwards[lease.key] = true
	s.teamPending[lease.teamID]++
	if s.teamMemberPending[lease.teamID] == nil {
		s.teamMemberPending[lease.teamID] = map[string]int{}
	}
	s.teamMemberPending[lease.teamID][lease.memberKey]++
	if s.teamRunPending[lease.teamID] == nil {
		s.teamRunPending[lease.teamID] = map[string]int{}
	}
	s.teamRunPending[lease.teamID][lease.runID]++
}

// recoverForwardWatchersLocked 按 journal 与提交账本收养重启前的在途转发。
// 只恢复账本仍存在的转发：未入队或队列已终态的回合没有可观察对象，直接按
// 已结算处理。收养不是重新准入——即使当前名额已满也要恢复原占用；写锁用
// reserve 保留重启前可能并发的全部持有者，AIMD 只增在途、不消耗他人的 reserved。
func (s *Service) recoverForwardWatchersLocked(state *runState, team *Team, run *Run, events []*Event, policy TeamPolicy) {
	if s.queue == nil || team == nil {
		return
	}
	prefix := fmt.Sprintf("team:%s:run:%s:forward:", team.ID, run.ID)
	for _, event := range events {
		if event == nil || event.RunID != run.ID || event.Type != EventTaskForwarded ||
			!strings.HasPrefix(event.IdempotencyKey, prefix) {
			continue
		}
		requestID := strings.TrimPrefix(event.IdempotencyKey, prefix)
		if _, err := uuid.Parse(requestID); err != nil {
			continue
		}
		key := "forward:" + requestID
		if state.forwards[key] {
			continue
		}
		sessionID := payloadString(event.Payload, "sessionId")
		submissionID := payloadString(event.Payload, "submissionId")
		if sessionID == "" || submissionID == "" {
			continue
		}
		sub, ok := s.queue.Submission(sessionID, submissionID)
		if !ok || sub.Status == SubStatusFailed || sub.Status == SubStatusCancelled || sub.Status == SubStatusIgnored {
			continue
		}
		member := memberOf(team, payloadString(event.Payload, "targetMemberId"))
		if member == nil {
			// 目标能力档已删除：没有可恢复的观察对象，不保留租约。
			continue
		}
		lease := &forwardLease{
			service: s, state: state, key: key, teamID: team.ID, runID: run.ID,
			memberKey: pendingLeaseKey(member.ID, "th_"+member.ID+"_forward_"+requestID), cwd: team.ProjectCwd,
			bucketKey: s.providerBucketKey(member),
		}
		if lease.cwd != "" {
			s.locks.reserve(writeScope{cwd: lease.cwd}, taskLockKey(run.ID, key))
			state.taskCwds[key] = lease.cwd
		}
		s.mu.Lock()
		s.registerForwardLeaseLocked(state, lease)
		s.mu.Unlock()
		s.AIMD.Touch(lease.bucketKey, policy.MaxProviderConcurrency, policy.MinParallelTasks)
		s.startForwardWatch(state, lease, sessionID, submissionID, sub.SentText, true)
	}
}

// startForwardWatch 把准入预留转为在途，并在启动 goroutine 前完成 OnDispatch；
// watcher 退出时先 OnSettle，再归还四层名额与写锁。adopted=true 用于重启收养：
// 没有本次准入预留，只增加在途，不能消耗同桶其他派发的 reserved。
func (s *Service) startForwardWatch(state *runState, lease *forwardLease, sessionID, submissionID, sentText string, adopted bool) {
	if lease == nil {
		return
	}
	if adopted {
		s.AIMD.onDispatch(lease.bucketKey, false)
	} else {
		s.AIMD.OnDispatch(lease.bucketKey)
	}
	lease.aimdReserved = false
	go s.watchForward(state, lease, sessionID, submissionID, sentText, adopted)
}

func (s *Service) watchForward(state *runState, lease *forwardLease, sessionID, submissionID, sentText string, adopted bool) {
	// 注册顺序保证 LIFO：OnSettle → release → 唤醒调度。
	defer lease.release()
	defer s.AIMD.OnSettle(lease.bucketKey)
	var session Session
	observed := -1
	turnID, cancelledTurnID := "", ""
	for {
		sub, ok := s.queue.Submission(sessionID, submissionID)
		if !ok {
			return
		}
		if sub.SentText != "" {
			sentText = sub.SentText // 重启收养认领原回合，不按当前策略重算信封。
		}
		select {
		case <-state.done:
			// Run 取消/删除不能提前放开共享目录：仍在队列的撤回；已受理的
			// 请求取消对应 turn，等到终态后再释放租约。
			if sub.Status == SubStatusQueued {
				_ = s.queue.CancelSubmission(sessionID, submissionID)
			}
			if session != nil && turnID != "" && cancelledTurnID != turnID {
				_ = session.CancelTurnWithin(turnID, 5*time.Second)
				cancelledTurnID = turnID
			}
		default:
		}
		switch sub.Status {
		case SubStatusFailed:
			errorText := firstNonEmpty(sub.Error, "队列派发失败")
			if ClassifyTaskError(errorText) == OutcomeRateLimited {
				retryAfter := ParseRetryAfter(errorText)
				if window, decreased := s.AIMD.OnFailure(lease.bucketKey, retryAfter); decreased {
					s.recordThrottled(state.runID, lease.bucketKey, window, retryAfter)
				}
			}
			return
		case SubStatusCancelled, SubStatusIgnored:
			return
		}
		if sub.Status != SubStatusQueued {
			_, resolved, _ := s.resolver.Resolve(sessionID)
			if resolved == nil && adopted {
				// 重启收养遇到已受理但目标句柄不可达：没有可继续观察的回合，
				// 按已结算释放租约；queued 仍交给既有队列 worker 派发。
				return
			}
			if resolved != nil {
				session = resolved
				observed = session.Sequence()
				if turn := matchSubmissionTurn(session, session.Snapshot(), sentText, sub); turn != nil {
					turnID, _ = turn.MustGet("id").(string)
					switch turnStatus(turn) {
					case "completed":
						s.AIMD.OnSuccess(lease.bucketKey)
						return
					case "failed":
						errorText := turnErrorText(turn)
						if ClassifyTaskError(errorText) == OutcomeRateLimited {
							retryAfter := ParseRetryAfter(errorText)
							if window, decreased := s.AIMD.OnFailure(lease.bucketKey, retryAfter); decreased {
								s.recordThrottled(state.runID, lease.bucketKey, window, retryAfter)
							}
						}
						return
					default:
						if cancelledTurn(turn) {
							return
						}
					}
				}
			}
		}
		if session != nil {
			session.WaitAfter(observed, s.slice())
		} else {
			<-time.After(s.slice())
		}
	}
}

func forwardPathExists(edges map[string][]string, from, target string, visiting map[string]bool) bool {
	if from == target {
		return true
	}
	if visiting[from] {
		return false
	}
	visiting[from] = true
	defer delete(visiting, from)
	for _, next := range edges[from] {
		if forwardPathExists(edges, next, target, visiting) {
			return true
		}
	}
	return false
}

// forwardChainDepth 返回到达 member 的最长既有转交边数。历史脏数据中的环
// 由 visiting 截断；新转发能否形成环已在上面的反向可达检查中单独拒绝。
func forwardChainDepth(edges map[string][]string, member string, visiting map[string]bool) int {
	if visiting[member] {
		return 0
	}
	visiting[member] = true
	defer delete(visiting, member)
	depth := 0
	for from, targets := range edges {
		if !containsString(targets, member) {
			continue
		}
		if candidate := forwardChainDepth(edges, from, visiting) + 1; candidate > depth {
			depth = candidate
		}
	}
	return depth
}
