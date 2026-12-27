package subagents

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/timeline"
)

func placedMessage(id string, at int) *jsoncompat.Object {
	message := jsoncompat.NewObject()
	message.Set("id", id)
	message.Set("kind", "agentMessage")
	message.Set("role", "assistant")
	message.Set("text", id)
	if at > 0 {
		message.Set(acpview.RowTimeKey, jsoncompat.Num(at))
	}
	return message
}

func placedTurn(id string, startedAt int, messages ...*jsoncompat.Object) *jsoncompat.Object {
	list := &jsoncompat.Array{}
	for _, message := range messages {
		list.Items = append(list.Items, message)
	}
	turn := jsoncompat.NewObject()
	turn.Set("id", id)
	turn.Set("status", "completed")
	if startedAt > 0 {
		turn.Set("startedAt", jsoncompat.Num(startedAt))
	}
	turn.Set("messages", list)
	return turn
}

func placedView(sequence int, turns ...*jsoncompat.Object) *jsoncompat.Object {
	list := &jsoncompat.Array{}
	for _, turn := range turns {
		list.Items = append(list.Items, turn)
	}
	view := jsoncompat.NewObject()
	view.Set("sequence", jsoncompat.Num(sequence))
	view.Set("turns", list)
	return view
}

// layout renders the view as "a b|c": one group per turn, sub-agents by child id.
func layout(view *jsoncompat.Object) string {
	groups := []string{}
	for _, turn := range view.MustGet("turns").(*jsoncompat.Array).Items {
		ids := []string{}
		for _, item := range turn.(*jsoncompat.Object).MustGet("messages").(*jsoncompat.Array).Items {
			id, _ := item.(*jsoncompat.Object).MustGet("id").(string)
			ids = append(ids, strings.TrimPrefix(id, "subagent:"))
		}
		groups = append(groups, strings.Join(ids, " "))
	}
	return strings.Join(groups, "|")
}

func child(id, status string, settledAt int64) Row {
	return Row{ID: "subagent:" + id, Kind: "subagent", Role: "activity", Status: status, SettledAtMs: settledAt}
}

func TestInjectPlacesFinishedChildrenWhereTheyFinished(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		turns []*jsoncompat.Object
		rows  []Row
		want  string
	}{
		{"按完成时间插入，运行中的留在末尾，无时间的计划不参与比较",
			[]*jsoncompat.Object{
				placedTurn("t1", 100, placedMessage("a", 100), placedMessage("b", 200)),
				placedTurn("t2", 300, placedMessage("c", 300), placedMessage("d", 400), placedMessage("plan", 0)),
			},
			[]Row{child("run", "running", 0), child("late", "failed", 900), child("mid", "completed", 350), child("early", "completed", 250)},
			"a b early|c mid d late plan run"},
		{"同一位置按完成先后排列",
			[]*jsoncompat.Object{placedTurn("t1", 100, placedMessage("a", 100), placedMessage("b", 900))},
			[]Row{child("second", "completed", 300), child("first", "completed", 200)},
			"a first second b"},
		{"只有回合时间时落在当时回合的末尾",
			[]*jsoncompat.Object{
				placedTurn("t1", 100, placedMessage("a", 0), placedMessage("b", 0)),
				placedTurn("t2", 300, placedMessage("c", 0)),
			},
			[]Row{child("old", "closed", 200), child("new", "closed", 350)},
			"a b old|c new"},
		{"早于已加载内容时排在最前",
			[]*jsoncompat.Object{placedTurn("t5", 500, placedMessage("a", 500), placedMessage("b", 600))},
			[]Row{child("old", "completed", 50)},
			"old a b"},
		{"没有任何时间依据时仍在末尾",
			[]*jsoncompat.Object{placedTurn("t1", 0, placedMessage("a", 0)), placedTurn("t2", 0, placedMessage("b", 0))},
			[]Row{child("run", "running", 0), child("done", "completed", 50)},
			"a|b done run"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			view := placedView(1, scenario.turns...)
			Inject(view, Activity{Rows: scenario.rows})
			if got := layout(view); got != scenario.want {
				t.Fatalf("layout = %q, want %q", got, scenario.want)
			}
		})
	}
}

// A finished child pinned to the end made every new message look like
// rewritten history, so each one reset the page and lost its state.
func TestMessagesAfterFinishedChildKeepTimelineCursors(t *testing.T) {
	rows := Activity{Rows: []Row{child("done", "completed", 250)}}
	projection := timeline.New(nil)
	first := placedView(1, placedTurn("t1", 100, placedMessage("a", 100), placedMessage("b", 200)))
	Inject(first, rows)
	projection.Update(first)
	epoch := projection.State().Epoch

	next := placedView(2,
		placedTurn("t1", 100, placedMessage("a", 100), placedMessage("b", 200), placedMessage("c", 300)),
		placedTurn("t2", 400, placedMessage("d", 400)))
	Inject(next, rows)
	projection.Update(next)
	if got := layout(next); got != "a b done c|d" {
		t.Fatalf("layout = %q", got)
	}
	if projection.State().Epoch != epoch {
		t.Fatal("a new message after a finished sub-agent reset the timeline")
	}
}

func TestZcodeChildSettleTimeIgnoresFileRewrites(t *testing.T) {
	root := t.TempDir()
	agents := filepath.Join(root, "cli", "agents", "sess_parent")
	// The files are written now, long after the recorded completion.
	write(t, filepath.Join(agents, "agent_a", "metadata.json"),
		`{"childSessionId":"done","status":"completed","updatedAt":"2026-12-27T01:55:12.000Z","completedAt":"2026-12-27T01:55:11.881Z","prompt":"p"}`)
	write(t, filepath.Join(agents, "agent_b", "metadata.json"),
		`{"childSessionId":"live","status":"running","updatedAt":"2026-12-27T01:55:12.000Z","prompt":"p"}`)
	children := NewZcodeStore(root).Children("sess_parent")
	if len(children) != 2 || children[0].SettledAtMs != 1798336511881 || children[1].SettledAtMs != 0 {
		t.Fatalf("children=%+v", children)
	}
}
