package team

// handoff_source.go 为交接包锁外取材：关联事项的用户原话、按 Issue → Run 血缘
// 链定位的前情 Run。只读账本快照，不读成员会话转录、不触碰工作区，结果随首次
// 派发冻结进 SentText（与 continuationBriefing 同约定）。

import "sort"

// handoffSource 汇总当前 Run 的前情：与 Run 关联的事项（含用户原话），以及
// 事项链接到的其它 Run；没有事项关联时退回 ParentRunID 修订链。返回的前情
// Run 按创建时间旧→新排序，环与跨团队引用一律丢弃。
func (s *Service) handoffSource(run *Run) HandoffSource {
	if run == nil || run.ID == "" || s == nil || s.store == nil {
		return HandoffSource{}
	}
	source := HandoffSource{}
	runIDs := map[string]bool{}
	if s.inputs != nil {
		for _, issue := range s.inputs.ListIssues(run.TeamID) {
			ids := s.issueRunIDs(run.TeamID, issue.ID)
			if !containsString(ids, run.ID) {
				continue
			}
			before := len(source.Issues)
			for _, link := range issue.Links {
				if link.SourceText != "" {
					source.Issues = append(source.Issues, HandoffIssue{Title: issue.Title, SourceText: link.SourceText})
				}
			}
			if len(source.Issues) == before {
				source.Issues = append(source.Issues, HandoffIssue{Title: issue.Title})
			}
			for _, id := range ids {
				if id != run.ID {
					runIDs[id] = true
				}
			}
		}
	}
	// 无 Issue 关联时退回 ParentRunID 修订链（最多 8 代，检测环）。
	if len(runIDs) == 0 {
		seen := map[string]bool{run.ID: true}
		for id := run.ParentRunID; id != "" && len(runIDs) < handoffMaxPriorRuns && !seen[id]; {
			seen[id] = true
			runIDs[id] = true
			parent := s.store.Run(id)
			if parent == nil || parent.TeamID != run.TeamID {
				break
			}
			id = parent.ParentRunID
		}
	}
	ids := make([]string, 0, len(runIDs))
	for id := range runIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		previous := s.store.Run(id)
		if previous != nil && previous.TeamID == run.TeamID && !previous.CreatedAt.After(run.CreatedAt) {
			source.PriorRuns = append(source.PriorRuns, previous)
		}
	}
	sort.SliceStable(source.PriorRuns, func(a, b int) bool { return source.PriorRuns[a].CreatedAt.Before(source.PriorRuns[b].CreatedAt) })
	return source
}

func (s *Service) issueRunIDs(teamID, issueID string) []string {
	set := s.inputs.IssueRunIDs(teamID, issueID)
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
