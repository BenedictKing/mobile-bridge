package acpruntime

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestDesktopQuestionIsShownButCannotBeAnswered(t *testing.T) {
	manager, marker := startMarkerManager(t)
	input, err := jsoncompat.Unmarshal([]byte(`{"questions":[{"question":"占用多久？","options":[{"label":"一小时"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	asking := true
	manager.NativeTranscript = func(string) (*acpview.NativeSnapshot, error) {
		snapshot := historySnapshot()
		if asking {
			snapshot.Questions = []*jsoncompat.Object{acpview.NewDesktopQuestion("ask-1", input)}
		}
		return snapshot, nil
	}
	session, err := manager.OpenHistory("session-history", "/work")
	if err != nil {
		t.Fatal(err)
	}
	pending := session.PendingRequests().Requests
	if len(pending) != 1 || pending[0].MustGet("id") != "ask-1" || session.Activity().PendingRequests != 1 {
		t.Fatalf("pending=%v", pending)
	}
	before := session.Sequence()
	session.RefreshNative()
	if len(session.PendingRequests().Requests) != 1 {
		t.Fatal("a second read duplicated the question")
	}
	response := jsoncompat.NewObject()
	response.Set("optionId", "一小时")
	if err := session.Respond("ask-1", response); err == nil {
		t.Fatal("the gateway accepted an answer it cannot deliver")
	}
	asking = false
	session.RefreshNative()
	if left := session.PendingRequests().Requests; len(left) != 0 || session.Sequence() <= before {
		t.Fatalf("answered question stayed: %v", left)
	}
	assertAgentNotStarted(t, marker)
}
