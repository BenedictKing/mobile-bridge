package accpool

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ZcodePlan is what an account card shows about the Coding Plan next to its
// level: the plan generation and when the subscription renews or ends.
type ZcodePlan struct {
	Version      string `json:"version,omitempty"`
	BillingCycle string `json:"billingCycle,omitempty"`
	// Dates are YYYY-MM-DD in China Standard Time; at most one is set.
	RenewDate  string `json:"renewDate,omitempty"`
	ExpireDate string `json:"expireDate,omitempty"`
	// NextCheckAt is when the subscription may be queried again (Unix ms).
	NextCheckAt int64 `json:"nextCheckAt,omitempty"`
}

// ZcodeStartPlan is the Start Plan (ZCode's free 体验套餐) an account holds
// next to its Coding Plan: the free trial is an entitlement of its own,
// metered per model bucket by billing/balance. It never gates switching —
// the subscription's windows do that — so the card lists it as a side
// reading.
type ZcodeStartPlan struct {
	LevelName string         `json:"levelName,omitempty"`
	Limits    []*WindowQuota `json:"limits"`
}

const (
	zcodeSubscriptionPath    = "/api/biz/subscription/list"
	zcodeSubscriptionEvery   = time.Hour
	zcodeSubscriptionRetry   = 10 * time.Minute
	zcodeSubscriptionTimeout = 5 * time.Second
)

// zcodePlanVersion tells the plan generation from the windows it meters: V3
// counts credits, V2 counts tokens with a weekly limit, V1 has the five-hour
// window alone. The quota endpoints do not name the version.
func zcodePlanVersion(quota *Quota) string {
	window := zcodeTokenWindow(quota.Limits)
	switch {
	case window == nil:
		return ""
	case window.Name == zcodeCreditWindowName:
		return "V3"
	case quota.Weekly != nil:
		return "V2"
	case window.WindowDuration != nil:
		return "V1"
	}
	return "" // rows without a unit: a weekly window could be hiding in them
}

// refreshZcodePlan returns the plan for a freshly read quota, asking for the
// subscription only when the last answer is due or the plan changed. A failed
// query keeps the last known dates of the same plan.
func (m *Manager) refreshZcodePlan(ctx context.Context, previous *ZcodePlan, previousLevel string, quota *Quota) *ZcodePlan {
	if quota.monitorURL == "" {
		return nil // no Coding Plan answered: a Start Plan alone has no subscription
	}
	version, now := zcodePlanVersion(quota), m.now()
	same := previous != nil && previous.Version == version && previousLevel == quota.LevelName
	if same && now.UnixMilli() < previous.NextCheckAt {
		return previous
	}
	ctx, cancel := context.WithTimeout(ctx, zcodeSubscriptionTimeout)
	defer cancel()
	plan, err := fetchZcodeSubscription(ctx, quota.monitorURL, quota.monitorToken)
	if err != nil {
		plan = &ZcodePlan{}
		if same {
			*plan = *previous
		}
		plan.NextCheckAt = now.Add(zcodeSubscriptionRetry).UnixMilli()
	} else {
		plan.NextCheckAt = now.Add(zcodeSubscriptionEvery).UnixMilli()
	}
	plan.Version = version
	return plan
}

// fetchZcodeSubscription reads the current personal Coding Plan subscription
// from the host that answered the quota query, with the token it accepted. An
// account without one yields an empty plan.
func fetchZcodeSubscription(ctx context.Context, monitorURL, token string) (*ZcodePlan, error) {
	endpoint, err := url.Parse(monitorURL)
	if err != nil {
		return nil, err
	}
	endpoint.Path, endpoint.RawQuery = zcodeSubscriptionPath, ""
	body, _, err := zcodeGet(ctx, endpoint.String(), token, false, "")
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Code    any              `json:"code"`
		Success *bool            `json:"success"`
		Data    []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil, errors.New("订阅响应不是有效 JSON")
	}
	code := int64Or(envelope.Code, 0)
	if (code != 0 && code != 200) || (envelope.Success != nil && !*envelope.Success) || envelope.Data == nil {
		return nil, errors.New("订阅查询失败")
	}
	for _, row := range envelope.Data {
		name := strings.ToLower(stringValue(row, "productId") + " " + stringValue(row, "productName"))
		if !strings.Contains(name, "coding") || stringValue(row, "status") != "VALID" || row["inCurrentPeriod"] != true {
			continue
		}
		plan := &ZcodePlan{BillingCycle: strings.ToLower(stringValue(row, "billingCycle"))}
		next := zcodePlanDate(stringValue(row, "nextRenewTime"))
		if renew := row["autoRenew"]; next != "" && (renew == true || renew == float64(1)) {
			plan.RenewDate = next
		} else if next != "" {
			plan.ExpireDate = next
		} else {
			plan.ExpireDate = zcodePlanDate(stringValue(row, "valid"))
		}
		return plan, nil
	}
	return &ZcodePlan{}, nil
}

var zcodePlanDatePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)

// zcodePlanDate picks the last date out of a time or a "from - to" period.
// Times come as China-local text; one with an explicit zone is converted.
func zcodePlanDate(value string) string {
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at.In(zcodeChina).Format("2006-01-02")
	}
	dates := zcodePlanDatePattern.FindAllString(value, -1)
	if len(dates) == 0 {
		return ""
	}
	return dates[len(dates)-1]
}
