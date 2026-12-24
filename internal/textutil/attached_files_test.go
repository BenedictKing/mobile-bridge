package textutil

import (
	"reflect"
	"strings"
	"testing"
)

func TestAttachedFilesNoteRoundTrip(t *testing.T) {
	files := []AttachedFile{
		{Image: true, Name: "截屏 2026-12-24.png", Path: "/data/uploads/a/截屏 2026-12-24.png"},
		{Name: `说明 "终稿" at v2.md`, Path: "/data/uploads/b/说明 _终稿_ at v2.md"},
		{Image: true, Name: "b.jpg", Path: `C:\\data\\b.jpg`},
	}
	note := AttachedFilesNote(files)
	for _, line := range []string{`- image 1: "截屏 2026-12-24.png" at /data/`, `- file: "说明 \"终稿\" at v2.md" at /data/`, `- image 2: "b.jpg" at C:`} {
		if !strings.Contains(note, line) {
			t.Errorf("note lacks %q:\n%s", line, note)
		}
	}
	if got := ParseAttachedFiles("看图\n" + note); !reflect.DeepEqual(got, files) {
		t.Fatalf("parsed %+v", got)
	}
	if AttachedFilesNote(nil) != "" || ParseAttachedFiles("看图") != nil {
		t.Fatal("no files, no note")
	}
}

func TestAttachedFilesNoteIsNotDisplayed(t *testing.T) {
	note := AttachedFilesNote([]AttachedFile{{Image: true, Name: "a.png", Path: "/data/a.png"}})
	if got := StripInternalReminders("看图\n" + note); got != "看图" {
		t.Fatalf("text = %q", got)
	}
	if got := StripInternalReminders(note); got != "" {
		t.Fatalf("image-only text = %q", got)
	}
	// Agents derive their own titles: flattened, and cut anywhere.
	flat := strings.Join(strings.Fields("看图 "+note), " ")
	for _, title := range []string{flat, flat[:len(flat)-20]} {
		if got := TitleFromText(title); got != "看图" {
			t.Errorf("title of %q = %q", title, got)
		}
	}
	for _, typed := range []string{"<attached_files> 这个标签是什么？", "写一个 <attached_files>\n- a\n</attached_files> 的例子"} {
		if got := StripInternalReminders(typed); got != typed {
			t.Errorf("typed text changed: %q", got)
		}
	}
}
