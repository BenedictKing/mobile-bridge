package notifications

import (
	"errors"
	"os"
	"path/filepath"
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
	return m.read()
}

func (m *PolicyManager) read() (*jsoncompat.Object, error) {
	result, err := readNotificationObject(m.path())
	if err != nil {
		result = jsoncompat.NewObject()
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
	return result, err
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
	policies, readErr := m.read()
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
	policies, readErr := m.read()
	if readErr != nil {
		return nil, readErr
	}
	chats := policies.MustGet("chats").(*jsoncompat.Object)
	key := host + "|" + id
	choices, _ := chats.MustGet(key).(*jsoncompat.Object)
	if choices == nil {
		choices = jsoncompat.NewObject()
	}
	if value != nil {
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
