package httpd

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
)

type submissionContractProbe struct{ team.QueueAdapter }

func (p submissionContractProbe) LedgerStatus(thread, id string) (string, string, bool) {
	entry, ok := p.Submission(thread, id)
	return entry.Status, entry.Error, ok
}

func (submissionContractProbe) SessionLive(string) bool { return true }

func TestSubmissionStatusContract(t *testing.T) {
	const thread = "thread-1"
	const id = "6aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	// Old Go ledger layout, independent of submissionEntry and its JSON tags.
	const oldRow = `{"thread-1:%s":{"id":"%s","threadId":"thread-1","mode":"queue","text":"hello","status":%q}}`
	for _, tc := range []struct {
		name, httpStatus, teamStatus string
		visible                      bool
		recovered                    string
	}{
		{"queued", SubQueued, team.SubStatusQueued, true, team.TaskDispatching},
		{"unknown", SubUnknown, team.SubStatusUnknown, true, team.TaskOutcomeUnknown},
		{"accepted", SubAccepted, team.SubStatusAccepted, false, team.TaskRunning},
		{"failed", SubFailed, team.SubStatusFailed, true, team.TaskFailed},
		{"cancelled", SubCancelled, team.SubStatusCancelled, false, team.TaskCancelled},
		{"ignored", SubIgnored, team.SubStatusIgnored, false, team.TaskOutcomeUnknown},
		{"waiting_input", "", "", false, team.TaskOutcomeUnknown},
		{"missing", "", "", false, team.TaskReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			present := tc.name != "missing"
			if present && tc.name != "waiting_input" && (tc.httpStatus != tc.name || tc.teamStatus != tc.name) {
				t.Fatalf("wire spelling %q: HTTP %q, Team %q", tc.name, tc.httpStatus, tc.teamStatus)
			}
			ledger := "{}"
			if present {
				ledger = fmt.Sprintf(oldRow, id, id, tc.name)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "submissions.json")
			if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
				t.Fatal(err)
			}
			server, token, csrf := newFeatureServer(t, dir)
			cards := server.queueMetaExcludingActivations(thread)
			if tc.visible {
				if len(cards.Items) != 1 || cards.Items[0].(*jsoncompat.Object).MustGet("status") != tc.name {
					t.Fatalf("queue cards: %s", jsoncompat.EncodeCompact(cards))
				}
			} else if len(cards.Items) != 0 {
				t.Fatalf("unexpected queue cards: %s", jsoncompat.EncodeCompact(cards))
			}
			if present {
				server.Codex = codex.New(dir, "unused-endpoint")
				res := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/"+thread+"/send",
					`{"id":"`+id+`","mode":"queue","text":"hello"}`)
				receipt := decodeMobileJSON(t, res)
				if res.Code != http.StatusOK || receipt["id"] != id || receipt["status"] != tc.name || receipt["duplicate"] != true {
					t.Fatalf("duplicate receipt: HTTP %d %s", res.Code, res.Body)
				}
			}
			queue, _ := NewTeamAdapters(server)
			probe := submissionContractProbe{queue}
			status, _, ok := probe.LedgerStatus(thread, id)
			if ok != present || (present && status != tc.name) {
				t.Fatalf("Team submission: status=%q present=%t", status, ok)
			}
			task := team.Task{ID: "task", SubmissionID: id, Status: team.TaskDispatching}
			run := &team.Run{ID: "run", Status: team.RunDispatching, Tasks: []team.Task{task}}
			dispatch := &team.Event{RunID: run.ID, Type: team.EventTaskDispatching, Payload: map[string]any{
				"taskId": task.ID, "sessionId": thread, "submissionId": id,
			}}
			taskStatus, runStatus := task.Status, run.Status
			for _, change := range team.ReconcileRun(run, []*team.Event{dispatch}, probe) {
				switch change.Kind {
				case team.TransitionTaskStatus:
					taskStatus = change.Status
				case team.TransitionRunStatus:
					runStatus = change.Status
				default:
					t.Fatalf("unexpected recovery action: %+v", change)
				}
			}
			wantRun := run.Status
			if tc.recovered == team.TaskOutcomeUnknown {
				wantRun = team.RunWaitingInput
			}
			if taskStatus != tc.recovered || runStatus != wantRun {
				t.Fatalf("recovered task/run %s/%s, want %s/%s", taskStatus, runStatus, tc.recovered, wantRun)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != ledger {
				t.Fatalf("old ledger changed: %s (%v)", raw, err)
			}
		})
	}
}
