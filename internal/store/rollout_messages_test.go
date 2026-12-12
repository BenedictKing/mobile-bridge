package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestRolloutPairsImageMessagesInEitherOrder(t *testing.T) {
	const text = "inspect this"
	local := func(id, path string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":%q,"client_id":%q,"content":[{"type":"text","text":%q},{"type":"local_image","path":%q}]}}}`, id, "submission-"+id, text, path)
	}
	response := func(id, tag, url string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"message","role":"user","id":%q,"content":[{"type":"input_text","text":%q},{"type":"input_text","text":%q},{"type":"input_image","image_url":%q},{"type":"input_text","text":"</image>"}]}}`, id, text, tag, url)
	}
	a := local("native-a", "/a.png")
	b := local("native-b", "/b.png")
	rawA := response("raw-a", `<image name=[Image #1] path="/a.png">`, "data:image/png;base64,AAAA")
	rawB := response("raw-b", `<image name=[Image #1] path="/b.png">`, "data:image/png;base64,BBBB")
	legacy := response("raw-old", "<image>", "data:image/png;base64,CCCC")
	withoutPhoto := `{"type":"response_item","payload":{"type":"message","role":"user","id":"native-a","content":[{"type":"input_text","text":"inspect this"}]}}`
	for _, tt := range []struct {
		name    string
		records []string
		markers []string
	}{
		{"native first", []string{a, rawA}, []string{"base64,AAAA"}},
		{"response first", []string{rawA, a}, []string{"base64,AAAA"}},
		{"older wrapper", []string{a, legacy}, []string{"base64,CCCC"}},
		{"distinct photos", []string{a, rawB}, []string{"/a.png", "base64,BBBB"}},
		{"out of order", []string{a, b, rawB, rawA}, []string{"base64,AAAA", "base64,BBBB"}},
		{"repeated prompt", []string{a, a, rawA, rawA}, []string{"base64,AAAA", "base64,AAAA"}},
		{"prefer exact id", []string{a, b, strings.Replace(legacy, "raw-old", "native-b", 1)}, []string{"/a.png", "base64,CCCC"}},
		{"native image retained", []string{a, withoutPhoto}, []string{"/a.png"}},
		{"native image recovered", []string{withoutPhoto, a}, []string{"/a.png"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			history := History("thread", jsoncompat.NewObject(), []byte(strings.Join(tt.records, "\n")), nil)
			turns := orDefault(history, "turns").Items
			items := orDefault(obj(turns[0]), "items").Items
			if len(items) != len(tt.markers) {
				t.Fatalf("got %d rows, want %d", len(items), len(tt.markers))
			}
			if got := obj(items[0]).MustGet("clientId"); got != "submission-native-a" {
				t.Fatalf("first native submission identity lost: %v", got)
			}
			for i, marker := range tt.markers {
				if !strings.Contains(string(jsoncompat.EncodeCompact(items[i])), marker) {
					t.Fatalf("row %d lost its attachment %q", i, marker)
				}
			}
		})
	}
}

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
	data := string(jsoncompat.EncodeCompact(history.MustGet("turns")))
	if strings.Count(data, "native first") != 1 || strings.Count(data, "repeat") != 2 || strings.Count(data, "new disk reply") != 1 {
		t.Fatal(data)
	}
}
