// Package datadir 决定网关的默认数据目录（~/.mobile-bridge），并把旧版默认
// 位置——启动目录（项目根）下的 .local——中的网关数据一次性迁移过去。
package datadir

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
)

// Name 是默认数据目录在用户主目录下的名字。
const Name = ".mobile-bridge"

// Legacy 是旧版默认数据目录，相对启动目录。
const Legacy = ".local"

// Default 返回默认数据目录 ~/.mobile-bridge。
func Default() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, Name), nil
}

// IsDefault 报告 dir 是否就是默认数据目录。
func IsDefault(dir string) bool {
	def, err := Default()
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(dir)
	return err == nil && abs == filepath.Clean(def)
}

// owned 列出网关写在数据目录里的条目（cmd/gateway/main.go 与各存储包）。
// 迁移只搬这些；同目录下的验证产物、旧 Python 版遗留留在原处。config.json
// 不在表内：它最后移动，作为迁移完成的标志。
var owned = []string{
	// 配置与登录
	"desktop.json", "首次登录.txt", "auth-sessions.json", "user-settings.json",
	"conventions.json", "acp-versions.json", "jev.json", "jev-decisions.jsonl", "direct",
	// 会话、发送与附件
	"submissions.json", "creations.json", "created-sessions.json", "forks.json",
	"session-activity.json", "hidden-sessions.json", "hidden-projects.json",
	"context-usage.json", "command-receipts.json", "goal-commands.json",
	"acp-goals.json", "acp-plans.json", "codex-question-replies.json",
	"uploads", "agent-media",
	// 通知
	"notifications.json", "notification-watches.json", "notification-policies.json",
	"notification-outcomes.json", "notification-delivery.json", "notification-completions.json",
	"mobile-events.json", "mobile-push.json", "mobile-push-devices.json", "team-run-notifications.json",
	// 团队
	"teams.json", "team-runs.json", "team-journal.jsonl", "team-inputs.json", "team-inputs.jsonl",
	"team-schedules.json", "team-workspaces.json", "team-artifacts",
	// 账号池、账号切换与隧道
	"pool", "accounts", "cloudflare-status.json", "cloudflared.yml", "tunnel.log", "外网地址.txt",
	// Codex CLI 常驻运行时在网关重启后继续存活；符号链接、启动锁、日志与 pid
	// 一起搬，新网关连回同一个进程，而不是再起一个。
	"codex-cli.sock", "codex-cli.sock.lock", "codex-cli.sock.log", "codex-cli.sock.pid",
}

// ownedPatterns 覆盖按 SSH 连接 ID 命名的文件。
var ownedPatterns = []string{"ssh-status-*.json", "ssh-tunnel-*.log"}

// Result 汇总一次迁移。
type Result struct {
	From, To string
	Moved    []string // 已移入新目录的条目
	Kept     []string // 新目录已有同名条目、留在旧目录未动的条目
	Left     int      // 迁移后旧目录剩下的条目数（验证产物、旧版遗留等）
}

// Migrate 把旧数据目录 from 中的网关数据移到 to。只有 to 尚未初始化（没有
// config.json）且 from 存有网关配置时才迁移，否则返回 nil。to 与 from 互相
// 嵌套时不迁移，免得隔离验证用的 .local/<子目录> 把主网关数据搬走。from
// 仍被运行中的网关使用时返回错误，不从运行中的进程脚下搬文件。config.json
// 最后移动：中途失败后重跑会继续搬剩下的条目。
func Migrate(from, to string) (*Result, error) {
	from, err := filepath.Abs(from)
	if err != nil {
		return nil, err
	}
	to, err = filepath.Abs(to)
	if err != nil {
		return nil, err
	}
	if within(from, to) || within(to, from) {
		return nil, nil
	}
	if _, err := os.Lstat(filepath.Join(to, "config.json")); err == nil {
		return nil, nil
	}
	if !gatewayConfig(filepath.Join(from, "config.json")) {
		return nil, nil
	}
	if pid := runningGateway(from); pid != 0 {
		return nil, fmt.Errorf("旧数据目录 %s 仍被运行中的网关（pid %d）使用，请先停止该网关", from, pid)
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return nil, err
	}
	names, err := ownedEntries(from)
	if err != nil {
		return nil, err
	}
	result := &Result{From: from, To: to}
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(to, name)); err == nil {
			result.Kept = append(result.Kept, name)
			continue
		}
		if err := move(filepath.Join(from, name), filepath.Join(to, name)); err != nil {
			return result, fmt.Errorf("迁移 %s: %w", name, err)
		}
		result.Moved = append(result.Moved, name)
	}
	if _, err := uploads.New(to).Rebase(); err != nil {
		return result, fmt.Errorf("改写附件路径: %w", err)
	}
	if err := move(filepath.Join(from, "config.json"), filepath.Join(to, "config.json")); err != nil {
		return result, fmt.Errorf("迁移 config.json: %w", err)
	}
	result.Moved = append(result.Moved, "config.json")
	if entries, err := os.ReadDir(from); err == nil {
		result.Left = len(entries)
	}
	return result, nil
}

// within 报告 path 是否就是 root 或位于其下。
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gatewayConfig 报告 path 是否是网关生成的 config.json（带 auth 对象），
// 以免把别的工具恰好放在 .local 里的 config.json 当成网关数据。
func gatewayConfig(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	value, err := jsoncompat.Unmarshal(raw)
	root, _ := value.(*jsoncompat.Object)
	if err != nil || root == nil {
		return false
	}
	_, ok := root.MustGet("auth").(*jsoncompat.Object)
	return ok
}

// runningGateway 按 gateway-control.json 记录的 pid 判断 dir 是否仍被网关
// 使用；网关正常退出时会删掉该文件，残留文件里的 pid 已不存在则视为空闲。
func runningGateway(dir string) int {
	raw, err := os.ReadFile(filepath.Join(dir, "gateway-control.json"))
	if err != nil {
		return 0
	}
	value, err := jsoncompat.Unmarshal(raw)
	record, _ := value.(*jsoncompat.Object)
	if err != nil || record == nil {
		return 0
	}
	number, _ := record.MustGet("pid").(json.Number)
	pid, err := strconv.Atoi(number.String())
	if err != nil || pid <= 0 || pid == os.Getpid() || !processAlive(pid) {
		return 0
	}
	return pid
}

func ownedEntries(dir string) ([]string, error) {
	var names []string
	for _, name := range owned {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			names = append(names, name)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		for _, pattern := range ownedPatterns {
			if matched, _ := filepath.Match(pattern, entry.Name()); matched {
				names = append(names, entry.Name())
				break
			}
		}
	}
	return names, nil
}

// move 优先原子改名；跨文件系统时退回复制后删除源。
func move(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyTree(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

// copyTree 复制目录、普通文件与符号链接（保留链接本身）；socket 等运行时
// 文件不复制，由新进程重建。
func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTree(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	case info.Mode().IsRegular():
		return copyFile(src, dst, info.Mode().Perm())
	default:
		return nil
	}
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
