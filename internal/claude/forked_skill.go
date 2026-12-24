package claude

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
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
	skill.launchedAt = eventTime(event)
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

// forkedSkillWatch tells when a background task's file calls for a new fold.
type forkedSkillWatch struct {
	modified time.Time
	size     int64
	deadline time.Time
	// quiet, when set, is how long the file may stay silent before the task's
	// state is in doubt. Until then new writes only prove it is alive, and
	// refolding the whole transcript for each of them would be waste.
	quiet time.Duration
}

type forkedSkillWatches map[string]forkedSkillWatch

func (w forkedSkillWatches) changed() bool {
	for path, watch := range w {
		if watch.quiet > 0 {
			if now := time.Now(); now.Before(watch.deadline) || now.Before(forkedSkillStat(path).modified.Add(watch.quiet)) {
				continue
			}
			return true
		}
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

// forkedSkillStat reads a file's state, or for a directory that of the files in
// it taken together.
func forkedSkillStat(path string) forkedSkillWatch {
	info, err := os.Stat(path)
	if err != nil {
		return forkedSkillWatch{}
	}
	if info.Mode().IsRegular() {
		return forkedSkillWatch{modified: info.ModTime(), size: info.Size()}
	}
	state := forkedSkillWatch{}
	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		file, err := entry.Info()
		if err != nil || !file.Mode().IsRegular() {
			continue
		}
		state.size += file.Size()
		if file.ModTime().After(state.modified) {
			state.modified = file.ModTime()
		}
	}
	return state
}

func (s forkedSkill) project(builder *acpview.NativeBuilder, mainPath string, watches forkedSkillWatches) acpview.BackgroundWork {
	path := agentTranscriptPath(mainPath, s.ID)
	watch := forkedSkillStat(path)
	last := s.launchedAt
	if watch.modified.After(last) {
		last = watch.modified
	}
	summary := "@" + s.Name
	status := "in_progress"
	work := acpview.BackgroundWork{StartedAt: s.launchedAt}
	if !last.IsZero() {
		deadline := last.Add(historyStaleAfter)
		if time.Now().Before(deadline) {
			watch.deadline = deadline
		} else {
			status = "outcome_unknown"
			work.Until = s.launchedAt.Add(backgroundRunLimit)
		}
	}
	if progress := forkedSkillProgress(path, watch.size); progress != "" {
		summary += " · " + progress
	}
	watches[path] = watch
	builder.BackgroundTask(s.rowID(), status, summary)
	return work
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
