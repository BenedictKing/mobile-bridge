package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A cleaner deleting the log must not swallow later lines: the next write
// past the check interval recreates the file at the same path.
func TestReopeningLogRecreatesDeletedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	var fallback bytes.Buffer
	writer := openReopeningLog(path, &fallback)
	if _, err := writer.Write([]byte("first\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writer.checkedAt = time.Now().Add(-reopenCheckInterval)
	if _, err := writer.Write([]byte("second\n")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "second\n" {
		t.Fatalf("log not recreated: %q %v", raw, err)
	}
	if fallback.Len() != 0 {
		t.Fatalf("unexpected fallback output: %q", fallback.String())
	}
}

func TestReopeningLogFallsBackWhenUnwritable(t *testing.T) {
	var fallback bytes.Buffer
	writer := openReopeningLog(filepath.Join(t.TempDir(), "missing", "gateway.log"), &fallback)
	if _, err := writer.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fallback.String(), "unavailable") || !strings.HasSuffix(fallback.String(), "line\n") {
		t.Fatalf("fallback should get the warning and the line: %q", fallback.String())
	}
}
