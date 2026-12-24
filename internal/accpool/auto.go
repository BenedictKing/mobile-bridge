package accpool

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/google/uuid"
)

// AutoSwitcher drives quota-triggered failover. It is fed by two paths: the
// turn-settle hook (a turn died on a quota-ish error) and the poller (the
// active account's window crossed the threshold). Both funnel into
// HandleQuotaExhaustion, which confirms the exhaustion with a fresh quota
// read before touching anything.
type AutoSwitcher struct {
	Pool     *Manager
	Sessions func(kind string) SessionManager
	// Notify publishes a user-facing notification (title, body); nil disables.
	Notify func(title, body string)

	// Cooldown bounds consecutive switches of one agent (10 minutes).
	Cooldown time.Duration
	// MaxPerHour caps automatic switches across all agents (6/hour).
	MaxPerHour int
	// MaxSwitchesAwayFrom bounds how often one account may be auto-abandoned
	// in 24h before the switcher stops using it as a source (3).
	MaxSwitchesAwayFrom int
	// ResetGrace: when the exhausted window resets within this span, waiting
	// beats switching (5 minutes).
	ResetGrace time.Duration
	// BackupResetGrace is the same line for spending a card on a backup
	// account: nobody is waiting for it, so a card has to buy more time than
	// on the account in use (30 minutes).
	BackupResetGrace time.Duration

	now func() time.Time
}

// NewAutoSwitcher builds a switcher with the documented default gates.
func NewAutoSwitcher(pool *Manager) *AutoSwitcher {
	switcher := &AutoSwitcher{Pool: pool}
	switcher.defaults()
	return switcher
}

func (a *AutoSwitcher) defaults() {
	if a.Cooldown <= 0 {
		a.Cooldown = 10 * time.Minute
	}
	if a.MaxPerHour <= 0 {
		a.MaxPerHour = 6
	}
	if a.MaxSwitchesAwayFrom <= 0 {
		a.MaxSwitchesAwayFrom = 3
	}
	if a.ResetGrace <= 0 {
		a.ResetGrace = 5 * time.Minute
	}
	if a.BackupResetGrace <= 0 {
		a.BackupResetGrace = 30 * time.Minute
	}
	if a.now == nil {
		a.now = time.Now
	}
}

func (a *AutoSwitcher) notify(title, body string) {
	if a.Notify != nil {
		a.Notify(title, body)
	}
}

// HandleQuotaExhaustion confirms the active account is over the threshold,
// spends a held zcode reset card if there is one, and otherwise switches to the
// best available account. The two steps have separate toggles. It reports whether a switch
// happened; resuming interrupted sessions is the caller's job (it owns the
// ACP managers and the resume budget). failedSessionID exempts the session
// whose turn just died from the busy gate (empty on the poller path).
func (a *AutoSwitcher) HandleQuotaExhaustion(ctx context.Context, kind, failedSessionID string) (bool, error) {
	if a == nil || a.Pool == nil {
		return false, nil
	}
	a.defaults()
	switching, useCards := a.Pool.AutoSwitchEnabled(kind), a.Pool.AutoResetCardEnabled(kind)
	if !switching && !useCards {
		return false, nil
	}
	active := a.Pool.activeID(kind)
	if active == "" {
		return false, nil
	}

	proactive := failedSessionID == ""
	if !switching && proactive {
		// The poller has just read this account and calls again within seconds
		// while it stays exhausted: without a card there is nothing to do.
		if snapshot, err := a.Pool.loadAccount(kind, active); err == nil && snapshot.Quota != nil &&
			snapshot.Quota.ResetCredits != nil && snapshot.Quota.ResetCredits.FiveHourCards < 1 {
			return false, nil
		}
	}

	// Confirm with a fresh read: transient 429s look exactly like window
	// exhaustion in failure text, and only the API tells them apart.
	account, err := a.Pool.RefreshQuota(ctx, kind, active)
	if err != nil && account.Quota == nil {
		return false, err
	}
	thresholds := a.Pool.Thresholds(kind)
	exhausted := ExhaustedWindows(account.Quota, thresholds.Switch, thresholds.LongTerm)
	// zcode reset cards: a held 重置卡 restores the window without touching
	// sessions, which always beats switching accounts when available. The
	// poller path burns at the configured proactive threshold, even when that
	// line is below the account-switch threshold; a failed turn uses the plain
	// exhaustion threshold instead.
	if useCards && proactive && a.tryZcodeResetCard(ctx, account, thresholds, resetCardProactive) {
		return false, nil
	}
	if len(exhausted) == 0 {
		log.Printf("账号池: %s 故障疑似限流但额度未耗尽，不切换（账号 %s）", kind, active)
		return false, nil
	}
	if useCards && !proactive && a.tryZcodeResetCard(ctx, account, thresholds, resetCardFailedTurn) {
		return false, nil
	}
	if !switching {
		return false, nil
	}
	// Between the exhaustion and proactive lines a held card means the
	// drain-aware poller will burn it within seconds — switching now would
	// disturb every live session for nothing.
	if useCards && proactive && a.zcodeCardHeld(ctx, account, exhausted, thresholds.ResetCard) {
		log.Printf("账号池: zcode 账号 %s 额度未到主动核销线且持有重置卡，等待而非切换", account.ID)
		return false, nil
	}
	if gate := a.gate(kind, active, exhausted); gate != "" {
		log.Printf("账号池: %s 自动切换被门控拦下：%s", kind, gate)
		return false, nil
	}

	target := a.Pool.ChooseTarget(ctx, kind, active, thresholds.Switch, thresholds.LongTerm)
	if target == nil {
		a.notify("账号池：无可用账号", kind+" 的 "+account.remarkedOr(active)+" 额度已耗尽，池内没有其他可用账号")
		return false, nil
	}
	sessions := a.Sessions
	var sm SessionManager
	if sessions != nil {
		sm = sessions(kind)
	}
	ignoreBusy := map[string]bool{}
	if failedSessionID != "" {
		ignoreBusy[failedSessionID] = true
	}
	if err := a.Pool.Switch(ctx, kind, target.ID, "auto-quota", sm, ignoreBusy); err != nil {
		var busy *BusyError
		if errors.As(err, &busy) {
			// A turn in flight owns the account right now; the failure hook
			// fires again when it settles.
			return false, nil
		}
		a.notify("账号池：自动切换失败", kind+"："+err.Error())
		return false, err
	}
	a.notify("账号池：已自动切换", kind+" 账号 "+account.remarkedOr(active)+" 额度用尽，已切换到 "+target.DisplayName())
	log.Printf("账号池: %s 自动切换 %s -> %s（额度用尽）", kind, active, target.ID)
	return true, nil
}

// HandleBackupExhaustion spends a held zcode reset card on a backup account
// the poller has just refreshed and found exhausted, so it is ready to be
// switched to. It never touches the slot or any session, and reports whether a
// card restored the account.
func (a *AutoSwitcher) HandleBackupExhaustion(ctx context.Context, kind, id string) bool {
	if a == nil || a.Pool == nil || kind != "zcode" || !a.Pool.AutoResetCardEnabled(kind) {
		return false
	}
	a.defaults()
	if a.Pool.activeID(kind) == id {
		return false // switched to meanwhile: the active path owns it now
	}
	// The snapshot is seconds old and already counts a card granted by the
	// opportunity request that rode on the same refresh.
	account, err := a.Pool.loadAccount(kind, id)
	if err != nil || account.Quota == nil || account.QuotaError != "" {
		return false
	}
	if cards := account.Quota.ResetCredits; cards != nil && cards.FiveHourCards < 1 {
		return false
	}
	return a.tryZcodeResetCard(ctx, account, a.Pool.Thresholds(kind), resetCardBackup)
}

// zcodeTokenWindow picks the five-hour model window (tokens or, on V3 plans,
// credits) out of an exhausted window list — the only window reset cards
// restore.
func zcodeTokenWindow(exhausted []*WindowQuota) *WindowQuota {
	for _, candidate := range exhausted {
		if candidate.Name == zcodeTokenWindowName || candidate.Name == zcodeCreditWindowName {
			return candidate
		}
	}
	return nil
}

// zcodeCardHeld reports whether the Token window sits between the exhaustion
// and proactive-burn lines while the account still holds a five-hour card: the
// drain-aware poller will burn it within seconds, so the switcher waits
// instead of disturbing live sessions. A failed status check falls through to
// the ordinary switch logic.
func (a *AutoSwitcher) zcodeCardHeld(ctx context.Context, account *Account, exhausted []*WindowQuota, resetCardThreshold float64) bool {
	if slices.Contains(exhausted, account.Quota.Weekly) {
		return false
	}
	window := zcodeTokenWindow(exhausted)
	if window == nil || window.Limit <= 0 {
		return false
	}
	if float64(window.Used)/float64(window.Limit) >= resetCardThreshold {
		return false
	}
	status, err := zcodeResetStatus(ctx, account)
	if err != nil {
		return false
	}
	return status.FiveHourCards > 0
}

// resetCardReason is why a card is about to be spent automatically.
type resetCardReason int

const (
	// resetCardProactive: the poller saw the active account cross the
	// configured reset-card line.
	resetCardProactive resetCardReason = iota
	// resetCardFailedTurn: a turn died on the active account's quota; the plain
	// exhaustion threshold applies.
	resetCardFailedTurn
	// resetCardBackup: the poller saw a backup account over the reset-card line.
	resetCardBackup
)

// resetTooSoon reports whether the window resets by itself soon enough to keep
// the card. A backup's card is only spent on a known, distant reset; the
// account in use must not stall on a missing reset time.
func (a *AutoSwitcher) resetTooSoon(window *WindowQuota, reason resetCardReason) bool {
	resetAt, err := time.Parse(time.RFC3339, window.ResetAt)
	until := resetAt.Sub(a.now())
	if reason == resetCardBackup {
		return err != nil || until < a.BackupResetGrace
	}
	return err == nil && until > 0 && until <= a.ResetGrace
}

// tryZcodeResetCard spends one held five-hour reset card on the exhausted
// account. It returns true only when a card was consumed and a fresh quota read
// confirms the window recovered — for the active account the caller then skips
// the switch (the account keeps serving; sessions stay attached untouched).
func (a *AutoSwitcher) tryZcodeResetCard(ctx context.Context, account *Account, thresholds ThresholdSettings, reason resetCardReason) bool {
	window := zcodeTokenWindow(primaryWindows(account.Quota))
	if window == nil || window.Limit <= 0 {
		return false
	}
	// A five-hour card leaves the weekly window as it is: with that one used
	// up the account stays unusable and the card would be wasted.
	if slices.Contains(ExhaustedWindows(account.Quota, thresholds.Switch, thresholds.LongTerm), account.Quota.Weekly) {
		return false
	}
	minUsed := thresholds.ResetCard
	if reason == resetCardFailedTurn {
		minUsed = thresholds.Switch
	}
	if float64(window.Used)/float64(window.Limit) < minUsed {
		return false
	}
	if a.resetTooSoon(window, reason) {
		return false
	}
	ledger := &a.Pool.resets
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if ledger.spentRecently(account.ID, a.now()) {
		// Used by hand meanwhile, or the official numbers still lag.
		log.Printf("账号池: zcode 账号 %s 刚用过重置卡，暂不再用", account.ID)
		return false
	}
	status, err := zcodeResetStatus(ctx, account)
	if err != nil {
		log.Printf("账号池: zcode 重置卡状态查询失败（账号 %s）：%v", account.ID, err)
		return false
	}
	if status.FiveHourCards < 1 {
		return false
	}
	used, err := a.Pool.spendZcodeResetCard(ctx, account, ResetCardFiveHour, uuid.NewString())
	if err != nil || !used {
		log.Printf("账号池: zcode 重置卡核销失败（账号 %s）：used=%v err=%v", account.ID, used, err)
		return false
	}
	if _, restored := a.Pool.refreshAfterZcodeReset(ctx, account.ID, func(quota *Quota) bool {
		return len(ExhaustedWindows(quota, thresholds.Switch, thresholds.LongTerm)) == 0
	}); restored {
		switch reason {
		case resetCardProactive:
			a.notify("账号池：已提前用重置卡恢复额度",
				"zcode 账号 "+account.DisplayName()+" 的 5 小时额度达到主动核销阈值，提前消耗一张重置卡恢复，无需切换账号")
		case resetCardFailedTurn:
			a.notify("账号池：已用重置卡恢复额度",
				"zcode 账号 "+account.DisplayName()+" 的 5 小时额度已用尽，消耗一张重置卡恢复，无需切换账号")
		case resetCardBackup:
			a.notify("账号池：已用重置卡恢复备用账号",
				"zcode 备用账号 "+account.DisplayName()+" 的 5 小时额度达到核销阈值，消耗一张重置卡恢复，当前账号不变")
		}
		log.Printf("账号池: zcode 账号 %s 消耗重置卡恢复 5 小时额度", account.ID)
		return true
	}
	log.Printf("账号池: zcode 账号 %s 重置卡已核销但额度未恢复", account.ID)
	return false
}

// gate returns the reason a switch must not happen, or "" when clear. All
// gates read history.jsonl so restarts do not reset the protections.
func (a *AutoSwitcher) gate(kind, active string, exhausted []*WindowQuota) string {
	now := a.now()
	history := a.Pool.History(kind, 200)
	autoSwitches := 0
	awayFromSource := 0
	for _, record := range history {
		if !record.OK {
			continue
		}
		at := time.UnixMilli(record.At)
		if record.Trigger == "auto-quota" {
			if now.Sub(at) < a.Cooldown {
				return "切换冷却中"
			}
			if now.Sub(at) < time.Hour {
				autoSwitches++
			}
			if record.From == active && now.Sub(at) < 24*time.Hour {
				awayFromSource++
			}
		}
	}
	if autoSwitches >= a.MaxPerHour {
		return "本小时自动切换次数已达上限"
	}
	if awayFromSource >= a.MaxSwitchesAwayFrom {
		return "当前账号 24h 内已被自动切走多次，停止继续切走"
	}
	for _, window := range exhausted {
		if window.ResetAt == "" {
			continue
		}
		if resetAt, err := time.Parse(time.RFC3339, window.ResetAt); err == nil {
			if until := resetAt.Sub(now); until > 0 && until <= a.ResetGrace {
				return "额度窗口即将重置（" + window.ResetAt + "），等待重置"
			}
		}
	}
	return ""
}
