package httpd

// Background ! command runs (docs/specs/chat-and-timeline.md §4.3). A run owns
// one child process group; readers poll its bounded output and timeline meta
// carries its state, so no request ever waits on the command itself. When it
// ends the gateway queues the result message for the agent itself: the page
// that started the command may already be closed.

import (
	"context"
	"errors"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/submission"
	"github.com/google/uuid"
)

const (
	shellStatusRunning   = "running"
	shellStatusCompleted = "completed"
	shellStatusFailed    = "failed"
	shellStatusCancelled = "cancelled"

	// shellRunRetain bounds how long a finished run stays on the timeline
	// once nothing is waiting on it any more: its result message was
	// delivered, or it left the queue.
	shellRunRetain = 2 * time.Minute
	// shellRunStopGrace is how long a stopped command gets to exit on the
	// terminate signal before the whole group is killed.
	shellRunStopGrace = 5 * time.Second
	// shellRunMaxWait caps one output long-poll.
	shellRunMaxWait = 10 * time.Second
	// shellRunScanMessages bounds the search for the result message (newest
	// user messages first) when deciding that a delivered run has been
	// replaced by its own card.
	shellRunScanMessages = 40

	// shellDeliveryPending is a finished run's delivery until its result
	// message is written: there is no ledger entry to read yet, which must
	// not pass for a result nobody is going to send.
	shellDeliveryPending = "pending"
)

// errShellStopped replaces a start that was cancelled before it launched.
var errShellStopped = errors.New("命令启动前已被停止")

// shellRun is one ! command started for a thread. mu guards every field
// below it: the copying goroutines append to the buffers while HTTP readers
// and the timeline take snapshots.
type shellRun struct {
	id           string
	threadID     string
	command      string
	cwd          string
	startedAt    time.Time
	submissionID string
	deliver      bool // queue the result message for the agent when done

	mu            sync.Mutex
	status        string
	exitCode      int
	stopping      bool
	stdout        *shellBuffer
	stderr        *shellBuffer
	endedAt       time.Time
	acceptedAt    time.Time
	abandoned     bool   // its session is gone or the gateway is stopping: never deliver
	delivery      string // outcome of the gateway's own enqueue, once it ended
	deliveryError string
	text          string // the result message
	changed       chan struct{}
	done          chan struct{}
	cmd           *exec.Cmd
}

// shellRunResult is the finished record both the result message and the
// legacy synchronous response are built from.
type shellRunResult struct {
	command         string
	cwd             string
	exitCode        int
	cancelled       bool
	stdout          string
	stderr          string
	stdoutTruncated bool
	stderrTruncated bool
}

func newShellRun(id, threadID, command, cwd string, deliver bool) *shellRun {
	run := &shellRun{id: id, threadID: threadID, command: command, cwd: cwd,
		startedAt: time.Now(), deliver: deliver, status: shellStatusRunning,
		stdout: &shellBuffer{limit: shellOutputLimit}, stderr: &shellBuffer{limit: shellOutputLimit},
		changed: make(chan struct{}), done: make(chan struct{})}
	// One result message per run: a redelivery attempt finds the ledger entry.
	run.submissionID = uuid.NewSHA1(uuid.NameSpaceURL,
		[]byte("mobile-bridge:shell:"+threadID+":"+id)).String()
	return run
}

// closeChangedLocked wakes output readers; callers hold run.mu.
func (run *shellRun) closeChangedLocked() {
	close(run.changed)
	run.changed = make(chan struct{})
}

// shellRunWriter pipes one output stream into a run buffer.
type shellRunWriter struct {
	run    *shellRun
	buffer *shellBuffer
}

func (w *shellRunWriter) Write(data []byte) (int, error) {
	w.run.mu.Lock()
	defer w.run.mu.Unlock()
	before, truncated := w.buffer.buffer.Len(), w.buffer.truncated
	n, err := w.buffer.Write(data)
	// Output past the cap changes nothing a reader can see; don't wake them.
	if w.buffer.buffer.Len() != before || w.buffer.truncated != truncated {
		w.run.closeChangedLocked()
	}
	return n, err
}

// revision numbers the output a reader may already hold. It stops moving
// once both buffers are full, so a reader holding the cap waits for the end.
func (run *shellRun) revisionLocked() int {
	revision := run.stdout.buffer.Len() + run.stderr.buffer.Len()
	if run.stdout.truncated {
		revision++
	}
	if run.stderr.truncated {
		revision++
	}
	return revision
}

func (run *shellRun) running() bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.status == shellStatusRunning
}

// start launches the process group. A run stopped before this point never
// launches; the caller finishes it either way.
func (run *shellRun) start() error {
	command := shellCommandContext(context.Background(), run.cwd, run.command)
	configureShellProcess(command)
	command.Stdout = &shellRunWriter{run: run, buffer: run.stdout}
	command.Stderr = &shellRunWriter{run: run, buffer: run.stderr}
	run.mu.Lock()
	defer run.mu.Unlock()
	run.cmd = command
	if run.stopping {
		return errShellStopped
	}
	return command.Start()
}

// finish records the outcome exactly once. A clean exit stays a success even
// when Stop raced it; anything else after a stop request is a cancellation.
func (run *shellRun) finish(err error) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.status != shellStatusRunning {
		return
	}
	run.stopping = run.stopping && err != nil
	switch {
	case err == nil:
		run.status, run.exitCode = shellStatusCompleted, 0
	case run.stopping:
		run.status, run.exitCode = shellStatusCancelled, -1
	default:
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			run.status, run.exitCode = shellStatusFailed, exitError.ExitCode()
		} else {
			run.status, run.exitCode = shellStatusFailed, 127
			_, _ = run.stderr.Write([]byte(err.Error()))
		}
	}
	run.endedAt = time.Now()
	run.text = shellEnvelope(run.resultLocked(), submission.MaxBytes)
	if run.deliver {
		run.delivery = shellDeliveryPending
	}
	run.closeChangedLocked()
	close(run.done)
}

// stop terminates the process group; force skips the grace period.
func (run *shellRun) stop(force bool) bool {
	run.mu.Lock()
	if run.status != shellStatusRunning {
		run.mu.Unlock()
		return false
	}
	run.stopping = true
	command := run.cmd
	run.mu.Unlock()
	if command == nil {
		return true
	}
	if force {
		_ = killShellGroup(command)
		return true
	}
	_ = terminateShellGroup(command)
	go func() {
		select {
		case <-run.done:
		case <-time.After(shellRunStopGrace):
			_ = killShellGroup(command)
		}
	}()
	return true
}

func (run *shellRun) resultLocked() shellRunResult {
	return shellRunResult{command: run.command, cwd: run.cwd, exitCode: run.exitCode,
		cancelled:       run.status == shellStatusCancelled,
		stdout:          strings.ToValidUTF8(run.stdout.buffer.String(), "�"),
		stderr:          strings.ToValidUTF8(run.stderr.buffer.String(), "�"),
		stdoutTruncated: run.stdout.truncated, stderrTruncated: run.stderr.truncated}
}

func (run *shellRun) setDelivery(status, message string) {
	run.mu.Lock()
	run.delivery, run.deliveryError = status, message
	run.mu.Unlock()
}

// view is one reader's snapshot of the run itself; the delivery state comes
// from the ledger and is added by the caller. summary omits the output.
func (run *shellRun) view(summary bool) *jsoncompat.Object {
	run.mu.Lock()
	status, exitCode := run.status, run.exitCode
	startedAt, endedAt := run.startedAt, run.endedAt
	revision := run.revisionLocked()
	var result shellRunResult
	if !summary {
		result = run.resultLocked()
	}
	run.mu.Unlock()
	view := jsoncompat.NewObject()
	view.Set("id", run.id)
	view.Set("command", run.command)
	view.Set("cwd", run.cwd)
	view.Set("status", status)
	view.Set("exitCode", jsoncompat.Num(exitCode))
	view.Set("startedAt", jsoncompat.Num64(startedAt.UnixMilli()))
	if !endedAt.IsZero() {
		view.Set("durationMs", jsoncompat.Num64(endedAt.Sub(startedAt).Milliseconds()))
	}
	if summary {
		return view
	}
	view.Set("stdout", result.stdout)
	view.Set("stderr", result.stderr)
	view.Set("stdoutTruncated", result.stdoutTruncated)
	view.Set("stderrTruncated", result.stderrTruncated)
	view.Set("revision", jsoncompat.Num(revision))
	return view
}

// waitOutput blocks until the output moves past after, the command ends, the
// request goes away or the timeout passes.
func (run *shellRun) waitOutput(ctx context.Context, after int, timeout time.Duration) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		run.mu.Lock()
		changed := run.changed
		waiting := run.status == shellStatusRunning && run.revisionLocked() == after
		run.mu.Unlock()
		if !waiting {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-run.done:
			return
		case <-changed:
		case <-deadline.C:
			return
		}
	}
}

// shellRunThread is one thread's runs plus the revision the timeline cache
// compares to notice state changes between its throttled checks.
type shellRunThread struct {
	runs     map[string]*shellRun
	revision uint64
}

func (s *Server) shellRevision(threadID string) uint64 {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	if thread := s.shellThreads[threadID]; thread != nil {
		return thread.revision
	}
	return 0
}

func (s *Server) shellRunLookup(threadID, id string) *shellRun {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	thread := s.shellThreads[threadID]
	if thread == nil {
		return nil
	}
	return thread.runs[id]
}

// shellRunThreadRuns copies one thread's runs, oldest first.
func (s *Server) shellRunThreadRuns(threadID string) []*shellRun {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	thread := s.shellThreads[threadID]
	if thread == nil {
		return nil
	}
	runs := make([]*shellRun, 0, len(thread.runs))
	for _, run := range thread.runs {
		runs = append(runs, run)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].startedAt.Before(runs[j].startedAt) })
	return runs
}

func (s *Server) shellRunDrop(threadID string, ids ...string) bool {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	thread := s.shellThreads[threadID]
	if thread == nil {
		return false
	}
	dropped := false
	for _, id := range ids {
		if thread.runs[id] != nil {
			delete(thread.runs, id)
			dropped = true
		}
	}
	if dropped {
		s.closeShellChangedLocked()
		thread.revision++
	}
	if len(thread.runs) == 0 {
		delete(s.shellThreads, threadID)
	}
	return dropped
}

// shellRunWatch returns the channel the next ! command change closes. One
// broadcast for all threads: a woken waiter re-checks its own thread, and a
// wake it never sees is still caught by the refresh that follows.
func (s *Server) shellRunWatch() <-chan struct{} {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	if s.shellChanged == nil {
		s.shellChanged = make(chan struct{})
	}
	return s.shellChanged
}

func (s *Server) closeShellChangedLocked() {
	if s.shellChanged != nil {
		close(s.shellChanged)
	}
	s.shellChanged = make(chan struct{})
}

func (s *Server) bumpShellRevision(threadID string) {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	s.closeShellChangedLocked()
	if thread := s.shellThreads[threadID]; thread != nil {
		thread.revision++
	}
}

// shellRunStart launches a ! command and returns at once. A command that
// cannot start still becomes a finished run (exit 127), matching the record a
// synchronous caller receives for the same failure.
func (s *Server) shellRunStart(threadID, id, command, cwd string, deliver bool) *shellRun {
	run := newShellRun(id, threadID, command, cwd, deliver)
	s.shellMu.Lock()
	if s.shellThreads == nil {
		s.shellThreads = map[string]*shellRunThread{}
	}
	thread := s.shellThreads[threadID]
	if thread == nil {
		thread = &shellRunThread{runs: map[string]*shellRun{}}
		s.shellThreads[threadID] = thread
	}
	thread.runs[id] = run
	thread.revision++
	s.closeShellChangedLocked()
	s.shellMu.Unlock()
	if err := run.start(); err != nil {
		run.finish(err)
		s.deliverFinishedRun(run, deliver)
		return run
	}
	go func() {
		run.finish(run.cmd.Wait())
		s.deliverFinishedRun(run, deliver)
	}()
	return run
}

// abandon keeps a run's result from reaching an agent: its session is being
// deleted, or the gateway is stopping and cannot follow through.
func (run *shellRun) abandon() {
	run.mu.Lock()
	run.abandoned = true
	run.mu.Unlock()
}

func (run *shellRun) isAbandoned() bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.abandoned
}

// deliverFinishedRun shows the outcome at once (the view sequence did not
// move) and, for runs the page follows, hands the result to the agent.
func (s *Server) deliverFinishedRun(run *shellRun, deliver bool) {
	if !deliver {
		return
	}
	s.bumpShellRevision(run.threadID)
	s.deliverShellRun(run)
}

// shellRunCancelThread ends every run of a deleted session and forgets them;
// a deleted session must never receive another result message, including a
// delivery that was already in flight.
func (s *Server) shellRunCancelThread(threadID string) {
	runs := s.shellRunThreadRuns(threadID)
	for _, run := range runs {
		run.abandon()
		run.stop(true)
	}
	s.shellRunDrop(threadID, shellRunIDs(runs)...)
}

// StopShellRuns terminates every running ! command at gateway shutdown: the
// process that would deliver their results is going away.
func (s *Server) StopShellRuns() {
	s.shellMu.Lock()
	runs := []*shellRun{}
	for _, thread := range s.shellThreads {
		for _, run := range thread.runs {
			runs = append(runs, run)
		}
	}
	s.shellMu.Unlock()
	for _, run := range runs {
		run.abandon()
		run.stop(false)
	}
	deadline := time.Now().Add(time.Second)
	for _, run := range runs {
		if !waitShellRun(run, time.Until(deadline)) {
			run.stop(true)
		}
	}
}

func waitShellRun(run *shellRun, timeout time.Duration) bool {
	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-run.done:
		return true
	case <-timer.C:
		return false
	}
}

func shellRunIDs(runs []*shellRun) []string {
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, run.id)
	}
	return ids
}

// deliverShellRun queues the result message for the agent and tries to
// dispatch it now, so an idle agent gets it at once instead of on the next
// maintain pass. The ledger is the record from here on: retries of this step
// find the same entry.
func (s *Server) deliverShellRun(run *shellRun) {
	if run.isAbandoned() {
		run.setDelivery(SubCancelled, "")
		return
	}
	run.mu.Lock()
	text := run.text
	run.mu.Unlock()
	if s.hiddenSession(run.threadID) {
		run.setDelivery(SubCancelled, "")
		return
	}
	if s.Queue == nil {
		run.setDelivery(SubFailed, "当前网关未启用排队发送")
		return
	}
	// The queue card shows the command, never the raw result message.
	if _, _, err := s.Queue.enqueueShell(run.threadID, run.submissionID, text, run.command); err != nil {
		run.setDelivery(SubFailed, err.Error())
		return
	}
	// From here the ledger entry is the record of the result message.
	run.setDelivery("", "")
	s.bumpShellRevision(run.threadID)
	s.safeDispatchQueuedPass()
	s.bumpShellRevision(run.threadID)
}

// shellRunDelivery reports where the result message stands, with the error
// text when it failed. The ledger is the source of truth once the message was
// queued; the run only remembers an enqueue that never produced an entry.
func (s *Server) shellRunDelivery(run *shellRun) (string, string) {
	if delivery, failure := run.ownDelivery(); delivery != "" {
		return delivery, failure
	}
	return s.ledgerDelivery(run)
}

func (run *shellRun) ownDelivery() (string, string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.delivery, run.deliveryError
}

// ledgerDelivery reads the result message's ledger entry; "" while there is
// none to read.
func (s *Server) ledgerDelivery(run *shellRun) (string, string) {
	if s.Queue == nil {
		return "", ""
	}
	entry := s.Queue.get(run.threadID, run.submissionID)
	if entry == nil {
		// The run already queued its message (a pending one says so itself),
		// so the ledger forgot the thread: nothing is pending.
		return SubCancelled, ""
	}
	if entry.Error != "" {
		return entry.Status, entry.Error
	}
	return entry.Status, entry.LastQueueError
}

// shellRunView is what a reader sees: the run plus, once it ended, where its
// result message stands.
func (s *Server) shellRunView(run *shellRun, summary bool) *jsoncompat.Object {
	view := run.view(summary)
	if run.deliver && view.MustGet("status") != shellStatusRunning {
		delivery, failure := s.shellRunDelivery(run)
		view.Set("delivery", delivery)
		if failure != "" {
			view.Set("error", failure)
		}
		view.Set("submissionId", run.submissionID)
	}
	return view
}

// shellRunExpired reports a finished run nobody waits for any more.
func (s *Server) shellRunExpired(run *shellRun) bool {
	run.mu.Lock()
	running, endedAt, acceptedAt := run.status == shellStatusRunning, run.endedAt, run.acceptedAt
	run.mu.Unlock()
	if running {
		return false
	}
	delivery, _ := s.shellRunDelivery(run)
	switch delivery {
	case SubAccepted:
		// Give the result message time to reach the view before the card goes.
		if acceptedAt.IsZero() {
			run.mu.Lock()
			run.acceptedAt = time.Now()
			run.mu.Unlock()
			return false
		}
		return time.Since(acceptedAt) >= shellRunRetain
	case SubQueued, SubUnknown, SubFailed:
		return false
	default:
		return time.Since(endedAt) >= shellRunRetain
	}
}

// shellRunsMeta lists the thread's run cards for timeline meta. Runs that
// expired are dropped here, on the reader's schedule: nobody else visits an
// idle chat to retire them.
func (s *Server) shellRunsMeta(threadID string) *jsoncompat.Array {
	runs := s.shellRunThreadRuns(threadID)
	rows := &jsoncompat.Array{}
	expired := []*shellRun{}
	for _, run := range runs {
		if !run.deliver {
			continue
		}
		if s.shellRunExpired(run) {
			expired = append(expired, run)
			continue
		}
		rows.Items = append(rows.Items, s.shellRunView(run, true))
	}
	if len(expired) > 0 {
		s.shellRunDrop(threadID, shellRunIDs(expired)...)
	}
	return rows
}

// shellRunsSeen lists delivered runs whose result message is in the view.
// From then on the message's own command card replaces the run card in the
// same place, so the swap is invisible.
func (s *Server) shellRunsSeen(threadID string, view *jsoncompat.Object) []string {
	needles := map[string]string{}
	for _, run := range s.shellRunThreadRuns(threadID) {
		if run.running() || !run.deliver {
			continue
		}
		if delivery, _ := s.shellRunDelivery(run); delivery == SubAccepted {
			needles[run.id] = "! " + run.command + "\n" + shellPrompt + "\n" + shellOpen
		}
	}
	if len(needles) == 0 {
		return nil
	}
	turns, _ := view.MustGet("turns").(*jsoncompat.Array)
	if turns == nil {
		return nil
	}
	seen := []string{}
	visited := 0
	for index := len(turns.Items) - 1; index >= 0 && len(needles) > 0 && visited < shellRunScanMessages; index-- {
		turn, _ := turns.Items[index].(*jsoncompat.Object)
		if turn == nil {
			continue
		}
		messages, _ := turn.MustGet("messages").(*jsoncompat.Array)
		if messages == nil {
			continue
		}
		for position := len(messages.Items) - 1; position >= 0 && len(needles) > 0 && visited < shellRunScanMessages; position-- {
			message, _ := messages.Items[position].(*jsoncompat.Object)
			if message == nil {
				continue
			}
			if role, _ := message.MustGet("role").(string); role != "user" {
				continue
			}
			// Only the newest messages can hold a result that was just sent.
			visited++
			text, _ := message.MustGet("text").(string)
			if !strings.Contains(text, shellOpen) {
				continue
			}
			for id, needle := range needles {
				if strings.Contains(text, needle) {
					seen = append(seen, id)
					delete(needles, id)
				}
			}
		}
	}
	return seen
}
