package notifications

// runledger_test.go 是 Run 通知账本的单元测试（§12 阶段四工作项 3/5）：
// Record 幂等与反复类重臂、原子写（杀进程模拟半写后可加载）、每键指数退避
// 曲线（stall 类 20 分钟下限）、送达转痕迹与保留期、水位制启动补发扫描
// （窗口内补发/痕迹在的跳过/崩溃陈旧水位不轰炸/首启无水位不回扫）、
// httptest fake 服务端验证 ntfy/bark 载荷含 click deep link（照 publish_test
// 先例）。等待不用固定 sleep 判定正确性（§13.1）。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/runnotification"
)

func runRowOf(t *testing.T, ledger *RunNotificationLedger, runID, kind string) *runNotificationRow {
	t.Helper()
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	row := ledger.rows[runNotifyKey(runID, kind)]
	if row == nil {
		return nil
	}
	copied := *row
	return &copied
}

func runRowCount(ledger *RunNotificationLedger) int {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	return len(ledger.rows)
}

// writeRunNotifySettings 落一份通知设置（ReadSettings 按缺省合并，测试只写
// 关心的键）。
func writeRunNotifySettings(t *testing.T, dir string, fields map[string]any) {
	t.Helper()
	object := jsoncompat.NewObject()
	for key, value := range fields {
		object.Set(key, value)
	}
	if err := os.WriteFile(filepath.Join(dir, "notifications.json"),
		append(jsoncompat.EncodePythonIndent2(object), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunClickURLComposition(t *testing.T) {
	if got := RunClickURL("https://gw.example.com/", "team-1", "run-9"); got != "https://gw.example.com/#run=team-1/run-9" {
		t.Fatalf("click 组装不符: %s", got)
	}
	if got := RunClickURL("", "team-1", "run-9"); got != "" {
		t.Fatalf("空 clickBase 不应带跳转: %s", got)
	}
}

// 用内存中的 HTTP 响应驱动真实 Publisher，无需监听端口或连接通知服务。
type runNotifyTransport func(*http.Request) (*http.Response, error)

func (f runNotifyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func runTestPublisher(t *testing.T, dir string, send func(*http.Request) int) *Publisher {
	t.Helper()
	writeRunNotifySettings(t, dir, map[string]any{
		"enabled": true, "server": "https://notify.invalid", "topic": "runs",
	})
	return NewPublisher(&http.Client{Transport: runNotifyTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		return &http.Response{StatusCode: send(r), Body: io.NopCloser(strings.NewReader(`{"code":200}`))}, nil
	})})
}

// 只阻塞账本目标的原子替换，保留已有文件和可读的通知设置。
func blockRunLedgerWrite(t *testing.T, ledger *RunNotificationLedger) func() {
	t.Helper()
	path := ledger.path()
	saved := filepath.Join(t.TempDir(), "saved")
	err := os.Rename(path, saved)
	hadFile := err == nil
	if !hadFile && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if removeErr := os.Remove(path); removeErr != nil {
			t.Fatal(removeErr)
		}
		if hadFile {
			if err := os.Rename(saved, path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func checkRunWake(t *testing.T, ledger *RunNotificationLedger, want bool) {
	t.Helper()
	woke := false
	select {
	case <-ledger.wake:
		woke = true
	default:
	}
	if woke != want {
		t.Errorf("worker 唤醒 = %v，期望 %v", woke, want)
	}
}

func checkRunRow(t *testing.T, ledger *RunNotificationLedger, want runNotificationRow) {
	t.Helper()
	if got := runRowOf(t, ledger, want.RunID, want.Kind); got == nil || *got != want {
		t.Fatalf("账本行 = %+v，期望 %+v", got, want)
	}
}

func TestRunLedgerFailedRecordCannotWakeOrPublish(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	ledger.wake = make(chan struct{}, 1)
	calls := 0
	publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
		calls++
		return http.StatusOK
	})
	now := time.Unix(8000, 0)
	restore := blockRunLedgerWrite(t, ledger)
	if err := ledger.Record("run", "team", runnotification.RunNotifyCompleted, "title", "body", now); err == nil {
		t.Fatal("应报告写入失败")
	}
	checkRunWake(t, ledger, false)
	if err := ledger.Reconcile(now, publisher); err == nil {
		t.Fatal("存储故障持续时应报告补写失败")
	}
	checkRunWake(t, ledger, false)
	if calls != 0 || runRowCount(ledger) != 0 {
		t.Errorf("写入失败后 Reconcile 仍能看到通知：投递 %d 次，行数 %d", calls, runRowCount(ledger))
	}
	restore()
	for range 2 {
		if err := ledger.Reconcile(now, publisher); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || !NewRunNotificationLedger(ledger.DataDir).Delivered("run", runnotification.RunNotifyCompleted) {
		t.Fatalf("重试成功应投递一次并保留回执，投递 %d 次", calls)
	}
}

func TestRunLedgerEventRearmWithUnsavedReceipt(t *testing.T) {
	for _, kind := range []string{runnotification.RunNotifyCompleted, runnotification.RunNotifyWaitingInput, runnotification.RunNotifyStall} {
		t.Run(kind, func(t *testing.T) {
			ledger := NewRunNotificationLedger(t.TempDir())
			at := time.Unix(10000, 0)
			var titles []string
			publisher := runTestPublisher(t, ledger.DataDir, func(r *http.Request) int {
				var payload struct{ Title string }
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				titles = append(titles, payload.Title)
				return http.StatusOK
			})
			if err := ledger.Record("run", "team", kind, "首次", "", at); err != nil {
				t.Fatal(err)
			}
			restore := blockRunLedgerWrite(t, ledger)
			if err := ledger.Reconcile(at, publisher); err == nil || !ledger.Delivered("run", kind) {
				t.Fatalf("已送达，回执应等待补存: %v", err)
			}
			next := at.Add(time.Minute)
			for _, title := range []string{"第二段", "更新后的第二段"} {
				err := ledger.Record("run", "team", kind, title, "", next)
				if (err != nil) != runnotification.Recurring(kind) {
					t.Fatalf("终态应去重，反复类应报告重臂写失败: %v", err)
				}
			}
			if err := ledger.Reconcile(next, publisher); err == nil || len(titles) != 1 || !ledger.Delivered("run", kind) {
				t.Fatalf("写失败期间应保留原回执: %v, %v", titles, err)
			}
			restore()
			if err := ledger.Reconcile(next, publisher); err != nil {
				t.Fatal(err)
			}
			restarted := NewRunNotificationLedger(ledger.DataDir)
			if err := restarted.Reconcile(next, publisher); err != nil {
				t.Fatal(err)
			}
			want := "首次"
			if runnotification.Recurring(kind) {
				want += ",更新后的第二段"
			}
			if strings.Join(titles, ",") != want || !restarted.Delivered("run", kind) {
				t.Fatalf("恢复并重启后投递 = %v，期望 %s 和持久回执", titles, want)
			}
		})
	}
}

func TestRunLedgerEventRefreshDuringPublishRetriesOnlyTheWrite(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	now := time.Unix(10000, 0)
	kind := runnotification.RunNotifyWaitingInput
	for i := 1; i < runNotifyLimit; i++ {
		row := &runNotificationRow{RunID: strconv.Itoa(i), Kind: runnotification.RunNotifyCompleted, At: now.Unix() + 1, DeliveredAt: now.Unix()}
		ledger.rows[runNotifyKey(row.RunID, row.Kind)] = row
	}
	if err := ledger.Record("run", "team", kind, "首次", "", now); err != nil {
		t.Fatal(err)
	}
	var restore func()
	calls := 0
	publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
		calls++
		if calls == 1 {
			restore = blockRunLedgerWrite(t, ledger)
			if err := ledger.Record("run", "team", kind, "在途刷新", "", now); err == nil {
				t.Fatal("刷新应报告写失败")
			}
			restore()
			// 满额时插入另一个键，裁掉正在投递的原行。待补写的刷新仍属于这次投递。
			if err := ledger.Record("other", "team", kind, "", "", now.Add(-runNotifyRetention)); err != nil {
				t.Fatal(err)
			}
			if runRowOf(t, ledger, "run", kind) != nil {
				t.Fatal("在途行应已被裁剪")
			}
			restore = blockRunLedgerWrite(t, ledger)
		}
		return http.StatusOK
	})
	if err := ledger.Reconcile(now, publisher); err == nil || restore == nil {
		t.Fatalf("在途回执写入应失败: %v", err)
	}
	restore()
	if err := ledger.Reconcile(now, publisher); err != nil {
		t.Fatal(err)
	}
	row := runRowOf(t, NewRunNotificationLedger(ledger.DataDir), "run", kind)
	if calls != 1 || row == nil || row.DeliveredAt != now.Unix() || row.Title != "在途刷新" {
		t.Fatalf("在途刷新与回执应一同补存，投递 %d 次，行 %+v", calls, row)
	}
}

func TestRunLedgerFullWriteQueuePreservesBackfillWindow(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	old := time.Unix(10000, 0)
	if err := ledger.SetWatermark(old); err != nil {
		t.Fatal(err)
	}
	scan := old.Add(time.Hour)
	candidate := RunBackfillCandidate{RunID: "old", Kind: runnotification.RunNotifyCompleted, UpdatedAt: old}
	restore := blockRunLedgerWrite(t, ledger)
	if ledger.Backfill(scan, 0, []RunBackfillCandidate{candidate}) != 0 {
		t.Fatal("失败的历史补记不应计为成功")
	}
	// 模拟已积压的其他不同键，最后一条经真实写失败触发上限。
	for i := 1; i < runNotifyLimit; i++ {
		row := &runNotificationRow{RunID: strconv.Itoa(i), Kind: runnotification.RunNotifyCompleted}
		ledger.unwritten[runNotifyKey(row.RunID, row.Kind)] = runNotificationWrite{target: row, at: scan.Unix() + 1, sourceAt: scan}
	}
	if err := ledger.Record("last", "", runnotification.RunNotifyCompleted, "", "", scan.Add(time.Minute)); err == nil {
		t.Fatal("应报告写失败")
	}
	if _, retained := ledger.unwritten[runNotifyKey("old", candidate.Kind)]; retained || len(ledger.unwritten) != runNotifyLimit {
		t.Fatalf("超过上限应裁剪最老键，现有 %d 条", len(ledger.unwritten))
	}
	shutdown := scan.Add(time.Hour)
	if err := ledger.SetWatermark(shutdown); err == nil || !ledger.Watermark().Equal(old) {
		t.Fatalf("关停写失败应保留旧水位: %v", err)
	}
	restore()
	if err := ledger.SetWatermark(shutdown); err != nil {
		t.Fatal(err)
	}
	restarted := NewRunNotificationLedger(ledger.DataDir)
	if len(ledger.unwritten) != 0 || runRowCount(restarted) != runNotifyLimit || restarted.Watermark().After(old) {
		t.Fatalf("关停后队列 %d，持久行 %d，水位 %v", len(ledger.unwritten), runRowCount(restarted), restarted.Watermark())
	}
	if n := restarted.Backfill(shutdown, 0, []RunBackfillCandidate{candidate}); n != 1 {
		t.Fatalf("原始 UpdatedAt 仍应在窗口内，补记 %d 条", n)
	}
	if runRowOf(t, NewRunNotificationLedger(ledger.DataDir), "old", candidate.Kind) == nil {
		t.Fatal("满额时补记成功的事实必须实际在盘")
	}
}

func TestRunLedgerFailedRefreshAndRearm(t *testing.T) {
	for _, kind := range []string{runnotification.RunNotifyCompleted, runnotification.RunNotifyWaitingInput, runnotification.RunNotifyStall} {
		t.Run(kind, func(t *testing.T) {
			ledger := NewRunNotificationLedger(t.TempDir())
			at := time.Unix(8000, 0)
			calls := 0
			publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
				calls++
				if kind == runnotification.RunNotifyCompleted && calls == 1 {
					return http.StatusServiceUnavailable
				}
				return http.StatusOK
			})
			if err := ledger.Record("run", "team", kind, "旧", "旧正文", at); err != nil {
				t.Fatal(err)
			}
			if err := ledger.Reconcile(at, publisher); err != nil {
				t.Fatal(err)
			}
			old := *runRowOf(t, ledger, "run", kind)
			next := at.Add(time.Second)
			record := func() error { return ledger.Record("run", "team", kind, "新", "新正文", next) }
			ledger.wake = make(chan struct{}, 1)
			restore := blockRunLedgerWrite(t, ledger)
			if err := record(); err == nil {
				t.Fatal("应报告更新或重臂写入失败")
			}
			checkRunWake(t, ledger, false)
			checkRunRow(t, ledger, old)
			if err := ledger.Reconcile(next, publisher); err == nil || calls != 1 {
				t.Fatalf("写失败后应保留退避或送达痕迹：投递 %d 次，err=%v", calls, err)
			}
			checkRunWake(t, ledger, false)
			checkRunRow(t, ledger, old)
			restore()
			checkRunRow(t, NewRunNotificationLedger(ledger.DataDir), old)
			if err := ledger.Reconcile(next, nil); err != nil {
				t.Fatal(err)
			}
			want := old
			want.Title, want.Body, want.At, want.DeliveredAt = "新", "新正文", next.Unix(), 0
			checkRunRow(t, ledger, want)
			checkRunRow(t, NewRunNotificationLedger(ledger.DataDir), want)
			if err := ledger.Reconcile(next, publisher); err != nil {
				t.Fatal(err)
			}
			if kind == runnotification.RunNotifyCompleted {
				if calls != 1 {
					t.Fatalf("刷新后应保留退避，实际已投递 %d 次", calls)
				}
				if err := ledger.Reconcile(time.Unix(old.NextAttempt, 0), publisher); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 || !ledger.Delivered("run", kind) {
				t.Fatalf("重试入账后应送达一次，累计投递 %d 次", calls)
			}
		})
	}
}

func TestRunLedgerTrimCommitsWithRecord(t *testing.T) {
	at := time.Unix(10000, 0)
	ledger := NewRunNotificationLedger(t.TempDir())
	// 一次写入满额账本，最老的已送达行是本次裁剪的唯一目标。
	for i := 0; i < runNotifyLimit; i++ {
		row := &runNotificationRow{RunID: strconv.Itoa(i), Kind: runnotification.RunNotifyCompleted, At: at.Unix() + 2*int64(i)}
		row.DeliveredAt = row.At
		ledger.rows[runNotifyKey(row.RunID, row.Kind)] = row
	}
	if err := ledger.SetWatermark(at); err != nil {
		t.Fatal(err)
	}
	record := func() error {
		return ledger.Record("new", "team", runnotification.RunNotifyCompleted, "标题", "正文", at.Add(time.Second))
	}
	check := func(l *RunNotificationLedger, committed bool) {
		t.Helper()
		old := l.Delivered("0", runnotification.RunNotifyCompleted)
		added := runRowOf(t, l, "new", runnotification.RunNotifyCompleted) != nil
		if runRowCount(l) != runNotifyLimit || old == committed || added != committed {
			t.Fatalf("裁剪提交=%v：%d 行，旧痕迹=%v，新行=%v", committed, runRowCount(l), old, added)
		}
	}
	restore := blockRunLedgerWrite(t, ledger)
	if err := record(); err == nil {
		t.Fatal("应报告触发裁剪的写入失败")
	}
	check(ledger, false)
	restore()
	check(NewRunNotificationLedger(ledger.DataDir), false)
	if err := record(); err != nil {
		t.Fatal(err)
	}
	check(ledger, true)
	check(NewRunNotificationLedger(ledger.DataDir), true)

	// 此时 new 是最老行。在它投递期间触发裁剪，再以同一个键记入另一条事实。
	now := at.Add(2 * time.Hour)
	publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
		for _, id := range []string{"other", "new"} {
			if err := ledger.Record(id, "team", runnotification.RunNotifyCompleted, "重建", "正文", now); err != nil {
				t.Fatal(err)
			}
		}
		return http.StatusOK
	})
	if err := ledger.Reconcile(now, publisher); err != nil {
		t.Fatal(err)
	}
	want := runNotificationRow{RunID: "new", TeamID: "team", Kind: runnotification.RunNotifyCompleted, Title: "重建", Body: "正文", At: now.Unix()}
	checkRunRow(t, ledger, want)
	checkRunRow(t, NewRunNotificationLedger(ledger.DataDir), want)
}

func TestRunLedgerFailedWatermarkKeepsBackfillWindow(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	old := time.Unix(10000, 0)
	next := old.Add(time.Hour)
	if err := ledger.SetWatermark(old); err != nil {
		t.Fatal(err)
	}
	restore := blockRunLedgerWrite(t, ledger)
	if err := ledger.SetWatermark(next); err == nil {
		t.Fatal("应报告水位写入失败")
	}
	restore()
	if !ledger.Watermark().Equal(old) || !NewRunNotificationLedger(ledger.DataDir).Watermark().Equal(old) {
		t.Fatal("保存水位失败后应保留原水位")
	}
	candidates := []RunBackfillCandidate{{RunID: "run", Kind: runnotification.RunNotifyCompleted, UpdatedAt: old}}
	if n := ledger.Backfill(next, RunBackfillMargin, candidates); n != 1 {
		t.Fatalf("旧水位窗口内应补记 1 条，实际 %d", n)
	}
	if err := ledger.SetWatermark(next); err != nil {
		t.Fatal(err)
	}
	loaded := NewRunNotificationLedger(ledger.DataDir)
	if !loaded.Watermark().Equal(next) || loaded.Backfill(next, RunBackfillMargin, candidates) != 0 {
		t.Fatal("重试后应按新水位过滤补记")
	}
}

func TestRunLedgerReconcileRetriesReceiptSave(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ledger := NewRunNotificationLedger(t.TempDir())
			now := time.Unix(10000, 0)
			calls := 0
			publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
				calls++
				return status
			})
			if err := ledger.Record("run", "team", runnotification.RunNotifyCompleted, "标题", "正文", now); err != nil {
				t.Fatal(err)
			}
			pending := *runRowOf(t, ledger, "run", runnotification.RunNotifyCompleted)
			restore := blockRunLedgerWrite(t, ledger)
			if err := ledger.Reconcile(now, publisher); err == nil || calls != 1 {
				t.Fatalf("投递后应报告回执写入失败，投递 %d 次，err=%v", calls, err)
			}
			want := pending
			if status == http.StatusOK {
				want.DeliveredAt = now.Unix()
			} else {
				want.Attempts, want.NextAttempt = 1, now.Add(10*time.Second).Unix()
			}
			checkRunRow(t, ledger, want)
			if err := ledger.Reconcile(now, publisher); err == nil || calls != 1 {
				t.Fatalf("存储故障持续时应仅重试写回，投递 %d 次，err=%v", calls, err)
			}
			restore()
			checkRunRow(t, NewRunNotificationLedger(ledger.DataDir), pending)
			if err := ledger.Reconcile(now, publisher); err != nil {
				t.Fatal(err)
			}
			restarted := NewRunNotificationLedger(ledger.DataDir)
			checkRunRow(t, restarted, want)
			if err := restarted.Reconcile(now, publisher); err != nil || calls != 1 {
				t.Fatalf("补存及重启后应去重或遵守退避，投递 %d 次，err=%v", calls, err)
			}
			if status != http.StatusOK {
				if err := restarted.Reconcile(time.Unix(want.NextAttempt, 0), publisher); err != nil || calls != 2 {
					t.Fatalf("退避到期应恢复重试，投递 %d 次，err=%v", calls, err)
				}
			}
		})
	}
}

func TestRunLedgerConcurrentRefreshDuringPublish(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	now := time.Unix(10000, 0)
	started, resume := make(chan struct{}), make(chan struct{})
	var first sync.Once
	var calls atomic.Int32
	publisher := runTestPublisher(t, ledger.DataDir, func(r *http.Request) int {
		calls.Add(1)
		var payload struct{ Title, Body, Message string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Title != "旧标题" || (payload.Body != "旧正文" && payload.Message != "旧正文") {
			t.Errorf("同一次多渠道投递应使用同一份快照：%+v", payload)
		}
		first.Do(func() {
			close(started)
			select {
			case <-resume:
			case <-time.After(5 * time.Second):
				t.Error("在途投递阻塞了 Record")
			}
		})
		return http.StatusOK
	})
	writeRunNotifySettings(t, ledger.DataDir, map[string]any{
		"enabled": true, "server": "https://ntfy.invalid", "topic": "runs",
		"barkEnabled": true, "barkServer": "https://bark.invalid", "barkKey": "bk",
	})
	if err := ledger.Record("run", "team", runnotification.RunNotifyWaitingInput, "旧标题", "旧正文", now); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- ledger.Reconcile(now, publisher) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("未开始投递")
	}
	go func() { done <- ledger.Reconcile(now, publisher) }()
	err := ledger.Record("run", "team", runnotification.RunNotifyWaitingInput, "新标题", "新正文", now.Add(time.Second))
	close(resume)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	row := runRowOf(t, NewRunNotificationLedger(ledger.DataDir), "run", runnotification.RunNotifyWaitingInput)
	if calls.Load() != 2 || row == nil || row.Title != "新标题" || row.Body != "新正文" || row.DeliveredAt != now.Unix() {
		t.Fatalf("应保留刷新后的内容，并为每个渠道只投递一次：行=%+v，调用=%d", row, calls.Load())
	}
}

func TestRunLedgerRetentionWriteRetry(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	now := time.Unix(10000, 0)
	after := now.Add(runNotifyRetention + time.Second)
	calls := 0
	publisher := runTestPublisher(t, ledger.DataDir, func(*http.Request) int {
		calls++
		return http.StatusOK
	})
	if err := ledger.Record("complete", "", runnotification.RunNotifyCompleted, "", "", now); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile(now, publisher); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record("pending", "", runnotification.RunNotifyFailed, "", "", now); err != nil {
		t.Fatal(err)
	}
	restore := blockRunLedgerWrite(t, ledger)
	if err := ledger.Reconcile(after, publisher); err == nil || calls != 1 {
		t.Fatalf("应报告过期清理失败，投递 %d 次，err=%v", calls, err)
	}
	if !ledger.Delivered("complete", runnotification.RunNotifyCompleted) || runRowOf(t, ledger, "pending", runnotification.RunNotifyFailed) == nil {
		t.Fatal("清理失败应保留已送达和待发的旧行")
	}
	restore()
	if err := ledger.Reconcile(after, publisher); err != nil || calls != 1 {
		t.Fatalf("清理重试不应投递过期行，投递 %d 次，err=%v", calls, err)
	}
	if runRowCount(ledger) != 0 || runRowCount(NewRunNotificationLedger(ledger.DataDir)) != 0 {
		t.Fatal("清理成功后应持久化空账本")
	}
}

// TestRunLedgerRecordDedupAndRearm：Record 幂等（同键待发不重置退避）；终态
// 类送达后永不再发；waiting_input/stall 送达后按新事件重臂。
func TestRunLedgerRecordDedupAndRearm(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	at := time.Unix(1000, 0)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "t1", "b1", at); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "t2", "b2", at); err != nil {
		t.Fatal(err)
	}
	if runRowCount(ledger) != 1 {
		t.Fatalf("同键重记不应新增行: %d", runRowCount(ledger))
	}
	row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyCompleted)
	if row.Title != "t2" || row.DeliveredAt != 0 || row.Attempts != 0 {
		t.Fatalf("待发重记应刷新文案且不重置状态: %+v", row)
	}
	// 手工落送达痕迹（送达路径由 Reconcile 测试覆盖）。
	ledger.mu.Lock()
	ledger.rows[runNotifyKey("run-1", runnotification.RunNotifyCompleted)].DeliveredAt = at.Unix()
	ledger.rows[runNotifyKey("run-1", runnotification.RunNotifyWaitingInput)] = &runNotificationRow{
		RunID: "run-1", TeamID: "team-1", Kind: runnotification.RunNotifyWaitingInput, At: at.Unix(), DeliveredAt: at.Unix()}
	ledger.mu.Unlock()
	// 终态类：已送达 → no-op。
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "t3", "b3", at); err != nil {
		t.Fatal(err)
	}
	if row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyCompleted); row.DeliveredAt == 0 || row.Title != "t2" {
		t.Fatalf("终态类已送达应永久去重: %+v", row)
	}
	// 反复类（waiting_input/stall）：已送达 → 重臂为待发。
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyWaitingInput, "w1", "wb", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyWaitingInput); row.DeliveredAt != 0 || row.Title != "w1" || row.NextAttempt != 0 {
		t.Fatalf("waiting_input 送达后应按新停靠重臂: %+v", row)
	}
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyStall, "s1", "sb", at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyStall); row.DeliveredAt != 0 || row.Title != "s1" {
		t.Fatalf("stall 送达后应按下段停滞重臂: %+v", row)
	}
	if err := ledger.Record("", "team-1", runnotification.RunNotifyCompleted, "t", "b", at); err == nil {
		t.Fatal("空 runID 应报错")
	}
}

// TestRunLedgerAtomicWriteAndTornLoad：写盘走临时文件+rename（杀进程最多留
// 孤儿 tmp，主文件恒完整）；半写主文件（旧非原子写遗留/磁盘损坏形态）按空
// 账本加载，绝不拒绝启动。
func TestRunLedgerAtomicWriteAndTornLoad(t *testing.T) {
	dir := t.TempDir()
	ledger := NewRunNotificationLedger(dir)
	at := time.Unix(2000, 0)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "标题", "正文", at); err != nil {
		t.Fatal(err)
	}
	if err := ledger.SetWatermark(at); err != nil {
		t.Fatal(err)
	}
	// 正常往返：重新加载后行与水位都在。
	loaded := NewRunNotificationLedger(dir)
	if row := runRowOf(t, loaded, "run-1", runnotification.RunNotifyCompleted); row == nil || row.Title != "标题" || row.At != at.Unix() {
		t.Fatalf("行应持久化往返: %+v", row)
	}
	if !loaded.Watermark().Equal(at) {
		t.Fatalf("水位应持久化往返: %v", loaded.Watermark())
	}
	// 杀进程模拟①：rename 前的孤儿临时文件（垃圾内容）不影响加载。
	path := filepath.Join(dir, "team-run-notifications.json")
	tmp := path + ".tmp-99999-1"
	if err := os.WriteFile(tmp, []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := NewRunNotificationLedger(dir)
	if runRowOf(t, again, "run-1", runnotification.RunNotifyCompleted) == nil {
		t.Fatal("孤儿 tmp 不应影响主文件加载")
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	// 杀进程模拟②：主文件被截成半截 JSON（非原子写者的崩溃残留形态）——
	// 按空账本加载，不 panic、不报错。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	torn := NewRunNotificationLedger(dir)
	if runRowCount(torn) != 0 || !torn.Watermark().IsZero() {
		t.Fatalf("半文件应按空账本启动: rows=%d watermark=%v", runRowCount(torn), torn.Watermark())
	}
}

// TestRunLedgerBackoffCurve：每键指数退避 next=now+min(300,5*2^attempts) 秒；
// 未到期不重试；stall 类下限 20 分钟。
func TestRunLedgerBackoffCurve(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeRunNotifySettings(t, dir, map[string]any{
		"enabled": true, "server": server.URL, "topic": "runs",
	})
	ledger := NewRunNotificationLedger(dir)
	publisher := NewPublisher(nil)
	t0 := time.Unix(3000, 0)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "标题", "正文", t0); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record("run-2", "team-1", runnotification.RunNotifyStall, "停滞", "停滞正文", t0); err != nil {
		t.Fatal(err)
	}
	// 退避曲线：attempts=n → next=t0+min(300,5*2^n) 秒。
	wantCurve := []int64{10, 20, 40, 80, 160, 300, 300}
	offset := int64(0)
	for i, want := range wantCurve {
		attemptAt := t0.Add(time.Duration(offset) * time.Second)
		if err := ledger.Reconcile(attemptAt, publisher); err != nil {
			t.Fatal(err)
		}
		row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyCompleted)
		if row.Attempts != i+1 {
			t.Fatalf("第 %d 次重试后 attempts 应为 %d，实际 %d", i+1, i+1, row.Attempts)
		}
		if row.NextAttempt != attemptAt.Unix()+want {
			t.Fatalf("第 %d 次失败退避应为 +%ds，实际 +%ds", i+1, want, row.NextAttempt-attemptAt.Unix())
		}
		// 未到期不重试。
		if err := ledger.Reconcile(attemptAt.Add(time.Duration(want-1)*time.Second), publisher); err != nil {
			t.Fatal(err)
		}
		if row = runRowOf(t, ledger, "run-1", runnotification.RunNotifyCompleted); row.Attempts != i+1 {
			t.Fatalf("退避未到期不应重试: attempts=%d", row.Attempts)
		}
		offset += want
	}
	// stall 类：首次失败即 20 分钟下限。
	if err := ledger.Reconcile(t0, publisher); err != nil {
		t.Fatal(err)
	}
	stall := runRowOf(t, ledger, "run-2", runnotification.RunNotifyStall)
	if stall.Attempts != 1 || stall.NextAttempt != t0.Unix()+int64(runNotifyStallFloor/time.Second) {
		t.Fatalf("stall 退避应命中 20 分钟下限: %+v", stall)
	}
	mu.Lock()
	total := requests
	mu.Unlock()
	if total != len(wantCurve)+1 {
		t.Fatalf("发送次数应与到期重试一致（%d），实际 %d", len(wantCurve)+1, total)
	}
}

// TestRunLedgerReconcileDeliversClickPayload：fake ntfy/bark 服务端（照
// publish_test 先例）验证载荷含 click deep link；送达后行转痕迹、不再重发、
// 保留 7 天后清理。
func TestRunLedgerReconcileDeliversClickPayload(t *testing.T) {
	var mu sync.Mutex
	seen := []map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value map[string]any
		_ = json.NewDecoder(r.Body).Decode(&value)
		mu.Lock()
		seen = append(seen, value)
		mu.Unlock()
		if r.URL.Path == "/push" {
			_, _ = w.Write([]byte(`{"code":200}`))
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	writeRunNotifySettings(t, dir, map[string]any{
		"enabled": true, "server": server.URL, "topic": "runs", "token": "tk",
		"barkEnabled": true, "barkServer": server.URL, "barkKey": "bk",
		"clickBase": "https://gw.example.com",
	})
	ledger := NewRunNotificationLedger(dir)
	publisher := NewPublisher(nil)
	t0 := time.Unix(4000, 0)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "运行完成：目标", "正文", t0); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile(t0, publisher); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	payloads := append([]map[string]any(nil), seen...)
	mu.Unlock()
	if len(payloads) != 2 {
		t.Fatalf("ntfy 与 Bark 应各收到一条，实际 %d: %#v", len(payloads), payloads)
	}
	ntfy, bark := payloads[0], payloads[1]
	if ntfy["click"] != "https://gw.example.com/#run=team-1/run-1" || ntfy["title"] != "运行完成：目标" {
		t.Fatalf("ntfy 载荷应含 click 与标题: %#v", ntfy)
	}
	if ntfy["message"] != "正文" {
		t.Fatalf("ntfy 正文不符: %#v", ntfy)
	}
	if bark["url"] != "https://gw.example.com/#run=team-1/run-1" || bark["title"] != "运行完成：目标" {
		t.Fatalf("Bark 载荷应含 url 跳转与标题: %#v", bark)
	}
	// 送达后转痕迹；同刻再 reconcile 不重发。
	if !ledger.Delivered("run-1", runnotification.RunNotifyCompleted) {
		t.Fatal("送达痕迹应在")
	}
	if err := ledger.Reconcile(t0.Add(time.Minute), publisher); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	after := len(seen)
	mu.Unlock()
	if after != 2 {
		t.Fatalf("已送达不应重发，实际 %d 条", after)
	}
	// 痕迹保留 7 天后清理（此后同类通知可再发）。
	if err := ledger.Reconcile(t0.Add(8*24*time.Hour), publisher); err != nil {
		t.Fatal(err)
	}
	if runRowOf(t, ledger, "run-1", runnotification.RunNotifyCompleted) != nil {
		t.Fatal("超期送达痕迹应清理")
	}
}

// TestRunLedgerReconcileNoChannelsKeepsPending：通知全关时不尝试、不计
// 失败（开启后随下轮发出），行保持待发。
func TestRunLedgerReconcileNoChannelsKeepsPending(t *testing.T) {
	ledger := NewRunNotificationLedger(t.TempDir())
	t0 := time.Unix(5000, 0)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyFailed, "标题", "正文", t0); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile(t0, NewPublisher(nil)); err != nil {
		t.Fatal(err)
	}
	row := runRowOf(t, ledger, "run-1", runnotification.RunNotifyFailed)
	if row.Attempts != 0 || row.DeliveredAt != 0 {
		t.Fatalf("无启用渠道不应计失败: %+v", row)
	}
}

// TestRunLedgerWatermarkBackfill：水位制启动补发扫描——停机窗口内完结的 Run
// 补记、送达痕迹仍在的跳过、窗口外的跳过、首启无水位不回扫、崩溃陈旧水位
// 只靠痕迹去重（不无界轰炸）。
func TestRunLedgerWatermarkBackfill(t *testing.T) {
	dir := t.TempDir()
	ledger := NewRunNotificationLedger(dir)
	shutdown := time.Unix(6000, 0)
	if err := ledger.SetWatermark(shutdown); err != nil {
		t.Fatal(err)
	}
	now := shutdown.Add(2 * time.Hour)
	candidates := []RunBackfillCandidate{
		// 停机期间完结：应补记。
		{RunID: "run-during", TeamID: "t1", Kind: runnotification.RunNotifyCompleted,
			UpdatedAt: shutdown.Add(time.Hour), Title: "停机完结", Body: "b"},
		// 关停前后 5min 裕量内的：应补记。
		{RunID: "run-margin", TeamID: "t1", Kind: runnotification.RunNotifyFailed,
			UpdatedAt: shutdown.Add(-4 * time.Minute), Title: "裕量内", Body: "b"},
		// 窗口外（水位−5min 之前完结的历史 Run）：跳过。
		{RunID: "run-old", TeamID: "t1", Kind: runnotification.RunNotifyCancelled,
			UpdatedAt: shutdown.Add(-6 * time.Minute), Title: "窗口外", Body: "b"},
		// 非通知状态：跳过。
		{RunID: "run-active", TeamID: "t1", Kind: "",
			UpdatedAt: shutdown.Add(time.Hour), Title: "", Body: ""},
	}
	if recorded := ledger.Backfill(now, RunBackfillMargin, candidates); recorded != 2 {
		t.Fatalf("窗口内应补记 2 条，实际 %d", recorded)
	}
	if runRowOf(t, ledger, "run-during", runnotification.RunNotifyCompleted) == nil ||
		runRowOf(t, ledger, "run-margin", runnotification.RunNotifyFailed) == nil {
		t.Fatal("停机窗口内的通知应入账待发")
	}
	if runRowOf(t, ledger, "run-old", runnotification.RunNotifyCancelled) != nil {
		t.Fatal("窗口外的历史 Run 不应回扫")
	}
	// 送达痕迹仍在 → 跳过（崩溃陈旧水位的兜底：不重复轰炸）。把窗口内
	// 两条都置为已送达再扫：零补记、痕迹不被重记抹掉。
	ledger.mu.Lock()
	ledger.rows[runNotifyKey("run-during", runnotification.RunNotifyCompleted)].DeliveredAt = now.Unix()
	ledger.rows[runNotifyKey("run-margin", runnotification.RunNotifyFailed)].DeliveredAt = now.Unix()
	ledger.mu.Unlock()
	if recorded := ledger.Backfill(now, RunBackfillMargin, candidates); recorded != 0 {
		t.Fatalf("痕迹仍在的不应重记，实际 %d", recorded)
	}
	if row := runRowOf(t, ledger, "run-during", runnotification.RunNotifyCompleted); row == nil || row.DeliveredAt == 0 {
		t.Fatal("痕迹不应被重记抹掉")
	}
	// 首启无水位：不回扫（防历史 Run 无界轰炸）。
	fresh := NewRunNotificationLedger(t.TempDir())
	if recorded := fresh.Backfill(now, RunBackfillMargin, candidates); recorded != 0 {
		t.Fatalf("无水位不应回扫，实际 %d", recorded)
	}
}

// TestRunLedgerWorkerStopsCleanly：worker 启停同步收尾（照 outcomes 先例）。
func TestRunLedgerWorkerStopsCleanly(t *testing.T) {
	worker := NewRunNotificationLedger(t.TempDir()).StartWorker(time.Millisecond, nil)
	worker.Close()
	worker.Close() // 幂等
}

// TestRunLedgerWorkerWakesOnRecord：Record 即时唤醒 worker（首次尝试不必等
// 整周期）——fake 服务端在远大于 interval 的时限内收到请求即算通过。
func TestRunLedgerWorkerWakesOnRecord(t *testing.T) {
	var mu sync.Mutex
	seen := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeRunNotifySettings(t, dir, map[string]any{
		"enabled": true, "server": server.URL, "topic": "runs", "clickBase": "https://gw.example.com",
	})
	ledger := NewRunNotificationLedger(dir)
	// interval 取远大于测试时限：只有即时唤醒能在时限内送达。
	worker := ledger.StartWorker(time.Hour, NewPublisher(nil))
	defer worker.Close()
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyWaitingInput, "需要输入", "正文", time.Now()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := seen
		mu.Unlock()
		if count > 0 && ledger.Delivered("run-1", runnotification.RunNotifyWaitingInput) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	count := seen
	mu.Unlock()
	t.Fatalf("Record 应即时唤醒 worker（interval=1h 仍在 5s 内送达），请求数 %d", count)
}

// TestRunLedgerBodyCarriesTaskResults：完成通知的正文按行原样透传（前 3 个
// 任务结果的组装在 team.RunNotificationText，这里验证账本→载荷不丢正文）。
func TestRunLedgerBodyCarriesTaskResults(t *testing.T) {
	var mu sync.Mutex
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value map[string]any
		_ = json.NewDecoder(r.Body).Decode(&value)
		mu.Lock()
		body, _ = value["message"].(string)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeRunNotifySettings(t, dir, map[string]any{
		"enabled": true, "server": server.URL, "topic": "runs",
	})
	ledger := NewRunNotificationLedger(dir)
	long := strings.Repeat("结", 250)
	if err := ledger.Record("run-1", "team-1", runnotification.RunNotifyCompleted, "标题",
		"任务 2 个：完成 2\n- a：完成甲\n- b："+long, time.Unix(7000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile(time.Unix(7000, 0), NewPublisher(nil)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(body, "- a：完成甲") || !strings.Contains(body, long) {
		t.Fatalf("正文应原样透传（含结果摘要行）: %q", body)
	}
}
