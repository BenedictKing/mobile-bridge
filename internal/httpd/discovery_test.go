package httpd

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	_ "modernc.org/sqlite"
)

func discoveryFixture(t *testing.T) (*Server, *sql.DB) {
	t.Helper()
	home := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY, name TEXT, title TEXT, cwd TEXT,
		updated_at INTEGER, archived INTEGER, originator TEXT, source TEXT,
		rollout_path TEXT
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO threads
		(id,name,title,cwd,updated_at,archived,originator,source,rollout_path)
		VALUES ('desktop-1','First','First','/work',20,0,'Codex Desktop','desktop','/work/rollout.jsonl')`); err != nil {
		t.Fatal(err)
	}
	server := New(auth.NewAuth(auth.Config{Mode: "none"}), fsys{}, 8790, "instance")
	server.Store = store.NewSessionStore(home)
	t.Cleanup(func() { _ = db.Close() })
	return server, db
}

func TestListDiscoveryRevisionFolding(t *testing.T) {
	server, db := discoveryFixture(t)
	discovery := newListDiscovery(server)

	discovery.refresh()
	if revision := discovery.Revision(); revision != 1 {
		t.Fatalf("baseline revision=%d", revision)
	}

	// recency 变化不触发列表重载：由 activity 轮询单独下发。
	if _, err := db.Exec(`UPDATE threads SET updated_at = 30 WHERE id = 'desktop-1'`); err != nil {
		t.Fatal(err)
	}
	discovery.refresh()
	if revision := discovery.Revision(); revision != 1 {
		t.Fatalf("recency-only bump revision=%d", revision)
	}

	// 网页之外新开的会话使版本自增。
	if _, err := db.Exec(`INSERT INTO threads
		VALUES ('cli-1','CLI','CLI','/work',40,0,'codex-tui','cli','/work/cli.jsonl')`); err != nil {
		t.Fatal(err)
	}
	discovery.refresh()
	if revision := discovery.Revision(); revision != 2 {
		t.Fatalf("new session revision=%d", revision)
	}

	// 重命名同样使版本自增。
	if _, err := db.Exec(`UPDATE threads SET name = '改名' WHERE id = 'cli-1'`); err != nil {
		t.Fatal(err)
	}
	discovery.refresh()
	if revision := discovery.Revision(); revision != 3 {
		t.Fatalf("rename revision=%d", revision)
	}
}

func TestCodexSessionListUsesSavedDisplayName(t *testing.T) {
	server, db := discoveryFixture(t)
	if _, err := db.Exec(`UPDATE threads SET name = '检查已打开的 Codex app', title = '# Files mentioned by the user:' WHERE id = 'desktop-1'`); err != nil {
		t.Fatal(err)
	}
	env := newConcurrencyHarness(t)
	t.Cleanup(env.bridge.Close)
	env.server.Store = server.Store
	response := env.request(http.MethodGet, "/api/sessions?q="+url.QueryEscape("检查已打开"), "")
	if response.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", response.Code, response.Body.String())
	}
	value, _ := jsoncompat.Unmarshal(response.Body.Bytes())
	rows := value.(*jsoncompat.Object).MustGet("sessions").(*jsoncompat.Array)
	if len(rows.Items) != 1 || rows.Items[0].(*jsoncompat.Object).MustGet("title") != "检查已打开的 Codex app" {
		t.Fatalf("list ignored the saved title: %s", response.Body.String())
	}
}

func TestCodexSessionListRecoversTitleFromStructuredRollout(t *testing.T) {
	server, db := discoveryFixture(t)
	rollout := filepath.Join(server.Store.Home, "sessions", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	const request = "检查网关的新聊天默认值"
	const marker = "# Files mentioned by the user:\n- /private/attachment.png"
	const records = `{"type":"session_meta","payload":{"id":"desktop-1"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>not a title</environment_context>"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<image>"},{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"input_text","text":"</image>"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"# Files mentioned by the user:\n- /private/attachment.png"},{"type":"text","text":"检查网关的新聊天默认值"}]}}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"另一条后续问题"}]}}
`
	if err := os.WriteFile(rollout, []byte(records), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN first_user_message TEXT`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE threads SET name='新聊天', title=?, first_user_message=?, rollout_path=?`, marker+request, marker+request, rollout); err != nil {
		t.Fatal(err)
	}
	env := newConcurrencyHarness(t)
	t.Cleanup(env.bridge.Close)
	env.server.Store = server.Store
	listTitle := func(path, want string) {
		t.Helper()
		response := env.request(http.MethodGet, path, "")
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `"title": "`+want+`"`) || strings.Contains(body, "/private/") || strings.Contains(body, "rollout_path") {
			t.Fatalf("list: %d %s", response.Code, body)
		}
	}
	listTitle("/api/sessions", request) // 冷列表，不先打开聊天。
	page := env.request(http.MethodGet, "/api/sessions/desktop-1/timeline", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `"title": "`+request+`"`) {
		t.Fatalf("timeline: %d %s", page.Code, page.Body.String())
	}
	listTitle("/api/sessions?q="+url.QueryEscape(request), request)
	if _, err := db.Exec(`UPDATE threads SET name='用户命名', archived=1`); err != nil {
		t.Fatal(err)
	}
	listTitle("/api/sessions?archived=true", "用户命名")
}

func TestListDiscoveryPausesWhenUnwatched(t *testing.T) {
	server, db := discoveryFixture(t)
	discovery := newListDiscovery(server)
	defer discovery.close()
	discovery.interval = 10 * time.Millisecond
	discovery.idleAfter = time.Second
	discovery.watchedAt = time.Now().Add(-time.Hour)

	go discovery.run()
	if _, err := db.Exec(`INSERT INTO threads
		VALUES ('cli-1','CLI','CLI','/work',40,0,'codex-tui','cli','/work/cli.jsonl')`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if revision := discovery.Revision(); revision != 0 {
		t.Fatalf("unwatched revision=%d", revision)
	}

	discovery.touch()
	time.Sleep(100 * time.Millisecond)
	if revision := discovery.Revision(); revision == 0 {
		t.Fatal("watched discovery never refreshed")
	}
}

func TestActivityResponseCarriesListRevision(t *testing.T) {
	server, _ := discoveryFixture(t)
	server.StartDiscovery()
	defer server.StopDiscovery()
	token, session, err := server.Auth.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8790/api/activity", strings.NewReader(`{"hosts":{"local":["desktop-1"]}}`))
	request.Host = "127.0.0.1:8790"
	request.Header.Set("Origin", "http://127.0.0.1:8790")
	request.Header.Set("X-CSRF-Token", session.MustGet("csrf").(string))
	request.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"listRevision"`) {
		t.Fatalf("activity status=%d body=%s", response.Code, response.Body.String())
	}
}
