package notifications

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const outcomeRetention = 7 * 24 * time.Hour

// OutcomeLedger 的唯一生产调用方是网关的旧账本补发循环。
type OutcomeLedger struct {
	dataDir      string
	FallbackBase func() string
	AgentLabel   func(host, threadID string) string

	// 原地保存失败后，下一轮先补存，再读取新配置或开始投递。
	unsavedOutcomes   *jsoncompat.Object
	unsavedDeliveries *jsoncompat.Object
}

func NewOutcomeLedger(dataDir string) *OutcomeLedger {
	return &OutcomeLedger{dataDir: dataDir}
}

func (l *OutcomeLedger) StartPublisher(ctx context.Context, interval time.Duration, publisher *Publisher) <-chan struct{} {
	if interval <= 0 {
		interval = time.Minute
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if err := l.flushPending(); err != nil {
				log.Printf("关停时保存旧版完成通知账本失败: %v", err)
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := l.reconcile(ctx, time.Now(), publisher); err != nil {
				log.Printf("旧版完成通知对账失败（下轮重试）: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (l *OutcomeLedger) read(name string) (*jsoncompat.Object, error) {
	return readNotificationObject(filepath.Join(l.dataDir, name))
}

func (l *OutcomeLedger) write(name string, rows *jsoncompat.Object) error {
	return os.WriteFile(filepath.Join(l.dataDir, name), append(jsoncompat.EncodePythonIndent2(rows), '\n'), 0o600)
}

const (
	outcomeFile  = "notification-outcomes.json"
	deliveryFile = "notification-delivery.json"
)

func (l *OutcomeLedger) saveOutcomes(rows *jsoncompat.Object) error {
	l.unsavedOutcomes = rows
	if err := l.write(outcomeFile, rows); err != nil {
		return err
	}
	l.unsavedOutcomes = nil
	return nil
}

func (l *OutcomeLedger) saveDeliveries(deliveries *jsoncompat.Object) error {
	l.unsavedDeliveries = deliveries
	if err := l.write(deliveryFile, deliveries); err != nil {
		return err
	}
	l.unsavedDeliveries = nil
	return nil
}

func (l *OutcomeLedger) flushPending() error {
	if l.unsavedDeliveries != nil {
		// 原地写入也可能在截断之后失败。用本轮已读的完整账本恢复异类行与回执。
		if err := l.saveDeliveries(l.unsavedDeliveries); err != nil {
			return err
		}
	}
	if l.unsavedOutcomes != nil {
		return l.saveOutcomes(l.unsavedOutcomes)
	}
	return nil
}

func (l *OutcomeLedger) reconcile(ctx context.Context, now time.Time, publisher *Publisher) error {
	if err := l.flushPending(); err != nil {
		return err
	}
	rows, err := l.read(outcomeFile)
	if err != nil || rows.Len() == 0 {
		return err
	}
	config, err := ReadSettingsChecked(l.dataDir)
	if err != nil {
		return err
	}
	policies, err := NewPolicyManager(l.dataDir).ReadSnapshot()
	if err != nil {
		return err
	}
	deliveries, err := l.read(deliveryFile)
	if err != nil {
		return err
	}

	channels := Channels(config)
	facts, changed, err := l.prepare(rows, deliveries, channels, config, policies, now)
	if err != nil {
		return err
	}
	// 为整批旧事实先保存原收件人。即使在两条事实或两个通道之间重启，
	// 换 topic、Device Key 或新增通道也不会把旧事实转发给新收件人。
	if changed {
		if err := l.saveOutcomes(rows); err != nil {
			return err
		}
	}

	stamp := unixFraction(now)
	for _, fact := range facts {
		for _, channel := range channels.Keys() {
			target := channels.MustGet(channel).(string)
			if !slices.Contains(fact.targets, target) {
				continue
			}
			key := target + ":" + fact.digest
			receipt, err := fact.receipt(deliveries, target)
			if err != nil {
				return err
			}
			if receipt != nil && (receipt.MustGet("delivered") == true || seconds(receipt.MustGet("next")) > stamp) {
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			// 上一个外部请求期间用户可能关闭提醒、换收件人或隐藏标题。
			current, err := ReadSettingsChecked(l.dataDir)
			if err != nil {
				return err
			}
			active, err := NewPolicyManager(l.dataDir).ReadSnapshot()
			if err != nil {
				return err
			}
			if _, enabled := Effective(active, fact.host, fact.id); !enabled {
				rows.Delete(fact.key)
				if err := l.saveOutcomes(rows); err != nil {
					return err
				}
				break
			}
			if Channels(current).MustGet(channel) != target {
				continue
			}
			title, body, click := l.message(current, fact)
			if ctx.Err() != nil {
				return nil
			}
			sendErr := publisher.Publish(current, channel, title, body, click)
			result := jsoncompat.NewObject()
			result.Set("delivered", sendErr == nil)
			result.Set("time", jsonSeconds(stamp))
			if sendErr != nil {
				attempts := 1
				if receipt != nil {
					attempts += int(numberValue(receipt.MustGet("attempts")))
				}
				result.Set("attempts", attempts)
				result.Set("next", jsonSeconds(stamp+runNotifyBackoff("completion", attempts).Seconds()))
			}
			deliveries.Set(key, result)
			if err := l.saveDeliveries(deliveries); err != nil {
				return err
			}
		}
	}
	changed = false
	for _, fact := range facts {
		if fact.settled(config, deliveries) {
			rows.Delete(fact.key)
			changed = true
		}
	}
	if changed {
		return l.saveOutcomes(rows)
	}
	return nil
}

func (l *OutcomeLedger) message(config *jsoncompat.Object, fact completionFact) (title, body, click string) {
	label := "Codex"
	if l.AgentLabel != nil {
		if agent := l.AgentLabel(fact.host, fact.id); agent != "" {
			label = agent
		}
	}
	body = "有 1 次运行已完成，请打开聊天查看。"
	if config.MustGet("includeTitle") == true {
		chat := []rune(fact.title)
		if len(chat) == 0 {
			chat = []rune("聊天")
		}
		body = string(chat[:min(len(chat), 120)]) + "\n" + body
	}
	base, _ := config.MustGet("clickBase").(string)
	if base == "" && l.FallbackBase != nil {
		base = l.FallbackBase()
	}
	if base != "" {
		quote := func(value string) string { return strings.ReplaceAll(url.QueryEscape(value), "+", "%20") }
		click = strings.TrimRight(base, "/") + "/#" + quote(fact.id) + "~" + quote(fact.host)
	}
	return label + " 运行已完成", body, click
}

func unixFraction(t time.Time) float64 {
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

func seconds(value any) float64 {
	n, _ := value.(json.Number)
	v, _ := n.Float64()
	return v
}

func jsonSeconds(v float64) json.Number {
	return json.Number(strconv.FormatFloat(v, 'f', -1, 64))
}

func numberValue(value any) int64 {
	switch number := value.(type) {
	case json.Number:
		parsed, _ := number.Int64()
		return parsed
	case int64:
		return number
	case int:
		return int64(number)
	default:
		return 0
	}
}
