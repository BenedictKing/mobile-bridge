package team

import (
	"fmt"
	"log"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const maxFailureTriages = 2

// ensureFailureTriageLocked 在确定性失败终局前补一次 Lead 分诊。
// 返回 true 表示已补任务或记账需重试，调用方不得按旧快照 fold。
//
// 授权口径（2026-12-03 评审定案）：AutoDispatch 是唯一闸门，不再要求
// run.AutoPlan。自动派发本来就在管「Lead 的改派意图是否自动执行」，显式计划
// 与自动规划使用同一授权，避免两个开关表达同一件事；AutoDispatch=false
// （默认）时显式计划失败仍直接终局报告，不替用户改计划。分诊只改派执行成员
// 与任务说明，保留原任务 ID、依赖与目标，最多 maxFailureTriages 次。
func (s *Service) ensureFailureTriageLocked(state *runState, run *Run) bool {
	team := s.store.Team(run.TeamID)
	if team == nil || team.LeadID == "" || !policyOf(team).AutoDispatch {
		return false
	}
	failed := failureTriageCandidate(run, team)
	if failed == nil || countFailureTriages(run) >= maxFailureTriages {
		return false
	}
	if len(run.Tasks) >= policyOf(team).MaxTasksPerRun || len(triageMembers(team, failed.MemberID)) == 0 {
		return false
	}
	task := buildFailureTriageTask(run, team, failed)
	taskID := task.ID
	err := s.commitRun(run.ID, func(fresh *Run) ([]*Event, bool) {
		if terminalRun(fresh.Status) || findTaskIn(fresh, taskID) != nil {
			return nil, false
		}
		fresh.Tasks = append(fresh.Tasks, task)
		event := newEvent(fresh.ID, EventTaskPlanned, "triage", map[string]any{
			"taskId": task.ID, "memberId": task.MemberID, "instructionsHead": task.InstructionsHead,
			"prompt": task.Prompt, "triageFor": task.TriageFor,
			"executionContext": task.ExecutionContext,
		})
		event.IdempotencyKey = "team:" + fresh.TeamID + ":run:" + fresh.ID + ":triage:" + taskID
		return []*Event{event}, true
	})
	if err != nil {
		log.Printf("team run %s 失败分诊任务记账失败，下轮重试: %v", run.ID, err)
	}
	return true
}

// leadControlActionsAllowed 报告 Lead 任务是否走 team-actions 控制协议：
// AutoPlan Run 的控制任务（§5.1），或任意 Run 的失败分诊任务——分诊是网关
// 在 AutoDispatch 授权下主动创建的改派回合，显式计划也需要解析格式与协议
// 注入。普通显式计划 Lead 任务保持原语义，不产生团队动作。
func leadControlActionsAllowed(run *Run, task *Task) bool {
	return run != nil && task != nil && (run.AutoPlan || task.TriageFor != "")
}

func failureTriageCandidate(run *Run, team *Team) *Task {
	for _, task := range sortTasksByOrdinal(run.Tasks) {
		if task.Status == TaskFailed && task.MemberID != team.LeadID && task.TriageFor == "" {
			return findTaskIn(run, task.ID)
		}
	}
	return nil
}

func countFailureTriages(run *Run) int {
	count := 0
	for _, task := range run.Tasks {
		if task.TriageFor != "" {
			count++
		}
	}
	return count
}

func buildFailureTriageTask(run *Run, team *Team, failed *Task) Task {
	ordinal := 0
	for _, task := range run.Tasks {
		if task.Ordinal > ordinal {
			ordinal = task.Ordinal
		}
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "团队成员任务失败，请进行第 %d 次失败分诊（最多 %d 次）。\n", countFailureTriages(run)+1, maxFailureTriages)
	fmt.Fprintf(&prompt, "原任务 ID：%s\n失败成员：%s\n错误摘要：%s\n原任务说明：%s\n",
		failed.ID, failed.MemberID, truncateRunes(failed.Error, 1000), truncateRunes(failed.Prompt, 1000))
	prompt.WriteString("当前可接手成员：\n")
	for _, member := range triageMembers(team, failed.MemberID) {
		name := strings.Join(strings.Fields(member.Name), " ")
		if name == "" {
			name = member.ID
		}
		fmt.Fprintf(&prompt, "- id=%s · name=%s · agent=%s\n", member.ID, truncateRunes(name, 120), member.AgentKind)
	}
	fmt.Fprintf(&prompt, "请只输出一个 delegate 动作：sourceTaskId 使用本分诊任务 ID %q，member 从上述成员中选择，task 写明接手后要重做的内容。", "lead-triage-"+fmt.Sprint(countFailureTriages(run)+1))
	if failed.WorkflowID != "" {
		fmt.Fprintf(&prompt, "workflowId 必须保留为 %q。", failed.WorkflowID)
	}
	prompt.WriteString("不要输出 summarize，不要把失败成员当作唯一候选；改派会保留原任务 ID 与依赖关系。")
	text := prompt.String()
	task := Task{
		ID: fmt.Sprintf("lead-triage-%d", countFailureTriages(run)+1), MemberID: team.LeadID,
		Prompt: text, Ordinal: ordinal + 1, WriteLock: TaskWriteLockNone, WorkspaceMode: WorkspaceShared,
		Status: TaskPlanned, InstructionsHead: InstructionsHead(text), TriageFor: failed.ID,
		ExecutionContext: ExecutionContextLeadControl,
	}
	task.InputHash = InputHashFor(&task, PolicyDigest(team.Policy), "")
	return task
}

func triageMembers(team *Team, failedMemberID string) []TeamMember {
	members := []TeamMember{}
	for _, member := range team.Members {
		if member.Enabled && member.ID != failedMemberID {
			members = append(members, member)
		}
	}
	return members
}

// failureRetriageTarget 识别分诊 Lead 发出的改派动作及其原失败任务。
func failureRetriageTarget(run *Run, action *Action) (*Task, bool) {
	if action == nil || action.Type != ActionTypeDelegate {
		return nil, false
	}
	source := findTaskIn(run, action.SourceTaskID)
	if source == nil || source.TriageFor == "" {
		return nil, false
	}
	return findTaskIn(run, source.TriageFor), true
}

func applyRetriage(run *Run, target *Task, action *Action, leadID string) []*Event {
	applyTaskRetryAssignment(target, newRetriageAssignment(target, action, leadID, run.ID))
	events := []*Event{retriageActionEvent(target, action, run, true)}
	recovered := map[string]bool{target.ID: true}
	for _, ordered := range sortTasksByOrdinal(run.Tasks) {
		if ordered.Status != TaskStopped || ordered.StopReason != "依赖分支已终止，任务不再执行" {
			continue
		}
		blockedByBranch := false
		for _, dependency := range ordered.DependsOn {
			blockedByBranch = blockedByBranch || recovered[dependency]
		}
		if !blockedByBranch {
			continue
		}
		task := findTaskIn(run, ordered.ID)
		next := task.Attempt + 1
		if next < firstAttempt {
			next = firstAttempt
		}
		applyTaskRetryAssignment(task, taskRetryAssignment{attempt: next})
		recovered[task.ID] = true
		events = append(events, retriageActionEvent(task, action, run, false))
	}
	return events
}

func retriageActionEvent(task *Task, action *Action, run *Run, reassigned bool) *Event {
	payload := map[string]any{
		"taskId": task.ID, "attempt": jsoncompat.Num(task.Attempt), "outcome": "lead_triage",
		"round": jsoncompat.Num(action.Round), "actionKey": action.ActionKey,
	}
	if reassigned {
		payload["memberId"] = task.MemberID
		payload["prompt"] = task.Prompt
		payload["instructionsHead"] = task.InstructionsHead
		payload["writeLock"] = task.WriteLock
		payload["executionContext"] = task.ExecutionContext
		if task.WorkflowID != "" {
			payload["executionThreadId"] = task.ExecutionThreadID
		}
	}
	event := newEvent(run.ID, EventTaskRetryScheduled, "triage", payload)
	event.IdempotencyKey = actionExecutionKey(run.TeamID, run.ID, action.ActionKey)
	if !reassigned {
		event.IdempotencyKey += ":" + task.ID
	}
	return event
}

type taskRetryAssignment struct {
	attempt           int
	memberID          string
	prompt            string
	instructionsHead  string
	writeLock         string
	executionContext  string
	executionThreadID string
}

func newRetriageAssignment(task *Task, action *Action, leadID, runID string) taskRetryAssignment {
	next := task.Attempt + 1
	if next < firstAttempt {
		next = firstAttempt
	}
	writeLock := action.WriteLock
	if writeLock != TaskWriteLockExclusive && writeLock != TaskWriteLockNone {
		writeLock = task.WriteLock
	}
	prompt := ActionTaskPrompt(action)
	executionContext := ""
	if action.Member == leadID {
		executionContext = ExecutionContextLeadRun
	}
	assignment := taskRetryAssignment{
		attempt: next, memberID: action.Member, prompt: prompt,
		instructionsHead: InstructionsHead(prompt), writeLock: writeLock,
		executionContext: executionContext,
	}
	if task.WorkflowID != "" {
		assignment.executionThreadID = workflowThreadID(runID, action.Member, task.WorkflowID)
	}
	return assignment
}

func retryAssignmentFromEvent(event *Event) taskRetryAssignment {
	return taskRetryAssignment{
		attempt: payloadInt(event.Payload, "attempt"), memberID: payloadString(event.Payload, "memberId"),
		prompt: payloadString(event.Payload, "prompt"), instructionsHead: payloadString(event.Payload, "instructionsHead"),
		writeLock: payloadString(event.Payload, "writeLock"), executionContext: payloadString(event.Payload, "executionContext"),
		executionThreadID: payloadString(event.Payload, "executionThreadId"),
	}
}

func applyTaskRetryAssignment(task *Task, assignment taskRetryAssignment) {
	task.Status = TaskReady
	task.Attempt = assignment.attempt
	task.SubmissionID = ""
	task.InputHash = ""
	task.Result = ""
	task.ResultDetail = nil
	task.CachedFrom = ""
	task.Error = ""
	task.Outcome = ""
	task.StopReason = ""
	task.SentText = ""
	if assignment.memberID != "" {
		// 改派的工作线属于接手成员，旧会话只留在 Run 的历史线程里。
		task.ExecutionThreadID = assignment.executionThreadID
		task.DispatchSessionID = ""
		task.MemberID = assignment.memberID
		task.Prompt = assignment.prompt
		task.InstructionsHead = assignment.instructionsHead
		task.WriteLock = assignment.writeLock
		task.ExecutionContext = assignment.executionContext
	}
}

func taskRetryAssignmentApplied(task *Task, assignment taskRetryAssignment) bool {
	return task.Status == TaskReady && task.Attempt == assignment.attempt &&
		(assignment.memberID == "" ||
			task.MemberID == assignment.memberID && task.Prompt == assignment.prompt &&
				task.ExecutionThreadID == assignment.executionThreadID && task.DispatchSessionID == "")
}
