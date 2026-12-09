package timeline

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestAssistantModeMarkerIsHidden(t *testing.T) {
	newMessage := func(id, kind, role, text string) *jsoncompat.Object {
		message := jsoncompat.NewObject()
		message.Set("id", id)
		message.Set("kind", kind)
		message.Set("role", role)
		message.Set("text", text)
		return message
	}
	turn := jsoncompat.NewObject()
	turn.Set("id", "turn-1")
	turn.Set("status", "completed")
	turn.Set("messages", &jsoncompat.Array{Items: []any{
		newMessage("u1", "userMessage", "user", "<thinking_mode>interactive</thinking_mode> 为什么"),
		newMessage("a1", "agentMessage", "assistant", "<thinking_mode>interactive</thinking_mode>"),
		newMessage("a2", "agentMessage", "assistant", "<thinking_mode>interactive</thinking_mode>\n结论"),
	}})
	view := jsoncompat.NewObject()
	view.Set("sequence", jsoncompat.Num(1))
	view.Set("turns", &jsoncompat.Array{Items: []any{turn}})

	projection := New(func() string { return "epoch-1" })
	projection.Update(view)
	rows := projection.Page(20, "").MustGet("rows").(*jsoncompat.Array).Items
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want user row plus one assistant row", len(rows))
	}
	user := rows[0].(*jsoncompat.Object).MustGet("text")
	if user != "<thinking_mode>interactive</thinking_mode> 为什么" {
		t.Fatalf("user text changed: %v", user)
	}
	if got := rows[1].(*jsoncompat.Object).MustGet("text"); got != "结论" {
		t.Fatalf("assistant text = %v", got)
	}
}
