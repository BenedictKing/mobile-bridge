package httpd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/team"
)

// taskSession 返回任务结果归属的会话（能力档成员不绑定会话：这是任务自己的
// 工作线会话）。
func taskSession(t *testing.T, detail map[string]any, taskID string) string {
	t.Helper()
	session, _ := taskResultOf(t, teamTaskOf(t, detail, taskID))["sessionId"].(string)
	if session == "" {
		t.Fatalf("任务 %s 的结果缺少会话: %v", taskID, teamTaskOf(t, detail, taskID))
	}
	return session
}

func TestTeamMemberOfflineAndRestore(t *testing.T) {
	dataDir := t.TempDir()
	env := newTeamIntegrationEnv(t, dataDir)
	env.createMemberSession(t, "lead-sess", "主控")
	// dev 与 rev 同模型、同角色：能力档按 Agent + 模型 + 强度 + 角色查重，
	// 两个可派发的同规格成员用不同 Agent 区分（kimi2 是另一组伪 Agent 进程）。
	env.addTeamAgentKind(t, "kimi2")
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member"},{"id":"rev","agent":"kimi2","role":"member"}]`)
	response := env.request(http.MethodPatch, "/api/teams/"+teamID, `{"reviewerId":"rev","version":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("设置默认评审失败: %d %s", response.Code, response.Body.String())
	}

	for _, memberID := range []string{"lead", "rev"} {
		response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/"+memberID, `{"enabled":false,"version":2}`)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("主控或当前默认评审 %s 未交接前不得下线: %d %s", memberID, response.Code, response.Body.String())
		}
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID, `{"reviewerId":"dev","version":2}`)
	if response.Code != http.StatusOK {
		t.Fatalf("交接默认评审失败: %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/rev", `{"enabled":false,"version":3}`)
	if response.Code != http.StatusOK {
		t.Fatalf("交接后下线普通成员失败: %d %s", response.Code, response.Body.String())
	}
	stored := env.store.Team(teamID)
	if len(stored.Members) != 3 || stored.Members[2].Enabled || stored.Members[2].Role != team.RoleMember || stored.ReviewerID != "dev" {
		t.Fatalf("下线应保留成员记录与角色，仅更新 enabled: %+v", stored)
	}

	response = env.request(http.MethodPost, "/api/teams/"+teamID+"/runs", `{"goal":"停用成员不可接新任务","mode":"pipeline","plan":[
		{"id":"offline-task","memberId":"rev","prompt":"不应派发 OFFLINE-TASK","writeLock":"none"}]}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "已停用") {
		t.Fatalf("已下线成员不得接收新任务: %d %s", response.Code, response.Body.String())
	}
	otherRunID := env.createRun(t, teamID, `{"goal":"其他成员继续工作","mode":"pipeline","plan":[
		{"id":"online-task","memberId":"dev","prompt":"其他成员执行 ONLINE-OTHER","writeLock":"none"}]}`)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return env.runDetail(t, teamID, otherRunID)["status"] == "completed"
	}) {
		t.Fatal("成员下线不应阻塞其他成员执行任务")
	}
	if records := readTeamPrompts(t, dataDir); len(records) != 1 || !strings.Contains(records[0].text, "ONLINE-OTHER") {
		t.Fatalf("下线期间只应派发其他成员的任务: %v", records)
	}
	leadSession := taskSession(t, env.runDetail(t, teamID, otherRunID), "online-task")
	if leadSession == stored.LeadSessionID || leadSession == "lead-sess" {
		t.Fatalf("普通成员的任务应在该任务自己的工作线会话里执行，实际 %s", leadSession)
	}

	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/rev", `{"enabled":true,"version":4}`)
	if response.Code != http.StatusOK {
		t.Fatalf("恢复成员上线失败: %d %s", response.Code, response.Body.String())
	}
	restoredRunID := env.createRun(t, teamID, `{"goal":"恢复成员接任务","mode":"pipeline","plan":[
		{"id":"restored-task","memberId":"rev","prompt":"恢复后执行 ONLINE-RESTORED","writeLock":"none"}]}`)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return env.runDetail(t, teamID, restoredRunID)["status"] == "completed"
	}) {
		t.Fatal("恢复上线后成员未能接收任务")
	}
	records := readTeamPrompts(t, dataDir)
	if len(records) != 2 || !strings.Contains(records[1].text, "ONLINE-RESTORED") ||
		records[1].session != taskSession(t, env.runDetail(t, teamID, restoredRunID), "restored-task") {
		t.Fatalf("恢复上线后的任务应派发到它自己的工作线会话: %v", records)
	}
	stored = env.store.Team(teamID)
	if !stored.Members[2].Enabled || stored.Members[2].Role != team.RoleMember || stored.LeadID != "lead" || stored.ReviewerID != "dev" {
		t.Fatalf("下线与恢复不得改变成员身份或团队角色: %+v", stored)
	}
}

func TestTeamMemberOfflineDuringRunParksPendingTask(t *testing.T) {
	dataDir := t.TempDir()
	env := newTeamIntegrationEnv(t, dataDir)
	env.createMemberSession(t, "lead-sess", "主控")
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member"}]`)
	runID := env.createRun(t, teamID, `{"goal":"运行中下线成员","mode":"pipeline","plan":[
		{"id":"first","memberId":"lead","prompt":"在途任务 OFFLINE-MID-RUN HOLDUNTIL:offline-mid","writeLock":"none"},
		{"id":"pending","memberId":"dev","prompt":"下线前不得派发 OFFLINE-MID-PENDING","dependsOn":["first"],"writeLock":"none"}]}`)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return teamTaskOf(t, env.runDetail(t, teamID, runID), "first")["status"] == "running"
	}) {
		t.Fatal("首个任务未进入 running")
	}

	response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", `{"enabled":false,"version":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("运行中下线普通成员失败: %d %s", response.Code, response.Body.String())
	}
	releaseRunTaskTurn(t, env, teamID, runID, "first", "offline-mid")
	if !env.drive(t, teamIntegrationWait, func() bool {
		status := env.runDetail(t, teamID, runID)["status"]
		return status == "waiting_input" || status == "completed" || status == "failed" || status == "stopped"
	}) {
		t.Fatal("运行中下线后的 Run 未在时限内收敛")
	}
	detail := env.runDetail(t, teamID, runID)
	pending := teamTaskOf(t, detail, "pending")
	if detail["status"] != "waiting_input" || pending["status"] != "stopped" || pending["outcome"] != "member_disabled" {
		t.Fatalf("下线成员的未派任务应停靠等待，而不是继续执行: run=%v", detail)
	}
	if records := readTeamPrompts(t, dataDir); promptIndex(records, "OFFLINE-MID-PENDING") >= 0 {
		t.Fatalf("成员下线后不得再派发其任务: %v", records)
	}

	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", `{"enabled":true,"version":2}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重新上线成员失败: %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPost, "/api/teams/"+teamID+"/runs/"+runID+"/resume", `{}`)
	if response.Code != http.StatusOK {
		t.Fatalf("恢复下线停靠的 Run 失败: %d %s", response.Code, response.Body.String())
	}
	if !env.drive(t, teamIntegrationWait, func() bool {
		return env.runDetail(t, teamID, runID)["status"] == "completed"
	}) {
		t.Fatalf("重新上线后 Run 未完成: %v", env.runDetail(t, teamID, runID))
	}
	records := readTeamPrompts(t, dataDir)
	if index := promptIndex(records, "OFFLINE-MID-PENDING"); index < 0 ||
		records[index].session != taskSession(t, env.runDetail(t, teamID, runID), "pending") {
		t.Fatalf("恢复后应把停靠任务派给重新上线的成员: %v", records)
	}
}

// 能力档的资料、角色、能力说明与并发上限可以独立组合更新；部分更新不重置
// 未提交的字段。
func TestTeamProfileCompositeUpdatesAreIndependent(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	env.createMemberSession(t, "lead-sess", "主控")
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member","note":"批量改动"}]`)
	response := env.request(http.MethodPatch, "/api/teams/"+teamID, `{"reviewerId":"lead","version":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("设置主控兼任评审失败: %d %s", response.Code, response.Body.String())
	}

	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev",
		`{"name":"临时评审","role":"reviewer","tags":["代码审查"],"note":"只读审查","maxSessions":2,"enabled":true,"version":2}`)
	if response.Code != http.StatusOK {
		t.Fatalf("组合更新成员失败: %d %s", response.Code, response.Body.String())
	}
	stored := env.store.Team(teamID)
	member := stored.Members[1]
	if stored.LeadID != "lead" || stored.ReviewerID != "lead" || member.Name != "临时评审" ||
		member.Role != team.RoleReviewer || strings.Join(member.Tags, ",") != "代码审查" ||
		member.Note != "只读审查" || member.MaxSessions != 2 || !member.Enabled || member.AgentKind != "kimi" {
		t.Fatalf("成员资料、角色、说明、上限和启停应可独立组合更新: %+v", stored)
	}

	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", `{"name":"执行","role":"member","version":3}`)
	if response.Code != http.StatusOK {
		t.Fatalf("恢复成员资料与角色失败: %d %s", response.Code, response.Body.String())
	}
	stored = env.store.Team(teamID)
	member = stored.Members[1]
	if stored.LeadID != "lead" || stored.ReviewerID != "lead" || member.Name != "执行" ||
		member.Role != team.RoleMember || member.Note != "只读审查" || member.MaxSessions != 2 ||
		strings.Join(member.Tags, ",") != "代码审查" || !member.Enabled {
		t.Fatalf("部分更新不得重置未提交的成员字段或团队分工: %+v", stored)
	}
}

// 能力档的编辑与启停在网关重启后保留；停靠中的 Run 重启后不自动重发，
// 重新上线后 resume 才继续。
func TestTeamProfileEditsAndOfflineSurviveGatewayRestart(t *testing.T) {
	dataDir := t.TempDir()
	env := newTeamIntegrationEnv(t, dataDir)
	env.createMemberSession(t, "lead-sess", "主控")
	// spare 从不被派发：用另一个模型与 rev 区分（能力档查重看 Agent + 模型 +
	// 强度 + 角色）。
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"rev","agent":"kimi","role":"member"},{"id":"spare","agent":"kimi","role":"member","model":"m-spare"}]`)
	response := env.request(http.MethodPatch, "/api/teams/"+teamID, `{"reviewerId":"rev","version":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("设置默认评审失败: %d %s", response.Code, response.Body.String())
	}
	// QUOTAFAIL：该会话首次收到此提示即报额度不足，Run 停靠等待处理。
	runID := env.createRun(t, teamID, `{"goal":"额度停靠后重启","mode":"pipeline","plan":[
		{"id":"review","memberId":"rev","prompt":"重启前评审 RESTART-PROFILE QUOTAFAIL","writeLock":"none"}]}`)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return env.runDetail(t, teamID, runID)["status"] == "waiting_input"
	}) {
		t.Fatal("额度任务未进入 waiting_input")
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/rev",
		`{"note":"额度稳定的评审档","maxSessions":3,"tags":["代码审查"],"version":2}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重启前编辑能力档失败: %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/spare", `{"enabled":false,"version":3}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重启前下线备用成员失败: %d %s", response.Code, response.Body.String())
	}

	env2 := reopenTeamIntegrationEnv(t, dataDir)
	stored := env2.store.Team(teamID)
	if rev := stored.Members[1]; rev.Note != "额度稳定的评审档" || rev.MaxSessions != 3 || strings.Join(rev.Tags, ",") != "代码审查" || !rev.Enabled {
		t.Fatalf("重启后能力档资料丢失: %+v", stored)
	}
	if stored.Members[2].Enabled || stored.ReviewerID != "rev" || stored.LeadSessionID == "" {
		t.Fatalf("重启后启停或团队角色丢失: %+v", stored)
	}
	if status := env2.runDetail(t, teamID, runID)["status"]; status != "waiting_input" {
		t.Fatalf("重启后 Run 应保持 waiting_input: %s", status)
	}
	env2.drive(t, 400*time.Millisecond, func() bool { return false })
	if records := readTeamPrompts(t, dataDir); len(records) != 1 {
		t.Fatalf("重启后的等待态 Run 不得自动重发: %v", records)
	}

	response = env2.request(http.MethodPatch, "/api/teams/"+teamID+"/members/spare", `{"enabled":true,"version":4}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重启后恢复成员上线失败: %d %s", response.Code, response.Body.String())
	}
	response = env2.request(http.MethodPost, "/api/teams/"+teamID+"/runs/"+runID+"/resume", `{}`)
	if response.Code != http.StatusOK {
		t.Fatalf("重启后恢复 Run 失败: %d %s", response.Code, response.Body.String())
	}
	if !env2.drive(t, teamIntegrationWait, func() bool {
		return env2.runDetail(t, teamID, runID)["status"] == "completed"
	}) {
		t.Fatalf("重启后恢复的任务未完成: %v", env2.runDetail(t, teamID, runID))
	}
	records := readTeamPrompts(t, dataDir)
	if len(records) != 2 || records[0].session != records[1].session {
		t.Fatalf("重试应续用该任务的工作线会话: %v", records)
	}
}

// 成员不再绑定会话：带 sessionId 的创建与更新一律拒绝，且不留下部分修改；
// 能力档字段按取值范围校验。
func TestTeamProfileRejectsSessionBindingAndInvalidFields(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	env.createMemberSession(t, "lead-sess", "主控")
	project := "acp:" + hashProject(env.dataDir)
	longNote := strings.Repeat("长", 201)
	creates := []struct {
		name, body, want string
	}{
		{"成员带会话", `{"name":"非法团队","project":"` + project + `","members":[{"id":"lead","agent":"kimi","sessionId":"lead-sess","role":"lead"}]}`, "不再绑定会话"},
		{"缺少项目", `{"name":"非法团队","members":[{"id":"lead","agent":"kimi","role":"lead"}]}`, "项目空间"},
		{"未知 Agent", `{"name":"非法团队","project":"` + project + `","members":[{"id":"lead","agent":"no-such-agent","role":"lead"}]}`, "执行 Agent 无效"},
		{"并发上限越界", `{"name":"非法团队","project":"` + project + `","members":[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member","maxSessions":999}]}`, "并发上限"},
		{"能力说明过长", `{"name":"非法团队","project":"` + project + `","members":[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member","note":"` + longNote + `"}]}`, "能力说明过长"},
		{"成员 ID 重复", `{"name":"非法团队","project":"` + project + `","members":[{"id":"lead","agent":"kimi","role":"lead"},{"id":"lead","agent":"kimi","role":"member"}]}`, "成员 ID 已存在"},
	}
	for _, testCase := range creates {
		t.Run("创建/"+testCase.name, func(t *testing.T) {
			// 绕过测试环境的旧写法换算，让生产校验直接看到原始请求。
			response := featureRequest(env.server, env.token, env.csrf, http.MethodPost, "/api/teams", testCase.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), testCase.want) {
				t.Fatalf("应被拒绝: %d %s", response.Code, response.Body.String())
			}
		})
	}
	if len(env.store.Teams()) != 0 {
		t.Fatalf("被拒绝的创建不得留下团队: %+v", env.store.Teams())
	}

	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member","note":"原说明","maxSessions":2}]`)
	updates := []struct{ name, body, want string }{
		{"换绑会话", `{"sessionId":"lead-sess","version":1}`, "不再绑定会话"},
		{"修改 Agent", `{"agent":"codex","version":1}`, "不可修改"},
		{"并发上限为负", `{"maxSessions":-1,"version":1}`, "并发上限"},
		{"并发上限过大", `{"maxSessions":1000,"version":1}`, "并发上限"},
		{"能力说明过长", `{"note":"` + longNote + `","version":1}`, "能力说明过长"},
	}
	for _, update := range updates {
		t.Run("更新/"+update.name, func(t *testing.T) {
			response := env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", update.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), update.want) {
				t.Fatalf("应被拒绝: %d %s", response.Code, response.Body.String())
			}
		})
	}
	stored := env.store.Team(teamID)
	if dev := stored.Members[1]; stored.Version != 1 || dev.Note != "原说明" || dev.MaxSessions != 2 || dev.Role != team.RoleMember || dev.AgentKind != "kimi" {
		t.Fatalf("非法更新不得留下部分修改: %+v", stored)
	}
}

// 同一能力档的多条独立任务并行执行，各开一个工作线会话；建团只创建 Lead
// 控制会话，成员投影里没有会话。
func TestTeamProfileTasksGetOwnWorkLineSessions(t *testing.T) {
	dataDir := t.TempDir()
	env := newTeamIntegrationEnv(t, dataDir)
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","agent":"kimi","role":"lead"},{"id":"dev","agent":"kimi","role":"member"}]`)
	created := env.store.Team(teamID)
	if created.LeadSessionID == "" || created.ProjectCwd != dataDir {
		t.Fatalf("建团应创建 Lead 控制会话并记录项目目录: %+v", created)
	}
	runID := env.createRun(t, teamID, `{"goal":"同能力档并行","mode":"pipeline","plan":[
		{"id":"p1","memberId":"dev","prompt":"并行任务 PARALLEL-ONE","writeLock":"none"},
		{"id":"p2","memberId":"dev","prompt":"并行任务 PARALLEL-TWO","writeLock":"none"},
		{"id":"p3","memberId":"dev","prompt":"并行任务 PARALLEL-THREE","writeLock":"none"}]}`)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return env.runDetail(t, teamID, runID)["status"] == "completed"
	}) {
		t.Fatalf("并行任务未完成: %v", env.runDetail(t, teamID, runID))
	}
	detail := env.runDetail(t, teamID, runID)
	sessions := map[string]bool{}
	for _, taskID := range []string{"p1", "p2", "p3"} {
		session := taskSession(t, detail, taskID)
		if session == created.LeadSessionID {
			t.Fatalf("成员任务不得挤进 Lead 控制会话: %s", session)
		}
		sessions[session] = true
	}
	if len(sessions) != 3 {
		t.Fatalf("同能力档的三条独立任务应各用一个会话，实际 %v", sessions)
	}
	response := env.request(http.MethodGet, "/api/teams/"+teamID, "")
	if response.Code != http.StatusOK {
		t.Fatalf("读取团队失败: %d %s", response.Code, response.Body.String())
	}
	var projected struct {
		LeadSessionID string `json:"leadSessionId"`
		Members       []struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionId"`
			AgentKind string `json:"agentKind"`
		} `json:"members"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &projected); err != nil {
		t.Fatal(err)
	}
	if projected.LeadSessionID != created.LeadSessionID || len(projected.Members) != 2 {
		t.Fatalf("团队投影应带 Lead 控制会话: %+v", projected)
	}
	for _, member := range projected.Members {
		if member.SessionID != "" || member.AgentKind != "kimi" {
			t.Fatalf("成员是能力档，不应带会话: %+v", member)
		}
	}
}

func TestTeamMemberConcurrentEditRequiresRefreshAndPreservesOtherChanges(t *testing.T) {
	env := newTeamIntegrationEnv(t, t.TempDir())
	lead := env.createMemberSession(t, "lead-sess", "主控")
	dev := env.createMemberSession(t, "dev-sess", "执行")
	rev := env.createMemberSession(t, "rev-sess", "评审")
	// rev 不被派发：用另一个模型与 dev 区分（能力档查重看 Agent + 模型 + 强度 +
	// 角色）。
	teamID := env.createTeamWithMembers(t, `[{"id":"lead","sessionId":"`+lead+`","role":"lead"},{"id":"dev","sessionId":"`+dev+`","role":"member"},{"id":"rev","agent":"kimi","model":"m-rev","role":"member"}]`)
	_ = rev

	response := env.request(http.MethodPatch, "/api/teams/"+teamID, `{"reviewerId":"rev","version":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("第一个客户端设置评审失败: %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", `{"name":"过期名称","version":1}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("持有旧版本的并发修改应返回 409: %d %s", response.Code, response.Body.String())
	}
	stored := env.store.Team(teamID)
	if stored.Version != 2 || stored.ReviewerID != "rev" || stored.Members[1].Name != "" {
		t.Fatalf("版本冲突不得覆盖其他客户端的修改: %+v", stored)
	}
	response = env.request(http.MethodPatch, "/api/teams/"+teamID+"/members/dev", `{"name":"刷新后名称","version":2}`)
	if response.Code != http.StatusOK {
		t.Fatalf("刷新后重试应成功: %d %s", response.Code, response.Body.String())
	}
	stored = env.store.Team(teamID)
	if stored.Version != 3 || stored.ReviewerID != "rev" || stored.Members[1].Name != "刷新后名称" {
		t.Fatalf("刷新后重试应同时保留两个客户端的修改: %+v", stored)
	}
}
