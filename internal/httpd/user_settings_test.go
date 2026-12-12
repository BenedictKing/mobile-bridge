package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/usersettings"
)

type userSettingsView struct {
	DefaultCompact  string `json:"defaultCompact"`
	NewChatWorktree struct {
		Enabled bool   `json:"enabled"`
		Base    string `json:"base"`
	} `json:"newChatWorktree"`
	Saved map[string]bool `json:"saved"`
}

func decodeUserSettings(t *testing.T, response *httptest.ResponseRecorder) userSettingsView {
	t.Helper()
	var view userSettingsView
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatalf("user settings not json (%q): %v", response.Body.String(), err)
	}
	return view
}

// TestUserSettingsAPI covers the cross-device user habits (the default
// compaction level and the remembered new-chat worktree choice): the auth
// gate, unsaved defaults, persistence and validation.
func TestUserSettingsAPI(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "user-settings.json")
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	csrf, _ := session.MustGet("csrf").(string)
	server := New(authenticator, fsys{}, 8793, "instance")
	server.UserSettings = usersettings.New(path)

	request := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		httptestRequest := httptest.NewRequest(method, "http://127.0.0.1:8793"+target, strings.NewReader(body))
		httptestRequest.Host = "127.0.0.1:8793"
		httptestRequest.Header.Set("Origin", "http://127.0.0.1:8793")
		if body != "" {
			httptestRequest.Header.Set("Content-Type", "application/json")
			httptestRequest.Header.Set("X-CSRF-Token", csrf)
		}
		httptestRequest.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptestRequest)
		return response
	}

	// Unauthenticated reads stay behind the auth gate.
	unauthenticated := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8793/api/user-settings", nil)
	unauthenticated.Host = "127.0.0.1:8793"
	anonymousResponse := httptest.NewRecorder()
	server.ServeHTTP(anonymousResponse, unauthenticated)
	if anonymousResponse.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", anonymousResponse.Code)
	}

	// Never saved: the defaults, with every item flagged unsaved so clients
	// can adopt a value an older build left in the browser.
	defaults := request(http.MethodGet, "/api/user-settings", "")
	view := decodeUserSettings(t, defaults)
	if defaults.Code != http.StatusOK || view.DefaultCompact != "main" || view.NewChatWorktree.Enabled || view.NewChatWorktree.Base != "fresh" {
		t.Fatalf("defaults status=%d body=%s", defaults.Code, defaults.Body.String())
	}
	if len(view.Saved) != 2 || view.Saved["defaultCompact"] || view.Saved["newChatWorktree"] {
		t.Fatalf("fresh gateway must report both items unsaved: %s", defaults.Body.String())
	}

	// POST persists each item on its own; a fresh instance sees the saved values.
	saved := request(http.MethodPost, "/api/user-settings", `{"defaultCompact":"latest"}`)
	view = decodeUserSettings(t, saved)
	if saved.Code != http.StatusOK || view.DefaultCompact != "latest" || !view.Saved["defaultCompact"] || view.Saved["newChatWorktree"] {
		t.Fatalf("save status=%d body=%s", saved.Code, saved.Body.String())
	}
	if reloaded := usersettings.New(path); reloaded.Public().MustGet("defaultCompact") != "latest" {
		t.Fatalf("POST did not persist user-settings.json: %s", reloaded.Public())
	}
	saved = request(http.MethodPost, "/api/user-settings", `{"newChatWorktree":{"enabled":true,"base":"head"}}`)
	view = decodeUserSettings(t, saved)
	if saved.Code != http.StatusOK || !view.NewChatWorktree.Enabled || view.NewChatWorktree.Base != "head" || !view.Saved["newChatWorktree"] {
		t.Fatalf("worktree save status=%d body=%s", saved.Code, saved.Body.String())
	}
	again := request(http.MethodGet, "/api/user-settings", "")
	view = decodeUserSettings(t, again)
	if view.DefaultCompact != "latest" || !view.NewChatWorktree.Enabled || view.NewChatWorktree.Base != "head" || !view.Saved["defaultCompact"] || !view.Saved["newChatWorktree"] {
		t.Fatalf("reload status=%d body=%s", again.Code, again.Body.String())
	}
	if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), `"defaultCompact": "latest"`) || !strings.Contains(string(raw), `"base": "head"`) {
		t.Fatalf("stored file=%q err=%v", raw, err)
	}

	// Invalid bodies are 400: unknown or wrongly typed values, or not an object.
	for _, body := range []string{
		`{"defaultCompact":"nope"}`, `{"defaultCompact":1}`,
		`{"newChatWorktree":"yes"}`, `{"newChatWorktree":{"enabled":"true"}}`, `{"newChatWorktree":{"base":"main"}}`,
		`[1]`,
	} {
		if bad := request(http.MethodPost, "/api/user-settings", body); bad.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d body=%s", body, bad.Code, bad.Body.String())
		}
	}
	// Rejected writes leave the stored values alone.
	still := decodeUserSettings(t, request(http.MethodGet, "/api/user-settings", ""))
	if still.DefaultCompact != "latest" || !still.NewChatWorktree.Enabled || still.NewChatWorktree.Base != "head" {
		t.Fatalf("failed write corrupted state: %+v", still)
	}

	// Writes need the CSRF token.
	server.UserSettings = usersettings.New(filepath.Join(t.TempDir(), "user-settings.json"))
	noCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8793/api/user-settings", strings.NewReader(`{"defaultCompact":"latest"}`))
	noCSRF.Host = "127.0.0.1:8793"
	noCSRF.Header.Set("Origin", "http://127.0.0.1:8793")
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRF.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	noCSRFResponse := httptest.NewRecorder()
	server.ServeHTTP(noCSRFResponse, noCSRF)
	if noCSRFResponse.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status=%d body=%s", noCSRFResponse.Code, noCSRFResponse.Body.String())
	}
	if fresh := decodeUserSettings(t, request(http.MethodGet, "/api/user-settings", "")); fresh.Saved["defaultCompact"] {
		t.Fatalf("a write without CSRF reached the store: %+v", fresh)
	}

	// Without server wiring the route degrades to the standard conflict.
	unwired := New(auth.NewAuth(auth.Config{Mode: "none"}), fsys{}, 8793, "instance")
	unwiredToken, _, err := unwired.Auth.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	unwiredRequest := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8793/api/user-settings", nil)
	unwiredRequest.Host = "127.0.0.1:8793"
	unwiredRequest.AddCookie(&http.Cookie{Name: auth.CookieName, Value: unwiredToken})
	unwiredResponse := httptest.NewRecorder()
	unwired.ServeHTTP(unwiredResponse, unwiredRequest)
	if unwiredResponse.Code != http.StatusConflict {
		t.Fatalf("unwired status=%d body=%s", unwiredResponse.Code, unwiredResponse.Body.String())
	}
}
