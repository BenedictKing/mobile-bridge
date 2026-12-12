package httpd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

type creationWorktree struct {
	Base string `json:"base"`
	Cwd  string `json:"cwd,omitempty"`
}

// parseCreationWorktree validates the create request, independently of the
// saved new-chat preference. Omitting worktree (or passing null) opts out.
func parseCreationWorktree(value any) (*creationWorktree, error) {
	if value == nil {
		return nil, nil
	}
	if object, ok := value.(*jsoncompat.Object); ok && object.Len() == 1 {
		if base := stringField(object, "base"); base == "fresh" || base == "head" {
			return &creationWorktree{Base: base}, nil
		}
	}
	return nil, errors.New("worktree 参数无效")
}

func sameCreationWorktree(left, right *creationWorktree) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Base == right.Base
}

var worktreeTitleSeparators = regexp.MustCompile(`[^a-z0-9]+`)

func createSessionWorktree(projectCwd, title, base string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("未找到 Git，无法创建 worktree")
	}
	top, err := gitWorkspaceOutput(projectCwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("所选项目不在 Git 仓库中，无法使用 worktree")
	}
	root := strings.TrimSuffix(top, "\n")
	commit, err := sessionWorktreeCommit(root, base)
	if err != nil {
		return "", err
	}
	if err := excludeSessionWorktrees(root); err != nil {
		return "", fmt.Errorf("无法排除 worktree 目录：%w", err)
	}
	slug := strings.Trim(worktreeTitleSeparators.ReplaceAllString(strings.ToLower(title), "-"), "-")
	slug = strings.TrimRight(slug[:min(len(slug), 24)], "-")
	if slug == "" {
		slug = "task"
	}
	parent := filepath.Join(root, ".agents", "worktrees")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("创建 worktree 失败：%w", err)
	}
	// Reserve our own empty path so failure cleanup cannot touch a competing
	// request's worktree, even when the two chats have the same title.
	path, err := os.MkdirTemp(parent, slug+"-")
	if err != nil {
		return "", fmt.Errorf("创建 worktree 失败：%w", err)
	}
	if _, err := gitWorkspaceOutput(root, "worktree", "add", "-b", "agents/"+filepath.Base(path), path, commit); err != nil {
		return path, fmt.Errorf("创建 worktree 失败：%w", err)
	}
	return path, nil
}

func sessionWorktreeCommit(root, base string) (string, error) {
	if base == "head" {
		commit, err := gitWorkspaceOutput(root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
		if err != nil {
			return "", errors.New("仓库尚无提交，无法基于当前 HEAD 创建 worktree")
		}
		return strings.TrimSpace(commit), nil
	}
	// Use local refs only. In particular, fresh must not include unpushed
	// commits when the last fetched default branch is available.
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master"} {
		if commit, err := gitWorkspaceOutput(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(commit), nil
		}
	}
	return "", errors.New("未找到默认分支，可改用基于当前 HEAD")
}

// A failed add may leave just the empty reservation, or a registered worktree
// (e.g. a post-checkout hook failed). Never force-remove the latter.
func discardSessionWorktree(path string) error {
	if _, err := os.Lstat(filepath.Join(path, ".git")); errors.Is(err, os.ErrNotExist) {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// git worktree remove can discard ignored files even without --force.
	// A failed Agent or a checkout hook may have written real data there.
	status, err := gitWorkspaceOutput(path, "status", "--porcelain", "--untracked-files=all", "--ignored")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("工作区内有未提交的改动或新增文件")
	}
	_, err = gitWorkspaceOutput(path, "worktree", "remove", path)
	return err
}

var sessionWorktreeExcludeMu sync.Mutex

func excludeSessionWorktrees(root string) error {
	common, err := gitWorkspaceOutput(root, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	dir := strings.TrimSuffix(common, "\n")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	info := filepath.Join(dir, "info")
	path := filepath.Join(info, "exclude")

	sessionWorktreeExcludeMu.Lock()
	defer sessionWorktreeExcludeMu.Unlock()
	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	const pattern = "/.agents/worktrees/"
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSuffix(line, "\r") == pattern {
			return nil
		}
	}
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	line := pattern + "\n"
	if len(content) > 0 && content[len(content)-1] != '\n' {
		line = "\n" + line
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(line)
	return errors.Join(writeErr, file.Close())
}
