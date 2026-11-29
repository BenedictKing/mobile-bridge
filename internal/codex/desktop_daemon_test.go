//go:build !windows

package codex

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/google/uuid"
)

// Two clients use the installed official server and a loopback streaming
// model fixture. No production account, desktop restart, or API key is needed.
func TestOfficialDaemonKeepsDesktopTurnWhilePhoneSteersAndStops(t *testing.T) {
	if os.Getenv("GATEWAY_CODEX_INTEGRATION") != "1" {
		t.Skip("requires installed Codex")
	}
	home, err := os.MkdirTemp("/tmp", "mb-desktop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cwd := t.TempDir()
	serving, finish := make(chan struct{}, 1), make(chan struct{})
	var ask atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if ask.Swap(false) {
			fmt.Fprint(w, "data: "+`{"type":"response.created","response":{"id":"approval-fixture"}}`+"\n\n"+
				"data: "+`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"approval-command","name":"exec_command","arguments":"{\"cmd\":\"python3 -c 'print(42)'\"}"}}`+"\n\n"+
				"data: "+`{"type":"response.completed","response":{"id":"approval-fixture","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`+"\n\n")
			return
		}
		w.(http.Flusher).Flush()
		select {
		case serving <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-finish:
		}
	}))
	defer provider.Close()
	defer close(finish)
	config := fmt.Sprintf("model=\"gpt-5.4\"\nmodel_provider=\"fixture\"\n[model_providers.fixture]\nname=\"fixture\"\nbase_url=%q\nwire_api=\"responses\"\n", provider.URL+"/v1")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	phone := New(home, "missing-legacy-ipc")
	t.Cleanup(phone.Close)
	desktop := isolatedOfficialCLI(t, home, cwd, phone.daemonSocket())
	started, err := desktop.cli.request("thread/start", object(map[string]any{"cwd": cwd}), 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	thread := started.MustGet("thread").(*jsoncompat.Object)
	id := cliText(thread.MustGet("id"))
	desktop.RegisterCLI(id, cwd)
	input := &jsoncompat.Array{Items: []any{object(map[string]any{"type": "text", "text": "desktop fixture"})}}
	turnStart, err := desktop.cli.request("turn/start", object(map[string]any{"threadId": id, "input": input}), 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	turnID := cliText(turnStart.MustGet("turn").(*jsoncompat.Object).MustGet("id"))
	select {
	case <-serving:
	case <-time.After(12 * time.Second):
		t.Fatal("desktop did not reach the loopback model")
	}
	if _, err := phone.FollowDesktopDaemon(id, cwd); err != nil {
		t.Fatal(err)
	}
	if phone.ExecutionOwner(id) != "desktop" || phone.IsCLI(id) || phone.activeCLITurn(id) != turnID {
		t.Fatal("phone did not attach to the running desktop turn")
	}
	if _, err := phone.StartTurnWithOptions(id, uuid.NewString(), "phone fixture", "steer", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := phone.Interrupt(id, turnID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for {
		read, err := desktop.cli.request("thread/read", object(map[string]any{"threadId": id, "includeTurns": true}), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		turns := cliArray(read.MustGet("thread").(*jsoncompat.Object).MustGet("turns"))
		if turns != nil && len(turns.Items) == 1 {
			turn := turns.Items[0].(*jsoncompat.Object)
			if turn.MustGet("id") == turnID && turn.MustGet("status") == "interrupted" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("desktop did not observe the interrupt: %s", jsoncompat.EncodeCompact(read))
		}
		time.Sleep(30 * time.Millisecond)
	}
	phone.Close()
	ask.Store(true)
	if _, err := desktop.cli.request("turn/start", object(map[string]any{"threadId": id, "input": input, "approvalPolicy": "untrusted", "approvalsReviewer": "user"}), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	waitApproval := func(b *Bridge) string {
		t.Helper()
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			state, _, _, _ := b.Snapshot(id)
			if state != nil {
				for _, raw := range model.PendingRequests(state).Items {
					req, _ := raw.(*jsoncompat.Object)
					if req != nil && req.MustGet("method") == "item/commandExecution/requestApproval" {
						return jsoncompat.PyStr(req.MustGet("id"))
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("original command approval was not visible")
		return ""
	}
	waitApproval(desktop)
	returning := New(home, "missing-legacy-ipc")
	t.Cleanup(returning.Close)
	if _, err := returning.FollowDesktopDaemon(id, cwd); err != nil {
		t.Fatal(err)
	}
	requestID := waitApproval(returning)
	if _, err := returning.Respond(id, requestID, object(map[string]any{"decision": "decline"})); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(4 * time.Second)
	for time.Now().Before(until) {
		state, _, _, _ := desktop.Snapshot(id)
		if len(model.PendingRequests(state).Items) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the desktop did not observe the phone's approval decision")
}

func TestSharedDesktopFollowsOnlyLoadedOriginalThread(t *testing.T) {
	b, f := newSocketFixture(t, true)
	const id = "cli-thread"
	cwd := cliText(f.thread.MustGet("cwd"))
	f.thread.Set("status", object(map[string]any{"type": "notLoaded"}))
	if _, err := b.Watch(id, time.Millisecond); err == nil || len(f.operations("thread/read")) != 0 {
		t.Fatal("passive history tried to acquire a daemon subscription")
	}
	if _, err := b.FollowDesktopDaemon(id, cwd); !errors.Is(err, ErrDesktopDaemonNotLoaded) || len(f.operations("thread/resume")) != 0 {
		t.Fatalf("cold thread was claimed: %v", err)
	}
	turn := object(map[string]any{"id": "original-turn", "status": "inProgress", "items": &jsoncompat.Array{}})
	f.thread.Set("status", object(map[string]any{"type": "active"}))
	f.thread.Set("turns", &jsoncompat.Array{Items: []any{turn}})
	if _, err := b.FollowDesktopDaemon(id, cwd+"/other"); err == nil || len(f.operations("thread/resume")) != 0 {
		t.Fatal("cross-directory subscription was accepted")
	}
	if _, err := b.FollowDesktopDaemon(id, cwd); err != nil || b.ExecutionOwner(id) != "desktop" || b.IsCLI(id) {
		t.Fatalf("lost original desktop owner: %v", err)
	}
	if _, err := b.StartTurnWithOptions(id, "phone", "手机补充", "steer", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Interrupt(id, "old-turn"); err == nil {
		t.Fatal("interrupted a replacement turn")
	}
	if _, err := b.Interrupt(id, "original-turn"); err != nil {
		t.Fatal(err)
	}
	if len(f.operations("turn/steer")) != 1 || len(f.operations("turn/interrupt")) != 1 || len(f.operations("turn/start")) != 0 {
		t.Fatal("phone control started another turn or replayed a command")
	}
	request := object(map[string]any{"id": jsoncompat.Num(19), "method": "item/commandExecution/requestApproval",
		"params": object(map[string]any{"threadId": id, "command": "pwd"})})
	b.daemon.onRequest(request)
	b.daemon.onRequest(request)
	state, _, _, _ := b.Snapshot(id)
	if len(model.PendingRequests(state).Items) != 1 {
		t.Fatal("replayed approval was lost or duplicated")
	}
	if _, err := b.Respond(id, "19", object(map[string]any{"decision": "decline"})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Respond(id, "19", object(map[string]any{"decision": "decline"})); err == nil {
		t.Fatal("answered stale approval twice")
	}
}
