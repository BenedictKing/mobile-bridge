//go:build !windows

package httpd

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopQueueKeepsOwnerAndSubmissionIdentity(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	for _, tc := range []struct {
		name, mode, status string
		adds               int
	}{
		{"acknowledged", "send", SubAccepted, 1},
		{"acknowledgement lost", "send", SubUnknown, 1},
		{"unsupported runtime", "send", SubFailed, 0},
		{"immediate steering", "steer", SubFailed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newConcurrencyHarness(t)
			t.Cleanup(env.bridge.Close)
			env.threadID = "6aaaaaaa-1111-4222-8333-444455556666"
			storeOrdinarySource(t, env, t.TempDir())
			dir := t.TempDir()
			env.server.Queue = mustLoadSubmissions(t, filepath.Join(dir, "submissions.json"))
			logPath := filepath.Join(dir, "methods")
			script := `import json, sys
for line in sys.stdin:
 m=json.loads(line)
 if "id" not in m: continue
 method=m["method"]; params=m["params"]; response={"id":m["id"],"result":{}}
 with open(` + jsonText(logPath) + `, "a") as log: log.write(method+"\n")
 if method=="thread/queue/list":
  response["result"]={"data":[]}
  if ` + jsonText(tc.name) + `=="unsupported runtime": response={"id":m["id"],"error":{"code":-32601,"message":"method not found"}}
 if method=="thread/queue/add":
  assert params["threadId"]==` + jsonText(env.threadID) + `
  assert params["input"][0]["text"]=="phone message"
  if ` + jsonText(tc.name) + `=="acknowledgement lost": sys.exit(0)
  response["result"]={"queuedSubmission":{"id":"native-id","clientUserMessageId":params["clientUserMessageId"]}}
 print(json.dumps(response),flush=True)
`
			env.bridge.Executable = filepath.Join(dir, "codex")
			if err := os.WriteFile(env.bridge.Executable, []byte("#!"+python+"\n"+script), 0700); err != nil {
				t.Fatal(err)
			}
			const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
			path := "/api/sessions/" + env.threadID + "/send"
			body := `{"id":"` + id + `","text":"phone message","mode":"` + tc.mode + `"}`
			first := env.request("POST", path, body)
			if tc.status == SubAccepted {
				if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "native-id") {
					t.Fatalf("missing desktop queue receipt: %d %s", first.Code, first.Body.String())
				}
			} else if first.Code != http.StatusConflict {
				t.Fatalf("expected rejected or unknown write: %d %s", first.Code, first.Body.String())
			}
			second := env.request("POST", path, body)
			if tc.status == SubAccepted && !strings.Contains(second.Body.String(), "native-id") {
				t.Fatalf("retry lost its native queue receipt: %s", second.Body.String())
			}
			entry := env.server.Queue.get(env.threadID, id)
			trace, _ := os.ReadFile(logPath)
			if entry == nil || entry.Status != tc.status || env.bridge.IsCLI(env.threadID) || strings.Contains(string(trace), "thread/resume") || strings.Count(string(trace), "thread/queue/add") != tc.adds {
				t.Fatalf("unexpected route or receipt: %+v; %s", entry, trace)
			}
		})
	}
}

func TestDesktopReconnectUsesExistingSharedDaemon(t *testing.T) {
	f := newOrdinaryCLIFixture(t, true, false)
	f.loaded.Store(true)
	path := filepath.Join(f.env.bridge.Home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.env.bridge.CLIPath, path); err != nil {
		t.Fatal(err)
	}
	base := "/api/sessions/" + f.env.threadID
	read := f.env.request(http.MethodGet, base, "")
	if read.Code != http.StatusOK || f.resumes.Load() != 0 {
		t.Fatal("reading history subscribed to the writer")
	}
	live := f.env.request(http.MethodPost, base+"/reconnect", `{"activate":true}`)
	state := f.env.request(http.MethodGet, base+"/execution", "")
	if live.Code != http.StatusOK || state.Code != http.StatusOK || !strings.Contains(state.Body.String(), `"executionTransport": "sharedDaemon"`) ||
		!strings.Contains(state.Body.String(), `"executionTarget": "desktop"`) || f.resumes.Load() != 1 || f.sends.Load() != 0 {
		t.Fatalf("HTTP did not attach to the running desktop: %s / %s", live.Body.String(), state.Body.String())
	}
}
