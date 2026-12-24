package uploads

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// 数据目录整体搬走后，元数据里的绝对 localPath 仍指向旧位置；Rebase 之前
// Get 会拒绝，之后单文件与文件夹附件都按新位置解析，重复调用不再改写。
func TestRebaseReanchorsMovedAttachments(t *testing.T) {
	parent := t.TempDir()
	oldDir, newDir := filepath.Join(parent, "old"), filepath.Join(parent, "new")
	old := New(oldDir)
	file, folder := uuid.NewString(), uuid.NewString()
	if _, err := old.Put("thread-1", file, "photo.png", []byte("\x89PNG\r\n\x1a\nxxxx")); err != nil {
		t.Fatal(err)
	}
	if _, err := old.PutFolderFile("thread-1", folder, "src", "lib/main.go", []byte("package main")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldDir, newDir); err != nil {
		t.Fatal(err)
	}
	moved := New(newDir)
	if _, err := moved.Get("thread-1", file); err == nil {
		t.Fatal("stale localPath should be rejected before Rebase")
	}
	count, err := moved.Rebase()
	if err != nil || count != 2 {
		t.Fatalf("rebase: %d %v", count, err)
	}
	for id, want := range map[string]string{
		file:   filepath.Join(newDir, "uploads", "thread-1", file, "internal", "original", "photo.png"),
		folder: filepath.Join(newDir, "uploads", "thread-1", folder, "internal", "src"),
	} {
		row, err := moved.Get("thread-1", id)
		if err != nil {
			t.Fatalf("get %s after rebase: %v", id, err)
		}
		if got := row.MustGet("localPath"); got != want {
			t.Fatalf("localPath = %v, want %s", got, want)
		}
	}
	if count, err := moved.Rebase(); err != nil || count != 0 {
		t.Fatalf("second rebase should be a no-op: %d %v", count, err)
	}
}

func TestRebaseWithoutUploadsDirectory(t *testing.T) {
	if count, err := New(t.TempDir()).Rebase(); err != nil || count != 0 {
		t.Fatalf("missing uploads directory: %d %v", count, err)
	}
}
