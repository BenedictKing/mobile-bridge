package textutil

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// An image reaches an agent as bare pixels and a file as a link whose label
// may be percent-encoded, so prompts carry a note that names every attachment
// and says where it is. The note addresses the model: display cleanup removes
// it, and transcript readers use it to put the names back on the row.

// AttachedFile is one line of the note.
type AttachedFile struct {
	Image bool
	Name  string
	Path  string
}

// attachedFiles matches a complete note and nothing a person would type.
var attachedFiles = regexp.MustCompile(`\s*<attached_files>\n(?:- (?:image [0-9]+|file): "[^\n]*\n)+</attached_files>`)

// attachedFilesTail matches a note that a title generator flattened or cut.
var attachedFilesTail = regexp.MustCompile(`(?s)\s*<attached_files>\s*- (?:image [0-9]+|file): ".*$`)

var attachedFileLine = regexp.MustCompile(`^- (image [0-9]+|file): (".*)$`)

// AttachedFilesNote renders the note; "" without files. Images are numbered in
// the order they are sent.
func AttachedFilesNote(files []AttachedFile) string {
	if len(files) == 0 {
		return ""
	}
	var note strings.Builder
	note.WriteString("<attached_files>\n")
	images := 0
	for _, file := range files {
		kind := "file"
		if file.Image {
			images++
			kind = "image " + strconv.Itoa(images)
		}
		fmt.Fprintf(&note, "- %s: %s at %s\n", kind, strconv.Quote(file.Name), file.Path)
	}
	note.WriteString("</attached_files>")
	return note.String()
}

// ParseAttachedFiles reads the note back from a prompt, nil without one.
func ParseAttachedFiles(text string) []AttachedFile {
	note := attachedFiles.FindString(text)
	if note == "" {
		return nil
	}
	files := []AttachedFile{}
	for _, line := range strings.Split(note, "\n") {
		match := attachedFileLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		quoted, err := strconv.QuotedPrefix(match[2])
		if err != nil {
			continue
		}
		name, err := strconv.Unquote(quoted)
		path, found := strings.CutPrefix(match[2][len(quoted):], " at ")
		if err != nil || !found {
			continue
		}
		files = append(files, AttachedFile{Image: match[1] != "file", Name: name, Path: path})
	}
	return files
}
