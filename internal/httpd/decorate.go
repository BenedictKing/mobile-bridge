package httpd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/store"
)

// localProjects is the subset of the Codex app's global state
// (<codexHome>/.codex-global-state.json) that AppHosts.decorate matches
// against (bridge/remote.py): local-projects plus thread assignments.
type localProjects struct {
	native      bool                // IDs come from app-server, not the legacy UI's JSON.
	names       map[string]string   // project id -> name
	roots       map[string][]string // project id -> normalized root paths
	assignments map[string]string   // session id -> assigned project id
}

// readGlobalState parses the desktop App's .codex-global-state.json; nil when
// it is missing or unreadable.
func readGlobalState(codexHome string) *jsoncompat.Object {
	if codexHome == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, ".codex-global-state.json"))
	if err != nil {
		return nil
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return nil
	}
	root, _ := value.(*jsoncompat.Object)
	return root
}

func readLocalProjects(codexHome string) *localProjects {
	projects := &localProjects{names: map[string]string{}, roots: map[string][]string{},
		assignments: map[string]string{}}
	root := readGlobalState(codexHome)
	if root == nil {
		applyAppServerProjects(projects, nil, codexHome)
		return projects
	}
	if items, ok := root.MustGet("local-projects").(*jsoncompat.Object); ok {
		for _, id := range items.Keys() {
			entry, _ := items.MustGet(id).(*jsoncompat.Object)
			if entry == nil {
				continue
			}
			name, _ := entry.MustGet("name").(string)
			projects.names[id] = name
			var roots []string
			if list, ok := entry.MustGet("rootPaths").(*jsoncompat.Array); ok {
				for _, item := range list.Items {
					if path, ok := item.(string); ok {
						roots = append(roots, strings.TrimRight(path, "/"))
					}
				}
			}
			projects.roots[id] = roots
		}
	}
	if items, ok := root.MustGet("thread-project-assignments").(*jsoncompat.Object); ok {
		for _, sessionID := range items.Keys() {
			entry, _ := items.MustGet(sessionID).(*jsoncompat.Object)
			if entry == nil {
				continue
			}
			id, _ := entry.MustGet("projectId").(string)
			hostID, _ := entry.MustGet("hostId").(string)
			if id != "" && (hostID == "" || hostID == "local") {
				projects.assignments[sessionID] = id
			}
		}
	}
	applyAppServerProjects(projects, root, codexHome)
	return projects
}

// applyAppServerProjects 让 state_*.sqlite 的 projects/project_roots 取代
// JSON 中已停更的 local-projects（App 里改过项目路径后 JSON 仍是旧值）。
// JSON 里尚未迁移的线程归属按 legacy→app-server id 映射换算，
// sqlite threads.project_id 有值时优先。
func applyAppServerProjects(projects *localProjects, root *jsoncompat.Object, codexHome string) {
	if codexHome == "" {
		return
	}
	rows, assignments, ok := store.NewSessionStore(codexHome).LocalProjects()
	if !ok {
		return
	}
	projects.names = map[string]string{}
	projects.native = true
	projects.roots = map[string][]string{}
	for _, project := range rows {
		projects.names[project.ID] = project.Name
		projects.roots[project.ID] = project.Roots
	}
	legacy := legacyProjectIDs(root)
	remapped := map[string]string{}
	for sessionID, id := range projects.assignments {
		if mapped := legacy[id]; mapped != "" {
			id = mapped
		}
		remapped[sessionID] = id
	}
	for sessionID, id := range assignments {
		remapped[sessionID] = id
	}
	projects.assignments = remapped
}

// legacyProjectIDs flattens the local hosts' legacy→app-server project id map.
func legacyProjectIDs(root *jsoncompat.Object) map[string]string {
	result := map[string]string{}
	if root == nil {
		return result
	}
	hosts, _ := root.MustGet("app-server-project-id-by-legacy-project-id-by-host").(*jsoncompat.Object)
	if hosts == nil {
		return result
	}
	for _, host := range hosts.Keys() {
		mapping, _ := hosts.MustGet(host).(*jsoncompat.Object)
		if mapping == nil || !strings.HasPrefix(host, "local:") {
			continue
		}
		for _, legacyID := range mapping.Keys() {
			if id, _ := mapping.MustGet(legacyID).(string); id != "" {
				result[legacyID] = id
			}
		}
	}
	return result
}

// match mirrors decorate()'s selection: an explicit assignment wins (when the
// project still exists), else the longest root whose normalized form is the
// cwd or a prefix of it.
func (p *localProjects) match(sessionID, cwd string) (string, string, bool) {
	if id := p.assignments[sessionID]; id != "" {
		if _, known := p.names[id]; known {
			roots := p.roots[id]
			root := matchingProjectRoot(roots, strings.TrimRight(cwd, "/"))
			if root == "" && len(roots) == 1 {
				root = roots[0]
			}
			return id, root, true
		}
	}
	return p.rootFor(cwd)
}

// rootFor 额外返回命中的根目录本身，供项目选择器把子目录会话归到项目根。
func (p *localProjects) rootFor(cwd string) (string, string, bool) {
	normalized := strings.TrimRight(cwd, "/")
	best, bestRoot := "", ""
	for id, roots := range p.roots {
		if root := matchingProjectRoot(roots, normalized); len(root) > len(bestRoot) {
			best, bestRoot = id, root
		}
	}
	return best, bestRoot, best != ""
}

func matchingProjectRoot(roots []string, cwd string) string {
	best := ""
	for _, root := range roots {
		if len(root) > len(best) && (cwd == root || strings.HasPrefix(cwd, root+"/")) {
			best = root
		}
	}
	return best
}

// groupIdentity resolves the list-grouping fields (groupKey/groupName): codex
// rows keep their explicit assignment priority, every other agent matches by
// desktop-project root path alone, so sessions working in the same directory
// share one group no matter which agent owns them. Sessions outside every
// root fall back to the normalized working directory.
func groupIdentity(projects *localProjects, sessionID, cwd string, byAssignment bool) (key, name, groupCwd string) {
	groupCwd = strings.TrimRight(cwd, "/")
	if groupCwd == "" && cwd != "" {
		groupCwd = "/"
	}
	projectKey, projectName := strings.TrimRight(cwd, "/"), projectBaseName(cwd)
	if projects != nil {
		var projectID, root string
		var ok bool
		if byAssignment {
			projectID, root, ok = projects.match(sessionID, cwd)
		} else {
			projectID, root, ok = projects.rootFor(cwd)
		}
		if ok {
			projectKey, projectName = projectID, projects.names[projectID]
			groupCwd = root
		}
	}
	if projectKey == "" {
		projectKey = "unassigned"
	}
	if projectName == "" {
		projectName = "未归类"
	}
	return "local|" + projectKey, projectName, groupCwd
}

// codexListTitle uses the saved display name before the first-message title,
// matching Codex history and desktop thread snapshots.
func codexListTitle(row *jsoncompat.Object) string {
	return store.DisplayTitle(row)
}

// decorateCodexRow mirrors AppHosts.decorate for the local codex host:
// hostLabel, projectKey/projectName and the unified recency. Codex 的
// projectKey 与分组身份一致（显式归属优先），groupKey/groupName 供列表
// 分组与其他 Agent 合并到同一组。
func decorateCodexRow(projects *localProjects, row *jsoncompat.Object) {
	row.Set("title", codexListTitle(row))
	row.Delete("first_user_message")
	cwd, _ := row.MustGet("cwd").(string)
	id, _ := row.MustGet("id").(string)
	key, name, groupCwd := groupIdentity(projects, id, cwd, true)
	row.Set("hostLabel", "此电脑")
	row.Set("projectKey", key)
	row.Set("projectName", name)
	row.Set("groupKey", key)
	row.Set("groupName", name)
	row.Set("groupCwd", groupCwd)
	row.Set("recency", recencyOf(row))
}

func projectBaseName(path string) string {
	if runtime.GOOS == "windows" {
		path = strings.ReplaceAll(path, "\\", "/")
	}
	return strings.TrimRight(path, "/")[strings.LastIndex(strings.TrimRight(path, "/"), "/")+1:]
}

// recencyOf folds the store's timestamps into the single recency field the
// list contract exposes: updated_at_ms, else updated_at in seconds, else the
// recency_at pair.
func recencyOf(row *jsoncompat.Object) json.Number {
	for _, field := range []string{"updated_at_ms", "updated_at", "recency_at_ms", "recency_at"} {
		if value, exists := row.Get(field); exists {
			if number, ok := value.(json.Number); ok {
				if parsed, err := number.Int64(); err == nil {
					if strings.HasSuffix(field, "_ms") {
						return jsoncompat.Num(int(parsed))
					}
					return jsoncompat.Num(int(parsed * 1000))
				}
			}
		}
	}
	return jsoncompat.Num(0)
}

// acpRecencyOf reads an ACP session/list row's updatedAt (epoch milliseconds
// or RFC 3339) the way the Python adapter's _recency_ms does, best effort.
func acpRecencyOf(row *jsoncompat.Object) json.Number {
	if value, exists := row.Get("updatedAt"); exists {
		if number, ok := value.(json.Number); ok {
			if parsed, err := number.Int64(); err == nil {
				return jsoncompat.Num(int(parsed))
			}
		}
		if text, ok := value.(string); ok {
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999Z0700"} {
				if parsed, err := time.Parse(layout, text); err == nil {
					return jsoncompat.Num(int(parsed.UnixMilli()))
				}
			}
		}
	}
	return jsoncompat.Num(0)
}

// sortSessionRows mirrors service.py's merge ordering: recency, then id, then
// host, all descending.
func sortSessionRows(items []any) {
	rowAt := func(i int) *jsoncompat.Object {
		row, _ := items[i].(*jsoncompat.Object)
		return row
	}
	numberOf := func(row *jsoncompat.Object) int64 {
		if row == nil {
			return 0
		}
		if number, ok := row.MustGet("recency").(json.Number); ok {
			if parsed, err := number.Int64(); err == nil {
				return parsed
			}
		}
		return 0
	}
	textOf := func(row *jsoncompat.Object, key string) string {
		if row == nil {
			return ""
		}
		value, _ := row.MustGet(key).(string)
		return value
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := rowAt(i), rowAt(j)
		if numberOf(a) != numberOf(b) {
			return numberOf(a) > numberOf(b)
		}
		if textOf(a, "id") != textOf(b, "id") {
			return textOf(a, "id") > textOf(b, "id")
		}
		return textOf(a, "host") > textOf(b, "host")
	})
}
