package accpool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// zcodeLogin builds a bigmodel snapshot the way ZCode 4.x leaves it: the login
// lives in credentials.json, while config.json may still carry the start-plan
// JWT of whoever was logged in before.
func zcodeLogin(userID, name, configUserID string) *zcodeSlot {
	jwt := func(id string) string { return makeJWT(map[string]any{"user_id": id, "sub": id}) }
	userInfo, _ := json.Marshal(map[string]any{"id": userID, "username": name, "displayName": name})
	credentials, _ := json.Marshal(map[string]any{
		"oauth:active_provider":       "bigmodel",
		"zcodejwttoken":               jwt(userID),
		"oauth:bigmodel:access_token": makeJWT(map[string]any{"user_id": 4410130, "customer_id": userID}),
		"oauth:bigmodel:user_info":    string(userInfo),
	})
	config, _ := json.Marshal(map[string]any{"provider": map[string]any{
		"builtin:bigmodel-coding-plan": map[string]any{"enabled": true, "options": map[string]any{"apiKey": "0123456789abcdef0123456789abcdef.LongTermSecret"}},
		"builtin:bigmodel-start-plan":  map[string]any{"enabled": false, "options": map[string]any{"apiKey": jwt(configUserID)}},
	}})
	return &zcodeSlot{Credentials: string(credentials), Config: string(config)}
}

func zcodeIdentityFixture(t *testing.T) (m *Manager, home string, mine, other *Account) {
	t.Helper()
	stubZcodeSecret(t)
	m = newTestManager(t)
	home = t.TempDir()
	t.Setenv("ZCODE_HOME", home)
	account := func(userID, name string) *Account {
		slot := zcodeLogin(userID, name, userID)
		return &Account{ID: userID[:8], Label: name, Nickname: name, UserID: userID, Status: StatusActive,
			Credentials: slot.Credentials, Config: slot.Config}
	}
	mine, other = account("21451766422353294", "mine"), account("7521760460311142", "other")
	for _, acc := range []*Account{mine, other} {
		if err := m.saveAccount("zcode", acc); err != nil {
			t.Fatal(err)
		}
	}
	return m, home, mine, other
}

// The desktop logged in as "other" but left mine's JWT in config.json: the slot
// is other's, and mine's snapshot must not absorb it.
func TestZcodeSlotIdentityFollowsCredentials(t *testing.T) {
	m, home, mine, other := zcodeIdentityFixture(t)
	slot := zcodeLogin(other.UserID, "other", mine.UserID)
	writeZcodeSlotFiles(t, home, slot)

	if active := m.activeID("zcode"); active != other.ID {
		t.Fatalf("active account = %q, want %q", active, other.ID)
	}
	before := mine.Credentials
	syncZcodeAccountSlot(mine)
	if mine.Credentials != before {
		t.Fatal("another account's login was written into this snapshot")
	}
	syncZcodeAccountSlot(other)
	if other.Credentials != slot.Credentials || other.Config != slot.Config {
		t.Fatal("the slot's own account did not pick up the login")
	}
}

func TestZcodeSlotWithoutConfigJWTIsStillIdentified(t *testing.T) {
	m, home, mine, _ := zcodeIdentityFixture(t)
	slot := zcodeLogin(mine.UserID, "mine", mine.UserID)
	slot.Config = `{"provider":{"builtin:bigmodel":{"enabled":true,"options":{}}}}`
	writeZcodeSlotFiles(t, home, slot)
	if active := m.activeID("zcode"); active != mine.ID {
		t.Fatalf("active account = %q, want %q", active, mine.ID)
	}
}

// With an unreadable login JWT only the stale config.json is left to go by.
func TestZcodeSyncSkipsUnreadableLogin(t *testing.T) {
	_, home, mine, other := zcodeIdentityFixture(t)
	slot := zcodeLogin(other.UserID, "other", mine.UserID)
	credentials := parseJSONObject(slot.Credentials)
	credentials["zcodejwttoken"] = "enc:v1:AAAA.BBBB.CCCC"
	raw, _ := json.Marshal(credentials)
	slot.Credentials = string(raw)
	writeZcodeSlotFiles(t, home, slot)
	before := mine.Credentials
	syncZcodeAccountSlot(mine)
	if mine.Credentials != before {
		t.Fatal("an unidentified login was written into the snapshot")
	}
}

// A snapshot that already absorbed someone else's login must stop showing that
// account's numbers, and must not be switched to.
func TestZcodeRefreshFlagsForeignLogin(t *testing.T) {
	m, home, mine, other := zcodeIdentityFixture(t)
	writeZcodeSlotFiles(t, home, &zcodeSlot{Credentials: other.Credentials, Config: other.Config})
	mixed := zcodeLogin(other.UserID, "other", mine.UserID)
	mine.Credentials, mine.Config = mixed.Credentials, mixed.Config
	mine.LevelName, mine.QuotaUpdatedAt = "Lite", 1
	mine.Quota = &Quota{Limits: []*WindowQuota{{Name: "Token 用量", Used: 120, Limit: 1000}}, ResetCredits: &ZcodeResetStatus{}}
	if err := m.saveAccount("zcode", mine); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	restoreBalance, restoreMonitor, restoreReset := zcodeBillingBalanceURL, zcodeMonitorURLs, zcodeResetBaseURL
	zcodeBillingBalanceURL, zcodeMonitorURLs, zcodeResetBaseURL = server.URL, []string{server.URL}, server.URL
	t.Cleanup(func() {
		zcodeBillingBalanceURL, zcodeMonitorURLs, zcodeResetBaseURL = restoreBalance, restoreMonitor, restoreReset
	})

	if err := m.Switch(context.Background(), "zcode", mine.ID, "manual", nil, nil); err == nil || !strings.Contains(err.Error(), "另一个账号") {
		t.Fatalf("switching to a mixed snapshot: %v", err)
	}
	if _, err := m.RefreshQuota(context.Background(), "zcode", mine.ID); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("refresh must name the other account, got %v", err)
	}
	saved, err := m.loadAccount("zcode", mine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != StatusReauthRequired || saved.Quota != nil || saved.LevelName != "" || saved.QuotaError == "" {
		t.Fatalf("mixed snapshot: status=%q quota=%+v level=%q error=%q", saved.Status, saved.Quota, saved.LevelName, saved.QuotaError)
	}
	if hits.Load() != 0 {
		t.Fatalf("the other account's tokens were used %d times", hits.Load())
	}
}

func TestZcodeReauthRejectsAnotherAccount(t *testing.T) {
	m, _, mine, other := zcodeIdentityFixture(t)
	wrong := zcodeLogin(other.UserID, "other", other.UserID)
	if _, err := m.persistLogin("zcode", &Account{UserID: other.UserID, Credentials: wrong.Credentials, Config: wrong.Config}, mine.ID); err == nil ||
		!strings.Contains(err.Error(), "另一个账号（other）") {
		t.Fatalf("re-login as someone else: %v", err)
	}
	saved, err := m.loadAccount("zcode", mine.ID)
	if err != nil || saved.UserID != mine.UserID || saved.Credentials != mine.Credentials {
		t.Fatalf("the account was changed: %v", err)
	}
	right := zcodeLogin(mine.UserID, "renamed", mine.UserID)
	if _, err := m.persistLogin("zcode", &Account{UserID: mine.UserID, Credentials: right.Credentials, Config: right.Config}, mine.ID); err != nil {
		t.Fatalf("re-login as the same account: %v", err)
	}
}

// Rows as returned for a V2 Pro account, plus the credit-metered V3 shape the
// official client handles the same way.
func TestZcodeMonitorWeeklyWindow(t *testing.T) {
	for kind, name := range map[string]string{"TOKENS_LIMIT": "Token 用量", "CREDIT_LIMIT": "积分用量"} {
		t.Run(kind, func(t *testing.T) {
			quota := normalizeZcodeMonitor(parseJSONObject(`{"code":200,"data":{"limits":[
				{"type":"TIME_LIMIT","unit":5,"number":1,"usage":1000,"currentValue":0,"remaining":1000,"percentage":0,"nextResetTime":1800753422999},
				{"type":"` + kind + `","unit":6,"number":1,"percentage":99,"nextResetTime":1798679822984},
				{"type":"` + kind + `","unit":3,"number":5,"usage":12000,"currentValue":0,"percentage":7,"nextResetTime":1798098842270}
			],"level":"pro"}}`))
			if len(quota.Limits) != 2 || quota.Limits[0].Name != name || quota.Limits[1].Name != "MCP 用量" {
				t.Fatalf("limits: %+v", quota.Limits)
			}
			fiveHour := quota.Limits[0]
			if fiveHour.Used != 70 || fiveHour.Limit != 1000 || fiveHour.WindowUnit != "minute" ||
				fiveHour.WindowDuration == nil || *fiveHour.WindowDuration != 300 {
				t.Fatalf("five-hour window: %+v", fiveHour)
			}
			if quota.Weekly == nil || quota.Weekly.Used != 990 || quota.Weekly.WindowUnit != "week" || quota.Weekly.ResetAt == "" {
				t.Fatalf("weekly window: %+v", quota.Weekly)
			}
			if zcodeTokenWindow(primaryWindows(quota)) != fiveHour {
				t.Fatal("reset cards must look at the five-hour window")
			}
			// The weekly window answers to the long-term threshold.
			if got := ExhaustedWindows(quota, 0.95, 1); len(got) != 0 {
				t.Fatalf("weekly judged by the regular threshold: %+v", got)
			}
			if got := ExhaustedWindows(quota, 0.95, 0.99); len(got) != 1 || got[0] != quota.Weekly {
				t.Fatalf("exhausted: %+v", got)
			}
		})
	}
}

// A five-hour card cannot restore an account whose weekly quota is gone.
func TestAutoSwitchKeepsZcodeCardWhenWeeklyExhausted(t *testing.T) {
	for _, failedSession := range []string{"", "sess-1"} {
		m, _ := zcodeResetFixture(t)
		useHits := stubZcodeResetAPIAt(t, 1, 99)
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			weekly := "10"
			if strings.Contains(r.Header.Get("authorization"), "zra") {
				weekly = "100"
			}
			_, _ = w.Write([]byte(`{"code":200,"data":{"level":"pro","limits":[` +
				`{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":` + map[string]string{"100": "99", "10": "10"}[weekly] + `,"nextResetTime":4099680000000},` +
				`{"type":"TOKENS_LIMIT","unit":6,"number":1,"percentage":` + weekly + `,"nextResetTime":4099680000000}]}}`))
		}))
		t.Cleanup(monitor.Close)
		zcodeMonitorURLs = []string{monitor.URL}
		auto := NewAutoSwitcher(m)
		auto.now = m.now
		auto.Sessions = func(string) SessionManager { return &fakeSM{} }
		switched, err := auto.HandleQuotaExhaustion(context.Background(), "zcode", failedSession)
		if err != nil || !switched {
			t.Fatalf("session %q: switched=%v err=%v", failedSession, switched, err)
		}
		if useHits.Load() != 0 {
			t.Fatalf("session %q: %d five-hour cards were wasted", failedSession, useHits.Load())
		}
	}
}
