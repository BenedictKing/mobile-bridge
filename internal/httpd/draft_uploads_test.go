package httpd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/BenedictKing/mobile-bridge/internal/uploads"
)

// A draft outlives the page, so the client asks which of its uploads are still
// there, and moves them along when an empty chat is replaced.
func TestDraftUploadsCanBeCheckedAndAdopted(t *testing.T) {
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.Uploads = uploads.New(t.TempDir())
	const from, to = "old-chat", "new-chat"
	kept, gone := uuid.NewString(), uuid.NewString()
	if _, err := server.Uploads.Put(from, kept, "截屏.png", []byte("\x89PNG\r\n\x1a\nrest")); err != nil {
		t.Fatal(err)
	}
	available := func(thread string) string {
		response := featureRequest(server, token, csrf, http.MethodGet, "/api/sessions/"+thread+"/uploads?ids="+kept+","+gone+",bad", "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", thread, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	if body := available(from); !strings.Contains(body, kept) || strings.Contains(body, gone) || strings.Contains(body, "localPath") {
		t.Fatalf("available=%s", body)
	}
	if body := available(to); strings.Contains(body, kept) {
		t.Fatalf("an upload showed up in another chat: %s", body)
	}
	for range 2 {
		response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/"+to+"/adopt-uploads", `{"from":"`+from+`","ids":["`+kept+`","`+gone+`"]}`)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "截屏.png") || strings.Contains(response.Body.String(), gone) {
			t.Fatalf("adopt status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if body := available(to); !strings.Contains(body, kept) {
		t.Fatalf("adopted upload missing: %s", body)
	}
	for _, body := range []string{`{}`, `{"from":"old-chat","ids":[]}`, `{"from":"../old-chat","ids":["` + kept + `"]}`} {
		if response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/"+to+"/adopt-uploads", body); response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", body, response.Code, response.Body.String())
		}
	}
	if response := featureRequest(server, token, "wrong", http.MethodPost, "/api/sessions/"+to+"/adopt-uploads", `{"from":"old-chat","ids":["`+kept+`"]}`); response.Code == http.StatusOK {
		t.Fatal("adopting must require the CSRF token")
	}
}
