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

// team-runs.json 单个条目损坏：其余 Run 照常加载，损坏条目隔离保留、写盘时原样
// 写回，并置 RunsLedgerCorrupt 触发 journal 重建（该 Run 只能靠 journal 补回）。
func TestUnreadableRunEntrySurvivesSavesAndRebuildsFromJournal(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	good := &Run{ID: "run-good", TeamID: "team-1", Goal: "完好快照", Status: RunCompleted}
	if err := seed.SaveRun(good); err != nil {
		t.Fatal(err)
	}
	other := &Run{ID: "run-other", TeamID: "team-1", Goal: "另一条", Status: RunCompleted}
	if err := seed.SaveRun(other); err != nil {
		t.Fatal(err)
	}
	// 损坏条目插入完好账本中间，验证顺序与原文保留。
	raw := `{"run-good":` + string(jsoncompat.EncodeCompact(seed.Run("run-good").jsonObject())) +
		`,"run-broken":{"id":"run-broken","teamId":"team-1","tasks":"不是数组","goal":"原文保留"}` +
		`,"run-other":` + string(jsoncompat.EncodeCompact(seed.Run("run-other").jsonObject())) + `}`
	if err := os.WriteFile(runsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, runsPath)
	if store.Run("run-good") == nil || store.Run("run-broken") != nil {
		t.Fatal("正常条目应加载，损坏条目不进入内存")
	}
	if !store.RunsLedgerCorrupt() {
		t.Fatal("条目级损坏也应触发 journal 重建")
	}
	if warning := store.TeamsLedgerWarning(); !strings.Contains(warning, "1 个执行记录无法读取") {
		t.Fatalf("应给出用户可见的提示: %q", warning)
	}
	// journal：损坏的 Run 可重建；快照里已有的 Run 不被覆盖。
	journal, err := OpenJournal(filepath.Join(dir, "team-journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	for _, event := range []*Event{
		newEvent("run-broken", EventRunCreated, "user", map[string]any{"teamId": "team-1", "goal": "重建目标"}),
		newEvent("run-good", EventRunCreated, "user", map[string]any{"teamId": "team-1", "goal": "journal 旧目标"}),
		newEvent("run-deleted", EventRunCreated, "user", map[string]any{"teamId": "team-1", "goal": "已删除"}),
	} {
		if err := journal.Append(event); err != nil {
			t.Fatal(err)
		}
	}
	events, err := journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	store.RebuildRunsFromJournal(events)
	if rebuilt := store.Run("run-broken"); rebuilt == nil || rebuilt.Goal != "重建目标" {
		t.Fatalf("损坏条目应按 journal 重建: %+v", rebuilt)
	}
	if existing := store.Run("run-good"); existing == nil || existing.Goal != "完好快照" {
		t.Fatalf("已有快照以快照为准，不被 journal 覆盖: %+v", existing)
	}
	if store.Run("run-deleted") == nil {
		t.Fatal("与整文件重建语义一致：journal 有锚点而快照缺失的 Run 补回")
	}
	for _, id := range []string{"run-good", "run-other", "run-broken", "run-deleted"} {
		if err := store.DeleteRun(id, store.Run(id).Version); err != nil {
			t.Fatalf("删除 %s: %v", id, err)
		}
	}
	if err := store.DeleteTeam("team-1", store.Team("team-1").Version); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(runsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "原文保留") {
		t.Fatalf("重建、删除 Run 与删除团队后损坏原文应仍在: %s", written)
	}
	if backups, _ := filepath.Glob(runsPath + ".corrupt-*"); len(backups) != 1 {
		t.Fatalf("应留一份完整备份: %v", backups)
	}
}

// 删除团队触发的孤儿 Run 清理同样写回损坏原文。
func TestDeleteTeamOrphanCleanupKeepsUnreadableRunEntry(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	if err := seed.SaveRun(&Run{ID: "run-done", TeamID: "team-1", Status: RunCompleted}); err != nil {
		t.Fatal(err)
	}
	raw := `{"run-done":` + string(jsoncompat.EncodeCompact(seed.Run("run-done").jsonObject())) +
		`,"run-broken":{"id":"run-broken","teamId":"team-1","tasks":"不是数组","goal":"原文保留"}}`
	if err := os.WriteFile(runsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, runsPath)
	if err := store.DeleteTeam("team-1", store.Team("team-1").Version); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(runsPath)
	if !strings.Contains(string(written), "原文保留") || strings.Contains(string(written), "run-done") {
		t.Fatalf("孤儿清理应剔除该团队的 Run 但保留损坏原文: %s", written)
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
	if events[1].ID != "e2" {
		t.Fatalf("序号重复时保留先写入的那条: %s", events[1].ID)
	}
}

// N27：修复若逐条贪心，一条序号被改大的记录会被留下，其后完好的记录全部因
// 「序号回退」被丢掉。应保留按序号递增的最长一段，并为丢弃的记录留缺口清单。
func TestRepairJournalKeepsValidRecordsAfterInflatedSequence(t *testing.T) {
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
	original := line("e1", 1) + line("e2", 2) + line("e3", 3) + line("e4", 400) +
		line("e5", 5) + "garbage\n" + line("e6", 400) + line("e7", 7)
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	kept, dropped, backup, err := RepairJournal(path)
	if err != nil || kept != 5 || dropped != 3 {
		t.Fatalf("序号被改大的两条应丢弃，其余完好记录全部保留: kept=%d dropped=%d err=%v", kept, dropped, err)
	}
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	events, err := journal.Replay()
	if err != nil || len(events) != 5 {
		t.Fatalf("修复后应能重放保留的记录: %d %v", len(events), err)
	}
	for i, id := range []string{"e1", "e2", "e3", "e5", "e7"} {
		if events[i].ID != id {
			t.Fatalf("保留的记录应为 %v，实际第 %d 条是 %s", []string{"e1", "e2", "e3", "e5", "e7"}, i, events[i].ID)
		}
	}
	if next := journal.LastSequence(); next != 7 {
		t.Fatalf("序号应从保留下来的最大值继续: %d", next)
	}
	listed, err := os.ReadFile(backup + ".dropped.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"line":4`, `"id":"e4"`, `"sequence":400`, `"reason":"out_of_order"`, `"id":"e6"`, `"line":6`, `"reason":"unparsable"`, `"raw":"garbage"`} {
		if !strings.Contains(string(listed), want) {
			t.Fatalf("缺口清单应包含 %s: %s", want, listed)
		}
	}
	if strings.Contains(string(listed), `"id":"e5"`) {
		t.Fatalf("保留下来的记录不应出现在缺口清单里: %s", listed)
	}
}

// N26：隔离的原文随写盘写回，条目级损坏每次启动都会重新判定。副本按损坏条目
// （键与原文）取指纹：同一组损坏条目重启后不再累加副本，损坏条目变化才再留一份。
func TestUnreadableEntryBackupIsNotRepeatedAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	if err := seed.SaveRun(&Run{ID: "run-good", TeamID: "team-1", Status: RunCompleted}); err != nil {
		t.Fatal(err)
	}
	good := string(jsoncompat.EncodeCompact(seed.Run("run-good").jsonObject()))
	writeRuns := func(entries ...string) {
		t.Helper()
		raw := `{"run-good":` + good
		for _, entry := range entries {
			raw += `,"` + entry + `":{"id":"` + entry + `","teamId":"team-1","tasks":"不是数组","goal":"原文保留"}`
		}
		if err := os.WriteFile(runsPath, []byte(raw+"}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backups := func(pattern string) int {
		found, _ := filepath.Glob(pattern)
		return len(found)
	}
	// 一次重启：加载后任意写盘都会把隔离原文按网关自己的编码写回账本。
	restart := func() *Store {
		t.Helper()
		store := LoadStore(teamsPath, runsPath)
		if err := store.SaveRun(&Run{ID: "run-good", TeamID: "team-1", Goal: "改一次", Status: RunCompleted,
			Version: store.Run("run-good").Version}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	writeRuns("run-broken")
	restart()
	if got := backups(runsPath + ".corrupt-*"); got != 1 {
		t.Fatalf("首次发现损坏条目应留一份副本: %d", got)
	}
	for i := 0; i < 3; i++ {
		restart()
	}
	if got := backups(runsPath + ".corrupt-*"); got != 1 {
		t.Fatalf("同一组损坏条目重启后不应累加副本: %d", got)
	}
	writeRuns("run-broken", "run-broken-2")
	restart()
	if got := backups(runsPath + ".corrupt-*"); got != 2 {
		t.Fatalf("损坏条目变化时应再留一份副本: %d", got)
	}

	// teams.json 的损坏条目没有重建机制，会一直留在账本里，同样不能每次启动都留一份。
	teamsRaw := `{"broken":{"id":"broken","members":"不是数组"}}`
	if err := os.WriteFile(teamsPath, []byte(teamsRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		store := LoadStore(teamsPath, runsPath)
		if i == 0 {
			if err := store.SaveTeam(&Team{ID: "fresh", Name: "新团队", LeadID: "lead"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := backups(teamsPath + ".corrupt-*"); got != 1 {
		t.Fatalf("同一组损坏的团队条目重启后不应累加副本: %d", got)
	}
}

// N26：所属团队已不存在的损坏条目补不回来，却每次启动都重新判定损坏，提示里
// 一直写「已按 journal 补回」。重建确认无法补回后停止写回：提示给出真实结果，
// 账本立即清掉这条记录，下次启动不再出现。
func TestOrphanUnreadableRunIsNotWrittenBackAfterRebuild(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	if err := seed.SaveRun(&Run{ID: "run-good", TeamID: "team-1", Status: RunCompleted}); err != nil {
		t.Fatal(err)
	}
	raw := `{"run-good":` + string(jsoncompat.EncodeCompact(seed.Run("run-good").jsonObject())) +
		`,"run-orphan":{"id":"run-orphan","teamId":"team-gone","tasks":"不是数组","goal":"孤儿原文"}}`
	if err := os.WriteFile(runsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(t.TempDir(), "team-journal.jsonl")
	journal, err := OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if err := journal.Append(newEvent("run-orphan", EventRunCreated, "user", map[string]any{"teamId": "team-gone", "goal": "孤儿"})); err != nil {
		t.Fatal(err)
	}
	events, err := journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, runsPath)
	store.RebuildRunsFromJournal(events)
	if store.Run("run-orphan") != nil {
		t.Fatal("所属团队已不存在的 Run 不得补回")
	}
	warning := store.TeamsLedgerWarning()
	if !strings.Contains(warning, "1 个执行记录无法读取") || !strings.Contains(warning, "1 条未能补回（所属团队已不存在）") {
		t.Fatalf("提示应说明这条记录未能补回及原因: %q", warning)
	}
	if written, _ := os.ReadFile(runsPath); strings.Contains(string(written), "孤儿原文") {
		t.Fatalf("确认无法补回的损坏条目应立即移出账本: %s", written)
	}
	reopened := LoadStore(teamsPath, runsPath)
	if reopened.RunsLedgerCorrupt() || strings.Contains(reopened.TeamsLedgerWarning(), "执行记录无法读取") {
		t.Fatalf("下次启动不应再判定这条记录损坏: corrupt=%v warning=%q", reopened.RunsLedgerCorrupt(), reopened.TeamsLedgerWarning())
	}
	if found, _ := filepath.Glob(runsPath + ".corrupt-*"); len(found) != 1 {
		t.Fatalf("孤儿原文应留在启动时的副本里，且只有一份: %v", found)
	} else if backup, _ := os.ReadFile(found[0]); !strings.Contains(string(backup), "孤儿原文") {
		t.Fatalf("副本应保留原始字节: %s", backup)
	}
}

// 副本没有留成时不能停止写回，否则原文会随之丢失。
func TestOrphanUnreadableRunStaysWhenBackupFailed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录写权限约束，无法模拟副本写入失败")
	}
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	raw := `{"run-orphan":{"id":"run-orphan","teamId":"team-gone","tasks":"不是数组","goal":"孤儿原文"}}`
	if err := os.WriteFile(runsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(t.TempDir(), "team-journal.jsonl")
	journal, err := OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if err := journal.Append(newEvent("run-orphan", EventRunCreated, "user", map[string]any{"teamId": "team-gone", "goal": "孤儿"})); err != nil {
		t.Fatal(err)
	}
	events, err := journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	// 账本目录只读：加载时无法留下完整副本。
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	store := LoadStore(teamsPath, runsPath)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store.RebuildRunsFromJournal(events)
	warning := store.TeamsLedgerWarning()
	if !strings.Contains(warning, "1 条未能补回") {
		t.Fatalf("提示应说明未能补回: %q", warning)
	}
	if written, _ := os.ReadFile(runsPath); !strings.Contains(string(written), "孤儿原文") {
		t.Fatalf("没有副本时损坏原文必须继续留在账本里: %s", written)
	}
}

// 提示按真实结果区分：补回了多少、多少条运行日志里没有记录。
func TestLedgerWarningDistinguishesRecoveredRuns(t *testing.T) {
	dir := t.TempDir()
	teamsPath := filepath.Join(dir, "teams.json")
	runsPath := filepath.Join(dir, "team-runs.json")
	seed := LoadStore(teamsPath, runsPath)
	if err := seed.SaveTeam(testTeam()); err != nil {
		t.Fatal(err)
	}
	raw := `{"run-recover":{"id":"run-recover","teamId":"team-1","tasks":"不是数组"},` +
		`"run-noanchor":{"id":"run-noanchor","teamId":"team-1","tasks":"不是数组"}}`
	if err := os.WriteFile(runsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(t.TempDir(), "team-journal.jsonl")
	journal, err := OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if err := journal.Append(newEvent("run-recover", EventRunCreated, "user", map[string]any{"teamId": "team-1", "goal": "补回"})); err != nil {
		t.Fatal(err)
	}
	events, err := journal.Replay()
	if err != nil {
		t.Fatal(err)
	}
	store := LoadStore(teamsPath, runsPath)
	store.RebuildRunsFromJournal(events)
	warning := store.TeamsLedgerWarning()
	for _, want := range []string{"2 个执行记录无法读取", "补回 1 条", "1 条未能补回（运行日志里没有可补回的记录）"} {
		if !strings.Contains(warning, want) {
			t.Fatalf("提示应包含 %q: %q", want, warning)
		}
	}
	if strings.Contains(warning, "补回；") {
		t.Fatalf("有未能补回的记录时不能笼统写已补回: %q", warning)
	}
}
