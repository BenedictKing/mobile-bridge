package httpd

import (
	"sort"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
)

type inboxRequestKey struct {
	agent, host, sessionID, requestID string
}

func (s *Server) pendingInbox() *jsoncompat.Array {
	items := &jsoncompat.Array{}
	requests := make(map[inboxRequestKey]*jsoncompat.Object)
	add := func(agent, host, sessionID, title string, request *jsoncompat.Object) {
		id := request.MustGet("id")
		if id == nil || id == "" || s.hiddenSession(sessionID) {
			return
		}
		key := inboxRequestKey{agent, host, sessionID, jsoncompat.PyStr(id)}
		if requests[key] != nil {
			return
		}
		kind, summary := inboxRequestSummary(request)
		row := jsoncompat.NewObject()
		row.Set("agent", agent)
		row.Set("host", host)
		row.Set("sessionId", sessionID)
		row.Set("requestId", id)
		row.Set("title", inboxExcerpt(title))
		row.Set("kind", kind)
		row.Set("summary", inboxExcerpt(summary))
		requests[key] = row
		items.Items = append(items.Items, row)
	}
	agents := s.acpAgentSet()
	for agent, manager := range agents {
		if manager == nil {
			continue
		}
		for _, session := range manager.Active() {
			pending := session.PendingRequests()
			for _, request := range pending.Requests {
				add(agent, "local", session.ID, pending.Title, request)
			}
		}
	}
	if s.Codex != nil {
		for _, chat := range s.Codex.PendingChatRequests() {
			pending, _ := chat.MustGet("requests").(*jsoncompat.Array)
			for _, request := range pending.Items {
				add("codex", stringField(chat, "host"), stringField(chat, "id"), stringField(chat, "title"), request.(*jsoncompat.Object))
			}
		}
	}

	if s.TeamStore != nil {
		for _, run := range s.TeamStore.RunsWithPendingRequests() {
			teamRow := s.TeamStore.Team(run.TeamID)
			if teamRow == nil {
				continue
			}
			for _, question := range run.PendingQuestions {
				if question.Status != team.QuestionStatusOpen {
					continue
				}
				agent, sessionID := team.QuestionSession(teamRow, run, question.TaskID)
				if manager := agents[agent]; manager != nil {
					if session := manager.Peek(sessionID); session != nil {
						sessionID = session.ID
					}
				}
				key := inboxRequestKey{agent, "local", sessionID, team.RequestIDOf(question.QuestionID)}
				// The live card owns whether an approval is still answerable.
				// The Run observer may not yet have withdrawn its copy.
				if row := requests[key]; row != nil && row.MustGet("runId") == nil {
					setInboxRun(row, teamRow, run)
					row.Set("questionId", question.QuestionID)
				}
			}
			if teamRow.Policy.AutoDispatch {
				continue
			}
			for _, action := range run.PendingActions {
				if !team.ActionAwaitsApproval(action) {
					continue
				}
				row := jsoncompat.NewObject()
				setInboxRun(row, teamRow, run)
				row.Set("actionKey", action.ActionKey)
				row.Set("kind", "dispatch")
				row.Set("summary", inboxExcerpt(action.Task))
				items.Items = append(items.Items, row)
			}
		}
	}
	sort.SliceStable(items.Items, func(i, j int) bool {
		a, b := items.Items[i].(*jsoncompat.Object), items.Items[j].(*jsoncompat.Object)
		for _, key := range []string{"title", "teamId", "runId", "host", "agent", "sessionId", "requestId", "actionKey"} {
			x, y := jsoncompat.PyStr(a.MustGet(key)), jsoncompat.PyStr(b.MustGet(key))
			if x != y {
				return x < y
			}
		}
		return false
	})
	return items
}

func setInboxRun(row *jsoncompat.Object, teamRow *team.Team, run *team.Run) {
	row.Set("teamId", teamRow.ID)
	row.Set("runId", run.ID)
	row.Set("teamName", inboxExcerpt(teamRow.Name))
	row.Set("title", inboxExcerpt(run.Goal))
}

func inboxRequestSummary(request *jsoncompat.Object) (kind, summary string) {
	method := stringField(request, "method")
	params, _ := request.MustGet("params").(*jsoncompat.Object)
	if params == nil {
		return "permission", ""
	}
	kind = "permission"
	switch {
	case method == "item/plan/requestImplementation" || stringField(params, "planContent") != "":
		kind = "plan"
	case params.MustGet("question") == true:
		kind = "question"
	case method == "acp/requestInput", strings.Contains(method, "requestUserInput"), method == "mcpServer/elicitation/request":
		kind = "input"
	}
	for _, key := range []string{"title", "message", "text", "planContent", "command", "reason"} {
		if text := stringField(params, key); strings.TrimSpace(text) != "" {
			return kind, text
		}
	}
	if questions, _ := params.MustGet("questions").(*jsoncompat.Array); questions != nil && len(questions.Items) > 0 {
		if question, ok := questions.Items[0].(*jsoncompat.Object); ok {
			return kind, stringField(question, "question")
		}
	}
	return kind, ""
}

func inboxExcerpt(value string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(value), "\n")
	runes := []rune(strings.Join(strings.Fields(line), " "))
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return string(runes)
}
