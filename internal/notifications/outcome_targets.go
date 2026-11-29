package notifications

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type completionFact struct {
	key, host, id, event, title, digest string
	targets                             []string
}

func completionDigest(host, id, event string) string {
	identity := &jsoncompat.Array{Items: []any{host, id, event, "completion"}}
	sum := sha256.Sum256(jsoncompat.EncodePythonDefault(identity))
	return hex.EncodeToString(sum[:])
}

// Python 的 outcome 不含目标。可定位的坏记录须与从未留下线索的事件区分。
type outcomeHistory struct {
	targets       map[string][]string
	damagedEvents map[string]bool
	damagedChats  map[[2]string]bool
}

func historicalTargets(deliveries, completions, config *jsoncompat.Object) *outcomeHistory {
	history := &outcomeHistory{
		targets:       make(map[string][]string),
		damagedEvents: make(map[string]bool),
		damagedChats:  make(map[[2]string]bool),
	}
	legacyNtfy := make(map[string]bool)
	for _, key := range deliveries.Keys() {
		if len(key) < 64 {
			continue
		}
		digest := key[len(key)-64:]
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		prefix := key[:len(key)-64]
		target, tagged := strings.CutSuffix(prefix, ":")
		validKey := prefix == "" || (tagged && validHistoricalTarget(target))
		switch {
		case !validKey || digest != strings.ToLower(digest) || !validHistoricalReceipt(deliveries.MustGet(key)):
			history.damagedEvents[strings.ToLower(digest)] = true
		case prefix == "":
			legacyNtfy[digest] = true
		default:
			history.targets[digest] = append(history.targets[digest], target)
		}
	}
	for _, key := range completions.Keys() {
		chat, target, valid := pendingIdentity(key)
		if chat == [2]string{} {
			continue
		}
		record := objectOf(completions.MustGet(key))
		var pending *jsoncompat.Array
		if record != nil {
			pending, _ = record.MustGet("pending").(*jsoncompat.Array)
		}
		if pending == nil {
			history.damagedChats[chat] = true
			continue
		}
		for _, value := range pending.Items {
			event, ok := value.(string)
			if !ok || event == "" {
				history.damagedChats[chat] = true
				break
			}
			digest := completionDigest(chat[0], chat[1], event)
			switch {
			case !valid:
				history.damagedEvents[digest] = true
			case target == "":
				legacyNtfy[digest] = true
			default:
				history.targets[digest] = append(history.targets[digest], target)
			}
		}
	}
	topic, _ := config.MustGet("topic").(string)
	ntfy, _ := Destination(config, "ntfy")
	for digest := range legacyNtfy {
		targets := history.targets[digest]
		hasNtfy := slices.ContainsFunc(targets, func(t string) bool { return strings.HasPrefix(t, "ntfy:") })
		if topic != "" && !hasNtfy {
			targets = append(targets, ntfy)
		}
		// 即使主题已经移除，裸键仍证明事件曾属于 ntfy。
		history.targets[digest] = targets
	}
	return history
}

// 即使目标字段损坏，仍可通过完整的前两个 JSON 字符串确定聊天。
func pendingIdentity(key string) (chat [2]string, target string, valid bool) {
	d := json.NewDecoder(strings.NewReader(key))
	if start, _ := d.Token(); start != json.Delim('[') {
		return [2]string{}, "", false
	}
	for i := range chat {
		if err := d.Decode(&chat[i]); err != nil || chat[i] == "" {
			return [2]string{}, "", false
		}
	}
	if d.More() {
		if err := d.Decode(&target); err != nil || !validHistoricalTarget(target) {
			return chat, "", false
		}
	}
	end, err := d.Token()
	return chat, target, err == nil && end == json.Delim(']') && strings.TrimSpace(key[d.InputOffset():]) == ""
}

func validHistoricalTarget(target string) bool {
	return validOutcomeTarget(target) && target == strings.ToLower(target)
}

func validHistoricalReceipt(value any) bool {
	row := objectOf(value)
	if row == nil {
		return false
	}
	if _, ok := row.MustGet("delivered").(bool); !ok {
		return false
	}
	for _, field := range []string{"next", "time", "attempts"} {
		if value, present := row.Get(field); present {
			if _, ok := value.(json.Number); !ok {
				return false
			}
		}
	}
	return true
}

func validOutcomeTarget(target string) bool {
	channel, hash, ok := strings.Cut(target, ":")
	if !ok || (channel != "ntfy" && channel != "bark") || len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func (l *OutcomeLedger) prepare(rows, deliveries, channels, config, policies *jsoncompat.Object, now time.Time) ([]completionFact, bool, error) {
	var facts []completionFact
	var history *outcomeHistory
	changed := false
	for _, key := range slices.Clone(rows.Keys()) {
		row := objectOf(rows.MustGet(key))
		if row == nil {
			return nil, false, fmt.Errorf("%s 的行必须是对象", outcomeFile)
		}
		if row.MustGet("kind") != "completion" {
			continue
		}
		f := completionFact{key: key}
		f.host, _ = row.MustGet("host").(string)
		f.id, _ = row.MustGet("id").(string)
		f.event, _ = row.MustGet("event").(string)
		f.title, _ = row.MustGet("title").(string)
		_, enabled := Effective(policies, f.host, f.id)
		at := seconds(row.MustGet("at"))
		if !enabled || f.host == "" || f.id == "" || f.event == "" || at <= 0 || at < unixFraction(now.Add(-outcomeRetention)) {
			rows.Delete(key)
			changed = true
			continue
		}
		f.digest = completionDigest(f.host, f.id, f.event)
		stored, bound := row.Get("targets")
		if bound {
			targets, ok := stored.(*jsoncompat.Array)
			if !ok {
				return nil, false, fmt.Errorf("%s 的目标列表损坏", outcomeFile)
			}
			for _, value := range targets.Items {
				target, _ := value.(string)
				if !validOutcomeTarget(target) {
					return nil, false, fmt.Errorf("%s 的目标标识损坏", outcomeFile)
				}
				f.targets = append(f.targets, target)
			}
		} else {
			if history == nil {
				completions, err := l.read("notification-completions.json")
				if err != nil {
					return nil, false, err
				}
				history = historicalTargets(deliveries, completions, config)
			}
			if history.damagedEvents[f.digest] || history.damagedChats[[2]string{f.host, f.id}] {
				continue
			}
			oldTargets, known := history.targets[f.digest]
			f.targets = slices.Clone(oldTargets)
			// 旧 outcome 若在首次发送前中断，只有当时的配置可供绑定。
			if !known {
				for _, channel := range channels.Keys() {
					f.targets = append(f.targets, channels.MustGet(channel).(string))
				}
				// 所有通道暂时关闭时，仍可认出保留在配置中的旧收件人。
				if channels.Len() == 0 {
					for channel, field := range map[string]string{"ntfy": "topic", "bark": "barkKey"} {
						if address, _ := config.MustGet(field).(string); address != "" {
							target, _ := Destination(config, channel)
							f.targets = append(f.targets, target)
						}
					}
				}
			}
			slices.Sort(f.targets)
			f.targets = slices.Compact(f.targets)
			targets := &jsoncompat.Array{}
			for _, target := range f.targets {
				targets.Items = append(targets.Items, target)
			}
			row.Set("targets", targets)
			changed = true
		}
		facts = append(facts, f)
	}
	return facts, changed, nil
}

func (f completionFact) receipt(deliveries *jsoncompat.Object, target string) (*jsoncompat.Object, error) {
	key := target + ":" + f.digest
	value, ok := deliveries.Get(key)
	if !ok && strings.HasPrefix(target, "ntfy:") {
		value, ok = deliveries.Get(f.digest)
	}
	if !ok {
		return nil, nil
	}
	receipt := objectOf(value)
	if receipt == nil {
		return nil, fmt.Errorf("%s 的完成通知回执必须是对象", deliveryFile)
	}
	return receipt, nil
}

func (f completionFact) settled(config, deliveries *jsoncompat.Object) bool {
	// 首轮没有任何可识别收件人：保留到期，之后新增的通道不能继承它。
	if len(f.targets) == 0 {
		return false
	}
	for _, target := range f.targets {
		channel, _, _ := strings.Cut(target, ":")
		current, _ := Destination(config, channel)
		if current != target {
			continue // 原收件人已被移除或更换。
		}
		receipt, _ := f.receipt(deliveries, target)
		if receipt == nil || receipt.MustGet("delivered") != true {
			return false
		}
	}
	return true
}
