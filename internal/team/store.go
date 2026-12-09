package team

// Store 是 teams.json / team-runs.json 的持久化账本（§8.1、§8.4）：内存
// map + 插入序（仿 internal/httpd/queue.go 的 submissions ledger），写入走
// 原子替换——唯一临时文件名（pid+纳秒，防两进程共享 dataDir 互踩）+ rename，
// 落盘成功后才翻内存值（internal/conventions 的顺序）。Save/Delete 携带
// 期望版本，不匹配返回 ErrVersionConflict，HTTP 侧映射 409。

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/atomicfile"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// ErrVersionConflict 表示乐观版本检查失败：账本已被其他写入更新（或已删除），
// 调用方应重新加载后重算（§8.4）。HTTP 层映射为 409。
var ErrVersionConflict = errors.New("版本冲突：账本已被其他写入更新，请重新加载后再试")

// ErrNotFound 表示账本中不存在该条目。
var ErrNotFound = errors.New("账本条目不存在")

// ErrActiveRuns 表示 Team 仍有非终态 Run（created/dispatching/collecting/
// reducing/waiting_input/paused），不得删除（§10.1：用户必须先取消或等待
// 结束）。该校验在账本层与版本检查同一临界区执行——HTTP 层的预检与之存在
// TOCTOU 窗口（检查后、删除前并发新建的 Run 会被静默连删），账本层是原子
// 兜底。
var ErrActiveRuns = errors.New("团队仍有未结束的 Run，请先取消或等待结束")

// TeamStore 是 Team/Run 账本的共用契约（§12 工作项 8）：JSON 账本与纯内存
// 实现跑同一张 contract 测试；后续的调度器与 HTTP 层都只依赖此接口。
// 所有方法并发安全；读取返回深拷贝，写入同样克隆入库，调用方持有的对象
// 与账本状态互不影响。
type TeamStore interface {
	Team(id string) *Team
	Teams() []*Team
	SaveTeam(team *Team) error
	DeleteTeam(id string, version uint64) error

	Run(id string) *Run
	Runs() []*Run
	RunsWithPendingRequests() []*Run
	RunsByTeam(teamID string) []*Run
	LiveTaskCount() int
	SaveRun(run *Run) error
	DeleteRun(id string, version uint64) error
}

// Store 是 TeamStore 的 JSON 文件实现。
type Store struct {
	mu         sync.Mutex
	teamsPath  string
	runsPath   string
	teamsOrder []string
	teams      map[string]*Team
	runsOrder  []string
	runs       map[string]*Run
	// runsCorrupt 标记 team-runs.json 需要从 journal 重建（整文件损坏/非对象，
	// 或单个条目无法读取——该 Run 只能靠 journal 补回）。整文件损坏时 loadRuns
	// 已把原文件改名留存；条目级损坏保留原文、写盘时原样写回，重建以已有条目
	// 为锚跳过（§8.1）。
	runsCorrupt bool
	// teamsQuarantined 表示 teams.json 整文件损坏、已改名留存（启动后不变）。
	teamsQuarantined bool
	// unreadableTeams 保留 teams.json 中解析失败的条目原文（键 → 原始值，按序）：
	// 每次写 teams.json 原样写回，绝不因单个条目损坏让团队在下次保存时永久消失。
	unreadableTeams      map[string]any
	unreadableTeamsOrder []string
	// unreadableRuns 保留 team-runs.json 中无法读取的条目原文（键 → 原始值，
	// 按序）：该 Run 不进内存，但原文随每次写盘原样写回；journal 里已没有它的
	// 事实时至少数据还在，不会被下一次 SaveRun 的全量重写永久覆盖。
	unreadableRuns      map[string]any
	unreadableRunsOrder []string
	// runsBackedUp 表示启动时已为无法读取的 Run 条目留好完整副本（副本已存在
	// 或本次复制成功）：原文另有留存，重建才可以停止写回无法补回的条目。
	runsBackedUp bool
	// unreadableRunsDropped 是本次启动中重建确认无法补回、已停止写回账本的
	// 条目数，只用于账本提示。
	unreadableRunsDropped int
}

var _ TeamStore = (*Store)(nil)

// LoadStore 读取 teams.json 与 team-runs.json；文件不存在按空账本启动，
// 整文件损坏打警告后按空账本启动并改名留存。单个条目损坏不丢数据：原文隔离
// 保留、每次写盘原样写回，teams 条目只跳过加载，runs 条目另外置
// RunsLedgerCorrupt——该 Run 的运行事实只能按 journal 重建。
func LoadStore(teamsPath, runsPath string) *Store {
	store := &Store{
		teamsPath: teamsPath,
		runsPath:  runsPath,
		teams:     map[string]*Team{},
		runs:      map[string]*Run{},
	}
	store.loadTeams()
	store.loadRuns()
	return store
}

// RunsLedgerCorrupt 报告 team-runs.json 是否需要按 journal 重建（整文件损坏
// 或有条目无法读取）。
func (s *Store) RunsLedgerCorrupt() bool {
	return s.runsCorrupt
}

func (s *Store) loadTeams() {
	object, ok := readLedgerObject(s.teamsPath, "teams.json")
	if !ok {
		// 整文件损坏（区别于文件缺失）：原始字节改名留存，不被下一次 SaveTeam 的
		// 全量重写覆盖，人工恢复仍有可能。
		s.teamsQuarantined = quarantineCorruptFile(s.teamsPath, "teams.json")
		return
	}
	for _, key := range object.Keys() {
		raw, _ := object.Get(key)
		var team Team
		if err := json.Unmarshal(jsoncompat.EncodeCompact(raw), &team); err != nil {
			s.keepUnreadableTeam(key, raw, fmt.Sprintf("解析失败：%v", err))
			continue
		}
		if team.ID == "" || team.ID != key {
			s.keepUnreadableTeam(key, raw, fmt.Sprintf("缺少 id 或与键不一致：id=%s", team.ID))
			continue
		}
		s.teams[key] = &team
		s.teamsOrder = append(s.teamsOrder, key)
	}
	if len(s.unreadableTeamsOrder) > 0 {
		// 留一份损坏时的完整副本（复制，原文件保持原位继续使用）。
		backupUnreadableEntries(s.teamsPath, "teams.json", s.unreadableTeamsOrder, s.unreadableTeams)
	}
}

// keepUnreadableTeam 记录无法读取的 teams.json 条目原文，供写盘时原样写回。
func (s *Store) keepUnreadableTeam(key string, raw any, reason string) {
	log.Printf("teams.json 条目无法读取，已跳过加载并隔离保留原文（写盘时原样写回）: key=%s %s", key, reason)
	if s.unreadableTeams == nil {
		s.unreadableTeams = map[string]any{}
	}
	if _, exists := s.unreadableTeams[key]; !exists {
		s.unreadableTeamsOrder = append(s.unreadableTeamsOrder, key)
	}
	s.unreadableTeams[key] = raw
}

// UnreadableTeamIDs 返回 teams.json 中无法读取、被隔离保留的条目键。
func (s *Store) UnreadableTeamIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.unreadableTeamsOrder...)
}

// TeamsLedgerWarning 返回团队账本读取异常的用户提示（teams.json 与
// team-runs.json，无异常返回空串）：只写日志的话用户只会看到团队或执行记录
// 「不见了」，不知道原文仍然留着。
func (s *Store) TeamsLedgerWarning() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.teamsQuarantined {
		return "团队配置文件 teams.json 已损坏，原文件已改名留存（teams.json.corrupt-*），当前团队列表从空开始；需要恢复请查看网关日志"
	}
	if count := len(s.unreadableTeamsOrder); count > 0 {
		return fmt.Sprintf("有 %d 个团队配置无法读取，未显示在列表中；原文已隔离保留并留有备份（teams.json.corrupt-*），请查看网关日志", count)
	}
	if count := len(s.unreadableRunsOrder) + s.unreadableRunsDropped; count > 0 {
		recovered := 0
		for _, key := range s.unreadableRunsOrder {
			if s.runs[key] != nil {
				recovered++
			}
		}
		missing := count - recovered - s.unreadableRunsDropped
		if missing+s.unreadableRunsDropped == 0 {
			return fmt.Sprintf("有 %d 个执行记录无法读取，已按运行日志（journal）补回；原文已隔离保留并留有备份（team-runs.json.corrupt-*），请查看网关日志", count)
		}
		// 不是每条都能补回：运行日志里没有它的记录，或所属团队已不存在。
		// 提示按真实结果区分，不笼统写「已补回」。
		reasons := []string{}
		if missing > 0 {
			reasons = append(reasons, "运行日志里没有可补回的记录")
		}
		if s.unreadableRunsDropped > 0 {
			reasons = append(reasons, "所属团队已不存在")
		}
		detail := fmt.Sprintf("%d 条未能补回（%s）", missing+s.unreadableRunsDropped, strings.Join(reasons, "、"))
		if recovered > 0 {
			detail = fmt.Sprintf("已按运行日志（journal）补回 %d 条，%s", recovered, detail)
		}
		return fmt.Sprintf("有 %d 个执行记录无法读取：%s，未显示在列表中；原文已隔离留存并留有备份（team-runs.json.corrupt-*），请查看网关日志", count, detail)
	}
	return ""
}

// appendUnreadableTeamsLocked 把隔离保留的条目原样写回 dump（同键已被正常条目占用时跳过）。
func (s *Store) appendUnreadableTeamsLocked(dump *jsoncompat.Object) {
	for _, key := range s.unreadableTeamsOrder {
		if _, taken := dump.Get(key); taken {
			continue
		}
		dump.Set(key, s.unreadableTeams[key])
	}
}

// appendUnreadableRunsLocked 把隔离保留的 Run 条目原样写回 dump（同键已被正常
// 条目占用时跳过）。健康账本若被（绕过 LoadStore 的调用方）强制重放 journal，
// 重建出的 Run 会替换这些原文——重建入口仅以已有条目为锚，不会走到这里。
func (s *Store) appendUnreadableRunsLocked(dump *jsoncompat.Object) {
	for _, key := range s.unreadableRunsOrder {
		if _, taken := dump.Get(key); taken {
			continue
		}
		dump.Set(key, s.unreadableRuns[key])
	}
}

// backupUnreadableEntries 为无法读取的条目留一份账本的完整副本（复制，原文件
// 保持原位继续使用），返回副本是否可用。隔离的原文随每次写盘写回，条目级损坏
// 在每次启动都会重新判定：副本按损坏条目（键与原文）的指纹命名，同一组损坏
// 条目只留一份，不随重启累积。
func backupUnreadableEntries(path, name string, keys []string, raws map[string]any) bool {
	backup, created, err := backupLedgerFile(path, keys, raws)
	if err != nil {
		log.Printf("%s 有 %d 个条目无法读取，备份失败: %v", name, len(keys), err)
		return false
	}
	kind := "已有备份"
	if created {
		kind = "完整备份"
	}
	log.Printf("%s 有 %d 个条目无法读取（已保留原文，写盘时原样写回）；%s: %s", name, len(keys), kind, backup)
	return true
}

// backupLedgerFile 把账本文件复制为 <path>.corrupt-<指纹>。指纹取自无法读取
// 的条目（键与原文）：同一组损坏条目已有副本时不再复制，created 为 false。
// 副本经临时文件改名落盘：同名文件只在完整写入后出现，写入中途崩溃留下的
// 半截副本不会被下次启动当成「已有备份」而丢掉原文。
func backupLedgerFile(path string, keys []string, raws map[string]any) (backup string, created bool, err error) {
	sum := sha256.New()
	for _, key := range keys {
		sum.Write([]byte(key))
		sum.Write([]byte{0})
		sum.Write(jsoncompat.EncodeCompact(raws[key]))
		sum.Write([]byte{0})
	}
	backup = fmt.Sprintf("%s.corrupt-%x", path, sum.Sum(nil)[:8])
	if _, err := os.Stat(backup); err == nil {
		return backup, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	if err := atomicfile.Write(backup, raw); err != nil {
		return "", false, err
	}
	return backup, true, nil
}

func (s *Store) loadRuns() {
	object, ok := readLedgerObject(s.runsPath, "team-runs.json")
	if !ok {
		// 整文件损坏（区别于文件缺失）：原始字节改名留存，不被后续
		// SaveRun 的全量重写覆盖——人工恢复与审计仍有可能；重建走 journal。
		s.runsCorrupt = quarantineCorruptFile(s.runsPath, "team-runs.json")
		return
	}
	for _, key := range object.Keys() {
		raw, _ := object.Get(key)
		var run Run
		if err := json.Unmarshal(jsoncompat.EncodeCompact(raw), &run); err != nil {
			s.keepUnreadableRun(key, raw, fmt.Sprintf("解析失败：%v", err))
			continue
		}
		if run.ID == "" || run.ID != key {
			s.keepUnreadableRun(key, raw, fmt.Sprintf("缺少 id 或与键不一致：id=%s", run.ID))
			continue
		}
		s.runs[key] = &run
		s.runsOrder = append(s.runsOrder, key)
	}
	if len(s.unreadableRunsOrder) > 0 {
		// 留一份损坏时的完整副本；该 Run 的运行事实随后按 journal 补回。
		s.runsCorrupt = true
		s.runsBackedUp = backupUnreadableEntries(s.runsPath, "team-runs.json", s.unreadableRunsOrder, s.unreadableRuns)
	}
}

// keepUnreadableRun 记录无法读取的 team-runs.json 条目原文，供写盘时原样写回。
func (s *Store) keepUnreadableRun(key string, raw any, reason string) {
	log.Printf("team-runs.json 条目无法读取，已跳过加载并隔离保留原文（写盘时原样写回）: key=%s %s", key, reason)
	if s.unreadableRuns == nil {
		s.unreadableRuns = map[string]any{}
	}
	if _, exists := s.unreadableRuns[key]; !exists {
		s.unreadableRunsOrder = append(s.unreadableRunsOrder, key)
	}
	s.unreadableRuns[key] = raw
}

// readLedgerObject 读取并解析账本文件为有序对象；文件缺失返回空、
// 损坏打警告后返回空。
func readLedgerObject(path, name string) (*jsoncompat.Object, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("%s 读取失败，按空账本启动: path=%s err=%v", name, path, err)
		}
		return nil, false
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		log.Printf("%s 解析失败，按空账本启动: path=%s err=%v", name, path, err)
		return nil, false
	}
	object, ok := value.(*jsoncompat.Object)
	if !ok {
		log.Printf("%s 不是 JSON 对象，按空账本启动: path=%s", name, path)
		return nil, false
	}
	return object, true
}

// quarantineCorruptFile 把损坏的账本文件改名为 <path>.corrupt-<pid>-<nanos>
// 留存（使用独立的损坏文件名）。文件不存在返回
// false；改名失败（权限等）返回 true 并留痕——调用方按「账本损坏但无法
// 留存」处理，后续写盘会覆盖原文件（与既有行为一致，但显式留痕）。
func quarantineCorruptFile(path, name string) bool {
	if _, err := os.Stat(path); err != nil {
		return false
	}
	quarantined := fmt.Sprintf("%s.corrupt-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.Rename(path, quarantined); err != nil {
		log.Printf("%s 损坏且无法改名留存（后续写盘将覆盖原始字节）: path=%s err=%v", name, path, err)
		return true
	}
	log.Printf("%s 损坏，原文件已留存: %s", name, quarantined)
	return true
}

// Team 返回 id 对应 Team 的深拷贝；不存在返回 nil。
func (s *Store) Team(id string) *Team {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.teams[id].Clone()
}

// Teams 按插入序返回全部 Team 副本。
func (s *Store) Teams() []*Team {
	s.mu.Lock()
	defer s.mu.Unlock()
	teams := make([]*Team, 0, len(s.teamsOrder))
	for _, id := range s.teamsOrder {
		if team := s.teams[id]; team != nil {
			teams = append(teams, team.Clone())
		}
	}
	return teams
}

// SaveTeam 以乐观版本写入 Team：新条目期望 Version==0（入库后为 1），
// 已有条目期望 Version 与账本一致（入库后 +1）；成功后 team.Version 更新
// 为新版本。写盘成功前内存不变，写盘失败账本与内存都保持原状。
func (s *Store) SaveTeam(team *Team) error {
	if team == nil {
		return errors.New("team 不能为 nil")
	}
	if team.ID == "" {
		return errors.New("team 缺少 id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.teams[team.ID]
	var storedVersion uint64
	if exists {
		storedVersion = existing.Version
	}
	next, err := checkVersion(exists, storedVersion, team.Version, "team="+team.ID)
	if err != nil {
		return err
	}
	stored := team.Clone()
	stored.Version = next
	if err := s.writeFileLocked(s.teamsPath, s.teamsDumpWithLocked(team.ID, stored)); err != nil {
		return fmt.Errorf("teams.json 写入失败: %w", err)
	}
	if !exists {
		s.teamsOrder = append(s.teamsOrder, team.ID)
	}
	s.teams[team.ID] = stored
	team.Version = next
	return nil
}

// DeleteTeam 删除 Team 及其全部 Run（§10.1：Team 没有了，Run 历史也不应
// 成为永远不可达的孤儿）。仍有非终态 Run 时拒绝（ErrActiveRuns）——该校验
// 与版本检查、文件写入同临界区，消除 HTTP 层预检与删除之间的 TOCTOU 窗口。
//
// 两段写的顺序以 teams.json 为唯一提交点：先写剔除该 team 的 teams.json
// （此步失败时 runs 账本完全未动，磁盘/内存/用户认知三方一致——删除失败
// 即什么都没发生，绝不出现「报错的操作却已删掉 Run 历史」）；提交后再写
// 剔除其 Run 的 team-runs.json。孤儿清理失败只留痕不报错：team 已删是既成
// 事实，报错会让用户误以为删除失败；内存按提交结果同步删除（下一次任何
// Run 写盘的全量重写会自然带走磁盘清理）。
func (s *Store) DeleteTeam(id string, version uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.teams[id]
	if !exists {
		return fmt.Errorf("%w: team=%s", ErrNotFound, id)
	}
	if version != existing.Version {
		return fmt.Errorf("%w: team=%s 期望 version=%d 实际=%d", ErrVersionConflict, id, version, existing.Version)
	}
	for _, runID := range s.runsOrder {
		if run := s.runs[runID]; run != nil && run.TeamID == id && !terminalRun(run.Status) {
			return fmt.Errorf("%w: team=%s run=%s status=%s", ErrActiveRuns, id, runID, run.Status)
		}
	}
	dump := jsoncompat.NewObject()
	for _, existingID := range s.teamsOrder {
		if team := s.teams[existingID]; team != nil && existingID != id {
			dump.Set(existingID, team.jsonObject())
		}
	}
	s.appendUnreadableTeamsLocked(dump)
	if err := s.writeFileLocked(s.teamsPath, dump); err != nil {
		return fmt.Errorf("teams.json 写入失败: %w", err)
	}
	// 提交点已过：内存与磁盘同步删除 team。
	delete(s.teams, id)
	s.teamsOrder = removeKey(s.teamsOrder, id)
	// 孤儿 Run 清理（team 已删）：失败只留痕，不回滚也不报错（见函数注释）。
	if orphans := s.runsDumpWithoutTeamLocked(id); orphans != nil {
		if err := s.writeFileLocked(s.runsPath, orphans); err != nil {
			log.Printf("team %s 的孤儿 Run 清理写盘失败（下次 Run 写盘时全量重写自然带走）: %v", id, err)
		}
	}
	for _, runID := range s.runsOrder {
		if run := s.runs[runID]; run != nil && run.TeamID == id {
			delete(s.runs, runID)
		}
	}
	s.runsOrder = removeMissing(s.runsOrder, s.runs)
	return nil
}

// Run 返回 id 对应 Run 的深拷贝；不存在返回 nil。
func (s *Store) Run(id string) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[id].Clone()
}

// Runs 按插入序返回全部 Run 副本。
func (s *Store) Runs() []*Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs := make([]*Run, 0, len(s.runsOrder))
	for _, id := range s.runsOrder {
		if run := s.runs[id]; run != nil {
			runs = append(runs, run.Clone())
		}
	}
	return runs
}

// LiveTaskCount 统计非终态 Run 中 dispatching/running 的任务数。只读计数，
// 不克隆 Run：派发选择与运行详情都会频繁调用。
func (s *Store) LiveTaskCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return liveTaskCount(s.runs)
}

// liveTaskCount 是 TeamStore 实现共用的在途计数（调用方持有存储锁）。
func liveTaskCount(runs map[string]*Run) int {
	count := 0
	for _, run := range runs {
		if run == nil || terminalRun(run.Status) {
			continue
		}
		for i := range run.Tasks {
			if run.Tasks[i].Status == TaskDispatching || run.Tasks[i].Status == TaskRunning {
				count++
			}
		}
	}
	return count
}

func (s *Store) RunsWithPendingRequests() []*Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return runsWithPendingRequests(s.runsOrder, s.runs)
}

// RunsByTeam 按插入序返回指定 Team 的 Run 副本。
func (s *Store) RunsByTeam(teamID string) []*Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs := []*Run{}
	for _, id := range s.runsOrder {
		if run := s.runs[id]; run != nil && run.TeamID == teamID {
			runs = append(runs, run.Clone())
		}
	}
	return runs
}

// SaveRun 以乐观版本写入 Run，语义同 SaveTeam。
func (s *Store) SaveRun(run *Run) error {
	if run == nil {
		return errors.New("run 不能为 nil")
	}
	if run.ID == "" {
		return errors.New("run 缺少 id")
	}
	if run.TeamID == "" {
		return errors.New("run 缺少 teamId")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveRunLocked(run)
}

// saveRunLocked 写入 Run（调用方持有 s.mu）；语义与 SaveRun 相同。
func (s *Store) saveRunLocked(run *Run) error {
	existing, exists := s.runs[run.ID]
	var storedVersion uint64
	if exists {
		storedVersion = existing.Version
	}
	next, err := checkVersion(exists, storedVersion, run.Version, "run="+run.ID)
	if err != nil {
		return err
	}
	stored := run.Clone()
	stored.Version = next
	if err := s.writeFileLocked(s.runsPath, s.runsDumpWithLocked(run.ID, stored)); err != nil {
		return fmt.Errorf("team-runs.json 写入失败: %w", err)
	}
	if !exists {
		s.runsOrder = append(s.runsOrder, run.ID)
	}
	s.runs[run.ID] = stored
	run.Version = next
	return nil
}

// DeleteRun 以乐观版本删除单个 Run。
func (s *Store) DeleteRun(id string, version uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.runs[id]
	if !exists {
		return fmt.Errorf("%w: run=%s", ErrNotFound, id)
	}
	if version != existing.Version {
		return fmt.Errorf("%w: run=%s 期望 version=%d 实际=%d", ErrVersionConflict, id, version, existing.Version)
	}
	dump := jsoncompat.NewObject()
	for _, existingID := range s.runsOrder {
		if run := s.runs[existingID]; run != nil && existingID != id {
			dump.Set(existingID, run.jsonObject())
		}
	}
	s.appendUnreadableRunsLocked(dump)
	if err := s.writeFileLocked(s.runsPath, dump); err != nil {
		return fmt.Errorf("team-runs.json 写入失败: %w", err)
	}
	delete(s.runs, id)
	s.runsOrder = removeKey(s.runsOrder, id)
	return nil
}

// checkVersion 校验期望版本并给出下一版本号：新条目期望 0（入库为 1），
// 更新期望与账本一致（入库 +1）；条目已删除时任何非零期望版本都算冲突。
func checkVersion(exists bool, storedVersion, presented uint64, what string) (uint64, error) {
	if exists {
		if presented != storedVersion {
			return 0, fmt.Errorf("%w: %s 期望 version=%d 实际=%d", ErrVersionConflict, what, presented, storedVersion)
		}
		return storedVersion + 1, nil
	}
	if presented != 0 {
		return 0, fmt.Errorf("%w: %s 已不存在", ErrVersionConflict, what)
	}
	return 1, nil
}

// writeFileLocked 原子写入账本（唯一临时文件名 + rename，0600，尾随换行）。
func (s *Store) writeFileLocked(path string, dump *jsoncompat.Object) error {
	return atomicfile.WriteWithParents(path, append(jsoncompat.EncodePythonIndent2(dump), '\n'))
}

// teamsDumpWithLocked 生成以 substitute 替换（或追加）指定 Team 后的账本
// 快照；不改动内存状态，落盘失败时内存与磁盘保持一致。
func (s *Store) teamsDumpWithLocked(id string, substitute *Team) *jsoncompat.Object {
	dump := jsoncompat.NewObject()
	inserted := false
	for _, existingID := range s.teamsOrder {
		team := s.teams[existingID]
		if team == nil {
			continue
		}
		if existingID == id {
			dump.Set(existingID, substitute.jsonObject())
			inserted = true
			continue
		}
		dump.Set(existingID, team.jsonObject())
	}
	if !inserted {
		dump.Set(id, substitute.jsonObject())
	}
	s.appendUnreadableTeamsLocked(dump)
	return dump
}

func (s *Store) runsDumpWithLocked(id string, substitute *Run) *jsoncompat.Object {
	dump := jsoncompat.NewObject()
	inserted := false
	for _, existingID := range s.runsOrder {
		run := s.runs[existingID]
		if run == nil {
			continue
		}
		if existingID == id {
			dump.Set(existingID, substitute.jsonObject())
			inserted = true
			continue
		}
		dump.Set(existingID, run.jsonObject())
	}
	if !inserted {
		dump.Set(id, substitute.jsonObject())
	}
	s.appendUnreadableRunsLocked(dump)
	return dump
}

// runsDumpWithoutTeamLocked 生成剔除指定 Team 全部 Run 后的 runs 账本快照；
// 该 Team 没有 Run 时返回 nil（无需落盘）。
func (s *Store) runsDumpWithoutTeamLocked(teamID string) *jsoncompat.Object {
	changed := false
	dump := jsoncompat.NewObject()
	for _, existingID := range s.runsOrder {
		run := s.runs[existingID]
		if run == nil {
			continue
		}
		if run.TeamID == teamID {
			changed = true
			continue
		}
		dump.Set(existingID, run.jsonObject())
	}
	if !changed {
		return nil
	}
	s.appendUnreadableRunsLocked(dump)
	return dump
}

// ---- team-runs.json 损坏后的 journal 重建（§8.1）----

// RebuildRunsFromJournal 在 team-runs.json 损坏时按 journal 事实重建 Run 账本
// （§8.1：team-journal.jsonl 是运行事实来源，team-runs.json 只是可重建的查询
// 快照）。仅 RunsLedgerCorrupt 时生效。整文件损坏是全新重建；单个条目损坏时
// 以已加载的条目为锚、只补回缺失的 Run——否则健康账本重放会把 DeleteTeam 已
// 删除的 Run 从 journal 里复活，已截断的 journal 也会丢掉仍完好的快照记录。
// 可恢复的是运行事实：任务
// 状态、submissionId、inputHash、结果引用与 run 终态；计划细节（完整
// prompt、依赖、写锁）不在事件载荷里（§10.3 有界 payload），重建后为空
// ——未派发任务重派发时会因空文本被账本输入校验确定性拒绝，不会静默
// 发送残缺内容。run_created 载荷的 teamId/goal 是重建能力后补的字段，
// 旧数据没有 teamId 的 Run 与团队已不存在的 Run 一律跳过并留痕；其中账本里
// 的损坏条目同时停止写回（原文留在启动时的完整副本里），不会每次启动重新
// 判定损坏。
func (s *Store) RebuildRunsFromJournal(events []*Event) {
	if !s.runsCorrupt {
		return
	}
	// ① 纯重放（无锁）：以 run_created 为锚，按事件序重建 Run 骨架。
	s.mu.Lock()
	existing := make(map[string]bool, len(s.runs))
	for id := range s.runs {
		existing[id] = true
	}
	s.mu.Unlock()
	byID := map[string]*Run{}
	var order []string
	for _, event := range events {
		if event == nil {
			continue
		}
		if existing[event.RunID] {
			continue // 已有快照的 Run 以快照为准，只补回缺失的条目。
		}
		run := byID[event.RunID]
		if run == nil {
			if event.Type != EventRunCreated {
				continue // 缺 run_created 锚点的孤儿事件：无从重建。
			}
			run = &Run{
				ID:            event.RunID,
				TeamID:        payloadString(event.Payload, "teamId"),
				Goal:          payloadString(event.Payload, "goal"),
				Mode:          payloadString(event.Payload, "mode"),
				CollectPolicy: payloadString(event.Payload, "collectPolicy"),
				AutoPlan:      payloadBool(event.Payload, "autoPlan"),
				Status:        RunCreated,
				Round:         1,
				PlanHash:      payloadString(event.Payload, "planHash"),
				// 修订链血缘（§6.4.1 amend，阶段三）：run_created 的
				// parentRunId 是唯一可恢复来源，漏读会让重建后的 amend Run
				// 丢失「基于哪个 Run 修订」的溯源。
				ParentRunID: payloadString(event.Payload, "parentRunId"),
				// 定时触发标记（§12 阶段四）：run_created 的 scheduledBy 是
				// 唯一可恢复来源，漏读会让重建后的定时 Run 丢失溯源，且
				// schedule.go 的回扫对账与快照侧标记从此对不上。
				ScheduledFrom: payloadString(event.Payload, "scheduledBy"),
				Source:        payloadString(event.Payload, "source"),
				VerifyCommand: payloadStrings(event.Payload, "verifyCommand"),
				CreatedAt:     event.CreatedAt,
				UpdatedAt:     event.CreatedAt,
			}
			byID[event.RunID] = run
			order = append(order, event.RunID)
			continue
		}
		applyJournalEventToRun(run, event)
	}
	// ② 落账（持锁）：条目均为新建（version 0），逐条写入并持久化。
	s.mu.Lock()
	defer s.mu.Unlock()
	rebuilt := 0
	for _, runID := range order {
		run := byID[runID]
		if s.runs[runID] != nil {
			continue // 落账前已被其他路径补回：不覆盖。
		}
		if run.TeamID == "" || s.teams[run.TeamID] == nil {
			log.Printf("team-runs.json 重建：跳过 Run %s（缺少 teamId 或团队已删除）", runID)
			s.dropUnreadableRunLocked(runID)
			continue
		}
		if err := s.saveRunLocked(run); err != nil {
			log.Printf("team-runs.json 重建：Run %s 保存失败: %v", runID, err)
			continue
		}
		rebuilt++
	}
	log.Printf("team-runs.json 损坏，已按 journal 重建 %d 条 Run（事件 %d 条；已有 %d 条快照保留）", rebuilt, len(events), len(existing))
	if s.unreadableRunsDropped > 0 {
		// 停止写回的原文立即移出账本，下次启动不再重新判定损坏。
		if err := s.persistRunsLocked(); err != nil {
			log.Printf("team-runs.json 重建：移除无法补回的损坏原文失败（下次写盘时移除）: %v", err)
		}
	}
}

// dropUnreadableRunLocked 在重建确认损坏条目无法补回后，停止把它的原文写回
// 账本（调用方持有 s.mu）。否则该条目每次启动都会重新判定损坏：所属团队已
// 不存在的 Run 没有可补回的结果，提示却一直留着。原文以启动时的完整副本
// （runsBackedUp）为留存处；副本没有留成时继续写回，不丢数据。
func (s *Store) dropUnreadableRunLocked(runID string) {
	if !s.runsBackedUp {
		return
	}
	if _, isolated := s.unreadableRuns[runID]; !isolated {
		return
	}
	delete(s.unreadableRuns, runID)
	s.unreadableRunsOrder = removeKey(s.unreadableRunsOrder, runID)
	s.unreadableRunsDropped++
}

// persistRunsLocked 把当前 Run 账本（含仍隔离保留的原文）整体落盘（调用方持有 s.mu）。
func (s *Store) persistRunsLocked() error {
	dump := jsoncompat.NewObject()
	for _, id := range s.runsOrder {
		if run := s.runs[id]; run != nil {
			dump.Set(id, run.jsonObject())
		}
	}
	s.appendUnreadableRunsLocked(dump)
	return s.writeFileLocked(s.runsPath, dump)
}

// applyJournalEventToRun 把一条 journal 事件应用到重建中的 Run（journal 的
// 单调 sequence 已保证事件因果序）。任务事件按 taskId 幂等 upsert——重建
// 只认事实，不做终态回退保护（journal 本身就是权威顺序）。
func applyJournalEventToRun(run *Run, event *Event) {
	run.UpdatedAt = event.CreatedAt
	if raw, exists := event.Payload["swarmState"]; exists {
		if v := decodeSwarm(raw); v != nil {
			v.Sequence = event.Sequence
			run.Swarm = v
		}
	}
	if event.Type == EventSwarmUpdated {
		if v := decodeSwarm(event.Payload["swarm"]); v != nil {
			v.Sequence = event.Sequence
			run.Swarm = v
		}
		return
	}
	if !isTaskScopedEvent(event.Type) && event.Type != EventTaskPlanned && event.Type != EventTaskUpdateIntent {
		switch event.Type {
		case EventGoalReviewed:
			if record := decodeGoalRecord(event.Payload["goal"]); record != nil {
				if run.Goals == nil {
					run.Goals = map[string]*GoalRecord{}
				}
				run.Goals[record.Scope.ID] = record
			}
		case EventGoalPlanning:
			var state GoalPlanningState
			raw, _ := json.Marshal(treeToGo(event.Payload["planning"]))
			if err := json.Unmarshal(raw, &state); err == nil {
				run.Planning = &state
				if payloadBool(event.Payload, "verifyCleared") {
					run.Verify = nil
				}
				if status := payloadString(event.Payload, "runStatus"); status != "" {
					run.Status = status
					run.StopReason = payloadString(event.Payload, "stopReason")
				}
			}
		case EventRunWaitingInput:
			run.Status = RunWaitingInput
		case EventThreadBound:
			// 执行线程绑定事实（阶段一契约）：按 threadId 幂等 upsert，最新
			// 绑定覆盖旧值（工作线会话失效换新后重派重落绑定）。缺了它，
			// team-runs.json 损坏后的 journal 重建会静默丢线程血缘——任务的
			// 线程归属防护与 UI 原会话跳转从此无从谈起。
			if threadID := payloadString(event.Payload, "threadId"); threadID != "" {
				sessionID := payloadString(event.Payload, "providerSessionId")
				var settings *executionProfileSettings
				if profile, ok := event.Payload["profileSettings"].(map[string]any); ok {
					settings = &executionProfileSettings{
						Model: payloadString(profile, "model"), Effort: payloadString(profile, "effort"),
					}
				}
				if thread := findThreadIn(run, threadID); thread == nil {
					run.Threads = append(run.Threads, ExecutionThread{
						ID:                threadID,
						MemberID:          payloadString(event.Payload, "memberId"),
						ExecutionContext:  payloadString(event.Payload, "executionContext"),
						AgentKind:         payloadString(event.Payload, "agentKind"),
						ProviderSessionID: sessionID,
						ProfileSettings:   settings,
						SourceTaskID:      payloadString(event.Payload, "sourceTaskId"),
						ResumedFromRunID:  payloadString(event.Payload, "resumedFromRunId"),
						CreatedAt:         event.CreatedAt,
						UpdatedAt:         event.CreatedAt,
					})
				} else {
					if settings != nil || thread.ProviderSessionID != sessionID {
						thread.ProfileSettings = settings
					}
					thread.ProviderSessionID = sessionID
					if context := payloadString(event.Payload, "executionContext"); context != "" {
						thread.ExecutionContext = context
					}
					if kind := payloadString(event.Payload, "agentKind"); kind != "" {
						thread.AgentKind = kind
					}
					if thread.MemberID == "" {
						thread.MemberID = payloadString(event.Payload, "memberId")
					}
					thread.UpdatedAt = event.CreatedAt
				}
			}
		case EventRunPaused:
			// 用户软停事实（§12 阶段四工作项 4）：缺了它，team-runs.json 损坏
			// 重建后的 paused Run 会在 run_created 锚点上以 Status=created 复活，
			// RecoverRun 视为非终态非驻留 → startLoopLocked → 按剩余事实自动
			// 推进/fold——「重启保持 paused」恰在 journal-first 设计要保护的
			// 损坏路径上失效。resume 是纯状态推进、不落镜像事件，重建以
			// run_paused 之后的任务事实为准（在途停靠会落 run_waiting_input
			// 覆盖本状态，升级语义与运行期一致）。
			run.Status = RunPaused
		case EventRunBudgetResumed:
			// 预算追加上限回填（§9，阶段四 cost-stats）：ceiling 取单调高值
			//（照 recovery.go 的 attempt 单调先例——每次追加的 ceiling=当时
			// 已派发数+units，天然递增；取高防御异常序）。缺了它，快照损坏
			// 重建后的 Run.BudgetCeiling 归零，passDispatch 的阈值退化回策略
			// 值，重启后第一次派发立刻重复停靠——用户「继续本轮」的决定在
			// journal-first 设计要保护的损坏路径上丢失。状态语义照 paused
			// 先例：resume 是纯状态推进，重建停在 waiting_input 等用户再次
			// Resume（ceiling 已按事件还原，重算结果与运行期一致，不漂移）。
			if ceiling := payloadInt(event.Payload, "ceiling"); ceiling > run.BudgetCeiling {
				run.BudgetCeiling = ceiling
			}
		case EventRunCompleted:
			run.Status = RunCompleted
		// 已移除的 run_delivery_updated（验收）事件留在旧 journal 里，不匹配任何
		// case，重建时自然忽略。
		case EventRunFailed:
			run.Status = RunFailed
		case EventRunCancelled:
			run.Status = RunCancelled
		case EventRunStopped:
			run.Status = RunStopped
		case EventRunOutcomeUnknown:
			run.Status = RunOutcomeUnknown
		case EventTaskDependsRewired:
			if task := findTaskIn(run, payloadString(event.Payload, "taskId")); task != nil {
				task.DependsOn = payloadStrings(event.Payload, "dependsOn")
			}
		case EventReviewStale:
			// 审查过期事实（阶段 5）：已绑定版本的审查裁决被后续写入取代；
			// 重建恢复 ReviewVerdictStale（交付投影据此展示「已过期」）。
			if reviewID := payloadString(event.Payload, "taskId"); reviewID != "" {
				if review := findTaskIn(run, reviewID); review != nil {
					review.ReviewVerdictStale = true
				}
			}
		case EventRunVerify:
			// 闸门结果随事件重建（§6.4.1）：RunReducing 态的 run 崩溃后凭
			// Verify 判定终局/等待 resume，缺了它会被误折成 completed。
			verify := &VerifyResult{
				ExitCode:   payloadInt(event.Payload, "exitCode"),
				OutputHead: payloadString(event.Payload, "outputHead"),
				FinishedAt: event.CreatedAt,
			}
			verify.Truncated, _ = event.Payload["truncated"].(bool)
			// 版本绑定（阶段 5）：验证结论的工作区指纹随重建恢复。
			verify.HeadRevision = payloadString(event.Payload, "headRevision")
			verify.DiffHash = payloadString(event.Payload, "diffHash")
			verify.WorkspaceID = payloadString(event.Payload, "workspaceId")
			run.Verify = verify
		case EventRunVerifyInvalidated:
			run.Verify = nil
		case EventRunCollaborationPattern:
			if pattern := payloadString(event.Payload, "collaborationPattern"); ValidDeclaredCollaborationPattern(pattern) {
				run.CollaborationPattern = pattern
			}
		case EventActionProposed:
			// Lead 自动动作的入账事实（§5.1，阶段三）：重建默认 Round=1，
			// 轮次以事件载荷的 round 增载（max 语义，0=缺省不动）。任务正文
			// 只回 taskHead（§10.3 有界 payload；完整动作文本随 Run 快照存
			// 活，快照重建与 task_planned 的 prompt 同为有界降级）。key/
			// dependsOn（阶段 2）是同批依赖的解析依据，必须随重建恢复。
			actionKey := payloadString(event.Payload, "actionKey")
			if actionKey != "" {
				rebuilt := Action{
					WorkflowID:     payloadString(event.Payload, "workflowId"),
					WorkspaceID:    payloadString(event.Payload, "workspaceId"),
					Type:           payloadString(event.Payload, "type"),
					SourceTaskID:   payloadString(event.Payload, "sourceTaskId"),
					ProposalTaskID: payloadString(event.Payload, "taskId"),
					Round:          payloadInt(event.Payload, "round"),
					Member:         payloadString(event.Payload, "member"),
					Task:           payloadString(event.Payload, "taskHead"),
					FromTaskID:     payloadString(event.Payload, "fromTaskId"),
					WriteLock:      payloadString(event.Payload, "writeLock"),
					Key:            payloadString(event.Payload, "key"),
					ActionKey:      actionKey,
					Status:         ActionStatusProposed,
				}
				rebuilt.DependsOn = payloadStrings(event.Payload, "dependsOn")
				rebuilt.ReviewOf = payloadStrings(event.Payload, "reviewOf")
				run.PendingActions = append(run.PendingActions, rebuilt)
			}
			advanceRebuildRound(run, event)
		case EventActionApproved:
			// 用户逐条批准（DecideAction）：执行闸门对该动作打开。
			if actionKey := payloadString(event.Payload, "actionKey"); actionKey != "" {
				for i := range run.PendingActions {
					if run.PendingActions[i].ActionKey == actionKey {
						run.PendingActions[i].Approved = true
					}
				}
			}
		case EventActionRejected:
			// 执行侧的拒绝事实（写入归执行流，重建归本包）：按 actionKey
			// 定位并置 rejected+Reason。
			if actionKey := payloadString(event.Payload, "actionKey"); actionKey != "" {
				for i := range run.PendingActions {
					if run.PendingActions[i].ActionKey == actionKey {
						run.PendingActions[i].Status = ActionStatusRejected
						run.PendingActions[i].Reason = payloadString(event.Payload, "reason")
					}
				}
			}
		case EventInvalidActionBlock:
			// 解析失败是事实事件（修复任务由同批 task_planned 重建），只需
			// 轮次增载。
			advanceRebuildRound(run, event)
		case EventTaskForwarded:
			// 携带 actionKey 的转发是执行流落地动作的凭据（actions-exec
			// 契约）：对应动作置 executed。
			markRebuildActionExecuted(run, payloadString(event.Payload, "actionKey"))
		case EventQuestionOpened:
			// 成员问题登记（§5.4）：按 questionId 幂等 append（登记重试的
			// 崩溃窗口可能留下重复事件，重建只认首条）。不补此 case 的话
			// team-runs.json 损坏后的 journal 重建会静默丢 pendingQuestions
			// ——decision 的 version 比对从此无从谈起。
			questionID := payloadString(event.Payload, "questionId")
			if questionID != "" && findQuestionIn(run, questionID) == nil {
				run.PendingQuestions = append(run.PendingQuestions, PendingQuestion{
					QuestionID: questionID,
					TaskID:     payloadString(event.Payload, "taskId"),
					Version:    payloadUint64(event.Payload, "version"),
					Kind:       payloadString(event.Payload, "kind"),
					Summary:    payloadString(event.Payload, "summary"),
					Detail:     payloadString(event.Payload, "detail"),
					Method:     payloadString(event.Payload, "method"),
					Options:    payloadQuestionOptions(event.Payload),
					Status:     QuestionStatusOpen,
					OpenedAt:   event.CreatedAt,
				})
			}
		case EventQuestionResolved:
			// 回答事实：open → answered（答案只消费一次；答案正文不回写
			// ——完整答案在成员会话，事件只留 answerHead 审计摘要）。
			if question := findQuestionIn(run, payloadString(event.Payload, "questionId")); question != nil && question.Status == QuestionStatusOpen {
				question.Status = QuestionStatusAnswered
			}
		case EventQuestionWithdrawn:
			// 撤回事实：open → withdrawn（任务终态/Run 终局/会话卡过期；
			// answered 是终态，不回写）。
			if question := findQuestionIn(run, payloadString(event.Payload, "questionId")); question != nil && question.Status == QuestionStatusOpen {
				question.Status = QuestionStatusWithdrawn
			}
		}
		if reason := payloadString(event.Payload, "stopReason"); reason != "" {
			run.StopReason = reason
		}
		return
	}
	taskID := payloadString(event.Payload, "taskId")
	if taskID == "" {
		return
	}
	task := findTaskIn(run, taskID)
	if task == nil {
		run.Tasks = append(run.Tasks, Task{ID: taskID, Ordinal: len(run.Tasks)})
		task = &run.Tasks[len(run.Tasks)-1]
	}
	switch event.Type {
	case EventTaskPlanned:
		task.WorkflowID = payloadString(event.Payload, "workflowId")
		task.GoalFeedback = payloadBool(event.Payload, "goalFeedback")
		if task.WorkflowID != "" || task.GoalFeedback || payloadString(event.Payload, "sourceTaskId") != "" {
			task.ExecutionThreadID = payloadString(event.Payload, "executionThreadId")
			task.WorkspaceID = payloadString(event.Payload, "workspaceId")
			task.WorkspaceMode = payloadString(event.Payload, "workspaceMode")
		}
		if threadID := payloadString(event.Payload, "executionThreadId"); threadID != "" {
			task.ExecutionThreadID = threadID
		}
		if lock := payloadString(event.Payload, "writeLock"); lock != "" {
			task.WriteLock = lock
		}
		if raw, exists := event.Payload["swarmTask"]; exists {
			data, _ := json.Marshal(treeToGo(raw))
			var saved Task
			if json.Unmarshal(data, &saved) == nil && saved.ID == task.ID {
				*task = saved
				break
			}
		}
		// 侦察任务（scout.go）随完整任务重建，并恢复主任务的软依赖。
		if raw, exists := event.Payload["scoutTask"]; exists {
			data, _ := json.Marshal(treeToGo(raw))
			var saved Task
			if json.Unmarshal(data, &saved) == nil && saved.ID == task.ID {
				*task = saved
				if main := findTaskIn(run, saved.ScoutFor); main != nil {
					main.ScoutTaskID = saved.ID
				}
				break
			}
		}
		task.Status = TaskPlanned
		task.MemberID = payloadString(event.Payload, "memberId")
		task.Phase = payloadString(event.Payload, "phase")
		task.InstructionsHead = payloadString(event.Payload, "instructionsHead")
		task.ExecutionContext = payloadString(event.Payload, "executionContext")
		task.IssueClassificationOnly = payloadBool(event.Payload, "issueClassificationOnly")
		task.Attachments = payloadStrings(event.Payload, "attachments")
		if raw, exists := event.Payload["review"]; exists {
			if review, ok := raw.(bool); ok {
				task.Review = reviewFlag(review)
			}
		}
		task.Reduction = payloadBool(event.Payload, "reduction")
		task.TriageFor = payloadString(event.Payload, "triageFor")
		applyTaskUpdateFields(task, event)
		// reviewOf（阶段 5）：显式计划与动作派生的审查绑定随重建恢复。
		if refs := payloadStrings(event.Payload, "reviewOf"); len(refs) > 0 {
			task.ReviewOf = refs
		}
		// 三要素随创建事实重建（旧事件无字段时保持空，语义不变）。
		task.OwnedPaths = payloadStrings(event.Payload, "ownedPaths")
		task.ForbiddenPaths = payloadStrings(event.Payload, "forbiddenPaths")
		task.DoneWhen = payloadString(event.Payload, "doneWhen")
		if task.Reduction || task.GoalFeedback || task.WorkflowID != "" || task.TriageFor != "" || payloadString(event.Payload, "sourceTaskId") != "" {
			task.Prompt = payloadString(event.Payload, "prompt")
			task.DependsOn = payloadStrings(event.Payload, "dependsOn")
		}
		// 审查格式修复任务（revfix-*，阶段 0）：完整恢复 prompt/依赖与只读
		// 写锁——重建不能只回标题（重派发需要确定性 Prompt；写锁缺失会让
		// 只读审查退化为独占写锁，同 cwd 的写任务被无谓串行）。
		if repairFor := payloadString(event.Payload, "reviewRepairFor"); repairFor != "" {
			task.Prompt = payloadString(event.Payload, "prompt")
			task.DependsOn = payloadStrings(event.Payload, "dependsOn")
			if lock := payloadString(event.Payload, "writeLock"); lock != "" {
				task.WriteLock = lock
			}
			// 修复沿用审查任务的工作线与工作区（旧事件不带这些键时保持空）。
			task.WorkspaceID = payloadString(event.Payload, "workspaceId")
			task.WorkspaceMode = payloadString(event.Payload, "workspaceMode")
		}
		// 修复任务（actfix-*）的 task_planned 携带 round 增载（§5.1 修复
		// 回路随轮次推进）；携带 actionKey 的是执行流落地动作的凭据
		// （actions-exec 契约），对应动作置 executed。
		advanceRebuildRound(run, event)
		markRebuildActionExecuted(run, payloadString(event.Payload, "actionKey"))
	case EventTaskUpdateIntent:
		task.Status = TaskStopped
		task.MemberID = payloadString(event.Payload, "memberId")
		task.InstructionsHead = payloadString(event.Payload, "instructionsHead")
		applyTaskUpdateFields(task, event)
	case EventTaskDispatching:
		task.Status = TaskDispatching
		task.DispatchSessionID = payloadString(event.Payload, "sessionId")
		task.SubmissionID = payloadString(event.Payload, "submissionId")
		task.ExecutionThreadID = payloadString(event.Payload, "threadId")
		// 派发会话随派发事实恢复：成员不再绑定会话，取消/超时/对账都靠它
		// 定位任务所在的会话（thread_bound 稍后还会补工作线绑定）。
		task.DispatchSessionID = payloadString(event.Payload, "sessionId")
		task.InputHash = payloadString(event.Payload, "inputHash")
		// 审查版本绑定（阶段 5）：headRevision/diffHash 随派发事实恢复。
		if head := payloadString(event.Payload, "headRevision"); head != "" {
			task.HeadRevision = head
		}
		if diffHash := payloadString(event.Payload, "diffHash"); diffHash != "" {
			task.DiffHash = diffHash
		}
		task.ReviewPaths = payloadStrings(event.Payload, "reviewPaths")
		if role := payloadString(event.Payload, "reviewRole"); role != "" {
			task.ReviewRole = role
		}
		if attempt := payloadInt(event.Payload, "attempt"); attempt > 0 {
			task.Attempt = attempt
		}
		if parked := payloadInt(event.Payload, "parkedRedispatches"); parked > 0 {
			task.ParkedRedispatches = parked
		}
	case EventTaskRunning:
		task.Status = TaskRunning
		// 送达标记随 task_running 事实重建（旧事件同样带 sessionId）：与运行期
		// markRunning 写入的快照口径一致，重派是否补交接包不因重建而改变。
		markThreadPromptDelivered(run, task, payloadString(event.Payload, "sessionId"))
	case EventTaskCompleted, EventTaskFailed:
		task.Status = TaskCompleted
		if event.Type == EventTaskFailed {
			task.Status = TaskFailed
			task.Error = payloadString(event.Payload, "error")
			task.Outcome = payloadString(event.Payload, "outcome")
			if _, hasResult := event.Payload["result"]; !hasResult {
				break
			}
		}
		result := &TaskResult{
			SessionID:        payloadString(event.Payload, "sessionId"),
			TurnID:           payloadString(event.Payload, "turnId"),
			Result:           payloadString(event.Payload, "result"),
			ResultChars:      payloadInt(event.Payload, "resultChars"),
			StopReason:       payloadString(event.Payload, "stopReason"),
			FileSummary:      payloadString(event.Payload, "fileSummary"),
			CommandSummary:   payloadString(event.Payload, "commandSummary"),
			ReviewVerdict:    payloadString(event.Payload, "reviewVerdict"),
			TouchedPaths:     payloadStrings(event.Payload, "touchedPaths"),
			ExplorationCalls: payloadInt(event.Payload, "explorationCalls"),
		}
		result.Truncated, _ = event.Payload["truncated"].(bool)
		if _, hasReason := event.Payload["resultStopReason"]; hasReason {
			result.StopReason = payloadString(event.Payload, "resultStopReason")
		}
		task.Result = result.Result
		task.ResultDetail = result
	case EventTaskCacheHit:
		// amend 缓存命中（§6.4.1，阶段三）：创建批次的 completed 事实——
		// 重建时置 completed 并回填结果引用、来源标记与创建期哈希。不补此
		// case 的话 team-runs.json 损坏后的 journal 重建会静默丢掉缓存完成
		// 事实（任务退回 planned 会被重派发，零 token 复用变重复执行）。
		task.Status = TaskCompleted
		task.CachedFrom = payloadString(event.Payload, "parentTaskId")
		if hash := payloadString(event.Payload, "inputHash"); hash != "" {
			task.InputHash = hash
		}
		result := &TaskResult{
			SessionID:   payloadString(event.Payload, "sessionId"),
			TurnID:      payloadString(event.Payload, "turnId"),
			Result:      payloadString(event.Payload, "result"),
			ResultChars: payloadInt(event.Payload, "resultChars"),
		}
		result.Truncated, _ = event.Payload["truncated"].(bool)
		task.Result = result.Result
		task.ResultDetail = result
	case EventTaskRetryScheduled:
		applyTaskRetryAssignment(task, retryAssignmentFromEvent(event))
		advanceRebuildRound(run, event)
		markRebuildActionExecuted(run, payloadString(event.Payload, "actionKey"))
	case EventTaskOutcomeUnknown:
		task.Status = TaskOutcomeUnknown
	case EventTaskStopped:
		task.Status = taskStoppedStatus(event)
		task.Outcome = payloadString(event.Payload, "outcome")
		if payloadString(event.Payload, "updateStatus") == TaskUpdateOutcomeUnknown {
			task.UpdateStatus = TaskUpdateOutcomeUnknown
		}
	case EventTaskInputHashMismatch:
		task.Status = TaskStopped
		task.Outcome = payloadString(event.Payload, "outcome")
	}
	if reason := payloadString(event.Payload, "stopReason"); reason != "" && event.Type != EventTaskDispatching {
		task.StopReason = reason
	}
}

func applyTaskUpdateFields(task *Task, event *Event) {
	task.UpdateID = payloadString(event.Payload, "updateId")
	if task.UpdateID == "" {
		return
	}
	task.UpdateOf = payloadString(event.Payload, "updateOf")
	task.UpdateStrategy = payloadString(event.Payload, "updateStrategy")
	task.UpdateStatus = payloadString(event.Payload, "updateStatus")
	task.Prompt = payloadString(event.Payload, "prompt")
	task.DependsOn = payloadStrings(event.Payload, "dependsOn")
	task.WriteLock = payloadString(event.Payload, "writeLock")
	// 更新沿用原任务的工作线：中断意图（task_update_intent）与激活后的
	// task_planned 都带 executionThreadId，重建不得把更新退回新工作线。
	if threadID := payloadString(event.Payload, "executionThreadId"); threadID != "" {
		task.ExecutionThreadID = threadID
	}
}

// payloadInt 读取载荷里的整数字段（journal 解码保持 json.Number 字面量）。
func payloadInt(payload map[string]any, key string) int {
	number, ok := payload[key].(json.Number)
	if !ok {
		return 0
	}
	value, err := strconv.Atoi(number.String())
	if err != nil {
		return 0
	}
	return value
}

// payloadBool 读取载荷里的布尔字段（缺省 false——旧账本无 autoPlan 键的
// run_created 按非自动规划保守重建）。
func payloadBool(payload map[string]any, key string) bool {
	value, _ := payload[key].(bool)
	return value
}

// payloadUint64 读取载荷里的无符号整数字段（question_opened 的 version）。
func payloadUint64(payload map[string]any, key string) uint64 {
	number, ok := payload[key].(json.Number)
	if !ok {
		return 0
	}
	value, err := strconv.ParseUint(number.String(), 10, 64)
	if err != nil {
		return 0
	}
	return value
}

// payloadQuestionOptions 还原登记载荷里的答案选项（[{id,label}]，journal
// 解码后是 []any of map[string]any）。
func payloadQuestionOptions(payload map[string]any) []QuestionOption {
	items, ok := payload["options"].([]any)
	if !ok {
		return nil
	}
	var options []QuestionOption
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := entry["id"].(string)
		if id == "" {
			continue
		}
		label, _ := entry["label"].(string)
		options = append(options, QuestionOption{ID: id, Label: label})
	}
	return options
}

// advanceRebuildRound 按事件载荷的 round 推进重建中的 Run 轮次（max 语义；
// 0=缺省不动——重建默认 Round=1，action_proposed / invalid_action_block /
// 修复任务的 task_planned 是轮次的唯一增载来源）。
func advanceRebuildRound(run *Run, event *Event) {
	if round := payloadInt(event.Payload, "round"); round > run.Round {
		run.Round = round
	}
}

// markRebuildActionExecuted 把 actionKey 对应的 proposed 动作置 executed
// （task_planned / task_forwarded / task_retry_scheduled 都是执行流落地凭据；
// 已 rejected 的动作不再改写——拒绝是终局）。
func markRebuildActionExecuted(run *Run, actionKey string) {
	if actionKey == "" {
		return
	}
	for i := range run.PendingActions {
		if run.PendingActions[i].ActionKey == actionKey && run.PendingActions[i].Status == ActionStatusProposed {
			run.PendingActions[i].Status = ActionStatusExecuted
		}
	}
}

// payloadStrings 读取载荷里的字符串数组字段（run_created 的 verifyCommand
// 等）；缺失或形态不符返回 nil。
func payloadStrings(payload map[string]any, key string) []string {
	if values, ok := payload[key].([]string); ok {
		return append([]string(nil), values...)
	}
	items, ok := payload[key].([]any)
	if !ok {
		return nil
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		if text, isString := item.(string); isString {
			values = append(values, text)
		}
	}
	return values
}

func removeKey(order []string, key string) []string {
	kept := order[:0]
	for _, existing := range order {
		if existing != key {
			kept = append(kept, existing)
		}
	}
	return kept
}

// removeMissing 收紧 order：只保留仍存在于 entries 的键。
func removeMissing[V any](order []string, entries map[string]V) []string {
	kept := order[:0]
	for _, existing := range order {
		if _, still := entries[existing]; still {
			kept = append(kept, existing)
		}
	}
	return kept
}

// runsWithPendingRequests avoids cloning historical Run results on each activity poll.
func runsWithPendingRequests(order []string, runs map[string]*Run) []*Run {
	var pending []*Run
	for _, id := range order {
		run := runs[id]
		if run == nil || terminalRun(run.Status) {
			continue
		}
		hasQuestions := slices.ContainsFunc(run.PendingQuestions, func(question PendingQuestion) bool {
			return question.Status == QuestionStatusOpen
		})
		if hasQuestions || slices.ContainsFunc(run.PendingActions, ActionAwaitsApproval) {
			pending = append(pending, run.Clone())
		}
	}
	return pending
}
