// Package acpagents ports bridge/agents' local agent discovery to the Go
// gateway: the same env overrides, PATH probes, home-directory markers and
// npm wrapper fallbacks that decided which ACP agents the Python gateway exposed.
package acpagents

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// Profile is one discoverable ACP agent: how to launch it and the adapter
// constants the HTTP surface needs (label, capabilities, effort folding,
// handshake budget, placeholder canonicalization).
type Profile struct {
	Kind    string
	Label   string
	Command []string // nil when the agent is not detectable locally
	// Prepare, when set, must succeed before each launch of Command: it
	// installs a gateway-managed npm wrapper that is missing (see managed.go).
	Prepare func() error
	// Wrapper is the gateway-managed npm install behind Command; nil when the
	// agent launches from PATH or an env override (the version config then
	// does not apply).
	Wrapper           *ManagedWrapper
	InitializeTimeout time.Duration
	// CustomModels marks agents whose model option accepts IDs it does not
	// list (claude-agent-acp resolves full model IDs to its aliases and
	// rejects unknown ones itself), so the phone may offer a custom model.
	CustomModels bool
	Capabilities []string
	// BuiltinCommands lists the agent's own slash commands — settings, status
	// and session controls such as model, config and context — that the Skill
	// picker must not offer. Every other advertised command is a skill. An
	// agent's goal command belongs here too: it shadows the gateway's own
	// /goal, and picking it would bypass gateway goal mode.
	BuiltinCommands []string
	EffortMap       map[string]string
	Canonical       func(id string) string

	// SteerMethod names the steering RPC (claude/dsh/mcode); ModeMap translates the
	// bridge's plan/default work modes onto the agent's own mode ids.
	// ModeOptionID names the dialect whose collaboration surface is the config
	// option with that id (dsh: collaboration_mode — its modes object is a
	// permission-preset surface).
	SteerMethod  string
	ModeMap      map[string]string
	ModeOptionID string

	// LazySessions marks agents whose session/new only reserves an id: the
	// agent materializes the session in its own store on the first prompt
	// (zcode maps the placeholder to a backend sess_*, workbuddy writes the
	// transcript's cwd). Until that first turn the session exists only in
	// this process — session/load fails after a restart — so the gateway
	// warms such a session up when it is created on someone's behalf.
	LazySessions bool
}

// Discover probes the machine like run.py's --agents auto. env abstracts
// os.Getenv for tests; home is the user's home directory.
func Discover(env func(string) string, home string) []Profile {
	return []Profile{
		kimiProfile(env, home),
		mcodeProfile(env, home),
		claudeProfile(env, home),
		dshProfile(env, home),
		zcodeProfile(env, home),
		opencodeProfile(env, home),
		workbuddyProfile(env, home),
		acpAgentProfile(env, home, "acpagent", "ACP Agent", "ACP_AGENT_BIN", "member", "member"),
		acpAgentProfile(env, home, "acpagent-review", "ACP Agent Review", "ACP_AGENT_REVIEW_BIN", "reviewer", "review"),
	}
}

// KnownKind reports whether kind is a recognized agent kind (codex included).
func KnownKind(kind string) bool {
	switch kind {
	case "codex", "kimi", "mcode", "claude", "dsh", "zcode", "opencode", "workbuddy", "acpagent", "acpagent-review":
		return true
	}
	return false
}

// ParseKinds mirrors run.py's --agents parsing: "auto" enables every
// discoverable agent (nil, nil); otherwise a comma list validated against
// the known kinds.
func ParseKinds(value string) ([]string, error) {
	kinds := []string{}
	for _, item := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			kinds = append(kinds, trimmed)
		}
	}
	if len(kinds) == 1 && kinds[0] == "auto" {
		return nil, nil
	}
	if len(kinds) == 0 {
		return nil, nil
	}
	for _, kind := range kinds {
		if !KnownKind(kind) {
			return nil, errAgents()
		}
	}
	return kinds, nil
}

type agentsError struct{}

func (agentsError) Error() string {
	return "agents 支持 codex、kimi、mcode、claude、dsh、zcode、opencode、workbuddy、acpagent、acpagent-review，或 auto（自动探测本机已安装的）"
}

func errAgents() error { return agentsError{} }

// SplitArgv is a small shlex.split for env-provided launch commands, honoring
// single and double quotes.
func SplitArgv(value string) []string {
	argv := []string{}
	var current strings.Builder
	quote := byte(0)
	flush := func() {
		if current.Len() > 0 {
			argv = append(argv, current.String())
			current.Reset()
		}
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else if ch == '\\' && quote == '"' && i+1 < len(value) {
				i++
				current.WriteByte(value[i])
			} else {
				current.WriteByte(ch)
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '\\' && i+1 < len(value):
			i++
			current.WriteByte(value[i])
		case ch == ' ' || ch == '\t':
			flush()
		default:
			current.WriteByte(ch)
		}
	}
	flush()
	return argv
}

func lookupPath(name string) string {
	if path, err := exec.LookPath(name); err == nil && executableFile(path) {
		return path
	}
	return ""
}

func localBinary(home, defaultRel, name string) string {
	candidate := filepath.Join(home, filepath.FromSlash(defaultRel), name)
	if executableFile(candidate) {
		return candidate
	}
	return ""
}

// executableFile rejects incomplete installs without running the CLI. Go's
// exec does not provide a shell's fallback for text files without a shebang,
// including the placeholder left when a package's postinstall did not run.
// Header checks are only a discovery filter, not a full loader validation.
func executableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var header [4]byte
	n, _ := io.ReadFull(file, header[:])
	if runtime.GOOS != "windows" && n >= 2 && string(header[:2]) == "#!" {
		return true
	}
	switch runtime.GOOS {
	case "windows":
		return n >= 2 && string(header[:2]) == "MZ"
	case "linux":
		return n == 4 && string(header[:]) == "\x7fELF"
	case "darwin":
		switch string(header[:n]) {
		case "\xfe\xed\xfa\xce", "\xce\xfa\xed\xfe", "\xfe\xed\xfa\xcf", "\xcf\xfa\xed\xfe",
			"\xca\xfe\xba\xbe", "\xbe\xba\xfe\xca", "\xca\xfe\xba\xbf", "\xbf\xba\xfe\xca":
			return true
		}
		return false
	default:
		return n > 0
	}
}

// discoverExecutable mirrors bridge/agents/acp.py: env override, then
// ~/<default_rel>/<name>, then PATH.
func discoverExecutable(env func(string) string, home, envVar, defaultRel, name string) string {
	if candidate := env(envVar); candidate != "" {
		return candidate
	}
	if local := localBinary(home, defaultRel, name); local != "" {
		return local
	}
	return lookupPath(name)
}

func kimiProfile(env func(string) string, home string) Profile {
	return Profile{
		Kind: "kimi", Label: "Kimi",
		Command:           subcommandArgv(discoverExecutable(env, home, "KIMI_BIN", ".kimi-code/bin", "kimi")),
		InitializeTimeout: 10 * time.Second,
		Capabilities:      []string{"skills", "fork"},
		// kimi's ACP server answers these itself; its bundled skills keep
		// bare names next to the "skill:"-tagged user skills and stay listed.
		BuiltinCommands: []string{"compact", "status", "usage", "mcp", "tasks", "help"},
		EffortMap:       map[string]string{"none": "low", "minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "max", "max": "max", "ultra": "max"},
	}
}

func mcodeProfile(env func(string) string, home string) Profile {
	return Profile{
		Kind: "mcode", Label: "MiniMax",
		Command:           subcommandArgv(discoverExecutable(env, home, "MCODE_BIN", ".minimax-code/bin", "mcode")),
		InitializeTimeout: 10 * time.Second,
		Capabilities:      []string{"goals", "steer", "fork"},
		EffortMap:         map[string]string{"none": "default", "minimal": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "max", "max": "max", "ultra": "max"},
		SteerMethod:       "mcode/session/steer",
	}
}

func claudeProfile(env func(string) string, home string) Profile {
	argv, wrapper := wrapperArgv(env, home, "CLAUDE_ACP_BIN", "claude-agent-acp", ManagedPackages["claude"])
	// The managed-install fallback does not count: any machine with npm would
	// otherwise auto-enable claude and trigger the ~130s first-run download.
	available := env("CLAUDE_ACP_BIN") != "" ||
		lookupPath("claude-agent-acp") != "" || lookupPath("claude") != ""
	if !available {
		argv, wrapper = nil, nil
	}
	return Profile{
		Kind: "claude", Label: "Claude",
		Command:           argv,
		CustomModels:      true,
		Prepare:           prepareOf(wrapper),
		Wrapper:           wrapper,
		InitializeTimeout: 180 * time.Second,
		// claude-agent-acp advertises installed skills and plugin commands
		// through available_commands_update right after session/new|load.
		Capabilities: []string{"skills", "steer", "fork"},
		// Claude Code's own controls as the wrapper advertises them: settings,
		// status, session management and the adapter-served mcp/plugin.
		// Bundled skills such as init, code-review and run stay listed.
		BuiltinCommands: claudeBuiltinCommands,
		EffortMap:       map[string]string{"none": "default", "minimal": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max", "ultra": "max"},
		SteerMethod:     "_session/steering",
	}
}

// claudeBuiltinCommands are the controls in claude-agent-acp's live
// advertisement; the other 47 of the 74 commands of the Claude Code install
// of 2026-12 are skills. A later release may add controls not listed here.
var claudeBuiltinCommands = []string{
	"__remote-workflow", "agents", "autocompact", "color", "compact", "config", "context",
	"debug", "doctor", "effort", "fast", "focus", "goal", "heapdump", "insights",
	"list-agents", "mcp", "model", "output-style", "plugin", "recap", "reload-plugins",
	"reload-skills", "remote-control", "rename", "usage", "workflow-launch-exec",
}

func dshProfile(env func(string) string, home string) Profile {
	argv, wrapper := wrapperArgv(env, home, "DSH_ACP_BIN", "dsh-acp", ManagedPackages["dsh"])
	// A ~/.dsh directory counts: dsh may only ever have run via npx yet
	// still leave its credentials and config there.
	available := env("DSH_ACP_BIN") != "" || lookupPath("dsh-acp") != "" ||
		lookupPath("dsh") != "" || dirExists(DshHome(env, home))
	if !available {
		argv, wrapper = nil, nil
	}
	return Profile{
		Kind: "dsh", Label: "DeepSeek",
		Command:           argv,
		Prepare:           prepareOf(wrapper),
		Wrapper:           wrapper,
		InitializeTimeout: 180 * time.Second,
		// dsh-acp advertises user-invocable skills as slash commands after its
		// own commands.
		Capabilities:    []string{"skills", "steer", "fork"},
		BuiltinCommands: []string{"status", "model", "compact", "feedback", "goal", "permission", "plan"},
		EffortMap:       map[string]string{"none": "off", "minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "max", "max": "max", "ultra": "max"},
		SteerMethod:     "_session/steering",
		ModeOptionID:    "collaboration_mode",
	}
}

func zcodeProfile(env func(string) string, home string) Profile {
	argv, wrapper := wrapperArgv(env, home, "ZCODE_ACP_BIN", "zcode-acp-server", ManagedPackages["zcode"])
	if argv == nil {
		argv, wrapper = wrapperArgv(env, home, "", "zcode-acp", ManagedPackages["zcode"])
	}
	// A ~/.zcode directory counts: the wrapper reads its credentials from
	// there, so a machine that only ever ran the desktop app still hosts
	// usable sessions.
	available := env("ZCODE_ACP_BIN") != "" || lookupPath("zcode-acp-server") != "" ||
		lookupPath("zcode-acp") != "" || lookupPath("zcode") != "" ||
		dirExists(zcodeHome(env, home))
	if !available {
		argv, wrapper = nil, nil
	}
	return Profile{
		Kind: "zcode", Label: "ZCode",
		Command:           argv,
		Prepare:           prepareOf(wrapper),
		Wrapper:           wrapper,
		InitializeTimeout: 180 * time.Second,
		// zcode-acp-server advertises discovered skills next to its static
		// commands and plugin commands.
		Capabilities: []string{"skills", "fork"},
		BuiltinCommands: []string{"auto", "compact", "goal", "fork", "mode", "model", "thought",
			"quota", "rename", "resume", "mcp", "workflow", "workflows", "worktree"},
		EffortMap: map[string]string{"none": "off", "minimal": "enabled", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max", "ultra": "ultra"},
		Canonical: zcodeCanonicalFactory(env, home),
		ModeMap:   map[string]string{"plan": "plan", "default": "yolo"},
		// The wrapper's placeholder → sess_* mapping (and the backend row in
		// ~/.zcode/cli/db) is written by the first prompt, not by session/new.
		LazySessions: true,
	}
}

// opencodeProfile launches OpenCode's built-in ACP server (`opencode acp`).
// Only a real install enables auto-discovery: the CLI itself is the server,
// so no npx fallback and no data-directory marker — a leftover
// ~/.local/share/opencode from a removed install must not auto-enable it.
func opencodeProfile(env func(string) string, home string) Profile {
	return Profile{
		Kind: "opencode", Label: "OpenCode",
		Command:           subcommandArgv(discoverExecutable(env, home, "OPENCODE_BIN", ".opencode/bin", "opencode")),
		InitializeTimeout: 30 * time.Second,
		Capabilities:      []string{"skills", "fork"},
		// OpenCode advertises per-model effort variants ("default" always,
		// low/medium/high commonly, minimal/xhigh on some models); the bridge
		// ladder folds onto the shared set and the catalog only lists the
		// variants the current model actually offers.
		EffortMap: map[string]string{"none": "low", "minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "high", "ultra": "high"},
		ModeMap:   map[string]string{"plan": "plan", "default": "build"},
	}
}

// subcommandArgv builds the [executable, "acp"] launch used by the CLIs that
// expose ACP behind a subcommand (kimi/mcode/opencode).
func subcommandArgv(executable string) []string {
	if executable == "" {
		return nil
	}
	return []string{executable, "acp"}
}

// workbuddyProfile launches CodeBuddy Code's built-in ACP mode
// (`codebuddy --acp`). The CLI itself is the ACP server — no wrapper and no
// npx fallback; a leftover ~/.codebuddy alone must not auto-enable it, so
// only a real binary on PATH (or CODEBUDDY_BIN) counts. Cold session/new
// takes ~20s (the CLI loads its skill/command catalog before answering),
// hence the generous handshake budget.
func workbuddyProfile(env func(string) string, home string) Profile {
	executable := discoverExecutable(env, home, "CODEBUDDY_BIN", ".codebuddy/bin", "codebuddy")
	var argv []string
	if executable != "" {
		argv = []string{executable, "--acp"}
	}
	return Profile{
		// 用户可见名跟随 CLI 品牌（CodeBuddy）；kind 仍为 workbuddy（池与
		// 存储标识，历史兼容）。桌面 App 才叫 WorkBuddy。
		Kind: "workbuddy", Label: "CodeBuddy",
		Command:           argv,
		InitializeTimeout: 60 * time.Second,
		Capabilities:      []string{},
		// codebuddy writes its transcript file (with the cwd session/list
		// filters on) on the first message, not on session/new.
		LazySessions: true,
	}
}

// acpAgentProfile registers the self-hosted acp-agent runtime. The env var
// carries the full argv and always wins, e.g.
// `acp-agent acp --role member --state-dir /abs --base-url … --model …`.
// Without it, auto-discovery needs both an `acp-agent` binary on PATH and a
// user-level config file (model endpoint and credentials live there); a bare
// binary alone never enables it. The member and reviewer kinds are separate
// because --role is fixed per process, and each gets its own absolute
// --state-dir: session/list returns every session under that dir, so a
// shared dir would let one kind claim the other's sessions, and the native
// history reader only accepts an absolute path. Sessions persist on
// session/new, so no lazy warm-up is needed.
func acpAgentProfile(env func(string) string, home, kind, label, envVar, role, stateSubdir string) Profile {
	var argv []string
	if command := env(envVar); command != "" {
		argv = SplitArgv(command)
	} else if executable := lookupPath("acp-agent"); executable != "" && acpAgentConfigExists(env, home) {
		stateDir := filepath.Join(home, ".local", "share", "mobile-bridge", "acp-agent", stateSubdir)
		argv = []string{executable, "acp", "--role", role, "--state-dir", stateDir}
	}
	return Profile{
		Kind: kind, Label: label,
		Command:           argv,
		InitializeTimeout: 30 * time.Second,
		Capabilities:      []string{"steer"},
		// acp-agent thinking levels: off|minimal|low|medium|high|xhigh.
		EffortMap:   map[string]string{"none": "off", "minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "xhigh", "ultra": "xhigh"},
		SteerMethod: "_session/steering",
	}
}

// acpAgentConfigExists mirrors acp-agent's own config lookup minus the
// CWD-relative ./acp-agent.json (the gateway's cwd is not the user's
// project): ACP_AGENT_CONFIG, else $XDG_CONFIG_HOME/acp-agent/config.json,
// else ~/.config/acp-agent/config.json.
func acpAgentConfigExists(env func(string) string, home string) bool {
	path := env("ACP_AGENT_CONFIG")
	if path == "" {
		configHome := env("XDG_CONFIG_HOME")
		if configHome == "" {
			configHome = filepath.Join(home, ".config")
		}
		path = filepath.Join(configHome, "acp-agent", "config.json")
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// wrapperArgv mirrors the zcode/claude/dsh discovery: env override, then a
// PATH binary, then a gateway-managed npm install (when it already exists or
// npm can create it). The returned prepare installs it on demand; it replaces
// the old `npx -y` fallback, whose cache is not safe under live agents.
func wrapperArgv(env func(string) string, home, envVar, binary, npmPackage string) ([]string, *ManagedWrapper) {
	if envVar != "" {
		if candidate := env(envVar); candidate != "" {
			return SplitArgv(candidate), nil
		}
	}
	if path := lookupPath(binary); path != "" {
		return []string{path}, nil
	}
	managed := newManagedWrapper(home, npmPackage, binary)
	if _, err := exec.LookPath("npm"); err == nil || managed.installed() {
		return []string{managed.Executable()}, managed
	}
	return nil, nil
}

// prepareOf is the launch-time install hook of a managed wrapper.
func prepareOf(wrapper *ManagedWrapper) func() error {
	if wrapper == nil {
		return nil
	}
	return wrapper.Ensure
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// DshHome is the DeepSeek Harness data directory (credentials, session
// transcripts and the app's projection cache).
func DshHome(env func(string) string, home string) string {
	if explicit := env("DSH_HOME"); explicit != "" {
		return explicit
	}
	return filepath.Join(home, ".dsh")
}

func zcodeHome(env func(string) string, home string) string {
	if explicit := env("ZCODE_HOME"); explicit != "" {
		return explicit
	}
	return filepath.Join(home, ".zcode")
}

// ZcodeDBPath is the SQLite database the ZCode desktop app and the zcode-acp
// wrapper share for sessions, messages and parts. The gateway reads it
// read-only to follow turns the desktop app drives.
func ZcodeDBPath(env func(string) string, home string) string {
	for _, key := range []string{"ZCODE_SESSION_DB_PATH", "ZCODE_SESSION_DB"} {
		if explicit := env(key); explicit != "" {
			if explicit == "~" {
				return home
			}
			if strings.HasPrefix(explicit, "~/") {
				return filepath.Join(home, explicit[2:])
			}
			return explicit
		}
	}
	return filepath.Join(zcodeHome(env, home), "cli", "db", "db.sqlite")
}

// zcodeCanonicalFactory resolves zcode's lazy session placeholders: the
// wrapper records placeholder → backend sess_* in
// <zcode-home>/v2/acp-lazy-sessions.json once the first prompt materializes
// the backend session. The map is cached per file version (see
// lazySessionIndex) instead of being re-read on every call.
func zcodeCanonicalFactory(env func(string) string, home string) func(string) string {
	index := newLazySessionIndex(filepath.Join(zcodeHome(env, home), "v2", "acp-lazy-sessions.json"))
	return index.lookup
}

// lazySessionIndex caches the parsed placeholder → backend id map keyed by the
// file's mtime and size. The chat list resolves aliases for every row against
// every created session and live handle (acpruntime.Manager.Aliases → openKey
// → Canonical), so an uncached read meant hundreds of disk reads and JSON
// parses per list refresh, all under the manager lock. A changed mtime or size
// invalidates the entry; a vanished or unreadable file yields no mapping and
// is retried on the next call.
type lazySessionIndex struct {
	mu      sync.Mutex
	path    string
	size    int64
	modTime time.Time
	loaded  bool
	entries map[string]string
	reads   int
}

func newLazySessionIndex(path string) *lazySessionIndex {
	return &lazySessionIndex{path: path}
}

// loads reports how many times the file was read and parsed (tests).
func (x *lazySessionIndex) loads() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.reads
}

func (x *lazySessionIndex) lookup(id string) string {
	if id == "" {
		return ""
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	// Stat before reading: a write landing between the two is seen as a
	// mismatch on the next lookup and re-read, never cached as fresh.
	info, err := os.Stat(x.path)
	if err != nil {
		x.loaded, x.entries = false, nil
		return ""
	}
	if !x.loaded || info.Size() != x.size || !info.ModTime().Equal(x.modTime) {
		x.reads++
		x.entries = readLazySessionMap(x.path)
		x.size, x.modTime, x.loaded = info.Size(), info.ModTime(), true
	}
	return x.entries[id]
}

// readLazySessionMap parses the wrapper's lazy-session file into placeholder →
// backend id. Entries without a materialized backend id are omitted.
func readLazySessionMap(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return nil
	}
	object, _ := value.(*jsoncompat.Object)
	if object == nil {
		return nil
	}
	entries := map[string]string{}
	for _, key := range object.Keys() {
		entry, _ := object.MustGet(key).(*jsoncompat.Object)
		if entry == nil {
			continue
		}
		if sid, _ := entry.MustGet("zcodeSid").(string); sid != "" {
			entries[key] = sid
		}
	}
	return entries
}
