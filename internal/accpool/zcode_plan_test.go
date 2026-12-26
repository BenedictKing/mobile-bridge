package accpool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func TestZcodePlanVersion(t *testing.T) {
	five, week := `{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":1}`, `{"type":"TOKENS_LIMIT","unit":6,"number":1,"percentage":1}`
	credits := strings.ReplaceAll(five+","+week, "TOKENS", "CREDIT")
	for limits, want := range map[string]string{
		five:                                     "V1",
		five + "," + week:                        "V2",
		credits:                                  "V3",
		`{"type":"TOKENS_LIMIT","percentage":1}`: "",
		`{"type":"TIME_LIMIT","unit":5,"number":1,"percentage":1}`: "",
	} {
		quota := normalizeZcodeMonitor(parseJSONObject(`{"data":{"limits":[` + limits + `]}}`))
		if got := zcodePlanVersion(quota); got != want {
			t.Errorf("%s: %q, want %q", limits, got, want)
		}
	}
}

func TestFetchZcodeSubscription(t *testing.T) {
	const current = `"productName":"GLM Coding Pro","status":"VALID","inCurrentPeriod":true,"billingCycle":"MONTHLY"`
	cases := []struct {
		name, body string
		want       ZcodePlan
		fails      bool
	}{
		{"renews", `{"code":200,"data":[{` + current + `,"autoRenew":1,"nextRenewTime":"2027-01-24 09:17:02"}]}`, ZcodePlan{BillingCycle: "monthly", RenewDate: "2027-01-24"}, false},
		{"ends", `{"code":200,"data":[{` + current + `,"autoRenew":false,"nextRenewTime":"2027-01-24"}]}`, ZcodePlan{BillingCycle: "monthly", ExpireDate: "2027-01-24"}, false},
		{"explicit zone", `{"data":[{` + current + `,"autoRenew":true,"nextRenewTime":"2027-01-23T17:00:00Z"}]}`, ZcodePlan{BillingCycle: "monthly", RenewDate: "2027-01-24"}, false},
		{"only a period", `{"data":[{` + current + `,"valid":"2026-12-24 10:00:00-2027-01-24 10:00:00"}]}`, ZcodePlan{BillingCycle: "monthly", ExpireDate: "2027-01-24"}, false},
		{"skips other rows", `{"data":[{"productName":"Coding Lite","status":"EXPIRED","inCurrentPeriod":true},{"productName":"Coding Max","status":"VALID","inCurrentPeriod":false},{"productName":"资源包","status":"VALID","inCurrentPeriod":true},{` + current + `}]}`, ZcodePlan{BillingCycle: "monthly"}, false},
		{"none", `{"code":200,"data":[]}`, ZcodePlan{}, false},
		{"business error", `{"code":500,"msg":"x","data":[]}`, ZcodePlan{}, true},
		{"unsuccessful", `{"success":false,"data":[]}`, ZcodePlan{}, true},
		{"no data", `{"code":200}`, ZcodePlan{}, true},
		{"not json", `<html>`, ZcodePlan{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/biz/subscription/list" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "the-token" {
					t.Errorf("request: %s auth=%q", r.URL, r.Header.Get("Authorization"))
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			plan, err := fetchZcodeSubscription(context.Background(), server.URL+"/api/monitor/usage/quota/limit?x=1", "the-token")
			if (err != nil) != tc.fails {
				t.Fatalf("err=%v", err)
			}
			if err == nil && *plan != tc.want {
				t.Fatalf("plan: %+v, want %+v", *plan, tc.want)
			}
		})
	}
}

// 订阅按小时读取；失败沿用上次结果、不影响额度；换套餐立即重读。
func TestZcodeRefreshKeepsPlan(t *testing.T) {
	rig := newZcodeUseRig(t, 0, 20, 30)
	var asks atomic.Int32
	var broken atomic.Bool
	inner := zcodeResetHook
	zcodeResetHook = func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool {
		if path != zcodeSubscriptionPath {
			return inner(path, w, r, held)
		}
		asks.Add(1)
		if broken.Load() {
			jsonReply(w, http.StatusInternalServerError, `{}`)
		} else {
			jsonReply(w, http.StatusOK, `{"code":200,"data":[{"productId":"coding-pro","status":"VALID","inCurrentPeriod":true,"autoRenew":true,"nextRenewTime":"2027-01-24 09:17:02"}]}`)
		}
		return true
	}
	now := rig.m.now()
	rig.m.now = func() time.Time { return now }
	refresh := func(wantAsks int32) *Account {
		t.Helper()
		acc, err := rig.m.RefreshQuota(context.Background(), "zcode", "zra")
		if err != nil || acc.Plan == nil {
			t.Fatalf("plan=%+v err=%v", acc.Plan, err)
		}
		if acc.Plan.Version != "V2" || acc.Plan.RenewDate != "2027-01-24" || asks.Load() != wantAsks {
			t.Fatalf("plan=%+v asks=%d want %d", acc.Plan, asks.Load(), wantAsks)
		}
		return acc
	}
	refresh(1)
	refresh(1)
	now = now.Add(time.Hour)
	broken.Store(true)
	refresh(2)
	refresh(2)
	now = now.Add(10 * time.Minute)
	broken.Store(false)
	acc := refresh(3)
	acc.LevelName = "Lite"
	if err := rig.m.saveAccount("zcode", acc); err != nil {
		t.Fatal(err)
	}
	refresh(4)
}

// 订阅优先：账号同时持有 Start Plan 时，套餐行与额度窗口是订阅的 Coding Plan，
// Start Plan 余额只作独立读数随行，不参与切换判断。
func TestZcodeRefreshKeepsSubscriptionOverStartPlan(t *testing.T) {
	rig := newZcodeUseRig(t, 0, 20, 30)
	inner := zcodeResetHook
	var startPlan atomic.Bool
	zcodeResetHook = func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool {
		switch {
		case strings.Contains(path, "/zcode-plan/billing/") && startPlan.Load():
			jsonReply(w, http.StatusOK, `{"code":0,"data":{"plans":[{"plan_id":"zcode-v3-start-plan","status":"active"}],"balances":[{"plan_id":"zcode-v3-start-plan","show_name":"GLM-5.4","total_units":100,"used_units":99,"expires_at":1798122000}]}}`)
		case path == zcodeSubscriptionPath:
			jsonReply(w, http.StatusOK, `{"code":200,"data":[{"productId":"coding-pro","status":"VALID","inCurrentPeriod":true,"autoRenew":true,"nextRenewTime":"2027-01-24 09:17:02"}]}`)
		default:
			return inner(path, w, r, held)
		}
		return true
	}
	refresh := func() *Account {
		t.Helper()
		acc, err := rig.m.RefreshQuota(context.Background(), "zcode", "zra")
		if err != nil || acc.Plan == nil {
			t.Fatalf("plan=%+v err=%v", acc.Plan, err)
		}
		return acc
	}
	acc := refresh()
	if acc.LevelName != "Pro" || acc.Plan.Version != "V2" || acc.Quota.StartPlan != nil {
		t.Fatalf("coding plan alone: level=%q plan=%+v start=%+v", acc.LevelName, acc.Plan, acc.Quota.StartPlan)
	}
	startPlan.Store(true)
	acc = refresh()
	start := acc.Quota.StartPlan
	if acc.LevelName != "Pro" || acc.Plan.Version != "V2" || acc.Plan.RenewDate != "2027-01-24" || acc.Quota.Weekly == nil {
		t.Fatalf("the subscription owns the card: level=%q plan=%+v", acc.LevelName, acc.Plan)
	}
	if start == nil || start.LevelName != zcodeStartPlanLevel || len(start.Limits) != 1 || start.Limits[0].Used != 99 {
		t.Fatalf("start plan reading: %+v", start)
	}
	if got := ExhaustedWindows(acc.Quota, 0.95, defaultLongTermThreshold); len(got) != 0 {
		t.Fatalf("a spent Start Plan bucket must not exhaust the account: %+v", got)
	}
	// The reading survives the snapshot round trip and reaches the panel.
	persisted, err := rig.m.loadAccount("zcode", "zra")
	if err != nil || persisted.Quota == nil || persisted.Quota.StartPlan == nil || len(persisted.Quota.StartPlan.Limits) != 1 {
		t.Fatalf("start plan not persisted: %+v err=%v", persisted.Quota, err)
	}
	view, _ := quotaView(acc.Quota).MustGet("startPlan").(*jsoncompat.Object)
	if view == nil {
		t.Fatal("the panel view carries no start plan")
	}
	limits, _ := view.MustGet("limits").(*jsoncompat.Array)
	if view.MustGet("levelName") != zcodeStartPlanLevel || limits == nil || len(limits.Items) != 1 {
		t.Fatalf("start plan view: %s", jsoncompat.EncodeCompact(view))
	}
}

// 「Start Plan」只来自计费接口的答复：答复不再点名（体验结束），或换成 Coding Plan
// 答复却没给等级时，都不沿用上次的 Start Plan。
func TestZcodeRefreshDropsStartPlanLevel(t *testing.T) {
	rig := newZcodeUseRig(t, 0, 20, 30)
	inner := zcodeResetHook
	var held, levelFree atomic.Bool
	held.Store(true)
	zcodeResetHook = func(path string, w http.ResponseWriter, r *http.Request, cards *atomic.Int32) bool {
		switch {
		case strings.Contains(path, "/zcode-plan/billing/"):
			if held.Load() {
				jsonReply(w, http.StatusOK, `{"code":0,"data":{"plans":[{"plan_id":"zcode-v3-start-plan","status":"active"}],"balances":[{"show_name":"GLM-5.4","total_units":100,"used_units":6}]}}`)
			} else {
				jsonReply(w, http.StatusOK, `{"code":0,"data":{}}`)
			}
			return true
		case levelFree.Load() && strings.Contains(path, "/monitor/"):
			jsonReply(w, http.StatusOK, `{"code":200,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":10}]}}`)
			return true
		}
		return inner(path, w, r, cards)
	}
	refresh := func() *Account {
		t.Helper()
		acc, err := rig.m.RefreshQuota(context.Background(), "zcode", "zra")
		if err != nil || acc.Quota == nil {
			t.Fatalf("quota=%+v err=%v", acc.Quota, err)
		}
		return acc
	}
	storeLevel := func(level string) {
		t.Helper()
		acc := refresh()
		acc.LevelName = level
		if err := rig.m.saveAccount("zcode", acc); err != nil {
			t.Fatal(err)
		}
	}
	rig.down.Store(true)
	if acc := refresh(); acc.LevelName != zcodeStartPlanLevel || len(acc.Quota.Limits) != 1 {
		t.Fatalf("a lone Start Plan is the plan: level=%q quota=%+v", acc.LevelName, acc.Quota)
	}
	// The Coding Plan answers without a level: no Start Plan to fall back on.
	rig.down.Store(false)
	levelFree.Store(true)
	if acc := refresh(); acc.LevelName != "" || acc.Plan == nil || len(acc.Quota.Limits) != 1 {
		t.Fatalf("a Coding Plan without a level keeps no Start Plan: level=%q plan=%+v", acc.LevelName, acc.Plan)
	}
	// The trial ends: the level goes with the answer that named it.
	levelFree.Store(false)
	storeLevel(zcodeStartPlanLevel)
	rig.down.Store(true)
	held.Store(false)
	if acc := refresh(); acc.LevelName != "" || len(acc.Quota.Limits) != 0 {
		t.Fatalf("an ended Start Plan leaves no level behind: level=%q quota=%+v", acc.LevelName, acc.Quota)
	}
}
