package claude

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// claudeToolDisplay mirrors the title and ACP kind claude-agent-acp reports for
// a live tool call (dist/tool-calls/reporters), so a conversation rebuilt from
// the transcript after a restart renders like it did while running: Bash rows
// stay command cards with their exit badge, Read/Edit keep the file target.
// Tools the adapter reports generically keep their own name and no kind.
func claudeToolDisplay(name string, input any, cwd string) (string, string) {
	fields, _ := input.(*jsoncompat.Object)
	text := func(key string) string {
		if fields == nil {
			return ""
		}
		value, _ := fields.MustGet(key).(string)
		return strings.TrimSpace(value)
	}
	number := func(key string) (int64, bool) {
		if fields == nil {
			return 0, false
		}
		value, ok := fields.MustGet(key).(json.Number)
		if !ok {
			return 0, false
		}
		parsed, err := value.Int64()
		return parsed, err == nil
	}
	path := func(key, fallback string) string {
		file := text(key)
		if file == "" {
			return fallback
		}
		return displayPath(file, cwd)
	}
	switch name {
	case "Bash", "PowerShell":
		if command := text("command"); command != "" {
			return command, "execute"
		}
		return "Terminal", "execute"
	case "Read":
		suffix := ""
		offset, hasOffset := number("offset")
		if limit, ok := number("limit"); ok && limit > 0 {
			if !hasOffset {
				offset = 1
			}
			suffix = fmt.Sprintf(" (%d - %d)", offset, offset+limit-1)
		} else if hasOffset && offset != 0 {
			suffix = fmt.Sprintf(" (from line %d)", offset)
		}
		return "Read " + path("file_path", "File") + suffix, "read"
	case "Write":
		if file := path("file_path", ""); file != "" {
			return "Write " + file, "edit"
		}
		return "Write", "edit"
	case "Edit", "MultiEdit":
		if file := path("file_path", ""); file != "" {
			return "Edit " + file, "edit"
		}
		return "Edit", "edit"
	case "NotebookEdit":
		if file := path("notebook_path", ""); file != "" {
			return "Edit notebook " + file, "edit"
		}
		return "Edit notebook", "edit"
	case "Glob":
		label := "Find"
		if dir := text("path"); dir != "" {
			label += " " + dir
		}
		if pattern := text("pattern"); pattern != "" {
			label += " " + pattern
		}
		return label, "search"
	case "Grep":
		label := "grep"
		if pattern := text("pattern"); pattern != "" {
			label += fmt.Sprintf(" %q", pattern)
		}
		if dir := text("path"); dir != "" {
			label += " " + dir
		}
		return label, "search"
	case "WebFetch":
		if url := text("url"); url != "" {
			return "Fetch " + url, "fetch"
		}
		return "Fetch", "fetch"
	case "WebSearch":
		if query := text("query"); query != "" {
			return fmt.Sprintf("Search %q", query), "fetch"
		}
		return "Web search", "fetch"
	case "Agent", "Task":
		if description := text("description"); description != "" {
			return description, "think"
		}
		return "Task", "think"
	}
	return name, ""
}

// displayPath matches the adapter's toDisplayPath: paths inside the working
// directory are shown relative to it, everything else stays absolute.
func displayPath(file, cwd string) string {
	if cwd == "" {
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
