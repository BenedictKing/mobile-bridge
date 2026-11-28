// Package atomicfile publishes private files by renaming a completed temporary
// file in the same directory. It does not sync files or coordinate writers.
package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
)

// Write replaces path with data using a temporary file created with mode 0600.
// The parent directory must already exist.
func Write(path string, data []byte) error {
	file, err := os.CreateTemp(parentDirectory(path), ".bridge-*.tmp")
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// WriteWithParents creates missing directories with mode 0700 before writing.
func WriteWithParents(path string, data []byte) error {
	if err := os.MkdirAll(parentDirectory(path), 0o700); err != nil {
		return err
	}
	return Write(path, data)
}

func parentDirectory(path string) string {
	// Split preserves components such as link/.. for the OS to resolve.
	dir, _ := filepath.Split(path)
	if dir == "" || dir[len(dir)-1] == ':' {
		return dir + "." // current directory, including a drive-relative Windows path
	}
	return dir
}

// IsRenameError identifies failures publishing an already closed temporary file.
func IsRenameError(err error) bool {
	var link *os.LinkError
	return errors.As(err, &link) && link.Op == "rename"
}
