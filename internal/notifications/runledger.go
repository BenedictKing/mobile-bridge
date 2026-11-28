package notifications

// runledger.go 是 Team Run 通知的记账与补发账本（编排计划 §12 阶段四工作项
// 3/5：完成/失败/取消/停止/waiting_input 四类通知 + stall 只通知不停止 §6.3，
// 带水位与送达痕迹的重启 reconciliation）。与 OutcomeLedger 并列而非复用：
// 后者的行结构硬编码 kind:"completion" 且键含 Python 时代的事件语义
// （outcomes.go outcomeKey），受 conformance goldens 压力，不适合混入 Run
// 生命周期词汇；本账本键=JSON["run",runId,kind]，行结构自带 attempts/
// nextAttempt（遗留 Python notification-delivery.json 的指数退避语义固化到
// 此，不依赖 worktree task-5572a3 存续）。
//
// 文件布局：{dataDir}/team-run-notifications.json，顶层是行键 map（照
// outcomes.go 先例）额外存 watermark（unix 秒，优雅关停时刻——启动补发扫描
// 的水位）。行与水位在同一次文件替换中发布。

import (
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// Run 通知类别（键的 kind 段；前四类是 Run 终态，waiting_input/stall 可随
// Run 生命周期反复出现）。
const (
	RunNotifyCompleted    = "completed"
	RunNotifyFailed       = "failed"
	RunNotifyCancelled    = "cancelled"
	RunNotifyStopped      = "stopped"
	RunNotifyWaitingInput = "waiting_input"
	RunNotifyStall        = "stall"
)

const (
	// runNotifyRetention 是送达痕迹与未决行的保留期（照 outcomeRetention
	// 先例 7 天）：痕迹过期即删（此后该 Run 的同类通知可再发）；未决行
	// 超期也删（事实已陈旧，不再无休止重试）。
	runNotifyRetention = 7 * 24 * time.Hour
	// runNotifyLimit 是行数上限（照 outcomeLimit 先例，按 at 最老裁剪）。
	runNotifyLimit = 2000
	// RunBackfillMargin 是启动补发扫描的水位裕量：只考虑
	// UpdatedAt≥watermark−margin 的 Run（覆盖停机期间完结的 Run 与关停
	// 瞬间在途的落账抖动）。
	RunBackfillMargin = 5 * time.Minute
	// runNotifyStallFloor 是 stall 类通知的重试间隔下限（§6.3 判定线本身
	// 是 20 分钟：比这更密的重发只会轰炸）。
	runNotifyStallFloor = 20 * time.Minute
)

// runNotifyRecurring 报告该类别是否随 Run 生命周期反复出现：waiting_input
// （一次 Run 可能多次停靠）与 stall（每段停滞各一次）送达后可重臂；终态
// 四类一经送达永久去重。
func runNotifyRecurring(kind string) bool {
	return kind == RunNotifyWaitingInput || kind == RunNotifyStall
}

// runNotificationRow 是一条 Run 通知的账本行。DeliveredAt>0 表示已送达
// （痕迹，去重用）；否则是待发行：NextAttempt≤now 即到期可试，Attempts
// 记失败次数并驱动指数退避。
type runNotificationRow struct {
	RunID       string
	TeamID      string
	Kind        string
	Title       string
	Body        string
	At          int64
	Attempts    int
	NextAttempt int64
	DeliveredAt int64
}

// 同键待发刷新沿用原行，稍后写入时仍可取得期间产生的回执或退避。
// 新事实与已送达后的重臂各自持有新行，入账前不在可投递的 rows 中。
type runNotificationWrite struct {
	target   *runNotificationRow
	title    string
	body     string
	at       int64
	sourceAt time.Time // 关停补记按 Run 事实时间过滤，历史补记的入账时刻可能更晚。
}

// RunNotificationLedger 是 Run 通知账本。Record 幂等（同键待发不重置退避；
// 终态类已送达不再发、反复类已送达按新事件重臂）；Reconcile 按 channel
// 重试直至送达。
type RunNotificationLedger struct {
	DataDir string

	reconcileMu   sync.Mutex // 同一轮投递跨越解锁区间，同一账本串行对账。
	mu            sync.Mutex
	rows          map[string]*runNotificationRow
	unwritten     map[string]runNotificationWrite // 生产入口负责重试的事实，按 run+kind 合并。
	backfillFrom  time.Time                       // 超出内存上限的最早事实，留在重启扫描窗口内。
	watermark     int64
	receiptsDirty bool // 已执行投递产生的回执或退避，等待下次成功写盘。
	wake          chan struct{}
}

// NewRunNotificationLedger 加载（或初始化）Run 通知账本。文件缺失按空账本
// 启动；解析失败（非原子写遗留的半文件等）按空账本启动并留痕——丢痕迹的
// 代价是同类通知可能重发一次，远好于拒绝启动。
func NewRunNotificationLedger(dataDir string) *RunNotificationLedger {
	ledger := &RunNotificationLedger{
		DataDir:   dataDir,
		rows:      map[string]*runNotificationRow{},
		unwritten: map[string]runNotificationWrite{},
	}
	ledger.load()
	return ledger
}

func (l *RunNotificationLedger) path() string {
	return filepath.Join(l.DataDir, "team-run-notifications.json")
}

// Record 同步写入已发生的 Run 通知事实。首次写失败返回该错误，并保留
// 事实供 worker 的下次对账补写。只有已入账行可投递。键=JSON["run",runId,kind]。
//   - 无行：新建待发行（立即到期）；
//   - 待发中：刷新标题/正文但不重置退避（幂等重记，事件落账点可能重复回调）；
//   - 已送达：终态四类 no-op（重启补发扫描的去重依据）；waiting_input/stall
//     视为新一段事实重臂（一次 Run 可多次停靠/多段停滞）。
func (l *RunNotificationLedger) Record(runID, teamID, kind, title, body string, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recordLocked(RunBackfillCandidate{
		RunID: runID, TeamID: teamID, Kind: kind, Title: title, Body: body, UpdatedAt: at,
	}, at)
}

func (l *RunNotificationLedger) recordLocked(fact RunBackfillCandidate, at time.Time) error {
	if fact.RunID == "" || fact.Kind == "" {
		return errors.New("Run 通知标识无效")
	}
	key := runNotifyKey(fact.RunID, fact.Kind)
	row := l.rows[key]
	if row != nil && row.DeliveredAt > 0 && !runNotifyRecurring(fact.Kind) {
		return nil
	}
	if row == nil || row.DeliveredAt > 0 {
		row = &runNotificationRow{RunID: fact.RunID, TeamID: fact.TeamID, Kind: fact.Kind}
	}
	write := runNotificationWrite{target: row, title: fact.Title, body: fact.Body, at: at.Unix(), sourceAt: fact.UpdatedAt}
	if err := l.writeRecordsLocked(map[string]runNotificationWrite{key: write}, l.watermark); err != nil {
		if prev, ok := l.unwritten[key]; ok && prev.sourceAt.Before(write.sourceAt) {
			write.sourceAt = prev.sourceAt
		}
		l.unwritten[key] = write
		l.limitUnwrittenLocked()
		return err
	}
	delete(l.unwritten, key)
	poke(l.wake)
	return nil
}

// 采用账本相同的按时间裁剪规则；即使故障持续，水位也不能越过溢出的事实。
func (l *RunNotificationLedger) limitUnwrittenLocked() {
	if len(l.unwritten) <= runNotifyLimit {
		return
	}
	var oldest string
	for key, write := range l.unwritten {
		if oldest == "" || write.at < l.unwritten[oldest].at || (write.at == l.unwritten[oldest].at && key < oldest) {
			oldest = key
		}
	}
	at := l.unwritten[oldest].sourceAt
	if l.backfillFrom.IsZero() {
		log.Printf("team run 通知待写达到 %d 个键，较早事实留在重启补记窗口", runNotifyLimit)
	}
	if l.backfillFrom.IsZero() || at.Before(l.backfillFrom) {
		l.backfillFrom = at
	}
	delete(l.unwritten, oldest)
}

// 在一次原子替换中提交整批本地写入。收到成功后才替换行内容，保持在途
// Publish 所持的事实指针有效；失败时旧行、回执和待写集合均不变。
func (l *RunNotificationLedger) writeRecordsLocked(writes map[string]runNotificationWrite, watermark int64) error {
	if len(writes) == 0 {
		return l.commitLocked(l.rows, watermark)
	}
	rows := maps.Clone(l.rows)
	for key, write := range writes {
		row := *write.target
		row.Title, row.Body, row.At = write.title, write.body, write.at
		rows[key] = &row
	}
	trimRunRows(rows, writes)
	if err := l.commitLocked(rows, watermark); err != nil {
		return err
	}
	for key, write := range writes {
		*write.target = *rows[key]
		rows[key] = write.target
	}
	return nil
}

func (l *RunNotificationLedger) flushUnwrittenLocked(watermark int64) error {
	if err := l.writeRecordsLocked(l.unwritten, watermark); err != nil {
		return err
	}
	clear(l.unwritten)
	return nil
}

// Delivered 报告该 Run 该类别的送达痕迹是否仍在（7 天内）——启动补发扫描
// 的跳过依据（崩溃无优雅关停、水位陈旧时的第二道防线）。
func (l *RunNotificationLedger) Delivered(runID, kind string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.rows[runNotifyKey(runID, kind)]
	return row != nil && row.DeliveredAt > 0
}

// SetWatermark 将剩余待写事实与关停水位一同保存。发生过容量裁剪时，
// 水位最多推进到最早溢出事实，重启扫描仍覆盖其 UpdatedAt。
func (l *RunNotificationLedger) SetWatermark(at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.backfillFrom.IsZero() && l.backfillFrom.Before(at) {
		at = l.backfillFrom
	}
	return l.flushUnwrittenLocked(at.Unix())
}

// Watermark 返回当前水位（从未优雅关停过为零值时间——注意 time.Unix(0,0)
// 不是零值时间，首启判定靠 IsZero）。
func (l *RunNotificationLedger) Watermark() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.watermark == 0 {
		return time.Time{}
	}
	return time.Unix(l.watermark, 0)
}

// RunBackfillCandidate 是补发扫描的输入项（装配方从 Run 快照投影：kind 由
// team.RunNotificationKindOfStatus 判定、title/body 由
// team.RunNotificationText 组装；kind 为空表示该状态不通知）。
type RunBackfillCandidate struct {
	RunID     string
	TeamID    string
	Kind      string
	UpdatedAt time.Time
	Title     string
	Body      string
}

// Backfill 是水位制启动补发扫描（评审缺失项④定案）：只考虑
// UpdatedAt≥watermark−margin 的候选（停机期间完结的 Run 覆盖在内），
// 送达痕迹仍在的跳过，命中的 Record 交给 worker 补发。水位为零（账本首启，
// 从未优雅关停）时不回扫——历史 Run 无水位约束会无界轰炸（评审问题⑤），
// 升级首启宁可不补发。返回补记条数（记日志用，含已待发的幂等重记）。
func (l *RunNotificationLedger) Backfill(now time.Time, margin time.Duration, candidates []RunBackfillCandidate) int {
	watermark := l.Watermark()
	if watermark.IsZero() {
		return 0
	}
	if margin <= 0 {
		margin = RunBackfillMargin
	}
	threshold := watermark.Add(-margin)
	recorded := 0
	for _, candidate := range candidates {
		if candidate.RunID == "" || candidate.Kind == "" {
			continue
		}
		if candidate.UpdatedAt.Before(threshold) {
			continue
		}
		l.mu.Lock()
		key := runNotifyKey(candidate.RunID, candidate.Kind)
		_, live := l.unwritten[key]
		if row := l.rows[key]; live || (row != nil && row.DeliveredAt > 0) {
			l.mu.Unlock()
			continue
		}
		err := l.recordLocked(candidate, now)
		l.mu.Unlock()
		if err != nil {
			log.Printf("team run %s 通知补记失败（%s）: %v", candidate.RunID, candidate.Kind, err)
			continue
		}
		recorded++
	}
	return recorded
}

// Reconcile 是一次补发尝试（worker 每 tick 调用；测试直接驱动）：读取当前
// 通知设置，对到期的待发行逐渠道 Publish（任一渠道成功即送达，行转痕迹，
// 保留 runNotifyRetention）；全部失败按指数退避顺延
// next=now+min(300,5*2^attempts) 秒，stall 类下限 20 分钟。无启用渠道时不
// 尝试也不计失败（用户关闭通知期间保持待发，开启后随下轮发出）。痕迹与
// 超期未决行按保留期清理。
func (l *RunNotificationLedger) Reconcile(now time.Time, publisher *Publisher) error {
	l.reconcileMu.Lock()
	defer l.reconcileMu.Unlock()
	config := ReadSettings(l.DataDir)
	channels := Channels(config)
	clickBase, _ := config.MustGet("clickBase").(string)
	nowUnix := now.Unix()
	l.mu.Lock()
	var writeErr error
	if len(l.unwritten) > 0 {
		writeErr = l.flushUnwrittenLocked(l.watermark)
	}
	var due, expired []string
	for key, row := range l.rows {
		if row.expired(now) {
			expired = append(expired, key)
		} else if _, waiting := l.unwritten[key]; !waiting && row.DeliveredAt == 0 && row.NextAttempt <= nowUnix {
			due = append(due, key)
		}
	}
	l.mu.Unlock()
	sort.Strings(due)
	if publisher != nil && channels.Len() > 0 {
		for _, key := range due {
			l.mu.Lock()
			row := l.rows[key]
			_, waiting := l.unwritten[key]
			if waiting || row == nil || row.DeliveredAt != 0 || row.NextAttempt > nowUnix || row.expired(now) {
				l.mu.Unlock()
				continue
			}
			payload := *row
			l.mu.Unlock()
			click := RunClickURL(clickBase, payload.TeamID, payload.RunID)
			delivered := false
			for _, channel := range channels.Keys() {
				if err := publisher.Publish(config, channel, payload.Title, payload.Body, click); err == nil {
					delivered = true
				}
			}
			l.mu.Lock()
			// 只确认原来那次事实；即使旧行在途被裁剪，待写刷新仍可持有它。
			if l.rows[key] == row || l.unwritten[key].target == row {
				if delivered {
					row.DeliveredAt = nowUnix
					row.Attempts = 0
					row.NextAttempt = 0
				} else {
					row.Attempts++
					row.NextAttempt = nowUnix + int64(runNotifyBackoff(row.Kind, row.Attempts)/time.Second)
				}
				l.receiptsDirty = true
			}
			l.mu.Unlock()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rows := l.rows
	if len(expired) > 0 {
		rows = maps.Clone(rows)
		for _, key := range expired {
			if row := rows[key]; row != nil && row.expired(now) {
				delete(rows, key)
			}
		}
	}
	if !l.receiptsDirty && len(rows) == len(l.rows) {
		return writeErr
	}
	return errors.Join(writeErr, l.commitLocked(rows, l.watermark))
}

func (row *runNotificationRow) expired(now time.Time) bool {
	at := row.At
	if row.DeliveredAt > 0 {
		at = row.DeliveredAt
	}
	return at > 0 && now.Sub(time.Unix(at, 0)) > runNotifyRetention
}

// RunClickURL 组装 Run 通知的 deep link（clickBase+'/#run='+teamId+'/'+runId）。
// clickBase 是通知设置里的跳转基址（notifications.json，此前只有遗留 Python
// 端消费、Go 端首读）；为空返回空串表示不带跳转（ntfy click/Bark url 字段
// 由 Publisher 空串时省略）。
func RunClickURL(clickBase, teamID, runID string) string {
	if clickBase == "" {
		return ""
	}
	return strings.TrimRight(clickBase, "/") + "/#run=" + teamID + "/" + runID
}

// runNotifyBackoff 固化遗留 Python delivery 的指数退避公式：
// next=now+min(300,5*2^attempts) 秒（attempts 为本轮失败后的累计失败次数，
// 首次失败 attempts=1 → 10s）；stall 类下限 20 分钟（§6.3 判定线同宽——
// 更密的重发只会轰炸）。
func runNotifyBackoff(kind string, attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := 5 * time.Second
	for i := 0; i < attempts; i++ {
		delay *= 2
		if delay >= 5*time.Minute {
			delay = 5 * time.Minute
			break
		}
	}
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	if kind == RunNotifyStall && delay < runNotifyStallFloor {
		delay = runNotifyStallFloor
	}
	return delay
}

// ---- worker（仿 OutcomeLedger.StartPublisher 的形态，补每键退避与即时唤醒）----

// RunNotificationWorker 周期执行 Reconcile；Record 通过 wake 通道即时唤醒
// （首次尝试不必等整周期）。Stop/Done 语义照 outcomes.Worker。
type RunNotificationWorker struct {
	ledger    *RunNotificationLedger
	publisher *Publisher
	interval  time.Duration
	stop      chan struct{}
	done      chan struct{}
	poke      chan struct{}
}

// StartWorker 启动补发 worker（interval≤0 按 1 分钟）。启动即 reconcile 一次
// （照 StartPublisher 先例：装配侧先 Backfill 再 StartWorker，补记的行随首
// 轮立即发出）。同一账本只应启动一个 worker（后启动者接管 wake）。
func (l *RunNotificationLedger) StartWorker(interval time.Duration, publisher *Publisher) *RunNotificationWorker {
	if interval <= 0 {
		interval = time.Minute
	}
	worker := &RunNotificationWorker{
		ledger:    l,
		publisher: publisher,
		interval:  interval,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		poke:      make(chan struct{}, 1),
	}
	l.mu.Lock()
	l.wake = worker.poke
	l.mu.Unlock()
	go worker.run()
	return worker
}

func (w *RunNotificationWorker) run() {
	defer close(w.done)
	w.reconcileOnce()
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-w.poke:
		case <-w.stop:
			return
		}
		w.reconcileOnce()
	}
}

func (w *RunNotificationWorker) reconcileOnce() {
	if err := w.ledger.Reconcile(time.Now(), w.publisher); err != nil {
		log.Printf("team run 通知补发失败（下轮重试）: %v", err)
	}
}

// Close 停止 worker 并等待在途 Reconcile 收尾（幂等）。
func (w *RunNotificationWorker) Close() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.done
}

// ---- 持久化 ----

func runNotifyKey(runID, kind string) string {
	return string(jsoncompat.EncodePythonDefault(&jsoncompat.Array{Items: []any{"run", runID, kind}}))
}

// poke 非阻塞唤醒 worker（nil 通道安全跳过）。
func poke(wake chan struct{}) {
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (row *runNotificationRow) toObject() *jsoncompat.Object {
	object := jsoncompat.NewObject()
	object.Set("runId", row.RunID)
	object.Set("teamId", row.TeamID)
	object.Set("kind", row.Kind)
	object.Set("title", row.Title)
	object.Set("body", row.Body)
	object.Set("at", row.At)
	object.Set("attempts", row.Attempts)
	object.Set("nextAttempt", row.NextAttempt)
	if row.DeliveredAt > 0 {
		object.Set("deliveredAt", row.DeliveredAt)
	}
	return object
}

func runRowFromObject(value any) *runNotificationRow {
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		return nil
	}
	row := &runNotificationRow{}
	row.RunID, _ = object.MustGet("runId").(string)
	row.TeamID, _ = object.MustGet("teamId").(string)
	row.Kind, _ = object.MustGet("kind").(string)
	row.Title, _ = object.MustGet("title").(string)
	row.Body, _ = object.MustGet("body").(string)
	row.At = numberValue(object.MustGet("at"))
	row.Attempts = int(numberValue(object.MustGet("attempts")))
	row.NextAttempt = numberValue(object.MustGet("nextAttempt"))
	row.DeliveredAt = numberValue(object.MustGet("deliveredAt"))
	if row.RunID == "" || row.Kind == "" {
		return nil
	}
	return row
}

func (l *RunNotificationLedger) load() {
	raw, err := os.ReadFile(l.path())
	if err != nil {
		return
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		log.Printf("team run 通知账本读取失败，按空账本启动（半文件/损坏，原子写后不应出现）: %v", err)
		return
	}
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		return
	}
	for _, key := range object.Keys() {
		if key == "watermark" {
			l.watermark = numberValue(object.MustGet(key))
			continue
		}
		if row := runRowFromObject(object.MustGet(key)); row != nil {
			l.rows[key] = row
		}
	}
}

func (l *RunNotificationLedger) commitLocked(rows map[string]*runNotificationRow, watermark int64) error {
	if err := os.MkdirAll(l.DataDir, 0o700); err != nil {
		return err
	}
	result := jsoncompat.NewObject()
	result.Set("watermark", watermark)
	keys := make([]string, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		result.Set(key, rows[key].toObject())
	}
	if err := atomicfile.WriteWithParents(l.path(), append(jsoncompat.EncodePythonIndent2(result), '\n')); err != nil {
		return err
	}
	l.rows, l.watermark = rows, watermark
	l.receiptsDirty = false
	return nil
}

// 本次要入账的行必须出现在文件里；满额时从其他行中按时间裁剪。
func trimRunRows(rows map[string]*runNotificationRow, writes map[string]runNotificationWrite) {
	if len(rows) <= runNotifyLimit {
		return
	}
	keys := make([]string, 0, len(rows))
	for key := range rows {
		if _, writing := writes[key]; !writing {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if rows[keys[i]].At == rows[keys[j]].At {
			return keys[i] < keys[j]
		}
		return rows[keys[i]].At < rows[keys[j]].At
	})
	for _, key := range keys[:len(rows)-runNotifyLimit] {
		delete(rows, key)
	}
}
