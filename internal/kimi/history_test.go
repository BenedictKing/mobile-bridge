package kimi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestTranscriptReaderUsesExplicitTurnLifecycle(t *testing.T) {
	for _, origin := range []string{"user", "task"} {
		for _, ending := range []struct{ event, want string }{
			{"", "inProgress"},
			{`{"type":"turn.ended","reason":"completed"}`, "completed"},
			{`{"type":"turn.ended","reason":"failed"}`, "failed"},
			{`{"type":"turn.cancel"}`, "interrupted"},
		} {
			t.Run(origin+"/"+ending.want, func(t *testing.T) {
				dir := t.TempDir()
				wire := filepath.Join(dir, "wire.jsonl")
				content := `{"type":"turn.prompt","input":"问题","origin":{"kind":"` + origin + `"}}
{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"中途说明"}}}
` + ending.event + "\n"
				if err := os.WriteFile(wire, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				snapshot, err := readHistory(wire, false)
				if err != nil || snapshot == nil {
					t.Fatalf("snapshot=%v err=%v", snapshot, err)
				}
				turn := snapshot.Turns[0]
				if turn.MustGet("status") != ending.want {
					t.Fatalf("status=%v want %s", turn.MustGet("status"), ending.want)
				}
				if ending.want == "inProgress" && turn.MustGet("stopReason") != nil {
					t.Fatal("running text retained a synthetic stop reason")
				}
				if len(snapshot.TurnOrigins) != 1 || snapshot.TurnOrigins[0] != origin {
					t.Fatal("turn provenance was lost")
				}
			})
		}
	}
}

func TestTranscriptReaderResetAndInitialStaleTurn(t *testing.T) {
	home := t.TempDir()
	wire := filepath.Join(home, "sessions", "workspace", "sess-stale", "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wire, []byte(`{"type":"turn.prompt","input":"问题","origin":"user"}
{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"中途说明"}}}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * historyStaleAfter)
	if err := os.Chtimes(wire, old, old); err != nil {
		t.Fatal(err)
	}
	reader := NewTranscriptReader(home)
	for attempt := 0; attempt < 2; attempt++ {
		reader.Reset("sess-stale")
		snapshot, err := reader.Load("sess-stale")
		if err != nil || snapshot == nil {
			t.Fatalf("load=%v err=%v", snapshot, err)
		}
		if snapshot.Turns[0].MustGet("status") != "interrupted" {
			t.Fatal("a stale initial read reopened an abandoned turn")
		}
	}
}

func TestTranscriptSourceLoadFreshBypassesUnchangedCache(t *testing.T) {
	home := t.TempDir()
	wire := filepath.Join(home, "sessions", "workspace", "sess-fresh", "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wire, []byte(`{"type":"turn.prompt","input":"问题","origin":"user"}
{"type":"turn.ended","reason":"completed"}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := NewTranscriptReader(home)
	if snapshot, err := reader.Load("sess-fresh"); err != nil || snapshot == nil {
		t.Fatalf("initial load=%v err=%v", snapshot, err)
	}
	if snapshot, err := reader.Load("sess-fresh"); err != nil || snapshot != nil {
		t.Fatalf("unchanged load=%v err=%v, want cached nil", snapshot, err)
	}
	fresh, err := reader.LoadFresh("sess-fresh")
	if err != nil || fresh == nil || len(fresh.Turns) != 1 {
		t.Fatalf("fresh load=%v err=%v", fresh, err)
	}
}

func TestTranscriptReaderDeduplicatesUserCopies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wire.jsonl")
	content := `{"type":"turn.prompt","promptId":"p1","input":"开始","origin":{"kind":"user"}}
{"type":"context.append_message","message":{"id":"p1","role":"user","content":"开始","origin":{"kind":"user"}}}
{"type":"context.append_message","message":{"role":"user","content":"隐藏的技能内容","origin":{"kind":"skill_activation"}}}
{"type":"turn.ended","reason":"completed"}
{"type":"turn.prompt","promptId":"p2","input":"任务通知","origin":{"kind":"task"}}
{"type":"context.append_message","message":{"id":"p2","role":"user","content":"任务通知","origin":{"kind":"task"}}}
{"type":"turn.ended","reason":"completed"}
{"type":"turn.prompt","promptId":"p3","input":"继续","origin":{"kind":"user"}}
{"type":"context.append_message","message":{"id":"p3","role":"user","content":"继续","origin":{"kind":"user"}}}
{"type":"turn.ended","reason":"completed"}
{"type":"turn.prompt","promptId":"p4","input":"继续","origin":{"kind":"user"}}
{"type":"context.append_message","message":{"id":"p4","role":"user","content":"继续","origin":{"kind":"user"}}}
{"type":"turn.ended","reason":"completed"}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := readHistory(path, false)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if len(snapshot.Turns) != 4 || len(snapshot.TurnOrigins) != 4 {
		t.Fatalf("turns=%d origins=%d", len(snapshot.Turns), len(snapshot.TurnOrigins))
	}
	if snapshot.TurnOrigins[1] != "task" {
		t.Fatal("task provenance was lost while merging the user copy")
	}
	for _, turn := range snapshot.Turns {
		messages := turn.MustGet("messages").(*jsoncompat.Array)
		if len(messages.Items) != 1 {
			t.Fatalf("duplicate user messages=%d", len(messages.Items))
		}
		if strings.Contains(string(jsoncompat.EncodeCompact(turn)), "隐藏的技能内容") {
			t.Fatal("skill injection appeared as a user request")
		}
	}
}

func TestTranscriptReaderIncludesRunningTaskNotification(t *testing.T) {
	home := t.TempDir()
	const id = "sess-task-notification"
	dir := filepath.Join(home, "sessions", "workspace", id)
	wire := filepath.Join(dir, "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"title":"原生标题","cwd":"/work"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"turn.prompt","input":[{"type":"text","text":"<notification>后台任务已停止</notification>"}],"origin":{"kind":"task"}}
{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"继续处理"}}}
{"type":"context.append_loop_event","event":{"type":"tool.call","toolCallId":"c1","name":"Bash","args":{"command":"npm test"}}}
`
	if err := os.WriteFile(wire, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := TranscriptReader(home)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if status, _ := snapshot.Turns[0].MustGet("status").(string); status != "inProgress" {
		t.Fatalf("status=%q, want inProgress", status)
	}
	encoded := string(jsoncompat.EncodeCompact(snapshot.Turns[0]))
	if !strings.Contains(encoded, "后台任务已停止") || !strings.Contains(encoded, "继续处理") {
		t.Fatalf("turn=%s", encoded)
	}
}

func TestTranscriptReaderBuildsTurnsFromMainWire(t *testing.T) {
	home := t.TempDir()
	const id = "sess-history"
	dir := filepath.Join(home, "sessions", "workspace", id)
	wire := filepath.Join(dir, "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"title":"原生标题","cwd":"/work"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"turn.prompt","input":[{"type":"text","text":"第一问"}],"origin":{"kind":"user"}}
{"type":"turn.prompt","input":"内部继续","origin":{"kind":"system_trigger"}}
{"type":"context.append_message","message":{"role":"assistant","content":[{"type":"think","think":"想一想"},{"type":"text","text":"先扫描"}],"toolCalls":[{"id":"c1","name":"read","args":{"file":"a"}}]}}
{"type":"context.append_loop_event","event":{"type":"tool.result","toolCallId":"c1","result":"内容 A"}}
{"type":"context.append_message","message":{"role":"assistant","content":[{"type":"text","text":"答完了"}]}}
{"type":"turn.ended","reason":"completed"}
`
	if err := os.WriteFile(wire, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	read := TranscriptReader(home)
	snapshot, err := read(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if snapshot.Title != "原生标题" || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	turn := snapshot.Turns[0]
	if status, _ := turn.MustGet("status").(string); status != "completed" {
		t.Fatalf("status=%q", status)
	}
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 5 {
		t.Fatalf("messages=%d", len(messages.Items))
	}
	encoded := string(jsoncompat.EncodeCompact(turn))
	if !strings.Contains(encoded, "内容 A") || strings.Contains(encoded, "内部继续") {
		t.Fatalf("turn=%s", encoded)
	}
	if again, err := read(id); err != nil || again != nil {
		t.Fatalf("unchanged read=%v err=%v", again, err)
	}
}

func TestTranscriptReaderDerivesContextUsage(t *testing.T) {
	home := t.TempDir()
	config := `default_model = "kimi-code/k3"
[models."kimi-code/k3"]
max_context_size = 1048576
[models."kimi-code/k3-256k"]
max_context_size = 262144
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(home, "sessions", "workspace", "sess-usage", "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(wire, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := `{"type":"profile.bind","agentId":"main","modelAlias":"kimi-code/k3"}
{"type":"turn.prompt","input":"问题","origin":"user"}
{"type":"token_counting.measured","agentId":"main","length":3,"tokens":212853}
{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"答复"}}}
{"type":"turn.ended","reason":"completed"}
`
	cases := []struct {
		name, tail string
		used, size int64
	}{
		{"measured", "", 212853, 1048576},
		{"compaction rebases", `{"type":"token_counting.rebased","agentId":"main","length":6,"tokens":59964,"measured":false}` + "\n", 59964, 1048576},
		{"model switch", `{"type":"config.update","agentId":"main","modelAlias":"kimi-code/k3-256k"}` + "\n", 212853, 262144},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			write(base + tc.tail)
			snapshot, err := readHistory(wire, false)
			if err != nil || snapshot == nil || snapshot.Usage == nil {
				t.Fatalf("snapshot=%v err=%v", snapshot, err)
			}
			if got := snapshot.Usage.MustGet("used"); got != jsoncompat.Num64(tc.used) {
				t.Fatalf("used=%v want %d", got, tc.used)
			}
			if got := snapshot.Usage.MustGet("size"); got != jsoncompat.Num64(tc.size) {
				t.Fatalf("size=%v want %d", got, tc.size)
			}
		})
	}
	t.Run("unknown window leaves size to the runtime", func(t *testing.T) {
		write(base + `{"type":"config.update","agentId":"main","modelAlias":"kimi-code/removed"}` + "\n")
		snapshot, err := readHistory(wire, false)
		if err != nil || snapshot == nil || snapshot.Usage == nil {
			t.Fatalf("snapshot=%v err=%v", snapshot, err)
		}
		if _, hasSize := snapshot.Usage.Get("size"); hasSize || snapshot.Usage.MustGet("used") != jsoncompat.Num64(212853) {
			t.Fatalf("usage=%s", jsoncompat.EncodeCompact(snapshot.Usage))
		}
	})
}
