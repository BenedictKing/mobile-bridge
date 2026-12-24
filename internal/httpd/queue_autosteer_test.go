package httpd

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acp"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/google/uuid"
)

// steerAgent keeps a "hold" turn open until <dir>/release exists and answers
// _session/steering: injected while the turn runs, promptRequired when idle,
// and a JSON-RPC error for text starting with "reject".
func steerAgent(t *testing.T, dir string) []string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	script := `import json,os,sys,threading,time
DIR = "` + dir + `"
LOCK = threading.Lock()
ACTIVE = [False]
def record(name, value):
 with open(os.path.join(DIR, name), "a") as fh:
  fh.write(value + "\n")
def respond(value):
 with LOCK:
  print(json.dumps(value),flush=True)
def result(ident, value):
 respond({"jsonrpc":"2.0","id":ident,"result":value})
def hold(ident):
 while not os.path.exists(os.path.join(DIR, "release")):
  time.sleep(0.05)
 ACTIVE[0] = False
 result(ident,{"stopReason":"end_turn"})
def text_of(blocks):
 return next((b.get("text","") for b in blocks or [] if isinstance(b,dict)),"")
for line in sys.stdin:
 m=json.loads(line); method=m.get("method"); ident=m.get("id"); params=m.get("params") or {}
 if method == "initialize":
  result(ident,{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":True}},"agentInfo":{"name":"fake"},"authMethods":[]})
 elif method == "session/list": result(ident,{"sessions":[]})
 elif method == "session/new": result(ident,{"sessionId":"km-queue","modes":{"currentModeId":"default","availableModes":[{"id":"default"}]},"configOptions":[]})
 elif method == "session/cancel": continue
 elif method == "session/prompt":
  text=text_of(params.get("prompt"))
  record("prompts.txt", text)
  if text.startswith("hold"):
   ACTIVE[0] = True
   threading.Thread(target=hold,args=(ident,),daemon=True).start()
  else: result(ident,{"stopReason":"end_turn"})
 elif method == "_session/steering":
  text=text_of(params.get("prompt"))
  record("steers.txt", text)
  record("steer-blocks.txt", ",".join(b.get("type","") for b in params.get("prompt") or [] if isinstance(b,dict)))
  if text.startswith("reject"):
   respond({"jsonrpc":"2.0","id":ident,"error":{"code":-32602,"message":"steering refused"}})
  elif ACTIVE[0]: result(ident,{"outcome":"injected"})
  else: result(ident,{"outcome":"promptRequired","reason":"noRunningTurn"})
 elif ident is not None: result(ident,{})
`
	path := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{python, "-u", path}
}

// startSteerSession creates km-queue on a steer-capable agent and leaves a
// "hold" turn running.
func startSteerSession(t *testing.T, agentDir string) (*Server, *acpruntime.Manager, func(method, target, body string) *httptest.ResponseRecorder) {
	t.Helper()
	command := steerAgent(t, agentDir)
	cwd := t.TempDir()
	server, token, csrf := newFeatureServer(t, t.TempDir())
	manager := acpruntime.NewCommand(command)
	manager.SteerMethod = "_session/steering"
	// Registered after the temp dirs so it runs before their removal: no
	// settle dispatch may write the ledger while the dirs are going away.
	t.Cleanup(func() {
		manager.AutoContinue = nil
		manager.Close()
	})
	server.ACPAgents = map[string]*acpruntime.Manager{"claude": manager}
	manager.AutoContinue = func(session *acpruntime.Session) { server.QueueSettleACP("claude", session) }
	request := func(method, target, body string) *httptest.ResponseRecorder {
		return featureRequest(server, token, csrf, method, target, body)
	}
	create := request(http.MethodPost, "/api/sessions",
		`{"agent":"claude","cwd":"`+cwd+`","title":"自动补充","id":"a1aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", create.Code, create.Body.String())
	}
	if send := request(http.MethodPost, "/api/sessions/km-queue/send",
		`{"text":"hold","mode":"send","id":"a2aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`); send.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", send.Code, send.Body.String())
	}
	waitFor(t, "hold turn active", func() bool {
		session := manager.Get("km-queue")
		return session != nil && session.Snapshot().MustGet("status") == "active"
	})
	return server, manager, request
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func queueText(t *testing.T, request func(method, target, body string) *httptest.ResponseRecorder, id, text, workMode string) {
	t.Helper()
	body := `{"text":"` + text + `","mode":"queue","id":"` + id + `"`
	if workMode != "" {
		body += `,"workMode":"` + workMode + `"`
	}
	if queued := request(http.MethodPost, "/api/sessions/km-queue/send", body+"}"); queued.Code != http.StatusOK ||
		!strings.Contains(queued.Body.String(), `"status": "queued"`) {
		t.Fatalf("queue status=%d body=%s", queued.Code, queued.Body.String())
	}
}

// A plain queued message rides into the running turn instead of waiting for it
// to end; a work-mode switch, or an agent without a steering RPC, still waits.
func TestQueuedMessageAutoSteersRunningTurn(t *testing.T) {
	agentDir := t.TempDir()
	server, manager, request := startSteerSession(t, agentDir)
	const steerID, planID = "a3aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "a4aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	queueText(t, request, steerID, "补充一句", "default")
	manager.SteerMethod = ""
	server.dispatchQueuedThread("km-queue", "", nil)
	if steers := recordedFile(agentDir, "steers.txt"); steers != "" {
		t.Fatalf("agent without steering RPC was steered: %q", steers)
	}
	manager.SteerMethod = "_session/steering"

	server.dispatchQueuedThread("km-queue", "", nil)
	if steers := recordedFile(agentDir, "steers.txt"); steers != "补充一句\n" {
		t.Fatalf("steers=%q", steers)
	}
	if entry := server.Queue.get("km-queue", steerID); entry == nil || entry.Status != SubAccepted {
		t.Fatalf("steered entry=%+v", entry)
	}
	if prompts := recordedFile(agentDir, "prompts.txt"); strings.Contains(prompts, "补充一句") {
		t.Fatalf("steered message also sent as a prompt: %q", prompts)
	}

	queueText(t, request, planID, "计划消息", "plan")
	server.dispatchQueuedThread("km-queue", "", nil)
	if entry := server.Queue.get("km-queue", planID); entry == nil || entry.Status != SubQueued {
		t.Fatalf("work-mode switch should wait for the turn: %+v", entry)
	}
	if steers := recordedFile(agentDir, "steers.txt"); strings.Contains(steers, "计划消息") {
		t.Fatalf("work-mode switch was steered: %q", steers)
	}
	settleSteerSession(t, server, manager, agentDir)
}

// A queued screenshot rides the steering RPC as an image block instead of
// waiting for the turn to end, so the plain message behind it is not held back
// either; both show up in the running turn as steered user rows.
func TestQueuedAttachmentAutoSteersRunningTurn(t *testing.T) {
	agentDir := t.TempDir()
	server, manager, request := startSteerSession(t, agentDir)
	const shotID, textID = "a5aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "a6aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	var shot bytes.Buffer
	if err := pngEncode(&shot); err != nil {
		t.Fatal(err)
	}
	server.Uploads = uploads.New(t.TempDir())
	upload := uuid.NewString()
	if _, err := server.Uploads.Put("km-queue", upload, "截屏.png", shot.Bytes()); err != nil {
		t.Fatal(err)
	}
	if queued := request(http.MethodPost, "/api/sessions/km-queue/send",
		`{"text":"看这张图","mode":"queue","id":"`+shotID+`","attachments":[{"id":"`+upload+`"}]}`); queued.Code != http.StatusOK {
		t.Fatalf("queue status=%d body=%s", queued.Code, queued.Body.String())
	}
	queueText(t, request, textID, "再补一句", "")
	server.dispatchQueuedThread("km-queue", "", nil)
	server.dispatchQueuedThread("km-queue", "", nil)
	if steers := recordedFile(agentDir, "steers.txt"); steers != "看这张图\n再补一句\n" {
		t.Fatalf("steers=%q", steers)
	}
	if blocks := recordedFile(agentDir, "steer-blocks.txt"); blocks != "text,text,image\ntext\n" {
		t.Fatalf("steer blocks=%q", blocks)
	}
	for _, id := range []string{shotID, textID} {
		if entry := server.Queue.get("km-queue", id); entry == nil || entry.Status != SubAccepted {
			t.Fatalf("entry %s=%+v", id, entry)
		}
	}
	turns := manager.Get("km-queue").Snapshot().MustGet("turns").(*jsoncompat.Array).Items
	items := turns[len(turns)-1].(*jsoncompat.Object).MustGet("messages").(*jsoncompat.Array).Items
	var steered []string
	for _, value := range items {
		message := value.(*jsoncompat.Object)
		if message.MustGet("steered") == true {
			text, _ := message.MustGet("text").(string)
			if list, _ := message.MustGet("attachments").(*jsoncompat.Array); list != nil {
				text += "+" + list.Items[0].(*jsoncompat.Object).MustGet("name").(string)
			}
			steered = append(steered, text)
		}
	}
	if got := strings.Join(steered, "|"); got != "看这张图+截屏.png|再补一句" {
		t.Fatalf("steered rows=%q", got)
	}
	settleSteerSession(t, server, manager, agentDir)
}

func pngEncode(out *bytes.Buffer) error {
	return png.Encode(out, image.NewRGBA(image.Rect(0, 0, 8, 8)))
}

// settleSteerSession ends the held turn and waits until the session is idle,
// so no ledger write is in flight when the temp dirs are removed.
func settleSteerSession(t *testing.T, server *Server, manager *acpruntime.Manager, agentDir string) {
	t.Helper()
	manager.AutoContinue = nil
	if err := os.WriteFile(filepath.Join(agentDir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "held turn settled", func() bool { return !manager.Get("km-queue").PromptRunning() })
}

// A refused steer goes back to the queue once, is not retried every pass, and
// is sent as a normal prompt when the turn settles.
func TestRefusedAutoSteerWaitsForTurnEnd(t *testing.T) {
	agentDir := t.TempDir()
	server, _, request := startSteerSession(t, agentDir)
	const id = "a5aaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	queueText(t, request, id, "reject 这条", "")
	server.dispatchQueuedThread("km-queue", "", nil)
	server.dispatchQueuedThread("km-queue", "", nil)
	if steers := recordedFile(agentDir, "steers.txt"); steers != "reject 这条\n" {
		t.Fatalf("refused steer should be tried once: %q", steers)
	}
	entry := server.Queue.get("km-queue", id)
	if entry == nil || entry.Status != SubQueued || !entry.NoAutoSteer || entry.QueueAttempts != 0 {
		t.Fatalf("refused entry=%+v", entry)
	}

	if err := os.WriteFile(filepath.Join(agentDir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "settle dispatch", func() bool {
		return strings.Contains(recordedFile(agentDir, "prompts.txt"), "reject 这条")
	})
	waitFor(t, "accepted entry", func() bool {
		entry := server.Queue.get("km-queue", id)
		return entry != nil && entry.Status == SubAccepted
	})
}

func TestSteerRefusedClassification(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"json-rpc error", &acp.Error{Message: "no active turn", Kind: acp.KindError}, true},
		{"auth required", &acp.Error{Message: "login", Kind: acp.KindAuthRequired}, true},
		{"before write", errors.New("网关正在关闭"), true},
		{"timeout", &acp.Error{Message: "timeout", Kind: acp.KindTimeout}, false},
		{"write unknown", &acp.Error{Message: "写入中断", Kind: acp.KindWriteUnknown}, false},
		{"process exited", &acp.Error{Message: "已退出", Kind: acp.KindUnavailable}, false},
		{"unconfirmed", acpruntime.ErrSteerUnconfirmed, false},
	} {
		if got := steerRefused(scenario.err); got != scenario.refused {
			t.Errorf("%s: steerRefused=%v want %v", scenario.name, got, scenario.refused)
		}
	}
}
