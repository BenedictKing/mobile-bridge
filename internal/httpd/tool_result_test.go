package httpd

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestSavedCodexToolOutputsRenderWithoutProtocolEnvelopes(t *testing.T) {
	env := newConcurrencyHarness(t)
	path := storeOrdinarySource(t, env, t.TempDir())
	raw := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"tool-turn"}}
{"type":"response_item","payload":{"id":"fco-page","type":"function_call_output","name":"codex_apps_open_page","namespace":"agent","output":"{\"page_id\":null}","internal_chat_message_metadata_passthrough":{"turn_id":"hidden-turn","create_time":1795921803}}}
{"type":"response_item","payload":{"id":"fco-snap","call_id":"unseen","type":"custom_tool_call_output","name":"codex_apps_selected_page_part_1_of_1","output":"Companion Page snapshot part 1 of 1:\n{\"page_id\":null,\"document_view\":null}"}}
{"type":"response_item","payload":{"id":"fc-read","type":"function_call","call_id":"known","name":"read","arguments":"input"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"known","output":{"value":42}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"tool-turn"}}
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	env.bridge.IPC.OnDisconnect()
	reply := env.request(http.MethodGet, "/api/sessions/"+env.threadID+"/timeline", "")
	if reply.Code != http.StatusOK {
		t.Fatalf("timeline: %d %s", reply.Code, reply.Body.String())
	}
	page := parseObject(t, reply.Body.String())
	rows := page.MustGet("rows").(*jsoncompat.Array).Items
	want := []struct{ title, text string }{
		{"codex_apps_open_page", `{"page_id":null}`},
		{"codex_apps_selected_page_part_1_of_1", "Companion Page snapshot part 1 of 1:\n" + `{"page_id":null,"document_view":null}`},
		{"read", "input\n\n" + `{"value": 42}`},
	}
	if len(rows) != len(want) {
		t.Fatalf("wanted two standalone results and one paired call; got %s", reply.Body.String())
	}
	for i, value := range rows {
		row := value.(*jsoncompat.Object)
		if row.MustGet("kind") != "storedToolEvent" || row.MustGet("role") != "activity" ||
			row.MustGet("title") != want[i].title || row.MustGet("text") != want[i].text {
			t.Errorf("tool row %d: %s", i, jsoncompat.EncodeCompact(row))
		}
		query := url.Values{"key": {stringField(page, "epoch") + "." + stringField(row, "key")}, "version": {stringField(row, "version")}}
		detail := env.request(http.MethodGet, "/api/sessions/"+env.threadID+"/detail?"+query.Encode(), "")
		if detail.Code != http.StatusOK || parseObject(t, detail.Body.String()).MustGet("text") != want[i].text {
			t.Errorf("expanded tool result %d: %d %s", i, detail.Code, detail.Body.String())
		}
	}
	if strings.Contains(reply.Body.String(), "internal_chat_message_metadata_passthrough") {
		t.Fatal("internal protocol metadata leaked to the timeline")
	}
}
