package accpool

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Backup accounts (not occupying the official slot) are each scheduled on
// their own: idle at AllInterval, tightened to their observed drain rate, and
// paced apart so one agent's backups are never refreshed in a burst.

const (
	// backupDrainFloor is the fastest backup cadence — the current account's
	// rest cadence, so a draining backup never out-polls it.
	backupDrainFloor = 5 * time.Minute
	// backupProbeDelay is the first look after consumption is seen across a
	// long gap; backupProbeWindow is the gap up to which a measured rate is
	// trusted.
	backupProbeDelay  = 10 * time.Minute
	backupProbeWindow = 15 * time.Minute
	// backupSpacing paces the backup refreshes of one agent.
	backupSpacing = 30 * time.Second
	// backupMaxHorizon bounds the time-to-empty estimate of a barely moving
	// window, so the duration math cannot overflow.
	backupMaxHorizon = 24 * time.Hour
)

// backupTrack is the poller's schedule for one account. nextAt is zero while
// the account occupies the official slot (the fast loop owns it); samples is
// the used fraction of every primary window at sampledAt, and interval the
// delay that sample pair implies.
type backupTrack struct {
	nextAt    time.Time
	sampledAt time.Time
	samples   map[string]float64
	interval  time.Duration
}

func backupKey(kind, id string) string { return kind + "/" + id }

// track returns the account's schedule, creating it. The caller holds p.mu.
func (p *Poller) track(kind, id string) *backupTrack {
	if p.tracks == nil {
		p.tracks = map[string]*backupTrack{}
	}
	key := backupKey(kind, id)
	track := p.tracks[key]
	if track == nil {
		track = &backupTrack{}
		p.tracks[key] = track
	}
	return track
}

// usedByWindow keys the used fraction of every primary window by a name that
// survives across snapshots. Windows without a usable limit carry no signal.
func usedByWindow(quota *Quota) map[string]float64 {
	used := map[string]float64{}
	if quota == nil {
		return used
	}
	for index, window := range primaryWindows(quota) {
		if window.Limit <= 0 {
			continue
		}
		key := window.Name
		if key == "" {
			key = fmt.Sprintf("%s/%v/%d", window.WindowUnit, window.WindowDuration, index)
		}
		used[key] = float64(window.Used) / float64(window.Limit)
	}
	return used
}

// backupInterval maps the change since the previous sample onto the next
// refresh delay, never above cap (the idle cadence). Nothing consumed — or a
// window that just reset — means idle. Consumption seen across a long gap gets
// one close look first: an hourly average says little about how fast the quota
// is moving now. A rate measured across a short gap schedules the next refresh
// about a quarter of the way to the first draining window running dry.
func backupInterval(cap time.Duration, previous map[string]float64, sampledAt time.Time, quota *Quota, now time.Time) time.Duration {
	if len(previous) == 0 || sampledAt.IsZero() {
		return cap
	}
	elapsed := now.Sub(sampledAt)
	if elapsed <= 0 {
		return cap
	}
	soonest, consumed := time.Duration(0), false
	for key, fraction := range usedByWindow(quota) {
		before, ok := previous[key]
		if !ok || fraction <= before {
			continue
		}
		consumed = true
		hours := (1 - fraction) / ((fraction - before) / elapsed.Hours())
		toEmpty := time.Duration(min(hours, backupMaxHorizon.Hours()) * float64(time.Hour)).Round(time.Second)
		if soonest == 0 || toEmpty < soonest {
			soonest = toEmpty
		}
	}
	switch {
	case !consumed:
		return cap
	case elapsed > backupProbeWindow:
		return min(backupProbeDelay, cap)
	case soonest/4 > backupDrainFloor:
		return min(soonest/4, cap)
	default:
		return min(backupDrainFloor, cap)
	}
}

// dueAt is when the account is next refreshed. A scheduled account speaks for
// itself; otherwise the last sample plus the delay it implies — or, from any
// newer refresh the poller did not sample (a manual refresh, a switch probe),
// the idle delay, since nothing is known about the consumption since.
func (t *backupTrack) dueAt(acc *Account, idle time.Duration) time.Time {
	if !t.nextAt.IsZero() {
		return t.nextAt
	}
	if refreshed := time.UnixMilli(acc.QuotaUpdatedAt); t.sampledAt.IsZero() || t.sampledAt.Before(refreshed) {
		return refreshed.Add(idle)
	}
	return t.sampledAt.Add(t.interval)
}

type backupDue struct {
	account *Account
	at      time.Time
}

// backupsDue lists the kind's backup accounts with the time each falls due,
// earliest first (ties keep pool order). Schedules survive an account's time
// in the slot, so a draining account keeps its measured rate the day it is
// switched away. Schedules of accounts no longer in the pool are dropped.
func (p *Poller) backupsDue(kind string) []backupDue {
	active := p.Manager.activeID(kind)
	accounts := p.Manager.list(kind)
	p.mu.Lock()
	defer p.mu.Unlock()
	live := make(map[string]bool, len(accounts))
	out := make([]backupDue, 0, len(accounts))
	for _, acc := range accounts {
		live[backupKey(kind, acc.ID)] = true
		if acc.ID == active {
			continue
		}
		track := p.track(kind, acc.ID)
		out = append(out, backupDue{account: acc, at: track.dueAt(acc, p.AllInterval)})
	}
	for key := range p.tracks {
		if !live[key] && strings.HasPrefix(key, kind+"/") {
			delete(p.tracks, key)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// sweepStep refreshes at most one due backup per kind — backups of one agent
// hit the same official API, so they are paced backupSpacing apart instead of
// swept in a burst — and reports when the next backup falls due (zero when
// the pool has no backup to schedule). It is a no-op while backup polling is
// disabled.
func (p *Poller) sweepStep(ctx context.Context) time.Time {
	if p.AllInterval <= 0 {
		return time.Time{}
	}
	now := p.Manager.now()
	next := time.Time{}
	for _, kind := range p.Manager.Kinds() {
		wake := p.sweepKind(ctx, kind, now)
		if !wake.IsZero() && (next.IsZero() || wake.Before(next)) {
			next = wake
		}
	}
	return next
}

// sweepKind is sweepStep for one agent.
func (p *Poller) sweepKind(ctx context.Context, kind string, now time.Time) time.Time {
	backups := p.backupsDue(kind)
	if len(backups) == 0 {
		return time.Time{}
	}
	gate := now
	if last := p.lastSweptAt(kind); last.Add(backupSpacing).After(gate) {
		gate = last.Add(backupSpacing)
	}
	first := backups[0]
	if first.at.After(now) || gate.After(now) {
		return laterOf(first.at, gate)
	}
	p.refreshBackup(ctx, kind, first.account)
	// The refresh rescheduled this account, and a deferred card request may
	// have pulled it forward, so read its new time back.
	earliest := p.scheduledAt(kind, first.account.ID)
	for _, other := range backups[1:] {
		if other.at.Before(earliest) {
			earliest = other.at
		}
	}
	return laterOf(earliest, now.Add(backupSpacing))
}

// refreshBackup refreshes one backup account and applies its new schedule.
// The CN daily check-in rides along, as it did on the old full-pool sweep.
func (p *Poller) refreshBackup(ctx context.Context, kind string, acc *Account) {
	p.setSweptAt(kind, p.Manager.now())
	p.dailyCheckin(ctx, kind, acc)
	refreshed, err := p.Manager.RefreshQuota(ctx, kind, acc.ID)
	if refreshed == nil {
		refreshed = acc
	}
	ok := err == nil && refreshed.QuotaError == ""
	p.rescheduleBackup(kind, refreshed, ok)
	if !ok {
		return
	}
	// Ask for a card first: one granted now can be spent right away.
	p.afterRefresh(ctx, kind, refreshed)
	if p.OnBackupExhausted != nil && p.exhausted(kind, refreshed.Quota) {
		p.OnBackupExhausted(kind, refreshed.ID)
	}
}

// rescheduleBackup applies a backup refresh to the account's schedule: a
// success becomes the next sample and sets the drain-aware delay; a failure
// keeps the previous sample and falls back to the idle cadence.
func (p *Poller) rescheduleBackup(kind string, acc *Account, refreshed bool) {
	now := p.Manager.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	track := p.track(kind, acc.ID)
	if !refreshed {
		track.nextAt = now.Add(p.AllInterval)
		return
	}
	track.interval = backupInterval(p.AllInterval, track.samples, track.sampledAt, acc.Quota, now)
	track.samples, track.sampledAt = usedByWindow(acc.Quota), now
	track.nextAt = now.Add(track.interval)
}

// sampleQuota records one successful refresh of the current account as the
// baseline for its next interval. The slot's account is sampled on every fast
// tick, so when a switch turns it into a backup its measured drain rate is
// already known.
func (p *Poller) sampleQuota(kind string, acc *Account) {
	now := p.Manager.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	track := p.track(kind, acc.ID)
	track.interval = backupInterval(p.AllInterval, track.samples, track.sampledAt, acc.Quota, now)
	track.samples, track.sampledAt = usedByWindow(acc.Quota), now
	track.nextAt = time.Time{}
}

// deferBackup brings a scheduled backup's next refresh forward to at, never
// back. The account in the slot has no schedule and is ignored.
func (p *Poller) deferBackup(kind, id string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if track := p.tracks[backupKey(kind, id)]; track != nil && !track.nextAt.IsZero() && at.Before(track.nextAt) {
		track.nextAt = at
	}
}

func (p *Poller) scheduledAt(kind, id string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if track := p.tracks[backupKey(kind, id)]; track != nil {
		return track.nextAt
	}
	return time.Time{}
}

func (p *Poller) lastSweptAt(kind string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sweptAt[kind]
}

func (p *Poller) setSweptAt(kind string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sweptAt == nil {
		p.sweptAt = map[string]time.Time{}
	}
	p.sweptAt[kind] = at
}

func laterOf(a, b time.Time) time.Time {
	if a.IsZero() || b.After(a) {
		return b
	}
	return a
}
