package atomicfile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestWriteDirectoryAndFileContract(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "nested")
	path := filepath.Join(dir, "state.json")
	if err := Write(path, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing parent: %v", err)
	}
	data := []byte("old\n")
	if err := WriteWithParents(path, data); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for name, forbidden := range map[string]os.FileMode{dir: 0o077, path: 0o177} {
			info, err := os.Stat(name)
			if err != nil || info.Mode().Perm()&forbidden != 0 {
				t.Fatalf("private permissions for %s: %v, %v", name, info, err)
			}
		}
	}
	if err := Write(path, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || len(got) != 0 {
		t.Fatalf("empty replacement: %q, %v", got, err)
	}
}

func TestFailedRenameCleansOnlyThisWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	siblings := []string{target + ".tmp", filepath.Join(dir, ".bridge-other.tmp")}
	for _, name := range siblings {
		if err := os.WriteFile(name, []byte("pre-existing"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Write(target, []byte("next")); !IsRenameError(err) {
		t.Fatalf("expected rename failure: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("unexpected files after failed rename: %v, %v", entries, err)
	}
	for _, name := range siblings {
		if got, err := os.ReadFile(name); err != nil || string(got) != "pre-existing" {
			t.Fatalf("changed pre-existing file %s: %q, %v", name, got, err)
		}
	}
}

func TestReplacementPreservesOpenReader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open reader can prevent replacement on Windows")
	}
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := Write(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "old" {
		t.Fatalf("changed the old reader's snapshot: %q, %v", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("new snapshot: %q, %v", got, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o177 != 0 {
		t.Fatalf("replacement permissions: %v, %v", info, err)
	}
}

func TestParentFollowsFilesystemPathResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tests Unix symbolic link resolution")
	}
	root := t.TempDir()
	child := filepath.Join(root, "actual", "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	path := link + "/../snapshots/state"
	if err := WriteWithParents(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "actual", "snapshots", "state")); err != nil || string(got) != "two" {
		t.Fatalf("wrong destination: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "snapshots")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected lexical directory: %v", err)
	}
}

func TestConcurrentReplacementsPublishACompletePayload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap")
	start := make(chan struct{})
	var writers sync.WaitGroup
	for i := range 12 {
		writers.Go(func() {
			<-start
			if err := Write(path, bytes.Repeat([]byte{byte(i)}, 32768)); err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		})
	}
	close(start)
	writers.Wait()
	got, err := os.ReadFile(path)
	if err != nil || len(got) != 32768 || got[0] >= 12 || bytes.Count(got, got[:1]) != len(got) {
		t.Fatalf("invalid published snapshot: %d bytes, %v", len(got), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files after concurrent writes: %v, %v", entries, err)
	}
}
