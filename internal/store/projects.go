package store

import (
	"database/sql"
	"strings"
)

// LocalProject is one desktop project from the app-server tables
// (projects + project_roots). Newer Codex builds migrated projects there and
// stopped updating local-projects in .codex-global-state.json, so a project
// root edited in the App only shows up here.
type LocalProject struct {
	ID    string
	Name  string
	Roots []string // normalized: trailing slashes trimmed
}

// LocalProjects returns the app-server projects plus the per-thread
// threads.project_id assignments. ok=false when this Codex build has no
// project tables or no projects yet, so callers keep the JSON state.
func (s *SessionStore) LocalProjects() (projects []LocalProject, assignments map[string]string, ok bool) {
	db, err := s.open()
	if err != nil {
		return nil, nil, false
	}
	defer db.Close()
	if columns, err := tableColumns(db, "project_roots"); err != nil || !columns["path"] {
		return nil, nil, false
	}
	rows, err := db.Query(`SELECT p.id, p.name, COALESCE(r.path, '') FROM projects p
		LEFT JOIN project_roots r ON r.project_id = p.id
		ORDER BY p.position, p.id, r.position`)
	if err != nil {
		return nil, nil, false
	}
	defer rows.Close()
	index := map[string]int{}
	for rows.Next() {
		var id, name, path string
		if err := rows.Scan(&id, &name, &path); err != nil {
			return nil, nil, false
		}
		i, seen := index[id]
		if !seen {
			i = len(projects)
			index[id] = i
			projects = append(projects, LocalProject{ID: id, Name: name})
		}
		if root := strings.TrimRight(path, "/"); root != "" {
			projects[i].Roots = append(projects[i].Roots, root)
		}
	}
	if rows.Err() != nil || len(projects) == 0 {
		return nil, nil, false
	}
	assignments = map[string]string{}
	if columns, err := tableColumns(db, "threads"); err == nil && columns["project_id"] {
		threadRows, err := db.Query(`SELECT id, project_id FROM threads WHERE project_id IS NOT NULL AND project_id != ''`)
		if err == nil {
			defer threadRows.Close()
			for threadRows.Next() {
				var threadID, projectID string
				if threadRows.Scan(&threadID, &projectID) == nil {
					assignments[threadID] = projectID
				}
			}
		}
	}
	return projects, assignments, true
}

// LatestUserThreadCreated returns, per requested cwd, the newest creation time
// (ms) of a user-facing thread that already holds a user message. Schemas
// without creation or first-message columns report nothing.
func (s *SessionStore) LatestUserThreadCreated(cwds []string) map[string]int64 {
	if len(cwds) == 0 {
		return nil
	}
	db, err := s.open()
	if err != nil {
		return nil
	}
	defer db.Close()
	columns, err := tableColumns(db, "threads")
	if err != nil || !columns["cwd"] || !columns["first_user_message"] {
		return nil
	}
	created := ""
	switch {
	case columns["created_at_ms"] && columns["created_at"]:
		created = "COALESCE(created_at_ms, created_at * 1000)"
	case columns["created_at_ms"]:
		created = "created_at_ms"
	case columns["created_at"]:
		created = "created_at * 1000"
	default:
		return nil
	}
	where := []string{"COALESCE(first_user_message, '') != ''", "cwd IN (?" + strings.Repeat(",?", len(cwds)-1) + ")"}
	args := make([]any, 0, len(cwds))
	for _, cwd := range cwds {
		args = append(args, cwd)
	}
	if columns["thread_source"] {
		where = append(where, "COALESCE(thread_source, '') != 'subagent'")
	}
	if columns["source"] {
		where = append(where, "COALESCE(source, '') NOT LIKE '%\"subagent\"%'")
	}
	rows, err := db.Query("SELECT cwd, MAX("+created+") FROM threads WHERE "+strings.Join(where, " AND ")+" GROUP BY cwd", args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	latest := map[string]int64{}
	for rows.Next() {
		var cwd string
		var at sql.NullInt64
		if rows.Scan(&cwd, &at) == nil && at.Valid {
			latest[cwd] = at.Int64
		}
	}
	return latest
}
