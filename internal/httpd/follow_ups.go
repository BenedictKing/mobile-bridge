package httpd

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// followUpStore keeps the chats the user marked 待跟进. Only an explicit
// request changes a mark: opening or reading the chat and new turns do not
// (docs/specs/connections-clients-notifications.md §5.5).
type followUpStore struct {
	mu    sync.Mutex
	path  string
	marks map[string]int64 // activityKey(host, id) → marked at, Unix ms
}

// LoadFollowUps reads <dataDir>/follow-ups.json.
func LoadFollowUps(path string) (*followUpStore, error) {
	store := &followUpStore{path: path, marks: map[string]int64{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("待跟进标记读取失败: %w", err)
	}
	if err := json.Unmarshal(raw, &store.marks); err != nil {
		return nil, fmt.Errorf("待跟进标记解析失败: %w", err)
	}
	if store.marks == nil {
		return nil, errors.New("待跟进标记顶层必须是对象")
	}
	return store, nil
}

func (f *followUpStore) snapshot() map[string]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.marks)
}

// update publishes the edited marks only once they are on disk.
func (f *followUpStore) update(edit func(marks map[string]int64)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := maps.Clone(f.marks)
	edit(next)
	if maps.Equal(next, f.marks) {
		return nil
	}
	if f.path != "" {
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return fmt.Errorf("待跟进标记编码失败: %w", err)
		}
		if op, err := writeLedgerFile(f.path, append(raw, '\n')); err != nil {
			return fmt.Errorf("待跟进标记%s失败: %w", op, err)
		}
	}
	f.marks = next
	return nil
}

// canonicalSessionID maps the placeholder of a lazily created ACP session to
// the backend id its list row uses; any other id stands for itself.
func (s *Server) canonicalSessionID(id string) string {
	for _, manager := range s.acpAgentSet() {
		if manager == nil {
			continue
		}
		if canonical := manager.CanonicalID(id); canonical != "" {
			return canonical
		}
	}
	return id
}

// setFollowUp marks or clears one chat, given by any of its ids. Marking a
// marked chat keeps the original time.
func (s *Server) setFollowUp(host string, ids []string, marked bool) error {
	if s.FollowUps == nil || len(ids) == 0 {
		return nil
	}
	same := map[string]bool{}
	for _, id := range ids {
		same[activityKey(host, id)] = true
		if host == "local" {
			same[activityKey(host, s.canonicalSessionID(id))] = true
		}
	}
	return s.FollowUps.update(func(marks map[string]int64) {
		found := false
		for key := range marks {
			id, local := strings.CutPrefix(key, "local|")
			if !same[key] && !(local && host == "local" && same[activityKey("local", s.canonicalSessionID(id))]) {
				continue
			}
			found = true
			if !marked {
				delete(marks, key)
			}
		}
		if marked && !found {
			marks[activityKey(host, ids[0])] = time.Now().UnixMilli()
		}
	})
}

// followUpMarks returns the marks keyed by every id a client may know the
// chat by: a page can still hold the placeholder while the list row already
// uses the backend id, or the other way round. Deleted chats are left out.
func (s *Server) followUpMarks() map[string]int64 {
	marks := s.FollowUps.snapshot()
	canonical := map[string]int64{}
	for key, at := range marks {
		id, local := strings.CutPrefix(key, "local|")
		if !local {
			continue
		}
		if s.hiddenSession(id) {
			delete(marks, key)
			continue
		}
		canonical[s.canonicalSessionID(id)] = at
	}
	for id, at := range canonical {
		marks[activityKey("local", id)] = at
	}
	if len(canonical) == 0 {
		return marks
	}
	for _, manager := range s.acpAgentSet() {
		if manager == nil || manager.Canonical == nil {
			continue
		}
		adopt := func(id string) {
			if at, ok := canonical[manager.CanonicalID(id)]; ok {
				marks[activityKey("local", id)] = at
			}
		}
		for _, row := range manager.Created.Rows(manager.Kind) {
			adopt(stringField(row, "sessionId"))
		}
		for _, session := range manager.Active() {
			adopt(session.ID)
		}
	}
	return marks
}

// followUpRows picks the marked rows out of a session list.
func followUpRows(marks map[string]int64, rows []any) []any {
	var result []any
	for _, item := range rows {
		row, _ := item.(*jsoncompat.Object)
		if row == nil {
			continue
		}
		if _, ok := marks[activityKey(stringField(row, "host"), stringField(row, "id"))]; ok {
			result = append(result, row)
		}
	}
	return result
}

// unlistedFollowUps returns the local ids that are marked but have no row yet.
func unlistedFollowUps(marks map[string]int64, rows []any) map[string]bool {
	missing := map[string]bool{}
	for key := range marks {
		if id, local := strings.CutPrefix(key, "local|"); local {
			missing[id] = true
		}
	}
	for _, item := range followUpRows(marks, rows) {
		delete(missing, stringField(item.(*jsoncompat.Object), "id"))
	}
	return missing
}

func followUpList(marks map[string]int64) *jsoncompat.Array {
	list := &jsoncompat.Array{}
	for _, key := range slices.Sorted(maps.Keys(marks)) {
		host, id, _ := strings.Cut(key, "|")
		entry := jsoncompat.NewObject()
		entry.Set("host", host)
		entry.Set("id", id)
		entry.Set("markedAt", marks[key])
		list.Items = append(list.Items, entry)
	}
	return list
}

// teamWorkSession reports whether a chat is a team member's work session,
// which the chat list never shows.
func (s *Server) teamWorkSession(id string) bool {
	work := s.Creations.teamWorkSessionIDs()
	if work[id] {
		return true
	}
	for _, manager := range s.acpAgentSet() {
		if teamWorkAliases(work, manager)[id] {
			return true
		}
	}
	return false
}

// handleFollowUp serves POST /api/sessions/<id>/follow-up {"marked": bool}.
func (h *handler) handleFollowUp(host, threadID string) {
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	marked, ok := value.(*jsoncompat.Object).MustGet("marked").(bool)
	if !ok {
		h.fail(http.StatusBadRequest, errorBody("marked 必须是布尔值"))
		return
	}
	if h.server.FollowUps == nil {
		h.fail(http.StatusConflict, errorBody("当前网关未启用待跟进标记"))
		return
	}
	if marked && host == "local" && h.server.teamWorkSession(threadID) {
		h.fail(http.StatusConflict, errorBody("团队成员的工作会话不在聊天列表中，不能标记待跟进"))
		return
	}
	if err := h.server.setFollowUp(host, []string{threadID}, marked); err != nil {
		h.fail(http.StatusInternalServerError, errorBody(err.Error()))
		return
	}
	result := jsoncompat.NewObject()
	result.Set("marked", marked)
	result.Set("followUps", followUpList(h.server.followUpMarks()))
	if discovery := h.server.discovery; discovery != nil {
		result.Set("listRevision", discovery.bump())
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}
