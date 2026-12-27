package httpd

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestInboxListsDesktopQuestion(t *testing.T) {
	input, err := jsoncompat.Unmarshal([]byte(`{"questions":[{"header":"时间预算","question":"占用多久？"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	kind, summary := inboxRequestSummary(acpview.NewDesktopQuestion("ask-1", input))
	if kind != "question" || summary != "占用多久？" {
		t.Fatalf("kind=%q summary=%q", kind, summary)
	}
}
