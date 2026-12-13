package model

import (
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestNormalizeCollabAgentToolCallUsesReadablePrompt(t *testing.T) {
	item := normalizeFixture(t, `{
		"id":"exec-1472d500-9d27-49ce-a95e-01cfc412a70a",
		"type":"collabAgentToolCall",
		"tool":"spawnAgent",
		"status":"inProgress",
		"senderThreadId":"sender-internal-id",
		"receiverThreadIds":["child-internal-id"],
		"prompt":"独立只读复审当前未提交改动",
		"agentsStates":{"child-internal-id":{"status":"running"}}
	}`)
	row := NormalizeItem(item)
	if row.MustGet("kind") != "collabAgentToolCall" || row.MustGet("role") != "activity" ||
		row.MustGet("title") != "spawnAgent" || row.MustGet("text") != "独立只读复审当前未提交改动" {
		t.Fatalf("协作工具规范化错误: %s", jsoncompat.EncodeCompact(row))
	}
	encoded := string(jsoncompat.EncodeCompact(row))
	for _, internal := range []string{"agentsStates", "senderThreadId", "receiverThreadIds", "child-internal-id", `"type"`} {
		if strings.Contains(encoded, internal) {
			t.Fatalf("协作工具摘要暴露内部字段 %s: %s", internal, encoded)
		}
	}
}

func TestNormalizeACPPlanPermissionRetainsPresentationFields(t *testing.T) {
	params := jsoncompat.NewObject()
	params.Set("text", "计划摘要")
	params.Set("planContent", "# 计划详情")
	params.Set("planId", "plan-1")
	params.Set("planVersion", jsoncompat.Num(2))
	params.Set("planHash", "abc123")
	params.Set("previousPlanContent", "# 旧计划")
	params.Set("allowedPrompts", &jsoncompat.Array{Items: []any{"run tests"}})
	params.Set("command", "")
	params.Set("options", &jsoncompat.Array{})
	request := jsoncompat.NewObject()
	request.Set("id", "req-plan")
	request.Set("method", "acp/requestPermission")
	request.Set("params", params)

	result := obj(NormalizeRequest(request).MustGet("params"))
	for _, key := range []string{"text", "planContent", "planId", "planVersion", "planHash", "previousPlanContent", "allowedPrompts", "command", "options"} {
		if _, ok := result.Get(key); !ok {
			t.Errorf("normalized params dropped %q", key)
		}
	}
	if result.MustGet("planContent") != "# 计划详情" {
		t.Fatalf("plan content changed: %v", result.MustGet("planContent"))
	}
}

func normalizeFixture(t *testing.T, raw string) *jsoncompat.Object {
	t.Helper()
	state, err := jsoncompat.Unmarshal([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return obj(state)
}

func normalizedUsers(view *jsoncompat.Object) []*jsoncompat.Object {
	var users []*jsoncompat.Object
	for _, turn := range arr(view.MustGet("turns")).Items {
		for _, message := range arr(obj(turn).MustGet("messages")).Items {
			if row := obj(message); row.MustGet("role") == "user" {
				users = append(users, row)
			}
		}
	}
	return users
}

func TestNormalizeStateReconcilesOpeningBySubmissionID(t *testing.T) {
	for _, kind := range []string{"userMessage", "steeringUserMessage"} {
		t.Run(kind, func(t *testing.T) {
			state := normalizeFixture(t, `{"turns":[
				{"turnId":"active","items":[{"id":"real","type":"`+kind+`",
				"clientId":"submission-1","clientUserMessageId":"submission-1","status":"accepted",
				"content":[{"type":"text","text":"同一条消息"},{"type":"localImage","path":"/photo.png"}],
				"input":[{"type":"text","text":"同一条消息"},{"type":"localImage","path":"/photo.png"}]}]},
				{"turnId":null,"status":"inProgress","items":[],"params":{
				"clientUserMessageId":"submission-1","input":[{"type":"text","text":"同一条消息"}]}}
			]}`)
			view := NormalizeState(state, true)
			users := normalizedUsers(view)
			if len(users) != 1 || users[0].MustGet("id") != "real" {
				t.Fatalf("replayed input duplicated: %s", jsoncompat.EncodeCompact(view))
			}
			if len(arr(users[0].MustGet("attachments")).Items) != 1 {
				t.Fatal("replayed image attachment was lost")
			}
			if len(arr(view.MustGet("turns")).Items) != 1 {
				t.Fatal("acknowledged optimistic turn should not remain as an empty running turn")
			}
		})
	}
}

func TestNormalizeStateKeepsDistinctSendsUntilTheirReplay(t *testing.T) {
	state := normalizeFixture(t, `{"turns":[
		{"turnId":"active","items":[{"id":"first","type":"userMessage","clientId":"send-1",
		"content":[{"type":"text","text":"相同文字"}]}]},
		{"turnId":null,"items":[],"params":{"clientUserMessageId":"send-2",
		"input":[{"type":"text","text":"相同文字"},{"type":"localImage","path":"/second.png"}]}},
		{"turnId":null,"items":[],"params":{"clientUserMessageId":"send-3",
		"input":[{"type":"text","text":"相同文字"}]}}
	]}`)
	users := normalizedUsers(NormalizeState(state, true))
	if len(users) != 3 || users[1].MustGet("requestId") != "send-2" || users[1].MustGet("id") == users[2].MustGet("id") {
		t.Fatalf("unreplayed identical sends must keep distinct identities: %v", users)
	}
	if users[0].MustGet("syntheticInput") != nil || users[1].MustGet("syntheticInput") != true || users[2].MustGet("syntheticInput") != true {
		t.Fatalf("only synthesized inputs may be marked: %v", users)
	}
	if len(arr(users[1].MustGet("attachments")).Items) != 1 {
		t.Fatal("pending input lost its image")
	}
	// The new messages may replay into the existing active turn, rather than
	// replacing the desktop's id-less optimistic turns.
	items := arr(obj(arr(state.MustGet("turns")).Items[0]).MustGet("items"))
	items.Items = append(items.Items,
		normalizeFixture(t, `{"id":"second","type":"userMessage","clientId":"send-2","content":[{"type":"text","text":"相同文字"},{"type":"localImage","path":"/second.png"}]}`),
		normalizeFixture(t, `{"id":"third","type":"userMessage","clientId":"send-3","content":[{"type":"text","text":"相同文字"}]}`))
	view := NormalizeState(state, true)
	users = normalizedUsers(view)
	if len(users) != 3 || users[1].MustGet("id") != "second" || users[2].MustGet("id") != "third" {
		t.Fatalf("replay must replace only each matching opening: %s", jsoncompat.EncodeCompact(view))
	}
}

func TestNormalizeStateDropsHarnessOnlyUserMessages(t *testing.T) {
	state := normalizeFixture(t, `{"turns":[
		{"turnId":"t1","status":"completed","items":[
			{"id":"env","type":"userMessage","content":[{"type":"input_text",
			"text":"<environment_context>\n  <current_date>2026-11-25</current_date>\n</environment_context>"}]},
			{"id":"a1","type":"agentMessage","text":"回复"}]},
		{"turnId":"t2","status":"completed","items":[
			{"id":"mixed","type":"userMessage","content":[{"type":"input_text",
			"text":"<environment_context>\n  <current_date>2026-11-25</current_date>\n</environment_context>\n\n真正的请求"}]},
			{"id":"reminder","type":"userMessage","content":[{"type":"text",
			"text":"<system-reminder>内部</system-reminder>"}]},
			{"id":"image","type":"userMessage","content":[{"type":"input_text",
			"text":"<environment_context>x</environment_context>"},{"type":"localImage","path":"/photo.png"}]}]}
	]}`)
	view := NormalizeState(state, true)
	users := normalizedUsers(view)
	if len(users) != 2 {
		t.Fatalf("harness-only rows must drop, real content must stay: %s", jsoncompat.EncodeCompact(view))
	}
	if users[0].MustGet("id") != "mixed" || users[0].MustGet("text") != "真正的请求" {
		t.Fatalf("mixed message = %v text %v", users[0].MustGet("id"), users[0].MustGet("text"))
	}
	if users[1].MustGet("id") != "image" || len(arr(users[1].MustGet("attachments")).Items) != 1 {
		t.Fatal("attachment-carrying user row must survive the empty-text filter")
	}
}

func TestNormalizeStateReconcilesCanonicalHistory(t *testing.T) {
	state := normalizeFixture(t, `{"turnHistory":{"kind":"canonical","history":{
		"entitiesByKey":{
		"pending":{"turnId":null,"params":{"clientUserMessageId":"send","input":[{"type":"text","text":"输入"}]},"items":[]},
		"real":{"turnId":"active","items":{"entitiesByKey":{"u":{"id":"user","type":"userMessage","clientId":"send","content":[{"type":"text","text":"输入"}]}},"islands":[{"entries":[{"value":"u"}]}]}}},
		"islands":[{"entries":[{"value":"pending"},{"value":"real"}]}]}}}`)
	users := normalizedUsers(NormalizeState(state, true))
	if len(users) != 1 || users[0].MustGet("id") != "user" {
		t.Fatal("canonical history did not reconcile replay following the optimistic turn")
	}
}

// The desktop-queue path prepends a standalone "Files mentioned" input part.
// It must become file attachments, not markdown that swallows the request.
func TestNormalizeUserMessageSplitsMentionedFiles(t *testing.T) {
	item := normalizeFixture(t, `{
		"id":"u1","type":"userMessage",
		"content":[
			{"type":"text","text":"# Files mentioned by the user:\n- /tmp/up/internal/original.md\n- /tmp/shot.png"},
			{"type":"text","text":"长文章中间的title衔接没做好"},
			{"type":"localImage","path":"/tmp/shot.png"}
		]
	}`)
	row := NormalizeItem(item)
	if row.MustGet("text") != "长文章中间的title衔接没做好" {
		t.Fatalf("文件引用混入正文: %s", jsoncompat.EncodeCompact(row))
	}
	attachments := arr(row.MustGet("attachments"))
	if attachments == nil || len(attachments.Items) != 2 {
		t.Fatalf("附件数量错误: %s", jsoncompat.EncodeCompact(row))
	}
	file := obj(attachments.Items[1])
	if file.MustGet("type") != "file" || file.MustGet("path") != "/tmp/up/internal/original.md" || file.MustGet("name") != "original.md" {
		t.Fatalf("文件附件错误: %s", jsoncompat.EncodeCompact(file))
	}

	// User prose that merely contains the marker stays untouched.
	prose := NormalizeItem(normalizeFixture(t, `{"id":"u2","type":"userMessage",
		"content":[{"type":"text","text":"# Files mentioned by the user:\n这不是列表"}]}`))
	if prose.MustGet("attachments") != nil || !strings.Contains(prose.MustGet("text").(string), "这不是列表") {
		t.Fatalf("普通正文被误判: %s", jsoncompat.EncodeCompact(prose))
	}
}

// MCP and image tools return content blocks; the timeline shows their text and
// an image placeholder, not the JSON envelope. Unknown shapes keep the encoding.
func TestToolOutputTextReadsContentBlocks(t *testing.T) {
	cases := map[string]string{
		`{"output":[{"type":"input_text","text":"Wall time: 0.2s"},{"type":"input_text","text":"found 3"}]}`: "Wall time: 0.2s\nfound 3",
		`{"output":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}`:                       "[图片]",
		`{"output":"plain"}`:                         "plain",
		`{"output":[{"type":"resource","uri":"x"}]}`: `[{"type": "resource", "uri": "x"}]`,
	}
	for input, want := range cases {
		if got := toolOutputText(normalizeFixture(t, input)); got != want {
			t.Fatalf("%s: got %q want %q", input, got, want)
		}
	}
}

// The gateway lists an uploaded image under "Files mentioned" and also sends
// it inline; the reference is the same file and must not become a second card.
func TestSplitFileReferencesSkipsInlineImageSource(t *testing.T) {
	content := normalizeFixture(t, `{"content":[
		{"type":"input_text","text":"# Files mentioned by the user:\n- /up/a/internal/original.png\n- /up/b/internal/original.md"},
		{"type":"input_text","text":"看图"},
		{"type":"input_text","text":"<image name=[Image #1] path=\"/up/a/internal/original.png\">"},
		{"type":"input_image","image_url":"data:image/png;base64,AAAA"},
		{"type":"input_text","text":"</image>"}]}`).MustGet("content")
	_, files := splitFileReferences(content)
	if len(files) != 1 || obj(files[0]).MustGet("path") != "/up/b/internal/original.md" {
		t.Fatalf("files=%v", files)
	}
	images := arr(normalizeUserImages(content, "", func(*jsoncompat.Object, string) {}))
	for _, value := range images.Items {
		if part := obj(value); part != nil && part.MustGet("type") == "image" {
			if part.MustGet("sourcePath") != "/up/a/internal/original.png" {
				t.Fatalf("image=%s", jsoncompat.EncodeCompact(part))
			}
			return
		}
	}
	t.Fatal("inline image missing")
}

// A write_stdin that survives the history dedupe reads as what it did, and the
// unified-exec envelope (Chunk ID, Wall time, token count) never reaches the
// body; a non-zero exit code stays as a short line.
func TestWriteStdinAndUnifiedExecOutputAreReadable(t *testing.T) {
	if title, text := writeStdinCall(`{"session_id":3855,"chars":"","yield_time_ms":1000,"max_output_tokens":4000}`); title != "等待命令输出" || text != "" {
		t.Fatalf("poll: %q %q", title, text)
	}
	if title, text := writeStdinCall(`{"session_id":3855,"chars":"y\n"}`); title != "向命令输入" || text != "y\n" {
		t.Fatalf("input: %q %q", title, text)
	}
	cases := map[string]string{
		"Chunk ID: 925254\nWall time: 0.0000 seconds\nProcess exited with code 1\nOriginal token count: 52\nOutput:\nError: timed out\n": "Error: timed out\n\nexit 1",
		"Chunk ID: e5e6f1\nWall time: 1.0 seconds\nProcess running with session ID 3855\nOriginal token count: 0\nOutput:\n":             "",
		"Chunk ID: 1\nProcess exited with code 0\nOutput:\nok\n":                                                                         "ok",
		"plain output": "plain output",
	}
	for input, want := range cases {
		if got := unifiedExecOutput(input); got != want {
			t.Fatalf("%q: got %q want %q", input, got, want)
		}
	}
}
