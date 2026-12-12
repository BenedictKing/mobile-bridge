package store

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

// Limit cold-list work to the head of an untitled chat. Ordinary named chats
// never open a rollout just to render the list.
const rolloutTitleBudget = 4 << 20

func (s *SessionStore) indexedRolloutTitle(id, indexedPath string) string {
	// Do not walk the history tree for stale index rows during list discovery.
	path, err := s.checkedRolloutPath(indexedPath)
	if err != nil {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, rolloutTitleBudget))
	if _, replaced := replacementRolloutID(id, path); replaced {
		header, err := r.ReadBytes('\n')
		if err != nil {
			return ""
		}
		prefix, err := s.restoreRolloutPrefix(id, path, header, rolloutTitleBudget)
		if err != nil {
			return ""
		}
		if title := firstRolloutTitle(bytes.NewReader(prefix)); title != "" {
			return title
		}
	}
	return firstRolloutTitle(r)
}

func firstRolloutTitle(r io.Reader) string {
	scanner := bufio.NewScanner(io.LimitReader(r, rolloutTitleBudget))
	scanner.Buffer(nil, rolloutTitleBudget)
	for scanner.Scan() {
		value, err := jsoncompat.Unmarshal(scanner.Bytes())
		record := obj(value)
		if err != nil || record == nil {
			continue
		}
		payload := obj(record.MustGet("payload"))
		if payload == nil {
			continue
		}
		role, dialogue, _ := rolloutDialogue(record.MustGet("type"), payload)
		if role == "user" && dialogue != nil {
			if title := model.UserContentTitle(dialogue.MustGet("content")); !textutil.PlaceholderTitle(title) {
				return title
			}
		}
	}
	return ""
}

func rolloutDialogue(recordType any, payload *jsoncompat.Object) (role string, dialogue *jsoncompat.Object, native bool) {
	payloadType := payload.MustGet("type")
	native = recordType == "event_msg" && payloadType == "item_completed"
	if native {
		if item := obj(payload.MustGet("item")); item != nil {
			switch item.MustGet("type") {
			case "UserMessage", "userMessage":
				return "user", item, true
			case "AgentMessage", "agentMessage":
				return "assistant", item, true
			}
		}
	} else if recordType == "response_item" && payloadType == "message" {
		switch payload.MustGet("role") {
		case "user":
			return "user", payload, false
		case "assistant":
			return "assistant", payload, false
		}
	}
	return "", nil, native
}

type rolloutMessage struct {
	id, role, text string
	images         []rolloutImage
	row            *jsoncompat.Object
}

type rolloutImage struct {
	position               int
	path, imageURL, fileID string
}

func sameRolloutImage(a, b rolloutImage) bool {
	if a.position != b.position {
		return false
	}
	if a.path != "" && b.path != "" {
		return a.path == b.path
	}
	if (a.imageURL != "" || a.fileID != "") && (b.imageURL != "" || b.fileID != "") {
		return a.imageURL == b.imageURL && a.fileID == b.fileID
	}
	// Older image envelopes omit the local path. In that case only the
	// position, surrounding text and per-occurrence order are comparable.
	return true
}

func rolloutMessageContent(role string, payload *jsoncompat.Object) (string, []rolloutImage) {
	var texts []string
	var images []rolloutImage
	parts := orDefault(payload, "content").Items
	for i := 0; i < len(parts); i++ {
		part := obj(parts[i])
		if part == nil {
			continue
		}
		if role == "user" {
			path := ""
			if wrappedPath, ok := model.CodexImageEnvelope(parts[i:]); ok {
				path, part = wrappedPath, obj(parts[i+1])
				i += 2
			}
			switch part.MustGet("type") {
			case "local_image", "image", "input_image":
				if nativePath, ok := part.MustGet("path").(string); ok {
					path = nativePath
				}
				url, _ := part.MustGet("image_url").(string)
				fileID, _ := part.MustGet("file_id").(string)
				images = append(images, rolloutImage{len(texts), path, url, fileID})
				continue
			}
		}
		texts = append(texts, jsoncompat.PyStr(getDefault(part, "text", "")))
	}
	return joinStrings(texts), images
}

// Match the two representations once per occurrence, in either arrival order.
// Keeping separate lists preserves repeated identical prompts within a turn.
type rolloutMessages struct {
	native, responses []rolloutMessage
}

func (m *rolloutMessages) add(items *jsoncompat.Array, role string, payload *jsoncompat.Object, native bool) {
	text, images := rolloutMessageContent(role, payload)
	id, _ := payload.MustGet("id").(string)
	clientID := model.RequestID(payload)
	pending, other := &m.responses, &m.native
	if native {
		pending, other = other, pending
	}
	key := strings.TrimSpace(text)
	match := slices.IndexFunc(*other, func(prior rolloutMessage) bool {
		return id != "" && prior.role == role && prior.id == id
	})
	if match < 0 && (key != "" || len(images) != 0) {
		match = slices.IndexFunc(*other, func(prior rolloutMessage) bool {
			return prior.role == role && prior.text == key && slices.EqualFunc(prior.images, images, sameRolloutImage)
		})
	}
	if match >= 0 {
		prior := (*other)[match]
		if role == "user" && clientID != nil {
			prior.row.Set("clientId", clientID)
		}
		// Prefer the representation with all images, then the raw model input.
		if role == "user" && (len(images) > len(prior.images) || !native && len(images) == len(prior.images)) {
			prior.row.Set("content", getDefault(payload, "content", &jsoncompat.Array{}))
		}
		*other = slices.Delete(*other, match, match+1)
		return
	}
	row := jsoncompat.NewObject()
	row.Set("id", strconv.Itoa(len(items.Items)))
	if role == "user" {
		row.Set("type", "userMessage")
		row.Set("content", getDefault(payload, "content", &jsoncompat.Array{}))
		if clientID != nil {
			row.Set("clientId", clientID)
		}
	} else {
		row.Set("type", "agentMessage")
		row.Set("text", text)
		row.Set("phase", payload.MustGet("phase"))
	}
	items.Items = append(items.Items, row)
	*pending = append(*pending, rolloutMessage{id, role, key, images, row})
}
