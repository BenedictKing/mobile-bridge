//go:build !windows

package httpd

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/command"
)

func TestNativeCompactionNeverEntersDesktopQueue(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	for _, text := range []string{"/compact", "/compact 保留主要历史\n\n继续实现"} {
		id := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		if text != "/compact" {
			id = "bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		}
		body, err := json.Marshal(map[string]string{"id": id, "text": text})
		if err != nil {
			t.Fatal(err)
		}
		response := f.env.request(http.MethodPost, "/api/sessions/"+f.env.threadID+"/send", string(body))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "原生压缩需要实时执行连接") || f.sends.Load() != 0 || f.resumes.Load() != 0 {
			t.Fatalf("native compaction acquired a writer or entered the desktop queue: %d %s", response.Code, response.Body.String())
		}
		receipt, err := f.env.server.sendCodexInput(true, f.env.threadID, "id", text, "send", "default", nil, nil)
		if receipt != nil || !command.IsRejected(err) {
			t.Fatalf("native compaction without a live writer was not rejected: %v %v", receipt, err)
		}
	}
}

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

func TestCLIConflictExplicitDesktopHandoffRetriesOriginalSubmission(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	f := newOrdinaryCLIFixture(t, false, false)
	db, err := sql.Open("sqlite", filepath.Join(f.env.bridge.Home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	threadID := "6aaaaaaa-1111-4222-8333-444455556666"
	_, err = db.Exec("UPDATE threads SET id = ? WHERE id = ?", threadID, f.env.threadID)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.env.threadID = threadID
	dir := t.TempDir()
	trace := filepath.Join(dir, "native-submission")
	f.env.bridge.Executable = filepath.Join(dir, "codex")
	script := `import json,sys
for line in sys.stdin:
 m=json.loads(line)
 if "id" not in m: continue
 method=m["method"]; params=m["params"]; result={}
 if method=="thread/queue/list": result={"data":[]}
 if method=="thread/queue/add":
  with open(` + jsonText(trace) + `,"a") as f: f.write(json.dumps(params,ensure_ascii=False)+"\n")
  result={"queuedSubmission":{"id":"desktop-retry","clientUserMessageId":params["clientUserMessageId"]}}
 print(json.dumps({"id":m["id"],"result":result}),flush=True)
`
	if err := os.WriteFile(f.env.bridge.Executable, []byte("#!"+python+"\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "open"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.env.bridge.RegisterCLI(f.env.threadID, f.cwd)
	f.writerBusy.Store(true)
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	base := "/api/sessions/" + f.env.threadID
	if first := f.env.request("POST", base+"/send", `{"id":"`+id+`","text":"继续"}`); first.Code != http.StatusConflict {
		t.Fatalf("expected the CLI writer conflict: %d %s", first.Code, first.Body.String())
	}
	if handoff := f.env.request("POST", base+"/execution", `{"target":"desktop"}`); handoff.Code != http.StatusOK {
		t.Fatalf("explicit handoff failed: %d %s", handoff.Code, handoff.Body.String())
	}
	response := f.env.request("POST", base+"/queue", `{"id":"`+id+`","action":"send"}`)
	entry := f.env.server.Queue.get(f.env.threadID, id)
	if response.Code != http.StatusOK || entry.Status != SubAccepted || entry.DesktopQueueID != "desktop-retry" || f.env.bridge.IsCLI(f.env.threadID) || f.sends.Load() != 0 {
		t.Fatalf("desktop retry failed or used the CLI writer: %d %s %+v", response.Code, response.Body.String(), entry)
	}
	if again := f.env.request("POST", base+"/queue", `{"id":"`+id+`","action":"send"}`); again.Code != http.StatusConflict {
		t.Fatalf("accepted submission was retryable: %d %s", again.Code, again.Body.String())
	}
	raw, err := os.ReadFile(trace)
	if err != nil || strings.Count(string(raw), "\n") != 1 || !strings.Contains(string(raw), id) || !strings.Contains(string(raw), f.env.threadID) || !strings.Contains(string(raw), "继续") {
		t.Fatalf("original submission was changed or delivered twice: %s %v", raw, err)
	}
}
