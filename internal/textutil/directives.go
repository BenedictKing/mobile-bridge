package textutil

import (
	"regexp"
	"slices"
	"strings"
)

// Assistant directives are the markers Codex and ZCode embed in replies, with
// the grammar of codex-rs/tui/src/assistant_directives.rs: one to three colons,
// a name, an optional label for codex-followup, then {key="value" key='value'
// key=bare}. web/markdown.js renders them in the browser; this file serves the
// gateway-side readers (artifact lookup, plain-text previews). Keep them in step.

// AssistantDirective is one parsed marker. Start is the offset of its first
// colon and End the offset just past its closing brace.
type AssistantDirective struct {
	Name  string
	Label string
	Attrs map[string]string
	Start int
	End   int
}

func isNameByte(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-'
}

func isLetter(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

// labelEnd returns the index of the ] that closes the follow-up label opening
// at text[from-1] == '[', or -1. Brackets nest, brackets inside a backtick run
// do not count and \] is literal. A backtick run still open at the end of the
// line is read again as a plain character, as Codex does; restarts bounds that.
func labelEnd(text string, from, restarts int) int {
	depth, code, codeStart := 1, 0, 0
	replay := func() int {
		if code > 0 && restarts > 0 {
			return labelEnd(text, codeStart, restarts-1)
		}
		return -1
	}
	for index := from; index < len(text); index++ {
		char := text[index]
		if char == '\n' || char == '\r' {
			return replay()
		}
		switch {
		case code > 0:
			if char != '`' {
				continue
			}
			run := 1
			for index+run < len(text) && text[index+run] == '`' {
				run++
			}
			if run == code {
				code = 0
			}
			index += run - 1
		case char == '\\' && index+1 < len(text):
			index++
		case char == '`':
			run := 1
			for index+run < len(text) && text[index+run] == '`' {
				run++
			}
			code, codeStart = run, index+run
			index += run - 1
		case char == '[':
			depth++
		case char == ']':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return replay()
}

// ScanAssistantDirective parses the directive that starts at text[at]: one to
// three colons, a name, then {key="value" key='value' key=bare}. Values never
// span lines; duplicate or empty keys and a missing closing brace do not parse.
// escaped selects the quoting convention: true reads \" as an escaped quote
// (review comments, follow-ups), false keeps backslashes literal (Git receipts
// and file paths, so cwd="C:\repo\" still closes).
func ScanAssistantDirective(text string, at int, escaped bool) (directive AssistantDirective, ok bool) {
	directive.Attrs = map[string]string{}
	space := func() {
		for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
			at++
		}
	}
	colons := 0
	for at < len(text) && text[at] == ':' {
		at++
		colons++
	}
	if colons < 1 || colons > 3 {
		return directive, false
	}
	directive.Start = at - colons
	start := at
	for at < len(text) && isNameByte(text[at]) {
		at++
	}
	directive.Name = text[start:at]
	if directive.Name == "" || !isLetter(directive.Name[0]) {
		return directive, false
	}
	if directive.Name == "codex-followup" && at < len(text) && text[at] == '[' {
		end := labelEnd(text, at+1, 8)
		if end < 0 {
			return directive, false
		}
		directive.Label = text[at+1 : end]
		at = end + 1
	}
	if at >= len(text) || text[at] != '{' {
		return directive, false
	}
	for at++; ; {
		space()
		if at >= len(text) {
			return directive, false
		}
		if text[at] == '}' {
			directive.End = at + 1
			return directive, true
		}
		start = at
		for at < len(text) && isNameByte(text[at]) {
			at++
		}
		key := text[start:at]
		_, duplicate := directive.Attrs[key]
		space()
		if key == "" || duplicate || at >= len(text) || text[at] != '=' {
			return directive, false
		}
		at++
		space()
		if at >= len(text) {
			return directive, false
		}
		if quote := text[at]; quote == '"' || quote == '\'' {
			at++
			var value strings.Builder
			for closed := false; !closed; {
				if at >= len(text) || text[at] == '\n' || text[at] == '\r' {
					return directive, false
				}
				switch char := text[at]; {
				case char == '\\' && escaped && at+1 < len(text) && text[at+1] == quote:
					value.WriteByte(quote)
					at += 2
				case char == quote:
					at++
					closed = true
				default:
					value.WriteByte(char)
					at++
				}
			}
			directive.Attrs[key] = value.String()
			continue
		}
		start = at
		for at < len(text) && !strings.ContainsRune(" \t}\n\r", rune(text[at])) {
			at++
		}
		if at == start {
			return directive, false
		}
		directive.Attrs[key] = text[start:at]
	}
}

// backslashEscaped reports whether the byte at is preceded by an odd number of
// backslashes, i.e. the colon there is escaped Markdown rather than a directive.
func backslashEscaped(text string, at int) bool {
	count := 0
	for at-count-1 >= 0 && text[at-count-1] == '\\' {
		count++
	}
	return count%2 == 1
}

// inCodeSpan reports whether offset falls inside a backtick code span of text.
func inCodeSpan(text string, offset int) bool {
	open := 0
	for at := 0; at < offset; {
		if text[at] != '`' {
			at++
			continue
		}
		run := 1
		for at+run < len(text) && text[at+run] == '`' {
			run++
		}
		if open == 0 {
			open = run
		} else if open == run {
			open = 0
		}
		at += run
	}
	return open > 0
}

// AssistantDirectives lists the directives whose name is one of names, in order.
// literalFirst picks the quoting convention tried first for each marker; the
// other is tried when the first does not parse. A colon run only matches at its
// first colon and an escaped \: is never a directive.
func AssistantDirectives(text string, literalFirst bool, names ...string) []AssistantDirective {
	found := []AssistantDirective{}
	for at := 0; at < len(text); at++ {
		if text[at] != ':' || at > 0 && (text[at-1] == ':' || backslashEscaped(text, at)) {
			continue
		}
		directive, ok := ScanAssistantDirective(text, at, !literalFirst)
		if !ok {
			directive, ok = ScanAssistantDirective(text, at, literalFirst)
		}
		if !ok || !slices.Contains(names, directive.Name) {
			continue
		}
		found = append(found, directive)
		at = directive.End - 1
	}
	return found
}

var locationSuffix = regexp.MustCompile(`:[0-9]+(?::[0-9]+)?(?:[-–][0-9]+(?::[0-9]+)?)?$`)

// StripSourceLocation removes the source location a citation path may end with
// (codex-rs/tui/src/markdown_render/local_links.rs): :line, :line:column,
// :start-end or :start:column-end:column.
func StripSourceLocation(path string) string {
	return locationSuffix.ReplaceAllString(path, "")
}

var (
	tagLine       = regexp.MustCompile(`^\[[^\]\n]*\][ \t]*$`)
	realtimeLine  = regexp.MustCompile(`^(?:\[[^\]\n]*\][ \t]*)?:{1,3}codex-realtime-inline\{\}[ \t]*$`)
	visualizeLine = regexp.MustCompile(`^\x{E200}visualize\x{E202}.*\x{E201}$`)
	remoteURL     = regexp.MustCompile(`^https?://\S+$`)
)

// fenceLine reports whether a line opens or closes a fenced code block and
// returns the fence state after it: "" outside, "`" or "~" inside.
func fenceLine(fence, trimmed string) (string, bool) {
	switch {
	case strings.HasPrefix(trimmed, "```") && (fence == "" || fence == "`"):
		if fence == "`" {
			return "", true
		}
		return "`", true
	case strings.HasPrefix(trimmed, "~~~") && (fence == "" || fence == "~"):
		if fence == "~" {
			return "", true
		}
		return "~", true
	}
	return fence, false
}

func leadingDirective(body string) (AssistantDirective, bool) {
	if !strings.HasPrefix(body, ":") {
		return AssistantDirective{}, false
	}
	directive, ok := ScanAssistantDirective(body, 0, true)
	if !ok {
		directive, ok = ScanAssistantDirective(body, 0, false)
	}
	if !ok || directive.Name != "code-comment" && directive.Name != "codex-inline-vis" {
		return AssistantDirective{}, false
	}
	return directive, true
}

// plainComment flattens a review comment the way the Codex terminal does:
// "title — file:start-end body".
func plainComment(directive AssistantDirective) string {
	location := directive.Attrs["file"]
	if start := directive.Attrs["start"]; start != "" {
		location += ":" + start
		if end := directive.Attrs["end"]; end != "" && end != start {
			location += "-" + end
		}
	}
	parts := []string{}
	for _, part := range []string{directive.Attrs["title"], location, directive.Attrs["body"]} {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " — ")
}

// citationName is what a file citation shows: the file name with its source
// location, or the URL itself.
func citationName(path string) string {
	if remoteURL.MatchString(path) {
		return path
	}
	location := strings.TrimPrefix(path, StripSourceLocation(path))
	leaf := path
	for _, segment := range strings.FieldsFunc(StripSourceLocation(path), func(char rune) bool { return char == '/' || char == '\\' }) {
		leaf = segment
	}
	return leaf + location
}

// stripReceipts removes the Git receipts of one line. A receipt that is closed
// but incomplete goes too; one whose braces never close, and anything inside
// inline code, stays.
func stripReceipts(line string) string {
	if !strings.Contains(line, "::git-") {
		return line
	}
	var out strings.Builder
	cursor := 0
	for cursor < len(line) {
		at := strings.Index(line[cursor:], "::git-")
		if at < 0 {
			break
		}
		at += cursor
		if inCodeSpan(line, at) {
			out.WriteString(line[cursor : at+len("::git-")])
			cursor = at + len("::git-")
			continue
		}
		out.WriteString(line[cursor:at])
		rest := line[at:]
		directive, ok := ScanAssistantDirective(rest, 0, false)
		open := strings.IndexByte(rest, '{')
		if !ok && (open < 0 || !strings.Contains(rest[open:], "}")) {
			out.WriteString(rest)
			return out.String()
		}
		if ok {
			cursor = at + directive.End
		} else {
			cursor = at + open + strings.Index(rest[open:], "}") + 1
		}
	}
	out.WriteString(line[cursor:])
	return out.String()
}

// The cua_repl completion marker: Codex's browser tool has the model send a
// message holding only ::browser-complete{title="…"} when a browser activity
// ends. It is process state, not a reply. web/markdown.js folds it into a
// one-line record; the gateway-side readers use these to keep the marker out of
// plain-text previews and transcripts. The line pattern matches web/markdown.js
// and web/timeline.js; keep the three in step.
var (
	browserNoticeLine  = regexp.MustCompile(`^[ \t]*:{1,3}browser-complete\{((?:[^"'\n}]|"[^"\n]*"|'[^'\n]*')*)\}[ \t]*\r?\n?$`)
	browserTitleQuoted = regexp.MustCompile(`title="((?:[^"\\]|\\.)*)"`)
	browserTitleSingle = regexp.MustCompile(`title='([^'\n]*)'`)
	browserTitleBare   = regexp.MustCompile(`title=([^\s}]+)`)
	backslashEscape    = regexp.MustCompile(`\\(.)`)
)

// browserNotice returns the headline when line is exactly one closed marker.
// Relays often label the marker final_answer, so the phase never decides here.
func browserNotice(line string) (string, bool) {
	groups := browserNoticeLine.FindStringSubmatch(line)
	if groups == nil {
		return "", false
	}
	for _, pattern := range []*regexp.Regexp{browserTitleQuoted, browserTitleSingle, browserTitleBare} {
		if group := pattern.FindStringSubmatch(groups[1]); group != nil {
			title := group[1]
			if pattern == browserTitleQuoted {
				title = backslashEscape.ReplaceAllStringFunc(title, func(match string) string {
					if match == `\n` {
						return "\n"
					}
					return match[1:]
				})
			}
			// A headline reads on one line; attribute values never hold real line breaks.
			return strings.Join(strings.Fields(title), " "), true
		}
	}
	return "", true
}

// BrowserNotice reports the headline of text that is exactly one cua_repl
// completion marker, ignoring the whitespace around it.
func BrowserNotice(text string) (string, bool) {
	return browserNotice(strings.TrimSpace(text))
}

// StripBrowserNotices removes the completion markers that take a whole line,
// outside fenced code. A marker that shares its line with other text stays.
func StripBrowserNotices(text string) string {
	if !strings.Contains(text, "browser-complete{") {
		return text
	}
	var out strings.Builder
	fence := ""
	for _, whole := range strings.SplitAfter(text, "\n") {
		if whole == "" {
			continue
		}
		next, isFence := fenceLine(fence, strings.TrimSpace(whole))
		if !isFence && next == "" {
			if _, notice := browserNotice(strings.TrimRight(whole, "\r\n")); notice {
				continue
			}
		}
		fence = next
		out.WriteString(whole)
	}
	return out.String()
}

// plainInline reduces the citations and follow-ups of one line. Citations
// prefer the literal quoting convention, follow-ups the escaped one, as in
// web/markdown.js.
func plainInline(line string) string {
	line = stripReceipts(line)
	directives := append(AssistantDirectives(line, true, "codex-file-citation", "zcode-file-citation"),
		AssistantDirectives(line, false, "codex-followup")...)
	slices.SortFunc(directives, func(left, right AssistantDirective) int { return left.Start - right.Start })
	var out strings.Builder
	last := 0
	for _, directive := range directives {
		if directive.Start < last {
			continue
		}
		var plain string
		switch directive.Name {
		case "codex-followup":
			if label := strings.TrimSpace(directive.Label); label != "" {
				plain = label
			}
		default:
			if path := directive.Attrs["path"]; path != "" {
				plain = citationName(path)
			}
		}
		if plain == "" {
			continue
		}
		out.WriteString(line[last:directive.Start])
		out.WriteString(plain)
		last = directive.End
	}
	if last == 0 {
		return line
	}
	out.WriteString(line[last:])
	return out.String()
}

var memoryCitationEntry = regexp.MustCompile(`^[^\r\n]+:[0-9]+(?:-[0-9]+)?\|note=\[[^\r\n]*\]$`)
var memoryRolloutID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)

// Codex 内容引用标记：\uE200 + 名字 + \uE202 + 载荷 + \uE201，联网搜索与查看图片的来源是
// cite，载荷为 turn…search…/view… 编号，多条以 \uE202 相连。三个码点都在私用区，字体里
// 没有字形；桌面端按 \uE200…\uE201 整体识别，原文不进可见文本，语法与此一致：起始与
// 结束之间不能有空白，名字不限。web/markdown.js 的 stripReferences 与此保持一致。
var (
	contentReference     = regexp.MustCompile(`\x{E200}[^\s\p{Z}\x{E200}\x{E201}]*\x{E201}`)
	contentReferenceTail = regexp.MustCompile(`\x{E200}[^\s\p{Z}\x{E200}\x{E201}]*$`)
)

// stripContentReferences removes the content references of one line outside
// inline code. tail lets an unterminated marker at the very end of the line go
// too: it is where a reply still streaming has stopped.
func stripContentReferences(line string, tail bool) string {
	if !strings.Contains(line, "\uE200") {
		return line
	}
	spans := contentReference.FindAllStringIndex(line, -1)
	if tail {
		spans = append(spans, contentReferenceTail.FindAllStringIndex(line, -1)...)
		slices.SortFunc(spans, func(left, right []int) int { return left[0] - right[0] })
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		if span[0] < last || inCodeSpan(line, span[0]) {
			continue
		}
		out.WriteString(line[last:span[0]])
		last = span[1]
	}
	if last == 0 {
		return line
	}
	out.WriteString(line[last:])
	return out.String()
}

// memoryCitationLength consumes only a complete, standalone citation block.
// See memoryCitationAt in web/markdown.js for the display parser.
func memoryCitationLength(lines []string) int {
	line := func(i int) string {
		if i >= len(lines) {
			return ""
		}
		return strings.TrimRight(lines[i], " \t\r\n")
	}
	if line(0) != "<oai-mem-citation>" || line(1) != "<citation_entries>" {
		return 0
	}
	i := 2
	for memoryCitationEntry.MatchString(line(i)) {
		i++
	}
	if i == 2 || line(i) != "</citation_entries>" {
		return 0
	}
	i++
	if line(i) == "<rollout_ids>" {
		i++
		for memoryRolloutID.MatchString(line(i)) {
			i++
		}
		if line(i) != "</rollout_ids>" {
			return 0
		}
		i++
	}
	if line(i) == "</oai-mem-citation>" {
		return i + 1
	}
	return 0
}

// PlainAssistantDirectives reduces the directives in a reply to what a reader
// sees, for plain-text previews: file citations become file names, follow-ups
// keep their label but never the prompt, review comments read as
// "title — location body", and Git receipts, visualization references, the
// voice marker, memory citations, browser completion markers and content
// references drop out. Fenced code, inline code and markers that do not parse
// stay as written; Markdown itself is left to the caller.
func PlainAssistantDirectives(text string) string {
	if !strings.Contains(text, ":") && !strings.Contains(text, "\uE200") {
		return text
	}
	var out strings.Builder
	fence, held := "", ""
	lines := strings.SplitAfter(text, "\n")
	for index := 0; index < len(lines); index++ {
		whole := lines[index]
		if whole == "" {
			continue
		}
		line := strings.TrimRight(whole, "\r\n")
		next, isFence := fenceLine(fence, strings.TrimSpace(line))
		if isFence || next != "" {
			fence = next
			out.WriteString(whole)
			continue
		}
		// The voice marker ([tag] + ::codex-realtime-inline{}) introduces a
		// voice message; only what follows it is meant to be read.
		if index == 0 && tagLine.MatchString(line) && strings.HasSuffix(whole, "\n") {
			held = whole
			continue
		}
		if (index == 0 || index == 1 && held != "") && realtimeLine.MatchString(line) && strings.HasSuffix(whole, "\n") {
			held = ""
			continue
		}
		out.WriteString(held)
		held = ""
		if strings.HasPrefix(line, "<oai-mem-citation>") {
			if count := memoryCitationLength(lines[index:]); count != 0 {
				index += count - 1
				continue
			}
		}
		if _, notice := browserNotice(line); notice {
			continue
		}
		if visualizeLine.MatchString(strings.TrimSpace(line)) {
			continue
		}
		body := strings.TrimLeft(line, " \t")
		indent := line[:len(line)-len(body)]
		if directive, ok := leadingDirective(body); ok {
			rest := body[directive.End:]
			switch directive.Name {
			case "codex-inline-vis":
				if strings.TrimSpace(rest) == "" {
					continue
				}
			case "code-comment":
				if directive.Attrs["title"] != "" || directive.Attrs["body"] != "" {
					out.WriteString(plainComment(directive))
					body = rest
				}
			}
		}
		// The last line is the one a reply still streaming stops at; text that
		// ends with a newline has an empty final element, which never gets here.
		out.WriteString(stripContentReferences(plainInline(indent+body), index == len(lines)-1))
		out.WriteString(whole[len(line):])
	}
	out.WriteString(held)
	return out.String()
}
