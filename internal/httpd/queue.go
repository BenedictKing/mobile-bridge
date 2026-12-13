package httpd

// The submissions ledger and queue state machine (Python service.Bridge's
// submissions + maintain loop): messages sent with mode "queue" persist here
// and steer a compatible running turn or dispatch once it settles. Outcome branches
// mirror internal/service/submissions_fixture_test.go (the conformance port): a dispatch
// that provably never reached the agent requeues (bounded attempts), a
// definitive rejection fails with the error text, and anything uncertain
// stays "unknown" so the phone asks the user to check the chat instead of
// replaying blindly.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acp"
	"github.com/BenedictKing/mobile-bridge/internal/acpadapter"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/ipc"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/model"
	"github.com/BenedictKing/mobile-bridge/internal/submission"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/google/uuid"
)

// Submission statuses (Python submissions ledger vocabulary). accepted means
// dispatched to the agent; queued/unknown/failed are visible in the phone's
// queue cards; cancelled/ignored are terminal and hidden.
const (
	SubQueued    = submission.Queued
	SubUnknown   = submission.Unknown
	SubAccepted  = submission.Accepted
	SubFailed    = submission.Failed
	SubCancelled = submission.Cancelled
	SubIgnored   = submission.Ignored
)

// maxQueueAttempts bounds automatic requeues of uncertain outcomes
// (Python _requeue_submission's ladder of 10).
const maxQueueAttempts = 10

type submissionEntry struct {
	ID              string   `json:"id"`
	ThreadID        string   `json:"threadId"`
	Host            string   `json:"host"`
	Text            string   `json:"text"`
	Mode            string   `json:"mode,omitempty"`
	Skills          []string `json:"skills,omitempty"`
	WorkMode        string   `json:"workMode,omitempty"`
	Attachments     []string `json:"attachments,omitempty"`
	AttachmentNames []string `json:"attachmentNames,omitempty"`
	Status          string   `json:"status"`
	Error           string   `json:"error,omitempty"`
	LastQueueError  string   `json:"lastQueueError,omitempty"`
	CreatedAt       float64  `json:"createdAt"`
	QueueOrder      int      `json:"queueOrder,omitempty"`
	QueueAttempts   int      `json:"queueAttempts,omitempty"`
	InternalTask    bool     `json:"internalTask,omitempty"`
	// ShellCommand marks the result message of a ! command run (shell_run.go):
	// the queue card shows the command instead of the raw message.
	ShellCommand   string `json:"shellCommand,omitempty"`
	DesktopQueueID string `json:"desktopQueueId,omitempty"`
	TurnID         string `json:"turnId,omitempty"`
	ACPTurnReceipt string `json:"acpTurnReceipt,omitempty"`
	// NoAutoSteer marks a queued message whose automatic steer the agent
	// refused; it waits for the running turn to settle instead.
	NoAutoSteer bool `json:"noAutoSteer,omitempty"`
}

type submissionReceipt struct {
	desktopQueueID string
	turnID         string
	acpTurnReceipt string
}

// submissions is the durable ledger: key "threadID:submissionID" -> entry,
// insertion-ordered like Python's dict.
type submissions struct {
	mu      sync.Mutex
	path    string
	order   []string
	entries map[string]*submissionEntry
}

type queueStoreError struct {
	op  string
	err error
}

func (e *queueStoreError) Error() string {
	return "提交账本" + e.op + "失败: " + e.err.Error()
}

func (e *queueStoreError) Unwrap() error { return e.err }

func isQueueStoreError(err error) bool {
	var storeErr *queueStoreError
	return errors.As(err, &storeErr)
}

// LoadSubmissions reads <dataDir>/submissions.json. Only a missing file starts
// an empty ledger; damaged or unreadable state must stop startup, never look
// like proof that previously dispatched messages were absent.
func LoadSubmissions(path string) (*submissions, error) {
	ledger := &submissions{path: path, entries: map[string]*submissionEntry{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, &queueStoreError{op: "读取", err: err}
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return nil, &queueStoreError{op: "解析", err: err}
	}
	ordered, ok := value.(*jsoncompat.Object)
	if !ok {
		return nil, &queueStoreError{op: "解析", err: errors.New("顶层必须是对象")}
	}
	var decoded map[string]*submissionEntry
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, &queueStoreError{op: "解析", err: err}
	}
	for _, key := range ordered.Keys() {
		entry := decoded[key]
		if entry == nil || entry.ID == "" || entry.ThreadID == "" || submissionKey(entry.ThreadID, entry.ID) != key {
			return nil, &queueStoreError{op: "解析", err: errors.New("条目 " + key + " 无效")}
		}
		ledger.entries[key] = entry
		ledger.order = append(ledger.order, key)
	}
	// The former map encoder sorted keys lexically. Its insertion order can
	// only be recovered from createdAt; equal timestamps keep file order.
	// Explicit queueOrder marks a user-reordered ledger whose file order wins.
	explicitOrder := len(ledger.order) > 0
	for _, key := range ledger.order {
		if ledger.entries[key].QueueOrder <= 0 {
			explicitOrder = false
			break
		}
	}
	if len(ledger.order) > 1 && sort.StringsAreSorted(ledger.order) && !explicitOrder {
		completeTimes := true
		for _, key := range ledger.order {
			if ledger.entries[key].CreatedAt <= 0 {
				completeTimes = false
				break
			}
		}
		if completeTimes {
			sort.SliceStable(ledger.order, func(i, j int) bool {
				return ledger.entries[ledger.order[i]].CreatedAt < ledger.entries[ledger.order[j]].CreatedAt
			})
		}
	}
	return ledger, nil
}

func submissionKey(threadID, submissionID string) string {
	return threadID + ":" + submissionID
}

func (q *submissions) get(threadID, submissionID string) *submissionEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	entry := q.entries[submissionKey(threadID, submissionID)]
	if entry == nil {
		return nil
	}
	copy := *entry
	return &copy
}

func (q *submissions) saveLocked() error {
	if q.path == "" {
		return nil
	}
	raw := []byte("{}")
	if len(q.order) > 0 {
		raw = []byte("{\n")
		for index, key := range q.order {
			entry := q.entries[key]
			if entry == nil {
				continue
			}
			encodedKey, _ := json.Marshal(key)
			encodedEntry, err := json.MarshalIndent(entry, "  ", "  ")
			if err != nil {
				return &queueStoreError{op: "编码", err: err}
			}
			if index > 0 {
				raw = append(raw, ',', '\n')
			}
			raw = append(raw, "  "...)
			raw = append(raw, encodedKey...)
			raw = append(raw, ": "...)
			raw = append(raw, encodedEntry...)
		}
		raw = append(raw, '\n', '}')
	}
	raw = append(raw, '\n')
	if op, err := writeLedgerFile(q.path, raw); err != nil {
		return &queueStoreError{op: op, err: err}
	}
	return nil
}

func (q *submissions) mutate(threadID, submissionID string, fn func(entry *submissionEntry)) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	entry := q.entries[submissionKey(threadID, submissionID)]
	if entry == nil {
		return false, nil
	}
	original := *entry
	fn(entry)
	if err := q.saveLocked(); err != nil {
		*entry = original
		return false, err
	}
	return true, nil
}

func (q *submissions) setStatus(threadID, submissionID, status string) error {
	_, err := q.mutate(threadID, submissionID, func(entry *submissionEntry) { entry.Status = status })
	return err
}

func (q *submissions) accept(threadID, id string, receipt submissionReceipt) error {
	_, err := q.mutate(threadID, id, func(entry *submissionEntry) {
		entry.Status = SubAccepted
		entry.DesktopQueueID = receipt.desktopQueueID
		entry.TurnID = receipt.turnID
		entry.ACPTurnReceipt = receipt.acpTurnReceipt
	})
	return err
}

// requeueEntry mirrors _requeue_submission: only uncertain (unknown) entries
// climb the attempt ladder; the tenth attempt fails the entry.
func (q *submissions) requeueEntry(threadID, submissionID, message string) error {
	_, err := q.mutate(threadID, submissionID, func(entry *submissionEntry) {
		if entry.Status != SubUnknown {
			return
		}
		entry.QueueAttempts++
		entry.LastQueueError = truncateSubText(message, 500)
		if entry.QueueAttempts >= maxQueueAttempts {
			entry.Status = SubFailed
		} else {
			entry.Status = SubQueued
		}
	})
	return err
}

// releaseSteer returns a claimed entry whose steer provably did not reach the
// running turn to the queue without climbing the attempt ladder. refused also
// stops later automatic steers, so a turn that rejects steering is not retried
// every pass.
func (q *submissions) releaseSteer(threadID, submissionID string, refused bool) error {
	_, err := q.mutate(threadID, submissionID, func(entry *submissionEntry) {
		if entry.Status != SubUnknown {
			return
		}
		entry.Status = SubQueued
		if refused {
			entry.NoAutoSteer = true
		}
	})
	return err
}

func (q *submissions) failEntry(threadID, submissionID, message string) error {
	_, err := q.mutate(threadID, submissionID, func(entry *submissionEntry) {
		if entry.Status != SubUnknown {
			return
		}
		entry.Status = SubFailed
		entry.Error = truncateSubText(message, 500)
	})
	return err
}

// meta mirrors _submission_meta: queued/unknown/failed rows in ledger order,
// shaped for the phone's renderQueue (status/text/error/attachments/editable).
// markCancelled retires a still-queued entry (goal activation turns whose
// goal command was confirmed cancelled).
func (q *submissions) markCancelled(threadID, submissionID string) error {
	_, err := q.mutate(threadID, submissionID, func(entry *submissionEntry) {
		if entry.Status == SubQueued {
			entry.Status = SubCancelled
		}
	})
	return err
}

func (q *submissions) meta(threadID string) *jsoncompat.Array {
	rows := &jsoncompat.Array{}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, key := range q.order {
		entry := q.entries[key]
		if entry == nil || entry.ThreadID != threadID {
			continue
		}
		switch entry.Status {
		case SubQueued, SubUnknown, SubFailed:
		default:
			continue
		}
		row := jsoncompat.NewObject()
		row.Set("id", entry.ID)
		row.Set("text", entry.Text)
		row.Set("status", entry.Status)
		if entry.WorkMode != "" {
			row.Set("workMode", entry.WorkMode)
		}
		row.Set("editable", true)
		if entry.Status == SubQueued && entry.waitForCompletion() {
			row.Set("waitForCompletion", true)
		}
		if entry.InternalTask {
			row.Set("internalTask", true)
		}
		if entry.ShellCommand != "" {
			row.Set("text", "! "+truncateSubText(entry.ShellCommand, 200))
			row.Set("shellCommand", true)
			row.Set("editable", false)
		}
		if len(entry.AttachmentNames) > 0 {
			names := &jsoncompat.Array{}
			for _, name := range entry.AttachmentNames {
				names.Items = append(names.Items, name)
			}
			row.Set("attachments", names)
		}
		if len(entry.Attachments) > 0 {
			ids := &jsoncompat.Array{}
			for _, id := range entry.Attachments {
				ids.Items = append(ids.Items, id)
			}
			row.Set("attachmentIds", ids)
		}
		switch {
		case entry.Error != "":
			row.Set("error", entry.Error)
		case entry.LastQueueError != "":
			row.Set("error", entry.LastQueueError)
		}
		rows.Items = append(rows.Items, row)
	}
	return rows
}

// queuedThreads lists thread ids holding queued entries, first queued entry
// first per thread (the maintain loop's dispatch order).
func (q *submissions) queuedThreads() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	seen := map[string]bool{}
	threads := []string{}
	for _, key := range q.order {
		entry := q.entries[key]
		if entry == nil || entry.Status != SubQueued || seen[entry.ThreadID] {
			continue
		}
		seen[entry.ThreadID] = true
		threads = append(threads, entry.ThreadID)
	}
	return threads
}

func truncateSubText(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

var errSubmissionGone = errors.New("此消息已离开队列，请查看会话")

// queueMutationError distinguishes validation failures (400) from state
// conflicts (409); both surface their Chinese message to the phone.
type queueMutationError struct{ message string }

func (e *queueMutationError) Error() string { return e.message }

func (q *submissions) editableEntry(threadID, submissionID string) (*submissionEntry, error) {
	entry := q.get(threadID, submissionID)
	if entry == nil || (entry.Status != SubQueued && entry.Status != SubFailed) {
		return nil, errSubmissionGone
	}
	return entry, nil
}

// edit mirrors edit_queued: reset the attempt ladder and queue the new text.
func (q *submissions) edit(threadID, submissionID, text string) (*submissionEntry, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(text) > submission.MaxBytes {
		return nil, &queueMutationError{"请输入 1–100000 字的消息"}
	}
	return q.mutateEditable(threadID, submissionID, func(entry *submissionEntry) error {
		entry.Text = text
		entry.Status = SubQueued
		entry.QueueAttempts = 0
		entry.Error = ""
		entry.LastQueueError = ""
		return nil
	})
}

// Check and mutation share the ledger mutex even for callers outside HTTP.
func (q *submissions) mutateEditable(threadID, id string, change func(*submissionEntry) error) (*submissionEntry, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	entry := q.entries[submissionKey(threadID, id)]
	if entry == nil || (entry.Status != SubQueued && entry.Status != SubFailed) {
		return nil, errSubmissionGone
	}
	previous := *entry
	if err := change(entry); err != nil {
		*entry = previous
		return nil, err
	}
	if err := q.saveLocked(); err != nil {
		*entry = previous
		return nil, err
	}
	copy := *entry
	return &copy, nil
}

func (q *submissions) claimDispatch(threadID, id string, manual bool) (*submissionEntry, error) {
	return q.mutateEditable(threadID, id, func(entry *submissionEntry) error {
		if !manual && entry.Status != SubQueued {
			return errSubmissionGone
		}
		entry.Status = SubUnknown
		if manual {
			entry.QueueAttempts = 0
			entry.Error = ""
			entry.LastQueueError = ""
		}
		return nil
	})
}

// reorder moves one queued entry before another queued entry in the same
// thread. An empty beforeID moves it after the thread's remaining entries.
func (q *submissions) reorder(threadID, submissionID, beforeID string) (*submissionEntry, error) {
	if beforeID != "" {
		if _, err := uuid.Parse(beforeID); err != nil {
			return nil, &queueMutationError{"目标消息标识无效"}
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	sourceKey := submissionKey(threadID, submissionID)
	source := q.entries[sourceKey]
	if source == nil || source.Status != SubQueued {
		return nil, errSubmissionGone
	}
	if beforeID == submissionID {
		copy := *source
		return &copy, nil
	}
	targetKey := submissionKey(threadID, beforeID)
	if beforeID != "" {
		target := q.entries[targetKey]
		if target == nil || target.Status != SubQueued {
			return nil, errSubmissionGone
		}
	}
	originalOrder := append([]string(nil), q.order...)
	originalQueueOrders := make([]int, len(originalOrder))
	for i, key := range originalOrder {
		originalQueueOrders[i] = q.entries[key].QueueOrder
	}
	next := make([]string, 0, len(q.order))
	for _, key := range q.order {
		if key != sourceKey {
			next = append(next, key)
		}
	}
	insertAt := -1
	if beforeID != "" {
		for i, key := range next {
			if key == targetKey {
				insertAt = i
				break
			}
		}
	} else {
		for i, key := range next {
			if q.entries[key].ThreadID == threadID {
				insertAt = i + 1
			}
		}
	}
	if insertAt < 0 {
		insertAt = len(next)
	}
	next = append(next, "")
	copy(next[insertAt+1:], next[insertAt:])
	next[insertAt] = sourceKey
	unchanged := len(next) == len(q.order)
	for i := range next {
		if next[i] != q.order[i] {
			unchanged = false
			break
		}
	}
	if unchanged {
		copy := *source
		return &copy, nil
	}
	q.order = next
	for i, key := range q.order {
		q.entries[key].QueueOrder = i + 1
	}
	if err := q.saveLocked(); err != nil {
		q.order = originalOrder
		for i, key := range originalOrder {
			q.entries[key].QueueOrder = originalQueueOrders[i]
		}
		return nil, err
	}
	copy := *source
	return &copy, nil
}

// cancel mirrors cancel_queued.
func (q *submissions) cancel(threadID, submissionID string) error {
	_, err := q.mutateEditable(threadID, submissionID, func(entry *submissionEntry) error { entry.Status = SubCancelled; return nil })
	return err
}

// ignore mirrors ignore_submission: only uncertain outcomes can be hidden.
func (q *submissions) ignore(threadID, submissionID string) error {
	entry := q.get(threadID, submissionID)
	if entry == nil || (entry.Status != SubUnknown && entry.Status != SubIgnored) {
		return &queueMutationError{"只能忽略发送结果未确认的记录"}
	}
	return q.setStatus(threadID, submissionID, SubIgnored)
}

// forgetThread drops every ledger entry of one thread (session delete).
func (q *submissions) forgetThread(threadID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.order[:0]
	for _, key := range q.order {
		if entry := q.entries[key]; entry != nil && entry.ThreadID == threadID {
			delete(q.entries, key)
			continue
		}
		kept = append(kept, key)
	}
	q.order = kept
	q.saveLocked()
}

// An attachment is input in its own right. The byte limit still applies.
func validateSubmissionInput(submissionID, text, mode string, attachments ...string) error {
	if _, parseErr := uuid.Parse(submissionID); parseErr != nil {
		return &queueMutationError{"消息标识无效"}
	}
	if (len(attachments) == 0 && strings.TrimSpace(text) == "") || len(text) > submission.MaxBytes {
		return &queueMutationError{"请输入 1–100000 字的消息"}
	}
	switch mode {
	case "send", "steer", "queue":
		return nil
	}
	return &queueMutationError{"未知发送方式"}
}

// dispatchOutcome classifies one dispatch attempt.
type dispatchOutcome string

const (
	outcomeAccepted dispatchOutcome = "accepted"
	outcomeRequeue  dispatchOutcome = "requeue"
	outcomeFailed   dispatchOutcome = "failed"
	outcomeUnknown  dispatchOutcome = "unknown"
)

// codexThreadActive reports a mid-turn codex follower (same probe the
// activity route uses): the last turn is still inProgress.
func codexThreadActive(state *jsoncompat.Object) bool {
	if state == nil {
		return false
	}
	turns := model.OrderedTurns(state)
	if len(turns.Items) == 0 {
		return false
	}
	turn, _ := turns.Items[len(turns.Items)-1].(*jsoncompat.Object)
	if turn == nil {
		return false
	}
	status, _ := turn.MustGet("status").(string)
	return status == "inProgress"
}

// dispatchSubmission sends one entry to its agent now and records the outcome
// on the ledger. The returned message feeds the HTTP error for failed
// dispatches; uncertain outcomes leave the entry "unknown" and return "".
func (s *Server) dispatchSubmission(threadID string, resolution acpResolution, entry *submissionEntry) (dispatchOutcome, string, submissionReceipt) {
	if resolution.manager != nil {
		outcome, message, receipt := s.dispatchACPSubmission(threadID, resolution, entry)
		return outcome, message, submissionReceipt{acpTurnReceipt: receipt}
	}
	outcome, message, turnID := s.dispatchCodexSubmission(threadID, entry)
	if outcome == outcomeAccepted {
		return outcome, "", submissionReceipt{desktopQueueID: message, turnID: turnID}
	}
	return outcome, message, submissionReceipt{}
}

// acpAttachmentInputs resolves queued upload ids into the file specs shown on
// the user row and the content blocks the agent receives.
func (s *Server) acpAttachmentInputs(threadID string, session *acpruntime.Session, ids []string) ([]acpadapter.FileSpec, []*jsoncompat.Object, error) {
	files := []acpadapter.FileSpec{}
	for _, id := range ids {
		file, err := s.Uploads.Get(threadID, id)
		if err != nil {
			return nil, nil, err
		}
		path, _ := file.MustGet("localPath").(string)
		name, _ := file.MustGet("name").(string)
		image, _ := file.MustGet("image").(string)
		files = append(files, acpadapter.FileSpec{Name: name, Path: path, Image: image != ""})
	}
	var extra []*jsoncompat.Object
	if len(files) > 0 {
		blocks, err := acpadapter.AttachmentBlocks(session.Process.Capabilities, files)
		if err != nil {
			return nil, nil, err
		}
		for _, value := range blocks.Items {
			if block, ok := value.(*jsoncompat.Object); ok {
				extra = append(extra, block)
			}
		}
	}
	return files, extra, nil
}

func promptNotSubmitted(err error) bool {
	var acpErr *acp.Error
	return errors.As(err, &acpErr) && acpErr.Kind == acp.KindUnavailable
}

// sessionLineageInvalid reports the wrapper's deterministic lineage refusal:
// after a gateway restart a lazy placeholder (or a backend session whose
// parent chain is broken) fails session/load the same way every time, so
// retrying cannot help — the entry must fail at once and reach team triage
// instead of climbing the ten-step requeue ladder.
func sessionLineageInvalid(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "lineage")
}

// lineageInvalidMessage keeps the wrapper's own reason visible while telling
// the user what actually helps: rebind or recreate the session.
func lineageInvalidMessage(err error) string {
	return "会话血缘校验失败，无法恢复此会话（" + err.Error() + "）；请重新绑定成员或新建会话后重试"
}

func (s *Server) dispatchACPSubmission(threadID string, resolution acpResolution, entry *submissionEntry) (dispatchOutcome, string, string) {
	manager, session := resolution.manager, resolution.session
	if session == nil || session.ReadOnly() {
		cwd := manager.CwdFor(threadID)
		if cwd == "" {
			cwd = "."
		}
		opened, err := manager.Attach(threadID, cwd, manager.InitializeTimeout)
		if err != nil {
			if sessionLineageInvalid(err) {
				// Deterministic refusal (even after alias resolution): retrying
				// the same id can only fail again.
				return outcomeFailed, lineageInvalidMessage(err), ""
			}
			// The process may be gone entirely: the prompt provably never
			// reached the agent.
			return outcomeRequeue, err.Error(), ""
		}
		session = opened
	}
	if session.ReadOnly() {
		return outcomeFailed, acpruntime.ReadOnlySessionMessage, ""
	}
	text := entry.Text
	if len(entry.Skills) > 0 {
		name, skillErr := manager.ResolveCommandSkill(session, entry.Skills)
		if skillErr != nil {
			return outcomeFailed, skillErr.Error(), ""
		}
		text = "/" + name + " " + text
	}
	files, extra, attachErr := s.acpAttachmentInputs(threadID, session, entry.Attachments)
	if attachErr != nil {
		return outcomeFailed, attachErr.Error(), ""
	}
	if entry.WorkMode == "plan" || entry.WorkMode == "default" {
		if modeErr := session.ApplyWorkMode(entry.WorkMode, manager.ModeMap); modeErr != nil {
			return outcomeFailed, modeErr.Error(), ""
		}
	}
	// Queued messages are phone-initiated turns too: same result-visibility
	// convention as the direct send path. Native compaction stays untouched
	// here as well, including a direct send requeued after a write failure.
	extra = s.conventionExtras(text, extra)
	receipt, promptErr := session.PromptWithReceipt(text, extra, time.Hour, files...)
	if promptErr != nil {
		if promptNotSubmitted(promptErr) || strings.Contains(promptErr.Error(), "当前已有任务正在运行") {
			// The request never reached the writer, or the agent refused it
			// before starting a turn. Both are safe to dispatch again.
			return outcomeRequeue, promptErr.Error(), ""
		}
		return outcomeUnknown, "", ""
	}
	return outcomeAccepted, "", receipt
}

func (s *Server) dispatchCodexSubmission(threadID string, entry *submissionEntry) (dispatchOutcome, string, string) {
	desktopQueue, err := s.codexInputRoute(threadID)
	if err != nil {
		return outcomeRequeue, err.Error(), ""
	}
	var skills []codex.SkillInput
	if len(entry.Skills) > 0 {
		cwd := s.codexCatalogCwd(threadID)
		resolved, skillErr := s.Codex.Catalog().ValidateSkills(cwd, entry.Skills, false)
		if skillErr != nil {
			return outcomeFailed, skillErr.Error(), ""
		}
		for _, item := range resolved {
			skills = append(skills, codex.SkillInput{Name: item["name"], Path: item["path"]})
		}
	}
	attachments, err := s.codexAttachments(threadID, entry.Attachments)
	if err != nil {
		return outcomeFailed, err.Error(), ""
	}
	receipt, callErr := s.sendCodexInput(desktopQueue, threadID, entry.ID, entry.Text, "send", entry.WorkMode, skills, attachments)
	if callErr != nil {
		if command.IsRejected(callErr) {
			return outcomeFailed, callErr.Error(), ""
		}
		// The RPC reached the desktop; whether the turn started is unknown.
		return outcomeUnknown, "", ""
	}
	turnID := ""
	if entry.InternalTask && s.Creations.teamCodexTarget(threadID) != nil {
		if turn, ok := receipt.MustGet("turn").(*jsoncompat.Object); ok && turn != nil {
			turnID = stringField(turn, "id")
		}
		if turnID == "" {
			return outcomeUnknown, "", ""
		}
	}
	return outcomeAccepted, stringField(receipt, "desktopQueueId"), turnID
}

func (s *Server) codexAttachments(threadID string, ids []string) ([]codex.AttachmentInput, error) {
	if len(ids) > 0 && s.Uploads == nil {
		return nil, errors.New("当前网关未启用附件")
	}
	var attachments []codex.AttachmentInput
	for _, id := range ids {
		file, getErr := s.Uploads.Get(threadID, id)
		if getErr != nil {
			return nil, getErr
		}
		path, _ := file.MustGet("localPath").(string)
		name, _ := file.MustGet("name").(string)
		image, _ := file.MustGet("image").(string)
		attachments = append(attachments, codex.AttachmentInput{Name: name, Path: path, Image: image != ""})
	}
	return attachments, nil
}

// resolveSubmissionThread locates the owning agent of one thread for queue
// dispatch: ACP ownership first, then codex.
func (s *Server) resolveSubmissionThread(threadID string) acpResolution {
	if s.Codex == nil && len(s.acpAgentSet()) == 0 {
		return acpResolution{}
	}
	return s.resolveACP(threadID)
}

// connectSubmissionThread resolves the selected writer before dispatch.
func (s *Server) connectSubmissionThread(threadID string, resolution acpResolution) error {
	if resolution.manager != nil {
		return nil // resolved ownership implies an openable session
	}
	if s.Codex == nil {
		return errors.New("会话尚未连接，请重新打开")
	}
	_, err := s.codexInputRoute(threadID)
	return err
}

func (q *submissions) dispatchHead(threadID string) *submissionEntry {
	var first *submissionEntry
	for _, entry := range q.threadEntries(threadID) {
		// An uncertain earlier write is not proof that the writer is idle.
		if entry.Status == SubUnknown {
			return nil
		}
		if first == nil && entry.Status == SubQueued {
			first = entry
		}
	}
	return first
}

// dispatchQueuedThread sends the thread's first queued entry when the agent
// is connected and idle. settle names the ACP kind when invoked from the
// turn-settle hook (its session handle is reused instead of reopening).
func (s *Server) dispatchQueuedThread(threadID, kind string, session *acpruntime.Session) {
	if s.Queue == nil {
		return
	}
	unlock, err := s.lockThreadCommand(context.Background(), threadID)
	if err != nil {
		return
	}
	defer unlock()
	if s.hiddenSession(threadID) {
		return
	}
	first := s.Queue.dispatchHead(threadID)
	if first == nil {
		return
	}
	resolution := s.resolveSubmissionThread(threadID)
	if resolution.err == acpruntime.ErrSessionHidden || (resolution.manager == nil && s.codexArchived(threadID)) {
		return
	}
	if kind != "" && session != nil {
		resolution = acpResolution{kind: kind, manager: resolution.manager, session: session}
	}
	if err := s.connectSubmissionThread(threadID, resolution); err != nil {
		return
	}
	if s.threadActive(threadID, resolution) {
		s.autoSteerQueued(threadID, resolution, first)
		return
	}
	submissionID := first.ID
	first, err = s.Queue.claimDispatch(threadID, submissionID, false)
	if err != nil {
		if err == errSubmissionGone {
			return
		}
		log.Printf("队列派发前落账失败（thread=%s submission=%s）: %v", threadID, submissionID, err)
		return
	}
	outcome, message, receipt := s.dispatchSubmission(threadID, resolution, first)
	switch outcome {
	case outcomeAccepted:
		if err := s.Queue.accept(threadID, first.ID, receipt); err != nil {
			log.Printf("队列接受状态落账失败（thread=%s submission=%s）: %v", threadID, first.ID, err)
		}
	case outcomeRequeue:
		if err := s.Queue.requeueEntry(threadID, first.ID, message); err != nil {
			log.Printf("队列重排状态落账失败（thread=%s submission=%s）: %v", threadID, first.ID, err)
		}
	case outcomeFailed:
		if err := s.Queue.failEntry(threadID, first.ID, message); err != nil {
			log.Printf("队列失败状态落账失败（thread=%s submission=%s）: %v", threadID, first.ID, err)
		}
	default: // uncertain: stays unknown, never automatically replayed
	}
}

// The send handler and the maintenance pass both hold the thread command lock.
// Bind a queued supplement to the observed turn, never interrupt it or start a new one.
func (s *Server) autoSteerQueued(threadID string, resolution acpResolution, first *submissionEntry) {
	if first.waitForCompletion() {
		return
	}
	var view *jsoncompat.Object
	var files []codex.AttachmentInput
	var acpFiles []acpadapter.FileSpec
	var acpExtra []*jsoncompat.Object
	native := false
	if resolution.manager != nil {
		session := resolution.session
		if resolution.manager.SteerMethod == "" || session == nil || session.ReadOnly() ||
			(len(first.Attachments) > 0 && !acpruntime.SteerSupportsAttachments(resolution.manager.SteerMethod)) {
			return
		}
		// Attachments ride the steering RPC as the same content blocks a
		// prompt carries, so a queued screenshot no longer waits for the turn
		// to end (and no longer holds back the plain messages behind it).
		var err error
		acpFiles, acpExtra, err = s.acpAttachmentInputs(threadID, session, first.Attachments)
		if err != nil {
			return // Normal dispatch reports the attachment error.
		}
		view = session.Snapshot()
	} else {
		if s.Codex == nil || s.Codex.ExecutionOwner(threadID) == "" || s.Creations.teamCodexTarget(threadID) != nil {
			return
		}
		view, _, _, _ = s.Codex.Snapshot(threadID)
		native = s.Codex.UsesAppServer(threadID)
		if !native && s.Creations.terminalTarget(threadID) {
			return
		}
		if !native && len(first.Attachments) > 0 {
			// Desktop IPC can steer text, but attachment input needs turn/steer
			// on the daemon already running this conversation.
			turnID := activeViewTurn(view)
			if _, err := s.followLoadedCodex(threadID, nil, errDesktopOffline); err != nil {
				return
			}
			view, _, _, _ = s.Codex.Snapshot(threadID)
			native = s.Codex.DesktopDaemonAttached(threadID)
			if !native || turnID == "" || activeViewTurn(view) != turnID {
				return
			}
		}
		var err error
		files, err = s.codexAttachments(threadID, first.Attachments)
		if err != nil {
			return // Normal dispatch reports the attachment error.
		}
	}
	turnID := activeViewTurn(view)
	if (resolution.manager == nil && turnID == "") || s.Commands.HasTarget("stop:"+s.commandThreadKey(threadID)+":"+turnID) {
		return
	}
	submissionID := first.ID
	entry, err := s.Queue.claimDispatch(threadID, submissionID, false)
	if err != nil {
		if err != errSubmissionGone {
			log.Printf("自动补充前落账失败（thread=%s submission=%s）: %v", threadID, submissionID, err)
		}
		return
	}
	var steerErr error
	injected := true
	receipt := submissionReceipt{}
	if resolution.manager != nil {
		injected, steerErr = resolution.session.Steer(resolution.manager.SteerMethod, entry.Text, acpExtra, acpFiles...)
	} else {
		var result *jsoncompat.Object
		result, steerErr = s.Codex.SteerQueued(threadID, turnID, entry.ID, entry.Text, files)
		if steerErr == nil {
			receipt.turnID = turnID
			if native && stringField(result, "turnId") != turnID {
				steerErr = acpruntime.ErrSteerUnconfirmed
			}
		}
	}
	var record error
	switch {
	case steerErr == nil && injected:
		record = s.Queue.accept(threadID, entry.ID, receipt)
	case steerErr == nil:
		// promptRequired: the turn ended in the race window. The settle hook
		// or the next pass sends the message as a normal prompt.
		record = s.Queue.releaseSteer(threadID, entry.ID, false)
	case resolution.manager != nil && steerRefused(steerErr), codexSteerRefused(steerErr):
		log.Printf("自动补充未被受理，改为当前任务完成后发送（thread=%s submission=%s）: %v", threadID, entry.ID, steerErr)
		record = s.Queue.releaseSteer(threadID, entry.ID, true)
	default:
		// The steer may have reached the turn: stays unknown, never replayed.
		log.Printf("自动补充结果未知（thread=%s submission=%s）: %v", threadID, entry.ID, steerErr)
	}
	if record != nil {
		log.Printf("自动补充状态落账失败（thread=%s submission=%s）: %v", threadID, entry.ID, record)
	}
}

func (entry *submissionEntry) waitForCompletion() bool {
	return entry.NoAutoSteer || entry.InternalTask || len(entry.Skills) > 0 || (entry.WorkMode != "" && entry.WorkMode != "default")
}

// Only an explicit refusal is safe to replay. Malformed replies, lost
// connections and timeouts may all follow a successful native write.
func codexSteerRefused(err error) bool {
	var refused *ipc.Rejection
	var rpc *acp.Error
	return errors.As(err, &refused) || command.IsRejected(err) || errors.As(err, &rpc) && steerRefused(err)
}

// steerRefused reports a steer that provably did not reach the turn: the agent
// answered with a JSON-RPC error, or the call failed before any write. A lost
// acknowledgment, a timeout or an unconfirmed answer stays uncertain.
func steerRefused(err error) bool {
	if errors.Is(err, acpruntime.ErrSteerUnconfirmed) {
		return false
	}
	var acpErr *acp.Error
	if errors.As(err, &acpErr) {
		return acpErr.Kind == acp.KindError || acpErr.Kind == acp.KindAuthRequired
	}
	return true
}

// threadActive reports a mid-turn agent for either runtime.
func (s *Server) threadActive(threadID string, resolution acpResolution) bool {
	if resolution.manager != nil {
		session := resolution.session
		if session == nil {
			session = resolution.manager.Get(threadID)
		}
		if session == nil {
			return false
		}
		return session.Snapshot().MustGet("status") == "active"
	}
	state, _, _, _ := s.Codex.Snapshot(threadID)
	return codexThreadActive(state)
}

// maintainLoop 是后台维护循环的启停句柄（§12 阶段四：给裸 ticker goroutine
// 补停止通道——stop chan + sync.Once 幂等关闭照 discovery.close 的先例，再加
// done 通道让 close 同步等待在途一轮收尾）。body 在循环 goroutine 内同步
// 执行；close 期间至多等完一轮在途 body。
type maintainLoop struct {
	stop     chan struct{}
	once     sync.Once
	done     chan struct{}
	interval time.Duration
	body     func()
}

// newMaintainLoop 启动一个每 interval 执行一次 body 的维护循环。
func newMaintainLoop(interval time.Duration, body func()) *maintainLoop {
	loop := &maintainLoop{
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		interval: interval,
		body:     body,
	}
	go loop.run()
	return loop
}

func (l *maintainLoop) run() {
	defer close(l.done)
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			l.body()
		}
	}
}

// close 停止循环并同步等待退出（幂等；nil 接收者无副作用——未启动的循环
// 可安全停止）。
func (l *maintainLoop) close() {
	if l == nil {
		return
	}
	l.once.Do(func() { close(l.stop) })
	<-l.done
}

// StartQueueWorker runs the maintain loop's dispatch pass: every 3s each
// thread holding queued entries gets one dispatch attempt while its agent is
// connected and idle. StopQueueWorker 停止循环（幂等，同步等待在途派发轮
// 收尾）；重复调用无副作用。
func (s *Server) StartQueueWorker() {
	if s.Queue == nil || s.queueWorker != nil {
		return
	}
	s.queueWorker = newMaintainLoop(3*time.Second, s.safeDispatchQueuedPass)
}

// StopQueueWorker 停止排队派发循环（幂等；停止后可重新 Start）。
func (s *Server) StopQueueWorker() {
	if loop := s.queueWorker; loop != nil {
		s.queueWorker = nil
		loop.close()
	}
}

// StartIdleSweeper 每 30s 清扫 5 分钟无人读的 ACP 会话（main.go 原内联
// goroutine 的 Server 化：Idle ACP sessions hold one child process each——
// 照 Python maintain loop 的 300s eviction once nobody is reading them）。
// StopIdleSweeper 停止循环；重复调用无副作用。
func (s *Server) StartIdleSweeper() {
	if s.idleSweeper != nil {
		return
	}
	s.idleSweeper = newMaintainLoop(30*time.Second, func() {
		for _, manager := range s.ACPAgents {
			if manager != nil {
				manager.SweepIdle(5 * time.Minute)
			}
		}
	})
}

// StopIdleSweeper 停止空闲会话清扫循环（幂等；停止后可重新 Start）。
func (s *Server) StopIdleSweeper() {
	if loop := s.idleSweeper; loop != nil {
		s.idleSweeper = nil
		loop.close()
	}
}

// protectedUploads keys the attachments that pending submissions still need,
// by "thread\x00id"（Python _upload_gc 的 queued/unknown/accepted/failed 集合；
// failed 保留是因为失败项可沿用原请求身份重试）。
func (q *submissions) protectedUploads() map[string]bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	protected := map[string]bool{}
	for _, key := range q.order {
		entry := q.entries[key]
		if entry == nil {
			continue
		}
		switch entry.Status {
		case SubQueued, SubUnknown, SubAccepted, SubFailed:
		default:
			continue
		}
		for _, id := range entry.Attachments {
			protected[entry.ThreadID+"\x00"+id] = true
		}
	}
	return protected
}

// collectUploadsAt removes local uploads past retention that no pending
// submission references, and returns how many went away.
func (s *Server) collectUploadsAt(now time.Time) int {
	if s.Uploads == nil || s.Queue == nil {
		return 0
	}
	protected := s.Queue.protectedUploads()
	return s.Uploads.Collect(uploads.DefaultRetention, func(thread, id string) bool {
		return protected[thread+"\x00"+id]
	}, now)
}

// StartUploadGC 每 60s 清理超过保留期且没有待处理提交引用的本地上传
// （Python _upload_gc）。StopUploadGC 停止循环（幂等，同步等待在途一轮收尾）；
// 重复调用无副作用。
func (s *Server) StartUploadGC() {
	if s.Uploads == nil || s.Queue == nil || s.uploadGC != nil {
		return
	}
	s.uploadGC = newMaintainLoop(time.Minute, func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("上传清理异常: %v\n%s", recovered, debug.Stack())
			}
		}()
		if removed := s.collectUploadsAt(time.Now()); removed > 0 {
			log.Printf("已清理 %d 个过期上传", removed)
		}
	})
}

// StopUploadGC 停止过期上传清理循环（幂等；停止后可重新 Start）。
func (s *Server) StopUploadGC() {
	if loop := s.uploadGC; loop != nil {
		s.uploadGC = nil
		loop.close()
	}
}

// safeDispatchQueuedPass keeps one bad dispatch from killing the gateway: a
// panic in this background loop is process-fatal, so it is recovered and
// logged — the next tick retries whatever is still queued.
func (s *Server) safeDispatchQueuedPass() {
	defer func() {
		if problem := recover(); problem != nil {
			log.Printf("排队派发异常（已恢复，下个周期重试）: %v\n%s", problem, debug.Stack())
		}
	}()
	s.dispatchQueuedPass()
}

func (s *Server) dispatchQueuedPass() {
	for _, threadID := range s.Queue.queuedThreads() {
		s.dispatchQueuedThread(threadID, "", nil)
	}
}

// QueueSettleACP is the turn-settle hook (Manager.AutoContinue chain): the
// moment a live ACP turn ends, any queued message dispatches immediately.
func (s *Server) QueueSettleACP(kind string, session *acpruntime.Session) {
	if s.Queue == nil || session == nil {
		return
	}
	s.dispatchQueuedThread(session.ID, kind, session)
}

// threadEntries returns copies of one thread's ledger entries in order.
func (q *submissions) threadEntries(threadID string) []*submissionEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	entries := []*submissionEntry{}
	for _, key := range q.order {
		entry := q.entries[key]
		if entry == nil || entry.ThreadID != threadID {
			continue
		}
		copy := *entry
		entries = append(entries, &copy)
	}
	return entries
}

// enqueue validates and records one send; a same-id same-content retry
// returns the prior entry with duplicate=true (Python send's idempotency).
func (q *submissions) enqueue(threadID, submissionID, text, mode, workMode string,
	skills, attachments, attachmentNames []string, internalTask ...bool) (*submissionEntry, bool, error) {
	mark := func(*submissionEntry) {}
	if len(internalTask) > 0 && internalTask[0] {
		mark = func(entry *submissionEntry) { entry.InternalTask = true }
	}
	return q.enqueueMarked(threadID, submissionID, text, mode, workMode, skills, attachments, attachmentNames, mark)
}

// enqueueShell records a finished ! command's result message with the marker
// that makes the queue card show the command. The marker lands with the entry,
// so the card never shows the raw message in between.
func (q *submissions) enqueueShell(threadID, submissionID, text, command string) (*submissionEntry, bool, error) {
	return q.enqueueMarked(threadID, submissionID, text, "queue", "default", nil, nil, nil,
		func(entry *submissionEntry) { entry.ShellCommand = command })
}

// enqueueMarked is enqueue with the entry's extra markers set before it is
// saved, by the same write that records it.
func (q *submissions) enqueueMarked(threadID, submissionID, text, mode, workMode string,
	skills, attachments, attachmentNames []string, mark func(*submissionEntry)) (*submissionEntry, bool, error) {
	if err := validateSubmissionInput(submissionID, text, mode, attachments...); err != nil {
		return nil, false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	key := submissionKey(threadID, submissionID)
	if prior := q.entries[key]; prior != nil {
		same := prior.Text == text && prior.Mode == mode && prior.WorkMode == workMode &&
			strings.Join(prior.Skills, "\x00") == strings.Join(skills, "\x00") &&
			strings.Join(prior.Attachments, "\x00") == strings.Join(attachments, "\x00")
		if !same {
			return nil, false, &queueMutationError{"同一消息标识不能用于不同内容"}
		}
		copy := *prior
		return &copy, true, nil
	}
	entry := &submissionEntry{ID: submissionID, ThreadID: threadID, Host: "local",
		Text: text, Mode: mode, Skills: skills, WorkMode: workMode,
		Attachments: attachments, AttachmentNames: attachmentNames,
		Status: SubQueued, CreatedAt: float64(time.Now().UnixMilli()) / 1000}
	mark(entry)
	lastOrder := 0
	for _, existing := range q.entries {
		if existing.QueueOrder > lastOrder {
			lastOrder = existing.QueueOrder
		}
	}
	if lastOrder > 0 {
		entry.QueueOrder = lastOrder + 1
	}
	if mode != "queue" {
		entry.Status = SubUnknown
	}
	q.entries[key] = entry
	q.order = append(q.order, key)
	if err := q.saveLocked(); err != nil {
		delete(q.entries, key)
		q.order = q.order[:len(q.order)-1]
		return nil, false, err
	}
	copy := *entry
	return &copy, false, nil
}

// submissionPayload is the phone composer's send body subset the ledger needs.
type submissionPayload struct {
	id          string
	text        string
	mode        string
	workMode    string
	skills      []string
	attachments []string
	uiLocale    string
}

// readSubmissionPayload extracts the composer fields shared by the codex and
// ACP send routes.
func readSubmissionPayload(body *jsoncompat.Object) submissionPayload {
	payload := submissionPayload{
		id:       stringField(body, "id"),
		text:     stringField(body, "text"),
		mode:     stringField(body, "mode"),
		workMode: stringField(body, "workMode"),
		skills:   bodyList(body, "skills"),
		uiLocale: stringField(body, "uiLocale"),
	}
	// Python's send defaults mode="send"; an omitted mode is a plain send.
	if payload.mode == "" {
		payload.mode = "send"
	}
	if raw, ok := body.MustGet("attachments").(*jsoncompat.Array); ok {
		for _, value := range raw.Items {
			if entry, ok := value.(*jsoncompat.Object); ok {
				if id, _ := entry.MustGet("id").(string); id != "" {
					payload.attachments = append(payload.attachments, id)
				}
			} else if legacyID, ok := value.(string); ok && legacyID != "" {
				payload.attachments = append(payload.attachments, legacyID)
			}
		}
	}
	return payload
}

// resolveAttachmentNames maps upload ids to stored names for the queue card
// (attachmentNames in _submission_meta). Missing uploads keep the raw id so
// the dispatch-time failure still lists something recognizable.
func (h *handler) resolveAttachmentNames(threadID string, ids []string) []string {
	if h.server.Uploads == nil {
		return ids
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		name := id
		if file, err := h.server.Uploads.Get(threadID, id); err == nil {
			if stored, _ := file.MustGet("name").(string); stored != "" {
				name = stored
			}
		}
		names = append(names, name)
	}
	return names
}

// handleQueuedSend serves the send route's mode=="queue" branch for both
// runtimes. Codex can already have a tool call in flight at enqueue time.
func (h *handler) handleQueuedSend(threadID string, payload submissionPayload, isCodex bool) {
	names := h.resolveAttachmentNames(threadID, payload.attachments)
	entry, duplicate, err := h.server.Queue.enqueue(threadID, payload.id, payload.text,
		payload.mode, payload.workMode, payload.skills, payload.attachments, names)
	if err != nil {
		status := http.StatusBadRequest
		if isQueueStoreError(err) {
			status = http.StatusInternalServerError
		} else if err == errSubmissionGone {
			status = http.StatusConflict
		}
		h.fail(status, errorBody(err.Error()))
		return
	}
	h.outputQueuedSend(entry, duplicate, isCodex)
}

// The browser can still see an idle view when a different client starts a
// turn. A direct send queued by that race uses the same path as mode=queue.
func (h *handler) outputQueuedSend(entry *submissionEntry, duplicate, isCodex bool) {
	s, threadID := h.server, entry.ThreadID
	if isCodex && !duplicate && !entry.waitForCompletion() && s.Codex != nil {
		if head := s.Queue.dispatchHead(threadID); head != nil && head.ID == entry.ID {
			connected := s.Codex.ExecutionOwner(threadID) != ""
			if !connected && entry.Mode == "queue" && !s.Codex.IsCLI(threadID) && s.Codex.DesktopDaemonAvailable() {
				_, err := s.watchCodexForWrite(threadID)
				connected = err == nil
			}
			if connected && s.threadActive(threadID, acpResolution{}) {
				s.autoSteerQueued(threadID, acpResolution{}, head)
				entry = s.Queue.get(threadID, head.ID)
			}
		}
	}
	result := jsoncompat.NewObject()
	result.Set("status", entry.Status)
	result.Set("id", entry.ID)
	if duplicate {
		result.Set("duplicate", true)
	}
	addQueueReceipt(result, entry)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

func addQueueReceipt(result *jsoncompat.Object, entry *submissionEntry) {
	if entry.Status == SubAccepted && entry.TurnID != "" && !entry.InternalTask {
		result.Set("steered", true)
		result.Set("turnId", entry.TurnID)
	}
	if entry.Status == SubQueued && entry.waitForCompletion() {
		result.Set("waitForCompletion", true)
	}
}

// recordDirectSend wraps a direct (non-queue) send in the ledger so retries
// stay idempotent and uncertain outcomes reach the phone's queue cards.
// Returns (duplicate, priorStatus, ok).
func (h *handler) recordDirectSend(threadID string, payload submissionPayload) (bool, *submissionEntry, error) {
	if h.server.Queue == nil {
		return false, nil, nil
	}
	names := h.resolveAttachmentNames(threadID, payload.attachments)
	entry, duplicate, err := h.server.Queue.enqueue(threadID, payload.id, payload.text,
		payload.mode, payload.workMode, payload.skills, payload.attachments, names)
	if err != nil {
		return false, nil, err
	}
	if duplicate {
		if entry.Status == SubFailed && entry.Mode != "queue" {
			// A failed direct send provably never dispatched. Claim its retry
			// atomically so concurrent retries still start at most one turn.
			claimed := false
			_, err := h.server.Queue.mutate(threadID, payload.id, func(current *submissionEntry) {
				if current.Status == SubFailed {
					current.Status, current.Error = SubUnknown, ""
					claimed = true
				}
			})
			if err != nil {
				return false, nil, err
			}
			return !claimed, h.server.Queue.get(threadID, payload.id), nil
		}
		return true, entry, nil
	}
	return false, entry, nil
}

// handleQueueRoute serves POST /api/sessions/<id>/queue:
// {id, action, text} for send-now / edit / delete, and {id, action:"reorder",
// beforeId} to move a queued message before another (or to the end when empty).
func (h *handler) handleQueueRoute(threadID string, body *jsoncompat.Object) {
	if h.server.Queue == nil {
		h.fail(http.StatusConflict, errorBody("当前网关未启用排队发送"))
		return
	}
	submissionID := stringField(body, "id")
	if _, parseErr := uuid.Parse(submissionID); parseErr != nil {
		h.fail(http.StatusBadRequest, errorBody("消息标识无效"))
		return
	}
	switch stringField(body, "action") {
	case "delete":
		if err := h.server.Queue.cancel(threadID, submissionID); err != nil {
			status := http.StatusConflict
			if isQueueStoreError(err) {
				status = http.StatusInternalServerError
			}
			h.fail(status, errorBody(err.Error()))
			return
		}
		result := jsoncompat.NewObject()
		result.Set("status", SubCancelled)
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case "edit":
		entry, err := h.server.Queue.edit(threadID, submissionID, stringField(body, "text"))
		if err != nil {
			status := http.StatusBadRequest
			if isQueueStoreError(err) {
				status = http.StatusInternalServerError
			} else if err == errSubmissionGone {
				status = http.StatusConflict
			}
			h.fail(status, errorBody(err.Error()))
			return
		}
		result := jsoncompat.NewObject()
		result.Set("status", entry.Status)
		result.Set("id", entry.ID)
		result.Set("text", entry.Text)
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case "reorder":
		beforeID := stringField(body, "beforeId")
		entry, err := h.server.Queue.reorder(threadID, submissionID, beforeID)
		if err != nil {
			status := http.StatusBadRequest
			if isQueueStoreError(err) {
				status = http.StatusInternalServerError
			} else if err == errSubmissionGone {
				status = http.StatusConflict
			}
			h.fail(status, errorBody(err.Error()))
			return
		}
		result := jsoncompat.NewObject()
		result.Set("status", entry.Status)
		result.Set("id", entry.ID)
		result.Set("beforeId", beforeID)
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case "send":
		h.queueSendNow(threadID, submissionID)
	default:
		h.fail(http.StatusBadRequest, errorBody("未知队列操作"))
	}
}

// interruptSubmissionTurn stops the active turn before a manual send-now.
func (s *Server) interruptSubmissionTurn(threadID string, resolution acpResolution) error {
	if resolution.manager != nil {
		session := resolution.session
		if session == nil {
			session = resolution.manager.Get(threadID)
		}
		if session == nil {
			return nil
		}
		return session.CancelAndWait(10 * time.Second)
	}
	_, err := s.Codex.Interrupt(threadID)
	return err
}

// queueSendNow stops any active turn, then dispatches the selected entry.
// The queue lock keeps the cancellation's settle hook from dispatching another
// entry between those two steps.
func (h *handler) queueSendNow(threadID, submissionID string) {
	// The HTTP command entry already owns this thread's non-reentrant lock.
	entry, err := h.server.Queue.editableEntry(threadID, submissionID)
	if err != nil {
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return
	}
	resolution := h.server.resolveSubmissionThread(threadID)
	if resolution.err == acpruntime.ErrSessionHidden {
		h.fail(http.StatusNotFound, errorBody(resolution.err.Error()))
		return
	}
	if err := h.server.connectSubmissionThread(threadID, resolution); err != nil {
		message := err.Error()
		if _, saveErr := h.server.Queue.mutateEditable(threadID, submissionID, func(current *submissionEntry) error {
			current.Error = truncateSubText(message, 500)
			return nil
		}); saveErr != nil {
			h.fail(http.StatusInternalServerError, errorBody(saveErr.Error()))
			return
		}
		h.fail(http.StatusConflict, errorBody(message))
		return
	}
	if h.server.threadActive(threadID, resolution) {
		if err := h.server.interruptSubmissionTurn(threadID, resolution); err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
	}
	entry, err = h.server.Queue.claimDispatch(threadID, submissionID, true)
	if err != nil {
		status := http.StatusInternalServerError
		if err == errSubmissionGone {
			status = http.StatusConflict
		}
		h.fail(status, errorBody(err.Error()))
		return
	}
	outcome, message, receipt := h.server.dispatchSubmission(threadID, resolution, entry)
	switch outcome {
	case outcomeAccepted:
		if err := h.server.Queue.accept(threadID, submissionID, receipt); err != nil {
			h.fail(http.StatusInternalServerError, errorBody("消息已发送，但接受状态落账失败，结果按未知处理: "+err.Error()))
			return
		}
		result := jsoncompat.NewObject()
		result.Set("status", SubAccepted)
		result.Set("id", submissionID)
		result.Set("result", jsoncompat.NewObject())
		if receipt.desktopQueueID != "" {
			result.Set("desktopQueueId", receipt.desktopQueueID)
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case outcomeUnknown:
		result := jsoncompat.NewObject()
		result.Set("status", SubUnknown)
		result.Set("id", submissionID)
		h.output(http.StatusOK, result, contentTypeJSON, "")
	default:
		if outcome == outcomeRequeue {
			_ = h.server.Queue.requeueEntry(threadID, submissionID, message)
		} else {
			_ = h.server.Queue.failEntry(threadID, submissionID, message)
		}
		h.fail(http.StatusConflict, errorBody(message))
	}
}

// submissionDuplicateResponse shapes a retried send: the prior status and no
// side effects (Python send's duplicate branch).
func submissionDuplicateResponse(entry *submissionEntry) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("status", entry.Status)
	result.Set("duplicate", true)
	result.Set("id", entry.ID)
	addQueueReceipt(result, entry)
	if entry.DesktopQueueID != "" {
		result.Set("desktopQueueId", entry.DesktopQueueID)
	}
	return result
}
