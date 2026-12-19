package claude

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/agentmedia"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

const (
	historyMaxBytes     = 256 << 20
	historyMaxLineBytes = 16 << 20
	historyStaleAfter   = 6 * time.Minute
)

type historyReader struct {
	index      *transcriptIndex
	mu         sync.Mutex
	signatures map[string][2]int64
	pending    map[string]bool
	forks      map[string]forkedSkillWatches
	// outputs maps session → background task → the output file its launch
	// result named. Kept here so clients ask by task id, never by path.
	outputs  map[string]map[string]string
	mediaDir string
}

// TranscriptReader loads Claude's persisted main-chain events without starting
// claude-agent-acp. A nil snapshot means the file is unchanged or has no turns.
//
// Deprecated: use NewTranscriptReader to also obtain Reset for NativeReset wiring.
func TranscriptReader(root string, mediaDirs ...string) func(string) (*acpview.NativeSnapshot, error) {
	return NewTranscriptReader(root, mediaDirs...).load
}

// NewTranscriptReader returns a reader whose Load and Reset methods can be
// wired to manager.NativeTranscript and manager.NativeReset respectively.
// Without Reset, a session closed by the idle sweeper and then re-opened will
// hit the unchanged-signature cache and report "未找到可读取的原生会话历史".
func NewTranscriptReader(root string, mediaDirs ...string) *historyReader {
	reader := &historyReader{index: &transcriptIndex{root: root},
		signatures: map[string][2]int64{}, pending: map[string]bool{}, forks: map[string]forkedSkillWatches{},
		outputs: map[string]map[string]string{}}
	if len(mediaDirs) > 0 {
		reader.mediaDir = mediaDirs[0]
	}
	return reader
}

// Load is the exported entry point for manager.NativeTranscript / manager.Native.
func (r *historyReader) Load(sessionID string) (*acpview.NativeSnapshot, error) {
	return r.load(sessionID)
}

// TaskOutput reads one chunk of a background command's output for a session
// this reader has projected (see readTaskOutput for after). The file comes
// from the session's own transcript, never from the caller.
func (r *historyReader) TaskOutput(sessionID, taskID string, after int64) (*jsoncompat.Object, error) {
	r.mu.Lock()
	path := r.outputs[sessionID][taskID]
	r.mu.Unlock()
	if path == "" {
		return nil, ErrTaskOutputUnknown
	}
	return readTaskOutput(path, taskID, after)
}

// Reset clears the per-session signature cache so the next Load re-reads the
// file unconditionally. Required for manager.NativeReset: without it a session
// removed from m.sessions by the idle sweeper will return nil on re-open.
func (r *historyReader) Reset(sessionID string) {
	r.mu.Lock()
	delete(r.signatures, sessionID)
	delete(r.pending, sessionID)
	delete(r.forks, sessionID)
	r.mu.Unlock()
}

func (r *historyReader) load(sessionID string) (*acpview.NativeSnapshot, error) {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return nil, nil
	}
	path := r.index.resolve(sessionID)
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil
	}
	signature := [2]int64{info.Size(), info.ModTime().UnixMilli()}
	r.mu.Lock()
	previous, seen := r.signatures[sessionID]
	pending := r.pending[sessionID]
	watches := r.forks[sessionID]
	r.mu.Unlock()
	stale := false
	if seen && previous == signature {
		stale = pending && time.Since(info.ModTime()) >= historyStaleAfter
		if !stale && !watches.changed() {
			return nil, nil
		}
	}
	watches = make(forkedSkillWatches)
	outputs := map[string]string{}
	snapshot, _, err := projectHistory(path, stale, r.mediaDir, watches, outputs)
	if err != nil || snapshot == nil {
		return nil, err
	}
	r.mu.Lock()
	r.signatures[sessionID] = signature
	r.pending[sessionID] = snapshot.LastTurnInProgress() || backgroundHistoryPending(snapshot)
	r.forks[sessionID] = watches
	r.outputs[sessionID] = outputs
	r.mu.Unlock()
	return snapshot, nil
}

// ListSessions enumerates native Claude transcripts as ACP session/list rows.
// One-shot callers only; long-lived wiring should reuse a SessionLister.
func ListSessions(root string) []*jsoncompat.Object {
	return NewSessionLister(root).List()
}

// SessionLister enumerates native Claude transcripts as ACP session/list rows,
// re-parsing only files whose size or mtime changed since the previous List.
// A row needs just the title and cwd, yet deriving them walks the whole
// transcript; with hundreds of MB of history a full rescan on every list-cache
// expiry stalled the new-chat dialog for seconds.
type SessionLister struct {
	root    string
	mu      sync.Mutex
	entries map[string]listEntry
}

type listEntry struct {
	signature [2]int64
	title     string
	cwd       string
}

func NewSessionLister(root string) *SessionLister {
	return &SessionLister{root: root, entries: map[string]listEntry{}}
}

func (l *SessionLister) List() []*jsoncompat.Object {
	l.mu.Lock()
	defer l.mu.Unlock()
	index := &transcriptIndex{root: l.root}
	index.rebuild()
	entries := make(map[string]listEntry, len(index.files))
	result := []*jsoncompat.Object{}
	for sessionID, path := range index.files {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		signature := [2]int64{info.Size(), info.ModTime().UnixNano()}
		entry, ok := l.entries[path]
		if !ok || entry.signature != signature {
			snapshot, cwd, err := readHistory(path, time.Since(info.ModTime()) >= historyStaleAfter, "")
			if err != nil {
				continue // 读取失败不缓存，下次列表重试
			}
			entry = listEntry{signature: signature, cwd: cwd}
			if snapshot == nil {
				entry.cwd = "" // 无对话轮次：缓存为不可列出，文件变化后重新解析
			} else {
				entry.title = snapshot.Title
			}
		}
		entries[path] = entry
		if entry.cwd == "" {
			continue
		}
		row := jsoncompat.NewObject()
		row.Set("sessionId", sessionID)
		if entry.title != "" {
			row.Set("title", entry.title)
		}
		row.Set("cwd", entry.cwd)
		row.Set("updatedAt", jsoncompat.Num(int(info.ModTime().UnixMilli())))
		result = append(result, row)
	}
	l.entries = entries // 只保留仍存在的文件，避免已删除会话的缓存残留
	return result
}

func readHistory(path string, stale bool, mediaDir string) (*acpview.NativeSnapshot, string, error) {
	return projectHistory(path, stale, mediaDir, nil, nil)
}

// projectHistory folds one transcript. outputs, when non-nil, collects each
// background task's output file by task id.
func projectHistory(path string, stale bool, mediaDir string, watches forkedSkillWatches, outputs map[string]string) (*acpview.NativeSnapshot, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", nil
	}
	defer file.Close()
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	builder := acpview.NewNativeBuilder(sessionID)
	backgroundTasks := map[string]string{}
	forks := map[string]forkedSkill{}
	cwd := ""
	compactSummary, compactSource := "", ""
	// awaitingToolReply is set after a tool_result record until the model
	// answers it. A person's text record in that window was injected into the
	// running turn (Claude Code writes steered prompts as plain user records),
	// so it joins the turn instead of starting a new one.
	awaitingToolReply := false
	// contextUsed mirrors claude-agent-acp's gauge: the last main-thread
	// response's input+cache+output tokens, reset by a compaction boundary.
	contextUsed := int64(-1)
	flushCompaction := func() {
		if row := builder.Activity("contextCompaction", "contextCompaction", "completed", compactSummary); row != nil && compactSource != "" {
			row.Set("compactionSource", compactSource)
		}
		compactSummary, compactSource = "", ""
	}
	scanner := bufio.NewScanner(io.LimitReader(file, historyMaxBytes))
	scanner.Buffer(make([]byte, 0, 64<<10), historyMaxLineBytes)
	for scanner.Scan() {
		value, err := jsoncompat.Unmarshal(scanner.Bytes())
		if err != nil {
			continue
		}
		event, _ := value.(*jsoncompat.Object)
		if event == nil || jsoncompat.Truthy(event.MustGet("isSidechain")) || jsoncompat.Truthy(event.MustGet("isMeta")) || event.MustGet("parent_tool_use_id") != nil {
			continue
		}
		if current, _ := event.MustGet("cwd").(string); current != "" {
			cwd = current
		}
		kind, _ := event.MustGet("type").(string)
		if kind == "system" && event.MustGet("subtype") == "local_command" && builder.HasTurns() {
			if skill, ok := parseForkedSkill(event); ok && forks[skill.ID].ID == "" {
				builder.BeginBackgroundTask(skill.rowID(), "@"+skill.Name)
				builder.End("end_turn")
				forks[skill.ID] = skill
			}
			continue
		}
		if kind == "queue-operation" && event.MustGet("operation") == "enqueue" {
			settleForkedSkill(builder, acpview.Text(event.MustGet("content")), forks)
			continue
		}
		if kind == "attachment" {
			// A message typed while the turn was running reaches the model as a
			// queued_command attachment, never as a user record.
			if text := steeredPrompt(event); text != "" {
				builder.SteerUser(text)
			}
			continue
		}
		if kind == "summary" {
			if title, _ := event.MustGet("summary").(string); title != "" {
				builder.SetTitle(title)
			}
			continue
		}
		if kind == "system" && event.MustGet("subtype") == "compact_boundary" {
			metadata, _ := event.MustGet("compactMetadata").(*jsoncompat.Object)
			if kept, ok := acpview.NumberSum(metadata, "postTokens"); ok {
				contextUsed = kept
			}
			// The boundary precedes its summary record; carry the trigger so
			// the compaction row can say whether /compact or the agent ran it.
			compactSource = ""
			if metadata != nil {
				switch metadata.MustGet("trigger") {
				case "manual":
					compactSource = "manual"
				case "auto":
					compactSource = "automatic"
				}
			}
			continue
		}
		message, _ := event.MustGet("message").(*jsoncompat.Object)
		if message == nil {
			continue
		}
		if kind == "assistant" && message.MustGet("model") != "<synthetic>" {
			usage, _ := message.MustGet("usage").(*jsoncompat.Object)
			if total, ok := acpview.NumberSum(usage, "input_tokens", "cache_creation_input_tokens",
				"cache_read_input_tokens", "output_tokens"); ok {
				contextUsed = total
			}
		}
		content := message.MustGet("content")
		agentmedia.PersistImages(content, mediaDir, sessionID)
		if kind == "user" && jsoncompat.Truthy(event.MustGet("isCompactSummary")) {
			// The compaction summary is written before the /compact command
			// record; hold it so it renders inside that command's turn.
			compactSummary = acpview.Text(content)
			continue
		}
		titleText := ""
		switch kind {
		case "user":
			origin, _ := event.MustGet("origin").(*jsoncompat.Object)
			originKind := ""
			if origin != nil {
				originKind, _ = origin.MustGet("kind").(string)
			}
			if originKind == "task-notification" {
				if settleForkedSkill(builder, acpview.Text(content), forks) {
					continue
				}
				if applyBackgroundTaskNotification(builder, content, backgroundTasks) {
					continue
				}
			}
			if text, attachments, ok := steeredUserRecord(originKind, awaitingToolReply, content); ok {
				builder.SteerUser(text, attachments...)
				continue
			}
			awaitingToolReply = userHasToolResult(content)
			command := localCommandText(acpview.Text(content)) != ""
			if !command {
				flushCompaction()
			}
			titleText = applyClaudeUser(builder, content, backgroundTasks, outputs)
			if command {
				flushCompaction()
			}
		case "assistant":
			awaitingToolReply = false
			flushCompaction()
			applyClaudeAssistant(builder, message, content, cwd)
		}
		if builder.HasTurns() && builder.Title() == "" {
			if title := textutil.TitleFromText(titleText); title != "" {
				builder.SetTitle(title)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, "", err
	}
	flushCompaction()
	if watches != nil {
		for _, skill := range forks {
			if !skill.settled {
				skill.project(builder, path, watches)
			}
		}
	}
	if stale {
		for _, toolID := range backgroundTasks {
			builder.BackgroundTask(toolID, "outcome_unknown", "后台任务长时间没有新记录，结果待确认；未自动重试。")
		}
	}
	snapshot := builder.Snapshot(stale)
	if snapshot != nil && contextUsed >= 0 {
		// The transcript has no window; the runtime borrows the last reported one.
		snapshot.Usage = acpview.NativeUsage(contextUsed, 0)
	}
	return snapshot, cwd, nil
}

func backgroundHistoryPending(snapshot *acpview.NativeSnapshot) bool {
	for _, turn := range snapshot.Turns {
		messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
		if messages == nil {
			continue
		}
		for _, value := range messages.Items {
			message, _ := value.(*jsoncompat.Object)
			if message != nil && message.MustGet("kind") == "toolCall" && message.MustGet("backgroundTask") == true && message.MustGet("status") == "inProgress" {
				return true
			}
		}
	}
	return false
}

// steeredUserRecord recognises a person's message the agent took mid-turn:
// a human-origin text record that arrives before the model answered the last
// tool result. Interrupt markers carry no origin; local commands keep their
// own rendering.
func steeredUserRecord(originKind string, awaitingToolReply bool, content any) (string, []*jsoncompat.Object, bool) {
	if originKind != "human" || !awaitingToolReply || userHasToolResult(content) {
		return "", nil, false
	}
	text := acpview.Text(content)
	if localCommandText(text) != "" {
		return "", nil, false
	}
	attachments := acpview.ContentAttachments(content)
	if text == "" && len(attachments) == 0 {
		return "", nil, false
	}
	return text, attachments, true
}

func userHasToolResult(content any) bool {
	blocks, _ := content.(*jsoncompat.Array)
	if blocks == nil {
		return false
	}
	for _, item := range blocks.Items {
		if block, _ := item.(*jsoncompat.Object); block != nil && block.MustGet("type") == "tool_result" {
			return true
		}
	}
	return false
}

// steeredPrompt returns the text of a person's mid-turn message. Agent peers
// and task notifications use the same attachment type and stay hidden.
func steeredPrompt(event *jsoncompat.Object) string {
	attachment, _ := event.MustGet("attachment").(*jsoncompat.Object)
	if attachment == nil || attachment.MustGet("type") != "queued_command" || attachment.MustGet("commandMode") != "prompt" {
		return ""
	}
	origin, _ := attachment.MustGet("origin").(*jsoncompat.Object)
	if origin == nil || origin.MustGet("kind") != "human" {
		return ""
	}
	return acpview.Text(attachment.MustGet("prompt"))
}

func applyClaudeUser(builder *acpview.NativeBuilder, content any, backgroundTasks, outputs map[string]string) string {
	if text, ok := content.(string); ok {
		// String content gets the same display cleanup as block content
		// (reminders, paste wrappers); acpview.Text applies it to both shapes.
		return foldUserText(builder, acpview.Text(text))
	}
	blocks, _ := content.(*jsoncompat.Array)
	if blocks == nil {
		return ""
	}
	hasToolResult := false
	for _, item := range blocks.Items {
		block, _ := item.(*jsoncompat.Object)
		if block == nil || block.MustGet("type") != "tool_result" {
			continue
		}
		hasToolResult = true
		id, _ := block.MustGet("tool_use_id").(string)
		failed, _ := block.MustGet("is_error").(bool)
		result := block.MustGet("content")
		if taskID := backgroundTaskID(result); taskID != "" && id != "" {
			backgroundTasks[taskID] = id
			builder.ToolResult(id, result, failed)
			builder.BackgroundTask(id, "in_progress", "命令已转入后台，Claude 将在完成后继续。")
			if output := backgroundOutputPath(result, taskID); output != "" {
				builder.BackgroundTaskSource(id, taskID)
				if outputs != nil {
					outputs[taskID] = output
				}
			}
		} else {
			builder.ToolResult(id, result, failed)
		}
	}
	if hasToolResult {
		return ""
	}
	text := acpview.Text(blocks)
	attachments := acpview.ContentAttachments(blocks)
	if text == "" && len(attachments) == 0 {
		for _, item := range blocks.Items {
			if block, _ := item.(*jsoncompat.Object); block != nil && block.MustGet("type") == "image" {
				text = "[图片]"
				break
			}
		}
	}
	return foldUserText(builder, text, attachments...)
}

var backgroundTaskIDPattern = regexp.MustCompile(`(?m)^Command running in background with ID: ([^\s.]+)`)
var backgroundExitCodePattern = regexp.MustCompile(`\bexit code (-?[0-9]+)\b`)

func backgroundTaskID(content any) string {
	match := backgroundTaskIDPattern.FindStringSubmatch(acpview.Text(content))
	if len(match) < 2 {
		return ""
	}
	return match[1]
}

func applyBackgroundTaskNotification(builder *acpview.NativeBuilder, content any, backgroundTasks map[string]string) bool {
	text := acpview.Text(content)
	if !strings.Contains(text, "<task-notification>") {
		return false
	}
	taskID := notificationTag(text, "task-id")
	toolUseID := notificationTag(text, "tool-use-id")
	if toolUseID == "" {
		toolUseID = backgroundTasks[taskID]
	}
	if toolUseID == "" {
		return false
	}
	delete(backgroundTasks, taskID)
	status := "outcome_unknown"
	summary := notificationTag(text, "summary")
	switch notificationTag(text, "status") {
	case "completed":
		status = "completed"
		if match := backgroundExitCodePattern.FindStringSubmatch(summary); len(match) == 2 && match[1] != "0" {
			status = "failed"
		}
	case "failed":
		status = "failed"
	}
	if summary == "" {
		summary = "后台任务已结束，等待 Claude 继续处理。"
	} else {
		summary = "后台任务结果：" + summary
	}
	builder.BackgroundTask(toolUseID, status, summary)
	return true
}

func notificationTag(text, name string) string {
	open, close := "<"+name+">", "</"+name+">"
	start := strings.Index(text, open)
	if start < 0 {
		return ""
	}
	start += len(open)
	end := strings.Index(text[start:], close)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(text[start : start+end])
}

// foldUserText handles one user-side text. Claude Code echoes a user
// interrupt as a literal user record ("[Request interrupted by user]" or its
// tool-use variant) with no turn-end after it; folding it as a normal prompt
// leaves a forever-inProgress turn that keeps the phone read-only. The
// interrupted turn settles as interrupted and the marker itself renders as a
// closed turn instead.
func foldUserText(builder *acpview.NativeBuilder, text string, attachments ...*jsoncompat.Object) string {
	if strings.HasPrefix(text, "[Request interrupted by user") {
		builder.End("cancelled")
		builder.User(text)
		builder.End("cancelled")
		return ""
	}
	// Local CLI commands (/compact, /model, …) are persisted as user records
	// wrapped in protocol tags. Show the command as typed and its output as an
	// activity row; no model reply follows the output, so the turn settles —
	// awaiting one would keep the chat "running" whenever a later write makes
	// the transcript look fresh.
	if name, args, ok := textutil.ParseLocalCommand(text); ok {
		builder.UserCommand(name, args)
		return ""
	}
	if output, failed, ok := localCommandOutput(text); ok {
		status := "completed"
		if failed {
			status = "failed"
		}
		// "Compacted" alone only repeats the compaction row; it still ends the turn.
		if output != "Compacted" {
			builder.Activity("localCommandOutput", "命令输出", status, output)
		}
		builder.End("end_turn")
		return ""
	}
	builder.User(text, attachments...)
	return text
}

// localCommandText renders a slash-command record as the command the user
// typed; "" when the text is not a local command record.
func localCommandText(text string) string {
	name, args, ok := textutil.ParseLocalCommand(text)
	if !ok {
		return ""
	}
	if args != "" {
		return name + " " + args
	}
	return name
}

func localCommandOutput(text string) (string, bool, bool) {
	text = strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(text, "<local-command-stdout>"):
		return commandOutputText(notificationTag(text, "local-command-stdout")), false, true
	case strings.HasPrefix(text, "<local-command-stderr>"):
		return commandOutputText(notificationTag(text, "local-command-stderr")), true, true
	}
	return "", false, false
}

// ansiSequence matches terminal escape sequences (SGR styling such as the
// dim "\x1b[2mCompacted …\x1b[22m" Claude Code writes into command output).
var ansiSequence = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

func stripANSI(text string) string { return ansiSequence.ReplaceAllString(text, "") }

// terminalOnlyHint matches Claude Code's "(ctrl+o to see full summary)"-style
// key hints, which only work in its terminal UI.
var terminalOnlyHint = regexp.MustCompile(`(?i)\s*\((?:ctrl|cmd)\+\w+ to [^)]*\)`)

func commandOutputText(text string) string {
	return strings.TrimSpace(terminalOnlyHint.ReplaceAllString(stripANSI(text), ""))
}

func applyClaudeAssistant(builder *acpview.NativeBuilder, message *jsoncompat.Object, content any, cwd string) {
	if model, _ := message.MustGet("model").(string); model != "" {
		builder.SetModel(model)
	}
	blocks, _ := content.(*jsoncompat.Array)
	if blocks == nil {
		return
	}
	for _, item := range blocks.Items {
		block, _ := item.(*jsoncompat.Object)
		if block == nil {
			continue
		}
		switch block.MustGet("type") {
		case "text":
			text, _ := block.MustGet("text").(string)
			builder.Agent(text)
		case "thinking":
			text, _ := block.MustGet("thinking").(string)
			builder.Thought(text)
		case "image":
			builder.AgentContent(block)
		case "tool_use", "server_tool_use", "mcp_tool_use":
			id, _ := block.MustGet("id").(string)
			name, _ := block.MustGet("name").(string)
			input := block.MustGet("input")
			title, toolKind := claudeToolDisplay(name, input, cwd)
			builder.TypedTool(id, title, toolKind, input)
		}
	}
}
