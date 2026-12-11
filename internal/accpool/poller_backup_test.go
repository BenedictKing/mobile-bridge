package accpool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// kimiQuotaStub answers the kimi endpoints the poller hits and records every
// quota read per account token. usage yields the /usages body for a token's
// n-th read (1-based); an empty body makes the read fail with HTTP 500.
type kimiQuotaStub struct {
	mu    sync.Mutex
	hits  map[string]int
	usage func(token string, read int) string
}

func stubKimiQuota(t *testing.T, usage func(token string, read int) string) *kimiQuotaStub {
	t.Helper()
	stub := &kimiQuotaStub{hits: map[string]int{}, usage: usage}
	mux := http.NewServeMux()
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"x","nickname":"n"}`))
	})
	mux.HandleFunc("/usages", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer at-")
		stub.mu.Lock()
		stub.hits[token]++
		body := stub.usage(token, stub.hits[token])
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	restoreAPI, restoreToken := kimiAPIBase, kimiTokenURL
	kimiAPIBase, kimiTokenURL = server.URL, server.URL+"/token"
	t.Cleanup(func() { kimiAPIBase, kimiTokenURL = restoreAPI, restoreToken })
	return stub
}

func (s *kimiQuotaStub) reads(token string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[token]
}

// kimiBackup saves a pooled kimi account whose tokens outlive every clock the
// tests use. updatedAt is the quota snapshot's time (0 = never refreshed).
func kimiBackup(t *testing.T, m *Manager, id string, updatedAt int64) {
	t.Helper()
	if _, _, err := m.upsert("kimi", &Account{
		UserID: id, AccessToken: "at-" + id, RefreshToken: "rt-" + id,
		ExpiresAt: m.now().Add(7 * 24 * time.Hour).Unix(), ExpiresIn: 7 * 24 * 3600,
		QuotaUpdatedAt: updatedAt,
	}); err != nil {
		t.Fatal(err)
	}
}

// kimiUsage is a /usages body with a steady weekly window and the given
// five-hour usage out of 100.
func kimiUsage(fiveHourUsed int) string {
	return `{"usage":{"used":5,"limit":100},"limits":[{"name":"5 小时","detail":{"used":` +
		strconv.Itoa(fiveHourUsed) + `,"limit":100}}]}`
}

var pollerStart = time.Unix(1700000000, 0)

// freezeClock pins the manager's clock at pollerStart and returns a mover.
func freezeClock(m *Manager) func(by time.Duration) {
	now := pollerStart
	m.now = func() time.Time { return now }
	return func(by time.Duration) { now = pollerStart.Add(by) }
}

func TestBackupInterval(t *testing.T) {
	window := func(used int) *WindowQuota {
		return &WindowQuota{Name: "5 小时", Used: int64(used), Limit: 100}
	}
	idle := time.Hour
	baseline := map[string]float64{"5 小时": 0.10}
	cases := []struct {
		name     string
		cap      time.Duration
		previous map[string]float64
		quota    *Quota
		elapsed  time.Duration
		want     time.Duration
	}{
		{"no baseline yet", idle, nil, &Quota{Limits: []*WindowQuota{window(60)}}, time.Hour, idle},
		{"nothing consumed", idle, baseline, &Quota{Limits: []*WindowQuota{window(10)}}, time.Hour, idle},
		{"a window that just reset counts as idle", idle, baseline,
			&Quota{Limits: []*WindowQuota{window(2)}}, time.Hour, idle},
		{"consumption across a long gap gets one close look", idle, baseline,
			&Quota{Limits: []*WindowQuota{window(40)}}, time.Hour, 10 * time.Minute},
		{"a measured drain schedules a quarter of the way to empty", idle, baseline,
			&Quota{Limits: []*WindowQuota{window(20)}}, 10 * time.Minute, 20 * time.Minute},
		{"nearly dry is floored", idle, map[string]float64{"5 小时": 0.90},
			&Quota{Limits: []*WindowQuota{window(95)}}, 5 * time.Minute, 5 * time.Minute},
		{"a slow drain stays at the idle cadence", idle, baseline,
			&Quota{Limits: []*WindowQuota{window(11)}}, 10 * time.Minute, idle},
		{"the fastest-draining window decides", idle, map[string]float64{"5 小时": 0.10, "周": 0.10},
			&Quota{Limits: []*WindowQuota{{Name: "5 小时", Used: 12, Limit: 100}, {Name: "周", Used: 50, Limit: 100}}},
			10 * time.Minute, 5 * time.Minute},
		{"auxiliary windows are ignored", idle, baseline,
			&Quota{Limits: []*WindowQuota{window(10), {Name: "MCP 用量", Used: 90, Limit: 100, Auxiliary: true}}},
			10 * time.Minute, idle},
		{"never above a smaller idle cadence", 2 * time.Minute, baseline,
			&Quota{Limits: []*WindowQuota{window(40)}}, time.Hour, 2 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := backupInterval(tc.cap, tc.previous, pollerStart, tc.quota, pollerStart.Add(tc.elapsed))
			if got != tc.want {
				t.Fatalf("interval: got %v want %v", got, tc.want)
			}
		})
	}
}

// 同一 Agent 的备用账号逐个刷新，两次之间至少间隔一个步长；没有消耗时回到低频。
func TestPollerSweepPacesBackups(t *testing.T) {
	m := newTestManager(t)
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	stub := stubKimiQuota(t, func(string, int) string { return kimiUsage(10) })
	for _, id := range []string{"a", "b", "c"} {
		kimiBackup(t, m, id, 0)
	}
	at := freezeClock(m)
	poller := &Poller{Manager: m, AllInterval: time.Hour}
	ctx := context.Background()

	steps := []struct {
		at    time.Duration
		wake  time.Duration
		reads int
	}{
		{0, 30 * time.Second, 1},
		{10 * time.Second, 30 * time.Second, 1}, // the pacing gate holds
		{30 * time.Second, time.Minute, 2},
		{time.Minute, time.Hour, 3},
		{30 * time.Minute, time.Hour, 3}, // everyone is on the idle cadence
	}
	for _, step := range steps {
		at(step.at)
		wake := poller.sweepStep(ctx)
		if !wake.Equal(pollerStart.Add(step.wake)) {
			t.Fatalf("step at %v: next wake %v, want %v", step.at, wake, pollerStart.Add(step.wake))
		}
		if reads := stub.reads("a") + stub.reads("b") + stub.reads("c"); reads != step.reads {
			t.Fatalf("step at %v: %d quota reads, want %d", step.at, reads, step.reads)
		}
	}
	for _, id := range []string{"a", "b", "c"} {
		if reads := stub.reads(id); reads != 1 {
			t.Fatalf("account %s read %d times, want once", id, reads)
		}
	}
}

// 备用账号看到额度在消耗就加密：低频 → 10 分钟复查 → 按速度 → 触底；窗口重置后回到低频。
func TestPollerSweepTightensWhenBackupDrains(t *testing.T) {
	m := newTestManager(t)
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	// Five-hour usage read by read: idle, then draining fast, then a reset.
	readings := []int{10, 40, 55, 95, 5}
	stub := stubKimiQuota(t, func(_ string, read int) string {
		if read > len(readings) {
			return kimiUsage(readings[len(readings)-1])
		}
		return kimiUsage(readings[read-1])
	})
	kimiBackup(t, m, "a", 0)
	at := freezeClock(m)
	poller := &Poller{Manager: m, AllInterval: time.Hour}

	steps := []struct {
		at, wake time.Duration
	}{
		{0, time.Hour},                          // no baseline yet: idle cadence
		{time.Hour, time.Hour + 10*time.Minute}, // 30% in an hour: look again soon
		// 15% in 10 minutes → dry in 30 minutes → a quarter of the way.
		{time.Hour + 10*time.Minute, time.Hour + 17*time.Minute + 30*time.Second},
		// 40% in 7.5 minutes: nearly dry, floored.
		{time.Hour + 17*time.Minute + 30*time.Second, time.Hour + 22*time.Minute + 30*time.Second},
		// The window reset: idle again.
		{time.Hour + 22*time.Minute + 30*time.Second, 2*time.Hour + 22*time.Minute + 30*time.Second},
	}
	for _, step := range steps {
		at(step.at)
		wake := poller.sweepStep(context.Background())
		if !wake.Equal(pollerStart.Add(step.wake)) {
			t.Fatalf("step at %v: next wake %v, want %v", step.at, wake, pollerStart.Add(step.wake))
		}
	}
	if reads := stub.reads("a"); reads != len(readings) {
		t.Fatalf("quota reads: %d, want %d", reads, len(readings))
	}
}

// 刷新失败回到低频，且不清掉上一次采样：下次成功时仍能和它比较。
func TestPollerSweepFallsBackToIdleWhenRefreshFails(t *testing.T) {
	m := newTestManager(t)
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	readings := map[int]string{1: kimiUsage(10), 2: kimiUsage(40), 4: kimiUsage(45)}
	stub := stubKimiQuota(t, func(_ string, read int) string { return readings[read] }) // read 3 fails
	kimiBackup(t, m, "a", 0)
	at := freezeClock(m)
	poller := &Poller{Manager: m, AllInterval: time.Hour}

	steps := []struct {
		at, wake time.Duration
	}{
		{0, time.Hour},
		{time.Hour, time.Hour + 10*time.Minute},                    // 30% in an hour → probe
		{time.Hour + 10*time.Minute, 2*time.Hour + 10*time.Minute}, // failed: idle cadence
		// Recovered: 40% → 45% across 70 minutes since the kept sample → probe.
		{2*time.Hour + 10*time.Minute, 2*time.Hour + 20*time.Minute},
	}
	for _, step := range steps {
		at(step.at)
		wake := poller.sweepStep(context.Background())
		if !wake.Equal(pollerStart.Add(step.wake)) {
			t.Fatalf("step at %v: next wake %v, want %v", step.at, wake, pollerStart.Add(step.wake))
		}
	}
	// The failed read counts: the account was attempted once per step.
	if reads := stub.reads("a"); reads != len(steps) {
		t.Fatalf("quota reads: %d, want %d", reads, len(steps))
	}
}

// 当前账号被切走后成为备用账号，带走的不是低频节奏而是它在槽位里量到的速度。
func TestPollerSweepKeepsDrainRateAfterSwitch(t *testing.T) {
	m, home := setupSwitchFixture(t)
	stub := stubKimiQuota(t, func(token string, read int) string {
		if token == "a" {
			return kimiUsage(10 + read*15)
		}
		return kimiUsage(10)
	})
	at := freezeClock(m)
	poller := &Poller{Manager: m, AllInterval: time.Hour}
	ctx := context.Background()

	poller.tick(ctx) // u_a: 25%
	at(5 * time.Minute)
	poller.tick(ctx) // u_a: 40% — 15% in 5 minutes
	// zcode-switcher moves the slot to u_b.
	writeSlot(t, home, &kimiCredentials{AccessToken: testKimiJWT(t, "b"), RefreshToken: "rt-sw-b", TokenType: "Bearer"})
	if _, moved := poller.tick(ctx); !moved {
		t.Fatal("a moved slot must be reported")
	}
	// Dry in 20 minutes at that rate → a quarter = 5 minutes → floored: due
	// five minutes after its last sample, not one idle interval later.
	if wake := poller.sweepStep(ctx); !wake.Equal(pollerStart.Add(10 * time.Minute)) {
		t.Fatalf("first backup wake %v, want %v", wake, pollerStart.Add(10*time.Minute))
	}
	if reads := stub.reads("a"); reads != 2 {
		t.Fatalf("u_a read %d times before its first backup refresh, want 2", reads)
	}
	at(10 * time.Minute)
	if wake := poller.sweepStep(ctx); !wake.Equal(pollerStart.Add(15*time.Minute)) || stub.reads("a") != 3 {
		t.Fatalf("draining backup: wake %v reads %d, want %v and 3", wake, stub.reads("a"), pollerStart.Add(15*time.Minute))
	}
}

// 主循环本身：没有备用账号时按低频间隔回头看，运行中新增的账号不必等别的触发；
// Stop 之后不再刷新。
func TestPollerLoopSchedulesAddedBackup(t *testing.T) {
	m := newTestManager(t)
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	m.now = time.Now // real clock: the loop's timers run in real time
	stub := stubKimiQuota(t, func(string, int) string { return kimiUsage(10) })
	poller := NewPoller(m)
	poller.Interval, poller.AllInterval = 20*time.Millisecond, 40*time.Millisecond
	poller.Start()
	t.Cleanup(poller.Stop)

	kimiBackup(t, m, "a", 0)
	deadline := time.Now().Add(5 * time.Second)
	for stub.reads("a") == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if reads := stub.reads("a"); reads == 0 {
		t.Fatal("a backup added while the loop was running was never refreshed")
	}
	poller.Stop()
	stopped := stub.reads("a")
	time.Sleep(150 * time.Millisecond)
	if reads := stub.reads("a"); reads != stopped {
		t.Fatalf("refreshes continued after Stop: %d → %d", stopped, reads)
	}
}
