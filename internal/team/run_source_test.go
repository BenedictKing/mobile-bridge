package team

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run.Source 的四处同步（JSON 往返、knownFields、journal 重建、创建入口打标）。

func TestRunSourceJSONRoundTrip(t *testing.T) {
	run := &Run{ID: "run-m", TeamID: "team-1", Goal: "g", Status: RunFailed, Round: 1, PlanHash: "h", Source: RunSourceManual}
	raw, err := run.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"source":"manual"`) {
		t.Fatalf("序列化应携带 source: %s", raw)
	}
	var decoded Run
	if err := decoded.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	if decoded.Source != RunSourceManual {
		t.Fatalf("反序列化丢失 source: %+v", decoded)
	}
	var future Run
	if err := future.UnmarshalJSON([]byte(`{"id":"r","teamId":"t","goal":"g","status":"created","round":1,"planHash":"h","source":"manual","futureField":42}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := future.extra.MustGet("source").(string); ok {
		t.Fatal("source 应登记进 runKnownFields")
	}
	if cloned := run.Clone(); cloned.Source != RunSourceManual {
		t.Fatalf("Clone 丢失 source: %+v", cloned)
	}
}

func TestRebuildRunsFromJournalBackfillsSource(t *testing.T) {
	dir := t.TempDir()
	teamsPath, runsPath := filepath.Join(dir, "teams.json"), filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runsPath, []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenJournal(filepath.Join(dir, "team-journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(newEvent("run-m", EventRunCreated, "user", map[string]any{
		"teamId": "team-1", "goal": "手工目标", "source": RunSourceManual,
	})); err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, runsPath)
	events, err := journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	store.RebuildRunsFromJournal(events)
	if got := store.Run("run-m"); got == nil || got.Source != RunSourceManual {
		t.Fatalf("重建应从 payload.source 回填 Source: %+v", got)
	}
}

func TestRunCreationEntrypointsMarkSource(t *testing.T) {
	h := newDispatchHarness(t)
	manual, err := h.service.CreateManualRun(h.team, "run-manual", "手工新建", ModeSingle, "", nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if manual.Source != RunSourceManual {
		t.Fatalf("新建 Run 应标记 manual，实际 %q", manual.Source)
	}
	chat, err := h.service.CreateConversationRun(h.team, "run-chat", "团队消息", nil)
	if err != nil {
		t.Fatal(err)
	}
	if chat.Source != "" {
		t.Fatalf("团队消息产生的 Run 不应标记来源，实际 %q", chat.Source)
	}
	amend, _, err := h.service.CreateAmendRun(h.team, manual.ID, "run-amend", "修订", ModeSingle, "", nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if amend.Source != RunSourceManual {
		t.Fatalf("修订 Run 应标记 manual，实际 %q", amend.Source)
	}
	events, err := h.journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, event := range events {
		if event.Type == EventRunCreated {
			sources[event.RunID] = payloadString(event.Payload, "source")
		}
	}
	if sources["run-manual"] != RunSourceManual || sources["run-amend"] != RunSourceManual || sources["run-chat"] != "" {
		t.Fatalf("run_created payload.source 不符: %+v", sources)
	}
}
