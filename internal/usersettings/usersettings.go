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

// DefaultWorktreeBase is what a new-chat worktree builds on until the user
// picks a base.
const DefaultWorktreeBase = "fresh"

// compactLevels are the levels the settings dialog offers.
var compactLevels = []string{"main", "full", "bare", "gateway", "gateway-full", "gateway-latest"}

// retiredCompactLevels maps levels earlier builds offered to their successor.
// Native "latest" was dropped: a saved or posted one becomes native "main", so
// an old file or a page opened before the upgrade keeps a working native level.
var retiredCompactLevels = map[string]string{"latest": "main"}

func currentCompact(value string) string {
	if successor, ok := retiredCompactLevels[value]; ok {
		return successor
	}
	return value
}

// worktreeBases are the baselines the new-chat dialog offers.
var worktreeBases = []string{"fresh", "head"}

func validCompact(value string) bool {
	for _, level := range compactLevels {
		if level == value {
			return true
		}
	}
	return false
}

func validWorktreeBase(value string) bool {
	for _, base := range worktreeBases {
		if base == value {
			return true
		}
	}
	return false
}

// Worktree is the remembered choice of the new-chat dialog: whether a new
// chat in a local Git project starts in a separate worktree, and what that
// worktree builds on.
type Worktree struct {
	Enabled bool
	Base    string
}

func (w Worktree) public() *jsoncompat.Object {
	object := jsoncompat.NewObject()
	object.Set("enabled", w.Enabled)
	object.Set("base", w.Base)
	return object
}

// parseWorktree reads a newChatWorktree form value into a worktree choice.
// A missing field keeps the current choice; a present one must be valid.
func parseWorktree(input *jsoncompat.Object, current Worktree) (Worktree, error) {
	choice := current
	if raw, exists := input.Get("enabled"); exists {
		enabled, ok := raw.(bool)
		if !ok {
			return choice, errors.New("worktree 默认开关格式不正确")
		}
		choice.Enabled = enabled
	}
	if raw, exists := input.Get("base"); exists {
		base, ok := raw.(string)
		if !ok || !validWorktreeBase(base) {
			return choice, errors.New("worktree 基线无效")
		}
		choice.Base = base
	}
	return choice, nil
}

// Settings is safe for concurrent HTTP reads and updates. The file only holds
// the items the user has saved; each item also remembers whether it was ever
// saved, so clients can adopt a value an older build left in the browser.
type Settings struct {
	path string
	mu   sync.Mutex

	defaultCompact string
	compactSaved   bool
	worktree       Worktree
	worktreeSaved  bool
}

func New(path string) *Settings {
	s := &Settings{
		path:           filepath.Clean(path),
		defaultCompact: DefaultCompact,
		worktree:       Worktree{Base: DefaultWorktreeBase},
	}
	s.load()
	return s
}

// load reads the saved items. Absence, corruption and unknown values fall
// back to the unsaved defaults, so a broken file never blocks reads.
func (s *Settings) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	decoded, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return
	}
	object, ok := decoded.(*jsoncompat.Object)
	if !ok {
		return
	}
	if level, _ := object.MustGet("defaultCompact").(string); validCompact(currentCompact(level)) {
		s.defaultCompact, s.compactSaved = currentCompact(level), true
	}
	if stored, ok := object.MustGet("newChatWorktree").(*jsoncompat.Object); ok {
		if choice, err := parseWorktree(stored, Worktree{Base: DefaultWorktreeBase}); err == nil {
			s.worktree, s.worktreeSaved = choice, true
		}
	}
}

// Public returns the client-safe view: every effective value, plus which
// items the user ever saved.
func (s *Settings) Public() *jsoncompat.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publicLocked()
}

func (s *Settings) publicLocked() *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("defaultCompact", s.defaultCompact)
	result.Set("newChatWorktree", s.worktree.public())
	saved := jsoncompat.NewObject()
	saved.Set("defaultCompact", s.compactSaved)
	saved.Set("newChatWorktree", s.worktreeSaved)
	result.Set("saved", saved)
	return result
}

// Update validates and persists a settings form submission. Unknown keys are
// ignored and absent keys keep their value; present keys must be valid. The
// in-memory copy changes only after the disk write succeeded, so a failed save
// never leaves memory and file disagreeing.
func (s *Settings) Update(input *jsoncompat.Object) (*jsoncompat.Object, error) {
	if input == nil {
		return nil, errors.New("设置格式不正确")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defaultCompact, compactSaved := s.defaultCompact, s.compactSaved
	worktree, worktreeSaved := s.worktree, s.worktreeSaved
	changed := false
	if raw, exists := input.Get("defaultCompact"); exists {
		level, ok := raw.(string)
		if !ok || !validCompact(currentCompact(level)) {
			return nil, errors.New("默认压缩档取值无效")
		}
		defaultCompact, compactSaved, changed = currentCompact(level), true, true
	}
	if raw, exists := input.Get("newChatWorktree"); exists {
		stored, ok := raw.(*jsoncompat.Object)
		if !ok {
			return nil, errors.New("worktree 默认格式不正确")
		}
		choice, err := parseWorktree(stored, worktree)
		if err != nil {
			return nil, err
		}
		worktree, worktreeSaved, changed = choice, true, true
	}
	if !changed {
		// Nothing to change; an empty form must not create the file.
		return s.publicLocked(), nil
	}
	stored := jsoncompat.NewObject()
	if compactSaved {
		stored.Set("defaultCompact", defaultCompact)
	}
	if worktreeSaved {
		stored.Set("newChatWorktree", worktree.public())
	}
	if err := atomicfile.WriteWithParents(s.path, append(jsoncompat.EncodePythonIndent2(stored), '\n')); err != nil {
		return nil, err
	}
	s.defaultCompact, s.compactSaved = defaultCompact, compactSaved
	s.worktree, s.worktreeSaved = worktree, worktreeSaved
	return s.publicLocked(), nil
}
