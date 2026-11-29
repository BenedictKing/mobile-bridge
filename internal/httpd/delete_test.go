package httpd

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func sessionDeleteClient(t *testing.T, server *Server, token, csrf string) func(string) (int, map[string]string) {
	t.Helper()
	api := httptest.NewUnstartedServer(server)
	addr := api.Listener.Addr().(*net.TCPAddr)
	server.Port = addr.Port
	server.AddListenHost(addr.IP.String(), true)
	api.Start()
	t.Cleanup(api.Close)
	return func(id string) (int, map[string]string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, api.URL+"/api/sessions/"+id+"/delete?host=local", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", api.URL)
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("HTTP %d: %v", resp.StatusCode, err)
		}
		return resp.StatusCode, body
	}
}

func TestSessionDeleteRetriesAfterStorageFailure(t *testing.T) {
	dir := t.TempDir()
	server, token, csrf := newFeatureServer(t, dir)
	parent := filepath.Join(dir, "offline")
	path := filepath.Join(parent, "hidden-sessions.json")
	server.Hidden = LoadHiddenSessions(path)
	manager := acpruntime.NewCommand(teamsWarmupAgent(t, dir))
	t.Cleanup(manager.Close)
	manager.Created = acpruntime.LoadCreated(filepath.Join(dir, "created.json"))
	server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
	session, err := manager.Create("local-placeholder", dir, "临时会话", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const backend = "sess_backend"
	manager.Canonical = func(id string) string {
		if id == session.ID {
			return backend
		}
		return ""
	}
	ids := []string{backend, session.ID}
	const submissionID = "6aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, id := range ids {
		if _, _, err := server.Queue.enqueue(id, submissionID, "待派发", "queue", "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		server.projectionSlotFor(id)
	}
	remove := sessionDeleteClient(t, server, token, csrf)
	status, body := remove(backend)
	if status != http.StatusInternalServerError || !strings.Contains(body["error"], "隐藏记录保存失败") || body["mode"] != "" {
		t.Errorf("父目录缺失时返回 HTTP %d %v", status, body)
	}
	if manager.Peek(backend) != session || session.IsClosed() {
		t.Error("保存失败丢失了原 ACP 句柄")
	}
	for _, id := range ids {
		hidden, queued, projected := server.Hidden.Hidden(id), server.Queue.get(id, submissionID), server.lookupProjection(id) != nil
		if hidden || queued == nil || queued.Status != SubQueued || !projected {
			t.Errorf("保存失败后 %s 的状态改变：hidden=%v queue=%v projection=%v", id, hidden, queued, projected)
		}
	}
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	status, body = remove(backend)
	if status != http.StatusOK || body["mode"] != "hidden" || body["id"] != backend || body["warning"] != "" {
		t.Fatalf("恢复目录后重试返回 HTTP %d %v", status, body)
	}
	reloaded := LoadHiddenSessions(path)
	queue := mustLoadSubmissions(t, filepath.Join(dir, "submissions.json"))
	for _, id := range ids {
		if !server.Hidden.Hidden(id) || !reloaded.Hidden(id) || manager.Peek(id) != nil || !session.IsClosed() {
			t.Errorf("重试后 %s 的隐藏记录或 ACP 句柄有误", id)
		}
		if server.Queue.get(id, submissionID) != nil || queue.get(id, submissionID) != nil || server.lookupProjection(id) != nil {
			t.Errorf("重试后 %s 的队列或投影未清理", id)
		}
		if status, body := remove(id); status != http.StatusOK || body["mode"] != "hidden" {
			t.Errorf("重复删除 %s 返回 HTTP %d %v", id, status, body)
		}
	}
}

func TestSessionDeleteMemoryOnlyDoesNotAttachColdSession(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "agent-started")
	manager := acpruntime.NewCommand([]string{python, "-c", `import pathlib,sys; pathlib.Path(sys.argv[1]).touch()`, marker})
	t.Cleanup(manager.Close)
	const id, sibling, backend = "local-unattached", "local-older-placeholder", "sess_cold"
	manager.Canonical = func(placeholder string) string {
		if placeholder == id || placeholder == sibling {
			return backend
		}
		return ""
	}
	manager.Created = acpruntime.LoadCreated(filepath.Join(dir, "created.json"))
	manager.Created.Remember(manager.Kind, sibling, dir, "", 1)
	manager.NativeListExclusive = true
	manager.NativeList = func() []*jsoncompat.Object {
		row := jsoncompat.NewObject()
		row.Set("sessionId", backend)
		row.Set("cwd", dir)
		return []*jsoncompat.Object{row}
	}
	server, token, csrf := newFeatureServer(t, dir)
	unrelated := acpruntime.NewCommand(manager.Command)
	t.Cleanup(unrelated.Close)
	server.ACPAgents = map[string]*acpruntime.Manager{"aaa": unrelated, "zcode": manager}
	server.Hidden = LoadHiddenSessions("")
	remove := sessionDeleteClient(t, server, token, csrf)
	if status, body := remove(id); status != http.StatusOK || body["mode"] != "hidden" {
		t.Fatalf("内存模式返回 HTTP %d %v", status, body)
	}
	for _, alias := range []string{id, backend, sibling} {
		if !server.Hidden.Hidden(alias) {
			t.Errorf("内存模式漏掉别名 %s", alias)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("隐藏未连接的会话时启动了 Agent: %v", err)
	}
}

func TestSessionDeleteMaterializesOnWrapperExit(t *testing.T) {
	dir := t.TempDir()
	server, token, csrf := newFeatureServer(t, dir)
	command := teamsWarmupAgent(t, dir)
	// 模拟关闭窗口：只有收到终止信号或 stdin EOF 后，wrapper 才写出原生映射。
	wrapper := `import atexit,json,runpy,signal,sys
def materialize():
 with open(sys.argv[2], "w") as f:
  json.dump({sys.argv[3]: {"zcodeSid": sys.argv[4]}}, f)
atexit.register(materialize)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
runpy.run_path(sys.argv[1], run_name="__main__")`
	manager := acpruntime.NewCommand([]string{command[0], "-u", "-c", wrapper, command[2],
		filepath.Join(dir, "acp-lazy-sessions.json"), queuePlaceholder, queueBackend})
	manager.Canonical = queueLazyCanonical(dir)
	server.ACP = manager
	t.Cleanup(manager.Close)
	open := func(id string) *acpruntime.Session {
		t.Helper()
		session, err := manager.Open(id, dir, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	placeholder, backend := open(queuePlaceholder), open(queueBackend)
	const submission = "8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if _, _, err := server.Queue.enqueue(queueBackend, submission, "尚未物化", "queue", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	remove := sessionDeleteClient(t, server, token, csrf)
	if status, body := remove(queuePlaceholder); status != http.StatusOK || body["mode"] != "hidden" {
		t.Fatalf("delete: %d %v", status, body)
	}
	if !placeholder.IsClosed() || !backend.IsClosed() || manager.Peek(queueBackend) != nil || server.Queue.get(queueBackend, submission) != nil {
		t.Fatal("关闭时物化的会话仍有句柄或排队项")
	}
	restarted, _, _ := newFeatureServer(t, dir)
	restarted.ACP = acpruntime.NewCommand(command)
	restarted.ACP.Canonical = queueLazyCanonical(dir)
	t.Cleanup(restarted.ACP.Close)
	if !restarted.hiddenSession(queueBackend) {
		t.Fatal("重新加载隐藏文件后后端 ID 再次可见")
	}
	if session, err := restarted.ACP.Open(queueBackend, dir, 3*time.Second); err == nil || session != nil {
		t.Fatalf("重新加载后仍能打开后端 ID: %v", err)
	}
}

func TestCodexDeleteResponseAndFallback(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	for _, testCase := range []struct {
		name       string
		fails      bool
		missingDir bool
		status     int
		mode       string
	}{
		{name: "native delete independent of hide storage", missingDir: true, status: http.StatusOK, mode: "deleted"},
		{name: "legacy runtime falls back to hidden", fails: true, status: http.StatusOK, mode: "hidden"},
		{name: "legacy fallback storage error", fails: true, missingDir: true, status: http.StatusInternalServerError},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			script := `import json,sys
FAIL = ` + map[bool]string{true: "True", false: "False"}[testCase.fails] + `
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method=="initialize": result={"ok":True}
 elif method=="thread/delete" and FAIL:
  print(json.dumps({"jsonrpc":"2.0","id":ident,"error":{"code":-32601,"message":"thread/delete unavailable"}}),flush=True)
  continue
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
			executable := filepath.Join(t.TempDir(), "app-server")
			if err := os.WriteFile(executable, []byte("#!"+python+"\n"+script), 0o700); err != nil {
				t.Fatal(err)
			}
			bridge := codex.New(t.TempDir(), "unused-endpoint")
			bridge.Executable = executable
			dir := t.TempDir()
			server, token, csrf := newFeatureServer(t, dir)
			server.Codex = bridge
			if testCase.missingDir {
				server.Hidden = LoadHiddenSessions(filepath.Join(dir, "missing", "hidden-sessions.json"))
			}
			threadID := "8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			remove := sessionDeleteClient(t, server, token, csrf)
			status, body := remove(threadID)
			if status != testCase.status || body["mode"] != testCase.mode {
				t.Fatalf("delete status=%d body=%v", status, body)
			}
			wantHidden := testCase.mode == "hidden"
			if (body["warning"] != "") != wantHidden || (wantHidden && !strings.Contains(body["warning"], "thread/delete unavailable")) ||
				strings.Contains(body["error"], "隐藏记录保存失败") != (status == http.StatusInternalServerError) {
				t.Fatalf("unexpected warning/error: %v", body)
			}
			if server.Hidden.Hidden(threadID) != wantHidden || LoadHiddenSessions(server.Hidden.path).Hidden(threadID) != wantHidden {
				t.Fatalf("in-memory/on-disk hide state should both be %v", wantHidden)
			}
		})
	}
}
