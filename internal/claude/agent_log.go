package claude

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// A sub-agent's steps are archived as JSONL next to the session. The phone
// reads them through the same chunked protocol as a command's output: offsets
// are byte positions in the file, the text is what those records say.

const (
	// agentLogChunk bounds the records one read folds, agentLogReach how far
	// the first read looks back when the latest records hold no readable text
	// (a screenshot alone can take megabytes).
	agentLogChunk = 1 << 20
	agentLogReach = 32 << 20
	// Each step stays short: this is a progress view, not the transcript.
	agentLogTextRunes    = 4000
	agentLogCommandRunes = 240
	agentLogOutputLines  = 6
	agentLogLineRunes    = 200
)

// readAgentLog returns one chunk of a sub-agent's steps as plain text, with
// the offset semantics of readTaskOutput.
func readAgentLog(source taskSource, taskID string, after int64) (*jsoncompat.Object, error) {
	result := jsoncompat.NewObject()
	result.Set("task", taskID)
	info, err := os.Lstat(source.path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, ErrTaskOutputUnknown
	}
	var file *os.File
	if err == nil {
		file, err = os.Open(source.path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		result.Set("gone", true)
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, stat) {
		return nil, ErrTaskOutputUnknown
	}
	size := stat.Size()
	tail := after < 0 || after > size
	start, text, next := after, "", after
	if tail {
		for window := int64(agentLogChunk); ; window *= 4 {
			start = max(0, size-window)
			if start, err = nextRecord(file, start); err != nil {
				return nil, err
			}
			if text, next, err = foldAgentLog(file, start, size, size, source.toolID); err != nil {
				return nil, err
			}
			if text != "" || start == 0 || window >= agentLogReach {
				break
			}
		}
	} else if text, next, err = foldAgentLog(file, start, size, start+agentLogChunk, source.toolID); err != nil {
		return nil, err
	}
	result.Set("text", text)
	result.Set("offset", jsoncompat.Num64(start))
	result.Set("next", jsoncompat.Num64(next))
	result.Set("size", jsoncompat.Num64(size))
	result.Set("clipped", tail && start > 0)
	// Without progress the rest is a record still being written.
	result.Set("more", next > start && next < size)
	return result, nil
}

// nextRecord returns the offset of the first whole record at or after start.
func nextRecord(file *os.File, start int64) (int64, error) {
	if start == 0 {
		return 0, nil
	}
	// Starting one byte early keeps a record that begins exactly at start.
	reader := bufio.NewReader(io.NewSectionReader(file, start-1, 1<<62))
	skipped, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	return start - 1 + int64(len(skipped)), nil
}

// foldAgentLog renders the whole records in [start, size), stopping once it
// passed until, and returns the offset after the last one it consumed.
func foldAgentLog(file *os.File, start, size, until int64, launchID string) (string, int64, error) {
	reader := bufio.NewReaderSize(io.NewSectionReader(file, start, size-start), 64<<10)
	var out strings.Builder
	next := start
	for next < until {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break // incomplete record: the next read starts on it
		}
		if err != nil {
			return "", start, err
		}
		next += int64(len(line))
		value, err := jsoncompat.Unmarshal(line)
		if err != nil {
			continue
		}
		if event, _ := value.(*jsoncompat.Object); event != nil {
			writeAgentStep(&out, event, launchID)
		}
	}
	return out.String(), next, nil
}

// writeAgentStep renders one transcript record: what the agent said, which
// tools it called, and the first lines each tool returned. The prompt is on
// the card already, and thinking is not part of the conversation.
func writeAgentStep(out *strings.Builder, event *jsoncompat.Object, launchID string) {
	message, _ := event.MustGet("message").(*jsoncompat.Object)
	if message == nil || jsoncompat.Truthy(event.MustGet("isMeta")) {
		return
	}
	blocks, _ := message.MustGet("content").(*jsoncompat.Array)
	if blocks == nil {
		return
	}
	kind, _ := event.MustGet("type").(string)
	cwd, _ := event.MustGet("cwd").(string)
	stamp := ""
	if at := eventTime(event); !at.IsZero() {
		stamp = at.Local().Format(time.TimeOnly) + " "
	}
	for _, item := range blocks.Items {
		block, _ := item.(*jsoncompat.Object)
		if block == nil {
			continue
		}
		blockType, _ := block.MustGet("type").(string)
		switch {
		case kind == "assistant" && blockType == "text":
			if text := strings.TrimSpace(acpview.Text(block)); text != "" {
				out.WriteString("\n" + stamp + clipRunes(text, agentLogTextRunes) + "\n")
			}
		case kind == "assistant" && (blockType == "tool_use" || blockType == "server_tool_use" || blockType == "mcp_tool_use"):
			if id, _ := block.MustGet("id").(string); id != "" && id == launchID {
				continue
			}
			out.WriteString("\n" + stamp + "▸ " + agentToolLabel(block, cwd) + "\n")
		case kind == "user" && blockType == "tool_result":
			if id, _ := block.MustGet("tool_use_id").(string); id != "" && id == launchID {
				continue
			}
			writeToolOutput(out, stripANSI(acpview.Text(block.MustGet("content"))), block.MustGet("is_error") == true)
		}
	}
}

func agentToolLabel(block *jsoncompat.Object, cwd string) string {
	name, _ := block.MustGet("name").(string)
	input, _ := block.MustGet("input").(*jsoncompat.Object)
	title, _ := claudeToolDisplay(name, block.MustGet("input"), cwd)
	title = clipRunes(strings.Join(strings.Fields(title), " "), agentLogCommandRunes)
	if input != nil && (name == "Bash" || name == "PowerShell") {
		if description, _ := input.MustGet("description").(string); strings.TrimSpace(description) != "" {
			return strings.TrimSpace(description) + "\n  $ " + title
		}
		return "$ " + title
	}
	return title
}

func writeToolOutput(out *strings.Builder, text string, failed bool) {
	lines := []string{}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			lines = append(lines, line)
		}
	}
	mark := "└ "
	if failed {
		mark = "✗ "
	}
	for index, line := range lines {
		if index == agentLogOutputLines {
			fmt.Fprintf(out, "    … +%d\n", len(lines)-index)
			break
		}
		if index > 0 {
			mark = "  "
		}
		out.WriteString("  " + mark + clipRunes(line, agentLogLineRunes) + "\n")
	}
}

func clipRunes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
