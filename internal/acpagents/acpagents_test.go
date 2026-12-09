package acpagents

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

func emptyEnv(string) string { return "" }

func writeExecutableFixture(t *testing.T, path string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var header [64]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, header[:], 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestSplitArgv(t *testing.T) {
	cases := []struct{ input string }{
		{`zcode-acp-server`},
		{`npx -y zcode-acp-server`},
		{`/opt/bin/my agent --flag "quoted value" 'single'`},
	}
	first := SplitArgv(cases[0].input)
	if len(first) != 1 || first[0] != "zcode-acp-server" {
		t.Fatalf("single=%v", first)
	}
	second := SplitArgv(cases[1].input)
	if len(second) != 3 || second[1] != "-y" {
		t.Fatalf("npx=%v", second)
	}
	third := SplitArgv(cases[2].input)
	if len(third) != 5 || third[3] != "quoted value" || third[4] != "single" {
		t.Fatalf("quoted=%v", third)
	}
}

func TestParseKinds(t *testing.T) {
	if kinds, err := ParseKinds("auto"); err != nil || kinds != nil {
		t.Fatalf("auto=%v err=%v", kinds, err)
	}
	if kinds, err := ParseKinds(" codex, zcode "); err != nil || len(kinds) != 2 || kinds[0] != "codex" {
		t.Fatalf("list=%v err=%v", kinds, err)
	}
	if kinds, err := ParseKinds("codex,opencode"); err != nil || len(kinds) != 2 || kinds[1] != "opencode" {
		t.Fatalf("opencode=%v err=%v", kinds, err)
	}
	if _, err := ParseKinds("codex,nope"); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if kinds, err := ParseKinds("acpagent,acpagent-review"); err != nil || len(kinds) != 2 {
		t.Fatalf("acpagent=%v err=%v", kinds, err)
	}
}

func acpAgentProfilesByKind(env func(string) string, home string) map[string]Profile {
	profiles := map[string]Profile{}
	for _, profile := range Discover(env, home) {
		profiles[profile.Kind] = profile
	}
	return profiles
}

func TestAcpAgentProfilesEnvOverride(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, kind := range []string{"acpagent", "acpagent-review"} {
		if command := acpAgentProfilesByKind(emptyEnv, t.TempDir())[kind].Command; command != nil {
			t.Fatalf("%s enabled without env, binary or config: %v", kind, command)
		}
	}
	env := map[string]string{
		"ACP_AGENT_BIN":        `acp-agent acp --role member --state-dir "/data/acp agent"`,
		"ACP_AGENT_REVIEW_BIN": "acp-agent acp --role reviewer",
	}
	profiles := acpAgentProfilesByKind(func(key string) string { return env[key] }, t.TempDir())
	member := profiles["acpagent"]
	if len(member.Command) != 6 || member.Command[5] != "/data/acp agent" {
		t.Fatalf("member argv=%v", member.Command)
	}
	if member.SteerMethod != "_session/steering" || member.EffortMap["none"] != "off" || member.EffortMap["max"] != "xhigh" {
		t.Fatalf("member dialect=%+v", member)
	}
	if review := profiles["acpagent-review"]; len(review.Command) != 4 || review.Command[3] != "reviewer" {
		t.Fatalf("review argv=%v", review.Command)
	}
}

func TestAcpAgentAutoDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH fixture uses a bare executable name")
	}
	bin := t.TempDir()
	executable := filepath.Join(bin, "acp-agent")
	writeExecutableFixture(t, executable)
	t.Setenv("PATH", bin)
	writeConfig := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"baseUrl":"https://example.invalid","model":"m"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Binary alone: no endpoint config, so neither kind auto-enables.
	if command := acpAgentProfilesByKind(emptyEnv, t.TempDir())["acpagent"].Command; command != nil {
		t.Fatalf("enabled without config: %v", command)
	}

	// Default ~/.config location: both roles, separate absolute state dirs.
	home := t.TempDir()
	writeConfig(filepath.Join(home, ".config", "acp-agent", "config.json"))
	profiles := acpAgentProfilesByKind(emptyEnv, home)
	stateRoot := filepath.Join(home, ".local", "share", "mobile-bridge", "acp-agent")
	for kind, want := range map[string][]string{
		"acpagent":        {executable, "acp", "--role", "member", "--state-dir", filepath.Join(stateRoot, "member")},
		"acpagent-review": {executable, "acp", "--role", "reviewer", "--state-dir", filepath.Join(stateRoot, "review")},
	} {
		got := profiles[kind].Command
		if len(got) != len(want) {
			t.Fatalf("%s argv=%v want %v", kind, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s argv=%v want %v", kind, got, want)
			}
		}
		if NewAgentHistory(got) == nil {
			t.Fatalf("%s argv has no usable --state-dir: %v", kind, got)
		}
	}

	// XDG_CONFIG_HOME replaces ~/.config, and ACP_AGENT_CONFIG replaces both.
	xdg := t.TempDir()
	writeConfig(filepath.Join(xdg, "acp-agent", "config.json"))
	explicit := filepath.Join(t.TempDir(), "custom.json")
	writeConfig(explicit)
	for name, env := range map[string]map[string]string{
		"xdg":             {"XDG_CONFIG_HOME": xdg},
		"explicit config": {"ACP_AGENT_CONFIG": explicit, "XDG_CONFIG_HOME": t.TempDir()},
	} {
		lookup := func(key string) string { return env[key] }
		if command := acpAgentProfilesByKind(lookup, t.TempDir())["acpagent"].Command; command == nil {
			t.Fatalf("%s: not discovered", name)
		}
	}
	missing := map[string]string{"ACP_AGENT_CONFIG": filepath.Join(t.TempDir(), "missing.json")}
	if command := acpAgentProfilesByKind(func(key string) string { return missing[key] }, home)["acpagent"].Command; command != nil {
		t.Fatalf("missing ACP_AGENT_CONFIG fell back to ~/.config: %v", command)
	}

	// An explicit env argv still wins over discovery.
	override := map[string]string{"ACP_AGENT_BIN": "custom acp --role member"}
	if command := acpAgentProfilesByKind(func(key string) string { return override[key] }, home)["acpagent"].Command; len(command) != 4 || command[0] != "custom" {
		t.Fatalf("env override lost: %v", command)
	}
}

func TestDiscoverZcodeViaHomeMarker(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".zcode", "v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	var zcode *Profile
	for _, profile := range Discover(emptyEnv, home) {
		if profile.Kind == "zcode" {
			zcode = &profile
		}
	}
	if zcode == nil || zcode.Command == nil {
		t.Fatalf("zcode not discovered via ~/.zcode marker: %+v", zcode)
	}
	// The npx fallback requires npx on PATH; on a dev machine it exists, on
	// CI it may not — only the argv shape matters here.
	if len(zcode.Command) < 1 {
		t.Fatalf("empty command: %v", zcode.Command)
	}
	if zcode.Label != "ZCode" || zcode.InitializeTimeout <= 0 {
		t.Fatalf("profile constants: %+v", zcode)
	}
}

func TestZcodeCanonicalResolvesLazyMap(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".zcode", "v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	lazy := filepath.Join(home, ".zcode", "v2", "acp-lazy-sessions.json")
	if err := os.WriteFile(lazy, []byte(`{
  "76e93fcf": {"cwd": "/tmp", "createdAt": 1791631943345},
  "d710a0b9": {"cwd": "/w", "zcodeSid": "sess_d96ced3f", "createdAt": 1791638864065}
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resolve := zcodeCanonicalFactory(emptyEnv, home)
	if got := resolve("d710a0b9"); got != "sess_d96ced3f" {
		t.Fatalf("canonical=%q", got)
	}
	if got := resolve("76e93fcf"); got != "" {
		t.Fatalf("unmaterialized placeholder resolved to %q", got)
	}
	if got := resolve("missing"); got != "" {
		t.Fatalf("missing id resolved to %q", got)
	}
}

func TestZcodeCanonicalHonorsZcodeHomeEnv(t *testing.T) {
	home := t.TempDir()
	alt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(alt, "v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	lazy := filepath.Join(alt, "v2", "acp-lazy-sessions.json")
	if err := os.WriteFile(lazy, []byte(`{"a": {"zcodeSid": "sess-x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(key string) string {
		if key == "ZCODE_HOME" {
			return alt
		}
		return ""
	}
	if got := zcodeCanonicalFactory(env, home)("a"); got != "sess-x" {
		t.Fatalf("canonical=%q", got)
	}
}

func TestDiscoverEnvOverrides(t *testing.T) {
	home := t.TempDir()
	env := func(key string) string {
		switch key {
		case "KIMI_BIN":
			return "/opt/kimi/bin/kimi"
		case "ZCODE_ACP_BIN":
			return `/opt/tools/zcode-acp-server --port 0`
		}
		return ""
	}
	profiles := Discover(env, home)
	var kimi, zcode *Profile
	for _, profile := range profiles {
		switch profile.Kind {
		case "kimi":
			copy := profile
			kimi = &copy
		case "zcode":
			copy := profile
			zcode = &copy
		}
	}
	if kimi == nil || len(kimi.Command) != 2 || kimi.Command[0] != "/opt/kimi/bin/kimi" || kimi.Command[1] != "acp" {
		t.Fatalf("kimi argv=%v", kimi.Command)
	}
	if zcode == nil || len(zcode.Command) != 3 || zcode.Command[0] != "/opt/tools/zcode-acp-server" {
		t.Fatalf("zcode argv=%v", zcode.Command)
	}
}

func TestDiscoverKimiViaHomeDirectoryLayout(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".kimi-code", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	kimi := filepath.Join(bin, "kimi")
	writeExecutableFixture(t, kimi)
	profiles := Discover(emptyEnv, home)
	var found *Profile
	for _, profile := range profiles {
		if profile.Kind == "kimi" {
			copy := profile
			found = &copy
		}
	}
	if found == nil || found.Command == nil || found.Command[0] != kimi {
		t.Fatalf("kimi command=%v", found)
	}
}

func TestClaudeProfileEnablesSteering(t *testing.T) {
	profile := claudeProfile(emptyEnv, t.TempDir())
	if profile.SteerMethod != "_session/steering" {
		t.Fatalf("steer method = %q", profile.SteerMethod)
	}
	found := false
	for _, capability := range profile.Capabilities {
		found = found || capability == "steer"
	}
	if !found {
		t.Fatalf("Claude steering is not advertised: %v", profile.Capabilities)
	}
}

// 开放 Skill 选择器的 Agent 都声明 skills，并各自列出自己的控制命令：
// 广播里的 model、config、context 这类命令不进选择器。
func TestSkillProfilesListTheirOwnCommands(t *testing.T) {
	controls := map[string][]string{
		"claude": {"model", "config", "context", "goal"},
		"zcode":  {"model", "mode", "thought", "goal"},
		"dsh":    {"model", "permission", "plan", "goal"},
		"kimi":   {"compact", "help"},
	}
	seen := map[string]bool{}
	for _, profile := range Discover(emptyEnv, t.TempDir()) {
		wanted, ok := controls[profile.Kind]
		if !ok {
			continue
		}
		seen[profile.Kind] = true
		if !slices.Contains(profile.Capabilities, "skills") {
			t.Errorf("%s does not advertise skills: %v", profile.Kind, profile.Capabilities)
		}
		for _, name := range wanted {
			if !slices.Contains(profile.BuiltinCommands, name) {
				t.Errorf("%s lists %q as a skill: %v", profile.Kind, name, profile.BuiltinCommands)
			}
		}
	}
	if len(seen) != len(controls) {
		t.Fatalf("profiles seen=%v, want %d kinds", seen, len(controls))
	}
}

func TestZcodeDBPathOverrides(t *testing.T) {
	home := t.TempDir()
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "default", env: map[string]string{}, want: filepath.Join(home, ".zcode", "cli", "db", "db.sqlite")},
		{name: "legacy home expansion", env: map[string]string{"ZCODE_SESSION_DB": "~/legacy.sqlite"}, want: filepath.Join(home, "legacy.sqlite")},
		{name: "explicit priority", env: map[string]string{"ZCODE_SESSION_DB_PATH": "/data/current.sqlite", "ZCODE_SESSION_DB": "/data/legacy.sqlite"}, want: "/data/current.sqlite"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := func(key string) string { return test.env[key] }
			if got := ZcodeDBPath(env, home); got != test.want {
				t.Fatalf("path = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDiscoverOpencode(t *testing.T) {
	// No binary anywhere: auto-discovery must stay off even though a stale
	// data directory exists (only the CLI itself can serve ACP).
	home := t.TempDir()
	var opencode *Profile
	for _, profile := range Discover(emptyEnv, home) {
		if profile.Kind == "opencode" {
			copy := profile
			opencode = &copy
		}
	}
	if opencode == nil {
		t.Fatal("opencode missing from Discover roster")
	}
	// With no env override, no local install and nothing on PATH the profile
	// must stay disabled (a stale data directory alone never enables it —
	// unlike zcode there is no home-marker gate). Machines that do carry
	// opencode on PATH naturally discover it.
	if lookupPath("opencode") == "" && opencode.Command != nil {
		t.Fatalf("opencode discovered without install: %v", opencode.Command)
	}
	if opencode.Label != "OpenCode" || opencode.InitializeTimeout <= 0 {
		t.Fatalf("profile constants: %+v", opencode)
	}

	// ~/.opencode/bin/opencode enables the [bin, acp] launch.
	bin := filepath.Join(home, ".opencode", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(bin, "opencode")
	writeExecutableFixture(t, executable)
	for _, profile := range Discover(emptyEnv, home) {
		if profile.Kind == "opencode" {
			copy := profile
			opencode = &copy
		}
	}
	if opencode.Command == nil || len(opencode.Command) != 2 ||
		opencode.Command[0] != executable || opencode.Command[1] != "acp" {
		t.Fatalf("opencode argv=%v", opencode.Command)
	}

	// OPENCODE_BIN overrides both probes and keeps the acp subcommand.
	env := func(key string) string {
		if key == "OPENCODE_BIN" {
			return "/opt/opencode/bin/opencode"
		}
		return ""
	}
	for _, profile := range Discover(env, home) {
		if profile.Kind == "opencode" {
			copy := profile
			opencode = &copy
		}
	}
	if opencode.Command == nil || len(opencode.Command) != 2 || opencode.Command[0] != "/opt/opencode/bin/opencode" {
		t.Fatalf("env argv=%v", opencode.Command)
	}
}

func TestExecutableFile(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !executableFile(executable) {
		t.Fatal("native executable was rejected")
	}
	if executableFile(t.TempDir()) {
		t.Fatal("directory was accepted as an executable")
	}
	if runtime.GOOS == "windows" {
		return // Unix execute bits and shebangs do not apply to Windows.
	}
	for _, test := range []struct {
		name    string
		content string
		mode    os.FileMode
		want    bool
	}{
		{"script", "#!/bin/sh\nexit 0\n", 0o700, true},
		{"no execute permission", "#!/bin/sh\nexit 0\n", 0o600, false},
		{"empty file", "", 0o700, false},
		{"postinstall placeholder", "echo \"Error: postinstall script was not run.\" >&2\nexit 1\n", 0o700, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent")
			if err := os.WriteFile(path, []byte(test.content), test.mode); err != nil {
				t.Fatal(err)
			}
			if got := executableFile(path); got != test.want {
				t.Fatalf("executableFile = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDiscoverOpencodeRejectsIncompleteInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reproduces a Unix package placeholder through symlinks")
	}
	home := t.TempDir()
	localDir := filepath.Join(home, ".opencode", "bin")
	pathDir := t.TempDir()
	for _, dir := range []string{localDir, pathDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", pathDir)
	placeholder := filepath.Join(t.TempDir(), "opencode.exe")
	if err := os.WriteFile(placeholder, []byte("echo \"Error: postinstall script was not run.\" >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{localDir, pathDir} {
		if err := os.Symlink(placeholder, filepath.Join(dir, "opencode")); err != nil {
			t.Fatal(err)
		}
	}
	if profile := opencodeProfile(emptyEnv, home); profile.Command != nil {
		t.Fatalf("incomplete install was auto-enabled: %v", profile.Command)
	}

	// An invalid home-directory install must not hide a valid PATH install.
	validDir := t.TempDir()
	valid := filepath.Join(validDir, "opencode")
	writeExecutableFixture(t, valid)
	t.Setenv("PATH", validDir)
	if profile := opencodeProfile(emptyEnv, home); len(profile.Command) != 2 || profile.Command[0] != valid {
		t.Fatalf("valid PATH fallback was not used: %v", profile.Command)
	}
}

// 懒会话映射按文件 mtime + size 缓存：会话列表对每一行、每个已创建会话都会
// 解析一次别名（Manager.Aliases → openKey → Canonical），不缓存时一次列表
// 刷新要读盘解析该文件成百上千次，且发生在 manager 锁内。
func TestLazySessionIndexCachesUntilFileChanges(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".zcode", "v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	lazy := filepath.Join(home, ".zcode", "v2", "acp-lazy-sessions.json")
	write := func(content string, mod time.Time) {
		t.Helper()
		if err := os.WriteFile(lazy, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lazy, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	write(`{"a": {"zcodeSid": "sess-1"}}`, base)

	index := newLazySessionIndex(lazy)
	for call := 0; call < 512; call++ {
		if got := index.lookup("a"); got != "sess-1" {
			t.Fatalf("lookup #%d = %q", call, got)
		}
		if got := index.lookup("missing"); got != "" {
			t.Fatalf("missing id resolved to %q", got)
		}
	}
	if loads := index.loads(); loads != 1 {
		t.Fatalf("unchanged file was parsed %d times, want 1", loads)
	}

	// 文件变化（内容长度不同）后必须重新读取。
	write(`{"a": {"zcodeSid": "sess-2"}}`, base.Add(2*time.Second))
	if got := index.lookup("a"); got != "sess-2" {
		t.Fatalf("stale mapping after file change: %q", got)
	}
	if loads := index.loads(); loads != 2 {
		t.Fatalf("loads after change = %d, want 2", loads)
	}
	// 长度相同、mtime 不同同样失效。
	write(`{"a": {"zcodeSid": "sess-3"}}`, base.Add(4*time.Second))
	if got := index.lookup("a"); got != "sess-3" {
		t.Fatalf("stale mapping after same-size change: %q", got)
	}
	// 文件被删：映射清空，重新出现后恢复。
	if err := os.Remove(lazy); err != nil {
		t.Fatal(err)
	}
	if got := index.lookup("a"); got != "" {
		t.Fatalf("removed file still resolves to %q", got)
	}
	write(`{"a": {"zcodeSid": "sess-4"}}`, base.Add(6*time.Second))
	if got := index.lookup("a"); got != "sess-4" {
		t.Fatalf("mapping not restored after recreate: %q", got)
	}
	// 损坏文件不 panic、不缓存坏结果。
	write(`{not json`, base.Add(8*time.Second))
	if got := index.lookup("a"); got != "" {
		t.Fatalf("corrupt file resolved to %q", got)
	}
	write(`{"a": {"zcodeSid": "sess-5"}}`, base.Add(10*time.Second))
	if got := index.lookup("a"); got != "sess-5" {
		t.Fatalf("mapping not recovered after corruption: %q", got)
	}
}

// 并发查找只触发一次解析（列表刷新与删除别名解析会并发调用）。
func TestLazySessionIndexConcurrentLookup(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".zcode", "v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	lazy := filepath.Join(home, ".zcode", "v2", "acp-lazy-sessions.json")
	if err := os.WriteFile(lazy, []byte(`{"a": {"zcodeSid": "sess-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	index := newLazySessionIndex(lazy)
	var wg sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for call := 0; call < 64; call++ {
				if got := index.lookup("a"); got != "sess-1" {
					t.Errorf("lookup = %q", got)
				}
			}
		}()
	}
	wg.Wait()
	if loads := index.loads(); loads != 1 {
		t.Fatalf("concurrent lookups parsed the file %d times, want 1", loads)
	}
}
