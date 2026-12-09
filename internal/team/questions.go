package team

// questions.go 是成员主动提问的登记、回答与撤回（§5.4、§9，§12 阶段三工作项
// 5，§13.1 team/escalation 行）：watcher 观察在途任务时兼读会话快照顶层的
// requests——AskUserQuestion 提问卡（成员把提问桥接在 session/request_
// permission 上，acpview 以 params.question=true 标记）与 elicitation 输入卡
// ——把未见条目登记为 Run 快照的 PendingQuestions。登记后任务保持 running、
// Run 不强制 waiting_input（§5.4 独立分支继续），开放问题期间任务与 run 超时
// 豁免（用户未回答不烧时钟）；回答走 decision：按 questionID+version 过期
// 拒绝、decisionID 幂等（重复提交 duplicate）、答案原样经 session.Respond
// 送达成员会话（适配器工具结果），只允许消费一次；Task 取消/Run 终止/会话卡
// 过期撤回未解决问题。
//
// 普通权限卡（工具调用、计划审批）同样登记为 kind=permission：Jev 放行的卡
// 不登记，Jev 评估未放行或挂起超过宽限期的卡登记，确保凡需用户确认的请求都
// 在团队界面有入口；会话侧卡片消失（成员会话直接处理）时撤回。§9「问题等待
// 必须暂停」的完整 waiting_input 语义归阶段四。本文件的
// 落账全部走 runner.go 的 commitRun 单批（§3.1 原则 1：任务/问题/run 事实
// 原子落账，绝不两段提交）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

// maxOpenQuestionsPerTask 是同 Task 的未决问题上限（§5.4「每个 Task 最多保留
// 3 个未解决问题」）：达到上限的新卡不再登记、留日志（会话侧卡片不受影响，
// 用户仍可在原会话直接回答）。
const maxOpenQuestionsPerTask = 3

// questionSummaryRunes 是问题摘要的截断长度（§10.3 有界 payload：逐条截断，
// 绝不整包拼接后才检查）；answerHeadRunes 是答案有界头部（question_resolved
// 载荷，完整答案在会话侧，事件只留审计摘要）。
const (
	questionSummaryRunes = 240
	questionDetailRunes  = 4000
	answerHeadRunes      = 200
)

// permissionQuestionGrace 是普通权限卡的登记宽限期：Jev 通常几秒内放行或给出
// 评估标注（标注后立即登记）；超过宽限期仍无人处理（Jev 未启用、评估失败或
// 一直重试）时兜底登记，保证需要用户确认的请求在团队界面有入口。
const permissionQuestionGrace = 10 * time.Second

// 撤回原因（question_withdrawn payload.reason）：task_terminal 任务终态
// （取消/停靠/完成/失败等）；run_finished Run 终局/取消；stale 会话侧问题卡
// 已消失（Respond 报过期）。
const (
	questionWithdrawTaskTerminal = "task_terminal"
	questionWithdrawRunFinished  = "run_finished"
	questionWithdrawStale        = "stale"
)

// stale 撤回的来源（question_withdrawn payload.staleSource）：card_gone 是 watcher
// 观察到会话卡已消失，respond_expired 是回答投递时 Respond 报过期。旧事件没有
// 该键，回放只认 reason。
const (
	questionStaleCardGone       = "card_gone"
	questionStaleRespondExpired = "respond_expired"
)

var (
	// ErrQuestionNotOpen 表示问题已回答或已撤回——答案只允许消费一次
	//（§5.4），撤回后 decision 同样拒绝。HTTP 侧映射 409。
	ErrQuestionNotOpen = errors.New("问题已回答或已撤回，请刷新")
	// ErrQuestionExpired 表示成员会话里的问题卡已消失（Respond 报过期哨兵）：
	// 登记随之撤回（withdrawn，reason=stale）。文案与 acpruntime.ErrRequestExpired
	// 一致（HTTP 文本不变），HTTP 侧映射 409。
	ErrQuestionExpired = errors.New("请求已过期，请刷新聊天")
	// ErrQuestionInvalidResponse 表示回答报文未通过会话侧校验（选项无效/
	// 格式不正确——respondWire 不消费请求、卡仍可答）。HTTP 侧映射 400，
	// 问题保持 open。
	ErrQuestionInvalidResponse = errors.New("问题回应无效")
)

// QuestionIDOf 组合成 Run 内唯一的问题 ID：{taskID}:{requestID}。会话请求 ID
// 在进程内可能跨成员撞号（acpview nextID 按 session 计数），任务前缀保证唯一，
// 并可直接回溯来源 Task（§5.4「问题包含来源 Task」）。任务 ID 过成员 ID 正则
// （无冒号），首个冒号即分隔符。
func QuestionIDOf(taskID, requestID string) string {
	return taskID + ":" + requestID
}

// RequestIDOf 从问题 ID 剥回会话侧请求 ID（QuestionIDOf 的逆；任务 ID 无
// 冒号，首个冒号无歧义，请求 ID 含冒号也不受影响）。
func RequestIDOf(questionID string) string {
	if at := strings.IndexByte(questionID, ':'); at >= 0 {
		return questionID[at+1:]
	}
	return questionID
}

// DecisionIdempotencyKey 生成决策的稳定幂等键（§8.2 变体；§9「所有决策都
// 写入 journal 并带 decisionID」）：team:{teamID}:run:{runID}:decision:{decisionID}。
func DecisionIdempotencyKey(teamID, runID, decisionID string) string {
	return fmt.Sprintf("team:%s:run:%s:decision:%s", teamID, runID, decisionID)
}

// questionOpenedKey 是问题登记事实的幂等键：team:{teamID}:run:{runID}:
// question:{questionID}。journal.Append 不去重（journal.go），登记重试（journal
// 已落、快照未存的崩溃窗口）靠它预扫描防重——settleLeadTaskLocked 同款。
func questionOpenedKey(teamID, runID, questionID string) string {
	return fmt.Sprintf("team:%s:run:%s:question:%s", teamID, runID, questionID)
}

// findQuestionIn 返回 run 快照中指定 ID 的问题（无则 nil）。
func findQuestionIn(run *Run, questionID string) *PendingQuestion {
	if run == nil {
		return nil
	}
	for i := range run.PendingQuestions {
		if run.PendingQuestions[i].QuestionID == questionID {
			return &run.PendingQuestions[i]
		}
	}
	return nil
}

// hasOpenQuestion 报告 taskID 是否仍有未决问题（超时豁免的判定依据，纯函数）。
func hasOpenQuestion(run *Run, taskID string) bool {
	return countOpenQuestions(run, taskID) > 0
}

// countOpenQuestions 统计 taskID 的未决（open）问题数（纯函数）。
func countOpenQuestions(run *Run, taskID string) int {
	if run == nil {
		return 0
	}
	count := 0
	for i := range run.PendingQuestions {
		if run.PendingQuestions[i].TaskID == taskID && run.PendingQuestions[i].Status == QuestionStatusOpen {
			count++
		}
	}
	return count
}

// questionEntry 从快照 requests 条目提取问题形态（纯函数）：ACP 的提问卡
// （acp/requestPermission 且 params.question==true）、输入卡（acp/requestInput）
// 与普通权限卡（工具调用、计划审批，kind=permission，登记时机由 permissionReady
// 门控）；Codex 的命令/文件/权限审批同样按 permission 登记（选项取
// availableDecisions），其余 Codex 结构化请求按 session 登记，引导到成员会话。
func questionEntry(entry *jsoncompat.Object) memberRequest {
	if entry == nil {
		return memberRequest{}
	}
	method, _ := entry.MustGet("method").(string)
	params, _ := entry.MustGet("params").(*jsoncompat.Object)
	if params == nil {
		return memberRequest{}
	}
	text := func(key string) string { value, _ := params.MustGet(key).(string); return strings.TrimSpace(value) }
	request := memberRequest{method: method}
	switch method {
	case "acp/requestPermission":
		if question, _ := params.MustGet("question").(bool); question {
			request.kind, request.summary, request.options = QuestionKindQuestion, firstNonEmpty(text("text"), text("title")), questionOptions(params)
			return request
		}
		request.kind, request.options = QuestionKindPermission, questionOptions(params)
		request.summary = firstNonEmpty(text("title"), text("command"), "成员请求权限")
		request.detail = firstNonEmpty(text("planContent"), text("text"), text("command"))
	case "acp/requestInput":
		// 会话侧不支持的表单（只给“需要在桌面回答”提示、不带 schema）引导到成员会话。
		schema, _ := params.MustGet("schema").(*jsoncompat.Object)
		if supported, _ := entry.MustGet("supported").(bool); !supported || schema == nil {
			request.kind, request.summary = QuestionKindSession, firstNonEmpty(text("message"), "请在成员会话处理此请求")
			return request
		}
		request.kind, request.summary = QuestionKindInput, firstNonEmpty(text("message"), "成员需要你填写回答")
		request.schema = json.RawMessage(jsoncompat.EncodeCompact(schema))
	case codexCommandApproval, codexFileApproval, codexPermissionsApproval:
		if supported, _ := entry.MustGet("supported").(bool); !supported {
			request.kind, request.summary = QuestionKindSession, firstNonEmpty(text("message"), "请在成员会话处理此请求")
			return request
		}
		request.kind, request.options = QuestionKindPermission, codexDecisionOptions(method, params)
		switch method {
		case codexCommandApproval:
			request.summary = firstNonEmpty(text("reason"), "允许运行此命令？")
			request.detail = strings.TrimSpace(jsoncompat.PyStr(params.MustGet("command")))
			if cwd := text("cwd"); cwd != "" {
				request.detail += "\n工作目录：" + cwd
			}
		case codexFileApproval:
			request.summary = firstNonEmpty(text("reason"), "允许修改文件？")
			request.detail = string(jsoncompat.EncodeCompact(params.MustGet("changes")))
		default:
			request.summary = firstNonEmpty(text("reason"), "允许本轮权限？")
			request.detail = string(jsoncompat.EncodeCompact(params.MustGet("permissions")))
		}
	default:
		if strings.HasPrefix(method, "item/") || strings.HasPrefix(method, "tool/") ||
			strings.HasPrefix(method, "mcpServer/") || strings.HasPrefix(method, "bridge/") {
			request.kind = QuestionKindSession
			request.summary = firstNonEmpty(text("message"), text("planContent"), "成员请求你在会话里处理："+method)
		}
	}
	return request
}

// QuestionSession 返回来源成员的 Agent 类型和回答投递所用的执行会话。
func QuestionSession(team *Team, run *Run, taskID string) (agent, sessionID string) {
	task := findTaskIn(run, taskID)
	if task == nil {
		return "", ""
	}
	member := memberOf(team, task.MemberID)
	if member != nil {
		agent = member.AgentKind
	}
	return agent, taskProviderSessionID(team, run, task)
}

// memberRequest 是会话请求卡提取出的问题形态（kind 为空表示不登记）。
type memberRequest struct {
	kind, summary, detail, method string
	options                       []QuestionOption
	schema                        json.RawMessage
}

// Codex 审批请求方法：回答报文是 {decision}，不是 ACP 的 {optionId}。
const (
	codexCommandApproval     = "item/commandExecution/requestApproval"
	codexFileApproval        = "item/fileChange/requestApproval"
	codexPermissionsApproval = "item/permissions/requestApproval"
)

// codexDecisionOptions 把 Codex 的 availableDecisions 映射为可点选项；未声明时
// 与手机端一致：命令/文件审批给允许、拒绝、取消，权限审批给允许、拒绝。
func codexDecisionOptions(method string, params *jsoncompat.Object) []QuestionOption {
	labels := map[string]string{"accept": "本次允许", "acceptForSession": "本会话允许", "decline": "拒绝", "cancel": "取消"}
	decisions := []string{"accept", "decline", "cancel"}
	if method == codexPermissionsApproval {
		decisions = []string{"accept", "decline"}
	}
	if list, _ := params.MustGet("availableDecisions").(*jsoncompat.Array); list != nil {
		decisions = decisions[:0:0]
		for _, item := range list.Items {
			if decision, _ := item.(string); labels[decision] != "" {
				decisions = append(decisions, decision)
			}
		}
	}
	options := make([]QuestionOption, 0, len(decisions))
	for _, decision := range decisions {
		options = append(options, QuestionOption{ID: decision, Label: labels[decision]})
	}
	return options
}

// codexDecisionResponse 把团队界面的通用回答（{optionId} 或 {cancel:true}）翻译
// 为 Codex 审批报文 {decision}；非 Codex 审批原样返回。
func codexDecisionResponse(method string, response *jsoncompat.Object) *jsoncompat.Object {
	switch method {
	case codexCommandApproval, codexFileApproval, codexPermissionsApproval:
	default:
		return response
	}
	decision, _ := response.MustGet("optionId").(string)
	if cancel, _ := response.MustGet("cancel").(bool); cancel {
		decision = "cancel"
		if method == codexPermissionsApproval {
			decision = "decline"
		}
	}
	if decision == "" {
		return response
	}
	translated := jsoncompat.NewObject()
	translated.Set("decision", decision)
	return translated
}

// permissionReady 报告普通权限卡是否该登记（纯函数）：Jev 已给出评估且不在
// 重试中（即评估过但未放行）立即登记；否则等挂起超过宽限期——Jev 放行的卡
// 在宽限期内就会消失，不在团队界面闪现。
func permissionReady(entry *jsoncompat.Object, firstSeen, now time.Time) bool {
	if assessment, _ := entry.MustGet("assessment").(*jsoncompat.Object); assessment != nil {
		if retrying, _ := assessment.MustGet("retrying").(bool); !retrying {
			return true
		}
	}
	return now.Sub(firstSeen) >= permissionQuestionGrace
}

// questionOptions 提取提问卡的答案选项（acpview 把 permission options 映射为
// {id, label, kind}；无 id 的残缺条目跳过）。
func questionOptions(params *jsoncompat.Object) []QuestionOption {
	list, _ := params.MustGet("options").(*jsoncompat.Array)
	if list == nil {
		return nil
	}
	var options []QuestionOption
	for _, item := range list.Items {
		entry, ok := item.(*jsoncompat.Object)
		if !ok {
			continue
		}
		option := QuestionOption{}
		option.ID, _ = entry.MustGet("id").(string)
		option.Label, _ = entry.MustGet("label").(string)
		if option.ID == "" {
			continue
		}
		options = append(options, option)
	}
	return options
}

// observeQuestions 是 watcher 的问题观察点（pollTask 在 matchTurn 命中且 turn
// inProgress 时调用——成员单活动任务保证 requests 归属本任务；不持 state.mu）：
// 对快照顶层的未见条目逐个登记（普通权限卡经 permissionReady 门控）；已登记
// 但会话侧卡片已消失（用户在成员会话直接处理、Jev 晚一步放行）的开放问题
// 撤回（reason=stale，staleSource=card_gone），避免团队界面残留无法处理的
// 确认入口。回答投递中的问题例外：卡是随 Respond 送达消失的，记账马上跟上。
func (s *Service) observeQuestions(state *runState, dispatch *taskDispatch, snapshot *jsoncompat.Object) {
	requests, _ := snapshot.MustGet("requests").(*jsoncompat.Array)
	live := map[string]bool{}
	now := time.Now()
	capped := 0
	defer func() {
		state.setCappedQuestions(dispatch.taskID, capped)
		state.forgetCappedQuestions(live)
	}()
	if requests != nil {
		for _, item := range requests.Items {
			entry, ok := item.(*jsoncompat.Object)
			if !ok {
				continue
			}
			// Codex 请求 ID 可能是数字：与桥接层 Respond 的匹配口径（PyStr）一致。
			requestID := jsoncompat.PyStr(entry.MustGet("id"))
			if requestID == "" || requestID == "None" {
				continue
			}
			request := questionEntry(entry)
			if request.kind == "" {
				continue
			}
			questionID := QuestionIDOf(dispatch.taskID, requestID)
			live[questionID] = true
			run := s.store.Run(state.runID)
			if run == nil || terminalRun(run.Status) {
				return
			}
			if findQuestionIn(run, questionID) != nil {
				continue
			}
			task := findTaskIn(run, dispatch.taskID)
			if task == nil || terminalTask(task.Status) {
				return
			}
			if request.kind == QuestionKindPermission && !permissionReady(entry, state.questionFirstSeen(questionID, now), now) {
				continue
			}
			if s.registerQuestion(state, state.runID, dispatch.taskID, questionID, request) {
				capped++
				// 同一问题只在首次被挡时留一条日志：watcher 每轮都来，不设防会刷屏。
				if state.noteCappedQuestion(questionID) {
					log.Printf("team run %s 任务 %s 的未决问题已达上限 %d，新问题 %s 不再登记（可在原会话直接回答）",
						state.runID, dispatch.taskID, maxOpenQuestionsPerTask, questionID)
				}
			}
		}
	}
	state.forgetQuestionsSeen(live)
	if run := s.store.Run(state.runID); run != nil {
		for i := range run.PendingQuestions {
			question := &run.PendingQuestions[i]
			// 回答投递中的问题让路：卡是随 Respond 送达消失的，记账马上就跟上。
			if question.TaskID == dispatch.taskID && question.Status == QuestionStatusOpen && !live[question.QuestionID] &&
				!state.answerInFlight(question.QuestionID) {
				s.withdrawQuestionStale(state.runID, question.QuestionID, questionStaleCardGone)
			}
		}
	}
}

// noteCappedQuestion 记录一个因上限被挡的问题，只在首次被挡时返回 true
// （日志去重；卡片消失后由 forgetCappedQuestions 清除）。
func (state *runState) noteCappedQuestion(questionID string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cappedLogged == nil {
		state.cappedLogged = map[string]bool{}
	}
	if state.cappedLogged[questionID] {
		return false
	}
	state.cappedLogged[questionID] = true
	return true
}

// forgetCappedQuestions 清理已不在会话侧的被挡问题日志记账。
func (state *runState) forgetCappedQuestions(live map[string]bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	for questionID := range state.cappedLogged {
		if !live[questionID] {
			delete(state.cappedLogged, questionID)
		}
	}
}

// beginAnswer / endAnswer 标记回答投递的开始与结束（见 runState.answeringQuestions），
// answerInFlight 供 watcher 的过期撤回让路。
func (state *runState) beginAnswer(questionID string) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.answeringQuestions == nil {
		state.answeringQuestions = map[string]bool{}
	}
	state.answeringQuestions[questionID] = true
}

func (state *runState) endAnswer(questionID string) {
	state.mu.Lock()
	defer state.mu.Unlock()
	delete(state.answeringQuestions, questionID)
}

func (state *runState) answerInFlight(questionID string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.answeringQuestions[questionID]
}

// questionFirstSeen 返回权限卡首次被观察到的时刻（宽限期起点，进程内记账；
// 重启后从收养时刻重新起算，最多推迟一个宽限期）。
func (state *runState) questionFirstSeen(questionID string, now time.Time) time.Time {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.questionSeen == nil {
		state.questionSeen = map[string]time.Time{}
	}
	if seen, ok := state.questionSeen[questionID]; ok {
		return seen
	}
	state.questionSeen[questionID] = now
	return now
}

// forgetQuestionsSeen 清理会话侧已消失卡片的宽限期记账。
func (state *runState) forgetQuestionsSeen(live map[string]bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	for questionID := range state.questionSeen {
		if !live[questionID] {
			delete(state.questionSeen, questionID)
		}
	}
}

// registerQuestion 单批 commitRun 登记一个问题（§5.4）：question_opened 事件
// （幂等键预扫描防重）+ 快照 append（Status=open、Version=登记时 Run 快照版本）。
// 同 Task 未决达 maxOpenQuestionsPerTask 不登记（日志由调用方按问题去重后打印，
// 见 observeQuestions）；任务保持 running、Run 不强制 waiting_input（独立分支
// 继续）；返回 true 表示因上限未登记（调用方据此统计成员会话里还有多少请求
// 没进团队界面）。
func (s *Service) registerQuestion(state *runState, runID, taskID, questionID string, request memberRequest) bool {
	kind, summary, detail, options := request.kind, request.summary, request.detail, request.options
	state.mu.Lock()
	defer state.mu.Unlock()
	recorded := s.recordedActionKeys(runID)
	key := ""
	capped := false
	err := s.commitRun(runID, func(fresh *Run) ([]*Event, bool) {
		capped = false
		if terminalRun(fresh.Status) {
			return nil, false
		}
		if findQuestionIn(fresh, questionID) != nil {
			return nil, false // 已被并发登记（first-wins）。
		}
		if countOpenQuestions(fresh, taskID) >= maxOpenQuestionsPerTask {
			capped = true
			return nil, false
		}
		question := PendingQuestion{
			QuestionID: questionID,
			TaskID:     taskID,
			Version:    fresh.Version,
			Kind:       kind,
			Summary:    truncateRunes(strings.TrimSpace(summary), questionSummaryRunes),
			Detail:     truncateRunes(strings.TrimSpace(detail), questionDetailRunes),
			Method:     request.method,
			Options:    options,
			Schema:     request.schema,
			Status:     QuestionStatusOpen,
			OpenedAt:   time.Now(),
		}
		fresh.PendingQuestions = append(fresh.PendingQuestions, question)
		key = questionOpenedKey(fresh.TeamID, fresh.ID, questionID)
		if recorded[key] {
			return nil, true // 崩溃窗口收敛：事实已在 journal，只补快照。
		}
		payload := map[string]any{
			"questionId": questionID,
			"taskId":     taskID,
			"version":    json.Number(strconv.FormatUint(question.Version, 10)),
			"kind":       kind,
			"summary":    question.Summary,
		}
		if question.Detail != "" {
			payload["detail"] = question.Detail
		}
		if question.Method != "" {
			payload["method"] = question.Method
		}
		if len(options) > 0 {
			items := make([]any, 0, len(options))
			for i := range options {
				items = append(items, map[string]any{"id": options[i].ID, "label": options[i].Label})
			}
			payload["options"] = items
		}
		event := newEvent(fresh.ID, EventQuestionOpened, "watcher", payload)
		event.IdempotencyKey = key
		return []*Event{event}, true
	})
	if err != nil {
		log.Printf("team run %s 问题 %s 登记记账失败（watcher 继续观察重试）: %v", runID, questionID, err)
		return false
	}
	return capped // 被挡的日志由调用方按问题去重后打印（observeQuestions）
}

// setCappedQuestions 记录 taskID 本轮观察中因上限未登记的请求数（0 即清除）。
// 进程内记账：watcher 每轮重算，重启后下一轮观察即恢复。
func (state *runState) setCappedQuestions(taskID string, count int) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if count == 0 {
		delete(state.cappedQuestions, taskID)
		return
	}
	if state.cappedQuestions == nil {
		state.cappedQuestions = map[string]int{}
	}
	state.cappedQuestions[taskID] = count
}

// CappedQuestions 返回 Run 内仍在运行的任务因上限未进入团队界面的成员请求数
// （taskID → 数量）：用户据此知道要去成员会话处理，或先回答已有问题。
func (s *Service) CappedQuestions(runID string) map[string]int {
	s.mu.Lock()
	state := s.runs[runID]
	s.mu.Unlock()
	run := s.store.Run(runID)
	if state == nil || run == nil || terminalRun(run.Status) {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	counts := map[string]int{}
	for taskID, count := range state.cappedQuestions {
		if task := findTaskIn(run, taskID); task != nil && !terminalTask(task.Status) {
			counts[taskID] = count
		}
	}
	return counts
}

// withdrawTaskQuestions 撤回 run 快照里 taskID 的全部 open 问题（§5.4：Task
// 终态收口），返回配套 question_withdrawn 事件。事件序约定：任务事实先于问题
// 撤回——调用方把本函数的事件追加在任务终态事件之后（同一 commitRun 批）。
// 纯快照变更，落账与保存归调用方。
func withdrawTaskQuestions(run *Run, taskID, reason, source string) []*Event {
	if run == nil {
		return nil
	}
	var events []*Event
	for i := range run.PendingQuestions {
		question := &run.PendingQuestions[i]
		if question.TaskID != taskID || question.Status != QuestionStatusOpen {
			continue
		}
		question.Status = QuestionStatusWithdrawn
		events = append(events, newEvent(run.ID, EventQuestionWithdrawn, source, map[string]any{
			"questionId": question.QuestionID,
			"taskId":     question.TaskID,
			"reason":     reason,
		}))
	}
	return events
}

// withdrawRunQuestions 撤回 run 内全部 open 问题（Cancel/终局收口：Run 终止时
// 撤回未解决问题，撤回后 decision → 409）。纯快照变更，落账归调用方。
func withdrawRunQuestions(run *Run, reason, source string) []*Event {
	if run == nil {
		return nil
	}
	var events []*Event
	for i := range run.PendingQuestions {
		question := &run.PendingQuestions[i]
		if question.Status != QuestionStatusOpen {
			continue
		}
		question.Status = QuestionStatusWithdrawn
		events = append(events, newEvent(run.ID, EventQuestionWithdrawn, source, map[string]any{
			"questionId": question.QuestionID,
			"taskId":     question.TaskID,
			"reason":     reason,
		}))
	}
	return events
}

// withdrawQuestionStale 撤回因会话卡消失而过期的问题：watcher 观察到卡不在
// 会话（staleSource=card_gone），或 AnswerQuestion 的 Respond 报过期
// （staleSource=respond_expired）。question_withdrawn（reason=stale，带
// staleSource 便于事后排查）与快照置 withdrawn 单批落账；问题已被并发回答/
// 撤回时 no-op（first-wins）。
func (s *Service) withdrawQuestionStale(runID, questionID, staleSource string) {
	state := s.stateFor(runID)
	state.mu.Lock()
	defer state.mu.Unlock()
	err := s.commitRun(runID, func(fresh *Run) ([]*Event, bool) {
		if terminalRun(fresh.Status) {
			return nil, false // 终局路径已撤回。
		}
		question := findQuestionIn(fresh, questionID)
		if question == nil || question.Status != QuestionStatusOpen {
			return nil, false
		}
		question.Status = QuestionStatusWithdrawn
		return []*Event{newEvent(runID, EventQuestionWithdrawn, "user", map[string]any{
			"questionId":  questionID,
			"taskId":      question.TaskID,
			"reason":      questionWithdrawStale,
			"staleSource": staleSource,
		})}, true
	})
	if err != nil {
		log.Printf("team run %s 过期问题 %s 撤回记账失败: %v", runID, questionID, err)
	}
}

// questionAnswerable 校验问题可被回答（纯函数）：必须 open，且提交版本与登记
// 版本一致（过期版本拒绝并要求刷新，§5.4）。错误文案复用既有哨兵口径——
// ErrQuestionNotOpen / ErrVersionConflict（HTTP 侧 409 映射不变）。
func questionAnswerable(question *PendingQuestion, version uint64) error {
	if question.Status != QuestionStatusOpen {
		return fmt.Errorf("%w: 问题 %s 当前状态 %s", ErrQuestionNotOpen, question.QuestionID, question.Status)
	}
	if version != question.Version {
		return fmt.Errorf("%w: 问题 %s 已过期，请刷新后重试（登记 version=%d，提交 version=%d）",
			ErrVersionConflict, question.QuestionID, question.Version, version)
	}
	return nil
}

// questionMember 解析问题来源任务绑定的成员（答案投递目标）。
func (s *Service) questionMember(run *Run, question *PendingQuestion) *TeamMember {
	if run == nil || question == nil {
		return nil
	}
	task := findTaskIn(run, question.TaskID)
	if task == nil {
		return nil
	}
	return memberOf(s.store.Team(run.TeamID), task.MemberID)
}

// AnswerQuestion 按问题 ID 与版本回答成员问题（§5.4 的 decision 入口）：
//
//   - 幂等：decisionID 必须是 UUID；同 decisionID 重放返回 (最新问题快照,
//     duplicate=true, nil)（§9「重复提交返回 duplicate」），用于不同问题则
//     拒绝（「同一创建请求不能用于不同内容」的同款语义）；
//   - 版本：问题不存在 → ErrNotFound（404）；已回答/已撤回 →
//     ErrQuestionNotOpen（409）；version 与登记时不符 → ErrVersionConflict
//     包装的「问题已过期请刷新」（409）；
//   - 投递：response 原样作为手机端报文经 session.Respond 送达成员会话
//     （permission 类 {optionId}/{cancel:true}、input 类 {action,content}，
//     respondWire 校验；§5.4「答案原样作为适配器工具结果返回，完整会话仍
//     保留在成员原始 session 中」）。过期（ErrRequestExpired 哨兵 + 文案
//     contains 兜底）→ 撤回该问题（withdrawn，reason=stale）+ 409；报文
//     无效（选项无效/格式不正确——不消费请求、卡仍可答）→ 400 且问题保持
//     open；其余错误原样上抛（问题保持 open，可重试）；
//   - 成功：单批 commitRun 落 question_resolved（幂等键=decision 键）+ 快照
//     Status=answered——答案只允许消费一次（§5.4），二次回答 409。
//
// 并发形态（forward.go 的锁形）：Resolve/Respond 是锁外慢 I/O；记账段短暂
// 持有 state.mu 并在锁内复查新鲜快照（Cancel/终局可能在投递期间撤回问题）。
// 投递期间问题记入「回答投递中」（runState.answeringQuestions）：卡随 Respond
// 送达即从会话消失，watcher 这段时间不得按过期撤回，否则答案已送达却记成
// withdrawn 并向用户返回 409。
func (s *Service) AnswerQuestion(runID, questionID string, version uint64, decisionID string, response *jsoncompat.Object) (*PendingQuestion, bool, error) {
	if _, err := uuid.Parse(decisionID); err != nil {
		return nil, false, errors.New("决策标识无效：必须是 UUID")
	}
	if response == nil {
		return nil, false, errors.New("回答内容不能为空")
	}
	run := s.store.Run(runID)
	if run == nil {
		return nil, false, fmt.Errorf("%w: run=%s", ErrNotFound, runID)
	}
	decisionKey := DecisionIdempotencyKey(run.TeamID, run.ID, decisionID)
	// ① 幂等快查（journal 本地磁盘读，锁外）：同 decisionID 重放零副作用。
	if recorded := s.decisionRecorded(run.ID, decisionKey); recorded != nil {
		if payloadString(recorded.Payload, "questionId") != questionID {
			return nil, false, errors.New("同一决策标识不能用于不同内容")
		}
		if fresh := s.store.Run(runID); fresh != nil {
			if question := findQuestionIn(fresh, questionID); question != nil {
				return question.Clone(), true, nil
			}
		}
		return nil, true, nil // 问题条目已被清理的极端窗口：仍按 duplicate 报告。
	}
	// ② 版本与状态初查（锁外；锁内 ④ 复查为准）。
	question := findQuestionIn(run, questionID)
	if question == nil {
		return nil, false, fmt.Errorf("%w: 问题=%s", ErrNotFound, questionID)
	}
	if err := questionAnswerable(question, version); err != nil {
		return nil, false, err
	}
	member := s.questionMember(run, question)
	if member == nil {
		return nil, false, fmt.Errorf("%w: 问题来源任务或成员不存在：%s", ErrNotFound, question.TaskID)
	}
	task := findTaskIn(run, question.TaskID)
	if task == nil {
		return nil, false, fmt.Errorf("%w: 问题来源任务不存在：%s", ErrNotFound, question.TaskID)
	}
	// ③ 投递（锁外慢 I/O：resolver.Resolve 冷探测可达 15s）。
	_, session, resolveErr := s.resolver.Resolve(taskProviderSessionID(s.store.Team(run.TeamID), run, task))
	if session == nil {
		return nil, false, fmt.Errorf("成员会话不可达，回答未送达（问题保持待回答）: %w", resolveErr)
	}
	if question.Kind == QuestionKindSession {
		return nil, false, fmt.Errorf("%w: 该请求需要在成员会话里处理", ErrQuestionInvalidResponse)
	}
	// 投递中标记（直到下面的记账结束才清除）：Respond 送达的瞬间卡就从会话
	// 消失，watcher 这时看到「卡不在 + 问题仍 open」会按过期撤回，答案已送达
	// 却记成 withdrawn、用户拿到 409。observeQuestions 对投递中的问题让路。
	state := s.stateFor(runID)
	state.beginAnswer(questionID)
	defer state.endAnswer(questionID)
	if err := s.respondAgent(session, RequestIDOf(questionID), codexDecisionResponse(question.Method, response)); err != nil {
		expired, invalid := classifyRespondError(err)
		switch {
		case expired:
			// 卡已消失（在别处被回答/回合结束清理/会话回收）：登记随之撤回。
			s.withdrawQuestionStale(runID, questionID, questionStaleRespondExpired)
			return nil, false, ErrQuestionExpired
		case invalid:
			return nil, false, fmt.Errorf("%w: %v", ErrQuestionInvalidResponse, err)
		}
		return nil, false, fmt.Errorf("回答投递失败（问题保持待回答）: %w", err)
	}
	// ④ 记账（state.mu；入锁后复查新鲜快照）。
	state.mu.Lock()
	defer state.mu.Unlock()
	resolved := (*PendingQuestion)(nil)
	checkErr := error(nil)
	err := s.commitRun(runID, func(fresh *Run) ([]*Event, bool) {
		resolved = nil
		checkErr = nil
		if terminalRun(fresh.Status) {
			checkErr = fmt.Errorf("%w: 运行已结束，问题已撤回", ErrQuestionNotOpen)
			return nil, false
		}
		current := findQuestionIn(fresh, questionID)
		if current == nil {
			checkErr = fmt.Errorf("%w: 问题=%s", ErrNotFound, questionID)
			return nil, false
		}
		if err := questionAnswerable(current, version); err != nil {
			checkErr = err
			return nil, false
		}
		current.Status = QuestionStatusAnswered
		event := newEvent(fresh.ID, EventQuestionResolved, "user", map[string]any{
			"questionId": questionID,
			"taskId":     current.TaskID,
			"answerHead": truncateRunes(string(jsoncompat.EncodeCompact(response)), answerHeadRunes),
		})
		event.IdempotencyKey = decisionKey
		resolved = current.Clone()
		return []*Event{event}, true
	})
	if err != nil {
		return nil, false, err
	}
	if resolved == nil {
		if checkErr == nil {
			checkErr = ErrQuestionNotOpen // 防御：闭包未落账也未置错。
		}
		return nil, false, checkErr
	}
	return resolved, false, nil
}

// decisionRecorded 返回 journal 里该决策键的问题回答记账事件（无则 nil；
// forwardRecorded 的同款读法）。决策是低频用户操作，全量重放扫描可接受。
func (s *Service) decisionRecorded(runID, idempotencyKey string) *Event {
	events, err := s.journal.Replay()
	if err != nil {
		return nil
	}
	for _, event := range events {
		if event == nil || event.RunID != runID || event.Type != EventQuestionResolved {
			continue
		}
		if event.IdempotencyKey == idempotencyKey {
			return event
		}
	}
	return nil
}

// classifyRespondError 把 session.Respond 的错误分成三类：expired——问题卡已
// 消失（ErrRequestExpired 哨兵 errors.Is + 文案 contains 兜底，防 Process.
// Respond 下层错误串形态变化）；invalid——报文未过会话校验（「请选择有效的
// 选项」/「请求回应格式不正确」：请求未被消费、卡仍可答）；其余（会话关闭、
// 进程退出等瞬态）两者皆非，问题保持 open 交上层按可重试处理。
func classifyRespondError(err error) (expired, invalid bool) {
	if err == nil {
		return false, false
	}
	if errors.Is(err, acpruntime.ErrRequestExpired) || errors.Is(err, ErrQuestionExpired) {
		return true, false
	}
	switch message := err.Error(); {
	case strings.Contains(message, "请求已过期"):
		return true, false
	case strings.Contains(message, "请选择有效的选项"), strings.Contains(message, "请求回应格式不正确"):
		return false, true
	}
	return false, false
}
