package team

// inputroute.go 是输入路由器（docs/team-demand-queue-plan.md §4，阶段 2）：
// 每次处理一个 Team 的一条输入，按「优先输入在前、各自按接受序」取队；
// 路由决策是机械且可复核的（无歧义自动派发）：
//
//	显式 targetRunId/targetTaskId → follow_up（直达原任务的成员与执行线程）
//	→ 唯一活跃 autoPlan Run 续作 → follow_up
//	→ 无活跃 Run 且有历史 → amend（parentRunId 血缘修订）
//	→ 全新 → new_task（runId=inputID 的初始 autoPlan Run）
//	→ 多个活跃 Run / Run 收集中 → waiting_input（原因记账，重泵复核）。
//
// 顺序契约（§3.1）：先落 input_route_intent（确定性目标），幂等创建
// Run/Task，再确认 input_routed + work_item_linked。崩溃后重泵把停在
// routing 的输入按 intent 对账补齐（创建路径全部幂等：runID/taskID 确定）。
// 语义路由（answer/clarify、多要求拆分、与在途写入冲突的分类）依赖 Lead
// 提案协议，属后续增量；当前对范围不明的输入停靠 waiting_input，不用猜测
// 代替用户决定。

import (
	"errors"
	"fmt"
	"log"
	"time"
)

// ConversationTaskID 是后续团队消息的确定性任务 ID（httpd 的
// conversationTaskID 同一约定）。
func ConversationTaskID(inputID string) string { return "input-" + inputID }

// routingTicker 是路由循环的兜底周期：Run 终态释放「唯一活跃 Run」槽位后，
// 排队输入由下一拍补泵（accept 侧有即时唤醒，这里只兜恢复/竞态窗口）。
const routingTicker = 15 * time.Second

// Inputs 返回装配的输入账本（未装配为 nil）。
func (s *Service) Inputs() *InputLedger { return s.inputs }

// SetInputs 装配输入账本（必须在任何请求前完成；main.go/测试环境直赋）。
func (s *Service) SetInputs(ledger *InputLedger) { s.inputs = ledger }

// PumpRouting 非阻塞唤醒路由循环（accept 之后即时泵；循环惰性启动）。
func (s *Service) PumpRouting() {
	if s.inputs == nil {
		return
	}
	s.routingOnce.Do(func() {
		s.routingWake = make(chan struct{}, 1)
		go s.routingLoop()
	})
	select {
	case s.routingWake <- struct{}{}:
	default:
	}
}

// routingLoop 是常驻路由循环：唤醒即全 Team 重泵，ticker 兜底。
func (s *Service) routingLoop() {
	ticker := time.NewTicker(routingTicker)
	defer ticker.Stop()
	for {
		select {
		case <-s.routingWake:
		case <-ticker.C:
		}
		for _, team := range s.store.Teams() {
			s.RoutePendingInputs(team.ID)
		}
	}
}

// RoutePendingInputs 同步重泵一个 Team 的待路由输入：逐条推进，遇到
// waiting_input 停靠记录原因后继续（后续输入仍按序尝试——不同输入的停靠
// 原因独立）。返回本轮确认 routed 的条数。
func (s *Service) RoutePendingInputs(teamID string) int {
	if s.inputs == nil {
		return 0
	}
	team := s.store.Team(teamID)
	if team == nil {
		return 0
	}
	routed := 0
	// 队列预算计量一次、逐条复用（journal 全量重放，泵多条输入不重复读）。
	budgetExceeded, budgetReason := s.queueBudgetState(team)
	for _, input := range s.inputs.RouteOrderAt(teamID, s.nowFn()) {
		if s.routeOneInput(team, input, budgetExceeded, budgetReason) {
			routed++
		}
	}
	return routed
}

// queueBudgetState 预计算团队的队列预算停靠态（阶段 3，§5）：计量=journal
// 的 task_dispatching 事实跨 Run 汇总（防拆 Run 绕过成本上限）；≤0 不限。
// journal 读取失败退化为不限——绝不因读账失败卡死路由。
func (s *Service) queueBudgetState(team *Team) (bool, string) {
	budget := team.Policy.QueueDispatchBudget
	if budget <= 0 {
		return false, ""
	}
	count, oldest := s.teamDispatchCount(team.ID)
	if count < budget {
		return false, ""
	}
	reset := "滚动窗口即将重置"
	if !oldest.IsZero() {
		reset = "额度重置约 " + oldest.Add(queueDispatchWindow).Format("15:04")
	}
	return true, fmt.Sprintf("团队队列预算已用完（24 小时滚动上限 %d 次派发，当前 %d 次）：%s，或在团队管理的「策略」里调整 24 小时队列派发上限", budget, count, reset)
}

// routeOneInput 推进单条输入：意图 → 创建/追加 → 确认。返回是否在本轮
// 确认 routed（停靠/幂等跳过返回 false）。
func (s *Service) routeOneInput(team *Team, input *TeamInput, budgetExceeded bool, budgetReason string) bool {
	s.inputRouteMu.Lock()
	defer s.inputRouteMu.Unlock()
	return s.routeInput(team, input, budgetExceeded, budgetReason, false)
}

// RevokeInputRoute 和路由执行互斥，不能在任务已建好、确认尚未落账时撤销。
func (s *Service) RevokeInputRoute(teamID, inputID, opID string, version uint64) (*TeamInput, bool, error) {
	s.inputRouteMu.Lock()
	defer s.inputRouteMu.Unlock()
	if input := s.inputs.Get(teamID, inputID); input != nil && input.RouteStatus != "" &&
		input.QueueStatus != InputRouted && s.routeMaterialized(input) {
		return nil, false, fmt.Errorf("%w：目标已创建，不能撤销，请等待路由对账", ErrInputNotQueued)
	}
	return s.inputs.RevokeRoutingIntent(teamID, inputID, opID, version)
}

// CancelInput 取消尚未派发的输入：排队中，或停靠在 waiting_input——包括已固定路由意图、
// 但目标 Run/Task 还没创建的停靠（例如追加目标的任务名额已满）。目标已创建时副作用
// 已经发生，只能等路由对账，不能取消。与路由执行互斥，判定和落账之间不会有新的落成。
func (s *Service) CancelInput(teamID, inputID, opID string, version uint64) (*TeamInput, bool, error) {
	s.inputRouteMu.Lock()
	defer s.inputRouteMu.Unlock()
	if input := s.inputs.Get(teamID, inputID); input != nil && input.QueueStatus == InputWaitingInput &&
		input.RouteStatus != "" && s.routeMaterialized(input) {
		return nil, false, fmt.Errorf("%w：目标已创建，不能取消，请等待路由对账", ErrInputNotQueued)
	}
	return s.inputs.Cancel(teamID, inputID, opID, version)
}

// InputRouteRevocable 是「撤销路由决定」的可用性：有尚未确认的路由意图且目标还没落成。
// 界面投影与 RevokeInputRoute 共用，避免显示必然被拒的按钮。
func (s *Service) InputRouteRevocable(input *TeamInput) bool {
	return input != nil && input.RouteStatus != "" &&
		(input.QueueStatus == InputRouting || input.QueueStatus == InputWaitingInput) && !s.routeMaterialized(input)
}

// InputCancellable 是「取消这条消息」的可用性，与 CancelInput 同一判定。
func (s *Service) InputCancellable(input *TeamInput) bool {
	if input == nil {
		return false
	}
	switch input.QueueStatus {
	case InputQueued:
		return true
	case InputWaitingInput:
		return input.RouteStatus == "" || !s.routeMaterialized(input)
	}
	return false
}

// routeMaterialized 报告输入的路由意图是否已有落成的目标（追加任务、规划目标 Run、
// 新建或修订 Run）：落成后再撤销或取消会留下无主的 Run/Task。
func (s *Service) routeMaterialized(input *TeamInput) bool {
	switch input.RouteStatus {
	case "":
		return false
	case "follow_up":
		return s.followUpMaterialized(input.TargetRunID, input.TargetTaskID)
	case "planned":
		for _, target := range plannedRouteTargets(input) {
			if s.store.Run(target.runID) != nil {
				return true
			}
		}
		return false
	default:
		return s.store.Run(input.TargetRunID) != nil
	}
}

// routeInput 是 routeOneInput 的主体；retried 表示本轮已因意图过时重新决定过一次，
// 不再递归释放，保证单轮有界。
func (s *Service) routeInput(team *Team, input *TeamInput, budgetExceeded bool, budgetReason string, retried bool) bool {
	kind, runID, taskID, parentRunID := input.RouteStatus, input.TargetRunID, input.TargetTaskID, input.ParentRunID
	sourceTaskID := input.SourceTaskID
	hasIntent := (input.QueueStatus == InputRouting || input.QueueStatus == InputWaitingInput) && kind != ""
	waitReason := ""
	if !hasIntent {
		allRuns := s.store.RunsByTeam(team.ID)
		runs := make([]*Run, 0, len(allRuns))
		for _, run := range allRuns {
			if !run.IsIssueClassificationOnly() {
				runs = append(runs, run)
			}
		}
		active := make([]*Run, 0, 1)
		for _, run := range runs {
			if !terminalRun(run.Status) && !goalLoopRequiresAmend(run, team.Policy) {
				active = append(active, run)
			}
		}
		referenced := s.referencedIssueRoute(team, input, runs, active)
		switch {
		case input.NewIssue:
			kind, runID, taskID, parentRunID = "new_task", input.ID, "lead", ""
			sourceTaskID = ""
		case input.ExplicitTarget && input.TargetTaskID != "" && input.TargetRunID != "":
			targetRun := s.store.Run(input.TargetRunID)
			if targetRun == nil || targetRun.TeamID != team.ID || findTaskIn(targetRun, input.TargetTaskID) == nil {
				waitReason = "追问目标不存在，请刷新 Run 后重新选择任务"
				break
			}
			if terminalRun(targetRun.Status) || goalLoopRequiresAmend(targetRun, team.Policy) {
				// 原 Run 已结束或已达到自动续做上限：与未指定目标的追加一致，以该 Run
				// 为父 Run 修订，不再停靠等用户选一个已不存在的归属。
				kind, runID, taskID, parentRunID = "amend", input.ID, "lead", targetRun.ID
				sourceTaskID = ""
			} else {
				kind, runID, taskID = "follow_up", input.TargetRunID, ConversationTaskID(input.ID)
				sourceTaskID = input.TargetTaskID
			}
		case input.ExplicitTarget && input.TargetRunID != "":
			// 用户为停靠输入选定的归属 Run（InputLedger.Retarget）。
			targetRun := s.store.Run(input.TargetRunID)
			switch {
			case targetRun == nil || targetRun.TeamID != team.ID:
				waitReason = "选择的 Run 不存在，请重新选择归属"
			case terminalRun(targetRun.Status) || goalLoopRequiresAmend(targetRun, team.Policy):
				// 选定的 Run 已结束：以它为父 Run 修订（候选列表只有未结束的 Run，
				// 停靠等用户重选会没有可选项）。
				kind, runID, taskID, parentRunID = "amend", input.ID, "lead", targetRun.ID
				sourceTaskID = ""
			case !targetRun.AutoPlan || targetRun.Mode != ModeSingle:
				waitReason = "选择的 Run 是显式计划，请在 Run 详情页处理"
			default:
				kind, runID, taskID = "follow_up", targetRun.ID, ConversationTaskID(input.ID)
				sourceTaskID = ""
			}
		case referenced != nil:
			// 用户引用了事项：续接该事项的 Run，不按「活跃 Run 数量」猜测归属。
			kind, runID, taskID, parentRunID, waitReason = referenced.kind, referenced.runID, referenced.taskID, referenced.parentRunID, referenced.waitReason
		case len(active) > 1:
			waitReason = "团队有多个未结束的 Run，请选择这条消息归属哪个 Run，或先收敛其他 Run"

		case len(active) == 1:
			if !active[0].AutoPlan || active[0].Mode != ModeSingle {
				waitReason = "当前活跃 Run 是显式计划，请在 Run 详情页处理"
				break
			}
			kind, runID, taskID = "follow_up", active[0].ID, ConversationTaskID(input.ID)
		case len(runs) > 0:
			kind, runID, taskID, parentRunID = "amend", input.ID, "lead", runs[len(runs)-1].ID
		default:
			kind, runID, taskID = "new_task", input.ID, "lead"
		}
		// 验证闸门窗口内不固定追加意图：追加必然被拒，固定后会按旧意图反复重试。
		// 无意图停靠每轮重新决定，验证结束后自动追加（或在终局后改为修订）。
		if kind == "follow_up" && waitReason == "" {
			if target := s.store.Run(runID); target != nil && target.Status == RunReducing {
				waitReason = "当前 Run 正在验证，验证结束后会自动续接这条消息"
			}
		}
	}
	if waitReason != "" {
		if err := s.inputs.MarkWaitingInput(input, waitReason); err != nil && !errors.Is(err, ErrVersionConflict) {
			log.Printf("team %s 输入 %s 停靠记账失败: %v", team.ID, input.ID, err)
		}
		return false
	}
	// ⓪ Team 队列滚动派发预算（阶段 3，§5）：超出后新路由停靠并提示重置
	// 时间（计量由 RoutePendingInputs 预计算复用）。旧路径（budgetUnits）
	// 语义不变。
	if budgetExceeded {
		if err := s.inputs.MarkWaitingInput(input, budgetReason); err != nil && !errors.Is(err, ErrVersionConflict) {
			log.Printf("team %s 输入 %s 停靠记账失败: %v", team.ID, input.ID, err)
		}
		return false
	}
	// ① 意图先持久化（同意图幂等；queued/waiting → routing）。
	claimed, err := s.inputs.MarkRoutingIntent(input, kind, runID, taskID, parentRunID, sourceTaskID)
	if err != nil {
		if !errors.Is(err, ErrVersionConflict) {
			log.Printf("team %s 输入 %s 路由意图落账失败: %v", team.ID, input.ID, err)
		}
		return false
	}
	// ② 幂等创建 Run/Task（确定性 ID：重放命中既有 Run/Task）。
	input = claimed
	createErr := s.materializeRoute(team, input, kind, runID, taskID, parentRunID)
	if createErr != nil && kind == "follow_up" && s.followUpMaterialized(runID, taskID) {
		// 追加任务早已落账（例如落账后崩溃、Run 随后结束）：按已完成路由确认。
		createErr = nil
	}
	if createErr != nil {
		waitReason = createErr.Error()
		if !retried && s.routeIntentObsolete(team, kind, runID, parentRunID) {
			// 意图已过时且没有副作用：释放意图并按当前 Run 状态立即重新决定一次
			// （目标 Run 已结束 → 修订；父 Run 恢复执行 → 追加），不再按旧意图永久
			// 重试。只在归属确实会变化时释放，避免同一决定反复落账。
			if err := s.inputs.ReleaseRoutingIntent(input, waitReason); err != nil {
				log.Printf("team %s 输入 %s 释放路由意图失败: %v", team.ID, input.ID, err)
				return false
			}
			if fresh := s.inputs.Get(team.ID, input.ID); fresh != nil {
				return s.routeInput(team, fresh, budgetExceeded, budgetReason, true)
			}
			return false
		}
		if err := s.inputs.MarkWaitingInput(input, waitReason); err != nil && !errors.Is(err, ErrVersionConflict) {
			log.Printf("team %s 输入 %s 停靠记账失败: %v", team.ID, input.ID, err)
		}
		return false
	}
	targets := []struct{ runID, taskID string }{{runID, taskID}}
	if kind == "planned" {
		targets = plannedRouteTargets(input)
	}
	for _, target := range targets {
		if err := s.validateRouteTarget(team.ID, kind, target.runID, target.taskID, parentRunID); err != nil {
			if waitErr := s.inputs.MarkWaitingInput(input, err.Error()); waitErr != nil && !errors.Is(waitErr, ErrVersionConflict) {
				log.Printf("team %s 输入 %s 停靠记账失败: %v", team.ID, input.ID, waitErr)
			}
			return false
		}
		// ③ 确认 routed + 工作项链接。
		if err := s.inputs.MarkRouted(team.ID, input.ID, kind, target.runID, target.taskID); err != nil {
			log.Printf("team %s 输入 %s 路由确认失败（重泵补齐）: %v", team.ID, input.ID, err)
			return false
		}
	}
	return len(targets) > 0
}

// routeIntentObsolete 报告固定意图是否已因 Run 状态变化而失效且未产生副作用：
// 追加目标已结束或已达续做上限（追加任务未落账）；修订的父 Run 已恢复执行
// 或消失（修订 Run 尚未创建）。其余失败（如活跃 Run 暂时拒绝）保留意图。
func (s *Service) routeIntentObsolete(team *Team, kind, runID, parentRunID string) bool {
	policy := policyOf(s.store.Team(team.ID))
	switch kind {
	case "follow_up":
		// 调用方已排除「追加任务早已落账」的情形。
		run := s.store.Run(runID)
		return run == nil || terminalRun(run.Status) || goalLoopRequiresAmend(run, policy)
	case "amend":
		if s.store.Run(runID) != nil {
			return false
		}
		parent := s.store.Run(parentRunID)
		return parent == nil || !terminalRun(parent.Status) && !goalLoopRequiresAmend(parent, policy)
	}
	return false
}

// followUpMaterialized 报告追加路由的目标任务是否已在目标 Run 中落账。
func (s *Service) followUpMaterialized(runID, taskID string) bool {
	run := s.store.Run(runID)
	return run != nil && findTaskIn(run, taskID) != nil
}

type issueRoute struct {
	kind, runID, taskID, parentRunID, waitReason string
}

// referencedIssueRoute 按输入引用的事项决定归属：该事项恰有一个可追加的活跃 Run
// → 追加；其 Run 全部结束（或已达续做上限）→ 以最近一个为父 Run 修订；该事项
// 有多个活跃 Run 或活跃 Run 是显式计划 → 停靠由用户选择。事项没有关联 Run
// （新事项）返回 nil，沿用通用路由。runs/active 已排除归类专用 Run。
func (s *Service) referencedIssueRoute(team *Team, input *TeamInput, runs, active []*Run) *issueRoute {
	if input.ReferencedIssueID == "" || s.inputs == nil {
		return nil
	}
	related := s.inputs.IssueRunIDs(team.ID, input.ReferencedIssueID)
	if len(related) == 0 {
		return nil
	}
	var relatedActive []*Run
	for _, run := range active {
		if related[run.ID] {
			relatedActive = append(relatedActive, run)
		}
	}
	switch len(relatedActive) {
	case 0:
		var latest *Run
		for _, run := range runs {
			if related[run.ID] && (latest == nil || run.CreatedAt.After(latest.CreatedAt)) {
				latest = run
			}
		}
		if latest == nil {
			return nil
		}
		return &issueRoute{kind: "amend", runID: input.ID, taskID: "lead", parentRunID: latest.ID}
	case 1:
		run := relatedActive[0]
		if !run.AutoPlan || run.Mode != ModeSingle {
			return &issueRoute{waitReason: "引用事项的活跃 Run 是显式计划，请在 Run 详情页处理"}
		}
		return &issueRoute{kind: "follow_up", runID: run.ID, taskID: ConversationTaskID(input.ID)}
	default:
		return &issueRoute{waitReason: "引用的事项有多个未结束的 Run，请选择这条消息归属哪个 Run"}
	}
}

// materializeRoute 按路由种类幂等落成 Run/Task（复用既有会话化路径——
// 首条输入创建初始 Run、活跃 Run 追加 Lead 任务、终态后血缘修订）。
func (s *Service) materializeRoute(team *Team, input *TeamInput, kind, runID, taskID, parentRunID string) error {
	if kind == "new_task" || kind == "amend" {
		if existing := s.store.Run(runID); existing != nil {
			task := findTaskIn(existing, taskID)
			if existing.TeamID != team.ID || !existing.AutoPlan || existing.Mode != ModeSingle ||
				existing.Goal != input.Text || task == nil || task.MemberID != team.LeadID ||
				task.Prompt != input.Text || !sameStringSlices(task.Attachments, input.AttachmentIDs) ||
				(kind == "amend" && existing.ParentRunID != parentRunID) ||
				(kind == "new_task" && existing.ParentRunID != "") {
				return errors.New("路由目标已存在但内容或血缘不一致")
			}
			if kind == "amend" {
				// 崩溃窗口：修订 Run 已落账而父 Run 尚未收尾，重放时补齐（幂等）。
				s.SupersedeParent(team, parentRunID, runID)
			}
			return nil
		}
	}
	switch kind {
	case "new_task":
		_, err := s.CreateConversationRun(team, runID, input.Text, input.AttachmentIDs)
		return err
	case "amend":
		if parentRunID == "" {
			return errors.New("修订目标缺失：路由意图没有固定父 Run")
		}
		_, err := s.CreateConversationAmendRun(team, parentRunID, runID, input.Text, input.AttachmentIDs)
		return err
	case "follow_up":
		_, _, err := s.FollowUpConversationRun(team, runID, taskID, input.Text, input.AttachmentIDs, input.SourceTaskID)
		return err
	case "planned":
		return s.materializePlannedRoute(team, input)
	default:
		return errors.New("未知路由种类：" + kind)
	}
}

func (s *Service) validateRouteTarget(teamID string, kind, runID, taskID, parentRunID string) error {
	run := s.store.Run(runID)
	if run == nil || run.TeamID != teamID {
		return fmt.Errorf("路由目标缺失：Run 不存在或不属于当前团队")
	}
	if kind == "amend" && run.ParentRunID != parentRunID {
		return fmt.Errorf("路由目标异常：amend 父 Run 与持久意图不一致")
	}
	if findTaskIn(run, taskID) == nil {
		return fmt.Errorf("路由目标缺失：目标任务不存在")
	}
	return nil
}

// teamDispatchCount 统计团队在滚动 24 小时窗口内的派发次数（journal 的
// task_dispatching 事实，runId→teamId 映射来自 run_created 载荷与账本快照
// ——已删 Run 的事件仍可映射）。返回 (次数, 窗口内最早一次的时间)；journal
// 读取失败返回 (0, 零值)——预算闸门退化为不限，绝不因读账失败卡死路由。
func (s *Service) teamDispatchCount(teamID string) (int, time.Time) {
	if s.journal == nil {
		return 0, time.Time{}
	}
	events, err := s.journal.Replay()
	if err != nil {
		log.Printf("team %s 队列预算计量失败（本轮不限）：journal 重放失败 %v", teamID, err)
		return 0, time.Time{}
	}
	teamOfRun := map[string]string{}
	for _, run := range s.store.Runs() {
		teamOfRun[run.ID] = run.TeamID
	}
	cutoff := s.nowFn().Add(-queueDispatchWindow)
	count := 0
	var oldest time.Time
	for _, event := range events {
		if event == nil {
			continue
		}
		if event.Type == "run_created" {
			if id := payloadString(event.Payload, "teamId"); id != "" {
				teamOfRun[event.RunID] = id
			}
			continue
		}
		if event.Type != EventTaskDispatching || teamOfRun[event.RunID] != teamID {
			continue
		}
		if event.CreatedAt.Before(cutoff) {
			continue
		}
		count++
		if oldest.IsZero() || event.CreatedAt.Before(oldest) {
			oldest = event.CreatedAt
		}
	}
	return count, oldest
}
