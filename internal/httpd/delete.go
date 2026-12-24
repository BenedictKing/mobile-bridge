package httpd

// Session deletion (post-backlog port; the legacy Python bridge never had
// it). Codex threads delete natively through the short-lived app-server's
// thread/delete; ACP threads have no protocol delete, so the gateway keeps a
// durable hide list instead — the rollout/agent-side record is never touched.
// A codex delete that fails (older runtime without the method) degrades to
// the same hide list so the control never dead-ends.

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type hiddenSessions struct {
	init  sync.Once
	mu    sync.Mutex
	path  string
	ids   map[string]bool
	order []string
}

// LoadHiddenSessions reads <dataDir>/hidden-sessions.json.
func LoadHiddenSessions(path string) *hiddenSessions {
	ledger := &hiddenSessions{path: path, ids: map[string]bool{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ledger
	}
	var decoded []string
	if json.Unmarshal(raw, &decoded) == nil {
		for _, id := range decoded {
			if id == "" || ledger.ids[id] {
				continue
			}
			ledger.ids[id] = true
			ledger.order = append(ledger.order, id)
		}
	}
	return ledger
}

func (h *hiddenSessions) Hidden(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ids[id]
}

// Old queues may use a placeholder while the hide file contains only its
// backend id. Resolve the requested id only after its owner is known.
func (h *hiddenSessions) hiddenAlias(manager *acpruntime.Manager, id string) bool {
	if h == nil || manager.Canonical == nil {
		return false
	}
	h.mu.Lock()
	empty := len(h.ids) == 0
	h.mu.Unlock()
	return !empty && h.Hidden(manager.CanonicalID(id))
}

func (h *hiddenSessions) hide(ids ...string) error {
	if h == nil {
		return errors.New("当前网关未启用会话隐藏")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var added []string
	for _, id := range ids {
		if id != "" && !h.ids[id] && !slices.Contains(added, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return nil
	}
	order := append(h.order, added...)
	if h.path != "" {
		raw, err := json.MarshalIndent(order, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicfile.Write(h.path, append(raw, '\n')); err != nil {
			return err
		}
	}
	h.order = order
	for _, id := range added {
		h.ids[id] = true
	}
	return nil
}

// hiddenSession is the Server-level nil-safe check used by every list and
// projection read path.
func (s *Server) hiddenSession(id string) bool {
	h := s.Hidden
	if h == nil {
		return false
	}
	h.init.Do(func() {
		h.mu.Lock()
		ids := slices.Clone(h.order)
		h.mu.Unlock()
		for _, manager := range s.acpAgentSet() {
			if manager != nil {
				h.indexMaterialized(manager, ids)
				manager.SetHiddenLookup(h.Hidden)
			}
		}
	})
	return h.Hidden(id)
}

// The placeholder is durable even if its provider writes the mapping while
// its wrapper is closing. Rebuild those derived keys once on ledger load.
func (h *hiddenSessions) indexMaterialized(manager *acpruntime.Manager, ids []string) []string {
	var added []string
	for _, id := range ids {
		key := manager.CanonicalID(id)
		if key == "" {
			continue
		}
		h.mu.Lock()
		if !h.ids[key] {
			h.ids[key] = true
			h.order = append(h.order, key)
			added = append(added, key)
		}
		h.mu.Unlock()
	}
	return added
}

// handleSessionDelete serves POST /api/sessions/<id>/delete. Ownership first:
// an ACP thread hides (and drops its live handle); a codex thread deletes
// through the app-server runtime, falling back to hiding. Pending queue
// entries of the thread are cancelled either way so the maintain loop never
// dispatches into a removed chat.
func (h *handler) handleSessionDelete(threadID string) {
	result := jsoncompat.NewObject()
	result.Set("id", threadID)
	result.Set("host", "local")

	// 团队的 Lead 控制会话是团队聊天的身份（Team.LeadSessionID）：当普通聊天
	// 删掉后绑定悬空，团队聊天整条失效。要换会话走团队设置的「重置主控会话」，
	// 要连团队一起结束走删除团队（那里会一并清理它）。
	if owner := h.server.teamOwningLeadSession(threadID); owner != nil {
		body := errorBody("这是团队「" + owner.Name + "」的主控会话，删除后团队聊天会失效。要更换请在团队设置中「重置主控会话」")
		body.Set("code", "team_lead_session")
		h.fail(http.StatusConflict, body)
		return
	}
	hidden := h.server.hiddenSession(threadID)
	manager := h.server.lookupACPOwner(threadID, true).manager
	ids := []string{threadID}
	if manager == nil && !hidden {
		if h.server.Codex == nil {
			h.fail(http.StatusConflict, errorBody("当前网关没有可删除的会话来源"))
			return
		}
		err := h.server.Codex.DeleteThread(threadID)
		if err == nil {
			result.Set("mode", "deleted")
			h.finishSessionDelete(ids, result)
			return
		}
		result.Set("warning", err.Error())
	}
	var err error
	if manager != nil {
		ids, err = manager.Drop(threadID, h.server.Hidden.hide)
		if err == nil {
			for _, late := range h.server.Hidden.indexMaterialized(manager, ids) {
				aliases, _ := manager.Drop(late, nil)
				ids = append(ids, aliases...)
			}
		}
	} else {
		err = h.server.Hidden.hide(ids...)
	}
	if err != nil {
		h.fail(http.StatusInternalServerError, errorBody("会话隐藏记录保存失败: "+err.Error()))
		return
	}
	result.Set("mode", "hidden")
	h.finishSessionDelete(ids, result)
}

// finishSessionDelete cancels the thread's queued submissions, drops the
// retained timeline projection and bumps the discovery revision so every
// open chat list reloads without the deleted row.
func (h *handler) finishSessionDelete(ids []string, result *jsoncompat.Object) {
	for _, id := range ids {
		if h.server.Queue != nil {
			h.server.Queue.forgetThread(id)
		}
		h.server.shellRunCancelThread(id)
		h.server.dropProjection(id)
	}
	if err := h.server.setFollowUp("local", ids, false); err != nil {
		log.Printf("已删除会话的待跟进标记清理失败（%v）: %v", ids, err)
	}
	if discovery := h.server.discovery; discovery != nil {
		go discovery.refresh()
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}
