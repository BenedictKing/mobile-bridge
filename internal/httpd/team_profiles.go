package httpd

// team_profiles.go 是团队能力档（docs/team-member-profiles-design.md）在网关侧
// 的支撑：按能力档创建会话并应用模型与推理强度、创建 Lead 控制会话、按
// Agent 读取模型目录（GET /api/agents/:kind/models）。成员不绑定会话；会话
// 一律由这里按需创建，幂等由 Creations 账本按请求 id 保证。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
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
// 记录时返回原会话并补一次设置：续用的会话可能已被空闲回收或网关刚重启，
// 多数 Agent 只在进程内保留模型选择，不补就会带着默认模型执行。
// 设置失败返回错误：能力档声明的模型不可用时不静默退回默认模型；本次新建
// 的会话随即回收，不在列表里留下孤儿。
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
		if s.hiddenSession(entry.ID) {
			// 账本记下的会话已被删除（例如项目默认团队被删时主控会话随团队移出
			// 列表，之后同一固定键再建团）：隐藏的会话打不开，不能让团队绑上去。
			// 撤回这条记录后按新请求重新创建。
			if err := ledger.forget(req.creationID); err != nil {
				return "", http.StatusServiceUnavailable, err
			}
			return s.createProfileSession(req)
		}
		if !isCodex {
			// 会话不在线时先打开：设置只能下发给在线句柄。打不开（Agent 侧已
			// 清理）不在这里报错，交给派发端的会话失效重建路径换新会话。
			if manager.Get(entry.ID) == nil && entry.ProjectCwd != "" {
				if _, openErr := manager.Open(entry.ID, entry.ProjectCwd, manager.InitializeTimeout); openErr != nil {
					log.Printf("team 会话 %s（%s）续用前打开失败: %v", entry.ID, agent, openErr)
				}
			}
			if live := manager.Get(entry.ID); live != nil {
				if err := s.applyProfileSettings(member, entry.ID); err != nil {
					return "", http.StatusConflict, err
				}
			}
		} else if err := s.applyProfileSettings(member, entry.ID); err != nil {
			// Codex 线程设置随线程下发，不依赖本网关是否正持有进程。
			return "", http.StatusConflict, err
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
		// 账本记下能力档快照（重新打开时补回设置）与 Agent 新会话的默认设置
		// （能力档改回「默认」时显式下发）。账本写不进去就无法幂等，回收会话。
		if err := ledger.completeProfile(req.creationID, session.ID, &creationProfile{Agent: agent, Model: member.Model, Effort: member.Effort},
			freshSessionDefaults(agent, session)); err != nil {
			s.discardNewProfileSession(agent, session.ID, req.creationID)
			return "", http.StatusServiceUnavailable, err
		}
		sessionID = session.ID
		s.agentModels.remember(agent, manager, session)
		if req.warm {
			warmupMemberSession(manager, session)
		}
	}
	if err := s.applyProfileSettings(member, sessionID); err != nil {
		s.discardNewProfileSession(agent, sessionID, req.creationID)
		return "", http.StatusConflict, err
	}
	return sessionID, 0, nil
}

// freshSessionDefaults 读取新会话建立时 Agent 自报的模型与推理强度，即该
// Agent 的「默认」。两者都没有（Agent 不提供这两个选项）时返回 nil。
func freshSessionDefaults(agent string, session *acpruntime.Session) *creationProfile {
	snapshot := session.Snapshot()
	model, _ := snapshot.MustGet("model").(string)
	effort, _ := snapshot.MustGet("effort").(string)
	if model == "" && effort == "" {
		return nil
	}
	return &creationProfile{Agent: agent, Model: model, Effort: effort}
}

// discardNewProfileSession 回收本次请求刚建、却没能用上的会话（账本写入失败
// 或能力档设置下发失败）：关闭句柄并从列表隐藏（Agent 侧记录保留，与普通
// 删除一致），再撤回创建记录，重试时重新创建而不是复用带错模型的会话。
func (s *Server) discardNewProfileSession(agent, sessionID, creationID string) {
	if agent == "codex" {
		if s.Codex != nil {
			if err := s.Codex.DeleteThread(sessionID); err != nil {
				log.Printf("team Codex 会话 %s 回收失败，改为隐藏: %v", sessionID, err)
				s.hideSessions(sessionID)
			}
		}
	} else if manager := s.acpAgentSet()[agent]; manager != nil {
		if _, err := manager.Drop(sessionID, s.hideFunc()); err != nil {
			log.Printf("team 会话 %s（%s）回收失败: %v", sessionID, agent, err)
			_, _ = manager.Drop(sessionID, nil)
		}
	}
	if s.Creations != nil {
		if err := s.Creations.forget(creationID); err != nil {
			log.Printf("team 会话 %s 的创建记录撤回失败: %v", sessionID, err)
		}
	}
}

func (s *Server) hideFunc() func(...string) error {
	if s.Hidden == nil {
		return nil
	}
	return s.Hidden.hide
}

func (s *Server) hideSessions(ids ...string) {
	if s.Hidden == nil {
		return
	}
	if err := s.Hidden.hide(ids...); err != nil {
		log.Printf("会话隐藏记录保存失败（%v）: %v", ids, err)
	}
}

// syncLeadControlSettings 在 Lead 能力档的模型或强度保存后同步到当前控制
// 会话，返回需要展示给用户的告警（空串表示无需提示）。控制会话不在线时
// 不为一次设置请求拉起 Agent 进程：下次打开会话时由 restoreProfileSettings
// 按最新能力档补上。resetToDefault 表示这次保存把原先显式指定的模型或强度
// 改回了「默认」。
func (s *Server) syncLeadControlSettings(member *team.TeamMember, sessionID string, resetToDefault bool) string {
	if member == nil || sessionID == "" {
		return ""
	}
	manager := s.acpAgentSet()[member.AgentKind]
	if manager == nil || manager.Get(sessionID) == nil {
		return ""
	}
	if resetToDefault {
		if _, defaults := s.Creations.profileFor(sessionID); defaults == nil {
			return "能力档已保存，但这个主控会话没有记录 Agent 的默认模型与强度，仍沿用上次的设置；请在团队设置中「重置主控会话」后生效"
		}
	}
	if err := s.applyProfileSettings(member, sessionID); err != nil {
		model, effort := member.Model, member.Effort
		if model == "" {
			model = "默认模型"
		}
		if effort == "" {
			effort = "默认强度"
		}
		return fmt.Sprintf("能力档已保存，但未同步到主控会话（%s / %s）：%s。可点「重试同步」再试一次", model, effort, err.Error())
	}
	return ""
}

// profileForSession 找出会话绑定的能力档：主控会话取团队当前的 Lead 能力档；
// 工作线会话取创建时记在账本里的能力档快照（团队设置后来改了也不套用到
// 已绑定的旧会话）。与团队无关的会话返回 nil。
func (s *Server) profileForSession(kind, sessionID string) *team.TeamMember {
	if sessionID == "" {
		return nil
	}
	if s.TeamStore != nil {
		for _, teamRow := range s.TeamStore.Teams() {
			if lead := teamLeadMember(teamRow); lead != nil && lead.AgentKind == kind && s.sameLeadSession(teamRow, sessionID) {
				return lead
			}
		}
	}
	if s.Creations == nil {
		return nil
	}
	if entry, ok := s.Creations.entryForSession(sessionID); ok && entry.Profile.Agent == kind {
		return profileMember(entry)
	}
	// 懒物化 Agent 的工作线会话按占位 id 登记，重新打开后句柄是物化出的后端
	// id：按别名再找一遍。
	manager := s.acpAgentSet()[kind]
	for _, entry := range s.Creations.profileEntries() {
		if entry.Profile.Agent == kind && sameACPSession(manager, entry.ID, sessionID) {
			return profileMember(entry)
		}
	}
	return nil
}

// profileMember 把创建记录里的能力档快照还原成可下发的成员设置。
func profileMember(entry creationEntry) *team.TeamMember {
	name := "能力档"
	if entry.Title != "" {
		name = strings.TrimPrefix(entry.Title, "团队执行 · ")
	}
	return &team.TeamMember{ID: "profile", AgentKind: entry.Profile.Agent, Model: entry.Profile.Model,
		Effort: entry.Profile.Effort, Name: name, Enabled: true}
}

// restoreProfileSettings 在团队会话被重新打开后补回能力档设置。多数 Agent
// 只在进程内保留模型选择，被空闲回收或网关重启后重新打开的会话回到 Agent
// 默认；不补的话 Lead 回合和工作线任务会静默换回默认模型。失败只记日志：
// 打开会话的请求可能只是查看，派发前的补设置由 createProfileSession 报错。
func (s *Server) restoreProfileSettings(kind string, session *acpruntime.Session) {
	if session == nil {
		return
	}
	member := s.profileForSession(kind, session.ID)
	if member == nil {
		return
	}
	if err := s.applyProfileSettings(member, session.ID); err != nil {
		log.Printf("team 会话 %s 重新打开后未恢复能力档设置（%s）: %v", session.ID, member.Label(), err)
	}
}

// sameACPSession 判断两个 id 是否指向同一会话：懒物化 Agent（zcode、
// workbuddy）的占位 id 在首条消息后物化为后端 sess_ id，两者是同一会话的
// 两个名字。
func sameACPSession(manager *acpruntime.Manager, a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if manager == nil {
		return false
	}
	return manager.CanonicalID(a) == b || manager.CanonicalID(b) == a
}

// sameLeadSession 判断 sessionID 是否就是团队当前的 Lead 控制会话（含别名）。
func (s *Server) sameLeadSession(teamRow *team.Team, sessionID string) bool {
	lead := teamLeadSessionID(teamRow)
	if lead == "" || sessionID == "" {
		return false
	}
	if lead == sessionID {
		return true
	}
	leadMember := teamLeadMember(teamRow)
	if leadMember == nil {
		return false
	}
	return sameACPSession(s.acpAgentSet()[leadMember.AgentKind], lead, sessionID)
}

// teamOwningLeadSession 返回以 sessionID 作为 Lead 控制会话的团队（含别名）。
func (s *Server) teamOwningLeadSession(sessionID string) *team.Team {
	if s.TeamStore == nil || sessionID == "" {
		return nil
	}
	for _, teamRow := range s.TeamStore.Teams() {
		if s.sameLeadSession(teamRow, sessionID) {
			return teamRow
		}
	}
	return nil
}

// retireLeadControlSession 把不再属于任何团队的主控会话移出列表（团队删除
// 后它既不能当团队聊天，也不该在主列表里留一条孤儿行）。Agent 侧记录保留。
func (s *Server) retireLeadControlSession(sessionID string) {
	if sessionID == "" {
		return
	}
	manager := s.lookupACPOwner(sessionID, true).manager
	if manager == nil {
		s.hideSessions(sessionID)
		return
	}
	if _, err := manager.Drop(sessionID, s.hideFunc()); err != nil {
		log.Printf("team 主控会话 %s 移除失败: %v", sessionID, err)
		_, _ = manager.Drop(sessionID, nil)
		s.hideSessions(sessionID)
	}
}

// effortWordFor 把 Agent 侧的思考强度原值反查成网关八档词表里的词；原值本身
// 是词表里的词时原样返回，查不到返回空串（该 Agent 没有对应档位）。
func effortWordFor(manager *acpruntime.Manager, raw string) string {
	if raw == "" {
		return ""
	}
	if manager != nil && manager.EffortMap[raw] != "" {
		return raw
	}
	words := []string{}
	if manager != nil {
		for word, mapped := range manager.EffortMap {
			if mapped == raw {
				words = append(words, word)
			}
		}
	}
	sort.Strings(words)
	if len(words) == 0 {
		return ""
	}
	return words[0]
}

// applyProfileSettings 把能力档的模型与推理强度应用到会话。能力档未指定
// （空串）即「Agent 默认」：对 ACP 会话，空串在 UpdateSettings 里表示「不改」，
// 所以这里换算成该会话建立时 Agent 自报的默认值显式下发，改回默认才能真正
// 恢复；没有记录默认值的旧会话保持现状。错误文案面向团队设置：提示用户更换
// 能力档的模型。
func (s *Server) applyProfileSettings(member *team.TeamMember, sessionID string) error {
	if member == nil {
		return nil
	}
	var err error
	if member.AgentKind == "codex" {
		if member.Model == "" && member.Effort == "" {
			return nil
		}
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
		model, effort := member.Model, member.Effort
		if model == "" || effort == "" {
			if _, defaults := s.Creations.profileFor(sessionID); defaults != nil {
				if model == "" {
					model = defaults.Model
				}
				if effort == "" {
					effort = effortWordFor(manager, defaults.Effort)
				}
			}
		}
		if model == "" && effort == "" {
			return nil
		}
		_, err = manager.UpdateSettings(session, model, effort, nil)
	}
	if err != nil {
		return errors.New("能力档 " + member.Label() + " 的模型设置不可用（" + err.Error() + "），请在团队设置中更换模型或推理强度")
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

// fillAgentModels 补全聊天模型对话框的目录。网关重启后未连接的聊天只有历史
// 句柄，Agent 没有下发模型选项，目录为空，对话框只剩「自定义模型」。打开
// 对话框就是要改设置（保存本来也要连接），所以先连接这个聊天读取真实选项与
// 当前值；桌面端占用或连接失败时借同一 Agent 在线会话或缓存的目录。preview 是
// 页面打开聊天时的预读：只看历史不能启动 Agent，标记 deferred 后直接返回。
func (h *handler) fillAgentModels(kind string, manager *acpruntime.Manager, session *acpruntime.Session, threadID, cwd string, result *jsoncompat.Object, preview bool) {
	hasModels := func(catalog *jsoncompat.Object) bool {
		models, _ := catalog.MustGet("models").(*jsoncompat.Array)
		return models != nil && len(models.Items) > 0
	}
	if hasModels(result) {
		h.server.agentModels.remember(kind, manager, session)
		return
	}
	if preview {
		result.Set("deferred", true)
		return
	}
	if !session.DesktopOwned() {
		attached, err := manager.Attach(threadID, cwd, manager.InitializeTimeout)
		if err == nil {
			if fresh := manager.Catalog(attached, "models", "", nil); hasModels(fresh) {
				h.server.agentModels.remember(kind, manager, attached)
				for _, key := range fresh.Keys() {
					result.Set(key, fresh.MustGet(key))
				}
				return
			}
		} else {
			log.Printf("模型目录读取失败: agent=%s thread=%s: %v", kind, threadID, err)
			result.Set("modelError", "连接聊天失败，模型列表可能不是最新："+acpSessionMessage(err))
		}
	}
	if live := manager.LiveCatalogSession(); live != nil {
		h.server.agentModels.remember(kind, manager, live)
	}
	if cached := h.server.agentModels.get(kind); cached != nil {
		result.Set("models", jsoncompat.Clone(cached.MustGet("models")))
		result.Set("total", cached.MustGet("total"))
	}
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
