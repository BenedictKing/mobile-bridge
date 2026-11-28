package store

import (
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestRolloutMessageRepresentationsPairPerOccurrence(t *testing.T) {
	raw := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"m","content":[{"type":"Text","text":"native first"}]}}}
{"type":"response_item","payload":{"id":"m","type":"message","role":"assistant","content":[{"type":"output_text","text":"native first"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"repeat"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"one","content":[{"type":"text","text":"repeat"}]}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"two","content":[{"type":"text","text":"repeat"}]}}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"repeat"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"only","content":[{"type":"Text","text":"new disk reply"}]}}}
`
	history := History("thread", jsoncompat.NewObject(), []byte(raw), nil)
	data := string(jsoncompat.EncodeCompact(history))
	if strings.Count(data, "native first") != 1 || strings.Count(data, "repeat") != 2 || strings.Count(data, "new disk reply") != 1 {
		t.Fatal(data)
	}
}
