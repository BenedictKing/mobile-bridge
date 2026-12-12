package httpd

import (
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/submission"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
	"github.com/google/uuid"
)

// Cross-agent session migration (Python service.Bridge.migrate): copy this
// chat's context into a new session on another (or the same) agent. The
// source chat stays read-only; the transcript is rebuilt as a text message
// and injected as the new session's first turn.

var migrationScopes = map[string]bool{"full": true, "main": true, "latest": true}

func (s *Server) migrationMeta(threadID string) any {
	if s.Creations == nil {
		return nil
	}
	requestID, entry := s.Creations.migrationTarget(threadID, true)
	if entry == nil {
		return nil
	}
	meta := jsoncompat.NewObject()
	meta.Set("requestId", requestID)
	meta.Set("state", entry.State)
	meta.Set("warning", entry.Warning)
	return meta
}

func (s *Server) sourceMaintenanceMeta(threadID string) *jsoncompat.Array {
	result := &jsoncompat.Array{}
	if s.Creations == nil {
		return result
	}
	for _, notice := range s.Creations.sourceNotices(threadID) {
		item := jsoncompat.NewObject()
		item.Set("requestId", notice.requestID)
		item.Set("text", notice.text)
		item.Set("operation", notice.operation)
		result.Items = append(result.Items, item)
	}
	return result
}

func injectSourceMaintenance(view *jsoncompat.Object) {
	notices, _ := view.MustGet("sourceMaintenance").(*jsoncompat.Array)
	view.Delete("sourceMaintenance")
	if notices == nil || len(notices.Items) == 0 {
		return
	}
	turns, _ := view.MustGet("turns").(*jsoncompat.Array)
	if turns == nil {
		turns = &jsoncompat.Array{}
		view.Set("turns", turns)
	}
	existing := map[string]bool{}
	recovery, _ := view.MustGet("nativeCompactionRecovery").(*jsoncompat.Object)
	for _, value := range turns.Items {
		if turn, ok := value.(*jsoncompat.Object); ok {
			existing[stringField(turn, "id")] = true
		}
	}
	for _, value := range notices.Items {
		notice, ok := value.(*jsoncompat.Object)
		if !ok {
			continue
		}
		requestID := stringField(notice, "requestId")
		operation := stringField(notice, "operation")
		if recovery != nil && operation == "compact" && requestID == stringField(recovery, "requestId") {
			recovery.Set("completed", true)
		}
		id := "gateway-maintenance:" + requestID
		if existing[id] {
			continue
		}
		kind := "gatewayMigration"
		if operation == "compact" {
			kind = "gatewayCompaction"
		}
		message := jsoncompat.NewObject()
		message.Set("id", id)
		message.Set("role", "activity")
		message.Set("kind", kind)
		message.Set("title", kind)
		message.Set("status", "completed")
		message.Set("text", stringField(notice, "text"))
		turn := jsoncompat.NewObject()
		turn.Set("id", id)
		turn.Set("status", "completed")
		turn.Set("messages", &jsoncompat.Array{Items: []any{message}})
		turns.Items = append(turns.Items, turn)
		existing[id] = true
	}
}

func (s *Server) annotateSourceMaintenance(threadID string, view *jsoncompat.Object) {
	view.Set("sourceMaintenance", s.sourceMaintenanceMeta(threadID))
	injectSourceMaintenance(view)
}

func migrationSourceNotice(uiLocale, operation, targetLabel, title, targetID string) string {
	if normalizeUILocale(uiLocale) == "en-US" {
		if operation == "compact" {
			return "Gateway compaction completed: a new session, “" + title + "” (" + targetID + "), was created. This original session is unchanged; continue in the new session."
		}
		return "Migration completed: this chat was copied to a new " + targetLabel + " session, “" + title + "” (" + targetID + "). This original session is unchanged; continue in the new session."
	}
	if operation == "compact" {
		return "网关压缩已完成：已创建新会话「" + title + "」（" + targetID + "）。原会话历史保留不变，后续请在新会话继续。"
	}
	return "会话迁移已完成：已迁移到 " + targetLabel + " 的新会话「" + title + "」（" + targetID + "）。原会话历史保留不变，后续请在新会话继续。"
}

// Restore execution routing without starting threads during gateway startup.
func (s *Server) RegisterCodexCLIThreads() {
	if s.Creations == nil || s.Codex == nil {
		return
	}
	for _, entry := range s.Creations.cliTargets() {
		s.Codex.RegisterCLI(entry.ID, entry.sessionCwd())
	}
}

// Max messages / total chars / chars per activity. Main gateway compaction
// replaces the total char and wire budgets with a whole-message token limit.
var migrationBudgets = map[string][3]int{
	"main":   {150, 60000, 6000},
	"full":   {500, 90000, 12000},
	"latest": {12, 40000, 20000},
}

var migrationNoiseTitles = map[string]bool{
	"read": true, "读取": true, "bash": true, "shell": true,
	"todowrite": true, "todo write": true, "任务清单": true,
}

var migrationReadOnlyCommand = regexp.MustCompile(
	`(?i)^(?:rg|grep|find|fd|sed|awk|cat|head|tail|less|ls|pwd|which|command\s+-v|` +
		`git\s+(?:status|diff|log|show)|python(?:3)?\s+-m\s+(?:pytest|unittest)\s+--collect-only)(?:\s|$)`)

var migrationEncodedImagePrefixes = []string{"iVBORw0KGgo", "/9j/", "R0lGOD", "UklGR"}

const migrationImageMarker = "[image attachment omitted / 图片附件未迁移]"

// isMigrationNoise drops routine inspection/tool bookkeeping from the default
// transcript (scope "main" only).
func isMigrationNoise(message *jsoncompat.Object) bool {
	switch strings.ToLower(strings.TrimSpace(stringField(message, "kind"))) {
	case "toolcall", "tool_call", "mcptoolcall", "dynamictoolcall", "function_call", "custom_tool_call", "websearch":
		return true
	}
	title := ""
	for _, key := range []string{"title", "kind"} {
		if text, ok := message.MustGet(key).(string); ok && text != "" {
			title = strings.TrimSpace(text)
			break
		}
	}
	text, _ := message.MustGet("text").(string)
	// Native Claude tools use descriptive titles and kind=subagent. Only drop
	// a simple inspection command; compound commands may also build or modify.
	if stringField(message, "kind") == "subagent" &&
		!strings.ContainsAny(text, ";|\n`><") && !strings.Contains(text, "&&") && !strings.Contains(text, "$(") &&
		migrationReadOnlyCommand.MatchString(strings.TrimSpace(text)) {
		return true
	}
	folded := strings.ToLower(strings.TrimSpace(text))
	switch strings.ToLower(title) {
	case "toolcall", "工具调用":
		prefix := folded == "" || strings.HasPrefix(folded, "read:") ||
			strings.HasPrefix(folded, "todowrite:") || strings.HasPrefix(folded, "bash:")
		return prefix && folded != ""
	case "执行命令", "command execution":
		return migrationReadOnlyCommand.MatchString(strings.TrimSpace(text))
	}
	return migrationNoiseTitles[strings.ToLower(title)]
}

func isMigrationThought(message *jsoncompat.Object) bool {
	title := strings.TrimSpace(stringField(message, "title"))
	kind := strings.TrimSpace(stringField(message, "kind"))
	return title == "思考摘要" || strings.EqualFold(kind, "agentThought") ||
		strings.EqualFold(kind, "reasoning")
}

// migrationHarnessRecord classifies records that agent runtimes persist with
// the user role although nobody typed them. They must never become the
// original task or the latest question: Claude local CLI commands and Codex
// AGENTS.md injections are dropped (the target agent loads its own), while
// interruptions and subagent results survive as activity.
func migrationHarnessRecord(entry migrationEntry) (migrationEntry, bool) {
	if entry.role != "user" {
		return entry, true
	}
	// Restored transcripts still carry the gateway's reply convention after
	// each question; the target turn receives its own copy when enabled.
	entry.text = textutil.StripArtifactPathHint(entry.text)
	if entry.text == "" {
		return entry, false
	}
	text := entry.text
	switch {
	case localCommandRecord(text), strings.HasPrefix(text, "<local-command-stdout>"),
		textutil.IsAgentsInstructionsMessage(text):
		return entry, false
	case strings.HasPrefix(text, "[Request interrupted"):
		return migrationEntry{"activity", text}, true
	case strings.HasPrefix(text, "<subagent_notification>"):
		return migrationEntry{"activity", "子代理结果：" + subagentNotificationResult(text)}, true
	}
	return entry, true
}

// subagentNotificationResult extracts the status text of a Codex subagent
// notification ({"agent_path":…,"status":{"completed":"…"}}); anything
// unexpected keeps the raw body so no result is silently lost.
func subagentNotificationResult(text string) string {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "<subagent_notification>"), "</subagent_notification>"))
	decoded, err := jsoncompat.Unmarshal([]byte(body))
	if err != nil {
		return body
	}
	object, _ := decoded.(*jsoncompat.Object)
	if object == nil {
		return body
	}
	status, _ := object.MustGet("status").(*jsoncompat.Object)
	if status == nil {
		return body
	}
	for _, key := range status.Keys() {
		if value, ok := status.MustGet(key).(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return body
}

func migrationText(text string) string {
	compact := strings.TrimSpace(text)
	if len(compact) >= 4096 {
		for _, prefix := range migrationEncodedImagePrefixes {
			if strings.HasPrefix(compact, prefix) {
				return migrationImageMarker
			}
		}
	}
	return text
}

// migrationAttachmentNote lists a message's attachments by local path. The
// text transcript cannot carry the binary, but the target agent runs on this
// host and can open the file, so an image the user sent is not silently lost.
func migrationAttachmentNote(message *jsoncompat.Object) string {
	list, _ := message.MustGet("attachments").(*jsoncompat.Array)
	if list == nil {
		return ""
	}
	lines := []string{}
	for _, raw := range list.Items {
		attachment, _ := raw.(*jsoncompat.Object)
		if attachment == nil {
			continue
		}
		reference := strings.TrimSpace(stringField(attachment, "path"))
		if reference == "" {
			reference = strings.TrimSpace(stringField(attachment, "name"))
		}
		if reference == "" {
			continue
		}
		label := "[附件 / Attachment] "
		if kind := stringField(attachment, "type"); kind == "localImage" || kind == "image" {
			label = "[图片附件 / Image attachment] "
		}
		lines = append(lines, label+reference)
	}
	return strings.Join(lines, "\n")
}

type migrationTexts struct {
	header, title, directory, truncated, sep, cont string
	roles                                          map[string]string
	latestHeader, latestContinue, instructions     string
	pending, attachmentsOmitted                    string
}

var migrationTextsByLocale = map[string]migrationTexts{
	"zh-CN": {
		header: "【从 %s 迁移的会话】", title: "标题：", directory: "目录：",
		truncated: "（转录过长，内容已截断）",
		roles:     map[string]string{"user": "用户", "assistant": "助手", "activity": "操作", "error": "错误"},
		sep:       "：", cont: "以上是从 %s 迁移过来的会话转录，请在此基础上继续。",
		latestHeader:       "【来自 %s 的最新问答】",
		latestContinue:     "以上是 %s 中最近一次提问与回答，请在此基础上继续。",
		instructions:       "【用户后续指示】",
		pending:            "【原会话尚未发送的用户消息】",
		attachmentsOmitted: "（附件未迁移，仅保留名称）：",
	},
	"en-US": {
		header: "[Session migrated from %s]", title: "Title: ", directory: "Directory: ",
		truncated: "(Transcript truncated to fit the selected scope.)",
		roles:     map[string]string{"user": "User", "assistant": "Assistant", "activity": "Activity", "error": "Error"},
		sep:       ": ", cont: "The transcript above was migrated from %s. Please continue from this context.",
		latestHeader:       "[Latest exchange from %s]",
		latestContinue:     "The exchange above is the latest question and answer from %s. Please continue from this context.",
		instructions:       "[User instructions for what to do next]",
		pending:            "[User message not yet sent in the original session]",
		attachmentsOmitted: "(Attachments not migrated; names only): ",
	},
}

func normalizeUILocale(value string) string {
	if _, ok := migrationTextsByLocale[value]; ok {
		return value
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "en") {
		return "en-US"
	}
	return "zh-CN"
}

func migrationScope(scope string) (string, bool) {
	if scope == "" {
		return "main", true
	}
	if !migrationScopes[scope] {
		return "", false
	}
	return scope, true
}

type migrationEntry struct {
	role string
	text string
}

// migrationTranscript flattens a normalized view into (role, text) entries,
// biased to the tail: user/assistant turns keep full text, activities
// collapse to a one-line summary, outputs drop. "main" also drops routine
// tool calls so they do not displace conversation text from the budget.
// "latest" keeps only the final user question plus what followed.
func migrationTranscript(view *jsoncompat.Object, scope string) ([]migrationEntry, bool) {
	return migrationTranscriptBounded(view, scope, submission.MaxBytes)
}

func migrationCandidates(view *jsoncompat.Object, scope string) ([]migrationEntry, int, bool) {
	entries := []migrationEntry{}
	contentTruncated := false
	recovery, _ := view.MustGet("nativeCompactionRecovery").(*jsoncompat.Object)
	turns, _ := view.MustGet("turns").(*jsoncompat.Array)
	if turns != nil {
		for _, item := range turns.Items {
			turn, ok := item.(*jsoncompat.Object)
			if !ok {
				continue
			}
			messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
			if messages == nil {
				continue
			}
			for _, raw := range messages.Items {
				message, ok := raw.(*jsoncompat.Object)
				if !ok {
					continue
				}
				role, _ := message.MustGet("role").(string)
				kind := stringField(message, "kind")
				if role == "activity" && (kind == "gatewayMigration" || kind == "gatewayCompaction") {
					continue
				}
				text := strings.TrimSpace(migrationText(stringField(message, "text")))
				if role == "user" && recovery != nil && stringField(turn, "id") == stringField(recovery, "turnId") &&
					text == stringField(recovery, "prompt") {
					continue
				}
				if text != strings.TrimSpace(stringField(message, "text")) {
					// An attachment belongs to its preceding question. It must not
					// become the last user question in the latest-exchange scope.
					entries = append(entries, migrationEntry{"activity", text})
					continue
				}
				switch {
				case role == "user" || role == "assistant":
					owner := -1
					if text != "" {
						history, truncated := extractMigrationHistory(migrationEntry{role, text})
						contentTruncated = contentTruncated || truncated
						for _, entry := range history {
							entry, keep := migrationHarnessRecord(entry)
							if !keep {
								continue
							}
							if entry, keep = migrationReplyRecord(entry); !keep {
								continue
							}
							if scope != "latest" || entry.role == "user" || entry.role == "assistant" || entry.text == migrationImageMarker {
								entries = append(entries, entry)
								owner = len(entries) - 1
							}
						}
					}
					// Attachments ride inside their own message so budgeting and
					// the latest-exchange cut never separate them from it; an
					// image-only message becomes an entry of its own.
					if note := migrationAttachmentNote(message); note != "" {
						if owner >= 0 && entries[owner].role == role {
							entries[owner].text += "\n" + note
						} else {
							entries = append(entries, migrationEntry{role, note})
						}
					}
				case scope != "latest" && (role == "activity" || role == "error"):
					if role == "activity" && scope == "main" && isMigrationNoise(message) {
						continue
					}
					title := ""
					if isMigrationThought(message) {
						title = "思考摘要"
					} else {
						for _, key := range []string{"title", "kind"} {
							if candidate, ok := message.MustGet(key).(string); ok && strings.TrimSpace(candidate) != "" {
								title = strings.TrimSpace(candidate)
								break
							}
						}
					}
					first := text
					if !isMigrationThought(message) {
						if index := strings.IndexByte(text, '\n'); index >= 0 {
							first = text[:index]
						}
						if runes := []rune(first); len(runes) > 120 {
							first = string(runes[:120])
						}
						// The transcript frame requires trimmed entries; a cut may
						// land right after a space.
						first = strings.TrimSpace(first)
					}
					summary := first
					if title != "" {
						summary = title
						if first != "" {
							summary = title + "：" + first
						}
					}
					if summary != "" {
						entries = append(entries, migrationEntry{role, summary})
					}
				}
			}
		}
	}
	if scope == "latest" {
		lastUser := -1
		for index, entry := range entries {
			if entry.role == "user" {
				lastUser = index
			}
		}
		if lastUser < 0 {
			entries = entries[len(entries):]
		} else {
			entries = entries[lastUser:]
		}
	}
	// Unsent compositions are separate from native history. Every scope keeps
	// them after its selected exchange, including chats with no native turns.
	native := len(entries)
	if pending, ok := view.MustGet("migrationPendingMessages").(*jsoncompat.Array); ok {
		for _, raw := range pending.Items {
			if text, ok := raw.(string); ok && strings.TrimSpace(text) != "" {
				entries = append(entries, migrationEntry{"user", strings.TrimSpace(text)})
			}
		}
	}
	entryChars := migrationBudgets[scope][2]
	for i, entry := range entries {
		if entry.role != "user" && entry.role != "assistant" && utf8.RuneCountInString(entry.text) > entryChars {
			entries[i].text = string([]rune(entry.text)[:entryChars]) + "…"
			contentTruncated = true
		}
	}
	return entries, native, contentTruncated
}

func migrationTranscriptBounded(view *jsoncompat.Object, scope string, maxBytes int) ([]migrationEntry, bool) {
	capped, native, contentTruncated := migrationCandidates(view, scope)
	maxMessages, maxChars := migrationBudgets[scope][0], migrationBudgets[scope][1]
	selected := make([]bool, len(capped))
	kept := 0
	total, bytesUsed := 0, 0
	visitMigrationEntries(capped, native, scope, func(index, reserve int) {
		if index < 0 || selected[index] || kept >= maxMessages {
			return
		}
		entry := capped[index]
		// Include role labels, separators and the portable history frame.
		charsLeft, bytesLeft := maxChars-total-8, maxBytes-bytesUsed-32
		if utf8.RuneCountInString(entry.text) > charsLeft || len(entry.text) > bytesLeft {
			if reserve == 0 || charsLeft < 2 || bytesLeft < 4 {
				return
			}
			entry.text = limitMigrationText(entry.text, charsLeft/reserve, bytesLeft/reserve)
			if entry.text == "" {
				return
			}
			capped[index] = entry
			contentTruncated = true
		}
		selected[index] = true
		kept++
		total += utf8.RuneCountInString(entry.text) + 8
		bytesUsed += len(entry.text) + 32
	})
	ordered := make([]migrationEntry, 0, kept)
	for index, entry := range capped {
		if selected[index] {
			ordered = append(ordered, entry)
		}
	}
	return ordered, contentTruncated || kept < len(capped)
}

func visitMigrationEntries(capped []migrationEntry, native int, scope string, add func(index, reserve int)) {
	// Anchors come from native history only: a queued message is not the
	// question the selected exchange answered, and must not demote it.
	firstTask, lastUser, lastAssistant := -1, -1, -1
	for index, entry := range capped[:native] {
		if entry.role == "user" {
			lastUser = index
			if firstTask < 0 && !strings.HasPrefix(strings.TrimSpace(entry.text), "/") {
				firstTask = index
			}
		}
		if entry.role == "assistant" {
			lastAssistant = index
		}
	}
	if scope != "latest" {
		// Keep the first actual task and the latest reasoning summaries alongside
		// the recency-biased tail, so long tool-heavy sessions retain their intent.
		if firstTask < 0 {
			for index, entry := range capped[:native] {
				if entry.role == "user" {
					firstTask = index
					break
				}
			}
		}
	}
	// Each priority entry may shrink to share what is left with the ones
	// after it; queued messages follow the native anchors in queue order.
	priority := []int{lastAssistant, lastUser}
	if scope != "latest" {
		priority = append([]int{firstTask}, priority...)
	}
	for index := native; index < len(capped); index++ {
		priority = append(priority, index)
	}
	for position, index := range priority {
		add(index, len(priority)-position)
	}
	if scope != "latest" {
		// User corrections and the final answer take priority over reasoning;
		// otherwise a long chain of thoughts can consume every message slot.
		for index := len(capped) - 1; index >= 0; index-- {
			if capped[index].role == "user" || capped[index].role == "assistant" || capped[index].role == "error" || capped[index].text == migrationImageMarker {
				add(index, 0)
			}
		}
		for index := len(capped) - 1; index >= 0; index-- {
			if capped[index].role == "activity" && strings.HasPrefix(capped[index].text, "思考摘要：") {
				add(index, 0)
			}
		}
	}
	for index := len(capped) - 1; index >= 0; index-- {
		add(index, 0)
	}
}

// migrationReplyRecord classifies assistant text that is not a reply. A message
// that is only Codex's cua_repl completion marker becomes one activity line: it
// must neither speak for the assistant nor anchor the latest reply. The marker
// on a line of its own inside a longer reply is removed; other mentions stay.
func migrationReplyRecord(entry migrationEntry) (migrationEntry, bool) {
	if entry.role != "assistant" {
		return entry, true
	}
	if title, notice := textutil.BrowserNotice(entry.text); notice {
		return browserNoticeEntry(title), true
	}
	stripped := textutil.StripBrowserNotices(entry.text)
	if stripped == entry.text {
		return entry, true
	}
	if strings.TrimSpace(stripped) == "" {
		// Markers on several lines and nothing else: keep the first outcome.
		for _, line := range strings.Split(entry.text, "\n") {
			if title, notice := textutil.BrowserNotice(line); notice {
				return browserNoticeEntry(title), true
			}
		}
	}
	entry.text = strings.TrimSpace(stripped)
	return entry, true
}

func browserNoticeEntry(title string) migrationEntry {
	if title == "" {
		return migrationEntry{"activity", "浏览器操作"}
	}
	return migrationEntry{"activity", "浏览器操作：" + title}
}

// limitMigrationText preserves both the opening context and the closing result
// while respecting Unicode character and wire-byte limits.
func limitMigrationText(text string, maxChars, maxBytes int) string {
	if maxChars < 1 || maxBytes < len("…") {
		return ""
	}
	runes := []rune(text)
	render := func(count int) string {
		return string(runes[:(count+1)/2]) + "…" + string(runes[len(runes)-count/2:])
	}
	low, high := 0, min(len(runes)-1, maxChars-1)
	for low < high {
		middle := (low + high + 1) / 2
		if len(render(middle)) <= maxBytes {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return render(low)
}

type migrationEnvelope struct {
	texts                        migrationTexts
	header, footer, instructions string
}

func newMigrationEnvelope(sourceLabel, title, cwd, uiLocale, scope, instructions string) migrationEnvelope {
	texts := migrationTextsByLocale[normalizeUILocale(uiLocale)]
	if scope == "latest" {
		texts.header, texts.cont = texts.latestHeader, texts.latestContinue
	}
	lines := []string{
		sprintf(texts.header, sourceLabel),
		texts.title + title,
		texts.directory + cwd,
	}
	footer := []string{"", sprintf(texts.cont, sourceLabel)}
	if instructions = strings.TrimSpace(instructions); instructions != "" {
		footer = append(footer, "", texts.instructions, instructions)
	}
	return migrationEnvelope{texts, strings.Join(lines, "\n"), strings.Join(footer, "\n"), instructions}
}

func (e migrationEnvelope) render(entries []migrationEntry, truncated bool) string {
	texts := e.texts
	lines := []string{e.header}
	if truncated {
		lines = append(lines, texts.truncated)
	}
	lines = append(lines, "", migrationHistoryFrame(entries, e.instructions))
	lines = append(lines, "")
	for _, entry := range entries {
		role := texts.roles[entry.role]
		if role == "" {
			role = entry.role
		}
		lines = append(lines, role+texts.sep+entry.text)
	}
	lines = append(lines, e.footer)
	return strings.Join(lines, "\n")
}

func migrationMessage(sourceLabel string, view *jsoncompat.Object, uiLocale, scope, instructions string) string {
	title := textutil.CleanTitle(stringField(view, "title"))
	envelope := newMigrationEnvelope(sourceLabel, title, stringField(view, "cwd"), uiLocale, scope, instructions)
	overhead := len(envelope.header) + len(envelope.footer) + len(envelope.texts.truncated) + len(migrationHistoryFrame(nil, envelope.instructions)) + 6
	entries, truncated := migrationTranscriptBounded(view, scope, submission.MaxBytes-overhead)
	return envelope.render(entries, truncated)
}

func sprintf(format, value string) string {
	return strings.Replace(format, "%s", value, 1)
}

func stringField(object *jsoncompat.Object, key string) string {
	text, _ := object.MustGet(key).(string)
	return text
}

// targetProjects lists one target agent's projects from /api/projects rows
// (Python adapters expose projects() per agent; Go builds them per kind).
func (h *handler) targetProjects(kind string) []*jsoncompat.Object {
	rows := []*jsoncompat.Object{}
	projects, _ := h.projectListForAgent(0, kind).MustGet("projects").(*jsoncompat.Array)
	if projects == nil {
		return rows
	}
	for _, item := range projects.Items {
		project, ok := item.(*jsoncompat.Object)
		if !ok {
			continue
		}
		if agent, _ := project.MustGet("agent").(string); agent == kind {
			rows = append(rows, project)
		}
	}
	return rows
}

func migrationProjectMatches(entry *creationEntry, targetKind, projectKey, cwd string) bool {
	if entry.ProjectCwd != "" {
		return filepath.Clean(entry.ProjectCwd) == filepath.Clean(cwd)
	}
	if entry.Project == projectKey {
		return true
	}
	legacyHash := hashProject(cwd)
	return entry.Project == targetKind+":"+legacyHash || entry.Project == "acp:"+legacyHash
}

func migrationProjectWasCreated(entry *creationEntry, targetKind, cwd string) bool {
	if entry.ProjectCwd != "" {
		return entry.ProjectCreated
	}
	return entry.Project == targetKind+":"+hashProject(cwd)
}

// Resolve the source independently of the target's execution connection. All
// scopes start from the same transcript; filtering and budgets apply later.
func (s *Server) migrationSourceView(threadID string) (*jsoncompat.Object, error) {
	if s.hiddenSession(threadID) {
		return nil, errors.New("找不到这个会话")
	}
	var historyErr error
	if s.Store != nil {
		history, err := s.Store.HistoryFor(threadID, nil)
		if err == nil {
			return s.savedCodexView(threadID, history), nil
		}
		historyErr = err
	}
	if source := s.resolveACPHistory(threadID); source.manager != nil {
		if source.err != nil {
			return nil, source.err
		}
		if source.session != nil {
			return s.acpViewState(source.kind, source.manager, source.session), nil
		}
	}
	if s.Codex != nil {
		if view, ok := s.liveViewForBridge(threadID); ok && view.MustGet("connected") == true {
			return view, nil
		}
	}
	if historyErr != nil {
		return nil, historyErr
	}
	return nil, errors.New("找不到可读取的源会话历史")
}

// handleMigrate serves POST /api/sessions/<id>/migrate: create the target
// chat through the shared idempotent creations ledger, then inject the
// transcript as its first message. A retried request never duplicates either
// step (Python parity: same ledger id, uuid5-derived submission id).
func (h *handler) handleMigrate(threadID string) {
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	phase := stringField(body, "phase")
	requestID := stringField(body, "id")
	if phase == "close_uncertain" {
		if _, err := uuid.Parse(requestID); err != nil {
			h.fail(http.StatusBadRequest, errorBody("迁移请求标识无效"))
			return
		}
		if h.server.Creations == nil {
			h.fail(http.StatusServiceUnavailable, errorBody("迁移账本不可用"))
			return
		}
		state, err := h.server.Creations.closeUncertainMigration(requestID, threadID, body.MustGet("verified") == true)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
		result := jsoncompat.NewObject()
		result.Set("state", state)
		result.Set("sent", state == "sent")
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}
	if stringField(body, "teamMaintenance") == "compact" {
		teamID := stringField(body, "teamId")
		if teamID == "" || h.server.TeamStore == nil {
			h.fail(http.StatusConflict, errorBody("缺少主控所属团队，请刷新后重试"))
			return
		}
		teamRow, resolveErr := h.teamConversation(threadID, teamID)
		if resolveErr != nil {
			h.fail(http.StatusConflict, errorBody(resolveErr.Error()))
			return
		}
		if teamRow == nil {
			h.fail(http.StatusConflict, errorBody("找不到主控所属团队，请刷新后重试"))
			return
		}
		if guardErr := h.leadContextGuard(teamRow, threadID); guardErr != nil {
			h.fail(http.StatusConflict, errorBody(guardErr.Error()))
			return
		}
	}
	if _, parseErr := uuid.Parse(requestID); parseErr != nil {
		h.fail(http.StatusBadRequest, errorBody("迁移请求标识无效"))
		return
	}
	scope, valid := migrationScope(stringField(body, "scope"))
	if !valid {
		h.fail(http.StatusBadRequest, errorBody("未知的迁移范围"))
		return
	}
	uiLocale := stringField(body, "uiLocale")
	instructions := strings.TrimSpace(stringField(body, "instructions"))
	if utf8.RuneCountInString(instructions) > 8000 {
		h.fail(http.StatusBadRequest, errorBody("后续指示最多 8000 字"))
		return
	}
	if phase != "" && phase != "prepare" && phase != "abandon" {
		h.fail(http.StatusBadRequest, errorBody("未知的迁移阶段"))
		return
	}
	modelName := strings.TrimSpace(stringField(body, "model"))
	effort := strings.TrimSpace(stringField(body, "effort"))
	if modelName == "" && effort != "" {
		h.fail(http.StatusBadRequest, errorBody("选择思考强度前请先选择模型"))
		return
	}

	targetKind := stringField(body, "agent")
	var target *acpruntime.Manager
	if targetKind == "codex" {
		if h.server.Codex == nil {
			h.fail(http.StatusBadRequest, errorBody("未知的 Agent 类型"))
			return
		}
	} else if manager := h.server.acpAgentSet()[targetKind]; manager != nil {
		target = manager
	} else {
		h.fail(http.StatusBadRequest, errorBody("未知的 Agent 类型"))
		return
	}

	if phase == "abandon" {
		// The phone backed out of the settings step: drop the empty target
		// session that prepare created. A Codex prepare creates nothing.
		status := "none"
		if h.server.Creations != nil {
			id, ok, err := h.server.Creations.forgetPrepared(requestID, targetKind)
			if err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
			if ok {
				status = "abandoned"
				if id != "" && target != nil {
					target.Drop(id, nil)
				}
			}
		}
		result := jsoncompat.NewObject()
		result.Set("status", status)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}

	view, err := h.server.migrationSourceView(threadID)
	if err != nil {
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return
	}
	sourceKind, sourceLabel := stringField(view, "agent"), "Codex"
	if manager := h.server.acpAgentSet()[sourceKind]; manager != nil {
		sourceLabel = manager.Label
		if sourceLabel == "" {
			sourceLabel = sourceKind
		}
	}
	targetLabel := "Codex"
	if target != nil {
		targetLabel = target.Label
		if targetLabel == "" {
			targetLabel = targetKind
		}
	}
	operation := "migrate"
	if targetKind == sourceKind {
		operation = "compact"
	}

	cwd, _ := view.MustGet("cwd").(string)
	title := textutil.CleanTitle(strings.TrimSpace(stringField(view, "title")))
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:120])
	}
	if title == "" {
		title = "未命名聊天"
	}

	// Project resolution mirrors Python: an explicit key must exist on the
	// target; otherwise match the source cwd, and when the target has never
	// listed it, create directly in that directory (local sources only).
	projectKey := stringField(body, "project")
	projectCreated := false
	if projectKey != "" {
		found := false
		for _, project := range h.targetProjects(targetKind) {
			if key, _ := project.MustGet("key").(string); key == projectKey {
				if dir, _ := project.MustGet("cwd").(string); dir != "" {
					cwd = dir
				}
				found = true
				break
			}
		}
		if !found {
			h.fail(http.StatusBadRequest, errorBody("请选择目标 Agent 中已保存的项目"))
			return
		}
	} else if cwd != "" {
		for _, project := range h.targetProjects(targetKind) {
			if dir, _ := project.MustGet("cwd").(string); dir == cwd {
				projectKey, _ = project.MustGet("key").(string)
				break
			}
		}
		if projectKey == "" {
			projectKey = targetKind + ":" + hashProject(cwd)
			projectCreated = true
		}
	} else {
		h.fail(http.StatusBadRequest, errorBody("源会话缺少目录信息，无法匹配目标项目"))
		return
	}
	ledger := h.server.Creations
	var savedMigration *creationEntry
	if ledger != nil {
		if existing := ledger.lookup(requestID); existing != nil {
			savedMigration = existing
			if existing.Agent != targetKind || existing.Title != title ||
				!migrationProjectMatches(existing, targetKind, projectKey, cwd) {
				h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同内容"))
				return
			}
			projectKey = existing.Project
			projectCreated = migrationProjectWasCreated(existing, targetKind, cwd)
		}
	}
	if savedMigration == nil || !savedMigration.Sent {
		view, err = h.server.migrationPendingView(threadID, view, uiLocale)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
	}

	// Codex lists its models without a thread, so the settings step needs no
	// target session at all; the thread is created when the phone confirms.
	if phase == "prepare" && target == nil {
		result := jsoncompat.NewObject()
		result.Set("host", "local")
		result.Set("agent", targetKind)
		result.Set("project", projectKey)
		result.Set("status", "prepared")
		result.Set("sent", false)
		result.Set("projectCreated", projectCreated)
		result.Set("state", "prepared")
		result.Set("catalog", h.migrationCatalog(nil, nil, cwd))
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}

	execution := ""
	if target == nil {
		execution = stringField(body, "execution")
		if execution == "" {
			execution = defaultCodexMigrationExecution()
		}
		if execution != "cli" && execution != "desktop" || execution == "cli" && !codex.CLISupported() {
			h.fail(http.StatusBadRequest, errorBody("当前平台不支持所选 Codex 执行方"))
			return
		}
		if ledger == nil && execution == "cli" {
			h.fail(http.StatusServiceUnavailable, errorBody("Codex CLI 迁移需要持久化创建账本"))
			return
		}
	}
	createdID := ""
	alreadySent := false
	if ledger != nil {
		entry, claimed, claimErr := ledger.begin(requestID, &creationEntry{Agent: targetKind, Project: projectKey,
			ProjectCwd: cwd, ProjectCreated: projectCreated, Title: title, Host: "local", Execution: execution, At: ledger.now(), State: "creating"})
		if claimErr != nil {
			h.fail(http.StatusServiceUnavailable, errorBody(claimErr.Error()))
			return
		}
		if !claimed {
			savedMigration = entry
			if entry.State == "tracking_closed" {
				h.fail(http.StatusConflict, errorBody("该迁移追踪已结束；如需重新迁移，请发起新的请求"))
				return
			}
			if target == nil && stringField(body, "execution") != "" && entry.Execution != "" && entry.Execution != execution {
				h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同执行方"))
				return
			}
			if entry.Agent != targetKind || entry.Project != projectKey || entry.Title != title ||
				!migrationProjectMatches(entry, targetKind, projectKey, cwd) {
				h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同内容"))
				return
			}
			if entry.ID == "" {
				h.fail(http.StatusConflict, errorBody("上次创建结果尚不确定，请先刷新聊天列表并检查电脑 App，避免重复创建"))
				return
			}
			createdID = entry.ID
			alreadySent = entry.Sent
			if entry.State == "dispatching" {
				reconciled, err := ledger.reconcileMigrationDispatch(requestID)
				if err != nil {
					h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
					return
				}
				if !reconciled {
					h.fail(http.StatusConflict, errorBody("上次迁移发送结果尚不确定，请在目标会话核实，避免重复发送"))
					return
				}
				alreadySent = true
			}
		}
	}
	if target == nil && !alreadySent && modelName == "" {
		if ledger != nil {
			if entry := ledger.lookup(requestID); entry != nil && entry.Model != "" {
				modelName, effort = entry.Model, entry.Effort
			}
		}
		if modelName == "" {
			catalog, settingsErr := h.server.Codex.Catalog().Models(cwd, "", false)
			if settingsErr != nil {
				h.fail(http.StatusConflict, errorBody("无法读取 Codex 默认模型与思考强度: "+settingsErr.Error()))
				return
			}
			modelName = stringField(catalog, "currentModel")
			effort = stringField(catalog, "currentEffort")
			if modelName == "" {
				h.fail(http.StatusConflict, errorBody("无法读取 Codex 默认模型，请手动选择模型与思考强度"))
				return
			}
		}
	}

	// A migrated chat keeps a link back to its source (Python's fork origin
	// ledger; the phone renders it as 来源会话 in the details sheet).
	if h.server.Forks != nil && createdID != "" && threadID != createdID {
		h.server.Forks.Record(createdID, forkOrigin{ID: threadID, Host: "local", Title: title})
	}
	if createdID == "" {
		if target != nil {
			session, createErr := target.Create("sess_"+uuid.NewString(), cwd, title, 60*time.Second)
			if createErr != nil {
				if ledger != nil && definiteCreateFailure(createErr) {
					if releaseErr := ledger.release(requestID); releaseErr != nil {
						h.fail(http.StatusServiceUnavailable, errorBody(releaseErr.Error()))
						return
					}
				}
				h.fail(http.StatusConflict, errorBody(createErr.Error()))
				return
			}
			createdID = session.ID
		} else {
			id, createErr := h.server.createCodexChat(cwd, title, execution)
			if createErr != nil {
				h.fail(http.StatusConflict, errorBody(createErr.Error()))
				return
			}
			createdID = id
		}
		if ledger != nil {
			if err := ledger.complete(requestID, createdID); err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
		}
	}

	// ACP agents only advertise their models once a session exists, so
	// prepare creates the target (or reopens the one a previous prepare made)
	// and returns its real catalog. The transcript is not sent yet.
	if phase == "prepare" && !alreadySent {
		session, openErr := target.Open(createdID, cwd, target.InitializeTimeout)
		if openErr != nil {
			h.fail(http.StatusConflict, errorBody(openErr.Error()))
			return
		}
		if ledger != nil {
			if err := ledger.markPrepared(requestID); err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
		}
		result := jsoncompat.NewObject()
		result.Set("id", createdID)
		result.Set("host", "local")
		result.Set("agent", targetKind)
		result.Set("project", projectKey)
		result.Set("status", "prepared")
		result.Set("sent", false)
		result.Set("projectCreated", projectCreated)
		result.Set("state", "prepared")
		result.Set("catalog", h.migrationCatalog(target, session, cwd))
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}

	result := jsoncompat.NewObject()
	result.Set("id", createdID)
	result.Set("host", "local")
	result.Set("agent", targetKind)
	result.Set("project", projectKey)
	result.Set("status", "created")
	result.Set("sent", false)
	result.Set("projectCreated", projectCreated)
	result.Set("state", "created")

	if alreadySent {
		result.Set("status", "sent")
		result.Set("sent", true)
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}
	var message string
	switch {
	case savedMigration != nil && savedMigration.Message != "":
		// A deferred retry always sends the original snapshot, even when the
		// source queue or the requested scope has changed in the meantime.
		message = savedMigration.Message
		err = validateCompactionSnapshot(savedMigration)
	case operation == "compact" && scope == "main":
		envelope := newMigrationEnvelope(sourceLabel, title, stringField(view, "cwd"), uiLocale, scope, instructions)
		message, err = envelope.mainCompaction(view)
	default:
		message = migrationMessage(sourceLabel, view, uiLocale, scope, instructions)
	}
	if err != nil {
		h.fail(http.StatusConflict, errorBody(err.Error()))
		return
	}
	if ledger != nil {
		notice := migrationSourceNotice(uiLocale, operation, targetLabel, title, createdID)
		if err := ledger.setSourceNotice(requestID, threadID, notice, operation); err != nil {
			h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
			return
		}
		if err := ledger.setMessage(requestID, message); err != nil {
			h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
			return
		}
	}
	if ledger != nil && modelName != "" {
		if err := ledger.setSettings(requestID, modelName, effort); err != nil {
			h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
			return
		}
	}
	// Creation chooses the execution target; an unavailable desktop never
	// silently converts an existing migration to CLI execution.
	if target == nil && h.server.Creations.executionForTarget(createdID) == "cli" {
		h.server.Codex.RegisterCLI(createdID, cwd)
	}
	if target == nil && !h.server.Codex.IsCLI(createdID) {
		entryState := ""
		if ledger != nil {
			if entry := ledger.lookup(requestID); entry != nil {
				entryState = entry.State
			}
		}
		if entryState != "opened" {
			if err := codex.OpenInDesktop(createdID); err != nil {
				if ledger != nil {
					if saveErr := ledger.markWaiting(requestID, err.Error()); saveErr != nil {
						h.fail(http.StatusServiceUnavailable, errorBody(saveErr.Error()))
						return
					}
				}
				result.Set("warning", err.Error())
				result.Set("state", "waiting_for_target")
				h.output(http.StatusOK, result, contentTypeJSON, "")
				return
			}
			if ledger != nil {
				if err := ledger.markOpened(requestID); err != nil {
					h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
					return
				}
			}
			result.Set("state", "opening")
			result.Set("warning", "请等待桌面 App 接管此聊天")
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
		if session, watchErr := h.server.Codex.Watch(createdID, 1500*time.Millisecond); watchErr != nil || session == nil || h.server.Codex.Owner(session) == "" {
			warning := "请先在桌面 App 打开此聊天"
			if watchErr != nil {
				warning = watchErr.Error()
			}
			if ledger != nil {
				if err := ledger.markWaiting(requestID, warning); err != nil {
					h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
					return
				}
			}
			result.Set("warning", warning)
			result.Set("state", "waiting_for_target")
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
	}
	submissionID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("mobile-bridge:migrate:"+requestID)).String()
	sendErr := error(nil)
	dispatched := false
	if target != nil {
		session, openErr := target.Open(createdID, cwd, target.InitializeTimeout)
		if openErr != nil {
			sendErr = openErr
		} else {
			// A chosen model/effort that the agent rejects must stop the
			// migration: sending the transcript on the default model would
			// silently ignore the user's choice. The entry stays unsent, so
			// the phone can retry with other settings.
			if modelName != "" {
				if _, settingsErr := target.UpdateSettings(session, modelName, effort, nil); settingsErr != nil {
					h.fail(http.StatusConflict, errorBody(settingsErr.Error()))
					return
				}
			}
			if ledger != nil {
				claimed, err := ledger.beginDispatch(requestID)
				if err != nil {
					h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
					return
				}
				if !claimed {
					h.fail(http.StatusConflict, errorBody("迁移发送已开始，请在目标会话核实，避免重复发送"))
					return
				}
				defer ledger.finishDispatch(requestID)
			}
			dispatched = true
			sendErr = session.Prompt(message, 3600*time.Second)
		}
	} else {
		if modelName != "" {
			if _, settingsErr := h.server.Codex.UpdateSettings(createdID, modelName, effort, nil); settingsErr != nil {
				h.fail(http.StatusConflict, errorBody(settingsErr.Error()))
				return
			}
		}
		if ledger != nil {
			claimed, err := ledger.beginDispatch(requestID)
			if err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
			if !claimed {
				h.fail(http.StatusConflict, errorBody("迁移发送已开始，请在目标会话核实，避免重复发送"))
				return
			}
			defer ledger.finishDispatch(requestID)
		}
		dispatched = true
		_, sendErr = h.server.Codex.StartTurnWithOptions(createdID, submissionID, message, "send", "", nil, nil)
	}
	if sendErr != nil {
		if dispatched {
			h.fail(http.StatusConflict, errorBody("迁移发送结果尚不确定，请在目标会话核实，避免重复发送: "+sendErr.Error()))
			return
		}
		if ledger != nil {
			if err := ledger.markWaiting(requestID, sendErr.Error()); err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
		}
		result.Set("warning", sendErr.Error())
		result.Set("state", "waiting_for_target")
		h.output(http.StatusOK, result, contentTypeJSON, "")
		return
	}
	if ledger != nil {
		if err := ledger.markSent(requestID); err != nil {
			h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
			return
		}
	}
	result.Set("status", "sent")
	result.Set("sent", true)
	h.output(http.StatusOK, result, contentTypeJSON, "")
}

// migrationCatalog is the model catalog the phone offers in the settings
// step: the target session's advertised options for ACP agents, the
// thread-independent app-server list for Codex. A failed Codex listing
// degrades to an empty list plus catalogError, so the phone can still
// migrate on the target's defaults and say so.
func (h *handler) migrationCatalog(target *acpruntime.Manager, session *acpruntime.Session, cwd string) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	var catalog *jsoncompat.Object
	if target != nil {
		catalog = target.Catalog(session, "models", "", nil)
	} else {
		value, err := h.server.Codex.Catalog().Models(cwd, "", false)
		if err != nil {
			result.Set("models", &jsoncompat.Array{})
			result.Set("catalogError", err.Error())
			return result
		}
		catalog = value
	}
	for _, key := range []string{"models", "currentModel", "currentEffort", "modelError"} {
		if value, ok := catalog.Get(key); ok {
			result.Set(key, value)
		}
	}
	return result
}

func localCommandRecord(text string) bool {
	_, _, ok := textutil.ParseLocalCommand(text)
	return ok
}
