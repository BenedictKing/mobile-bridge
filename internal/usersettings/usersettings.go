// Package usersettings owns the gateway's persisted cross-device user habits
// (dataDir/user-settings.json). Appearance stays in each browser; the values
// here follow the user to every browser and phone that reaches this gateway.
// Storage follows the conventions/jev precedents: ordered JSON, 0600, atomic
// tmp+rename writes.
package usersettings

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// DefaultCompact is the level a bare /compress uses until the user saves one.
const DefaultCompact = "main"

// compactLevels are the levels the settings dialog offers.
var compactLevels = []string{"main", "full", "latest", "bare", "gateway", "gateway-full", "gateway-latest"}

func validCompact(value string) bool {
	for _, level := range compactLevels {
		if level == value {
			return true
		}
	}
	return false
}

// Settings is safe for concurrent HTTP reads and updates.
type Settings struct {
	path           string
	mu             sync.Mutex
	defaultCompact string
	configured     bool
}

func New(path string) *Settings {
	s := &Settings{path: filepath.Clean(path)}
	s.defaultCompact, s.configured = s.load()
	return s
}

// load returns the stored default level and whether the file ever named one.
// Absence, corruption and unknown values fall back to the unsaved default, so
// a broken file never blocks reads.
func (s *Settings) load() (string, bool) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return DefaultCompact, false
	}
	decoded, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return DefaultCompact, false
	}
	object, ok := decoded.(*jsoncompat.Object)
	if !ok {
		return DefaultCompact, false
	}
	level, _ := object.MustGet("defaultCompact").(string)
	if !validCompact(level) {
		return DefaultCompact, false
	}
	return level, true
}

// Public returns the client-safe view: the effective level, and whether the
// user ever saved one (clients use the flag to adopt a legacy browser value).
func (s *Settings) Public() *jsoncompat.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publicLocked()
}

func (s *Settings) publicLocked() *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("defaultCompact", s.defaultCompact)
	result.Set("configured", s.configured)
	return result
}

// Update validates and persists a settings form submission. Unknown keys are
// ignored; defaultCompact must be one of the offered levels when present. The
// in-memory copy changes only after the disk write succeeded, so a failed save
// never leaves memory and file disagreeing.
func (s *Settings) Update(input *jsoncompat.Object) (*jsoncompat.Object, error) {
	if input == nil {
		return nil, errors.New("设置格式不正确")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, exists := input.Get("defaultCompact")
	if !exists {
		// Nothing to change; an empty form must not create the file.
		return s.publicLocked(), nil
	}
	level, ok := raw.(string)
	if !ok || !validCompact(level) {
		return nil, errors.New("默认压缩档取值无效")
	}
	stored := jsoncompat.NewObject()
	stored.Set("defaultCompact", level)
	if err := atomicfile.WriteWithParents(s.path, append(jsoncompat.EncodePythonIndent2(stored), '\n')); err != nil {
		return nil, err
	}
	s.defaultCompact, s.configured = level, true
	return s.publicLocked(), nil
}
