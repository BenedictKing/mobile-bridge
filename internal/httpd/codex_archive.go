package httpd

import (
	"net/http"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const archivedHint = "聊天已归档，恢复后可继续发送"

func (s *Server) codexArchived(id string) bool {
	if s.Codex == nil || s.Store == nil {
		return false
	}
	row, err := s.Store.Get(id)
	return err == nil && jsoncompat.Truthy(row.MustGet("archived"))
}

// Archive is a desired state, not a toggle. Repeating a lost response must
// never move the transcript back or invoke the destructive delete fallback.
func (h *handler) handleCodexArchive(id string) {
	s := h.server
	raw, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	want, ok := raw.(*jsoncompat.Object).MustGet("archived").(bool)
	if !ok {
		h.fail(http.StatusBadRequest, errorBody("请指定是否归档"))
		return
	}
	if s.Codex == nil || s.Store == nil || s.Creations.teamCodexTarget(id) != nil || s.teamOwningLeadSession(id) != nil || s.lookupACPOwner(id, true).manager != nil {
		h.fail(http.StatusConflict, errorBody("仅支持归档本机普通 Codex 聊天"))
		return
	}
	row, err := s.Store.Get(id)
	if err != nil || row.MustGet("archived") == nil {
		h.fail(http.StatusConflict, errorBody("无法读取此聊天的归档状态"))
		return
	}
	if jsoncompat.Truthy(row.MustGet("archived")) != want {
		var cwd string
		if want {
			cwd, err = s.idleCodexChat(id)
		}
		if err == nil {
			err = s.Codex.SetArchived(id, cwd, want)
		}
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
		row, err = s.Store.Get(id)
		if err != nil || row.MustGet("archived") == nil || jsoncompat.Truthy(row.MustGet("archived")) != want {
			h.fail(http.StatusConflict, errorBody("尚未确认归档状态，请刷新列表核对"))
			return
		}
	}
	s.dropProjection(id)
	if s.discovery != nil {
		go s.discovery.refresh()
	}
	result := jsoncompat.NewObject()
	result.Set("id", id)
	result.Set("archived", want)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}
