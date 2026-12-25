package httpd

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/codebuddy"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestDSHReadRoutesUseNativeHistoryWithoutStartingAgent(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	marker := filepath.Join(t.TempDir(), "agent-started")
	t.Setenv("ACP_HTTP_START_MARKER", marker)
	manager := acpruntime.NewCommand([]string{python, "-u", "-c",
		`import os; open(os.environ["ACP_HTTP_START_MARKER"], "w").write("started")`})
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object {
		row := jsoncompat.NewObject()
		row.Set("sessionId", "session-history")
		row.Set("cwd", "/work")
		return []*jsoncompat.Object{row}
	}
	manager.NativeTranscript = func(string) (*acpview.NativeSnapshot, error) {
		turn := jsoncompat.NewObject()
		turn.Set("id", "turn-history")
		turn.Set("status", "completed")
		message := jsoncompat.NewObject()
		message.Set("id", "user-history")
		message.Set("kind", "userMessage")
		message.Set("role", "user")
		message.Set("text", "只读历史问题")
		turn.Set("messages", &jsoncompat.Array{Items: []any{message}})
		return &acpview.NativeSnapshot{Title: "DSH 原生历史", Turns: []*jsoncompat.Object{turn}}, nil
	}
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"dsh": manager}
	t.Cleanup(manager.Close)
	server.PreloadRecentSessions()

	view := featureRequest(server, token, csrf, http.MethodGet,
		"/api/sessions/session-history?agent=dsh&cwd=/work", "")
	if view.Code != http.StatusOK {
		t.Fatalf("view status=%d body=%s", view.Code, view.Body.String())
	}
	for _, needle := range []string{"DSH 原生历史", "只读历史问题"} {
		if !strings.Contains(view.Body.String(), needle) {
			t.Fatalf("view missing %q: %s", needle, view.Body.String())
		}
	}
	// An attachable history view is NOT flagged read-only: the composer stays
	// live and the first mutation attaches in place. Only a desktop-owned
	// view carries the read-only banner.
	if strings.Contains(view.Body.String(), `"readOnly": true`) {
		t.Fatalf("history view flagged read-only: %s", view.Body.String())
	}
	timeline := featureRequest(server, token, csrf, http.MethodGet,
		"/api/sessions/session-history/timeline?limit=20", "")
	if timeline.Code != http.StatusOK || !strings.Contains(timeline.Body.String(), "只读历史问题") {
		t.Fatalf("timeline status=%d body=%s", timeline.Code, timeline.Body.String())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read routes started the agent: %v", err)
	}
}

func TestNativeAgentsReadRoutesNeverStartProcess(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	for _, kind := range []string{"zcode", "claude", "workbuddy", "kimi", "mcode", "opencode", "acpagent", "acpagent-review"} {
		t.Run(kind, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "agent-started")
			t.Setenv("ACP_HTTP_START_MARKER", marker)
			manager := acpruntime.NewCommand([]string{python, "-u", "-c",
				`import os; open(os.environ["ACP_HTTP_START_MARKER"], "w").write("started")`})
			manager.NativeListExclusive = true
			manager.NativeList = func() []*jsoncompat.Object {
				row := jsoncompat.NewObject()
				row.Set("sessionId", "session-history")
				row.Set("cwd", "/work")
				return []*jsoncompat.Object{row}
			}
			manager.NativeTranscript = func(string) (*acpview.NativeSnapshot, error) {
				turn := jsoncompat.NewObject()
				turn.Set("id", "turn-history")
				turn.Set("status", "completed")
				message := jsoncompat.NewObject()
				message.Set("id", "user-history")
				message.Set("kind", "userMessage")
				message.Set("role", "user")
				message.Set("text", "只读历史问题")
				turn.Set("messages", &jsoncompat.Array{Items: []any{message}})
				return &acpview.NativeSnapshot{Title: kind + " 原生历史", Turns: []*jsoncompat.Object{turn}}, nil
			}
			server, token, csrf := newFeatureServer(t, t.TempDir())
			server.ACPAgents = map[string]*acpruntime.Manager{kind: manager}
			t.Cleanup(manager.Close)
			source, err := server.migrationSourceView("session-history")
			if err != nil || stringField(source, "agent") != kind || !strings.Contains(migrationMessage(kind, source, "zh-CN", "main", ""), "只读历史问题") {
				t.Fatalf("cold migration source %s: %v", kind, err)
			}
			preview := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/session-history/permissions?preview=1", "")
			if preview.Code != http.StatusOK {
				t.Fatalf("permission preview: %d", preview.Code)
			}

			view := featureRequest(server, token, csrf, http.MethodGet,
				"/api/sessions/session-history?agent="+kind+"&cwd=/work", "")
			if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), kind+" 原生历史") {
				t.Fatalf("view status=%d body=%s", view.Code, view.Body.String())
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("read route started %s: %v", kind, err)
			}
		})
	}
}

// WorkBuddy 桌面 App 与 CodeBuddy CLI 的聊天同属 workbuddy：列表、详情和时间线都要
// 带上来源名称；CLI 的聊天不多出这个字段。
func TestDesktopChatCarriesItsOwnAgentLabel(t *testing.T) {
	home := t.TempDir()
	for root, id := range map[string]string{
		codebuddy.ProjectsDir(home):        "cli-1",
		codebuddy.DesktopProjectsDir(home): "app-1",
	} {
		dir := filepath.Join(root, "work")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}],"sessionId":"` + id + `","cwd":"/work","timestamp":1793340000000}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manager := acpruntime.NewCommand([]string{"false"})
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object { return codebuddy.ListSessions(home) }
	manager.NativeTranscript = codebuddy.NewTranscriptReader(home).Load
	manager.SessionLabel = func(id string) string { return codebuddy.SessionLabel(home, id) }
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"workbuddy": manager}
	t.Cleanup(manager.Close)

	list := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions", "")
	if list.Code != http.StatusOK || strings.Count(list.Body.String(), `"agentLabel": "WorkBuddy"`) != 1 ||
		strings.Count(list.Body.String(), `"agentLabel"`) != 1 {
		t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
	}
	for id, labelled := range map[string]bool{"app-1": true, "cli-1": false} {
		for _, path := range []string{"/api/sessions/" + id, "/api/sessions/" + id + "/timeline?limit=20"} {
			response := featureRequest(server, token, csrf, http.MethodGet, path, "")
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, `"agent": "workbuddy"`) ||
				strings.Contains(body, `"agentLabel": "WorkBuddy"`) != labelled || strings.Contains(body, `"agentLabel"`) != labelled {
				t.Errorf("%s status=%d labelled want %v body=%s", path, response.Code, labelled, body)
			}
		}
	}
}

// Reading opens pure history (no process); the first send attaches in place,
// so the phone can intervene in any listed chat without a manual upgrade.
func TestNativeHistorySendAttachesInPlace(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	marker := filepath.Join(t.TempDir(), "agent-started")
	t.Setenv("ACP_HTTP_START_MARKER", marker)
	script := `import json,os,sys
open(os.environ["ACP_HTTP_START_MARKER"], "w").write("started")
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method == "initialize": result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method == "session/load": result={"sessionId":m.get("params",{}).get("sessionId")}
 elif method == "session/prompt": result={"stopReason":"end_turn"}
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	path := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := acpruntime.NewCommand([]string{python, "-u", path})
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object {
		row := jsoncompat.NewObject()
		row.Set("sessionId", "session-attachable")
		row.Set("cwd", "/work")
		return []*jsoncompat.Object{row}
	}
	manager.NativeTranscript = func(string) (*acpview.NativeSnapshot, error) {
		turn := jsoncompat.NewObject()
		turn.Set("id", "turn-history")
		turn.Set("status", "completed")
		message := jsoncompat.NewObject()
		message.Set("id", "user-history")
		message.Set("kind", "userMessage")
		message.Set("role", "user")
		message.Set("text", "历史里的问题")
		turn.Set("messages", &jsoncompat.Array{Items: []any{message}})
		return &acpview.NativeSnapshot{Title: "可接入历史", Turns: []*jsoncompat.Object{turn}}, nil
	}
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}
	t.Cleanup(manager.Close)
	server.PreloadRecentSessions()

	view := featureRequest(server, token, csrf, http.MethodGet,
		"/api/sessions/session-attachable?agent=claude&cwd=/work", "")
	if view.Code != http.StatusOK || strings.Contains(view.Body.String(), `"readOnly": true`) {
		t.Fatalf("view status=%d body=%s", view.Code, view.Body.String())
	}
	// The jump panel rides on timeline meta: every prompt is listed even
	// though the loaded window only holds the newest rows.
	page := featureRequest(server, token, csrf, http.MethodGet,
		"/api/sessions/session-attachable/timeline?limit=1&agent=claude&cwd=/work", "")
	for _, needle := range []string{`"userIndex"`, "历史里的问题"} {
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), needle) {
			t.Fatalf("timeline status=%d missing %q: %s", page.Code, needle, page.Body.String())
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read route started the agent: %v", err)
	}

	send := featureRequest(server, token, csrf, http.MethodPost,
		"/api/sessions/session-attachable/send?agent=claude&cwd=/work", `{"id":"1f0e1ad4-9a53-4f3a-8b52-3ab6cb9f10d1","text":"手机直接介入","mode":"send"}`)
	if send.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", send.Code, send.Body.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("send did not attach the agent: %v", err)
	}
}

// 网关重启后未连接的聊天只有历史句柄，没有 Agent 下发的模型选项。模型对话框
// 读目录时要连上这个聊天取真实列表与当前值，而不是只剩「自定义模型」。
func TestHistoryChatModelCatalogFillsAgentModels(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	starts := filepath.Join(t.TempDir(), "agent-starts")
	t.Setenv("ACP_HTTP_START_MARKER", starts)
	script := `import json,os,sys
open(os.environ["ACP_HTTP_START_MARKER"], "a").write("started\n")
OPTIONS=[{"id":"model","category":"model","type":"select","currentValue":"opus","options":[{"value":"default","name":"Default"},{"value":"opus","name":"Opus"}]}]
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method == "initialize": result={"protocolVersion":1,"agentCapabilities":{"loadSession":True},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method == "session/load": result={"sessionId":m.get("params",{}).get("sessionId"),"configOptions":OPTIONS}
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	path := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := acpruntime.NewCommand([]string{python, "-u", path})
	manager.CustomModels = true
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object {
		var rows []*jsoncompat.Object
		for _, id := range []string{"session-a"} {
			row := jsoncompat.NewObject()
			row.Set("sessionId", id)
			row.Set("cwd", "/work")
			rows = append(rows, row)
		}
		return rows
	}
	manager.NativeTranscript = func(string) (*acpview.NativeSnapshot, error) {
		return &acpview.NativeSnapshot{Title: "历史聊天", Model: "claude-opus-5-5"}, nil
	}
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}
	t.Cleanup(manager.Close)
	server.PreloadRecentSessions()

	// 打开聊天时页面会发出的读取：都不能启动 Agent。恢复会话会往转录追加内容，
	// 同一会话可能正由终端使用。
	for _, path := range []string{"?agent=claude&cwd=/work", "/timeline?limit=1&agent=claude&cwd=/work",
		"/catalog?kind=skills&agent=claude&cwd=/work", "/permissions?preview=1&agent=claude&cwd=/work",
		"/catalog?kind=models&preview=1&agent=claude&cwd=/work"} {
		opened := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/session-a"+path, "")
		if strings.Contains(path, "kind=models") && (opened.Code != http.StatusOK || !strings.Contains(opened.Body.String(), `"deferred": true`)) {
			t.Fatalf("preview catalog status=%d body=%s", opened.Code, opened.Body.String())
		}
		if _, err := os.Stat(starts); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("GET %s started the agent: %v", path, err)
		}
	}

	first := featureRequest(server, token, csrf, http.MethodGet,
		"/api/sessions/session-a/catalog?kind=models&agent=claude&cwd=/work", "")
	for _, needle := range []string{`"id": "opus"`, `"id": "default"`, `"currentModel": "opus"`, `"customModels": true`} {
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), needle) {
			t.Fatalf("first catalog status=%d missing %q: %s", first.Code, needle, first.Body.String())
		}
	}
	if _, err := os.Stat(starts); err != nil {
		t.Fatalf("catalog did not attach the chat: %v", err)
	}
}
