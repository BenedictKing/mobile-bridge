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

// Python 的 outcome 本身没有目标。已有回执与仍待发的 completion 记录
// 都能证明原收件人，包括在升级前已经被替换的目标。
func historicalTargets(deliveries, completions, config *jsoncompat.Object) map[string][]string {
	index := make(map[string][]string)
	legacyNtfy := make(map[string]bool)
	for _, key := range deliveries.Keys() {
		target, digest, ok := splitDeliveryKey(key)
		if ok {
			index[digest] = append(index[digest], target)
		} else if len(key) == 64 {
			legacyNtfy[key] = true
		}
	}
	for _, key := range completions.Keys() {
		var identity []string
		if json.Unmarshal([]byte(key), &identity) != nil {
			continue
		}
		// 最早的 ntfy-only completion 键只有 [host, id]。
		var target string
		switch len(identity) {
		case 3:
			target = identity[2]
			if !validOutcomeTarget(target) {
				continue
			}
		case 2: // 首轮汇总所有带地址的记录后，再绑定裸键。
		default:
			continue
		}
		record := objectOf(completions.MustGet(key))
		if record == nil {
			continue
		}
		if pending, ok := record.MustGet("pending").(*jsoncompat.Array); ok {
			for _, value := range pending.Items {
				if event, ok := value.(string); ok {
					digest := completionDigest(identity[0], identity[1], event)
					if target == "" {
						legacyNtfy[digest] = true
					} else {
						index[digest] = append(index[digest], target)
					}
				}
			}
		}
	}
	topic, _ := config.MustGet("topic").(string)
	ntfy, _ := Destination(config, "ntfy")
	for digest := range legacyNtfy {
		targets := index[digest]
		hasNtfy := slices.ContainsFunc(targets, func(t string) bool { return strings.HasPrefix(t, "ntfy:") })
		if topic != "" && !hasNtfy {
			targets = append(targets, ntfy)
		}
		// 即使主题已经移除，裸键仍证明事件曾属于 ntfy。
		index[digest] = targets
	}
	return index
}

func validOutcomeTarget(target string) bool {
	channel, hash, ok := strings.Cut(target, ":")
	if !ok || (channel != "ntfy" && channel != "bark") || len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func splitDeliveryKey(key string) (target, digest string, ok bool) {
	pos := strings.LastIndexByte(key, ':')
	if pos < 0 || len(key)-pos-1 != 64 || !validOutcomeTarget(key[:pos]) {
		return "", "", false
	}
	return key[:pos], key[pos+1:], true
}

func (l *OutcomeLedger) prepare(rows, deliveries, channels, config, policies *jsoncompat.Object, now time.Time) ([]completionFact, bool, error) {
	var facts []completionFact
	var history map[string][]string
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
			oldTargets, known := history[f.digest]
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
