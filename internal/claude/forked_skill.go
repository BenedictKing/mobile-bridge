package claude

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

type forkedSkill struct {
	ID         string `json:"agentId"`
	Name       string `json:"skillName"`
	launchedAt time.Time
	settled    bool
}

var forkedSkillID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func parseForkedSkill(event *jsoncompat.Object) (forkedSkill, bool) {
	var skill forkedSkill
	content, _ := event.MustGet("content").(string)
	marker := notificationTag(content, "forked-skill-launch")
	if marker == "" || json.Unmarshal([]byte(marker), &skill) != nil || !forkedSkillID.MatchString(skill.ID) || strings.TrimSpace(skill.Name) == "" {
		return skill, false
	}
	stamp, _ := event.MustGet("timestamp").(string)
	skill.launchedAt, _ = time.Parse(time.RFC3339Nano, stamp)
	return skill, true
}

func (s forkedSkill) rowID() string { return "forked-skill:" + s.ID }

func settleForkedSkill(builder *acpview.NativeBuilder, text string, forks map[string]forkedSkill) bool {
	if !strings.HasPrefix(strings.TrimSpace(text), "<task-notification>") {
		return false
	}
	id := notificationTag(text, "task-id")
	skill, ok := forks[id]
	if !ok {
		return false
	}
	status := notificationTag(text, "status")
	switch status {
	case "completed", "failed":
	case "stopped", "cancelled", "killed":
		status = "cancelled"
	default:
		return true
	}
	skill.settled = true
	forks[id] = skill
	summary := "@" + skill.Name
	if result := notificationTag(text, "summary"); result != "" {
		summary += " · " + result
	}
	builder.BackgroundTask(skill.rowID(), status, summary)
	return true
}

type forkedSkillWatch struct {
	modified time.Time
	size     int64
	deadline time.Time
}

type forkedSkillWatches map[string]forkedSkillWatch

func (w forkedSkillWatches) changed() bool {
	for path, watch := range w {
		if !watch.deadline.IsZero() && !time.Now().Before(watch.deadline) {
			return true
		}
		current := forkedSkillStat(path)
		if current.modified != watch.modified || current.size != watch.size {
			return true
		}
	}
	return false
}

func forkedSkillStat(path string) forkedSkillWatch {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return forkedSkillWatch{modified: info.ModTime(), size: info.Size()}
	}
	return forkedSkillWatch{}
}

func (s forkedSkill) project(builder *acpview.NativeBuilder, mainPath string, watches forkedSkillWatches) {
	path := filepath.Join(strings.TrimSuffix(mainPath, ".jsonl"), "subagents", "agent-"+s.ID+".jsonl")
	watch := forkedSkillStat(path)
	last := s.launchedAt
	if watch.modified.After(last) {
		last = watch.modified
	}
	summary := "@" + s.Name
	status := "in_progress"
	if !last.IsZero() {
		deadline := last.Add(historyStaleAfter)
		if time.Now().Before(deadline) {
			watch.deadline = deadline
		} else {
			status = "outcome_unknown"
		}
	}
	if progress := forkedSkillProgress(path, watch.size); progress != "" {
		summary += " · " + progress
	}
	watches[path] = watch
	builder.BackgroundTask(s.rowID(), status, summary)
}

// The newest readable assistant update or tool description is enough for the parent row.
// Child history also contains prompts, reasoning, API requests and tool outputs.
func forkedSkillProgress(path string, size int64) string {
	if size == 0 {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	window := min(size, int64(256<<10))
	data := make([]byte, window)
	if _, err := file.ReadAt(data, size-window); err != nil && err != io.EOF {
		return ""
	}
	lines := bytes.Split(data, []byte{'\n'})
	if window < size {
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var event struct {
			Type    string
			Message struct {
				Content []struct {
					Type  string
					Text  string
					Input struct{ Description string }
				}
			}
		}
		if json.Unmarshal(lines[i], &event) != nil || event.Type != "assistant" {
			continue
		}
		for j := len(event.Message.Content) - 1; j >= 0; j-- {
			block := event.Message.Content[j]
			var text string
			switch block.Type {
			case "text":
				text = block.Text
			case "tool_use":
				text = block.Input.Description
			}
			if summary := textutil.TitleFromText(text); summary != "" {
				return summary
			}
		}
	}
	return ""
}
