package codex

import (
	"errors"
	"os"
	"sync/atomic"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
)

// CreateConversation writes a new empty rollout directly when the local
// index schema is understood, then lets the desktop resume it. Older or
// unfamiliar stores fall back to the official app-server before any write.
func (b *Bridge) CreateConversation(cwd, title string) (string, error) {
	if b.Home == "" {
		return "", errors.New("找不到 Codex 数据目录")
	}
	if cwd == "" {
		cwd = b.Home
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return "", errors.New("项目目录不存在，请先在电脑 App 中检查项目")
	}
	id, err := store.NewSessionStore(b.Home).CreateThread(cwd, title)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, store.ErrDirectCreateUnsupported) {
		return "", err
	}
	return b.createConversationWithRuntime(cwd, title)
}

// CreateDesktopConversation lets the native runtime choose the current history
// format, project membership and account identity before the App opens the link.
func (b *Bridge) CreateDesktopConversation(cwd, title, projectID string) (string, error) {
	params := map[string]any{"cwd": cwd, "ephemeral": false, "threadSource": "user"}
	if projectID != "" {
		params["projectId"] = projectID
	}
	return b.startConversation(cwd, title, params)
}

func (b *Bridge) createConversationWithRuntime(cwd, title string) (string, error) {
	return b.startConversation(cwd, title, map[string]any{"cwd": cwd, "ephemeral": false})
}

func (b *Bridge) startConversation(cwd, title string, params map[string]any) (string, error) {
	var id string
	err := b.runtimeOperation(cwd, func(request func(string, any) (*jsoncompat.Object, error)) error {
		created, err := request("thread/start", params)
		if err != nil {
			return err
		}
		thread, _ := created.MustGet("thread").(*jsoncompat.Object)
		if thread == nil {
			thread = created
		}
		id, _ = thread.MustGet("id").(string)
		if id == "" {
			return errors.New("Codex 创建结果缺少会话 ID")
		}
		if title != "" {
			_, err = request("thread/name/set", map[string]any{"threadId": id, "name": title})
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

var appRequestID atomic.Uint64

// RenameConversation renames an existing thread through the short-lived
// app-server protocol (service.rename_thread port). Only existing desktop
// chats may be renamed; callers validate the id first.
func (b *Bridge) RenameConversation(threadID, title string) error {
	return b.runtimeOperation(b.Home, func(request func(string, any) (*jsoncompat.Object, error)) error {
		_, err := request("thread/name/set", map[string]any{"threadId": threadID, "name": title})
		return err
	})
}
