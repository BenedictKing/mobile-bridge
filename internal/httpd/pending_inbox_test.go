package httpd

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
	"github.com/BenedictKing/mobile-bridge/internal/team"
)

func TestPendingInboxUsesLiveRequestsAndTeamRouting(t *testing.T) {
	dir := t.TempDir()
	server, token, csrf := newFeatureServer(t, dir)
	server.TeamStore = team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	plans, err := planstore.Open(filepath.Join(dir, "acp-plans.json"))
	if err != nil {
		t.Fatal(err)
	}
	server.Plans = plans
	server.ACPAgents = map[string]*acpruntime.Manager{}
	for i, agent := range []string{"kimi", "zcode"} {
		manager := acpruntime.NewCommand(kimiPlanAgent(t, t.TempDir()))
		manager.Kind = agent
		manager.Plans = plans
		server.ACPAgents[agent] = manager
		t.Cleanup(manager.Close)
		id := []string{"2aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "3aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}[i]
		reply := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions",
			`{"agent":"`+agent+`","cwd":`+jsonText(dir)+`,"title":"Plan","id":"`+id+`"}`)
		if reply.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", agent, reply.Code, reply.Body.String())
		}
		session := manager.Peek("km-plan")
		if session == nil {
			t.Fatalf("%s session not loaded", agent)
		}
		go func() { _ = session.Prompt("plan please", 15*time.Second) }()
		deadline := time.Now().Add(5 * time.Second)
		for len(session.PendingRequests().Requests) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if len(session.PendingRequests().Requests) != 1 {
			t.Fatalf("no pending request for %s", agent)
		}
	}
	policy := team.DefaultPolicy()
	policy.AutoDispatch = false
	if err := server.TeamStore.SaveTeam(&team.Team{ID: "team-a", Name: "Team A", Policy: policy,
		Members: []team.TeamMember{{ID: "member", AgentKind: "kimi", SessionID: "different-member-session"}}}); err != nil {
		t.Fatal(err)
	}
	run := &team.Run{ID: "run-a", TeamID: "team-a", Status: team.RunDispatching, Goal: "Check plans",
		Tasks: []team.Task{{ID: "task-a", MemberID: "member", Status: team.TaskRunning, DispatchSessionID: "km-plan"}},
		PendingQuestions: []team.PendingQuestion{
			{QuestionID: "task-a:plan-req", TaskID: "task-a", Status: team.QuestionStatusOpen},
			{QuestionID: "task-a:withdrawn-request", TaskID: "task-a", Status: team.QuestionStatusOpen},
		},
		PendingActions: []team.Action{
			{ActionKey: "proposal-a", Type: team.ActionTypeDelegate, Status: team.ActionStatusProposed, Task: "Write the plan"},
			{ActionKey: "proposal-b", Type: team.ActionTypeDelegate, Status: team.ActionStatusProposed, Approved: true},
		},
	}
	if err := server.TeamStore.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	readInbox := func(include bool) []inboxTestRow {
		return readPendingInbox(t, server, token, csrf, include)
	}
	if rows := readInbox(false); rows != nil {
		t.Fatalf("older client received new activity fields: %+v", rows)
	}
	rows := readInbox(true)
	if len(rows) != 3 {
		t.Fatalf("want two live requests and a manual proposal, got %+v", rows)
	}
	var ordinary, member, proposal inboxTestRow
	for _, entry := range rows {
		switch {
		case entry.Agent == "zcode":
			ordinary = entry
		case entry.Agent == "kimi":
			member = entry
		case entry.Kind == "dispatch":
			proposal = entry
		}
	}
	if string(ordinary.RequestID) != `"plan-req"` || ordinary.RunID != "" || member.QuestionID != "task-a:plan-req" ||
		member.SessionID != "km-plan" || member.RunID != run.ID || proposal.ActionKey != "proposal-a" {
		t.Fatalf("invalid inbox routes: %+v", rows)
	}

	// Respond at the source. The next activity poll drops it even before
	// the Run observer withdraws the historical pending question.
	respond := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions/km-plan/respond?agent=kimi",
		`{"requestId":"plan-req","response":{"optionId":"plan_approve"}}`)
	if respond.Code != http.StatusOK {
		t.Fatalf("respond %d: %s", respond.Code, respond.Body.String())
	}
	if rows := readInbox(true); len(rows) != 2 {
		t.Fatalf("answered request remained in the inbox: %+v", rows)
	}
}

func TestPendingInboxScopesNumericCodexIDsToTheExecutionSession(t *testing.T) {
	dir := t.TempDir()
	server, token, csrf := newFeatureServer(t, dir)
	server.Codex = codex.New(dir, "")
	t.Cleanup(server.Codex.Close)
	server.TeamStore = team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "runs.json"))
	state, err := jsoncompat.Unmarshal([]byte(`{"requests":[{"id":42,"method":"item/commandExecution/requestApproval","params":{"reason":"Check working directory"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	chat := state.(*jsoncompat.Object)
	for _, id := range []string{"ordinary-chat", "run-thread"} {
		chat.Set("id", id)
		chat.Set("title", id)
		server.Codex.Publish(id, chat)
	}
	teamRow := &team.Team{ID: "team-a", Name: "Team A", Policy: team.DefaultPolicy(),
		Members: []team.TeamMember{{ID: "member", AgentKind: "codex", SessionID: "ordinary-chat"}}}
	if err := server.TeamStore.SaveTeam(teamRow); err != nil {
		t.Fatal(err)
	}
	run := &team.Run{ID: "run-a", TeamID: teamRow.ID, Status: team.RunWaitingInput, Goal: "Check the workspace",
		Tasks: []team.Task{{ID: "task-a", MemberID: "member", Status: team.TaskRunning}},
		// Older tasks may have no explicit executionThreadId.
		Threads:          []team.ExecutionThread{{ID: team.ExecutionThreadIDFor("member"), MemberID: "member", AgentKind: "codex", ProviderSessionID: "run-thread"}},
		PendingQuestions: []team.PendingQuestion{{QuestionID: "task-a:42", TaskID: "task-a", Status: team.QuestionStatusOpen}},
	}
	if err := server.TeamStore.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	rows := readPendingInbox(t, server, token, csrf, true)
	if len(rows) != 2 {
		t.Fatalf("want both live sessions outside the current page, got %+v", rows)
	}
	bySession := make(map[string]inboxTestRow)
	for _, entry := range rows {
		if entry.Agent != "codex" || string(entry.RequestID) != "42" {
			t.Fatalf("lost numeric request identity: %+v", entry)
		}
		bySession[entry.SessionID] = entry
	}
	if ordinary, ok := bySession["ordinary-chat"]; !ok || ordinary.RunID != "" ||
		bySession["run-thread"].RunID != run.ID || bySession["run-thread"].QuestionID != "task-a:42" {
		t.Fatalf("team request routed to the wrong session: %+v", rows)
	}

	server.Codex.IPC.OnDisconnect()
	if rows := readPendingInbox(t, server, token, csrf, true); len(rows) != 0 {
		t.Fatalf("disconnected requests stayed in the inbox: %+v", rows)
	}
}

type inboxTestRow struct {
	Agent, SessionID, RunID, QuestionID, ActionKey, Kind string
	RequestID                                            json.RawMessage
}

func readPendingInbox(t *testing.T, server *Server, token, csrf string, include bool) []inboxTestRow {
	t.Helper()
	body := `{"hosts":{}}`
	if include {
		body = `{"hosts":{},"includePendingInbox":true}`
	}
	response := featureRequest(server, token, csrf, http.MethodPost, "/api/activity", body)
	var result struct{ PendingInbox []inboxTestRow }
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
		t.Fatalf("activity %d: %s", response.Code, response.Body.String())
	}
	return result.PendingInbox
}
