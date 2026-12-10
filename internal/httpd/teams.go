package httpd

// teams.go serves /api/teams*（docs/team-orchestration-plan.md §10.1/10.2/10.3
// 的阶段一子集）：Team/成员/Run 的认证、输入校验、幂等创建与乐观版本冲突
//（§8.4），cancel/resume 调用编排服务，以及每 Run 的事件投影——changes
// 长轮询 + events SSE（照 sessions.go 的 SSE 帧约定）。本文件不含任何调度或
// 恢复决策：那全部在 internal/team，这里只做参数校验、调用服务、返回投影。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/google/uuid"
)

// teamIDPattern 与 sessions.go threadRoute 的会话 id 同款形状；member id 走
// team.ValidMemberID（^[A-Za-z0-9_-]{1,64}$）。
var teamIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{4,127}$`)

const (
	// teamMaxMembers 限制单支团队的成员数（防误操作的松护栏）。
	teamMaxMembers = 50
	// teamGoalMaxRunes 是 Run 目标的字数上限（§10.2 校验层）。
	teamGoalMaxRunes = 10000
)

// TeamInput 路由状态（§5 路由词汇，阶段二只落地 new_task；其余留给阶段四
// 的持续反馈路由——届时 GET 投影附带路由理由）。
const (
	TeamInputRouteNewTask  = "new_task"
	TeamInputRouteFollowUp = "follow_up"
	TeamInputRouteAmend    = "amend"
	TeamInputRouteAnswer   = "answer"
	TeamInputRouteClarify  = "clarify"
	TeamInputRouteSteer    = "steer"
)

// handleTeams 分发 /api/teams* 路由。method 由挂载点传入（PATCH/DELETE 是
// web/team.js 契约使用的真实 HTTP 方法）；认证与 CSRF 已在挂载点完成。
func (h *handler) handleTeams(method string) {
	rest := strings.Trim(strings.TrimPrefix(h.request.URL.Path, "/api/teams"), "/")
	if rest == "" {
		switch method {
		case http.MethodGet:
			h.handleTeamsList()
		case http.MethodPost:
			h.handleTeamsCreate()
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
		return
	}
	// /api/teams/workspaces 是无 teamID 前缀的集合端点（§6.4 注册表）。注意
	// "workspaces" 本身过团队 id 正则，必须先于 teamID 解析拦截——该单词
	// 由此保留，不能再用作团队 id。
	if rest == "workspaces" {
		switch method {
		case http.MethodGet:
			h.handleTeamWorkspaceList()
		case http.MethodPost:
			h.handleTeamWorkspaceRegister()
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
		return
	}
	segments := strings.Split(rest, "/")
	teamID := segments[0]
	if !teamIDPattern.MatchString(teamID) {
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
		return
	}
	if h.handleSwarmRoute(method, segments) {
		return
	}
	switch {
	case len(segments) == 1:
		switch method {
		case http.MethodGet:
			h.handleTeamGet(teamID)
		case http.MethodPatch:
			h.handleTeamUpdate(teamID)
		case http.MethodDelete:
			h.handleTeamDelete(teamID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 2 && segments[1] == "members" && method == http.MethodPost:
		h.handleMemberAdd(teamID)
	case len(segments) == 3 && segments[1] == "members":
		memberID := segments[2]
		if !team.ValidMemberID(memberID) {
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
			return
		}
		switch method {
		case http.MethodPatch:
			h.handleMemberUpdate(teamID, memberID)
		case http.MethodDelete:
			h.handleMemberDelete(teamID, memberID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 2 && segments[1] == "runs":
		switch method {
		case http.MethodGet:
			h.handleRunList(teamID)
		case http.MethodPost:
			h.handleRunCreate(teamID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 2 && segments[1] == "lead-context" && method == http.MethodPost:
		// 主控上下文管理（/new 换绑与网关转录压缩后的 rebind）：只动 Lead
		// 一人的绑定，不创建 Run、不触碰其他成员。
		h.handleTeamLeadContext(teamID)
	case len(segments) == 2 && segments[1] == "tasks" && method == http.MethodGet:
		h.handleTeamTaskList(teamID)
	case len(segments) == 2 && segments[1] == "task-events" && method == http.MethodGet:
		h.handleTeamTaskEvents(teamID)
	case len(segments) == 2 && segments[1] == "issues" && method == http.MethodGet:
		h.handleTeamIssuesList(teamID)
	case len(segments) == 3 && segments[1] == "issues" && segments[2] == "backfill" && method == http.MethodPost:
		h.handleTeamIssueBackfill(teamID)
	case len(segments) == 3 && segments[1] == "issues":
		switch method {
		case http.MethodGet:
			h.handleTeamIssueGet(teamID, segments[2])
		case http.MethodDelete:
			h.handleTeamIssueDelete(teamID, segments[2])
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 2 && segments[1] == "inputs":
		// TeamInput 长期入口（§10 阶段二）：POST 202 {inputId, routeStatus}，
		// 同 id 幂等重放；GET 按接受序分页查看持久队列（阶段 1，
		// docs/team-demand-queue-plan.md §3.2）。
		switch method {
		case http.MethodPost:
			h.handleTeamInputsCreate(teamID)
		case http.MethodGet:
			h.handleTeamInputsList(teamID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 3 && segments[1] == "inputs":
		inputID := segments[2]
		switch method {
		case http.MethodGet:
			h.handleTeamInputGet(teamID, inputID)
		case http.MethodPatch:
			h.handleTeamInputRevise(teamID, inputID)
		case http.MethodDelete:
			h.handleTeamInputDelete(teamID, inputID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 4 && segments[1] == "inputs" && method == http.MethodPost:
		// 排队操作（阶段 1）：立即发送只提前路由顺序；取消仅未派发部分。
		switch segments[3] {
		case "prioritize":
			h.handleTeamInputPrioritize(teamID, segments[2])
		case "cancel":
			h.handleTeamInputCancel(teamID, segments[2])
		case "revoke-route":
			h.handleTeamInputRevokeRoute(teamID, segments[2])
		case "retarget":
			h.handleTeamInputRetarget(teamID, segments[2])
		case "propose":
			h.handleTeamInputPropose(teamID, segments[2])
		case "retry-classification":
			h.handleTeamInputRetryClassification(teamID, segments[2])
		case "resolve-clarification":
			h.handleTeamInputResolveClarification(teamID, segments[2])
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 2 && segments[1] == "schedule":
		// 定时触发配置（§12 阶段四工作项 1 的 HTTP 配置面）：GET 无配置
		// 404（前端据此展示未配置态）、PUT 全量模板写。
		switch method {
		case http.MethodGet:
			h.handleTeamScheduleGet(teamID)
		case http.MethodPut:
			h.handleTeamSchedulePut(teamID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
	case len(segments) == 3 && segments[1] == "runs" && method == http.MethodGet:
		h.handleRunGet(teamID, segments[2])
	case len(segments) == 4 && segments[1] == "runs":
		h.handleRunAction(method, teamID, segments[2], segments[3])
	case len(segments) == 2 && segments[1] == "quotas" && method == http.MethodGet:
		h.handleTeamQuotas(teamID)
	case len(segments) == 2 && segments[1] == "aimd" && method == http.MethodGet:
		// AIMD 桶状态快照（§6.3 阶段二：只读出口，无写端点）。
		h.handleTeamAIMD(teamID)
	case len(segments) == 5 && segments[1] == "runs" && segments[3] == "tasks" && method == http.MethodGet:
		h.handleTeamTaskCheck(teamID, segments[2], segments[4])
	case len(segments) == 6 && segments[1] == "runs" && segments[3] == "tasks" &&
		segments[5] == "update" && method == http.MethodPost:
		h.handleTeamTaskUpdate(teamID, segments[2], segments[4])
	case len(segments) == 6 && segments[1] == "runs" && segments[3] == "tasks" &&
		segments[5] == "diff" && method == http.MethodGet:
		// 任务级新段形状（§10.2 阶段二增量）：runs/:runID/tasks/:taskID/diff。
		h.handleRunTaskDiff(teamID, segments[2], segments[4])
	case len(segments) == 7 && segments[1] == "runs" && segments[3] == "tasks" &&
		segments[5] == "workspace" && segments[6] == "cleanup" && method == http.MethodPost:
		h.handleRunTaskCleanup(teamID, segments[2], segments[4])
	default:
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
	}
}

// ---- Team 集合与单体 ----

func (h *handler) handleTeamsList() {
	rows := &jsoncompat.Array{}
	for _, teamRow := range h.server.TeamStore.Teams() {
		rows.Items = append(rows.Items, h.teamProject(teamRow))
	}
	result := jsoncompat.NewObject()
	result.Set("teams", rows)
	if store, ok := h.server.TeamStore.(interface{ TeamsLedgerWarning() string }); ok {
		if warning := store.TeamsLedgerWarning(); warning != "" {
			result.Set("ledgerWarning", warning)
		}
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleTeamsCreate 创建 Team（§10.1）。请求 id（可选 UUID）是幂等键：同 id
// 同内容重放返回已建团队 + duplicate:true（creations 模式）；异内容 400。
func (h *handler) handleTeamsCreate() {
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	requestID, _ := body.MustGet("id").(string)
	if requestID != "" {
		if _, parseErr := uuid.Parse(requestID); parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("创建请求标识无效"))
			return
		}
	}
	name := strings.TrimSpace(stringField(body, "name"))
	if name == "" || len([]rune(name)) > 120 {
		h.fail(http.StatusBadRequest, errorBody("请输入 1–120 字的团队名称"))
		return
	}
	project := stringField(body, "project")
	rawMembers, _ := body.MustGet("members").(*jsoncompat.Array)
	memberItems := []any{}
	if rawMembers != nil {
		memberItems = rawMembers.Items
	}
	if len(memberItems) > teamMaxMembers {
		h.fail(http.StatusBadRequest, errorBody(fmt.Sprintf("成员数量超过上限：最多 %d 名", teamMaxMembers)))
		return
	}
	if project == "" {
		h.fail(http.StatusBadRequest, errorBody("请选择团队的项目空间"))
		return
	}
	projectCwd := h.resolveProjectCwd(project)
	if projectCwd == "" {
		h.fail(http.StatusBadRequest, errorBody("团队的项目空间无效，请刷新项目列表"))
		return
	}
	members := make([]team.TeamMember, 0, len(memberItems))
	seen := map[string]bool{}
	for index, item := range memberItems {
		entry, ok := item.(*jsoncompat.Object)
		if !ok {
			h.fail(http.StatusBadRequest, errorBody("成员记录必须是对象"))
			return
		}
		member, memberErr := h.parseTeamMember(entry, index)
		if memberErr != nil {
			h.fail(http.StatusBadRequest, errorBody(memberErr.Error()))
			return
		}
		if seen[member.ID] {
			h.fail(http.StatusBadRequest, errorBody("成员 ID 已存在："+member.ID))
			return
		}
		if other, duplicate := duplicateProfile(members, member, member.ID); duplicate {
			h.fail(http.StatusBadRequest, errorBody(duplicateProfileMessage(other)))
			return
		}
		seen[member.ID] = true
		members = append(members, member)
	}
	leadID := stringField(body, "leadId")
	if leadID != "" && !seen[leadID] {
		h.fail(http.StatusBadRequest, errorBody("负责人必须是团队成员"))
		return
	}
	if leadID == "" && len(members) > 0 {
		leadID = members[0].ID
	}
	if leadID == "" {
		h.fail(http.StatusBadRequest, errorBody("团队至少需要一名负责人"))
		return
	}
	if lead := members[teamMemberIndex(&team.Team{Members: members}, leadID)]; !lead.Enabled {
		h.fail(http.StatusBadRequest, errorBody(disabledLeadMessage("主控", lead)))
		return
	}
	teamID := requestID
	if teamID == "" {
		teamID = uuid.NewString()
	}
	policy, policyErr := parseTeamPolicy(body.MustGet("policy"), team.DefaultPolicy())
	if policyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(policyErr.Error()))
		return
	}
	if requestID != "" {
		if existing := h.server.TeamStore.Team(teamID); existing != nil {
			same := existing.Name == name && existing.Project == project && existing.LeadID == leadID &&
				sameTeamMembers(existing.Members, members) && existing.Policy == policy
			if !same {
				h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同内容"))
				return
			}
			result := h.teamProject(existing)
			result.Set("duplicate", true)
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
	}
	now := time.Now()
	created := &team.Team{ID: teamID, Name: name, Project: project, ProjectCwd: projectCwd, Members: members,
		LeadID: leadID, Policy: policy, CreatedAt: now, UpdatedAt: now}
	// Lead 控制会话随建团创建（团队唯一的长期会话）；创建键由团队 id 派生，
	// 同一创建请求重放复用同一会话。
	leadSession, status, leadErr := h.server.createLeadControlSession(created, leadControlCreationID(teamID, leadID, 0))
	if leadErr != nil {
		h.fail(status, errorBody(leadErr.Error()))
		return
	}
	created.LeadSessionID = leadSession
	if err := h.server.TeamStore.SaveTeam(created); err != nil {
		// 版本哨兵 409，磁盘/IO 500（评审遗留①：不再是统一的 409）。
		h.failTeamStoreError(err)
		return
	}
	h.output(http.StatusOK, h.teamProject(created), contentTypeJSON, "")
}

// leadControlCreationID 派生 Lead 控制会话的 Creations 账本键：团队 + Lead +
// 版本号，换 Lead 或 Lead 能力档变化时版本不同，得到新的控制会话。
func leadControlCreationID(teamID, leadID string, version uint64) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("team:%s:lead-control:%s:%d", teamID, leadID, version))).String()
}

func (h *handler) handleTeamGet(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	h.output(http.StatusOK, h.teamProject(teamRow), contentTypeJSON, "")
}

// versionConflictBody 是团队/成员写接口的乐观版本冲突应答。带 code 供界面区分「团队已在
// 别处更新、同步后重试」与其它 409（仍有未结束的 Run 等）——后者同步后重试仍会失败。
func versionConflictBody() *jsoncompat.Object {
	body := errorBody("版本冲突，请刷新后重试")
	body.Set("code", "version_conflict")
	return body
}

// handleTeamUpdate 处理 PATCH /api/teams/:id：name/leadId/reviewerId/policy 部分更新，
// 携带期望版本（§8.4，不符 409）。
func (h *handler) handleTeamUpdate(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	version, versionErr := parseTeamVersion(body)
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	if version != teamRow.Version {
		h.fail(http.StatusConflict, versionConflictBody())
		return
	}
	if raw, exists := body.Get("project"); exists && objectString(raw) != teamRow.Project {
		h.fail(http.StatusBadRequest, errorBody("团队绑定项目后不可修改，请新建团队"))
		return
	}
	if raw, exists := body.Get("name"); exists {
		name := strings.TrimSpace(objectString(raw))
		if name == "" || len([]rune(name)) > 120 {
			h.fail(http.StatusBadRequest, errorBody("请输入 1–120 字的团队名称"))
			return
		}
		teamRow.Name = name
	}
	var newLeadSession string
	defer func() {
		if newLeadSession != "" {
			h.server.retireLeadControlSession(newLeadSession)
		}
	}()
	if raw, exists := body.Get("leadId"); exists {
		leadID := objectString(raw)
		if leadID != "" {
			index := teamMemberIndex(teamRow, leadID)
			if index < 0 {
				h.fail(http.StatusBadRequest, errorBody("负责人必须是团队成员"))
				return
			}
			if teamRow.Members[index].AgentKind == "codex" {
				h.fail(http.StatusBadRequest, errorBody(codexTeamMemberOnly))
				return
			}
			// 已下线的能力档设为主控后，Lead 回合会全部停靠等待处理。
			if !teamRow.Members[index].Enabled {
				h.fail(http.StatusBadRequest, errorBody(disabledLeadMessage("主控", teamRow.Members[index])))
				return
			}
		}
		if leadID == "" {
			h.fail(http.StatusBadRequest, errorBody("团队至少需要一名负责人"))
			return
		}
		if leadID != teamRow.LeadID {
			for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
				if !team.RunTerminal(run.Status) {
					h.fail(http.StatusConflict, errorBody("仍有未结束的 Run，请先暂停或完成后再更换主控"))
					return
				}
			}
			// 新 Lead 的能力档可能是另一种 Agent：换一个 Lead 控制会话。
			creationID := leadControlCreationID(teamID, leadID, teamRow.Version)
			freshLeadSession := h.server.Creations == nil || h.server.Creations.lookup(creationID) == nil
			teamRow.LeadID = leadID
			leadSession, status, leadErr := h.server.createLeadControlSession(teamRow, creationID)
			if leadErr != nil {
				h.fail(status, errorBody(leadErr.Error()))
				return
			}
			teamRow.LeadSessionID = leadSession
			if freshLeadSession {
				// 存档被拒（版本冲突、磁盘错误）时这个控制会话没有被任何团队
				// 认领：回收，不在主列表里留一条孤儿会话。
				newLeadSession = leadSession
			}
		}
	}
	if raw, exists := body.Get("reviewerId"); exists {
		reviewerID := objectString(raw)
		if reviewerID != "" {
			index := teamMemberIndex(teamRow, reviewerID)
			if index < 0 {
				h.fail(http.StatusBadRequest, errorBody("默认评审必须是团队成员"))
				return
			}
			if teamRow.Members[index].AgentKind == "codex" {
				h.fail(http.StatusBadRequest, errorBody(codexTeamMemberOnly))
				return
			}
			if !teamRow.Members[index].Enabled {
				h.fail(http.StatusBadRequest, errorBody(disabledLeadMessage("默认评审", teamRow.Members[index])))
				return
			}
		}
		if reviewerID != teamRow.ReviewerID {
			for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
				if !team.RunTerminal(run.Status) {
					h.fail(http.StatusConflict, errorBody("仍有未结束的 Run，请先暂停或完成后再更换默认评审"))
					return
				}
			}
		}
		teamRow.ReviewerID = reviewerID
	}
	policy, policyErr := parseTeamPolicy(body.MustGet("policy"), teamRow.Policy)
	if policyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(policyErr.Error()))
		return
	}
	autoDispatchEnabled := policy.AutoDispatch && !teamRow.Policy.AutoDispatch
	teamRow.Policy = policy
	teamRow.UpdatedAt = time.Now()
	if err := h.server.TeamStore.SaveTeam(teamRow); err != nil {
		h.failTeamStoreError(err)
		return
	}
	newLeadSession = "" // 存档成功：控制会话归团队所有，不回收
	if autoDispatchEnabled && h.server.Teams != nil {
		h.server.Teams.ResumeActionApprovalParks(teamRow.ID)
	}
	h.output(http.StatusOK, h.teamProject(teamRow), contentTypeJSON, "")
}

// handleTeamDelete 删除 Team 及其 Run 记录（§10.1：仍有非终态 Run 时 409，
// 用户必须先取消或等待结束）。期望版本经 query ?version= 或 JSON body 提供，
// 缺省视为无条件删除（阶段一前端未携带版本，活动 Run 拦截才是关键保护）。
func (h *handler) handleTeamDelete(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	version, hasVersion, versionErr := h.teamRequestVersion()
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	if hasVersion && version != teamRow.Version {
		h.fail(http.StatusConflict, versionConflictBody())
		return
	}
	for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
		if !team.RunTerminal(run.Status) {
			h.fail(http.StatusConflict, errorBody("团队仍有未结束的 Run，请先取消或等待结束"))
			return
		}
	}
	if err := h.server.TeamStore.DeleteTeam(teamID, teamRow.Version); err != nil {
		h.failTeamStoreError(err)
		return
	}
	// Lead 控制会话是网关为这个团队建的；团队没了它就不再是团队聊天，一并移出
	// 列表（隐藏，Agent 侧记录保留）。必须在 DeleteTeam 之后：删除保护按现存
	// 团队判定，团队已删就不再拦。
	h.server.retireLeadControlSession(teamRow.LeadSessionID)
	// 输入账本随之清理（阶段 1）：journal 原件保留（清理事实另落一条事件），
	// 投影不再跟随团队复活。
	if h.server.TeamInputs != nil {
		if err := h.server.TeamInputs.PurgeTeam(teamID); err != nil {
			log.Printf("team %s 输入账本清理失败: %v", teamID, err)
		}
	}
	result := jsoncompat.NewObject()
	result.Set("ok", true)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// ---- 成员管理 ----

// handleMemberAdd 添加一个能力档成员（不创建会话，任务派发时按需开会话）。
func (h *handler) handleMemberAdd(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	version, versionErr := parseTeamVersion(body)
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	if version != teamRow.Version {
		h.fail(http.StatusConflict, versionConflictBody())
		return
	}
	if len(teamRow.Members) >= teamMaxMembers {
		h.fail(http.StatusBadRequest, errorBody(fmt.Sprintf("成员数量超过上限：最多 %d 名", teamMaxMembers)))
		return
	}
	member, memberErr := h.parseTeamMember(body, len(teamRow.Members))
	if memberErr != nil {
		h.fail(http.StatusBadRequest, errorBody(memberErr.Error()))
		return
	}
	if member.Role == team.RoleLead {
		member.Role = team.RoleMember // 负责人只能经「更换负责人」切换
	}
	if teamMemberIndex(teamRow, member.ID) >= 0 {
		h.fail(http.StatusBadRequest, errorBody("成员 ID 已存在："+member.ID))
		return
	}
	if other, duplicate := duplicateProfile(teamRow.Members, member, member.ID); duplicate {
		h.fail(http.StatusBadRequest, errorBody(duplicateProfileMessage(other)))
		return
	}
	teamRow.Members = append(teamRow.Members, member)
	teamRow.UpdatedAt = time.Now()
	if err := h.server.TeamStore.SaveTeam(teamRow); err != nil {
		h.failTeamStoreError(err)
		return
	}
	h.output(http.StatusOK, h.teamProject(teamRow), contentTypeJSON, "")
}

// handleMemberUpdate 处理 PATCH member：name/tags/role/enabled 与换绑 sessionId
// （换绑重新解析 agentKind，非 ACP 会话仍拒绝）。
func (h *handler) handleMemberUpdate(teamID, memberID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	index := teamMemberIndex(teamRow, memberID)
	if index < 0 {
		h.fail(http.StatusNotFound, errorBody("成员不存在，请刷新团队"))
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	version, versionErr := parseTeamVersion(body)
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	if version != teamRow.Version {
		h.fail(http.StatusConflict, versionConflictBody())
		return
	}
	member := &teamRow.Members[index]
	// profileKeyChanged：Agent、模型、强度、角色这组「能力」是否被改动；只有改了
	// 才需要查重（编辑自身的备注、标签不算重复，历史遗留的重复档也仍可编辑）。
	// 成员不再有备注名：展示名由 Agent · 模型 · 强度派生，旧客户端传的 name 忽略。
	profileKeyChanged := false
	if raw, exists := body.Get("tags"); exists {
		tags, tagsErr := parseTeamMemberTags(raw)
		if tagsErr != nil {
			h.fail(http.StatusBadRequest, errorBody(tagsErr.Error()))
			return
		}
		member.Tags = tags
	}
	if raw, exists := body.Get("role"); exists {
		role := objectString(raw)
		if member.AgentKind == "codex" && role != team.RoleMember {
			h.fail(http.StatusBadRequest, errorBody(codexTeamMemberOnly))
			return
		}
		switch role {
		case team.RoleLead, team.RoleMember, team.RoleReviewer, team.RoleAdvisor, team.RoleScout:
			profileKeyChanged = profileKeyChanged || role != member.Role
			member.Role = role
		default:
			h.fail(http.StatusBadRequest, errorBody("成员角色无效："+role))
			return
		}
	}
	if raw, exists := body.Get("enabled"); exists {
		enabled, ok := raw.(bool)
		if !ok {
			h.fail(http.StatusBadRequest, errorBody("成员启用状态必须是布尔值"))
			return
		}
		if !enabled && teamRow.LeadID == memberID {
			h.fail(http.StatusBadRequest, errorBody("不能停用负责人成员，请先更换负责人"))
			return
		}
		if !enabled && teamRow.ReviewerID == memberID {
			h.fail(http.StatusBadRequest, errorBody("不能停用默认评审，请先更换默认评审"))
			return
		}
		member.Enabled = enabled
	}
	if _, exists := body.Get("sessionId"); exists {
		h.fail(http.StatusBadRequest, errorBody("成员不再绑定会话，请修改能力档的模型或推理强度"))
		return
	}
	if raw, exists := body.Get("agent"); exists && objectString(raw) != member.AgentKind {
		h.fail(http.StatusBadRequest, errorBody("能力档的 Agent 不可修改，请移除后重新添加"))
		return
	}
	settingsTouched := false
	resetToDefault := false
	if raw, exists := body.Get("model"); exists {
		model := strings.TrimSpace(objectString(raw))
		if len(model) > 200 || !h.server.agentModels.knownModel(member.AgentKind, model) {
			h.fail(http.StatusBadRequest, errorBody("Agent "+member.AgentKind+" 的模型目录里没有 "+model))
			return
		}
		settingsTouched = true
		profileKeyChanged = profileKeyChanged || model != member.Model
		resetToDefault = resetToDefault || (model == "" && member.Model != "")
		member.Model = model
	}
	if raw, exists := body.Get("effort"); exists {
		effort := objectString(raw)
		if manager := h.server.acpAgentSet()[member.AgentKind]; effort != "" && manager != nil && manager.EffortMap[effort] == "" {
			h.fail(http.StatusBadRequest, errorBody("Agent "+member.AgentKind+" 不支持推理强度 "+effort))
			return
		}
		settingsTouched = true
		profileKeyChanged = profileKeyChanged || effort != member.Effort
		resetToDefault = resetToDefault || (effort == "" && member.Effort != "")
		member.Effort = effort
	}
	if raw, exists := body.Get("note"); exists {
		note := strings.TrimSpace(objectString(raw))
		if len([]rune(note)) > 200 {
			h.fail(http.StatusBadRequest, errorBody("能力说明过长：最多 200 字"))
			return
		}
		member.Note = note
	}
	if raw, exists := body.Get("maxSessions"); exists {
		limit, ok := jsonInt(raw)
		if !ok || limit < 0 || limit > teamMemberMaxSessions {
			h.fail(http.StatusBadRequest, errorBody(fmt.Sprintf("并发上限须为 0–%d 的整数（0 表示不单独限制）", teamMemberMaxSessions)))
			return
		}
		member.MaxSessions = limit
	}
	if profileKeyChanged {
		if other, duplicate := duplicateProfile(teamRow.Members, *member, member.ID); duplicate {
			h.fail(http.StatusBadRequest, errorBody(duplicateProfileMessage(other)))
			return
		}
	}
	// 先存档、后同步：存档被拒（版本冲突）时团队和控制会话都不变，不会出现
	// 「会话已换成新模型、能力档还是旧的」。
	teamRow.UpdatedAt = time.Now()
	if err := h.server.TeamStore.SaveTeam(teamRow); err != nil {
		h.failTeamStoreError(err)
		return
	}
	result := h.teamProject(teamRow)
	// Lead 的模型或强度只要出现在请求里就同步一次（值没变也同步）：上一次同步
	// 失败后，把同一份设置再存一次就是重试。控制会话不在线时不拉起进程，
	// 下次打开按最新能力档补上；同步失败把原因带回前端。普通能力档只影响
	// 之后新开的工作线会话。
	if settingsTouched && member.ID == teamRow.LeadID && teamRow.LeadSessionID != "" {
		if warning := h.server.syncLeadControlSettings(member, teamRow.LeadSessionID, resetToDefault); warning != "" {
			log.Printf("team %s Lead 控制会话设置未同步: %s", teamRow.ID, warning)
			result.Set("warning", warning)
		}
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// duplicateProfile 返回与 member 能力相同的另一个成员：Agent、模型、推理
// 强度、角色都相同即重复（docs/team-member-profiles-design.md §3——同一能力档
// 可以同时承担多个任务，无需添加两份）。skip 是正在编辑的成员自身。
func duplicateProfile(members []team.TeamMember, member team.TeamMember, skip string) (team.TeamMember, bool) {
	for _, other := range members {
		if other.ID == skip || other.ID == member.ID {
			continue
		}
		if other.AgentKind == member.AgentKind && strings.TrimSpace(other.Model) == strings.TrimSpace(member.Model) &&
			other.Effort == member.Effort && other.Role == member.Role {
			return other, true
		}
	}
	return team.TeamMember{}, false
}

func profileLabel(member team.TeamMember) string {
	return member.Label()
}

func duplicateProfileMessage(other team.TeamMember) string {
	return "能力档重复：与「" + profileLabel(other) + "」的 Agent、模型、推理强度和角色都相同。同一能力档可以同时承担多个任务，无需再添加一份"
}

// disabledLeadMessage 是把已下线能力档设为主控/默认评审时的拒绝原因。
func disabledLeadMessage(role string, member team.TeamMember) string {
	return "不能把已下线的能力档设为" + role + "（" + profileLabel(member) + "）：它的任务会全部停靠。请先在团队设置中让它重新上线"
}

func (h *handler) handleMemberDelete(teamID, memberID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	index := teamMemberIndex(teamRow, memberID)
	if index < 0 {
		h.fail(http.StatusNotFound, errorBody("成员不存在，请刷新团队"))
		return
	}
	if teamRow.LeadID == memberID {
		h.fail(http.StatusBadRequest, errorBody("不能移除负责人成员，请先更换负责人"))
		return
	}
	for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
		if !team.RunTerminal(run.Status) {
			h.fail(http.StatusConflict, errorBody("仍有未结束的 Run，请先暂停或完成后再移除成员"))
			return
		}
	}
	version, hasVersion, versionErr := h.teamRequestVersion()
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	if hasVersion && version != teamRow.Version {
		h.fail(http.StatusConflict, versionConflictBody())
		return
	}
	teamRow.Members = append(teamRow.Members[:index], teamRow.Members[index+1:]...)
	if teamRow.ReviewerID == memberID {
		teamRow.ReviewerID = ""
	}
	teamRow.UpdatedAt = time.Now()
	if err := h.server.TeamStore.SaveTeam(teamRow); err != nil {
		h.failTeamStoreError(err)
		return
	}
	h.output(http.StatusOK, h.teamProject(teamRow), contentTypeJSON, "")
}

// ---- Run 管理 ----

func (h *handler) handleRunList(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	rows := &jsoncompat.Array{}
	query := h.request.URL.Query()
	includeClassification := query.Get("includeClassification") == "1"
	filter := query.Get("filter")
	if filter != "" && filter != "explicit-plan" {
		h.fail(http.StatusBadRequest, errorBody("未知 Run 筛选："+filter))
		return
	}
	for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
		if run.IsIssueClassificationOnly() && !includeClassification {
			continue
		}
		if filter == "explicit-plan" && (run.AutoPlan || run.ScheduledFrom != "" || run.IsIssueClassificationOnly()) {
			continue
		}
		summary := teamRunSummary(teamRow, run, h.server.TeamFeeds.Peek(run.ID))
		summary.Set("nextAction", h.withDispatchBlock(summary.MustGet("nextAction").(*jsoncompat.Object), run))
		h.decorateRunGoals(run, summary, false)
		rows.Items = append(rows.Items, summary)
	}
	result := jsoncompat.NewObject()
	result.Set("runs", rows)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

func teamLeadSessionID(teamRow *team.Team) string {
	if teamRow == nil {
		return ""
	}
	return teamRow.LeadSessionID
}

func (h *handler) teamConversation(threadID, teamID string) (*team.Team, error) {
	if teamID != "" {
		teamRow := h.server.TeamStore.Team(teamID)
		if teamRow == nil {
			return nil, errors.New("团队不存在，请刷新后重试")
		}
		// 懒物化 Agent 的主控会话有两个名字（占位 id 与物化后的后端 id），
		// 从主列表按任一个打开都必须仍是团队聊天。
		if !h.server.sameLeadSession(teamRow, threadID) {
			return nil, errors.New("当前会话不是该团队的负责人会话")
		}
		return teamRow, nil
	}
	var matched *team.Team
	for _, candidate := range h.server.TeamStore.Teams() {
		if !h.server.sameLeadSession(candidate, threadID) {
			continue
		}
		if matched != nil {
			return nil, errors.New("当前负责人会话属于多个团队，请携带 teamId 后重试")
		}
		matched = candidate
	}
	return matched, nil
}

// teamInputError 是 TeamInput 入口的可展示错误（HTTP 层按 status 落响应）。
type teamInputError struct {
	status  int
	message string
}

func (e *teamInputError) Error() string { return e.message }

// conversationTaskID 是后续团队消息的确定性任务 ID；inputID 不再机械地
// 等于 runID，重放可在全部 Run 中找到原任务，避免重复派单。team 包的路由
// 器（ConversationTaskID）用同一约定。
func conversationTaskID(inputID string) string { return team.ConversationTaskID(inputID) }

// findTeamInput 按消息幂等键查找初始 Run 或后续任务，供两个 TeamInput 入口
// 和 GET 投影共用。只识别主控 autoPlan 对话，显式计划 Run 不混入。
func (h *handler) findTeamInput(teamID, inputID string) (*team.Run, *team.Task) {
	if run := h.server.TeamStore.Run(inputID); run != nil && run.TeamID == teamID && !run.IsIssueClassificationOnly() && run.AutoPlan && run.Mode == team.ModeSingle {
		for i := range run.Tasks {
			if run.Tasks[i].ID == "lead" {
				return run, &run.Tasks[i]
			}
		}
	}
	taskID := conversationTaskID(inputID)
	for _, run := range h.server.TeamStore.RunsByTeam(teamID) {
		if run.IsIssueClassificationOnly() || !run.AutoPlan || run.Mode != team.ModeSingle {
			continue
		}
		for i := range run.Tasks {
			if run.Tasks[i].ID == taskID {
				return run, &run.Tasks[i]
			}
		}
	}
	return nil, nil
}

// createTeamInput 是两条 TeamInput 入口（POST /api/teams/:id/inputs 与主控
// 会话 direct-send 拦截）的共用核心：目标/附件校验 → inputID 幂等查找 →
// 活跃 autoPlan Run 追加 Lead 任务；无活跃 Run 时从最近终态 Run 创建修订，
// 尚无 Run 才创建初始 Run。多个活跃 Run 必须由用户先收敛，不能猜测目标。
// threadID 是附件上传账本的归属会话（Lead 会话）。
func (h *handler) createTeamInput(teamRow *team.Team, threadID, inputID, rawGoal string, attachments []string) (*team.Run, bool, error) {
	goal := strings.TrimSpace(rawGoal)
	if goal == "" && len(attachments) > 0 {
		goal = "请查看用户发送的图片和附件。"
	}
	if goal == "" || len([]rune(goal)) > teamGoalMaxRunes {
		return nil, false, &teamInputError{http.StatusBadRequest, "请输入 1–10000 字的团队消息，或附带图片后重试"}
	}
	if err := validateSubmissionInput(inputID, goal, "send"); err != nil {
		return nil, false, &teamInputError{http.StatusBadRequest, err.Error()}
	}
	for _, id := range attachments {
		if h.server.Uploads == nil {
			return nil, false, &teamInputError{http.StatusBadRequest, "当前网关未启用附件上传"}
		}
		if _, err := h.server.Uploads.Get(threadID, id); err != nil {
			return nil, false, &teamInputError{http.StatusBadRequest, err.Error()}
		}
	}
	if existing, task := h.findTeamInput(teamRow.ID, inputID); existing != nil {
		same := task.MemberID == teamRow.LeadID && task.Prompt == goal && sameStringSlices(task.Attachments, attachments)
		if !same {
			return nil, false, &teamInputError{http.StatusBadRequest, "同一消息标识不能用于不同内容"}
		}
		return existing, true, nil
	}
	runs := h.server.TeamStore.RunsByTeam(teamRow.ID)
	conversationRuns := make([]*team.Run, 0, len(runs))
	for _, run := range runs {
		if !run.IsIssueClassificationOnly() {
			conversationRuns = append(conversationRuns, run)
		}
	}
	runs = conversationRuns
	active := make([]*team.Run, 0, 1)
	for _, run := range runs {
		if !team.RunTerminal(run.Status) {
			active = append(active, run)
		}
	}
	if len(active) > 1 {
		return nil, false, &teamInputError{http.StatusConflict, "团队有多个未结束的 Run，请先完成或取消后再继续"}
	}
	if len(active) == 1 {
		run, duplicate, err := h.server.Teams.FollowUpConversationRun(teamRow, active[0].ID, conversationTaskID(inputID), goal, attachments)
		if errors.Is(err, team.ErrRunContentMismatch) {
			return nil, false, &teamInputError{http.StatusBadRequest, "同一消息标识不能用于不同内容"}
		}
		return run, duplicate, err
	}
	if len(runs) > 0 {
		run, err := h.server.Teams.CreateConversationAmendRun(teamRow, runs[len(runs)-1].ID, inputID, goal, attachments)
		return run, false, err
	}
	run, err := h.server.Teams.CreateConversationRun(teamRow, inputID, goal, attachments)
	return run, false, err
}

// handleTeamConversationSend 把 Lead 主控会话的普通发送直接转换为 autoPlan
// Run。调用点位于普通 direct-send 记账之前，因此同一条消息绝不会先 Prompt
// 再补 Run。teamMode=direct 或非 Lead 会话返回 false，继续普通发送。
func (h *handler) handleTeamConversationSend(threadID string, object *jsoncompat.Object) bool {
	if h.server.TeamStore == nil || h.server.Teams == nil {
		return false
	}
	if teamMode := stringField(object, "teamMode"); teamMode == "direct" {
		if stringField(object, "teamMaintenance") == "compact" {
			teamRow, resolveErr := h.teamConversation(threadID, stringField(object, "teamId"))
			if resolveErr != nil {
				h.fail(http.StatusConflict, errorBody(resolveErr.Error()))
				return true
			}
			if teamRow == nil {
				h.fail(http.StatusConflict, errorBody("找不到主控所属团队，请刷新后重试"))
				return true
			}
			if guardErr := h.leadContextGuard(teamRow, threadID); guardErr != nil {
				h.fail(http.StatusConflict, errorBody(guardErr.Error()))
				return true
			}
		}
		return false
	} else if teamMode != "" && teamMode != "team" {
		h.fail(http.StatusBadRequest, errorBody("团队消息模式无效"))
		return true
	}
	payload := readSubmissionPayload(object)
	teamRow, resolveErr := h.teamConversation(threadID, stringField(object, "teamId"))
	if resolveErr != nil {
		h.fail(http.StatusConflict, errorBody(resolveErr.Error()))
		return true
	}
	if teamRow == nil {
		return false
	}
	if len(payload.skills) > 0 {
		h.fail(http.StatusBadRequest, errorBody("团队聊天暂不支持 Skill，请使用普通会话或显式 Run"))
		return true
	}
	if payload.workMode != "" && payload.workMode != "default" {
		h.fail(http.StatusBadRequest, errorBody("团队聊天仅支持普通工作模式"))
		return true
	}
	if payload.mode == "steer" {
		h.fail(http.StatusBadRequest, errorBody("团队聊天请使用发送新消息或完成后发送"))
		return true
	}
	// mode 合法性沿用发送侧词汇（validateSubmissionInput 原地校验的等价物，
	// steer 已在上面单独拒绝）。
	switch payload.mode {
	case "send", "queue":
	default:
		h.fail(http.StatusBadRequest, errorBody("未知发送方式"))
		return true
	}
	// 持久输入队列分流（阶段 1，§3.2）：teamQueueVersion:2 的会话发送先落
	// 输入账本（202 queued），旧客户端继续走「立即给 runId」的同步路径。
	queueMode := stringField(object, "teamQueueVersion") == teamQueueVersionGate
	planningVersion := 0
	if stringField(object, "teamIssueRoutingVersion") == teamGoalPlanningVersionGate {
		planningVersion = 1
	}
	issueRouting := stringField(object, "teamIssueRoutingVersion") == teamIssueRoutingVersionGate || planningVersion == 1
	newIssue, issueErr := teamNewIssue(object)
	if issueErr != nil {
		h.failTeamInputError(issueErr)
		return true
	}
	if queueMode || issueRouting || newIssue {
		if h.server.TeamInputs == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用输入队列"))
			return true
		}
		input, duplicate, acceptErr := h.acceptTeamInputWithOptions(teamRow, threadID, payload.id, payload.text, payload.attachments, team.InputAcceptOptions{IssueRouting: issueRouting, PlanningVersion: planningVersion, ReferencedIssueID: stringField(object, "teamIssueId"), NewIssue: newIssue})
		if acceptErr != nil {
			h.failTeamInputError(acceptErr)
			return true
		}
		if queueMode {
			h.outputQueuedTeamInput(input, duplicate)
		} else {
			h.outputAcceptedTeamInput(input, duplicate)
		}
		return true
	}
	run, duplicate, createErr := h.createTeamInput(teamRow, threadID, payload.id, payload.text, payload.attachments)
	if createErr != nil {
		var inputErr *teamInputError
		if errors.As(createErr, &inputErr) {
			h.fail(inputErr.status, errorBody(inputErr.message))
		} else {
			h.failTeamError(createErr)
		}
		return true
	}
	h.outputTeamConversation(payload.id, run, duplicate)
	return true
}

func (h *handler) outputTeamConversation(inputID string, run *team.Run, duplicate bool) {
	result := jsoncompat.NewObject()
	result.Set("status", "accepted")
	result.Set("id", inputID)
	result.Set("teamId", run.TeamID)
	result.Set("runId", run.ID)
	if duplicate {
		result.Set("duplicate", true)
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleTeamInputsCreate 是 TeamInput 长期入口（§10 阶段二）：POST
// /api/teams/:teamId/inputs → 202 {inputId, runId, routeStatus}。inputId 是
// 消息幂等键；runId 是实际复用或创建的 Run。普通团队消息加入当前 DAG，
// routeStatus 保持 new_task。带 queueVersion:2 的请求改走持久输入队列（阶段
// 1，docs/team-demand-queue-plan.md §3.2）：先持久化再返回
// {inputId, queueStatus:"queued", runIds:[]}，不给 runId——新客户端用
// inputId 追踪路由，旧客户端的同步契约保持不变。
func (h *handler) handleTeamInputsCreate(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	payload := readSubmissionPayload(body)
	if len(payload.skills) > 0 {
		h.fail(http.StatusBadRequest, errorBody("团队输入暂不支持 Skill，请使用普通会话或显式 Run"))
		return
	}
	if payload.workMode != "" && payload.workMode != "default" {
		h.fail(http.StatusBadRequest, errorBody("团队输入仅支持普通工作模式"))
		return
	}
	if payload.mode != "send" {
		h.fail(http.StatusBadRequest, errorBody("团队输入请使用普通发送方式"))
		return
	}
	queueMode := stringField(body, "queueVersion") == teamQueueVersionGate
	intent := ""
	if raw, exists := body.Get("intent"); exists {
		var valid bool
		intent, valid = raw.(string)
		if !valid || intent != "" && intent != team.InputIntentTask {
			h.fail(http.StatusBadRequest, errorBody("输入 intent 仅支持 task 或留空"))
			return
		}
	}
	planningVersion := 0
	if stringField(body, "teamIssueRoutingVersion") == teamGoalPlanningVersionGate {
		planningVersion = 1
	}
	issueRouting := stringField(body, "teamIssueRoutingVersion") == teamIssueRoutingVersionGate || intent == team.InputIntentTask || planningVersion == 1
	newIssue, issueErr := teamNewIssue(body)
	if issueErr != nil {
		h.failTeamInputError(issueErr)
		return
	}
	if queueMode || issueRouting || newIssue {
		if h.server.TeamInputs == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用输入队列"))
			return
		}
		input, duplicate, acceptErr := h.acceptTeamInputWithOptions(teamRow, teamLeadSessionID(teamRow), payload.id, payload.text, payload.attachments, team.InputAcceptOptions{IssueRouting: issueRouting, Intent: intent, PlanningVersion: planningVersion, ReferencedIssueID: stringField(body, "teamIssueId"), NewIssue: newIssue})
		if acceptErr != nil {
			h.failTeamInputError(acceptErr)
			return
		}
		if queueMode {
			h.outputQueuedTeamInput(input, duplicate)
		} else {
			h.outputAcceptedTeamInput(input, duplicate)
		}
		return
	}
	goal := payload.text
	if strings.TrimSpace(goal) == "" {
		goal = stringField(body, "goal")
	}
	run, duplicate, createErr := h.createTeamInput(teamRow, teamLeadSessionID(teamRow), payload.id, goal, payload.attachments)
	if createErr != nil {
		var inputErr *teamInputError
		if errors.As(createErr, &inputErr) {
			h.fail(inputErr.status, errorBody(inputErr.message))
		} else {
			h.failTeamError(createErr)
		}
		return
	}
	result := jsoncompat.NewObject()
	result.Set("status", "accepted")
	result.Set("inputId", payload.id)
	result.Set("teamId", run.TeamID)
	result.Set("runId", run.ID)
	result.Set("routeStatus", TeamInputRouteNewTask)
	if duplicate {
		result.Set("duplicate", true)
	}
	h.output(http.StatusAccepted, result, contentTypeJSON, "")
}

// handleTeamInputGet 回查一条 TeamInput：持久队列输入（queueVersion:2 家族）
// 优先按账本投影（含排队状态与修订历史）；不在账本的输入回落旧契约——初始
// 消息指向其创建 Run，后续消息指向被追加 Lead 任务的原 Run；显式计划/其他
// 团队一律 404。
func (h *handler) handleTeamInputGet(teamID, inputID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	if h.server.TeamInputs != nil {
		if input := h.server.TeamInputs.Get(teamID, inputID); input != nil {
			h.output(http.StatusOK, h.teamInputProject(input), contentTypeJSON, "")
			return
		}
	}
	run, task := h.findTeamInput(teamID, inputID)
	if run == nil || task == nil {
		h.fail(http.StatusNotFound, errorBody("输入不存在，请刷新后重试"))
		return
	}
	result := jsoncompat.NewObject()
	result.Set("inputId", inputID)
	result.Set("teamId", run.TeamID)
	result.Set("runId", run.ID)
	result.Set("routeStatus", TeamInputRouteNewTask)
	result.Set("goal", task.Prompt)
	result.Set("runStatus", run.Status)
	result.Set("taskId", task.ID)
	result.Set("createdAt", run.CreatedAt.Format(time.RFC3339Nano))
	result.Set("updatedAt", run.UpdatedAt.Format(time.RFC3339Nano))
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleRunCreate 创建 Run（§10.2）：goal/mode/plan/verifyCommand 校验后交
// team.Service，计划合法性（循环依赖、超任务数、prompt 余量上限）由 planner
// 的中文报错直接透出为 400。请求 id（可选 UUID）是创建幂等键（评审遗留③，
// §15 可靠性 2：网络重试不产生重复 Run）：同 id 同内容重放返回已建 Run +
// duplicate:true，异内容 400——语义仿 handleTeamsCreate。
func (h *handler) handleRunCreate(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	requestID, _ := body.MustGet("id").(string)
	if requestID != "" {
		if _, parseErr := uuid.Parse(requestID); parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("创建请求标识无效"))
			return
		}
	}
	goal := strings.TrimSpace(stringField(body, "goal"))
	if goal == "" || len([]rune(goal)) > teamGoalMaxRunes {
		h.fail(http.StatusBadRequest, errorBody("请输入 1–10000 字的运行目标"))
		return
	}
	inputs, planErr := parsePlanInputs(body.MustGet("plan"))
	if planErr != nil {
		h.fail(http.StatusBadRequest, errorBody(planErr.Error()))
		return
	}
	mode := stringField(body, "mode")
	if mode == "" {
		// 未指定模式时按计划形状推断：多条任务即流水线，否则单任务。
		if len(inputs) > 1 {
			mode = team.ModePipeline
		} else {
			mode = team.ModeSingle
		}
	}
	collect := stringField(body, "collectPolicy")
	verifyCommand, verifyErr := parseVerifyCommand(body.MustGet("verifyCommand"))
	if verifyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(verifyErr.Error()))
		return
	}
	// 先经 planner 纯校验，把计划类错误稳定映射为 400（CreateRun 内部还会
	// 再解析一次；两次之间团队被并发改动的窗口由第二次的报错兜底）。
	plan, err := team.ParsePlan(teamRow, goal, mode, collect, inputs)
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	// 与 CreateRun 的首个主控任务归一化保持一致，网络重试才能比对同一计划。
	if len(inputs) == 0 && len(plan.Tasks) > 0 && plan.Tasks[0].MemberID == teamRow.LeadID {
		plan.Tasks[0].ExecutionContext = team.ExecutionContextLeadControl
		plan.PlanHash = team.PlanHash(plan.Mode, plan.CollectPolicy, plan.Goal, plan.Tasks)
	}
	// isolated_worktree 任务依赖注册表端口（§6.4 + §16 默认决策 6）：未装配
	// 时创建即降级报错（409），而不是让 Run 起跑后在首个派发上确定性失败。
	for i := range plan.Tasks {
		if plan.Tasks[i].WorkspaceMode == team.WorkspaceIsolatedWorktree {
			if h.server.Teams != nil && h.server.Teams.Workspaces == nil {
				h.fail(http.StatusConflict, errorBody(team.ErrWorkspacesUnavailable.Error()))
				return
			}
			break
		}
	}
	// 幂等重放：同 id 已存在 → 比对规范化内容（goal/planHash 覆盖计划本体，
	// verifyCommand 独立比对）；相等返回已建 Run + duplicate:true。
	if requestID != "" {
		if existing := h.server.TeamStore.Run(requestID); existing != nil {
			same := existing.TeamID == teamID && existing.Goal == goal &&
				existing.Mode == plan.Mode && existing.CollectPolicy == plan.CollectPolicy &&
				existing.PlanHash == plan.PlanHash &&
				sameStringSlices(existing.VerifyCommand, verifyCommand)
			if !same {
				h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同内容"))
				return
			}
			result := h.teamRunDetail(existing)
			result.Set("duplicate", true)
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
	}
	// autoPlan（§5.1/§10.2 阶段三：plan 为空才允许 Lead 产生 team-actions，
	// 显式 Plan 优先）：按请求形状推导——无 plan 键或空数组即 autoPlan=true
	//（single 模式空计划由 planner 合成 Lead 任务）；携带任何显式计划则
	// false，与 CreateRun 的互斥校验天然一致。
	autoPlan := len(inputs) == 0
	run, createErr := h.server.Teams.CreateManualRun(teamRow, requestID, goal, mode, collect, verifyCommand, inputs, autoPlan)
	if createErr != nil {
		// 计划类错误已在上方预检映射 400；这里的错误是账本/journal IO
		// （500）或版本哨兵（409），见 failTeamError（评审遗留①）。
		h.failTeamError(createErr)
		return
	}
	h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
}

func (h *handler) handleRunGet(teamID, runID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
}

// handleRunAction 分发 run 级动作与事件流端点（§10.2/§10.3）。阶段三补齐
// amend（修订 Run）/decision（成员提问回答）与 questions（问题快照）。
func (h *handler) handleRunAction(method, teamID, runID, action string) {
	if !teamIDPattern.MatchString(runID) {
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
		return
	}
	if method == http.MethodGet {
		switch action {
		case "changes":
			h.handleTeamRunChanges(teamID, runID)
		case "events":
			h.handleTeamRunEvents(teamID, runID)
		case "questions":
			h.handleRunQuestions(teamID, runID)
		case "stats":
			h.handleRunStats(teamID, runID)
		case "graph":
			h.handleRunGraph(teamID, runID)
		default:
			h.fail(http.StatusNotFound, errorBody("页面不存在"))
		}
		return
	}
	if method != http.MethodPost {
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
		return
	}
	if h.loadRun(teamID, runID) == nil {
		return
	}
	switch action {
	case "cancel":
		run, err := h.server.Teams.Cancel(runID)
		if err != nil {
			h.failTeamError(err)
			return
		}
		h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
	case "cancel-parked":
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		version, err := parseTeamVersion(value.(*jsoncompat.Object))
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		run, err := h.server.Teams.CancelParked(runID, version)
		if err != nil {
			h.failTeamError(err)
			return
		}
		h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
	case "resume":
		run, err := h.server.Teams.Resume(runID)
		if err != nil {
			h.failTeamError(err)
			return
		}
		h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
	case "pause":
		// 用户软停（§12 阶段四工作项 4）：非终态 200 RunDetail，终态/
		// 已 paused/waiting_input 409（failTeamError 映射哨兵）。续跑走
		// 同一 resume 端点（Service.Resume 的 paused 分支），无新路由。
		run, err := h.server.Teams.Pause(runID)
		if err != nil {
			h.failTeamError(err)
			return
		}
		h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
	case "refresh":
		// 运行中状态刷新（§12 阶段四工作项 2 的手动入口；周期 reconciler
		// 走同一 Service.RefreshRun）：只改任务事实绝不改 run 状态。
		h.handleRunRefresh(teamID, runID)
	case "recheck":
		run, err := h.server.Teams.RecheckRun(runID)
		if err != nil {
			h.failTeamError(err)
			return
		}
		h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
	case "goal-review":
		h.handleRunGoalReview(teamID, runID)
	case "actions":
		// Lead 动作的用户确认（自动派发关闭时逐条批准或拒绝）。
		h.handleRunActionDecision(teamID, runID)
	case "forward":
		// 成员间显式转发（§7 阶段二工作项 4）。
		h.handleRunForward(teamID, runID)
	case "amend":
		// 修订 Run（§10.2 amend 段/§6.4.1 多轮缓存，阶段三）。
		h.handleRunAmend(teamID, runID)
	case "decision":
		// 成员提问的回答（§5.4，阶段三）。
		h.handleRunDecision(teamID, runID)
	default:
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
	}
}

// ---- 阶段三增量端点（§5.4/§6.4.1/§10.2）----

// handleRunQuestions 输出 Run 快照的问题登记表（§5.4 pendingQuestions 的
// 只读视图）：{questions:[…]}，条目直出自 Run 全字段投影（questionId/taskId/
// version/kind/summary/options/status/openedAt），空表返回空数组。404 沿用
// loadRun（运行不存在/不属于该团队）。权威展示源是 RunDetail 的
// pendingQuestions，本端点是 API 完整性（§10.2 路由表）与轻量轮询面。
func (h *handler) handleRunQuestions(teamID, runID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	questions := &jsoncompat.Array{}
	if len(run.PendingQuestions) > 0 {
		raw, err := run.MarshalJSON()
		if err == nil {
			if value, unmarshalErr := jsoncompat.Unmarshal(raw); unmarshalErr == nil {
				if object, _ := value.(*jsoncompat.Object); object != nil {
					if rows, ok := object.MustGet("pendingQuestions").(*jsoncompat.Array); ok {
						questions = rows
					}
				}
			}
		}
	}
	result := jsoncompat.NewObject()
	result.Set("questions", questions)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleRunAmend 创建修订 Run（§10.2 amend 段、§6.4.1 多轮缓存，阶段三）：
// 校验完全复用 handleRunCreate 的件（goal/plan/verifyCommand 的 400 族与
// isolated 未装配降级 409）；幂等重放与内容比对由 Service.CreateAmendRun
// 裁决（增 parentRunID 一项：修订链的父 Run 属于请求身份），同 id 异内容
// 400、父 Run 不存在 404。成功返回新 Run 的 RunDetail + cacheImports
// （从新 Run 快照的 CachedFrom 任务合成：taskId/parentTaskId/inputHash/
// sessionId/turnId 引用，§6.5——结果正文已在 tasks[].result，不重复携带）；
// duplicate 重放附 duplicate:true。CreateAmendRun 本身不写父 Run（Service 硬边界，
// amend.go）；创建成功后若父 Run 停在 waiting_input 且没有在途任务，由修订 Run 接替
// 并收尾为 stopped（SupersedeParent），否则父 Run 永驻停靠、挡住删团队与定时。
// 终态、执行中、暂停的父 Run 不受影响。
func (h *handler) handleRunAmend(teamID, runID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	if h.loadRun(teamID, runID) == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	requestID, _ := body.MustGet("id").(string)
	if requestID != "" {
		if _, parseErr := uuid.Parse(requestID); parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("创建请求标识无效"))
			return
		}
		if requestID == runID {
			h.fail(http.StatusBadRequest, errorBody("修订 Run 不能复用父 Run 的标识"))
			return
		}
	}
	goal := strings.TrimSpace(stringField(body, "goal"))
	if goal == "" || len([]rune(goal)) > teamGoalMaxRunes {
		h.fail(http.StatusBadRequest, errorBody("请输入 1–10000 字的运行目标"))
		return
	}
	inputs, planErr := parsePlanInputs(body.MustGet("plan"))
	if planErr != nil {
		h.fail(http.StatusBadRequest, errorBody(planErr.Error()))
		return
	}
	mode := stringField(body, "mode")
	if mode == "" {
		if len(inputs) > 1 {
			mode = team.ModePipeline
		} else {
			mode = team.ModeSingle
		}
	}
	collect := stringField(body, "collectPolicy")
	verifyCommand, verifyErr := parseVerifyCommand(body.MustGet("verifyCommand"))
	if verifyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(verifyErr.Error()))
		return
	}
	// 先经 planner 纯校验，把计划类错误稳定映射为 400（CreateAmendRun 内部
	// 还会再解析一次；两次之间团队被并发改动的窗口由第二次的报错兜底）。
	plan, err := team.ParsePlan(teamRow, goal, mode, collect, inputs)
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	for i := range plan.Tasks {
		if plan.Tasks[i].WorkspaceMode == team.WorkspaceIsolatedWorktree {
			if h.server.Teams != nil && h.server.Teams.Workspaces == nil {
				h.fail(http.StatusConflict, errorBody(team.ErrWorkspacesUnavailable.Error()))
				return
			}
			break
		}
	}
	// autoPlan（§5.1/§10.2，与 handleRunCreate 同一推导规则）：无 plan 键或
	// 空数组即 autoPlan=true——single 模式修订合成 Lead 任务，Lead 回复照常
	// 解析 team-actions（「让 Lead 再规划一轮」的典型修订语义），与父 Run 及
	// 同形状 POST /runs 行为一致；携带任何显式计划则 false。
	autoPlan := len(inputs) == 0
	run, duplicate, amendErr := h.server.Teams.CreateAmendRun(teamRow, runID, requestID, goal, mode, collect, verifyCommand, inputs, autoPlan)
	if amendErr != nil {
		switch {
		case errors.Is(amendErr, team.ErrRunContentMismatch):
			h.fail(http.StatusBadRequest, errorBody(amendErr.Error()))
		case errors.Is(amendErr, team.ErrNotFound):
			h.failTeamError(amendErr)
		default:
			// 预检之后的防御兜底：计划/参数类错误已在上方映射 400，剩余是
			// 账本/journal IO（500）或版本哨兵（409），见 failTeamError。
			h.failTeamError(amendErr)
		}
		return
	}
	// 同 id 重放也补一次：创建落账后、接替前崩溃的窗口在此收口（幂等）。
	h.server.Teams.SupersedeParent(teamRow, runID, run.ID)
	result := h.teamRunDetail(run)
	result.Set("cacheImports", teamCacheImports(run))
	if duplicate {
		result.Set("duplicate", true)
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// teamCacheImports 从新 Run 快照合成 amend 响应的 cacheImports 摘要：
// CachedFrom 非空的任务即创建批次内导入的缓存命中（§6.4.1），携带溯源引用
// （父任务/输入哈希/来源会话与 turn）；结果正文与截断标记已由 RunDetail 的
// tasks[].result 直出，这里不重复放大 payload（§10.3 有界）。
func teamCacheImports(run *team.Run) *jsoncompat.Array {
	rows := &jsoncompat.Array{}
	if run == nil {
		return rows
	}
	for i := range run.Tasks {
		task := &run.Tasks[i]
		if task.CachedFrom == "" {
			continue
		}
		row := jsoncompat.NewObject()
		row.Set("taskId", task.ID)
		row.Set("parentTaskId", task.CachedFrom)
		row.Set("inputHash", task.InputHash)
		if task.ResultDetail != nil {
			row.Set("sessionId", task.ResultDetail.SessionID)
			row.Set("turnId", task.ResultDetail.TurnID)
			row.Set("resultChars", jsoncompat.Num(task.ResultDetail.ResultChars))
			row.Set("truncated", task.ResultDetail.Truncated)
		}
		rows.Items = append(rows.Items, row)
	}
	return rows
}

// handleRunDecision 回答成员的主动提问（§5.4 的 decision 入口，阶段三）。
// body：{decisionId（必填 UUID，§9 决策幂等）、questionId（必填）、version
// （必填整数=登记时 Run 快照版本）、response（必填对象：permission 类
// {optionId}/{cancel:true}、input 类 {action,content}——与 /api/sessions/:id/
// respond 是两套 API，载荷在此原样转交 Service.AnswerQuestion 投递成员会话）。
//
// 错误三分类（评审指令定死）：问题不存在 404；版本不匹配/已回答/已撤回/
// 会话侧过期 409；选项无效/回应格式不正确 400（请求未被消费，问题仍 open
// 可重答）。成功 200 {ok:true, duplicate?}（同 decisionID 重放不重复投递）。
func (h *handler) handleRunDecision(teamID, runID string) {
	if h.loadRun(teamID, runID) == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	decisionID := stringField(body, "decisionId")
	if decisionID == "" {
		h.fail(http.StatusBadRequest, errorBody("缺少决策标识"))
		return
	}
	if _, parseErr := uuid.Parse(decisionID); parseErr != nil {
		h.fail(http.StatusBadRequest, errorBody("决策标识无效：必须是 UUID"))
		return
	}
	questionID := stringField(body, "questionId")
	if questionID == "" {
		h.fail(http.StatusBadRequest, errorBody("缺少问题标识"))
		return
	}
	version, versionErr := parseTeamVersion(body)
	if versionErr != nil {
		h.fail(http.StatusBadRequest, errorBody(versionErr.Error()))
		return
	}
	response, isObject := body.MustGet("response").(*jsoncompat.Object)
	if !isObject {
		h.fail(http.StatusBadRequest, errorBody("回应必须是对象"))
		return
	}
	_, duplicate, answerErr := h.server.Teams.AnswerQuestion(runID, questionID, version, decisionID, response)
	if answerErr != nil {
		h.failDecisionError(answerErr)
		return
	}
	// 响应固定 {ok:true, duplicate?}（不回问题本体）：权威状态由客户端补读
	// RunDetail（web/team.js 的 decision 卡即按此契约走 scheduleRefetch），
	// 避免把快照嵌进决策响应造成第二事实源。
	result := jsoncompat.NewObject()
	result.Set("ok", true)
	if duplicate {
		result.Set("duplicate", true)
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// failDecisionError 映射 decision 的服务错误（三分类，failTeamError 口径的
// 哨兵判别 + 决策专用的语义分派）：ErrQuestionNotOpen（已回答/已撤回）、
// ErrVersionConflict 包装的版本过期与 ErrQuestionExpired（成员会话的问题卡
// 已消失，登记随之撤回）→ 409 透出 team 侧中文文案；ErrQuestionInvalidResponse
// （选项无效/回应格式不正确——请求未被消费、卡仍可答）→ 400；「同一决策标识
// 不能用于不同内容」等请求身份问题 → 400；成员会话不可达/投递失败（问题
// 保持 open，会话恢复后可重试）→ 409 透出文案；问题不存在（含来源任务或
// 成员缺失）→ 404；其余（账本 IO 等）走 failTeamError（500 只进日志）。
func (h *handler) failDecisionError(err error) {
	message := err.Error()
	switch {
	case errors.Is(err, team.ErrNotFound):
		h.fail(http.StatusNotFound, errorBody("问题不存在，请刷新"))
	case errors.Is(err, team.ErrQuestionNotOpen),
		errors.Is(err, team.ErrVersionConflict),
		errors.Is(err, team.ErrQuestionExpired):
		h.fail(http.StatusConflict, errorBody(message))
	case errors.Is(err, team.ErrQuestionInvalidResponse),
		errors.Is(err, team.ErrRunContentMismatch),
		strings.Contains(message, "决策标识无效"), strings.Contains(message, "回答内容不能为空"):
		h.fail(http.StatusBadRequest, errorBody(message))
	case strings.Contains(message, "回答未送达"), strings.Contains(message, "投递失败"):
		h.fail(http.StatusConflict, errorBody(message))
	default:
		h.failTeamError(err)
	}
}

// ---- 阶段四增量端点（§9/§11/§12 工作项 1/2/5/6）----

// handleTeamScheduleGet 输出 Team 的定时触发配置（§12 阶段四工作项 1）：
// 未配置 404（前端据此展示未配置态——契约键），已配置直出账本全字段投影
// （含 nextDue/lastRunAt/lastRunId 与 pendingTriggerId 簿记：触发协议进行中
// 的标记对客户端可观测）。团队不存在 404 沿用 loadTeam。
func (h *handler) handleTeamScheduleGet(teamID string) {
	if h.loadTeam(teamID) == nil {
		return
	}
	schedules := h.server.TeamSchedules
	if schedules == nil {
		h.fail(http.StatusConflict, errorBody("定时触发配置不可用，请启动新版网关"))
		return
	}
	schedule := schedules.Schedule(teamID)
	if schedule == nil {
		h.fail(http.StatusNotFound, errorBody("尚未配置定时运行"))
		return
	}
	h.output(http.StatusOK, teamScheduleProject(schedule), contentTypeJSON, "")
}

// handleTeamSchedulePut 全量写入 Team 的定时触发配置（PUT /schedule，前端
// 模板编辑与快捷启停共用）：校验复用 Run 创建的件（goal 1–10000 字、
// parsePlanInputs+ParsePlan 计划合法性、parseVerifyCommand、isolated 未装配
// 降级 409），触发规格二选一由 team.ValidateSchedule 裁决（间隔下限
// MinScheduleIntervalSecs=300 是生产硬护栏，无缩限钩子——集成测试用 fixture
// 预置 team-schedules.json 绕开）。写法是账本读改写：簿记字段
// （nextDue/lastRun*/pendingTriggerID/triggerFailures/version）原样保留，仅
// 覆盖模板字段；触发规格（间隔/cron）变更时清 NextDue 让调度器按新规格重锚
// （错过的到期点不补跑语义不变）。
//
// 幂等：requestId（可选 UUID，前端契约键名）照 Team 创建先例——同 id 同
// 内容重放返回已存配置 + duplicate:true（不推版本），异内容 400；登记在
// 内存 FIFO（teamSchedulePuts，封顶 512）。
func (h *handler) handleTeamSchedulePut(teamID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	schedules := h.server.TeamSchedules
	if schedules == nil {
		h.fail(http.StatusConflict, errorBody("定时触发配置不可用，请启动新版网关"))
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	requestID := stringField(body, "requestId")
	if requestID != "" {
		if _, parseErr := uuid.Parse(requestID); parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("保存请求标识无效"))
			return
		}
	}
	goal := strings.TrimSpace(stringField(body, "goal"))
	if goal == "" || len([]rune(goal)) > teamGoalMaxRunes {
		h.fail(http.StatusBadRequest, errorBody("请输入 1–10000 字的运行目标"))
		return
	}
	intervalSecs := 0
	if raw, exists := body.Get("intervalSecs"); exists && raw != nil {
		number, isNumber := raw.(json.Number)
		if !isNumber {
			h.fail(http.StatusBadRequest, errorBody("定时间隔必须是整数"))
			return
		}
		parsed, parseErr := number.Int64()
		if parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("定时间隔必须是整数"))
			return
		}
		intervalSecs = int(parsed)
	}
	cron := strings.TrimSpace(stringField(body, "cron"))
	if intervalSecs == 0 && cron == "" {
		h.fail(http.StatusBadRequest, errorBody("需指定间隔或 cron 之一"))
		return
	}
	if intervalSecs != 0 && cron != "" {
		h.fail(http.StatusBadRequest, errorBody("intervalSecs 与 cron 二选一"))
		return
	}
	enabled := true
	if raw, exists := body.Get("enabled"); exists && raw != nil {
		flag, isBool := raw.(bool)
		if !isBool {
			h.fail(http.StatusBadRequest, errorBody("启用状态必须是布尔值"))
			return
		}
		enabled = flag
	}
	inputs, planErr := parsePlanInputs(body.MustGet("plan"))
	if planErr != nil {
		h.fail(http.StatusBadRequest, errorBody(planErr.Error()))
		return
	}
	mode := stringField(body, "mode")
	collect := stringField(body, "collectPolicy")
	verifyCommand, verifyErr := parseVerifyCommand(body.MustGet("verifyCommand"))
	if verifyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(verifyErr.Error()))
		return
	}
	// 计划合法性先经 planner 纯校验（同 handleRunCreate：中文报错稳定映射
	// 400；mode 缺省按计划形状推断仅用于校验，存储保留请求原值——触发时的
	// 推断与 Service.CreateRun 同款）。
	validateMode := mode
	if validateMode == "" {
		if len(inputs) > 1 {
			validateMode = team.ModePipeline
		} else {
			validateMode = team.ModeSingle
		}
	}
	plan, err := team.ParsePlan(teamRow, goal, validateMode, collect, inputs)
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	for i := range plan.Tasks {
		if plan.Tasks[i].WorkspaceMode == team.WorkspaceIsolatedWorktree {
			if h.server.Teams != nil && h.server.Teams.Workspaces == nil {
				h.fail(http.StatusConflict, errorBody(team.ErrWorkspacesUnavailable.Error()))
				return
			}
			break
		}
	}
	// 账本读改写：模板字段覆盖、簿记保留；触发规格变更清 NextDue（调度器
	// 首个到期点归一为一个完整周期之后，schedule.go）。
	existing := schedules.Schedule(teamID)
	schedule := &team.TeamSchedule{TeamID: teamID, Enabled: enabled,
		IntervalSecs: intervalSecs, Cron: cron, Goal: goal,
		Mode: mode, CollectPolicy: collect, VerifyCommand: verifyCommand, Plan: inputs}
	if existing != nil {
		specChanged := existing.IntervalSecs != intervalSecs || existing.Cron != cron
		schedule.NextDue = existing.NextDue
		schedule.LastRunAt = existing.LastRunAt
		schedule.LastRunID = existing.LastRunID
		schedule.PendingTriggerID = existing.PendingTriggerID
		schedule.TriggerFailures = existing.TriggerFailures
		schedule.Version = existing.Version
		if specChanged {
			schedule.NextDue = time.Time{}
		}
	}
	if err := team.ValidateSchedule(schedule); err != nil {
		message := err.Error()
		if cron != "" {
			// cron 解析错误带实际表达式值（校验件：勘误可定位）。
			message = fmt.Sprintf("%s（cron：%q）", message, cron)
		}
		h.fail(http.StatusBadRequest, errorBody(message))
		return
	}
	fingerprint := teamScheduleFingerprint(schedule)
	// 幂等重放：同 requestId 同内容返回已存配置 + duplicate:true（配置可能
	// 已被后续 PUT 推进，返回当前账本态而非重放时刻的快照——与 Team 创建
	// 先例一致，权威态以账本为准）。
	if requestID != "" {
		if record, seen := h.server.lookupTeamSchedulePut(requestID); seen {
			if record.teamID != teamID || record.fingerprint != fingerprint {
				h.fail(http.StatusBadRequest, errorBody("同一保存请求不能用于不同内容"))
				return
			}
			if stored := schedules.Schedule(teamID); stored != nil {
				result := teamScheduleProject(stored)
				result.Set("duplicate", true)
				h.output(http.StatusOK, result, contentTypeJSON, "")
				return
			}
			// 极窗口：重放到达但账本条目已不在（fixture 手删等）——按全新
			// 写入收场，不做重复登记。
		}
	}
	if err := schedules.SaveSchedule(schedule); err != nil {
		h.failTeamStoreError(err)
		return
	}
	if requestID != "" {
		h.server.recordTeamSchedulePut(requestID, teamID, fingerprint)
	}
	h.output(http.StatusOK, teamScheduleProject(schedule), contentTypeJSON, "")
}

// teamScheduleProject 输出 TeamSchedule 的 API 投影（账本全字段，含簿记）。
func teamScheduleProject(schedule *team.TeamSchedule) *jsoncompat.Object {
	raw, err := schedule.MarshalJSON()
	if err != nil {
		return jsoncompat.NewObject()
	}
	value, _ := jsoncompat.Unmarshal(raw)
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		return jsoncompat.NewObject()
	}
	return object
}

// teamSchedulePutRecord 是 schedule PUT 的 requestId 幂等登记（内容指纹=模板
// 字段的规范化 JSON）。
type teamSchedulePutRecord struct {
	teamID      string
	fingerprint string
}

// teamScheduleFingerprint 以模板字段（不含簿记）构造内容指纹：同 requestId
// 重放比对用，簿记推进（nextDue/lastRun）不构成「不同内容」。
func teamScheduleFingerprint(schedule *team.TeamSchedule) string {
	config := struct {
		Enabled       bool                 `json:"enabled"`
		IntervalSecs  int                  `json:"intervalSecs"`
		Cron          string               `json:"cron"`
		Goal          string               `json:"goal"`
		Mode          string               `json:"mode"`
		CollectPolicy string               `json:"collectPolicy"`
		VerifyCommand []string             `json:"verifyCommand"`
		Plan          []team.PlanTaskInput `json:"plan"`
	}{schedule.Enabled, schedule.IntervalSecs, schedule.Cron, schedule.Goal,
		schedule.Mode, schedule.CollectPolicy, schedule.VerifyCommand, schedule.Plan}
	encoded, err := json.Marshal(config)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// teamSchedulePutsCap 是 requestId 登记的 FIFO 上限（防恶意/失控客户端无界
// 增长；正常使用是低频配置写）。
const teamSchedulePutsCap = 512

func (s *Server) lookupTeamSchedulePut(requestID string) (teamSchedulePutRecord, bool) {
	s.teamSchedulePutsMu.Lock()
	defer s.teamSchedulePutsMu.Unlock()
	record, seen := s.teamSchedulePuts[requestID]
	return record, seen
}

func (s *Server) recordTeamSchedulePut(requestID, teamID, fingerprint string) {
	s.teamSchedulePutsMu.Lock()
	defer s.teamSchedulePutsMu.Unlock()
	if s.teamSchedulePuts == nil {
		s.teamSchedulePuts = map[string]teamSchedulePutRecord{}
	}
	if _, exists := s.teamSchedulePuts[requestID]; exists {
		return
	}
	s.teamSchedulePuts[requestID] = teamSchedulePutRecord{teamID: teamID, fingerprint: fingerprint}
	s.teamSchedulePutsOrder = append(s.teamSchedulePutsOrder, requestID)
	for len(s.teamSchedulePutsOrder) > teamSchedulePutsCap {
		oldest := s.teamSchedulePutsOrder[0]
		s.teamSchedulePutsOrder = s.teamSchedulePutsOrder[1:]
		delete(s.teamSchedulePuts, oldest)
	}
}

// handleRunRefresh 手动触发运行中状态刷新（§12 阶段四工作项 2）：
// {run: RunDetail, reconciled: bool}——reconciled 表示本次调用实际落账了
// 对账事实（Run 版本前进：outcome_unknown 只读重探的单向纠正），纯收养
// （watcher 补位）与无事实可纠正都为 false。幂等：终态 Run 直接回当前
// 快照；铁律在 Service.RefreshRun——只改任务事实、绝不改 run 状态、绝不
// 重发（账本无条目不构成「从未发送」的证明）。
func (h *handler) handleRunRefresh(teamID, runID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	before := run.Version
	if err := h.server.Teams.RefreshRun(runID); err != nil {
		h.failTeamError(err)
		return
	}
	fresh := h.server.TeamStore.Run(runID)
	if fresh == nil {
		h.failTeamError(team.ErrNotFound)
		return
	}
	result := jsoncompat.NewObject()
	result.Set("run", h.teamRunDetail(fresh))
	result.Set("reconciled", fresh.Version != before)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleRunStats 输出 Run 的成本/耗时统计（§12 阶段四工作项 5）：
// team.ComputeRunStats 直出（coverage=none 明示旧 journal 无时间戳的历史
// Run「无数据」，绝不编数字；tokens 恒 null——token 按任务归因暂无数据
// 源）。统计必须走 journal.Replay 全量（内存投影每 Run 只留 500 条）；tasks
// 归一为空数组而非 null（无派发事实的 Run）。
func (h *handler) handleRunStats(teamID, runID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	journal := h.server.TeamJournal
	if journal == nil {
		h.fail(http.StatusConflict, errorBody("运行统计不可用，请启动新版网关"))
		return
	}
	events, err := journal.Replay()
	if err != nil {
		log.Printf("team run %s 统计 journal 重放失败: %v", runID, err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	policy := team.DefaultPolicy()
	teamRow := h.server.TeamStore.Team(run.TeamID)
	if teamRow != nil {
		policy = teamRow.Policy
	}
	stats := team.ComputeRunStats(events, run, policy, time.Now())
	stats.Collaboration = team.ComputeRunCollaboration(events, run, teamRow)
	raw, err := json.Marshal(stats)
	if err != nil {
		log.Printf("team run %s 统计序列化失败: %v", runID, err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	value, unmarshalErr := jsoncompat.Unmarshal(raw)
	object, _ := value.(*jsoncompat.Object)
	if unmarshalErr != nil || object == nil {
		log.Printf("team run %s 统计投影异常: %v", runID, unmarshalErr)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	if _, isRows := object.MustGet("tasks").(*jsoncompat.Array); !isRows {
		object.Set("tasks", &jsoncompat.Array{})
	}
	h.output(http.StatusOK, object, contentTypeJSON, "")
}

// handleRunGraph 输出 Run 的完整阶段图（§11.3/§12 阶段四工作项 6）：
// team.BuildRunGraph 纯函数直出（broadcast 组聚合单节点、autoPlan 派生链
// 按根任务聚合 runCount 累加、Kahn 分层），拉取式端点——不做推送，前端
// 在动作成功后自行补拉。成员 agentKind 取自 Team 成员表。
func (h *handler) handleRunGraph(teamID, runID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	graph := team.BuildRunGraph(run, h.server.TeamStore.Team(run.TeamID))
	raw, err := json.Marshal(graph)
	if err != nil {
		log.Printf("team run %s 阶段图序列化失败: %v", runID, err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	value, _ := jsoncompat.Unmarshal(raw)
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		object = jsoncompat.NewObject()
	}
	h.output(http.StatusOK, object, contentTypeJSON, "")
}

// ---- 阶段二增量端点（§6.3/§6.4/§7）----

// handleRunForward 处理成员间显式转发（§7 阶段二工作项 4）：把来源任务的
// 有界结果或来源会话的裁剪转录经 [Team context] 信封注入目标成员的会话
// 队列。HTTP 侧只做参数与状态预检（来源二选一、任务已 completed、目标成员
// 存在且启用），信封合成/幂等/记账入队都在 Service.ForwardToMember。
// →200 {submissionId, duplicate}。
// handleRunActionDecision 处理 POST /runs/:id/actions {actionKey, decision:
// approve|reject, reason?}：成功返回 RunDetail；动作已处理或 Run 已结束 409。
func (h *handler) handleRunActionDecision(teamID, runID string) {
	if run := h.loadRun(teamID, runID); run == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	decision := stringField(body, "decision")
	if decision != "approve" && decision != "reject" {
		h.fail(http.StatusBadRequest, errorBody("决定只能是批准或拒绝"))
		return
	}
	run, err := h.server.Teams.DecideAction(runID, stringField(body, "actionKey"), decision == "approve", stringField(body, "reason"))
	if err != nil {
		if errors.Is(err, team.ErrActionNotPending) {
			h.fail(http.StatusConflict, errorBody(err.Error()))
		} else {
			h.failTeamError(err)
		}
		return
	}
	h.output(http.StatusOK, h.teamRunDetail(run), contentTypeJSON, "")
}

func (h *handler) handleRunForward(teamID, runID string) {
	teamRow := h.loadTeam(teamID)
	if teamRow == nil {
		return
	}
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	requestID := stringField(body, "id")
	if requestID == "" {
		h.fail(http.StatusBadRequest, errorBody("缺少转发请求标识"))
		return
	}
	if _, parseErr := uuid.Parse(requestID); parseErr != nil {
		h.fail(http.StatusBadRequest, errorBody("转发请求标识无效"))
		return
	}
	sourceTaskID := stringField(body, "sourceTaskId")
	sourceSessionID := stringField(body, "sourceSessionId")
	if (sourceTaskID == "") == (sourceSessionID == "") {
		h.fail(http.StatusBadRequest, errorBody("转发来源必须且只能二选一：来源任务或来源会话"))
		return
	}
	scope := stringField(body, "scope")
	if sourceTaskID != "" && scope != "" {
		h.fail(http.StatusBadRequest, errorBody("任务来源不支持 scope"))
		return
	}
	if sourceTaskID != "" {
		task := findRunTask(run, sourceTaskID)
		if task == nil {
			h.fail(http.StatusBadRequest, errorBody("来源任务不存在："+sourceTaskID))
			return
		}
		if task.Status != team.TaskCompleted {
			h.fail(http.StatusBadRequest, errorBody("来源任务尚未完成："+sourceTaskID))
			return
		}
	} else {
		// 会话源转录需要 TranscriptSource 端口：未装配是网关配置问题（409），
		// 与任务源的参数错误（400）区分。
		if h.server.Teams != nil && h.server.Teams.Transcripts == nil {
			h.fail(http.StatusConflict, errorBody(team.ErrTranscriptUnavailable.Error()))
			return
		}
		if _, valid := migrationScope(scope); !valid {
			h.fail(http.StatusBadRequest, errorBody("未知的转录范围："+scope))
			return
		}
	}
	targetMemberID := stringField(body, "targetMemberId")
	memberIndex := teamMemberIndex(teamRow, targetMemberID)
	if memberIndex < 0 {
		h.fail(http.StatusBadRequest, errorBody("目标成员不存在："+targetMemberID))
		return
	}
	if !teamRow.Members[memberIndex].Enabled {
		h.fail(http.StatusBadRequest, errorBody("目标成员已停用："+targetMemberID))
		return
	}
	submissionID, duplicate, forwardErr := h.server.Teams.ForwardToMember(teamRow, run, team.ForwardRequest{
		RequestID:       requestID,
		SourceTaskID:    sourceTaskID,
		SourceSessionID: sourceSessionID,
		Scope:           scope,
		TargetMemberID:  targetMemberID,
		Note:            stringField(body, "note"),
	})
	if forwardErr != nil {
		switch {
		case errors.Is(forwardErr, team.ErrTranscriptUnavailable),
			errors.Is(forwardErr, team.ErrForwardRunFinished),
			errors.Is(forwardErr, team.ErrForwardRule):
			h.fail(http.StatusConflict, errorBody(forwardErr.Error()))
		case errors.Is(forwardErr, team.ErrNotFound):
			h.failTeamError(forwardErr)
		case strings.Contains(forwardErr.Error(), "记账失败"), strings.Contains(forwardErr.Error(), "入队失败"):
			// journal/账本 IO 故障：真实原因只进网关日志（failTeamError 的
			// 评审遗留①口径），不把磁盘故障报成 400。
			h.failTeamError(forwardErr)
		default:
			// 预检之后的防御兜底：Service 侧语义校验的中文报错直接 400。
			h.fail(http.StatusBadRequest, errorBody(forwardErr.Error()))
		}
		return
	}
	result := jsoncompat.NewObject()
	result.Set("submissionId", submissionID)
	result.Set("duplicate", duplicate)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleRunTaskDiff 返回 isolated 任务工作区相对基线的有界 diff（§6.4 规则
// 6：第一版只生成 diff 供审查，绝不自动合并）。Run/任务不存在 404；其余
// 错误（无基线、未装配注册表、工作区未注册/丢失、git 失败）都是可读可行动
// 的工作区状态问题，映射 409 透出原因（cleanup 端点同款口径）。
func (h *handler) handleRunTaskDiff(teamID, runID, taskID string) {
	run := h.loadRun(teamID, runID)
	if run == nil {
		return
	}
	if findRunTask(run, taskID) == nil {
		h.fail(http.StatusNotFound, errorBody("任务不存在，请刷新运行详情"))
		return
	}
	files, truncated, err := h.server.Teams.TaskDiff(runID, taskID)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			h.failTeamError(err)
			return
		}
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return
	}
	// workspaceId/baseRevision 首派后不可变，取自请求期快照即可。
	task := findRunTask(run, taskID)
	result := jsoncompat.NewObject()
	result.Set("runId", runID)
	result.Set("taskId", taskID)
	result.Set("workspaceId", task.WorkspaceID)
	result.Set("baseRevision", task.BaseRevision)
	result.Set("truncated", truncated)
	rows := &jsoncompat.Array{}
	for _, file := range files {
		row := jsoncompat.NewObject()
		row.Set("path", file.Path)
		row.Set("diff", file.DiffText)
		row.Set("added", jsoncompat.Num(file.Added))
		row.Set("removed", jsoncompat.Num(file.Removed))
		row.Set("truncated", file.Truncated)
		rows.Items = append(rows.Items, row)
	}
	result.Set("files", rows)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleRunTaskCleanup 删除 isolated 任务引用的 worktree（§6.4 红线：用户
// 显式触发，编排器绝不自动清理；git worktree remove 不带 --force，脏区
// 拒绝）。失败已由 Service 落 workspace_cleanup_failed 事件，此处 409 透出
// 原因；成功 {ok:true}（清理不触碰任务终态）。
func (h *handler) handleRunTaskCleanup(teamID, runID, taskID string) {
	if h.loadRun(teamID, runID) == nil {
		return
	}
	if err := h.server.Teams.CleanupWorkspace(runID, taskID); err != nil {
		if errors.Is(err, team.ErrNotFound) {
			h.failTeamError(err)
			return
		}
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return
	}
	result := jsoncompat.NewObject()
	result.Set("ok", true)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleTeamAIMD 导出 AIMD 桶状态快照（§6.3 阶段二工作项 6 的状态出口；
// 只读——调参走 Team policy，本端点不改桶）。AIMD 纯内存不落盘，网关重启
// 后是空表；无桶时 buckets 是空数组而非 null。
func (h *handler) handleTeamAIMD(teamID string) {
	if h.loadTeam(teamID) == nil {
		return
	}
	buckets := &jsoncompat.Array{}
	for _, state := range h.server.Teams.AIMDSnapshot() {
		row := jsoncompat.NewObject()
		row.Set("bucket", state.Bucket)
		row.Set("window", jsoncompat.Num(state.Window))
		row.Set("ceiling", jsoncompat.Num(state.Ceiling))
		row.Set("floor", jsoncompat.Num(state.Floor))
		row.Set("lastGood", jsoncompat.Num(state.LastGood))
		row.Set("inFlight", jsoncompat.Num(state.InFlight))
		row.Set("successStreak", jsoncompat.Num(state.SuccessStreak))
		if state.CooldownUntil != "" {
			row.Set("cooldownUntil", state.CooldownUntil)
		}
		buckets.Items = append(buckets.Items, row)
	}
	result := jsoncompat.NewObject()
	result.Set("teamId", teamID)
	result.Set("buckets", buckets)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// ---- 工作区注册表端点（§6.4 + §16 默认决策 6）----

// TeamWorkspaceRegistry 是 /api/teams/workspaces 注册/列表端点的读写面：
// 在 teams_workspace.go 的适配器之上加注册表级互斥（HTTP 处理器并发到达时
// 的读改写串行；适配器自身的 Resolve/Diff/Cleanup 是单次文件读，天然并发
// 安全）。同一实例由 main 直赋 Service.Workspaces——注册表只有一个事实
// 来源。
type TeamWorkspaceRegistry struct {
	teamWorkspaceAdapter
	mu sync.Mutex
}

// NewTeamWorkspaceRegistry 返回注册表端点实例；registryPath 与 Service 的
// Workspace 适配器共用（{dataDir}/team-workspaces.json，main 装配，构造后
// 直赋，必须在任何 ServeHTTP 之前完成）。
func NewTeamWorkspaceRegistry(registryPath string) *TeamWorkspaceRegistry {
	return &TeamWorkspaceRegistry{teamWorkspaceAdapter: teamWorkspaceAdapter{registryPath: registryPath}}
}

// handleTeamWorkspaceRegister 注册一个用户预备的 worktree（§16 默认决策 6：
// 第一版不自动创建，注册是引用的前提）。id 过成员 ID 正则（注册表键空间与
// 成员 ID 同形，planner 的 workspaceId 校验同款）；path 必须是绝对路径且
// 为 git linked worktree。同 id 同路径重放幂等（duplicate:true），异路径
// 400（creations 的同款语义）。
func (h *handler) handleTeamWorkspaceRegister() {
	if h.server.TeamWorkspaceRegistry == nil {
		h.fail(http.StatusConflict, errorBody(team.ErrWorkspacesUnavailable.Error()))
		return
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	id := strings.TrimSpace(stringField(body, "id"))
	if !team.ValidMemberID(id) {
		h.fail(http.StatusBadRequest, errorBody("工作区标识无效（字母/数字/下划线/连字符，1-64 字符）"))
		return
	}
	path := strings.TrimSpace(stringField(body, "path"))
	if path == "" {
		h.fail(http.StatusBadRequest, errorBody("请提供工作区路径"))
		return
	}
	if !filepath.IsAbs(path) {
		h.fail(http.StatusBadRequest, errorBody("工作区路径必须是绝对路径"))
		return
	}
	if err := validateTeamWorktree(path); err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	createdBy := ""
	if session := h.authenticatedSession(h.routeSessionKey()); session != nil {
		createdBy, _ = session.MustGet("ip").(string)
	}
	registry := h.server.TeamWorkspaceRegistry
	registry.mu.Lock()
	defer registry.mu.Unlock()
	entries, loadErr := loadTeamWorkspaceRegistry(registry.registryPath)
	if loadErr != nil {
		log.Printf("team 工作区注册表读取失败: %v", loadErr)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	if existing, exists := entries[id]; exists {
		if strings.TrimSpace(existing.Path) != path {
			h.fail(http.StatusBadRequest, errorBody("同一工作区标识不能用于不同路径"))
			return
		}
		result := teamWorkspaceProject(id, existing)
		result.Set("duplicate", true)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}
	entry := teamWorkspaceEntry{Path: path,
		CreatedAt: time.Now().Format(time.RFC3339), CreatedBy: createdBy}
	entries[id] = entry
	if err := saveTeamWorkspaceRegistry(registry.registryPath, entries); err != nil {
		log.Printf("team 工作区注册表写入失败: %v", err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	h.output(http.StatusOK, teamWorkspaceProject(id, entry), contentTypeJSON, "")
}

// handleTeamWorkspaceList 列出注册表里的全部 worktree（按 id 排序，输出
// 确定；注册表文件缺失视为空表——首次注册前）。
func (h *handler) handleTeamWorkspaceList() {
	if h.server.TeamWorkspaceRegistry == nil {
		h.fail(http.StatusConflict, errorBody(team.ErrWorkspacesUnavailable.Error()))
		return
	}
	registry := h.server.TeamWorkspaceRegistry
	registry.mu.Lock()
	defer registry.mu.Unlock()
	entries, err := loadTeamWorkspaceRegistry(registry.registryPath)
	if err != nil {
		log.Printf("team 工作区注册表读取失败: %v", err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
		return
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rows := &jsoncompat.Array{}
	for _, id := range ids {
		rows.Items = append(rows.Items, teamWorkspaceProject(id, entries[id]))
	}
	result := jsoncompat.NewObject()
	result.Set("workspaces", rows)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// teamWorkspaceProject 组装注册表条目的 API 投影。
func teamWorkspaceProject(id string, entry teamWorkspaceEntry) *jsoncompat.Object {
	row := jsoncompat.NewObject()
	row.Set("id", id)
	row.Set("path", entry.Path)
	if entry.CreatedAt != "" {
		row.Set("createdAt", entry.CreatedAt)
	}
	if entry.CreatedBy != "" {
		row.Set("createdBy", entry.CreatedBy)
	}
	return row
}

// validateTeamWorktree 探测 path 是否用户预备的 git linked worktree：
// .git 必须是指向主仓库的 gitdir 文件（目录=主检出——并行 isolated 任务
// 会直接踩用户的主检出，不能注册），且 HEAD 可解析（isolated 任务的基线
// 来自 HEAD，空仓库无基线）。git 探测走固定 argv（gitWorkspaceOutput），
// 绝不过 shell。
func validateTeamWorktree(path string) error {
	dotGit := filepath.Join(path, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return errors.New("路径不是 git 仓库（找不到 .git）：" + path)
	}
	if info.IsDir() {
		return errors.New("只接受 git worktree（git worktree add 预备的独立工作区），主检出不能注册：" + path)
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil || !strings.HasPrefix(string(raw), "gitdir: ") {
		return errors.New("路径不是有效的 git worktree（.git 文件损坏）：" + path)
	}
	if _, err := gitWorkspaceOutput(path, "rev-parse", "HEAD"); err != nil {
		return fmt.Errorf("工作区没有可用的提交历史（空仓库无基线）：%v", err)
	}
	return nil
}

// findRunTask 在 Run 快照里按 ID 找任务（只读指针，供转发/diff 预检与
// workspaceId/baseRevision 读取）。
func findRunTask(run *team.Run, taskID string) *team.Task {
	if run == nil {
		return nil
	}
	for i := range run.Tasks {
		if run.Tasks[i].ID == taskID {
			return &run.Tasks[i]
		}
	}
	return nil
}

// ---- 事件流（§10.3）----

// handleTeamRunChanges 是 changes 长轮询读（sessions.go sessionRouteChanges
// 的同款契约：web/transport.js 每 200ms 打点、恒带 start:” 与首次空 epoch）
// ——只认 after/epoch，其余未知参数一律忽略。游标已最新且 epoch 匹配时把
// 请求挂到 feed 有变更或等待上限（Notify 通道，投影 Add 时投递），不再
// 立即返回空页——否则轮询传输模式下每个打开的 Run 页都是稳定 5 QPS。
func (h *handler) handleTeamRunChanges(teamID, runID string) {
	if h.loadRun(teamID, runID) == nil {
		return
	}
	feed := h.server.TeamFeeds.Feed(runID)
	if feed == nil {
		h.fail(http.StatusNotFound, errorBody("运行不存在，请刷新列表"))
		return
	}
	query := h.request.URL.Query()
	after := uint64(0)
	if raw := query.Get("after"); raw != "" && raw != "-1" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody("事件游标无效，请刷新后重试"))
			return
		}
		after = parsed
	}
	epoch := query.Get("epoch")
	if after != feed.Sequence() || epoch != feed.Epoch() {
		// 已有增量（或 epoch 失配会走 reset 页）：立即返回。
		h.output(http.StatusOK, feed.Changes(after, epoch), contentTypeJSON, "")
		return
	}
	wait := h.server.TeamChangesWait
	if wait <= 0 {
		wait = 12 * time.Second
	}
	// 挂到「有新事件或等待上限」。Notify 通道容量 1 且不排干旧信号（创建期
	// 事件留下的残留会让首个 select 立即伪唤醒），醒来后必须复核游标确实
	// 前进，否则继续等——SSE 循环（teamStreamRunEvents）同款防伪唤醒。
	deadline := time.Now().Add(wait)
	for {
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-feed.Notify():
		case <-timer.C:
			h.output(http.StatusOK, feed.Changes(after, epoch), contentTypeJSON, "")
			return
		case <-h.request.Context().Done():
			timer.Stop()
			return // 客户端已断开：不再写响应。
		}
		timer.Stop()
		if after != feed.Sequence() || epoch != feed.Epoch() {
			h.output(http.StatusOK, feed.Changes(after, epoch), contentTypeJSON, "")
			return
		}
	}
}

// handleTeamRunEvents 是 events SSE 端点（transport SSE 模式打
// url('events')?incremental=1&since=ep.seq）；帧约定照 sessions.go 的
// streamIncremental：先 ready 帧、变化发 changes/reset 帧、帧 id=epoch.sequence、
// 12s 无变化心跳、每轮等待前后各查一次登录态、登出发 logout 帧。
func (h *handler) handleTeamRunEvents(teamID, runID string) {
	if h.loadRun(teamID, runID) == nil {
		return
	}
	feed := h.server.TeamFeeds.Feed(runID)
	if feed == nil {
		h.fail(http.StatusNotFound, errorBody("运行不存在，请刷新列表"))
		return
	}
	if h.request.URL.Query().Get("incremental") != "1" {
		// 非 incremental 读取保守兜底：返回一页当前增量而非 404。
		h.output(http.StatusOK, feed.Changes(0, ""), contentTypeJSON, "")
		return
	}
	h.teamStreamRunEvents(feed)
}

func (h *handler) teamStreamRunEvents(feed *team.EventFeed) {
	epoch, sequence := "", uint64(0)
	since := h.request.Header.Get("Last-Event-ID")
	if since == "" {
		since = h.request.URL.Query().Get("since")
	}
	if head, tail, found := strings.Cut(since, "."); found && head != "" && isDigits(tail) {
		epoch = head
		sequence, _ = strconv.ParseUint(tail, 10, 64)
	}
	header := h.writer.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Content-Security-Policy", h.contentSecurityPolicy())
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("X-Accel-Buffering", "no")
	header.Set("Connection", "close")
	h.writer.WriteHeader(http.StatusOK)
	h.closeConnection = true
	welcome := jsoncompat.NewObject()
	welcome.Set("epoch", feed.Epoch())
	welcome.Set("sequence", jsoncompat.Num(int(feed.Sequence())))
	if err := h.sseFrame("ready", welcome, ""); err != nil {
		return
	}
	// 变更判定基准是「已下发给该客户端的游标」（since/上一帧 id），不是订阅
	// 时刻的服务端头部：重连携带落后 since 时，头部与 since 之间的积压必须
	// 立即冲给客户端（对照 sessions.go streamIncremental 按客户端游标比较），
	// 否则断线期间落定的事件（含已终态 Run 的最后一批——此后再无新事件）
	// 永远发不出，Run 页滞留旧状态、断线 chip 也不自清；transport 的前台
	// wake 重订阅仍带同一 stale since，无法自愈。
	lastDelivered := epoch + "." + strconv.FormatUint(sequence, 10)
	for {
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.sseFrame("logout", &jsoncompat.Object{}, "")
			return
		}
		if feed.Cursor() != lastDelivered {
			// 客户端游标落后于服务端头部（重连积压或等待期新事件）：发增量。
			// 首次无 since 的订阅 epoch 为空 → Changes 降级 reset 整页，客户端
			// 立即拿到当前状态（与 sessions 流的新连接行为一致）。
			payload := feed.Changes(sequence, epoch)
			event := "changes"
			if _, reset := payload.Get("reset"); reset {
				event = "reset"
			}
			epochValue, _ := payload.MustGet("epoch").(string)
			sequenceNumber, _ := payload.MustGet("sequence").(json.Number)
			parsed, _ := strconv.ParseUint(sequenceNumber.String(), 10, 64)
			epoch, sequence = epochValue, parsed
			lastDelivered = epochValue + "." + sequenceNumber.String()
			if err := h.sseFrame(event, payload, lastDelivered); err != nil {
				return
			}
			continue
		}
		timer := time.NewTimer(12 * time.Second)
		select {
		case <-feed.Notify():
		case <-timer.C:
		case <-h.request.Context().Done():
			timer.Stop()
			return
		case <-h.server.Closed():
			timer.Stop()
			return
		}
		timer.Stop()
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.sseFrame("logout", &jsoncompat.Object{}, "")
			return
		}
		// 等待期间头部未前进（Notify 的残留信号/伪唤醒）→ 心跳；否则回到
		// 循环顶部按客户端游标发增量。
		if feed.Cursor() == lastDelivered {
			if err := h.ssePing(); err != nil {
				return
			}
		}
	}
}

// ---- 事件投影装配（§10.3）----

// TeamFeedRegistry 为每个 Run 维护 EventFeed：Service.OnEvent 在 journal 落账
// 后同步调用 Ingest 把事实并入 feed；meta 注入 Run 状态摘要（status/
// stopReason/workspace/taskCounts，web/team.js 的 meta 消费面）。
type TeamFeedRegistry struct {
	mu      sync.Mutex
	journal *team.Journal
	store   team.TeamStore
	feeds   map[string]*team.EventFeed
}

// NewTeamFeedRegistry 创建空投影注册表；journal 仅用于启动期 prime。
func NewTeamFeedRegistry(journal *team.Journal, store team.TeamStore) *TeamFeedRegistry {
	return &TeamFeedRegistry{journal: journal, store: store, feeds: map[string]*team.EventFeed{}}
}

// PrimeFromJournal 在网关启动（RecoverAll 之前）重放 journal，为出现过事件的
// Run 预建 feed（环形缓冲保留各 Run 最近 500 条）。此后恢复期产生的事件经
// Ingest 继续并入。
func (r *TeamFeedRegistry) PrimeFromJournal() error {
	events, err := r.journal.Replay()
	if err != nil {
		return err
	}
	byRun := map[string][]*team.Event{}
	for _, event := range events {
		byRun[event.RunID] = append(byRun[event.RunID], teamEventForFeed(event))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for runID, seed := range byRun {
		feed := team.NewEventFeed(runID, seed)
		feed.SetMeta(teamRunMeta(r.store.Run(runID)))
		r.feeds[runID] = feed
	}
	return nil
}

// Feed 返回（或惰性创建）runID 的事件投影并刷新 meta；run 不存在返回 nil。
// 读路径绝不因一次 changes 请求重放整个 journal——启动 prime 已覆盖历史。
func (r *TeamFeedRegistry) Feed(runID string) *team.EventFeed {
	r.mu.Lock()
	defer r.mu.Unlock()
	feed := r.feeds[runID]
	if feed == nil {
		if r.store.Run(runID) == nil {
			return nil
		}
		feed = team.NewEventFeed(runID, nil)
		r.feeds[runID] = feed
	}
	feed.SetMeta(teamRunMeta(r.store.Run(runID)))
	return feed
}

// Peek 只读返回已存在的事件投影，不创建、不刷 meta：Run 列表的闭环投影
// （teamRunSummary）只需要事件缓冲派生最近回音，不应为每次列表读取批量
// 惰性建 feed（Feed 会为每个历史 Run 建对象并重算 meta）。
func (r *TeamFeedRegistry) Peek(runID string) *team.EventFeed {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.feeds[runID]
}

// Ingest 是 Service.OnEvent 的装配点：首条事件（run_created）即建 feed，
// 之后按 journal 序号单调并入（EventFeed.Add 自行拒绝乱序/重复）。
func (r *TeamFeedRegistry) Ingest(event *team.Event) {
	if event == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	feed := r.feeds[event.RunID]
	if feed == nil {
		feed = team.NewEventFeed(event.RunID, nil)
		r.feeds[event.RunID] = feed
	}
	if feed.Add(teamEventForFeed(event)) {
		feed.SetMeta(teamRunMeta(r.store.Run(event.RunID)))
	}
}

// ---- 投影 ----

// teamProject 输出 Team 的 API 投影：账本全字段 + 每成员的 available 标记
// （§4.1：引用失效保留记录并标记，不静默改派）。
func (h *handler) teamProject(teamRow *team.Team) *jsoncompat.Object {
	raw, err := teamRow.MarshalJSON()
	if err != nil {
		return jsoncompat.NewObject()
	}
	value, _ := jsoncompat.Unmarshal(raw)
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		return jsoncompat.NewObject()
	}
	if cwd := h.teamProjectCwd(teamRow); cwd != "" {
		object.Set("projectCwd", cwd)
	}
	if members, ok := object.MustGet("members").(*jsoncompat.Array); ok {
		for _, item := range members.Items {
			member, ok := item.(*jsoncompat.Object)
			if !ok {
				continue
			}
			member.Set("available", h.server.teamAgentAvailable(objectString(member.MustGet("agentKind"))))
		}
	}
	// leadSessionAliases：主控会话的别名（懒物化 Agent 物化后的后端 id）。前端
	// 用它识别团队聊天——主列表里这一行用的是后端 id，不等于 leadSessionId。
	if lead := teamLeadMember(teamRow); lead != nil && teamRow.LeadSessionID != "" {
		if manager := h.server.acpAgentSet()[lead.AgentKind]; manager != nil {
			aliases := &jsoncompat.Array{}
			for _, alias := range manager.Aliases(teamRow.LeadSessionID) {
				if alias != "" && alias != teamRow.LeadSessionID {
					aliases.Items = append(aliases.Items, alias)
				}
			}
			if len(aliases.Items) > 0 {
				object.Set("leadSessionAliases", aliases)
			}
		}
	}
	return object
}

// teamDeliveryEvidence 组装交付证据投影（§8 阶段三）：「Agent 已完成、
// Review 已通过、验证已通过」分别落位，不能用 Agent 的完成替代审查或验证。
// 目标确认只记录判定，成果仍直接落在工作区。全部由 Run 快照
// 派生（零 I/O）：
//   - agent：任务完成度（completed/total）；
//   - resultSummary：逐任务结果头的有界摘要（超限置 truncated）；
//   - review：review=true（含旧任务缺省）的评审任务最后一个显式裁决：只有
//     completed 且回复末行带裁决标记才是 passed/failed，其余（未完成、执行
//     失败、未给裁决）都是 unknown——执行失败不等于审查不通过；无评审任务
//     不带键；
//   - verify：闸门配置与结果（configured/exitCode/passed/failed/pending）；
//   - pendingQuestions：仍 open 的问题数；
//   - workspaces：isolated 任务的 worktree 引用（workspaceId/baseRevision）。
func teamDeliveryEvidence(teamRow *team.Team, run *team.Run) *jsoncompat.Object {
	evidence := jsoncompat.NewObject()
	evidence.Set("runId", run.ID)
	completed := 0
	truncated := false
	var reviewTask *team.Task
	taskIDs := &jsoncompat.Array{}
	workspaces := &jsoncompat.Array{}
	for i := range run.Tasks {
		task := &run.Tasks[i]
		taskIDs.Items = append(taskIDs.Items, task.ID)
		if task.Status == team.TaskCompleted {
			completed++
		}
		if team.IsReviewTask(teamRow, task) {
			reviewTask = task // Ordinal 递增遍历，留最后一个评审任务
		}
		if task.WorkspaceMode == team.WorkspaceIsolatedWorktree && task.WorkspaceID != "" {
			entry := jsoncompat.NewObject()
			entry.Set("workspaceId", task.WorkspaceID)
			entry.Set("taskId", task.ID)
			if task.BaseRevision != "" {
				entry.Set("baseRevision", task.BaseRevision)
			}
			workspaces.Items = append(workspaces.Items, entry)
		}
	}
	evidence.Set("taskIds", taskIDs)
	agent := jsoncompat.NewObject()
	agent.Set("completed", jsoncompat.Num(completed))
	agent.Set("total", jsoncompat.Num(len(run.Tasks)))
	evidence.Set("agent", agent)
	summary := jsoncompat.NewObject()
	if final := team.FinalGoalResult(run); final != nil {
		text := strings.Join(strings.Fields(team.MarkdownPlainText(final.Text)), " ")
		truncated = final.Truncated
		if len([]rune(text)) > 1200 {
			text = string([]rune(text)[:1200])
			truncated = true
		}
		summary.Set("text", text)
		summary.Set("taskId", final.TaskID)
	}
	summary.Set("truncated", truncated)
	evidence.Set("resultSummary", summary)
	if reviewTask != nil {
		review := jsoncompat.NewObject()
		review.Set("taskId", reviewTask.ID)
		review.Set("taskStatus", reviewTask.Status)
		verdict := team.ReviewVerdictUnknown
		if reviewTask.Status == team.TaskCompleted && reviewTask.ResultDetail != nil && reviewTask.ResultDetail.ReviewVerdict != "" {
			verdict = reviewTask.ResultDetail.ReviewVerdict
		}
		review.Set("verdict", verdict)
		// 版本绑定与过期（阶段 5，§6）：审查结论绑定派发时的工作区版本；
		// 之后的再次写入使旧裁决 stale——不能把旧 passed 当新版本的证据。
		if reviewTask.ReviewVerdictStale {
			review.Set("stale", true)
		}
		if len(reviewTask.ReviewOf) > 0 {
			reviewOf := &jsoncompat.Array{}
			reviewOf.Items = append(reviewOf.Items, toAnySlice(reviewTask.ReviewOf)...)
			review.Set("reviewOf", reviewOf)
		}
		if independence := team.ReviewIndependence(run, teamRow, reviewTask); independence != nil {
			review.Set("reviewIndependence", *independence)
		}
		if level := team.ReviewIndependenceLevel(run, teamRow, reviewTask); level != "" {
			review.Set("reviewIndependenceLevel", level)
		}
		if reviewTask.HeadRevision != "" {
			review.Set("headRevision", reviewTask.HeadRevision)
		}
		if reviewTask.DiffHash != "" {
			review.Set("diffHash", reviewTask.DiffHash)
		}
		evidence.Set("review", review)
	}
	verify := jsoncompat.NewObject()
	verify.Set("configured", len(run.VerifyCommand) > 0)
	if run.Verify != nil {
		// 验证版本绑定（阶段 5）：结论只对同一工作区版本有效。
		if run.Verify.HeadRevision != "" {
			verify.Set("headRevision", run.Verify.HeadRevision)
		}
		if run.Verify.DiffHash != "" {
			verify.Set("diffHash", run.Verify.DiffHash)
		}
		verify.Set("exitCode", jsoncompat.Num(run.Verify.ExitCode))
		verify.Set("status", run.Verify.ExitStatus())
	} else if len(run.VerifyCommand) > 0 {
		verify.Set("status", "pending")
	}
	evidence.Set("verify", verify)
	open := 0
	for i := range run.PendingQuestions {
		if run.PendingQuestions[i].Status == team.QuestionStatusOpen {
			open++
		}
	}
	evidence.Set("pendingQuestions", jsoncompat.Num(open))
	if len(workspaces.Items) > 0 {
		evidence.Set("workspaces", workspaces)
	}
	return evidence
}

// teamRunDetail 组装 RunDetail 投影：Run 全字段 + workspace.writeLockHeldBy
// （§12 工作项 5）+ 每任务 result:{sessionId,turnId,result,resultChars,
// truncated}|null（§6.5，由 TaskResult 组装；无结果为 null）+ delivery
// 交付证据块（§8 阶段三，按 Run 所属团队解析评审维度）。
// runSessionsProjection 是运行详情的会话用量。全部计数直接取 team 包的
// RunSessionUsage：inFlight 与派发准入同口径（dispatching/running + 派发窗口，
// 不含 Lead 控制回合），leadInFlight 单列主控，teamInFlight/gatewayLive 分别
// 为团队与网关的总在途；HTTP 侧不自行重算，避免名额口径漂移。
func (h *handler) runSessionsProjection(run *team.Run, teamRow *team.Team) *jsoncompat.Object {
	usage := team.RunSessions(run, teamRow)
	if h.server.Teams != nil {
		usage = h.server.Teams.RunSessionUsage(run, teamRow)
	}
	sessions := jsoncompat.NewObject()
	sessions.Set("opened", jsoncompat.Num(usage.Opened))
	sessions.Set("inFlight", jsoncompat.Num(usage.InFlight))
	sessions.Set("limit", jsoncompat.Num(usage.Limit))
	sessions.Set("leadInFlight", jsoncompat.Num(usage.LeadInFlight))
	sessions.Set("teamInFlight", jsoncompat.Num(usage.TeamInFlight))
	sessions.Set("gatewayLive", jsoncompat.Num(usage.GatewayLive))
	sessions.Set("gatewayLimit", jsoncompat.Num(usage.GatewayLimit))
	return sessions
}

func (h *handler) teamRunDetail(run *team.Run) *jsoncompat.Object {
	raw, err := run.MarshalJSON()
	if err != nil {
		return jsoncompat.NewObject()
	}
	value, _ := jsoncompat.Unmarshal(raw)
	detail, _ := value.(*jsoncompat.Object)
	if detail == nil {
		return jsoncompat.NewObject()
	}
	teamRow := h.server.TeamStore.Team(run.TeamID)
	if collaboration := team.BuildRunCollaboration(run, teamRow); collaboration != nil {
		if encoded, marshalErr := json.Marshal(collaboration); marshalErr == nil {
			if projected, unmarshalErr := jsoncompat.Unmarshal(encoded); unmarshalErr == nil {
				detail.Set("collaboration", projected)
			}
		}
	}
	if run.Swarm != nil {
		detail.Set("swarm", h.swarmProject(run))
	}
	detail.Set("sessions", h.runSessionsProjection(run, teamRow))
	if tasks, ok := detail.MustGet("tasks").(*jsoncompat.Array); ok {
		var sourceSessions map[string]string
		tasksByID := make(map[string]*team.Task, len(run.Tasks))
		for i := range run.Tasks {
			task := &run.Tasks[i]
			tasksByID[task.ID] = task
			if task.Status == team.TaskOutcomeUnknown && task.DispatchSessionID == "" && h.server.Teams != nil && sourceSessions == nil {
				sourceSessions, _ = h.server.Teams.DispatchSessions(run)
			}
		}
		for _, item := range tasks.Items {
			task, isObject := item.(*jsoncompat.Object)
			if !isObject {
				continue
			}
			taskID := stringField(task, "id")
			if model := tasksByID[taskID]; model != nil {
				if run.Planning != nil && model.WorkflowID != "" {
					for _, workflow := range run.Planning.Workflows {
						if workflow.ID == model.WorkflowID {
							task.Set("workflowTitle", workflow.Title)
						}
					}
				}
				if independence := team.ReviewIndependence(run, teamRow, model); independence != nil {
					task.Set("reviewIndependence", *independence)
				}
				if level := team.ReviewIndependenceLevel(run, teamRow, model); level != "" {
					task.Set("reviewIndependenceLevel", level)
				}
			}
			if source := sourceSessions[taskID]; source != "" {
				task.Set("dispatchSessionId", source)
			}
			if rawDetail, hasDetail := task.Get("resultDetail"); hasDetail {
				if detailObject, isObject := rawDetail.(*jsoncompat.Object); isObject {
					result := jsoncompat.NewObject()
					for _, key := range []string{"sessionId", "turnId", "result", "resultChars", "truncated"} {
						if value, exists := detailObject.Get(key); exists {
							result.Set(key, value)
						}
					}
					task.Set("result", result)
				}
			} else if text, isString := task.MustGet("result").(string); !isString || text == "" {
				// 无结果引用也无结果文本：显式 null（前端按 null 渲染空卡）。
				task.Set("result", nil)
			}
			task.Delete("resultDetail")
			// 派发全文（遗留④）只落账本不进 API 投影：prompt 已在任务卡里，
			// sentText 是它的加上下文版本，外发只会放大 payload（§10.3）。
			task.Delete("sentText")
		}
	}
	workspace := jsoncompat.NewObject()
	workspace.Set("writeLockHeldBy", teamWriteLockHolder(run))
	detail.Set("workspace", workspace)
	detail.Set("delivery", teamDeliveryEvidence(teamRow, run))
	detail.Delete("goals") // 内部操作指纹只落账本，不进入展示 API。
	// 闭环回音投影（与 Run 列表同一派生函数，聊天与 Dashboard 消费同一份
	// 事实）：谁负责 / 最近回音 / 下一步。
	if owner := teamRunCurrentOwner(teamRow, run); owner != nil {
		detail.Set("currentOwner", owner)
	}
	detail.Set("lastUpdate", teamRunLastUpdate(teamRow, run, h.server.TeamFeeds.Peek(run.ID)))
	detail.Set("nextAction", h.withDispatchBlock(teamRunNextAction(teamRow, run), run))
	recheckable := &jsoncompat.Array{}
	for _, id := range team.RecheckableTaskIDs(run) {
		recheckable.Items = append(recheckable.Items, id)
	}
	detail.Set("recheckableTaskIds", recheckable)
	// 未决问题达上限时成员会话里还有未进团队界面的请求（taskID → 数量）。
	if h.server.Teams != nil {
		if capped := h.server.Teams.CappedQuestions(run.ID); len(capped) > 0 {
			counts := jsoncompat.NewObject()
			for taskID, count := range capped {
				counts.Set(taskID, count)
			}
			detail.Set("cappedQuestions", counts)
		}
	}
	// 执行线程投影（阶段一执行线程契约）：threads 随 Run 快照直出，状态按
	// Run 终态派生（线程随 Run 创建与关闭，关闭态不落盘——重建与运行期
	// 天然一致）；任务的 executionThreadId 已随 Task 投影携带。
	if threads, ok := detail.MustGet("threads").(*jsoncompat.Array); ok {
		status := "active"
		if team.RunTerminal(run.Status) {
			status = "closed"
		}
		for _, item := range threads.Items {
			if thread, isObject := item.(*jsoncompat.Object); isObject {
				thread.Set("status", status)
			}
		}
	}
	h.decorateRunGoals(run, detail, true)
	return detail
}

// teamMemberLabel 返回成员的展示名（Agent · 模型 · 强度），找不到成员时回落 id。
func teamMemberLabel(teamRow *team.Team, memberID string) string {
	if teamRow != nil {
		for i := range teamRow.Members {
			if teamRow.Members[i].ID == memberID {
				return teamRow.Members[i].Label()
			}
		}
	}
	return memberID
}

func teamRunOwnerProject(teamRow *team.Team, run *team.Run, memberID, taskID string) *jsoncompat.Object {
	owner := jsoncompat.NewObject()
	owner.Set("memberId", memberID)
	owner.Set("taskId", taskID)
	agentKind, currentKind := "", ""
	if teamRow != nil {
		for i := range teamRow.Members {
			if teamRow.Members[i].ID == memberID {
				agentKind = teamRow.Members[i].AgentKind
				currentKind = agentKind
				break
			}
		}
	}
	if run != nil {
		threadID := ""
		for i := range run.Tasks {
			if run.Tasks[i].ID == taskID {
				threadID = run.Tasks[i].ExecutionThreadID
				break
			}
		}
		for i := range run.Threads {
			thread := &run.Threads[i]
			if thread.MemberID == memberID && (thread.ID == threadID || thread.SourceTaskID == taskID) {
				agentKind = thread.AgentKind
				break
			}
		}
	}
	// 展示名按成员当前配置派生；历史执行用的 Agent 已不同（成员换过 Agent）时
	// 只报历史 Agent，避免名字与实际执行者对不上。
	name := teamMemberLabel(teamRow, memberID)
	if agentKind != "" && agentKind != currentKind {
		name = team.AgentLabel(agentKind)
	}
	owner.Set("name", name)
	if agentKind != "" {
		owner.Set("agentKind", agentKind)
	}
	return owner
}

// teamRunCurrentOwner 是「谁在负责」的确定性投影（闭环契约·有着落）：首个
// running/dispatching 任务的成员。没有活动任务时不设键——不猜测负责人。
func teamRunCurrentOwner(teamRow *team.Team, run *team.Run) *jsoncompat.Object {
	for i := range run.Tasks {
		status := run.Tasks[i].Status
		if status != team.TaskRunning && status != team.TaskDispatching {
			continue
		}
		return teamRunOwnerProject(teamRow, run, run.Tasks[i].MemberID, run.Tasks[i].ID)
	}
	return nil
}

// teamRunLastOwner 保留终态 Run 的责任归属。Task 顺序和 Ordinal 都来自已落账计划，
// 取最新的终态任务，不把“当前执行人”伪装成已结束工作的负责人。
func teamRunLastOwner(teamRow *team.Team, run *team.Run) *jsoncompat.Object {
	var last *team.Task
	lastIndex := -1
	for i := range run.Tasks {
		task := &run.Tasks[i]
		switch task.Status {
		case team.TaskCompleted, team.TaskFailed, team.TaskCancelled, team.TaskStopped, team.TaskOutcomeUnknown:
		default:
			continue
		}
		if last == nil || task.Ordinal > last.Ordinal || task.Ordinal == last.Ordinal && i > lastIndex {
			last = task
			lastIndex = i
		}
	}
	if last == nil {
		return nil
	}
	return teamRunOwnerProject(teamRow, run, last.MemberID, last.ID)
}

// teamEchoEventKinds 是能充当「最近回音」的事件白名单：状态推进、停靠、
// 失败、提问、验证与终局。技术细节（限流窗口、线程绑定、幂等键 mismatch、
// action 入账）不面向用户，不进回音。从后往前第一条命中即最近回音——
// 序列天然归并了相邻的派发细节（running 盖过 dispatching）。
var teamEchoEventKinds = map[string]bool{
	team.EventRunCreated:         true,
	team.EventTaskPlanned:        true,
	team.EventTaskDispatching:    true,
	team.EventTaskRunning:        true,
	team.EventTaskCompleted:      true,
	team.EventTaskFailed:         true,
	team.EventTaskOutcomeUnknown: true,
	team.EventTaskStopped:        true,
	team.EventTaskCacheHit:       true,
	team.EventTaskRetryScheduled: true,
	team.EventRunStalled:         true,
	team.EventRunVerify:          true,
	team.EventRunWaitingInput:    true,
	team.EventQuestionOpened:     true,
	team.EventRunCompleted:       true,
	team.EventRunFailed:          true,
	team.EventRunCancelled:       true,
	team.EventRunOutcomeUnknown:  true,
	team.EventRunPaused:          true,
	team.EventWorkspaceLost:      true,
}

// teamEchoEventText 生成事件的用户可读摘要（≤60 字符级短句；成员名内联）。
// 只用事件 payload 与 Run 快照派生，绝不带 prompt 全文、transcript 或凭据。
// teamEchoEventText 是回音的中文整句（summary 字段，兼容只读 summary 的客户端）。
func teamEchoEventText(teamRow *team.Team, run *team.Run, event *team.Event) string {
	template, params := teamEchoEvent(teamRow, run, event)
	return formatTeamEcho(template, params)
}

// teamEchoEvent 把回音拆成中文模板与参数：模板是前端的翻译词条，动态内容（任务 ID、
// 成员、原因码、停止原因、退出码、提问摘要）放在 params，前端按当前语言拼句，
// 不再把中文整句直接显示在英文界面。占位符与参数键一一对应。
func teamEchoEvent(teamRow *team.Team, run *team.Run, event *team.Event) (string, map[string]string) {
	taskID, _ := event.Payload["taskId"].(string)
	memberOf := func() string {
		for i := range run.Tasks {
			if run.Tasks[i].ID == taskID {
				return teamMemberLabel(teamRow, run.Tasks[i].MemberID)
			}
		}
		return ""
	}
	task := map[string]string{"task": taskID}
	switch event.Type {
	case team.EventTaskPlanned:
		return "已规划任务 {task}", task
	case team.EventTaskDispatching:
		return "正在派发 {task} · {member}", map[string]string{"task": taskID, "member": memberOf()}
	case team.EventTaskRunning:
		return "{member} 开始执行 {task}", map[string]string{"task": taskID, "member": memberOf()}
	case team.EventTaskCompleted:
		return "任务 {task} 已完成", task
	case team.EventTaskFailed:
		return "任务 {task} 执行失败", task
	case team.EventTaskOutcomeUnknown:
		return "任务 {task} 结果未知", task
	case team.EventTaskStopped:
		return "任务 {task} 已停靠", task
	case team.EventTaskCacheHit:
		return "任务 {task} 复用了上次结果", task
	case team.EventTaskRetryScheduled:
		return "任务 {task} 已安排重试", task
	case team.EventRunStalled:
		code, _ := event.Payload["reasonCode"].(string)
		if team.StallReasonText(code) != "" {
			if member := memberOf(); member != "" {
				return "运行停滞：{stall} · {member}", map[string]string{"stall": code, "member": member}
			}
			return "运行停滞：{stall}", map[string]string{"stall": code}
		}
		return "运行停滞，等待成员回报", nil
	case team.EventRunVerify:
		if code, ok := event.Payload["exitCode"]; ok {
			return "验证闸门完成，退出码 {exitCode}", map[string]string{"exitCode": fmt.Sprint(code)}
		}
		return "验证闸门执行中", nil
	case team.EventRunWaitingInput:
		if reason, ok := event.Payload["stopReason"].(string); ok && reason != "" {
			return "等待处理：{stopReason}", map[string]string{"stopReason": reason}
		}
		return "运行等待处理", nil
	case team.EventQuestionOpened:
		if summary, ok := event.Payload["summary"].(string); ok && summary != "" {
			return "成员提问：{question}", map[string]string{"question": truncateSubText(summary, 40)}
		}
		return "成员提出了问题", nil
	case team.EventRunCreated:
		return "Run 已创建，开始受理", nil
	case team.EventRunCompleted:
		// 只陈述执行结束：目标是否达成由「下一步」（goalNextAction）按当前评估给出，
		// 回音再写「待核对」会与已确认的结果互相矛盾。
		return "本轮执行已结束", nil
	case team.EventRunFailed:
		return "运行失败", nil
	case team.EventRunCancelled:
		return "运行已取消", nil
	case team.EventRunOutcomeUnknown:
		return "运行结束，有任务结果待核查", nil
	case team.EventRunPaused:
		return "运行已暂停", nil
	case team.EventWorkspaceLost:
		return "任务工作区丢失，需人工处理", nil
	}
	return event.Type, nil
}

// formatTeamEcho 按中文口径填入参数：原因码与停止原因换成中文显示词，其余原样。
func formatTeamEcho(template string, params map[string]string) string {
	for key, value := range params {
		switch key {
		case "stall":
			value = team.StallReasonText(value)
		case "stopReason":
			value = team.DisplayStopReason(value)
		case "status":
			value = teamRunStatusLabelText(value)
		}
		template = strings.ReplaceAll(template, "{"+key+"}", value)
	}
	return template
}

// setTeamEcho 写入回音的三种形态：summary（中文整句）、template 与 params（前端本地化）。
func setTeamEcho(update *jsoncompat.Object, template string, params map[string]string) {
	update.Set("summary", formatTeamEcho(template, params))
	update.Set("template", template)
	if len(params) > 0 {
		object := jsoncompat.NewObject()
		keys := make([]string, 0, len(params))
		for key := range params {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			object.Set(key, params[key])
		}
		update.Set("params", object)
	}
}

// teamRunLastUpdate 是「最近回音」投影：从事件缓冲的尾部找最近一条有意义
// 事件，产出 {kind, at, summary, taskId?}。feed 缺失（重启后未被订阅过）或
// 缓冲内没有回音类事件时，退化为 Run 快照的 updatedAt + 状态词——回音可以
// 粗，但不能缺席。
func teamRunLastUpdate(teamRow *team.Team, run *team.Run, feed *team.EventFeed) *jsoncompat.Object {
	if feed != nil {
		events := feed.Events()
		for i := len(events) - 1; i >= 0; i-- {
			event := events[i]
			if event == nil || !teamEchoEventKinds[event.Type] {
				continue
			}
			update := jsoncompat.NewObject()
			update.Set("kind", event.Type)
			update.Set("at", event.CreatedAt.Format(time.RFC3339Nano))
			template, params := teamEchoEvent(teamRow, run, event)
			setTeamEcho(update, template, params)
			if taskID, _ := event.Payload["taskId"].(string); taskID != "" {
				update.Set("taskId", taskID)
			}
			return update
		}
	}
	update := jsoncompat.NewObject()
	update.Set("kind", "status")
	update.Set("at", run.UpdatedAt.Format(time.RFC3339Nano))
	setTeamEcho(update, "状态：{status}", map[string]string{"status": run.Status})
	return update
}

// teamRunStatusLabelText 是 Run 状态的中文短词（回音降级文案用；完整徽标
// 与词条仍由前端 i18n 负责，这里只保证降级回音不是裸枚举）。
func teamRunStatusLabelText(status string) string {
	switch status {
	case team.RunCreated:
		return "已受理"
	case team.RunPlanning:
		return "规划中"
	case team.RunDispatching:
		return "执行中"
	case team.RunCollecting:
		return "收集结果中"
	case team.RunReducing:
		return "收口中"
	case team.RunCompleted:
		return "执行结束"
	case team.RunWaitingInput:
		return "等待处理"
	case team.RunPaused:
		return "已暂停"
	case team.RunFailed:
		return "执行失败"
	case team.RunCancelled:
		return "已取消"
	case team.RunStopped:
		return "已停止"
	case team.RunOutcomeUnknown:
		return "执行结果待核查"
	}
	return status
}

// teamRunNextAction 是「下一步」的确定性投影（闭环契约·有交代）：由 Run
// 状态与任务状态派生，规则固定，不是模型生成的承诺。等待类必须说清等谁
// 或等什么；结果未知给人工核查，绝不显示「稍后自动完成」。
func teamRunNextAction(teamRow *team.Team, run *team.Run) *jsoncompat.Object {
	action := jsoncompat.NewObject()
	reason := team.DisplayStopReason(run.StopReason)
	setReason := func() {
		if reason != "" {
			action.Set("reason", reason)
		}
	}
	// 执行中的成员请求（提问、输入、未被 Jev 放行的权限卡）等的是用户，必须
	// 优先说清，而不是显示「等待成员完成当前任务」。暂停时同样如此：问题仍在
	// 等回答，只显示「等待继续」会让人觉得没有别的事可做。
	switch run.Status {
	case team.RunCreated, team.RunPlanning, team.RunDispatching, team.RunCollecting, team.RunPaused:
		for i := range run.PendingQuestions {
			question := &run.PendingQuestions[i]
			if question.Status != team.QuestionStatusOpen {
				continue
			}
			label := "回答成员提出的问题"
			switch question.Kind {
			case team.QuestionKindPermission:
				label = "确认成员的权限请求"
			case team.QuestionKindSession:
				label = "到成员会话处理请求"
			}
			memberID := ""
			for j := range run.Tasks {
				if run.Tasks[j].ID == question.TaskID {
					memberID = run.Tasks[j].MemberID
					break
				}
			}
			if memberID != "" {
				label += " · " + teamMemberLabel(teamRow, memberID)
			}
			action.Set("kind", "answer")
			action.Set("label", label)
			action.Set("actor", "user")
			action.Set("questionId", question.QuestionID)
			return action
		}
		if waiting := teamActionsAwaitingApproval(teamRow, run); waiting > 0 {
			action.Set("kind", "approve_actions")
			action.Set("label", fmt.Sprintf("批准或拒绝主控提议的 %d 个动作", waiting))
			action.Set("actor", "user")
			return action
		}
	}
	switch run.Status {
	case team.RunWaitingInput:
		return goalObject(team.RunWaitingAction(run, team.PolicyOf(teamRow))).(*jsoncompat.Object)
	case team.RunPaused:
		action.Set("kind", "resume")
		action.Set("label", "等待继续")
		setReason()
		return action
	case team.RunFailed:
		// 失败的 Run 不会自动重试；出口是修订 Run（已完成且内容未变的任务复用结果，
		// 只重跑失败与未执行的部分），下一步直接说明，而不是只让用户「查看」。
		action.Set("kind", "revise")
		action.Set("label", "查看失败原因后创建修订 Run 重跑（已完成的任务复用结果）")
		setReason()
		return action
	case team.RunOutcomeUnknown:
		action.Set("kind", "inspect")
		action.Set("label", "需要人工核查")
		setReason()
		return action
	case team.RunCancelled, team.RunStopped:
		action.Set("kind", "revise")
		action.Set("label", "已结束，可创建修订 Run")
		setReason()
		return action
	case team.RunCompleted:
		action.Set("kind", "delivery")
		action.Set("label", "查看结果并确认是否满足要求")
		return action
	case team.RunCollecting:
		action.Set("kind", "collect")
		action.Set("label", "收集分支结果")
		return action
	case team.RunReducing:
		action.Set("kind", "verify")
		if len(run.VerifyCommand) > 0 {
			action.Set("label", "验证闸门执行中")
		} else {
			action.Set("label", "汇总结果中")
		}
		return action
	}
	// created/planning/dispatching：有活动任务→等成员；没有→编排推进。
	for i := range run.Tasks {
		status := run.Tasks[i].Status
		if status != team.TaskRunning && status != team.TaskDispatching {
			continue
		}
		action.Set("kind", "await")
		action.Set("label", "等待 "+teamMemberLabel(teamRow, run.Tasks[i].MemberID)+" 完成当前任务")
		action.Set("actor", run.Tasks[i].MemberID)
		return action
	}
	// Swarm 检查受阻：任务都已结束但候选检查未通过，Run 保持执行态以便在 Swarm 面板
	// 复验或重新运行候选检查（停靠期间不允许发起评测）；不能只显示「编排推进中」。
	if run.Swarm != nil && run.Swarm.Status == "blocked" {
		action.Set("kind", "inspect")
		action.Set("label", "Swarm 检查受阻：在 Swarm 面板复验或重新运行候选检查，或创建修订 Run")
		action.Set("reasonCode", "swarm_blocked")
		action.Set("actor", "user")
		if reason := strings.TrimSpace(run.Swarm.Reason); reason != "" {
			action.Set("reason", reason)
		}
		return action
	}
	action.Set("kind", "advance")
	action.Set("label", "编排推进中")
	return action
}

// withDispatchBlock 把运行期派发阻塞归因写进「下一步」：有就绪任务却派不出去时
// （活跃 Run 准入、并发、成员占用、写锁、工作目录解析不到），不再只显示「编排推进中」。
// 需要用户处理的（工作目录、配置非法）给 configure，其余是自动恢复的等待。
func (h *handler) withDispatchBlock(next *jsoncompat.Object, run *team.Run) *jsoncompat.Object {
	if next == nil || h.server.Teams == nil || next.MustGet("kind") != "advance" {
		return next
	}
	block := h.server.Teams.DispatchBlock(run.ID)
	if block.Code == "" {
		return next
	}
	kind, actor := "await", "system"
	if block.Code == team.DispatchBlockCwdUnresolved || block.Code == team.DispatchBlockInvalidPolicy {
		kind, actor = "configure", "user"
	}
	next.Set("kind", kind)
	next.Set("label", block.Reason)
	next.Set("reasonCode", block.Code)
	next.Set("actor", actor)
	return next
}

// teamActionsAwaitingApproval 统计自动派发关闭时等待用户批准的 Lead 动作。
func teamActionsAwaitingApproval(teamRow *team.Team, run *team.Run) int {
	if teamRow == nil || teamRow.Policy.AutoDispatch {
		return 0
	}
	count := 0
	for i := range run.PendingActions {
		action := &run.PendingActions[i]
		if team.ActionAwaitsApproval(*action) {
			count++
		}
	}
	return count
}

// teamDeliveryDigest 是 Run 列表行的轻量交付投影（闭环契约·结果在哪）：
// 只带完成度、评审裁决、验证状态与待答问题计数，不带结果正文——正文入口
// 是 Run 详情的完整 delivery（teamDeliveryEvidence），列表行不重复承载。
func teamDeliveryDigest(teamRow *team.Team, run *team.Run) *jsoncompat.Object {
	digest := jsoncompat.NewObject()
	completed := 0
	var reviewTask *team.Task
	for i := range run.Tasks {
		task := &run.Tasks[i]
		if task.Status == team.TaskCompleted {
			completed++
		}
		if team.IsReviewTask(teamRow, task) {
			reviewTask = task
		}
	}
	agent := jsoncompat.NewObject()
	agent.Set("completed", jsoncompat.Num(completed))
	agent.Set("total", jsoncompat.Num(len(run.Tasks)))
	digest.Set("agent", agent)
	if reviewTask != nil {
		review := jsoncompat.NewObject()
		verdict := team.ReviewVerdictUnknown
		if reviewTask.Status == team.TaskCompleted && reviewTask.ResultDetail != nil && reviewTask.ResultDetail.ReviewVerdict != "" {
			verdict = reviewTask.ResultDetail.ReviewVerdict
		}
		review.Set("verdict", verdict)
		if reviewTask.ReviewVerdictStale {
			review.Set("stale", true)
		}
		digest.Set("review", review)
	}
	verify := jsoncompat.NewObject()
	verify.Set("configured", len(run.VerifyCommand) > 0)
	if run.Verify != nil {
		verify.Set("status", run.Verify.ExitStatus())
		verify.Set("exitCode", jsoncompat.Num(run.Verify.ExitCode))
	}
	if verify.MustGet("configured") == true || run.Verify != nil {
		digest.Set("verify", verify)
	}
	open := 0
	for i := range run.PendingQuestions {
		if run.PendingQuestions[i].Status == team.QuestionStatusOpen {
			open++
		}
	}
	digest.Set("pendingQuestions", jsoncompat.Num(open))
	return digest
}

// teamRunSummary 是 Run 列表行的轻量投影（不含任务与结果本体）。mode 是
// 阶段二新增列（single/broadcast/pipeline，§5.3）；currentOwner/lastUpdate/
// nextAction/delivery 是闭环契约（凡事有交代，件件有着落，事事有回音）的
// 服务端派生投影——列表行不猜测、不逐行拉 Run Detail，四个答案（谁负责/
// 做到哪/下一步/结果在哪）一次给齐。
func teamRunSummary(teamRow *team.Team, run *team.Run, feed *team.EventFeed) *jsoncompat.Object {
	summary := jsoncompat.NewObject()
	summary.Set("id", run.ID)
	summary.Set("teamId", run.TeamID)
	summary.Set("goal", run.Goal)
	summary.Set("autoPlan", run.AutoPlan)
	summary.Set("classificationOnly", run.IsIssueClassificationOnly())
	if run.ScheduledFrom != "" {
		summary.Set("scheduledFrom", run.ScheduledFrom)
	}
	if run.Source != "" {
		summary.Set("source", run.Source)
	}
	if run.Mode != "" {
		summary.Set("mode", run.Mode)
	}
	summary.Set("status", run.Status)
	if run.StopReason != "" {
		summary.Set("stopReason", run.StopReason)
	}
	summary.Set("round", jsoncompat.Num(run.Round))
	summary.Set("planHash", run.PlanHash)
	summary.Set("taskCounts", teamTaskCounts(run))
	summary.Set("createdAt", run.CreatedAt.Format(time.RFC3339Nano))
	summary.Set("updatedAt", run.UpdatedAt.Format(time.RFC3339Nano))
	summary.Set("version", json.Number(strconv.FormatUint(run.Version, 10)))
	if owner := teamRunCurrentOwner(teamRow, run); owner != nil {
		summary.Set("currentOwner", owner)
	} else if owner := teamRunLastOwner(teamRow, run); owner != nil {
		summary.Set("lastOwner", owner)
	}
	summary.Set("lastUpdate", teamRunLastUpdate(teamRow, run, feed))
	summary.Set("nextAction", teamRunNextAction(teamRow, run))
	summary.Set("delivery", teamDeliveryDigest(teamRow, run))
	return summary
}

// teamRunMeta 是 Changes/SSE 随行 meta 的 Run 状态摘要。mode/collectPolicy/
// verify 是阶段二增量（§6.4.1/§6.5）：verify 只在有闸门的 Run 上出现，
// {exitCode?, verifying}——exitCode 在闸门出结果后携带，verifying 表示闸门
// 正在执行（RunReducing 且结果未落）。pendingQuestions 是阶段三增量（§5.4）：
// 仅计数未决（open）问题——问题文本绝不进 meta（meta 键变更是前端整页重渲染
// 的触发契约，web/team.js applyFrame），权威快照在 RunDetail.pendingQuestions；
// 计数与 detail 的 open 数不一致是前端触发整页补读的信号（team.js 以此对账）。
func teamRunMeta(run *team.Run) *jsoncompat.Object {
	meta := jsoncompat.NewObject()
	if run == nil {
		return meta
	}
	meta.Set("runId", run.ID)
	meta.Set("teamId", run.TeamID)
	if run.Mode != "" {
		meta.Set("mode", run.Mode)
	}
	if run.CollectPolicy != "" {
		meta.Set("collectPolicy", run.CollectPolicy)
	}
	meta.Set("status", run.Status)
	meta.Set("stopReason", run.StopReason)
	meta.Set("taskCounts", teamTaskCounts(run))
	goalVersion := 0
	for _, goal := range run.Goals {
		if goal != nil {
			goalVersion += len(goal.Operations)
		}
	}
	meta.Set("goalVersion", jsoncompat.Num(goalVersion))
	open := 0
	for i := range run.PendingQuestions {
		if run.PendingQuestions[i].Status == team.QuestionStatusOpen {
			open++
		}
	}
	meta.Set("pendingQuestions", jsoncompat.Num(open))
	workspace := jsoncompat.NewObject()
	workspace.Set("writeLockHeldBy", teamWriteLockHolder(run))
	meta.Set("workspace", workspace)
	if len(run.VerifyCommand) > 0 {
		verify := jsoncompat.NewObject()
		if run.Verify != nil {
			verify.Set("exitCode", jsoncompat.Num(run.Verify.ExitCode))
			verify.Set("status", run.Verify.ExitStatus())
		}
		verify.Set("verifying", run.Verify == nil && run.Status == team.RunReducing)
		meta.Set("verify", verify)
	}
	return meta
}

func teamTaskCounts(run *team.Run) *jsoncompat.Object {
	counts := jsoncompat.NewObject()
	if run == nil {
		return counts
	}
	seen := map[string]int{}
	order := []string{}
	for i := range run.Tasks {
		status := run.Tasks[i].Status
		if _, exists := seen[status]; !exists {
			order = append(order, status)
		}
		seen[status]++
	}
	for _, status := range order {
		counts.Set(status, jsoncompat.Num(seen[status]))
	}
	return counts
}

// teamWriteLockHolder 从 Run 快照推导共享工作区写锁持有者（§12 工作项 5 的
// 读写状态投影）：处于 dispatching/running 且要求独占写锁的任务即当前持锁者
// （LockRegistry 在 team.Service 内部，持锁期与该状态区间一致）；多个 cwd
// 并存时按创建序（拓扑序）取第一个。无人持锁返回 nil。
func teamWriteLockHolder(run *team.Run) any {
	if run == nil {
		return nil
	}
	for i := range run.Tasks {
		task := &run.Tasks[i]
		if !team.TakesWriteLock(task) {
			continue
		}
		switch task.Status {
		case team.TaskDispatching, team.TaskRunning:
			return task.ID
		}
	}
	return nil
}

// ---- 校验与共享小件 ----

// loadTeam 读取并校验 teamID，失败时已写出 404。
func (h *handler) loadTeam(teamID string) *team.Team {
	if !teamIDPattern.MatchString(teamID) {
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
		return nil
	}
	teamRow := h.server.TeamStore.Team(teamID)
	if teamRow == nil {
		h.fail(http.StatusNotFound, errorBody("团队不存在，请刷新列表"))
		return nil
	}
	return teamRow
}

// loadRun 读取并校验 run 的归属（teamID 必须匹配），失败时已写出 404。
func (h *handler) loadRun(teamID, runID string) *team.Run {
	if !teamIDPattern.MatchString(runID) {
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
		return nil
	}
	run := h.server.TeamStore.Run(runID)
	if run == nil || run.TeamID != teamID {
		h.fail(http.StatusNotFound, errorBody("运行不存在，请刷新列表"))
		return nil
	}
	return run
}

// failTeamError 映射编排服务的错误（评审遗留①）：NotFound→404；版本/状态
// 哨兵（ErrVersionConflict/ErrRunFinished/ErrRunNotWaiting）→409 并透出 team
// 侧中文文案；其余（磁盘/IO/序列化等内部错误）→500『服务内部错误』，真实
// 原因只进网关日志——把 IO 故障报成 409 会误导用户以为重试能解决。
func (h *handler) failTeamError(err error) {
	switch {
	case errors.Is(err, team.ErrNotFound):
		h.fail(http.StatusNotFound, errorBody("运行不存在，请刷新列表"))
	case errors.Is(err, team.ErrVersionConflict):
		h.fail(http.StatusConflict, versionConflictBody())
	case errors.Is(err, team.ErrRunFinished), errors.Is(err, team.ErrRunNotWaiting):
		h.fail(http.StatusConflict, errorBody(err.Error()))
	default:
		log.Printf("team 服务内部错误: %v", err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
	}
}

// failTeamStoreError 映射账本写入错误（评审遗留①）：版本冲突与 ErrActiveRuns
// （仍有非终态 Run 的删除被账本层原子拒绝）走 409，NotFound（删除竞态窗口）
// 走 404；其余（磁盘/IO/序列化）→500『服务内部错误』并留痕网关日志。
func (h *handler) failTeamStoreError(err error) {
	switch {
	case errors.Is(err, team.ErrVersionConflict):
		h.fail(http.StatusConflict, versionConflictBody())
	case errors.Is(err, team.ErrActiveRuns):
		h.fail(http.StatusConflict, errorBody("团队仍有未结束的 Run，请先取消或等待结束"))
	case errors.Is(err, team.ErrNotFound):
		h.fail(http.StatusNotFound, errorBody("团队不存在，请刷新列表"))
	default:
		log.Printf("team 账本写入失败: %v", err)
		h.fail(http.StatusInternalServerError, errorBody("服务内部错误"))
	}
}

// parseVerifyCommand 解析创建 Run 请求的可选验证命令（§6.4.1 固定 argv）：
// 字符串数组，空数组视为未声明。白名单/元字符/段数校验由
// team.ValidateVerifyCommand 统一裁决，错误映射 400。
func parseVerifyCommand(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	array, ok := raw.(*jsoncompat.Array)
	if !ok {
		return nil, errors.New("验证命令必须是字符串数组")
	}
	argv := make([]string, 0, len(array.Items))
	for _, item := range array.Items {
		text, isString := item.(string)
		if !isString {
			return nil, errors.New("验证命令必须是字符串数组")
		}
		argv = append(argv, text)
	}
	if len(argv) == 0 {
		return nil, nil
	}
	if err := team.ValidateVerifyCommand(argv); err != nil {
		return nil, err
	}
	return argv, nil
}

// sameStringSlices 逐元素比对两个字符串切片（nil 与空切片视为相等）。
func sameStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// parseTeamVersion 读取 body.version（uint64）；缺失/非法报中文错误。
func parseTeamVersion(body *jsoncompat.Object) (uint64, error) {
	raw, ok := body.Get("version")
	if !ok {
		return 0, errors.New("缺少版本号，请刷新后重试")
	}
	number, isNumber := raw.(json.Number)
	if !isNumber {
		return 0, errors.New("版本号必须是整数")
	}
	parsed, err := strconv.ParseUint(number.String(), 10, 64)
	if err != nil {
		return 0, errors.New("版本号必须是整数")
	}
	return parsed, nil
}

// teamRequestVersion 读取 DELETE 的期望版本：query ?version= 优先，缺省再试
// JSON body（团队面板的 DELETE 携带 JSON body 但当前不带版本）。两者都缺省
// 表示无条件删除。
func (h *handler) teamRequestVersion() (uint64, bool, error) {
	if raw := h.request.URL.Query().Get("version"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, false, errors.New("版本号必须是整数")
		}
		return parsed, true, nil
	}
	if value, err := h.readJSON(); err == nil {
		if number, ok := value.(*jsoncompat.Object).MustGet("version").(json.Number); ok {
			parsed, parseErr := strconv.ParseUint(number.String(), 10, 64)
			if parseErr != nil {
				return 0, false, errors.New("版本号必须是整数")
			}
			return parsed, true, nil
		}
	}
	return 0, false, nil
}

func (h *handler) validateTeamSessionProject(project, sessionID string) error {
	expected := h.resolveProjectCwd(project)
	actual := (teamSessionResolver{server: h.server}).Cwd(sessionID)
	if expected == "" || actual == "" || filepath.Clean(expected) != filepath.Clean(actual) {
		return errors.New("成员会话与团队项目空间不一致")
	}
	return nil
}

func parseTeamMemberTags(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	array, ok := raw.(*jsoncompat.Array)
	if !ok {
		return nil, errors.New("成员能力标签必须是字符串数组")
	}
	tags := []string{}
	seen := map[string]bool{}
	for _, item := range array.Items {
		text, isString := item.(string)
		if !isString {
			return nil, errors.New("成员能力标签必须是字符串数组")
		}
		tag := strings.TrimSpace(text)
		if tag == "" || len([]rune(tag)) > 40 {
			return nil, errors.New("每个成员能力标签须为 1–40 字")
		}
		if seen[tag] {
			continue
		}
		if len(tags) >= 8 {
			return nil, errors.New("每名成员最多设置 8 个能力标签")
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags, nil
}

// teamMemberMaxSessions 是单个能力档并发上限的取值上界。
const teamMemberMaxSessions = 64

// validateTeamMember 校验能力档字段（docs/team-member-profiles-design.md §3）：
// id、Agent、模型、推理强度、角色、标签、能力说明与并发上限。成员不绑定会话。
func (h *handler) validateTeamMember(entry *jsoncompat.Object, index int) error {
	id := stringField(entry, "id")
	if !team.ValidMemberID(id) {
		return fmt.Errorf("第 %d 个成员 ID 无效：%q（字母/数字/下划线/连字符，1-64 字符）", index+1, id)
	}
	if _, exists := entry.Get("sessionId"); exists {
		return fmt.Errorf("成员 %s：成员不再绑定会话，请只填写 Agent、模型与推理强度", id)
	}
	switch role := stringField(entry, "role"); role {
	case "", team.RoleLead, team.RoleMember, team.RoleReviewer, team.RoleAdvisor, team.RoleScout:
	default:
		return fmt.Errorf("成员 %s 的角色无效：%s", id, role)
	}
	if raw, exists := entry.Get("enabled"); exists {
		if _, isBool := raw.(bool); !isBool {
			return fmt.Errorf("成员 %s 的启用状态必须是布尔值", id)
		}
	}
	if _, err := parseTeamMemberTags(entry.MustGet("tags")); err != nil {
		return fmt.Errorf("成员 %s：%s", id, err.Error())
	}
	if note := strings.TrimSpace(stringField(entry, "note")); len([]rune(note)) > 200 {
		return fmt.Errorf("成员 %s 的能力说明过长：最多 200 字", id)
	}
	if model := strings.TrimSpace(stringField(entry, "model")); len(model) > 200 {
		return fmt.Errorf("成员 %s 的模型名过长", id)
	}
	if raw, exists := entry.Get("maxSessions"); exists && raw != nil {
		limit, ok := jsonInt(raw)
		if !ok || limit < 0 || limit > teamMemberMaxSessions {
			return fmt.Errorf("成员 %s 的并发上限须为 0–%d 的整数（0 表示不单独限制）", id, teamMemberMaxSessions)
		}
	}
	agent := stringField(entry, "agent")
	if agent == "codex" {
		if role := stringField(entry, "role"); role != "" && role != team.RoleMember {
			return errors.New(codexTeamMemberOnly)
		}
		if !h.server.codexTeamMemberSupported() {
			return errors.New("Codex 成员需要支持网关 CLI 的本机环境")
		}
	} else if h.server.acpAgentSet()[agent] == nil {
		return fmt.Errorf("成员 %s 的执行 Agent 无效或当前网关未启用", id)
	}
	if effort := stringField(entry, "effort"); effort != "" && agent != "codex" {
		if manager := h.server.acpAgentSet()[agent]; manager != nil && manager.EffortMap[effort] == "" {
			return fmt.Errorf("成员 %s：Agent %s 不支持推理强度 %s", id, agent, effort)
		}
	}
	if model := strings.TrimSpace(stringField(entry, "model")); !h.server.agentModels.knownModel(agent, model) {
		return fmt.Errorf("成员 %s：Agent %s 的模型目录里没有 %s", id, agent, model)
	}
	return nil
}

// warmupMemberSlots bounds concurrent member warm-ups: one request can create
// several lazy members (the default team adds every agent of the project) and
// each warm-up costs a model round-trip.
var warmupMemberSlots = make(chan struct{}, 2)

// warmupMemberSession materializes a member slot nobody has messaged yet.
// Lazy agents (zcode, workbuddy) only write a new session to their own store
// on the first prompt, so without one the session lives purely in this
// process: the idle sweep or a restart drops the handle and session/load has
// nothing to load, which is what made those members show up as 不可用.
//
// The turn runs in the background — creating a team must not wait on a model
// round-trip — and failures are only logged: the created ledger keeps the
// member known, and a task dispatched meanwhile queues behind the warm-up
// turn through the settle hook (`threadActive`).
func warmupMemberSession(manager *acpruntime.Manager, session *acpruntime.Session) {
	if manager == nil || session == nil || !manager.LazySessions {
		return
	}
	go func() {
		warmupMemberSlots <- struct{}{}
		defer func() { <-warmupMemberSlots }()
		if err := session.Warmup(2 * time.Minute); err != nil {
			log.Printf("成员会话预热未发出（%s / %s）: %v", manager.Label, session.ID, err)
		}
	}()
}

// parseTeamMember 组装能力档成员（先经 validateTeamMember 校验）。
func (h *handler) parseTeamMember(entry *jsoncompat.Object, index int) (team.TeamMember, error) {
	if err := h.validateTeamMember(entry, index); err != nil {
		return team.TeamMember{}, err
	}
	role := stringField(entry, "role")
	if role == "" {
		role = team.RoleMember
	}
	enabled := true
	if raw, exists := entry.Get("enabled"); exists {
		enabled = raw.(bool)
	}
	tags, _ := parseTeamMemberTags(entry.MustGet("tags"))
	maxSessions := 0
	if raw, exists := entry.Get("maxSessions"); exists && raw != nil {
		maxSessions, _ = jsonInt(raw)
	}
	return team.TeamMember{
		ID: stringField(entry, "id"), AgentKind: stringField(entry, "agent"),
		Model: strings.TrimSpace(stringField(entry, "model")), Effort: stringField(entry, "effort"),
		Role: role, Enabled: enabled, Tags: tags,
		Note: strings.TrimSpace(stringField(entry, "note")), MaxSessions: maxSessions,
	}, nil
}

// teamPolicyIntField 描述 policy 的一个整数字段（校验下限/可选上限与写入
// 目标），固定顺序遍历保证报错稳定。max 为 0 表示不设上限。
type teamPolicyIntField struct {
	key   string
	min   int64
	max   int64
	apply func(policy *team.TeamPolicy, value int)
}

var teamPolicyIntFields = []teamPolicyIntField{
	{"maxParallelTasks", 1, 0, func(p *team.TeamPolicy, v int) { p.MaxParallelTasks = v }},
	{"minParallelTasks", 1, 0, func(p *team.TeamPolicy, v int) { p.MinParallelTasks = v }},
	{"maxProviderConcurrency", 1, 0, func(p *team.TeamPolicy, v int) { p.MaxProviderConcurrency = v }},
	// maxTaskRetries（§6.3 错误策略表）：仅限流/瞬态错误的受限重试次数，
	// 0=关闭重试，上限 3（防对抖动 provider 的自激重试风暴）。
	{"maxTaskRetries", 0, 3, func(p *team.TeamPolicy, v int) { p.MaxTaskRetries = v }},
	{"maxRounds", 1, 0, func(p *team.TeamPolicy, v int) { p.MaxRounds = v }},
	{"maxTasksPerRun", 1, 0, func(p *team.TeamPolicy, v int) { p.MaxTasksPerRun = v }},
	{"maxContextChars", 0, 0, func(p *team.TeamPolicy, v int) { p.MaxContextChars = v }},
	// maxResultChars 下限 1：0 会被 ExtractResult 解释为「不截断」，一条
	// {"policy":{"maxResultChars":0}} 就让任务结果完全不设界（Task.Result、
	// team-runs.json、事件 payload 与 SSE 帧全带 Agent 全文输出，违反
	// §10.3/§15.3 的有界 payload）。与 maxContextChars 的 0=不注入语义
	// 相反，这里 0 一律拒绝。
	{"maxResultChars", 1, 0, func(p *team.TeamPolicy, v int) { p.MaxResultChars = v }},
	{"taskTimeoutSecs", 1, 0, func(p *team.TeamPolicy, v int) { p.TaskTimeoutSecs = v }},
	{"runTimeoutSecs", 1, 0, func(p *team.TeamPolicy, v int) { p.RunTimeoutSecs = v }},
	{"budgetUnits", 0, 0, func(p *team.TeamPolicy, v int) { p.BudgetUnits = v }},
	// maxPendingInputs（阶段 1 输入队列背压）：0=不设上限。
	{"maxPendingInputs", 0, 0, func(p *team.TeamPolicy, v int) { p.MaxPendingInputs = v }},
	// maxActiveRuns（阶段 3 活跃 Run 准入）：0=不设上限。
	{"maxActiveRuns", 0, 0, func(p *team.TeamPolicy, v int) { p.MaxActiveRuns = v }},
	// queueDispatchBudget（阶段 3 队列滚动派发预算）：0=不设上限。
	{"queueDispatchBudget", 0, 0, func(p *team.TeamPolicy, v int) { p.QueueDispatchBudget = v }},
}

// parseTeamPolicy 把请求里的 policy 部分字段合并进 base（未提供的字段保持
// base 值）。isolated_worktree 与 autoApplyChanges 属后续阶段，显式拒绝；
// 未知字段忽略。
func parseTeamPolicy(raw any, base team.TeamPolicy) (team.TeamPolicy, error) {
	policy := base
	if raw == nil {
		return policy, nil
	}
	object, ok := raw.(*jsoncompat.Object)
	if !ok {
		return base, errors.New("策略必须是对象")
	}
	if value, exists := object.Get("autoWorktree"); exists {
		enabled, ok := value.(bool)
		if !ok {
			return base, errors.New("autoWorktree 必须是布尔值")
		}
		policy.AutoWorktree = enabled
	}
	if value, exists := object.Get("swarmEnabled"); exists {
		enabled, ok := value.(bool)
		if !ok {
			return base, errors.New("swarmEnabled 必须是布尔值")
		}
		policy.SwarmEnabled = enabled
	}
	if value, exists := object.Get("sessionContinuity"); exists {
		switch text := objectString(value); text {
		case "", "auto":
			policy.SessionContinuity = ""
		case team.SessionContinuityOff:
			policy.SessionContinuity = text
		default:
			return base, fmt.Errorf("会话续用策略无效：%s（可选 auto / off）", text)
		}
	}
	for _, field := range teamPolicyIntFields {
		value, exists := object.Get(field.key)
		if !exists {
			continue
		}
		number, isNumber := value.(json.Number)
		if !isNumber {
			return base, fmt.Errorf("策略字段 %s 必须是整数", field.key)
		}
		parsed, err := number.Int64()
		if err != nil || parsed < field.min {
			return base, fmt.Errorf("策略字段 %s 必须是不小于 %d 的整数", field.key, field.min)
		}
		if field.max > 0 && parsed > field.max {
			return base, fmt.Errorf("策略字段 %s 必须是不大于 %d 的整数", field.key, field.max)
		}
		field.apply(&policy, int(parsed))
	}
	if value, exists := object.Get("workspaceMode"); exists {
		text := objectString(value)
		switch text {
		case team.WorkspaceShared:
			policy.WorkspaceMode = text
		case team.WorkspaceIsolatedWorktree:
			return base, errors.New("团队级独立工作区暂未开放；请保持 shared，或在主控 delegate / 显式计划中为单个任务使用 workspaceId:\"auto\"")
		default:
			return base, fmt.Errorf("工作区模式无效：%s", text)
		}
	}
	if value, exists := object.Get("writePolicy"); exists {
		text := objectString(value)
		switch text {
		case team.WritePolicyExclusive, team.WritePolicyParallel:
			policy.WritePolicy = text
		default:
			return base, fmt.Errorf("写策略无效：%s", text)
		}
	}
	if value, exists := object.Get("autoDispatch"); exists {
		enabled, isBool := value.(bool)
		if !isBool {
			return base, errors.New("策略字段 autoDispatch 必须是布尔值")
		}
		policy.AutoDispatch = enabled
	}
	if value, exists := object.Get("autoApplyChanges"); exists {
		if enabled, isBool := value.(bool); isBool && enabled {
			return base, errors.New("自动应用改动在后续阶段提供")
		}
		policy.AutoApplyChanges = false
	}
	if value, exists := object.Get("allowImplementationWithoutPlan"); exists {
		enabled, isBool := value.(bool)
		if !isBool {
			return base, errors.New("策略字段 allowImplementationWithoutPlan 必须是布尔值")
		}
		policy.AllowImplementationWithoutPlan = enabled
	}
	return policy, nil
}

// parsePlanInputs 解析创建 Run 请求的 plan 数组（§10.2）；字段合法性
// （成员存在、依赖闭环、长度上限等）由 team.ParsePlan 统一裁决。
func parsePlanInputs(raw any) ([]team.PlanTaskInput, error) {
	if raw == nil {
		return nil, nil
	}
	array, ok := raw.(*jsoncompat.Array)
	if !ok {
		return nil, errors.New("计划必须是数组")
	}
	inputs := make([]team.PlanTaskInput, 0, len(array.Items))
	for _, item := range array.Items {
		object, isObject := item.(*jsoncompat.Object)
		if !isObject {
			return nil, errors.New("计划任务必须是对象")
		}
		input := team.PlanTaskInput{
			ID:            stringField(object, "id"),
			MemberID:      stringField(object, "memberId"),
			Prompt:        stringField(object, "prompt"),
			Phase:         stringField(object, "phase"),
			WriteLock:     stringField(object, "writeLock"),
			WorkspaceMode: stringField(object, "workspaceMode"),
			WorkspaceID:   stringField(object, "workspaceId"),
		}
		if raw, exists := object.Get("review"); exists {
			review, isBool := raw.(bool)
			if !isBool {
				return nil, errors.New("review 必须是布尔值")
			}
			input.Review = &review
		}
		if deps, hasDeps := object.MustGet("dependsOn").(*jsoncompat.Array); hasDeps {
			for _, dep := range deps.Items {
				text, isString := dep.(string)
				if !isString {
					return nil, errors.New("依赖列表必须全是任务 ID")
				}
				input.DependsOn = append(input.DependsOn, text)
			}
		}
		// reviewOf（阶段 5）：审查任务声明的被审对象——HTTP 透传给 planner
		// 校验（仅审查任务、引用存在、并入依赖）。
		if refs, hasRefs := object.MustGet("reviewOf").(*jsoncompat.Array); hasRefs {
			for _, ref := range refs.Items {
				text, isString := ref.(string)
				if !isString {
					return nil, errors.New("reviewOf 列表必须全是任务 ID")
				}
				input.ReviewOf = append(input.ReviewOf, text)
			}
		}
		// 三要素（scope.go）：HTTP 透传，planner 统一规范化与拒绝。
		for _, key := range []string{"ownedPaths", "forbiddenPaths"} {
			rawPaths, exists := object.Get(key)
			if !exists {
				continue
			}
			list, isArray := rawPaths.(*jsoncompat.Array)
			if !isArray {
				return nil, errors.New(key + " 必须是字符串数组")
			}
			for _, item := range list.Items {
				path, isString := item.(string)
				if !isString {
					return nil, errors.New(key + " 必须全是字符串")
				}
				if key == "ownedPaths" {
					input.OwnedPaths = append(input.OwnedPaths, path)
				} else {
					input.ForbiddenPaths = append(input.ForbiddenPaths, path)
				}
			}
		}
		input.DoneWhen = stringField(object, "doneWhen")
		if members, hasMembers := object.MustGet("memberIds").(*jsoncompat.Array); hasMembers {
			for _, member := range members.Items {
				text, isString := member.(string)
				if !isString {
					return nil, errors.New("成员列表必须全是成员 ID")
				}
				input.MemberIDs = append(input.MemberIDs, text)
			}
		}
		inputs = append(inputs, input)
	}
	return inputs, nil
}

func teamMemberIndex(teamRow *team.Team, memberID string) int {
	for i := range teamRow.Members {
		if teamRow.Members[i].ID == memberID {
			return i
		}
	}
	return -1
}

func sameTeamMembers(a, b []team.TeamMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Model != b[i].Model || a[i].Effort != b[i].Effort ||
			a[i].Note != b[i].Note || a[i].MaxSessions != b[i].MaxSessions ||
			a[i].AgentKind != b[i].AgentKind || a[i].Name != b[i].Name ||
			a[i].Role != b[i].Role || a[i].Enabled != b[i].Enabled ||
			!sameStringSlices(a[i].Tags, b[i].Tags) {
			return false
		}
	}
	return true
}

func objectString(value any) string {
	text, _ := value.(string)
	return text
}
