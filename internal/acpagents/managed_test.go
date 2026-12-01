package acpagents

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeNpm puts an `npm` on PATH that records each run and, unless fail is
// set, lays out node_modules/.bin/<binary> under the --prefix it was given.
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
while [ $# -gt 0 ]; do [ "$1" = --prefix ] && prefix="$2"; shift; done
/bin/mkdir -p "$prefix/node_modules/.bin"
printf '#!/bin/sh\necho ok\n' > "$prefix/node_modules/.bin/` + binary + `"
/bin/chmod 755 "$prefix/node_modules/.bin/` + binary + `"
`
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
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
	argv, prepare := wrapperArgv(emptyEnv, home, "CLAUDE_ACP_BIN", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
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
	_, prepare := wrapperArgv(emptyEnv, home, "DSH_ACP_BIN", "dsh-acp", "@openma/deepseek-harness-acp")
	err := prepare()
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
	argv, prepare := wrapperArgv(emptyEnv, t.TempDir(), "CLAUDE_ACP_BIN", "claude-agent-acp", "@agentclientprotocol/claude-agent-acp")
	if argv != nil || prepare != nil {
		t.Fatalf("no npm and no install must disable the wrapper: %v", argv)
	}
}
