package httpd

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/usersettings"
	"github.com/google/uuid"
)

func sessionWorktreeGit(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	out, err := gitWorkspaceOutput(cwd, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func newSessionWorktreeRepo(t *testing.T, branch string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir := t.TempDir()
	runGitTestCommand(t, dir, "init", "-q", "-b", branch)
	root := sessionWorktreeGit(t, dir, "rev-parse", "--show-toplevel")
	runGitTestCommand(t, root, "config", "user.email", "worktree@example.test")
	runGitTestCommand(t, root, "config", "user.name", "Worktree Test")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("committed"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCommand(t, root, "add", "tracked.txt")
	runGitTestCommand(t, root, "commit", "-qm", "base")
	return root
}

func TestSessionsCreateWorktreeUsesSelectedCommitAndReplays(t *testing.T) {
	if !codex.CLISupported() {
		t.Skip("Codex CLI routing is not supported on this platform")
	}
	repo := newSessionWorktreeRepo(t, "main")
	fresh := sessionWorktreeGit(t, repo, "rev-parse", "HEAD")
	runGitTestCommand(t, repo, "update-ref", "refs/remotes/origin/trunk", fresh)
	runGitTestCommand(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	runGitTestCommand(t, repo, "commit", "--allow-empty", "-qm", "unpushed")
	head := sessionWorktreeGit(t, repo, "rev-parse", "HEAD")
	runGitTestCommand(t, repo, "update-ref", "refs/remotes/origin/main", head)
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCommand(t, repo, "add", "tracked.txt")
	subdir := filepath.Join(repo, "untracked")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "draft"), []byte("draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	status := sessionWorktreeGit(t, repo, "status", "--short", "--untracked-files=all")

	dataDir, home := t.TempDir(), t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(home, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY, rollout_path TEXT NOT NULL, created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL, source TEXT NOT NULL, originator TEXT,
		model_provider TEXT NOT NULL, cwd TEXT NOT NULL, title TEXT NOT NULL, name TEXT,
		sandbox_policy TEXT NOT NULL, approval_mode TEXT NOT NULL
	)`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
	server, token, csrf := newFeatureServer(t, dataDir)
	ledgerPath := filepath.Join(dataDir, "creations.json")
	server.Creations = mustLoadCreations(t, ledgerPath)
	server.CodexHome, server.Store = home, store.NewSessionStore(home)
	server.UserSettings = usersettings.New(filepath.Join(dataDir, "user-settings.json"))
	server.Codex = codex.New(home, filepath.Join(home, "no-desktop.sock"))
	server.Codex.Executable = filepath.Join(home, "codex-must-not-start")
	t.Cleanup(func() { server.Codex.Close() })
	create := func(id, cwd, option string) (int, string, string) {
		body := fmt.Sprintf(`{"id":%q,"agent":"codex","execution":"cli","title":"Test chat","project":%q,"cwd":%q%s}`, id, subdir, cwd, option)
		response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions", body)
		result := decodeBody(t, response)
		return response.Code, stringField(result, "id"), stringField(result, "cwd")
	}
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("# keep this line"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(repo, ".agents", "worktrees")
	for _, test := range []struct{ base, commit string }{{"fresh", fresh}, {"head", head}} {
		requestID, option := uuid.NewString(), fmt.Sprintf(`,"worktree":{"base":%q}`, test.base)
		code, id, cwd := create(requestID, subdir, option)
		if code != http.StatusOK || id == "" || filepath.Dir(cwd) != parent {
			t.Fatalf("%s created %d id=%q cwd=%q", test.base, code, id, cwd)
		}
		if got := sessionWorktreeGit(t, cwd, "rev-parse", "HEAD"); got != test.commit {
			t.Fatalf("%s commit=%s, want %s", test.base, got, test.commit)
		}
		if got := sessionWorktreeGit(t, cwd, "branch", "--show-current"); got != "agents/"+filepath.Base(cwd) {
			t.Fatalf("worktree branch = %s", got)
		}
		if files := sessionWorktreeGit(t, cwd, "status", "--short", "--untracked-files=all"); files != "" {
			t.Fatalf("new worktree contains uncommitted files: %s", files)
		}
		row, err := server.Store.Get(id)
		if err != nil || row == nil || stringField(row, "cwd") != cwd {
			t.Fatalf("Codex store did not use worktree %q: %v, %v", cwd, row, err)
		}
		server.Creations = mustLoadCreations(t, ledgerPath)
		entry := server.Creations.lookup(requestID)
		if entry.ProjectCwd != subdir || entry.Worktree.Base != test.base || entry.sessionCwd() != cwd {
			t.Fatalf("reloaded record lost the project, base or runtime cwd: %+v", entry)
		}
		code, replayID, replayCwd := create(requestID, subdir, option)
		if code != http.StatusOK || replayID != id || replayCwd != cwd {
			t.Fatalf("replay = %d %q %q, want %q %q", code, replayID, replayCwd, id, cwd)
		}
		otherBase := "head"
		if test.base == otherBase {
			otherBase = "fresh"
		}
		for _, change := range []struct{ cwd, option string }{{subdir, ""}, {repo, option}, {subdir, fmt.Sprintf(`,"worktree":{"base":%q}`, otherBase)}} {
			if code, _, _ := create(requestID, change.cwd, change.option); code != http.StatusBadRequest {
				t.Fatalf("changed request was accepted: %+v -> %d", change, code)
			}
		}
	}
	raw, err := os.ReadFile(exclude)
	if err != nil || string(raw) != "# keep this line\n/.agents/worktrees/\n" {
		t.Fatalf("exclude should preserve existing lines and add one pattern: %q, %v", raw, err)
	}
	if got := sessionWorktreeGit(t, repo, "status", "--short", "--untracked-files=all"); got != status {
		t.Fatalf("source checkout changed:\n%s\nwant:\n%s", got, status)
	}
	prefs := featureRequest(server, token, csrf, http.MethodPost, "/api/user-settings", `{"newChatWorktree":{"enabled":true,"base":"head"}}`)
	if prefs.Code != http.StatusOK {
		t.Fatal(prefs.Body.String())
	}
	if code, _, cwd := create(uuid.NewString(), subdir, ""); code != http.StatusOK || cwd != subdir {
		t.Fatalf("saved preference must not opt API callers into a worktree: %d %q", code, cwd)
	}
	if paths, err := os.ReadDir(parent); err != nil || len(paths) != 2 {
		t.Fatalf("new worktrees after replays and opt-out = %v, %v", paths, err)
	}
}

func TestSessionsCreateWorktreeRollsBackOnlyCleanACPFailure(t *testing.T) {
	env := newTeamTestEnv(t, "queued", true)
	repo := newSessionWorktreeRepo(t, "main")
	requestID := uuid.NewString()
	payload := fmt.Sprintf(`{"id":%q,"title":"ACP worktree","cwd":%q,"agent":"kimi","worktree":{"base":"fresh"}}`, requestID, repo)
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("/draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, dirty := range []bool{false, true} {
		var path string
		env.manager.Prepare = func() error {
			path = env.server.Creations.lookup(requestID).Worktree.Cwd
			if dirty {
				if err := os.WriteFile(filepath.Join(path, "draft"), []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return errors.New("Agent 未启动")
		}
		response := env.request(http.MethodPost, "/api/sessions", payload)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "Agent 未启动") ||
			env.server.Creations.lookup(requestID) != nil {
			t.Fatalf("definite failure must release its claim: %d %s", response.Code, response.Body.String())
		}
		if dirty {
			if raw, err := os.ReadFile(filepath.Join(path, "draft")); err != nil || string(raw) != "keep" ||
				!strings.Contains(response.Body.String(), path) {
				t.Fatalf("dirty worktree was not kept/reported: %q %v; %s", raw, err, response.Body.String())
			}
		} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("clean worktree was not removed: %s %v", path, err)
		}
	}
	env.manager.Prepare = nil
	response := env.request(http.MethodPost, "/api/sessions", payload)
	body := decodeBody(t, response)
	cwd := stringField(body, "cwd")
	session := env.manager.Get(stringField(body, "id"))
	if response.Code != http.StatusOK || filepath.Dir(cwd) != filepath.Join(repo, ".agents", "worktrees") ||
		session == nil || session.Cwd != cwd {
		t.Fatalf("ACP retry did not use the worktree: %d %s", response.Code, response.Body.String())
	}
}

func TestSessionsCreateWorktreeRejectsInvalidInputBeforeCreating(t *testing.T) {
	server, token, csrf, _ := newRemoteServer(t)
	server.Codex = codex.New(server.CodexHome, filepath.Join(server.CodexHome, "no-desktop.sock"))
	t.Cleanup(server.Codex.Close)
	server.Creations = mustLoadCreations(t, filepath.Join(t.TempDir(), "creations.json"))
	nonGit, noDefault := t.TempDir(), newSessionWorktreeRepo(t, "topic")
	for _, test := range []struct {
		project, cwd, option, reason string
		code                         int
	}{
		{nonGit, nonGit, `{"base":"bogus"}`, "worktree 参数无效", http.StatusBadRequest},
		{nonGit, nonGit, `{"base":"head","enabled":true}`, "worktree 参数无效", http.StatusBadRequest},
		{nonGit, nonGit, `"head"`, "worktree 参数无效", http.StatusBadRequest},
		{"ssh-dev|p-app", nonGit, `{"base":"head"}`, "SSH 项目暂不支持", http.StatusConflict},
		{nonGit, nonGit, `{"base":"head"}`, "所选项目不在 Git 仓库中", http.StatusConflict},
		{noDefault, noDefault, `{"base":"fresh"}`, "未找到默认分支", http.StatusConflict},
	} {
		id := uuid.NewString()
		body := fmt.Sprintf(`{"id":%q,"title":"Try worktree","agent":"codex","project":%q,"cwd":%q,"worktree":%s}`, id, test.project, test.cwd, test.option)
		response := featureRequest(server, token, csrf, http.MethodPost, "/api/sessions", body)
		if response.Code != test.code || !strings.Contains(response.Body.String(), test.reason) || server.Creations.lookup(id) != nil {
			t.Fatalf("worktree %s for %s: %d %s", test.option, test.project, response.Code, response.Body.String())
		}
		if _, err := os.Stat(filepath.Join(test.cwd, ".agents", "worktrees")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rejected request created a directory: %v", err)
		}
	}
}
