package acpagents

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeNpm puts an `npm` on PATH that records each run and, unless fail is
// set, lays out node_modules/.bin/<binary> and the package manifest with the
// requested version under the --prefix it was given. `npm view` answers with
// the content of <bin>/latest (0.2.0 unless a test rewrites it). The package
// has a native binary package for this machine; with <bin>/drops-native present
// the install leaves it out and still exits 0, as npm does on a failed download.
func fakeNpm(t *testing.T, binary string, fail bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script npm stub")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "runs.log")
	exit := "0"
	if fail {
		exit = "1"
	}
	script := `#!/bin/sh
echo "$@" >> "` + log + `"
[ ` + exit + ` = 0 ] || { echo "npm ERR! network" >&2; exit 1; }
[ "$1" = view ] && { /bin/cat "` + bin + `/latest"; exit 0; }
[ -f "` + bin + `/install-fails" ] && { echo "npm ERR! install" >&2; exit 1; }
while [ $# -gt 0 ]; do [ "$1" = --prefix ] && prefix="$2"; last="$1"; shift; done
name="${last%@*}"; version="${last##*@}"
[ "$version" = latest ] && version=$(/bin/cat "` + bin + `/latest")
/bin/mkdir -p "$prefix/node_modules/.bin" "$prefix/node_modules/$name"
printf '{"version":"%s"}' "$version" > "$prefix/node_modules/$name/package.json"
printf '#!/bin/sh\necho ok\n' > "$prefix/node_modules/.bin/` + binary + `"
/bin/chmod 755 "$prefix/node_modules/.bin/` + binary + `"
printf '{"packages":{"node_modules/%s":{"optionalDependencies":{"fake-native":"1.0.0"}},"node_modules/fake-native":{"optional":true,"os":["` +
		npmOS(runtime.GOOS) + `"],"cpu":["` + npmCPU(runtime.GOARCH) + `"]}}}' "$name" > "$prefix/package-lock.json"
[ -f "` + bin + `/drops-native" ] && exit 0
/bin/mkdir -p "$prefix/node_modules/fake-native"
echo '{}' > "$prefix/node_modules/fake-native/package.json"
`
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "latest"), []byte("0.2.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return log
}

func npmRuns(t *testing.T, log string) int {
	raw, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "\n")
}

func TestWrapperArgvUsesManagedInstall(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	home := t.TempDir()
	argv, wrapper := wrapperArgv(emptyEnv, home, "CLAUDE_ACP_BIN", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	prepare := prepareOf(wrapper)
	want := filepath.Join(home, ".local", "share", "mobile-bridge", "acp",
		"agentclientprotocol__claude-agent-acp", "node_modules", ".bin", "claude-agent-acp")
	if len(argv) != 1 || argv[0] != want || prepare == nil {
		t.Fatalf("argv=%v prepare=%v", argv, prepare != nil)
	}
	if npmRuns(t, log) != 0 {
		t.Fatal("discovery must not install")
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	if err := prepare(); err != nil || npmRuns(t, log) != 1 {
		t.Fatalf("installed wrapper must not reinstall: runs=%d err=%v", npmRuns(t, log), err)
	}
	if !executableFile(want) {
		t.Fatal("launch path not installed")
	}
	// A cache cleaner deleting the prefix is healed before the next launch.
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(filepath.Dir(want)))); err != nil {
		t.Fatal(err)
	}
	if err := prepare(); err != nil || npmRuns(t, log) != 2 || !executableFile(want) {
		t.Fatalf("deleted wrapper must reinstall: runs=%d err=%v", npmRuns(t, log), err)
	}
	entries, _ := os.ReadDir(filepath.Join(home, ".local", "share", "mobile-bridge", "acp"))
	if len(entries) != 1 {
		t.Fatalf("staging/backup dirs left behind: %v", entries)
	}
}

func TestManagedInstallFailureLeavesNothing(t *testing.T) {
	fakeNpm(t, "dsh-acp", true)
	home := t.TempDir()
	_, wrapper := wrapperArgv(emptyEnv, home, "DSH_ACP_BIN", "dsh-acp", "@openma/deepseek-harness-acp")
	err := wrapper.Ensure()
	if err == nil || !strings.Contains(err.Error(), "npm ERR! network") {
		t.Fatalf("install error should carry npm output: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(home, ".local", "share", "mobile-bridge", "acp"))
	if len(entries) != 0 {
		t.Fatalf("failed install left files: %v", entries)
	}
}

func TestWrapperArgvWithoutNpm(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	argv, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "CLAUDE_ACP_BIN", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	if argv != nil || wrapper != nil {
		t.Fatalf("no npm and no install must disable the wrapper: %v", argv)
	}
}

func setLatest(t *testing.T, log, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(log), "latest"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func npmLog(t *testing.T, log string) string {
	raw, _ := os.ReadFile(log)
	return string(raw)
}

// TestManagedSyncFollowsLatest latest 在启动时查询并升级；已是最新时只查询不安装。
func TestManagedSyncFollowsLatest(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	status := wrapper.Sync()
	if status.State != "ready" || status.Installed != "0.2.0" || status.Message != "已安装 0.2.0" {
		t.Fatalf("首次同步应安装最新版：%+v", status)
	}
	if !strings.Contains(npmLog(t, log), "@agentclientprotocol/claude-agent-acp@0.2.0") {
		t.Fatalf("应安装解析出的确切版本：%s", npmLog(t, log))
	}
	runs := npmRuns(t, log)
	if status := wrapper.Sync(); status.State != "ready" || npmRuns(t, log) != runs+1 {
		t.Fatalf("已是最新只应查询一次：runs=%d %+v", npmRuns(t, log)-runs, status)
	}
	setLatest(t, log, "0.3.0")
	status = wrapper.Sync()
	if status.State != "ready" || status.Installed != "0.3.0" || !strings.Contains(status.Message, "0.2.0 切换到 0.3.0") {
		t.Fatalf("新版本应升级：%+v", status)
	}
}

// TestManagedSyncPinsExactVersion 固定版本不查询 latest，版本不同就安装（含降级）。
func TestManagedSyncPinsExactVersion(t *testing.T) {
	log := fakeNpm(t, "dsh-acp", false)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "dsh-acp", "@openma/deepseek-harness-acp")
	wrapper.Sync() // 先装 latest=0.2.0
	wrapper.SetSpec("0.1.5")
	status := wrapper.Sync()
	if status.State != "ready" || status.Installed != "0.1.5" || status.Wanted != "0.1.5" {
		t.Fatalf("应降级到固定版本：%+v", status)
	}
	if strings.Count(npmLog(t, log), "view") != 1 {
		t.Fatalf("固定版本不应查询 latest：%s", npmLog(t, log))
	}
	// 启动时的版本固定后，缺失安装的补装也用固定版本。
	if err := os.RemoveAll(wrapper.dir()); err != nil {
		t.Fatal(err)
	}
	if err := wrapper.Ensure(); err != nil || wrapper.InstalledVersion() != "0.1.5" {
		t.Fatalf("补装应使用固定版本：%v %s", err, wrapper.InstalledVersion())
	}
}

// TestManagedSyncFailureKeepsOldInstall 升级或查询失败保留旧版本，并说明原因。
func TestManagedSyncFailureKeepsOldInstall(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	wrapper.Sync()
	setLatest(t, log, "0.3.0")
	if err := os.WriteFile(filepath.Join(filepath.Dir(log), "install-fails"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status := wrapper.Sync()
	if status.State != "failed" || status.Installed != "0.2.0" || status.Target != "0.3.0" ||
		!strings.Contains(status.Message, "升级到 0.3.0 失败，继续使用 0.2.0") || !strings.Contains(status.Message, "npm ERR! install") {
		t.Fatalf("升级失败应保留旧版本并说明：%+v", status)
	}
	if !wrapper.installed() {
		t.Fatal("旧安装不得被破坏")
	}
	setLatest(t, log, "not a version")
	status = wrapper.Sync()
	if status.State != "failed" || !strings.Contains(status.Message, "继续使用 0.2.0") {
		t.Fatalf("查询失败应保留旧版本：%+v", status)
	}
}

// TestManagedSyncManualAndConfigError manual 不动已有安装；配置错误时状态保持 failed。
func TestManagedSyncManualAndConfigError(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	wrapper.SetSpec(ManualVersionSpec)
	if status := wrapper.Sync(); status.State != "ready" || status.Installed != "0.2.0" {
		t.Fatalf("manual 缺安装时应补装：%+v", status)
	}
	setLatest(t, log, "0.3.0")
	runs := npmRuns(t, log)
	if status := wrapper.Sync(); status.Installed != "0.2.0" || npmRuns(t, log) != runs || status.Message != "手动管理，不自动更新" {
		t.Fatalf("manual 不得检查或升级：%+v", status)
	}
	wrapper.SetConfigError("配置坏了")
	status := wrapper.Sync()
	if status.State != "failed" || status.Installed != "0.2.0" || !strings.Contains(status.Message, "配置坏了") || npmRuns(t, log) != runs {
		t.Fatalf("配置错误应提示且不升级：%+v", status)
	}
}

func setDropsNative(t *testing.T, log string, drops bool) {
	t.Helper()
	path := filepath.Join(filepath.Dir(log), "drops-native")
	if !drops {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestManagedSyncRejectsInstallWithoutNativeBinary npm 静默跳过平台二进制包时算安装失败，
// 旧版本原样保留，下次启动再升级。
func TestManagedSyncRejectsInstallWithoutNativeBinary(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	wrapper.Sync()
	setLatest(t, log, "0.3.0")
	setDropsNative(t, log, true)
	status := wrapper.Sync()
	if status.State != "failed" || status.Installed != "0.2.0" || status.Target != "0.3.0" ||
		!strings.Contains(status.Message, "升级到 0.3.0 失败，继续使用 0.2.0") || !strings.Contains(status.Message, "fake-native") {
		t.Fatalf("残缺的新版本不得替换旧版本：%+v", status)
	}
	if missing := missingPlatformPackage(wrapper.dir()); missing != "" {
		t.Fatalf("旧安装应保持完整，缺少 %s", missing)
	}
	setDropsNative(t, log, false)
	if status := wrapper.Sync(); status.State != "ready" || status.Installed != "0.3.0" {
		t.Fatalf("下次启动应升级成功：%+v", status)
	}
	if !strings.Contains(npmLog(t, log), "--include=optional") {
		t.Fatalf("安装应覆盖用户的 omit=optional：%s", npmLog(t, log))
	}
}

// TestManagedEnsureRejectsInstallWithoutNativeBinary 首次安装就残缺时不落地，启动时报出缺的包。
func TestManagedEnsureRejectsInstallWithoutNativeBinary(t *testing.T) {
	log := fakeNpm(t, "claude-agent-acp", false)
	setDropsNative(t, log, true)
	_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	if err := wrapper.Ensure(); err == nil || !strings.Contains(err.Error(), "fake-native") || wrapper.installed() {
		t.Fatalf("残缺安装应报错且不落地：%v", err)
	}
	setDropsNative(t, log, false)
	if err := wrapper.Ensure(); err != nil {
		t.Fatal(err)
	}
}

// TestManagedSyncRepairsIncompleteInstall 已有安装缺平台二进制包时，版本相同也重装；
// manual 只补齐当前版本，不升级。
func TestManagedSyncRepairsIncompleteInstall(t *testing.T) {
	for _, spec := range []string{"latest", "0.2.0", ManualVersionSpec} {
		t.Run(spec, func(t *testing.T) {
			log := fakeNpm(t, "claude-agent-acp", false)
			_, wrapper := wrapperArgv(emptyEnv, t.TempDir(), "", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
			wrapper.Sync()
			wrapper.SetSpec(spec)
			if spec == ManualVersionSpec {
				setLatest(t, log, "0.3.0")
			}
			if err := os.RemoveAll(filepath.Join(wrapper.dir(), "node_modules", "fake-native")); err != nil {
				t.Fatal(err)
			}
			setDropsNative(t, log, true)
			status := wrapper.Sync()
			if status.State != "failed" || status.Installed != "0.2.0" ||
				!strings.Contains(status.Message, "重装 0.2.0 失败，当前安装的 0.2.0 不完整（缺少 fake-native）") {
				t.Fatalf("补不齐时应如实报告：%+v", status)
			}
			setDropsNative(t, log, false)
			status = wrapper.Sync()
			if status.State != "ready" || status.Installed != "0.2.0" || status.Message != "已重装 0.2.0，补齐缺少的 fake-native" {
				t.Fatalf("应重装同一版本：%+v", status)
			}
			if missing := missingPlatformPackage(wrapper.dir()); missing != "" {
				t.Fatalf("重装后仍缺少 %s", missing)
			}
		})
	}
}
