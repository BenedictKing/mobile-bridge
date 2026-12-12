package store

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
)

var errThreadNotFound = errors.New("找不到这个桌面会话")
var errNoSessionIndex = errors.New("暂时找不到 Codex 会话数据库，请打开电脑 Codex 后重试。")

var ErrUnavailable = errors.New("暂时无法读取 Codex 会话数据库，请稍后重试或重新打开电脑 Codex。")

// SessionStore reads Codex's state_*.sqlite index. Discovery and history are
// read-only; CreateThread is the sole write path and only inserts a new chat.
type SessionStore struct {
	Home        string
	historyMu   sync.Mutex
	historyInfo os.FileInfo
	terminalIDs map[string]bool
}

func NewSessionStore(home string) *SessionStore { return &SessionStore{Home: home} }

func (s *SessionStore) databasePaths() ([]string, error) {
	entries, err := os.ReadDir(s.Home)
	if err != nil {
		return nil, ErrUnavailable
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "state_") && strings.HasSuffix(entry.Name(), ".sqlite") {
			paths = append(paths, filepath.Join(s.Home, entry.Name()))
		}
	}
	if len(paths) == 0 {
		return nil, errNoSessionIndex
	}
	sort.Slice(paths, func(i, j int) bool {
		left, leftErr := os.Stat(paths[i])
		right, rightErr := os.Stat(paths[j])
		if leftErr != nil || rightErr != nil {
			return paths[i] > paths[j]
		}
		return left.ModTime().After(right.ModTime())
	})
	return paths, nil
}

func (s *SessionStore) databasePath() (string, error) {
	paths, err := s.databasePaths()
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

func (s *SessionStore) open() (*sql.DB, error) {
	path, err := s.databasePath()
	if err != nil {
		return nil, err
	}
	return openSessionDatabase(path)
}

func openSessionDatabase(path string) (*sql.DB, error) {
	// The URI keeps the live desktop database read-only. WAL snapshots are
	// handled by SQLite itself when sidecars are present.
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		return nil, ErrUnavailable
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, ErrUnavailable
	}
	return db, nil
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return nil, ErrUnavailable
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, ErrUnavailable
	}
	return columns, nil
}

func scanObjects(rows *sql.Rows, fields []string) ([]*jsoncompat.Object, error) {
	defer rows.Close()
	result := []*jsoncompat.Object{}
	for rows.Next() {
		values := make([]any, len(fields))
		pointers := make([]any, len(fields))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, ErrUnavailable
		}
		object := jsoncompat.NewObject()
		for i, field := range fields {
			object.Set(field, sqlValue(values[i]))
		}
		result = append(result, object)
	}
	if err := rows.Err(); err != nil {
		return nil, ErrUnavailable
	}
	return result, nil
}

func sqlValue(value any) any {
	switch typed := value.(type) {
	case []byte:
		return string(typed)
	case int64:
		return json.Number(fmt.Sprintf("%d", typed))
	case float64:
		return json.Number(fmt.Sprintf("%g", typed))
	case json.Number:
		// Remote rows arrive as JSON, where an integral REAL column prints
		// as "1763000000.0"; local rows carry such values as integers.
		if parsed, err := typed.Float64(); err == nil && parsed == float64(int64(parsed)) {
			return json.Number(fmt.Sprintf("%d", int64(parsed)))
		}
		return typed
	default:
		return value
	}
}

// List returns desktop-owned, non-subagent thread metadata in recency order.
func (s *SessionStore) List(query string, limit, offset int, archived bool) ([]*jsoncompat.Object, error) {
	db, err := s.open()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	columns, err := tableColumns(db, "threads")
	if err != nil {
		return nil, err
	}
	fields, statement, args, err := listPlan(columns, query, limit, offset, archived, true)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(statement, args...)
	if err != nil {
		return nil, ErrUnavailable
	}
	result, err := scanObjects(rows, fields)
	if err != nil {
		return nil, err
	}
	for _, row := range result {
		if path, _ := row.MustGet("rollout_path").(string); path != "" && textutil.PlaceholderTitle(DisplayTitle(row)) {
			id, _ := row.MustGet("id").(string)
			if title := s.indexedRolloutTitle(id, path); title != "" {
				row.Set("title", title)
			}
		}
		row.Delete("rollout_path")
	}
	return result, nil
}

// listPlan builds the thread query both stores share: the local store runs it
// against the desktop database, RemoteStore ships it to a read-only helper on
// another computer. Columns the schema lacks are left out, so an older remote
// index still lists what it has.
func listPlan(columns map[string]bool, query string, limit, offset int, archived, local bool) ([]string, string, []any, error) {
	if limit < 0 || offset < 0 {
		return nil, "", nil, errors.New("分页参数无效")
	}
	available := []string{"id", "name", "title", "cwd", "updated_at", "updated_at_ms", "recency_at", "recency_at_ms", "model_provider", "model", "originator", "source", "archived", "is_pinned", "first_user_message"}
	if local {
		available = append(available, "rollout_path")
	}
	fields := []string{}
	for _, field := range available {
		if columns[field] {
			fields = append(fields, field)
		}
	}
	if !columns["id"] {
		return nil, "", nil, ErrUnavailable
	}
	where := []string{}
	args := []any{}
	if columns["archived"] {
		where = append(where, "archived = ?")
		args = append(args, boolInt(archived))
	} else if archived {
		where = append(where, "0")
	}
	if columns["originator"] {
		owner := "originator IN (" + userFacingOriginators + ")"
		if columns["thread_source"] {
			owner += " OR (originator = ? AND thread_source = 'user')"
			args = append(args, sharedBridgeOriginator)
		}
		if columns["source"] {
			owner += " OR (originator IS NULL AND source IN (" + userFacingSources + "))"
		}
		where = append(where, "("+owner+")")
	}
	if columns["thread_source"] {
		where = append(where, "COALESCE(thread_source, '') != 'subagent'")
	}
	if columns["source"] {
		where = append(where, "COALESCE(source, '') NOT LIKE '%\"subagent\"%'")
	}
	if query != "" {
		search := []string{}
		for _, field := range []string{"name", "title", "cwd", "first_user_message"} {
			if columns[field] {
				search = append(search, field+" LIKE ?")
				args = append(args, "%"+query+"%")
			}
		}
		if len(search) > 0 {
			where = append(where, "("+strings.Join(search, " OR ")+")")
		}
	}
	clocks := []string{}
	for _, field := range []string{"updated_at_ms", "updated_at", "recency_at_ms", "recency_at"} {
		if columns[field] {
			if strings.HasSuffix(field, "_ms") {
				clocks = append(clocks, field)
			} else {
				clocks = append(clocks, field+" * 1000")
			}
		}
	}
	recency := "0"
	if len(clocks) == 1 {
		recency = clocks[0]
	} else if len(clocks) > 1 {
		recency = "COALESCE(" + strings.Join(clocks, ",") + ")"
	}
	statement := "SELECT " + strings.Join(fields, ",") + " FROM threads"
	if len(where) > 0 {
		statement += " WHERE " + strings.Join(where, " AND ")
	}
	statement += " ORDER BY " + recency + " DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	return fields, statement, args, nil
}

// Get returns one user-facing thread row, rejecting subagent rows that are
// not user-facing chats.
func (s *SessionStore) Get(threadID string) (*jsoncompat.Object, error) {
	object, err := s.getAny(threadID)
	if err != nil {
		return nil, err
	}
	return userFacingRow(object)
}

// userFacingRow applies Get's owner whitelist to a thread row however it was
// read (local database or remote helper).
func userFacingRow(object *jsoncompat.Object) (*jsoncompat.Object, error) {
	originator, _ := object.MustGet("originator").(string)
	source, _ := object.MustGet("source").(string)
	threadSource, _ := object.MustGet("thread_source").(string)
	if !userFacingThread(originator, source, threadSource) {
		return nil, errors.New("不是用户会话")
	}
	if sourceText, ok := object.MustGet("source").(string); ok && strings.Contains(sourceText, `"subagent"`) {
		return nil, errors.New("不是用户会话")
	}
	if threadSource == "subagent" {
		return nil, errors.New("不是用户会话")
	}
	return object, nil
}

// userFacingOriginators 是会话列表与单会话读取共用的来源白名单：桌面 App、
// 网关自身（含 Go 版）以及 CLI（tui/exec/旧版 codex_cli_rs）。
const userFacingOriginators = "'Codex Desktop', 'codex_work_desktop', 'codex_mobile_bridge', 'mobile_bridge_go', 'codex_cli_rs', 'codex-tui', 'codex_exec'"

// userFacingSources 是 originator 为空（旧记录）时放行的 source 取值。
const userFacingSources = "'vscode', 'cli', 'exec'"

// A shared daemon can persist its gateway client's name for other clients' threads.
const sharedBridgeOriginator = "mobile_bridge"

// userFacingThread 与 List 的 owner 条件保持一致。
func userFacingThread(originator, source, threadSource string) bool {
	switch originator {
	case sharedBridgeOriginator:
		return threadSource == "user"
	case "Codex Desktop", "codex_work_desktop", "codex_mobile_bridge",
		"mobile_bridge_go", "codex_cli_rs", "codex-tui", "codex_exec":
		return true
	}
	return originator == "" && (source == "vscode" || source == "cli" || source == "exec")
}

// getAny mirrors Python's get_any: one thread row without the desktop-owner
// whitelist — subagent children of a parent thread are readable histories.
func (s *SessionStore) getAny(threadID string) (*jsoncompat.Object, error) {
	db, err := s.open()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return getThreadRow(db, threadID)
}

func getThreadRow(db *sql.DB, threadID string) (*jsoncompat.Object, error) {
	rows, err := db.Query("SELECT * FROM threads WHERE id = ?", threadID)
	if err != nil {
		return nil, ErrUnavailable
	}
	fields, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, ErrUnavailable
	}
	objects, err := scanObjects(rows, fields)
	if err != nil {
		return nil, err
	}
	if len(objects) == 0 {
		return nil, errThreadNotFound
	}
	return objects[0], nil
}

// ChildThreads returns the spawned-child thread rows for one parent via the
// thread_spawn_edges table (missing table → no children, like Python).
func (s *SessionStore) ChildThreads(parentID string) ([]*jsoncompat.Object, error) {
	db, err := s.open()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tables, err := db.Query("SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		return nil, ErrUnavailable
	}
	hasEdges := false
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err == nil && name == "thread_spawn_edges" {
			hasEdges = true
		}
	}
	_ = tables.Close()
	if !hasEdges {
		return []*jsoncompat.Object{}, nil
	}
	rows, err := db.Query("SELECT c.*, e.status AS spawn_status FROM thread_spawn_edges e "+
		"JOIN threads c ON c.id = e.child_thread_id WHERE e.parent_thread_id = ? "+
		"ORDER BY c.created_at_ms, c.created_at, c.id", parentID)
	if err != nil {
		return nil, ErrUnavailable
	}
	fields, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, ErrUnavailable
	}
	return scanObjects(rows, fields)
}

// HistoryFor loads and parses a rollout belonging to the configured Codex
// home. The path guard prevents a database row from escaping the home folder.
func (s *SessionStore) HistoryFor(threadID string, turnLimit *int) (*jsoncompat.Object, error) {
	return s.historyFor(threadID, turnLimit, false)
}

// HistoryForAny is HistoryFor without the desktop-owner whitelist, for
// spawned-child threads (Python's allow_subagent history path).
func (s *SessionStore) HistoryForAny(threadID string, turnLimit *int) (*jsoncompat.Object, error) {
	return s.historyFor(threadID, turnLimit, true)
}

func (s *SessionStore) historyFor(threadID string, turnLimit *int, allowSubagent bool) (*jsoncompat.Object, error) {
	meta, path, err := s.historySource(threadID, allowSubagent)
	if err != nil {
		return nil, err
	}
	return s.readRollout(threadID, meta, path, turnLimit)
}

func (s *SessionStore) readRollout(threadID string, meta *jsoncompat.Object, path string, turnLimit *int) (*jsoncompat.Object, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("找不到这个会话的历史记录")
	}
	raw, err = s.restoreRolloutPrefix(threadID, path, raw, -1)
	if err != nil {
		return nil, err
	}
	return History(threadID, meta, raw, turnLimit), nil
}

// SavedRollout identifies a user-facing transcript without parsing its contents.
// A follower can poll its identity while the desktop is disconnected.
type SavedRollout struct {
	store    *SessionStore
	id, path string
	meta     *jsoncompat.Object
	info     os.FileInfo
	terminal bool
}

func (s *SessionStore) SavedRollout(id string) (*SavedRollout, error) {
	meta, path, err := s.historySource(id, false)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("会话记录不是可读取的文件")
	}
	r := &SavedRollout{store: s, id: id, path: path, meta: meta, info: info}
	switch meta.MustGet("originator") {
	case "codex-tui", "codex_exec", "codex_cli_rs":
		r.terminal = true
	case sharedBridgeOriginator:
		r.terminal = meta.MustGet("thread_source") == "user" && s.inTerminalHistory(id)
	case nil, "":
		source := meta.MustGet("source")
		r.terminal = source == "cli" || source == "exec"
	}
	return r, nil
}

func (r *SavedRollout) Unchanged(previous *SavedRollout) bool {
	if previous == nil || r.terminal != previous.terminal || r.path != previous.path || !os.SameFile(r.info, previous.info) ||
		r.info.Size() != previous.info.Size() || !r.info.ModTime().Equal(previous.info.ModTime()) {
		return false
	}
	for _, key := range []string{"name", "title", "cwd", "model", "model_provider", "archived"} {
		if r.meta.MustGet(key) != previous.meta.MustGet(key) {
			return false
		}
	}
	return true
}

func (r *SavedRollout) History() (*jsoncompat.Object, error) {
	return r.store.readRollout(r.id, r.meta, r.path, nil)
}

func (r *SavedRollout) WorkingDirectory() string {
	cwd, _ := r.meta.MustGet("cwd").(string)
	return cwd
}

func (r *SavedRollout) ArchiveState() (archived, supported bool) {
	value, ok := r.meta.Get("archived")
	return jsoncompat.Truthy(value), ok
}

// TerminalCLI identifies the saved client, independently of the app-server
// transport. The shared daemon can record a terminal client with source=vscode.
func (r *SavedRollout) TerminalCLI() bool { return r.terminal }

// The daemon may use the first client's name for every thread. Only the TUI
// writes its input history. Retain session IDs, never the command text.
func (s *SessionStore) inTerminalHistory(id string) bool {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	path := filepath.Join(s.Home, "history.jsonl")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if prev := s.historyInfo; prev != nil && os.SameFile(prev, info) && prev.Size() == info.Size() && prev.ModTime().Equal(info.ModTime()) {
		return s.terminalIDs[id]
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	ids := make(map[string]bool)
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		var row struct {
			ID string `json:"session_id"`
		}
		if json.Unmarshal(line, &row) == nil && row.ID != "" {
			ids[row.ID] = true
		}
		if err == io.EOF {
			s.historyInfo, s.terminalIDs = info, ids
			return ids[id]
		}
		if err != nil {
			return false
		}
	}
}

func (s *SessionStore) historySource(threadID string, allowSubagent bool) (*jsoncompat.Object, string, error) {
	paths, err := s.databasePaths()
	if errors.Is(err, errNoSessionIndex) {
		return s.unindexedRollout(threadID, nil, allowSubagent, err)
	}
	if err != nil {
		return nil, "", err
	}
	var meta *jsoncompat.Object
	for _, path := range paths {
		db, openErr := openSessionDatabase(path)
		if openErr != nil {
			return nil, "", openErr
		}
		meta, err = getThreadRow(db, threadID)
		db.Close()
		if !errors.Is(err, errThreadNotFound) {
			break
		}
	}
	if errors.Is(err, errThreadNotFound) {
		return s.unindexedRollout(threadID, nil, allowSubagent, err)
	}
	if err != nil {
		return nil, "", err
	}
	if !allowSubagent {
		if _, err := userFacingRow(meta); err != nil {
			return nil, "", err
		}
	}
	pathText, _ := meta.MustGet("rollout_path").(string)
	path, err := s.checkedRolloutPath(pathText)
	if errors.Is(err, os.ErrNotExist) {
		return s.unindexedRollout(threadID, meta, allowSubagent, errors.New("找不到这个会话的历史记录"))
	}
	if err != nil {
		return nil, "", err
	}
	return meta, path, nil
}

func (s *SessionStore) checkedRolloutPath(pathText string) (string, error) {
	if pathText == "" {
		return "", os.ErrNotExist
	}
	path, err := filepath.Abs(pathText)
	if err != nil {
		return "", errors.New("会话记录路径无效")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", errors.New("找不到这个会话的历史记录")
	}
	home, err := filepath.Abs(s.Home)
	if err != nil {
		return "", ErrUnavailable
	}
	for _, rootName := range []string{"sessions", "archived_sessions"} {
		root, _ := filepath.EvalSymlinks(filepath.Join(home, rootName))
		if root != "" && withinPath(root, path) {
			return path, nil
		}
	}
	return "", errors.New("会话记录路径不在 Codex 数据目录中")
}

func withinPath(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
