package subagents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestZcodeStoreRosterAndHistory(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "v2", "acp-lazy-sessions.json"),
		`{"ph-1": {"cwd": "/w", "zcodeSid": "sess-back-1"}}`)
	agentsDir := filepath.Join(root, "cli", "agents", "sess-back-1")
	write(t, filepath.Join(agentsDir, "agent_a", "metadata.json"), `{
  "childSessionId": "child-1", "description": "检索代码", "profileId": "Explore",
  "status": "completed", "updatedAt": 1791900000000, "prompt": "找出所有引用"
}`)
	write(t, filepath.Join(agentsDir, "agent_a", "transcript.jsonl"), `
{"type":"turn_started","payload":{"input":"找出所有引用"}}
{"type":"tool_call_scheduled","payload":{"toolCallId":"t1","toolName":"grep","input":{"q":"foo"}}}
{"type":"model_complete","payload":{"content":"找到 3 处"}}
{"type":"turn_complete","payload":{"resultType":"success","response":"共 3 处引用"}}
`)
	store := NewZcodeStore(root)
	// An unmapped placeholder id yields nothing.
	if children := store.Children("unmapped-placeholder"); len(children) != 0 {
		t.Fatalf("unmapped children=%v", children)
	}
	children := store.Children("ph-1")
	if len(children) != 1 || children[0].ID != "child-1" || children[0].AgentRole != "Explore" {
		t.Fatalf("children=%+v", children)
	}
	history := store.History("child-1")
	turns, _ := history.MustGet("turns").(*jsoncompat.Array)
	if len(turns.Items) != 1 {
		t.Fatalf("history=%s", jsoncompat.EncodeCompact(history))
	}
	turn := turns.Items[0].(*jsoncompat.Object)
	messages := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 4 {
		t.Fatalf("messages=%s", jsoncompat.EncodeCompact(turn))
	}
	if kind := messages.Items[1].(*jsoncompat.Object).MustGet("kind"); kind != "toolCall" {
		t.Fatalf("second message kind=%v", kind)
	}
	// A completed child with a readable transcript remains available as a summary.
	activity := Flatten(store, "ph-1")
	if activity.Revision != children[0].UpdatedAtMs || len(activity.Rows) != 1 ||
		activity.Rows[0].Status != "completed" || !strings.Contains(activity.Rows[0].Text, "共 3 处引用") {
		t.Fatalf("activity=%+v", activity)
	}
	view := jsoncompat.NewObject()
	view.Set("turns", &jsoncompat.Array{})
	Inject(view, activity)
	if view.MustGet("subagentRevision") != jsoncompat.Num(int(activity.Revision)) {
		t.Fatalf("revision=%v", view.MustGet("subagentRevision"))
	}
	if turns := view.MustGet("turns").(*jsoncompat.Array); len(turns.Items) != 1 {
		t.Fatal("completed subagent result should be injected")
	}
}

func TestZcodeRefreshesNestedMetadataAndReadsFinalOutput(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "v2", "acp-lazy-sessions.json"),
		`{"parent": {"zcodeSid": "sess-parent"}}`)
	childDir := filepath.Join(root, "cli", "agents", "sess-parent", "agent_child")
	metadataPath := filepath.Join(childDir, "metadata.json")
	outputPath := filepath.Join(childDir, "output.txt")
	encodedOutputPath, err := json.Marshal(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	write(t, metadataPath, `{"childSessionId":"child","description":"巡检","profileId":"Explore","status":"running","updatedAt":1000,"prompt":"检查服务配置","outputFile":`+string(encodedOutputPath)+`}`)
	flattener := NewFlattener(NewZcodeStore(root))
	running := flattener.Activity("parent")
	if len(running.Rows) != 1 || running.Rows[0].Status != "running" ||
		!strings.Contains(running.Rows[0].Text, "检查服务配置") || !strings.Contains(running.Rows[0].Text, "结果尚未写入") {
		t.Fatalf("running activity=%+v", running)
	}

	write(t, outputPath, "部署默认值检查完成，发现两项需要修正。")
	write(t, metadataPath, `{"childSessionId":"child","description":"巡检","profileId":"Explore","status":"completed","updatedAt":2000,"completedAt":2000,"prompt":"检查服务配置","outputFile":`+string(encodedOutputPath)+`}`)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(metadataPath, future, future); err != nil {
		t.Fatal(err)
	}
	completed := flattener.Activity("parent")
	if completed.Revision <= running.Revision || len(completed.Rows) != 1 ||
		completed.Rows[0].Status != "completed" || !strings.Contains(completed.Rows[0].Text, "发现两项需要修正") {
		t.Fatalf("completed activity=%+v running=%+v", completed, running)
	}
}

func TestClaudeStoreRosterAndHistory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "projects", "slug-1", "parent-9", "subagents")
	write(t, filepath.Join(dir, "agent-alpha-1.jsonl"), `
{"type":"user","timestamp":"2026-10-14T01:00:00Z","message":{"role":"user","content":"扫描目录"},"agentId":"alpha"}
{"type":"assistant","timestamp":"2026-10-14T01:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"已扫描"},{"type":"tool_use","id":"tu1","name":"list","input":{"path":"/w"}}]}}
{"type":"user","timestamp":"2026-10-14T01:00:06Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"3 files"}]}]}}
`)
	store := NewClaudeStore(root)
	children := store.Children("parent-9")
	if len(children) != 1 || children[0].Name != "alpha" || children[0].AgentRole != "alpha" {
		t.Fatalf("children=%+v", children)
	}
	history := store.History(children[0].ID)
	compact := string(jsoncompat.EncodeCompact(history))
	if !contains(compact, "已扫描") || !contains(compact, "3 files") {
		t.Fatalf("history=%s", compact)
	}
	// The tool result lands on the tool_use item.
	turns := history.MustGet("turns").(*jsoncompat.Array)
	messages := turns.Items[0].(*jsoncompat.Object).MustGet("messages").(*jsoncompat.Array)
	found := false
	for _, item := range messages.Items {
		message := item.(*jsoncompat.Object)
		if message.MustGet("kind") == "toolCall" {
			found = contains(jsoncompat.PyStr(message.MustGet("output")), "3 files")
		}
	}
	if !found {
		t.Fatalf("tool output missing: %s", compact)
	}
}

func TestKimiStoreRosterAndHistory(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "session_index.jsonl"),
		`{"sessionId":"k-parent","sessionDir":"`+filepath.Join(root, "s1")+`"}`+"\n")
	write(t, filepath.Join(root, "s1", "state.json"), `{
  "updatedAt": 1791900000000, "lastPrompt": "整理结果",
  "agents": {"agent-0": {"type": "sub"}, "main": {"type": "main"}}
}`)
	write(t, filepath.Join(root, "s1", "agents", "main", "wire.jsonl"), `
{"type":"task.started","info":{"kind":"agent","agentId":"agent-0","subagentType":"Explore"}}
{"type":"task.terminated","info":{"kind":"agent","agentId":"agent-0","status":"completed"}}
`)
	write(t, filepath.Join(root, "s1", "agents", "agent-0", "wire.jsonl"), `
{"type":"turn.prompt","input":"整理结果"}
{"type":"context.append_loop_event","event":{"type":"tool.call","toolCallId":"c1","name":"read","args":{"file":"a"}}}
{"type":"context.append_loop_event","event":{"type":"tool.result","toolCallId":"c1","result":"内容 A"}}
{"type":"turn.ended","reason":"completed"}
`)
	store := NewKimiStore(root)
	children := store.Children("k-parent")
	if len(children) != 1 {
		t.Fatalf("children=%+v", children)
	}
	child := children[0]
	if child.ID != "k-parent/agent-0" || child.AgentRole != "Explore" || child.SpawnStatus != "completed" {
		t.Fatalf("child=%+v", child)
	}
	history := store.History(child.ID)
	compact := string(jsoncompat.EncodeCompact(history))
	if !contains(compact, "整理结果") || !contains(compact, "内容 A") {
		t.Fatalf("history=%s", compact)
	}
	activity := Flatten(store, "k-parent")
	if activity.Revision != 1791900000000 || len(activity.Rows) != 0 {
		t.Fatalf("completed Kimi subagent remains visible: %+v", activity)
	}
}

func TestFlattenerCachesByRevision(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "v2", "acp-lazy-sessions.json"),
		`{"p": {"zcodeSid": "sess-x"}}`)
	write(t, filepath.Join(root, "cli", "agents", "sess-x", "agent_a", "metadata.json"),
		`{"childSessionId":"c1","description":"d","status":"running","updatedAt":5,"prompt":"q"}`)
	write(t, filepath.Join(root, "cli", "agents", "sess-x", "agent_a", "transcript.jsonl"),
		`{"type":"turn_complete","payload":{"resultType":"success","response":"done"}}`)
	flattener := NewFlattener(NewZcodeStore(root))
	first := flattener.Activity("p")
	second := flattener.Activity("p")
	if first.Revision < 5 || len(first.Rows) != 1 || second.Rows[0].ID != first.Rows[0].ID {
		t.Fatalf("activities=%+v %+v", first, second)
	}
}

// ZCode 只有 output.txt 时，历史消息不带 output 字段：拼出的正文不能出现 "None"。
func TestFlattenSkipsMissingOutputField(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "v2", "acp-lazy-sessions.json"),
		`{"p": {"zcodeSid": "sess-x"}}`)
	agentDir := filepath.Join(root, "cli", "agents", "sess-x", "agent_a")
	write(t, filepath.Join(agentDir, "metadata.json"), `{"childSessionId":"c1","description":"d","status":"completed",
"updatedAt":5,"prompt":"探查目录","outputFile":"`+filepath.Join(agentDir, "output.txt")+`"}`)
	write(t, filepath.Join(agentDir, "output.txt"), "探查完成")
	rows := Flatten(NewZcodeStore(root), "p").Rows
	if len(rows) != 1 {
		t.Fatalf("rows=%+v", rows)
	}
	if want := "[用户]\n探查目录\n\n[Agent]\n探查完成"; rows[0].Text != want {
		t.Fatalf("text=%q want %q", rows[0].Text, want)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
