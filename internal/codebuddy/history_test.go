package codebuddy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestTranscriptReaderBuildsTurnsAndIgnoresMetaOnlyCopy(t *testing.T) {
	home := t.TempDir()
	const id = "sess-history"
	path := filepath.Join(ProjectsDir(home), "Users-test-work", id+".jsonl")
	writeTranscript(t, path, `{"type":"session-meta","sessionId":"sess-history"}
{"type":"message","role":"user","content":[{"type":"input_text","text":"第一问"}],"cwd":"/work"}
{"type":"message","role":"assistant","content":[{"type":"text","text":"先扫描"},{"type":"tool_use","id":"tu1","name":"list","input":{"path":"/w"}}]}
{"type":"message","role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"3 files"}]}]}
{"type":"message","role":"assistant","content":[{"type":"text","text":"答完了"}]}
{"type":"ai-title","aiTitle":"原生标题"}
`)
	writeTranscript(t, filepath.Join(ProjectsDir(home), "Users-test-meta-only", id+".jsonl"),
		`{"type":"session-meta","sessionId":"sess-history","cwd":"/other"}`)

	read := TranscriptReader(home)
	snapshot, err := read(id)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if snapshot.Title != "原生标题" || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	turn := snapshot.Turns[0]
	messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
	if len(messages.Items) != 4 {
		t.Fatalf("messages=%d", len(messages.Items))
	}
	encoded := string(jsoncompat.EncodeCompact(turn))
	if !strings.Contains(encoded, "3 files") || !strings.Contains(encoded, "答完了") {
		t.Fatalf("turn=%s", encoded)
	}
	if again, err := read(id); err != nil || again != nil {
		t.Fatalf("unchanged read=%v err=%v", again, err)
	}
}

func TestTranscriptReaderCleansStringUserContent(t *testing.T) {
	home := t.TempDir()
	const id = "sess-pasted"
	path := filepath.Join(ProjectsDir(home), "Users-test-work", id+".jsonl")
	writeTranscript(t, path, `{"type":"message","role":"user","content":"<system-reminder>内部</system-reminder>\n<pasted_content id=\"ab12\">\ngit push 被拒\n</pasted_content id=\"ab12\">","cwd":"/work"}
{"type":"message","role":"assistant","content":[{"type":"text","text":"好"}]}
`)
	snapshot, err := TranscriptReader(home)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	messages := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array)
	text, _ := messages.Items[0].(*jsoncompat.Object).MustGet("text").(string)
	if strings.Contains(text, "pasted_content") || strings.Contains(text, "内部") || !strings.Contains(text, "git push 被拒") {
		t.Fatalf("user text=%q", text)
	}
}

func TestTranscriptReaderRendersSlashCommand(t *testing.T) {
	home := t.TempDir()
	const id = "sess-command"
	path := filepath.Join(ProjectsDir(home), "Users-test-work", id+".jsonl")
	writeTranscript(t, path, `{"type":"message","role":"user","content":[{"type":"input_text","text":"<command-name>/status</command-name>"}],"cwd":"/work"}
{"type":"message","role":"user","content":[{"type":"input_text","text":"真正的问题"}]}
`)
	snapshot, err := TranscriptReader(home)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 2 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	user := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array).Items[0].(*jsoncompat.Object)
	command, _ := user.MustGet("slashCommand").(*jsoncompat.Object)
	if user.MustGet("text") != "/status" || command == nil || command.MustGet("name") != "/status" {
		t.Fatalf("user=%s", jsoncompat.EncodeCompact(user))
	}
	if snapshot.Title != "真正的问题" {
		t.Fatalf("title=%q", snapshot.Title)
	}
}

func TestReadHistoryDerivesContextUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sess-usage.jsonl")
	lines := []string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"问题"}]}`,
		`{"type":"function_call","name":"Bash","providerData":{"rawUsage":{"prompt_tokens":162052,"completion_tokens":188}}}`,
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"答复"}],"providerData":{"rawUsage":{"prompt_tokens":165760,"completion_tokens":3048}}}`,
		`{"type":"session-meta","providerData":{}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := readHistory(path, false)
	if err != nil || snapshot == nil || snapshot.Usage == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	if snapshot.Usage.MustGet("used") != jsoncompat.Num64(165760) {
		t.Fatalf("usage=%s", jsoncompat.EncodeCompact(snapshot.Usage))
	}
}

// CodeBuddy CLI / WorkBuddy 的真实转录把思考、工具调用与结果写成独立记录。
func TestTranscriptReaderReadsStandaloneToolAndReasoningRecords(t *testing.T) {
	home := t.TempDir()
	const id = "sess-real"
	writeTranscript(t, filepath.Join(DesktopProjectsDir(home), "Users-test-work", id+".jsonl"),
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"看看目录"}],"cwd":"/work","timestamp":1000}
{"type":"reasoning","content":[],"rawContent":[{"type":"reasoning_text","text":"先列目录"}],"timestamp":1100}
{"type":"function_call","callId":"c1","name":"Bash","arguments":"{\"command\":\"ls -la\"}","timestamp":1200}
{"type":"function_call_result","callId":"c1","name":"Bash","status":"completed","output":{"type":"text","text":"3 files"},"timestamp":1300}
{"type":"function_call","callId":"c2","name":"Write","arguments":"{\"file_path\":\"/work/a.md\"}","timestamp":1400}
{"type":"function_call_result","callId":"c2","name":"Write","status":"incomplete","output":{"type":"text","text":"Error: File has not been read yet"},"timestamp":1500}
{"type":"message","role":"assistant","content":[{"type":"output_text","text":"目录里有 3 个文件"}],"timestamp":1600}
`)
	snapshot, err := TranscriptReader(home)(id)
	if err != nil || snapshot == nil || len(snapshot.Turns) != 1 {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	messages, _ := snapshot.Turns[0].MustGet("messages").(*jsoncompat.Array)
	kinds := []string{}
	for _, item := range messages.Items {
		row := item.(*jsoncompat.Object)
		kind, _ := row.MustGet("kind").(string)
		kinds = append(kinds, kind)
	}
	if got := strings.Join(kinds, ","); got != "userMessage,agentThought,toolCall,toolCall,agentMessage" {
		t.Fatalf("kinds = %s\n%s", got, jsoncompat.EncodeCompact(messages))
	}
	encoded := string(jsoncompat.EncodeCompact(messages))
	for _, want := range []string{"先列目录", "ls -la", "3 files", "File has not been read yet", "目录里有 3 个文件"} {
		if !strings.Contains(encoded, want) {
			t.Fatalf("missing %q in %s", want, encoded)
		}
	}
	failed := messages.Items[3].(*jsoncompat.Object)
	if status, _ := failed.MustGet("status").(string); status != "failed" {
		t.Fatalf("incomplete tool result status = %q", status)
	}
}
