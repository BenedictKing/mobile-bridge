// Disk history for the self-hosted acp-agent member and review profiles.
package acpagents

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type AgentHistory struct {
	root string
	seen sync.Map
}

func NewAgentHistory(argv []string) *AgentHistory {
	for i, arg := range argv {
		path, found := strings.CutPrefix(arg, "--state-dir=")
		if arg == "--state-dir" && i+1 < len(argv) {
			path, found = argv[i+1], true
		}
		if found && filepath.IsAbs(path) {
			return &AgentHistory{root: filepath.Join(path, "sessions")}
		}
	}
	return nil
}

type agentMetadata struct {
	SessionID, Level, Status string
	Config                   struct{ Cwd string }
	Finish                   struct{ Summary string }
	ModelConfig              struct{ Model string }
}

var agentSessionID = regexp.MustCompile("^[A-Za-z0-9_-]+$")

func readAgentMetadata(root *os.Root, id string) (agentMetadata, error) {
	var meta agentMetadata
	if !agentSessionID.MatchString(id) {
		return meta, errors.New("无效的 ACP Agent 会话 ID")
	}
	raw, err := root.ReadFile(filepath.Join(id, "agent.json"))
	if err != nil {
		return meta, err
	}
	if json.Unmarshal(raw, &meta) != nil || meta.SessionID != id || meta.Level != "main" || meta.Config.Cwd == "" {
		return meta, errors.New("找不到 ACP Agent 主会话")
	}
	return meta, nil
}

func (h *AgentHistory) List() []*jsoncompat.Object {
	root, err := os.OpenRoot(h.root)
	if err != nil {
		return nil
	}
	defer root.Close()
	dirs, err := os.ReadDir(h.root)
	if err != nil {
		return nil
	}
	var rows []*jsoncompat.Object
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		meta, err := readAgentMetadata(root, dir.Name())
		if err != nil {
			continue
		}
		row := jsoncompat.NewObject()
		row.Set("sessionId", meta.SessionID)
		row.Set("cwd", meta.Config.Cwd)
		row.Set("title", meta.Finish.Summary)
		if stat, err := root.Stat(filepath.Join(dir.Name(), "agent.json")); err == nil {
			row.Set("updatedAt", jsoncompat.Num(int(stat.ModTime().UnixMilli())))
		}
		rows = append(rows, row)
	}
	return rows
}

func (h *AgentHistory) Reset(id string) { h.seen.Delete(id) }

// The native host acquires owner.lock before persisting running and keeps it
// for the lifetime of the session. A partial lock or failed probe is ambiguous.
func agentOwnerGone(root *os.Root, id string) bool {
	raw, err := root.ReadFile(filepath.Join(id, "owner.lock"))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	var owner struct{ PID int32 }
	if json.Unmarshal(raw, &owner) != nil || owner.PID <= 0 {
		return false
	}
	return agentProcessGone(owner.PID)
}

func (h *AgentHistory) Load(id string) (*acpview.NativeSnapshot, error) {
	root, err := os.OpenRoot(h.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	meta, err := readAgentMetadata(root, id)
	if err != nil {
		return nil, err
	}
	if (meta.Status == "running" || meta.Status == "awaiting_finish") && agentOwnerGone(root, id) {
		// Include the effective status in the cache stamp: the owner can exit
		// without writing either agent.json or pi.jsonl again.
		meta.Status = "incomplete"
	}
	file, err := root.Open(filepath.Join(id, "pi.jsonl"))
	if errors.Is(err, os.ErrNotExist) && meta.Status == "idle" {
		return &acpview.NativeSnapshot{Title: meta.Finish.Summary}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stamp := struct {
		Meta           agentMetadata
		Size, Modified int64
	}{meta, stat.Size(), stat.ModTime().UnixNano()}
	if old, ok := h.seen.Load(id); ok && old == stamp {
		return nil, nil
	}
	snapshot, err := readAgentBranch(file, meta)
	if err == nil {
		h.seen.Store(id, stamp)
	}
	return snapshot, err
}

// pi.jsonl is a tree. Replay ancestors of the last entry, as session/load does.
func readAgentBranch(source io.Reader, meta agentMetadata) (*acpview.NativeSnapshot, error) {
	type entry struct {
		ID, ParentID, Type string
		Message            json.RawMessage
	}
	entries := map[string]entry{}
	last := ""
	reader := bufio.NewReader(source)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) != 0 {
			var node entry
			if decodeErr := json.Unmarshal(line, &node); decodeErr != nil {
				if err == io.EOF {
					break
				} // The writer may still be appending the last record.
				return nil, errors.New("ACP Agent 对话记录格式无效")
			}
			if node.Type != "session" && node.ID != "" {
				entries[node.ID], last = node, node.ID
			}
		}
		if err == io.EOF {
			break
		}
	}
	var branch []json.RawMessage
	for last != "" {
		node, ok := entries[last]
		if !ok {
			return nil, errors.New("ACP Agent 对话分支记录不完整")
		}
		delete(entries, last)
		if node.Type == "message" {
			branch = append(branch, node.Message)
		}
		last = node.ParentID
	}
	slices.Reverse(branch)
	builder := acpview.NewNativeBuilder(meta.SessionID)
	builder.SetTitle(meta.Finish.Summary)
	builder.SetModel(meta.ModelConfig.Model)
	for _, raw := range branch {
		value, err := jsoncompat.Unmarshal(raw)
		message, ok := value.(*jsoncompat.Object)
		if err != nil || !ok {
			return nil, errors.New("ACP Agent 消息格式无效")
		}
		content := message.MustGet("content")
		switch message.MustGet("role") {
		case "user":
			builder.User(acpview.Text(content), acpview.ContentAttachments(content)...)
		case "assistant":
			parts, _ := content.(*jsoncompat.Array)
			if parts == nil {
				continue
			}
			for _, rawPart := range parts.Items {
				part, ok := rawPart.(*jsoncompat.Object)
				if !ok {
					continue
				}
				switch part.MustGet("type") {
				case "text":
					builder.AgentContent(part)
				case "thinking":
					thought, _ := part.MustGet("thinking").(string)
					builder.Thought(thought)
				case "toolCall":
					id, _ := part.MustGet("id").(string)
					name, _ := part.MustGet("name").(string)
					builder.Tool(id, name, part.MustGet("arguments"))
				}
			}
		case "toolResult":
			id, _ := message.MustGet("toolCallId").(string)
			builder.ToolResult(id, content, message.MustGet("isError") == true)
		}
	}
	snapshot := builder.Snapshot(false)
	if snapshot == nil {
		return &acpview.NativeSnapshot{Title: meta.Finish.Summary, Model: meta.ModelConfig.Model}, nil
	}
	tip := snapshot.Turns[len(snapshot.Turns)-1]
	switch meta.Status {
	case "running", "awaiting_finish":
		tip.Set("status", "inProgress")
	case "blocked", "error":
		tip.Set("status", "failed")
	case "incomplete", "cancelled":
		tip.Set("status", "interrupted")
	default:
		tip.Set("status", "completed")
	}
	return snapshot, nil
}
