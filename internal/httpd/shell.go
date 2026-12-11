package httpd

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/google/uuid"
)

const (
	shellCommandLimit = 8 * 1024
	shellOutputLimit  = 24 * 1024

	// shellPrompt / shellOpen / shellClose mirror web/shell-command.js: the
	// result message is both the model prompt and the transcript record the
	// UI renders as a command card.
	shellPrompt = "以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。"
	shellOpen   = "<mobile-bridge-shell>"
	shellClose  = "</mobile-bridge-shell>"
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

// handleShell serves POST /api/sessions/<id>/shell. {command} starts an
// explicit ! command in the session directory, independently of the agent;
// {run, action:"cancel"} stops one.
//
// A client that declares async:true gets the run back at once and follows it
// through GET …/shell and timeline meta; the gateway hands the finished record
// to the agent itself, so neither a lost answer nor a closed page loses it. An
// older client still waits here for the command and sends the returned record
// through the composer itself, so transport retries never execute the command
// a second time either way.
func (h *handler) handleShell(bridge SessionBridge, threadID string, body *jsoncompat.Object) {
	if stringField(body, "action") == "cancel" {
		h.cancelShellRun(threadID, stringField(body, "run"))
		return
	}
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
	if async, _ := body.MustGet("async").(bool); async {
		h.startShellRun(threadID, input, cwd, stringField(body, "id"))
		return
	}
	h.runShellSync(threadID, input, cwd)
}

// startShellRun answers with the run as soon as the command is launched.
func (h *handler) startShellRun(threadID, input, cwd, requestID string) {
	id := requestID
	if id == "" {
		id = uuid.NewString()
	} else if _, err := uuid.Parse(id); err != nil {
		h.fail(http.StatusBadRequest, errorBody("命令运行标识无效"))
		return
	}
	if run := h.server.shellRunLookup(threadID, id); run != nil {
		// The answer to this request was lost: return the run, never a second.
		if run.command != input {
			h.fail(http.StatusBadRequest, errorBody("同一运行标识不能用于不同的命令"))
			return
		}
		h.output(http.StatusOK, h.server.shellRunView(run, false), contentTypeJSON, "")
		return
	}
	run := h.server.shellRunStart(threadID, id, input, cwd, true)
	h.output(http.StatusOK, h.server.shellRunView(run, false), contentTypeJSON, "")
}

// runShellSync is the contract before runs went async: the response is the
// finished record and the page sends it on. The run leaves no card and is
// never delivered by the gateway.
func (h *handler) runShellSync(threadID, input, cwd string) {
	run := h.server.shellRunStart(threadID, uuid.NewString(), input, cwd, false)
	defer h.server.shellRunDrop(threadID, run.id)
	select {
	case <-run.done:
	case <-h.request.Context().Done():
		run.stop(true)
		<-run.done
	}
	run.mu.Lock()
	result := run.resultLocked()
	duration := run.endedAt.Sub(run.startedAt)
	run.mu.Unlock()
	output := jsoncompat.NewObject()
	output.Set("command", result.command)
	output.Set("cwd", result.cwd)
	output.Set("exitCode", jsoncompat.Num(result.exitCode))
	output.Set("stdout", result.stdout)
	output.Set("stderr", result.stderr)
	output.Set("stdoutTruncated", result.stdoutTruncated)
	output.Set("stderrTruncated", result.stderrTruncated)
	output.Set("durationMs", jsoncompat.Num64(duration.Milliseconds()))
	h.output(http.StatusOK, output, contentTypeJSON, "")
}

// cancelShellRun asks the command to stop; the answer reports the request,
// not the exit.
func (h *handler) cancelShellRun(threadID, id string) {
	run := h.server.shellRunLookup(threadID, id)
	if run == nil {
		h.fail(http.StatusNotFound, errorBody("找不到这条命令的运行记录"))
		return
	}
	run.stop(false)
	h.output(http.StatusOK, h.server.shellRunView(run, false), contentTypeJSON, "")
}

// readShellRun serves GET …/shell?run=<id>[&after=<revision>][&wait=<s>]:
// the run with its output so far, held until the output passes `after` or
// the command ends. `wait` keeps one request open instead of a poll storm.
func (h *handler) readShellRun(threadID string, query map[string][]string) {
	run := h.server.shellRunLookup(threadID, queryValue(query, "run", ""))
	if run == nil {
		h.fail(http.StatusNotFound, errorBody("找不到这条命令的运行记录"))
		return
	}
	wait := time.Duration(intQuery(query, "wait", 0)) * time.Second
	if wait > shellRunMaxWait {
		wait = shellRunMaxWait
	}
	run.waitOutput(h.request.Context(), intQuery(query, "after", -1), wait)
	if h.request.Context().Err() != nil {
		return
	}
	h.output(http.StatusOK, h.server.shellRunView(run, false), contentTypeJSON, "")
}

// shellEnvelope mirrors web/shell-command.js format(): the result message is
// both the model prompt and the transcript record the UI recognizes. Output
// that escapes heavily can outgrow the ledger's size limit; it is cut back
// (marked like a capped stream) until the message fits.
func shellEnvelope(result shellRunResult, limit int) string {
	build := func() string {
		lines := []string{"! " + result.command, shellPrompt, shellOpen,
			shellTag("command", result.command), shellTag("cwd", result.cwd),
			shellTag("exit-code", strconv.Itoa(result.exitCode))}
		if result.cancelled {
			lines = append(lines, shellTag("cancelled", "true"))
		}
		lines = append(lines, shellTag("stdout", result.stdout), shellTag("stderr", result.stderr))
		if result.stdoutTruncated {
			lines = append(lines, shellTag("stdout-truncated", "true"))
		}
		if result.stderrTruncated {
			lines = append(lines, shellTag("stderr-truncated", "true"))
		}
		return strings.Join(append(lines, shellClose), "\n")
	}
	text := build()
	for len(text) > limit && (result.stdout != "" || result.stderr != "") {
		result.stdout, result.stdoutTruncated = shellHalve(result.stdout, result.stdoutTruncated)
		result.stderr, result.stderrTruncated = shellHalve(result.stderr, result.stderrTruncated)
		text = build()
	}
	return text
}

// shellHalve keeps the first half of a stream, on a rune boundary.
func shellHalve(text string, truncated bool) (string, bool) {
	if text == "" {
		return "", truncated
	}
	cut := len(text) / 2
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

func shellEscape(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	return strings.ReplaceAll(value, ">", "&gt;")
}

func shellTag(name, value string) string {
	return "<" + name + ">" + shellEscape(value) + "</" + name + ">"
}
