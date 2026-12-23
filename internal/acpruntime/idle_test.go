package acpruntime

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/acpview"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// silentAgent answers everything except session/prompt, which it never
// replies to; received cancels are appended to a log for assertions.
func silentAgent(t *testing.T) (argv []string, cancelLog string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	log := filepath.Join(t.TempDir(), "cancels.log")
	cancelLog = log
	script := `import json,sys
log = open(` + pythonRepr(log) + `, "a")
for line in sys.stdin:
 m=json.loads(line); method=m.get("method")
 if "id" not in m:
  if method == "session/cancel":
   log.write(m.get("params",{}).get("sessionId","") + "\n"); log.flush()
  continue
 ident=m.get("id")
 if method == "session/prompt":
  continue  # never answers: the idle timeout must fire
 result={"sessionId":"sess-idle"} if method=="session/load" else {}
 print(json.dumps({"jsonrpc":"2.0","id":ident,"result":result}),flush=True)
`
	path := filepath.Join(t.TempDir(), "agent.py")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{python, "-u", path}, log
}

func pythonRepr(value string) string {
	return "'" + value + "'"
}

func TestPromptIdleTimeoutCancelsAndFailsTurn(t *testing.T) {
	argv, cancelLog := silentAgent(t)
	manager := NewCommand(argv)
	defer manager.Close()
	session, err := manager.Open("sess-idle", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	session.activitySlice = 20 * time.Millisecond
	session.mu.Unlock()
	if err := session.Prompt("hello", 60*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if session.Snapshot().MustGet("status") == "idle" && !session.PromptRunning() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	snapshot := session.Snapshot()
	if snapshot.MustGet("status") != "idle" || session.PromptRunning() {
		t.Fatalf("session state=%v running=%v", snapshot.MustGet("status"), session.PromptRunning())
	}
	turns, _ := snapshot.MustGet("turns").(*jsoncompat.Array)
	if len(turns.Items) == 0 {
		t.Fatal("prompt turn missing")
	}
	lastTurn, _ := turns.Items[len(turns.Items)-1].(*jsoncompat.Object)
	if lastTurn.MustGet("status") != "failed" {
		t.Fatalf("turn status=%v", lastTurn.MustGet("status"))
	}
	failure := false
	if messages, ok := lastTurn.MustGet("messages").(*jsoncompat.Array); ok {
		for _, item := range messages.Items {
			if message, ok := item.(*jsoncompat.Object); ok {
				if message.MustGet("kind") == "error" {
					failure = true
				}
			}
		}
	}
	if !failure {
		t.Fatalf("turn carries no error entry: %s", string(jsoncompat.EncodeCompact(lastTurn)))
	}
	deadline = time.Now().Add(3 * time.Second)
	var raw []byte
	var readErr error
	for {
		raw, readErr = os.ReadFile(cancelLog)
		if readErr == nil && len(raw) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent never received cancel: %v %q", readErr, raw)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A follow-up prompt is accepted again (the first was cleaned up).
	session.mu.Lock()
	session.activitySlice = 20 * time.Millisecond
	session.mu.Unlock()
	if err := session.Prompt("again", time.Hour); err != nil {
		t.Fatalf("follow-up prompt rejected: %v", err)
	}
}

func TestSweepIdleClosesUntouchedSessions(t *testing.T) {
	argv, _ := silentAgent(t)
	manager := NewCommand(argv)
	defer manager.Close()
	fresh, err := manager.Open("sess-fresh", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := manager.Open("sess-stale", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stale.mu.Lock()
	stale.touched = time.Now().Add(-10 * time.Minute)
	stale.mu.Unlock()
	if closed := manager.SweepIdle(5 * time.Minute); closed != 1 {
		t.Fatalf("sweep closed=%d", closed)
	}
	if manager.Get("sess-stale") != nil {
		t.Fatal("stale session survived the sweep")
	}
	if manager.Get("sess-fresh") == nil {
		t.Fatal("fresh session was swept")
	}
	_ = fresh
}

func TestSweepIdlePreservesManagedBackgroundGoal(t *testing.T) {
	argv, _ := silentAgent(t)
	manager := NewCommand(argv)
	defer manager.Close()
	session, err := manager.Open("sess-goal", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	manager.KeepAlive = func(id string) bool { return id == "sess-goal" }
	session.mu.Lock()
	session.touched = time.Now().Add(-10 * time.Minute)
	session.mu.Unlock()
	if closed := manager.SweepIdle(5 * time.Minute); closed != 0 {
		t.Fatalf("closed=%d", closed)
	}
	if manager.Get("sess-goal") != session {
		t.Fatal("background Goal session was evicted")
	}
}

// Closing the process stops the background work it owns, so an unwatched
// session stays open until that work has an outcome.
func TestSweepIdleKeepsRunningBackgroundWork(t *testing.T) {
	argv, _ := silentAgent(t)
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	for name, test := range map[string]struct {
		work     []acpview.BackgroundWork
		readOnly bool
		closed   int
	}{
		"running agent":              {work: []acpview.BackgroundWork{{StartedAt: ago(3 * time.Hour)}}},
		"silent command":             {work: []acpview.BackgroundWork{{StartedAt: ago(time.Hour), Until: time.Now().Add(time.Hour)}}},
		"silent beyond the limit":    {work: []acpview.BackgroundWork{{StartedAt: ago(3 * time.Hour), Until: ago(time.Hour)}}, closed: 1},
		"started by another process": {work: []acpview.BackgroundWork{{StartedAt: ago(5 * time.Hour)}}, closed: 1},
		"one of several still runs":  {work: []acpview.BackgroundWork{{StartedAt: ago(5 * time.Hour)}, {StartedAt: ago(time.Minute)}}},
		"read-only history":          {work: []acpview.BackgroundWork{{StartedAt: ago(time.Minute)}}, readOnly: true, closed: 1},
		"nothing in the background":  {closed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			manager := NewCommand(argv)
			defer manager.Close()
			session, err := manager.Open("sess-bg", "/work", 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			session.mu.Lock()
			session.openedAt, session.touched = ago(4*time.Hour), ago(10*time.Minute)
			session.background, session.readOnly = test.work, test.readOnly
			session.mu.Unlock()
			if closed := manager.SweepIdle(5 * time.Minute); closed != test.closed {
				t.Fatalf("closed=%d, want %d", closed, test.closed)
			}
		})
	}
}

// The transcript decides: the hold starts with a launch and ends with its
// outcome, without anyone reading the session.
func TestBackgroundHoldFollowsTheTranscript(t *testing.T) {
	argv, _ := silentAgent(t)
	manager := NewCommand(argv)
	defer manager.Close()
	var mu sync.Mutex
	next := &acpview.NativeSnapshot{Turns: []*jsoncompat.Object{nativeTurn("t1", "completed", "并行整理")}}
	manager.NativeInterval = 5 * time.Millisecond
	manager.Native = func(string) (*acpview.NativeSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		snapshot := next
		next = nil // an unchanged transcript reads as nil
		return snapshot, nil
	}
	session, err := manager.Open("sess-bg", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		work := []acpview.BackgroundWork{}
		if want {
			work = append(work, acpview.BackgroundWork{StartedAt: time.Now()})
		}
		mu.Lock()
		next = &acpview.NativeSnapshot{Background: work, Turns: []*jsoncompat.Object{nativeTurn("t1", "completed", "并行整理")}}
		mu.Unlock()
		deadline := time.Now().Add(3 * time.Second)
		for session.holdsBackground() != want {
			if time.Now().After(deadline) {
				t.Fatalf("hold=%v, want %v", !want, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond) // later nil reads keep the state
		if session.holdsBackground() != want {
			t.Fatal("an unchanged transcript changed the hold")
		}
		session.mu.Lock()
		session.touched = time.Now().Add(-10 * time.Minute)
		session.mu.Unlock()
		if closed := manager.SweepIdle(5 * time.Minute); (closed == 0) != want {
			t.Fatalf("closed=%d with hold=%v", closed, want)
		}
	}
}

// A main agent waiting on a long child agent can stay silent for minutes
// while no client watches; the sweeper must not cancel that turn or kill
// the process — awaitPrompt's own idle timeout bounds wedged turns.
func TestSweepIdleKeepsRunningTurn(t *testing.T) {
	argv, cancelLog := silentAgent(t)
	manager := NewCommand(argv)
	defer manager.Close()
	session, err := manager.Open("sess-busy", "/work", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Prompt("long subagent work", time.Hour); err != nil {
		t.Fatal(err)
	}
	if !session.PromptRunning() {
		t.Fatal("前置：回合应在执行中")
	}
	session.mu.Lock()
	session.touched = time.Now().Add(-10 * time.Minute)
	session.mu.Unlock()
	if closed := manager.SweepIdle(5 * time.Minute); closed != 0 {
		t.Fatalf("running turn was swept: closed=%d", closed)
	}
	if manager.Peek("sess-busy") != session || !session.PromptRunning() {
		t.Fatal("running session was evicted or its turn ended")
	}
	time.Sleep(100 * time.Millisecond)
	if raw, _ := os.ReadFile(cancelLog); len(raw) > 0 {
		t.Fatalf("agent received cancel: %q", raw)
	}
}
