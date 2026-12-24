package accpool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
