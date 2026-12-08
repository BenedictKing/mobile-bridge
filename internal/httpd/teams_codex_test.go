//go:build !windows

package httpd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
)

func TestTeamCodexMemberLifecycle(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	const newThread = "7aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	f.env.bridge.Executable = codexMigrationAppServer(t, newThread)
	env := newTeamIntegrationEnv(t, t.TempDir())
	env.server.Codex, env.server.Store = f.env.bridge, f.env.server.Store
	leadSession := env.createMemberSessionIn(t, "lead-sess", f.cwd, "Lead")
	projectList := env.request(http.MethodGet, "/api/projects", "")
	var projects struct {
		CodexTeamMemberSupported bool `json:"codexTeamMemberSupported"`
		Projects                 []struct{ Key, Cwd string }
	}
	if err := json.Unmarshal(projectList.Body.Bytes(), &projects); err != nil {
		t.Fatal(err)
	}
	project := ""
	for _, row := range projects.Projects {
		if row.Cwd == f.cwd {
			project = row.Key
		}
	}
	if !projects.CodexTeamMemberSupported || project == "" {
		t.Fatalf("Codex candidate or project missing: %s", projectList.Body)
	}
	created := env.request(http.MethodPost, "/api/teams", fmt.Sprintf(
		`{"name":"Codex workers","project":%q,"members":[{"id":"lead","sessionId":%q,"role":"lead"}]}`, project, leadSession))
	if created.Code != http.StatusOK {
		t.Fatalf("create team: %d %s", created.Code, created.Body)
	}
	var teamRow struct {
		ID      string
		Version uint64
	}
	if err := json.Unmarshal(created.Body.Bytes(), &teamRow); err != nil {
		t.Fatal(err)
	}
	base := "/api/teams/" + teamRow.ID
	for _, role := range []string{"lead", "reviewer", "advisor"} {
		response := env.request(http.MethodPost, base+"/members", fmt.Sprintf(
			`{"id":"codex","agent":"codex","role":%q,"version":%d}`, role, teamRow.Version))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), codexTeamMemberOnly) {
			t.Fatalf("unsupported role %s: %d %s", role, response.Code, response.Body)
		}
	}
	add := env.request(http.MethodPost, base+"/members", fmt.Sprintf(
		`{"id":"codex","agent":"codex","role":"member","version":%d}`, teamRow.Version))
	// 成员是能力档：加成员不建线程，Codex 线程在派发时按工作线创建。
	if add.Code != http.StatusOK || strings.Contains(add.Body.String(), newThread) {
		t.Fatalf("add Codex: %d %s", add.Code, add.Body)
	}
	if err := json.Unmarshal(add.Body.Bytes(), &teamRow); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"leadId", "reviewerId"} {
		response := env.request(http.MethodPatch, base, fmt.Sprintf(`{%q:"codex","version":%d}`, field, teamRow.Version))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), codexTeamMemberOnly) {
			t.Fatalf("promote via %s: %d %s", field, response.Code, response.Body)
		}
	}
	body := `{"goal":"Codex member","mode":"pipeline","plan":[{"id":"work","memberId":"codex","prompt":"相同任务文字","writeLock":"none"}]}`
	first := env.createRun(t, teamRow.ID, body)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return teamTaskOf(t, env.runDetail(t, teamRow.ID, first), "work")["status"] == "completed"
	}) {
		t.Fatalf("Codex member never completed: %v", env.runDetail(t, teamRow.ID, first))
	}
	result := taskResultOf(t, teamTaskOf(t, env.runDetail(t, teamRow.ID, first), "work"))
	if result["turnId"] != "new-turn" || result["sessionId"] != newThread || result["result"] != "Codex 任务结果" {
		t.Fatalf("wrong Codex result: %v", result)
	}
	// 线程按工作线创建并绑定团队；执行一次任务只恢复一次线程（不额外抢写者）。
	entry := env.server.Creations.teamCodexTarget(newThread)
	if entry == nil || entry.TeamID != teamRow.ID || entry.ProjectCwd != f.cwd || f.resumes.Load() != 1 {
		t.Fatalf("work-line thread lost its binding or acquired extra writers: resumes=%d %+v", f.resumes.Load(), entry)
	}

	f.holdNewTurn.Store(true)
	second := env.createRun(t, teamRow.ID, body)
	if !env.drive(t, teamIntegrationWait, func() bool {
		return teamTaskOf(t, env.runDetail(t, teamRow.ID, second), "work")["status"] == "running"
	}) {
		t.Fatalf("same-text task was not assigned to a new running turn: %v", env.runDetail(t, teamRow.ID, second))
	}
	response := env.request(http.MethodPost, base+"/runs/"+second+"/cancel", "{}")
	if response.Code != http.StatusOK || f.interrupted.Load() != "held-turn-2" {
		t.Fatalf("cancel did not interrupt the right turn: %d %s turn=%v", response.Code, response.Body, f.interrupted.Load())
	}

	reopened := newTeamIntegrationEnv(t, env.dataDir)
	reopened.server.Codex = codex.New(f.env.bridge.Home, "")
	t.Cleanup(reopened.server.Codex.Close)
	reopened.server.RegisterCodexCLIThreads()
	recovered := reopened.server.teamCodexSession(newThread)
	if recovered == nil || recovered.ProjectCwd != f.cwd {
		t.Fatal("Codex member routing did not survive gateway restart")
	}
}
