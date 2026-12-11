package accpool

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// setZcodeResetHook scripts the reset stubs' replies for one test.
func setZcodeResetHook(t *testing.T, hook func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool) {
	t.Helper()
	previous := zcodeResetHook
	zcodeResetHook = hook
	t.Cleanup(func() { zcodeResetHook = previous })
}

func TestZcodeOffPeak(t *testing.T) {
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		// 14:00–18:00 in China is 06:00–10:00 UTC.
		{"Monday 13:59 in China is still off-peak", time.Date(2026, 12, 14, 5, 59, 0, 0, time.UTC), true},
		{"Monday 14:00 in China is peak", time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC), false},
		{"Monday 17:59 in China is peak", time.Date(2026, 12, 14, 9, 59, 0, 0, time.UTC), false},
		{"Monday 18:00 in China is off-peak again", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC), true},
		{"Friday 16:00 in China is peak", time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC), false},
		{"Saturday afternoon is off-peak", time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC), true},
		{"Sunday is off-peak", time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC), true},
		// Sunday 16:30 UTC is already Monday 00:30 in China.
		{"Monday small hours in China are off-peak", time.Date(2026, 12, 13, 16, 30, 0, 0, time.UTC), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := zcodeOffPeak(tc.at); got != tc.want {
				t.Fatalf("zcodeOffPeak(%v) = %v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

// zcodeAsk is one /opportunity request as the stub received it.
type zcodeAsk struct {
	key           string
	authorization string
	plan          string
	targetType    string
}

type zcodeAskLog struct {
	mu    sync.Mutex
	calls []zcodeAsk
}

func (l *zcodeAskLog) record(r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	key, _ := body["idempotency_key"].(string)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, zcodeAsk{
		key:           key,
		authorization: r.Header.Get("authorization"),
		plan:          r.Header.Get("X-Bigmodel-Authorization"),
		targetType:    r.Header.Get("Bigmodel-Target-Type"),
	})
}

func (l *zcodeAskLog) all() []zcodeAsk {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]zcodeAsk(nil), l.calls...)
}

// zcodeOpportunityRig drives the poller against the reset fixture: zra is in
// the slot, zrb is a backup, and the clock is frozen on a Wednesday 06:13 in
// China (off-peak all day). used is the Token usage percentage served for zra,
// so a test can drain the window between ticks. serve scripts other endpoints
// and reply answers /opportunity; both are optional.
type zcodeOpportunityRig struct {
	m      *Manager
	poller *Poller
	asks   *zcodeAskLog
	used   int
	serve  func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool
	reply  func(w http.ResponseWriter, held *atomic.Int32)
	at     func(by time.Duration)
}

func newZcodeOpportunityRig(t *testing.T, cards, usedPercentage int) *zcodeOpportunityRig {
	t.Helper()
	m, _ := zcodeResetFixture(t)
	stubZcodeResetAPIAt(t, cards, usedPercentage)
	rig := &zcodeOpportunityRig{m: m, poller: NewPoller(m), asks: &zcodeAskLog{}, used: usedPercentage}
	now := pollerStart
	m.now = func() time.Time { return now }
	rig.at = func(by time.Duration) { now = pollerStart.Add(by) }
	setZcodeResetHook(t, func(path string, w http.ResponseWriter, r *http.Request, held *atomic.Int32) bool {
		// An empty balance keeps the quota query on the monitor path without
		// the 1.5s all-401 retry, so the rig's many ticks stay fast.
		if strings.Contains(path, "/zcode-plan/billing/") {
			jsonReply(w, http.StatusOK, `{"code":0,"data":{}}`)
			return true
		}
		if strings.Contains(path, "/monitor/") && strings.Contains(r.Header.Get("authorization"), "zra") {
			jsonReply(w, http.StatusOK, `{"code":200,"data":{"level":"lite","limits":[{"type":"TOKENS_LIMIT","percentage":`+
				strconv.Itoa(rig.used)+`,"nextResetTime":4099680000000}]}}`)
			return true
		}
		if rig.serve != nil && rig.serve(path, w, r, held) {
			return true
		}
		if !strings.HasSuffix(path, "/coding-plan/reset/opportunity") {
			return false
		}
		rig.asks.record(r)
		if rig.reply != nil {
			rig.reply(w, held)
			return true
		}
		_, _ = w.Write([]byte(`{"code":3301,"data":{"granted":false,"next_try_at":4099680000000}}`))
		return true
	})
	return rig
}

// jsonReply writes a reset-endpoint reply with an explicit HTTP status.
func jsonReply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// dropConnection closes the connection without answering, the way a network
// failure looks to the client.
func dropConnection(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	_ = conn.Close()
}

// 无卡、已用过申领阈值、闲时：申领一次；发放后新卡进入快照。
func TestPollerZcodeOpportunityAsksForCardlessAccountOffPeak(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	rig.reply = func(w http.ResponseWriter, held *atomic.Int32) {
		held.Store(1)
		jsonReply(w, http.StatusOK, `{"code":0,"data":{"granted":true}}`)
	}
	ctx := context.Background()
	rig.poller.tick(ctx)

	calls := rig.asks.all()
	if len(calls) != 1 {
		t.Fatalf("opportunity asks: %d, want 1", len(calls))
	}
	ask := calls[0]
	if ask.authorization != "Bearer jwt-zra-1234567890123456789" ||
		ask.plan != "plan-zra-1234567890123456" || ask.targetType != "PERSONAL" {
		t.Fatalf("ask headers: %+v", ask)
	}
	if len(ask.key) < 8 || len(ask.key) > 64 {
		t.Fatalf("idempotency key: %q", ask.key)
	}
	acc, err := rig.m.loadAccount("zcode", "zra")
	if err != nil {
		t.Fatal(err)
	}
	if acc.Quota.ResetCredits == nil || acc.Quota.ResetCredits.FiveHourCards != 1 {
		t.Fatalf("the granted card must reach the snapshot: %+v", acc.Quota.ResetCredits)
	}
	// A card is held now: nothing left to ask for.
	rig.poller.tick(ctx)
	if calls := rig.asks.all(); len(calls) != 1 {
		t.Fatalf("a cardless ask must not repeat while a card is held: %+v", calls)
	}
}

func TestPollerZcodeOpportunityHoldsOff(t *testing.T) {
	peak := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC) // Monday 15:00 in China
	cases := []struct {
		name    string
		cards   int
		used    int
		at      time.Duration
		prepare func(t *testing.T, rig *zcodeOpportunityRig)
	}{
		{name: "a card is already held", cards: 1, used: 99},
		{name: "usage is below the request threshold", cards: 0, used: 49},
		{name: "the card count could not be read", cards: 0, used: 55, prepare: func(t *testing.T, rig *zcodeOpportunityRig) {
			rig.serve = func(path string, w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) bool {
				if !strings.HasSuffix(path, "/coding-plan/reset/status") {
					return false
				}
				jsonReply(w, http.StatusInternalServerError, `{"code":2007,"msg":"unavailable"}`)
				return true
			}
		}},
		{name: "the account is disabled", cards: 0, used: 55, prepare: func(t *testing.T, rig *zcodeOpportunityRig) {
			acc, err := rig.m.loadAccount("zcode", "zra")
			if err != nil {
				t.Fatal(err)
			}
			acc.Status = StatusDisabled
			if err := rig.m.saveAccount("zcode", acc); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "weekday peak hours in China", cards: 0, used: 55, at: peak.Sub(pollerStart)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newZcodeOpportunityRig(t, tc.cards, tc.used)
			if tc.prepare != nil {
				tc.prepare(t, rig)
			}
			rig.at(tc.at)
			rig.poller.tick(context.Background())
			rig.at(tc.at + zcodeOpportunityCooldown)
			rig.poller.tick(context.Background())
			if calls := rig.asks.all(); len(calls) != 0 {
				t.Fatalf("no ask expected, got %+v", calls)
			}
		})
	}
}

// 官方判定之后何时再问：逐行对应特性文档的申领结果表。
func TestPollerZcodeOpportunityCooldowns(t *testing.T) {
	millis := func(by time.Duration) string {
		return strconv.FormatInt(pollerStart.Add(by).UnixMilli(), 10)
	}
	minute := time.Minute
	type probe struct {
		after time.Duration
		asks  int
	}
	cases := []struct {
		name     string
		status   int
		body     func() string
		drop     bool
		reuseKey bool
		probes   []probe
	}{
		{
			name:   "denied with a far next_try_at",
			status: http.StatusOK,
			body:   func() string { return `{"code":3301,"data":{"granted":false,"next_try_at":` + millis(30*minute) + `}}` },
			probes: []probe{{10 * minute, 1}, {29 * minute, 1}, {30 * minute, 2}},
		},
		{
			name:   "denied with a near next_try_at is held to the five-minute minimum",
			status: http.StatusOK,
			body:   func() string { return `{"code":3301,"data":{"granted":false,"next_try_at":` + millis(minute) + `}}` },
			probes: []probe{{2 * minute, 1}, {4 * minute, 1}, {5 * minute, 2}},
		},
		{
			name:   "denied without next_try_at",
			status: http.StatusOK,
			body:   func() string { return `{"code":3301,"data":{"granted":false}}` },
			probes: []probe{{9 * minute, 1}, {10 * minute, 2}},
		},
		{
			name:   "3301 still counts as denied on an error status",
			status: http.StatusTooManyRequests,
			body:   func() string { return `{"code":3301,"data":{"granted":false,"next_try_at":` + millis(20*minute) + `}}` },
			probes: []probe{{10 * minute, 1}, {20 * minute, 2}},
		},
		{
			name:   "a bare 429 without an envelope",
			status: http.StatusTooManyRequests,
			body:   func() string { return `Too Many Requests` },
			probes: []probe{{9 * minute, 1}, {10 * minute, 2}},
		},
		{
			name:     "a failed server dependency retries soon with the same key",
			status:   http.StatusOK,
			body:     func() string { return `{"code":2007,"msg":"upstream unavailable"}` },
			reuseKey: true,
			probes:   []probe{{4 * minute, 1}, {5 * minute, 2}},
		},
		{
			name:     "a network failure retries soon with the same key",
			drop:     true,
			reuseKey: true,
			probes:   []probe{{4 * minute, 1}, {5 * minute, 2}},
		},
		{
			name:   "granted",
			status: http.StatusOK,
			body:   func() string { return `{"code":0,"data":{"granted":true}}` },
			probes: []probe{{9 * minute, 1}, {10 * minute, 2}},
		},
		{
			name:   "any other business code",
			status: http.StatusForbidden,
			body:   func() string { return `{"code":3101,"msg":"coding plan is required"}` },
			probes: []probe{{9 * minute, 1}, {10 * minute, 2}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newZcodeOpportunityRig(t, 0, 55)
			rig.reply = func(w http.ResponseWriter, _ *atomic.Int32) {
				if tc.drop {
					dropConnection(w)
					return
				}
				jsonReply(w, tc.status, tc.body())
			}
			rig.poller.tick(context.Background())
			for _, p := range tc.probes {
				// Five more points used each time, so that the account's own
				// pace never holds the next ask back and only the server's
				// cooldown decides.
				rig.used += 5
				rig.at(p.after)
				rig.poller.tick(context.Background())
				if calls := rig.asks.all(); len(calls) != p.asks {
					t.Fatalf("%v after the first ask: %d asks, want %d (%+v)", p.after, len(calls), p.asks, calls)
				}
			}
			calls := rig.asks.all()
			if reused := calls[0].key == calls[1].key; reused != tc.reuseKey {
				t.Fatalf("idempotency key reused = %v, want %v (%q then %q)", reused, tc.reuseKey, calls[0].key, calls[1].key)
			}
		})
	}
}

// 高峰时段不发请求：18:00 后的第一次刷新才申领。
func TestPollerZcodeOpportunityWaitsOutPeakHours(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	at := func(clock time.Time) time.Duration { return clock.Sub(pollerStart) }
	for _, clock := range []time.Time{
		time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC),  // 15:00
		time.Date(2026, 12, 14, 9, 52, 0, 0, time.UTC), // 17:52
		time.Date(2026, 12, 14, 9, 59, 0, 0, time.UTC), // 17:59
	} {
		rig.at(at(clock))
		rig.poller.tick(context.Background())
	}
	if calls := rig.asks.all(); len(calls) != 0 {
		t.Fatalf("peak hours must not ask, got %+v", calls)
	}
	rig.at(at(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))) // 18:00
	rig.poller.tick(context.Background())
	if calls := rig.asks.all(); len(calls) != 1 {
		t.Fatalf("the first refresh after the peak must ask, got %d", len(calls))
	}
}

func TestPollerZcodeOpportunityThresholdIsConfigurable(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 60)
	set := func(ratio float64) {
		thresholds := rig.m.Thresholds("zcode")
		thresholds.Opportunity = ratio
		if err := rig.m.SetThresholds("zcode", thresholds); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	set(0.7)
	rig.poller.tick(ctx)
	if calls := rig.asks.all(); len(calls) != 0 {
		t.Fatalf("60%% used is below a 70%% threshold, got %+v", calls)
	}
	set(0.55)
	rig.poller.tick(ctx)
	if calls := rig.asks.all(); len(calls) != 1 {
		t.Fatalf("60%% used is past a 55%% threshold, got %d asks", len(calls))
	}
}

// denySoon answers every ask with a denial whose retry boundary lies in the
// past, so the server's cooldown is exactly the five-minute minimum and the
// account's own pace is what decides.
func denySoon(w http.ResponseWriter, _ *atomic.Int32) {
	jsonReply(w, http.StatusOK, `{"code":3301,"data":{"granted":false,"next_try_at":1}}`)
}

// zcodeStep is one tick of the rig: move the clock to at, serve used as the
// Token usage (negative leaves it), and expect asks in total afterwards.
type zcodeStep struct {
	at   time.Duration
	used int
	asks int
}

func (r *zcodeOpportunityRig) probe(t *testing.T, steps ...zcodeStep) {
	t.Helper()
	for _, step := range steps {
		if step.used >= 0 {
			r.used = step.used
		}
		r.at(step.at)
		r.poller.tick(context.Background())
		if calls := r.asks.all(); len(calls) != step.asks {
			t.Fatalf("at %v (%d%% used): %d asks, want %d", step.at, r.used, len(calls), step.asks)
		}
	}
}

// captureHeld makes the stub's card count reachable through *cards, so a test
// can take cards away or hand them out as another client would. The pointer
// is set on the stub's first request.
func (r *zcodeOpportunityRig) captureHeld(cards **atomic.Int32) {
	r.serve = func(_ string, _ http.ResponseWriter, _ *http.Request, held *atomic.Int32) bool {
		*cards = held
		return false
	}
}

// 节奏跟着用量：距上次申领再降 5 个百分点且间隔不少于 5 分钟才再问。
func TestPollerZcodeOpportunityPacesByUsageStep(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	rig.reply = denySoon
	rig.probe(t,
		zcodeStep{0, 55, 1},
		zcodeStep{5 * time.Minute, 58, 1},  // three points since the last ask
		zcodeStep{10 * time.Minute, 59, 1}, // four
		zcodeStep{12 * time.Minute, 60, 2}, // five points, five minutes on
		zcodeStep{14 * time.Minute, 66, 2}, // five points, but two minutes on
		zcodeStep{17 * time.Minute, 66, 3},
	)
}

// 用量静止的账号每小时至多问一次。
func TestPollerZcodeOpportunityIdlesWhenUsageStandsStill(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	rig.reply = denySoon
	rig.probe(t,
		zcodeStep{0, -1, 1},
		zcodeStep{30 * time.Minute, -1, 1},
		zcodeStep{59 * time.Minute, -1, 1},
		zcodeStep{60 * time.Minute, -1, 2},
		zcodeStep{90 * time.Minute, -1, 2},
		zcodeStep{120 * time.Minute, -1, 3},
	)
}

// 当天看到 2 张新卡后视为达到上限：不再按用量台阶加密，只保留每小时一次。
func TestPollerZcodeOpportunitySlowsDownAtDailyCap(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	var held *atomic.Int32
	rig.captureHeld(&held)
	rig.reply = func(w http.ResponseWriter, cards *atomic.Int32) {
		cards.Store(1)
		jsonReply(w, http.StatusOK, `{"code":0,"data":{"granted":true}}`)
	}
	rig.probe(t, zcodeStep{0, 55, 1}) // granted
	held.Store(0)                     // the card was used
	rig.probe(t, zcodeStep{10 * time.Minute, 62, 2})
	held.Store(0)
	rig.probe(t,
		zcodeStep{20 * time.Minute, 68, 2}, // five more points, but the day looks capped
		zcodeStep{25 * time.Minute, 75, 2},
		zcodeStep{69 * time.Minute, -1, 2},
		zcodeStep{70 * time.Minute, -1, 3}, // an hour after the last ask
	)
}

// 其他客户端触发的发放也算进当日张数：两次刷新之间持有张数上升即为一张。
func TestPollerZcodeOpportunityCountsGrantsFromOtherClients(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	var held *atomic.Int32
	rig.captureHeld(&held)
	rig.reply = denySoon
	rig.probe(t, zcodeStep{0, 55, 1})
	held.Store(1) // the desktop client got this account a card
	rig.probe(t, zcodeStep{10 * time.Minute, 60, 1})
	held.Store(0)
	rig.probe(t, zcodeStep{11 * time.Minute, 65, 2}) // one grant seen: the usage step still applies
	held.Store(1)
	rig.probe(t, zcodeStep{12 * time.Minute, -1, 2})
	held.Store(0)
	rig.probe(t,
		zcodeStep{30 * time.Minute, 70, 2}, // two grants seen: hourly only
		zcodeStep{70 * time.Minute, -1, 2},
		zcodeStep{71 * time.Minute, -1, 3},
	)
}

// 没得到答复的申领不计入节奏：重试不被用量台阶拦下，并复用原标识。
func TestPollerZcodeOpportunityRetryIsNotPaced(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 95) // too dry for another five-point step
	asked := 0
	rig.reply = func(w http.ResponseWriter, _ *atomic.Int32) {
		asked++
		if asked == 2 {
			dropConnection(w)
			return
		}
		denySoon(w, nil)
	}
	rig.probe(t,
		zcodeStep{0, -1, 1},
		zcodeStep{10 * time.Minute, -1, 1}, // no step, and not an hour yet
		zcodeStep{60 * time.Minute, -1, 2}, // the hourly ask gets no answer
		zcodeStep{64 * time.Minute, -1, 2},
		zcodeStep{65 * time.Minute, -1, 3}, // retried on the server's cooldown alone
	)
	calls := rig.asks.all()
	if calls[1].key != calls[2].key {
		t.Fatalf("the retry must reuse the unanswered ask's key: %q then %q", calls[1].key, calls[2].key)
	}
}

// 多个无卡账号同时到期：申领至少间隔一分钟，被顺延的账号把自己的下次刷新提前补发。
func TestPollerZcodeOpportunitySpacesAsksAcrossAccounts(t *testing.T) {
	rig := newZcodeOpportunityRig(t, 0, 55)
	// zrb (a backup) is cardless and past the threshold too.
	rig.serve = func(path string, w http.ResponseWriter, r *http.Request, _ *atomic.Int32) bool {
		if !strings.Contains(path, "/monitor/") || !strings.Contains(r.Header.Get("authorization"), "zrb") {
			return false
		}
		jsonReply(w, http.StatusOK, `{"code":200,"data":{"level":"lite","limits":[{"type":"TOKENS_LIMIT","percentage":55,"nextResetTime":4099680000000}]}}`)
		return true
	}
	ctx := context.Background()
	rig.poller.tick(ctx) // the slot's account asks first
	if calls := rig.asks.all(); len(calls) != 1 {
		t.Fatalf("the slot's account must ask, got %d", len(calls))
	}
	if wake := rig.poller.sweepStep(ctx); !wake.Equal(pollerStart.Add(zcodeOpportunitySpacing)) {
		t.Fatalf("the deferred backup must be brought back at %v, got %v", pollerStart.Add(zcodeOpportunitySpacing), wake)
	}
	if calls := rig.asks.all(); len(calls) != 1 {
		t.Fatalf("asks for different accounts must be a minute apart, got %+v", calls)
	}
	rig.at(zcodeOpportunitySpacing)
	rig.poller.sweepStep(ctx)
	if calls := rig.asks.all(); len(calls) != 2 {
		t.Fatalf("the deferred ask must be sent once its turn comes, got %+v", calls)
	}
}
