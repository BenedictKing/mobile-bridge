package uploads

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/google/uuid"
)

func TestFolderUploadKeepsStructureAndResolvesToDirectory(t *testing.T) {
	manager := New(t.TempDir())
	id := uuid.NewString()
	if _, err := manager.PutFolderFile("thread-1", id, "src", "main.go", []byte("package main")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.PutFolderFile("thread-1", id, "src", "lib/util/__init__.py", nil); err != nil {
		t.Fatalf("empty files inside a folder are kept: %v", err)
	}
	row, err := manager.PutFolderFile("thread-1", id, "src", "main.go", []byte("package main"))
	if err != nil || row.MustGet("folder") != true || row.MustGet("files").(interface{ String() string }).String() != "2" {
		t.Fatalf("idempotent resend: %v %v", row, err)
	}
	stored, err := manager.Get("thread-1", id)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := stored.MustGet("localPath").(string)
	if filepath.Base(root) != "src" {
		t.Fatalf("localPath should be the folder itself: %s", root)
	}
	if data, err := os.ReadFile(filepath.Join(root, "main.go")); err != nil || string(data) != "package main" {
		t.Fatalf("main.go: %q %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(root, "lib", "util", "__init__.py")); err != nil || info.Size() != 0 {
		t.Fatalf("nested file: %v", err)
	}
}

func TestFolderUploadRejectsUnsafePathsAndConflicts(t *testing.T) {
	manager := New(t.TempDir())
	id := uuid.NewString()
	for _, rel := range []string{"../escape", "a/../../b", "/abs", "a//b", "a\\b", ".", "a/./b"} {
		if _, err := manager.PutFolderFile("thread-1", id, "src", rel, []byte("x")); err == nil {
			t.Fatalf("path %q should be rejected", rel)
		}
	}
	if _, err := manager.PutFolderFile("thread-1", id, "src", "a.txt", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.PutFolderFile("thread-1", id, "src", "a.txt", []byte("two")); err == nil {
		t.Fatal("different content under the same path must be rejected")
	}
	if _, err := manager.PutFolderFile("thread-1", id, "other", "b.txt", []byte("x")); err == nil {
		t.Fatal("a folder id cannot be reused under another name")
	}
	if _, err := manager.Put("thread-1", id, "src", []byte("x")); err == nil {
		t.Fatal("a folder id cannot be reused for a single file")
	}
	file := uuid.NewString()
	if _, err := manager.Put("thread-1", file, "a.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.PutFolderFile("thread-1", file, "a.txt", "b.txt", []byte("x")); err == nil {
		t.Fatal("a single-file id cannot become a folder")
	}
}

func TestFolderUploadCapsFileCount(t *testing.T) {
	manager := New(t.TempDir())
	id := uuid.NewString()
	for i := 0; i < MaxFolderFiles; i++ {
		if _, err := manager.PutFolderFile("thread-1", id, "src", "f"+strconv.Itoa(i), []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.PutFolderFile("thread-1", id, "src", "one-more", []byte("x")); err == nil {
		t.Fatalf("file %d must be rejected", MaxFolderFiles+1)
	}
	if _, err := manager.PutFolderFile("thread-1", id, "src", "f0", []byte("x")); err != nil {
		t.Fatalf("resending a stored file stays idempotent at the cap: %v", err)
	}
}
