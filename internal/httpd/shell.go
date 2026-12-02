package httpd

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const (
	shellCommandLimit = 8 * 1024
	shellOutputLimit  = 24 * 1024
)

// shellBuffer keeps the prefix that is useful to the model without allowing a
// noisy command to grow an HTTP response or the subsequent prompt without bound.
type shellBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *shellBuffer) Write(data []byte) (int, error) {
	original := len(data)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(data) > remaining {
			data = data[:remaining]
			b.truncated = true
		}
		_, _ = b.buffer.Write(data)
	} else if original > 0 {
		b.truncated = true
	}
	return original, nil
}

func shellCommandContext(ctx context.Context, cwd, input string) *exec.Cmd {
	var command *exec.Cmd
	if runtime.GOOS == "windows" {
		shell := os.Getenv("COMSPEC")
		if shell == "" {
			shell = "cmd.exe"
		}
		command = exec.CommandContext(ctx, shell, "/D", "/S", "/C", input)
	} else {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		command = exec.CommandContext(ctx, shell, "-lc", input)
	}
	command.Dir = cwd
	return command
}

// handleShell executes an explicit ! command independently of the agent. The
// caller sends the returned record through the normal composer afterwards, so
// transport retries never execute the command a second time.
func (h *handler) handleShell(bridge SessionBridge, threadID string, body *jsoncompat.Object) {
	input := stringField(body, "command")
	if strings.TrimSpace(input) == "" {
		h.fail(http.StatusBadRequest, errorBody("命令内容不能为空"))
		return
	}
	if len(input) > shellCommandLimit {
		h.fail(http.StatusBadRequest, errorBody("命令过长，请拆成较短的命令"))
		return
	}
	view, _ := bridge.View(threadID).(*jsoncompat.Object)
	cwd := stringField(view, "cwd")
	if cwd == "" {
		h.fail(http.StatusConflict, errorBody("找不到这个会话的工作目录，请稍后刷新列表"))
		return
	}
	command := shellCommandContext(h.request.Context(), cwd, input)
	stdout := &shellBuffer{limit: shellOutputLimit}
	stderr := &shellBuffer{limit: shellOutputLimit}
	command.Stdout = stdout
	command.Stderr = stderr
	started := time.Now()
	err := command.Run()
	exitCode := 0
	if err != nil {
		var exitError *exec.ExitError
		switch {
		case errors.As(err, &exitError):
			exitCode = exitError.ExitCode()
		case h.request.Context().Err() != nil:
			exitCode = -1
		default:
			exitCode = 127
			_, _ = stderr.Write([]byte(err.Error()))
		}
	}
	result := jsoncompat.NewObject()
	result.Set("command", input)
	result.Set("cwd", cwd)
	result.Set("exitCode", jsoncompat.Num(exitCode))
	result.Set("stdout", strings.ToValidUTF8(stdout.buffer.String(), "�"))
	result.Set("stderr", strings.ToValidUTF8(stderr.buffer.String(), "�"))
	result.Set("stdoutTruncated", stdout.truncated)
	result.Set("stderrTruncated", stderr.truncated)
	result.Set("durationMs", jsoncompat.Num64(time.Since(started).Milliseconds()))
	h.output(http.StatusOK, result, contentTypeJSON, "")
}
