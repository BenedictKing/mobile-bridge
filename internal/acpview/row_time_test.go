package acpview

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func chunk(kind, id, text string) *jsoncompat.Object {
	content := jsoncompat.NewObject()
	content.Set("type", "text")
	content.Set("text", text)
	update := jsoncompat.NewObject()
	update.Set("sessionUpdate", kind)
	update.Set("messageId", id)
	update.Set("content", content)
	return update
}

func TestTimeRowsStampsOnlyLiveRows(t *testing.T) {
	now := 1.0
	view := NewView("s", nil, nil, func() float64 { return now })
	view.TimeRows = true
	// session/load replays old rows: the moment of the replay is not their time.
	view.OnUpdate(chunk("user_message_chunk", "u0", "旧问题"))
	view.OnUpdate(chunk("agent_message_chunk", "a0", "旧回答"))
	view.FinishReplay()
	for _, item := range messages(view.Turns[0]).Items {
		if at := obj(item).MustGet(RowTimeKey); at != nil {
			t.Fatalf("replayed row stamped %v", at)
		}
	}
	now = 2
	view.BeginTurn("新问题")
	now = 3
	view.OnUpdate(chunk("agent_message_chunk", "a1", "新"))
	now = 4
	view.OnUpdate(chunk("agent_message_chunk", "a1", "回答"))
	view.SteerUser("补充")
	want := []any{jsoncompat.Num(2000), jsoncompat.Num(3000), jsoncompat.Num(4000)}
	rows := messages(view.Turns[1]).Items
	if len(rows) != len(want) {
		t.Fatalf("rows=%d", len(rows))
	}
	for index, item := range rows {
		if at := obj(item).MustGet(RowTimeKey); at != want[index] {
			t.Fatalf("row %d time=%v, want %v", index, at, want[index])
		}
	}
}

func TestSyncQuestionsLeavesAgentRequestsAlone(t *testing.T) {
	input, err := jsoncompat.Unmarshal([]byte(`{"questions":[{"header":"仅有标题"},{"options":[]},"坏数据"]}`))
	if err != nil {
		t.Fatal(err)
	}
	card := NewDesktopQuestion("ask", input)
	if got := string(jsoncompat.EncodeCompact(card.MustGet("params").(*jsoncompat.Object).MustGet("questions"))); got !=
		`[{"header":"","question":"仅有标题","multiSelect":false,"options":[]}]` {
		t.Fatalf("questions=%s", got)
	}
	if NewDesktopQuestion("ask", jsoncompat.NewObject()) != nil || NewDesktopQuestion("ask", nil) != nil {
		t.Fatal("unreadable input produced a card")
	}
	view := NewView("s", nil, nil, func() float64 { return 0 })
	view.AddPermission("live", jsoncompat.NewObject())
	asking := &NativeSnapshot{Questions: []*jsoncompat.Object{card}}
	if !view.SyncQuestions(asking) || view.SyncQuestions(asking) || len(view.Requests) != 2 {
		t.Fatalf("requests=%d", len(view.Requests))
	}
	if !view.SyncQuestions(&NativeSnapshot{}) || len(view.Requests) != 1 || view.Requests[0].MustGet("id") != "live" {
		t.Fatal("clearing the question touched the agent's own request")
	}
}
