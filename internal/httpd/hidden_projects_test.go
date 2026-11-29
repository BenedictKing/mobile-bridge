package httpd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestHiddenProjectsLoadsLegacyLedgerAndPersistsHiddenAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hidden-projects.json")
	if err := os.WriteFile(path, []byte(`["/legacy/", {"cwd":"/stamped","hiddenAt":42}, "/legacy"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.UnixMilli(1_000_000)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	ledger := LoadHiddenProjects(path)
	if got := ledger.snapshot(); len(got) != 2 || got["/legacy"] != 1_000_000 || got["/stamped"] != 42 {
		t.Fatalf("snapshot=%v，旧条目应取账本 mtime、新条目保留 hiddenAt 并去重", got)
	}
	ledger.now = func() time.Time { return time.UnixMilli(77) }
	if _, err := ledger.hide("/fresh"); err != nil {
		t.Fatal(err)
	}
	if restored, err := ledger.restore("/legacy/"); err != nil || !restored {
		t.Fatalf("restore=%v err=%v", restored, err)
	}
	if restored, _ := ledger.restore("/legacy"); restored {
		t.Fatal("重复恢复不应再报告移除")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []hiddenProjectRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatalf("账本应写成对象数组: %v (%s)", err, raw)
	}
	want := []hiddenProjectRecord{{Cwd: "/stamped", HiddenAt: 42}, {Cwd: "/fresh", HiddenAt: 77}}
	if !slices.Equal(records, want) {
		t.Fatalf("records=%v want=%v", records, want)
	}
}

func TestProjectsReviveWhenNonEmptyCodexChatStartsAfterHide(t *testing.T) {
	server, db := discoveryFixture(t)
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN created_at_ms INTEGER`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN first_user_message TEXT`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE threads SET created_at_ms = 500, first_user_message = '旧消息'`); err != nil {
		t.Fatal(err)
	}
	server.HiddenProjects = LoadHiddenProjects(filepath.Join(t.TempDir(), "hidden-projects.json"))
	server.HiddenProjects.now = func() time.Time { return time.UnixMilli(1000) }
	if _, err := server.HiddenProjects.hide("/work"); err != nil {
		t.Fatal(err)
	}
	insert := func(id string, created int, message string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO threads (id,name,title,cwd,updated_at,archived,originator,source,created_at_ms,first_user_message)
			VALUES (?,?,?,'/work',30,0,'Codex Desktop','desktop',?,?)`, id, id, id, created, message); err != nil {
			t.Fatal(err)
		}
	}
	insert("empty-new", 2000, "")
	if cwds := projectCwds(getProjects(t, server)); slices.Contains(cwds, "/work") {
		t.Fatalf("隐藏前的旧会话或隐藏后的空会话不应恢复项目: %v", cwds)
	}
	insert("real-new", 3000, "开始干活")
	if cwds := projectCwds(getProjects(t, server)); !slices.Contains(cwds, "/work") {
		t.Fatalf("隐藏后新建的非空会话应恢复项目: %v", cwds)
	}
	if server.HiddenProjects.hidden("/work") {
		t.Fatal("恢复后仍在隐藏账本中")
	}
}

func TestSessionListRevivesACPProjectAndReportsHiddenCwds(t *testing.T) {
	manager := acpruntime.NewCommand(fakeACPAgent(t, "/work"))
	defer manager.Close()
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
	path := filepath.Join(t.TempDir(), "hidden-projects.json")
	// fake agent 的会话 updatedAt=1：早于 hiddenAt=5 的不恢复，晚于 hiddenAt=0 的恢复。
	if err := os.WriteFile(path, []byte(`[{"cwd":"/work","hiddenAt":5},{"cwd":"/other","hiddenAt":0}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	server.HiddenProjects = LoadHiddenProjects(path)
	list := func() []string {
		t.Helper()
		response := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions", "")
		var body struct {
			HiddenCwds []string `json:"hiddenCwds"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
			t.Fatalf("sessions status=%d body=%s", response.Code, response.Body.String())
		}
		return body.HiddenCwds
	}
	if got := list(); !slices.Equal(got, []string{"/work", "/other"}) {
		t.Fatalf("hiddenCwds=%v，早于隐藏时间的活动不应恢复", got)
	}
	server.HiddenProjects.mu.Lock()
	server.HiddenProjects.cwds["/work"] = 0
	server.HiddenProjects.mu.Unlock()
	if got := list(); !slices.Equal(got, []string{"/other"}) {
		t.Fatalf("hiddenCwds=%v，隐藏后的 ACP 会话活动应恢复项目", got)
	}
}

func TestProjectListFoldsSubdirectoryIntoDesktopProjectRoot(t *testing.T) {
	server, db := discoveryFixture(t)
	server.CodexHome = server.Store.Home
	state := `{"local-projects":{"p1":{"name":"Mobile Bridge","rootPaths":["/work"]}}}`
	if err := os.WriteFile(filepath.Join(server.CodexHome, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO threads (id,name,title,cwd,updated_at,archived,originator,source)
		VALUES ('sub-1','Sub','Sub','/work/refs',40,0,'Codex Desktop','desktop')`); err != nil {
		t.Fatal(err)
	}
	manager := acpruntime.NewCommand(fakeACPAgent(t, "/work/refs/nested"))
	defer manager.Close()
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}

	list := getProjects(t, server)
	projects, _ := list.MustGet("projects").(*jsoncompat.Array)
	if cwds := projectCwds(list); len(cwds) != 1 || cwds[0] != "/work" {
		t.Fatalf("子目录会话应归并到项目根，实际 %v（%s）", cwds, jsoncompat.EncodeCompact(projects))
	}
	project, _ := projects.Items[0].(*jsoncompat.Object)
	if name, _ := project.MustGet("name").(string); name != "Mobile Bridge" {
		t.Fatalf("归并后应沿用桌面项目名，实际 %q", name)
	}
	if key, _ := project.MustGet("key").(string); key != "codex:"+hashProject("/work") {
		t.Fatalf("应保留最近活跃的 Codex 项目键，实际 %q", key)
	}
}

func TestCreateWithCustomCwdRestoresHiddenProject(t *testing.T) {
	cwd := t.TempDir()
	manager := acpruntime.NewCommand(fakeACPAgent(t, cwd))
	defer manager.Close()
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"zcode": manager}
	server.HiddenProjects = LoadHiddenProjects(filepath.Join(t.TempDir(), "hidden-projects.json"))
	if _, err := server.HiddenProjects.hide(cwd); err != nil {
		t.Fatal(err)
	}
	response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions",
		`{"agent":"zcode","cwd":`+jsonText(cwd+"/")+`,"title":"找回项目","id":"5aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee0"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	if server.HiddenProjects.hidden(cwd) {
		t.Fatal("通过自定义目录新建聊天后，隐藏项目应恢复")
	}
}
