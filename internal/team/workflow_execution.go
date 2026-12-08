package team

import "github.com/google/uuid"

func taskLockKey(runID, taskID string) string {
	return runID + "\x00" + taskID
}

func workflowThreadID(runID, memberID, workflowID string) string {
	return "th_workflow_" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(runID+":"+memberID+":"+workflowID)).String()
}

// taskLeaseKey 是调度占位键（docs/team-member-profiles-design.md §5）：能力档
// 不再按成员互斥，同一工作线同时只跑一个任务。Lead 控制任务共用团队唯一的
// 控制会话，跨 Run 串行；其余工作线按 Run 区分（不同 Run 的任务 ID 可能重名）。
func taskLeaseKey(run *Run, task *Task) string {
	if task == nil {
		return ""
	}
	if task.ExecutionContext == ExecutionContextLeadControl {
		return "control:" + task.MemberID
	}
	runID := ""
	if run != nil {
		runID = run.ID
	}
	return runID + ":" + executionThreadIDForTask(task)
}

func addWorkflowTaskPayload(payload map[string]any, task *Task) {
	if task.WorkflowID == "" && !task.GoalFeedback {
		return
	}
	payload["workflowId"] = task.WorkflowID
	payload["goalFeedback"] = task.GoalFeedback
	payload["reduction"] = task.Reduction
	payload["executionThreadId"] = task.ExecutionThreadID
	payload["workspaceId"] = task.WorkspaceID
	payload["workspaceMode"] = task.WorkspaceMode
	payload["writeLock"] = task.WriteLock
	payload["prompt"] = task.Prompt
	payload["dependsOn"] = task.DependsOn
}
