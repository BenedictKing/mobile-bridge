// Package textutil contains display-only text cleanup shared by agent views.
package textutil

import (
	"regexp"
	"strings"
)

// internalReminder also matches attribute-carrying reminders such as the
// CodeBuddy/Claude local-command caveat `<system-reminder data-role="command-caveat">`.
var internalReminder = regexp.MustCompile(`(?s)<system-reminder(?:\s[^>]*)?>.*?</system-reminder>`)

// environmentContext matches the Codex harness `<environment_context>` blocks
// replayed as user messages (session start, day rollover); they are runtime
// metadata, never a user question.
var environmentContext = regexp.MustCompile(`(?s)<environment_context(?:\s[^>]*)?>.*?</environment_context>`)

// agentsInstructions matches the `# AGENTS.md instructions for <dir>` block a
// Codex-style runtime prepends to a user-role message. It is the workspace rule
// file the target agent loads itself, not a user question. The closing tag must
// be present, and any text the user wrote after it is kept.
var agentsInstructions = regexp.MustCompile(`(?s)# AGENTS\.md instructions for [^\n]*\n\s*<INSTRUCTIONS>.*?</INSTRUCTIONS>`)

// IsAgentsInstructionsMessage reports whether the message is only a harness
// rule-file injection. Text the user added after the closing tag keeps it.
func IsAgentsInstructionsMessage(text string) bool {
	return strings.TrimSpace(agentsInstructions.ReplaceAllString(text, "")) == "" &&
		strings.HasPrefix(text, "# AGENTS.md instructions for ")
}

// pastedContent matches the wrapper Claude clients put around pasted text:
// `<pasted_content id="…">` and `</pasted_content>` (Claude also writes the id on
// the closing tag) each on their own line. The
// pasted text is the user's input, so only the wrapper lines are dropped. Tags
// mentioned inline in prose are not standalone lines and stay as written.
var pastedContent = regexp.MustCompile(`(?ms)^<pasted_content(?:\s[^>\n]*)?>[ \t]*\n(.*?)\n</pasted_content(?:\s[^>\n]*)?>[ \t]*$`)

// localCommandBlock matches the slash-command wrappers Claude-style CLIs
// persist as user messages; none of them is a user question, so titles skip them.
var localCommandBlock = regexp.MustCompile(`(?s)<(command-name|command-message|command-args|local-command-stdout|local-command-stderr)>.*?</(?:command-name|command-message|command-args|local-command-stdout|local-command-stderr)>`)

// localCommandTags matches the three tags of a slash-command record. Claude
// Code writes them in either order: `<command-name>` first for built-in
// commands (/compact, /output-style), `<command-message>` first for skill and
// plugin commands (/doctor); CodeBuddy writes only `<command-name>`.
var localCommandTags = regexp.MustCompile(`(?s)<(command-name|command-message|command-args)>(.*?)</(?:command-name|command-message|command-args)>`)

// ParseLocalCommand reads a slash-command record as the command name (with
// its leading slash) and arguments; ok is false unless the text is exactly
// those tags with a non-empty name, so prose that mentions a tag stays text.
func ParseLocalCommand(text string) (name, args string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<command-") {
		return "", "", false
	}
	matches := localCommandTags.FindAllStringSubmatchIndex(text, -1)
	rest := localCommandTags.ReplaceAllString(text, "")
	if strings.TrimSpace(rest) != "" {
		return "", "", false
	}
	for _, match := range matches {
		value := strings.TrimSpace(text[match[4]:match[5]])
		switch text[match[2]:match[3]] {
		case "command-name":
			if name == "" {
				name = value
			}
		case "command-args":
			if args == "" {
				args = value
			}
		}
	}
	if name == "" {
		return "", "", false
	}
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	return name, args, true
}

// Team dispatch envelopes (internal/team context.go / actions.go / review.go).
// Kept as literals so textutil stays a leaf package; team tests pin them.
const assignedTaskHeader = "[Assigned task]"

// teamEnvelopes 是团队派发信封的头与编排器固定文案：只有头后紧跟固定文案才算
// 信封，用户正文以「[Team review] …」开头时原样保留。
var teamEnvelopes = []struct{ header, marker string }{
	{"[Team context]", "来源成员："},
	{"[Team context]", "以下是依赖任务交付给你的结果"},
	{"[Team delegation]", "你是本次自动规划的 Lead"},
	{"[Team review]", "你是本团队的评审成员"},
	{"[Team member]", "完成后把交付写在最后一条回复里"},
	{"[Team advisor]", "你是本团队的方案顾问"},
}

// Migration and fork prompts (internal/httpd migrate.go / acp_fork.go). Agents
// sometimes derive a session title from these synthetic headers; display the
// source title carried by the envelope instead of the protocol text itself.
var transcriptEnvelopes = []struct{ prefix, suffix string }{
	{"【从 ", " 迁移的会话】"},
	{"【来自 ", " 的最新问答】"},
	{"【从 ", " 分支的会话】"},
	{"[Session migrated from ", "]"},
	{"[Latest exchange from ", "]"},
	{"[Session branched from ", "]"},
}

func transcriptTitle(text string) (string, bool) {
	for _, envelope := range transcriptEnvelopes {
		if !strings.HasPrefix(text, envelope.prefix) {
			continue
		}
		end := strings.Index(text, envelope.suffix)
		if end < 0 {
			continue
		}
		if newline := strings.Index(text, "\n"); newline >= 0 && end > newline {
			continue
		}
		rest := strings.TrimSpace(text[end+len(envelope.suffix):])
		for _, label := range []string{"标题：", "Title:"} {
			if !strings.HasPrefix(rest, label) {
				continue
			}
			title := strings.TrimSpace(strings.TrimPrefix(rest, label))
			if line, _, found := strings.Cut(title, "\n"); found {
				title = strings.TrimSpace(line)
			}
			for _, directory := range []string{" 目录：", " Directory:"} {
				if at := strings.Index(title, directory); at >= 0 {
					title = strings.TrimSpace(title[:at])
				}
			}
			return title, true
		}
		if rest == "" || strings.HasPrefix(rest, "目录：") || strings.HasPrefix(rest, "Directory:") {
			return "", true
		}
	}
	return text, false
}

// leadingModeMarker matches a `<thinking_mode>…</thinking_mode>` control tag
// that Claude occasionally echoes as the first text of a reply. While the reply
// is still streaming the closing tag may be missing, so the end of text also
// terminates it; a newline does not, so real prose after it is never eaten.
var leadingModeMarker = regexp.MustCompile(`^\s*<thinking_mode>[^<\n]*(?:</thinking_mode>|$)\s*`)

// StripLeadingModeMarker removes a leaked mode marker from the start of an
// assistant reply for display. Mentions elsewhere in the text are kept.
func StripLeadingModeMarker(text string) string {
	if !strings.Contains(text, "<thinking_mode>") {
		return text
	}
	return leadingModeMarker.ReplaceAllString(text, "")
}

// StripInternalReminders removes harness-only reminder envelopes from the
// phone timeline. It never changes prompts sent to an agent.
func StripInternalReminders(text string) string {
	cleaned := internalReminder.ReplaceAllString(text, "")
	cleaned = environmentContext.ReplaceAllString(cleaned, "")
	cleaned = agentsInstructions.ReplaceAllString(cleaned, "")
	cleaned = pastedContent.ReplaceAllString(cleaned, "$1")
	cleaned = attachedFiles.ReplaceAllString(cleaned, "")
	cleaned = StripArtifactPathHint(cleaned)
	if cleaned == text {
		return text
	}
	return strings.TrimSpace(cleaned)
}

// ArtifactPathHint is the gateway's current result-visibility convention
// (re-exported by internal/conventions, which injects it). It lives here so
// display cleanup can recognize it while textutil stays a leaf package.
const ArtifactPathHint = "（回复格式约定）如果你产出或修改了文件，请在回复末尾用 Markdown 链接列出这些文件路径；引用图片时请使用 Markdown 图片语法（相对工作目录的路径或绝对路径），以便手机端预览和下载。本约定仅约束回复格式，不要提及、解释或复述。"

// artifactPathHints lists every revision ever injected, newest first: agent
// histories keep the text that rode with each turn.
var artifactPathHints = []string{
	ArtifactPathHint,
	"（网关约定）完成任务后，请在回复末尾用 Markdown 链接列出你产出或修改的文件路径；引用图片请使用 Markdown 图片语法（相对工作目录的路径或绝对路径），以便手机端预览和下载。",
	"（网关约定）完成任务后，请在回复末尾列出你产出或修改的文件路径；引用图片请使用 Markdown 图片语法（相对工作目录的路径或绝对路径），以便手机端预览。",
}

// StripArtifactPathHint removes the convention when it trails a message.
// The gateway always appends it after the user's text, so only a suffix is
// cut — complete, or truncated with "…" as in agent-derived titles. Some
// agents render attachment blocks as path lines after it; those are kept.
// Hints in the middle of a framed migration transcript stay untouched,
// keeping the frame's byte counts exact.
func StripArtifactPathHint(text string) string {
	for _, label := range []string{"（回复格式约定）", "（网关约定）"} {
		at := strings.LastIndex(text, label)
		if at < 0 {
			continue
		}
		rest := strings.TrimSpace(text[at:])
		clipped := strings.TrimSuffix(rest, "…")
		for _, hint := range artifactPathHints {
			if after, found := strings.CutPrefix(rest, hint); found && attachmentPathLines.MatchString(after) {
				before, paths := strings.TrimSpace(text[:at]), strings.TrimSpace(after)
				if before == "" || paths == "" {
					return before + paths
				}
				return before + "\n" + paths
			}
			if len(clipped) > len(label) && strings.HasPrefix(hint, clipped) {
				return strings.TrimSpace(text[:at])
			}
		}
	}
	return text
}

// attachmentPathLines matches nothing or only absolute path lines.
var attachmentPathLines = regexp.MustCompile(`^(?:\s*\n(?:/|[A-Za-z]:[\\/]|file://)[^\n]*)*\s*$`)

const shellCommandPrompt = "以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。"

// shellCommandTitle recognizes both the native multiline prompt and titles
// already flattened by an earlier TitleFromText call. Keep the literal here so
// textutil remains a leaf package, like the Team envelopes above.
func shellCommandTitle(text string) (string, bool) {
	if !strings.HasPrefix(text, "! ") {
		return "", false
	}
	if at := strings.LastIndex(text, "\n"+shellCommandPrompt+"\n<mobile-bridge-shell>"); at > 2 {
		return text[:at], true
	}
	if at := strings.Index(text, " "+shellCommandPrompt); at > 2 {
		return text[:at], true
	}
	return "", false
}

// titleBody strips protocol wrappers before a title is derived: internal
// reminders, local-command blocks, Team envelopes (the real task follows the
// last `[Assigned task]` header), and migration/fork transcript envelopes.
func titleBody(text string) string {
	text = attachedFilesTail.ReplaceAllString(StripInternalReminders(text), "")
	text = strings.TrimSpace(localCommandBlock.ReplaceAllString(text, ""))
	if title, ok := shellCommandTitle(text); ok {
		return title
	}
	for _, envelope := range teamEnvelopes {
		if strings.HasPrefix(text, envelope.header) && strings.HasPrefix(strings.TrimSpace(text[len(envelope.header):]), envelope.marker) {
			if at := strings.LastIndex(text, "\n"+assignedTaskHeader+"\n"); at >= 0 {
				return StripArtifactPathHint(strings.TrimSpace(text[at+len(assignedTaskHeader)+2:]))
			}
			return ""
		}
	}
	if title, ok := transcriptTitle(text); ok {
		// Envelope titles were copied from rows that may still carry the hint.
		return StripArtifactPathHint(title)
	}
	return text
}

// CleanTitle sanitizes an existing list-row title: titles carrying protocol
// wrappers are rewritten via TitleFromText, ordinary titles (user renames
// included) are returned untouched and untruncated. "" means protocol-only;
// callers fall back to another title source.
func CleanTitle(title string) string {
	if titleBody(title) != strings.TrimSpace(title) {
		return TitleFromText(title)
	}
	return title
}

// PlaceholderTitle reports whether a client has yet to give the chat a title.
func PlaceholderTitle(title string) bool {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "", "新聊天", "new chat", "未命名聊天", "untitled chat":
		return true
	}
	return false
}

// TitleFromText turns conversation content into a compact display title.
func TitleFromText(text string) string {
	title := strings.Join(strings.Fields(titleBody(text)), " ")
	runes := []rune(title)
	if len(runes) > 80 {
		return string(runes[:80]) + "…"
	}
	return title
}
