package datadir

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/google/uuid"
)

const gatewayConfigJSON = `{"auth": {"mode": "password", "username": "admin"}, "origins": []}`

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// 网关条目（含按 ID 命名的 SSH 文件、目录与附件）移入新目录并改写附件路径，
// 验证产物与旧版遗留留在原处。
func TestMigrateMovesGatewayDataAndLeavesTheRest(t *testing.T) {
	parent := t.TempDir()
	from, to := filepath.Join(parent, "repo", ".local"), filepath.Join(parent, "home", Name)
	write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
	write(t, filepath.Join(from, "submissions.json"), "{}")
	write(t, filepath.Join(from, "pool", "settings.json"), "{}")
	write(t, filepath.Join(from, "ssh-status-nas.json"), "{}")
	write(t, filepath.Join(from, "frontend-validation-20261110", "shot.png"), "png")
	write(t, filepath.Join(from, "goal-go-tests.log"), "ok")
	write(t, filepath.Join(from, "hidden-projects.json.bak"), "{}")
	id := uuid.NewString()
	if _, err := uploads.New(from).Put("thread-1", id, "a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}

	result, err := Migrate(from, to)
	if err != nil || result == nil {
		t.Fatalf("migrate: %v %v", result, err)
	}
	for _, name := range []string{"config.json", "submissions.json", "pool", "ssh-status-nas.json", "uploads"} {
		if !exists(filepath.Join(to, name)) || exists(filepath.Join(from, name)) {
			t.Fatalf("%s should move to the new directory", name)
		}
	}
	if last := result.Moved[len(result.Moved)-1]; last != "config.json" {
		t.Fatalf("config.json must move last, got order %v", result.Moved)
	}
	for _, name := range []string{"frontend-validation-20261110", "goal-go-tests.log", "hidden-projects.json.bak"} {
		if !exists(filepath.Join(from, name)) || exists(filepath.Join(to, name)) {
			t.Fatalf("%s is not gateway data and should stay behind", name)
		}
	}
	if result.Left != 3 {
		t.Fatalf("left = %d, want 3", result.Left)
	}
	row, err := uploads.New(to).Get("thread-1", id)
	if err != nil {
		t.Fatalf("attachment after migration: %v", err)
	}
	if path, _ := row.MustGet("localPath").(string); !strings.HasPrefix(path, to+string(filepath.Separator)) {
		t.Fatalf("localPath not rebased: %s", path)
	}
	if again, err := Migrate(from, to); again != nil || err != nil {
		t.Fatalf("second run should be a no-op: %v %v", again, err)
	}
}

// Codex CLI 常驻运行时的符号链接按链接本身移动，目标不变。
func TestMigrateMovesSocketSymlinkAsLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs extra privileges on Windows")
	}
	parent := t.TempDir()
	from, to := filepath.Join(parent, "old"), filepath.Join(parent, "new")
	write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
	target := filepath.Join(parent, "daemon.sock")
	if err := os.Symlink(target, filepath.Join(from, "codex-cli.sock")); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(from, to); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(to, "codex-cli.sock")); err != nil || link != target {
		t.Fatalf("symlink should move as a link: %q %v", link, err)
	}
}

func TestMigrateSkips(t *testing.T) {
	t.Run("新目录已初始化", func(t *testing.T) {
		parent := t.TempDir()
		from, to := filepath.Join(parent, "old"), filepath.Join(parent, "new")
		write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
		write(t, filepath.Join(to, "config.json"), gatewayConfigJSON)
		if result, err := Migrate(from, to); result != nil || err != nil {
			t.Fatalf("%v %v", result, err)
		}
		if !exists(filepath.Join(from, "config.json")) {
			t.Fatal("legacy config must stay when the new directory is initialized")
		}
	})
	t.Run("旧目录不是网关数据", func(t *testing.T) {
		parent := t.TempDir()
		from, to := filepath.Join(parent, "old"), filepath.Join(parent, "new")
		write(t, filepath.Join(from, "config.json"), `{"theme": "dark"}`)
		write(t, filepath.Join(from, "pool", "x"), "x")
		if result, err := Migrate(from, to); result != nil || err != nil {
			t.Fatalf("%v %v", result, err)
		}
		if exists(to) {
			t.Fatal("nothing should be created for a foreign config.json")
		}
	})
	t.Run("目标在旧目录内", func(t *testing.T) {
		from := t.TempDir()
		write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
		write(t, filepath.Join(from, "submissions.json"), "{}")
		if result, err := Migrate(from, filepath.Join(from, "swarm-qa")); result != nil || err != nil {
			t.Fatalf("%v %v", result, err)
		}
		if !exists(filepath.Join(from, "submissions.json")) {
			t.Fatal("an isolated sub-directory must never pull the main data")
		}
	})
}

// gateway-control.json 指向存活进程时拒绝迁移，残留的已退出 pid 不阻塞。
func TestMigrateRefusesWhileLegacyGatewayRuns(t *testing.T) {
	parent := t.TempDir()
	from, to := filepath.Join(parent, "old"), filepath.Join(parent, "new")
	write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
	write(t, filepath.Join(from, "gateway-control.json"), `{"pid": `+strconv.Itoa(os.Getppid())+`, "token": "t"}`)
	if result, err := Migrate(from, to); err == nil || result != nil {
		t.Fatalf("live gateway must block migration: %v %v", result, err)
	}
	if !exists(filepath.Join(from, "config.json")) {
		t.Fatal("refused migration must not move anything")
	}

	exited := exec.Command(os.Args[0], "-test.run=^$")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(from, "gateway-control.json"), `{"pid": `+strconv.Itoa(exited.Process.Pid)+`, "token": "t"}`)
	if result, err := Migrate(from, to); err != nil || result == nil {
		t.Fatalf("stale control record should not block: %v %v", result, err)
	}
}

// 中途失败后重跑：已搬走的条目不再出现，新目录里已有的同名条目原样保留。
func TestMigrateResumesAfterPartialRun(t *testing.T) {
	parent := t.TempDir()
	from, to := filepath.Join(parent, "old"), filepath.Join(parent, "new")
	write(t, filepath.Join(from, "config.json"), gatewayConfigJSON)
	write(t, filepath.Join(from, "teams.json"), `{"old": true}`)
	write(t, filepath.Join(from, "team-runs.json"), "{}")
	write(t, filepath.Join(to, "teams.json"), `{"new": true}`)
	result, err := Migrate(from, to)
	if err != nil || result == nil {
		t.Fatalf("%v %v", result, err)
	}
	if !slices.Equal(result.Kept, []string{"teams.json"}) || !exists(filepath.Join(to, "team-runs.json")) {
		t.Fatalf("kept=%v moved=%v", result.Kept, result.Moved)
	}
	if raw, _ := os.ReadFile(filepath.Join(to, "teams.json")); string(raw) != `{"new": true}` {
		t.Fatalf("existing target overwritten: %s", raw)
	}
}

func TestCopyTreeFallbackKeepsStructure(t *testing.T) {
	parent := t.TempDir()
	src, dst := filepath.Join(parent, "src"), filepath.Join(parent, "dst")
	write(t, filepath.Join(src, "a", "b.json"), "b")
	write(t, filepath.Join(src, "c.txt"), "c")
	if err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{filepath.Join("a", "b.json"): "b", "c.txt": "c"} {
		if raw, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(raw) != want {
			t.Fatalf("%s: %q %v", name, raw, err)
		}
	}
}

func TestDefaultIsUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := Default()
	if err != nil || dir != filepath.Join(home, Name) {
		t.Fatalf("%s %v", dir, err)
	}
	if !IsDefault(dir) || IsDefault(filepath.Join(home, Legacy)) {
		t.Fatal("IsDefault mismatch")
	}
}
