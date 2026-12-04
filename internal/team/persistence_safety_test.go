package team

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// teams.json 单个条目损坏：其余团队照常加载，损坏条目隔离保留并在每次写盘时原样
// 写回（不会因下一次保存永久消失），同时留一份完整备份。
func TestUnreadableTeamEntrySurvivesSaves(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	broken := `{"id":"broken","members":"不是数组"}`
	raw := `{"good":{"id":"good","name":"正常团队","leadId":"lead","members":[{"id":"lead","sessionId":"s","role":"lead","enabled":true}]},"broken":` + broken + `}`
	if err := os.WriteFile(teamsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, filepath.Join(dir, "team-runs.json"))
	if store.Team("good") == nil || store.Team("broken") != nil {
		t.Fatal("正常条目应加载，损坏条目不进入内存")
	}
	if ids := store.UnreadableTeamIDs(); len(ids) != 1 || ids[0] != "broken" {
		t.Fatalf("损坏条目应被隔离记录: %v", ids)
	}
	if backups, _ := filepath.Glob(teamsPath + ".corrupt-*"); len(backups) != 1 {
		t.Fatalf("应留一份完整备份: %v", backups)
	}
	if warning := store.TeamsLedgerWarning(); !strings.Contains(warning, "1 个团队配置无法读取") {
		t.Fatalf("应给出用户可见的提示: %q", warning)
	}
	good := store.Team("good")
	good.Name = "改名"
	if err := store.SaveTeam(good); err != nil {
		t.Fatal(err)
	}
	fresh := &Team{ID: "new", Name: "新团队", LeadID: "lead"}
	if err := store.SaveTeam(fresh); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTeam("new", fresh.Version); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(teamsPath)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsoncompat.Unmarshal(written)
	if err != nil {
		t.Fatal(err)
	}
	kept, ok := value.(*jsoncompat.Object).Get("broken")
	if !ok || !strings.Contains(string(jsoncompat.EncodeCompact(kept)), "不是数组") {
		t.Fatalf("保存与删除后损坏条目应原样保留: %s", written)
	}
}

// teams.json 整文件损坏：原文件改名留存，后续保存不会覆盖原始字节。
func TestCorruptTeamsFileIsQuarantined(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	if err := os.WriteFile(teamsPath, []byte(`{不是 JSON`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, filepath.Join(dir, "team-runs.json"))
	if !strings.Contains(store.TeamsLedgerWarning(), "已损坏") {
		t.Fatalf("整文件损坏应给出用户可见的提示: %q", store.TeamsLedgerWarning())
	}
	if err := store.SaveTeam(&Team{ID: "new", Name: "新团队", LeadID: "lead"}); err != nil {
		t.Fatal(err)
	}
	quarantined, _ := filepath.Glob(teamsPath + ".corrupt-*")
	if len(quarantined) != 1 {
		t.Fatalf("损坏文件应改名留存: %v", quarantined)
	}
	if original, _ := os.ReadFile(quarantined[0]); string(original) != `{不是 JSON` {
		t.Fatalf("留存文件应是原始字节: %q", original)
	}
}

// 重启恢复后立即启动路由循环：不必等到下一条新消息才处理已排队的输入。
func TestRecoverAllStartsRoutingLoop(t *testing.T) {
	h := newDispatchHarness(t)
	h.service.SetInputs(LoadInputLedger(filepath.Join(t.TempDir(), "team-inputs.json"), h.journal))
	if err := h.service.RecoverAll(); err != nil {
		t.Fatal(err)
	}
	if h.service.routingWake == nil {
		t.Fatal("恢复后应已启动路由循环")
	}
}

// journal 中途损坏：修复先完整备份，再只保留能解析且序号递增的记录，之后可正常打开。
func TestRepairJournalKeepsValidRecordsAndBacksUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team-journal.jsonl")
	line := func(id string, sequence uint64) string {
		event := newEvent("run-1", EventRunCreated, "user", map[string]any{"teamId": "team-1"})
		event.ID, event.Sequence = id, sequence
		raw, err := event.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	original := line("e1", 1) + "garbage\n" + line("e2", 2) + line("e3", 2) + line("e4", 3)
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(path); err == nil {
		t.Fatal("前置：损坏 journal 应拒绝打开")
	}
	kept, dropped, backup, err := RepairJournal(path)
	if err != nil || kept != 3 || dropped != 2 {
		t.Fatalf("应保留 3 条、丢弃坏行与重复序号: kept=%d dropped=%d err=%v", kept, dropped, err)
	}
	if raw, _ := os.ReadFile(backup); string(raw) != original {
		t.Fatal("备份应是原始字节")
	}
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatalf("修复后应能打开: %v", err)
	}
	defer journal.Close()
	events, err := journal.Replay()
	if err != nil || len(events) != 3 || events[2].ID != "e4" {
		t.Fatalf("修复后应能重放保留的记录: %d %v", len(events), err)
	}
}
