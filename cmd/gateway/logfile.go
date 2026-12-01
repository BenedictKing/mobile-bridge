package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// reopenCheckInterval bounds how often a write re-stats the log path.
const reopenCheckInterval = 10 * time.Second

// reopeningLog appends to a log file and reopens it when the path disappears
// or is replaced. launchd's StandardOutPath keeps writing to an unlinked inode
// once a cleaner deletes the file, silently losing every later line; routing
// the log package through this writer keeps the path readable.
type reopeningLog struct {
	path      string
	mu        sync.Mutex
	file      *os.File
	checkedAt time.Time
	fallback  io.Writer
}

func openReopeningLog(path string, fallback io.Writer) *reopeningLog {
	return &reopeningLog{path: path, fallback: fallback}
}

func (l *reopeningLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil || time.Since(l.checkedAt) >= reopenCheckInterval {
		l.checkedAt = time.Now()
		l.ensureLocked()
	}
	if l.file == nil {
		return l.fallback.Write(data)
	}
	return l.file.Write(data)
}

// ensureLocked reopens the file unless the open handle still is the path.
func (l *reopeningLog) ensureLocked() {
	if l.file != nil {
		onDisk, pathErr := os.Stat(l.path)
		open, fileErr := l.file.Stat()
		if pathErr == nil && fileErr == nil && os.SameFile(onDisk, open) {
			return
		}
		_ = l.file.Close()
		l.file = nil
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(l.fallback, "gateway log %s unavailable: %v\n", l.path, err)
		return
	}
	l.file = file
}
