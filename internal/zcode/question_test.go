package zcode

import (
	"database/sql"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

const askInput = `{"questions":[{"header":"质量指标","question":"怎么衡量？","multiSelect":true,"options":[{"label":"通过率","description":"自动判分"},{"label":"时延"}]},{"header":"时间预算","question":"占用多久？","multiSelect":false,"options":[]}]}`

// seedQuestion leaves the last turn waiting on a question, as ZCode stores it
// before the person answers.
func seedQuestion(t *testing.T, db *sql.DB, presence bool) int64 {
	t.Helper()
	now := seed(t, db)
	insertRow(t, db, `INSERT INTO part VALUES (?, ?, ?, ?, ?, ?, ?)`, "ask", "m5", testSession, now-100, now-100,
		`{"type":"tool","callID":"c9","tool":"AskUserQuestion","state":{"status":"running","input":`+askInput+`}}`, 2)
	if presence {
		insertRow(t, db, `CREATE TABLE session_runtime_presence (session_id TEXT, owner_id TEXT, process_id INTEGER)`)
		insertRow(t, db, `INSERT INTO session_runtime_presence VALUES (?, 'owner', 4242)`, testSession)
	}
	return now
}

func lastStatus(snapshot *acpview.NativeSnapshot) any {
	return snapshot.Turns[len(snapshot.Turns)-1].MustGet("status")
}

func TestSourceShowsOpenQuestionUntilAnswered(t *testing.T) {
	db, path := openFixture(t)
	now := seedQuestion(t, db, true)
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetProcessAlive(func(pid int) bool { return pid == 4242 })
	snapshot, err := source.Load(testSession)
	if err != nil || snapshot == nil || len(snapshot.Questions) != 1 {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	card := snapshot.Questions[0]
	if card.MustGet("method") != acpview.MethodDesktopQuestion || card.MustGet("supported") != false {
		t.Fatalf("card=%s", jsoncompat.EncodeCompact(card))
	}
	want := `{"question":true,"questions":[{"header":"质量指标","question":"怎么衡量？","multiSelect":true,"options":[{"label":"通过率","description":"自动判分"},{"label":"时延","description":""}]},{"header":"时间预算","question":"占用多久？","multiSelect":false,"options":[]}]}`
	if got := string(jsoncompat.EncodeCompact(card.MustGet("params"))); got != want {
		t.Fatalf("params=%s", got)
	}

	// Waiting writes nothing. The live process keeps the turn running well past
	// the silence that would end any other turn.
	source.now = func() time.Time { return time.UnixMilli(now).Add(3 * time.Hour) }
	if again, err := source.Load(testSession); err != nil || again != nil {
		t.Fatalf("waiting question rebuilt: %+v err=%v", again, err)
	}
	source.Reset(testSession)
	reopened, err := source.Load(testSession)
	if err != nil || lastStatus(reopened) != "inProgress" || len(reopened.Questions) != 1 {
		t.Fatalf("reopened=%+v err=%v", reopened, err)
	}

	insertRow(t, db, `UPDATE part SET time_updated = ?, data = ? WHERE id = 'ask'`, now+1,
		`{"type":"tool","callID":"c9","tool":"AskUserQuestion","state":{"status":"completed","input":`+askInput+`,"output":"answered"}}`)
	answered, err := source.Load(testSession)
	if err != nil || answered == nil || len(answered.Questions) != 0 {
		t.Fatalf("answered=%+v err=%v", answered, err)
	}
}

func TestSourceDropsQuestionWhenItsProcessIsGone(t *testing.T) {
	db, path := openFixture(t)
	seedQuestion(t, db, true)
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	alive := true
	source.SetProcessAlive(func(int) bool { return alive })
	if snapshot, err := source.Load(testSession); err != nil || len(snapshot.Questions) != 1 {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	// ZCode quit without writing anything: only the process check can tell.
	alive = false
	gone, err := source.Load(testSession)
	if err != nil || gone == nil || len(gone.Questions) != 0 || lastStatus(gone) != "interrupted" {
		t.Fatalf("gone=%+v err=%v", gone, err)
	}
	if again, _ := source.Load(testSession); again != nil {
		t.Fatal("settled question rebuilt again")
	}
	source.Reset(testSession)
	reopened, err := source.Load(testSession)
	if err != nil || len(reopened.Questions) != 0 || lastStatus(reopened) != "interrupted" {
		t.Fatalf("reopened=%+v err=%v", reopened, err)
	}
}

func TestSourceQuestionWithoutProcessRecordFollowsSilenceLimit(t *testing.T) {
	db, path := openFixture(t)
	now := seedQuestion(t, db, false)
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetProcessAlive(func(int) bool { return true })
	if snapshot, err := source.Load(testSession); err != nil || len(snapshot.Questions) != 1 {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	source.now = func() time.Time { return time.UnixMilli(now).Add(16 * time.Minute) }
	stale, err := source.Load(testSession)
	if err != nil || stale == nil || len(stale.Questions) != 0 || lastStatus(stale) != "interrupted" {
		t.Fatalf("stale=%+v err=%v", stale, err)
	}
}

func TestSourceRowsCarryStoredTime(t *testing.T) {
	db, path := openFixture(t)
	now := seed(t, db)
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	snapshot, err := source.Load(testSession)
	if err != nil {
		t.Fatal(err)
	}
	messages := turnMessages(t, snapshot.Turns[1]) // user, tool, plan
	for index, want := range []any{jsoncompat.Num64(now - 300), jsoncompat.Num64(now - 200), nil} {
		if got := messages[index].MustGet(acpview.RowTimeKey); got != want {
			t.Fatalf("row %d time=%v, want %v", index, got, want)
		}
	}
}

func TestSourceShowsPlanWaitingForApproval(t *testing.T) {
	db, path := openFixture(t)
	now := seedQuestion(t, db, true)
	plan := func(state string) string {
		return `{"type":"tool","callID":"c9","tool":"ExitPlanMode","state":` + state + `}`
	}
	input := `"input":{"plan":"# 方案\n\n第一步","allowedPrompts":[{"prompt":"run tests","tool":"Bash"}]}`
	insertRow(t, db, `UPDATE part SET data = ? WHERE id = 'ask'`, plan(`{"status":"running",`+input+`}`))
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetProcessAlive(func(int) bool { return true })
	// Reading a plan takes longer than the silence limit.
	source.now = func() time.Time { return time.UnixMilli(now).Add(time.Hour) }
	waiting, err := source.Load(testSession)
	if err != nil || len(waiting.Questions) != 1 || lastStatus(waiting) != "inProgress" {
		t.Fatalf("waiting=%+v err=%v", waiting, err)
	}
	want := `{"id":"zcode-ask","method":"desktop/question","supported":false,"params":{"planContent":"# 方案\n\n第一步","allowedPrompts":[{"prompt":"run tests","tool":"Bash"}]}}`
	if got := string(jsoncompat.EncodeCompact(waiting.Questions[0])); got != want {
		t.Fatalf("card=%s", got)
	}
	// Sent back with feedback: ZCode records an error and carries on.
	insertRow(t, db, `UPDATE part SET time_updated = ?, data = ? WHERE id = 'ask'`, now+1, plan(`{"status":"error",`+input+`,"error":"换个做法"}`))
	rejected, err := source.Load(testSession)
	if err != nil || rejected == nil || len(rejected.Questions) != 0 {
		t.Fatalf("rejected=%+v err=%v", rejected, err)
	}
}

func TestSourceRunningToolIsNotAQuestion(t *testing.T) {
	db, path := openFixture(t)
	seed(t, db) // ends at a running Read
	insertRow(t, db, `INSERT INTO part VALUES (?, ?, ?, ?, ?, ?, ?)`, "empty", "m5", testSession, 1, 1,
		`{"type":"tool","tool":"ExitPlanMode","state":{"status":"running","input":{"plan":"  "}}}`, 2)
	source, err := OpenSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if snapshot, err := source.Load(testSession); err != nil || len(snapshot.Questions) != 0 {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
}
