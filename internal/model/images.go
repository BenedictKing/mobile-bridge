package model

import (
	"path"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type ImagePersister func(image *jsoncompat.Object, sessionID string)

// CodexImageEnvelope recognizes the text, image, text triplet in a saved
// response. A tag without the adjacent image is ordinary user text.
func CodexImageEnvelope(parts []any) (string, bool) {
	if len(parts) < 3 {
		return "", false
	}
	open, image, close := obj(parts[0]), obj(parts[1]), obj(parts[2])
	if open == nil || image == nil || close == nil || open.MustGet("type") != "input_text" || image.MustGet("type") != "input_image" ||
		close.MustGet("type") != "input_text" || close.MustGet("text") != "</image>" {
		return "", false
	}
	tag, _ := open.MustGet("text").(string)
	if tag == "<image>" {
		return "", true
	}
	if !strings.HasPrefix(tag, "<image name=") || !strings.HasSuffix(tag, ">") {
		return "", false
	}
	_, source, _ := strings.Cut(tag, ` path="`)
	return strings.TrimSuffix(source, `">`), true
}

func normalizeUserImages(content any, sessionID string, persist ImagePersister) any {
	list := arr(content)
	if list == nil {
		return content
	}
	result := &jsoncompat.Array{}
	for i := 0; i < len(list.Items); i++ {
		value := list.Items[i]
		part := obj(value)
		if part == nil {
			result.Items = append(result.Items, value)
			continue
		}
		var source string
		if wrapped, ok := CodexImageEnvelope(list.Items[i:]); ok {
			source, part = wrapped, obj(list.Items[i+1])
			i += 2
		}
		switch part.MustGet("type") {
		case "input_image", "image":
			data, _ := part.MustGet("image_url").(string)
			if data == "" {
				data, _ = part.MustGet("url").(string)
			}
			if part.MustGet("type") == "image" && !strings.HasPrefix(data, "data:") {
				break
			}
			image := jsoncompat.NewObject()
			image.Set("type", "image")
			if source != "" {
				image.Set("name", path.Base(strings.ReplaceAll(source, `\`, "/")))
				// The gateway resolves an upload by this path for its original
				// name and preview, then drops it with the persisted path before
				// the row ships; plain normalization never carries it.
				if persist != nil {
					image.Set("sourcePath", source)
				}
			}
			if strings.HasPrefix(data, "data:image/") {
				image.Set("data", data)
				if persist == nil {
					image.Delete("data")
				} else {
					persist(image, sessionID)
				}
			}
			value = image
		case "local_image":
			image, _ := jsoncompat.Clone(part).(*jsoncompat.Object)
			image.Set("type", "localImage")
			value = image
		}
		result.Items = append(result.Items, value)
	}
	return result
}
