package httpd

import (
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/ipc"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

var errDesktopOffline = errors.New("桌面 App 实时连接不可用")
var errDesktopNotFollowing = errors.New("桌面 App 尚未接管此聊天，请在桌面打开后重新连接")
var errTerminalOffline = errors.New("终端 Codex CLI 暂未接入实时控制，可在终端继续")

func codexReplyID(value any) string {
	switch id := value.(type) {
	case string:
		return id
	case json.Number:
		if _, err := id.Int64(); err == nil {
			return id.String()
		}
	}
	return ""
}

// A desktop follower may outlive the handoff. Until a shared runtime is
// attached, read the saved transcript and never issue controls over old IPC.
func (s *Server) terminalAwaitingAttach(id string) bool {
	return s.Creations.terminalTarget(id) && !s.Codex.UsesAppServer(id)
}

// A connection failure never changes this conversation's execution target.
func (s *Server) watchCodexForWrite(threadID string) (*codex.Session, error) {
	if s.terminalAwaitingAttach(threadID) {
		return s.followLoadedCodex(threadID, nil, errTerminalOffline)
	}
	session, err := s.Codex.WatchForWrite(threadID, 1500*time.Millisecond)
	if s.Codex.IsCLI(threadID) {
		return session, err
	}
	switch {
	case errors.Is(err, ipc.ErrUnavailable), errors.Is(err, codex.ErrDesktopDaemonNotLoaded):
		err = errDesktopOffline
	case err == nil && (session == nil || s.Codex.Owner(session) == ""):
		err = errDesktopNotFollowing
	default:
		return session, err
	}
	return s.followLoadedCodex(threadID, session, err)
}

func (s *Server) followLoadedCodex(threadID string, session *codex.Session, err error) (*codex.Session, error) {
	if s.Store != nil {
		rollout, readErr := s.Store.SavedRollout(threadID)
		if s.Codex.DesktopDaemonAvailable() {
			if readErr != nil {
				return session, readErr
			}
			live, followErr := s.Codex.FollowDesktopDaemon(threadID, rollout.WorkingDirectory())
			if !errors.Is(followErr, codex.ErrDesktopDaemonNotLoaded) && !errors.Is(followErr, os.ErrNotExist) && !errors.Is(followErr, syscall.ECONNREFUSED) {
				return live, followErr
			}
		}
		if rollout != nil && s.codexExecutionTarget(threadID, rollout) == "terminal" {
			return session, errTerminalOffline
		}
	}
	return session, err
}

// Select an input transport before any mutating RPC. A failed turn request
// is never replayed through the queue.
func (s *Server) codexInputRoute(id string) (desktopQueue bool, err error) {
	_, err = s.watchCodexForWrite(id)
	if !s.Codex.IsCLI(id) && (errors.Is(err, errDesktopOffline) || errors.Is(err, errDesktopNotFollowing)) {
		if s.Store == nil {
			return false, err
		}
		if _, err := s.Store.SavedRollout(id); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, err
}

func (s *Server) sendCodexInput(desktopQueue bool, id, submissionID, text, mode, workMode string, skills []codex.SkillInput, files []codex.AttachmentInput) (*jsoncompat.Object, error) {
	if desktopQueue {
		if nativeCompactionPrompt(text) {
			return nil, command.Rejected(errors.New("原生压缩需要实时执行连接，桌面消息队列无法执行此操作。请连接当前执行方后重试。"))
		}
		return s.Codex.QueueDesktopInput(id, submissionID, text, mode, workMode, skills, files)
	}
	return s.Codex.StartTurnWithOptions(id, submissionID, text, mode, workMode, skills, files)
}
