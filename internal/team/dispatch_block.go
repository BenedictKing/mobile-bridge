package team

import (
	"fmt"
	"log"
)

// dispatch_block.go 是派发阻塞归因：Run 有依赖已释放的就绪任务，却因准入、成员
// 占用、写锁或并发上限一个都没派出时，说明「卡在哪、要等什么或要做什么」。原先
// 这些情形只让任务静默停在 planned，下一步显示「编排推进中」，用户无从判断。

// 派发阻塞原因码。
const (
	DispatchBlockActiveRuns      = "active_runs"      // 团队活跃 Run 准入已满
	DispatchBlockCapacity        = "capacity"         // 团队并发上限已满
	DispatchBlockThreadBusy      = "thread_busy"      // 同一工作线正在执行上一个任务
	DispatchBlockCwdUnresolved   = "cwd_unresolved"   // 写任务的工作目录解析不到，无法加写锁
	DispatchBlockWriteLock       = "write_lock"       // 工作目录写锁被占用
	DispatchBlockInvalidPolicy   = "invalid_parallel" // 并发上限配置非法
	DispatchBlockProfileCapacity = "profile_capacity" // 能力档 maxSessions 已满
	DispatchBlockProviderBucket  = "provider_bucket"  // 供应商桶窗口已满或正在冷却
	DispatchBlockGatewayCapacity = "gateway_capacity" // 网关团队在途会话上限已满
)

// DispatchBlock 是最近一轮派发段的阻塞归因；零值表示没有阻塞。
type DispatchBlock struct {
	Code   string
	Reason string
}

// DispatchBlock 返回 Run 最近一轮派发段的阻塞归因；变化时会同时落 journal
// 事件（没有调度循环或没有阻塞时为零值）。
func (s *Service) DispatchBlock(runID string) DispatchBlock {
	s.mu.Lock()
	state := s.runs[runID]
	s.mu.Unlock()
	if state == nil {
		return DispatchBlock{}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.dispatchBlock
}

// setDispatchBlockLocked 在阻塞原因变化时（含解除）落一条审计事件并打日志；
// 相同原因不重复记录，避免调度循环刷屏。调用方持有 state.mu。事件不改 Run
// 快照，旧版本回放按未知事件忽略，也不参与任何投影。
func (s *Service) setDispatchBlockLocked(state *runState, block DispatchBlock) {
	if state == nil || state.dispatchBlock == block {
		return
	}
	previous := state.dispatchBlock.Code
	payload := map[string]any{
		"previousCode": previous,
		"code":         block.Code,
		"reason":       block.Reason,
	}
	event := newEvent(state.runID, EventDispatchBlockChanged, "runner", payload)
	if s.journal != nil {
		if err := s.journal.Append(event); err != nil {
			log.Printf("team run %s 派发阻塞变化落盘失败（保留旧归因，下轮重试）: %v", state.runID, err)
			return
		}
		s.emit(event)
	}
	state.dispatchBlock = block
	log.Printf("team run %s 派发阻塞变化 %q -> %q: %s", state.runID, previous, block.Code, block.Reason)
}

// releasedPlannedTasks 返回依赖已释放、尚未派发的任务（按序）。
func releasedPlannedTasks(run *Run) []Task {
	statuses := map[string]string{}
	for i := range run.Tasks {
		statuses[run.Tasks[i].ID] = run.Tasks[i].Status
	}
	groups := broadcastGroupsOf(run.Tasks)
	var released []Task
	for _, task := range sortTasksByOrdinal(run.Tasks) {
		if task.Status != TaskPlanned && task.Status != TaskReady {
			continue
		}
		if ok, blocked := depGroupVerdict(statuses, groups, task.DependsOn, run.CollectPolicy); ok && !blocked {
			released = append(released, task)
		}
	}
	return released
}

// diagnoseDispatchBlock 按 ReadyTasks 的同一判定顺序归因首个就绪任务为什么没被选中
// （纯函数，输入与 ReadyTasks 相同）。没有依赖已释放的任务时返回零值。能力档
// 与网关名额在 ReadyTasks 的 claim 回调里判定，由调用方在其后兜底；供应商桶
// 在派发主体准入时判定，使用同一原因码。
func diagnoseDispatchBlock(run *Run, team *Team, policy TeamPolicy, inFlight int, memberBusy map[string]bool, cwdByTask map[string]string, locks *LockRegistry) DispatchBlock {
	released := releasedPlannedTasks(run)
	if len(released) == 0 {
		return DispatchBlock{}
	}
	if policy.MaxParallelTasks < 1 {
		return DispatchBlock{DispatchBlockInvalidPolicy, "团队并发上限配置无效（小于 1），任务不会派发：请在团队设置修正"}
	}
	if inFlight >= policy.MaxParallelTasks {
		return DispatchBlock{DispatchBlockCapacity, fmt.Sprintf("团队并发上限 %d 已满，其他任务收尾后自动派发", policy.MaxParallelTasks)}
	}
	task := released[0]
	name := task.MemberID
	if member := memberOf(team, task.MemberID); member != nil && member.Name != "" {
		name = member.Name
	}
	if memberBusy[taskLeaseKey(run, &task)] {
		if isLeadControlTask(&task) {
			return DispatchBlock{DispatchBlockThreadBusy, fmt.Sprintf("Lead 控制会话正在处理其他回合，空闲后自动派发任务 %s", task.ID)}
		}
		return DispatchBlock{DispatchBlockThreadBusy, fmt.Sprintf("%s 的这条工作线正在执行上一个任务，完成后自动派发任务 %s", name, task.ID)}
	}
	if TakesWriteLock(&task) {
		if locks != nil && locks.teamBlocked(run.TeamID) {
			return DispatchBlock{DispatchBlockWriteLock, "团队有待核实的写任务，工作目录无法确认：请先处理该任务，再继续写入"}
		}
		cwd, resolved := cwdByTask[task.ID]
		if !resolved {
			return DispatchBlock{DispatchBlockCwdUnresolved, fmt.Sprintf("团队缺少项目目录，写任务 %s 不能加锁派发：请检查团队的项目空间", task.ID)}
		}
		if locks != nil && cwd != "" {
			if holder := locks.Holder(cwd); holder != "" {
				return DispatchBlock{DispatchBlockWriteLock, fmt.Sprintf("工作目录 %s 的写锁被其他写任务占用，释放后自动派发任务 %s", cwd, task.ID)}
			}
		}
	}
	return DispatchBlock{}
}
