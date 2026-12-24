package httpd

import (
	"net/http"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// maxDraftUploads bounds one request about a draft's attachments. A message
// takes ten, so this leaves room without inviting a directory scan.
const maxDraftUploads = 50

func (h *handler) outputUploads(rows []*jsoncompat.Object) {
	list := &jsoncompat.Array{}
	for _, row := range rows {
		list.Items = append(list.Items, row)
	}
	result := jsoncompat.NewObject()
	result.Set("uploads", list)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// handleAdoptUploads gives a chat the uploads of another one's unsent draft.
// Uploads belong to one chat, and an empty chat that its agent forgot is
// replaced by a new one, so the draft's attachments have to follow the text.
// The old chat may be hidden already: a team's lead is replaced by the gateway
// before the client hears of it.
func (h *handler) handleAdoptUploads(threadID string) {
	raw, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body, _ := raw.(*jsoncompat.Object)
	ids := bodyList(raw, "ids")
	if body == nil || len(ids) == 0 || len(ids) > maxDraftUploads {
		h.fail(http.StatusBadRequest, errorBody("附件记录无效"))
		return
	}
	rows, err := h.server.Uploads.Adopt(stringField(body, "from"), threadID, ids)
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	h.outputUploads(rows)
}
