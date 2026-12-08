package httpd

// team_profiles.go 是团队能力档（docs/team-member-profiles-design.md）在网关侧
// 的支撑：按能力档创建会话并应用模型与推理强度、创建 Lead 控制会话、按
// Agent 读取模型目录（GET /api/agents/:kind/models）。成员不绑定会话；会话
// 一律由这里按需创建，幂等由 Creations 账本按请求 id 保证。

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/google/uuid"
)

// profileSessionRequest 描述一次按能力档创建会话的请求。
type profileSessionRequest struct {
	creationID string // Creations 账本键：同键重放返回同一会话
	teamID     string
	member     *team.TeamMember
	project    string // 账本 project 字段，用于区分会话用途（team: / team-execution:）
	cwd        string
	title      string
	// warm 为懒物化 Agent（zcode、workbuddy）补一条预热消息：长期待命的
	// Lead 控制会话需要；建好即派任务的工作线会话不需要（任务本身就是首条消息）。
	warm bool
}

// createProfileSession 按能力档创建会话并应用模型与推理强度。账本已有同键
// 记录时返回原会话（并对在线会话补一次设置，覆盖上次设置失败后的重试）。
// 设置失败返回错误：能力档声明的模型不可用时不静默退回默认模型。
func (s *Server) createProfileSession(req profileSessionRequest) (string, int, error) {
	member := req.member
	if member == nil || req.cwd == "" {
		return "", http.StatusBadRequest, errors.New("创建会话缺少能力档或项目目录")
	}
	agent := member.AgentKind
	isCodex := agent == "codex"
	manager := s.acpAgentSet()[agent]
	if manager == nil && !(isCodex && s.codexTeamMemberSupported()) {
		return "", http.StatusConflict, errors.New("Agent " + agent + " 未配置")
	}
	ledger := s.Creations
	if ledger == nil {
		return "", http.StatusServiceUnavailable, errors.New("会话创建账本未装配")
	}
	claim := &creationEntry{Agent: agent, Project: req.project, ProjectCwd: req.cwd, Title: req.title,
		Host: "local", At: ledger.now(), State: "creating"}
	if isCodex {
		claim.Execution, claim.TeamID = "cli", req.teamID
	}
	entry, claimed, err := ledger.begin(req.creationID, claim)
	if err != nil {
		return "", http.StatusServiceUnavailable, err
	}
	if !claimed {
		if entry == nil || entry.Agent != agent || entry.Project != req.project || entry.Title != req.title {
			return "", http.StatusBadRequest, errors.New("同一创建请求不能用于不同内容")
		}
		if entry.ID == "" {
			return "", http.StatusConflict, errors.New("上次会话创建结果尚不确定，请稍后重试")
		}
		if !isCodex {
			if live := manager.Get(entry.ID); live != nil {
				if err := s.applyProfileSettings(member, entry.ID); err != nil {
					return "", http.StatusConflict, err
				}
			}
		}
		return entry.ID, 0, nil
	}
	sessionID := ""
	if isCodex {
		id, status, createErr := s.createTeamCodexSession(req.creationID, req.cwd, req.title)
		if createErr != nil {
			return "", status, createErr
		}
		sessionID = id
	} else {
		session, createErr := manager.Create("sess_"+uuid.NewString(), req.cwd, req.title, 60*time.Second)
		if createErr != nil {
			if definiteCreateFailure(createErr) {
				if releaseErr := ledger.release(req.creationID); releaseErr != nil {
					return "", http.StatusServiceUnavailable, releaseErr
				}
			}
			return "", http.StatusConflict, createErr
		}
		if err := ledger.complete(req.creationID, session.ID); err != nil {
			return "", http.StatusServiceUnavailable, err
		}
		sessionID = session.ID
		s.agentModels.remember(agent, manager, session)
		if req.warm {
			warmupMemberSession(manager, session)
		}
	}
	if err := s.applyProfileSettings(member, sessionID); err != nil {
		return "", http.StatusConflict, err
	}
	return sessionID, 0, nil
}

// applyProfileSettings 把能力档的模型与推理强度应用到会话；能力档未指定时
// 保持 Agent 默认。错误文案面向团队设置：提示用户更换能力档的模型。
func (s *Server) applyProfileSettings(member *team.TeamMember, sessionID string) error {
	if member == nil || (member.Model == "" && member.Effort == "") {
		return nil
	}
	var err error
	if member.AgentKind == "codex" {
		if s.Codex == nil {
			return errors.New("Codex 未接入，无法设置能力档模型")
		}
		_, err = s.Codex.UpdateSettings(sessionID, member.Model, member.Effort, nil)
	} else {
		manager := s.acpAgentSet()[member.AgentKind]
		session := (*acpruntime.Session)(nil)
		if manager != nil {
			session = manager.Get(sessionID)
		}
		if session == nil {
			return errors.New("会话不在线，无法设置能力档模型")
		}
		_, err = manager.UpdateSettings(session, member.Model, member.Effort, nil)
	}
	if err != nil {
		label := member.Name
		if label == "" {
			label = member.ID
		}
		return errors.New("能力档 " + label + " 的模型设置不可用（" + err.Error() + "），请在团队设置中更换模型或推理强度")
	}
	return nil
}

// createLeadControlSession 为团队创建 Lead 控制会话（建团、换 Lead、/new）。
// creationID 决定幂等：同一请求重放返回同一会话。
func (s *Server) createLeadControlSession(teamRow *team.Team, creationID string) (string, int, error) {
	lead := teamLeadMember(teamRow)
	if lead == nil {
		return "", http.StatusBadRequest, errors.New("团队缺少负责人")
	}
	if lead.AgentKind == "codex" {
		return "", http.StatusBadRequest, errors.New(codexTeamMemberOnly)
	}
	if teamRow.ProjectCwd == "" {
		return "", http.StatusBadRequest, errors.New("团队缺少项目目录")
	}
	return s.createProfileSession(profileSessionRequest{
		creationID: creationID, teamID: teamRow.ID, member: lead, project: "team:" + teamRow.ID,
		cwd: teamRow.ProjectCwd, title: truncateSubText("团队主控 · "+teamRow.Name, 120), warm: true,
	})
}

func teamLeadMember(teamRow *team.Team) *team.TeamMember {
	if teamRow == nil {
		return nil
	}
	for i := range teamRow.Members {
		if teamRow.Members[i].ID == teamRow.LeadID {
			return &teamRow.Members[i]
		}
	}
	return nil
}

// agentModelCache 按 Agent 缓存模型目录：任何该 Agent 的会话建立时顺带记下
// （零额外成本），团队设置读取时优先用缓存，缓存为空才探测。
type agentModelCache struct {
	mu      sync.Mutex
	entries map[string]*jsoncompat.Object // kind → {models, efforts}
}

func (c *agentModelCache) remember(kind string, manager *acpruntime.Manager, session *acpruntime.Session) {
	if c == nil || manager == nil || session == nil {
		return
	}
	catalog := manager.Catalog(session, "models", "", nil)
	models, _ := catalog.MustGet("models").(*jsoncompat.Array)
	if models == nil || len(models.Items) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*jsoncompat.Object{}
	}
	c.entries[kind] = catalog
}

func (c *agentModelCache) get(kind string) *jsoncompat.Object {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[kind]
}

// knownModel 报告模型是否在缓存目录里；目录未知时返回 true（保存时不拦，派发
// 时由 UpdateSettings 校验）。
func (c *agentModelCache) knownModel(kind, model string) bool {
	if model == "" {
		return true
	}
	catalog := c.get(kind)
	if catalog == nil {
		return true
	}
	models, _ := catalog.MustGet("models").(*jsoncompat.Array)
	for _, item := range models.Items {
		if row, ok := item.(*jsoncompat.Object); ok && stringField(row, "id") == model {
			return true
		}
	}
	return false
}

// handleAgentModels 处理 GET /api/agents/:kind/models[?project=<key>]：返回
// {models:[{id,name,efforts}], defaultModel?}。ACP Agent 依次取在线会话的
// 目录 → 缓存 → 在项目目录里建一个隐藏的探测会话读取后丢弃；Codex 用其
// 与会话无关的目录。
func (h *handler) handleAgentModels(kind string) {
	query := h.request.URL.Query()
	cwd := ""
	if project := query.Get("project"); project != "" {
		cwd = h.resolveProjectCwd(project)
	}
	if kind == "codex" {
		if h.server.Codex == nil || !h.server.codexTeamMemberSupported() {
			h.fail(http.StatusNotFound, errorBody("Codex 未接入"))
			return
		}
		value, err := h.server.Codex.Catalog().Models(cwd, "", query.Get("refresh") == "true")
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
		h.output(http.StatusOK, value, contentTypeJSON, "")
		return
	}
	manager := h.server.acpAgentSet()[kind]
	if manager == nil {
		h.fail(http.StatusNotFound, errorBody("Agent "+kind+" 未配置"))
		return
	}
	if live := manager.LiveCatalogSession(); live != nil {
		h.server.agentModels.remember(kind, manager, live)
	}
	if cached := h.server.agentModels.get(kind); cached != nil && query.Get("refresh") != "true" {
		h.output(http.StatusOK, cached, contentTypeJSON, "")
		return
	}
	if cwd == "" {
		h.fail(http.StatusConflict, errorBody("暂无该 Agent 的模型目录：请指定项目以便探测"))
		return
	}
	probe, err := manager.Create("sess_"+uuid.NewString(), cwd, "模型目录探测", 60*time.Second)
	if err != nil {
		h.fail(http.StatusConflict, errorBody("模型目录探测失败："+err.Error()))
		return
	}
	h.server.agentModels.remember(kind, manager, probe)
	catalog := manager.Catalog(probe, "models", "", nil)
	var hide func(...string) error
	if h.server.Hidden != nil {
		hide = h.server.Hidden.hide
	}
	if _, dropErr := manager.Drop(probe.ID, hide); dropErr != nil {
		log.Printf("模型目录探测会话清理失败（%s / %s）: %v", kind, probe.ID, dropErr)
	}
	h.output(http.StatusOK, catalog, contentTypeJSON, "")
}

// agentModelsRoute 解析 /api/agents/:kind/models，返回 kind（不匹配返回空）。
func agentModelsRoute(path string) string {
	rest, ok := strings.CutPrefix(path, "/api/agents/")
	if !ok {
		return ""
	}
	kind, ok := strings.CutSuffix(rest, "/models")
	if !ok || kind == "" || strings.Contains(kind, "/") {
		return ""
	}
	return kind
}

// jsonInt 读取 JSON 整数（jsoncompat 以 json.Number 承载数字）。
func jsonInt(raw any) (int, bool) {
	number, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := number.Int64()
	if err != nil {
		return 0, false
	}
	return int(value), true
}
