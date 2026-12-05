package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const (
	issueBlockOpen  = "<team-issues>"
	issueBlockClose = "</team-issues>"

	IssueAssociationPending       = "pending"
	IssueAssociationLinked        = "linked"
	IssueAssociationClarification = "clarification"
	IssueAssociationIgnored       = "ignored"
	IssueAssociationFailed        = "failed"
	IssueAssociationUnclassified  = "unclassified"
	IssueSegmentCreate            = "create"
	IssueSegmentLink              = "link"
	IssueSegmentIgnore            = "ignore"
	IssueSegmentClarify           = "clarify"
	maxIssueProposalSegments      = 64
	maxIssueTitleRunes            = 120
	maxIssueClarificationRunes    = 500
)

// Issue 是稳定的用户可见主题；执行状态由关联的 Run/Task 记录提供。
type Issue struct {
	ID        string           `json:"id"`
	TeamID    string           `json:"teamId"`
	Title     string           `json:"title"`
	Links     []IssueInputLink `json:"links,omitempty"`
	CreatedAt time.Time        `json:"createdAt"`
	UpdatedAt time.Time        `json:"updatedAt"`
}

// IssueInputLink 保存被归类到 Issue 的精确原文区间。
type IssueInputLink struct {
	IssueID     string    `json:"issueId"`
	InputID     string    `json:"inputId"`
	Revision    int       `json:"revision"`
	SourceStart int       `json:"sourceStart"`
	SourceEnd   int       `json:"sourceEnd"`
	SourceText  string    `json:"sourceText"`
	LinkedAt    time.Time `json:"linkedAt"`
}

// IssueProposalSegment 是已受理消息中的一个精确区间；Action 决定该区间的处理方式。
type IssueProposalSegment struct {
	Action        string `json:"action"`
	IssueID       string `json:"issueId,omitempty"`
	NewIssueTitle string `json:"newIssueTitle,omitempty"`
	// Source=full 由网关解析全文范围，模型无需计算 Unicode 字符位置。
	Source      string `json:"source,omitempty"`
	SourceStart int    `json:"sourceStart"`
	SourceEnd   int    `json:"sourceEnd"`
	Reason      string `json:"reason,omitempty"`
}

type IssueProposal struct {
	InputID  string                 `json:"inputId"`
	Revision int                    `json:"revision"`
	Segments []IssueProposalSegment `json:"segments"`
}

type issueProposalEvent struct {
	InputID           string                 `json:"inputId"`
	TeamID            string                 `json:"teamId"`
	Revision          int                    `json:"revision"`
	ProposalID        string                 `json:"proposalId"`
	AssociationStatus string                 `json:"associationStatus"`
	AssociationReason string                 `json:"associationReason,omitempty"`
	Segments          []IssueProposalSegment `json:"segments"`
	CreatedIssues     []Issue                `json:"createdIssues,omitempty"`
}

// ExtractIssueProposal 要求恰好一个独立的机器可读块；同一条 Lead 回复可同时包含 team-actions 块。
func ExtractIssueProposal(fullText string) (*IssueProposal, []string) {
	openAt := strings.Index(fullText, issueBlockOpen)
	closeAt := strings.Index(fullText, issueBlockClose)
	if openAt < 0 && closeAt < 0 {
		return nil, []string{"缺少 team-issues 关联提案块"}
	}
	if openAt < 0 || closeAt < openAt {
		return nil, []string{"team-issues 开始与结束标记必须成对出现"}
	}
	if strings.Contains(fullText[openAt+len(issueBlockOpen):], issueBlockOpen) ||
		strings.Contains(fullText[closeAt+len(issueBlockClose):], issueBlockClose) ||
		strings.Contains(fullText[closeAt+len(issueBlockClose):], issueBlockOpen) {
		return nil, []string{"只能输出一个 team-issues 关联提案块"}
	}
	inner := strings.TrimSpace(fullText[openAt+len(issueBlockOpen) : closeAt])
	if inner == "" {
		return nil, []string{"team-issues 提案不能为空"}
	}
	var proposal IssueProposal
	if err := json.Unmarshal([]byte(inner), &proposal); err != nil {
		return nil, []string{fmt.Sprintf("team-issues 提案不是合法 JSON：%v", err)}
	}
	return &proposal, nil
}

func issueStableID(teamID, inputID string, revision int, title string) string {
	seed := fmt.Sprintf("mobile-bridge:issue:%s:%s:%d:%s", teamID, inputID, revision, normalizeIssueTitle(title))
	sum := sha256.Sum256([]byte(seed))
	return "issue-" + hex.EncodeToString(sum[:12])
}

func HistoricalInputID(teamID, sourceRunID, sourceTaskID string) string {
	seed := fmt.Sprintf("mobile-bridge:history-input:%s:%s:%s", teamID, sourceRunID, sourceTaskID)
	sum := sha256.Sum256([]byte(seed))
	return "history-" + hex.EncodeToString(sum[:12])
}

func normalizeIssueTitle(value string) string { return strings.Join(strings.Fields(value), " ") }

func validateIssueProposal(proposal *IssueProposal, input *TeamInput, teamID string, issues map[string]*Issue) ([]IssueProposalSegment, string, error) {
	if proposal == nil || input == nil || proposal.InputID != input.ID || proposal.Revision != input.Revision {
		return nil, "", errors.New("Issue 提案与当前输入版本不匹配")
	}
	if len(proposal.Segments) == 0 || len(proposal.Segments) > maxIssueProposalSegments {
		return nil, "", fmt.Errorf("Issue 提案必须包含 1–%d 个原文片段", maxIssueProposalSegments)
	}
	runes := []rune(input.Text)
	covered := make([]bool, len(runes))
	validated := make([]IssueProposalSegment, len(proposal.Segments))
	linked, clarified := false, false
	for index, segment := range proposal.Segments {
		if segment.Source != "" {
			if segment.Source != "full" || len(proposal.Segments) != 1 || segment.SourceStart != 0 || segment.SourceEnd != 0 {
				return nil, "", fmt.Errorf("第 %d 个片段的 source 只支持 full，且全文归类必须是唯一片段、不能同时指定数字区间", index+1)
			}
			segment.Source, segment.SourceStart, segment.SourceEnd = "", 0, len(runes)
		}
		if segment.SourceStart < 0 || segment.SourceEnd <= segment.SourceStart || segment.SourceEnd > len(runes) {
			return nil, "", fmt.Errorf("第 %d 个片段的来源区间越界", index+1)
		}
		for pos := segment.SourceStart; pos < segment.SourceEnd; pos++ {
			if covered[pos] {
				return nil, "", fmt.Errorf("第 %d 个片段与其他片段重叠", index+1)
			}
			covered[pos] = true
		}
		segment.NewIssueTitle = normalizeIssueTitle(segment.NewIssueTitle)
		switch segment.Action {
		case IssueSegmentCreate:
			if segment.IssueID != "" || segment.NewIssueTitle == "" || len([]rune(segment.NewIssueTitle)) > maxIssueTitleRunes {
				return nil, "", fmt.Errorf("第 %d 个新 Issue 片段必须提供 1–%d 字标题且不能同时提供 issueId", index+1, maxIssueTitleRunes)
			}
			segment.IssueID = issueStableID(teamID, input.ID, input.Revision, segment.NewIssueTitle)
			linked = true
		case IssueSegmentLink:
			if input.NewIssue {
				return nil, "", fmt.Errorf("第 %d 个片段不得关联旧事项：用户选择了新事项", index+1)
			}
			existing := issues[segment.IssueID]
			if segment.IssueID == "" || existing == nil || existing.TeamID != teamID || segment.NewIssueTitle != "" {
				return nil, "", fmt.Errorf("第 %d 个关联片段引用了不存在或不属于当前团队的 Issue", index+1)
			}
			linked = true
		case IssueSegmentIgnore:
			if segment.IssueID != "" || segment.NewIssueTitle != "" {
				return nil, "", fmt.Errorf("第 %d 个无需建项片段不能带 Issue 标识或标题", index+1)
			}
		case IssueSegmentClarify:
			segment.Reason = strings.TrimSpace(segment.Reason)
			if segment.IssueID != "" || segment.NewIssueTitle != "" || segment.Reason == "" || len([]rune(segment.Reason)) > maxIssueClarificationRunes {
				return nil, "", fmt.Errorf("第 %d 个待澄清片段必须给出不超过 %d 字的原因", index+1, maxIssueClarificationRunes)
			}
			clarified = true
		default:
			return nil, "", fmt.Errorf("第 %d 个 Issue 片段 action 无效", index+1)
		}
		validated[index] = segment
	}
	for pos, ok := range covered {
		if !ok && !unicode.IsSpace(runes[pos]) {
			end := pos + 1
			for end < len(runes) && !covered[end] {
				end++
			}
			return nil, "", fmt.Errorf("Issue 提案漏掉原文位置 %d；未覆盖区间 [%d,%d)，原文共 %d 个 Unicode rune，遗漏内容 %q。整段归类请使用 source=full，不要逐字猜测结束位置", pos, pos, end, len(runes), truncateRunes(string(runes[pos:end]), 80))
		}
	}
	status := IssueAssociationIgnored
	if clarified {
		status = IssueAssociationClarification
	} else if linked {
		status = IssueAssociationLinked
	}
	if input.Intent == InputIntentTask && status == IssueAssociationIgnored {
		return nil, "", errors.New("用户明确要求执行任务，不能将整条任务标为 ignore；应关联执行事项，或明确 clarify 并向用户说明缺少什么")
	}
	return validated, status, nil
}

func (issue *Issue) Clone() *Issue {
	if issue == nil {
		return nil
	}
	copy := *issue
	copy.Links = append([]IssueInputLink(nil), issue.Links...)
	return &copy
}

// ApplyIssueProposal 校验原文覆盖完整性并提交 Issue 创建/关联事实。proposalID 基于输入版本生成，供结算重试幂等去重。
func (l *InputLedger) ApplyIssueProposal(teamID, proposalID string, proposal *IssueProposal) (*TeamInput, bool, error) {
	if teamID == "" || proposalID == "" || proposal == nil {
		return nil, false, errors.New("Issue 提案缺少团队、幂等标识或内容")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if owner, ok := l.ops[proposalID]; ok {
		if owner != proposal.InputID {
			return nil, false, ErrInputContentMismatch
		}
		if input := l.inputs[proposal.InputID]; input != nil && input.TeamID == teamID {
			return input.Clone(), true, nil
		}
		return nil, false, ErrNotFound
	}
	input := l.inputs[proposal.InputID]
	if input == nil || input.TeamID != teamID {
		return nil, false, ErrNotFound
	}
	if !input.IssueRouting {
		return nil, false, errors.New("该输入未启用 Issue 归类")
	}
	if input.AssociationStatus != IssueAssociationPending {
		return nil, false, errors.New("该输入当前不处于待归类状态")
	}
	if input.AssociationProposalID != "" {
		return nil, false, errors.New("该输入的 Issue 归类已经完成")
	}
	segments, status, err := validateIssueProposal(proposal, input, teamID, l.issues)
	if err != nil {
		return nil, false, err
	}
	created := []Issue{}
	createdByID := map[string]bool{}
	for _, segment := range segments {
		if segment.Action != IssueSegmentCreate || createdByID[segment.IssueID] || l.issues[segment.IssueID] != nil {
			continue
		}
		createdByID[segment.IssueID] = true
		created = append(created, Issue{ID: segment.IssueID, TeamID: teamID, Title: segment.NewIssueTitle})
	}
	reasons := []string{}
	for _, segment := range segments {
		if segment.Action == IssueSegmentClarify && segment.Reason != "" && !containsString(reasons, segment.Reason) {
			reasons = append(reasons, segment.Reason)
		}
	}
	change := issueProposalEvent{
		InputID: proposal.InputID, TeamID: teamID, Revision: input.Revision,
		ProposalID: proposalID, AssociationStatus: status,
		AssociationReason: strings.Join(reasons, "；"), Segments: segments, CreatedIssues: created,
	}
	raw, err := json.Marshal(change)
	if err != nil {
		return nil, false, err
	}
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false, err
	}
	event := newEvent("", EventIssueProposalApplied, "lead", payload)
	event.IdempotencyKey = proposalID
	if err := l.commitLocked(event, func() { l.applyInputEvent(event) }); err != nil {
		return nil, false, err
	}
	return l.inputs[proposal.InputID].Clone(), false, nil
}

func (l *InputLedger) applyIssueProposalEvent(event *Event) {
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		return
	}
	var change issueProposalEvent
	if err := json.Unmarshal(raw, &change); err != nil || change.InputID == "" || change.TeamID == "" || change.ProposalID == "" {
		return
	}
	input := l.inputs[change.InputID]
	if input == nil || input.TeamID != change.TeamID || input.AssociationProposalID == change.ProposalID {
		return
	}
	l.ops[change.ProposalID] = change.InputID
	for _, issue := range change.CreatedIssues {
		if issue.ID == "" || issue.TeamID != change.TeamID || issue.Title == "" || l.issues[issue.ID] != nil {
			continue
		}
		issue.CreatedAt = event.CreatedAt
		issue.UpdatedAt = event.CreatedAt
		l.issues[issue.ID] = issue.Clone()
		l.issuesOrder = append(l.issuesOrder, issue.ID)
	}
	source := []rune(input.Text)
	for _, segment := range change.Segments {
		if segment.Action != IssueSegmentCreate && segment.Action != IssueSegmentLink {
			continue
		}
		issue := l.issues[segment.IssueID]
		if issue == nil || issue.TeamID != change.TeamID || segment.SourceStart < 0 || segment.SourceEnd > len(source) || segment.SourceEnd <= segment.SourceStart {
			continue
		}
		link := IssueInputLink{
			IssueID: issue.ID, InputID: change.InputID, Revision: change.Revision,
			SourceStart: segment.SourceStart, SourceEnd: segment.SourceEnd,
			SourceText: string(source[segment.SourceStart:segment.SourceEnd]), LinkedAt: event.CreatedAt,
		}
		issue.Links = appendIssueInputLink(issue.Links, link)
		issue.UpdatedAt = event.CreatedAt
		input.IssueLinks = appendIssueInputLink(input.IssueLinks, link)
	}
	input.AssociationStatus = change.AssociationStatus
	input.AssociationReason = change.AssociationReason
	input.AssociationProposalID = change.ProposalID
	input.Version++
	input.UpdatedAt = event.CreatedAt
}

func appendIssueInputLink(links []IssueInputLink, link IssueInputLink) []IssueInputLink {
	for _, existing := range links {
		if existing.IssueID == link.IssueID && existing.InputID == link.InputID && existing.Revision == link.Revision &&
			existing.SourceStart == link.SourceStart && existing.SourceEnd == link.SourceEnd {
			return links
		}
	}
	return append(links, link)
}

// DeleteInput 只删除已经离开路由队列且没有关联事项的输入投影。
// 删除事实随 journal 和快照持久化，执行记录保持原样。
func (l *InputLedger) DeleteInput(teamID, inputID string, version uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	input := l.inputs[inputID]
	if input == nil || input.TeamID != teamID {
		return ErrNotFound
	}
	if input.Version != version {
		return ErrVersionConflict
	}
	if input.QueueStatus == InputQueued || input.QueueStatus == InputRouting || input.QueueStatus == InputWaitingInput {
		return fmt.Errorf("%w：消息仍在等待路由，请先取消或等待结束", ErrInputNotQueued)
	}
	for _, issue := range l.issues {
		if issue.TeamID != teamID {
			continue
		}
		for _, link := range issue.Links {
			if link.InputID == inputID {
				return fmt.Errorf("%w：消息已关联事项，请从事项详情删除", ErrInputNotQueued)
			}
		}
	}
	event := newEvent("", EventInputDeleted, "api", map[string]any{"teamId": teamID, "inputId": inputID})
	event.IdempotencyKey = "team:" + teamID + ":input:" + inputID + ":deleted"
	return l.commitLocked(event, func() { l.applyInputEvent(event) })
}

// DeleteIssue 只连带删除独占输入；共享原话及其余事项关联保留。
func (l *InputLedger) DeleteIssue(teamID, issueID string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	issue := l.issues[issueID]
	if issue == nil || issue.TeamID != teamID {
		return 0, ErrNotFound
	}
	inputIDs := []string{}
	seen := map[string]bool{}
	for _, link := range issue.Links {
		if seen[link.InputID] {
			continue
		}
		seen[link.InputID] = true
		input := l.inputs[link.InputID]
		if input == nil || input.TeamID != teamID {
			continue
		}
		shared := false
		for otherID, other := range l.issues {
			if otherID == issueID || other.TeamID != teamID {
				continue
			}
			for _, otherLink := range other.Links {
				if otherLink.InputID == link.InputID {
					shared = true
					break
				}
			}
			if shared {
				break
			}
		}
		if shared {
			continue
		}
		switch input.QueueStatus {
		case InputQueued, InputRouting, InputWaitingInput:
			return 0, fmt.Errorf("%w：事项仍有待路由对话", ErrInputNotQueued)
		}
		inputIDs = append(inputIDs, link.InputID)
	}
	event := newEvent("", EventIssueDeleted, "api", map[string]any{
		"teamId": teamID, "issueId": issueID, "inputIds": inputIDs,
	})
	event.IdempotencyKey = "team:" + teamID + ":issue:" + issueID + ":deleted"
	if err := l.commitLocked(event, func() { l.applyInputEvent(event) }); err != nil {
		return 0, err
	}
	return len(inputIDs), nil
}

func (l *InputLedger) applyIssueDeletedEvent(event *Event) {
	teamID := payloadString(event.Payload, "teamId")
	issueID := payloadString(event.Payload, "issueId")
	if teamID == "" || issueID == "" {
		return
	}
	deletedInputs := map[string]bool{}
	for _, inputID := range payloadStrings(event.Payload, "inputIds") {
		l.deleted[inputID] = teamID
		input := l.inputs[inputID]
		if input == nil || input.TeamID != teamID {
			continue
		}
		delete(l.inputs, inputID)
		deletedInputs[inputID] = true
	}
	for _, issue := range l.issues {
		if issue == nil || issue.TeamID != teamID {
			continue
		}
		links := issue.Links[:0]
		for _, link := range issue.Links {
			if link.IssueID != issueID && !deletedInputs[link.InputID] {
				links = append(links, link)
			}
		}
		if len(links) != len(issue.Links) {
			issue.Links = links
			issue.UpdatedAt = event.CreatedAt
		}
	}
	if issue := l.issues[issueID]; issue != nil && issue.TeamID == teamID {
		delete(l.issues, issueID)
		delete(l.issueGoals, issueID)
	}
	l.order = removeMissing(l.order, l.inputs)
	l.issuesOrder = removeMissing(l.issuesOrder, l.issues)
}

func (l *InputLedger) GetIssue(teamID, issueID string) *Issue {
	l.mu.Lock()
	defer l.mu.Unlock()
	issue := l.issues[issueID]
	if issue == nil || issue.TeamID != teamID {
		return nil
	}
	return issue.Clone()
}

func (l *InputLedger) ListIssues(teamID string) []*Issue {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows := []*Issue{}
	for _, key := range l.issuesOrder {
		if issue := l.issues[key]; issue != nil && issue.TeamID == teamID {
			rows = append(rows, issue.Clone())
		}
	}
	return rows
}

// IssueRunIDs 返回与事项关联的 Run 集合：经事项链接到的输入所路由/派生的全部 Run。
func (l *InputLedger) IssueRunIDs(teamID, issueID string) map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	runIDs := map[string]bool{}
	issue := l.issues[issueID]
	if issue == nil || issue.TeamID != teamID {
		return runIDs
	}
	for _, link := range issue.Links {
		input := l.inputs[link.InputID]
		if input == nil || input.TeamID != teamID {
			continue
		}
		for _, runID := range append(append([]string{}, input.RunIDs...), input.TargetRunID) {
			if runID != "" {
				runIDs[runID] = true
			}
		}
		for _, workItem := range input.WorkItems {
			if workItem.RunID != "" {
				runIDs[workItem.RunID] = true
			}
		}
	}
	return runIDs
}

func (l *InputLedger) IssueAssociationBriefing(teamID, inputID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	input := l.inputs[inputID]
	if input == nil || input.TeamID != teamID {
		return ""
	}
	var builder strings.Builder
	if input.Intent == InputIntentTask {
		builder.WriteString("[Team task request]\n用户通过任务派发入口明确要求团队执行本条内容，不是仅转告一份状态报告。正文若是计划或既有结果说明，应结合引用文件与前轮目标确定待执行工作并通过 delegate 派发；不要因为正文写了「已完成」就 ignore 整条任务。只有确实无法确定要执行什么时才 clarify，并给用户可读的澄清问题。\n")
	}
	if !input.IssueRouting || input.AssociationStatus != IssueAssociationPending || input.AssociationProposalID != "" {
		return builder.String()
	}
	if input.Historical {
		builder.WriteString("[Team historical issue routing]\n")
		builder.WriteString("这是从既有团队对话离线整理的历史原话。只归类主题，不要重新执行、委派或修改原要求。必须只输出 team-issues 归类块，不要输出 team-actions。\n")
	} else {
		builder.WriteString("[Team issue routing]\n")
		builder.WriteString("这是新收到的用户输入。先判断每个片段应关联已有 Issue、创建新 Issue、无需建项，还是需要澄清。归类提案必须用 team-issues 输出。需要修改时，关联提案后用 team-actions 把实施派给执行会话，本回合只做关联和派发。\n")
	}
	builder.WriteString("输出一个 team-issues JSON 块。格式：\n")
	builder.WriteString("<team-issues>\n")
	builder.WriteString(fmt.Sprintf("{\"inputId\":%q,\"revision\":%d,\"segments\":[{\"action\":\"create\",\"newIssueTitle\":\"简短事项标题\",\"source\":\"full\"}]}\n", input.ID, input.Revision))
	builder.WriteString("</team-issues>\n")
	builder.WriteString("原消息属于同一个主题时，使用唯一片段的 source=full，由网关解析全文区间；不要计算字符数，也不要同时填写 sourceStart/sourceEnd。action 仍须按实际语义选择 create/link/ignore/clarify，示例不是要求一律新建。\n")
	runeCount := len([]rune(input.Text))
	builder.WriteString(fmt.Sprintf("原文共 %d 个 Unicode rune，全文区间为 [0,%d)。只有需要拆分多个主题时才在同一个 segments 数组里用 sourceStart/sourceEnd 替代 source，不要同时输出全文示例和拆分提案。\n", runeCount, runeCount))
	builder.WriteString("各片段除来源外的字段：link 必须提供已有 issueId；create 必须提供 newIssueTitle；ignore 不带 Issue 标识或标题；clarify 必须提供 reason 且不带 Issue 标识或标题。\n")
	builder.WriteString("sourceStart/sourceEnd 是原消息的 0 起始 Unicode rune 半开区间。所有非空白原文必须且只能被一个片段覆盖；消息可以拆成多个不同主题，每段分别选择 action。只有主题明确连续时才关联已有 Issue；不要因为同属一个项目而合并。寒暄和不需要跟进的纯沟通使用 ignore；只有确实无法判断目标时才用 clarify。create 的标题要短且能代表长期事项。\n")
	builder.WriteString(fmt.Sprintf("当前输入：inputId=%s revision=%d。\n", input.ID, input.Revision))
	builder.WriteString("原始输入全文（片段区间以此文本的 Unicode rune 索引为准）：\n")
	builder.WriteString(input.Text)
	builder.WriteString("\n")
	if input.NewIssue {
		builder.WriteString("用户明确选择了新事项。实质工作用 create 新建，信息不足用 clarify；不得用 link 关联旧事项。\n")
		return builder.String()
	}
	existing := []*Issue{}
	for _, issueID := range l.issuesOrder {
		if issue := l.issues[issueID]; issue != nil && issue.TeamID == teamID {
			existing = append(existing, issue)
		}
	}
	if len(existing) == 0 {
		builder.WriteString("当前团队没有已有 Issue；实质工作通常新建 Issue，纯沟通标为 ignore。\n")
	} else {
		builder.WriteString("当前团队已有 Issue（只能用以下 ID 关联，不要用标题猜 ID）：\n")
		for _, issue := range existing {
			fmt.Fprintf(&builder, "- issueId=%s · title=%s\n", issue.ID, truncateRunes(issue.Title, maxIssueTitleRunes))
		}
		if referenced := l.issues[input.ReferencedIssueID]; referenced != nil && referenced.TeamID == teamID {
			fmt.Fprintf(&builder, "用户发送前在界面上选中了 issueId=%s（%s），本条消息大概率是对该事项的回复：优先 link 到它；只有内容明显属于其他主题时才另行关联或新建。\n", referenced.ID, truncateRunes(referenced.Title, maxIssueTitleRunes))
		}
	}
	return builder.String()
}

func IssueAssociationRepairPrompt(violations []string, attempt int) string {
	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("上一次历史输入归类提案第 %d 次校验失败，旧任务绝不会被执行。具体问题：\n", attempt))
	for i, violation := range boundedViolations(violations) {
		fmt.Fprintf(&builder, "%d. %s\n", i+1, violation)
	}
	builder.WriteString("请只根据后附原始输入和 Issue 目录，重新输出 team-issues 块；不得输出 team-actions 或委派工作。\n")
	return builder.String()
}

func (l *InputLedger) FailIssueAssociation(teamID, inputID, reason string) (*TeamInput, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	input := l.inputs[inputID]
	if input == nil || input.TeamID != teamID {
		return nil, false, ErrNotFound
	}
	if !input.IssueRouting || input.AssociationStatus != IssueAssociationPending || input.AssociationProposalID != "" {
		return input.Clone(), true, nil
	}
	reason = truncateRunes(strings.TrimSpace(reason), maxIssueClarificationRunes)
	if reason == "" {
		reason = "主控未能完成 Issue 归类"
	}
	event := newEvent("", EventIssueAssociationFailed, "lead", map[string]any{
		"teamId": teamID, "inputId": inputID, "revision": jsoncompat.Num(input.Revision), "reason": reason,
	})
	event.IdempotencyKey = fmt.Sprintf("team:%s:input:%s:issue-failed:%d", teamID, inputID, input.Revision)
	if input.AssociationAttempt > 0 {
		// 重新归类后的再次失败是新事实，不能被首次失败的幂等键吞掉。
		event.IdempotencyKey += fmt.Sprintf(":retry-%d", input.AssociationAttempt)
	}
	if err := l.commitLocked(event, func() { l.applyIssueAssociationFailedEvent(event) }); err != nil {
		return nil, false, err
	}
	return l.inputs[inputID].Clone(), false, nil
}

func (l *InputLedger) applyIssueAssociationFailedEvent(event *Event) {
	inputID := payloadString(event.Payload, "inputId")
	teamID := payloadString(event.Payload, "teamId")
	input := l.inputs[inputID]
	if input == nil || input.TeamID != teamID || input.Revision != payloadInt(event.Payload, "revision") ||
		!input.IssueRouting || input.AssociationStatus != IssueAssociationPending || input.AssociationProposalID != "" {
		return
	}
	input.AssociationStatus = IssueAssociationFailed
	input.AssociationReason = payloadString(event.Payload, "reason")
	input.Version++
	input.UpdatedAt = event.CreatedAt
}

// classificationRetrySeparator 分隔归类任务 Run 标识中的输入标识与重试序号（输入标识是 UUID，不含此字符）。
const classificationRetrySeparator = "~retry-"

// ClassificationRunID 返回输入第 attempt 次归类任务的 Run 标识：首次沿用输入标识，
// 重新归类追加序号（旧归类 Run 保留为历史，不复用）。
func ClassificationRunID(inputID string, attempt int) string {
	if attempt <= 0 {
		return inputID
	}
	return fmt.Sprintf("%s%s%d", inputID, classificationRetrySeparator, attempt)
}

// classificationInputID 从归类任务的 Run 标识还原输入标识。
func classificationInputID(runID string) string {
	if index := strings.Index(runID, classificationRetrySeparator); index > 0 {
		return runID[:index]
	}
	return runID
}

// RetryIssueAssociation 让归类失败的输入回到待归类（用户操作，opID 幂等、乐观版本）。
// 调用方随后以 ClassificationRunID(inputID, 新 attempt) 创建归类任务。
func (l *InputLedger) RetryIssueAssociation(teamID, inputID, opID string, expectedVersion uint64) (*TeamInput, bool, error) {
	return l.issueAssociationUserOp(teamID, inputID, opID, expectedVersion, EventIssueAssociationRetried, IssueAssociationFailed, "只有归类失败的消息可以重新归类")
}

// ResolveIssueClarification 把需要澄清的输入标记为已在后续消息中澄清（用户操作）。
func (l *InputLedger) ResolveIssueClarification(teamID, inputID, opID string, expectedVersion uint64) (*TeamInput, bool, error) {
	return l.issueAssociationUserOp(teamID, inputID, opID, expectedVersion, EventIssueClarificationResolved, IssueAssociationClarification, "只有需要澄清的消息可以标记已澄清")
}

func (l *InputLedger) issueAssociationUserOp(teamID, inputID, opID string, expectedVersion uint64, eventType, wantStatus, invalid string) (*TeamInput, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if input, duplicate, err := l.replayOpLocked(teamID, inputID, opID); duplicate || err != nil {
		return input, duplicate, err
	}
	input := l.inputs[inputID]
	if input == nil || input.TeamID != teamID {
		return nil, false, ErrNotFound
	}
	if !input.IssueRouting || input.AssociationStatus != wantStatus {
		return nil, false, fmt.Errorf("%w：%s", ErrInputNotQueued, invalid)
	}
	if input.Version != expectedVersion {
		return nil, false, ErrVersionConflict
	}
	payload := map[string]any{"teamId": teamID, "inputId": inputID, "opId": opID, "revision": jsoncompat.Num(input.Revision)}
	if eventType == EventIssueAssociationRetried {
		payload["attempt"] = jsoncompat.Num(input.AssociationAttempt + 1)
	}
	event := newEvent("", eventType, "api", payload)
	event.IdempotencyKey = "team:" + teamID + ":input:" + inputID + ":" + eventType + ":" + opID
	if err := l.commitLocked(event, func() { l.applyInputEvent(event) }); err != nil {
		return nil, false, err
	}
	return l.inputs[inputID].Clone(), false, nil
}

func (l *InputLedger) applyIssueAssociationUserEvent(event *Event) {
	inputID := payloadString(event.Payload, "inputId")
	if opID := payloadString(event.Payload, "opId"); opID != "" {
		l.ops[opID] = inputID
	}
	input := l.inputs[inputID]
	if input == nil || input.TeamID != payloadString(event.Payload, "teamId") || input.Revision != payloadInt(event.Payload, "revision") {
		return
	}
	switch event.Type {
	case EventIssueAssociationRetried:
		attempt := payloadInt(event.Payload, "attempt")
		if input.AssociationStatus != IssueAssociationFailed || attempt <= input.AssociationAttempt {
			return
		}
		input.AssociationStatus, input.AssociationReason, input.AssociationAttempt = IssueAssociationPending, "", attempt
	case EventIssueClarificationResolved:
		if input.AssociationStatus != IssueAssociationClarification {
			return
		}
		input.AssociationStatus, input.AssociationReason = IssueAssociationIgnored, "用户已在后续消息中澄清"
	default:
		return
	}
	input.Version++
	input.UpdatedAt = event.CreatedAt
}

func issueInputIDForLeadTask(run *Run, task *Task) string {
	if run == nil || task == nil || (task.ExecutionContext == ExecutionContextLeadRun && !task.IssueClassificationOnly) {
		return ""
	}
	id := task.ID
	if strings.HasPrefix(id, actionRepairPrefix) {
		id = actionRepairRoot(id)
	}
	switch {
	case id == "lead":
		if run.IsIssueClassificationOnly() {
			return classificationInputID(run.ID)
		}
		return run.ID
	case strings.HasPrefix(id, "input-"):
		return strings.TrimPrefix(id, "input-")
	default:
		return ""
	}
}

func issueProposalID(teamID, inputID string, revision int) string {
	return fmt.Sprintf("team:%s:input:%s:issue-proposal:%d", teamID, inputID, revision)
}
