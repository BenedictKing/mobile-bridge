package httpd

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/subagents"
	"github.com/BenedictKing/mobile-bridge/internal/timeline"
)

// Server itself is the production local bridge. The old scripted bridge is
// retained only by isolated conformance fixtures; normal gateway requests
// must read the configured Codex/store state.
func (s *Server) SessionsList() any {
	result := jsoncompat.NewObject()
	result.Set("sessions", &jsoncompat.Array{})
	result.Set("unavailableHosts", &jsoncompat.Array{})
	return result
}

func (s *Server) AccountsPublic() any {
	result := jsoncompat.NewObject()
	result.Set("accounts", &jsoncompat.Array{})
	result.Set("activeId", nil)
	state := jsoncompat.NewObject()
	state.Set("phase", "idle")
	result.Set("switch", state)
	result.Set("canSwitch", true)
	return result
}

func (s *Server) ForHost(host string) (SessionBridge, error) {
	if host != "" && host != "local" {
		return nil, fmt.Errorf("KeyError: %s", host)
	}
	return s, nil
}

func (s *Server) Session(threadID string) *ScriptedSession {
	epoch, sequence := "go-"+threadID, 0
	if liveEpoch, liveSequence, ok := s.refreshLiveProjection(threadID); ok {
		epoch, sequence = liveEpoch, liveSequence
	}
	session := &ScriptedSession{Epoch: epoch, Sequence: sequence}
	server := s
	session.Live = func() (string, int, bool) { return server.refreshLiveProjection(threadID) }
	session.Watch = func() <-chan struct{} { return server.liveProjectionChanges(threadID) }
	session.ExtraWatch = server.shellRunWatch
	return session
}

// acpAgentSet returns the configured per-kind ACP managers, folding the
// generic GATEWAY_ACP_BIN manager in as "acp" when no kinds were wired.
func (s *Server) acpAgentSet() map[string]*acpruntime.Manager {
	if len(s.ACPAgents) > 0 {
		return s.ACPAgents
	}
	if s.ACP != nil {
		return map[string]*acpruntime.Manager{"acp": s.ACP}
	}
	return nil
}

// acpResolution describes one thread's ACP ownership: manager != nil means
// the id belongs to this ACP agent (session nil when it cannot be opened).
type acpResolution struct {
	kind    string
	manager *acpruntime.Manager
	session *acpruntime.Session
	err     error
}

// resolveACP resolves a control handle. Read-only callers use
// resolveACPHistory instead, so native transcript support never starts an agent.
func (s *Server) resolveACP(threadID string) acpResolution {
	return s.resolveACPMode(threadID, false)
}

func (s *Server) resolveACPHistory(threadID string) acpResolution {
	return s.resolveACPMode(threadID, true)
}

func (s *Server) resolveACPMode(threadID string, history bool) acpResolution {
	if s.hiddenSession(threadID) {
		return acpResolution{err: acpruntime.ErrSessionHidden}
	}
	owner := s.lookupACPOwner(threadID, history)
	if owner.err == acpruntime.ErrSessionHidden || (owner.manager != nil && s.Hidden.hiddenAlias(owner.manager, threadID)) {
		return acpResolution{err: acpruntime.ErrSessionHidden}
	}
	if owner.session != nil {
		owner.session.Touch()
		return owner
	}
	if owner.manager == nil {
		return owner
	}
	return s.openACPMode(owner.kind, owner.manager, threadID, history)
}

// lookupACPOwner identifies the owner without opening a session. A delete
// can use a cached association even when retrying an already hidden thread.
func (s *Server) lookupACPOwner(threadID string, history bool) acpResolution {
	agents := s.acpAgentSet()
	if len(agents) == 0 || threadID == "" {
		return acpResolution{}
	}
	kinds := make([]string, 0, len(agents))
	for kind := range agents {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		manager := agents[kind]
		if manager == nil {
			continue
		}
		if session := manager.Peek(threadID); session != nil {
			return acpResolution{kind: kind, manager: manager, session: session}
		}
	}
	for _, kind := range kinds {
		manager := agents[kind]
		if manager == nil || !manager.Knows(threadID) {
			continue
		}
		return acpResolution{kind: kind, manager: manager}
	}
	if s.hiddenSession(threadID) {
		return acpResolution{} // Never probe a cold agent for a hidden thread.
	}
	// A legacy backend-only hide can outlive both the creation record and
	// the provider's catalog. Its native mapping still identifies the owner.
	for _, kind := range kinds {
		if manager := agents[kind]; manager != nil && s.Hidden.hiddenAlias(manager, threadID) {
			return acpResolution{kind: kind, manager: manager, err: acpruntime.ErrSessionHidden}
		}
	}
	if history {
		// On a cold cache, check disk-backed catalogs before asking any
		// unrelated ACP executable to enumerate its sessions.
		for _, kind := range kinds {
			manager := agents[kind]
			if manager != nil && manager.NativeListExclusive && manager.NativeList != nil && !manager.HasListCache() {
				_, _ = manager.List(0)
				if manager.Knows(threadID) {
					return acpResolution{kind: kind, manager: manager}
				}
			}
		}
	}
	checkedCodex := false
	for _, kind := range kinds {
		manager := agents[kind]
		if manager == nil || manager.HasListCache() {
			continue
		}
		if history && !checkedCodex && s.Store != nil {
			if _, err := s.Store.SavedRollout(threadID); err == nil {
				return acpResolution{}
			}
			checkedCodex = true
		}
		if _, err := manager.List(15 * time.Second); err != nil {
			continue
		}
		if manager.Knows(threadID) {
			return acpResolution{kind: kind, manager: manager}
		}
	}
	return acpResolution{}
}

func (s *Server) openACPMode(kind string, manager *acpruntime.Manager, threadID string, history bool) acpResolution {
	if !history || manager.NativeTranscript == nil {
		return s.openACP(kind, manager, threadID)
	}
	cwd := manager.CwdFor(threadID)
	if cwd == "" {
		return acpResolution{kind: kind, manager: manager,
			err: errors.New("找不到这个会话的工作目录，请稍后刷新列表")}
	}
	session, err := manager.OpenHistory(threadID, cwd)
	if err != nil {
		return acpResolution{kind: kind, manager: manager, err: err}
	}
	return acpResolution{kind: kind, manager: manager, session: session}
}

func (s *Server) openACP(kind string, manager *acpruntime.Manager, threadID string) acpResolution {
	cwd := manager.CwdFor(threadID)
	if cwd == "" {
		return acpResolution{kind: kind, manager: manager,
			err: errors.New("找不到这个会话的工作目录，请稍后刷新列表")}
	}
	// Open 对已在线的会话原样返回句柄；只有真的重新加载（空闲回收、网关重启
	// 之后）才需要补回团队能力档的模型设置。
	reopened := manager.Peek(threadID) == nil
	session, err := manager.Open(threadID, cwd, manager.InitializeTimeout)
	if err != nil {
		return acpResolution{kind: kind, manager: manager, err: err}
	}
	if reopened {
		s.restoreProfileSettings(kind, session)
	}
	return acpResolution{kind: kind, manager: manager, session: session}
}

// acpSessionMessage turns the wrapper's ownership rejection into an
// actionable phone message; every other error passes through unchanged.
func acpSessionMessage(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if strings.Contains(text, "already owned by an active write handle") ||
		strings.Contains(text, "already owned") {
		return "此会话正在桌面 App 中打开，手机端暂不能接入；请先在桌面端切换到其他会话（或退出桌面 App）后重试"
	}
	return text
}

// acpViewState shapes one ACP snapshot into the chat-screen view contract:
// the snapshot plus host/agent/capabilities and the liveness flags the web
// app renders (mirrors service.Bridge.view's ACP annotations). On-disk
// child agents decorate the view when the agent has a subagent store; a
// roster change bumps the session sequence so projections rebuild.
func (s *Server) acpViewState(kind string, manager *acpruntime.Manager, session *acpruntime.Session) *jsoncompat.Object {
	session.RefreshNative()
	var activity subagents.Activity
	if manager.Subagents != nil {
		activity = manager.Subagents.Activity(session.ID)
		session.NoteSubagents(activity.Revision)
	}
	view, sequence := session.SnapshotWithSequence()
	// Settled turns become actionable so the shared projection derives
	// editable/forkable rows (the phone's branch controls) — see acp_fork.go.
	annotateACPForkability(view)
	view.Set("sequence", jsoncompat.Num(sequence))
	if manager.Subagents != nil {
		subagents.Inject(view, activity)
	}
	metadata := s.acpViewMetadata(kind, manager, session)
	for _, key := range metadata.Keys() {
		view.Set(key, metadata.MustGet(key))
	}
	s.annotateSourceMaintenance(session.ID, view)
	return view
}

// acpViewMetadata reads independent controls without copying conversation turns.
func (s *Server) acpViewMetadata(kind string, manager *acpruntime.Manager, session *acpruntime.Session) *jsoncompat.Object {
	view := jsoncompat.NewObject()
	view.Set("goal", nil)
	view.Set("host", "local")
	view.Set("hostLabel", "此电脑")
	view.Set("agent", kind)
	// Absent unless the chat belongs to another app than the kind is named
	// after, so every other view keeps its exact shape.
	if label := session.AgentLabel(); label != "" {
		view.Set("agentLabel", label)
	}
	if session.ReadOnly() {
		view.Set("connected", false)
	}
	transport := s.acpGoalTransport(kind, manager)
	// Effective capabilities: the profile is only the adapter prior — each
	// entry must also carry runtime evidence for THIS session before the
	// phone offers the control (审计 §3：不能把 profile 静态声明当运行时证明).
	commandSkills := manager.CommandSkills(session)
	capabilities := &jsoncompat.Array{}
	for _, capability := range manager.Capabilities {
		switch capability {
		case "goals":
			// Only advertised when this gateway actually serves the agent's
			// goal transport (mcode); otherwise hide the control rather than
			// offer a goal mode that silently degrades to a plain prompt.
			if transport == nil {
				continue
			}
		case "steer":
			// The send path refuses steer without a steering RPC
			// (sessions.go 的 SteerMethod 门控)；UI 不得提供运行时会拒绝
			// 的入口——profile 声明本身不是运行时证据。
			if manager.SteerMethod == "" {
				continue
			}
		case "skills":
			// The picker reads the session's advertised slash commands; a
			// session that never lists any (旧会话不广播命令) hides the
			// entry until the agent sends available_commands_update.
			if len(commandSkills) == 0 {
				continue
			}
		}
		// Branching passes through: acp_fork.go synthesizes it on the
		// gateway, so it needs no native evidence.
		capabilities.Items = append(capabilities.Items, capability)
	}
	if s.ACPGoals != nil && kind != "mcode" && transport == nil {
		capabilities.Items = append(capabilities.Items, "goals")
		view.Set("goalRuntimeAvailable", true)
		view.Set("goalProvider", "gateway")
		if active, ok := s.gatewayGoalFor(kind, session.ID); ok {
			view.Set("goal", gatewayGoalView(active))
		}
	}
	if session.DesktopOwned() {
		// A transcript-backed view of a desktop-owned session is readable
		// but cannot steer or answer; branching stays available. A plain
		// history view is NOT flagged: the composer stays live and the first
		// mutation attaches in place, so every listed chat can be joined.
		filtered := &jsoncompat.Array{}
		for _, capability := range capabilities.Items {
			if capability == "fork" {
				filtered.Items = append(filtered.Items, capability)
			}
		}
		capabilities = filtered
		view.Set("readOnly", true)
	}
	view.Set("capabilities", capabilities)
	if manager.TerminalWaiting != nil && manager.TerminalWaiting(session.ID) {
		view.Set("terminalWaiting", true)
	}
	if transport != nil {
		// The panel fields modes.js render ride the view like codex's
		// overlay; the goal row itself comes from the agent's own RPC read
		// (never a spawn — absent sessions read as no goal).
		s.applyGoalOverlayWith(transport, session.ID, view)
	}
	view.Set("connecting", false)
	view.Set("activating", false)
	view.Set("loadingHistory", false)
	return view
}

// codexCapabilities mirrors the CodexAdapter capability set minus the
// surfaces the Go gateway has not ported yet (the native goal send path);
// each entry re-enables a phone control that reads it from the timeline
// meta. Fork branches work through the app-server's thread/fork.
func (s *Server) codexCapabilities() *jsoncompat.Array {
	items := []string{"accounts", "editMessage", "fastMode", "fork", "fullHistory",
		"goals", "notificationScan", "rename", "serviceTier", "skills", "steer"}
	array := &jsoncompat.Array{}
	for _, item := range items {
		array.Items = append(array.Items, item)
	}
	return array
}

func (s *Server) codexCapabilitiesFor(threadID string) *jsoncompat.Array {
	capabilities := s.codexCapabilities()
	if s.Codex == nil || (!s.Codex.UsesAppServer(threadID) && !s.Creations.terminalTarget(threadID)) {
		return capabilities
	}
	filtered := &jsoncompat.Array{}
	for _, value := range capabilities.Items {
		if value != "editMessage" && value != "fork" && value != "goals" {
			filtered.Items = append(filtered.Items, value)
		}
	}
	return filtered
}

// agentRoster mirrors Registry.kinds(): every enabled agent including codex,
// sorted, as {kind,label} descriptors for /api/projects and timeline meta.
func (s *Server) agentRoster() *jsoncompat.Array {
	type rosterEntry struct {
		kind, label string
		wrapper     *jsoncompat.Object
	}
	entries := []rosterEntry{}
	agents := s.acpAgentSet()
	if len(agents) == 0 {
		return &jsoncompat.Array{}
	}
	for kind, manager := range agents {
		if manager == nil {
			continue
		}
		label := manager.Label
		if label == "" {
			label = kind
		}
		entry := rosterEntry{kind: kind, label: label}
		if manager.WrapperStatus != nil {
			entry.wrapper = manager.WrapperStatus()
		}
		entries = append(entries, entry)
	}
	entries = append(entries, rosterEntry{kind: "codex", label: "Codex"})
	sort.Slice(entries, func(i, j int) bool { return entries[i].kind < entries[j].kind })
	roster := &jsoncompat.Array{}
	for _, entry := range entries {
		item := jsoncompat.NewObject()
		item.Set("kind", entry.kind)
		item.Set("label", entry.label)
		if entry.wrapper != nil {
			// 托管 npm 包装层的版本状态：手机端据此提示升级失败等问题。
			item.Set("wrapper", entry.wrapper)
		}
		roster.Items = append(roster.Items, item)
	}
	return roster
}

// refreshLiveProjection mirrors liveTimeline's read path for the SSE loop:
// read the current native or attached view, fold it into the shared per-thread
// projection, and report the projection's epoch/sequence.
func (s *Server) refreshLiveProjection(threadID string) (string, int, bool) {
	slot := s.liveProjectionSlot(threadID)
	if slot == nil {
		return "", 0, false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	_, _, ok := s.refreshProjectionLocked(threadID, slot, false)
	current := slot.timeline.State()
	sequence, _ := strconv.Atoi(current.Sequence)
	return current.Epoch, sequence, ok || current.Sequence != ""
}

// codexSubagentView decorates a codex view with on-disk child agents
// (thread_spawn_edges via the store), mirroring service.Bridge._add_subagents.
// No sequence bump: the codex IPC sequence stays authoritative, rows land on
// the next natural rebuild — same as Python.
func (s *Server) codexSubagentView(threadID string, view *jsoncompat.Object) {
	if s.Store == nil {
		return
	}
	s.subagentOnce.Do(func() {
		s.codexSubagents = subagents.NewFlattener(s.Store.Subagents())
	})
	subagents.Inject(view, s.codexSubagents.Activity(threadID))
}

func (s *Server) View(threadID string) any {
	if s.hiddenSession(threadID) {
		return jsoncompat.NewObject()
	}
	if slot := s.lookupProjection(threadID); slot != nil {
		slot.mu.Lock()
		if slot.live.view != nil {
			view, _, ok := s.refreshProjectionLocked(threadID, slot, true)
			if ok {
				result := jsoncompat.Clone(view)
				slot.mu.Unlock()
				return result
			}
		}
		slot.mu.Unlock()
	}
	if resolution := s.resolveACPHistory(threadID); resolution.manager != nil && resolution.session != nil {
		return s.acpViewState(resolution.kind, resolution.manager, resolution.session)
	}
	var retained *jsoncompat.Object
	if s.Codex != nil {
		retained, _ = s.liveViewForBridge(threadID)
		if retained != nil && retained.MustGet("connected") == true {
			return retained
		}
	}
	if s.Store != nil {
		if history, err := s.Store.HistoryFor(threadID, nil); err == nil {
			return s.savedCodexView(threadID, history)
		}
	}
	if retained != nil {
		return retained
	}
	return jsoncompat.NewObject()
}

func (s *Server) savedCodexView(threadID string, history *jsoncompat.Object) *jsoncompat.Object {
	view := s.codexHistoryView(threadID, history)
	view.Set("host", "local")
	view.Set("hostLabel", "此电脑")
	view.Set("agent", "codex")
	view.Set("capabilities", s.codexCapabilitiesFor(threadID))
	s.annotateCodexExecution(threadID, view, nil)
	s.codexSubagentView(threadID, view)
	s.annotateSourceMaintenance(threadID, view)
	return view
}

func (s *Server) codexHistoryView(id string, history *jsoncompat.Object) *jsoncompat.Object {
	view := buildHistoryView(history, s.CodexMediaDir)
	turns, _ := history.MustGet("turns").(*jsoncompat.Array)
	// Immediately after a writer handoff the rollout can still be empty.
	// Keep the last known turns until the disk has its own history to show.
	if s.Codex != nil && (turns == nil || len(turns.Items) == 0) {
		if state, ok := s.Codex.View(id); ok && len(model.OrderedTurns(state).Items) != 0 {
			view = normalizeCodexView(state, false, s.CodexMediaDir)
			annotateViewChanges(view, model.OrderedTurns(state))
		}
	}
	if s.Codex != nil && s.Codex.IsCLI(id) {
		if state, ok := s.Codex.View(id); ok {
			view.Set("writerReleased", state.MustGet("writerReleased"))
		}
	}
	if s.Codex != nil {
		view.Set("connectionError", s.Codex.ConnectionError(id))
	}
	return view
}

func (s *Server) TimelineRead(threadID, mode string) any {
	if resolution := s.resolveACPHistory(threadID); resolution.manager != nil && resolution.session != nil {
		view := s.acpViewState(resolution.kind, resolution.manager, resolution.session)
		projection := timeline.New(nil)
		projection.Update(view)
		projection.SetMeta("host", "local")
		projection.SetMeta("agent", resolution.kind)
		projection.SetMeta("hostLabel", "此电脑")
		projection.SetMeta("capabilities", &jsoncompat.Array{})
		if s.Queue != nil {
			projection.SetMeta("submissions", s.queueMetaExcludingActivations(threadID))
		}
		if runs := s.shellRunsMeta(threadID); len(runs.Items) > 0 {
			projection.SetMeta("shellRuns", runs)
		}
		switch mode {
		case "detail":
			if result, err := projection.Detail("", 0, nil); err == nil {
				return result
			}
		case "changes":
			return projection.Changes("-1", "", "")
		default:
			return projection.Page(20, "")
		}
		return projection.Page(20, "")
	}
	view, _ := s.View(threadID).(*jsoncompat.Object)
	if view == nil {
		view = jsoncompat.NewObject()
	}
	projection := timeline.New(nil)
	projection.Update(view)
	if s.Queue != nil {
		projection.SetMeta("submissions", s.queueMetaExcludingActivations(threadID))
	}
	if runs := s.shellRunsMeta(threadID); len(runs.Items) > 0 {
		projection.SetMeta("shellRuns", runs)
	}
	switch mode {
	case "detail":
		result, err := projection.Detail("", 0, nil)
		if err == nil {
			return result
		}
	case "changes":
		return projection.Changes("-1", "", "")
	default:
		return projection.Page(20, "")
	}
	return projection.Page(20, "")
}

func (s *Server) Closed() <-chan struct{} {
	return s.streamsClosed
}

// CloseStreams lets HTTP shutdown release long-lived handlers before waiting
// for them to finish. A zero-value test server has no shutdown channel.
func (s *Server) CloseStreams() {
	s.streamsCloseOnce.Do(func() {
		if s.streamsClosed != nil {
			close(s.streamsClosed)
		}
	})
}

func (s *Server) liveViewForBridge(threadID string) (*jsoncompat.Object, bool) {
	state, sequence, connected, connectionError := s.Codex.Snapshot(threadID)
	if state == nil {
		return nil, false
	}
	view := normalizeCodexView(state, connected, s.CodexMediaDir)
	annotateViewChanges(view, model.OrderedTurns(state))
	s.applyGoalOverlay(threadID, view)
	s.codexSubagentView(threadID, view)
	view.Set("sequence", jsoncompat.Num(sequence))
	view.Set("activeTurnId", activeViewTurn(view))
	view.Set("connectionError", connectionError)
	view.Set("connecting", false)
	view.Set("activating", false)
	view.Set("loadingHistory", false)
	view.Set("host", "local")
	view.Set("hostLabel", "此电脑")
	view.Set("agent", "codex")
	view.Set("capabilities", s.codexCapabilitiesFor(threadID))
	s.annotateCodexExecution(threadID, view, nil)
	s.annotateSourceMaintenance(threadID, view)
	return view, true
}
