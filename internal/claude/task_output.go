package claude

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// A background Bash command streams into a file Claude Code owns,
// <tmp>/claude-<uid>/<project>/<session>/tasks/<task>.output, and the launch
// result names it. The gateway keeps that path server-side: the phone asks by
// task id and never sees or chooses a path.

// taskOutputChunk bounds one read; the first read is the file's tail.
const taskOutputChunk = 64 << 10

var (
	taskIDPattern           = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	taskOutputRootPattern   = regexp.MustCompile(`^claude(?:-[0-9]+)?$`)
	backgroundOutputPattern = regexp.MustCompile(`Output is being written to: (\S+)`)
)

// ErrTaskOutputUnknown means the session has no readable output for the task.
var ErrTaskOutputUnknown = errors.New("找不到这个后台任务的输出")

// backgroundOutputPath returns the output file a background launch names, or
// "" when it is missing or does not have Claude's task layout. The structured
// result carries it since 2.1.3xx; before that only the receipt text does,
// possibly after what the command had already printed.
func backgroundOutputPath(response *jsoncompat.Object, content any, taskID string) string {
	if response != nil {
		if path, _ := response.MustGet("backgroundOutputPath").(string); taskOutputPathValid(path, taskID) {
			return path
		}
	}
	for _, match := range backgroundOutputPattern.FindAllStringSubmatch(acpview.Text(content), -1) {
		if path := strings.TrimRight(match[1], "."); taskOutputPathValid(path, taskID) {
			return path
		}
	}
	return ""
}

// taskOutputPathValid accepts only <claude root>/<project>/<session>/tasks/<task>.output.
func taskOutputPathValid(path, taskID string) bool {
	if !taskIDPattern.MatchString(taskID) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	tasks := filepath.Dir(path)
	session := filepath.Dir(tasks)
	project := filepath.Dir(session)
	root := filepath.Dir(project)
	return filepath.Base(path) == taskID+".output" && filepath.Base(tasks) == "tasks" &&
		project != root && taskOutputRootPattern.MatchString(filepath.Base(root))
}

// readTaskOutput returns one chunk of a task's output. after < 0, or an
// offset past the end (the file was rewritten), reads the tail; otherwise it
// continues from that byte offset. A removed file answers gone, not an error.
func readTaskOutput(path, taskID string, after int64) (*jsoncompat.Object, error) {
	if !taskOutputPathValid(path, taskID) {
		return nil, ErrTaskOutputUnknown
	}
	result := jsoncompat.NewObject()
	result.Set("task", taskID)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		result.Set("gone", true)
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrTaskOutputUnknown
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Set("gone", true)
			return result, nil
		}
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, stat) {
		return nil, ErrTaskOutputUnknown
	}
	size := stat.Size()
	tail := after < 0 || after > size
	start := after
	if tail {
		start = max(0, size-taskOutputChunk)
	}
	buf := make([]byte, min(taskOutputChunk, size-start))
	n, err := file.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	buf = buf[:n]
	head := 0
	if tail && start > 0 {
		// A tail starts on a whole line, or at least on a whole character.
		if index := bytes.IndexByte(buf, '\n'); index >= 0 && index+1 < len(buf) {
			head = index + 1
		} else {
			for head < len(buf) && !utf8.RuneStart(buf[head]) {
				head++
			}
		}
	}
	end := head + completeOutput(buf[head:])
	result.Set("text", stripANSI(strings.ToValidUTF8(string(buf[head:end]), "\uFFFD")))
	result.Set("offset", jsoncompat.Num(int(start)+head))
	result.Set("next", jsoncompat.Num(int(start)+end))
	result.Set("size", jsoncompat.Num(int(size)))
	result.Set("clipped", tail && start+int64(head) > 0)
	// Only a chunk-limited read has more to fetch now; bytes held back from
	// a write in progress wait for the next poll.
	result.Set("more", start+int64(n) < size)
	return result, nil
}

// completeOutput drops a trailing partial character or escape sequence that
// the writer has not finished, so the next read starts on it.
func completeOutput(data []byte) int {
	end := len(data)
	for i := end - 1; i >= 0 && i >= end-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:end]) {
				end = i
			}
			break
		}
	}
	// Escape sequences never span lines, so a stray ESC before a newline is
	// left alone rather than held back forever.
	if escape := bytes.LastIndexByte(data[:end], 0x1b); escape >= 0 && end-escape <= 64 && bytes.IndexByte(data[escape:end], '\n') < 0 {
		if loc := ansiSequence.FindIndex(data[escape:end]); loc == nil || loc[0] != 0 {
			end = escape
		}
	}
	return end
}
