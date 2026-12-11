package httpd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/submission"
	"github.com/google/uuid"
)

type shellTestBridge struct {
	SessionBridge
	cwd string
}

func (b *shellTestBridge) ForHost(string) (SessionBridge, error) { return b, nil }

func (b *shellTestBridge) View(string) any {
	view := jsoncompat.NewObject()
	view.Set("cwd", b.cwd)
	return view
}

func shellRouteServer(t *testing.T, cwd string) (*Server, string, string) {
	t.Helper()
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.Bridge = &shellTestBridge{SessionBridge: NewScriptedBridge(), cwd: cwd}
	return server, token, csrf
}

func TestShellRouteExecutesInSessionDirectoryAndReturnsFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	cwd := t.TempDir()
	server, token, csrf := shellRouteServer(t, cwd)
	body, _ := json.Marshal(map[string]string{"command": `printf 'out:%s' "$PWD"; printf 'err:<&>' >&2; exit 7`})
	response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/thread/shell?host=local", string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		Command  string `json:"command"`
		Cwd      string `json:"cwd"`
		ExitCode int    `json:"exitCode"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Cwd != cwd || result.Stdout != "out:"+cwd || result.Stderr != "err:<&>" || result.ExitCode != 7 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Command == "" {
		t.Fatal("the original command must be preserved for the follow-up prompt")
	}
}

func TestShellRouteRejectsMissingInputAndDirectory(t *testing.T) {
	server, token, csrf := shellRouteServer(t, "")
	for _, test := range []struct {
		name string
		cwd  string
		body string
		want int
	}{
		{name: "empty", cwd: t.TempDir(), body: `{"command":"  "}`, want: http.StatusBadRequest},
		{name: "too long", cwd: t.TempDir(), body: `{"command":"` + strings.Repeat("x", shellCommandLimit+1) + `"}`, want: http.StatusBadRequest},
		{name: "no cwd", body: `{"command":"pwd"}`, want: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			server.Bridge = &shellTestBridge{SessionBridge: NewScriptedBridge(), cwd: test.cwd}
			response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/thread/shell?host=local", test.body)
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestShellBufferKeepsPrefixAndReportsTruncation(t *testing.T) {
	buffer := &shellBuffer{limit: 4}
	if n, err := buffer.Write([]byte("abcdef")); n != 6 || err != nil {
		t.Fatalf("write n=%d err=%v", n, err)
	}
	if n, err := buffer.Write([]byte("z")); n != 1 || err != nil {
		t.Fatalf("discard n=%d err=%v", n, err)
	}
	if buffer.buffer.String() != "abcd" || !buffer.truncated {
		t.Fatalf("buffer=%q truncated=%v", buffer.buffer.String(), buffer.truncated)
	}
}

// --- background runs (docs/specs/chat-and-timeline.md §4.3) ---

const shellTestThread = "shell-run-thread"

func shellJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, response.Body.String())
	}
	return value
}

// shellText reads a decoded JSON value as its literal text, so numbers and
// strings compare the same way the wire shows them.
func shellText(value any) string {
	switch typed := value.(type) {
	case json.Number:
		return typed.String()
	case string:
		return typed
	case nil:
		return ""
	}
	return fmt.Sprint(value)
}

func startShellRun(t *testing.T, server *Server, token, csrf, command string) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"command": command, "async": true, "id": uuid.NewString()})
	response := featureRequest(server, token, csrf, http.MethodPost,
		"/api/sessions/"+shellTestThread+"/shell?host=local", string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	return shellJSON(t, response)
}

func readShellRun(t *testing.T, server *Server, token, runID, query string) map[string]any {
	t.Helper()
	response := featureRequest(server, token, "", http.MethodGet,
		"/api/sessions/"+shellTestThread+"/shell?host=local&run="+runID+query, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	return shellJSON(t, response)
}

func TestShellRouteAsyncRunReturnsAtOnceAndFollowsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	server, token, csrf := shellRouteServer(t, t.TempDir())
	started := time.Now()
	run := startShellRun(t, server, token, csrf, `printf out; sleep 0.4; printf err >&2; exit 3`)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("the start request waited for the command: %v", elapsed)
	}
	if shellText(run["status"]) != "running" || shellText(run["id"]) == "" {
		t.Fatalf("unexpected start response: %v", run)
	}
	state := awaitShellRun(t, server, token, shellText(run["id"]))
	if shellText(state["status"]) != "failed" || shellText(state["exitCode"]) != "3" ||
		shellText(state["stdout"]) != "out" || shellText(state["stderr"]) != "err" {
		t.Fatalf("unexpected final state: %v", state)
	}
	if missing := readShellRunMissing(t, server, token, uuid.NewString()); missing != http.StatusNotFound {
		t.Fatalf("unknown run status=%d", missing)
	}
	// Delivery follows asynchronously; let it land before the temp dir goes.
	waitFor(t, "the result message", func() bool {
		return len(server.Queue.threadEntries(shellTestThread)) == 1
	})
}

// awaitShellRun follows a run the way the page does, reading again whenever
// the output moves, until the command ends.
func awaitShellRun(t *testing.T, server *Server, token, runID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	after := -1
	for {
		state := readShellRun(t, server, token, runID, fmt.Sprintf("&after=%d&wait=5", after))
		if shellText(state["status"]) != shellStatusRunning {
			return state
		}
		if time.Now().After(deadline) {
			t.Fatalf("the command did not end: %v", state)
		}
		after, _ = strconv.Atoi(shellText(state["revision"]))
	}
}

func readShellRunMissing(t *testing.T, server *Server, token, runID string) int {
	t.Helper()
	response := featureRequest(server, token, "", http.MethodGet,
		"/api/sessions/"+shellTestThread+"/shell?host=local&run="+runID, "")
	return response.Code
}

func TestShellRouteAsyncRunNeverExecutesTwiceForOneID(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	server, token, csrf := shellRouteServer(t, t.TempDir())
	id := uuid.NewString()
	body, _ := json.Marshal(map[string]any{"command": "printf once", "async": true, "id": id})
	target := "/api/sessions/" + shellTestThread + "/shell?host=local"
	first := featureRequest(server, token, csrf, http.MethodPost, target, string(body))
	second := featureRequest(server, token, csrf, http.MethodPost, target, string(body))
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("statuses %d/%d: %s", first.Code, second.Code, second.Body.String())
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("a retry answered with another run: %s vs %s", first.Body.String(), second.Body.String())
	}
	other, _ := json.Marshal(map[string]any{"command": "printf twice", "async": true, "id": id})
	if response := featureRequest(server, token, csrf, http.MethodPost, target, string(other)); response.Code != http.StatusBadRequest {
		t.Fatalf("same id for another command status=%d body=%s", response.Code, response.Body.String())
	}
	invalid, _ := json.Marshal(map[string]any{"command": "printf hi", "async": true, "id": "not-a-uuid"})
	if response := featureRequest(server, token, csrf, http.MethodPost, target, string(invalid)); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestShellRunStopEndsTheWholeProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	server, token, csrf := shellRouteServer(t, t.TempDir())
	// The background child holds the output pipe: killing only the shell
	// would leave the run waiting on it.
	run := startShellRun(t, server, token, csrf, "sleep 30 & echo started; wait")
	runID := shellText(run["id"])
	body, _ := json.Marshal(map[string]any{"run": runID, "action": "cancel"})
	stopped := time.Now()
	response := featureRequest(server, token, csrf, http.MethodPost,
		"/api/sessions/"+shellTestThread+"/shell?host=local", string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	state := awaitShellRun(t, server, token, runID)
	if shellText(state["status"]) != "cancelled" || shellText(state["exitCode"]) != "-1" {
		t.Fatalf("unexpected cancelled state: %v", state)
	}
	if elapsed := time.Since(stopped); elapsed > 5*time.Second {
		t.Fatalf("stop did not end the process group promptly: %v", elapsed)
	}
	// A stopped command still tells the agent it ran.
	waitFor(t, "the stopped command's result message", func() bool {
		return len(server.Queue.threadEntries(shellTestThread)) == 1
	})
	if text := server.Queue.threadEntries(shellTestThread)[0].Text; !strings.Contains(text, "<cancelled>true</cancelled>") ||
		!strings.Contains(text, "<exit-code>-1</exit-code>") {
		t.Fatalf("the result message must record the cancellation: %q", text)
	}
}

// A run whose session is deleted, or that is still running when the gateway
// stops, ends without leaving a result message for an agent.
func TestShellRunOfAGoneSessionOrStoppingGatewayIsNotDelivered(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	for _, test := range []struct {
		name   string
		gone   func(*Server, string)
		forget bool
	}{
		{name: "session deleted", gone: func(server *Server, threadID string) { server.shellRunCancelThread(threadID) }, forget: true},
		{name: "gateway stopping", gone: func(server *Server, _ string) { server.StopShellRuns() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, token, csrf := shellRouteServer(t, t.TempDir())
			run := startShellRun(t, server, token, csrf, "sleep 30")
			runID := shellText(run["id"])
			tracked := server.shellRunLookup(shellTestThread, runID)
			test.gone(server, shellTestThread)
			if !waitShellRun(tracked, 5*time.Second) {
				t.Fatal("the command outlived what started it")
			}
			// The delivery decision is the run's own record until a message is
			// queued; a queued message never sets it.
			waitFor(t, "the run's delivery decision", func() bool {
				delivery, _ := tracked.ownDelivery()
				return delivery != "" && delivery != shellDeliveryPending
			})
			if delivery, _ := server.shellRunDelivery(tracked); delivery != SubCancelled {
				t.Fatalf("delivery=%q: the result must stay with the gateway", delivery)
			}
			if entries := server.Queue.threadEntries(shellTestThread); len(entries) != 0 {
				t.Fatalf("a gone session received a result message: %+v", entries[0])
			}
			if forgot := server.shellRunLookup(shellTestThread, runID) == nil; forgot != test.forget {
				t.Fatalf("run forgotten=%v want=%v", forgot, test.forget)
			}
		})
	}
}

// Between the command's exit and the write of its result message the run has
// no delivery to report: a reader must not see it as one nobody sends, nor
// retire its card.
func TestShellRunDeliveryIsPendingUntilTheResultMessageIsWritten(t *testing.T) {
	server, _, _ := shellRouteServer(t, t.TempDir())
	run := newShellRun(uuid.NewString(), shellTestThread, "printf hi", t.TempDir(), true)
	run.finish(nil)
	if delivery, _ := server.shellRunDelivery(run); delivery != shellDeliveryPending {
		t.Fatalf("delivery before the write=%q", delivery)
	}
	if shellText(server.shellRunView(run, false).MustGet("delivery")) != shellDeliveryPending {
		t.Fatal("a reader of the finished run must not be told nobody sends it")
	}
	if server.shellRunExpired(run) {
		t.Fatal("a run whose result is still being written must keep its card")
	}
	server.deliverShellRun(run)
	waitFor(t, "the queued result message", func() bool {
		return server.Queue.get(shellTestThread, run.submissionID) != nil
	})
	if delivery, _ := server.shellRunDelivery(run); delivery == "" || delivery == shellDeliveryPending {
		t.Fatalf("delivery after the write=%q", delivery)
	}
	if server.shellRunExpired(run) {
		t.Fatal("a queued result message keeps the run's card until it is sent")
	}
}

func TestShellRunResultIsQueuedForTheAgentAsItsCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	server, token, csrf := shellRouteServer(t, t.TempDir())
	run := startShellRun(t, server, token, csrf, `printf hi; printf bad >&2; exit 7`)
	state := awaitShellRun(t, server, token, shellText(run["id"]))
	submissionID := shellText(state["submissionId"])
	if shellText(state["status"]) != "failed" || submissionID == "" {
		t.Fatalf("unexpected finished state: %v", state)
	}
	waitFor(t, "the queued result message", func() bool {
		return server.Queue.get(shellTestThread, submissionID) != nil
	})
	entry := server.Queue.get(shellTestThread, submissionID)
	if entry.Status != SubQueued || entry.Mode != "queue" || entry.WorkMode != "default" ||
		entry.ShellCommand != "printf hi; printf bad >&2; exit 7" {
		t.Fatalf("unexpected ledger entry: %+v", entry)
	}
	// The message is the record the phone parses into a command card.
	prefix := "! printf hi; printf bad >&2; exit 7\n" + shellPrompt + "\n" + shellOpen + "\n"
	if !strings.HasPrefix(entry.Text, prefix) || !strings.Contains(entry.Text, "<exit-code>7</exit-code>") ||
		!strings.HasSuffix(entry.Text, shellClose) {
		t.Fatalf("unexpected result message: %q", entry.Text)
	}
	cards := server.Queue.meta(shellTestThread)
	if len(cards.Items) != 1 {
		t.Fatalf("queue cards=%d", len(cards.Items))
	}
	card, _ := cards.Items[0].(*jsoncompat.Object)
	if card.MustGet("text") != "! printf hi; printf bad >&2; exit 7" ||
		card.MustGet("shellCommand") != true || card.MustGet("editable") != false {
		t.Fatalf("the queue card must show the command, not the message: %s", jsoncompat.EncodePythonDefault(card))
	}
	// A second run of the same command is another message.
	again := startShellRun(t, server, token, csrf, "printf hi")
	waitFor(t, "the second result message", func() bool {
		return len(server.Queue.threadEntries(shellTestThread)) == 2
	})
	second := awaitShellRun(t, server, token, shellText(again["id"]))
	if shellText(second["submissionId"]) == submissionID {
		t.Fatalf("two runs share one result message: %v", second)
	}
}

func TestShellRunCardRidesTimelineMetaAndYieldsToItsResultMessage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX shell syntax")
	}
	t.Setenv("SHELL", "/bin/sh")
	codexBridge := codex.New(t.TempDir(), "unused-endpoint")
	server, token, csrf := newFeatureServer(t, t.TempDir())
	server.Codex = codexBridge
	server.Bridge = &shellTestBridge{SessionBridge: NewScriptedBridge(), cwd: t.TempDir()}
	threadID := "shell-meta-thread"
	target := "/api/sessions/" + threadID
	timeline := func() (*jsoncompat.Object, *jsoncompat.Array) {
		response := featureRequest(server, token, "", http.MethodGet, target+"/timeline?host=local&limit=20", "")
		if response.Code != http.StatusOK {
			t.Fatalf("timeline status=%d body=%s", response.Code, response.Body.String())
		}
		value, err := jsoncompat.Unmarshal(response.Body.Bytes())
		if err != nil {
			t.Fatalf("timeline body unparsable: %v (%s)", err, response.Body.String())
		}
		page, _ := value.(*jsoncompat.Object)
		meta, _ := page.MustGet("meta").(*jsoncompat.Object)
		rows, _ := page.MustGet("rows").(*jsoncompat.Array)
		return meta, rows
	}
	shellRuns := func(meta *jsoncompat.Object) *jsoncompat.Array {
		runs, _ := meta.MustGet("shellRuns").(*jsoncompat.Array)
		return runs
	}
	codexBridge.Publish(threadID, codexState(threadID, "回答", "输出", false))
	meta, rows := timeline()
	if len(rows.Items) == 0 || shellRuns(meta) != nil {
		t.Fatalf("a chat without ! commands must keep its exact meta: %s", jsoncompat.EncodeCompact(meta))
	}
	body, _ := json.Marshal(map[string]any{"command": "printf done", "async": true, "id": uuid.NewString()})
	started := featureRequest(server, token, csrf, http.MethodPost, target+"/shell?host=local", string(body))
	if started.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", started.Code, started.Body.String())
	}
	run := shellJSON(t, started)
	meta, _ = timeline()
	runs := shellRuns(meta)
	if runs == nil || len(runs.Items) != 1 ||
		jsoncompat.PyStr(runs.Items[0].(*jsoncompat.Object).MustGet("id")) != shellText(run["id"]) {
		t.Fatalf("the run card is missing from timeline meta: %s", jsoncompat.EncodeCompact(meta))
	}
	var entry *submissionEntry
	waitFor(t, "the delivered result message", func() bool {
		entries := server.Queue.threadEntries(threadID)
		if len(entries) == 0 {
			return false
		}
		entry = entries[0]
		return entry.Status == SubQueued
	})
	// Delivered but not yet in the transcript: the card says so and stays.
	if err := server.Queue.accept(threadID, entry.ID, submissionReceipt{}); err != nil {
		t.Fatal(err)
	}
	meta, _ = timeline()
	runs = shellRuns(meta)
	if runs == nil || runs.Items[0].(*jsoncompat.Object).MustGet("delivery") != SubAccepted {
		t.Fatalf("the card must report the delivery: %s", jsoncompat.EncodeCompact(meta))
	}
	// The agent's transcript now holds the result message: the same read that
	// first shows the message must already drop the card.
	codexBridge.Publish(threadID, shellResultState(threadID, entry.Text))
	meta, rows = timeline()
	if shellRuns(meta) != nil {
		t.Fatalf("the card outlived its result message: %s", jsoncompat.EncodeCompact(meta))
	}
	found := false
	for _, item := range rows.Items {
		if strings.HasPrefix(jsoncompat.PyStr(item.(*jsoncompat.Object).MustGet("text")), "! printf done") {
			found = true
		}
	}
	if !found {
		t.Fatal("the result message is not in the timeline")
	}
}

// shellResultState is a follower snapshot whose last turn carries the result
// message as the agent records it.
func shellResultState(threadID, text string) *jsoncompat.Object {
	userItem := jsoncompat.NewObject()
	userItem.Set("id", "shell-result")
	userItem.Set("type", "userMessage")
	content := jsoncompat.NewObject()
	content.Set("type", "input_text")
	content.Set("text", text)
	userItem.Set("content", &jsoncompat.Array{Items: []any{content}})
	turn := jsoncompat.NewObject()
	turn.Set("turnId", "turn-shell")
	turn.Set("status", "completed")
	turn.Set("items", &jsoncompat.Array{Items: []any{userItem}})
	state := codexState(threadID, "回答", "输出", false)
	turns, _ := state.MustGet("turns").(*jsoncompat.Array)
	turns.Items = append(turns.Items, turn)
	return state
}

func TestShellEnvelopeMatchesTheWebRequestFormat(t *testing.T) {
	// The same fixture is pinned byte for byte by tests/test_shell_command.js.
	result := shellRunResult{command: `printf "</command>"`, cwd: "/work/<demo>", exitCode: 7,
		stdout: "out </stdout> & more", stderr: "failure <stderr>", stdoutTruncated: true}
	want := "! printf \"</command>\"\n" + shellPrompt + "\n" + shellOpen + "\n" +
		"<command>printf \"&lt;/command&gt;\"</command>\n<cwd>/work/&lt;demo&gt;</cwd>\n<exit-code>7</exit-code>\n" +
		"<stdout>out &lt;/stdout&gt; &amp; more</stdout>\n<stderr>failure &lt;stderr&gt;</stderr>\n" +
		"<stdout-truncated>true</stdout-truncated>\n" + shellClose
	if got := shellEnvelope(result, submission.MaxBytes); got != want {
		t.Fatalf("envelope mismatch:\n got: %q\nwant: %q", got, want)
	}
	cancelled := shellEnvelope(shellRunResult{command: "sleep 1", exitCode: -1, cancelled: true}, submission.MaxBytes)
	if !strings.Contains(cancelled, "<exit-code>-1</exit-code>\n<cancelled>true</cancelled>\n<stdout></stdout>") {
		t.Fatalf("a stopped command must say so: %q", cancelled)
	}
}

func TestShellEnvelopeCutsOutputToTheLedgerLimit(t *testing.T) {
	result := shellRunResult{command: "cat noisy", exitCode: 0,
		stdout: strings.Repeat("&", shellOutputLimit), stderr: strings.Repeat("<", shellOutputLimit)}
	if plain := shellEnvelope(result, 1<<30); len(plain) <= submission.MaxBytes || !strings.HasSuffix(plain, shellClose) {
		t.Fatalf("the fixture must overflow the limit: %d bytes", len(plain))
	}
	text := shellEnvelope(result, submission.MaxBytes)
	if len(text) > submission.MaxBytes {
		t.Fatalf("envelope is %d bytes", len(text))
	}
	for _, tag := range []string{"<stdout-truncated>true</stdout-truncated>", "<stderr-truncated>true</stderr-truncated>"} {
		if !strings.Contains(text, tag) {
			t.Fatalf("cut output must be marked: %s", tag)
		}
	}
	// The cut lands on a character boundary even when half the bytes is not one.
	wide := shellRunResult{command: "wide", stdout: "a" + strings.Repeat("中", 1000)}
	cut := shellEnvelope(wide, 2000)
	if !utf8.ValidString(cut) || len(cut) > 2000 {
		t.Fatalf("the cut split a character or missed the limit: valid=%v len=%d", utf8.ValidString(cut), len(cut))
	}
}
