package notifications

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type PolicyManager struct{ DataDir string }

// HTTP handlers create managers per request. Serialize read-modify-write
// across those managers, including readers of the in-place policy file.
var policyMu sync.RWMutex

func NewPolicyManager(dataDir string) *PolicyManager { return &PolicyManager{DataDir: dataDir} }
func (m *PolicyManager) path() string                { return filepath.Join(m.DataDir, "notification-policies.json") }

// Snapshot exposes the merged policy document (defaults overlaid with the
// stored file) for read-side filters like the mobile inbox.
func (m *PolicyManager) Snapshot() *jsoncompat.Object {
	policies, err := m.ReadSnapshot()
	if err != nil {
		// Read-only activity projections cannot authorize alerts on a failed read.
		return jsoncompat.NewObject()
	}
	return policies
}

func (m *PolicyManager) ReadSnapshot() (*jsoncompat.Object, error) {
	policyMu.RLock()
	defer policyMu.RUnlock()
	policies, watches, err := m.read()
	if err != nil {
		return nil, err
	}
	applyLegacyWatches(policies, watches)
	return policies, nil
}

func (m *PolicyManager) read() (*jsoncompat.Object, []legacyWatch, error) {
	result, err := readNotificationObject(m.path())
	if err != nil {
		return nil, nil, err
	}
	if _, ok := result.MustGet("requests").(bool); !ok {
		result.Set("requests", true)
	}
	if _, ok := result.MustGet("completion").(bool); !ok {
		result.Set("completion", false)
	}
	if _, ok := result.MustGet("chats").(*jsoncompat.Object); !ok {
		result.Set("chats", jsoncompat.NewObject())
	}
	watches, err := readLegacyWatches(filepath.Join(m.DataDir, "notification-watches.json"))
	return result, watches, err
}

type legacyWatch struct {
	key        string
	completion bool
}

func readLegacyWatches(path string) ([]legacyWatch, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	rows, ok := value.(*jsoncompat.Array)
	if !ok {
		return nil, fmt.Errorf("%s 顶层必须是数组", path)
	}
	watches := make([]legacyWatch, 0, len(rows.Items))
	for i, item := range rows.Items {
		row, ok := item.(*jsoncompat.Object)
		if !ok {
			return nil, fmt.Errorf("%s[%d] 必须是对象", path, i)
		}
		host, _ := row.MustGet("host").(string)
		id, _ := row.MustGet("id").(string)
		if host == "" || id == "" || strings.Contains(id, "|") {
			return nil, fmt.Errorf("%s[%d] 聊天标识无效", path, i)
		}
		flag, present := row.Get("notifyOnCompletion")
		completion, ok := flag.(bool)
		if present && !ok {
			return nil, fmt.Errorf("%s[%d].notifyOnCompletion 必须是布尔值", path, i)
		}
		watches = append(watches, legacyWatch{key: host + "|" + id, completion: completion})
	}
	return watches, nil
}

// Fill only absent choices in the read view. An explicit "inherit" survives,
// and for duplicate watches the first matching Python row supplies both defaults.
func applyLegacyWatches(policies *jsoncompat.Object, watches []legacyWatch) {
	chats := policies.MustGet("chats").(*jsoncompat.Object)
	for _, watch := range watches {
		choices, _ := chats.MustGet(watch.key).(*jsoncompat.Object)
		if choices == nil {
			choices = jsoncompat.NewObject()
			chats.Set(watch.key, choices)
		}
		if _, exists := choices.Get("requests"); !exists {
			choices.Set("requests", true)
		}
		if _, exists := choices.Get("completion"); !exists {
			choices.Set("completion", watch.completion)
		}
	}
}

func (m *PolicyManager) save(value *jsoncompat.Object) error {
	if err := os.MkdirAll(m.DataDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(m.path(), append(jsoncompat.EncodePythonIndent2(value), '\n'), 0o600)
}
func (m *PolicyManager) Defaults(value *jsoncompat.Object) (*jsoncompat.Object, error) {
	policyMu.Lock()
	defer policyMu.Unlock()
	policies, _, readErr := m.read()
	if readErr != nil {
		return nil, readErr
	}
	if value != nil {
		for _, key := range []string{"requests", "completion"} {
			flag, ok := value.MustGet(key).(bool)
			if !ok {
				return nil, errors.New("通知开关格式不正确")
			}
			policies.Set(key, flag)
		}
		if err := m.save(policies); err != nil {
			return nil, err
		}
	}
	result := jsoncompat.NewObject()
	result.Set("requests", policies.MustGet("requests"))
	result.Set("completion", policies.MustGet("completion"))
	return result, nil
}
func (m *PolicyManager) Chat(host, id string, value *jsoncompat.Object) (*jsoncompat.Object, error) {
	if host == "" || id == "" {
		return nil, errors.New("通知监控操作格式不正确")
	}
	policyMu.Lock()
	defer policyMu.Unlock()
	policies, watches, readErr := m.read()
	if readErr != nil {
		return nil, readErr
	}
	chats := policies.MustGet("chats").(*jsoncompat.Object)
	key := host + "|" + id
	if value != nil {
		choices, _ := chats.MustGet(key).(*jsoncompat.Object)
		if choices == nil {
			choices = jsoncompat.NewObject()
		}
		for _, key := range []string{"requests", "completion"} {
			choice, ok := value.MustGet(key).(string)
			if !ok || choice != "inherit" && choice != "on" && choice != "off" {
				return nil, errors.New("聊天通知设置格式不正确")
			}
			choices.Set(key, choice)
		}
		chats.Set(key, choices)
		if err := m.save(policies); err != nil {
			return nil, err
		}
	}
	applyLegacyWatches(policies, watches)
	choices, _ := chats.MustGet(key).(*jsoncompat.Object)
	requests, completion := effective(policies, choices)
	result := jsoncompat.NewObject()
	result.Set("available", len(Channels(ReadSettings(m.DataDir)).Keys()) > 0)
	result.Set("watching", requests || completion)
	result.Set("notifyOnRequest", requests)
	result.Set("notifyOnCompletion", completion)
	result.Set("requests", policyChoice(choices, "requests"))
	result.Set("completion", policyChoice(choices, "completion"))
	return result, nil
}

// Effective resolves one chat's request/completion switches from a Snapshot:
// a per-chat on/off overrides the global default, inherit (or no row) follows it.
func Effective(policies *jsoncompat.Object, host, id string) (requests, completion bool) {
	var choices *jsoncompat.Object
	if chats, _ := policies.MustGet("chats").(*jsoncompat.Object); chats != nil {
		choices, _ = chats.MustGet(host + "|" + id).(*jsoncompat.Object)
	}
	return effective(policies, choices)
}

func effective(policies, choices *jsoncompat.Object) (requests, completion bool) {
	resolve := func(key string) bool {
		switch policyChoice(choices, key) {
		case "on":
			return true
		case "off":
			return false
		}
		flag, _ := policies.MustGet(key).(bool)
		return flag
	}
	return resolve("requests"), resolve("completion")
}

func policyChoice(choices *jsoncompat.Object, key string) string {
	if choices != nil {
		switch choices.MustGet(key) {
		case "on", true:
			return "on"
		case "off", false:
			return "off"
		}
	}
	return "inherit"
}

// MobileFilter binds one read of the chat policies to one inbox or push pass.
func MobileFilter(policies *jsoncompat.Object) func(*MobileEvent) bool {
	return func(event *MobileEvent) bool {
		requests, completion := Effective(policies, event.Host, event.ThreadID)
		if event.Kind == "completion" {
			return completion
		}
		return requests
	}
}
