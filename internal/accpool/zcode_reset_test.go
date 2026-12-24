package accpool

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// zcodeUseRig scripts /use on top of the shared reset stubs: every request's
// key and type are recorded, and a spent card restores the window.
type zcodeUseRig struct {
	m    *Manager
	mu   sync.Mutex
	keys []string
	// answer, when set, replies to the nth /use call (from 1) and reports
	// whether it did; spend applies the reset on the server side.
	answer func(n int, w http.ResponseWriter, spend func()) bool
	used   atomic.Int32
	weekly atomic.Int32
	spent  atomic.Int32
	// resetAt is the five-hour window's natural reset in ms (0 = not reported);
	// grant makes the next opportunity ask hand out a card; down fails the
	// quota reads.
	resetAt     atomic.Int64
	grant, down atomic.Bool
}

func newZcodeUseRig(t *testing.T, cards, used, weekly int) *zcodeUseRig {
	t.Helper()
	m, _ := zcodeResetFixture(t)
	stubZcodeResetAPIAt(t, cards, used)
	settle := zcodeResetSettle
	zcodeResetSettle = []time.Duration{0, 0, 0}
	t.Cleanup(func() { zcodeResetSettle = settle })
	rig := &zcodeUseRig{m: m}
	rig.used.Store(int32(used))
	rig.weekly.Store(int32(weekly))
	rig.resetAt.Store(4099680000000)
	setZcodeResetHook(t, func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool {
		switch {
		case strings.Contains(path, "/zcode-plan/billing/"):
			jsonReply(w, http.StatusOK, `{"code":0,"data":{}}`)
		case strings.Contains(path, "/monitor/") && rig.down.Load():
			jsonReply(w, http.StatusInternalServerError, `{"message":"boom"}`)
		case strings.HasSuffix(path, "/coding-plan/reset/opportunity") && rig.grant.CompareAndSwap(true, false):
			held.Store(1)
			jsonReply(w, http.StatusOK, `{"code":0,"data":{"granted":true}}`)
		case strings.Contains(path, "/monitor/"):
			fiveHour := map[string]any{"type": "TOKENS_LIMIT", "unit": 3, "number": 5, "percentage": rig.used.Load()}
			if at := rig.resetAt.Load(); at > 0 {
				fiveHour["nextResetTime"] = at
			}
			limits := []map[string]any{fiveHour}
			if weekly >= 0 {
				limits = append(limits, map[string]any{"type": "TOKENS_LIMIT", "unit": 6, "number": 1, "percentage": rig.weekly.Load(), "nextResetTime": 4099680000000})
			}
			raw, _ := json.Marshal(map[string]any{"code": 200, "data": map[string]any{"level": "pro", "limits": limits}})
			jsonReply(w, http.StatusOK, string(raw))
		case strings.HasSuffix(path, "/coding-plan/reset/status") && held.Load() > 0:
			jsonReply(w, http.StatusOK, `{"code":0,"data":{"available_five_hour_resets":[{"expire_at":4099680000000},{"expire_at":1000}],"available_week_resets":[{"expire_at":4099680000000}]}}`)
		case strings.HasSuffix(path, "/coding-plan/reset/use"):
			var body struct {
				Key  string `json:"idempotency_key"`
				Type string `json:"reset_type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rig.mu.Lock()
			seen := false
			for _, key := range rig.keys {
				seen = seen || key == body.Type+":"+body.Key
			}
			rig.keys = append(rig.keys, body.Type+":"+body.Key)
			n := len(rig.keys)
			rig.mu.Unlock()
			spend := func() {
				if seen {
					return // the server answers a repeated key without spending
				}
				rig.spent.Add(1)
				held.Store(0)
				rig.used.Store(0)
				if body.Type == ResetCardWeek {
					rig.weekly.Store(0)
				}
			}
			if rig.answer != nil && rig.answer(n, w, spend) {
				return true
			}
			spend()
			jsonReply(w, http.StatusOK, `{"code":0,"data":{"used":true}}`)
		default:
			return false
		}
		return true
	})
	return rig
}

func (r *zcodeUseRig) use(resetType, requestID string) (*ResetCardResult, error) {
	return r.m.UseResetCard(context.Background(), "zcode", "zra", resetType, requestID)
}

func TestUseResetCardSpendsOneCardAndRefreshes(t *testing.T) {
	for _, resetType := range []string{ResetCardFiveHour, ResetCardWeek} {
		t.Run(resetType, func(t *testing.T) {
			rig := newZcodeUseRig(t, 1, 80, 60)
			result, err := rig.use(resetType, "request-0001")
			if err != nil || result.Outcome != ResetCardOutcomeUsed || !result.Refreshed {
				t.Fatalf("result: %+v err=%v", result, err)
			}
			if len(rig.keys) != 1 || rig.keys[0] != resetType+":request-0001" {
				t.Fatalf("the request id must be the idempotency key: %v", rig.keys)
			}
			acc, _ := rig.m.loadAccount("zcode", "zra")
			if window := zcodeResetTarget(acc.Quota, resetType); window.Used != 0 || acc.Quota.ResetCredits.FiveHourCards != 0 {
				t.Fatalf("snapshot must show the reset: %+v %+v", window, acc.Quota.ResetCredits)
			}
			// 手机没收到回执而重试同一请求：不再消耗。
			rig.used.Store(30)
			if again, err := rig.use(resetType, "request-0001"); err != nil || again.Outcome != ResetCardOutcomeUsed {
				t.Fatalf("repeat: %+v err=%v", again, err)
			}
			if rig.spent.Load() != 1 || len(rig.keys) != 1 {
				t.Fatalf("spent=%d keys=%v", rig.spent.Load(), rig.keys)
			}
		})
	}
}

func TestUseResetCardWorksForBackupAccountWithSwitchingOff(t *testing.T) {
	rig := newZcodeUseRig(t, 1, 100, -1)
	if err := rig.m.SetAutoSwitch("zcode", false); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.m.UseResetCard(context.Background(), "zcode", "zrb", ResetCardFiveHour, "request-0001"); err != nil {
		t.Fatal(err)
	}
	if rig.spent.Load() != 1 || rig.m.activeID("zcode") != "zra" {
		t.Fatalf("spent=%d active=%q", rig.spent.Load(), rig.m.activeID("zcode"))
	}
}

func TestUseResetCardRefusesWithoutSpending(t *testing.T) {
	cases := []struct {
		name                 string
		cards, used, weekly  int
		kind, resetType, req string
		outcome, message     string
	}{
		{"window already restored", 1, 0, -1, "zcode", ResetCardFiveHour, "request-0001", ResetCardOutcomeNothing, ""},
		{"no card held", 0, 80, -1, "zcode", ResetCardFiveHour, "request-0001", "", "没有可用重置卡"},
		{"plan without a weekly window", 1, 80, -1, "zcode", ResetCardWeek, "request-0001", "", "没有周额度"},
		{"unknown type", 1, 80, -1, "zcode", "MONTH", "request-0001", "", "类型无效"},
		{"bad request id", 1, 80, -1, "zcode", ResetCardFiveHour, "x", "", "标识无效"},
		{"agent without cards", 1, 80, -1, "kimi", ResetCardFiveHour, "request-0001", "", "没有重置卡"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newZcodeUseRig(t, tc.cards, tc.used, tc.weekly)
			result, err := rig.m.UseResetCard(context.Background(), tc.kind, "zra", tc.resetType, tc.req)
			if tc.outcome != "" && (err != nil || result.Outcome != tc.outcome) {
				t.Fatalf("result: %+v err=%v", result, err)
			}
			if tc.message != "" && (err == nil || !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("error: %v, want %q", err, tc.message)
			}
			if len(rig.keys) != 0 {
				t.Fatalf("no card may be requested: %v", rig.keys)
			}
		})
	}
}

// 回执丢失：官方可能已经扣卡。之后不管谁来重试，都沿用原标识或直接认定完成。
func TestUseResetCardUnclearOutcomeNeverSpendsTwice(t *testing.T) {
	t.Run("the lost request did not go through", func(t *testing.T) {
		rig := newZcodeUseRig(t, 1, 80, -1)
		rig.answer = func(n int, w http.ResponseWriter, spend func()) bool {
			if n > 1 {
				return false
			}
			jsonReply(w, http.StatusBadGateway, `upstream`)
			return true
		}
		if _, err := rig.use(ResetCardFiveHour, "request-0001"); err == nil || !strings.Contains(err.Error(), "结果不明") {
			t.Fatalf("first: %v", err)
		}
		// 刷新页面后请求标识已换新，仍沿用未决的那个。
		if result, err := rig.use(ResetCardFiveHour, "request-0002"); err != nil || result.Outcome != ResetCardOutcomeUsed {
			t.Fatalf("retry: %+v err=%v", result, err)
		}
		if len(rig.keys) != 2 || rig.keys[0] != rig.keys[1] || !strings.HasSuffix(rig.keys[1], "request-0001") {
			t.Fatalf("the retry must keep the key: %v", rig.keys)
		}
	})
	t.Run("the lost request went through", func(t *testing.T) {
		rig := newZcodeUseRig(t, 1, 80, -1)
		rig.answer = func(n int, w http.ResponseWriter, spend func()) bool {
			spend()
			dropConnection(w)
			return true
		}
		if _, err := rig.use(ResetCardFiveHour, "request-0001"); err == nil {
			t.Fatal("a dropped connection must be reported")
		}
		result, err := rig.use(ResetCardFiveHour, "request-0001")
		if err != nil || result.Outcome != ResetCardOutcomeUsed || rig.spent.Load() != 1 || len(rig.keys) != 1 {
			t.Fatalf("result=%+v err=%v spent=%d keys=%v", result, err, rig.spent.Load(), rig.keys)
		}
	})
	t.Run("a refusal is not retried under the old key", func(t *testing.T) {
		rig := newZcodeUseRig(t, 1, 80, -1)
		rig.answer = func(n int, w http.ResponseWriter, spend func()) bool {
			if n > 1 {
				return false
			}
			jsonReply(w, http.StatusOK, `{"code":3302,"msg":"not eligible"}`)
			return true
		}
		if _, err := rig.use(ResetCardFiveHour, "request-0001"); err == nil || !strings.Contains(err.Error(), "not eligible") {
			t.Fatalf("first: %v", err)
		}
		if _, err := rig.use(ResetCardFiveHour, "request-0002"); err != nil || !strings.HasSuffix(rig.keys[1], "request-0002") {
			t.Fatalf("err=%v keys=%v", err, rig.keys)
		}
	})
}

// 自动与手动同时发生：只消耗一张。官方数字滞后时自动用卡也不再追加。
func TestResetCardAutomaticAndManualDoNotStack(t *testing.T) {
	rig := newZcodeUseRig(t, 1, 99, -1)
	auto := NewAutoSwitcher(rig.m)
	auto.now = rig.m.now
	var wait sync.WaitGroup
	wait.Add(2)
	go func() { defer wait.Done(); _, _ = auto.HandleQuotaExhaustion(context.Background(), "zcode", "") }()
	go func() { defer wait.Done(); _, _ = rig.use(ResetCardFiveHour, "request-0001") }()
	wait.Wait()
	if rig.spent.Load() != 1 {
		t.Fatalf("spent=%d keys=%v", rig.spent.Load(), rig.keys)
	}

	lagging := newZcodeUseRig(t, 1, 99, -1)
	lagging.answer = func(n int, w http.ResponseWriter, spend func()) bool {
		jsonReply(w, http.StatusOK, `{"code":0,"data":{"used":true}}`)
		return true // the card is gone but the numbers stay
	}
	if err := lagging.m.SetAutoSwitch("zcode", false); err != nil {
		t.Fatal(err)
	}
	auto = NewAutoSwitcher(lagging.m)
	auto.now = lagging.m.now
	for range 3 {
		if _, err := auto.HandleQuotaExhaustion(context.Background(), "zcode", ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(lagging.keys) != 1 {
		t.Fatalf("automatic use must wait for the official numbers: %v", lagging.keys)
	}
}

// 两个开关各管各的：关掉自动切换仍自动用卡，关掉自动用卡就直接切换。
func TestAutoResetCardAndAutoSwitchAreIndependent(t *testing.T) {
	cases := []struct {
		name                 string
		switching, useCards  bool
		cards                int
		session              string
		wantUses             int
		wantSwitch, killAuto bool
	}{
		{name: "cards only, poller", useCards: true, cards: 1, wantUses: 1},
		{name: "cards only, failed turn", useCards: true, cards: 1, session: "sess-1", wantUses: 1},
		{name: "cards only, none held", useCards: true},
		{name: "cards only, none held, failed turn", useCards: true, session: "sess-1"},
		{name: "switching only", switching: true, cards: 1, wantSwitch: true},
		{name: "both off", cards: 1},
		{name: "global kill switch", switching: true, useCards: true, cards: 1, killAuto: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := zcodeResetFixture(t)
			uses := stubZcodeResetAPIAt(t, tc.cards, 99)
			if tc.killAuto {
				t.Setenv("GATEWAY_POOL_AUTOSWITCH", "0")
			}
			if err := m.SetAutoSwitch("zcode", tc.switching); err != nil {
				t.Fatal(err)
			}
			if err := m.SetAutoResetCard("zcode", tc.useCards); err != nil {
				t.Fatal(err)
			}
			auto := NewAutoSwitcher(m)
			auto.now = m.now
			auto.Sessions = func(string) SessionManager { return &fakeSM{} }
			poller := NewPoller(m)
			var switched bool
			poller.OnExhausted = func(kind string) { switched, _ = auto.HandleQuotaExhaustion(context.Background(), kind, "") }
			if tc.session != "" {
				switched, _ = auto.HandleQuotaExhaustion(context.Background(), "zcode", tc.session)
			} else {
				poller.tick(context.Background())
			}
			if int(uses.Load()) != tc.wantUses || switched != tc.wantSwitch {
				t.Fatalf("uses=%d switched=%v", uses.Load(), switched)
			}
		})
	}
}

// sweeper wires a poller to an auto-switcher the way the gateway does and
// collects the notifications.
func (r *zcodeUseRig) sweeper() (*Poller, *AutoSwitcher, *[]string) {
	auto := NewAutoSwitcher(r.m)
	auto.now = r.m.now
	notes := &[]string{}
	auto.Notify = func(title, body string) { *notes = append(*notes, title+"："+body) }
	poller := NewPoller(r.m)
	poller.OnBackupExhausted = func(kind, id string) { auto.HandleBackupExhaustion(context.Background(), kind, id) }
	return poller, auto, notes
}

// 备用账号（zrb）在后台刷新后自动用卡：只恢复额度，不换账号；快要自然重置、
// 换来的额度用不上或拿不准时都留着卡。
func TestPollerSpendsCardOnExhaustedBackup(t *testing.T) {
	in := func(d time.Duration) int64 { return pollerStart.Add(d).UnixMilli() }
	cases := []struct {
		name                string
		cards, used, weekly int
		setup               func(t *testing.T, rig *zcodeUseRig)
		want                int32
	}{
		{name: "exhausted with a card", cards: 1, used: 99, weekly: 60, want: 1},
		{name: "plan without a weekly window", cards: 1, used: 100, weekly: -1, want: 1},
		{name: "account switching is off", cards: 1, used: 99, weekly: -1, want: 1,
			setup: func(t *testing.T, rig *zcodeUseRig) {
				if err := rig.m.SetAutoSwitch("zcode", false); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a card granted on the same refresh", used: 99, weekly: -1, want: 1,
			setup: func(_ *testing.T, rig *zcodeUseRig) { rig.grant.Store(true) }},
		{name: "resets in exactly 30 minutes", cards: 1, used: 99, weekly: -1, want: 1,
			setup: func(_ *testing.T, rig *zcodeUseRig) { rig.resetAt.Store(in(30 * time.Minute)) }},
		{name: "resets in under 30 minutes", cards: 1, used: 99, weekly: -1,
			setup: func(_ *testing.T, rig *zcodeUseRig) { rig.resetAt.Store(in(30*time.Minute - time.Second)) }},
		{name: "reset time already past", cards: 1, used: 99, weekly: -1,
			setup: func(_ *testing.T, rig *zcodeUseRig) { rig.resetAt.Store(in(-time.Minute)) }},
		{name: "reset time unknown", cards: 1, used: 99, weekly: -1,
			setup: func(_ *testing.T, rig *zcodeUseRig) { rig.resetAt.Store(0) }},
		{name: "below the reset-card line", cards: 1, used: 90, weekly: -1},
		{name: "weekly window used up", cards: 1, used: 99, weekly: 100},
		{name: "no card held", used: 99, weekly: -1},
		{name: "automatic use is off", cards: 1, used: 99, weekly: -1,
			setup: func(t *testing.T, rig *zcodeUseRig) {
				if err := rig.m.SetAutoResetCard("zcode", false); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "global kill switch", cards: 1, used: 99, weekly: -1,
			setup: func(t *testing.T, _ *zcodeUseRig) { t.Setenv("GATEWAY_POOL_AUTOSWITCH", "0") }},
		{name: "the refresh failed", cards: 1, used: 99, weekly: -1,
			setup: func(t *testing.T, rig *zcodeUseRig) {
				// An exhausted snapshot from an earlier refresh must not be acted on.
				if _, err := rig.m.RefreshQuota(context.Background(), "zcode", "zrb"); err != nil {
					t.Fatal(err)
				}
				rig.down.Store(true)
				freezeClock(rig.m)(2 * time.Hour)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newZcodeUseRig(t, tc.cards, tc.used, tc.weekly)
			if tc.setup != nil {
				tc.setup(t, rig)
			}
			poller, _, notes := rig.sweeper()
			poller.sweepStep(context.Background())
			if rig.spent.Load() != tc.want || len(rig.keys) != int(tc.want) {
				t.Fatalf("spent=%d keys=%v, want %d", rig.spent.Load(), rig.keys, tc.want)
			}
			if len(poller.tracks) != 1 || rig.m.activeID("zcode") != "zra" || len(rig.m.History("zcode", 10)) != 0 {
				t.Fatalf("only the backup may be refreshed, and nothing switched: active=%q", rig.m.activeID("zcode"))
			}
			if len(*notes) != int(tc.want) {
				t.Fatalf("notifications: %v", *notes)
			}
			if tc.want == 0 {
				return
			}
			acc, _ := rig.m.loadAccount("zcode", "zrb")
			if zcodeTokenWindow(acc.Quota.Limits).Used != 0 || !strings.Contains((*notes)[0], "备用账号") || !strings.Contains((*notes)[0], acc.DisplayName()) {
				t.Fatalf("quota=%+v notes=%v", acc.Quota.Limits, *notes)
			}
		})
	}
}

// 当前账号由快轮询按 5 分钟宽限处理，不套用备用账号的 30 分钟；备用入口也不替它用卡。
func TestBackupResetGraceDoesNotApplyToActiveAccount(t *testing.T) {
	rig := newZcodeUseRig(t, 1, 99, -1)
	rig.resetAt.Store(pollerStart.Add(20 * time.Minute).UnixMilli())
	_, auto, _ := rig.sweeper()
	if _, err := rig.m.RefreshQuota(context.Background(), "zcode", "zra"); err != nil {
		t.Fatal(err)
	}
	if auto.HandleBackupExhaustion(context.Background(), "zcode", "zra") || len(rig.keys) != 0 {
		t.Fatalf("the backup path must leave the active account alone: %v", rig.keys)
	}
	if _, err := auto.HandleQuotaExhaustion(context.Background(), "zcode", ""); err != nil || rig.spent.Load() != 1 {
		t.Fatalf("spent=%d err=%v", rig.spent.Load(), err)
	}
}

// 手动用卡后官方数字还没更新：紧接着的后台刷新不再追加一张。
func TestBackupCardWaitsAfterManualUse(t *testing.T) {
	rig := newZcodeUseRig(t, 1, 99, -1)
	rig.answer = func(_ int, w http.ResponseWriter, _ func()) bool {
		jsonReply(w, http.StatusOK, `{"code":0,"data":{"used":true}}`)
		return true // the card is gone but the numbers stay
	}
	if _, err := rig.m.UseResetCard(context.Background(), "zcode", "zrb", ResetCardFiveHour, "request-0001"); err != nil {
		t.Fatal(err)
	}
	poller, auto, _ := rig.sweeper()
	poller.AllInterval = time.Minute
	later := rig.m.now().Add(2 * time.Minute)
	rig.m.now = func() time.Time { return later }
	auto.now = rig.m.now
	poller.sweepStep(context.Background())
	if len(poller.tracks) != 1 || poller.lastSweptAt("zcode") != later || len(rig.keys) != 1 {
		t.Fatalf("swept=%v keys=%v", poller.lastSweptAt("zcode"), rig.keys)
	}
}

func TestZcodeResetStatusSkipsExpiredCards(t *testing.T) {
	rig := newZcodeUseRig(t, 1, 80, 60)
	acc, err := rig.m.RefreshQuota(context.Background(), "zcode", "zra")
	if err != nil {
		t.Fatal(err)
	}
	want := ZcodeResetStatus{FiveHourCards: 1, WeekCards: 1, FiveHourExpireAt: 4099680000000, WeekExpireAt: 4099680000000}
	if *acc.Quota.ResetCredits != want {
		t.Fatalf("cards: %+v", acc.Quota.ResetCredits)
	}
}
