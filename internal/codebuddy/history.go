package codebuddy

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

const (
	historyMaxBytes     = 256 << 20
	historyMaxLineBytes = 16 << 20
	historyStaleAfter   = 15 * time.Minute
)

type historyReader struct {
	index      *transcriptIndex
	mu         sync.Mutex
	signatures map[string]string
	pending    map[string]bool
}

// TranscriptReader loads CodeBuddy's message transcripts without starting the
// CLI. Newer meta-only copies never hide a copy that contains real turns.
//
// Deprecated: use NewTranscriptReader to also obtain Reset for NativeReset wiring.
func TranscriptReader(home string) func(string) (*acpview.NativeSnapshot, error) {
	return NewTranscriptReader(home).load
}

// NewTranscriptReader returns a reader whose Load and Reset methods can be
// wired to manager.NativeTranscript and manager.NativeReset respectively.
func NewTranscriptReader(home string) *historyReader {
	return &historyReader{index: &transcriptIndex{roots: Roots(home)},
		signatures: map[string]string{}, pending: map[string]bool{}}
}

// Load is the exported entry point for manager.NativeTranscript / manager.Native.
func (r *historyReader) Load(sessionID string) (*acpview.NativeSnapshot, error) {
	return r.load(sessionID)
}

// Reset clears the per-session signature cache so the next Load re-reads the
// file unconditionally. Required for manager.NativeReset: without it a session
// removed from m.sessions by the idle sweeper will return nil on re-open.
func (r *historyReader) Reset(sessionID string) {
	r.mu.Lock()
	delete(r.signatures, sessionID)
	delete(r.pending, sessionID)
	r.mu.Unlock()
}

func (r *historyReader) load(sessionID string) (*acpview.NativeSnapshot, error) {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return nil, nil
	}
	paths := r.index.resolve(sessionID)
	sort.SliceStable(paths, func(i, j int) bool {
		left, leftErr := os.Stat(paths[i])
		right, rightErr := os.Stat(paths[j])
		if leftErr != nil || rightErr != nil {
			return rightErr != nil
		}
		return left.ModTime().After(right.ModTime())
	})
	var selected *acpview.NativeSnapshot
	var selectedSignature string
	var selectedPending bool
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		signature := path + "|" + jsoncompat.PyStr(info.Size()) + "|" + jsoncompat.PyStr(info.ModTime().UnixMilli())
		r.mu.Lock()
		previous := r.signatures[sessionID]
		pending := r.pending[sessionID]
		r.mu.Unlock()
		if previous == signature && !pending {
			return nil, nil
		}
		stale := previous == signature && pending && time.Since(info.ModTime()) >= historyStaleAfter
		snapshot, err := readHistory(path, stale)
		if err != nil || snapshot == nil {
			continue
		}
		selected = snapshot
		selectedSignature = signature
		selectedPending = snapshot.LastTurnInProgress()
	}
	if selected == nil {
		return nil, nil
	}
	r.mu.Lock()
	r.signatures[sessionID] = selectedSignature
	r.pending[sessionID] = selectedPending
	r.mu.Unlock()
	return selected, nil
}

func readHistory(path string, stale bool) (*acpview.NativeSnapshot, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer file.Close()
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	builder := acpview.NewNativeBuilder(sessionID)
	// contextUsed is the prompt the last model request sent — the figure the
	// CLI's usage_update reports. The window is not in the transcript.
	contextUsed := int64(-1)
	scanner := bufio.NewScanner(io.LimitReader(file, historyMaxBytes))
	scanner.Buffer(make([]byte, 0, 64<<10), historyMaxLineBytes)
	for scanner.Scan() {
		value, err := jsoncompat.Unmarshal(scanner.Bytes())
		if err != nil {
			continue
		}
		event, _ := value.(*jsoncompat.Object)
		if event == nil {
			continue
		}
		if provider, _ := event.MustGet("providerData").(*jsoncompat.Object); provider != nil {
			usage, _ := provider.MustGet("rawUsage").(*jsoncompat.Object)
			if prompt, ok := acpview.NumberSum(usage, "prompt_tokens"); ok {
				contextUsed = prompt
			}
		}
		kind, _ := event.MustGet("type").(string)
		if kind == "ai-title" {
			if title, _ := event.MustGet("aiTitle").(string); title != "" {
				builder.SetTitle(title)
			}
			continue
		}
		switch kind {
		case "reasoning":
			// CodeBuddy CLI / WorkBuddy 把思考、工具调用与结果写成独立记录，
			// 不是 message 内的 thinking/tool_use 块。
			builder.Thought(reasoningText(event))
			continue
		case "function_call":
			id, _ := event.MustGet("callId").(string)
			name, _ := event.MustGet("name").(string)
			builder.Tool(id, name, toolArguments(event.MustGet("arguments")))
			continue
		case "function_call_result":
			id, _ := event.MustGet("callId").(string)
			status, _ := event.MustGet("status").(string)
			builder.ToolResult(id, toolOutput(event.MustGet("output")), status != "" && status != "completed")
			continue
		case "message":
		default:
			continue
		}
		role, _ := event.MustGet("role").(string)
		content := event.MustGet("content")
		titleText := ""
		switch role {
		case "user":
			titleText = applyUser(builder, content)
		case "assistant":
			applyAssistant(builder, content)
		}
		if builder.HasTurns() && builder.Title() == "" {
			if title := textutil.TitleFromText(titleText); title != "" {
				builder.SetTitle(title)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	snapshot := builder.Snapshot(stale)
	if snapshot != nil && contextUsed >= 0 {
		snapshot.Usage = acpview.NativeUsage(contextUsed, 0)
	}
	return snapshot, nil
}

func applyUser(builder *acpview.NativeBuilder, content any) string {
	blocks, _ := content.(*jsoncompat.Array)
	if blocks == nil {
		if text, ok := content.(string); ok {
			// Same display cleanup as block content (reminders, paste wrappers).
			text = acpview.Text(text)
			if name, args, ok := textutil.ParseLocalCommand(text); ok {
				builder.UserCommand(name, args)
				return ""
			}
			builder.User(text)
			return text
		}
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
		builder.ToolResult(id, block.MustGet("content"), failed)
	}
	if hasToolResult {
		return ""
	}
	text := acpview.Text(blocks)
	if name, args, ok := textutil.ParseLocalCommand(text); ok {
		builder.UserCommand(name, args)
		return ""
	}
	builder.User(text)
	return text
}

func applyAssistant(builder *acpview.NativeBuilder, content any) {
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
		case "text", "output_text":
			text, _ := block.MustGet("text").(string)
			builder.Agent(text)
		case "thinking":
			text, _ := block.MustGet("thinking").(string)
			builder.Thought(text)
		case "tool_use":
			id, _ := block.MustGet("id").(string)
			name, _ := block.MustGet("name").(string)
			builder.Tool(id, name, block.MustGet("input"))
		}
	}
}

// reasoningText joins a reasoning record's text parts; rawContent carries the
// model's reasoning_text blocks, content the (often empty) summary blocks.
func reasoningText(event *jsoncompat.Object) string {
	parts := []string{}
	for _, key := range []string{"rawContent", "content"} {
		blocks, _ := event.MustGet(key).(*jsoncompat.Array)
		if blocks == nil {
			continue
		}
		for _, item := range blocks.Items {
			block, _ := item.(*jsoncompat.Object)
			if block == nil {
				continue
			}
			if text, _ := block.MustGet("text").(string); strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			break
		}
	}
	return strings.Join(parts, "\n\n")
}

// toolArguments decodes the JSON-string arguments of a function_call so the
// tool card can show its command/path; undecodable text stays as-is.
func toolArguments(value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	if decoded, err := jsoncompat.Unmarshal([]byte(text)); err == nil {
		return decoded
	}
	return text
}

// toolOutput flattens a function_call_result output ({type:text,text} or a
// list of such blocks) to the text the tool card shows.
func toolOutput(value any) any {
	switch typed := value.(type) {
	case *jsoncompat.Object:
		if text, ok := typed.MustGet("text").(string); ok {
			return text
		}
	case *jsoncompat.Array:
		return acpview.Text(typed)
	}
	return value
}
