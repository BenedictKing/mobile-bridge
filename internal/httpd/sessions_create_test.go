package httpd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A definitely failed ACP create (wrapper install error before launch, or an
// agent error reply to session/new) must free the request id: the phone keeps
// the same id for an unchanged dialog, so a retained claim would answer
// "上次创建结果尚不确定" to every retry.
func TestSessionsCreateRetriesDefiniteFailure(t *testing.T) {
	env := newTeamTestEnv(t, "queued", true, func(t *testing.T, dir string) []string {
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Skip(err)
		}
		script := `import json,os,sys
DIR = "` + dir + `"
def attempt():
 path=os.path.join(DIR,"attempts.txt")
 try:
  with open(path) as fh: n=int(fh.read())
 except FileNotFoundError: n=0
 n+=1
 with open(path,"w") as fh: fh.write(str(n))
 return n
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method == "initialize":
  result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method == "session/new":
  n=attempt()
  if n == 2:
   print(json.dumps({"jsonrpc":"2.0","id":ident,"error":{"code":-32603,"message":"Internal error: spawn Unknown system error -88"}}),flush=True)
   continue
  result={"sessionId":"km-new-"+str(n),"modes":{"currentModeId":"default","availableModes":[{"id":"default"}]},"configOptions":[]}
 else:
  result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
		path := filepath.Join(t.TempDir(), "agent.py")
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return []string{python, "-u", path}
	})
	env.server.Creations = mustLoadCreations(t, filepath.Join(env.dataDir, "creations.json"))
	const requestID = "5aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	payload := fmt.Sprintf(`{"id":%q,"title":"新聊天","project":%q,"cwd":%q,"agent":"kimi"}`, requestID, env.dataDir, env.dataDir)

	env.manager.Prepare = func() error { return errors.New("未找到 npm") }
	response := env.request(http.MethodPost, "/api/sessions", payload)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "未找到 npm") {
		t.Fatalf("包装层未就绪应返回原错误: %d %s", response.Code, response.Body.String())
	}
	env.manager.Prepare = nil

	response = env.request(http.MethodPost, "/api/sessions", payload)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "-88") {
		t.Fatalf("Agent 明确报错应返回原错误: %d %s", response.Code, response.Body.String())
	}
	response = env.request(http.MethodPost, "/api/sessions", payload)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "km-new-3") {
		t.Fatalf("同内容重试应重新创建: %d %s", response.Code, response.Body.String())
	}
	raw, err := os.ReadFile(filepath.Join(env.dataDir, "attempts.txt"))
	if err != nil || string(raw) != "3" {
		t.Fatalf("初始、失败、重试应各创建一次（Prepare 失败不启动进程）: %q %v", raw, err)
	}
	response = env.request(http.MethodPost, "/api/sessions", payload)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "km-new-3") {
		t.Fatalf("成功后的重试应回放同一聊天: %d %s", response.Code, response.Body.String())
	}
}

// A claim left without an id (e.g. by a gateway that predates claim release)
// answers with a machine-readable code so the dialog can drop the request id
// instead of resubmitting it forever.
func TestSessionsCreateUncertainClaimCarriesCode(t *testing.T) {
	env := newTeamTestEnv(t, "queued", true)
	env.server.Creations = mustLoadCreations(t, filepath.Join(env.dataDir, "creations.json"))
	const requestID = "6aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if _, claimed, err := env.server.Creations.begin(requestID, &creationEntry{Agent: "kimi", Project: env.dataDir,
		Title: "新聊天", Host: "local", ProjectCwd: env.dataDir}); err != nil || !claimed {
		t.Fatalf("seed claim: %v %v", claimed, err)
	}
	payload := fmt.Sprintf(`{"id":%q,"title":"新聊天","project":%q,"cwd":%q,"agent":"kimi"}`, requestID, env.dataDir, env.dataDir)
	response := env.request(http.MethodPost, "/api/sessions", payload)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code": "creation_uncertain"`) {
		t.Fatalf("遗留占位应返回 creation_uncertain: %d %s", response.Code, response.Body.String())
	}
}
