package accpool

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// ZCode issues 5-hour reset cards only when a client asks: GET /status
// reports the cards already granted, POST /opportunity makes the server run
// one eligibility check (off-peak window, 5-hour usage over its threshold,
// daily issue count). The poller therefore asks on its own cadence while an
// account is past the request threshold, instead of depending on the desktop
// client being open. Holding a card does not matter: the official conditions
// do not mention it and the desktop client asks all the same.

const (
	// zcodeOpportunityMinRetry keeps a denied ask from following the server's
	// next_try_at too closely; zcodeOpportunityCooldown is the default wait
	// after a granted, plainly denied or failed ask.
	zcodeOpportunityMinRetry = 5 * time.Minute
	zcodeOpportunityCooldown = 10 * time.Minute
	// zcodeOpportunitySpacing spaces the asks of different accounts out, so a
	// pool of accounts never fires a burst when the peak window ends.
	zcodeOpportunitySpacing = time.Minute

	// The server's cooldown is only a floor: asks also follow usage, so an
	// account whose quota stands still is not asked again every few minutes.
	// zcodeOpportunityStep is the rise in the Token window's used ratio (after
	// at least zcodeOpportunityStepSpacing) that re-opens asking;
	// zcodeOpportunityIdleSpacing is how long an account waits when
	// its usage does not move. zcodeOpportunityDailyGrants is the number of
	// cards seen granted in one China-local day after which the usage step is
	// dropped and only the idle spacing is left — an estimate, the server's
	// real daily cap is not published.
	zcodeOpportunityStep        = 0.05
	zcodeOpportunityStepSpacing = 5 * time.Minute
	zcodeOpportunityIdleSpacing = time.Hour
	zcodeOpportunityDailyGrants = 2

	// zcodeOpportunityThreshold is the used ratio of the Token window from
	// which a card is asked for. Half is a product decision, not
	// a setting.
	zcodeOpportunityThreshold = 0.5

	// Business codes of /opportunity: 3301 = not granted, retry after
	// next_try_at; 2007 = a server-side dependency failed.
	zcodeOpportunityCodeDenied           = 3301
	zcodeOpportunityCodeDependencyFailed = 2007
)

var zcodeChina = time.FixedZone("UTC+8", 8*60*60)

// zcodeOffPeak reports whether t is outside GLM's peak window for reset-card
// issuance: Monday to Friday, 14:00 inclusive to 18:00 exclusive, China
// Standard Time.
func zcodeOffPeak(t time.Time) bool {
	local := t.In(zcodeChina)
	if weekday := local.Weekday(); weekday < time.Monday || weekday > time.Friday {
		return true
	}
	return local.Hour() < 14 || local.Hour() >= 18
}

// zcodeOpportunityKind decides the next cooldown and whether the idempotency
// key of a failed ask is reused.
type zcodeOpportunityKind int

const (
	zcodeOpportunityGranted zcodeOpportunityKind = iota
	zcodeOpportunityDenied
	zcodeOpportunityTransient
	zcodeOpportunityStable
)

type zcodeOpportunityResult struct {
	kind      zcodeOpportunityKind
	nextTryAt time.Time // denied: the server's retry boundary, zero when absent
	err       error     // for the log; nil for granted and denied
}

// requestZcodeResetOpportunity asks the server for one eligibility check.
// Like the official client it reads the business envelope before the HTTP
// status: 3301 is a plain "not granted" answer even on a 4xx, and only a bare
// 429 without an envelope counts as throttling.
func requestZcodeResetOpportunity(ctx context.Context, acc *Account, idempotencyKey string) zcodeOpportunityResult {
	auth := zcodeResetAuthorization(acc)
	if auth == nil {
		return zcodeOpportunityResult{
			kind: zcodeOpportunityStable,
			err:  errors.New("账号快照缺少重置卡所需的 token"),
		}
	}
	body, err := json.Marshal(map[string]string{"idempotency_key": idempotencyKey})
	if err != nil {
		return zcodeOpportunityResult{kind: zcodeOpportunityStable, err: err}
	}
	response, err := zcodeResetCall(ctx, http.MethodPost, zcodeResetBaseURL+"/opportunity", auth, body)
	if err != nil {
		// Network, timeout or a cancelled poller: the request may not have
		// reached the server, so the same key is safe to retry with.
		return zcodeOpportunityResult{kind: zcodeOpportunityTransient, err: err}
	}
	switch {
	case !response.parsed:
		err = errors.New("重置卡接口响应不是有效 JSON")
	case response.code == zcodeOpportunityCodeDenied:
		denied := zcodeOpportunityResult{kind: zcodeOpportunityDenied}
		if millis := int64Or(response.data["next_try_at"], 0); millis > 0 {
			denied.nextTryAt = time.UnixMilli(millis)
		}
		return denied
	case response.code == zcodeOpportunityCodeDependencyFailed:
		return zcodeOpportunityResult{kind: zcodeOpportunityTransient, err: errors.New(response.msg)}
	case response.code != 0:
		err = errors.New(response.msg)
	case response.status == http.StatusTooManyRequests:
		err = errors.New("请求过于频繁（HTTP 429）")
	case response.status < 200 || response.status >= 300:
		err = errors.New(response.preview)
	case response.data["granted"] != true:
		err = errors.New("重置卡申领响应缺少 granted")
	default:
		return zcodeOpportunityResult{kind: zcodeOpportunityGranted}
	}
	return zcodeOpportunityResult{kind: zcodeOpportunityStable, err: err}
}

// zcodeOpportunitySchedule is the per-account state between /opportunity asks.
// nextAt is the earliest time the server's last reply allows; the pacing
// fields keep asks following usage rather than the clock alone. retryKey is
// reused while retryPending, i.e. until the ask that failed on the way
// (network, 2007) has been answered with the same key.
type zcodeOpportunitySchedule struct {
	nextAt       time.Time
	retryKey     string
	retryPending bool
	// The last ask the server answered, and the Token window's used ratio at
	// that time.
	askedAt   time.Time
	askedUsed float64
	// The held five-hour cards at the last look, so that a rise between looks
	// counts as a grant whoever asked for it; grants belongs to grantsDay.
	held, grants int
	looked       bool
	grantsDay    string
}

// noteGrants records the cards held at this look. The day is China-local, like
// the peak window.
func (s *zcodeOpportunitySchedule) noteGrants(now time.Time, held int) {
	if day := now.In(zcodeChina).Format("2006-01-02"); day != s.grantsDay {
		s.grantsDay, s.grants = day, 0
	}
	if s.looked && held > s.held {
		s.grants += held - s.held
	}
	s.held, s.looked = held, true
}

// pacingDue reports whether the account's own pace allows a new ask since the
// last answered one: another zcodeOpportunityStep of the Token window used
// and at least zcodeOpportunityStepSpacing — or a full zcodeOpportunityIdleSpacing,
// which is all that is left once the day looks capped and what an account
// with static usage falls back to.
func (s *zcodeOpportunitySchedule) pacingDue(now time.Time, used float64) bool {
	if s.askedAt.IsZero() {
		return true
	}
	since := now.Sub(s.askedAt)
	if since >= zcodeOpportunityIdleSpacing {
		return true
	}
	return s.grants < zcodeOpportunityDailyGrants && since >= zcodeOpportunityStepSpacing &&
		// The ratios are integer divisions; the tolerance keeps five points
		// from reading as 0.049999… .
		used-s.askedUsed >= zcodeOpportunityStep-1e-9
}

// zcodeOpportunityTick asks the server for a five-hour reset card when the
// account is past the request threshold and off-peak. It runs after
// every successful poller refresh. reload re-reads the account once a card is
// granted so the snapshot (and the proactive burn) sees it.
func (p *Poller) zcodeOpportunityTick(ctx context.Context, acc *Account, reload func(context.Context) *Account) {
	now := p.Manager.now()
	// Without a card count, grants cannot be told apart; ask once it is back.
	if acc.Status != StatusActive || acc.QuotaError != "" || acc.Quota == nil || acc.Quota.ResetCredits == nil {
		return
	}
	cards := acc.Quota.ResetCredits
	window := zcodeTokenWindow(primaryWindows(acc.Quota))
	if window == nil || window.Limit <= 0 {
		return
	}
	used := float64(window.Used) / float64(window.Limit)
	schedule := p.opportunitySchedule(acc.ID)
	schedule.noteGrants(now, cards.FiveHourCards)
	if !zcodeOffPeak(now) || used < zcodeOpportunityThreshold {
		return
	}
	if now.Before(schedule.nextAt) || (!schedule.retryPending && !schedule.pacingDue(now, used)) {
		return
	}
	if wait := p.opportunityWait(now); wait > 0 {
		// Another account asked just now: bring this backup's next refresh
		// forward to when its turn comes. The current account just waits for
		// its next fast tick.
		p.deferBackup("zcode", acc.ID, now.Add(wait))
		return
	}
	key := schedule.retryKey
	if key == "" {
		key = uuid.NewString()
	}
	result := requestZcodeResetOpportunity(ctx, acc, key)
	if ctx.Err() != nil {
		return // the poller is stopping; leave the schedule as it was
	}
	p.noteOpportunityAsk(now)
	if result.kind == zcodeOpportunityTransient {
		// No answer arrived: the retry keeps its key and its place in line.
		schedule.nextAt = now.Add(zcodeOpportunityMinRetry)
		schedule.retryKey, schedule.retryPending = key, true
		log.Printf("账号池: zcode 账号 %s 闲时申领重置卡失败（稍后重试）：%v", acc.ID, result.err)
		return
	}
	// An answer starts a new pacing baseline.
	schedule.retryKey, schedule.retryPending = "", false
	schedule.askedAt, schedule.askedUsed = now, used
	switch result.kind {
	case zcodeOpportunityGranted:
		schedule.nextAt = now.Add(zcodeOpportunityCooldown)
		log.Printf("账号池: zcode 账号 %s 闲时申领重置卡：官方已发放", acc.ID)
		if granted := reload(ctx); granted != nil && granted.Quota != nil && granted.Quota.ResetCredits != nil {
			schedule.noteGrants(now, granted.Quota.ResetCredits.FiveHourCards)
		}
	case zcodeOpportunityDenied:
		schedule.nextAt = now.Add(zcodeOpportunityCooldown)
		if !result.nextTryAt.IsZero() {
			schedule.nextAt = result.nextTryAt
			if earliest := now.Add(zcodeOpportunityMinRetry); earliest.After(schedule.nextAt) {
				schedule.nextAt = earliest
			}
		}
		log.Printf("账号池: zcode 账号 %s 闲时申领重置卡：官方未发放，%s 再试",
			acc.ID, schedule.nextAt.In(zcodeChina).Format("15:04"))
	default:
		schedule.nextAt = now.Add(zcodeOpportunityCooldown)
		log.Printf("账号池: zcode 账号 %s 闲时申领重置卡失败：%v", acc.ID, result.err)
	}
}

func (p *Poller) opportunitySchedule(id string) *zcodeOpportunitySchedule {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.opportunity == nil {
		p.opportunity = map[string]*zcodeOpportunitySchedule{}
	}
	schedule := p.opportunity[id]
	if schedule == nil {
		schedule = &zcodeOpportunitySchedule{}
		p.opportunity[id] = schedule
	}
	return schedule
}

// opportunityWait reports how long the account must wait before it may ask
// so that asks for different accounts stay zcodeOpportunitySpacing apart.
func (p *Poller) opportunityWait(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.opportunityAskedAt.IsZero() {
		return 0
	}
	return max(zcodeOpportunitySpacing-now.Sub(p.opportunityAskedAt), 0)
}

func (p *Poller) noteOpportunityAsk(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opportunityAskedAt = now
}
