//go:build !windows

package httpd

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/google/uuid"
	"golang.org/x/net/websocket"
)

const storedDialogue = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"disk-turn"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"磁盘上的提问"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"磁盘上的回答"}]}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"disk-turn"}}
`

func TestDisconnectedDesktopRetainsSnapshotWhenRolloutMissing(t *testing.T) {
	env := newConcurrencyHarness(t)
	t.Cleanup(env.bridge.Close)
	env.server.Store = store.NewSessionStore(t.TempDir())
	env.bridge.Publish(env.threadID, codexState(env.threadID, "retained response", "ok", false))
	env.bridge.IPC.OnDisconnect()

	// A direct view is the first request, before a timeline projection exists.
	base := "/api/sessions/" + env.threadID
	for _, route := range []string{base, base + "/timeline"} {
		response := env.request(http.MethodGet, route, "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "retained response") ||
			!strings.Contains(response.Body.String(), `"connected": false`) {
			t.Fatalf("%s lost disconnected snapshot: %d %s", route, response.Code, response.Body.String())
		}
	}
}

func TestDisconnectedDesktopReadsAndMigratesGrowingRollout(t *testing.T) {
	env, _, _, _ := pendingMigrationHarness(t)
	path := storeOrdinarySource(t, env, t.TempDir())
	base := "/api/sessions/" + env.threadID
	env.request("GET", base+"/timeline", "") // Cache the live snapshot before losing IPC.
	env.bridge.IPC.OnDisconnect()
	if err := os.WriteFile(path, []byte(storedDialogue), 0600); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{base, base + "/timeline", base + "/history"} {
		response := env.request("GET", route, "")
		if response.Code != 200 || !strings.Contains(response.Body.String(), "磁盘上的回答") {
			t.Fatalf("%s did not read disk: %d %s", route, response.Code, response.Body.String())
		}
	}
	updated := strings.ReplaceAll(storedDialogue, "磁盘上的回答", "收到断线后新落盘的回答")
	if err := os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	if page := env.request("GET", base+"/timeline", ""); !strings.Contains(page.Body.String(), "断线后新落盘") {
		t.Fatal("cached timeline masked a new disk revision")
	}
	for _, scope := range []string{"full", "main", "latest"} {
		id := uuid.NewString()
		body := `{"agent":"zcode","scope":"` + scope + `","id":"` + id + `"}`
		reply := env.request("POST", base+"/migrate", body)
		entry := env.server.Creations.lookup(id)
		if reply.Code != 200 || entry == nil || !entry.Sent || !strings.Contains(entry.Message, "断线后新落盘") ||
			!strings.Contains(entry.Message, "磁盘上的提问") || env.bridge.IsCLI(env.threadID) {
			t.Fatalf("%s failed to migrate saved history: %d %s", scope, reply.Code, reply.Body.String())
		}
	}
}

func TestOfflineDesktopStreamsNewSavedMessage(t *testing.T) {
	env := newConcurrencyHarness(t)
	t.Cleanup(env.bridge.Close)
	path := storeOrdinarySource(t, env, t.TempDir())
	stream := env.startIncrementalSSE(t)
	defer stream.close()
	stream.waitForFrames(t, 1, func(int) {})
	body := storedDialogue + `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"native-final","content":[{"type":"Text","text":"仅在硬盘新增的回复"}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for !strings.Contains(stream.frames(), "仅在硬盘新增的回复") {
		if time.Now().After(deadline) {
			t.Fatal("open SSE never delivered the new disk message")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestMigrationCLIFallbackAndDurableRecovery(t *testing.T) {
	for _, name := range []string{"accepted", "unknown-send", "offline-compact"} {
		t.Run(name, func(t *testing.T) {
			unknown := name == "unknown-send"
			env := newConcurrencyHarness(t)
			t.Cleanup(env.bridge.Close)
			cwd := t.TempDir()
			argv, _, _ := migrationFakeAgent(t, `[{"sessionId":"sess-old","title":"迁移源会话","cwd":`+jsonText(cwd)+`,"updatedAt":1}]`, "kimi")
			manager := acpruntime.NewCommand(argv)
			t.Cleanup(manager.Close)
			env.server.ACPAgents = map[string]*acpruntime.Manager{"kimi": manager}
			ledgerPath := filepath.Join(t.TempDir(), "creations.json")
			env.server.Creations = mustLoadCreations(t, ledgerPath)
			targetID := "87bfb3ac-7a8a-4c11-a444-a6d24e51f211"
			env.bridge.Executable = codexMigrationAppServer(t, targetID)
			dir, err := os.MkdirTemp("", "mb-migrate-cli-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			env.bridge.CLIPath = filepath.Join(dir, "cli.sock")
			listener, err := net.Listen("unix", env.bridge.CLIPath)
			if err != nil {
				t.Fatal(err)
			}
			var sends atomic.Int32
			var settings atomic.Int32
			var resumes atomic.Int32
			server := &http.Server{Handler: websocket.Server{
				Handshake: func(*websocket.Config, *http.Request) error { return nil },
				Handler: func(connection *websocket.Conn) {
					defer connection.Close()
					for {
						var raw []byte
						if websocket.Message.Receive(connection, &raw) != nil {
							return
						}
						value, err := jsoncompat.Unmarshal(raw)
						if err != nil {
							return
						}
						message := value.(*jsoncompat.Object)
						if message.MustGet("id") == nil {
							continue
						}
						params, _ := message.MustGet("params").(*jsoncompat.Object)
						result := jsoncompat.NewObject()
						thread := jsoncompat.NewObject()
						thread.Set("id", targetID)
						thread.Set("cwd", cwd)
						thread.Set("modelProvider", "openai")
						thread.Set("turns", &jsoncompat.Array{})
						switch message.MustGet("method") {
						case "initialize":
							result.Set("codexHome", env.bridge.Home)
						case "thread/read":
							result.Set("thread", thread)
						case "thread/resume":
							resumes.Add(1)
							result.Set("thread", thread)
							result.Set("model", "chosen-model")
						case "thread/settings/update":
							if params.MustGet("model") == "chosen-model" && params.MustGet("effort") == "xhigh" {
								settings.Add(1)
							}
						case "turn/start":
							sends.Add(1)
							if params.MustGet("clientUserMessageId") == nil {
								t.Error("missing stable submission id")
							}
							if unknown {
								return
							}
							turn := jsoncompat.NewObject()
							turn.Set("id", "turn-migrated")
							turn.Set("status", "completed")
							turn.Set("items", &jsoncompat.Array{})
							result.Set("turn", turn)
						}
						response := jsoncompat.NewObject()
						response.Set("id", message.MustGet("id"))
						response.Set("result", result)
						if websocket.Message.Send(connection, string(jsoncompat.EncodeCompact(response))) != nil {
							return
						}
					}
				},
			}}
			go server.Serve(listener)
			t.Cleanup(func() { server.Close(); listener.Close() })
			body := `{"id":"e168152b-7b6f-4ed0-ae4f-fd24f7241f8b","agent":"codex","scope":"main","model":"chosen-model","effort":"xhigh"}`
			sourceID := "sess-old"
			if name == "offline-compact" {
				sourceID = env.threadID
				path := storeOrdinarySource(t, env, cwd)
				if err := os.WriteFile(path, []byte(storedDialogue), 0600); err != nil {
					t.Fatal(err)
				}
			}
			migratePath := "/api/sessions/" + sourceID + "/migrate"
			first := env.request("POST", migratePath, body)
			want := http.StatusOK
			if unknown {
				want = http.StatusConflict
			}
			if first.Code != want {
				t.Fatalf("migration failed: %d %s", first.Code, first.Body.String())
			}
			if !unknown {
				result, _ := jsoncompat.Unmarshal(first.Body.Bytes())
				if result.(*jsoncompat.Object).MustGet("sent") != true {
					t.Fatal("CLI migration must send immediately")
				}
			}
			entry := env.server.Creations.lookup("e168152b-7b6f-4ed0-ae4f-fd24f7241f8b")
			if entry.ID != targetID || entry.Execution != "cli" || entry.Sent == unknown {
				t.Fatalf("wrong persisted execution: %+v", entry)
			}
			if name == "offline-compact" && (!strings.Contains(entry.Message, "磁盘上的回答") || entry.SourceOperation != "compact" || env.bridge.IsCLI(sourceID)) {
				t.Fatal("compaction did not copy the disk transcript into a separate CLI chat")
			}
			second := env.request("POST", migratePath, body)
			if second.Code != want || sends.Load() != 1 || settings.Load() != 1 {
				t.Fatalf("retry duplicated migration: status=%d sends=%d settings=%d", second.Code, sends.Load(), settings.Load())
			}
			env.bridge.Close()
			next := codex.New(env.bridge.Home, "unused-desktop")
			next.CLIPath = env.bridge.CLIPath
			next.Executable = env.bridge.Executable
			t.Cleanup(next.Close)
			env.server.Codex = next
			env.server.Creations = mustLoadCreations(t, ledgerPath)
			env.server.RegisterCodexCLIThreads()
			reconnected := env.request("POST", "/api/sessions/"+targetID+"/reconnect", `{"activate":true}`)
			if reconnected.Code != http.StatusOK || sends.Load() != 1 || resumes.Load() != 2 {
				t.Fatalf("restart did not resume the same runtime: %d sends=%d resumes=%d %s", reconnected.Code, sends.Load(), resumes.Load(), reconnected.Body.String())
			}
		})
	}
}
