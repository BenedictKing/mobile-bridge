package httpd

// team_profile_guards_test.go 覆盖团队能力档与 Lead 控制会话的防护
// （docs/specs/teams-and-orchestration.md §1）：
//   - 主控会话不能当普通聊天删除（按 id 与懒物化别名匹配），删除团队后才放行；
//   - Lead 能力档设置与控制会话同步：改回「默认」真正恢复、同步失败带回告警、
//     先存档后同步（版本冲突时会话不被改动）、控制会话不在线时下次打开补上；
//   - 重复能力档（Agent + 模型 + 强度 + 角色相同）拒绝添加/改入，编辑自身不算；
//   - 已下线成员不能设为主控或默认评审；
//   - 能力档模型下发失败时回收本次新建的会话，续用的会话不动；
//   - 账本命中续用会话时补回设置（ACP 不在线先打开；重新打开按快照恢复）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/google/uuid"
)

// guardedSettingsAgent 是带模型/思考强度选项的伪 Agent：session/set_config_option
// 记录到 sets.txt；model=m-flaky 在 <dir>/allow-flaky 出现之前一律被 Agent 拒绝
// （模拟目录里有、但供应商暂时不可用的模型）。新进程一律从 m-default / low
// 起步，模拟不持久化会话设置的 Agent——被空闲回收后重新打开即回到默认。
func guardedSettingsAgent(t *testing.T, dir string) []string {
	t.Helper()
	script := `import json,os,sys,uuid
DIR = "` + dir + `"
STATE = {"model": "m-default", "thought_level": "low"}
def record(name, value):
    with open(os.path.join(DIR, name), "a") as fh:
        fh.write(value + "\n")
def options():
    return [
        {"id": "model", "type": "category", "currentValue": STATE["model"],
         "options": [{"value": "m-default"}, {"value": "m-pro"}, {"value": "m-flaky"}]},
        {"id": "thought_level", "type": "category", "currentValue": STATE["thought_level"],
         "options": [{"value": "low"}, {"value": "high"}]},
    ]
for line in sys.stdin:
    m=json.loads(line); method=m.get("method"); ident=m.get("id")
    if method == "initialize":
        result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
    elif method == "session/new":
        result={"sessionId":"set-"+uuid.uuid4().hex[:10],"modes":{"currentModeId":"default","availableModes":[{"id":"default"}]},"configOptions":options()}
    elif method == "session/load":
        result={"sessionId":(m.get("params") or {}).get("sessionId"),"modes":{"currentModeId":"default","availableModes":[{"id":"default"}]},"configOptions":options()}
    elif method == "session/set_config_option":
        params=m.get("params") or {}
        cid=params.get("configId",""); value=params.get("value","")
        record("sets.txt", (params.get("sessionId") or "?")+" "+cid+"="+value)
        if cid=="model" and value=="m-flaky" and not os.path.exists(os.path.join(DIR,"allow-flaky")):
            print(json.dumps({"jsonrpc":"2.0","id":ident,"error":{"code":-32000,"message":"模型暂时不可用"}}),flush=True)
            continue
        if cid in STATE:
            STATE[cid]=value
        result={"configOptions":options()}
    elif method == "session/list":
        result={"sessions":[]}
    elif method == "session/prompt":
        result={"stopReason":"end_turn"}
    else:
        result={}
    print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	path := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"/usr/bin/env", "python3", "-u", path}
}

// addTeamAgentKind 给集成测试网关再挂一种 Agent：另一组 teamAgent 伪进程，共用
// dataDir 的取号锁与记录文件（会话 id 仍全局唯一）。能力档按 Agent + 模型 +
// 强度 + 角色查重后，用例里两个都要被派发（或兼任主控）的同规格成员得用不同
// Agent 区分。
func (e *teamIntegrationEnv) addTeamAgentKind(t *testing.T, kind string) *acpruntime.Manager {
	t.Helper()
	manager := acpruntime.NewCommand(teamAgent(t, e.dataDir))
	manager.Label = "Kimi 2"
	var settleStopped atomic.Bool
	manager.AutoContinue = func(session *acpruntime.Session) {
		if !settleStopped.Load() {
			e.server.QueueSettleACP(kind, session)
		}
	}
	e.server.ACPAgents[kind] = manager
	// 清理按注册的逆序执行：先停 settle 钩子，再关进程（newTeamIntegrationEnv 同款）。
	t.Cleanup(func() { manager.Close() })
	t.Cleanup(func() { settleStopped.Store(true) })
	return manager
}

// attachSettingsAgent 给测试网关挂上 guardedSettingsAgent（agent kind = kimi2）。
func attachSettingsAgent(t *testing.T, env *teamIntegrationEnv) (*acpruntime.Manager, string) {
	t.Helper()
	agentDir := t.TempDir()
	manager := acpruntime.NewCommand(guardedSettingsAgent(t, agentDir))
	manager.Label = "Settings"
	manager.EffortMap = map[string]string{"low": "low", "high": "high"}
	// 生产装配（main.go）给每个 manager 挂创建账本：被回收的会话靠它重新认领。
	manager.Created = acpruntime.LoadCreated(filepath.Join(t.TempDir(), "created-sessions.json"))
	env.server.ACPAgents["kimi2"] = manager
	t.Cleanup(func() { manager.Close() })
	return manager, agentDir
}

func decodeObject(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v %s", err, response.Body.String())
	}
	return value
}

func sessionModel(session *acpruntime.Session) (string, string) {
	snapshot := session.Snapshot()
	model, _ := snapshot.MustGet("model").(string)
	effort, _ := snapshot.MustGet("effort").(string)
	return model, effort
}

func linesContaining(text, needle string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			lines = append(lines, line)
		}
	}
	return lines
}

// ---- 1. 主控会话删除保护 ----

// 主控会话是团队聊天的身份：当普通聊天删掉后 Team.LeadSessionID 悬空、团队聊天
// 失效。删除接口必须拒绝，并提示去团队设置；删除团队后才放行。
func TestSessionDeleteRefusesTeamLeadControlSession(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	// 删除团队后的清理走隐藏账本（main.go 同构装配）。
	env.server.Hidden = LoadHiddenSessions(filepath.Join(env.dataDir, "hidden-sessions.json"))
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID

	response := env.request(http.MethodPost, "/api/sessions/"+lead+"/delete", `{}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("删除主控会话 → %d %s", response.Code, response.Body.String())
	}
	body := decodeObject(t, response)
	if message, _ := body["error"].(string); !strings.Contains(message, "主控") || !strings.Contains(message, "团队设置") {
		t.Fatalf("错误文案应说明是主控会话并指向团队设置: %v", body)
	}
	if current := env.server.TeamStore.Team(teamID); current == nil || current.LeadSessionID != lead {
		t.Fatal("拒绝删除后团队绑定不得改变")
	}
	if env.server.hiddenSession(lead) || env.manager.Get(lead) == nil {
		t.Fatal("拒绝删除时会话不得被隐藏或关闭")
	}

	// 轮换出去的旧主控会话只是普通聊天：可以删除。
	rotated := env.leadContext(t, teamID, `{"id":"`+uuid.NewString()+`","action":"new","version":`+
		jsonUint(env.server.TeamStore.Team(teamID).Version)+`,"expectedSessionId":"`+lead+`"}`)
	if rotated.SessionID == lead {
		t.Fatalf("/new 未轮换主控会话: %q", rotated.SessionID)
	}
	if response := env.request(http.MethodPost, "/api/sessions/"+lead+"/delete", `{}`); response.Code != http.StatusOK {
		t.Fatalf("删除旧主控会话 → %d %s", response.Code, response.Body.String())
	}

	// 删除团队：主控会话随之清理（隐藏），不再受保护。
	if response := env.request(http.MethodDelete, "/api/teams/"+teamID, `{}`); response.Code != http.StatusOK {
		t.Fatalf("删除团队 → %d %s", response.Code, response.Body.String())
	}
	if env.server.TeamStore.Team(teamID) != nil {
		t.Fatal("团队未删除")
	}
	if !env.server.hiddenSession(rotated.SessionID) {
		t.Fatal("删除团队后主控会话应一并移出列表")
	}
	response = env.request(http.MethodPost, "/api/sessions/"+rotated.SessionID+"/delete", `{}`)
	if response.Code == http.StatusConflict && strings.Contains(response.Body.String(), "主控") {
		t.Fatalf("团队删除后仍拒绝清理主控会话: %d %s", response.Code, response.Body.String())
	}
}

// 固定创建键（项目默认团队、带请求 id 的建团重放）在团队删除后重建时不能
// 再指向那个已随团队移出列表的主控会话：重新创建一个可用的控制会话。
func TestRecreatedTeamGetsFreshLeadControlSession(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	env.server.Hidden = LoadHiddenSessions(filepath.Join(env.dataDir, "hidden-sessions.json"))
	env.ensureProjectAnchor(t)
	requestID := uuid.NewString()
	body := `{"id":"` + requestID + `","name":"默认团队","members":[{"id":"lead","agent":"kimi","role":"lead"}]}`
	response := env.request(http.MethodPost, "/api/teams", body)
	if response.Code != http.StatusOK {
		t.Fatalf("建团 → %d %s", response.Code, response.Body.String())
	}
	first := env.server.TeamStore.Team(requestID).LeadSessionID
	if response := env.request(http.MethodDelete, "/api/teams/"+requestID, `{}`); response.Code != http.StatusOK {
		t.Fatalf("删除团队 → %d %s", response.Code, response.Body.String())
	}
	if !env.server.hiddenSession(first) {
		t.Fatal("前置：主控会话应已随团队移出列表")
	}

	response = env.request(http.MethodPost, "/api/teams", body)
	if response.Code != http.StatusOK {
		t.Fatalf("重建团队 → %d %s", response.Code, response.Body.String())
	}
	second := env.server.TeamStore.Team(requestID).LeadSessionID
	if second == "" || second == first {
		t.Fatalf("重建后的主控会话 %q 仍是被隐藏的旧会话 %q", second, first)
	}
	if env.server.hiddenSession(second) {
		t.Fatalf("重建后的主控会话 %q 不可用", second)
	}
	if resolution := env.server.resolveACP(second); resolution.session == nil {
		t.Fatalf("重建后的主控会话打不开: %v", resolution.err)
	}
}

// 懒物化 Agent（zcode）的主控会话：团队绑定的是占位 id，列表行是物化后的后端
// id。按后端 id 删除同样要被拒绝。
func TestSessionDeleteRefusesLeadSessionAlias(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	materialized := "sess_materialized-lead"
	env.manager.Canonical = func(id string) string {
		if id == lead {
			return materialized
		}
		return ""
	}
	response := env.request(http.MethodPost, "/api/sessions/"+materialized+"/delete", `{}`)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "主控") {
		t.Fatalf("按物化 id 删除主控会话 → %d %s", response.Code, response.Body.String())
	}
}

// ---- 2. Lead 能力档设置与控制会话同步 ----

// 改回「默认」必须真正恢复成 Agent 默认：空串不代表「保持原设置」。
func TestLeadProfileResetToDefaultRestoresSessionSettings(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t,
		`[{"id":"lead-2","agent":"kimi2","model":"m-pro","effort":"high","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	if model, effort := sessionModel(manager.Get(lead)); model != "m-pro" || effort != "high" {
		t.Fatalf("前置：主控会话应为 m-pro/high，实际 %s/%s", model, effort)
	}

	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead-2",
		`{"version":`+jsonUint(env.server.TeamStore.Team(teamID).Version)+`,"model":"","effort":""}`)
	if response.Code != http.StatusOK {
		t.Fatalf("改回默认 → %d %s", response.Code, response.Body.String())
	}
	if _, hasWarning := decodeObject(t, response)["warning"]; hasWarning {
		t.Fatalf("恢复默认不应带告警: %s", response.Body.String())
	}
	if model, effort := sessionModel(manager.Get(lead)); model != "m-default" || effort != "low" {
		t.Fatalf("改回默认后主控会话仍是 %s/%s", model, effort)
	}
	sets := recordedFile(agentDir, "sets.txt")
	if len(linesContaining(sets, lead+" model=m-default")) != 1 || len(linesContaining(sets, lead+" thought_level=low")) != 1 {
		t.Fatalf("未向主控会话下发默认设置: %q", sets)
	}
}

// 同步失败不能只打日志仍回 200：设置已保存，响应带 warning；同一份设置再次
// 保存会重新同步（重试路径）。
func TestLeadProfileSyncFailureReturnsWarningAndRetryable(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead-2","agent":"kimi2","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID

	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead-2",
		`{"version":`+jsonUint(env.server.TeamStore.Team(teamID).Version)+`,"model":"m-flaky","effort":"high"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("保存能力档 → %d %s", response.Code, response.Body.String())
	}
	body := decodeObject(t, response)
	warning, _ := body["warning"].(string)
	if !strings.Contains(warning, "未同步") || !strings.Contains(warning, "m-flaky") || !strings.Contains(warning, "重试") {
		t.Fatalf("同步失败应返回可重试的告警，实际 %q", warning)
	}
	if saved := env.server.TeamStore.Team(teamID); saved.Members[0].Model != "m-flaky" {
		t.Fatalf("能力档应已保存: %+v", saved.Members[0])
	}
	if model, _ := sessionModel(manager.Get(lead)); model != "m-default" {
		t.Fatalf("同步失败不应部分改动会话: %s", model)
	}

	// 供应商恢复后，把同一份设置再存一次即重新同步。
	if err := os.WriteFile(filepath.Join(agentDir, "allow-flaky"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead-2",
		`{"version":`+jsonUint(env.server.TeamStore.Team(teamID).Version)+`,"model":"m-flaky","effort":"high"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重试同步 → %d %s", response.Code, response.Body.String())
	}
	if _, hasWarning := decodeObject(t, response)["warning"]; hasWarning {
		t.Fatalf("重试成功后不应再带告警: %s", response.Body.String())
	}
	if model, effort := sessionModel(manager.Get(lead)); model != "m-flaky" || effort != "high" {
		t.Fatalf("重试后主控会话仍为 %s/%s", model, effort)
	}
}

// 先存档再同步：版本冲突（409）时团队和能力档都没变，控制会话也不能被改动。
func TestLeadProfileSaveConflictLeavesControlSessionUntouched(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead-2","agent":"kimi2","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	stale := jsonUint(env.server.TeamStore.Team(teamID).Version + 7)

	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead-2",
		`{"version":`+stale+`,"model":"m-pro","effort":"high"}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("过期版本 → %d %s", response.Code, response.Body.String())
	}
	if model, effort := sessionModel(manager.Get(lead)); model != "m-default" || effort != "low" {
		t.Fatalf("存档被拒时控制会话被提前改动: %s/%s", model, effort)
	}
	if sets := recordedFile(agentDir, "sets.txt"); strings.Contains(sets, lead+" model=m-pro") {
		t.Fatalf("存档被拒时不应下发设置: %q", sets)
	}
	if saved := env.server.TeamStore.Team(teamID); saved.Members[0].Model != "" {
		t.Fatalf("能力档不应被保存: %+v", saved.Members[0])
	}
}

// 控制会话被空闲回收后修改 Lead 能力档：设置请求不拉起进程，下次打开会话时
// 按最新能力档补上，Lead 不会带着旧模型执行。
func TestLeadProfileAppliesWhenControlSessionReopens(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead-2","agent":"kimi2","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	manager.SweepIdle(0)
	if manager.Get(lead) != nil {
		t.Fatal("前置：主控会话应已被回收")
	}

	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead-2",
		`{"version":`+jsonUint(env.server.TeamStore.Team(teamID).Version)+`,"model":"m-pro","effort":"high"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("保存能力档 → %d %s", response.Code, response.Body.String())
	}
	if _, hasWarning := decodeObject(t, response)["warning"]; hasWarning {
		t.Fatalf("控制会话不在线不应告警: %s", response.Body.String())
	}
	if manager.Get(lead) != nil {
		t.Fatal("设置请求不应为主控拉起 Agent 进程")
	}

	resolution := env.server.resolveACP(lead)
	if resolution.session == nil {
		t.Fatalf("重新打开主控会话失败: %v", resolution.err)
	}
	if model, effort := sessionModel(resolution.session); model != "m-pro" || effort != "high" {
		t.Fatalf("重新打开后主控会话为 %s/%s，未按最新能力档恢复", model, effort)
	}
	if sets := recordedFile(agentDir, "sets.txt"); len(linesContaining(sets, lead+" model=m-pro")) != 1 {
		t.Fatalf("重新打开时应补一次设置: %q", sets)
	}
}

// ---- 3. 重复能力档 ----

// Agent + 模型 + 强度 + 角色相同即重复：添加被拒并说明原因；编辑自身不算。
func TestMemberAddRejectsDuplicateProfile(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	version := func() string { return jsonUint(env.server.TeamStore.Team(teamID).Version) }

	add := func(member string) *httptest.ResponseRecorder {
		return env.request(http.MethodPost, "/api/teams/"+teamID+"/members", member)
	}
	if response := add(`{"id":"dev-a","agent":"kimi","role":"member","version":` + version() + `}`); response.Code != http.StatusOK {
		t.Fatalf("添加首个能力档 → %d %s", response.Code, response.Body.String())
	}
	response := add(`{"id":"dev-b","agent":"kimi","role":"member","version":` + version() + `}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "「Kimi」") {
		t.Fatalf("重复能力档 → %d %s", response.Code, response.Body.String())
	}
	if members := env.server.TeamStore.Team(teamID).Members; len(members) != 2 {
		t.Fatalf("重复能力档不得入库: %d 名成员", len(members))
	}
	// 角色不同是另一档。
	if response := add(`{"id":"dev-c","agent":"kimi","role":"reviewer","version":` + version() + `}`); response.Code != http.StatusOK {
		t.Fatalf("角色不同应允许 → %d %s", response.Code, response.Body.String())
	}
	// 把 dev-c 改成与 dev-a 相同 → 拒绝。
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev-c",
		`{"version":`+version()+`,"role":"member"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "「Kimi」") {
		t.Fatalf("改入重复能力档 → %d %s", response.Code, response.Body.String())
	}
	// 编辑自身（改名、标签）不算重复。
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev-a",
		`{"version":`+version()+`,"name":"改名","tags":["后端"]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("编辑自身 → %d %s", response.Code, response.Body.String())
	}
}

// 建团请求里的成员列表同样不能带重复能力档。
func TestTeamCreateRejectsDuplicateProfiles(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	env.ensureProjectAnchor(t)
	response := env.request(http.MethodPost, "/api/teams",
		`{"name":"重复档","members":[{"id":"lead","agent":"kimi","role":"lead"},`+
			`{"id":"dev-a","agent":"kimi","role":"member"},{"id":"dev-b","agent":"kimi","role":"member","model":"  "}]}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "「Kimi」") {
		t.Fatalf("建团带重复能力档 → %d %s", response.Code, response.Body.String())
	}
}

// ---- 4. 已下线成员不能当主控 ----

func TestDisabledMemberCannotBecomeLeadOrReviewer(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	teamID := env.createTeamWithMembers(t,
		`[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member"}]`)
	version := func() string { return jsonUint(env.server.TeamStore.Team(teamID).Version) }
	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev",
		`{"enabled":false,"version":`+version()+`}`)
	if response.Code != http.StatusOK {
		t.Fatalf("下线成员 → %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID, `{"version":`+version()+`,"leadId":"dev"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "下线") {
		t.Fatalf("下线成员设为主控 → %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID, `{"version":`+version()+`,"reviewerId":"dev"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "下线") {
		t.Fatalf("下线成员设为默认评审 → %d %s", response.Code, response.Body.String())
	}
	// 当前主控不能被下线（既有防线，回归保护）。
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/lead",
		`{"version":`+version()+`,"enabled":false}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("下线当前主控 → %d %s", response.Code, response.Body.String())
	}
	if current := env.server.TeamStore.Team(teamID); current.LeadID != "lead" {
		t.Fatalf("主控被改动: %+v", current.LeadID)
	}
	// 建团时指定的主控同样必须在线。
	env.ensureProjectAnchor(t)
	response = env.request(http.MethodPost, "/api/teams",
		`{"name":"下线主控","members":[{"id":"lead","agent":"kimi","role":"lead","enabled":false}],"leadId":"lead"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "下线") {
		t.Fatalf("下线成员建团为主控 → %d %s", response.Code, response.Body.String())
	}
}

// ---- 5. 模型下发失败回收新建会话 ----

// 能力档声明的模型不可用：创建失败，且本次新建的会话被关闭、隐藏、创建账本
// 不留记录（重试会新建而不是复用一个带错模型的会话）。
func TestProfileSessionDiscardedWhenSettingsFail(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, _ := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	cwd := t.TempDir()
	provisioner := &teamExecutionSessionProvisioner{server: env.server}
	member := &team.TeamMember{ID: "dev", AgentKind: "kimi2", Model: "m-bad", Effort: "high",
		Name: "开发", Role: team.RoleMember, Enabled: true}

	_, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err == nil || !strings.Contains(err.Error(), "模型设置不可用") {
		t.Fatalf("模型不可用应创建失败，实际 err=%v", err)
	}
	for _, session := range manager.Active() {
		if session.Cwd == cwd {
			t.Fatalf("下发失败后留下孤儿会话 %s", session.ID)
		}
	}
	for _, entry := range env.server.Creations.entries {
		if entry.Project == "team-execution:"+teamID {
			t.Fatalf("下发失败后创建账本仍留记录: %+v", entry)
		}
	}

	// 换成可用模型后重试：新建会话并带上设置；同一工作线再次请求只是续用，
	// 续用的会话不会被关闭。
	member.Model = "m-pro"
	id, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err != nil {
		t.Fatalf("重试创建失败: %v", err)
	}
	if model, effort := sessionModel(manager.Get(id)); model != "m-pro" || effort != "high" {
		t.Fatalf("重试创建的会话设置为 %s/%s", model, effort)
	}
	again, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err != nil || again != id {
		t.Fatalf("续用应返回同一会话: %q %v", again, err)
	}
	if manager.Get(id) == nil {
		t.Fatal("续用的会话被关闭")
	}
}

// Lead 控制会话同理：建团时模型不可用则建团失败，不留主控会话。
func TestLeadControlSessionDiscardedWhenSettingsFail(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, _ := attachSettingsAgent(t, env)
	response := env.request(http.MethodPost, "/api/teams",
		`{"name":"模型不可用的团队","members":[{"id":"lead-2","agent":"kimi2","model":"m-bad","role":"lead"}]}`)
	if response.Code == http.StatusOK {
		t.Fatalf("模型不可用不应建成团队: %d %s", response.Code, response.Body.String())
	}
	if len(env.server.TeamStore.Teams()) != 0 {
		t.Fatal("建团失败不得留下团队")
	}
	if live := manager.Active(); len(live) != 0 {
		t.Fatalf("建团失败留下主控会话: %d 个", len(live))
	}
}

// ---- A. 账本命中续用会话时补回设置 ----

// 工作线会话被空闲回收后同一条工作线再次派发：账本命中原会话，此时会话不
// 在线——必须先打开再补回能力档设置，不能带着 Agent 默认模型执行。
func TestProfileSessionReappliesSettingsAfterIdleSweep(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	cwd := t.TempDir()
	provisioner := &teamExecutionSessionProvisioner{server: env.server}
	member := &team.TeamMember{ID: "dev", AgentKind: "kimi2", Model: "m-pro", Effort: "high",
		Name: "开发", Role: team.RoleMember, Enabled: true}
	id, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err != nil {
		t.Fatal(err)
	}
	manager.SweepIdle(0)
	if manager.Get(id) != nil {
		t.Fatal("前置：会话应已被回收")
	}
	before := len(recordedFileLines(agentDir, "sets.txt"))

	again, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err != nil || again != id {
		t.Fatalf("续用应返回原会话: %q %v", again, err)
	}
	session := manager.Get(id)
	if session == nil {
		t.Fatal("续用时会话仍不在线")
	}
	if model, effort := sessionModel(session); model != "m-pro" || effort != "high" {
		t.Fatalf("续用的会话为 %s/%s，设置在回收后丢失", model, effort)
	}
	if added := len(recordedFileLines(agentDir, "sets.txt")) - before; added < 2 {
		t.Fatalf("续用时应补回模型与强度设置，实际新增 %d 条", added)
	}
}

// 会话因任何原因被重新打开（重启、空闲回收、桌面端占用后交还）：主控按团队
// 当前 Lead 能力档、工作线按创建时的能力档快照补回设置。团队设置后来改了，
// 旧工作线会话仍按绑定时的设置执行（跨 Run 续用由匹配规则把关）。
func TestReopenRestoresProfileSessionSettings(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	manager, agentDir := attachSettingsAgent(t, env)
	teamID := env.createTeamWithMembers(t,
		`[{"id":"lead-2","agent":"kimi2","model":"m-pro","effort":"high","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	cwd := t.TempDir()
	provisioner := &teamExecutionSessionProvisioner{server: env.server}
	member := &team.TeamMember{ID: "dev", AgentKind: "kimi2", Model: "m-pro", Effort: "low",
		Name: "开发", Role: team.RoleMember, Enabled: true}
	work, err := provisioner.EnsureExecutionSession(teamID, "th_dev_t1", member, cwd)
	if err != nil {
		t.Fatal(err)
	}
	// 工作线建好后团队把该档改成了别的模型：旧工作线会话保持绑定时的设置。
	member.Model = "m-flaky"
	manager.SweepIdle(0)

	for _, id := range []string{lead, work} {
		resolution := env.server.resolveACP(id)
		if resolution.session == nil {
			t.Fatalf("重新打开 %s 失败: %v", id, resolution.err)
		}
		if model, effort := sessionModel(resolution.session); model != "m-pro" {
			t.Fatalf("重新打开 %s 后模型为 %s（强度 %s），未恢复能力档设置", id, model, effort)
		}
		if id == work {
			if _, effort := sessionModel(resolution.session); effort != "low" {
				t.Fatalf("工作线会话应按创建快照恢复强度 low，实际 %s", effort)
			}
		}
	}
	if sets := recordedFile(agentDir, "sets.txt"); strings.Contains(sets, "model=m-flaky") {
		t.Fatalf("旧工作线会话不得套用团队后来改的模型: %q", sets)
	}

	// 懒物化 Agent（zcode）：工作线会话按占位 id 登记，重新打开后句柄是物化出
	// 的后端 id，同样要按别名找到能力档快照。
	materialized := "sess_materialized-work"
	manager.Canonical = func(id string) string {
		if id == work {
			return materialized
		}
		return ""
	}
	manager.Created.Remember(manager.Kind, materialized, cwd, "工作线", 1)
	manager.SweepIdle(0)
	aliasBefore := len(recordedFileLines(agentDir, "sets.txt"))
	aliasResolution := env.server.resolveACP(materialized)
	if aliasResolution.session == nil {
		t.Fatalf("按物化 id 重新打开工作线会话失败: %v", aliasResolution.err)
	}
	if model, effort := sessionModel(aliasResolution.session); model != "m-pro" || effort != "low" {
		t.Fatalf("按物化 id 重新打开后为 %s/%s，未恢复能力档设置", model, effort)
	}
	// 重新打开的进程从默认 m-default/low 起步：模型要补发，强度 low 本就是默认。
	if added := len(recordedFileLines(agentDir, "sets.txt")) - aliasBefore; added != 1 {
		t.Fatalf("按物化 id 重新打开时应补发模型设置，实际新增 %d 条", added)
	}

	// 与团队无关的会话重新打开时不碰设置。
	plain, err := manager.Create("plain-session", t.TempDir(), "普通聊天", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	before := len(recordedFileLines(agentDir, "sets.txt"))
	manager.SweepIdle(0)
	if resolution := env.server.resolveACP(plain.ID); resolution.session == nil {
		t.Fatalf("重新打开普通会话失败: %v", resolution.err)
	}
	if added := len(recordedFileLines(agentDir, "sets.txt")) - before; added != 0 {
		t.Fatalf("普通会话重新打开不应下发设置，新增 %d 条", added)
	}
}

// ---- B. 懒物化主控会话身份 ----

// zcode 物化后列表行改用后端 sess_ id：团队投影要带上别名，按别名打开的
// 会话仍是团队聊天（后端团队身份判定同样按别名认）。
func TestTeamProjectionCarriesLeadSessionAliases(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"}]`)
	lead := env.server.TeamStore.Team(teamID).LeadSessionID
	materialized := "sess_materialized-lead"
	env.manager.Canonical = func(id string) string {
		if id == lead {
			return materialized
		}
		return ""
	}
	response := env.request(http.MethodGet, "/api/teams", "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/teams → %d %s", response.Code, response.Body.String())
	}
	var list struct {
		Teams []struct {
			ID                 string   `json:"id"`
			LeadSessionID      string   `json:"leadSessionId"`
			LeadSessionAliases []string `json:"leadSessionAliases"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Teams) != 1 {
		t.Fatalf("团队列表解析失败: %v %s", err, response.Body.String())
	}
	if list.Teams[0].LeadSessionID != lead {
		t.Fatalf("leadSessionId = %q", list.Teams[0].LeadSessionID)
	}
	if !containsString(list.Teams[0].LeadSessionAliases, materialized) {
		t.Fatalf("leadSessionAliases 未带物化 id: %v", list.Teams[0].LeadSessionAliases)
	}

	handler := &handler{server: env.server}
	for _, teamIDArg := range []string{teamID, ""} {
		matched, err := handler.teamConversation(materialized, teamIDArg)
		if err != nil || matched == nil || matched.ID != teamID {
			t.Fatalf("按物化 id（teamId=%q）识别团队聊天: team=%v err=%v", teamIDArg, matched, err)
		}
	}
	if _, err := handler.teamConversation("sess_unrelated", teamID); err == nil {
		t.Fatal("无关会话被当成团队聊天")
	}
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
