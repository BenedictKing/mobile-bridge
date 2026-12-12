package httpd

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/usersettings"
)

// TestUserSettingsAPI covers the cross-device default compaction level: the
// auth gate, the unsaved default, persistence and validation.
func TestUserSettingsAPI(t *testing.T) {
	dataDir := t.TempDir()
	authenticator := auth.NewAuth(auth.Config{Mode: "none"})
	token, session, err := authenticator.NewSession("127.0.0.1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	csrf, _ := session.MustGet("csrf").(string)
	server := New(authenticator, fsys{}, 8793, "instance")
	server.UserSettings = usersettings.New(filepath.Join(dataDir, "user-settings.json"))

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

	// Never saved: the default level, flagged as unconfigured so clients can
	// adopt a value an older build left in the browser.
	defaults := request(http.MethodGet, "/api/user-settings", "")
	if defaults.Code != http.StatusOK ||
		!strings.Contains(defaults.Body.String(), `"defaultCompact": "main"`) ||
		!strings.Contains(defaults.Body.String(), `"configured": false`) {
		t.Fatalf("defaults status=%d body=%s", defaults.Code, defaults.Body.String())
	}

	// POST persists; a fresh instance sees the saved value.
	saved := request(http.MethodPost, "/api/user-settings", `{"defaultCompact":"latest"}`)
	if saved.Code != http.StatusOK || !strings.Contains(saved.Body.String(), `"defaultCompact": "latest"`) ||
		!strings.Contains(saved.Body.String(), `"configured": true`) {
		t.Fatalf("save status=%d body=%s", saved.Code, saved.Body.String())
	}
	if reloaded := usersettings.New(filepath.Join(dataDir, "user-settings.json")).Public(); reloaded.MustGet("defaultCompact") != "latest" {
		t.Fatal("POST did not persist user-settings.json")
	}
	if again := request(http.MethodGet, "/api/user-settings", ""); !strings.Contains(again.Body.String(), `"defaultCompact": "latest"`) {
		t.Fatalf("reload status=%d body=%s", again.Code, again.Body.String())
	}

	// Invalid bodies are 400: an unknown level, a wrong type, or not an object.
	for _, body := range []string{`{"defaultCompact":"nope"}`, `{"defaultCompact":1}`, `[1]`} {
		if bad := request(http.MethodPost, "/api/user-settings", body); bad.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d body=%s", body, bad.Code, bad.Body.String())
		}
	}
	// Rejected writes leave the stored value alone.
	if still := request(http.MethodGet, "/api/user-settings", ""); !strings.Contains(still.Body.String(), `"defaultCompact": "latest"`) {
		t.Fatalf("failed write corrupted state: %s", still.Body.String())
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
	if noCSRFResponse.Code != http.StatusForbidden || server.UserSettings.Public().MustGet("configured") != false {
		t.Fatalf("missing CSRF status=%d body=%s", noCSRFResponse.Code, noCSRFResponse.Body.String())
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
