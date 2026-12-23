package acpruntime

import (
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

func backgroundSnapshot(status string) *acpview.NativeSnapshot {
	builder := acpview.NewNativeBuilder("s")
	builder.User("并行整理")
	builder.TypedTool("call-1", "整理材料", "think", nil)
	builder.BackgroundAgent("call-1", status, "")
	builder.BackgroundTaskSource("call-1", "a1")
	builder.Agent("已在后台进行")
	return builder.Snapshot(false)
}

func TestSyncNativeFollowsBackgroundWorkDuringAPrompt(t *testing.T) {
	session := nativeSession()
	reads, snapshot := 0, backgroundSnapshot("in_progress")
	session.native = func(string) (*acpview.NativeSnapshot, error) { reads++; return snapshot, nil }
	session.syncNative()
	row := session.View.Turns[0].MustGet("messages").(*jsoncompat.Array).Items[1].(*jsoncompat.Object)
	if row.MustGet("status") != "inProgress" {
		t.Fatalf("row=%s", jsoncompat.EncodeCompact(row))
	}
	session.View.BeginTurn("另一个问题")
	session.promptRunning = true
	snapshot = backgroundSnapshot("completed")
	before := session.sequence
	session.syncNative()
	if row.MustGet("status") != "completed" || session.sequence <= before {
		t.Fatalf("background outcome not shown during the prompt: %s", jsoncompat.EncodeCompact(row))
	}
	if len(session.View.Turns) != 2 || session.View.Status != "active" {
		t.Fatal("the running prompt must keep its own turn")
	}
	// Nothing left to follow: the transcript is not read again mid-prompt.
	done := reads
	session.backgroundSynced = session.backgroundSynced.Add(-2 * nativeBackgroundInterval)
	session.syncNative()
	if reads != done {
		t.Fatal("transcript read during a prompt without open background work")
	}
}

func TestSyncNativePacesBackgroundReads(t *testing.T) {
	session := nativeSession()
	reads := 0
	session.native = func(string) (*acpview.NativeSnapshot, error) { reads++; return backgroundSnapshot("in_progress"), nil }
	session.syncNative()
	session.promptRunning = true
	for range 5 {
		session.syncNative()
	}
	if reads != 2 {
		t.Fatalf("reads=%d, want the first fold and one paced read", reads)
	}
}
