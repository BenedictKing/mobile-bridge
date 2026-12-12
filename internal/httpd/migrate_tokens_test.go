package httpd

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/tiktoken-go/tokenizer/codec"
)

func countO200k(t *testing.T, text string) int {
	t.Helper()
	n, err := codec.NewO200kBase().Count(text)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMainCompactionTokenBoundary(t *testing.T) {
	// Reference counts from tiktoken.get_encoding("o200k_base").encode_ordinary.
	for text, want := range map[string]int{
		strings.Repeat("x", 180_001):   22_501,
		strings.Repeat("123", 180_001): 180_001,
		strings.Repeat("中文 🧭 if n > 0 { return n }\n", 6000) + "完整结果": 78_002,
	} {
		if got, err := compactionTokenCount(text); err != nil || got != want {
			t.Fatalf("%d bytes: got %d tokens, want %d, err=%v", len(text), got, want, err)
		}
	}
	e := newMigrationEnvelope("Codex", "测试", "/tmp/project", "zh-CN", "main", "保留后续指示")
	// Each group of three digits is one token. Keep the frame length at
	// six digits so its token count stays constant across this boundary.
	build := func(groups int) migrationEntry { return migrationEntry{"user", strings.Repeat("123", groups)} }
	overhead := countO200k(t, e.render([]migrationEntry{build(40_000)}, false)) - 40_000
	for _, want := range []int{179_999, 180_000, 180_001} {
		entry := build(want - overhead)
		original := e.render([]migrationEntry{entry}, false)
		if got := countO200k(t, original); got != want {
			t.Fatalf("fixture: got %d, want %d tokens", got, want)
		}
		message, err := e.mainCompaction(migrationHistoryView(entry))
		if err != nil {
			t.Fatal(err)
		}
		n := countO200k(t, message)
		if n > 180_000 || (message == original) != (want <= 180_000) || !strings.HasSuffix(message, e.instructions) {
			t.Fatalf("%d input tokens -> %d tokens, unchanged=%v", want, n, message == original)
		}
		t.Logf("%d input tokens -> %d tokens (%d bytes)", want, n, len(message))
	}
}

func TestMainCompactionLargeMiddleReply(t *testing.T) {
	e := newMigrationEnvelope("Codex", "标题", "/tmp/work", "zh-CN", "main", "")
	view := migrationHistoryView(migrationEntry{"user", "原始任务"},
		migrationEntry{"assistant", "中间结论" + strings.Repeat("123", 180_000) + "保留尾部"},
		migrationEntry{"user", "最近提问"}, migrationEntry{"assistant", "最新结果"})
	text, err := e.mainCompaction(view)
	if err != nil {
		t.Fatal(err)
	}
	entries, clipped := extractMigrationHistory(migrationEntry{"user", text})
	if !clipped || len(entries) != 4 || !strings.HasPrefix(entries[1].text, "中间结论") ||
		!strings.HasSuffix(entries[1].text, "保留尾部") || countO200k(t, text) > 180_000 {
		t.Fatal("a near-boundary reply should be shortened rather than dropped")
	}
}

func TestMainCompactionPreservesFramedAnchors(t *testing.T) {
	inner := migrationMessage("Kimi", migrationHistoryView(migrationEntry{"user", "原始任务"}), "en-US", "main", "先读日志")
	view := migrationHistoryView(migrationEntry{"user", inner}, migrationEntry{"assistant", "中间进度"},
		migrationEntry{"user", "最新提问"}, migrationEntry{"assistant", "关键结论" + strings.Repeat("🧭细节", 60_000) + "最终结果"})
	view.Set("migrationPendingMessages", &jsoncompat.Array{Items: []any{"排队消息", "失败消息"}})
	instructions := strings.Repeat("继续验证", 2_000)
	e := newMigrationEnvelope("Codex", "标题", "/tmp/work", "en-US", "main", instructions)
	message, err := e.mainCompaction(view)
	if err != nil {
		t.Fatal(err)
	}
	entries, clipped := extractMigrationHistory(migrationEntry{"user", message})
	n := countO200k(t, message)
	if !utf8.ValidString(message) || !clipped || n > 180_000 || n < 179_000 || len(entries) != 6 ||
		entries[0].text != "原始任务" || entries[1].text != "最新提问" || !strings.HasPrefix(entries[2].text, "关键结论") ||
		!strings.HasSuffix(entries[2].text, "最终结果") || entries[3].text != "排队消息" || entries[4].text != "失败消息" || entries[5].text != instructions {
		t.Fatalf("tokens=%d, clipped=%v, entries=%d", n, clipped, len(entries))
	}
}

func TestMainCompactionDispatchAndSnapshotLimits(t *testing.T) {
	for _, tc := range []struct {
		name, snapshot, scope string
		reconnect, blocked    bool
	}{
		{"fresh", "", "main", false, false},
		{"full", "", "full", false, false},
		{"latest", "", "latest", false, false},
		{"retry-at-limit", strings.Repeat("123", 180_000), "main", false, false},
		{"retry-over-limit", strings.Repeat("123", 180_001), "main", false, true},
		{"reconnect-over-limit", strings.Repeat("123", 180_001), "main", true, true},
		{"reconnect-large-bytes", strings.Repeat("x", 180_001), "main", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desktopPath, desktop := codexMigrationOwner(t)
			env := newConcurrencyHarness(t)
			t.Cleanup(env.bridge.Close)
			env.bridge.IPC.Path = desktopPath
			const id = "a1aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			const target = "9aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			cwd := t.TempDir()
			answer := strings.Repeat("中文 🧭 if n > 0 { return n }\n", 6000) + "完整结果"
			state := codexState(env.threadID, answer, "ok", false)
			title := "并发会话"
			if tc.name == "fresh" {
				title = strings.Repeat("长标题", 40)
				state.Set("title", strings.Repeat(title, 2000))
			}
			state.Set("cwd", cwd)
			env.bridge.Publish(env.threadID, state)
			env.bridge.Publish(target, codexState(target, "", "", false))
			ledger := mustLoadCreations(t, filepath.Join(t.TempDir(), "creations.json"))
			if _, _, err := ledger.begin(id, &creationEntry{
				ID: target, Agent: "codex", ProjectCwd: cwd, Title: title, Execution: "desktop",
				SourceID: env.threadID, SourceOperation: "compact", State: "opened", Message: tc.snapshot,
			}); err != nil {
				t.Fatal(err)
			}
			env.server.Creations = mustLoadCreations(t, ledger.path)
			path := "/api/sessions/" + env.threadID + "/migrate"
			body := `{"agent":"codex","id":"` + id + `","execution":"desktop","model":"chosen-model","scope":"` + tc.scope + `"}`
			if tc.reconnect {
				path, body = "/api/sessions/"+target+"/reconnect", `{"activate":true}`
			}
			response := env.request(http.MethodPost, path, body)
			entry := mustLoadCreations(t, ledger.path).lookup(id)
			start := desktop.byMethod("thread-follower-start-turn")
			if tc.blocked {
				if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "180,000 token") ||
					start != nil || entry.Sent || entry.State != "opened" || entry.Message != tc.snapshot {
					t.Fatalf("oversize replay: status=%d, body=%s, state=%s", response.Code, response.Body, entry.State)
				}
				return
			}
			if response.Code != http.StatusOK || start == nil || !entry.Sent {
				t.Fatalf("not sent: %d %s", response.Code, response.Body)
			}
			params := start.MustGet("params").(*jsoncompat.Object).MustGet("turnStart").(*jsoncompat.Object)
			input := params.MustGet("request").(*jsoncompat.Object).MustGet("input").(*jsoncompat.Array)
			sent := stringField(input.Items[0].(*jsoncompat.Object), "text")
			if sent != entry.Message || tc.snapshot != "" && sent != tc.snapshot {
				t.Fatal("dispatch did not match the durable snapshot")
			}
			if tc.name == "fresh" && (!strings.Contains(sent, answer) || len(sent) <= 180_000 || strings.Contains(sent, title+title) || countO200k(t, sent) > 180_000) {
				t.Fatalf("large mixed-language answer clipped or oversized: %d bytes", len(sent))
			}
			if tc.scope != "main" && len(sent) > 100_000 {
				t.Fatalf("%s exceeded its wire budget", tc.scope)
			}
		})
	}
}
