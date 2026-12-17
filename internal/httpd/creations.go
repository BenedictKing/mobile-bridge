package httpd

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acp"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
)

// creationEntry is one idempotent create request (Python service.Bridge's
// creations ledger, persisted across restarts). Sent marks a migration whose
// transcript injection already dispatched, so a retried migrate request
// never re-sends it.
type creationEntry struct {
	Agent          string  `json:"agent,omitempty"`
	Project        string  `json:"project"`
	ProjectCwd     string  `json:"projectCwd,omitempty"`
	ProjectCreated bool    `json:"projectCreated,omitempty"`
	Title          string  `json:"title"`
	Host           string  `json:"host"`
	At             float64 `json:"at"`
	ID             string  `json:"id,omitempty"`
	Sent           bool    `json:"sent,omitempty"`
	State          string  `json:"state,omitempty"`
	Warning        string  `json:"warning,omitempty"`
	Attempts       int     `json:"attempts,omitempty"`
	Message        string  `json:"message,omitempty"`
	// Model/Effort are the target settings chosen in the migrate dialog or
	// resolved from Codex defaults; they are applied on every send path.
	Model           string `json:"model,omitempty"`
	Effort          string `json:"effort,omitempty"`
	Execution       string `json:"execution,omitempty"`
	TeamID          string `json:"teamId,omitempty"`
	SourceID        string `json:"sourceId,omitempty"`
	SourceNotice    string `json:"sourceNotice,omitempty"`
	SourceOperation string `json:"sourceOperation,omitempty"`
	// Profile / Defaults 只在按团队能力档创建的会话上有值（team_profiles.go）：
	// 前者是创建时的能力档快照，会话被空闲回收或网关重启后重新打开时据此补回
	// 模型与强度；后者是该会话建立时 Agent 自报的模型与强度（即「默认」），
	// 能力档改回默认时显式下发，因为空串在 UpdateSettings 里表示「不改」。
	Profile  *creationProfile  `json:"profile,omitempty"`
	Defaults *creationProfile  `json:"defaults,omitempty"`
	Worktree *creationWorktree `json:"worktree,omitempty"`

	dispatchInFlight bool
	dispatchAccepted bool
}

// sessionCwd is the effective runtime directory; ProjectCwd is the originally
// selected project and must not change when a worktree is provisioned.
func (e *creationEntry) sessionCwd() string {
	if e.Worktree != nil && e.Worktree.Cwd != "" {
		return e.Worktree.Cwd
	}
	return e.ProjectCwd
}

// creationProfile 是一份模型设置：Agent kind、模型 id 与推理强度。Defaults
// 里的 Effort 是 Agent 侧原值（configOptions 的 currentValue），应用前须经
// Manager.EffortMap 反查成网关词表。
type creationProfile struct {
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// creations deduplicates create retries by the phone's request id: the same
// id with the same content returns the created thread; a crash between
// begin and complete leaves an id-less entry that refuses to double-create.
type creations struct {
	mu      sync.Mutex
	path    string
	entries map[string]*creationEntry
}

// LoadCreations refuses unreadable history so a prior create cannot disappear.
func LoadCreations(path string) (*creations, error) {
	ledger := &creations{path: path, entries: map[string]*creationEntry{}}
	if path == "" {
		return ledger, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, fmt.Errorf("创建账本读取失败: %w", err)
	}
	var decoded map[string]*creationEntry
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("创建账本解析失败: %w", err)
	}
	if decoded == nil {
		return nil, errors.New("创建账本顶层必须是对象")
	}
	for key, entry := range decoded {
		if entry == nil {
			return nil, fmt.Errorf("创建账本条目 %s 无效", key)
		}
	}
	ledger.entries = decoded
	return ledger, nil
}

func (c *creations) lookup(requestID string) *creationEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil {
		return nil
	}
	copy := *entry
	return &copy
}

// teamWorkSessionIDs 返回团队工作线会话（project 以 team-execution: 开头）的
// 会话 id 集合：它们由网关按任务创建，只从团队的任务卡进入，不进主聊天列表。
func (c *creations) teamWorkSessionIDs() map[string]bool {
	ids := map[string]bool{}
	if c == nil {
		return ids
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		if entry.ID != "" && strings.HasPrefix(entry.Project, "team-execution:") {
			ids[entry.ID] = true
		}
	}
	return ids
}

// teamWorkAliases 把团队工作线会话的别名一并计入集合：懒物化 Agent（zcode、
// workbuddy）的创建记录登记占位 id，物化后列表行改用后端 sess_ id，两个方向
// 都要命中。别名解析每个候选 id 读一次映射文件，逐行调用 Manager.Aliases 会让
// 一次列表刷新做「行数 × 已创建会话数」次解析且全部在 manager 锁内；这里每次
// 刷新每种 Agent 只解析「工作线会话 + 已创建会话 + 在线会话」一遍。
func teamWorkAliases(teamWork map[string]bool, manager *acpruntime.Manager) map[string]bool {
	if len(teamWork) == 0 || manager == nil {
		return teamWork
	}
	expanded := make(map[string]bool, len(teamWork)*2)
	for id := range teamWork {
		expanded[id] = true
		if canonical := manager.CanonicalID(id); canonical != "" {
			expanded[canonical] = true
		}
	}
	adopt := func(id string) {
		if expanded[id] {
			return
		}
		if canonical := manager.CanonicalID(id); canonical != "" && teamWork[canonical] {
			expanded[id] = true
		}
	}
	for _, row := range manager.Created.Rows(manager.Kind) {
		id, _ := row.MustGet("sessionId").(string)
		if id != "" {
			adopt(id)
		}
	}
	for _, session := range manager.Active() {
		adopt(session.ID)
	}
	return expanded
}

// begin atomically claims a request id or returns its existing entry.
func (c *creations) begin(requestID string, entry *creationEntry) (*creationEntry, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing := c.entries[requestID]; existing != nil {
		copy := *existing
		return &copy, false, nil
	}
	copy := *entry
	c.entries[requestID] = &copy
	if err := c.saveLocked(); err != nil {
		delete(c.entries, requestID)
		return nil, false, err
	}
	return &copy, true, nil
}

func (c *creations) complete(requestID, id string) error {
	return c.update(requestID, func(entry *creationEntry) { entry.ID = id })
}

// completeProfile 记录一个按团队能力档创建的会话：会话 id、能力档快照与
// Agent 新会话的默认设置，一次写入。
func (c *creations) completeProfile(requestID, id string, profile, defaults *creationProfile) error {
	return c.update(requestID, func(entry *creationEntry) {
		entry.ID = id
		entry.Profile = profile
		entry.Defaults = defaults
	})
}

// forget 撤销一条创建记录。只在会话已被网关确认丢弃后调用（能力档设置下发
// 失败时回收刚建的会话）：下次同一请求重新创建，而不是复用被丢弃的会话。
func (c *creations) forget(requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil {
		return nil
	}
	delete(c.entries, requestID)
	if err := c.saveLocked(); err != nil {
		c.entries[requestID] = entry
		return err
	}
	return nil
}

// profileFor 返回会话对应的能力档快照与默认设置（按创建记录登记的会话 id
// 匹配）。普通聊天没有创建记录或记录不带能力档时返回 nil。
func (c *creations) profileFor(sessionID string) (profile, defaults *creationProfile) {
	entry, ok := c.entryForSession(sessionID)
	if !ok {
		return nil, nil
	}
	return entry.Profile, entry.Defaults
}

// profileEntries 返回所有带能力档快照的创建记录副本（按会话别名再查一遍时用）。
func (c *creations) profileEntries() []creationEntry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries := make([]creationEntry, 0, len(c.entries))
	for _, entry := range c.entries {
		if entry.Profile != nil {
			entries = append(entries, *entry)
		}
	}
	return entries
}

// entryForSession 返回登记了该会话、且带能力档快照的创建记录副本。
func (c *creations) entryForSession(sessionID string) (creationEntry, bool) {
	if c == nil || sessionID == "" {
		return creationEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		if entry.ID == sessionID && entry.Profile != nil {
			return *entry, true
		}
	}
	return creationEntry{}, false
}

// release removes an id-less claim after the target definitively failed to
// create. Callers must retain unknown-result claims to prevent double creation.
func (c *creations) release(requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil || entry.ID != "" {
		return nil
	}
	delete(c.entries, requestID)
	if err := c.saveLocked(); err != nil {
		c.entries[requestID] = entry
		return err
	}
	return nil
}

// definiteCreateFailure reports whether a failed ACP session creation surely
// left no session behind, so its idempotency claim may be released: the agent
// answered with an error (or auth demand), or the failure is not an ACP
// transport error at all (e.g. the wrapper install failed before launch).
// Timeouts and mid-request process exits keep the claim — the outcome is unknown.
func definiteCreateFailure(err error) bool {
	var notSent *acpruntime.CreateNotSentError
	if errors.As(err, &notSent) {
		return true
	}
	var acpErr *acp.Error
	return !errors.As(err, &acpErr) || acpErr.Kind == acp.KindError || acpErr.Kind == acp.KindAuthRequired
}

// failSessionCreate releases the claim only when no conversation can have
// been created. With an unknown result the runtime may still use the worktree.
func (h *handler) failSessionCreate(requestID string, entry *creationEntry, started time.Time, status int, err error, definite bool) {
	outcome := "failed-uncertain"
	if definite {
		if entry.Worktree != nil && entry.Worktree.Cwd != "" {
			path := entry.Worktree.Cwd
			if cleanupErr := discardSessionWorktree(path); cleanupErr != nil {
				err = fmt.Errorf("%w；未能清理工作区 %s：%v", err, path, cleanupErr)
			}
		}
		if h.server.Creations != nil {
			if releaseErr := h.server.Creations.release(requestID); releaseErr != nil {
				logCreation(requestID, entry.Agent, entry.sessionCwd(), "failed-release-error", "", started, errors.Join(err, releaseErr))
				h.fail(http.StatusServiceUnavailable, errorBody(releaseErr.Error()))
				return
			}
			outcome = "failed-released"
		}
	}
	logCreation(requestID, entry.Agent, entry.sessionCwd(), outcome, "", started, err)
	h.fail(status, errorBody(err.Error()))
}

// logCreation records one create-chat outcome so a reported failure can be
// traced to the exact request (retries share the phone's request id).
func logCreation(requestID, agent, cwd, outcome, id string, started time.Time, err error) {
	if agent == "" {
		agent = "codex"
	}
	line := fmt.Sprintf("create chat request=%s agent=%s cwd=%q outcome=%s", requestID, agent, cwd, outcome)
	if id != "" {
		line += " id=" + id
	}
	line += " took=" + time.Since(started).Round(time.Millisecond).String()
	if err != nil {
		line += fmt.Sprintf(" err=%q", err.Error())
	}
	log.Print(line)
}

// markSent records that a migration's transcript injection dispatched, so a
// retry of the same request reports "sent" without prompting again.
func (c *creations) markSent(requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil {
		return fmt.Errorf("创建账本中不存在请求 %s", requestID)
	}
	// Keep the runtime acknowledgement if persisting the result fails.
	entry.dispatchAccepted = true
	return c.markSentLocked(entry)
}

func (c *creations) markSentLocked(entry *creationEntry) error {
	previous := *entry
	entry.Sent, entry.State, entry.Warning = true, "sent", ""
	if err := c.saveLocked(); err != nil {
		*entry = previous
		return err
	}
	return nil
}

func (c *creations) reconcileMigrationDispatch(requestID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil || !entry.dispatchAccepted {
		return false, nil
	}
	if entry.Sent {
		return true, nil
	}
	err := c.markSentLocked(entry)
	return err == nil, err
}

func (c *creations) setSourceNotice(requestID, sourceID, notice, operation string) error {
	return c.update(requestID, func(entry *creationEntry) {
		entry.SourceID = sourceID
		entry.SourceNotice = notice
		entry.SourceOperation = operation
	})
}

// beginDispatch durably claims the external send; a retry cannot send twice.
func (c *creations) beginDispatch(requestID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil || entry.Sent || entry.State == "dispatching" || entry.State == "tracking_closed" {
		return false, nil
	}
	prior := entry.State
	entry.State = "dispatching"
	if err := c.saveLocked(); err != nil {
		entry.State = prior
		return false, err
	}
	entry.dispatchInFlight = true
	return true, nil
}

func (c *creations) finishDispatch(requestID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[requestID].dispatchInFlight = false
}

// markPrepared records that the target session exists but the transcript has
// not been sent: the phone is choosing model/effort from its real catalog.
func (c *creations) markPrepared(requestID string) error {
	return c.update(requestID, func(entry *creationEntry) {
		if !entry.Sent && entry.State != "dispatching" && entry.State != "tracking_closed" {
			entry.State = "prepared"
		}
	})
}

// setSettings remembers the chosen model/effort so a deferred send (Codex
// waiting for the desktop App) still applies them.
func (c *creations) setSettings(requestID, model, effort string) error {
	return c.update(requestID, func(entry *creationEntry) {
		entry.Model, entry.Effort = model, effort
	})
}

// forgetPrepared removes a prepared, never-sent entry and reports the target
// session id it had created. Anything else is left untouched.
func (c *creations) forgetPrepared(requestID, agent string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil || entry.Sent || entry.State != "prepared" || entry.Agent != agent {
		return "", false, nil
	}
	delete(c.entries, requestID)
	if err := c.saveLocked(); err != nil {
		c.entries[requestID] = entry
		return "", false, err
	}
	return entry.ID, true, nil
}

func (c *creations) markWaiting(requestID, warning string) error {
	return c.update(requestID, func(entry *creationEntry) {
		if entry.Sent || entry.State == "dispatching" || entry.State == "tracking_closed" {
			return
		}
		entry.State = "waiting_for_target"
		entry.Warning = warning
		entry.Attempts++
	})
}

func (c *creations) closeUncertainMigration(requestID, targetID string, verified bool) (string, error) {
	if !verified {
		return "", errors.New("请先在目标会话核实迁移结果")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil || entry.ID != targetID || entry.Message == "" {
		return "", errors.New("找不到这条迁移请求")
	}
	if entry.Sent || entry.State == "tracking_closed" {
		return entry.State, nil
	}
	if entry.dispatchInFlight {
		return "", errors.New("迁移仍在提交，请等结果返回后再核实")
	}
	if entry.dispatchAccepted {
		if err := c.markSentLocked(entry); err != nil {
			return "", err
		}
		return entry.State, nil
	}
	if entry.State != "dispatching" {
		return "", errors.New("只有结果待核实的迁移可以结束追踪")
	}
	previous := *entry
	entry.State = "tracking_closed"
	entry.Warning = "用户已核实目标会话并结束追踪；未确认送达"
	if err := c.saveLocked(); err != nil {
		*entry = previous
		return "", err
	}
	return entry.State, nil
}

func (c *creations) markOpened(requestID string) error {
	return c.update(requestID, func(entry *creationEntry) {
		if entry.Sent || entry.State == "dispatching" || entry.State == "tracking_closed" {
			return
		}
		entry.State = "opened"
		entry.Warning = "请等待桌面 App 接管此聊天"
	})
}

func (c *creations) setMessage(requestID, message string) error {
	return c.update(requestID, func(entry *creationEntry) { entry.Message = message })
}

func (c *creations) update(requestID string, change func(*creationEntry)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[requestID]
	if entry == nil {
		return fmt.Errorf("创建账本中不存在请求 %s", requestID)
	}
	prior := *entry
	change(entry)
	if err := c.saveLocked(); err != nil {
		*entry = prior
		return err
	}
	return nil
}

func (c *creations) pendingForTarget(targetID string) (string, *creationEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for requestID, entry := range c.entries {
		if entry.ID == targetID && !entry.Sent && entry.State != "dispatching" && entry.State != "tracking_closed" && entry.Message != "" {
			copy := *entry
			return requestID, &copy
		}
	}
	return "", nil
}

// migrationForTarget includes dispatching entries: an uncertain send must remain
// visible after reload even though it is deliberately excluded from retries.
func (c *creations) migrationForTarget(targetID string) *creationEntry {
	_, entry := c.migrationTarget(targetID, false)
	return entry
}

func (c *creations) migrationTarget(targetID string, includeClosed bool) (string, *creationEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for requestID, entry := range c.entries {
		if entry.ID == targetID && !entry.Sent && entry.Message != "" &&
			(includeClosed || entry.State != "tracking_closed") {
			copy := *entry
			return requestID, &copy
		}
	}
	return "", nil
}

type sourceCreationNotice struct {
	requestID string
	text      string
	operation string
	at        float64
}

func (c *creations) sourceNotices(sourceID string) []sourceCreationNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	notices := []sourceCreationNotice{}
	for requestID, entry := range c.entries {
		if entry.Sent && entry.SourceID == sourceID && entry.SourceNotice != "" {
			notices = append(notices, sourceCreationNotice{
				requestID: requestID, text: entry.SourceNotice,
				operation: entry.SourceOperation, at: entry.At,
			})
		}
	}
	sort.Slice(notices, func(i, j int) bool {
		if notices[i].at == notices[j].at {
			return notices[i].requestID < notices[j].requestID
		}
		return notices[i].at < notices[j].at
	})
	return notices
}

func (c *creations) teamCodexTarget(id string) *creationEntry {
	if c == nil || id == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		if entry.ID == id && entry.Agent == "codex" && entry.TeamID != "" {
			copy := *entry
			return &copy
		}
	}
	return nil
}

func (c *creations) cliTargets() []*creationEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := []*creationEntry{}
	seen := map[string]bool{}
	for _, entry := range c.entries {
		if entry.ID != "" && !seen[entry.ID] {
			selected := c.executionEntryLocked(entry.ID)
			if selected == nil || selected.Execution != "cli" {
				continue
			}
			seen[entry.ID] = true
			copy := *selected
			result = append(result, &copy)
		}
	}
	return result
}

// An explicit handoff supersedes legacy creation and CLI fallback records.
func (c *creations) executionEntryLocked(id string) *creationEntry {
	if entry := c.entries["codex-execution:"+id]; entry != nil {
		return entry
	}
	var desktop *creationEntry
	for _, entry := range c.entries {
		if entry.ID != id {
			continue
		}
		switch entry.Execution {
		case "cli":
			return entry
		case "desktop":
			desktop = entry
		}
	}
	return desktop
}

func (c *creations) executionForTarget(id string) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.executionEntryLocked(id); entry != nil {
		return entry.Execution
	}
	return ""
}

// Timeline polling only needs to know about an explicit transfer to the TUI.
// Do not scan the creation ledger on every SSE tick.
func (c *creations) terminalTarget(id string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries["codex-execution:"+id]
	return entry != nil && entry.Execution == "terminal"
}

func (c *creations) setTargetExecution(id, cwd, execution string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := "codex-execution:" + id
	prior := c.entries[key]
	c.entries[key] = &creationEntry{Agent: "codex", ID: id, ProjectCwd: cwd,
		Host: "local", Execution: execution, At: c.now()}
	if err := c.saveLocked(); err != nil {
		if prior == nil {
			delete(c.entries, key)
		} else {
			c.entries[key] = prior
		}
		return err
	}
	return nil
}

func (c *creations) saveLocked() error {
	if c.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return fmt.Errorf("创建账本编码失败: %w", err)
	}
	if op, err := writeLedgerFile(c.path, append(raw, '\n')); err != nil {
		return fmt.Errorf("创建账本%s失败: %w", op, err)
	}
	return nil
}

func (c *creations) now() float64 { return float64(time.Now().Unix()) }
