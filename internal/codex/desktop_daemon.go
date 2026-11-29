package codex

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

var ErrDesktopDaemonNotLoaded = errors.New("共享桌面运行时未加载该聊天")
var errNativeRouteChanged = errors.New("会话控制连接已改变，请重新连接")

func newCLIRuntime(b *Bridge, daemon bool) *cliRuntime {
	c := &cliRuntime{bridge: b, daemon: daemon, pending: map[string]*jsoncompat.Object{},
		lastUsed: map[string]time.Time{}, stop: make(chan struct{}), done: make(chan struct{})}
	go c.maintain()
	return c
}

func (b *Bridge) nativeRouteLocked(id string) (*cliRuntime, string) {
	if cwd, ok := b.cliThreads[id]; ok {
		return b.cli, cwd
	}
	if s := b.sessions[id]; s != nil && s.daemonCwd != "" {
		return b.daemon, s.daemonCwd
	}
	return nil, ""
}

func (b *Bridge) nativeRuntime(id string) *cliRuntime {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, _ := b.nativeRouteLocked(id)
	return c
}

func (b *Bridge) UsesAppServer(id string) bool { return b.nativeRuntime(id) != nil }

func (b *Bridge) DesktopDaemonAttached(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[id]
	return s != nil && s.Connected && s.daemonCwd != ""
}

func (c *cliRuntime) ownerName() string {
	if c.daemon {
		return "desktop-daemon"
	}
	return "cli"
}

func (b *Bridge) daemonSocket() string {
	return filepath.Join(b.Home, "app-server-control", "app-server-control.sock")
}

func (b *Bridge) DesktopDaemonAvailable() bool {
	// Codex may publish the standard path as a symlink to its private socket.
	info, err := os.Stat(b.daemonSocket())
	return CLISupported() && err == nil && info.Mode()&os.ModeSocket != 0
}

func daemonThreadLoaded(thread *jsoncompat.Object) bool {
	status := cliStatus(thread.MustGet("status"))
	return status == "active" || status == "idle"
}

// FollowDesktopDaemon adds a subscriber to the process already owning this
// conversation. The caller supplies the cwd from the local user-facing store.
func (b *Bridge) FollowDesktopDaemon(id, cwd string) (*Session, error) {
	if !b.DesktopDaemonAvailable() || cwd == "" {
		return nil, ErrDesktopDaemonNotLoaded
	}
	b.mu.Lock()
	if b.closing {
		b.mu.Unlock()
		return nil, errors.New("网关正在关闭")
	}
	if b.daemon == nil {
		b.daemon = newCLIRuntime(b, true)
	}
	c := b.daemon
	b.mu.Unlock()
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	if err := c.connect(); err != nil {
		return nil, err
	}
	read, err := c.lifecycleRequest("thread/read", object(map[string]any{"threadId": id, "includeTurns": false}))
	if err != nil {
		return nil, err
	}
	thread, _ := read.MustGet("thread").(*jsoncompat.Object)
	if thread == nil || thread.MustGet("id") != id || !cliPathEqual(cliText(thread.MustGet("cwd")), cwd) {
		return nil, errors.New("共享桌面运行时返回的聊天或目录不匹配")
	}
	if !daemonThreadLoaded(thread) {
		return nil, ErrDesktopDaemonNotLoaded
	}
	session := b.session(id)
	b.mu.Lock()
	if _, dedicated := b.cliThreads[id]; b.closing || dedicated {
		b.mu.Unlock()
		return nil, errNativeRouteChanged
	}
	session.daemonCwd = cwd
	if session.Owner != c.ownerName() {
		session.ReplyEpoch = ""
		if state, ok := session.State.(*jsoncompat.Object); ok {
			state.Set("requests", &jsoncompat.Array{})
		}
	}
	b.mu.Unlock()
	session, err = b.watchCLILocked(id, c, cwd)
	if err != nil {
		// Resume may have subscribed before a snapshot race or lost response.
		// Unsubscribe affects only this client, never the original desktop.
		_ = c.unsubscribe(id)
		b.mu.Lock()
		if route, _ := b.nativeRouteLocked(id); route == c {
			c.detachedLocked(session)
			c.changedLocked(session)
		}
		b.mu.Unlock()
	}
	return session, err
}
