package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/notifications"
	"github.com/BenedictKing/mobile-bridge/internal/runnotification"
	"github.com/BenedictKing/mobile-bridge/internal/team"
)

type runNotifyCapture struct {
	t                 *testing.T
	path, title, body string
	calls             atomic.Int32
}

func TestTeamRunMobileInboxRecoversFailedAppend(t *testing.T) {
	for _, recovery := range []string{"next-event", "idle-worker", "shutdown", "restart"} {
		t.Run(recovery, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				store := team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "team-runs.json"))
				at := time.Now()
				run := &team.Run{ID: "run", TeamID: "team", Goal: "original", UpdatedAt: at}
				if err := store.SaveRun(run); err != nil {
					t.Fatal(err)
				}
				feed := notifications.NewMobileEvents(dir)
				push := notifications.NewMobilePush(dir, feed)
				stop, done := push.StartWorker(time.Minute, func() bool { return false })
				synctest.Wait()
				path := filepath.Join(dir, "mobile-events.json")
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyWaitingInput, at)
				appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyWaitingInput, at)
				if feed.Read(0, nil).Cursor != 0 {
					t.Fatal("uncommitted event became visible")
				}
				if recovery == "restart" {
					close(stop)
					<-done
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				want := 1
				switch recovery {
				case "next-event":
					appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyCompleted, at)
					want++
				case "idle-worker":
					time.Sleep(time.Minute)
					synctest.Wait()
				}
				if recovery != "restart" {
					if recovery != "shutdown" && feed.Read(0, nil).Cursor != int64(want) {
						t.Fatal("pending event still missing after storage recovery")
					}
					close(stop)
					<-done
				}
				snapshot := notifications.NewMobileEvents(dir).Read(0, nil)
				if len(snapshot.Events) != want || snapshot.Events[0].Kind != "request" || !strings.Contains(snapshot.Events[0].Title, "original") {
					t.Fatalf("reloaded events = %+v", snapshot.Events)
				}
				if want == 2 && snapshot.Events[1].Kind != "completion" {
					t.Fatalf("second event = %s", snapshot.Events[1].Kind)
				}
			})
		})
	}
}

// 同一 Run 每次停靠都是新事实，各自入箱；终态只入箱一次；同一事实重放仍幂等。
func TestTeamRunMobileInboxKeepsEachParkEpisode(t *testing.T) {
	dir := t.TempDir()
	store := team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "team-runs.json"))
	at := time.Now()
	run := &team.Run{ID: "run", TeamID: "team", Goal: "原始目标", UpdatedAt: at}
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	feed := notifications.NewMobileEvents(dir)
	appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyWaitingInput, at)
	appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyWaitingInput, at)
	appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyWaitingInput, at.Add(time.Minute))
	appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyCompleted, at.Add(2*time.Minute))
	appendTeamRunMobileEvent(feed, store, run.ID, runnotification.RunNotifyCompleted, at.Add(3*time.Minute))
	events := feed.Read(0, nil).Events
	if len(events) != 3 || events[0].Kind != "request" || events[1].Kind != "request" || events[2].Kind != "completion" {
		t.Fatalf("两次停靠各一条、终态一条，实际 %+v", events)
	}
}

func (c *runNotifyCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	var payload struct{ Title, Message string }
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Title != c.title || payload.Message != c.body {
		c.t.Errorf("通知载荷 = %+v, err=%v", payload, err)
	}
	// 在外部副作用发生时独立读取账本，证明原始记录已经提交且仍待发。
	raw, err := os.ReadFile(c.path)
	var rows map[string]json.RawMessage
	var row struct {
		RunID, Title string
		DeliveredAt  int64
	}
	if err != nil || json.Unmarshal(raw, &rows) != nil ||
		json.Unmarshal(rows[`["run", "run", "completed"]`], &row) != nil ||
		row.RunID != "run" || row.Title != c.title || row.DeliveredAt != 0 {
		c.t.Errorf("投递前缺少持久待发行: %s, err=%v", raw, err)
	}
	c.calls.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
}

func TestTeamRunNotificationRetriesProductionRecord(t *testing.T) {
	for _, recovery := range []string{"worker", "shutdown", "restart", "backfill"} {
		t.Run(recovery, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				store := team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "team-runs.json"))
				at := time.Now()
				run := &team.Run{ID: "run", TeamID: "team", Status: team.RunCompleted, Goal: "原始目标", UpdatedAt: at}
				if err := store.SaveRun(run); err != nil {
					t.Fatal(err)
				}
				kind := runnotification.RunNotifyCompleted
				title, body := team.RunNotificationText(run, store.Team(run.TeamID), kind)
				settings := []byte(`{"enabled":true,"server":"https://ntfy.invalid","topic":"runs"}`)
				if err := os.WriteFile(filepath.Join(dir, "notifications.json"), settings, 0o600); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, "team-run-notifications.json")
				capture := &runNotifyCapture{t: t, path: path, title: title, body: body}
				publisher := notifications.NewPublisher(&http.Client{Transport: capture})
				ledger := notifications.NewRunNotificationLedger(dir)
				if err := ledger.SetWatermark(at.Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
				// 仅阻塞账本原子替换，Run 快照与通知设置一直可读。
				old := filepath.Join(dir, "old-ledger")
				if err := os.Rename(path, old); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if recovery == "backfill" {
					backfillTeamRunNotifications(ledger, store, at)
				} else {
					recordTeamRunNotification(ledger, store, run.ID, kind, at)
				}
				worker := ledger.StartWorker(time.Minute, publisher)
				defer worker.Close()
				time.Sleep(2 * notifications.RunBackfillMargin)
				synctest.Wait()
				if calls := capture.calls.Load(); calls != 0 {
					t.Fatalf("写入失败期间投递了 %d 次", calls)
				}
				if recovery == "shutdown" || recovery == "restart" {
					worker.Close()
				}
				if recovery == "restart" {
					if err := ledger.SetWatermark(time.Now()); err == nil {
						t.Fatal("存储故障持续到关停应报告水位保存失败")
					}
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(old, path); err != nil {
					t.Fatal(err)
				}
				if recovery == "worker" || recovery == "backfill" {
					time.Sleep(time.Minute)
					synctest.Wait()
					if calls := capture.calls.Load(); calls != 1 || !ledger.Delivered(run.ID, kind) {
						t.Fatalf("存储恢复后 worker 应自动送达一次，投递 %d 次", calls)
					}
				}
				worker.Close()
				if recovery != "restart" {
					if err := ledger.SetWatermark(time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				restarted := notifications.NewRunNotificationLedger(dir)
				store = team.LoadStore(filepath.Join(dir, "teams.json"), filepath.Join(dir, "team-runs.json"))
				backfillTeamRunNotifications(restarted, store, time.Now())
				for range 2 {
					if err := restarted.Reconcile(time.Now(), publisher); err != nil {
						t.Fatal(err)
					}
				}
				if calls := capture.calls.Load(); calls != 1 || !notifications.NewRunNotificationLedger(dir).Delivered(run.ID, kind) {
					t.Fatalf("关停重启后应恰有一次投递和持久回执，投递 %d 次", calls)
				}
			})
		})
	}
}
