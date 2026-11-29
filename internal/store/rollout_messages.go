package store

import (
	"slices"
	"strconv"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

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

// Codex wraps the model's image part in separate text parts. Remove only
// a complete wrapper adjacent to an actual image when computing the match.
func rolloutImageEnvelope(parts []any) (path string, ok bool) {
	if len(parts) < 3 {
		return "", false
	}
	open, image, close := obj(parts[0]), obj(parts[1]), obj(parts[2])
	if open == nil || image == nil || close == nil || open.MustGet("type") != "input_text" ||
		image.MustGet("type") != "input_image" || close.MustGet("type") != "input_text" || close.MustGet("text") != "</image>" {
		return "", false
	}
	tag, _ := open.MustGet("text").(string)
	if tag == "<image>" {
		return "", true
	}
	if !strings.HasPrefix(tag, "<image name=") || !strings.HasSuffix(tag, ">") {
		return "", false
	}
	_, path, _ = strings.Cut(tag, ` path="`)
	return strings.TrimSuffix(path, `">`), true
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
			if wrappedPath, ok := rolloutImageEnvelope(parts[i:]); ok {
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
	} else {
		row.Set("type", "agentMessage")
		row.Set("text", text)
		row.Set("phase", payload.MustGet("phase"))
	}
	items.Items = append(items.Items, row)
	*pending = append(*pending, rolloutMessage{id, role, key, images, row})
}
