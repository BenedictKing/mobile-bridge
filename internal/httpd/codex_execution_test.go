//go:build !windows

package httpd

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
)

func TestNewCodexChatExplicitlySelectsDesktopAndOpensApp(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	id := "9aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	f.env.bridge.Executable = codexMigrationAppServer(t, id)
	openDir := t.TempDir()
	trace := filepath.Join(openDir, "open-called")
	stubDesktopOpener(t, openDir, "touch '"+trace+"'")
	t.Setenv("PATH", openDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	body := `{"agent":"codex","execution":"desktop","cwd":` + jsonText(f.cwd) + `,"title":"空聊天","id":"8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`
	for range 2 {
		response := f.env.request("POST", "/api/sessions", body)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"executionTarget": "desktop"`) || !strings.Contains(response.Body.String(), `"opened": true`) {
			t.Fatalf("new desktop chat failed: %d %s", response.Code, response.Body.String())
		}
	}
	if _, err := os.Stat(trace); err != nil {
		t.Fatal("desktop creation did not open the App")
	}
	entry := f.env.server.Creations.lookup("8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	if entry.Execution != "desktop" || entry.ProjectCwd != f.cwd || f.env.bridge.IsCLI(id) || f.resumes.Load() != 0 || f.sends.Load() != 0 {
		t.Fatalf("creation acquired a writer or lost execution routing: %+v", entry)
	}
	conflict := strings.Replace(body, `"execution":"desktop"`, `"execution":"cli"`, 1)
	if response := f.env.request("POST", "/api/sessions", conflict); response.Code != http.StatusBadRequest {
		t.Fatalf("creation retry changed execution: %d %s", response.Code, response.Body.String())
	}
}

func TestNewCodexChatDefaultsToGatewayCLI(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.env.bridge.Executable = codexMigrationAppServer(t, "9bbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	body := `{"agent":"codex","cwd":` + jsonText(f.cwd) + `,"title":"CLI 空聊天","id":"8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`
	response := f.env.request("POST", "/api/sessions", body)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"executionTarget": "cli"`) || !strings.Contains(response.Body.String(), `"opened": false`) {
		t.Fatalf("explicit CLI chat failed: %d %s", response.Code, response.Body.String())
	}
	entry := f.env.server.Creations.lookup("8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	if entry.Execution != "cli" || !f.env.bridge.IsCLI(entry.ID) || f.resumes.Load() != 0 || f.sends.Load() != 0 {
		t.Fatalf("explicit CLI creation lost its route or acquired a writer: %+v", entry)
	}
}

func TestRetryBeforeRuntimeSelectionKeepsSavedCLI(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	requestID := "8aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	ledger := f.env.server.Creations
	if _, _, err := ledger.begin(requestID, &creationEntry{
		Project: f.cwd, ProjectCwd: f.cwd, Title: "旧空聊天", ID: f.env.threadID, Execution: "cli", Host: "local",
	}); err != nil {
		t.Fatal(err)
	}
	body := `{"cwd":` + jsonText(f.cwd) + `,"title":"旧空聊天","id":"` + requestID + `"}`
	retry := f.env.request("POST", "/api/sessions", body)
	if retry.Code != http.StatusOK || !strings.Contains(retry.Body.String(), f.env.threadID) || !strings.Contains(retry.Body.String(), `"executionTarget": "cli"`) {
		t.Fatalf("retry failed to return the saved CLI chat: %d %s", retry.Code, retry.Body.String())
	}
	explicit := strings.Replace(body, `"cwd":`, `"execution":"desktop","cwd":`, 1)
	if changed := f.env.request("POST", "/api/sessions", explicit); changed.Code != http.StatusBadRequest {
		t.Fatalf("explicit change of owner returned %d %s", changed.Code, changed.Body.String())
	}
}

func TestDesktopFailureNeverSelectsCLI(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	base := "/api/sessions/" + f.env.threadID
	for action, want := range map[string]string{"reconnect": "桌面 App 实时连接不可用", "send": "此聊天不支持桌面队列"} {
		response := f.env.request("POST", base+"/"+action, `{"activate":true,"id":"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee","text":"保留草稿"}`)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), want) {
			t.Fatalf("missing desktop error: %d %s", response.Code, response.Body.String())
		}
	}
	if f.env.bridge.IsCLI(f.env.threadID) || f.resumes.Load() != 0 || f.sends.Load() != 0 {
		t.Fatal("connection failure acquired a different execution owner")
	}
}

func TestDesktopHistoryGetWithoutOwnerRemainsReadable(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	response := f.env.request("GET", "/api/sessions/"+f.env.threadID, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"executionTarget": "desktop"`) || f.resumes.Load() != 0 {
		t.Fatalf("offline desktop history was not readable: %d %s", response.Code, response.Body.String())
	}
}

func TestTerminalCLIExecutionFromSharedDaemonMetadata(t *testing.T) {
	f := newOrdinaryCLIFixture(t, true, false)
	const id = "6aaaaaaa-1111-4222-8333-444455556666"
	db, err := sql.Open("sqlite", filepath.Join(f.env.bridge.Home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("UPDATE threads SET id = ?, originator = 'codex-tui', source = 'vscode' WHERE id = ?", id, f.env.threadID)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.env.threadID = id
	base := "/api/sessions/" + id
	for _, suffix := range []string{"", "/timeline", "/execution"} {
		response := f.env.request(http.MethodGet, base+suffix, "")
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `"executionTarget": "terminal"`) ||
			!strings.Contains(body, `"executionOwner": ""`) || !strings.Contains(body, `"desktopQueueAvailable": false`) {
			t.Fatalf("%s did not identify the terminal chat: %d %s", suffix, response.Code, body)
		}
	}
	for action, payload := range map[string]string{
		"execution": `{"action":"openDesktop"}`, "reconnect": `{"activate":true}`,
		"send": `{"id":"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee","text":"draft"}`,
	} {
		response := f.env.request(http.MethodPost, base+"/"+action, payload)
		if response.Code != http.StatusConflict || action != "execution" && !strings.Contains(response.Body.String(), errTerminalOffline.Error()) {
			t.Fatalf("%s did not preserve the terminal route: %d %s", action, response.Code, response.Body.String())
		}
	}
	if f.env.bridge.IsCLI(id) || f.resumes.Load() != 0 || f.sends.Load() != 0 {
		t.Fatal("unattached terminal chat acquired a gateway writer")
	}

	f.loaded.Store(true)
	socket := filepath.Join(f.env.bridge.Home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.env.bridge.CLIPath, socket); err != nil {
		t.Fatal(err)
	}
	if live := f.env.request(http.MethodPost, base+"/reconnect", `{"activate":true}`); live.Code != http.StatusOK {
		t.Fatalf("could not attach to the loaded terminal chat: %s", live.Body.String())
	}
	state := f.env.request(http.MethodGet, base+"/execution", "")
	if !strings.Contains(state.Body.String(), `"executionOwner": "terminal"`) ||
		!strings.Contains(state.Body.String(), `"executionTransport": "sharedDaemon"`) || f.resumes.Load() != 1 || f.sends.Load() != 0 {
		t.Fatalf("shared attachment changed the execution route: %s", state.Body.String())
	}
	if err := f.env.server.Creations.setTargetExecution(id, f.cwd, "desktop"); err != nil {
		t.Fatal(err)
	}
	if target := f.env.server.codexExecutionTarget(id, nil); target != "desktop" {
		t.Fatalf("saved handoff should supersede terminal origin, got %q", target)
	}
}

func TestCLIWriterConflictKeepsDesktopRoute(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.writerBusy.Store(true)
	response := f.env.request("POST", "/api/sessions/"+f.env.threadID+"/execution", `{"target":"cli"}`)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "其他 Codex 客户端仍保持写入连接") {
		t.Fatalf("missing writer conflict: %d %s", response.Code, response.Body.String())
	}
	if f.env.bridge.IsCLI(f.env.threadID) || f.env.server.codexExecutionTarget(f.env.threadID, nil) != "desktop" || f.sends.Load() != 0 {
		t.Fatal("failed handoff changed execution routing or sent a message")
	}
}

func TestCLIConnectionFailureReachesSavedHistoryAndTimeline(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.env.bridge.RegisterCLI(f.env.threadID, f.cwd)
	f.writerBusy.Store(true)
	base := "/api/sessions/" + f.env.threadID
	response := f.env.request("POST", base+"/reconnect", `{"activate":true}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("writer conflict returned %d %s", response.Code, response.Body.String())
	}
	for range 2 {
		for _, suffix := range []string{"", "/timeline"} {
			view := f.env.request("GET", base+suffix, "")
			if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"connectionError": "无法接入此聊天`) || !strings.Contains(view.Body.String(), `"writerConflict": true`) {
				t.Fatalf("saved history lost the connection failure: %s %d %s", suffix, view.Code, view.Body.String())
			}
		}
		if _, err := f.env.bridge.Watch(f.env.threadID, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if f.resumes.Load() != 4 || f.sends.Load() != 0 {
		t.Fatal("history retried a write or replayed a failed message")
	}
	f.writerBusy.Store(false)
	if retry := f.env.request("POST", base+"/reconnect", `{"activate":true}`); retry.Code != http.StatusOK {
		t.Fatalf("released writer could not reconnect: %d %s", retry.Code, retry.Body.String())
	}
	view := f.env.request("GET", base+"/timeline", "")
	if view.Code != http.StatusOK || strings.Contains(view.Body.String(), "其他 Codex 客户端仍保持写入连接") || f.sends.Load() != 0 {
		t.Fatalf("reconnect retained the conflict or replayed a message: %d %s", view.Code, view.Body.String())
	}
}

func TestCLIQueueRetryPersistsCurrentConnectionFailure(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.env.bridge.RegisterCLI(f.env.threadID, f.cwd)
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	queue := f.env.server.Queue
	if _, _, err := queue.enqueue(f.env.threadID, id, "继续", "send", "default", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.mutate(f.env.threadID, id, func(entry *submissionEntry) {
		entry.Status, entry.Error = SubFailed, "上次发送的旧错误"
	}); err != nil {
		t.Fatal(err)
	}
	f.writerBusy.Store(true)
	response := f.env.request("POST", "/api/sessions/"+f.env.threadID+"/queue", `{"id":"`+id+`","action":"send"}`)
	entry := queue.get(f.env.threadID, id)
	if response.Code != http.StatusConflict || entry.Status != SubFailed || !strings.Contains(entry.Error, "其他 Codex 客户端仍保持写入连接") || f.sends.Load() != 0 {
		t.Fatalf("retry lost the actual error or dispatched: %d %s %+v", response.Code, response.Body.String(), entry)
	}
	reloaded := mustLoadSubmissions(t, queue.path).get(f.env.threadID, id)
	if reloaded.Error != entry.Error || reloaded.ID != id || f.resumes.Load() != 4 {
		t.Fatal("retry failed to persist its new error, changed identity or repeated connection attempts")
	}
}

func TestCLIHistoryDoesNotResumeAndReportsTargetSeparately(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	if err := f.env.server.Creations.setTargetExecution(f.env.threadID, f.cwd, "cli"); err != nil {
		t.Fatal(err)
	}
	f.env.server.RegisterCodexCLIThreads()
	response := f.env.request("GET", "/api/sessions/"+f.env.threadID+"/timeline", "")
	if response.Code != http.StatusOK || f.resumes.Load() != 0 || !strings.Contains(response.Body.String(), `"executionTarget": "cli"`) || !strings.Contains(response.Body.String(), `"executionOwner": ""`) {
		t.Fatalf("history acquired a writer or confused target and owner: %d %s", response.Code, response.Body.String())
	}
	result := (&handler{server: f.env.server}).createResponse(f.env.threadID, "codex", "空聊天", f.cwd)
	if result.MustGet("opened") != false || result.MustGet("executionTarget") != "cli" {
		t.Fatalf("CLI creation should not open the desktop: %v", result)
	}
}

func TestHandoffWaitsForLastRecordedTurn(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	path := filepath.Join(f.env.bridge.Home, "sessions", "ordinary.jsonl")
	started := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"busy"}}` + "\n"
	if err := os.WriteFile(path, []byte(started), 0600); err != nil {
		t.Fatal(err)
	}
	s, id := f.env.server, f.env.threadID
	if err := s.switchCodexExecution(id, "cli"); err == nil || f.resumes.Load() != 0 {
		t.Fatal("notLoaded history with an open turn allowed takeover")
	}
	finished := started + `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"busy"}}` + "\n"
	if err := os.WriteFile(path, []byte(finished), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.switchCodexExecution(id, "cli"); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffRejectsQueuedAndUnknownMessages(t *testing.T) {
	for _, status := range []string{SubQueued, SubUnknown} {
		t.Run(status, func(t *testing.T) {
			f := newOrdinaryCLIFixture(t, false, false)
			q := f.env.server.Queue
			key := submissionKey(f.env.threadID, "pending")
			q.entries[key] = &submissionEntry{ID: "pending", ThreadID: f.env.threadID, Status: status}
			q.order = append(q.order, key)
			response := f.env.request("POST", "/api/sessions/"+f.env.threadID+"/execution", `{"target":"cli"}`)
			if response.Code != http.StatusConflict || f.resumes.Load() != 0 {
				t.Fatalf("pending message was handed off: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestExplicitDesktopRouteOverridesLegacyCLIRecords(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	ledger := f.env.server.Creations
	_, _, err := ledger.begin("legacy", &creationEntry{Agent: "codex", ID: f.env.threadID, ProjectCwd: f.cwd, Execution: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	f.env.server.RegisterCodexCLIThreads()
	if _, err := f.env.bridge.WatchForWrite(f.env.threadID, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.env.bridge.HandOffCLI(f.env.threadID, f.cwd, func() error { return ledger.setTargetExecution(f.env.threadID, f.cwd, "desktop") }); err != nil {
		t.Fatal(err)
	}
	if f.env.bridge.IsCLI(f.env.threadID) || f.unsubscribes.Load() != 1 {
		t.Fatal("CLI writer was not released")
	}
	response := f.env.request("GET", "/api/sessions/"+f.env.threadID, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "原对话的回答") || !strings.Contains(response.Body.String(), `"executionTarget": "desktop"`) {
		t.Fatalf("handoff lost the readable conversation: %d %s", response.Code, response.Body.String())
	}
	f.env.bridge.Close()
	next := codex.New(f.env.bridge.Home, "unused-desktop")
	t.Cleanup(next.Close)
	f.env.server.Codex = next
	f.env.server.Creations = mustLoadCreations(t, ledger.path)
	f.env.server.RegisterCodexCLIThreads()
	if next.IsCLI(f.env.threadID) || f.env.server.Creations.executionForTarget(f.env.threadID) != "desktop" {
		t.Fatal("restart restored stale CLI route")
	}
}

func TestFailedDesktopPersistenceKeepsCLIRouteWithoutWriter(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.env.bridge.RegisterCLI(f.env.threadID, f.cwd)
	if _, err := f.env.bridge.WatchForWrite(f.env.threadID, 0); err != nil {
		t.Fatal(err)
	}
	ledger := f.env.server.Creations
	ledger.path = filepath.Join(t.TempDir(), "missing", "creations.json")
	err := f.env.bridge.HandOffCLI(f.env.threadID, f.cwd, func() error { return ledger.setTargetExecution(f.env.threadID, f.cwd, "desktop") })
	if err == nil || !f.env.bridge.IsCLI(f.env.threadID) || f.env.bridge.ExecutionOwner(f.env.threadID) != "" || f.unsubscribes.Load() != 1 {
		t.Fatalf("failed persistence lost the old route or retained a writer: %v", err)
	}
}

func TestHandoffRejectsNativeBackgroundWork(t *testing.T) {
	for _, kind := range []string{"terminal", "subagent"} {
		t.Run(kind, func(t *testing.T) {
			f := newOrdinaryCLIFixture(t, false, false)
			f.env.bridge.RegisterCLI(f.env.threadID, f.cwd)
			if _, err := f.env.bridge.WatchForWrite(f.env.threadID, 0); err != nil {
				t.Fatal(err)
			}
			if kind == "terminal" {
				f.background.Store(true)
			} else {
				f.busyDescendant.Store(true)
			}
			persisted := false
			err := f.env.bridge.HandOffCLI(f.env.threadID, f.cwd, func() error { persisted = true; return nil })
			if err == nil || persisted || !f.env.bridge.IsCLI(f.env.threadID) || f.unsubscribes.Load() != 0 {
				t.Fatalf("busy native work was released: error=%v persisted=%v", err, persisted)
			}
		})
	}
}

func TestSharedDaemonTerminalEvidenceAndSteer(t *testing.T) {
	f := newOrdinaryCLIFixture(t, true, false)
	id := f.env.threadID
	db, err := sql.Open("sqlite", filepath.Join(f.env.bridge.Home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`ALTER TABLE threads ADD COLUMN thread_source TEXT;
 UPDATE threads SET originator='mobile_bridge', source='vscode', thread_source='user'`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s := f.env.server
	before, err := s.Store.SavedRollout(id)
	if err != nil {
		t.Fatal(err)
	}
	if before.TerminalCLI() {
		t.Fatal("a gateway originator alone does not prove TUI ownership")
	}
	history := filepath.Join(f.env.bridge.Home, "history.jsonl")
	if err := os.WriteFile(history, []byte(`{"session_id":"other","text":"`+id+`"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if target := s.codexExecutionTarget(id, nil); target != "desktop" {
		t.Fatal("matched message text")
	}
	if err := os.WriteFile(history, []byte(`{"session_id":"`+id+`","ts":1,"text":"example"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := s.Store.SavedRollout(id)
	if err != nil || after.Unchanged(before) || !after.TerminalCLI() {
		t.Fatalf("TUI evidence ignored: %v", err)
	}
	base := "/api/sessions/" + id
	if view := f.env.request("GET", base+"/timeline", ""); !strings.Contains(view.Body.String(), `"executionTarget": "terminal"`) || !strings.Contains(view.Body.String(), `"desktopQueueAvailable": false`) {
		t.Fatalf("wrong controls: %s", view.Body.String())
	}
	f.loaded.Store(true)
	socket := filepath.Join(f.env.bridge.Home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.env.bridge.CLIPath, socket); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		resp := f.env.request("POST", base+"/send", `{"text":"extra","mode":"queue","id":"aaaa1111-bbbb-4ccc-8ddd-eeeeeeeeeeee"}`)
		if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"turnId": "old-turn"`) {
			t.Fatalf("steering: %s", resp.Body.String())
		}
	}
	if f.steers.Load() != 1 || f.sends.Load() != 0 || s.codexExecutionTarget(id, nil) != "terminal" {
		t.Fatal("duplicate or wrong execution route")
	}
}

func TestNativeQueueBlocksClaim(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.nativePending.Store(true)
	if err := f.env.server.switchCodexExecution(f.env.threadID, "cli"); err == nil || !strings.Contains(err.Error(), "原生队列") || f.resumes.Load() != 0 {
		t.Fatalf("native queue ignored: %v", err)
	}
}

func TestTerminalHandoffReleasesOnlyGatewayAndPersists(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	s, id := f.env.server, f.env.threadID
	base := "/api/sessions/" + id
	if err := s.switchCodexExecution(id, "cli"); err != nil {
		t.Fatal(err)
	}
	if resp := f.env.request("POST", base+"/execution", `{"target":"terminal"}`); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"executionTarget": "terminal"`) {
		t.Fatal(resp.Body.String())
	}
	s.Creations = mustLoadCreations(t, s.Creations.path)
	s.RegisterCodexCLIThreads()
	view := (&handler{server: s}).createResponse(id, "codex", "original", f.cwd)
	if view.MustGet("executionTarget") != "terminal" || view.MustGet("desktopQueueAvailable") != false || view.MustGet("opened") != false {
		t.Fatal("creation retry lost terminal selection")
	}
	if _, err := s.codexInputRoute(id); err != errTerminalOffline || s.Codex.IsCLI(id) || f.unsubscribes.Load() != 1 || f.sends.Load() != 0 {
		t.Fatalf("terminal handoff did not release gateway or changed route: %v", err)
	}
}

func TestLostCodexSteerReceiptBlocksLaterQueueEntries(t *testing.T) {
	f := newOrdinaryCLIFixture(t, true, true)
	f.loaded.Store(true)
	s, id := f.env.server, f.env.threadID
	f.env.bridge.RegisterCLI(id, f.cwd)
	if _, err := s.watchCodexForWrite(id); err != nil {
		t.Fatal(err)
	}
	for _, message := range []struct{ id, status string }{
		{"aaaaaaaa-1111-4222-8333-444455556666", SubUnknown},
		{"bbbbbbbb-1111-4222-8333-444455556666", SubQueued},
	} {
		body := `{"mode":"queue","text":"during tool","id":"` + message.id + `"}`
		for range 2 {
			resp := f.env.request("POST", "/api/sessions/"+id+"/send", body)
			if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"status": "`+message.status+`"`) {
				t.Fatal(resp.Body.String())
			}
		}
	}
	s.dispatchQueuedThread(id, "", nil)
	if f.steers.Load() != 1 || f.sends.Load() != 0 || s.Queue.dispatchHead(id) != nil {
		t.Fatal("ambiguous steer was replayed or bypassed")
	}
}

func TestDirectSendSeeingNewlyActiveCodexTurnSteersImmediately(t *testing.T) {
	f := newOrdinaryCLIFixture(t, true, false)
	f.loaded.Store(true)
	id := f.env.threadID
	f.env.bridge.RegisterCLI(id, f.cwd)
	for range 2 {
		resp := f.env.request("POST", "/api/sessions/"+id+"/send", `{"mode":"send","id":"aaaaaaaa-1111-4222-8333-444455556666","text":"follow-up"}`)
		if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"turnId": "old-turn"`) {
			t.Fatalf("did not supplement the running turn: %s", resp.Body.String())
		}
	}
	if f.steers.Load() != 1 || f.sends.Load() != 0 {
		t.Fatal("duplicate or new turn")
	}
}

func TestSharedSubscriptionCanBeReleasedBeforeClaim(t *testing.T) {
	f := newOrdinaryCLIFixture(t, false, false)
	f.loaded.Store(true)
	socket := filepath.Join(f.env.bridge.Home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.env.bridge.CLIPath, socket); err != nil {
		t.Fatal(err)
	}
	s, id := f.env.server, f.env.threadID
	if _, err := s.watchCodexForWrite(id); err != nil {
		t.Fatal(err)
	}
	if err := s.switchCodexExecution(id, "cli"); err != nil {
		t.Fatal(err)
	}
	if f.unsubscribes.Load() != 1 || f.sends.Load() != 0 || !s.Codex.IsCLI(id) || s.Codex.DesktopDaemonAttached(id) {
		t.Fatal("shared subscription held during takeover")
	}
}

// stubDesktopOpener 写出 macOS 的 open 与 Linux 的 xdg-open 两个假命令，
// codex.OpenInDesktop 在两个平台上都落到同一段脚本。
func stubDesktopOpener(t *testing.T, dir, body string) {
	t.Helper()
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}
