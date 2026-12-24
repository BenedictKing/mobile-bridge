//go:build !windows

package httpd

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/google/uuid"
)

// Run the installed app-server against an isolated home and a loopback model.
// Submit while the first command is running. The second request
// must contain the supplements alongside the tool result, before turn settlement.
func TestOfficialCodexQueueDuringToolCall(t *testing.T) {
	if os.Getenv("GATEWAY_CODEX_INTEGRATION") != "1" {
		t.Skip("requires installed Codex")
	}
	env := newConcurrencyHarness(t)
	s, b := env.server, env.bridge
	cwd := t.TempDir()
	followup := make(chan string, 1)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		n := calls.Add(1)
		fmt.Fprintf(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"fixture-%d\"}}\n\n", n)
		w.(http.Flusher).Flush()
		if n == 1 {
			fmt.Fprint(w, "data: "+`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"tool-1","name":"exec_command","arguments":"{\"cmd\":\"sleep 1\",\"yield_time_ms\":3000}"}}`+"\n\n")
		} else {
			if n == 2 {
				followup <- string(data)
			}
			fmt.Fprint(w, "data: "+`{"type":"response.output_item.done","item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`+"\n\n")
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"fixture-%d\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n", n)
	}))
	t.Cleanup(provider.Close)
	config := fmt.Sprintf("model=\"gpt-5.4\"\nmodel_provider=\"fixture\"\n[model_providers.fixture]\nname=\"fixture\"\nbase_url=%q\nwire_api=\"responses\"\n", provider.URL+"/v1")
	if err := os.WriteFile(filepath.Join(b.Home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("/tmp", "mb-queue-")
	if err != nil {
		t.Fatal(err)
	}
	b.CLIPath = filepath.Join(dir, "cli.sock")
	t.Cleanup(func() {
		b.Close()
		if raw, err := os.ReadFile(b.CLIPath + ".pid"); err == nil {
			if pid, err := strconv.Atoi(string(raw)); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
		_ = os.RemoveAll(dir)
	})
	s.CodexHome = b.Home
	s.Store = store.NewSessionStore(b.Home)
	s.Creations = mustLoadCreations(t, filepath.Join(dir, "creations.json"))
	s.Queue = mustLoadSubmissions(t, filepath.Join(dir, "submissions.json"))
	s.Uploads = uploads.New(dir)
	id, err := s.createCodexChat(cwd, "queue fixture", "desktop")
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/sessions/" + id
	post := func(action, body string) string {
		t.Helper()
		resp := env.request("POST", base+action, body)
		if resp.Code != 200 {
			t.Fatalf("%s %d %s", action, resp.Code, resp.Body.String())
		}
		return resp.Body.String()
	}
	for _, want := range []bool{true, true, false} {
		post("/archive", fmt.Sprintf(`{"archived":%t}`, want))
		rows, err := s.Store.List("", 10, 0, want)
		if err != nil || len(rows) != 1 || stringField(rows[0], "id") != id {
			t.Fatalf("archive %v: rows=%d %v", want, len(rows), err)
		}
		if want {
			for _, action := range []string{"/send", "/uploads", "/goal/edit", "/queue"} {
				if resp := env.request("POST", base+action, `{"text":"blocked"}`); resp.Code != 409 || !strings.Contains(resp.Body.String(), archivedHint) {
					t.Fatalf("archived chat did not block %s: %s", action, resp.Body.String())
				}
			}
			if view := env.request("GET", base+"/timeline", ""); !strings.Contains(view.Body.String(), `"readOnly": true`) {
				t.Fatalf("archived timeline: %.500s", view.Body.String())
			}
		}
	}
	if result := post("/execution", `{"target":"terminal"}`); !strings.Contains(result, `"executionTarget": "terminal"`) || !strings.Contains(result, `"executionOwner": ""`) {
		t.Fatal(result)
	}
	post("/execution", `{"target":"cli"}`)
	post("/settings", `{"model":"gpt-6.3-astra","effort":"persistent"}`)
	regularID := uuid.NewString()
	result, err := b.StartTurnWithOptions(id, regularID, "first", "send", "default", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	turnID := stringField(result.MustGet("turn").(*jsoncompat.Object), "id")
	waitFor(t, "running command", func() bool {
		state, _, _, _ := b.Snapshot(id)
		return strings.Contains(string(jsoncompat.EncodeCompact(state)), `"type":"commandExecution"`)
	})
	if resp := env.request("POST", base+"/archive", `{"archived":true}`); resp.Code != 409 {
		t.Fatal("archived active thread")
	}
	file := uuid.NewString()
	if _, err := s.Uploads.Put(id, file, "fixture.txt", []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	photo := uuid.NewString()
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Uploads.Put(id, photo, "sample.png", shot.Bytes()); err != nil {
		t.Fatal(err)
	}
	submissionIDs := []string{regularID}
	for _, message := range []struct{ text, fileID string }{{"extra-A", file}, {"extra-B", ""}, {"", photo}} {
		attachment := ""
		if message.fileID != "" {
			attachment = `,"attachments":[{"id":"` + message.fileID + `"}]`
		}
		submissionID := uuid.NewString()
		submissionIDs = append(submissionIDs, submissionID)
		body := `{"mode":"queue","workMode":"default","id":"` + submissionID + `","text":"` + message.text + `"` + attachment + `}`
		for range 2 {
			if response := post("/send", body); !strings.Contains(response, turnID) || !strings.Contains(response, `"steered": true`) {
				t.Fatal(response)
			}
		}
	}
	select {
	case body := <-followup:
		if !strings.Contains(body, "<persistent_mode>") {
			t.Error("native persistent mode was not applied to the model request")
		}
		for _, token := range []string{"function_call_output", "extra-A", "extra-B", file + "/internal/original/fixture.txt", `"type":"input_image"`} {
			if strings.Count(body, token) != 1 {
				t.Errorf("second request: %q count %d", token, strings.Count(body, token))
			}
		}
		if !strings.Contains(body, `"turn_id":"`+turnID+`"`) {
			t.Error("model request switched turns")
		}
		if strings.Index(body, "extra-A") > strings.Index(body, "extra-B") || strings.Index(body, "extra-B") > strings.Index(body, `"type":"input_image"`) {
			t.Error("supplements reversed")
		}
		t.Logf("thread=%s turn=%s: queue receipts during tool call, followup received", id, turnID)
	case <-time.After(15 * time.Second):
		t.Fatal("no request after tool call")
	}
	waitFor(t, "native timeline rows with the browser submission IDs", func() bool {
		page := env.request("GET", base+"/timeline?limit=100", "")
		value, err := jsoncompat.Unmarshal(page.Body.Bytes())
		if page.Code != 200 || err != nil {
			t.Fatalf("timeline %d: %v", page.Code, err)
		}
		records := value.(*jsoncompat.Object).MustGet("rows").(*jsoncompat.Array)
		counts := map[string]int{}
		for _, item := range records.Items {
			row := item.(*jsoncompat.Object)
			if row.MustGet("role") == "user" && row.MustGet("turnId") == turnID {
				counts[stringField(row, "requestId")]++
			}
		}
		for _, submissionID := range submissionIDs {
			if counts[submissionID] > 1 {
				t.Fatalf("duplicate user message for %s", submissionID)
			}
			if counts[submissionID] == 0 {
				return false
			}
		}
		return true
	})
}
