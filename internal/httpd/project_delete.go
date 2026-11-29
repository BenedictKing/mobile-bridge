package httpd

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// hiddenProjects is a durable list of working directories hidden from project
// pickers and chat lists. It never deletes project or session data. Each entry
// remembers when it was hidden so a chat started there afterwards can bring
// the project back.
type hiddenProjects struct {
	mu    sync.Mutex
	path  string
	cwds  map[string]int64 // cwd → hiddenAt (unix ms)
	order []string
	now   func() time.Time
}

type hiddenProjectRecord struct {
	Cwd      string `json:"cwd"`
	HiddenAt int64  `json:"hiddenAt"`
}

func LoadHiddenProjects(path string) *hiddenProjects {
	ledger := &hiddenProjects{path: path, cwds: map[string]int64{}, now: time.Now}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ledger
	}
	var decoded []json.RawMessage
	if json.Unmarshal(raw, &decoded) != nil {
		return ledger
	}
	// Legacy entries are bare strings without a timestamp; the ledger's mtime
	// is never earlier than their real hide time, so it never revives a
	// project because of a chat that predates hiding it.
	var legacyAt int64
	if info, statErr := os.Stat(path); statErr == nil {
		legacyAt = info.ModTime().UnixMilli()
	}
	for _, item := range decoded {
		record := hiddenProjectRecord{HiddenAt: legacyAt}
		if json.Unmarshal(item, &record.Cwd) != nil && json.Unmarshal(item, &record) != nil {
			continue
		}
		cwd := filepath.Clean(record.Cwd)
		if record.Cwd == "" || cwd == "." {
			continue
		}
		if _, seen := ledger.cwds[cwd]; seen {
			continue
		}
		ledger.cwds[cwd] = record.HiddenAt
		ledger.order = append(ledger.order, cwd)
	}
	return ledger
}

func (h *hiddenProjects) hidden(cwd string) bool {
	if h == nil || cwd == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, hidden := h.cwds[filepath.Clean(cwd)]
	return hidden
}

// snapshot copies cwd → hiddenAt for revival checks outside the lock.
func (h *hiddenProjects) snapshot() map[string]int64 {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	copied := make(map[string]int64, len(h.cwds))
	for cwd, at := range h.cwds {
		copied[cwd] = at
	}
	return copied
}

// restore unhides cwd; it reports whether an entry was actually removed.
func (h *hiddenProjects) restore(cwd string) (bool, error) {
	if h == nil || cwd == "" {
		return false, nil
	}
	cwd = filepath.Clean(cwd)
	h.mu.Lock()
	defer h.mu.Unlock()
	at, hidden := h.cwds[cwd]
	if !hidden {
		return false, nil
	}
	order := h.order
	h.order = make([]string, 0, len(order))
	for _, item := range order {
		if item != cwd {
			h.order = append(h.order, item)
		}
	}
	delete(h.cwds, cwd)
	if err := h.saveLocked(); err != nil {
		h.cwds[cwd] = at
		h.order = order
		return false, err
	}
	return true, nil
}

func (h *hiddenProjects) hiddenKeyCwd(key string) string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, cwd := range h.order {
		if key == "codex:"+hashProject(cwd) || key == "acp:"+hashProject(cwd) {
			return cwd
		}
	}
	return ""
}

func (h *hiddenProjects) hide(cwd string) (string, error) {
	if h == nil {
		return "", errors.New("当前网关未启用项目隐藏")
	}
	cwd = filepath.Clean(cwd)
	if cwd == "" || cwd == "." {
		return "", errors.New("项目目录无效")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, hidden := h.cwds[cwd]; hidden {
		return cwd, nil
	}
	h.cwds[cwd] = h.now().UnixMilli()
	h.order = append(h.order, cwd)
	if err := h.saveLocked(); err != nil {
		delete(h.cwds, cwd)
		h.order = h.order[:len(h.order)-1]
		return "", err
	}
	return cwd, nil
}

func (h *hiddenProjects) saveLocked() error {
	if h.path == "" {
		return nil
	}
	records := make([]hiddenProjectRecord, 0, len(h.order))
	for _, cwd := range h.order {
		records = append(records, hiddenProjectRecord{Cwd: cwd, HiddenAt: h.cwds[cwd]})
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(h.path, append(raw, '\n'))
}

func (h *hiddenProjects) list() *jsoncompat.Array {
	rows := &jsoncompat.Array{}
	if h == nil {
		return rows
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, cwd := range h.order {
		rows.Items = append(rows.Items, cwd)
	}
	return rows
}

func (s *Server) hiddenProject(cwd string) bool {
	return s.HiddenProjects.hidden(cwd)
}

// restoreHiddenProject unhides cwd because the user chose it again (custom
// project path); failures only log so chat creation is never blocked.
func (s *Server) restoreHiddenProject(cwd string) {
	if _, err := s.HiddenProjects.restore(cwd); err != nil {
		log.Printf("恢复隐藏项目失败: cwd=%s: %v", cwd, err)
	}
}

// reviveHiddenProjects unhides directories where a non-empty chat started
// after they were hidden. Codex rows carry creation time and the first user
// message; ACP rows only expose updatedAt, so a chat active there after the
// hide counts (listed ACP rows exclude the gateway's empty placeholders).
func (s *Server) reviveHiddenProjects() {
	hidden := s.HiddenProjects.snapshot()
	if len(hidden) == 0 {
		return
	}
	latest := map[string]int64{}
	if s.Store != nil {
		cwds := make([]string, 0, len(hidden))
		for cwd := range hidden {
			cwds = append(cwds, cwd)
		}
		for cwd, at := range s.Store.LatestUserThreadCreated(cwds) {
			latest[filepath.Clean(cwd)] = max(latest[filepath.Clean(cwd)], at)
		}
	}
	for _, manager := range s.acpAgentSet() {
		rows, err := manager.List(15 * time.Second)
		if err != nil {
			continue
		}
		for _, row := range rows {
			cwd, _ := row.MustGet("cwd").(string)
			if cwd == "" {
				continue
			}
			cwd = filepath.Clean(cwd)
			if _, ok := hidden[cwd]; !ok {
				continue
			}
			if at, err := acpRecencyOf(row).Int64(); err == nil {
				latest[cwd] = max(latest[cwd], at)
			}
		}
	}
	for cwd, hiddenAt := range hidden {
		if latest[cwd] > hiddenAt {
			s.restoreHiddenProject(cwd)
		}
	}
}

// handleProjectDelete serves DELETE /api/projects/:key. A cwd query hides a
// local session group directly, including projects outside the recent window;
// key-only requests remain compatible and hide both codex and acp aliases.
func (h *handler) handleProjectDelete(path string) {
	key := strings.TrimPrefix(path, "/api/projects/")
	if key == "" || strings.Contains(key, "/") {
		h.fail(http.StatusNotFound, errorBody("项目不存在，请刷新列表"))
		return
	}
	if h.server.HiddenProjects == nil {
		h.fail(http.StatusConflict, errorBody("当前网关未启用项目隐藏"))
		return
	}
	cwd := h.request.URL.Query().Get("cwd")
	if cwd == "" {
		cwd = h.server.HiddenProjects.hiddenKeyCwd(key)
	}
	if cwd == "" {
		cwd = h.resolveProjectCwd(key)
	}
	if cwd == "" {
		h.fail(http.StatusNotFound, errorBody("项目不存在，请刷新列表"))
		return
	}
	hidden, err := h.server.HiddenProjects.hide(cwd)
	if err != nil {
		h.fail(http.StatusInternalServerError, errorBody("项目隐藏记录保存失败: "+err.Error()))
		return
	}
	result := jsoncompat.NewObject()
	result.Set("key", key)
	result.Set("cwd", hidden)
	result.Set("status", "hidden")
	h.output(http.StatusOK, result, contentTypeJSON, "")
}
