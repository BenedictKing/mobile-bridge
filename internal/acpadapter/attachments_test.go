package acpadapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

// Agents receive an image as pixels and a file as a link, so the names travel
// in a note ahead of them.
func TestPromptAttachmentsNameEveryFile(t *testing.T) {
	directory := t.TempDir()
	image, document := filepath.Join(directory, "截屏.png"), filepath.Join(directory, "说明 1.md")
	for path, data := range map[string]string{image: "\x89PNG\r\n\x1a\nrest", document: "text"} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prompt := jsoncompat.NewObject()
	prompt.Set("image", true)
	prompt.Set("embeddedContext", true)
	capabilities := jsoncompat.NewObject()
	capabilities.Set("promptCapabilities", prompt)
	files := []FileSpec{{Name: "截屏.png", Path: image, Image: true}, {Name: "说明 1.md", Path: document}}
	blocks, err := PromptAttachments(capabilities, files)
	if err != nil || len(blocks) != 3 {
		t.Fatalf("blocks=%v err=%v", blocks, err)
	}
	for index, want := range []string{"text", "image", "resource_link"} {
		if got := blocks[index].MustGet("type"); got != want {
			t.Fatalf("block %d is %v, want %s", index, got, want)
		}
	}
	note, _ := blocks[0].MustGet("text").(string)
	named := textutil.ParseAttachedFiles(note)
	if len(named) != 2 || named[0] != (textutil.AttachedFile{Image: true, Name: "截屏.png", Path: image}) || named[1].Name != "说明 1.md" {
		t.Fatalf("note=%q", note)
	}
	if shown := textutil.StripInternalReminders("看看\n" + note); shown != "看看" {
		t.Fatalf("note shown to the person: %q", shown)
	}
	if blocks, err := PromptAttachments(capabilities, nil); err != nil || blocks != nil {
		t.Fatalf("no files: %v %v", blocks, err)
	}
}
