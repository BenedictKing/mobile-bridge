// Package httpd: session routes (timeline/detail/changes/poll/events) and
// the SSE stream writer, mirroring bridge/httpd.py's THREAD_ROUTE handling.
// The scripted fixtures match conformance/http/run.py's SCRIPTED_* payloads
// byte-for-byte (key order included).
package httpd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpadapter"
	"github.com/BenedictKing/mobile-bridge/internal/acpgoal"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/notifications"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/google/uuid"
)

var threadRoute = regexp.MustCompile(
	`^/api/sessions/([A-Za-z0-9][A-Za-z0-9._-]{4,127})(?:/(events|send|shell|stop|history|respond|reconnect|execution|queue|catalog|settings|permissions|plans|poll|timeline|changes|detail|notifications|uploads|desktop-images|message-action|rename|migrate|delete|archive|input|read|follow-up|task-output|adopt-uploads))?$`)
var uploadRoute = regexp.MustCompile(`^/api/sessions/([A-Za-z0-9][A-Za-z0-9._-]{4,127})/uploads/([0-9a-f-]{36})/(preview|thumb)$`)
var fileRoute = regexp.MustCompile(`^/api/sessions/([A-Za-z0-9][A-Za-z0-9._-]{4,127})/files/([a-f0-9]{64})$`)
var goalRoute = regexp.MustCompile(`^/api/sessions/([A-Za-z0-9][A-Za-z0-9._-]{4,127})/goal/(cancel|edit|status|continue|complete|review)$`)

// ScriptedSession is the conformance stand-in for service.LiveSession: an
// epoch, a sequence and a predicate-based wait. Production wiring injects a
// live follower sequence through Live so waits wake on desktop patches; the
// scripted state never changes on its own (matching Python's
// condition.wait_for semantics for static fixtures).
type ScriptedSession struct {
	Epoch    string
	Sequence int
	Live     func() (string, int, bool) // optional: (epoch, sequence) from the live projection
	Watch    func() <-chan struct{}     // subscribe before refreshing to avoid lost wakeups
	// ExtraWatch 订阅不改动源视图、但会改动时间线 meta 的状态（! 命令的运行记录）：
	// 源序列不变时也要立刻唤醒等待方，而不是等下一次每秒轮询。
	ExtraWatch func() <-chan struct{}
}

func (s *ScriptedSession) refresh() {
	if s.Live == nil {
		return
	}
	if epoch, sequence, ok := s.Live(); ok {
		s.Epoch, s.Sequence = epoch, sequence
	}
}

// WaitFor is the context-free compatibility wrapper for scripted test bridges.
func (s *ScriptedSession) WaitFor(predicate func() bool, timeout time.Duration) bool {
	return s.WaitForContext(context.Background(), nil, predicate, timeout)
}

func (s *ScriptedSession) WaitForContext(ctx context.Context, closed <-chan struct{}, predicate func() bool, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	interval := time.Second
	if s.Watch == nil && s.Live != nil {
		interval = 50 * time.Millisecond // legacy live test bridges
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-closed:
			return false
		default:
		}
		var changed, extra <-chan struct{}
		if s.Watch != nil {
			changed = s.Watch()
		}
		if s.ExtraWatch != nil {
			extra = s.ExtraWatch()
		}
		s.refresh()
		if predicate() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-closed:
			return false
		case <-deadline.C:
			return false
		case <-changed:
		case <-extra:
		case <-ticker.C:
		}
	}
}

// SessionBridge extends Bridge with the session-route surface.
type SessionBridge interface {
	Bridge
	ForHost(host string) (SessionBridge, error)
	Session(threadID string) *ScriptedSession
	View(threadID string) any
	TimelineRead(threadID, mode string) any
	Closed() <-chan struct{}
}

func scriptedPage() *jsoncompat.Object {
	row := jsoncompat.NewObject()
	row.Set("key", "k-1")
	row.Set("order", jsoncompat.Num(0))
	row.Set("text", "页行 中文")
	meta := jsoncompat.NewObject()
	meta.Set("sequence", jsoncompat.Num(7))
	meta.Set("requests", &jsoncompat.Array{})
	meta.Set("latestUserTurnId", nil)
	page := jsoncompat.NewObject()
	page.Set("epoch", "scripted-epoch")
	page.Set("sequence", jsoncompat.Num(7))
	page.Set("rows", &jsoncompat.Array{Items: []any{row}})
	page.Set("before", "scripted-epoch.k-0")
	page.Set("hasMore", false)
	page.Set("meta", meta)
	return page
}

func scriptedDetail() *jsoncompat.Object {
	detail := jsoncompat.NewObject()
	detail.Set("key", "k-1")
	detail.Set("version", "v1")
	detail.Set("text", "明细内容")
	detail.Set("offset", jsoncompat.Num(0))
	detail.Set("next", nil)
	return detail
}

func scriptedChanges() *jsoncompat.Object {
	changes := jsoncompat.NewObject()
	changes.Set("epoch", "scripted-epoch")
	changes.Set("sequence", jsoncompat.Num(7))
	changes.Set("rows", &jsoncompat.Array{})
	changes.Set("meta", jsoncompat.NewObject())
	return changes
}

func scriptedView() *jsoncompat.Object {
	view := jsoncompat.NewObject()
	view.Set("id", "sess-1")
	view.Set("title", "脚本会话")
	view.Set("sequence", jsoncompat.Num(7))
	view.Set("turns", &jsoncompat.Array{})
	return view
}

// scriptedSessionBridge mirrors conformance/http/run.py's EmptyBridge.
type scriptedSessionBridge struct{ closed chan struct{} }

func newScriptedSessionBridge() *scriptedSessionBridge {
	return &scriptedSessionBridge{closed: make(chan struct{})}
}

// NewScriptedBridge is reserved for the deterministic HTTP differential
// harness; production servers use Server as their bridge.
func NewScriptedBridge() SessionBridge { return newScriptedSessionBridge() }

func (b *scriptedSessionBridge) SessionsList() any {
	sessions := jsoncompat.NewObject()
	sessions.Set("sessions", &jsoncompat.Array{})
	sessions.Set("unavailableHosts", &jsoncompat.Array{})
	return sessions
}

func (b *scriptedSessionBridge) AccountsPublic() any { return stubBridge{}.AccountsPublic() }

func (b *scriptedSessionBridge) ForHost(host string) (SessionBridge, error) {
	if host != "local" {
		return nil, fmt.Errorf("KeyError: %s", host)
	}
	return b, nil
}

func (b *scriptedSessionBridge) Session(threadID string) *ScriptedSession {
	return &ScriptedSession{Epoch: "scripted-epoch", Sequence: 7}
}

func (b *scriptedSessionBridge) View(threadID string) any { return scriptedView() }
func (b *scriptedSessionBridge) TimelineRead(threadID, mode string) any {
	switch mode {
	case "detail":
		return scriptedDetail()
	case "changes":
		return scriptedChanges()
	}
	return scriptedPage()
}

func (b *scriptedSessionBridge) Closed() <-chan struct{} { return b.closed }

// withTimelineAgents mirrors httpd.with_timeline_agents: expose the agent
// roster in timeline meta so live views keep it. Without configured ACP
// agents the result passes through untouched (golden parity).
func (h *handler) withTimelineAgents(result any) any {
	if len(h.server.acpAgentSet()) == 0 {
		return result
	}
	object, ok := jsoncompat.Clone(result).(*jsoncompat.Object)
	if !ok {
		return result
	}
	meta, ok := object.MustGet("meta").(*jsoncompat.Object)
	if !ok {
		return result
	}
	meta.Set("agents", h.server.agentRoster())
	return object
}

func (h *handler) writeRaw(text string) error {
	if err := h.request.Context().Err(); err != nil {
		return err
	}
	controller := http.NewResponseController(h.writer)
	if err := controller.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	defer controller.SetWriteDeadline(time.Time{})
	n, err := h.writer.Write([]byte(text))
	if err != nil {
		return err
	}
	if n != len(text) {
		return io.ErrShortWrite
	}
	err = controller.Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

// ssePing is the idle keepalive of the incremental streams. A comment frame
// never reaches EventSource listeners, so the page could not tell a quiet
// stream from a half-open one; a named event lets its watchdog see it.
func (h *handler) ssePing() error {
	return h.writeRaw("event: ping\ndata: {}\n\n")
}

// sseFrame mirrors httpd.sse_frame.
func (h *handler) sseFrame(event string, payload any, cursor string) error {
	head := ""
	if cursor != "" {
		head = "id: " + cursor + "\n"
	}
	return h.writeRaw(head + "event: " + event + "\ndata: " +
		string(jsoncompat.EncodeCompact(payload)) + "\n\n")
}

// unsupportedPermissions is the permission panel of a runtime without
// mobile permission modes: the client keeps the control hidden.
func unsupportedPermissions() *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("supported", false)
	result.Set("options", &jsoncompat.Array{})
	result.Set("current", nil)
	return result
}

// noPendingInput answers an input read when no question is waiting.
func noPendingInput() *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("waiting", false)
	result.Set("inputs", &jsoncompat.Array{})
	return result
}

// handleSessionRoutes dispatches THREAD_ROUTE actions after the auth gate.
// Returns false when the path is not a session route.
func (h *handler) handleSessionRoutes(bridge SessionBridge, write bool, path string,
	query map[string][]string) bool {
	match := threadRoute.FindStringSubmatch(path)
	if match == nil {
		return false
	}
	threadID, action := match[1], match[2]
	if action != "delete" && h.server.hiddenSession(threadID) {
		h.fail(http.StatusNotFound, errorBody(acpruntime.ErrSessionHidden.Error()))
		return true
	}
	if write && isThreadCommand(action) {
		unlock, err := h.server.lockThreadCommand(h.request.Context(), threadID)
		if err != nil {
			h.fail(http.StatusRequestTimeout, errorBody("命令等待已取消"))
			return true
		}
		defer unlock()
	}
	if write && action == "archive" {
		h.handleCodexArchive(threadID)
		return true
	}
	if write && action != "delete" && action != "read" && action != "notifications" && action != "follow-up" && h.server.codexArchived(threadID) {
		h.fail(http.StatusConflict, errorBody(archivedHint))
		return true
	}
	if !write && action == "uploads" && h.server.Uploads != nil {
		ids := strings.Split(queryValue(query, "ids", ""), ",")
		if len(ids) > maxDraftUploads {
			h.fail(http.StatusBadRequest, errorBody("附件数量过多"))
			return true
		}
		h.outputUploads(h.server.Uploads.Available(threadID, ids))
		return true
	}
	if write && action == "adopt-uploads" && h.server.Uploads != nil {
		h.handleAdoptUploads(threadID)
		return true
	}
	if write && action == "uploads" && h.server.Uploads != nil {
		id := queryValue(query, "id", "")
		name := queryValue(query, "name", "")
		data, err := readBodyLimit(h.request, uploads.MaxFile)
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return true
		}
		result, putErr := (*jsoncompat.Object)(nil), error(nil)
		if rel := queryValue(query, "path", ""); rel != "" {
			result, putErr = h.server.Uploads.PutFolderFile(threadID, id, name, rel, data)
		} else {
			result, putErr = h.server.Uploads.Put(threadID, id, name, data)
		}
		if putErr != nil {
			h.fail(http.StatusBadRequest, errorBody(putErr.Error()))
		} else {
			h.output(http.StatusOK, result, contentTypeJSON, "")
		}
		return true
	}
	if action == "notifications" && h.server.NotificationDir != "" {
		var value *jsoncompat.Object
		if write {
			raw, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return true
			}
			value = raw.(*jsoncompat.Object)
		}
		result, err := notifications.NewPolicyManager(h.server.NotificationDir).Chat(queryValue(query, "host", "local"), threadID, value)
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
		} else {
			h.output(http.StatusOK, result, contentTypeJSON, "")
		}
		return true
	}
	if action == "shell" {
		if !write {
			h.readShellRun(threadID, query)
			return true
		}
		body, bodyErr := h.readJSON()
		if bodyErr != nil {
			h.fail(http.StatusBadRequest, errorBody(bodyErr.Error()))
			return true
		}
		h.handleShell(bridge, threadID, body.(*jsoncompat.Object))
		return true
	}
	// Cross-agent migration owns its routing: it reads the source view (any
	// agent) and dispatches to an explicit target, so it must not fall into
	// the ownership-based ACP dispatch below.
	if write && action == "migrate" {
		h.handleMigrate(threadID)
		return true
	}
	// The queue ledger and session deletion are agent-agnostic: both resolve
	// ownership themselves and never fall into the per-runtime dispatch.
	if write && action == "queue" {
		body, bodyErr := h.readJSON()
		if bodyErr != nil {
			h.fail(http.StatusBadRequest, errorBody(bodyErr.Error()))
			return true
		}
		h.handleQueueRoute(threadID, body.(*jsoncompat.Object))
		return true
	}
	if write && action == "delete" {
		h.handleSessionDelete(threadID)
		return true
	}
	if write && action == "read" {
		if err := h.server.markActivityRead(queryValue(query, "host", "local"), threadID); err != nil {
			h.fail(http.StatusInternalServerError, errorBody(err.Error()))
			return true
		}
		result := jsoncompat.NewObject()
		result.Set("ok", true)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return true
	}
	if write && action == "follow-up" {
		h.handleFollowUp(queryValue(query, "host", "local"), threadID)
		return true
	}
	// ACP dispatch mirrors Python's registry routing: an explicit agent param
	// forces that agent (unknown kinds are rejected), otherwise the thread is
	// routed by ownership — live sessions, cached list rows and lazy
	// placeholders alike, no sess_ prefix requirement.
	if !write && action == "plans" && queryValue(query, "agent", "") == "" {
		h.fail(http.StatusBadRequest, errorBody("计划历史请求必须指定 Agent 类型"))
		return true
	}
	acpKind, acpManager := "", (*acpruntime.Manager)(nil)
	if agentParam := queryValue(query, "agent", ""); agentParam != "" {
		if agentParam != "codex" {
			agents := h.server.acpAgentSet()
			acpManager = agents[agentParam]
			if acpManager == nil {
				h.fail(http.StatusBadRequest, errorBody("未知的 Agent 类型"))
				return true
			}
			acpKind = agentParam
		}
	} else if resolution := h.server.resolveACPMode(threadID, !write); resolution.err == acpruntime.ErrSessionHidden {
		h.fail(http.StatusNotFound, errorBody(resolution.err.Error()))
		return true
	} else if resolution.manager != nil {
		acpKind, acpManager = resolution.kind, resolution.manager
		if resolution.err != nil {
			// 手机端打开会话全靠这条链路；409 本身不可见，不落日志排障只能靠猜。
			log.Printf("会话打开失败: agent=%s thread=%s: %v", acpKind, threadID, resolution.err)
			h.fail(http.StatusConflict, acpOpenFailureBody(acpKind, acpManager, threadID, acpManager.CwdFor(threadID), resolution.err))
			return true
		}
	}
	// ACP threads own their message actions: fork/edit-fork branch through a
	// gateway-synthesized session on the same agent. The body must be read
	// here — handleACPRoute has no message-action case and would consume it
	// before falling through.
	if write && action == "message-action" && acpManager != nil {
		body, bodyErr := h.readJSON()
		if bodyErr != nil {
			h.fail(http.StatusBadRequest, errorBody(bodyErr.Error()))
			return true
		}
		h.handleACPMessageAction(acpKind, acpManager, threadID, body.(*jsoncompat.Object))
		return true
	}
	if action == "execution" {
		if acpManager != nil || h.server.Codex == nil {
			h.fail(http.StatusConflict, errorBody("当前 Agent 不支持 Codex 执行交接"))
		} else {
			h.handleCodexExecution(threadID, write)
		}
		return true
	}
	if acpManager != nil {
		if h.handleACPRoute(acpKind, acpManager, threadID, action, write, query) {
			return true
		}
	} // Catalog and permission panels are capability-driven. ACP agents
	// answer through their manager above; codex reads its runtime catalog.
	// A gateway with neither surfaces an explicit empty response so the
	// mobile client keeps the controls hidden instead of 404ing.
	if !write && action == "catalog" {
		h.handleCodexCatalog(threadID, query)
		return true
	}
	if !write && action == "permissions" {
		h.output(http.StatusOK, unsupportedPermissions(), contentTypeJSON, "")
		return true
	}
	if write && action == "permissions" {
		h.fail(http.StatusConflict, errorBody("当前 Agent 不支持移动端权限模式设置"))
		return true
	}
	if !write && action == "input" {
		h.output(http.StatusOK, noPendingInput(), contentTypeJSON, "")
		return true
	}
	if write && action == "reconnect" && h.server.Codex != nil {
		body, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return true
		}
		if activate, _ := body.(*jsoncompat.Object).MustGet("activate").(bool); activate {
			session, watchErr := h.server.watchCodexForWrite(threadID)
			if watchErr != nil {
				h.fail(http.StatusConflict, errorBody(watchErr.Error()))
				return true
			}
			if h.server.Creations != nil {
				if requestID, pending := h.server.Creations.pendingForTarget(threadID); pending != nil {
					if err := validateCompactionSnapshot(pending); err != nil {
						h.fail(http.StatusConflict, errorBody(err.Error()))
						return true
					}
					if session == nil || h.server.Codex.Owner(session) == "" {
						h.fail(http.StatusConflict, errorBody("目标会话尚未连接，迁移正文已保存；连接后再重试"))
						return true
					}
					submissionID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("mobile-bridge:migrate:"+requestID)).String()
					var retryErr error
					if pending.Model != "" {
						_, retryErr = h.server.Codex.UpdateSettings(threadID, pending.Model, pending.Effort, nil)
					}
					if retryErr == nil {
						claimed, claimErr := h.server.Creations.beginDispatch(requestID)
						if claimErr != nil {
							h.fail(http.StatusServiceUnavailable, errorBody(claimErr.Error()))
							return true
						}
						if !claimed {
							h.fail(http.StatusConflict, errorBody("迁移发送已开始，请在目标会话核实，避免重复发送"))
							return true
						}
						defer h.server.Creations.finishDispatch(requestID)
						_, retryErr = h.server.Codex.StartTurnWithOptions(threadID, submissionID, pending.Message, "send", "", nil, nil)
						if retryErr != nil {
							h.fail(http.StatusConflict, errorBody("迁移发送结果尚不确定，请在目标会话核实，避免重复发送: "+retryErr.Error()))
							return true
						}
					}
					if retryErr == nil {
						if err := h.server.Creations.markSent(requestID); err != nil {
							h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
							return true
						}
					} else {
						if err := h.server.Creations.markWaiting(requestID, retryErr.Error()); err != nil {
							h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
							return true
						}
					}
				}
			}
		}
		result := jsoncompat.NewObject()
		result.Set("ok", true)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return true
	}
	if write && h.server.Codex != nil {
		switch action {
		case "settings", "stop", "respond", "input", "message-action", "history":
			if h.server.terminalAwaitingAttach(threadID) {
				h.fail(http.StatusConflict, errorBody(errTerminalOffline.Error()))
				return true
			}
		}
		body, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return true
		}
		switch action {
		case "history":
			result, callErr := h.server.Codex.Call(threadID, "thread-follower-load-complete-history", jsoncompat.NewObject(), 180*time.Second)
			if callErr != nil {
				h.fail(http.StatusConflict, errorBody(callErr.Error()))
			} else {
				h.output(http.StatusOK, result, contentTypeJSON, "")
			}
			return true
		case "send":
			payload := readSubmissionPayload(body.(*jsoncompat.Object))
			id, text, mode, workMode := payload.id, payload.text, payload.mode, payload.workMode
			if raw, ok := body.(*jsoncompat.Object).MustGet("attachments").(*jsoncompat.Array); ok && len(raw.Items) != len(payload.attachments) {
				h.fail(http.StatusBadRequest, errorBody("附件记录无效"))
				return true
			}
			if strings.TrimSpace(text) == "" && (len(payload.attachments) == 0 || workMode == "goal") {
				h.fail(http.StatusBadRequest, errorBody("消息内容不能为空"))
				return true
			}
			if workMode == "goal" {
				// Native goals: command ledger + transport write + activation
				// turn, replacing a plain prompt entirely (the activation
				// itself rides the queue ledger separately).
				h.handleGoalCreate(h.server.goalTransportFor(threadID), threadID, payload)
				return true
			}
			// Mode "queue" joins the durable ledger before steering;
			// direct sends record first too, so a retry cannot start a second turn.
			if h.server.Queue != nil {
				if mode == "queue" {
					h.handleQueuedSend(threadID, payload, true)
					return true
				}
				duplicate, prior, recordErr := h.recordDirectSend(threadID, payload)
				if recordErr != nil {
					status := http.StatusBadRequest
					if isQueueStoreError(recordErr) {
						status = http.StatusInternalServerError
					}
					h.fail(status, errorBody(recordErr.Error()))
					return true
				}
				if duplicate {
					h.output(http.StatusOK, submissionDuplicateResponse(prior), contentTypeJSON, "")
					return true
				}
			}
			nativeAttempted := false
			defer func() {
				if !nativeAttempted && h.server.Queue != nil {
					_ = h.server.Queue.failEntry(threadID, id, "提交校验未通过，消息尚未发送")
				}
			}()
			attachments, getErr := h.server.codexAttachments(threadID, payload.attachments)
			if getErr != nil {
				h.fail(http.StatusBadRequest, errorBody(getErr.Error()))
				return true
			}
			var skills []codex.SkillInput
			if raw := payload.skills; len(raw) > 0 {
				resolved, skillErr := h.server.Codex.Catalog().ValidateSkills(h.server.codexCatalogCwd(threadID), raw, false)
				if skillErr != nil {
					h.fail(http.StatusBadRequest, errorBody(skillErr.Error()))
					return true
				}
				for _, entry := range resolved {
					skills = append(skills, codex.SkillInput{Name: entry["name"], Path: entry["path"]})
				}
			}
			nativeAttempted = true // Preflight validation is complete; preserve the exact receipt below.
			desktopQueue, connectErr := h.server.codexInputRoute(threadID)
			if connectErr != nil {
				if h.server.Queue != nil {
					if saveErr := h.server.Queue.failEntry(threadID, id, connectErr.Error()); saveErr != nil {
						h.fail(http.StatusInternalServerError, errorBody(saveErr.Error()))
						return true
					}
				}
				h.fail(http.StatusConflict, errorBody(connectErr.Error()))
				return true
			}
			if h.queueBlockedDirect(threadID, payload) {
				return true
			}
			result, callErr := h.server.sendCodexInput(desktopQueue, threadID, id, text, mode, workMode, skills, attachments)
			if callErr != nil {
				if h.server.Queue != nil && command.IsRejected(callErr) {
					if saveErr := h.server.Queue.failEntry(threadID, id, callErr.Error()); saveErr != nil {
						h.fail(http.StatusInternalServerError, errorBody(saveErr.Error()))
						return true
					}
				}
				h.fail(http.StatusConflict, errorBody(callErr.Error()))
			} else {
				if !h.acceptDirectSubmission(threadID, id, stringField(result, "desktopQueueId")) {
					return true
				}
				h.output(http.StatusOK, result, contentTypeJSON, "")
			}
			return true
		case "rename":
			title, _ := body.(*jsoncompat.Object).MustGet("title").(string)
			if err := validRenameTitle(title); err != "" {
				h.fail(http.StatusBadRequest, errorBody(err))
				return true
			}
			if _, parseErr := uuid.Parse(threadID); parseErr != nil {
				h.fail(http.StatusBadRequest, errorBody("会话 ID 无效"))
				return true
			}
			title = strings.TrimSpace(title)
			if renameErr := h.server.Codex.RenameConversation(threadID, title); renameErr != nil {
				h.fail(http.StatusConflict, errorBody(renameErr.Error()))
				return true
			}
			h.server.Forks.UpdateSourceTitle(threadID, "local", title)
			result := jsoncompat.NewObject()
			result.Set("id", threadID)
			result.Set("host", "local")
			result.Set("title", title)
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return true
		case "message-action":
			h.handleCodexMessageAction(threadID, acpKind, body.(*jsoncompat.Object))
			return true
		case "stop":
			state, _, _, _ := h.server.Codex.Snapshot(threadID)
			h.runStop(threadID, body.(*jsoncompat.Object), activeViewTurn(state), func(expected string) (any, error) { return h.server.Codex.Interrupt(threadID, expected) })
			return true
		case "settings":
			modelName, _ := body.(*jsoncompat.Object).MustGet("model").(string)
			effort, _ := body.(*jsoncompat.Object).MustGet("effort").(string)
			var fastMode *bool
			if value, exists := body.(*jsoncompat.Object).Get("fastMode"); exists {
				flag, valid := value.(bool)
				if !valid {
					h.fail(http.StatusBadRequest, errorBody("Fast 模式开关无效"))
					return true
				}
				fastMode = &flag
			}
			result, callErr := h.server.Codex.UpdateSettings(threadID, modelName, effort, fastMode)
			if callErr != nil {
				h.fail(http.StatusConflict, errorBody(callErr.Error()))
			} else {
				h.output(http.StatusOK, result, contentTypeJSON, "")
			}
			return true
		case "respond", "input":
			object := body.(*jsoncompat.Object)
			idField := "requestId"
			response := jsoncompat.NewObject()
			if action == "respond" {
				if raw, ok := object.MustGet("response").(*jsoncompat.Object); ok {
					response = raw
				}
			} else {
				idField = "id"
				response.Set("answers", object.MustGet("answers"))
			}
			requestID := codexReplyID(object.MustGet(idField))
			if requestID == "" {
				h.fail(http.StatusBadRequest, errorBody("缺少有效的 Codex 请求 ID"))
				return true
			}
			result, callErr := h.server.Codex.Respond(threadID, requestID, response, stringField(object, "commandId"))
			if callErr != nil {
				h.failControl(callErr)
			} else {
				h.output(http.StatusOK, result, contentTypeJSON, "")
			}
			return true
		}
	}
	if !write && h.server.Uploads != nil {
		if strings.HasSuffix(path, "/preview") || strings.HasSuffix(path, "/thumb") {
			// Preview/thumb routes are handled below by their fixed path parser.
		}
	}
	if action == "desktop-images" {
		if write {
			h.fail(http.StatusMethodNotAllowed, errorBody("桌面图片只允许读取"))
			return true
		}
		if match := desktopImageRoute.FindStringSubmatch(path); match == nil || match[1] != threadID {
			h.fail(http.StatusNotFound, errorBody("桌面图片不存在或已不可用"))
			return true
		}
		h.serveDesktopImage(threadID, desktopImageRoute.FindStringSubmatch(path)[2])
		return true
	}
	if !write && action == "" {
		view, _ := h.server.View(threadID).(*jsoncompat.Object)
		if view != nil && (view.MustGet("id") == threadID || acpManager != nil && view.MustGet("agent") == acpKind) {
			view.Set("activeTurnId", activeViewTurn(view))
			if len(h.server.acpAgentSet()) > 0 {
				view.Set("agents", h.server.agentRoster())
			}
			h.output(http.StatusOK, view, contentTypeJSON, "")
			return true
		}
	}
	if !write && (action == "timeline" || action == "changes" || action == "detail") {
		if result, handled, err := h.liveTimeline(threadID, action, query); handled {
			if err != nil {
				log.Printf("timeline 读取失败: thread=%s action=%s: %v", threadID, action, err)
				h.fail(http.StatusConflict, errorBody(err.Error()))
			} else {
				h.output(http.StatusOK, result, contentTypeJSON, "")
			}
			return true
		}
	}
	switch {
	case !write && action == "history" && h.server.Store != nil:
		result, err := h.server.Store.HistoryFor(threadID, nil)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return true
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case !write && h.server.Store != nil && (action == "timeline" || action == "changes" || action == "detail"):
		result, err := h.historicalTimeline(threadID, action, query)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return true
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case !write && action == "timeline":
		h.output(http.StatusOK, h.withTimelineAgents(bridge.TimelineRead(threadID, "page")),
			contentTypeJSON, "")
	case !write && action == "detail":
		h.output(http.StatusOK, bridge.TimelineRead(threadID, "detail"), contentTypeJSON, "")
	case !write && action == "changes":
		h.sessionRouteChanges(bridge, threadID, query)
	case !write && action == "poll":
		h.sessionRoutePoll(bridge, threadID, query)
	case !write && action == "events":
		h.stream(bridge, threadID, query)
	default:
		h.fail(http.StatusNotFound, errorBody("接口不存在"))
	}
	return true
}

// handleACPRoute serves the ACP-specific write surface (send/stop/respond/
// input/settings) plus the model catalog. Reads (view/timeline/changes/poll/
// events) return false here and flow through the same live-projection paths
// codex uses, so cursors and SSE semantics stay uniform across agents.
// handleACPTaskOutput serves one chunk of a background task's output. The
// client names the task id its timeline row carries, and for one agent of a
// workflow that agent's id too; the agent's reader maps
// it to a file from this session's transcript, so no path crosses the wire.
func (h *handler) handleACPTaskOutput(manager *acpruntime.Manager, threadID string, query map[string][]string) {
	if manager.NativeTaskOutput == nil {
		h.fail(http.StatusNotFound, errorBody("当前 Agent 不支持查看后台任务输出"))
		return
	}
	// 输出按 Agent 自己的会话 ID 归属；占位 ID 访问时换成句柄上的规范 ID。
	sessionID := threadID
	if live := manager.Peek(threadID); live != nil {
		sessionID = live.ID
	}
	after, err := strconv.ParseInt(queryValue(query, "after", "-1"), 10, 64)
	if err != nil {
		after = -1
	}
	result, err := manager.NativeTaskOutput(sessionID, queryValue(query, "task", ""), queryValue(query, "agent", ""), after)
	if err != nil {
		h.fail(http.StatusNotFound, errorBody(err.Error()))
		return
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

func (h *handler) handleACPRoute(kind string, manager *acpruntime.Manager, threadID, action string, write bool, query map[string][]string) bool {
	if !write && action == "task-output" {
		h.handleACPTaskOutput(manager, threadID, query)
		return true
	}
	if !write && action == "plans" {
		if h.server.Plans == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用计划历史"))
			return true
		}
		planID := queryValue(query, "planId", "")
		if planID == "" || len(planID) > 512 {
			h.fail(http.StatusBadRequest, errorBody("计划标识无效"))
			return true
		}
		// 历史按 View 的会话 ID 归属；活跃会话可能以占位或规范 ID 被访问，
		// Peek 只查已存在的句柄，不会启动 Agent。
		historyKey := threadID
		if live := manager.Peek(threadID); live != nil {
			historyKey = live.ID
		}
		plan, found := h.server.Plans.Get(kind, historyKey, planID)
		result := planHistoryJSON(kind, threadID, planID, plan, found)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return true
	}
	if write && action == "reconnect" {
		cwd := queryValue(query, "cwd", manager.CwdFor(threadID))
		if cwd == "" {
			h.fail(http.StatusConflict, errorBody("找不到这个会话的工作目录，请稍后刷新列表"))
			return true
		}
		// A live handle must survive reconnect-activate: Reconcile spawns a
		// fresh child process and closes the current one, killing any
		// in-flight turn — a fork's transcript prompt right after creation,
		// or an agent turn still streaming when the phone switches back to
		// the chat. Only closed or missing handles get reconciled, except an
		// explicit upgrade request on a transcript-backed read-only session:
		// if the desktop app has released it, the real handle replaces the
		// read-only view; if it has not, the read-only view stays.
		upgrade := queryValue(query, "upgrade", "") == "1"
		live := manager.Get(threadID)
		if upgrade && live != nil && !live.IsClosed() && live.ReadOnly() {
			if status, _ := live.Snapshot().MustGet("status").(string); status == "active" {
				result := jsoncompat.NewObject()
				result.Set("ok", true)
				result.Set("readOnly", true)
				result.Set("hint", "桌面端正在运行回合；结束后再试")
				h.output(http.StatusOK, result, contentTypeJSON, "")
				return true
			}
			if _, err := manager.Reconcile(threadID, cwd, manager.InitializeTimeout); err != nil {
				result := jsoncompat.NewObject()
				result.Set("ok", true)
				result.Set("readOnly", true)
				result.Set("hint", "桌面端仍在占用此会话；关闭或切换桌面会话后再试")
				h.output(http.StatusOK, result, contentTypeJSON, "")
				return true
			}
		} else if live == nil || live.IsClosed() {
			if _, err := manager.Reconcile(threadID, cwd, manager.InitializeTimeout); err != nil {
				h.fail(http.StatusConflict, errorBody(acpSessionMessage(err)))
				return true
			}
		}
		result := jsoncompat.NewObject()
		result.Set("ok", true)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return true
	}
	cwd := queryValue(query, "cwd", manager.CwdFor(threadID))
	if cwd == "" {
		log.Printf("会话打开失败: agent=%s thread=%s: 找不到工作目录（列表缓存可能已过期）", kind, threadID)
		h.fail(http.StatusConflict, errorBody("找不到这个会话的工作目录，请稍后刷新列表"))
		return true
	}
	var session *acpruntime.Session
	var err error
	passive := action != "permissions" || queryValue(query, "preview", "") == "1"
	if !write && manager.NativeTranscript != nil && passive {
		session, err = manager.OpenHistory(threadID, cwd)
	} else {
		// Mutations attach in place: a pure-history view upgrades to a live
		// handle on the first send/respond/settings, so the phone can
		// intervene in any listed chat without a manual upgrade step.
		session, err = manager.Attach(threadID, cwd, manager.InitializeTimeout)
	}
	if err != nil {
		log.Printf("会话打开失败: agent=%s thread=%s: %v", kind, threadID, err)
		h.fail(http.StatusConflict, acpOpenFailureBody(kind, manager, threadID, cwd, err))
		return true
	}
	if session.ReadOnly() && write {
		// Desktop-owned sessions are followed from their transcript: the
		// phone reads them, it cannot prompt/answer/switch settings.
		h.fail(http.StatusConflict, errorBody(acpruntime.ReadOnlySessionMessage))
		return true
	}
	if !write {
		if action == "catalog" {
			result := manager.Catalog(session, queryValue(query, "kind", "models"),
				queryValue(query, "q", ""), queryIDs(query))
			if queryValue(query, "kind", "models") == "models" {
				h.fillAgentModels(kind, manager, session, threadID, cwd, result, queryValue(query, "preview", "") == "1")
			}
			pageCatalogSkills(result, intQuery(query, "offset", 0), intQuery(query, "limit", 200))
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return true
		}
		if action == "permissions" {
			result := session.Permissions()
			if passive && session.ReadOnly() && !session.DesktopOwned() {
				result.Set("deferred", true)
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return true
		}
		return false
	}
	body, bodyErr := h.readJSON()
	if bodyErr != nil {
		h.fail(http.StatusBadRequest, errorBody(bodyErr.Error()))
		return true
	}
	object := body.(*jsoncompat.Object)
	switch action {
	case "permissions":
		mode, _ := object.MustGet("mode").(string)
		if err := session.SetPermission(mode); err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return true
		}
		h.output(http.StatusOK, session.Permissions(), contentTypeJSON, "")
		return true
	case "send":
		text, _ := object.MustGet("text").(string)
		mode, _ := object.MustGet("mode").(string)
		workMode, _ := object.MustGet("workMode").(string)
		if workMode == "goal" {
			if kind != "mcode" && h.server.ACPGoals != nil {
				h.handleGatewayGoalCreate(kind, threadID, session, readSubmissionPayload(object))
				return true
			}
			// Goal-mode sends ride the shared command machine when the owning
			// agent carries a goal transport (mcode); every other ACP agent is
			// refused instead of silently degrading to a plain prompt.
			transport := h.server.acpGoalTransport(kind, manager)
			if transport == nil {
				h.fail(http.StatusBadRequest, errorBody("当前 Agent 不支持目标模式"))
				return true
			}
			h.handleGoalCreate(transport, threadID, readSubmissionPayload(object))
			return true
		}
		if h.handleTeamConversationSend(threadID, object) {
			return true
		}
		if text == "" {
			h.fail(http.StatusBadRequest, errorBody("消息内容不能为空"))
			return true
		}
		// A direct write claims its submission before preflight. Validation
		// failures never become new prompts; only proven prompt refusals requeue.
		claimedID := ""
		if h.server.Queue != nil {
			if mode == "queue" {
				h.handleQueuedSend(threadID, readSubmissionPayload(object), false)
				return true
			}
			duplicate, prior, recordErr := h.recordDirectSend(threadID, readSubmissionPayload(object))
			if recordErr != nil {
				status := http.StatusBadRequest
				if isQueueStoreError(recordErr) {
					status = http.StatusInternalServerError
				}
				h.fail(status, errorBody(recordErr.Error()))
				return true
			}
			if duplicate {
				h.output(http.StatusOK, submissionDuplicateResponse(prior), contentTypeJSON, "")
				return true
			}
			if prior.Status == SubUnknown {
				claimedID = prior.ID
			}
			defer func() {
				if claimedID != "" {
					_ = h.server.Queue.failEntry(threadID, claimedID, "发送校验未通过，消息尚未发送")
				}
			}()
		}
		if h.queueBlockedDirect(threadID, readSubmissionPayload(object)) {
			if mode != "steer" {
				claimedID = ""
			}
			return true
		}
		var attachmentFiles []acpadapter.FileSpec
		if raw, ok := object.MustGet("attachments").(*jsoncompat.Array); ok {
			for _, value := range raw.Items {
				attachmentID := ""
				if entry, ok := value.(*jsoncompat.Object); ok {
					attachmentID, _ = entry.MustGet("id").(string)
				} else if legacyID, ok := value.(string); ok {
					attachmentID = legacyID
				}
				if attachmentID == "" {
					h.fail(http.StatusBadRequest, errorBody("附件记录无效"))
					return true
				}
				file, getErr := h.server.Uploads.Get(threadID, attachmentID)
				if getErr != nil {
					h.fail(http.StatusBadRequest, errorBody(getErr.Error()))
					return true
				}
				path, _ := file.MustGet("localPath").(string)
				name, _ := file.MustGet("name").(string)
				image, _ := file.MustGet("image").(string)
				attachmentFiles = append(attachmentFiles, acpadapter.FileSpec{Name: name, Path: path, Image: image != ""})
			}
		}
		extra, blockErr := acpadapter.PromptAttachments(session.Process.Capabilities, attachmentFiles)
		if blockErr != nil {
			h.fail(http.StatusBadRequest, errorBody(blockErr.Error()))
			return true
		}
		// ACP has no native skill block: kimi activates a skill from a
		// leading slash command in the first text block.
		if raw := bodyList(body, "skills"); len(raw) > 0 {
			name, skillErr := manager.ResolveCommandSkill(session, raw)
			if skillErr != nil {
				h.fail(http.StatusBadRequest, errorBody(skillErr.Error()))
				return true
			}
			if strings.TrimSpace(text) != "" {
				text = "/" + name + " " + text
			} else {
				text = "/" + name
			}
		}
		if mode == "steer" {
			if manager.SteerMethod == "" {
				h.fail(http.StatusBadRequest, errorBody("当前 Agent 不支持补充任务，请使用排队发送"))
				return true
			}
			if len(attachmentFiles) > 0 && !acpruntime.SteerSupportsAttachments(manager.SteerMethod) {
				h.fail(http.StatusBadRequest, errorBody("当前 Agent 的补充任务不支持附件，请使用排队发送"))
				return true
			}
			injected, steerErr := session.Steer(manager.SteerMethod, text, extra, attachmentFiles...)
			if steerErr != nil {
				// Request errors also cover lost acknowledgments after a write.
				// Leave the durable claim unknown; never turn it into a prompt.
				claimedID = ""
				h.fail(http.StatusConflict, errorBody(steerErr.Error()))
				return true
			}
			if injected {
				claimedID = ""
				if !h.acceptDirectSubmission(threadID, stringField(object, "id"), "") {
					return true
				}
				result := jsoncompat.NewObject()
				result.Set("accepted", true)
				result.Set("steered", true)
				h.output(http.StatusOK, result, contentTypeJSON, "")
				return true
			}
			// promptRequired: the turn ended in the race window; send normally.
		}
		if workMode == "plan" || workMode == "default" {
			if modeErr := session.ApplyWorkMode(workMode, manager.ModeMap); modeErr != nil {
				h.fail(http.StatusBadRequest, errorBody(modeErr.Error()))
				return true
			}
		}
		// Result-visibility convention: when enabled, phone-initiated turns
		// carry the hint as the FIRST extra block so the agent's output stays
		// previewable on the phone. The user row keeps the raw text —
		// Session.prompt records BeginTurn from the original string, the
		// hint only rides in the prompt block list. Steer supplements skip it
		// (the convention already rode with the turn it supplements), and so
		// does codex: its app-server turn contract exposes developer
		// instructions as a turn-wide replacement, not an additive channel,
		// so injecting there would clobber desktop-configured instructions.
		if mode != "steer" {
			extra = h.server.conventionExtras(text, extra)
		}
		requeueID := claimedID
		claimedID = ""
		callErr := session.PromptWithBlocks(text, extra, 3600*time.Second, attachmentFiles...)
		if callErr == nil {
			if !h.acceptDirectSubmission(threadID, stringField(object, "id"), "") {
				return true
			}
			h.output(http.StatusOK, jsoncompat.NewObject(), contentTypeJSON, "")
		} else if requeueID != "" && strings.Contains(callErr.Error(), "当前已有任务正在运行") {
			// The agent refused the prompt because another turn is running
			// (steer-capable agents skip the phone's auto-queue, so 发送新消息
			// lands here). It was provably not delivered and goes back to the
			// queue, which dispatches it when the turn settles; answer queued
			// so the phone clears the draft and shows the queue card instead
			// of an error for a message that will still be sent.
			id := requeueID
			h.server.Queue.requeueEntry(threadID, id, "当前任务完成后发送")
			if entry := h.server.Queue.get(threadID, id); entry != nil && entry.Status == SubQueued {
				result := jsoncompat.NewObject()
				result.Set("status", entry.Status)
				result.Set("id", entry.ID)
				h.output(http.StatusOK, result, contentTypeJSON, "")
			} else {
				h.fail(http.StatusConflict, errorBody(callErr.Error()))
			}
		} else {
			if requeueID != "" && promptNotSubmitted(callErr) {
				_ = h.server.Queue.requeueEntry(threadID, requeueID, "消息未送达，已回到队列")
			}
			h.fail(http.StatusConflict, errorBody(callErr.Error()))
		}
	case "stop":
		h.runStop(threadID, object, activeViewTurn(session.Snapshot()), func(expected string) (any, error) { return jsoncompat.NewObject(), session.CancelTurn(expected) })
	case "respond", "input":
		requestID, _ := object.MustGet("requestId").(string)
		response := jsoncompat.NewObject()
		if action == "input" {
			requestID, _ = object.MustGet("id").(string)
			response.Set("answers", object.MustGet("answers"))
		} else if raw, ok := object.MustGet("response").(*jsoncompat.Object); ok {
			response = raw
		}
		var planFeedback *planstore.Feedback
		var planParams *jsoncompat.Object
		if action == "respond" {
			var feedbackErr error
			if planFeedback, feedbackErr = parsePlanFeedback(object, requestID); feedbackErr != nil {
				h.fail(http.StatusBadRequest, errorBody(feedbackErr.Error()))
				return true
			}
			if planFeedback != nil {
				// 回应成功后请求即被移除，须先取服务端投影的计划版本。
				planParams = session.RequestParams(requestID)
			}
		}
		callErr := session.Respond(requestID, response, stringField(object, "commandId"))
		var relayErr *acpruntime.FeedbackRelayError
		if callErr != nil && !errors.As(callErr, &relayErr) {
			h.failControl(callErr)
			return true
		}
		h.recordPlanFeedback(kind, session.ID, planParams, planFeedback)
		// Respond re-arms a human action once; Goal reconciles current state.
		if goal, ok := h.server.gatewayGoalFor(kind, threadID); ok && goal.Status == acpgoal.StatusWaitingInput {
			go h.server.GoalSettleACP(kind, session)
		}
		result := jsoncompat.NewObject()
		if relayErr != nil {
			// 审批已送达、仅修改意见未转交：意见仍计入历史，但不能按失败重试。
			result.Set("warning", relayErr.Error())
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case "settings":
		modelName, _ := object.MustGet("model").(string)
		effort, _ := object.MustGet("effort").(string)
		var fastMode *bool
		if value, exists := object.Get("fastMode"); exists {
			flag, valid := value.(bool)
			if !valid {
				h.fail(http.StatusBadRequest, errorBody("Fast 模式开关无效"))
				return true
			}
			fastMode = &flag
		}
		// confirmed 带回 agent 证据（权威 configOptions 响应）：无证据的
		// 乐观落账让手机显示「已接受，等待同步」而非「已同步」。
		confirmed, callErr := manager.UpdateSettings(session, modelName, effort, fastMode)
		if callErr != nil {
			h.fail(http.StatusConflict, errorBody(callErr.Error()))
		} else {
			result := jsoncompat.NewObject()
			result.Set("confirmed", confirmed)
			h.output(http.StatusOK, result, contentTypeJSON, "")
		}
	default:
		return false
	}
	return true
}

func readBodyLimit(request *http.Request, limit int) ([]byte, error) {
	if request.ContentLength <= 0 || request.ContentLength > int64(limit) {
		return nil, errors.New("请求体大小无效")
	}
	data, err := io.ReadAll(io.LimitReader(request.Body, int64(limit)+1))
	if err != nil || len(data) == 0 || len(data) > limit {
		return nil, errors.New("请求体大小无效")
	}
	return data, nil
}

func (h *handler) handleGoalHTTP(write bool, path string) bool {
	match := goalRoute.FindStringSubmatch(path)
	if match == nil {
		return false
	}
	threadID := match[1]
	if !write {
		if match[2] != "status" {
			return false
		}
		if kind, _, owned := h.server.acpGoalOwner(threadID); owned && kind != "mcode" && h.server.ACPGoals != nil {
			result := jsoncompat.NewObject()
			result.Set("provider", "gateway")
			result.Set("goal", nil)
			if goal, ok := h.server.gatewayGoalFor(kind, threadID); ok {
				result.Set("goal", gatewayGoalView(goal))
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return true
		}
		return false
	}
	if h.server.ACPGoals != nil {
		if kind, _, owned := h.server.acpGoalOwner(threadID); owned && kind != "mcode" {
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return true
			}
			return h.handleGatewayGoalControl(threadID, match[2], value.(*jsoncompat.Object))
		}
	}
	unlock, err := h.server.lockThreadCommand(h.request.Context(), threadID)
	if err != nil {
		h.fail(http.StatusRequestTimeout, errorBody("命令等待已取消"))
		return true
	}
	defer unlock()
	if h.server.codexArchived(threadID) {
		h.fail(http.StatusConflict, errorBody(archivedHint))
		return true
	}
	if match[2] == "continue" || match[2] == "complete" || match[2] == "review" {
		h.fail(http.StatusConflict, errorBody("当前目标 provider 不支持此操作"))
		return true
	}
	// Any usable transport qualifies: the codex sidecar or the owning ACP
	// agent's own goal RPC (mcode). An ACP-owned thread without a goal
	// surface answers the agent-specific refusal.
	transport := h.server.goalTransportFor(threadID)
	if transport == nil {
		if _, manager, owned := h.server.acpGoalOwner(threadID); owned && manager != nil {
			h.fail(http.StatusConflict, errorBody("当前 Agent 不支持目标模式"))
		} else {
			h.fail(http.StatusConflict, errorBody("请启动支持目标模式的新版网关"))
		}
		return true
	}
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return true
	}
	body := value.(*jsoncompat.Object)
	action := match[2]
	threadPayload := readSubmissionPayload(body)
	objective, _ := body.MustGet("objective").(string)
	status, _ := body.MustGet("status").(string)
	// Control actions reuse the send chain's command machine: plan against
	// the authoritative goal state, transport write, confirm. Deterministic
	// request ids keep retries idempotent per intent.
	var actionVerb string
	switch action {
	case "cancel":
		actionVerb = "cancel"
	case "edit":
		actionVerb = "edit"
	case "status":
		if status == "paused" {
			actionVerb = "pause"
		} else {
			actionVerb = "resume"
		}
	}
	if objective == "" {
		if native := transport.Read(threadID); native != nil {
			objective, _ = native.MustGet("objective").(string)
		}
	}
	requestID := uuid.NewSHA1(uuid.NameSpaceURL,
		[]byte("mobile-bridge:goal:"+threadID+":"+actionVerb+":"+objective)).String()
	outcome, err := h.server.runGoalCommand(transport, threadID, requestID, actionVerb, objective, status, threadPayload.uiLocale)
	if err != nil && outcome == nil {
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return true
	}
	if outcome != nil && outcome.confirmed {
		if actionVerb == "cancel" {
			h.server.cancelGoalActivationQueues(threadID)
		}
		if actionVerb == "resume" {
			h.server.sendGoalActivation(threadID, outcome, "resume", threadPayload.uiLocale)
		}
	}
	response := jsoncompat.NewObject()
	if outcome != nil && outcome.response != nil {
		response = outcome.response
	}
	h.output(http.StatusOK, response, contentTypeJSON, "")
	return true
}

func (h *handler) handleUploadHTTP(write bool, path string, query map[string][]string) bool {
	if h.server.Uploads == nil {
		return false
	}
	if !write {
		if match := desktopImageRoute.FindStringSubmatch(path); match != nil {
			h.serveDesktopImage(match[1], match[2])
			return true
		}
		if match := fileRoute.FindStringSubmatch(path); match != nil {
			row, err := h.server.Uploads.Artifact(match[1], match[2])
			if err != nil {
				// Not one of the phone's uploads: try the chat's workspace
				// artifacts (screenshots, generated files) next.
				h.serveWorkspaceArtifact(match[1], match[2])
				return true
			}
			localPath, _ := row.MustGet("localPath").(string)
			data, err := os.ReadFile(localPath)
			if err != nil {
				h.fail(http.StatusNotFound, errorBody("附件已不可用，请重新上传"))
				return true
			}
			mimeType := "application/octet-stream"
			if image, _ := row.MustGet("image").(string); image != "" {
				mimeType = image
			}
			name, _ := row.MustGet("name").(string)
			disposition := "attachment"
			if mimeType != "application/octet-stream" {
				disposition = "inline"
			}
			h.writer.Header().Set("Content-Type", mimeType)
			h.writer.Header().Set("Content-Length", strconv.Itoa(len(data)))
			h.writer.Header().Set("Content-Disposition", contentDisposition(disposition, name))
			h.writer.WriteHeader(http.StatusOK)
			_, _ = h.writer.Write(data)
			return true
		}
	}
	match := uploadRoute.FindStringSubmatch(path)
	if match == nil {
		return false
	}
	threadID, id, action := match[1], match[2], match[3]
	if action == "thumb" && write {
		if h.server.codexArchived(threadID) {
			h.fail(http.StatusConflict, errorBody(archivedHint))
			return true
		}
		data, err := readBodyLimit(h.request, uploads.MaxThumb)
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return true
		}
		width, errW := strconv.Atoi(queryValue(query, "width", "0"))
		height, errH := strconv.Atoi(queryValue(query, "height", "0"))
		if errW != nil || errH != nil {
			h.fail(http.StatusBadRequest, errorBody("缩略图尺寸无效"))
			return true
		}
		result, setErr := h.server.Uploads.SetThumb(threadID, id, data, width, height)
		if setErr != nil {
			h.fail(http.StatusBadRequest, errorBody(setErr.Error()))
		} else {
			h.output(http.StatusOK, result, contentTypeJSON, "")
		}
		return true
	}
	if write {
		return false
	}
	row, variant, err := h.server.Uploads.Preview(threadID, id, queryValue(query, "variant", "thumb"))
	if err != nil {
		h.fail(http.StatusNotFound, errorBody(err.Error()))
		return true
	}
	pathName, _ := row.MustGet("previewPath").(string)
	data, err := os.ReadFile(pathName)
	if err != nil {
		h.fail(http.StatusNotFound, errorBody("附件已不可用，请重新上传"))
		return true
	}
	mime, _ := row.MustGet("previewMime").(string)
	etag := `"` + jsoncompat.PyStr(row.MustGet("previewSha256")) + `"`
	if h.request.Header.Get("If-None-Match") == etag {
		h.writer.Header().Set("ETag", etag)
		h.writer.Header().Set("X-Preview-Variant", variant)
		h.writer.WriteHeader(http.StatusNotModified)
		return true
	}
	h.writer.Header().Set("Cache-Control", "private, no-store")
	h.writer.Header().Set("Content-Type", mime)
	h.writer.Header().Set("Content-Length", strconv.Itoa(len(data)))
	h.writer.Header().Set("ETag", etag)
	h.writer.Header().Set("X-Preview-Variant", variant)
	h.writer.WriteHeader(http.StatusOK)
	_, _ = h.writer.Write(data)
	return true
}

// liveView resolves the live chat-screen state for one thread, ACP threads
// first, then codex followers. kind is the owning ACP agent ("" for codex).
// Deleted (hidden) sessions read as missing everywhere.
func (h *handler) liveView(threadID string) (*jsoncompat.Object, string, bool) {
	if h.server.hiddenSession(threadID) {
		return nil, "", false
	}
	if resolution := h.server.resolveACP(threadID); resolution.manager != nil {
		if resolution.session == nil {
			return nil, resolution.kind, false
		}
		view := h.server.acpViewState(resolution.kind, resolution.manager, resolution.session)
		view.Set("activeTurnId", activeViewTurn(view))
		return view, resolution.kind, true
	}
	if h.server.Codex == nil || h.server.terminalAwaitingAttach(threadID) {
		return nil, "", false
	}
	_, _ = h.server.Codex.Watch(threadID, 1500*time.Millisecond)
	view, ok := h.server.liveViewForBridge(threadID)
	return view, "", ok
}

// liveTimeline projects a live view (codex follower or ACP snapshot) through
// the shared per-thread projection so HTTP cursors stay valid. The thread's
// own slot lock serializes Update/SetMeta with the Page/Changes/Detail/Deltas
// reads; other threads fold concurrently.
func (h *handler) liveTimeline(threadID, action string, query map[string][]string) (any, bool, error) {
	slot := h.server.liveProjectionSlot(threadID)
	if slot == nil {
		return nil, false, nil
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	view, kind, ok := h.server.refreshProjectionLocked(threadID, slot, true)
	if !ok {
		return nil, false, nil
	}
	projection := slot.timeline
	projection.SetMeta("host", "local")
	if kind != "" {
		projection.SetMeta("agent", kind)
		projection.SetMeta("hostLabel", "此电脑")
	} else {
		projection.SetMeta("agent", "codex")
		projection.SetMeta("hostLabel", "此电脑")
	}
	// Views carry their own capabilities (codex set, per-agent ACP set);
	// only a view that shipped without any gets the empty default.
	if _, ok := projection.MetaSnapshot().Get("capabilities"); !ok {
		projection.SetMeta("capabilities", &jsoncompat.Array{})
	}
	// Live timelines keep the agent roster in meta (with_timeline_agents):
	// the chat screen renders from timeline pages/changes, and the migrate
	// control loses its target list without it.
	if len(h.server.acpAgentSet()) > 0 {
		projection.SetMeta("agents", h.server.agentRoster())
	}
	// The user-message jump panel needs every prompt, not just the loaded
	// window; empty sessions keep the meta untouched for parity fixtures.
	if index := projection.UserIndex(); len(index.Items) > 0 {
		projection.SetMeta("userIndex", index)
	}
	// Queue cards and the fork-source link ride in meta like Python's
	// _submission_meta/_fork_origin annotations on every timeline read.
	if h.server.Queue != nil {
		projection.SetMeta("submissions", h.server.queueMetaExcludingActivations(threadID))
	}
	if h.server.Forks != nil {
		projection.SetMeta("forkedFrom", h.server.forkedFromMeta(threadID))
	}
	if action == "detail" {
		var version any
		if value := queryValue(query, "version", ""); value != "" {
			version = value
		}
		result, err := projection.Detail(queryValue(query, "key", ""), intQuery(query, "offset", 0), version)
		return h.server.enrichTimeline(threadID, view, result), true, err
	}
	if action == "deltas" {
		// Additive SSE channel: nil payload means the move is not a pure
		// append and the caller falls back to the changes frame.
		if result, ok := projection.Deltas(queryValue(query, "after", "-1")); ok {
			return h.server.enrichTimeline(threadID, view, result), true, nil
		}
		return nil, true, nil
	}
	if action == "changes" {
		return h.server.enrichTimeline(threadID, view,
			projection.Changes(queryValue(query, "after", "-1"), queryValue(query, "epoch", ""), queryValue(query, "start", ""))), true, nil
	}
	return h.server.enrichTimeline(threadID, view,
		projection.Page(intQuery(query, "limit", 20), queryValue(query, "before", ""))), true, nil
}

// historicalTimeline projects a saved rollout through the same Go timeline
// implementation used for live sessions. The projection is retained per
// thread so cursors remain valid across HTTP requests.
func (h *handler) historicalTimeline(threadID, action string, query map[string][]string) (any, error) {
	if h.server.hiddenSession(threadID) {
		return nil, errors.New("找不到这个会话")
	}
	history, err := h.server.Store.HistoryFor(threadID, nil)
	if err != nil {
		return nil, err
	}
	view := buildHistoryView(history, h.server.CodexMediaDir)
	h.server.applyGoalOverlay(threadID, view)
	view.Set("host", "local")
	view.Set("hostLabel", "此电脑")
	view.Set("agent", "codex")
	view.Set("capabilities", h.server.codexCapabilitiesFor(threadID))
	h.server.annotateCodexExecution(threadID, view, nil)
	h.server.codexSubagentView(threadID, view)

	slot := h.server.projectionSlotFor(threadID)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	projection := slot.timeline
	projection.Update(view)
	projection.SetMeta("host", "local")
	projection.SetMeta("agent", "codex")
	projection.SetMeta("hostLabel", "此电脑")
	if _, ok := projection.MetaSnapshot().Get("capabilities"); !ok {
		projection.SetMeta("capabilities", &jsoncompat.Array{})
	}
	// Saved-rollout timelines carry the roster too (with_timeline_agents
	// applied to every timeline_read in Python).
	if len(h.server.acpAgentSet()) > 0 {
		projection.SetMeta("agents", h.server.agentRoster())
	}
	// Saved threads show the same queue cards and fork-source link.
	if h.server.Queue != nil {
		projection.SetMeta("submissions", h.server.queueMetaExcludingActivations(threadID))
	}
	if h.server.Forks != nil {
		projection.SetMeta("forkedFrom", h.server.forkedFromMeta(threadID))
	}
	if runs := h.server.shellRunsMeta(threadID); len(runs.Items) > 0 {
		projection.SetMeta("shellRuns", runs)
	}
	if action == "detail" {
		version := any(nil)
		if raw := queryValue(query, "version", ""); raw != "" {
			version = raw
		}
		result, err := projection.Detail(queryValue(query, "key", ""), intQuery(query, "offset", 0), version)
		return h.server.enrichTimeline(threadID, view, result), err
	}
	if action == "changes" {
		return h.server.enrichTimeline(threadID, view,
			projection.Changes(queryValue(query, "after", "-1"), queryValue(query, "epoch", ""), queryValue(query, "start", ""))), nil
	}
	return h.server.enrichTimeline(threadID, view,
		projection.Page(intQuery(query, "limit", 20), queryValue(query, "before", ""))), nil
}

func intQuery(query map[string][]string, key string, fallback int) int {
	value, err := strconv.Atoi(queryValue(query, key, strconv.Itoa(fallback)))
	if err != nil {
		return fallback
	}
	return value
}

func queryValue(query map[string][]string, key, fallback string) string {
	if values, ok := query[key]; ok && len(values) > 0 {
		return values[0]
	}
	return fallback
}

func (h *handler) sessionRouteChanges(bridge SessionBridge, threadID string,
	query map[string][]string) {
	after, _ := strconv.Atoi(queryValue(query, "after", "-1"))
	epoch := queryValue(query, "epoch", "")
	start := queryValue(query, "start", "")
	session := bridge.Session(threadID)
	session.WaitForContext(h.request.Context(), bridge.Closed(), func() bool {
		return session.Sequence != after || epoch != session.Epoch
	}, 12*time.Second)
	if h.streamClosed(bridge) || h.session(false) == nil {
		return
	}
	h.output(http.StatusOK, h.withTimelineAgents(bridge.TimelineRead(threadID, "changes")),
		contentTypeJSON, "")
	_ = start
}

func (h *handler) sessionRoutePoll(bridge SessionBridge, threadID string,
	query map[string][]string) {
	after, _ := strconv.Atoi(queryValue(query, "after", "-1"))
	session := bridge.Session(threadID)
	changed := session.WaitForContext(h.request.Context(), bridge.Closed(), func() bool { return session.Sequence != after }, 12*time.Second)
	if h.streamClosed(bridge) || h.session(false) == nil {
		return
	}
	result := jsoncompat.NewObject()
	if changed {
		result.Set("state", bridge.View(threadID))
	} else {
		result.Set("state", nil)
	}
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

func (h *handler) streamClosed(bridge SessionBridge) bool {
	select {
	case <-h.request.Context().Done():
		return true
	case <-bridge.Closed():
		return true
	default:
		return false
	}
}

// stream mirrors httpd.stream: the SSE endpoint behind /events.
func (h *handler) stream(bridge SessionBridge, threadID string, query map[string][]string) {
	if h.streamClosed(bridge) {
		return
	}
	incremental := queryValue(query, "incremental", "") == "1"
	epoch, sequence := "", -1
	if incremental {
		since := h.request.Header.Get("Last-Event-ID")
		if since == "" {
			since = queryValue(query, "since", "")
		}
		if head, tail, found := strings.Cut(since, "."); found && head != "" && isDigits(tail) {
			epoch = head
			sequence, _ = strconv.Atoi(tail)
		}
	}
	session := bridge.Session(threadID)
	h.beginEventStream()
	if incremental {
		h.streamIncremental(bridge, threadID, session, epoch, sequence)
		return
	}
	sequence = -1
	for {
		if h.streamClosed(bridge) {
			return
		}
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.writeRaw("event: logout\ndata: {}\n\n")
			return
		}
		updated := session.WaitForContext(h.request.Context(), bridge.Closed(), func() bool { return session.Sequence != sequence },
			12*time.Second)
		if h.streamClosed(bridge) {
			return
		}
		sequence = session.Sequence
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.writeRaw("event: logout\ndata: {}\n\n")
			return
		}
		if updated {
			payload := string(jsoncompat.EncodeCompact(bridge.View(threadID)))
			if err := h.writeRaw("id: " + strconv.Itoa(sequence) + "\nevent: state\ndata: " + payload + "\n\n"); err != nil {
				return
			}
		} else {
			if err := h.writeRaw(": heartbeat\n\n"); err != nil {
				return
			}
		}
		select {
		case <-h.request.Context().Done():
			return
		case <-bridge.Closed():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// beginEventStream writes the SSE response head shared by every /events
// endpoint.
func (h *handler) beginEventStream() {
	header := h.writer.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Content-Security-Policy", h.contentSecurityPolicy())
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("X-Accel-Buffering", "no")
	header.Set("Connection", "close")
	h.writer.WriteHeader(http.StatusOK)
	h.closeConnection = true
}

func (h *handler) streamIncremental(bridge SessionBridge, threadID string,
	session *ScriptedSession, epoch string, sequence int) {
	synchronize := queryValue(h.request.URL.Query(), "sync", "") == "1"
	markSynchronized := func() bool {
		if !synchronize {
			return true
		}
		point := jsoncompat.NewObject()
		point.Set("epoch", epoch)
		point.Set("sequence", jsoncompat.Num(sequence))
		if err := h.sseFrame("synchronized", point, ""); err != nil {
			return false
		}
		synchronize = false
		return true
	}
	welcome := jsoncompat.NewObject()
	welcome.Set("epoch", session.Epoch)
	welcome.Set("sequence", jsoncompat.Num(session.Sequence))
	if err := h.sseFrame("ready", welcome, ""); err != nil {
		return
	}
	if epoch == session.Epoch && sequence == session.Sequence && !markSynchronized() {
		return
	}
	for {
		if h.streamClosed(bridge) {
			return
		}
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.sseFrame("logout", &jsoncompat.Object{}, "")
			return
		}
		changed := session.WaitForContext(h.request.Context(), bridge.Closed(), func() bool {
			return session.Sequence != sequence || session.Epoch != epoch
		}, 12*time.Second)
		if h.streamClosed(bridge) {
			return
		}
		if h.authenticatedSession(h.routeSessionKey()) == nil {
			h.sseFrame("logout", &jsoncompat.Object{}, "")
			return
		}
		if changed {
			// The same persistent projection the HTTP routes read from,
			// fed the connection's own cursor (stream_incremental parity).
			// Pure text appends try the delta channel first — one small
			// frame instead of whole rows — and every other move keeps the
			// byte-identical changes/reset fallback. The scripted
			// conformance bridge has no live projection; it keeps serving
			// through TimelineRead like it always did.
			var payload *jsoncompat.Object
			event := "changes"
			if deltaAny, handled, err := h.liveTimeline(threadID, "deltas", map[string][]string{
				"after": {strconv.Itoa(sequence)},
			}); handled && err == nil {
				if delta, ok := deltaAny.(*jsoncompat.Object); ok {
					if deltaEpoch, _ := delta.MustGet("epoch").(string); deltaEpoch == epoch {
						payload, event = delta, "delta"
					}
				}
			}
			if payload == nil {
				payloadAny, handled, err := h.liveTimeline(threadID, "changes", map[string][]string{
					"after": {strconv.Itoa(sequence)},
					"epoch": {epoch},
					"start": {""},
				})
				if handled {
					payload, _ = payloadAny.(*jsoncompat.Object)
					if err != nil {
						payload = nil
					}
				} else {
					payload, _ = h.withTimelineAgents(
						bridge.TimelineRead(threadID, "changes")).(*jsoncompat.Object)
				}
				if payload != nil {
					if _, reset := payload.Get("reset"); reset {
						event = "reset"
					}
				}
			}
			if payload == nil {
				if err := h.ssePing(); err != nil {
					return
				}
			} else {
				epochValue, _ := payload.MustGet("epoch").(string)
				sequenceNumber, _ := payload.MustGet("sequence").(json.Number)
				parsed, _ := strconv.Atoi(sequenceNumber.String())
				epoch, sequence = epochValue, parsed
				if err := h.sseFrame(event, payload, epoch+"."+strconv.Itoa(sequence)); err != nil {
					return
				}
				if !markSynchronized() {
					return
				}
			}
		} else {
			if err := h.ssePing(); err != nil {
				return
			}
		}
		select {
		case <-h.request.Context().Done():
			return
		case <-bridge.Closed():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func isDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// acpOpenFailureBody 是 ACP 会话打开失败的 409 应答。从未发过消息的空聊天
// （Agent 没留转录，永远打不开）带 stale_empty_chat 与重建所需字段：普通聊天
// 由手机端在同一目录新建，团队主控由团队入口自动换新，而不是无限重试读取。
// 两条打开链路（按归属解析 / 显式 agent 参数）共用，保证同一会话结论一致。
func acpOpenFailureBody(kind string, manager *acpruntime.Manager, threadID, cwd string, err error) *jsoncompat.Object {
	title, stale := manager.StaleCreated(threadID)
	if !stale {
		return errorBody(acpSessionMessage(err))
	}
	body := errorBody("这条空聊天从未发送过消息，Agent 没有保留记录，无法继续使用")
	body.Set("code", "stale_empty_chat")
	body.Set("agent", kind)
	body.Set("cwd", cwd)
	body.Set("title", title)
	return body
}
