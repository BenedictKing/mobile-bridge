package httpd

import (
	"net/http"
	"reflect"
	"testing"
)

const notificationPolicyDefaultsPath = "/api/notifications/policy/defaults"

func TestNotificationPolicyDefaultsSeparateFromChannelSettings(t *testing.T) {
	f := newMobileAPIFixture(t, "none")
	const channels = "/api/notifications/defaults"
	const chat = "/api/sessions/policy-chat/notifications"
	request := func(method, path, body string) map[string]any {
		t.Helper()
		r := f.request(method, path, body)
		if r.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body.String())
		}
		return decodeMobileJSON(t, r)
	}
	initial := map[string]any{"requests": true, "completion": false}
	saved := map[string]any{"requests": false, "completion": true}
	if got := request(http.MethodGet, notificationPolicyDefaultsPath, ""); !reflect.DeepEqual(got, initial) {
		t.Fatalf("initial policy = %v", got)
	}
	before := request(http.MethodPost, channels, `{"enabled":true,"topic":"fixture","token":"test-token","barkEnabled":true,"barkKey":"test-key","mobileEnabled":false}`)
	for key, want := range map[string]any{"enabled": true, "topic": "fixture", "token": "test-token", "barkEnabled": true, "barkKey": "test-key", "mobileEnabled": false} {
		if before[key] != want {
			t.Fatalf("channel setting %s = %v, want %v", key, before[key], want)
		}
	}
	request(http.MethodPost, chat, `{"requests":"on","completion":"inherit"}`)
	if got := request(http.MethodPost, notificationPolicyDefaultsPath, `{"requests":false,"completion":true,"clearToken":true,"mobileEnabled":true}`); !reflect.DeepEqual(got, saved) {
		t.Fatalf("saved policy = %v", got)
	}
	if got := request(http.MethodGet, channels, ""); !reflect.DeepEqual(got, before) {
		t.Fatalf("policy update changed channel settings: %v", got)
	}
	request(http.MethodPost, channels, `{"includeTitle":true,"requests":true,"completion":false}`)
	if got := request(http.MethodGet, notificationPolicyDefaultsPath, ""); !reflect.DeepEqual(got, saved) {
		t.Fatalf("policy after channel update = %v", got)
	}
	got := request(http.MethodGet, chat, "")
	if got["requests"] != "on" || got["completion"] != "inherit" || got["notifyOnRequest"] != true || got["notifyOnCompletion"] != true {
		t.Fatalf("chat override and inherited completion after save = %v", got)
	}
}

func TestNotificationPolicyDefaultsRejectedRequests(t *testing.T) {
	f := newMobileAPIFixture(t, "none")
	const path = notificationPolicyDefaultsPath
	const body = `{"requests":false,"completion":true}`
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if r := f.serve(f.build(method, path, body, false)); r.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s: %d", method, r.Code)
		}
	}
	req := f.build(http.MethodPost, path, body, true)
	req.Header.Del("X-CSRF-Token")
	if r := f.serve(req); r.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", r.Code)
	}
	if r := f.request(http.MethodPut, path, body); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unsupported method: %d", r.Code)
	}
	for _, invalid := range []string{`{`, `[]`, `{"requests":false}`, `{"requests":false,"completion":"on"}`} {
		if r := f.request(http.MethodPost, path, invalid); r.Code != http.StatusBadRequest {
			t.Fatalf("invalid policy %s: %d %s", invalid, r.Code, r.Body.String())
		}
	}
	r := f.request(http.MethodGet, path, "")
	if got := decodeMobileJSON(t, r); r.Code != http.StatusOK || got["requests"] != true || got["completion"] != false {
		t.Fatalf("policy after rejected writes: %d %v", r.Code, got)
	}
	f.server.NotificationDir = ""
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if r := f.request(method, path, body); r.Code != http.StatusBadRequest {
			t.Fatalf("notifications unavailable, %s: %d", method, r.Code)
		}
	}
}
