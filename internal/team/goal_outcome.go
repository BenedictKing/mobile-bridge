package team

// 目标评估与执行生命周期独立；全部 Task 正常结束不能代替原始目标的确认。
import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const EventGoalReviewed = "goal_reviewed"

type GoalScope struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Hash string `json:"hash"`
}

type GoalCheck struct {
	Requirement string `json:"requirement"`
	// Reason 是固定文案（前端按词条翻译）；涉及具体审查任务时任务 ID 放在 TaskID，不拼进句子。
	Reason string `json:"reason,omitempty"`
	TaskID string `json:"taskId,omitempty"`
	Status string `json:"status"`
}

type GoalCriterion struct {
	ID           string            `json:"id"`
	Text         string            `json:"text"`
	State        string            `json:"state"`
	EvidenceRefs []GoalEvidenceRef `json:"evidenceRefs,omitempty"`
}

type GoalEvidenceRef struct {
	Kind       string `json:"kind"`
	RunID      string `json:"runId"`
	TaskID     string `json:"taskId,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	TurnID     string `json:"turnId,omitempty"`
	BundleHash string `json:"bundleHash"`
}

func goalEvidenceRefs(run *Run) []GoalEvidenceRef {
	hash := GoalEvidenceHash(run)
	refs := []GoalEvidenceRef{{Kind: "user_assessment", RunID: run.ID, BundleHash: hash}}
	if result := FinalGoalResult(run); result != nil && result.TaskID != "" {
		refs = append(refs, GoalEvidenceRef{Kind: "task_result", RunID: run.ID, TaskID: result.TaskID, Attempt: result.Attempt, SessionID: result.SessionID, TurnID: result.TurnID, BundleHash: hash})
	}
	return refs
}

type GoalContract struct {
	Revision        uint64          `json:"revision"`
	DeliverableKind string          `json:"deliverableKind"`
	Criteria        []GoalCriterion `json:"criteria"`
	Verify          GoalCheck       `json:"verify"`
	Review          GoalCheck       `json:"review"`
}

type GoalRecord struct {
	Scope         GoalScope         `json:"scope"`
	Contract      GoalContract      `json:"contract"`
	EvidenceHash  string            `json:"evidenceHash,omitempty"`
	WorkspaceHead string            `json:"workspaceHead,omitempty"`
	WorkspaceDiff string            `json:"workspaceDiff,omitempty"`
	AssessedBy    string            `json:"assessedBy,omitempty"`
	AssessedAt    time.Time         `json:"assessedAt,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Closed        bool              `json:"closed,omitempty"`
	Operations    map[string]string `json:"operations,omitempty"`
}

type GoalResultRef struct {
	TaskID         string `json:"taskId"`
	Attempt        int    `json:"attempt"`
	SubmissionID   string `json:"submissionId,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	TurnID         string `json:"turnId,omitempty"`
	Text           string `json:"text"`
	Truncated      bool   `json:"truncated"`
	IncludesShared bool   `json:"includesShared,omitempty"`
}

type GoalWorkspaceChange struct {
	ConfirmedHead string `json:"confirmedHead,omitempty"`
	ConfirmedDiff string `json:"confirmedDiff,omitempty"`
	CurrentHead   string `json:"currentHead,omitempty"`
	CurrentDiff   string `json:"currentDiff,omitempty"`
	Reason        string `json:"reason"`
}

type GoalOutcome struct {
	SchemaVersion   int       `json:"schemaVersion"`
	ExecutionStatus string    `json:"executionStatus"`
	Scope           GoalScope `json:"scope"`
	Status          string    `json:"status"`
	Label           string    `json:"label"`
	Reason          string    `json:"reason"`
	// StopReason 是未正常完成的 Run 的原始停止原因，与 Reason 分开：Reason 保持固定文案
	// 可翻译，停止原因由前端按 Run 停止原因同一口径展示，也避免 Run 页页头重复显示。
	StopReason      string               `json:"stopReason,omitempty"`
	Contract        GoalContract         `json:"contract"`
	EvidenceHash    string               `json:"evidenceHash"`
	Result          *GoalResultRef       `json:"result,omitempty"`
	AssessedBy      string               `json:"assessedBy,omitempty"`
	AssessedAt      time.Time            `json:"assessedAt,omitempty"`
	CanConfirm      bool                 `json:"canConfirm"`
	Closed          bool                 `json:"closed,omitempty"`
	WorkspaceChange *GoalWorkspaceChange `json:"workspaceChange,omitempty"`
}

func GoalOutcomeLabel(status string) string {
	switch status {
	case "unassessed":
		return "尚未评估"
	case "pending_verification":
		return "待验证"
	case "pending_confirmation":
		return "结果待确认"
	case "partial":
		return "部分达成"
	case "unsatisfied":
		return "未达成"
	case "satisfied":
		return "目标已达成"
	case "cancelled":
		return "已取消"
	default:
		return ""
	}
}

func goalHash(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func NewGoalScope(id, text string) GoalScope {
	return GoalScope{ID: id, Text: text, Hash: goalHash([]string{id, text})}
}

// RunGoalScope 包含本轮追加的原始输入；后续反馈不能静默沿用旧确认。
func RunGoalScope(run *Run) GoalScope {
	return NewGoalScope("run", RunGoalScopeText(run))
}

// RunGoalScopeText 是 Run 目标加本轮追加的用户原始输入（按追加顺序）。
func RunGoalScopeText(run *Run) string {
	texts := []string{run.Goal}
	for _, task := range run.Tasks {
		if isUserInputTask(&task) {
			texts = append(texts, task.Prompt)
		}
	}
	return strings.Join(texts, "\n\n")
}

// isUserInputTask 判定任务是否承载用户在 Run 内追加的聊天输入。
func isUserInputTask(task *Task) bool {
	return strings.HasPrefix(task.ID, "input-") && task.ExecutionContext == ExecutionContextLeadControl
}

// GoalEvidenceHash 不包含评估记录或 Run.Version，重复确认不改变证据身份。
func GoalEvidenceHash(run *Run) string {
	legacy := struct {
		Status    string
		Tasks     []Task
		Verify    *VerifyResult
		Command   []string
		Questions []PendingQuestion
		Actions   []Action
	}{run.ID + ":" + run.Status, run.Tasks, run.Verify, run.VerifyCommand, run.PendingQuestions, run.PendingActions}
	if run.Swarm == nil {
		return goalHash(legacy)
	}
	return goalHash(struct {
		Legacy any
		Swarm  any
	}{legacy, swarmEvidenceIdentity(run)})
}

func FinalGoalResult(run *Run) *GoalResultRef {
	if run.Planning != nil && len(run.Planning.Checks) > 0 {
		for i := len(run.Tasks) - 1; i >= 0; i-- {
			task := &run.Tasks[i]
			if task.GoalFeedback && task.Status == TaskCompleted {
				text := goalPlanningSummary(run.Planning)
				if readable := ResultDisplayText(task.Result); readable != "" {
					text += "\n" + readable
				}
				ref := &GoalResultRef{TaskID: task.ID, Text: truncateRunes(text, 12000), Truncated: len([]rune(text)) > 12000, Attempt: task.Attempt, SubmissionID: task.SubmissionID}
				if detail := task.ResultDetail; detail != nil {
					ref.SessionID, ref.TurnID = detail.SessionID, detail.TurnID
				}
				return ref
			}
		}
	}
	var candidates []*Task
	var reduction *Task
	previews := map[string]bool{}
	for _, action := range run.PendingActions {
		if action.Type == ActionTypeDelegate || action.Type == ActionTypeRequestContext {
			previews[firstNonEmpty(action.ProposalTaskID, action.SourceTaskID)] = true
		}
	}
	for i := range run.Tasks {
		task := &run.Tasks[i]
		text := task.Result
		if task.ResultDetail != nil && text == "" {
			text = task.ResultDetail.Result
		}
		isReview := task.Review != nil && *task.Review || task.ResultDetail != nil && task.ResultDetail.ReviewVerdict != ""
		if task.Status != TaskCompleted || task.IssueClassificationOnly || isReview || strings.TrimSpace(ResultDisplayText(text)) == "" {
			continue
		}
		if !task.Reduction && (task.ExecutionContext == ExecutionContextLeadControl && previews[task.ID] || strings.HasPrefix(task.ID, actionRepairPrefix)) {
			continue // 派发预览、协议纠错不属于交付结果。
		}
		candidates = append(candidates, task)
		if task.Reduction {
			reduction = task
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	selected := candidates[0]
	if reduction != nil && reduction == candidates[len(candidates)-1] {
		selected = reduction
	} else if len(candidates) > 1 {
		ref := &GoalResultRef{}
		texts := []string{}
		for _, task := range candidates {
			text := task.Result
			if task.ResultDetail != nil {
				if text == "" {
					text = task.ResultDetail.Result
				}
				ref.Truncated = ref.Truncated || task.ResultDetail.Truncated
			}
			texts = append(texts, task.ID+"："+ResultDisplayText(text))
		}
		ref.Text = strings.Join(texts, "\n\n")
		if len([]rune(ref.Text)) > 12000 {
			ref.Text = truncateRunes(ref.Text, 12000)
			ref.Truncated = true
		}
		return ref
	}
	ref := &GoalResultRef{TaskID: selected.ID, Attempt: selected.Attempt, SubmissionID: selected.SubmissionID, Text: ResultDisplayText(selected.Result)}
	if detail := selected.ResultDetail; detail != nil {
		ref.SessionID, ref.TurnID, ref.Truncated = detail.SessionID, detail.TurnID, detail.Truncated
		if ref.Text == "" {
			ref.Text = ResultDisplayText(detail.Result)
		}
	}
	return ref
}

func DefaultGoalContract(scope GoalScope) GoalContract {
	return GoalContract{Revision: 1, DeliverableKind: "result",
		Criteria: []GoalCriterion{{ID: "original", Text: scope.Text, State: "unknown"}},
		Verify:   GoalCheck{Requirement: "auto", Status: "not_configured"},
		Review:   GoalCheck{Requirement: "auto", Status: "not_configured"}}
}

// 旧记录中未填写的配置按自动处理；显式约定和原始完成条件保持不变。
func automaticGoalContract(contract GoalContract) GoalContract {
	if contract.DeliverableKind == "" || contract.DeliverableKind == "unspecified" {
		contract.DeliverableKind = "result"
	}
	if contract.Verify.Requirement == "" || contract.Verify.Requirement == "unspecified" {
		contract.Verify.Requirement = "auto"
	}
	if contract.Review.Requirement == "" || contract.Review.Requirement == "unspecified" {
		contract.Review.Requirement = "auto"
	}
	return contract
}

// 同一被审任务集合的新审查可取代旧审查；不同分支的失败不能被另一条通过覆盖。
func goalReviewTasks(run *Run, teamRow *Team) []*Task {
	var selected []*Task
	positions := map[string]int{}
	for i := range run.Tasks {
		task := &run.Tasks[i]
		if !IsReviewTask(teamRow, task) {
			continue
		}
		if swarmReviewArtifact(run, task.ID) != nil {
			continue
		}
		refs := append([]string(nil), task.ReviewOf...)
		sort.Strings(refs)
		key := task.MemberID + "|" + strings.Join(refs, "|")
		if index, exists := positions[key]; exists {
			selected[index] = task
		} else {
			positions[key] = len(selected)
			selected = append(selected, task)
		}
	}
	return selected
}

func goalCheckEvidence(run *Run, teamRow *Team, contract GoalContract) (GoalCheck, GoalCheck) {
	verify, review := contract.Verify, contract.Review
	verify.Status, review.Status = "not_configured", "not_configured"
	if len(run.VerifyCommand) > 0 || run.Verify != nil {
		verify.Requirement = "required" // 既有验证约定不能通过确认界面降级。
		verify.Status = "pending"
	}
	if run.Verify != nil {
		verify.Status = run.Verify.ExitStatus()
		if verify.Status == "unknown" {
			verify.Reason = strings.TrimSpace(run.Verify.OutputHead)
			if verify.Reason == "" {
				verify.Reason = "验证命令未给出退出码，请检查工作目录、命令启动环境和超时设置"
			}
		}
		if verify.Requirement == "required" && verify.Status == "passed" && (run.Verify.HeadRevision == "" || run.Verify.DiffHash == "") {
			verify.Status = "unknown"
		}
	}
	priority := map[string]int{"not_configured": 0, "passed": 1, "pending": 2, "unknown": 3, "stale": 4, "failed": 5}
	reviews := goalReviewTasks(run, teamRow)
	if len(reviews) > 0 {
		review.Requirement = "required"
	}
	for _, task := range reviews {
		status, reason := "pending", ""
		if task.Status == TaskCompleted {
			status, reason = "unknown", "审查没有给出明确结论"
			if task.ResultDetail != nil && task.ResultDetail.ReviewVerdict != "" {
				status, reason = task.ResultDetail.ReviewVerdict, ""
				if status == ReviewVerdictFailed {
					reason = "审查未通过"
				}
			}
		} else if terminalTask(task.Status) {
			status, reason = "failed", "审查未正常结束"
		}
		if task.ReviewVerdictStale {
			status, reason = "stale", "审查结论已因后续写入过期，需要重新审查"
		}
		// 通过结论必须绑定派发时的工作区版本，否则无法确认它对应当前内容。
		// 未声明 reviewOf 的审查在派发时绑定全工作区，同样有效。
		if review.Requirement == "required" && status == "passed" && (task.HeadRevision == "" || task.DiffHash == "") {
			status, reason = "unknown", "审查未绑定工作区版本（工作区需为 git 仓库），无法确认结论对应当前内容，需要重新审查"
		}
		if priority[status] > priority[review.Status] {
			review.Status = status
			review.Reason, review.TaskID = reason, ""
			if reason != "" {
				review.TaskID = task.ID
			}
		}
	}
	return verify, review
}

// EvaluateGoal 是所有 API 和界面共用的纯判定。缺记录的旧 Run 保守投影，绝不补造通过事实。
func EvaluateGoal(run *Run, teamRow *Team, scope GoalScope) GoalOutcome {
	return evaluateGoal(run, teamRow, scope, nil, false)
}

// EvaluateIssueGoal 使用事项级契约和用户结论，当前 Run 只提供该事项与共享任务的证据。
func EvaluateIssueGoal(issue *Issue, run *Run, inputs []*TeamInput, teamRow *Team, scope GoalScope, record *GoalRecord) GoalOutcome {
	scoped, attribution := RunForIssue(issue, run, inputs)
	out := evaluateGoal(scoped, teamRow, scope, record, record != nil)
	if out.Result == nil {
		return out
	}
	if out.Result.TaskID != "" {
		out.Result.IncludesShared = attribution.ContainsShared(out.Result.TaskID)
		return out
	}
	for i := range scoped.Tasks {
		task := &scoped.Tasks[i]
		text := task.Result
		if task.ResultDetail != nil && text == "" {
			text = task.ResultDetail.Result
		}
		isReview := task.Review != nil && *task.Review || task.ResultDetail != nil && task.ResultDetail.ReviewVerdict != ""
		if attribution.ContainsShared(task.ID) && task.Status == TaskCompleted && !task.IssueClassificationOnly && !isReview && strings.TrimSpace(ResultDisplayText(text)) != "" {
			out.Result.IncludesShared = true
			break
		}
	}
	return out
}

func goalRecordForScope(record *GoalRecord, scope GoalScope) *GoalRecord {
	record = cloneGoalRecord(record)
	if record == nil || record.Scope.Hash == scope.Hash {
		return record
	}
	record.Scope = scope
	if len(record.Contract.Criteria) > 0 && record.Contract.Criteria[0].ID == "original" {
		record.Contract.Criteria[0].Text = scope.Text
	}
	for i := range record.Contract.Criteria {
		record.Contract.Criteria[i].State = "unknown"
		record.Contract.Criteria[i].EvidenceRefs = nil
	}
	record.EvidenceHash = ""
	record.WorkspaceHead = ""
	record.WorkspaceDiff = ""
	record.AssessedBy = ""
	record.AssessedAt = time.Time{}
	record.Reason = ""
	record.Closed = false
	return record
}

func evaluateGoal(run *Run, teamRow *Team, scope GoalScope, issueRecord *GoalRecord, preserveAssessment bool) GoalOutcome {
	out := GoalOutcome{SchemaVersion: 1, ExecutionStatus: run.Status, Scope: scope, Status: "unassessed", Reason: "尚无可查看的最终结果。",
		Contract: DefaultGoalContract(scope), EvidenceHash: GoalEvidenceHash(run), Result: FinalGoalResult(run)}
	record := run.Goals[scope.ID]
	if issueRecord != nil {
		record = goalRecordForScope(issueRecord, scope)
	}
	if record != nil && record.Scope.Hash == scope.Hash {
		out.Contract = record.Contract
		out.Contract.Criteria = append([]GoalCriterion(nil), record.Contract.Criteria...)
	}
	out.Contract = automaticGoalContract(out.Contract)
	out.Contract = withSwarmCriteria(run, scope, out.Contract)
	out.Contract.Verify, out.Contract.Review = goalCheckEvidence(run, teamRow, out.Contract)
	if run.Status == RunCompleted && out.Result == nil {
		for _, action := range run.PendingActions {
			if action.Type == ActionTypeDelegate && action.Status == ActionStatusRejected {
				out.Reason = "本轮派发提议未执行，没有可验收的交付结果。"
				break
			}
		}
	}
	if run.Status == RunCancelled && !preserveAssessment {
		out.Status, out.Label, out.Reason = "cancelled", GoalOutcomeLabel("cancelled"), "本次执行已取消，已有结果保留。"
		out.StopReason = run.StopReason
		// 已取消的执行也可以关闭追踪：关闭事实要如实展示，不被「已取消」盖掉。
		if record != nil && record.Closed && record.Scope.Hash == scope.Hash && record.EvidenceHash == out.EvidenceHash {
			out.Closed, out.AssessedBy, out.AssessedAt, out.Label = true, record.AssessedBy, record.AssessedAt, "已关闭"
			if record.Reason != "" {
				out.Reason = record.Reason
			}
		}
		return out
	}
	blocked := run.Status != RunCompleted
	for _, task := range run.Tasks {
		if task.Status == TaskOutcomeUnknown {
			blocked = true
		}
	}
	for _, question := range run.PendingQuestions {
		if question.Status == QuestionStatusOpen {
			blocked = true
		}
	}
	if out.Result != nil && run.Status == RunCompleted {
		out.Status, out.Reason = "pending_confirmation", "本轮执行已结束，请查看最终结果并核对原始要求。"
	}
	for _, check := range []GoalCheck{out.Contract.Verify, out.Contract.Review} {
		if check.Requirement == "required" && check.Status != "passed" {
			out.Status, out.Reason = "pending_verification", "必要的验证或审查尚未有效通过。"
			blocked = true
		}
	}
	out.CanConfirm = !blocked && out.Result != nil
	if run.Swarm != nil && !swarmRunPassed(run) {
		blocked = true
		out.CanConfirm = false
		out.Status = "pending_verification"
		out.Reason = "Swarm 候选的必要检查尚未有效通过。"
	}
	if run.Status != RunCompleted {
		// 未正常完成的执行不能沿用「请核对最终结果」「检查未通过」这类完成态文案。
		out.Reason = executionGoalReason(run)
		out.StopReason = run.StopReason
	}
	if record != nil && record.Scope.Hash == scope.Hash && (preserveAssessment || record.EvidenceHash == out.EvidenceHash) {
		out.AssessedBy, out.AssessedAt, out.Closed = record.AssessedBy, record.AssessedAt, record.Closed
		if record.AssessedBy == "user" {
			met, unmet, unknown := 0, 0, 0
			for _, criterion := range record.Contract.Criteria {
				switch criterion.State {
				case "met":
					met++
				case "unmet":
					unmet++
				default:
					unknown++
				}
			}
			if met > 0 && unmet+unknown > 0 {
				out.Status, out.Reason = "partial", record.Reason
			} else if unmet > 0 {
				out.Status, out.Reason = "unsatisfied", record.Reason
			} else if met > 0 && unknown+unmet == 0 && (preserveAssessment || out.CanConfirm) {
				out.Status, out.Reason = "satisfied", record.Reason
			}
		}
	} else {
		for i := range out.Contract.Criteria {
			out.Contract.Criteria[i].State = "unknown"
			out.Contract.Criteria[i].EvidenceRefs = nil
		}
		if record != nil {
			out.Reason = "目标或执行证据已变化，请重新核对结果。"
		}
	}
	// 规划投影：Run 范围用规划验收条件替换表单；Issue 范围保留自己的条件，
	// 但同样服从「规划未完成不能确认」——同一个 Run 的两张卡不再一张「尚未
	// 评估」、另一张「结果待确认」且可确认。用户已作出的结论不被覆盖。
	runScope := scope.ID == "run" && record == nil
	issueScope := scope.ID != "run" && out.AssessedBy != "user"
	if run.Planning != nil && (runScope || issueScope && len(run.Planning.Criteria) > 0) {
		if runScope {
			out.Contract.Criteria = nil
			for _, criterion := range run.Planning.Criteria {
				projected := GoalCriterion{ID: criterion.ID, Text: criterion.Text, State: "unknown"}
				for _, check := range run.Planning.Checks {
					if check.ID == criterion.ID {
						projected.State = check.State
					}
				}
				out.Contract.Criteria = append(out.Contract.Criteria, projected)
			}
		}
		if len(run.Planning.Criteria) == 0 {
			out.Contract.Criteria = DefaultGoalContract(scope).Criteria
		} else if run.Planning.Status != "complete" {
			out.CanConfirm = false
			if run.Status != RunCancelled {
				if out.Status != "pending_verification" {
					out.Status = plannedProgressStatus(run.Planning, out.Contract.Criteria, runScope)
				}
				out.Reason = "目标尚未完成，执行后将继续评估缺口。"
				// 停靠或非完成终局不会再自动评估：改说执行状态，真实原因随 StopReason 展示。
				if (run.Status == RunWaitingInput || terminalRun(run.Status) && run.Status != RunCompleted) && run.StopReason != "" {
					out.Reason = executionGoalReason(run)
				}
			}
		} else if out.CanConfirm {
			out.Status, out.AssessedBy, out.Reason = "satisfied", "lead", "规划验收条件均已有完成证据。"
		}
	}
	out.Label = GoalOutcomeLabel(out.Status)
	if run.Swarm != nil && !swarmRunPassed(run) && out.Status == "satisfied" {
		out.Status = "pending_verification"
		out.Label = GoalOutcomeLabel(out.Status)
		out.Reason = "原确认已保留，当前候选的必要检查尚未有效通过。"
		out.CanConfirm = false
	}
	if out.Closed {
		out.Label = "已关闭"
		out.Reason = record.Reason
		out.CanConfirm = false
	}
	return out
}

// plannedProgressStatus 是规划未完成时结果卡的进度状态。Run 范围按规划检查；
// Issue 范围只看本事项自己的条件——规划检查覆盖整条 Run，别的事项已满足的条件
// 不能把本事项标成「部分达成」。
func plannedProgressStatus(planning *GoalPlanningState, criteria []GoalCriterion, runScope bool) string {
	met, unmet := 0, 0
	if runScope {
		for _, check := range planning.Checks {
			if check.State == "met" {
				met++
			} else {
				unmet++
			}
		}
	} else {
		for _, criterion := range criteria {
			switch criterion.State {
			case "met":
				met++
			case "unmet":
				unmet++
			}
		}
	}
	switch {
	case met > 0:
		return "partial"
	case unmet > 0:
		return "unsatisfied"
	default:
		return "unassessed"
	}
}

// executionGoalReason 按执行状态说明结果为什么暂不能核对：未结束的说明在等待，
// 未正常完成的说明已有结果保留和后续出口（团队聊天续做或关闭追踪）。只返回固定
// 文案以便前端翻译；具体停止原因由 GoalOutcome.StopReason 单独携带。
func executionGoalReason(run *Run) string {
	if !terminalRun(run.Status) {
		if run.Status == RunWaitingInput && run.StopReason != "" {
			return "执行等待处理，处理后再核对结果。"
		}
		return "执行尚未结束，结束后再核对结果。"
	}
	return "本次执行未正常完成，已有结果保留；可在团队聊天发送补充需求继续，或关闭追踪。"
}

func cloneGoalRecord(record *GoalRecord) *GoalRecord {
	if record == nil {
		return nil
	}
	raw, _ := json.Marshal(record)
	var copy GoalRecord
	_ = json.Unmarshal(raw, &copy)
	return &copy
}

func sortedGoalIDs(goals map[string]*GoalRecord) []string {
	ids := make([]string, 0, len(goals))
	for id := range goals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func goalPayload(record *GoalRecord) map[string]any {
	raw, _ := json.Marshal(record)
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	return payload
}

func decodeGoalRecord(value any) *GoalRecord {
	raw, err := json.Marshal(treeToGo(value))
	if err != nil {
		return nil
	}
	var record GoalRecord
	if json.Unmarshal(raw, &record) != nil || record.Scope.ID == "" {
		return nil
	}
	return &record
}

func validateGoalContract(contract GoalContract, scope GoalScope) error {
	switch contract.DeliverableKind {
	case "result", "answer", "investigation", "change", "operation":
	default:
		return fmt.Errorf("请选择交付类型")
	}
	if len(contract.Criteria) < 1 || len(contract.Criteria) > 20 || contract.Criteria[0].ID != "original" || contract.Criteria[0].Text != scope.Text {
		return fmt.Errorf("完成条件必须保留完整原始要求，且不超过 20 项")
	}
	seen := map[string]bool{}
	for _, criterion := range contract.Criteria {
		if criterion.ID == "" || len(criterion.ID) > 100 || seen[criterion.ID] || strings.TrimSpace(criterion.Text) == "" || criterion.ID != "original" && len([]rune(criterion.Text)) > 10000 {
			return fmt.Errorf("完成条件标识应唯一，内容应为 1–10000 字")
		}
		seen[criterion.ID] = true
	}
	for _, check := range []GoalCheck{contract.Verify, contract.Review} {
		if len([]rune(check.Reason)) > 2000 {
			return fmt.Errorf("检查原因不能超过 2000 字")
		}
		if check.Requirement != "auto" && check.Requirement != "required" && check.Requirement != "not_required" {
			return fmt.Errorf("请明确验证和审查要求")
		}
		if check.Requirement == "not_required" && strings.TrimSpace(check.Reason) == "" {
			return fmt.Errorf("不需要检查时请说明原因")
		}
	}
	return nil
}
