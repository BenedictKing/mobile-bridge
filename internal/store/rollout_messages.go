package store

import (
	"slices"
	"strconv"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type rolloutMessage struct {
	id, role, text string
	row            *jsoncompat.Object
}

// Match the two representations once per occurrence, in either arrival order.
// Keeping separate lists preserves repeated identical prompts within a turn.
type rolloutMessages struct {
	native, responses []rolloutMessage
}

func (m *rolloutMessages) add(items *jsoncompat.Array, role string, payload *jsoncompat.Object, native bool) {
	var parts []string
	for _, raw := range orDefault(payload, "content").Items {
		if part := obj(raw); part != nil {
			parts = append(parts, jsoncompat.PyStr(getDefault(part, "text", "")))
		}
	}
	text := joinStrings(parts)
	id, _ := payload.MustGet("id").(string)
	pending, other := &m.responses, &m.native
	if native {
		pending, other = other, pending
	}
	key := strings.TrimSpace(text)
	for i, prior := range *other {
		if prior.role != role || !(id != "" && prior.id == id || key != "" && prior.text == key) {
			continue
		}
		// Raw input may include attachment data omitted from the display event.
		if !native && role == "user" {
			prior.row.Set("content", getDefault(payload, "content", &jsoncompat.Array{}))
		}
		*other = slices.Delete(*other, i, i+1)
		return
	}
	row := jsoncompat.NewObject()
	row.Set("id", strconv.Itoa(len(items.Items)))
	if role == "user" {
		row.Set("type", "userMessage")
		row.Set("content", getDefault(payload, "content", &jsoncompat.Array{}))
	} else {
		row.Set("type", "agentMessage")
		row.Set("text", text)
		row.Set("phase", payload.MustGet("phase"))
	}
	items.Items = append(items.Items, row)
	*pending = append(*pending, rolloutMessage{id, role, key, row})
}
