package uploads

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func storedPath(t *testing.T, manager *Manager, thread, id string) string {
	t.Helper()
	row, err := manager.Get(thread, id)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := row.MustGet("localPath").(string)
	return path
}

func TestUploadKeepsItsNameOnDisk(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nrest")
	jpeg := []byte("\xff\xd8\xffrest")
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"需求 说明 (终稿).md": {[]byte("text"), "需求 说明 (终稿).md"},
		"Makefile":      {[]byte("all:"), "Makefile"},
		"截图.PNG":        {png, "截图.PNG"},
		"照片.jpeg":       {jpeg, "照片.jpeg"},
		"wrong.png":     {jpeg, "wrong.png.jpg"},
		"image":         {png, "image.png"},
		"thumb.webp":    {[]byte("not an image"), "thumb.webp"},
		`a:b"c?.txt`:    {[]byte("x"), "a_b_c_.txt"},
		"CON.txt":       {[]byte("x"), "_CON.txt"},
		"...":           {[]byte("x"), "_"},
	} {
		manager, id := New(t.TempDir()), uuid.NewString()
		row, err := manager.Put("thread-1", id, name, tc.data)
		if err != nil || row.MustGet("name") != name {
			t.Fatalf("%q: row=%v err=%v", name, row, err)
		}
		path := storedPath(t, manager, "thread-1", id)
		if filepath.Base(path) != tc.want {
			t.Errorf("%q stored as %q, want %q", name, filepath.Base(path), tc.want)
		}
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, tc.data) {
			t.Errorf("%q: stored %q, %v", name, data, err)
		}
	}
}

func TestThumbnailNeverReplacesAnUploadOfThatName(t *testing.T) {
	manager, id := New(t.TempDir()), uuid.NewString()
	original := append([]byte("RIFF1234WEBP"), bytes.Repeat([]byte("o"), 32)...)
	if _, err := manager.Put("thread-1", id, "thumb.webp", original); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SetThumb("thread-1", id, []byte("RIFF1234WEBPthumb"), 6, 4); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(storedPath(t, manager, "thread-1", id)); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("original overwritten: %q %v", data, err)
	}
}

func TestAdoptCopiesADraftsUploads(t *testing.T) {
	manager := New(t.TempDir())
	file, folder, gone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := manager.Put("old-chat", file, "说明.md", []byte("body")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a.txt", "sub/b.txt"} {
		if _, err := manager.PutFolderFile("old-chat", folder, "资料", rel, []byte(rel)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // a repeated call answers with the copies already made
		rows, err := manager.Adopt("old-chat", "new-chat", []string{file, gone, folder})
		if err != nil || len(rows) != 2 || rows[0].MustGet("id") != file || rows[1].MustGet("folder") != true {
			t.Fatalf("rows=%v err=%v", rows, err)
		}
		if _, leaked := rows[0].Get("localPath"); leaked {
			t.Fatal("path left the gateway")
		}
	}
	// The copies must survive the originals.
	if err := os.RemoveAll(filepath.Join(manager.Root, "old-chat")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(storedPath(t, manager, "new-chat", file)); err != nil || string(data) != "body" {
		t.Fatalf("file copy: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(storedPath(t, manager, "new-chat", folder), "sub", "b.txt")); err != nil || string(data) != "sub/b.txt" {
		t.Fatalf("folder copy: %q %v", data, err)
	}
	if rows := manager.Available("new-chat", []string{gone, folder, file}); len(rows) != 2 || rows[0].MustGet("id") != folder {
		t.Fatalf("available=%v", rows)
	}
	for _, pair := range [][2]string{{"../x", "new-chat"}, {"old-chat", "../x"}, {"same", "same"}} {
		if _, err := manager.Adopt(pair[0], pair[1], []string{file}); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}

func TestAdoptedUploadsStartANewRetentionPeriod(t *testing.T) {
	manager, id := New(t.TempDir()), uuid.NewString()
	if _, err := manager.Put("old-chat", id, "a.txt", []byte("a")); err != nil {
		t.Fatal(err)
	}
	row, _ := manager.Get("old-chat", id)
	row.Set("createdAt", time.Now().Add(-6*24*time.Hour).Unix())
	if err := manager.writeMeta("old-chat", id, row); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Adopt("old-chat", "new-chat", []string{id}); err != nil {
		t.Fatal(err)
	}
	manager.Collect(DefaultRetention, nil, time.Now().Add(2*24*time.Hour))
	if len(manager.Available("old-chat", []string{id})) != 0 || len(manager.Available("new-chat", []string{id})) != 1 {
		t.Fatal("the copy must outlive the original's retention period")
	}
}
