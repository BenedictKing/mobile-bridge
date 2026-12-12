// Saved-rollout structured changes reach the phone: a temp CODEX_HOME whose
// rollout carries FileChange/CommandExecution payloads flows through the
// historicalTimeline equivalent — Store.HistoryFor → buildHistoryView
// (normalize + annotateViewChanges) → timeline.Update → Page rows with the
// structured changes/exitCode the file cards and ✓/✗ badges render.
package httpd

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/timeline"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	_ "modernc.org/sqlite"
)

func TestCodexHistoryShowsPromptTitleAndInlineImage(t *testing.T) {
	server, db := discoveryFixture(t)
	home := server.Store.Home
	rollout := filepath.Join(home, "sessions", "rollout.jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+WZf0AAAAASUVORK5CYII="
	const prompt = "# Files mentioned by the user:\n\n## shot.png: /private/shot.png\nImage attachment: true\n\n## My request:\n看一下这张图"
	text := func(s string) map[string]string { return map[string]string{"type": "input_text", "text": s} }
	input := []map[string]string{text(prompt), text(`<image name=[Image #1] path="/private/shot.png">`),
		{"type": "input_image", "image_url": "data:image/png;base64," + png}, text("</image>"), text("引用 <image> 保留")}
	parts, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"response_item","payload":{"type":"message","role":"user","content":` + string(parts) + "}}\n"
	if err := os.WriteFile(rollout, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN first_user_message TEXT`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE threads SET name='新聊天', title='', first_user_message=?, rollout_path=?`, prompt, rollout); err != nil {
		t.Fatal(err)
	}
	env := newConcurrencyHarness(t)
	t.Cleanup(env.bridge.Close)
	env.server.Store = server.Store
	env.server.Uploads = uploads.New(home)
	env.server.CodexMediaDir = filepath.Join(home, "agent-media")
	list := env.request(http.MethodGet, "/api/sessions", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"title": "看一下这张图"`) || strings.Contains(list.Body.String(), `first_user_message`) {
		t.Fatalf("list: %s", list.Body.String())
	}
	page := env.request(http.MethodGet, "/api/sessions/desktop-1/timeline", "")
	if page.Code != http.StatusOK {
		t.Fatalf("timeline: %s", page.Body.String())
	}
	if body := page.Body.String(); strings.Contains(body, "/private/") || strings.Contains(body, "base64") || strings.Contains(body, "</image>") {
		t.Fatalf("inline image transport leaked into page: %s", body)
	}
	value, err := jsoncompat.Unmarshal(page.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	result := value.(*jsoncompat.Object)
	if title := result.MustGet("meta").(*jsoncompat.Object).MustGet("title"); title != "看一下这张图" {
		t.Fatalf("title=%v", title)
	}
	row := result.MustGet("rows").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	if row.MustGet("text") != "看一下这张图\n引用 <image> 保留" {
		t.Fatalf("text=%v", row.MustGet("text"))
	}
	attachment := row.MustGet("attachments").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	imageID, _ := attachment.MustGet("desktopId").(string)
	if imageID == "" || attachment.MustGet("name") != "shot.png" {
		t.Fatalf("image=%s", jsoncompat.EncodeCompact(attachment))
	}
	asset := env.request(http.MethodGet, "/api/sessions/desktop-1/desktop-images/"+imageID, "")
	want, _ := base64.StdEncoding.DecodeString(png)
	if asset.Code != http.StatusOK || asset.Header().Get("Content-Type") != "image/png" || asset.Body.String() != string(want) {
		t.Fatalf("image response=%d, type=%s", asset.Code, asset.Header().Get("Content-Type"))
	}
	page = env.request(http.MethodGet, "/api/sessions/desktop-1/timeline", "")
	if page.Code != http.StatusOK {
		t.Fatalf("reloaded timeline: %s", page.Body.String())
	}
	value, err = jsoncompat.Unmarshal(page.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	row = value.(*jsoncompat.Object).MustGet("rows").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	attachment = row.MustGet("attachments").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	imageID, _ = attachment.MustGet("desktopId").(string)
	if imageID == "" {
		t.Fatalf("image route id missing after cold request: %s", jsoncompat.EncodeCompact(attachment))
	}
	asset = env.request(http.MethodGet, "/api/sessions/desktop-1/desktop-images/"+imageID, "")
	if asset.Code != http.StatusOK || asset.Header().Get("Content-Type") != "image/png" || asset.Body.String() != string(want) {
		t.Fatalf("cold image response=%d, type=%s", asset.Code, asset.Header().Get("Content-Type"))
	}
	if _, err := db.Exec(`UPDATE threads SET name='正式标题'`); err != nil {
		t.Fatal(err)
	}
	page = env.request(http.MethodGet, "/api/sessions/desktop-1/timeline", "")
	if !strings.Contains(page.Body.String(), `"title": "正式标题"`) {
		t.Fatalf("renamed timeline: %s", page.Body.String())
	}
}

func TestPromptTitleUsesOnlyTheActualRequest(t *testing.T) {
	const withAttachments = "# Files mentioned by the user:\n\n## shot.png: /private/shot.png\nImage attachment: true\n\n## My request:\n请帮我检查这张图"
	if got := model.PromptTitle(withAttachments); got != "请帮我检查这张图" {
		t.Fatalf("attachment-wrapped prompt title=%q", got)
	}
	if got := model.PromptTitle("# Files mentioned by the user:\n- /private/shot.png"); got != "" {
		t.Fatalf("file-only prompt title=%q", got)
	}
}

func TestHistoricalTimelineChangeRows(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(home, "sessions", "rollout.jsonl")
	raw := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"text","text":"改一下"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","go test ./..."],"status":"failed","aggregated_output":"FAIL","exit_code":2}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"exec-2","status":"completed","changes":{"/work/a.go":{"type":"update","unified_diff":"@@ -1 +1 @@\n-old\n+new","move_path":null},"/work/new.txt":{"type":"add","content":"新增全文"}}}}}
{"type":"event_msg","payload":{"type":"task_complete"}}
`
	if err := os.WriteFile(rollout, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, title TEXT, cwd TEXT,
		updated_at INTEGER, archived INTEGER, originator TEXT, source TEXT, rollout_path TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO threads VALUES ('desktop-1','历史','/work',1,0,'Codex Desktop','desktop',?)`, rollout)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	history, err := store.NewSessionStore(home).HistoryFor("desktop-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	view := buildHistoryView(history)
	projection := timeline.New(nil)
	projection.Update(view)
	page := projection.Page(20, "")

	var sawChanges, sawExitCode bool
	rows, _ := page.MustGet("rows").(*jsoncompat.Array)
	for _, rowValue := range rows.Items {
		row, _ := rowValue.(*jsoncompat.Object)
		if row == nil {
			continue
		}
		if changes, ok := row.MustGet("changes").(*jsoncompat.Array); ok {
			sawChanges = true
			if len(changes.Items) != 2 {
				t.Fatalf("changes rows=%s", jsoncompat.EncodeCompact(changes))
			}
			update, _ := changes.Items[0].(*jsoncompat.Object)
			if update.MustGet("path") != "/work/a.go" {
				t.Fatalf("update entry=%s", jsoncompat.EncodeCompact(update))
			}
			if diff, _ := update.MustGet("diff").(string); diff == "" {
				t.Fatalf("unified diff lost: %s", jsoncompat.EncodeCompact(update))
			}
			added, _ := changes.Items[1].(*jsoncompat.Object)
			if added.MustGet("path") != "/work/new.txt" || added.MustGet("newText") != "新增全文" {
				t.Fatalf("added entry=%s", jsoncompat.EncodeCompact(added))
			}
		}
		if value, ok := row.Get("exitCode"); ok {
			sawExitCode = true
			code, isNumber := value.(json.Number)
			if !isNumber || code.String() != "2" {
				t.Fatalf("exitCode=%T %v", value, value)
			}
			if text, _ := row.MustGet("text").(string); !strings.Contains(text, "go test ./...") {
				t.Fatalf("command text=%q", text)
			}
		}
	}
	if !sawChanges || !sawExitCode {
		t.Fatalf("rows missing structured fields: %s", jsoncompat.EncodeCompact(rows))
	}
}
