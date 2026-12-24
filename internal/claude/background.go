package claude

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// Claude Code answers a background launch at once: the tool result is only a
// receipt, and the work ends later with a <task-notification>. That holds for
// shell commands (run_in_background, a timeout, a message arriving mid-run)
// and for sub-agents and workflows alike, so a launched row stays in progress
// until the notification, a TaskStop, or a long silence of both transcript and
// task.

// agentStaleAfter outlasts Claude Code's longest foreground command (ten
// minutes), during which a working sub-agent writes nothing.
const agentStaleAfter = 15 * time.Minute

// backgroundRunLimit is the longest time limit Claude Code was seen to apply to
// a background command. Work that went silent, or never says when it ends, is
// given up after it.
const backgroundRunLimit = 2 * time.Hour

const (
	backgroundStoppedNote = "后台任务已停止。"
	backgroundUnknownNote = "后台任务长时间没有新记录，结果待确认；未自动重试。"
	// agentWaitingNote marks a sub-agent that stopped while its own background
	// work still runs; the same task notifies again when that ends.
	agentWaitingNote = "is waiting on its own background work"
	// agentHandbackNote replaces the result of an agent that already reported
	// through a message; it addresses the model, not the reader.
	agentHandbackNote = "This agent's report was delivered to you as a message"
)

var (
	// The receipt patterns serve transcripts without a structured result. They
	// must open the result: a command that merely prints such text is no launch.
	commandReceiptPattern     = regexp.MustCompile(`^Command running in background with ID: ([A-Za-z0-9_-]+)`)
	agentReceiptPattern       = regexp.MustCompile(`^Async agent launched successfully[\s\S]*?\nagentId: ([A-Za-z0-9_-]+)`)
	backgroundExitCodePattern = regexp.MustCompile(`\bexit code (-?[0-9]+)\b`)
	notificationTaskPattern   = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
)

// taskSource is where a background task's progress can be read. The path
// stays inside the gateway; clients name the task id.
type taskSource struct {
	path string
	// agent marks a sub-agent transcript instead of plain command output.
	agent bool
	// toolID is the call that launched the agent. A fork's transcript repeats
	// it, and it says nothing about the agent's own work.
	toolID string
	// workflow marks a run of many agents; path is then the run's directory.
	workflow *workflowRun
}

type backgroundLaunch struct {
	taskID     string
	toolID     string
	source     taskSource
	launchedAt time.Time
	settled    bool
	// The rest serves workflows, whose row is checked against the run's files
	// once the transcript is folded (see trackWorkflow). lostAt is when a
	// notice declared the run over without having seen its end; superseded says
	// that a later call took the run over.
	card           *jsoncompat.Object
	status, detail string
	lostAt         time.Time
	superseded     bool
}

// backgroundTasks follows one transcript's launches while it is folded.
type backgroundTasks struct {
	builder  *acpview.NativeBuilder
	mainPath string
	launches map[string]*backgroundLaunch
	// early holds notifications logged before their launch receipt: a short
	// task can finish while the receipt is still being written.
	early map[string]string
	// monitors holds the armed watches. They have no background row, but they
	// run in the agent's process like the launches do.
	monitors map[string]acpview.BackgroundWork
	// queued remembers notifications applied when they were enqueued, so their
	// later delivery does not settle a task that was resumed in between.
	queued map[string]bool
}

func newBackgroundTasks(builder *acpview.NativeBuilder, mainPath string) *backgroundTasks {
	return &backgroundTasks{builder: builder, mainPath: mainPath,
		launches: map[string]*backgroundLaunch{}, early: map[string]string{},
		monitors: map[string]acpview.BackgroundWork{}, queued: map[string]bool{}}
}

// agentTranscriptPath is where Claude Code archives a sub-agent of a session.
func agentTranscriptPath(mainPath, agentID string) string {
	return filepath.Join(strings.TrimSuffix(mainPath, ".jsonl"), "subagents", "agent-"+agentID+".jsonl")
}

// toolResult folds one tool result, recognising launches, resumed agents and
// stopped tasks. sole tells that the record holds no other result, so its
// structured toolUseResult belongs to this one.
func (t *backgroundTasks) toolResult(event *jsoncompat.Object, toolID string, content any, failed, sole bool) {
	var response *jsoncompat.Object
	if sole {
		response, _ = event.MustGet("toolUseResult").(*jsoncompat.Object)
	}
	if run := launchedWorkflow(t.mainPath, response, content, eventTime(event)); run != nil && !failed && toolID != "" {
		t.resumeWorkflow(run.runID)
		launch := &backgroundLaunch{taskID: run.taskID, toolID: toolID, launchedAt: run.launchedAt,
			source: taskSource{path: run.dir(), workflow: run}, card: run.card(nil, nil)}
		t.launches[run.taskID] = launch
		t.show(launch, "in_progress", "")
		t.settleEarly(launch)
		return
	}
	taskID, agent := launchedTask(response, content)
	if failed || toolID == "" || !taskIDPattern.MatchString(taskID) {
		t.builder.ToolResult(toolID, content, failed)
		t.control(response, eventTime(event))
		return
	}
	launch := &backgroundLaunch{taskID: taskID, toolID: toolID, launchedAt: eventTime(event)}
	t.launches[taskID] = launch
	readable := taskID
	if agent {
		// The receipt is addressed to the model and names local paths; the row
		// keeps showing the task until the agent reports.
		launch.source = taskSource{path: agentTranscriptPath(t.mainPath, taskID), agent: true, toolID: toolID}
		t.builder.BackgroundAgent(toolID, "in_progress", "")
	} else {
		t.builder.ToolResult(toolID, content, false)
		t.builder.BackgroundTask(toolID, "in_progress", acpview.BackgroundLaunchNote)
		if path := backgroundOutputPath(response, content, taskID); path != "" {
			launch.source = taskSource{path: path}
		} else {
			readable = ""
		}
	}
	t.builder.BackgroundTaskSource(toolID, readable)
	t.settleEarly(launch)
}

func (t *backgroundTasks) settleEarly(launch *backgroundLaunch) {
	if text, ok := t.early[launch.taskID]; ok {
		delete(t.early, launch.taskID)
		t.settle(launch, text, launch.launchedAt)
	}
}

// launchedTask names the task a tool result launched, "" when it is an
// ordinary result.
func launchedTask(response *jsoncompat.Object, content any) (taskID string, agent bool) {
	if response != nil {
		if id, _ := response.MustGet("backgroundTaskId").(string); id != "" {
			return id, false
		}
		if response.MustGet("isAsync") == true {
			id, _ := response.MustGet("agentId").(string)
			return id, true
		}
		return "", false
	}
	text := acpview.Text(content)
	if match := commandReceiptPattern.FindStringSubmatch(text); match != nil {
		return match[1], false
	}
	if match := agentReceiptPattern.FindStringSubmatch(text); match != nil {
		return match[1], true
	}
	return "", false
}

// control applies a result that arms a Monitor or changes an earlier launch:
// SendMessage waking a finished agent, or TaskStop ending a task (which sends
// no notification).
func (t *backgroundTasks) control(response *jsoncompat.Object, at time.Time) {
	if response == nil {
		return
	}
	if id, _ := response.MustGet("resumedAgentId").(string); id != "" {
		if launch := t.launches[id]; launch != nil && launch.source.agent {
			launch.settled, launch.launchedAt = false, at
			t.builder.BackgroundAgent(launch.toolID, "in_progress", "")
		}
		return
	}
	if id, _ := response.MustGet("taskId").(string); id != "" && response.MustGet("persistent") != nil {
		if notificationTag(t.early[id], "status") == "" {
			limit := backgroundRunLimit
			timeout, _ := response.MustGet("timeoutMs").(json.Number)
			if ms, err := timeout.Int64(); err == nil && ms > 0 && response.MustGet("persistent") != true {
				limit = min(limit, time.Duration(ms)*time.Millisecond)
			}
			t.monitors[id] = acpview.BackgroundWork{StartedAt: at, Until: at.Add(limit)}
		}
		return
	}
	id, _ := response.MustGet("task_id").(string)
	message, _ := response.MustGet("message").(string)
	if !strings.HasPrefix(message, "Successfully stopped task") {
		return
	}
	delete(t.monitors, id)
	if launch := t.launches[id]; launch != nil && !launch.settled {
		launch.settled = true
		t.show(launch, "cancelled", backgroundStoppedNote)
	}
}

// notify applies a task notification to the launches it names and reports
// whether it named any. The same notification is logged when it is enqueued
// and, usually, again when the model receives it (delivered).
func (t *backgroundTasks) notify(text string, delivered bool, at time.Time) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<task-notification>") {
		return false
	}
	applied := delivered && t.queued[text]
	if !delivered {
		t.queued[text] = true
	}
	known := false
	for _, id := range notificationTaskIDs(text) {
		if notificationTag(text, "status") != "" {
			delete(t.monitors, id)
		}
		launch := t.launches[id]
		if launch == nil {
			if !delivered {
				t.early[id] = text
			}
			continue
		}
		known = true
		if !applied {
			t.settle(launch, text, at)
		}
	}
	return known
}

// notificationTaskIDs lists the tasks a notification is about: one that a new
// session writes for its predecessor's leftovers names several. Summary and
// result are free text and may quote other ids.
func notificationTaskIDs(text string) []string {
	for _, tag := range []string{"<summary>", "<result>"} {
		if index := strings.Index(text, tag); index >= 0 {
			text = text[:index]
		}
	}
	ids := []string{}
	for _, match := range notificationTaskPattern.FindAllStringSubmatch(text, -1) {
		ids = append(ids, strings.TrimSpace(match[1]))
	}
	return ids
}

func (t *backgroundTasks) settle(launch *backgroundLaunch, text string, at time.Time) {
	if launch.superseded {
		return
	}
	status, summary := notificationOutcome(text)
	launch.settled = status != "in_progress"
	if launch.source.workflow != nil {
		launch.lostAt = time.Time{}
		switch {
		case strings.Contains(summary, workflowLostNote):
			launch.lostAt, summary = at, workflowLostText
		case status == "completed" || status == "in_progress":
			// The result is the script's return value, written for the model;
			// the agents' own results are read with the progress.
			summary = ""
		}
		t.show(launch, status, summary)
		return
	}
	if !launch.source.agent {
		t.show(launch, status, backgroundSummary(status, summary))
		return
	}
	detail := ""
	switch status {
	case "completed":
		if result := notificationTag(text, "result"); !strings.HasPrefix(result, agentHandbackNote) {
			detail = result
		}
	case "in_progress":
	default:
		detail = summary
	}
	t.show(launch, status, detail)
}

func (t *backgroundTasks) show(launch *backgroundLaunch, status, detail string) {
	if run := launch.source.workflow; run != nil {
		launch.status, launch.detail, run.ended = status, detail, status
		if status == "in_progress" {
			run.ended = ""
		}
		readable := launch.taskID
		if launch.superseded {
			readable = ""
		}
		t.builder.Workflow(launch.toolID, status, readable, launch.card, detail)
		return
	}
	if launch.source.agent {
		t.builder.BackgroundAgent(launch.toolID, status, detail)
		return
	}
	t.builder.BackgroundTask(launch.toolID, status, detail)
}

// notificationOutcome maps a notification to a row status. A notification
// without a status reports on a task that keeps running.
func notificationOutcome(text string) (status, summary string) {
	summary = notificationTag(text, "summary")
	switch notificationTag(text, "status") {
	case "":
		return "in_progress", summary
	case "completed":
		if strings.Contains(summary, agentWaitingNote) {
			return "in_progress", summary
		}
		if match := backgroundExitCodePattern.FindStringSubmatch(summary); len(match) == 2 && match[1] != "0" {
			return "failed", summary
		}
		return "completed", summary
	case "failed":
		return "failed", summary
	case "stopped", "killed", "cancelled":
		return "cancelled", summary
	}
	return "outcome_unknown", summary
}

func backgroundSummary(status, summary string) string {
	switch {
	case status == "in_progress" && summary == "":
		return acpview.BackgroundLaunchNote
	case status == "in_progress":
		return summary
	case summary == "":
		return "后台任务已结束，等待 Claude 继续处理。"
	}
	return "后台任务结果：" + summary
}

// finish decides the launches that never reported. The main transcript stays
// quiet while background work runs, so a task's own file counts as a sign of
// life too. Without watches (one-shot reads) the caller's stale verdict holds.
// It returns the work that has no outcome yet.
func (t *backgroundTasks) finish(stale bool, mainModified time.Time, watches forkedSkillWatches) []acpview.BackgroundWork {
	open := []acpview.BackgroundWork{}
	for _, launch := range t.launches {
		if launch.source.workflow != nil && watches != nil {
			t.trackWorkflow(launch, watches)
		}
		if launch.settled {
			continue
		}
		if watches == nil {
			if stale {
				t.show(launch, "outcome_unknown", backgroundUnknownNote)
			}
			continue
		}
		key := launch.source.path
		if key == "" {
			key = "task:" + launch.taskID // no such file: only the deadline counts
		}
		watch := forkedSkillStat(key)
		last := launch.launchedAt
		for _, seen := range []time.Time{mainModified, watch.modified} {
			if seen.After(last) {
				last = seen
			}
		}
		quiet := historyStaleAfter
		if launch.source.agent || launch.source.workflow != nil {
			quiet = agentStaleAfter
		}
		deadline := last.Add(quiet)
		work := acpview.BackgroundWork{StartedAt: launch.launchedAt}
		if time.Now().Before(deadline) {
			watch.deadline, watch.quiet = deadline, quiet
		} else {
			t.show(launch, "outcome_unknown", backgroundUnknownNote)
			work.Until = launch.launchedAt.Add(backgroundRunLimit)
		}
		watches[key] = watch
		open = append(open, work)
	}
	for _, work := range t.monitors {
		open = append(open, work)
	}
	return open
}

// sources lists the readable tasks by id.
func (t *backgroundTasks) sources(into map[string]taskSource) {
	for id, launch := range t.launches {
		if launch.source.path != "" && !launch.superseded {
			into[id] = launch.source
		}
	}
}

// applyTaskNotification handles a delivered notification about anything else
// than a known launch, such as a Monitor ending: it closes the tool row it
// names. One that names no row stays visible as a notice.
func applyTaskNotification(builder *acpview.NativeBuilder, text string) bool {
	toolID := notificationTag(text, "tool-use-id")
	if !strings.Contains(text, "<task-notification>") || toolID == "" {
		return false
	}
	status, summary := notificationOutcome(text)
	if status == "in_progress" {
		status = "outcome_unknown"
	}
	builder.BackgroundTask(toolID, status, backgroundSummary(status, summary))
	return true
}

func notificationTag(text, name string) string {
	open, close := "<"+name+">", "</"+name+">"
	start := strings.Index(text, open)
	if start < 0 {
		return ""
	}
	start += len(open)
	end := strings.Index(text[start:], close)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(text[start : start+end])
}

func eventTime(event *jsoncompat.Object) time.Time {
	stamp, _ := event.MustGet("timestamp").(string)
	at, _ := time.Parse(time.RFC3339Nano, stamp)
	return at
}
