package acpagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ManagedWrapper installs an npm ACP wrapper into a fixed prefix the gateway
// owns instead of launching it through `npx -y`. npx keeps the wrapper (and
// the ~400MB native Claude binary it bundles) under ~/.npm/_npx/<hash>: cache
// cleaners delete that directory and the next npx run reinstalls it in place
// while live agents still spawn binaries from it, so a half-written file
// fails with EBADMACHO ("spawn Unknown system error -88"). The fixed prefix
// is only ever replaced by renaming a complete staging install into place.
//
// Which version lives there follows the gateway's version config (see
// versions.go): a dist-tag such as latest is re-resolved by Sync at gateway
// start, an exact version pins it, manual leaves an existing install alone.
type ManagedWrapper struct {
	root       string
	npmPackage string
	binary     string
	mu         sync.Mutex // serializes installs; Ensure waits for a running Sync

	statusMu  sync.Mutex // guards spec/status; never held across npm runs
	spec      string
	configErr string // 配置项不可用时的说明；非空时不自动更新且状态保持 failed
	status    WrapperStatus
}

// WrapperStatus is what the phone and the log show about one managed wrapper.
type WrapperStatus struct {
	Package   string `json:"package"`
	Wanted    string `json:"wanted"`              // 配置值：latest / 0.118.1 / manual
	Installed string `json:"installed,omitempty"` // 当前安装的版本
	Target    string `json:"target,omitempty"`    // 本次解析出的目标版本
	// State: pending（尚未检查）、checking、ready、failed。failed 时 Installed
	// 非空表示旧版本仍可用。
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// installTimeout bounds one npm install; the claude wrapper's first download
// measured ~130s, so this leaves room for slow networks.
const installTimeout = 10 * time.Minute

// resolveTimeout bounds `npm view` when resolving a dist-tag at startup.
const resolveTimeout = 60 * time.Second

// staleStagingAge is how old an abandoned staging/backup directory must be
// before an install sweeps it; younger ones may belong to a concurrent install.
const staleStagingAge = time.Hour

// managedRoot is where the gateway installs npm-distributed ACP wrappers.
func managedRoot(home string) string {
	return filepath.Join(home, ".local", "share", "mobile-bridge", "acp")
}

func newManagedWrapper(home, npmPackage, binary string) *ManagedWrapper {
	return &ManagedWrapper{root: managedRoot(home), npmPackage: npmPackage, binary: binary,
		spec: DefaultVersionSpec, status: WrapperStatus{Package: npmPackage, Wanted: DefaultVersionSpec, State: "pending"}}
}

// Package is the npm package name the wrapper installs.
func (w *ManagedWrapper) Package() string { return w.npmPackage }

// dir maps "@scope/name" to a flat directory name under the root.
func (w *ManagedWrapper) dir() string {
	name := strings.ReplaceAll(strings.TrimPrefix(w.npmPackage, "@"), "/", "__")
	return filepath.Join(w.root, name)
}

func binPath(prefix, binary string) string {
	if runtime.GOOS == "windows" {
		binary += ".cmd"
	}
	return filepath.Join(prefix, "node_modules", ".bin", binary)
}

// Executable is the fixed launch path, valid once Ensure succeeded.
func (w *ManagedWrapper) Executable() string { return binPath(w.dir(), w.binary) }

func installedAt(path string) bool {
	if runtime.GOOS == "windows" {
		info, err := os.Stat(path) // npm's .cmd shim has no PE header
		return err == nil && info.Mode().IsRegular()
	}
	return executableFile(path)
}

func (w *ManagedWrapper) installed() bool { return installedAt(w.Executable()) }

// InstalledVersion reads the version of the package in the fixed prefix;
// empty when it is not installed or the manifest is unreadable.
func (w *ManagedWrapper) InstalledVersion() string {
	return packageVersion(w.dir(), w.npmPackage)
}

func packageVersion(prefix, npmPackage string) string {
	raw, err := os.ReadFile(filepath.Join(prefix, "node_modules", filepath.FromSlash(npmPackage), "package.json"))
	if err != nil {
		return ""
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &manifest) != nil {
		return ""
	}
	return manifest.Version
}

// SetSpec records the configured version spec (already validated). Call it
// before the first Ensure/Sync.
func (w *ManagedWrapper) SetSpec(spec string) {
	w.statusMu.Lock()
	defer w.statusMu.Unlock()
	w.spec = spec
	w.status.Wanted = spec
}

// SetConfigError marks the wrapper as not auto-updated because its config
// entry is unusable; Sync then only installs a missing wrapper.
func (w *ManagedWrapper) SetConfigError(message string) {
	w.statusMu.Lock()
	defer w.statusMu.Unlock()
	w.spec = ManualVersionSpec
	w.configErr = message
	w.status.Wanted = ManualVersionSpec
	w.status.State = "failed"
	w.status.Message = message
}

func (w *ManagedWrapper) hasConfigError() bool {
	w.statusMu.Lock()
	defer w.statusMu.Unlock()
	return w.configErr != ""
}

func (w *ManagedWrapper) currentSpec() string {
	w.statusMu.Lock()
	defer w.statusMu.Unlock()
	return w.spec
}

// Status returns a copy of the latest status with the installed version
// read fresh from disk.
func (w *ManagedWrapper) Status() WrapperStatus {
	w.statusMu.Lock()
	status := w.status
	w.statusMu.Unlock()
	status.Installed = w.InstalledVersion()
	return status
}

func (w *ManagedWrapper) setStatus(state, target, message string) WrapperStatus {
	w.statusMu.Lock()
	if w.configErr != "" {
		// 配置错误优先展示，直到修好配置并重启网关。
		state = "failed"
		if message == "" || message == w.configErr {
			message = w.configErr
		} else {
			message = w.configErr + "；" + message
		}
	}
	w.status.State = state
	w.status.Target = target
	w.status.Message = message
	status := w.status
	w.statusMu.Unlock()
	status.Installed = w.InstalledVersion()
	return status
}

// Ensure installs the wrapper when it is missing (first launch, or a cleaner
// removed it); otherwise it is a single stat. Upgrades happen only in Sync at
// gateway start; Ensure waits for a running Sync because both hold mu.
func (w *ManagedWrapper) Ensure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.installed() {
		return nil
	}
	spec := w.currentSpec()
	if spec == ManualVersionSpec {
		spec = DefaultVersionSpec
	}
	if err := w.installLocked(spec); err != nil {
		w.setStatus("failed", "", err.Error())
		return err
	}
	w.setStatus("ready", "", "已安装 "+w.InstalledVersion())
	return nil
}

// Sync brings the install in line with the configured spec: manual only
// installs a missing wrapper, an exact version is installed when it differs
// (downgrades included), a dist-tag is resolved through `npm view` first. An
// install that lacks its native binary package is reinstalled even when the
// version already matches; manual keeps its version then. A failed check or
// install keeps the previous install and says so.
func (w *ManagedWrapper) Sync() WrapperStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	spec := w.currentSpec()
	installed := w.InstalledVersion()
	if !w.installed() {
		installed = ""
	}
	missing, keeping := "", ""
	if installed != "" {
		keeping = "继续使用 " + installed
		if missing = missingPlatformPackage(w.dir()); missing != "" {
			keeping = fmt.Sprintf("当前安装的 %s 不完整（缺少 %s），聊天可能无法连接", installed, missing)
		}
	}
	if spec == ManualVersionSpec {
		if installed != "" && missing == "" {
			message := "手动管理，不自动更新"
			if w.hasConfigError() {
				message = keeping
			}
			return w.setStatus("ready", installed, message)
		}
		spec = DefaultVersionSpec
		if installed != "" {
			spec = installed
		}
	}
	w.setStatus("checking", "", "")
	target := spec
	if !exactVersion(spec) {
		resolved, err := w.resolve(spec)
		if err != nil {
			message := fmt.Sprintf("查询 %s@%s 失败：%v", w.npmPackage, spec, err)
			if installed != "" {
				message += "；" + keeping
			}
			return w.setStatus("failed", "", message)
		}
		target = resolved
	}
	if installed == target && missing == "" {
		return w.setStatus("ready", target, "")
	}
	if err := w.installLocked(target); err != nil {
		message := err.Error()
		if installed != "" {
			action := "升级到"
			if installed == target {
				action = "重装"
			}
			message = fmt.Sprintf("%s %s 失败，%s：%v", action, target, keeping, err)
		}
		return w.setStatus("failed", target, message)
	}
	if installed == "" {
		return w.setStatus("ready", target, "已安装 "+target)
	}
	if installed == target {
		return w.setStatus("ready", target, fmt.Sprintf("已重装 %s，补齐缺少的 %s", target, missing))
	}
	return w.setStatus("ready", target, fmt.Sprintf("已从 %s 切换到 %s", installed, target))
}

// resolve asks npm which version a dist-tag currently points to.
func (w *ManagedWrapper) resolve(tag string) (string, error) {
	npm, err := exec.LookPath("npm")
	if err != nil {
		return "", errors.New("未找到 npm")
	}
	ctx, cancel := context.WithTimeout(context.Background(), resolveTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, npm, "view", w.npmPackage+"@"+tag, "version",
		"--loglevel=error").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v %s", err, tail(string(output), 300))
	}
	lines := strings.Fields(strings.TrimSpace(string(output)))
	if len(lines) == 0 {
		return "", fmt.Errorf("npm 没有返回 %s 对应的版本", tag)
	}
	version := strings.Trim(lines[len(lines)-1], `"'`)
	if !exactVersion(version) {
		return "", fmt.Errorf("npm 返回了无法识别的版本：%s", tail(string(output), 200))
	}
	return version, nil
}

// installLocked installs npmPackage@spec into a staging prefix and renames it
// over the fixed prefix. The caller holds mu.
func (w *ManagedWrapper) installLocked(spec string) error {
	npm, err := exec.LookPath("npm")
	if err != nil {
		return fmt.Errorf("未找到 npm，无法安装 %s", w.npmPackage)
	}
	if err := os.MkdirAll(w.root, 0o755); err != nil {
		return err
	}
	w.sweepStale()
	staging, err := os.MkdirTemp(w.root, ".install-")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), installTimeout)
	defer cancel()
	// --include=optional overrides an omit=optional in the user's npm config,
	// which would leave out the native binary package.
	output, err := exec.CommandContext(ctx, npm, "install", "--prefix", staging, "--include=optional",
		"--no-audit", "--no-fund", "--loglevel=error", w.npmPackage+"@"+spec).CombinedOutput()
	if err == nil && !installedAt(binPath(staging, w.binary)) {
		err = errors.New("安装结果缺少可执行入口")
	}
	if err == nil {
		if missing := missingPlatformPackage(staging); missing != "" {
			err = fmt.Errorf("缺少本机平台的二进制包 %s，npm 没有报错，通常是下载中断", missing)
		}
	}
	if err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("安装 %s@%s 失败：%v %s", w.npmPackage, spec, err, tail(string(output), 500))
	}
	target := w.dir()
	backup := ""
	if _, statErr := os.Lstat(target); statErr == nil {
		backup = target + ".old-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if err := os.Rename(target, backup); err != nil {
			_ = os.RemoveAll(staging)
			return err
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		_ = os.RemoveAll(staging)
		return err
	}
	if backup != "" {
		// Live agents resolve binaries through target's path, which now holds
		// the complete new install; the renamed backup is no longer referenced.
		_ = os.RemoveAll(backup)
	}
	return nil
}

// sweepStale removes staging/backup directories left by a crashed install.
func (w *ManagedWrapper) sweepStale() {
	entries, err := os.ReadDir(w.root)
	if err != nil {
		return
	}
	base := filepath.Base(w.dir())
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".install-") && !strings.HasPrefix(name, base+".old-") {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > staleStagingAge {
			_ = os.RemoveAll(filepath.Join(w.root, name))
		}
	}
}

func tail(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) > limit {
		text = "…" + text[len(text)-limit:]
	}
	return text
}
