package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// The Workflow tool runs a script that starts many sub-agents. Like other
// background work the tool result is only a receipt. Next to the session file
// Claude Code keeps, per run:
//
//	subagents/workflows/<run>/journal.jsonl     agents started and their results
//	subagents/workflows/<run>/agent-<id>.jsonl  one transcript per agent
//	workflows/scripts/<name>-<run>.js           the script
//	workflows/<run>.json                        a summary, once the run ended
//
// All paths are derived from the session file and the run id, never taken from
// the transcript.

var (
	workflowRunPattern     = regexp.MustCompile(`^wf_[A-Za-z0-9-]{1,64}$`)
	workflowReceiptPattern = regexp.MustCompile(`^Workflow launched in background\. Task ID: ([A-Za-z0-9_-]+)\n(?:Summary: ([^\n]*)\n)?`)
	workflowRunLinePattern = regexp.MustCompile(`(?m)^Run ID: (wf_[A-Za-z0-9-]+)$`)
)

// workflowLostNote is in the notice a newly started Claude Code process writes
// about runs it has no end record for. The run may still be going in the
// process that started it.
const workflowLostNote = "didn't finish before the previous session ended"

const (
	workflowLostText    = "启动它的 Claude 进程已结束，没有等到工作流完成。"
	workflowResumedText = "已由之后的一次调用接着运行。"
)

const (
	workflowPromptScan  = 2 << 20
	workflowResultRunes = 40000
	// workflowScanBudget bounds the transcript bytes one progress read takes
	// in; what is left over follows with the next read.
	workflowScanBudget = 64 << 20
)

type workflowRun struct {
	session     string // the session file without its extension
	runID       string
	taskID      string
	name        string
	description string
	launchedAt  time.Time
	// ended is the row's status once the run is no longer followed, "" before.
	// It settles runs that left no end record.
	ended string
}

// launchedWorkflow recognises the receipt of a Workflow call.
func launchedWorkflow(mainPath string, response *jsoncompat.Object, content any, at time.Time) *workflowRun {
	run := &workflowRun{session: strings.TrimSuffix(mainPath, ".jsonl"), launchedAt: at}
	if response != nil {
		run.taskID, _ = response.MustGet("taskId").(string)
		run.runID, _ = response.MustGet("runId").(string)
		run.name, _ = response.MustGet("workflowName").(string)
		run.description, _ = response.MustGet("summary").(string)
	} else {
		text := acpview.Text(content)
		receipt, id := workflowReceiptPattern.FindStringSubmatch(text), workflowRunLinePattern.FindStringSubmatch(text)
		if receipt == nil || id == nil {
			return nil
		}
		run.taskID, run.description, run.runID = receipt[1], receipt[2], id[1]
	}
	if !taskIDPattern.MatchString(run.taskID) || !workflowRunPattern.MatchString(run.runID) {
		return nil
	}
	if script := run.scriptPath(); run.name == "" && script != "" {
		run.name = strings.TrimSuffix(filepath.Base(script), "-"+run.runID+".js")
	}
	return run
}

func (r *workflowRun) dir() string {
	return filepath.Join(r.session, "subagents", "workflows", r.runID)
}

func (r *workflowRun) journalPath() string { return filepath.Join(r.dir(), "journal.jsonl") }

func (r *workflowRun) summaryPath() string {
	return filepath.Join(r.session, "workflows", r.runID+".json")
}

func (r *workflowRun) scriptPath() string {
	directory := filepath.Join(r.session, "workflows", "scripts")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), "-"+r.runID+".js") {
			return filepath.Join(directory, entry.Name())
		}
	}
	return ""
}

func (r *workflowRun) agentPath(id string) string {
	return filepath.Join(r.dir(), "agent-"+id+".jsonl")
}

// workflowSummary is the part of <run>.json the gateway shows.
type workflowSummary struct {
	TaskID         string          `json:"taskId"`
	Status         string          `json:"status"`
	DurationMs     int64           `json:"durationMs"`
	TotalTokens    int64           `json:"totalTokens"`
	TotalToolCalls int64           `json:"totalToolCalls"`
	Phases         []workflowPhase `json:"phases"`
	Progress       []struct {
		Type           string `json:"type"`
		Label          string `json:"label"`
		PhaseTitle     string `json:"phaseTitle"`
		AgentID        string `json:"agentId"`
		AgentType      string `json:"agentType"`
		Model          string `json:"model"`
		State          string `json:"state"`
		StartedAt      int64  `json:"startedAt"`
		LastProgressAt int64  `json:"lastProgressAt"`
		Tokens         int64  `json:"tokens"`
		ToolCalls      int64  `json:"toolCalls"`
		DurationMs     int64  `json:"durationMs"`
	} `json:"workflowProgress"`
}

// summary returns the run's end record, nil while it is going. A resumed run
// keeps its id and gets a new task, so a record of another task says nothing
// about this one.
func (r *workflowRun) summary() *workflowSummary {
	data, err := os.ReadFile(r.summaryPath())
	if err != nil {
		return nil
	}
	summary := &workflowSummary{}
	if json.Unmarshal(data, summary) != nil || summary.TaskID != r.taskID || summary.rowStatus() == "" {
		return nil
	}
	return summary
}

// rowStatus maps the recorded status to a row's, "" when the run has not ended.
func (s *workflowSummary) rowStatus() string {
	switch s.Status {
	case "completed":
		return "completed"
	case "failed", "error":
		return "failed"
	case "killed", "stopped", "cancelled", "aborted":
		return "cancelled"
	}
	return ""
}

// workflowAgent is one agent of a run as the client sees it.
type workflowAgent struct {
	id, label, phase, kind, model, state string
	startedAt, activeAt, durationMs      int64
	tokens, toolCalls                    int64
	lastTool                             string
}

// Agent states sent to clients.
const (
	workflowAgentRunning = "running"
	workflowAgentDone    = "done"
	workflowAgentFailed  = "failed"
	workflowAgentStopped = "stopped"
)

func (s *workflowSummary) agents() []workflowAgent {
	agents := []workflowAgent{}
	for _, entry := range s.Progress {
		if entry.Type != "workflow_agent" {
			continue
		}
		agent := workflowAgent{id: entry.AgentID, label: entry.Label, phase: entry.PhaseTitle, kind: entry.AgentType,
			model: entry.Model, startedAt: entry.StartedAt, activeAt: entry.LastProgressAt, durationMs: entry.DurationMs,
			tokens: entry.Tokens, toolCalls: entry.ToolCalls, state: workflowAgentStopped}
		switch entry.State {
		case "done", "completed", "cached":
			agent.state = workflowAgentDone
		case "error", "failed":
			agent.state = workflowAgentFailed
		}
		agents = append(agents, agent)
	}
	return agents
}

// journalAgents lists the agents a run started, in order. An agent without a
// result is still at work; whether the run itself ended is the caller's to say.
func (r *workflowRun) journalAgents() []workflowAgent {
	agents, index := []workflowAgent{}, map[string]int{}
	r.eachJournal(func(entry journalEntry) {
		at, known := index[entry.AgentID]
		switch entry.Type {
		case "started":
			if !known {
				at = len(agents)
				index[entry.AgentID] = at
				agents = append(agents, workflowAgent{})
			}
			agents[at] = workflowAgent{id: entry.AgentID, label: entry.Label, phase: entry.Phase, state: workflowAgentRunning}
		case "result":
			if known {
				agents[at].state = workflowAgentDone
			}
		}
	})
	return agents
}

type journalEntry struct {
	Type    string          `json:"type"`
	AgentID string          `json:"agentId"`
	Label   string          `json:"label"`
	Phase   string          `json:"phase"`
	Result  json.RawMessage `json:"result"`
}

func (r *workflowRun) eachJournal(visit func(journalEntry)) {
	_, _ = eachLine(r.journalPath(), 0, func(line []byte) bool {
		var entry journalEntry
		if json.Unmarshal(line, &entry) == nil && taskIDPattern.MatchString(entry.AgentID) {
			visit(entry)
		}
		return true
	})
}

// eachLine visits the whole lines of a regular file from offset until visit
// returns false, and returns the offset after the last one visited.
func eachLine(path string, offset int64, visit func(line []byte) bool) (int64, error) {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return offset, errors.Join(err, ErrTaskOutputUnknown)
	}
	file, err := os.Open(path)
	if err != nil {
		return offset, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	reader := bufio.NewReaderSize(file, 64<<10)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return offset, nil // the rest is a record still being written
		}
		offset += int64(len(line))
		if !visit(line) {
			return offset, nil
		}
	}
}

// card is what the run's timeline row carries. Everything that changes from
// second to second is left to progress reads.
func (r *workflowRun) card(agents []workflowAgent, summary *workflowSummary) *jsoncompat.Object {
	card := jsoncompat.NewObject()
	card.Set("name", r.name)
	card.Set("description", r.description)
	done := 0
	for _, agent := range agents {
		if agent.state == workflowAgentDone {
			done++
		}
	}
	card.Set("agents", jsoncompat.Num(len(agents)))
	card.Set("done", jsoncompat.Num(done))
	if !r.launchedAt.IsZero() {
		card.Set("startedAt", jsoncompat.Num64(r.launchedAt.UnixMilli()))
	}
	if summary != nil {
		card.Set("durationMs", jsoncompat.Num64(summary.DurationMs))
	}
	return card
}

// trackWorkflow reconciles a run with its files. Notices alone are not enough:
// another process that opens the session declares the run stopped while it goes
// on, and the end record can exist without a notice.
func (t *backgroundTasks) trackWorkflow(launch *backgroundLaunch, watches forkedSkillWatches) {
	run := launch.source.workflow
	if launch.superseded {
		return // the files now tell about the later call
	}
	if summary := run.summary(); summary != nil {
		launch.settled = true
		launch.card = run.card(summary.agents(), summary)
		detail := ""
		if summary.rowStatus() == "failed" {
			detail = launch.detail
		}
		t.show(launch, summary.rowStatus(), detail)
		return
	}
	launch.card = run.card(run.journalAgents(), nil)
	// The journal changes when an agent starts or ends, which is when the row
	// has something new to say.
	for _, path := range []string{run.journalPath(), run.summaryPath()} {
		watches[path] = forkedSkillStat(path)
	}
	// A lost run that still writes is going on in the process that started it.
	if !launch.lostAt.IsZero() {
		if activity := forkedSkillStat(run.dir()); activity.modified.After(launch.lostAt) {
			launch.settled, launch.status, launch.detail = false, "in_progress", ""
		} else {
			watches[run.dir()] = activity
		}
	}
	t.show(launch, launch.status, launch.detail)
}

// resumeWorkflow retires the earlier calls of a run that was just started
// again: the run keeps its id and files, and the new row follows them.
func (t *backgroundTasks) resumeWorkflow(runID string) {
	for _, launch := range t.launches {
		if run := launch.source.workflow; run != nil && run.runID == runID && !launch.superseded {
			launch.superseded, launch.lostAt = true, time.Time{}
			launch.card = run.card(nil, nil)
			if !launch.settled || launch.status == "cancelled" {
				launch.status, launch.detail = "cancelled", workflowResumedText
			}
			launch.settled = true
			t.show(launch, launch.status, launch.detail)
		}
	}
}

// workflowAgentStat accumulates what one agent's transcript says about its
// work, so that a progress read only takes in what is new.
type workflowAgentStat struct {
	offset    int64
	startedAt int64
	tokens    int64
	toolCalls int64
	model     string
	kind      string
	label     string
	phase     string
	lastTool  json.RawMessage
}

func (s *workflowAgentStat) update(run *workflowRun, id string, budget *int64) (activeAt int64) {
	path := run.agentPath(id)
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if s.startedAt == 0 {
		s.readMeta(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
	}
	if info.Size() < s.offset { // rewritten: count again
		s.offset, s.tokens, s.toolCalls, s.lastTool = 0, 0, 0, nil
	}
	if info.Size() > s.offset && *budget > 0 {
		start := s.offset
		s.offset, _ = eachLine(path, start, func(line []byte) bool {
			s.add(line)
			*budget -= int64(len(line))
			return *budget > 0
		})
	}
	return info.ModTime().UnixMilli()
}

// readMeta reads the note Claude Code writes when it starts the agent. Its time
// is the agent's start: the transcript opens with records that carry the time
// of the request they relay, which can be an hour earlier.
func (s *workflowAgentStat) readMeta(path string) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	var meta struct{ AgentType, Description, WorkflowPhase, Model string }
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &meta) == nil {
		s.kind, s.label, s.phase, s.model = meta.AgentType, meta.Description, meta.WorkflowPhase, meta.Model
		s.startedAt = info.ModTime().UnixMilli()
	}
}

var assistantRecord = []byte(`"type":"assistant"`)

func (s *workflowAgentStat) add(line []byte) {
	// Most of a transcript is prompts and tool output; skip it undecoded.
	if !bytes.Contains(line, assistantRecord) {
		return
	}
	var event struct {
		Type    string
		Message struct {
			Model string
			Usage struct {
				Input       int64 `json:"input_tokens"`
				CacheCreate int64 `json:"cache_creation_input_tokens"`
				CacheRead   int64 `json:"cache_read_input_tokens"`
				Output      int64 `json:"output_tokens"`
			}
			Content []json.RawMessage
		}
	}
	if json.Unmarshal(line, &event) != nil || event.Type != "assistant" || event.Message.Model == syntheticModel {
		return
	}
	if s.model == "" { // the model asked for, as in the end record, if known
		s.model = event.Message.Model
	}
	usage := event.Message.Usage
	if total := usage.Input + usage.CacheCreate + usage.CacheRead + usage.Output; total > 0 {
		s.tokens = total
	}
	for _, block := range event.Message.Content {
		var kind struct{ Type string }
		if json.Unmarshal(block, &kind) == nil && strings.HasSuffix(kind.Type, "tool_use") {
			s.toolCalls++
			s.lastTool = block
		}
	}
}

func (s *workflowAgentStat) lastToolLabel() string {
	value, err := jsoncompat.Unmarshal(s.lastTool)
	block, _ := value.(*jsoncompat.Object)
	if err != nil || block == nil {
		return ""
	}
	label, _, _ := strings.Cut(agentToolLabel(block, ""), "\n")
	return label
}

// progress describes a run for the client: phases, agents, and what each agent
// is at. stats carries the transcripts read so far between calls.
func (r *workflowRun) progress(stats map[string]*workflowAgentStat, now time.Time) *jsoncompat.Object {
	summary := r.summary()
	agents, phases, status := []workflowAgent{}, []workflowPhase(nil), workflowAgentRunning
	tokens, toolCalls := int64(0), int64(0)
	if summary != nil {
		agents, phases, status = summary.agents(), summary.Phases, summary.rowStatus()
		tokens, toolCalls = summary.TotalTokens, summary.TotalToolCalls
	} else {
		if script := r.scriptPath(); script != "" {
			if data, err := os.ReadFile(script); err == nil {
				phases = scriptPhases(string(data))
			}
		}
		if r.ended != "" {
			status = r.ended
		}
		agents = r.journalAgents()
		budget := int64(workflowScanBudget)
		for index := range agents {
			agent := &agents[index]
			stat := stats[agent.id]
			if stat == nil {
				stat = &workflowAgentStat{}
				stats[agent.id] = stat
			}
			agent.activeAt = stat.update(r, agent.id, &budget)
			agent.startedAt, agent.tokens, agent.toolCalls = stat.startedAt, stat.tokens, stat.toolCalls
			agent.model, agent.kind = stat.model, stat.kind
			if agent.label == "" {
				agent.label = stat.label
			}
			if agent.phase == "" {
				agent.phase = stat.phase
			}
			if agent.state == workflowAgentRunning && r.ended != "" {
				agent.state = workflowAgentStopped
			}
			if agent.state == workflowAgentRunning {
				agent.lastTool = stat.lastToolLabel()
			} else if agent.startedAt > 0 {
				agent.durationMs = max(0, agent.activeAt-agent.startedAt)
			}
			tokens += agent.tokens
			toolCalls += agent.toolCalls
		}
	}
	result := jsoncompat.NewObject()
	result.Set("status", status)
	result.Set("now", jsoncompat.Num64(now.UnixMilli()))
	if !r.launchedAt.IsZero() {
		result.Set("startedAt", jsoncompat.Num64(r.launchedAt.UnixMilli()))
	}
	if summary != nil {
		result.Set("durationMs", jsoncompat.Num64(summary.DurationMs))
	}
	result.Set("tokens", jsoncompat.Num64(tokens))
	result.Set("toolCalls", jsoncompat.Num64(toolCalls))
	phaseList := &jsoncompat.Array{}
	for _, phase := range phases {
		row := jsoncompat.NewObject()
		row.Set("title", phase.Title)
		row.Set("detail", phase.Detail)
		phaseList.Items = append(phaseList.Items, row)
	}
	result.Set("phases", phaseList)
	agentList := &jsoncompat.Array{}
	for _, agent := range agents {
		row := jsoncompat.NewObject()
		for _, field := range [...]struct{ key, value string }{{"id", agent.id}, {"label", agent.label}, {"phase", agent.phase},
			{"type", agent.kind}, {"model", agent.model}, {"state", agent.state}, {"lastTool", agent.lastTool}} {
			row.Set(field.key, field.value)
		}
		for _, field := range [...]struct {
			key   string
			value int64
		}{{"startedAt", agent.startedAt}, {"activeAt", agent.activeAt}, {"durationMs", agent.durationMs},
			{"tokens", agent.tokens}, {"toolCalls", agent.toolCalls}} {
			row.Set(field.key, jsoncompat.Num64(field.value))
		}
		agentList.Items = append(agentList.Items, row)
	}
	result.Set("agents", agentList)
	return result
}

// agentLog reads one chunk of an agent's steps. The first read brings the
// agent's task along, and every read its result once there is one.
func (r *workflowRun) agentLog(agentID string, after int64) (*jsoncompat.Object, error) {
	if !taskIDPattern.MatchString(agentID) {
		return nil, ErrTaskOutputUnknown
	}
	path := r.agentPath(agentID)
	result, err := readAgentLog(taskSource{path: path}, r.taskID, after)
	if err != nil {
		return nil, err
	}
	result.Set("agent", agentID)
	if after < 0 {
		result.Set("prompt", clipRunes(workflowPrompt(path), workflowResultRunes))
	}
	if text := r.agentResult(agentID); text != "" {
		result.Set("result", clipRunes(text, workflowResultRunes))
	}
	return result, nil
}

func (r *workflowRun) agentResult(agentID string) string {
	raw := json.RawMessage(nil)
	r.eachJournal(func(entry journalEntry) {
		if entry.AgentID == agentID && entry.Type == "result" {
			raw = entry.Result
		}
	})
	text := ""
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var out bytes.Buffer
	if json.Indent(&out, raw, "", "  ") != nil {
		return ""
	}
	return out.String()
}

const (
	workflowFrame     = "[Workflow harness — "
	workflowTaskFrame = workflowFrame + "computed task]"
)

// workflowPrompt returns the task an agent was given. Claude Code wraps it: one
// record relays the person's request, the next one holds the script's text,
// indented under a paragraph for the model. Only that text is the task.
func workflowPrompt(path string) string {
	prompt, read := "", 0
	_, _ = eachLine(path, 0, func(line []byte) bool {
		if read += len(line); read > workflowPromptScan || bytes.Contains(line, assistantRecord) {
			return false
		}
		value, err := jsoncompat.Unmarshal(line)
		event, _ := value.(*jsoncompat.Object)
		if err != nil || event == nil || event.MustGet("type") != "user" {
			return true
		}
		message, _ := event.MustGet("message").(*jsoncompat.Object)
		if message == nil {
			return true
		}
		text := acpview.Text(message.MustGet("content"))
		if !strings.HasPrefix(text, workflowTaskFrame) {
			if prompt == "" && !strings.HasPrefix(text, workflowFrame) {
				prompt = text
			}
			return true
		}
		_, body, _ := strings.Cut(text, "\n")
		lines := strings.Split(body, "\n")
		for index, line := range lines {
			lines[index] = strings.TrimPrefix(line, "  ")
		}
		prompt = strings.Join(lines, "\n")
		return false
	})
	return strings.TrimSpace(prompt)
}
