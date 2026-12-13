package codex

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acp"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

var errNativeWriterBusy = errors.New("无法接入此聊天，其他 Codex 客户端仍保持写入连接。长时间未操作也可能保持占用，请在原客户端关闭此聊天后重试，或在聊天详情切换执行方。")

// WriterConflict reports only a confirmed conflict on the current connection.
func (b *Bridge) WriterConflict(id string) bool {
	return b.ConnectionError(id) == errNativeWriterBusy.Error()
}

// Only explicitly selected threads use this runtime. Merely listing desktop
// history never resumes a thread or starts a second execution owner.
type cliRuntime struct {
	bridge    *Bridge
	daemon    bool // Only dial the existing standard daemon socket.
	connectMu sync.Mutex
	attachMu  sync.Mutex
	mu        sync.Mutex
	process   *acp.Process
	pending   map[string]*jsoncompat.Object
	lastUsed  map[string]time.Time // guarded by bridge.mu
	stop      chan struct{}
	done      chan struct{}
	stopOnce  sync.Once
}

func (b *Bridge) RegisterCLI(id, cwd string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closing {
		return
	}
	b.ensureCLIRuntimeLocked()
	b.cliThreads[id] = cwd
}

func (b *Bridge) ensureCLIRuntimeLocked() *cliRuntime {
	if b.cliThreads == nil {
		b.cliThreads = map[string]string{}
		b.cli = newCLIRuntime(b, false)
	}
	return b.cli
}

func (b *Bridge) IsCLI(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.cliThreads[id]
	return ok
}

func (b *Bridge) watchCLI(id string) (*Session, error) {
	b.mu.Lock()
	c, cwd := b.nativeRouteLocked(id)
	closing := b.closing
	b.mu.Unlock()
	if closing {
		return nil, errors.New("网关正在关闭")
	}
	if c == nil {
		return nil, errNativeRouteChanged
	}
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	return b.watchCLILocked(id, c, cwd)
}

// The caller holds attachMu through the subsequent write, excluding release.
func (b *Bridge) watchCLILocked(id string, c *cliRuntime, cwd string) (*Session, error) {
	session := b.session(id)
	b.mu.Lock()
	if b.closing {
		b.mu.Unlock()
		return session, errors.New("网关正在关闭")
	}
	route, _ := b.nativeRouteLocked(id)
	if route != c {
		b.mu.Unlock()
		return session, errNativeRouteChanged
	}
	ready := session.Connected && session.Owner == c.ownerName()
	sequence := session.Sequence
	if ready {
		c.lastUsed[id] = time.Now()
	}
	b.mu.Unlock()
	if ready {
		return session, nil
	}
	loaded, resumed, err := c.resumeForWrite(id, cwd, false)
	if err != nil {
		b.mu.Lock()
		session.Error = err.Error()
		c.changedLocked(session)
		b.mu.Unlock()
		return session, err
	}
	if !c.applyThread(loaded, resumed, true, sequence) {
		// Resume succeeded; refresh its snapshot without resuming a second time.
		if _, err := c.readThreadSnapshot(id, cwd, 30*time.Second, resumed, true); err != nil {
			return session, err
		}
	}
	b.mu.Lock()
	c.lastUsed[id] = time.Now()
	b.mu.Unlock()
	return session, nil
}

// resumeForWrite briefly retries native writer conflicts while the App unloads
// the thread. The original write is still held behind attachMu and is sent once.
func (c *cliRuntime) resumeForWrite(id, cwd string, handoff bool) (*jsoncompat.Object, *jsoncompat.Object, error) {
	const attempts = 4
	for attempt := 0; ; attempt++ {
		loaded, resumed, err := c.resumeThread(id, cwd, handoff)
		if !errors.Is(err, errNativeWriterBusy) || attempt == attempts-1 {
			return loaded, resumed, err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 500 * time.Millisecond)
		select {
		case <-c.stop:
			timer.Stop()
			return nil, nil, errors.New("网关正在关闭")
		case <-timer.C:
		}
	}
}

// resumeThread validates identity and unfinished history before acquiring a writer.
// The caller holds attachMu and publishes the selected route only after success.
func (c *cliRuntime) resumeThread(id, cwd string, handoff bool) (*jsoncompat.Object, *jsoncompat.Object, error) {
	if err := c.connect(); err != nil {
		return nil, nil, err
	}
	read, err := c.request("thread/read", object(map[string]any{"threadId": id, "includeTurns": false}), 30*time.Second)
	if err != nil {
		return nil, nil, err
	}
	thread, _ := read.MustGet("thread").(*jsoncompat.Object)
	if thread == nil || thread.MustGet("id") != id || !cliPathEqual(cliText(thread.MustGet("cwd")), cwd) {
		return nil, nil, errors.New("Codex CLI 会话身份或目录不匹配，未接管")
	}
	if c.daemon && !daemonThreadLoaded(thread) {
		return nil, nil, ErrDesktopDaemonNotLoaded
	}
	if handoff {
		if err := c.checkNativeQueue(id); err != nil {
			return nil, nil, err
		}
		switch cliStatus(thread.MustGet("status")) {
		case "notLoaded":
		case "idle":
			if err := c.requireQuiet(id); err != nil {
				return nil, nil, err
			}
		default:
			return nil, nil, errors.New("会话仍在执行或等待审批，暂不能交接")
		}
	}
	if status, ok := thread.MustGet("status").(*jsoncompat.Object); ok && status.MustGet("type") == "notLoaded" {
		history, readErr := c.request("thread/read", object(map[string]any{"threadId": id, "includeTurns": true}), 30*time.Second)
		if readErr != nil {
			return nil, nil, readErr
		}
		if saved, ok := history.MustGet("thread").(*jsoncompat.Object); ok {
			if turns := cliArray(saved.MustGet("turns")); turns != nil {
				for _, raw := range turns.Items {
					if turn, ok := raw.(*jsoncompat.Object); ok && turn.MustGet("status") == "inProgress" {
						return nil, nil, errors.New("会话历史仍显示执行中，请先在原运行时核实；未接管或重复发送")
					}
				}
			}
		}
	}
	params := object(map[string]any{"threadId": id, "excludeTurns": false})
	if !c.daemon {
		params.Set("config", object(map[string]any{"thread_unload_delay_secs": 0}))
	}
	resumed, err := c.request("thread/resume", params, 60*time.Second)
	if err != nil {
		if strings.Contains(err.Error(), "already has an active writer") {
			err = errNativeWriterBusy
		}
		return nil, nil, err
	}
	loaded, _ := resumed.MustGet("thread").(*jsoncompat.Object)
	if loaded == nil || loaded.MustGet("id") != id || !cliPathEqual(cliText(loaded.MustGet("cwd")), cwd) || loaded.MustGet("modelProvider") != thread.MustGet("modelProvider") {
		return nil, nil, errors.New("Codex CLI 恢复结果与源会话不匹配")
	}
	return loaded, resumed, nil
}

func (b *Bridge) readCLI(id string) (*Session, error) {
	b.mu.Lock()
	c, cwd := b.nativeRouteLocked(id)
	b.mu.Unlock()
	if c == nil {
		return nil, errNativeRouteChanged
	}
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	session := b.session(id)
	b.mu.Lock()
	ready, closing := session.Connected && session.Owner == c.ownerName(), b.closing
	b.mu.Unlock()
	if closing {
		return session, errors.New("网关正在关闭")
	}
	if ready {
		return session, nil
	}
	_, err := c.readThread(id, cwd, 30*time.Second)
	return session, err
}

// readThread observes native history without resuming or extending ownership.
// The caller holds attachMu, so publishing the read cannot overwrite a resume.
func (c *cliRuntime) readThread(id, cwd string, timeout time.Duration) (*jsoncompat.Object, error) {
	if err := c.connect(); err != nil {
		return nil, err
	}
	c.bridge.mu.Lock()
	session := c.bridge.sessions[id]
	connected := session != nil && session.Connected && session.Owner == c.ownerName()
	c.bridge.mu.Unlock()
	return c.readThreadSnapshot(id, cwd, timeout, nil, connected)
}

func (c *cliRuntime) readThreadSnapshot(id, cwd string, timeout time.Duration, settings *jsoncompat.Object, connected bool) (*jsoncompat.Object, error) {
	session := c.bridge.session(id)
	deadline := time.Now().Add(timeout)
	for attempt := 0; attempt < 3; attempt++ {
		c.bridge.mu.Lock()
		sequence := session.Sequence
		c.bridge.mu.Unlock()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		read, err := c.request("thread/read", object(map[string]any{"threadId": id, "includeTurns": true}), remaining)
		if err != nil {
			return nil, err
		}
		thread, _ := read.MustGet("thread").(*jsoncompat.Object)
		if thread == nil || thread.MustGet("id") != id || !cliPathEqual(cliText(thread.MustGet("cwd")), cwd) {
			return nil, errors.New("Codex CLI 会话身份或目录不匹配，未接管")
		}
		if c.applyThread(thread, settings, connected && cliStatus(thread.MustGet("status")) != "notLoaded", sequence) {
			return read, nil
		}
	}
	return nil, errors.New("Codex 会话在读取期间持续更新，请稍后重试")
}

func (c *cliRuntime) connect() error {
	c.connectMu.Lock()
	defer c.connectMu.Unlock()
	c.bridge.mu.Lock()
	closing := c.bridge.closing
	c.bridge.mu.Unlock()
	if closing {
		return errors.New("网关正在关闭")
	}
	c.mu.Lock()
	ready := c.process != nil
	c.mu.Unlock()
	if ready {
		return nil
	}
	b := c.bridge
	var stream io.ReadWriteCloser
	var err error
	if c.daemon {
		path, lookupErr := filepath.EvalSymlinks(b.daemonSocket())
		if lookupErr != nil {
			return lookupErr
		}
		stream, err = dialCLI(path)
	} else {
		executable, lookupErr := b.Catalog().executable()
		if lookupErr != nil {
			return lookupErr
		}
		path := b.CLIPath
		if path == "" {
			path = filepath.Join(b.Home, "mobile-bridge-cli.sock")
		}
		stream, err = connectCLITransport(executable, b.Home, path)
	}
	if err != nil {
		return err
	}
	process := acp.StartTransport(stream, func(p *acp.Process) {
		p.OnNotification = c.onEvent
		p.OnRequest = func(message *jsoncompat.Object, _ func(any)) { c.onRequest(message) }
		p.OnClose = func() { _ = stream.Close(); c.disconnected(p) }
		c.mu.Lock()
		c.process = p
		c.mu.Unlock()
	})
	initialized, err := c.request("initialize", object(map[string]any{
		"clientInfo":   object(map[string]any{"name": "mobile_bridge", "version": "1"}),
		"capabilities": object(map[string]any{"experimentalApi": true}),
	}), 15*time.Second)
	if err == nil {
		if !cliPathEqual(cliText(initialized.MustGet("codexHome")), b.Home) {
			err = errors.New("Codex CLI 数据目录与网关不匹配: " + cliText(initialized.MustGet("codexHome")))
		}
	}
	if err == nil {
		err = process.Notify("initialized", jsoncompat.NewObject())
	}
	if err != nil {
		process.Close()
	}
	return err
}

func cliPathEqual(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if filepath.Clean(left) == filepath.Clean(right) {
		return true
	}
	canonicalLeft, leftErr := filepath.EvalSymlinks(left)
	canonicalRight, rightErr := filepath.EvalSymlinks(right)
	return leftErr == nil && rightErr == nil && canonicalLeft == canonicalRight
}

func (c *cliRuntime) request(method string, params *jsoncompat.Object, timeout time.Duration) (*jsoncompat.Object, error) {
	c.mu.Lock()
	process := c.process
	c.mu.Unlock()
	if process == nil {
		return nil, errors.New("Codex CLI 连接已断开")
	}
	value, err := process.Request(method, params, timeout)
	if err != nil {
		return nil, err
	}
	result, ok := value.(*jsoncompat.Object)
	if !ok {
		return nil, errors.New("Codex CLI 返回了无效响应")
	}
	return result, nil
}

func (c *cliRuntime) disconnected(process *acp.Process) {
	c.mu.Lock()
	if c.process != process {
		c.mu.Unlock()
		return
	}
	c.process = nil
	c.pending = map[string]*jsoncompat.Object{}
	c.mu.Unlock()
	b := c.bridge
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, session := range b.sessions {
		if route, _ := b.nativeRouteLocked(id); route == c {
			session.Connected = false
			session.ReplyEpoch = ""
			if c.daemon {
				c.detachedLocked(session)
				session.Error = "共享运行时已断开，请重新接入实时控制"
			} else {
				session.Error = "Codex CLI 连接已断开，正在重新接入原运行时"
			}
			c.changedLocked(session)
		}
	}
}

func (c *cliRuntime) changedLocked(session *Session) {
	session.Sequence++
	close(session.Changed)
	session.Changed = make(chan struct{})
}

func (b *Bridge) closeCLI() {
	b.mu.Lock()
	dedicated, daemon := b.cli, b.daemon
	b.mu.Unlock()
	dedicated.close()
	daemon.close()
}

func (c *cliRuntime) close() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
	c.connectMu.Lock()
	defer c.connectMu.Unlock()
	c.mu.Lock()
	p := c.process
	c.mu.Unlock()
	if p != nil {
		p.Close()
	} // Disconnect only; the official runtime keeps running.
}
