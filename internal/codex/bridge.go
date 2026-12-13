// Package codex owns the local desktop IPC side of the Go gateway. It keeps
// the latest authoritative snapshot for watched conversations and applies
// stream patches with revision checks before exposing it to HTTP/service.
package codex

import (
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/ipc"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/transport"
	"github.com/google/uuid"
)

type Session struct {
	daemonCwd  string // Explicit subscription on the desktop shared server.
	ReplyEpoch string // guarded by bridge.mu; reset when the native owner disconnects
	ID         string
	Owner      string
	State      any
	Revision   any
	Connected  bool
	Sequence   int
	Error      string
	Changed    chan struct{}
}

type Bridge struct {
	Host       string
	Home       string
	Executable string
	IPC        *ipc.Desktop
	Commands   *command.Ledger
	CLIPath    string
	cli        *cliRuntime
	daemon     *cliRuntime
	cliThreads map[string]string
	mu         sync.Mutex
	sessions   map[string]*Session
	following  map[string]bool
	followAt   map[string]time.Time
	followWG   sync.WaitGroup
	closing    bool
	// AutoApprove, when set, evaluates one pending approval request and may
	// answer it natively; the session/request identifiers feed the audit log.
	AutoApprove        func(sessionID, requestID, method string, params *jsoncompat.Object) *jsoncompat.Object
	autoPending        map[string]bool
	asyncReplies       map[string]*asyncReply
	AsyncReplyPath     string
	asyncRepliesLoaded bool
	catalogOnce        sync.Once
	catalog            *Catalog
}

func New(home, endpoint string) *Bridge {
	if endpoint == "" {
		endpoint = transport.CurrentOSEndpoint(home)
	}
	bridge := &Bridge{Host: "local", Home: home, Executable: "", IPC: ipc.NewDesktop(endpoint), sessions: map[string]*Session{}, autoPending: map[string]bool{}}
	bridge.IPC.OnEvent = bridge.handleEvent
	bridge.IPC.OnDisconnect = bridge.handleDisconnect
	return bridge
}

func (b *Bridge) session(id string) *Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session := b.sessions[id]; session != nil {
		return session
	}
	session := &Session{ID: id, Changed: make(chan struct{})}
	b.sessions[id] = session
	return session
}

// Watch attaches to a desktop conversation. Following is deliberately kept
// active after the short wait: the owner may publish its first snapshot later.
func (b *Bridge) Watch(id string, timeout time.Duration) (*Session, error) {
	if b.nativeRuntime(id) != nil {
		return b.readCLI(id)
	}
	if err := b.IPC.Connect(timeout); err != nil {
		return nil, err
	}
	session := b.session(id)
	b.mu.Lock()
	// A broadcast follow may have connected this session without an owner
	// (snapshots arrive for any open conversation). Operations need the
	// owner, so keep discovering until one is known — Python's send path
	// resolves thread-owner-discovery per call the same way.
	if session.Connected && session.Owner != "" {
		b.mu.Unlock()
		return session, nil
	}
	session.Error = ""
	b.mu.Unlock()
	response, err := b.IPC.Request("thread-owner-discovery", object(map[string]any{
		"hostId": b.Host, "conversationId": id,
	}), "", b.Host, 6*time.Second)
	if err == nil {
		if owner, ok := response.MustGet("handledByClientId").(string); ok {
			b.mu.Lock()
			session.Owner = owner
			b.mu.Unlock()
		}
	}
	b.mu.Lock()
	owner := session.Owner
	changed := session.Changed
	b.mu.Unlock()
	if err := b.IPC.Follow(id, owner, b.Host, true); err != nil {
		return session, err
	}
	select {
	case <-changed:
		return session, nil
	case <-time.After(timeout):
		return session, nil
	}
}

// WatchForWrite explicitly acquires execution ownership. History/SSE readers
// use Watch so observing an idle CLI thread never reacquires its writer lock.
func (b *Bridge) WatchForWrite(id string, timeout time.Duration) (*Session, error) {
	if b.nativeRuntime(id) != nil {
		return b.watchCLI(id)
	}
	return b.Watch(id, timeout)
}

func (b *Bridge) View(id string) (*jsoncompat.Object, bool) {
	b.mu.Lock()
	session := b.sessions[id]
	if session == nil {
		b.mu.Unlock()
		return nil, false
	}
	state, _ := session.State.(*jsoncompat.Object)
	if state == nil {
		b.mu.Unlock()
		return nil, false
	}
	copy := jsoncompat.Clone(state)
	result, _ := copy.(*jsoncompat.Object)
	b.mu.Unlock()
	return result, true
}

// ConnectionError reads the last connection failure without copying history.
func (b *Bridge) ConnectionError(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session := b.sessions[id]; session != nil {
		return session.Error
	}
	return ""
}

// Snapshot returns a copied state and the monotonic stream sequence.
func (b *Bridge) Snapshot(id string) (*jsoncompat.Object, int, bool, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[id]
	if session == nil {
		return nil, 0, false, ""
	}
	state, _ := session.State.(*jsoncompat.Object)
	if state == nil {
		return nil, session.Sequence, session.Connected, session.Error
	}
	copy, _ := jsoncompat.Clone(state).(*jsoncompat.Object)
	return copy, session.Sequence, session.Connected, session.Error
}

// LiveSequence reports the follower session's monotonic sequence so the SSE
// layer can wake on desktop patches; false when the thread is not followed.
func (b *Bridge) LiveSequence(id string) (int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[id]
	if session == nil {
		return 0, false
	}
	return session.Sequence, true
}

// Revision observes a follower without cloning its state or performing IPC.
// The channel also wakes on connection state changes.
func (b *Bridge) Revision(id string) (int, <-chan struct{}, bool) {
	sequence, changed, ready, _ := b.FollowerStatus(id)
	return sequence, changed, ready
}

// FollowerStatus distinguishes a retained snapshot from a connected owner.
func (b *Bridge) FollowerStatus(id string) (int, <-chan struct{}, bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[id]
	if session == nil {
		return 0, nil, false, false
	}
	return session.Sequence, session.Changed, session.State != nil, session.Connected
}

// EnsureWatching coalesces bounded reconnect attempts across SSE subscribers.
// Network discovery must never block a client's cancellation or idle wait.
func (b *Bridge) EnsureWatching(id string) {
	b.mu.Lock()
	if s := b.sessions[id]; s != nil && s.daemonCwd != "" && s.Connected && b.daemon != nil {
		// An explicitly attached viewer keeps its own subscription while open.
		b.daemon.lastUsed[id] = time.Now()
	}
	if b.closing || b.following[id] || time.Since(b.followAt[id]) < 5*time.Second {
		b.mu.Unlock()
		return
	}
	if session := b.sessions[id]; session != nil && session.Connected {
		b.mu.Unlock()
		return
	}
	if b.following == nil {
		b.following, b.followAt = map[string]bool{}, map[string]time.Time{}
	}
	b.following[id] = true
	b.followAt[id] = time.Now()
	b.followWG.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.followWG.Done()
		_, _ = b.Watch(id, 1500*time.Millisecond)
		b.mu.Lock()
		delete(b.following, id)
		b.mu.Unlock()
	}()
}

// Activity reports already-followed local sessions without activating a new
// desktop owner. This keeps list polling cheap and avoids resurrecting chats
// merely because they appear in saved history.
func (b *Bridge) Activity(ids []string) []*jsoncompat.Object {
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := make([]*jsoncompat.Object, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		row := jsoncompat.NewObject()
		row.Set("id", id)
		row.Set("host", b.Host)
		session := b.sessions[id]
		connected := session != nil && session.Connected
		row.Set("connected", connected)
		status := "unknown"
		var turnID, turnStatus string
		if session != nil {
			if state, ok := session.State.(*jsoncompat.Object); ok {
				if requests, ok := state.MustGet("requests").(*jsoncompat.Array); ok && len(requests.Items) > 0 {
					row.Set("pendingRequests", len(requests.Items))
				}
				if turns := model.OrderedTurns(state); len(turns.Items) > 0 {
					if turn, ok := turns.Items[len(turns.Items)-1].(*jsoncompat.Object); ok {
						turnID, _ = turn.MustGet("turnId").(string)
						if turnID == "" {
							turnID, _ = turn.MustGet("id").(string)
						}
						turnStatus, _ = turn.MustGet("status").(string)
					}
				}
			}
		}
		if connected {
			status = "idle"
			if turnStatus == "inProgress" {
				status = "active"
			}
		}
		row.Set("status", status)
		if turnID != "" {
			row.Set("turnId", turnID)
		}
		if turnStatus != "" {
			row.Set("turnStatus", turnStatus)
		}
		rows = append(rows, row)
	}
	return rows
}

// PendingChatRequests returns only live, already-followed threads. It never
// probes another owner or reconnects a thread during activity polling.
func (b *Bridge) PendingChatRequests() []*jsoncompat.Object {
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []*jsoncompat.Object
	for id, session := range b.sessions {
		state, _ := session.State.(*jsoncompat.Object)
		if state == nil || !session.Connected {
			continue
		}
		requests := model.PendingRequests(state)
		if len(requests.Items) == 0 {
			continue
		}
		row := jsoncompat.NewObject()
		row.Set("id", id)
		row.Set("host", b.Host)
		row.Set("title", state.MustGet("title"))
		row.Set("requests", requests)
		rows = append(rows, row)
	}
	return rows
}

func (b *Bridge) Wait(id string, timeout time.Duration) *Session {
	b.mu.Lock()
	session := b.sessions[id]
	if session == nil {
		b.mu.Unlock()
		return nil
	}
	changed := session.Changed
	b.mu.Unlock()
	select {
	case <-changed:
	case <-time.After(timeout):
	}
	return session
}

func (b *Bridge) handleEvent(message *jsoncompat.Object) {
	if message.MustGet("method") == "client-status-changed" {
		params, _ := message.MustGet("params").(*jsoncompat.Object)
		if params != nil && params.MustGet("status") == "disconnected" {
			owner, _ := params.MustGet("clientId").(string)
			id, _ := params.MustGet("conversationId").(string)
			host, _ := params.MustGet("hostId").(string)
			if owner != "" && (host == b.Host || id == "" && host == "") {
				b.disconnectDesktopSessions(owner, id)
			}
		}
		return
	}
	if message.MustGet("method") != "thread-stream-state-changed" {
		return
	}
	params, _ := message.MustGet("params").(*jsoncompat.Object)
	if params == nil || params.MustGet("hostId") != b.Host {
		return
	}
	id, _ := params.MustGet("conversationId").(string)
	change, _ := params.MustGet("change").(*jsoncompat.Object)
	if id == "" || change == nil {
		return
	}
	if b.nativeRuntime(id) != nil {
		return
	}
	session := b.session(id)
	b.mu.Lock()
	if route, _ := b.nativeRouteLocked(id); route != nil {
		b.mu.Unlock()
		return
	}
	if owner, ok := message.MustGet("sourceClientId").(string); ok && session.Owner != "" && owner != session.Owner {
		b.mu.Unlock()
		return
	}
	// Current desktops emit v13 canonical history. Its snapshot and JSON patch
	// envelopes match v11; the model already handles both canonical/plain turns.
	// Keep unsupported future versions explicit instead of silently freezing UI.
	switch message.MustGet("version") {
	case jsoncompat.Num(11), jsoncompat.Num(13):
	default:
		problem := "桌面事件协议版本不兼容（" + jsoncompat.PyStr(message.MustGet("version")) + "），请更新网关"
		if session.Connected || session.Error != problem {
			session.Connected, session.Error = false, problem
			session.Sequence++
			close(session.Changed)
			session.Changed = make(chan struct{})
			log.Printf("codex stream %s: %s", id, problem)
		}
		b.mu.Unlock()
		return
	}
	switch change.MustGet("type") {
	case "snapshot":
		state, _ := change.MustGet("conversationState").(*jsoncompat.Object)
		if state == nil || state.MustGet("id") != id {
			session.Error = "桌面快照与会话不匹配"
			session.Connected = false
			break
		}
		session.State = jsoncompat.Clone(state)
		session.Revision = change.MustGet("revision")
		session.Connected = true
		session.Error = ""
	case "patches":
		if session.State == nil || !jsonEqual(session.Revision, change.MustGet("baseRevision")) {
			session.Error = "同步状态发生变化，正在重新读取桌面快照"
			session.Connected = false
			break
		}
		patched, err := model.ApplyPatches(session.State, array(change.MustGet("patches")))
		if err != nil {
			session.Error = err.Error()
			session.Connected = false
			break
		}
		session.State = patched
		session.Revision = change.MustGet("revision")
		session.Connected = true
	}
	session.Sequence++
	close(session.Changed)
	session.Changed = make(chan struct{})
	b.mu.Unlock()
	b.autoApprovePending(id)
}

func (b *Bridge) autoApprovePending(id string) {
	if b.AutoApprove == nil {
		return
	}
	state, _, _, _ := b.Snapshot(id)
	// A broadcast follow can fire before the first snapshot lands; there is
	// no state to inspect yet. NormalizeState(nil) would panic.
	if state == nil {
		return
	}
	view := model.NormalizeState(state, true)
	requests, _ := view.MustGet("requests").(*jsoncompat.Array)
	if requests == nil {
		return
	}
	for _, value := range requests.Items {
		request, _ := value.(*jsoncompat.Object)
		if request == nil || request.MustGet("supported") != true {
			continue
		}
		method, _ := request.MustGet("method").(string)
		key := id + ":" + jsoncompat.PyStr(request.MustGet("id"))
		b.mu.Lock()
		claimed := b.autoPending[key]
		if !claimed {
			b.autoPending[key] = true
		}
		b.mu.Unlock()
		if claimed {
			continue
		}
		params, _ := request.MustGet("params").(*jsoncompat.Object)
		if response := b.AutoApprove(id, jsoncompat.PyStr(request.MustGet("id")), method, params); response != nil {
			_, _ = b.Respond(id, jsoncompat.PyStr(request.MustGet("id")), response)
		} else {
			b.mu.Lock()
			delete(b.autoPending, key)
			b.mu.Unlock()
		}
	}
}

func (b *Bridge) handleDisconnect() {
	b.disconnectDesktopSessions("", "")
}

func (b *Bridge) disconnectDesktopSessions(owner, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, session := range b.sessions {
		if owner != "" && session.Owner != owner || id != "" && session.ID != id {
			continue
		}
		if route, _ := b.nativeRouteLocked(session.ID); route != nil {
			continue
		}
		session.Connected, session.Owner, session.Revision = false, "", nil
		session.ReplyEpoch = ""
		session.Error = "桌面会话连接已断开，正在等待重连"
		session.Sequence++
		close(session.Changed)
		session.Changed = make(chan struct{})
	}
}

func (b *Bridge) Close() {
	b.mu.Lock()
	b.closing = true
	b.mu.Unlock()
	b.IPC.Close()
	b.followWG.Wait()
	// An in-flight connect may have completed after the first Close.
	b.IPC.Close()
	b.closeCLI()
}

// Owner reports the desktop client id recorded for a followed session. The
// field is guarded by the bridge lock (Watch and handleEvent write it from
// other goroutines), so cross-package readers must go through here.
func (b *Bridge) Owner(session *Session) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return session.Owner
}

// ExecutionOwner reports a connected writer, independently of the selected route.
func (b *Bridge) ExecutionOwner(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[id]
	if session == nil || !session.Connected || session.Owner == "" {
		return ""
	}
	if session.Owner == "cli" {
		return "cli"
	}
	return "desktop"
}

// ErrorOr returns the followed session's recorded connection error, or
// fallback when none is set — bridge-lock guarded like Owner.
func (b *Bridge) ErrorOr(session *Session, fallback string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session.Error != "" {
		return session.Error
	}
	return fallback
}

// ownerAndError snapshots the fields Call needs before dispatching an
// operation; both are bridge-lock guarded.
func (b *Bridge) ownerAndError(session *Session) (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return session.Owner, session.Error
}

// Call sends a follower operation to the conversation owner.
func (b *Bridge) Call(id, method string, params *jsoncompat.Object, timeout time.Duration) (*jsoncompat.Object, error) {
	if b.nativeRuntime(id) != nil {
		return b.callCLI(id, method, params, timeout)
	}
	session, err := b.Watch(id, 1500*time.Millisecond)
	if err != nil {
		return nil, err
	}
	owner, connectError := b.ownerAndError(session)
	if owner == "" {
		if connectError == "" {
			connectError = "请先在桌面 App 打开此聊天"
		}
		return nil, errors.New(connectError)
	}
	request := jsoncompat.NewObject()
	request.Set("conversationId", id)
	if params != nil {
		for _, key := range params.Keys() {
			value, _ := params.Get(key)
			request.Set(key, value)
		}
	}
	response, err := b.IPC.Request(method, request, owner, b.Host, timeout)
	if err != nil {
		return nil, err
	}
	result, _ := response.MustGet("result").(*jsoncompat.Object)
	if result == nil {
		result = jsoncompat.NewObject()
	}
	return result, nil
}

func (b *Bridge) StartTurn(id, submissionID, text string) (*jsoncompat.Object, error) {
	return b.StartTurnWithOptions(id, submissionID, text, "send", "", nil, nil)
}

// StartTurnWithOptions preserves the mobile mode contract for native Codex
// owners. SkillInput is one resolved Skill block (catalog validate output);
// images ride as localImage input items while every attachment is also
// declared in the turn context's fileAttachments, mirroring the Python
// adapter's dispatch_turn (the desktop App reads paths from there).
type SkillInput struct {
	Name string
	Path string
}

type AttachmentInput struct {
	Name  string
	Path  string
	Image bool
}

func (b *Bridge) StartTurnWithOptions(id, submissionID, text, mode, workMode string, skills []SkillInput, attachments []AttachmentInput) (*jsoncompat.Object, error) {
	request, context := b.turnStartPayload(id, submissionID, text, workMode, skills, attachments)
	if mode == "steer" {
		return b.steer(id, "", request, context)
	}
	turnStart := jsoncompat.NewObject()
	turnStart.Set("request", request)
	turnStart.Set("context", context)
	params := jsoncompat.NewObject()
	params.Set("turnStart", turnStart)
	return b.Call(id, "thread-follower-start-turn", params, 90*time.Second)
}

// SteerQueued binds the supplement to the turn observed before ledger claim.
func (b *Bridge) SteerQueued(id, turnID, submissionID, text string, files []AttachmentInput) (*jsoncompat.Object, error) {
	request, context := b.turnStartPayload(id, submissionID, text, "", nil, files)
	return b.steer(id, turnID, request, context)
}

func (b *Bridge) steer(id, expected string, request, context *jsoncompat.Object) (*jsoncompat.Object, error) {
	params := object(map[string]any{"clientUserMessageId": request.MustGet("clientUserMessageId"), "input": request.MustGet("input")})
	if b.UsesAppServer(id) {
		addAppServerFileReferences(request, context)
		params.Set("expectedTurnId", expected)
		return b.callCLI(id, "thread-follower-steer-turn", params, 30*time.Second)
	}
	if expected != "" && (b.activeCLITurn(id) != expected || context.MustGet("fileAttachments") != nil) {
		return nil, command.Rejected(errNativeRouteChanged)
	}
	params.Set("restoreMessage", object(map[string]any{"request": request, "context": context}))
	params.Set("attachments", &jsoncompat.Array{})
	return b.Call(id, "thread-follower-steer-turn", params, 30*time.Second)
}

// turnStartPayload builds the follower turn-start request and its context
// (Python dispatch_turn's shape): images ride as localImage input items,
// skills as skill blocks, and every attachment is declared in the context's
// fileAttachments so the desktop App can resolve the local paths.
func (b *Bridge) turnStartPayload(id, submissionID, text, workMode string, skills []SkillInput, attachments []AttachmentInput) (*jsoncompat.Object, *jsoncompat.Object) {
	input := jsoncompat.NewObject()
	input.Set("type", "text")
	input.Set("text", text)
	input.Set("text_elements", &jsoncompat.Array{})
	inputs := &jsoncompat.Array{Items: []any{input}}
	for _, skill := range skills {
		block := jsoncompat.NewObject()
		block.Set("type", "skill")
		block.Set("name", skill.Name)
		block.Set("path", skill.Path)
		inputs.Items = append(inputs.Items, block)
	}
	for _, attachment := range attachments {
		if !attachment.Image {
			continue
		}
		block := jsoncompat.NewObject()
		block.Set("type", "localImage")
		block.Set("path", attachment.Path)
		inputs.Items = append(inputs.Items, block)
	}
	request := jsoncompat.NewObject()
	request.Set("threadId", id)
	request.Set("input", inputs)
	request.Set("clientUserMessageId", submissionID)
	context := jsoncompat.NewObject()
	context.Set("inheritThreadSettings", true)
	context.Set("attachments", &jsoncompat.Array{})
	context.Set("commentAttachments", &jsoncompat.Array{})
	if len(attachments) > 0 {
		files := &jsoncompat.Array{}
		for _, attachment := range attachments {
			file := jsoncompat.NewObject()
			file.Set("path", attachment.Path)
			file.Set("label", attachment.Name)
			files.Items = append(files.Items, file)
		}
		context.Set("fileAttachments", files)
	}
	if workMode != "" {
		state, _, _, _ := b.Snapshot(id)
		modelName, effort := "", ""
		if state != nil {
			modelName, _ = state.MustGet("latestModel").(string)
			effort, _ = state.MustGet("latestReasoningEffort").(string)
		}
		if modelName == "" {
			// The caller reports this through StartTurnWithOptions' error
			// path; here the payload simply stays without a mode override.
			return request, context
		}
		settings := jsoncompat.NewObject()
		settings.Set("model", modelName)
		settings.Set("developer_instructions", nil)
		if effort != "" {
			settings.Set("reasoning_effort", effort)
		}
		collaboration := jsoncompat.NewObject()
		if workMode == "plan" {
			collaboration.Set("mode", "plan")
		} else {
			collaboration.Set("mode", "default")
		}
		collaboration.Set("settings", settings)
		request.Set("collaborationMode", collaboration)
	}
	return request, context
}

// EditLastUserTurn replaces one user turn in place and regenerates the
// answer (thread-follower-edit-last-user-turn). serviceTier rides along
// when the thread pinned one.
func (b *Bridge) EditLastUserTurn(id, turnID, text, serviceTier string) (*jsoncompat.Object, error) {
	params := jsoncompat.NewObject()
	params.Set("turnId", turnID)
	params.Set("message", text)
	params.Set("shouldSendPermissionOverrides", false)
	if serviceTier != "" {
		params.Set("serviceTier", serviceTier)
	}
	return b.Call(id, "thread-follower-edit-last-user-turn", params, 90*time.Second)
}

func (b *Bridge) Interrupt(id string, expectedTurnIDs ...string) (*jsoncompat.Object, error) {
	state, _, _, _ := b.Snapshot(id)
	if state == nil {
		return nil, errors.New("请先在桌面 App 打开此聊天")
	}
	turnID := ""
	if turns, ok := state.MustGet("turns").(*jsoncompat.Array); ok {
		for index := len(turns.Items) - 1; index >= 0; index-- {
			turn, _ := turns.Items[index].(*jsoncompat.Object)
			if turn == nil {
				continue
			}
			if turn.MustGet("status") == "inProgress" {
				turnID, _ = turn.MustGet("turnId").(string)
				if turnID == "" {
					turnID, _ = turn.MustGet("id").(string)
				}
				break
			}
		}
	}
	if turnID == "" {
		return nil, errors.New("当前没有可停止的任务")
	}
	if len(expectedTurnIDs) > 0 && expectedTurnIDs[0] != "" && expectedTurnIDs[0] != turnID {
		return nil, errors.New("任务已切换，未停止新的任务；请刷新聊天")
	}
	params := jsoncompat.NewObject()
	params.Set("mode", "user-stop")
	params.Set("expectedTurnId", turnID)
	return b.Call(id, "thread-follower-interrupt-turn", params, 30*time.Second)
}

func (b *Bridge) UpdateSettings(id, modelName, effort string, fastMode *bool) (*jsoncompat.Object, error) {
	settings := jsoncompat.NewObject()
	settings.Set("model", modelName)
	settings.Set("effort", effort)
	if fastMode != nil {
		if *fastMode {
			settings.Set("serviceTier", "fast")
		} else {
			settings.Set("serviceTier", "default")
		}
	}
	params := jsoncompat.NewObject()
	params.Set("threadSettings", settings)
	return b.Call(id, "thread-follower-update-thread-settings", params, 30*time.Second)
}

func (b *Bridge) Respond(id, requestID string, response *jsoncompat.Object, commandIDs ...string) (*jsoncompat.Object, error) {
	commandID := ""
	if len(commandIDs) > 0 {
		commandID = commandIDs[0]
	}
	scope := "reply:codex:" + id + ":" + requestID
	if raw, err, found := b.Commands.Replay(commandID, scope, response); found {
		if err != nil {
			return nil, err
		}
		value, err := jsoncompat.Unmarshal(raw)
		result, _ := value.(*jsoncompat.Object)
		return result, err
	}
	if b.Commands == nil && b.nativeRuntime(id) != nil && !strings.HasPrefix(requestID, "async:") {
		return b.respondCLI(id, requestID, response)
	}
	if strings.HasPrefix(requestID, "async:") {
		if result, err, found := b.existingAsyncReply(id, requestID, response); found {
			return result, err
		}
	}
	state, _, _, _ := b.Snapshot(id)
	if state == nil {
		return nil, errors.New("请先在桌面 App 打开此聊天")
	}
	view := model.NormalizeState(state, true)
	requests, _ := view.MustGet("requests").(*jsoncompat.Array)
	var pending *jsoncompat.Object
	if requests != nil {
		for _, value := range requests.Items {
			entry, _ := value.(*jsoncompat.Object)
			if entry != nil && jsoncompat.PyStr(entry.MustGet("id")) == requestID {
				pending = entry
				break
			}
		}
	}
	if pending == nil {
		return nil, errors.New("请求已过期，请刷新聊天")
	}
	method, _ := pending.MustGet("method").(string)
	if supported, _ := pending.MustGet("supported").(bool); !supported {
		return nil, errors.New("此类请求请在桌面 App 中处理")
	}
	if method == "bridge/requestUserInputAsync" {
		return b.respondAsyncQuestion(id, requestID, pending, response)
	}
	if b.Commands != nil {
		session := b.session(id)
		b.mu.Lock()
		if session.ReplyEpoch == "" {
			session.ReplyEpoch = uuid.NewString()
		}
		epoch := session.ReplyEpoch
		b.mu.Unlock()
		// UI normalization omits native identity fields such as turnId. Hash
		// the original request so a reused RPC id cannot consume an old receipt.
		nativeParams := pending.MustGet("params")
		if c := b.nativeRuntime(id); c != nil {
			c.mu.Lock()
			if raw := c.pending[id+"\x00"+requestID]; raw != nil {
				nativeParams = jsoncompat.Clone(raw.MustGet("params"))
			}
			c.mu.Unlock()
		} else {
			for _, value := range model.PendingRequests(state).Items {
				if raw, ok := value.(*jsoncompat.Object); ok && jsoncompat.PyStr(raw.MustGet("id")) == requestID {
					nativeParams = raw.MustGet("params")
					break
				}
			}
		}
		target := scope + ":" + epoch + ":" + command.Hash(map[string]any{"method": method, "params": nativeParams})
		if commandID == "" {
			commandID = target
		}
		raw, err := b.Commands.Run(command.Intent{ID: commandID, Scope: scope, Target: target, Payload: response}, func() (any, error) {
			if b.nativeRuntime(id) != nil {
				return b.respondCLI(id, requestID, response)
			}
			return b.respondDesktop(id, pending.MustGet("id"), method, response)
		})
		if err != nil {
			return nil, err
		}
		value, err := jsoncompat.Unmarshal(raw)
		result, _ := value.(*jsoncompat.Object)
		return result, err
	}
	return b.respondDesktop(id, pending.MustGet("id"), method, response)
}

func (b *Bridge) respondDesktop(id string, requestID any, method string, response *jsoncompat.Object) (*jsoncompat.Object, error) {
	mapping := map[string]string{
		"item/commandExecution/requestApproval": "thread-follower-command-approval-decision",
		"item/fileChange/requestApproval":       "thread-follower-file-approval-decision",
		"item/permissions/requestApproval":      "thread-follower-permissions-request-approval-response",
		"item/tool/requestUserInput":            "thread-follower-submit-user-input",
		"tool/requestUserInput":                 "thread-follower-submit-user-input",
		"mcpServer/elicitation/request":         "thread-follower-submit-mcp-server-elicitation-response",
	}
	operation, ok := mapping[method]
	if !ok {
		return nil, errors.New("此类请求请在桌面 App 中处理")
	}
	payload := jsoncompat.NewObject()
	payload.Set("requestId", requestID)
	if method == "item/permissions/requestApproval" || method == "item/tool/requestUserInput" || method == "tool/requestUserInput" || method == "mcpServer/elicitation/request" {
		payload.Set("response", response)
	} else {
		for _, key := range response.Keys() {
			value, _ := response.Get(key)
			payload.Set(key, value)
		}
	}
	return b.Call(id, operation, payload, 30*time.Second)
}

func object(value map[string]any) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	for key, item := range value {
		result.Set(key, item)
	}
	return result
}

func array(value any) *jsoncompat.Array {
	result, _ := value.(*jsoncompat.Array)
	if result == nil {
		return &jsoncompat.Array{}
	}
	return result
}

func jsonEqual(left, right any) bool {
	return string(jsoncompat.EncodeCompact(left)) == string(jsoncompat.EncodeCompact(right))
}

var _ = errors.New
