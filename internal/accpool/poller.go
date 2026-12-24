package accpool

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"
)

// Poller refreshes quotas in the background. To bound requests against the
// official API (design doc open question 4), the fast loop polls only the
// account occupying the official slot — on Interval at rest, tightened
// adaptively as that account drains (see nextFastInterval) — while backups are
// each scheduled on their own (poller_backup.go): idle at AllInterval, faster
// while their quota is seen draining, and paced apart per agent.
type Poller struct {
	Manager  *Manager
	Interval time.Duration
	// AllInterval is the backup accounts' idle cadence and the cap of their
	// drain-aware cadence; a negative value disables backup polling (only the
	// active account is polled). Snapshots younger than AllInterval are not
	// refreshed after a restart.
	AllInterval time.Duration
	// OnExhausted fires (on the poll goroutine) when the active account
	// crosses its exhaustion threshold; the auto-switcher owns the reaction.
	OnExhausted func(kind string)
	// OnBackupExhausted is OnExhausted for a backup account, fired after its own
	// scheduled refresh. Nothing is switched for it; the auto-switcher may spend
	// a held reset card.
	OnBackupExhausted func(kind, id string)
	// OnActiveChange fires (on the poll goroutine) when a kind's slot moves
	// from one pooled account to another between ticks — typically a
	// zcode-switcher switch the gateway did not perform. Long-lived agent
	// processes holding the previous account's OAuth state must be reloaded
	// (Reconcile) or they fail with "Stored token rejected".
	OnActiveChange func(kind, fromID, toID string)

	mu         sync.Mutex
	cancel     context.CancelFunc
	done       chan struct{}
	lastActive map[string]string
	// tracks, sweptAt and the opportunity schedules are only touched from the
	// poll goroutine; mu keeps them safe for tests and Stop.
	tracks             map[string]*backupTrack
	sweptAt            map[string]time.Time
	opportunity        map[string]*zcodeOpportunitySchedule
	opportunityAskedAt time.Time
}

const (
	defaultPollInterval    = 5 * time.Minute
	defaultPollAllInterval = time.Hour
	// adaptiveFastFloor bounds the drain-aware cadence so a small env override
	// of Interval cannot turn the ladder into a hammer.
	adaptiveFastFloor = 10 * time.Second
)

// nextFastInterval maps the tightest remaining fraction of any active account
// to the fast-loop delay: 20%/10%/5% remaining tighten the cadence 5/10/20×
// (default base 5m → 1m/30s/15s, floored at 10s). A draining window is then
// caught — and a held zcode reset card spent proactively — before a live
// turn dies on it.
func nextFastInterval(base time.Duration, remaining float64) time.Duration {
	switch {
	case remaining <= 0.05:
		return max(base/20, adaptiveFastFloor)
	case remaining <= 0.10:
		return max(base/10, adaptiveFastFloor)
	case remaining <= 0.20:
		return max(base/5, adaptiveFastFloor)
	default:
		return base
	}
}

// NewPoller reads GATEWAY_POOL_POLL_SECONDS (0 or absent = 5 minutes; a
// negative value disables polling entirely) and GATEWAY_POOL_POLL_ALL_SECONDS
// (0 or absent = 1 hour; a negative value disables backup polling).
func NewPoller(m *Manager) *Poller {
	interval := defaultPollInterval
	if raw := os.Getenv("GATEWAY_POOL_POLL_SECONDS"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil {
			if seconds < 0 {
				interval = -1
			} else if seconds > 0 {
				interval = time.Duration(seconds) * time.Second
			}
		}
	}
	allInterval := defaultPollAllInterval
	if raw := os.Getenv("GATEWAY_POOL_POLL_ALL_SECONDS"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil {
			if seconds < 0 {
				allInterval = -1
			} else if seconds > 0 {
				allInterval = time.Duration(seconds) * time.Second
			}
		}
	}
	return &Poller{Manager: m, Interval: interval, AllInterval: allInterval}
}

// Start launches the refresh loop; it is a no-op when polling is disabled.
func (p *Poller) Start() {
	if p == nil || p.Interval <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	go p.loop(ctx, p.done)
}

func (p *Poller) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel, p.done = nil, nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (p *Poller) loop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	remaining, _ := p.tick(ctx)
	fast := time.NewTimer(nextFastInterval(p.Interval, remaining))
	defer fast.Stop()
	// The backup scheduler wakes when the next backup falls due, never sooner
	// than backupSpacing after the previous one of its agent.
	sweep := time.NewTimer(0)
	defer sweep.Stop()
	var sweepC <-chan time.Time
	runSweep := func() {
		switch next := p.sweepStep(ctx); {
		case p.AllInterval <= 0:
			sweepC = nil
		case next.IsZero():
			// Nothing to schedule: look again later, accounts may be added.
			armTimer(sweep, p.AllInterval)
			sweepC = sweep.C
		default:
			armTimer(sweep, max(time.Duration(0), next.Sub(p.Manager.now())))
			sweepC = sweep.C
		}
	}
	runSweep()
	for {
		select {
		case <-ctx.Done():
			return
		case <-fast.C:
			var changed bool
			remaining, changed = p.tick(ctx)
			fast.Reset(nextFastInterval(p.Interval, remaining))
			if changed {
				// The account that left the slot is a backup now.
				armTimer(sweep, 0)
				sweepC = sweep.C
			}
		case <-sweepC:
			runSweep()
		}
	}
}

// armTimer rewinds a timer that may or may not have fired, draining a stale
// tick so the old deadline cannot fire a second time.
func armTimer(timer *time.Timer, delay time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(delay)
}

// tick refreshes every kind's active account and returns the smallest
// remaining fraction observed — the adaptive fast loop keys off it — plus
// whether any kind's active account moved since the last tick (the backup
// schedule must then be recomputed). A failed refresh (network, auth) is
// recorded on the account by RefreshQuota itself; the loop keeps going either
// way.
func (p *Poller) tick(ctx context.Context) (float64, bool) {
	remaining, moved := 1.0, false
	for _, kind := range p.Manager.Kinds() {
		active := p.Manager.activeID(kind)
		if p.noteActiveChange(kind, active) {
			moved = true
		}
		if active == "" {
			continue
		}
		account, _ := p.Manager.RefreshQuota(ctx, kind, active)
		if account == nil {
			continue
		}
		if account.QuotaError == "" {
			p.sampleQuota(kind, account)
			p.dailyCheckin(ctx, kind, account)
			// A card granted here is seen by the exhaustion handling below,
			// which re-reads the quota before it switches accounts.
			p.afterRefresh(ctx, kind, account)
		}
		if fraction := WorstRemaining(account.Quota); fraction < remaining {
			remaining = fraction
		}
		if p.OnExhausted != nil && p.exhausted(kind, account.Quota) {
			p.OnExhausted(kind)
		}
	}
	return remaining, moved
}

// exhausted reports whether the quota crossed a line the auto-switcher reacts
// to: the switch thresholds or, for zcode, the reset-card line if it is lower.
func (p *Poller) exhausted(kind string, quota *Quota) bool {
	thresholds := p.Manager.Thresholds(kind)
	line := thresholds.Switch
	if kind == "zcode" {
		line = min(line, thresholds.ResetCard)
	}
	return len(ExhaustedWindows(quota, line, thresholds.LongTerm)) > 0
}

// dailyCheckin rides the CN daily check-in on the poller's refreshes of a
// workbuddy account: once per local calendar day, best-effort (a failed
// attempt stays due and retries on the next refresh).
func (p *Poller) dailyCheckin(ctx context.Context, kind string, acc *Account) {
	if kind != "workbuddy" || !workbuddyCheckinEligible(acc) ||
		!workbuddyCheckinDue(acc, p.Manager.now()) {
		return
	}
	_, _, _ = p.Manager.Checkin(ctx, kind, acc.ID)
}

// afterRefresh runs the work that rides on a successful poller refresh.
func (p *Poller) afterRefresh(ctx context.Context, kind string, acc *Account) {
	if kind != "zcode" {
		return
	}
	p.zcodeOpportunityTick(ctx, acc, func(ctx context.Context) *Account {
		// Only the snapshot is re-read: the schedule stays, so the next sample
		// still measures consumption against the pre-grant snapshot.
		refreshed, err := p.Manager.RefreshQuota(ctx, "zcode", acc.ID)
		if err != nil || refreshed == nil {
			return nil
		}
		return refreshed
	})
}

// noteActiveChange records the kind's active account and reports whether it
// moved since the last tick. OnActiveChange fires only on a real move between
// two pooled accounts (empty initial state and returns to empty stay quiet).
func (p *Poller) noteActiveChange(kind, active string) bool {
	p.mu.Lock()
	if p.lastActive == nil {
		p.lastActive = map[string]string{}
	}
	previous := p.lastActive[kind]
	p.lastActive[kind] = active
	p.mu.Unlock()
	if previous == active {
		return false
	}
	if p.OnActiveChange != nil && previous != "" && active != "" {
		p.OnActiveChange(kind, previous, active)
	}
	return true
}
