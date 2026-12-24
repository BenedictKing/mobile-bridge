package accpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Reset card types as the official endpoints name them.
const (
	ResetCardFiveHour = "FIVE_HOUR"
	ResetCardWeek     = "WEEK"
)

const (
	// zcodeResetKeyTTL is how long an idempotency key whose outcome is unknown
	// is reused, and how long a finished request id is remembered.
	zcodeResetKeyTTL = 10 * time.Minute
	// zcodeResetAutoSpacing keeps automatic use from spending a second card
	// while the official quota has not caught up with the first one.
	zcodeResetAutoSpacing = 5 * time.Minute
)

// zcodeResetSettle paces the quota reads after a card was used: the official
// numbers may lag the reset by a moment.
var zcodeResetSettle = []time.Duration{0, 750 * time.Millisecond, 1500 * time.Millisecond}

var resetRequestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9-]{8,64}$`)

// zcodeResetLedger serializes card use (automatic and manual) and remembers
// what must not be spent twice. It lives in memory: after a restart the fresh
// quota read before every use is what protects the cards.
type zcodeResetLedger struct {
	mu sync.Mutex
	// pending holds, per account and card type, the key of a request whose
	// outcome is unknown.
	pending map[string]zcodeResetAttempt
	// done holds finished client request ids.
	done map[string]time.Time
	// spentAt is when an account's last card was used.
	spentAt map[string]time.Time
}

type zcodeResetAttempt struct {
	key string
	at  time.Time
}

func (l *zcodeResetLedger) pendingKey(acc, resetType string, now time.Time) string {
	attempt, ok := l.pending[acc+"/"+resetType]
	if !ok || now.Sub(attempt.at) >= zcodeResetKeyTTL {
		return ""
	}
	return attempt.key
}

func (l *zcodeResetLedger) settle(acc, resetType string, now time.Time, spent bool) {
	delete(l.pending, acc+"/"+resetType)
	if spent {
		if l.spentAt == nil {
			l.spentAt = map[string]time.Time{}
		}
		l.spentAt[acc] = now
	}
}

func (l *zcodeResetLedger) finish(requestID string, now time.Time) {
	if l.done == nil {
		l.done = map[string]time.Time{}
	}
	for id, at := range l.done {
		if now.Sub(at) >= zcodeResetKeyTTL {
			delete(l.done, id)
		}
	}
	l.done[requestID] = now
}

func (l *zcodeResetLedger) finished(requestID string, now time.Time) bool {
	at, ok := l.done[requestID]
	return ok && now.Sub(at) < zcodeResetKeyTTL
}

// spentRecently reports whether a card of acc was used too recently for
// automatic use to spend another one.
func (l *zcodeResetLedger) spentRecently(acc string, now time.Time) bool {
	at, ok := l.spentAt[acc]
	return ok && now.Sub(at) < zcodeResetAutoSpacing
}

// errZcodeResetUnclear marks a /use call that may or may not have consumed a
// card: the request or its answer got lost, or the server failed midway.
type errZcodeResetUnclear struct{ cause error }

func (e *errZcodeResetUnclear) Error() string { return e.cause.Error() }
func (e *errZcodeResetUnclear) Unwrap() error { return e.cause }

// useZcodeResetCard spends one card of resetType and reports whether the
// server consumed it. Repeating a call with the same key never spends twice.
func useZcodeResetCard(ctx context.Context, acc *Account, resetType, key string) (bool, error) {
	auth := zcodeResetAuthorization(acc)
	if auth == nil {
		return false, errors.New("账号快照缺少重置卡所需的 token")
	}
	body, err := json.Marshal(map[string]string{"idempotency_key": key, "reset_type": resetType})
	if err != nil {
		return false, err
	}
	response, err := zcodeResetCall(ctx, http.MethodPost, zcodeResetBaseURL+"/use", auth, body)
	switch {
	case err != nil:
		return false, &errZcodeResetUnclear{cause: err}
	case response.parsed && response.code == zcodeOpportunityCodeDependencyFailed:
		return false, &errZcodeResetUnclear{cause: errors.New(response.msg)}
	case response.parsed && response.code != 0:
		return false, errors.New(response.msg)
	case response.status >= 500:
		return false, &errZcodeResetUnclear{cause: errors.New(response.preview)}
	case response.status < 200 || response.status >= 300:
		return false, errors.New(response.preview)
	case !response.parsed:
		return false, &errZcodeResetUnclear{cause: errors.New("重置卡接口响应不是有效 JSON")}
	}
	used, _ := response.data["used"].(bool)
	return used, nil
}

// spendZcodeResetCard uses one card under the ledger, whose lock the caller
// holds. A request whose outcome is still unknown keeps its key, whoever
// started it.
func (m *Manager) spendZcodeResetCard(ctx context.Context, acc *Account, resetType, key string) (bool, error) {
	now := m.now()
	if pending := m.resets.pendingKey(acc.ID, resetType, now); pending != "" {
		key = pending
	}
	used, err := useZcodeResetCard(ctx, acc, resetType, key)
	var unclear *errZcodeResetUnclear
	if errors.As(err, &unclear) {
		if m.resets.pending == nil {
			m.resets.pending = map[string]zcodeResetAttempt{}
		}
		m.resets.pending[acc.ID+"/"+resetType] = zcodeResetAttempt{key: key, at: now}
		return false, err
	}
	m.resets.settle(acc.ID, resetType, now, used)
	return used, err
}

// refreshAfterZcodeReset re-reads the quota until restored holds, and returns
// the last account state read (nil when every read failed).
func (m *Manager) refreshAfterZcodeReset(ctx context.Context, id string, restored func(*Quota) bool) (*Account, bool) {
	var last *Account
	for _, delay := range zcodeResetSettle {
		if delay > 0 && sleepCtx(ctx, delay) != nil {
			break
		}
		acc, err := m.RefreshQuota(ctx, "zcode", id)
		if err != nil || acc == nil || acc.Quota == nil {
			continue
		}
		last = acc
		if restored(acc.Quota) {
			return acc, true
		}
	}
	return last, false
}

// Outcomes of a manual reset.
const (
	ResetCardOutcomeUsed    = "used"
	ResetCardOutcomeNothing = "nothingToReset"
)

// ResetCardResult is what a manual reset did. Refreshed is false when the
// official quota has not shown the reset yet.
type ResetCardResult struct {
	Outcome   string
	Refreshed bool
}

func zcodeResetTarget(quota *Quota, resetType string) *WindowQuota {
	if quota == nil {
		return nil
	}
	if resetType == ResetCardWeek {
		return quota.Weekly
	}
	return zcodeTokenWindow(quota.Limits)
}

// UseResetCard spends one held card on the user's request, for the current or
// a backup account. The quota is read first, so a window that is already
// restored — by a lost earlier answer, automatic use or another device — never
// costs a card. requestID is the official idempotency key.
func (m *Manager) UseResetCard(ctx context.Context, kind, id, resetType, requestID string) (*ResetCardResult, error) {
	if kind != "zcode" {
		return nil, errors.New("该 Agent 没有重置卡")
	}
	if resetType != ResetCardFiveHour && resetType != ResetCardWeek {
		return nil, errors.New("重置卡类型无效")
	}
	if !resetRequestIDPattern.MatchString(requestID) {
		return nil, errors.New("重置请求标识无效")
	}
	// A phone that disconnects must not cut the request off halfway.
	ctx = context.WithoutCancel(ctx)
	m.resets.mu.Lock()
	defer m.resets.mu.Unlock()
	if m.resets.finished(requestID, m.now()) {
		return &ResetCardResult{Outcome: ResetCardOutcomeUsed, Refreshed: true}, nil
	}
	acc, err := m.RefreshQuota(ctx, kind, id)
	if err != nil {
		return nil, fmt.Errorf("读取额度失败，没有使用重置卡：%w", err)
	}
	window := zcodeResetTarget(acc.Quota, resetType)
	if window == nil || window.Limit <= 0 {
		if resetType == ResetCardWeek {
			return nil, errors.New("该套餐没有周额度，没有使用重置卡")
		}
		return nil, errors.New("没有读到 5 小时额度，没有使用重置卡")
	}
	pending := m.resets.pendingKey(id, resetType, m.now()) != ""
	if window.Used <= 0 {
		if pending {
			// The request whose answer got lost did go through.
			m.resets.settle(id, resetType, m.now(), true)
			m.resets.finish(requestID, m.now())
			return &ResetCardResult{Outcome: ResetCardOutcomeUsed, Refreshed: true}, nil
		}
		return &ResetCardResult{Outcome: ResetCardOutcomeNothing, Refreshed: true}, nil
	}
	// The last card may be gone because of the lost request itself; its key
	// still has to be answered.
	if !pending {
		cards := acc.Quota.ResetCredits
		if cards == nil {
			return nil, errors.New("没有读到持有的重置卡，请刷新后重试")
		}
		if (resetType == ResetCardFiveHour && cards.FiveHourCards < 1) || (resetType == ResetCardWeek && cards.WeekCards < 1) {
			return nil, errors.New("当前没有可用重置卡")
		}
	}
	used, err := m.spendZcodeResetCard(ctx, acc, resetType, requestID)
	if err != nil {
		log.Printf("账号池: zcode 账号 %s 手动使用重置卡失败（%s）：%v", id, resetType, err)
		var unclear *errZcodeResetUnclear
		if errors.As(err, &unclear) {
			return nil, fmt.Errorf("重置结果不明，请稍后重试，重试不会多用一张卡：%w", err)
		}
		return nil, fmt.Errorf("官方拒绝了这次重置：%w", err)
	}
	if !used {
		return nil, errors.New("官方没有使用重置卡，请刷新后重试")
	}
	m.resets.finish(requestID, m.now())
	log.Printf("账号池: zcode 账号 %s 手动使用重置卡（%s）", id, resetType)
	before := window.Used
	_, refreshed := m.refreshAfterZcodeReset(ctx, id, func(quota *Quota) bool {
		current := zcodeResetTarget(quota, resetType)
		return current != nil && current.Used < before
	})
	return &ResetCardResult{Outcome: ResetCardOutcomeUsed, Refreshed: refreshed}, nil
}
