package claude

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

// fileLink matches the text block claude-agent-acp turns a file attachment
// into. The label is the last segment of the URI, still percent-encoded.
var fileLink = regexp.MustCompile(`^\[@[^\]\n]*\]\((file://[^()\s]+)\)$`)

// userContent splits a person's message into what they typed and what they
// attached. The agent stores files as links and images without a name; the note
// sent along with them says what each one is called.
func userContent(content any) (string, []*jsoncompat.Object) {
	blocks, _ := content.(*jsoncompat.Array)
	if blocks == nil {
		return acpview.Text(content), acpview.ContentAttachments(content)
	}
	kept, files := &jsoncompat.Array{}, []*jsoncompat.Object{}
	noted, fileNames := []textutil.AttachedFile{}, map[string]string{}
	images := 0
	for _, item := range blocks.Items {
		block, _ := item.(*jsoncompat.Object)
		if block != nil && block.MustGet("type") == "image" {
			images++
		}
		if block != nil && block.MustGet("type") == "text" {
			text, _ := block.MustGet("text").(string)
			if path := linkedFile(strings.TrimSpace(text)); path != "" {
				file := jsoncompat.NewObject()
				file.Set("type", "file")
				file.Set("path", path)
				file.Set("name", filepath.Base(path))
				files = append(files, file)
				continue
			}
			for _, file := range textutil.ParseAttachedFiles(text) {
				if file.Image {
					noted = append(noted, file)
				} else {
					fileNames[file.Path] = file.Name
				}
			}
		}
		kept.Items = append(kept.Items, item)
	}
	attachments := acpview.ContentAttachments(kept)
	// Images are matched by position, so only when none is missing. The source
	// lets the gateway show its own upload; it is not sent to clients.
	if len(noted) == images && len(attachments) == images {
		for index, attachment := range attachments {
			attachment.Set("name", noted[index].Name)
			attachment.Set("sourcePath", noted[index].Path)
		}
	}
	for _, file := range files {
		path, _ := file.MustGet("path").(string)
		if name := fileNames[path]; name != "" {
			file.Set("name", name)
		}
	}
	return acpview.Text(kept), append(attachments, files...)
}

func linkedFile(text string) string {
	match := fileLink.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	uri, err := url.Parse(match[1])
	if err != nil || uri.Host != "" || !filepath.IsAbs(uri.Path) {
		return ""
	}
	return uri.Path
}
