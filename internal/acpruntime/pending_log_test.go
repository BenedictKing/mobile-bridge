package acpruntime

// pending_log_test.go 覆盖待处理请求（权限卡 / 输入卡）的生命周期日志：新增、
// 被回答移除、被 Agent 撤销移除都要留一行可检索的记录（排查「卡片卡住 /
// 消失」类问题），且不记录请求正文。

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// captureLogs 把标准日志接到缓冲区，返回读取函数。
func captureLogs(t *testing.T) func() string {
	t.Helper()
	var buffer bytes.Buffer
	writer := log.Writer()
	flags := log.Flags()
	log.SetOutput(&buffer)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return func() string { return buffer.String() }
}

func pendingCount(session *Session) int {
	requests, _ := session.Snapshot().MustGet("requests").(*jsoncompat.Array)
	if requests == nil {
		return 0
	}
	return len(requests.Items)
}

func TestPendingRequestLogsAddAnswerAndCancel(t *testing.T) {
	read := captureLogs(t)
	session := retrySession("sess-pending")
	answered := make(chan string, 4)
	session.respondToAgent = func(rawID any, response any) error {
		answered <- jsoncompat.PyStr(rawID)
		return nil
	}
	allow := jsoncompat.NewObject()
	allow.Set("optionId", "allow_once")

	// 新增：权限卡与输入卡各一行，带 session 与 request，不带工具正文。
	permission := permissionRequest("perm-1")
	params := jsoncompat.NewObject()
	params.Set("toolCall", jsoncompat.NewObject())
	params.Set("options", &jsoncompat.Array{Items: []any{jsoncompat.NewObject()}})
	params.MustGet("options").(*jsoncompat.Array).Items[0].(*jsoncompat.Object).Set("optionId", "allow_once")
	permission.Set("params", params)
	session.onRequest(permission, func(any) {})
	input := jsoncompat.NewObject()
	input.Set("id", "input-1")
	input.Set("method", "elicitation/create")
	input.Set("params", jsoncompat.NewObject())
	session.onRequest(input, func(any) {})
	if pendingCount(session) != 2 {
		t.Fatalf("expected two pending requests, got %d", pendingCount(session))
	}
	logs := read()
	for _, want := range []string{"session=sess-pending", "request=perm-1", "kind=permission", "request=input-1", "kind=input"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("新增日志缺少 %q: %q", want, logs)
		}
	}
	if added := strings.Count(logs, "待处理请求新增"); added != 2 {
		t.Fatalf("新增日志应有 2 行，实际 %d: %q", added, logs)
	}

	// 用户回答：移除并记一行来源 user。
	if err := session.Respond("perm-1", allow); err != nil {
		t.Fatalf("respond: %v", err)
	}
	select {
	case <-answered:
	case <-time.After(3 * time.Second):
		t.Fatal("answer never reached the agent")
	}
	if pendingCount(session) != 1 {
		t.Fatalf("answered request still pending: %d", pendingCount(session))
	}
	logs = read()
	if line := firstLineContaining(logs, "request=perm-1", "source=user"); !strings.Contains(line, "待处理请求已回答") {
		t.Fatalf("回答移除日志缺失: %q", logs)
	}

	// Jev 自动放行：同样移除，来源记 jev。
	inputAgain := jsoncompat.NewObject()
	inputAgain.Set("id", "input-2")
	inputAgain.Set("method", "elicitation/create")
	inputAgain.Set("params", jsoncompat.NewObject())
	session.onRequest(inputAgain, func(any) {})
	cancelInput := jsoncompat.NewObject()
	cancelInput.Set("action", "cancel")
	if err := session.respond("input-2", cancelInput, "jev"); err != nil {
		t.Fatalf("respond as jev: %v", err)
	}
	logs = read()
	if line := firstLineContaining(logs, "request=input-2", "source=jev"); !strings.Contains(line, "待处理请求已回答") {
		t.Fatalf("自动放行的移除日志缺失: %q", logs)
	}

	// Agent 主动撤销：移除并记一行来源 agent_cancel。
	cancel := jsoncompat.NewObject()
	cancel.Set("method", "$/cancel_request")
	cancelParams := jsoncompat.NewObject()
	cancelParams.Set("id", "input-1")
	cancel.Set("params", cancelParams)
	session.onNotification(cancel)
	if pendingCount(session) != 0 {
		t.Fatalf("cancelled request still pending: %d", pendingCount(session))
	}
	logs = read()
	if line := firstLineContaining(logs, "request=input-1", "source=agent_cancel"); !strings.Contains(line, "待处理请求已撤销") {
		t.Fatalf("撤销移除日志缺失: %q", logs)
	}
	// 未知请求的撤销不刷屏。
	before := len(strings.Split(logs, "\n"))
	cancelParams.Set("id", "missing")
	session.onNotification(cancel)
	if after := len(strings.Split(read(), "\n")); after != before {
		t.Fatal("撤销不存在的请求不应打日志")
	}
	// 日志不携带请求正文。
	if strings.Contains(logs, "allow_once") {
		t.Fatalf("日志不应包含回应内容: %q", logs)
	}
}

// 回合被取消或会话被回收时，未回答的请求被批量作废：记一条汇总，不逐条刷屏。
func TestPendingRequestFlushLogsSummary(t *testing.T) {
	script := `import json,sys
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method=="initialize": result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method=="session/new": result={"sessionId":"sess-flush"}
 elif method=="session/ping":
  for rid in ["perm-a","perm-b","perm-c"]:
   print(json.dumps({"jsonrpc":"2.0","id":rid,"method":"session/request_permission","params":{"sessionId":"sess-flush","options":[{"optionId":"allow_once","name":"允许","kind":"allow_once"}]}}),flush=True)
  result={}
 elif method is None:
  continue
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	read := captureLogs(t)
	manager := NewCommand(writeFakeAgent(t, script))
	defer manager.Close()
	session, err := manager.Create("seed", "/work", "flush", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Process.Request("session/ping", sessionParams(session.ID), 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if pendingCount(session) != 3 {
		t.Fatalf("expected three pending requests, got %d", pendingCount(session))
	}
	session.flushResponders()
	logs := read()
	if line := firstLineContaining(logs, "session=sess-flush", "count=3"); !strings.Contains(line, "待处理请求作废") {
		t.Fatalf("批量作废日志缺失: %q", logs)
	}
	if strings.Count(logs, "待处理请求作废") != 1 {
		t.Fatalf("批量作废应只记一行: %q", logs)
	}
}

// Agent 在 session/new 响应后立刻发来的反向请求（开场就问的权限 / 输入卡）
// 不能丢：此刻会话 id 还没换成 Agent 返回的原生 id，按 id 判归属会把它当成
// 兄弟会话的请求回一个 null。
func TestCreateKeepsRequestsArrivingDuringHandshake(t *testing.T) {
	script := `import json,sys
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id")
 if method=="initialize": result={"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"fake"},"authMethods":[]}
 elif method=="session/new":
  print(json.dumps({"jsonrpc":"2.0","id":ident,"result":{"sessionId":"sess-native"}}),flush=True)
  for rid in ["perm-a","perm-b","perm-c"]:
   print(json.dumps({"jsonrpc":"2.0","id":rid,"method":"session/request_permission","params":{"sessionId":"sess-native","options":[{"optionId":"allow_once","name":"允许","kind":"allow_once"}]}}),flush=True)
  continue
 elif method is None:
  continue
 else: result={}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	manager := NewCommand(writeFakeAgent(t, script))
	defer manager.Close()
	session, err := manager.Create("seed", "/work", "handshake", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 三张卡都要进待处理列表（读协程与 Create 并发，轮询等待），且仍可回答。
	deadline := time.Now().Add(3 * time.Second)
	for pendingCount(session) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if pendingCount(session) != 3 {
		t.Fatalf("handshake requests lost: pending=%d snapshot=%s", pendingCount(session), jsoncompat.EncodeCompact(session.Snapshot().MustGet("requests")))
	}
	allow := jsoncompat.NewObject()
	allow.Set("optionId", "allow_once")
	if err := session.Respond("perm-a", allow); err != nil {
		t.Fatalf("answer a handshake request: %v", err)
	}
	if pendingCount(session) != 2 {
		t.Fatalf("pending after answer = %d", pendingCount(session))
	}
}

func firstLineContaining(text string, needles ...string) string {
	for _, line := range strings.Split(text, "\n") {
		matched := true
		for _, needle := range needles {
			if !strings.Contains(line, needle) {
				matched = false
				break
			}
		}
		if matched {
			return line
		}
	}
	return ""
}
