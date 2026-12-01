package acpagents

import (
	"context"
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

// managedWrapper installs an npm ACP wrapper into a fixed prefix the gateway
// owns instead of launching it through `npx -y`. npx keeps the wrapper (and
// the ~400MB native Claude binary it bundles) under ~/.npm/_npx/<hash>: cache
// cleaners delete that directory and the next npx run reinstalls it in place
// while live agents still spawn binaries from it, so a half-written file
// fails with EBADMACHO ("spawn Unknown system error -88"). The fixed prefix
// is only ever replaced by renaming a complete staging install into place.
type managedWrapper struct {
	root       string
	npmPackage string
	binary     string
	mu         sync.Mutex
}

// installTimeout bounds one npm install; the claude wrapper's first download
// measured ~130s, so this leaves room for slow networks.
const installTimeout = 10 * time.Minute

// staleStagingAge is how old an abandoned staging/backup directory must be
// before an install sweeps it; younger ones may belong to a concurrent install.
const staleStagingAge = time.Hour

// managedRoot is where the gateway installs npm-distributed ACP wrappers.
func managedRoot(home string) string {
	return filepath.Join(home, ".local", "share", "mobile-bridge", "acp")
}

func newManagedWrapper(home, npmPackage, binary string) *managedWrapper {
	return &managedWrapper{root: managedRoot(home), npmPackage: npmPackage, binary: binary}
}

// dir maps "@scope/name" to a flat directory name under the root.
func (w *managedWrapper) dir() string {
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
func (w *managedWrapper) Executable() string { return binPath(w.dir(), w.binary) }

func installedAt(path string) bool {
	if runtime.GOOS == "windows" {
		info, err := os.Stat(path) // npm's .cmd shim has no PE header
		return err == nil && info.Mode().IsRegular()
	}
	return executableFile(path)
}

func (w *managedWrapper) installed() bool { return installedAt(w.Executable()) }

// Ensure installs the wrapper when it is missing (first launch, or a cleaner
// removed it); otherwise it is a single stat. There is no auto-update, same as
// npx's cache: to upgrade, stop the gateway and delete Executable's prefix.
func (w *managedWrapper) Ensure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.installed() {
		return nil
	}
	return w.installLocked()
}

func (w *managedWrapper) installLocked() error {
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
	output, err := exec.CommandContext(ctx, npm, "install", "--prefix", staging,
		"--no-audit", "--no-fund", "--loglevel=error", w.npmPackage).CombinedOutput()
	if err == nil && !installedAt(binPath(staging, w.binary)) {
		err = errors.New("安装结果缺少可执行入口")
	}
	if err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("安装 %s 失败：%v %s", w.npmPackage, err, tail(string(output), 500))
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
func (w *managedWrapper) sweepStale() {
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
