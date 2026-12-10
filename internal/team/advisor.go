package team

// advisor.go 是方案顾问角色与成员任务约定：
//   - role=advisor 的成员只出独立方案或意见，任务缺省只读（WriteLock=none）；
//   - 顾问任务由网关自动附上用户原话，避免只看到 Lead 转述而失去独立性；
//   - 提问约定（先做完不依赖答案的部分，提问带推荐项与后果）随顾问协议注入，
//     普通成员由 Lead 在委派 task 中写明。
// 只读目前是提示与写锁层面的约束；实际写入由交付事实警示（readOnlyWriteNote），
// 不切换 Agent 的 plan 模式——Claude 在 plan 模式收尾常调用 ExitPlanMode，
// 会生成待批准请求并卡住团队任务。

import (
	"fmt"
	"strings"
)

// RoleAdvisor 是只读方案顾问角色。
const RoleAdvisor = "advisor"

const (
	advisorOriginalLimit = 4000
	memberQuestionRule   = "需要用户决定时，先完成不依赖答案的部分再提问；提问时把推荐选项放在第一位并标注（推荐），写明各选项的后果。"
)

// memberRole 返回成员角色；成员不存在时返回空串。
func (t *Team) memberRole(memberID string) string {
	if t == nil {
		return ""
	}
	for i := range t.Members {
		if t.Members[i].ID == memberID {
			return t.Members[i].Role
		}
	}
	return ""
}

// HasAdvisor 报告团队是否有启用的方案顾问。
func (t *Team) HasAdvisor() bool {
	if t == nil {
		return false
	}
	for i := range t.Members {
		if t.Members[i].Enabled && t.Members[i].Role == RoleAdvisor && t.Members[i].ID != t.LeadID {
			return true
		}
	}
	return false
}

// IsAdvisorTask 判定任务是否由方案顾问承担（汇总、修复与审查任务除外）。
func IsAdvisorTask(team *Team, task *Task) bool {
	if team == nil || task == nil || task.Reduction || task.MemberID == team.LeadID ||
		strings.HasPrefix(task.ID, actionRepairPrefix) || strings.HasPrefix(task.ID, reviewRepairPrefix) || IsReviewTask(team, task) {
		return false
	}
	return team.memberRole(task.MemberID) == RoleAdvisor
}

// BuildMemberBriefing 返回成员任务的交付约定：顾问任务带只读协议、固定返回
// 格式与用户原话；普通执行任务带一段交付格式说明（任务原文仍原样送达，
// 任务自带格式要求时以任务为准）。Lead、汇总、评审、修复、侦察与 Swarm
// 任务各有自己的协议，返回空串。内容只依赖 Run 快照，保证派发文本与
// inputHash 确定。
//
// 固定交付格式的动机：成员结果会作为依赖上下文进入下游与汇总，自由长文在
// MaxContextChars 预算里被截断（2026-12-09 真实 Run 的 12 路扇入）；先写结论、
// 细节留在会话里，再标明「查过 / 推测」，主控汇总时才分得清可信程度。
func BuildMemberBriefing(team *Team, run *Run, task *Task) string {
	if IsAdvisorTask(team, task) {
		briefing := "[Team advisor]\n你是本团队的方案顾问，本任务只提供独立方案或意见，不要修改文件，也不要执行会改变状态的命令。" +
			"请基于下方用户原话独立判断，不要只附和任务描述里的既有思路。" + memberQuestionRule +
			"把完整意见写在最后一条回复里，按下面各项写，没有内容写「无」：结论（三五句）；建议（逐条编号，每条写做什么、依据与代价，" +
			"依据写代码位置或核对到的事实并标明「查过」或「推测」）；风险；需要用户拍板的（问题、可选做法、推荐哪个）；没查到的。\n"
		if run != nil {
			briefing += "[User original]\n" + truncateRunes(RunGoalScopeText(run), advisorOriginalLimit) + "\n"
		}
		return briefing
	}
	if isPlainMemberTask(team, run, task) {
		return memberDeliveryBriefing
	}
	return ""
}

// memberDeliveryBriefing 是普通执行任务的交付格式说明。
const memberDeliveryBriefing = "[Team member]\n完成后把交付写在最后一条回复里：这一条会作为结果交给主控和下游任务，过程细节留在会话里，需要时会续读。" +
	"先写结论，篇幅尽量精炼；改了文件的写明「改动」（每个文件一行，改了什么）与「验证」（跑了什么、几条通过几条失败，没跑的写明未验证）；" +
	"有没做完或没把握的单独列出。说到事实标明「查过」还是「推测」。任务另有输出格式要求时以任务为准。\n"

// isPlainMemberTask 报告任务是否为普通成员执行任务（不是 Lead、汇总、评审、
// 顾问、修复、侦察、分类或 Swarm 任务）。广播展开的分支也不加：同一条目
// 各分支（含 Lead 分支）必须收到同一份原文，才能公平对照。
func isPlainMemberTask(team *Team, run *Run, task *Task) bool {
	if team == nil || task == nil || task.Reduction || task.IssueClassificationOnly || task.GoalFeedback || task.BroadcastGroup != "" ||
		task.MemberID == team.LeadID || task.ExecutionContext != "" || IsScoutTask(task) ||
		strings.HasPrefix(task.ID, actionRepairPrefix) || strings.HasPrefix(task.ID, reviewRepairPrefix) ||
		IsReviewTask(team, task) || IsAdvisorTask(team, task) {
		return false
	}
	return SwarmBriefing(run, task) == ""
}

// readOnlyWriteNote 为只读任务（审查/顾问）记录到文件编辑时返回警示；FileSummary
// 含绝对路径，可能包括临时草稿，因此只作交付事实提示，不改写裁决。
func readOnlyWriteNote(team *Team, task *Task) string {
	if task == nil || task.ResultDetail == nil || strings.TrimSpace(task.ResultDetail.FileSummary) == "" ||
		!IsReviewTask(team, task) && !IsAdvisorTask(team, task) {
		return ""
	}
	return fmt.Sprintf("注意：该只读任务记录到文件编辑（%s），独立性存疑，需核实这些改动。", truncateRunes(task.ResultDetail.FileSummary, 300))
}
