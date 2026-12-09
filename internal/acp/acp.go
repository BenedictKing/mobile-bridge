// Package acp is the Go port of bridge/agents/acp.py: the ACP stdio
// transport (NDJSON JSON-RPC 2.0 over pipes). The wire contract — default
// Python separators, sequential integer ids, banner tolerance, reverse
// requests, the -32000 auth code — is enforced against conformance/acp
// goldens produced by driving both implementations against the same fake
// agent process.
package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// One NDJSON frame may never exceed 64MB; a larger line breaks the framing.
const MaxLine = 64 * 1024 * 1024

const authRequiredCode = -32000

// ErrorKind mirrors the Python exception subclass names.
type ErrorKind string

const (
	KindError        ErrorKind = "AcpError"
	KindUnavailable  ErrorKind = "AcpUnavailable"
	KindWriteUnknown ErrorKind = "AcpWriteUnknown"
	KindTimeout      ErrorKind = "AcpTimeout"
	KindProtocol     ErrorKind = "AcpProtocol"
	KindAuthRequired ErrorKind = "AcpAuthRequired"
)

// Error mirrors AcpError; JSON-RPC error objects keep their code and data.
type Error struct {
	Message string
	Code    any
	Data    any
	Kind    ErrorKind
}

func (e *Error) Error() string { return e.Message }

func unavailable() *Error {
	return &Error{Message: "Agent 进程已退出；操作结果未知", Kind: KindUnavailable}
}

func notSubmitted() *Error {
	return &Error{Message: "Agent 进程已退出；请求尚未发送", Kind: KindUnavailable}
}

func writeUnknown() *Error {
	return &Error{Message: "Agent 请求写入中断；操作结果未知", Kind: KindWriteUnknown}
}

// Delivery is the outcome of one submitted request: either a Value or an
// Err. Exported so idle-timeout owners can wait on the channel in slices.
type Delivery struct {
	Value any
	Err   *Error
}

// Process mirrors AcpProcess: one ACP agent subprocess with serialized
// writes and paired waiters.
type Process struct {
	OnNotification func(*jsoncompat.Object)
	OnRequest      func(message *jsoncompat.Object, respond func(any))
	OnClose        func()

	Capabilities *jsoncompat.Object
	AgentInfo    *jsoncompat.Object
	AuthMethods  *jsoncompat.Array

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser

	mu      sync.Mutex
	pending map[string]chan Delivery
	nextID  int
	closed  bool
	// finished is set under mu in the same step finishUnavailable reads
	// OnClose, so SetOnClose can tell whether it missed the callback.
	finished bool
	writeMu  sync.Mutex
	done     chan struct{}
	finish   sync.Once
}

// Start launches the agent process and its reader loop.
func Start(argv []string) (*Process, error) {
	process := &Process{pending: map[string]chan Delivery{}, done: make(chan struct{})}
	process.cmd = exec.Command(argv[0], argv[1:]...)
	stdin, err := process.cmd.StdinPipe()
	if err != nil {
		return nil, &Error{Message: fmt.Sprintf("无法启动 Agent 进程：%s", err), Kind: KindUnavailable}
	}
	stdout, err := process.cmd.StdoutPipe()
	if err != nil {
		return nil, &Error{Message: fmt.Sprintf("无法启动 Agent 进程：%s", err), Kind: KindUnavailable}
	}
	process.stdin, process.stdout = stdin, stdout
	stderr, err := process.cmd.StderrPipe()
	if err != nil {
		return nil, &Error{Message: fmt.Sprintf("无法启动 Agent 进程：%s", err), Kind: KindUnavailable}
	}
	if err := process.cmd.Start(); err != nil {
		return nil, &Error{Message: fmt.Sprintf("无法启动 Agent 进程：%s", err), Kind: KindUnavailable}
	}
	pid, name, started := process.cmd.Process.Pid, filepath.Base(argv[0]), time.Now()
	// Drain stderr so a chatty agent cannot block; keep only its tail, which
	// is logged when the process exits (stderr EOF) for post-mortem diagnosis.
	// Silent exits are not logged: list probes spawn a process every ~10s.
	go func() {
		if output := drainTail(stderr, stderrTailBytes); output != "" {
			log.Printf("acp process %s pid=%d exited after %s; stderr tail:\n%s",
				name, pid, time.Since(started).Round(time.Millisecond), output)
		}
	}()
	go process.readLoop()
	return process, nil
}

const stderrTailBytes = 2048

// stderrNoisePrefixes are diagnostic lines some adapters print for every
// unrecognized SDK message (claude-agent-acp: "Unexpected case: {...}"). They
// carry no failure signal and would crowd the real error out of the tail.
var stderrNoisePrefixes = [][]byte{[]byte("Unexpected case:")}

func isStderrNoise(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	for _, prefix := range stderrNoisePrefixes {
		if bytes.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// drainTail reads reader to EOF and returns at most limit trailing bytes,
// dropping known noise lines (only their count is kept) so the tail keeps the
// actual failure output. Over-long lines are classified by their first chunk.
func drainTail(reader io.Reader, limit int) string {
	buffered := bufio.NewReaderSize(reader, 4096)
	tail := make([]byte, 0, limit)
	skipped := 0
	partial, noise := false, false
	for {
		chunk, err := buffered.ReadSlice('\n')
		if !partial {
			noise = isStderrNoise(chunk)
		}
		partial = err == bufio.ErrBufferFull
		if noise {
			if !partial && len(chunk) > 0 {
				skipped++
			}
		} else {
			tail = append(tail, chunk...)
			if len(tail) > limit {
				tail = append(tail[:0], tail[len(tail)-limit:]...)
			}
		}
		if err != nil && err != bufio.ErrBufferFull {
			break
		}
	}
	output := strings.TrimSpace(string(tail))
	if skipped > 0 {
		output = strings.TrimSpace(output + fmt.Sprintf("\n（已省略 %d 行 Unexpected case 诊断输出）", skipped))
	}
	return output
}

// StartSocket connects to an external ACP host. The host owns the agent
// process, so closing this Process only disconnects the gateway transport.
func StartSocket(path string) (*Process, error) {
	conn, err := net.Dial("unix", path)
	if err != nil {
		return nil, &Error{Message: fmt.Sprintf("无法连接 Agent Host：%s", err), Kind: KindUnavailable}
	}
	return StartTransport(conn, nil), nil
}

// StartTransport shares JSON-RPC correlation over a caller-owned transport.
// Configure callbacks before starting the reader so early events cannot race it.
func StartTransport(stream io.ReadWriteCloser, configure func(*Process)) *Process {
	process := &Process{pending: map[string]chan Delivery{}, done: make(chan struct{}), stdin: stream, stdout: stream}
	if configure != nil {
		configure(process)
	}
	go process.readLoop()
	return process
}

func (p *Process) send(message *jsoncompat.Object) error {
	data := append(jsoncompat.EncodePythonDefault(message), '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return notSubmitted()
	}
	if _, err := p.stdin.Write(data); err != nil {
		return writeUnknown()
	}
	return nil
}

// Submit mirrors submit: register and send; returns the id lexeme and a
// channel delivering the outcome.
func (p *Process) Submit(method string, params *jsoncompat.Object) (string, <-chan Delivery, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return "", nil, notSubmitted()
	}
	ident := jsoncompat.Num(p.nextID)
	p.nextID++
	channel := make(chan Delivery, 1)
	p.pending[ident.String()] = channel
	p.mu.Unlock()
	message := jsoncompat.NewObject()
	message.Set("jsonrpc", "2.0")
	message.Set("id", ident)
	message.Set("method", method)
	message.Set("params", params)
	if err := p.send(message); err != nil {
		p.mu.Lock()
		delete(p.pending, ident.String())
		p.mu.Unlock()
		return "", nil, err
	}
	return ident.String(), channel, nil
}

// Request mirrors request: send and wait with a timeout.
func (p *Process) Request(method string, params *jsoncompat.Object, timeout time.Duration) (any, error) {
	ident, channel, err := p.Submit(method, params)
	if err != nil {
		return nil, err
	}
	select {
	case outcome := <-channel:
		if outcome.Err != nil {
			return nil, outcome.Err
		}
		return outcome.Value, nil
	case <-time.After(timeout):
		p.discard(ident)
		return nil, &Error{Message: "Agent 请求超时：" + method, Kind: KindTimeout}
	}
}

// Initialize mirrors the ACP handshake and captures agent metadata.
func (p *Process) Initialize(timeout time.Duration) (any, error) {
	fs := jsoncompat.NewObject()
	fs.Set("readTextFile", false)
	fs.Set("writeTextFile", false)
	capabilities := jsoncompat.NewObject()
	capabilities.Set("fs", fs)
	capabilities.Set("terminal", false)
	capabilities.Set("plan", jsoncompat.NewObject())
	elicitation := jsoncompat.NewObject()
	elicitation.Set("form", jsoncompat.NewObject())
	capabilities.Set("elicitation", elicitation)
	params := jsoncompat.NewObject()
	params.Set("protocolVersion", jsoncompat.Num(1))
	params.Set("clientCapabilities", capabilities)
	result, err := p.Request("initialize", params, timeout)
	if err != nil {
		return nil, err
	}
	resultObject, _ := result.(*jsoncompat.Object)
	if resultObject == nil {
		resultObject = jsoncompat.NewObject()
	}
	p.Capabilities, _ = truthyOr(resultObject.MustGet("agentCapabilities"),
		any(jsoncompat.NewObject())).(*jsoncompat.Object)
	p.AgentInfo, _ = truthyOr(resultObject.MustGet("agentInfo"),
		any(jsoncompat.NewObject())).(*jsoncompat.Object)
	if methods := arrOf(resultObject.MustGet("authMethods")); methods != nil {
		p.AuthMethods = methods
	} else {
		p.AuthMethods = &jsoncompat.Array{}
	}
	return result, nil
}

func truthyOr(value, fallback any) any {
	if jsoncompat.Truthy(value) {
		return value
	}
	return fallback
}

func arrOf(value any) *jsoncompat.Array {
	array, _ := value.(*jsoncompat.Array)
	return array
}

// Notify mirrors notify: no id, no response expected.
func (p *Process) Notify(method string, params *jsoncompat.Object) error {
	message := jsoncompat.NewObject()
	message.Set("jsonrpc", "2.0")
	message.Set("method", method)
	message.Set("params", params)
	return p.send(message)
}

// Respond mirrors respond: answer one reverse request.
func (p *Process) Respond(requestID any, result any) error {
	message := jsoncompat.NewObject()
	message.Set("jsonrpc", "2.0")
	message.Set("id", requestID)
	message.Set("result", result)
	return p.send(message)
}

// RespondError mirrors respond_error.
func (p *Process) RespondError(requestID any, code int, message string) error {
	failure := jsoncompat.NewObject()
	failure.Set("code", jsoncompat.Num(code))
	failure.Set("message", message)
	envelope := jsoncompat.NewObject()
	envelope.Set("jsonrpc", "2.0")
	envelope.Set("id", requestID)
	envelope.Set("error", failure)
	return p.send(envelope)
}

// Close mirrors close: stdin EOF, terminate, wait, then kill.
func (p *Process) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	_ = p.stdin.Close()
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = p.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = p.cmd.Process.Kill()
		}
	}
	p.finishUnavailable()
	if p.stdout != nil {
		_ = p.stdout.Close()
	}
}

// discard removes a timed-out request so a late response cannot retain a
// waiter or consume a future request's bookkeeping.
func (p *Process) discard(ident string) {
	p.mu.Lock()
	delete(p.pending, ident)
	p.mu.Unlock()
}

// Discard exposes the timed-out request cleanup to idle-timeout owners that
// abandon a prompt without waiting for its answer.
func (p *Process) Discard(ident string) { p.discard(ident) }

// SetOnClose installs the close callback after Start. The reader goroutine may
// already have observed EOF (an Agent that exits right after spawning), so the
// assignment takes the same lock finishUnavailable reads under, and a process
// that already finished runs the callback immediately instead of never.
func (p *Process) SetOnClose(onClose func()) {
	p.mu.Lock()
	p.OnClose = onClose
	finished := p.finished
	p.mu.Unlock()
	if finished && onClose != nil {
		onClose()
	}
}

// finishUnavailable wakes every waiter exactly once. Reader EOF and explicit
// Close can race when an Agent exits while the gateway is shutting down.
func (p *Process) finishUnavailable() {
	p.finish.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.finished = true
		onClose := p.OnClose
		p.mu.Unlock()
		p.failAll(unavailable())
		close(p.done)
		if onClose != nil {
			onClose()
		}
	})
}

func (p *Process) failAll(failure *Error) {
	p.mu.Lock()
	pending := p.pending
	p.pending = map[string]chan Delivery{}
	p.mu.Unlock()
	for _, channel := range pending {
		channel <- Delivery{Err: failure}
	}
}

func (p *Process) readLoop() {
	reader := bufio.NewReaderSize(p.stdout, 64*1024)
	for {
		line, err := readLine(reader)
		if err != nil {
			p.finishUnavailable()
			return
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		value, parseErr := jsoncompat.Unmarshal([]byte(trimmed))
		if parseErr != nil {
			// Real agents print banners; one bad line never kills the stream.
			continue
		}
		message, _ := value.(*jsoncompat.Object)
		if message == nil {
			continue
		}
		p.dispatch(message)
	}
}

// readLine mirrors readline semantics without bufio.Scanner's token cap.
func readLine(reader *bufio.Reader) (string, error) {
	var builder strings.Builder
	for {
		chunk, isPrefix, err := reader.ReadLine()
		builder.Write(chunk)
		if err != nil {
			return builder.String(), err
		}
		if !isPrefix {
			return builder.String(), nil
		}
	}
}

func (p *Process) dispatch(message *jsoncompat.Object) {
	_, hasMethod := message.Get("method")
	idValue, hasID := message.Get("id")
	if hasMethod && hasID {
		if p.OnRequest == nil {
			_ = p.RespondError(idValue, -32601, "Method not found")
			return
		}
		p.OnRequest(message, func(result any) { _ = p.Respond(idValue, result) })
		return
	}
	if hasID {
		p.mu.Lock()
		channel := p.pending[idKey(idValue)]
		delete(p.pending, idKey(idValue))
		p.mu.Unlock()
		if channel == nil {
			return
		}
		if failure := objOf(message.MustGet("error")); failure != nil {
			text := "Agent 请求失败"
			if message, ok := failure.MustGet("message").(string); ok && message != "" {
				text = message
			}
			// ACP SDK 把 Agent 抛出的普通 Error 包成 -32603「Internal error」，真实原因只在
			// data.details（zcode 会话被后端清理即此形态）：仅对这个空泛文案拼回 details
			// （有界 300 rune），其余错误文本原样保留，既有子串判定与 parity 不受影响。
			if data := objOf(failure.MustGet("data")); data != nil && text == "Internal error" {
				if details, _ := data.MustGet("details").(string); strings.TrimSpace(details) != "" {
					if runes := []rune(details); len(runes) > 300 {
						details = string(runes[:300])
					}
					text += ": " + details
				}
			}
			kind := KindError
			code := failure.MustGet("code")
			if number, ok := code.(json.Number); ok {
				if parsed, err := number.Float64(); err == nil && parsed == authRequiredCode {
					kind = KindAuthRequired
				}
			}
			channel <- Delivery{Err: &Error{Message: text, Code: code,
				Data: failure.MustGet("data"), Kind: kind}}
			return
		}
		result, _ := message.Get("result")
		channel <- Delivery{Value: result}
		return
	}
	if hasMethod && p.OnNotification != nil {
		p.OnNotification(message)
	}
}

func objOf(value any) *jsoncompat.Object {
	object, _ := value.(*jsoncompat.Object)
	return object
}

func idKey(value any) string {
	return string(jsoncompat.EncodeCompact(value))
}

var _ = json.Marshal
var _ = errors.New
