package dsh

// DSH names its tools in snake_case (bash, read, edit, apply_patch…). The
// phone renders tool rows by ACP tool kind — execute rows get the command
// card and exit badge, read/edit rows a short file target, edits a per-file
// change card — so a transcript row carrying only the raw tool name and the
// argument JSON fell back to a bare "bash" line. decorateTool gives each
// call the same title/toolKind/changes shape the other agents' rebuilt
// histories carry.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const questionToolTitle = "AskUserQuestion"

// decorateTool fills title, toolKind, text and file changes for one call.
func decorateTool(row *jsoncompat.Object, name string, input any, cwd string) {
	fields, _ := input.(*jsoncompat.Object)
	text := func(key string) string {
		if fields == nil {
			return ""
		}
		value, _ := fields.MustGet(key).(string)
		return strings.TrimSpace(value)
	}
	path := func(key string) string {
		return displayPath(text(key), cwd)
	}
	title, kind, body := name, "", acpview.CommandSummary(input)
	switch name {
	case "bash", "shell":
		kind = "execute"
		body = text("command")
		// The app's own one-line description reads better than the command;
		// the frontend falls back to the command name when it is missing.
		title = text("description")
		if title == "" {
			title = "bash"
		}
	case "read", "read_image":
		kind = "read"
		title = "Read"
		if file := path("file_path"); file != "" {
			title += " " + file + readRange(fields)
		}
	case "write":
		kind = "edit"
		title = "Write"
		if file := path("file_path"); file != "" {
			title += " " + file
		}
		if file := text("file_path"); file != "" {
			content, _ := fields.MustGet("content").(string)
			addChange(row, file, map[string]string{"newText": content})
		}
	case "edit":
		kind = "edit"
		title = "Edit"
		if file := path("file_path"); file != "" {
			title += " " + file
		}
		if file := text("file_path"); file != "" {
			oldText, _ := fields.MustGet("old_string").(string)
			newText, _ := fields.MustGet("new_string").(string)
			addChange(row, file, map[string]string{"oldText": oldText, "newText": newText})
		}
	case "apply_patch":
		kind = "edit"
		patch := text("input")
		if patch == "" {
			patch, _ = input.(string)
		}
		files := patchFiles(patch)
		paths := make([]string, 0, len(files))
		for _, file := range files {
			paths = append(paths, displayPath(file.path, cwd))
			addChange(row, file.path, map[string]string{"diff": file.diff})
		}
		switch len(paths) {
		case 0:
			title = "Edit"
		case 1:
			title = "Edit " + paths[0]
		default:
			title = fmt.Sprintf("Edit %d files", len(paths))
		}
		if len(paths) > 0 {
			body = strings.Join(paths, "\n")
		}
	case "grep":
		kind = "search"
		title = "grep"
		if pattern := text("pattern"); pattern != "" {
			title += fmt.Sprintf(" %q", pattern)
		}
		if dir := text("path"); dir != "" {
			title += " " + displayPath(dir, cwd)
		}
	case "glob":
		kind = "search"
		title = "Find"
		if dir := text("path"); dir != "" {
			title += " " + displayPath(dir, cwd)
		}
		if pattern := text("pattern"); pattern != "" {
			title += " " + pattern
		}
	case "web_fetch":
		kind = "fetch"
		title = "Fetch"
		if url := text("url"); url != "" {
			title += " " + url
		}
	case "web_search":
		kind = "fetch"
		title = "Web search"
		if queries := stringList(fields, "queries"); len(queries) > 0 {
			title = fmt.Sprintf("Search %q", queries[0])
			body = strings.Join(queries, "\n")
		} else if query := text("query"); query != "" {
			title = fmt.Sprintf("Search %q", query)
		}
	case "subagent":
		metadata := acpview.SubagentMeta(input, "Agent")
		for _, key := range metadata.Keys() {
			value, _ := metadata.Get(key)
			row.Set(key, value)
		}
		kind = "think"
		if description := text("description"); description != "" {
			title = description
		}
		if prompt := text("prompt"); prompt != "" {
			body = prompt
			if text("description") != "" {
				row.Set("kind", "subagent")
			}
		}
	case "ask_user_question":
		title = questionToolTitle
		if summary := acpview.QuestionSummary(input); summary != "" {
			body = summary
		}
	}
	row.Set("title", title)
	if kind != "" {
		row.Set("toolKind", kind)
	}
	row.Set("text", body)
}

// decorateResult adjusts a finished call's output for the tool it came from.
// DSH ends a failed command's output with "[exit code: N]" yet keeps isError
// false, so without this a failing command looked successful.
func decorateResult(row *jsoncompat.Object, name string, input any, output string) string {
	switch name {
	case "bash", "shell":
		if code, rest, ok := exitCodeSuffix(output); ok {
			row.Set("exitCode", jsoncompat.Num(code))
			return rest
		}
		if row.MustGet("status") != "failed" {
			row.Set("exitCode", jsoncompat.Num(0))
		}
	case "ask_user_question":
		if answers := questionAnswers(input, output); answers != "" {
			return answers
		}
	}
	return output
}

// DSH appends the marker as the output's last line, after stdout and the
// "[stderr]" section.
var exitCodeLine = regexp.MustCompile(`(?:^|\n)\[exit code: (-?\d+)\]\s*$`)

func exitCodeSuffix(output string) (int, string, bool) {
	match := exitCodeLine.FindStringSubmatchIndex(output)
	if match == nil {
		return 0, output, false
	}
	code, err := strconv.Atoi(output[match[2]:match[3]])
	if err != nil {
		return 0, output, false
	}
	return code, output[:match[0]], true
}

// questionAnswers renders DSH's {"answers":[{id, selected:[…]}]} result as the
// same "→ answer" lines the other agents' question cards show.
func questionAnswers(input any, output string) string {
	parsed, err := jsoncompat.Unmarshal([]byte(strings.TrimSpace(output)))
	if err != nil {
		return ""
	}
	root, _ := parsed.(*jsoncompat.Object)
	if root == nil {
		return ""
	}
	answers, _ := root.MustGet("answers").(*jsoncompat.Array)
	headers := map[string]string{}
	if fields, _ := input.(*jsoncompat.Object); fields != nil {
		questions, _ := fields.MustGet("questions").(*jsoncompat.Array)
		for _, item := range arrItems(questions) {
			question, _ := item.(*jsoncompat.Object)
			if question == nil {
				continue
			}
			id, _ := question.MustGet("id").(string)
			header, _ := question.MustGet("header").(string)
			headers[id] = strings.TrimSpace(header)
		}
	}
	lines := []string{}
	for _, item := range arrItems(answers) {
		answer, _ := item.(*jsoncompat.Object)
		if answer == nil {
			continue
		}
		selected := stringList(answer, "selected")
		if other, _ := answer.MustGet("other").(string); strings.TrimSpace(other) != "" {
			selected = append(selected, strings.TrimSpace(other))
		}
		if len(selected) == 0 {
			continue
		}
		id, _ := answer.MustGet("id").(string)
		line := "→ " + strings.Join(selected, "、")
		if header := headers[id]; header != "" && len(arrItems(answers)) > 1 {
			line = header + " " + line
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func readRange(fields *jsoncompat.Object) string {
	if fields == nil {
		return ""
	}
	offset, hasOffset := intField(fields, "offset")
	if limit, ok := intField(fields, "limit"); ok && limit > 0 {
		if !hasOffset || offset <= 0 {
			offset = 1
		}
		return fmt.Sprintf(" (%d - %d)", offset, offset+limit-1)
	}
	if hasOffset && offset > 1 {
		return fmt.Sprintf(" (from line %d)", offset)
	}
	return ""
}

func intField(fields *jsoncompat.Object, key string) (int64, bool) {
	value, ok := fields.MustGet(key).(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := value.Int64()
	return parsed, err == nil
}

func stringList(fields *jsoncompat.Object, key string) []string {
	if fields == nil {
		return nil
	}
	list, _ := fields.MustGet(key).(*jsoncompat.Array)
	values := []string{}
	for _, item := range arrItems(list) {
		if value, _ := item.(string); strings.TrimSpace(value) != "" {
			values = append(values, strings.TrimSpace(value))
		}
	}
	return values
}

// addChange appends a per-file change entry (path plus oldText/newText or a
// unified diff) for the phone's change cards.
func addChange(row *jsoncompat.Object, path string, fields map[string]string) {
	changes, _ := row.MustGet("changes").(*jsoncompat.Array)
	if changes == nil {
		changes = &jsoncompat.Array{}
		row.Set("changes", changes)
	}
	entry := jsoncompat.NewObject()
	entry.Set("path", path)
	for _, key := range [...]string{"oldText", "newText", "diff"} {
		if value, ok := fields[key]; ok {
			entry.Set(key, value)
		}
	}
	changes.Items = append(changes.Items, entry)
}

type patchFile struct {
	path  string
	added bool
	diff  string
}

// patchFiles splits a Codex-style apply_patch envelope into per-file hunks.
// Its hunk lines already use unified-diff prefixes ("@@", "-", "+", " "), so
// each file's body is usable as the change card's diff text as is; a new
// file gets a numbered header so its lines count from 1.
func patchFiles(patch string) []patchFile {
	files := []patchFile{}
	var current *patchFile
	var body []string
	flush := func() {
		if current != nil {
			if current.added && len(body) > 0 {
				body = append([]string{fmt.Sprintf("@@ -0,0 +1,%d @@", len(body))}, body...)
			}
			current.diff = strings.Join(body, "\n")
			files = append(files, *current)
		}
		current, body = nil, nil
	}
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		header, added := "", false
		for _, prefix := range [...]string{"*** Update File: ", "*** Add File: ", "*** Delete File: "} {
			if strings.HasPrefix(line, prefix) {
				header = strings.TrimSpace(strings.TrimPrefix(line, prefix))
				added = prefix == "*** Add File: "
				break
			}
		}
		switch {
		case header != "":
			flush()
			current = &patchFile{path: header, added: added}
		case strings.HasPrefix(line, "*** Move to: "):
			if current != nil {
				if target := strings.TrimSpace(strings.TrimPrefix(line, "*** Move to: ")); target != "" {
					current.path = target
				}
			}
		case strings.HasPrefix(line, "*** "):
			// Begin/End Patch and End of File markers carry no diff content.
		default:
			if current != nil {
				body = append(body, line)
			}
		}
	}
	flush()
	return files
}

// displayPath shows paths inside the session's working directory relative to
// it; everything else stays as written.
func displayPath(file, cwd string) string {
	if file == "" || cwd == "" || !filepath.IsAbs(file) {
		return file
	}
	base, target := filepath.Clean(cwd), filepath.Clean(file)
	if target == base {
		return "."
	}
	if strings.HasPrefix(target, base+string(filepath.Separator)) {
		return strings.TrimPrefix(target, base+string(filepath.Separator))
	}
	return file
}
