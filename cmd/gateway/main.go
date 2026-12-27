// Command gateway is the Go gateway. It serves the embedded web assets and
// the production HTTP/API pipeline; the conformance/http golden remains the
// shared compatibility gate with the legacy Python oracle.
//
// Environment:
//
//	GATEWAY_PORT          listen port (default 8787)
//	GATEWAY_AUTH          JSON: {"username","salt","hash","iterations"} (pbkdf2 record)
//	GATEWAY_INSTANCE_ID   deterministic instance id for tests
//	GATEWAY_ACP_HOST_SOCKET   optional Unix socket for the generic external ACP Host
//	GATEWAY_ACP_HOST_SOCKETS  JSON map of agent kind to external ACP Host socket
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	gateway "github.com/BenedictKing/mobile-bridge"
	"github.com/BenedictKing/mobile-bridge/internal/account"
	"github.com/BenedictKing/mobile-bridge/internal/accpool"
	"github.com/BenedictKing/mobile-bridge/internal/acpagents"
	"github.com/BenedictKing/mobile-bridge/internal/acpgoal"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/claude"
	"github.com/BenedictKing/mobile-bridge/internal/codebuddy"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/conventions"
	"github.com/BenedictKing/mobile-bridge/internal/datadir"
	"github.com/BenedictKing/mobile-bridge/internal/dsh"
	"github.com/BenedictKing/mobile-bridge/internal/goal"
	"github.com/BenedictKing/mobile-bridge/internal/httpd"
	"github.com/BenedictKing/mobile-bridge/internal/jev"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/kimi"
	"github.com/BenedictKing/mobile-bridge/internal/lan"
	"github.com/BenedictKing/mobile-bridge/internal/lifecycle"
	"github.com/BenedictKing/mobile-bridge/internal/mcode"
	"github.com/BenedictKing/mobile-bridge/internal/notifications"
	"github.com/BenedictKing/mobile-bridge/internal/opencode"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
	"github.com/BenedictKing/mobile-bridge/internal/runnotification"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/subagents"
	"github.com/BenedictKing/mobile-bridge/internal/swarmeval"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/BenedictKing/mobile-bridge/internal/tunnel"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/BenedictKing/mobile-bridge/internal/usersettings"
	"github.com/BenedictKing/mobile-bridge/internal/zcode"
)

func main() {
	help, action, rest, err := classifyArgs(os.Args[1:])
	if help {
		writeUsage(os.Stdout)
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		writeUsage(os.Stderr)
		os.Exit(2)
	}
	if action == "stop" {
		os.Exit(runStop(rest))
	}
	runGateway(rest) // serve 与裸调用都运行网关
}

// wrapperStatusObject projects a managed wrapper's status for the phone.
func wrapperStatusObject(status acpagents.WrapperStatus) *jsoncompat.Object {
	object := jsoncompat.NewObject()
	object.Set("package", status.Package)
	object.Set("wanted", status.Wanted)
	object.Set("state", status.State)
	for _, field := range [][2]string{{"installed", status.Installed}, {"target", status.Target}, {"message", status.Message}} {
		if field[1] != "" {
			object.Set(field[0], field[1])
		}
	}
	return object
}

// desktopDataDir 按 --data-dir、GATEWAY_DATA_DIR、默认 ~/.mobile-bridge 的顺序
// 决定数据目录。
func desktopDataDir(args []string) string {
	for i, value := range args {
		if value == "--data-dir" && i+1 < len(args) {
			return args[i+1]
		}
	}
	if value := os.Getenv("GATEWAY_DATA_DIR"); value != "" {
		return value
	}
	if dir, err := datadir.Default(); err == nil {
		return dir
	}
	return datadir.Legacy
}

// migrateLegacyDataDir 在使用默认数据目录时，把启动目录下旧版 .local 中的
// 网关数据迁过来（launchd 的工作目录就是项目根）。显式指定其他目录（隔离
// 验证、NAS）时不迁移。旧目录仍被运行中的网关占用时拒绝启动，避免另起一
// 份新配置。
func migrateLegacyDataDir(dataDir string) {
	if !datadir.IsDefault(dataDir) {
		return
	}
	result, err := datadir.Migrate(datadir.Legacy, dataDir)
	if err != nil {
		log.Fatalf("迁移旧数据目录: %v", err)
	}
	if result == nil {
		return
	}
	log.Printf("已把 %d 项网关数据从 %s 迁移到 %s", len(result.Moved), result.From, result.To)
	if len(result.Kept) > 0 {
		log.Printf("新目录已有同名条目，以下内容留在旧目录未动：%s", strings.Join(result.Kept, "、"))
	}
	if result.Left > 0 {
		log.Printf("旧目录 %s 还剩 %d 项非网关数据（验证产物、旧版遗留等），确认无用后可自行删除", result.From, result.Left)
	}
}

// classifyArgs turns the command line into a dispatch decision. Help requests
// print usage and exit 0; an unrecognized leading word or flag is an error —
// unknown arguments must never fall through into silently serving.
func classifyArgs(args []string) (help bool, action string, rest []string, err error) {
	for _, value := range args {
		if value == "--help" || value == "-h" || value == "help" {
			return true, "", nil, nil
		}
	}
	if len(args) == 0 {
		return false, "", nil, nil
	}
	if args[0] != "serve" && args[0] != "stop" {
		return false, "", nil, fmt.Errorf("未知子命令或参数：%s（运行网关请用 serve，停止用 stop，--help 查看用法）", args[0])
	}
	return false, args[0], args[1:], nil
}

// runStop 请求前台运行的网关（make serve、start.cmd）优雅退出，返回退出码。
// launchd 托管的网关设了 KeepAlive，退出后会被立即拉起，应改用 make stop。
func runStop(args []string) int {
	for i := 0; i < len(args); i++ {
		if args[i] != "--data-dir" || i+1 >= len(args) {
			fmt.Fprintln(os.Stderr, "stop 只接受 --data-dir DIR（--help 查看用法）")
			return 2
		}
		i++
	}
	dataDir := desktopDataDir(args)
	dirs := []string{dataDir}
	// 尚未迁移时，运行中的旧版网关仍在用启动目录下的 .local。
	if datadir.IsDefault(dataDir) {
		dirs = append(dirs, datadir.Legacy)
	}
	for _, dir := range dirs {
		pid, err := lifecycle.RequestStop(dir, 30*time.Second)
		switch {
		case errors.Is(err, lifecycle.ErrNoControlRecord):
			continue
		case errors.Is(err, lifecycle.ErrNotRunning):
			fmt.Printf("网关未在运行（%s 的控制记录已过期，pid %d 已退出）\n", dir, pid)
			return 0
		case err != nil:
			fmt.Fprintf(os.Stderr, "停止网关失败（%s）：%v\n", dir, err)
			return 1
		}
		fmt.Printf("网关已停止（pid %d）\n", pid)
		return 0
	}
	fmt.Fprintf(os.Stderr, "没有找到运行中的网关：%s 下没有控制记录。前台运行的网关可在其终端按 Ctrl+C；launchd 托管的请用 make stop\n", dataDir)
	return 1
}

func writeUsage(w io.Writer) {
	fmt.Fprint(w, `用法：codex-mobile-gateway <子命令> [参数]

子命令：
  serve            运行网关（默认数据目录 ~/.mobile-bridge，默认端口 8787；
                   首次启动时自动迁入启动目录下旧版 .local 中的网关数据）
  stop             请求前台运行的网关优雅退出并等待其结束（只接受 --data-dir；
                   launchd 托管的网关请用 make stop）
  help             显示本帮助（同 --help / -h）

serve 参数：
  --data-dir DIR   数据目录（GATEWAY_DATA_DIR）
  --port N         监听端口（GATEWAY_PORT，默认 8787）
  --codex-home DIR Codex 主目录（CODEX_HOME）
  --ipc-path PATH  桌面 IPC 端点（GATEWAY_IPC_PATH）
  --codex-bin PATH Codex 可执行文件（GATEWAY_CODEX_BIN）

日志：
  GATEWAY_LOG_FILE          log 输出文件；被删除或替换后自动重建

ACP Host 可选环境变量：
  GATEWAY_ACP_HOST_SOCKET   通用 ACP Host Unix socket
  GATEWAY_ACP_HOST_SOCKETS  按 Agent 映射的 JSON socket 配置
`)
}

// subagentStoreFor wires the on-disk child-agent readers (Python's
// native_subagents) for the agents that archive spawned children as their
// own sessions. dsh stays undiscoverable (zstd event logs).
func subagentStoreFor(kind, home string) acpruntime.Subagents {
	var store subagents.Store
	switch kind {
	case "zcode":
		store = subagents.NewZcodeStore(filepath.Join(home, ".zcode"))
	case "kimi":
		store = subagents.NewKimiStore(filepath.Join(home, ".kimi-code"))
	case "claude":
		store = subagents.NewClaudeStore(filepath.Join(home, ".claude"))
	default:
		return nil
	}
	if store == nil {
		return nil
	}
	return subagents.NewFlattener(store)
}

func trustedOrigins(dataDir string, preferences *jsoncompat.Object) []string {
	seen := map[string]bool{}
	var origins []string
	add := func(value string) {
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		origins = append(origins, value)
	}
	addEntry := func(item any) {
		entry, _ := item.(*jsoncompat.Object)
		if entry == nil || entry.MustGet("enabled") != true {
			return
		}
		mode, _ := entry.MustGet("accessMode").(string)
		if mode != "server" && mode != "nas" && mode != "cloudflare" {
			return
		}
		value, _ := entry.MustGet("publicUrl").(string)
		add(value)
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "config.json")); err == nil {
		if value, err := jsoncompat.Unmarshal(raw); err == nil {
			if root, ok := value.(*jsoncompat.Object); ok {
				if items, ok := root.MustGet("origins").(*jsoncompat.Array); ok {
					for _, item := range items.Items {
						if value, _ := item.(string); value != "" {
							add(value)
						}
					}
				}
				if items, ok := root.MustGet("connections").(*jsoncompat.Array); ok {
					for _, item := range items.Items {
						addEntry(item)
					}
				}
			}
		}
	}
	if items, ok := preferences.MustGet("connections").(*jsoncompat.Array); ok {
		for _, item := range items.Items {
			addEntry(item)
		}
	}
	return origins
}

type directSettings struct {
	publicOrigin string
	directOrigin string
	port         int
	certificate  tls.Certificate
}

func directOrigin(value string) (string, int, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", 0, errors.New("必须是有效的 HTTPS origin")
	}
	port := 443
	if value := parsed.Port(); value != "" {
		port, err = strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, errors.New("端口无效")
		}
	}
	return "https://" + parsed.Host, port, nil
}

// 注册入口时一并选出通知可用的固定公网地址，保留配置顺序。
func registerGatewayOrigins(server *httpd.Server, origins []string) string {
	var fixed string
	for _, origin := range origins {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			log.Printf("忽略无效外网地址 %q: %v", origin, err)
			continue
		}
		if parsed.Scheme == "https" {
			server.SecureHosts[parsed.Host] = true
			if base, _, err := directOrigin(origin); err == nil {
				origin = base
				if fixed == "" && !isQuickTunnelHost(parsed.Hostname()) && server.PublicByDirect[parsed.Host] == "" {
					fixed = base
				}
			}
		}
		server.Origins[origin] = true
		server.Hosts[parsed.Host] = true
	}
	// AddDirect 成功后才会登记这对地址；仅公网一端可用于通知。
	if fixed == "" {
		for host := range server.DirectByPublic {
			public := &url.URL{Scheme: "https", Host: host}
			if !isQuickTunnelHost(public.Hostname()) {
				return public.String()
			}
		}
	}
	return fixed
}

func isQuickTunnelHost(host string) bool {
	return strings.HasSuffix(strings.TrimSuffix(strings.ToLower(host), "."), ".trycloudflare.com")
}

func notificationFallbackBase(fixed string, server *httpd.Server) func() string {
	return func() string {
		if fixed != "" {
			return fixed
		}
		if server.QuickOrigin != nil {
			if base := server.QuickOrigin(); base != "" {
				return base
			}
		}
		for _, base := range server.NativeCandidates() {
			if server.Origins[base] || (server.AllowOrigin != nil && server.AllowOrigin(base)) {
				return base
			}
		}
		return ""
	}
}

func loadDirectSettings(dataDir string, preferences *jsoncompat.Object) (*directSettings, error) {
	value, exists := preferences.Get("direct")
	if !exists || value == nil {
		return nil, nil
	}
	root, ok := value.(*jsoncompat.Object)
	if !ok {
		return nil, errors.New("direct 必须是对象")
	}
	publicValue, _ := root.MustGet("publicUrl").(string)
	directValue, _ := root.MustGet("url").(string)
	publicOrigin, _, err := directOrigin(publicValue)
	if err != nil {
		return nil, fmt.Errorf("direct.publicUrl: %w", err)
	}
	directOriginValue, port, err := directOrigin(directValue)
	if err != nil {
		return nil, fmt.Errorf("direct.url: %w", err)
	}
	if publicOrigin == directOriginValue {
		return nil, errors.New("direct.url 必须与 publicUrl 不同")
	}
	certFile, _ := root.MustGet("certFile").(string)
	keyFile, _ := root.MustGet("keyFile").(string)
	if certFile == "" || keyFile == "" {
		return nil, errors.New("direct.certFile 与 direct.keyFile 不能为空")
	}
	if !filepath.IsAbs(certFile) {
		certFile = filepath.Join(dataDir, certFile)
	}
	if !filepath.IsAbs(keyFile) {
		keyFile = filepath.Join(dataDir, keyFile)
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("加载直连证书: %w", err)
	}
	return &directSettings{publicOrigin: publicOrigin, directOrigin: directOriginValue, port: port, certificate: certificate}, nil
}

func desktopPreferences(dataDir string) *jsoncompat.Object {
	preferences := jsoncompat.NewObject()
	preferences.Set("autoStart", false)
	preferences.Set("port", jsoncompat.Num(8787))
	preferences.Set("lan", true)
	preferences.Set("lanAddresses", nil)
	preferences.Set("localAccess", true)
	preferences.Set("tunnel", false)
	preferences.Set("cloudflared", "")
	home, _ := os.UserHomeDir()
	preferences.Set("codexHome", filepath.Join(home, ".codex"))
	preferences.Set("ipcPath", "")
	preferences.Set("codexBin", "")
	if raw, err := os.ReadFile(filepath.Join(dataDir, "desktop.json")); err == nil {
		if value, decodeErr := jsoncompat.Unmarshal(raw); decodeErr == nil {
			if saved, ok := value.(*jsoncompat.Object); ok {
				for _, key := range []string{"autoStart", "port", "lan", "lanAddresses", "localAccess", "tunnel", "cloudflared", "codexHome", "ipcPath", "codexBin", "connections", "direct"} {
					if item, exists := saved.Get(key); exists {
						preferences.Set(key, item)
					}
				}
			}
		}
	}
	return preferences
}
func applyDesktopDefaults(dataDir string) {
	ensureDesktopConfig(dataDir)
	if os.Getenv("GATEWAY_PORT") == "" {
		if raw, err := os.ReadFile(filepath.Join(dataDir, "desktop.json")); err == nil {
			if value, err := jsoncompat.Unmarshal(raw); err == nil {
				if root, ok := value.(*jsoncompat.Object); ok {
					if prefs, ok := root.MustGet("preferences").(*jsoncompat.Object); ok {
						if port, ok := prefs.MustGet("port").(json.Number); ok {
							_ = os.Setenv("GATEWAY_PORT", port.String())
						}
					}
				}
			}
		}
	}
	if os.Getenv("GATEWAY_AUTH") == "" {
		if raw, err := os.ReadFile(filepath.Join(dataDir, "config.json")); err == nil {
			if value, err := jsoncompat.Unmarshal(raw); err == nil {
				if root, ok := value.(*jsoncompat.Object); ok {
					if authValue, ok := root.MustGet("auth").(*jsoncompat.Object); ok {
						_ = os.Setenv("GATEWAY_AUTH", string(jsoncompat.EncodeCompact(authValue)))
					}
				}
			}
		}
	}
}

// ensureDesktopConfig creates the first-run password record used by the Go
// gateway. A fresh installation must be usable without any helper process
// having to seed the data directory first.
func ensureDesktopConfig(dataDir string) {
	path := filepath.Join(dataDir, "config.json")
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatalf("data directory: %v", err)
	}
	passwordBytes := make([]byte, 18)
	if _, err := rand.Read(passwordBytes); err != nil {
		log.Fatal(err)
	}
	password := base64.RawURLEncoding.EncodeToString(passwordBytes)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		log.Fatal(err)
	}
	authRecord := auth.PasswordRecord(password, salt)
	authRecord.Set("mode", "password")
	authRecord.Set("username", "admin")
	authRecord.Set("sessionHours", jsoncompat.Num(12))
	config := jsoncompat.NewObject()
	config.Set("auth", authRecord)
	config.Set("origins", &jsoncompat.Array{})
	if err := os.WriteFile(path, append(jsoncompat.EncodePythonIndent2(config), '\n'), 0o600); err != nil {
		log.Fatalf("config: %v", err)
	}
	credentials := "Codex App 手机网关\n账号：admin\n密码：" + password + "\n"
	_ = os.WriteFile(filepath.Join(dataDir, "首次登录.txt"), []byte(credentials), 0o600)
}

// serveFlagEnvs maps the serve CLI flags to the environment variables
// runGateway actually reads.
var serveFlagEnvs = map[string]string{
	"--data-dir":   "GATEWAY_DATA_DIR",
	"--port":       "GATEWAY_PORT",
	"--codex-home": "CODEX_HOME",
	"--ipc-path":   "GATEWAY_IPC_PATH",
	"--codex-bin":  "GATEWAY_CODEX_BIN",
}

func applyServeFlags(args []string) error {
	for i := 0; i < len(args); i++ {
		value := args[i]
		if !strings.HasPrefix(value, "--") {
			continue
		}
		env, ok := serveFlagEnvs[value]
		if !ok {
			return fmt.Errorf("未知参数：%s（--help 查看用法）", value)
		}
		if i+1 >= len(args) {
			return fmt.Errorf("参数 %s 缺少取值", value)
		}
		i++
		_ = os.Setenv(env, args[i])
	}
	return nil
}

func configureClaudeTranscript(manager *acpruntime.Manager, root, mediaDir string) {
	reader := claude.NewTranscriptReader(root, mediaDir)
	manager.Native = reader.Load
	manager.NativeTranscript = reader.Load
	manager.NativeReset = reader.Reset
	manager.NativeTaskOutput = reader.TaskOutput
}

func runGateway(args []string) {
	if path := os.Getenv("GATEWAY_LOG_FILE"); path != "" {
		log.SetOutput(openReopeningLog(path, os.Stderr))
	}
	if err := applyServeFlags(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		writeUsage(os.Stderr)
		os.Exit(2)
	}
	dataDir := desktopDataDir(args)
	migrateLegacyDataDir(dataDir)
	applyDesktopDefaults(dataDir)
	port := 8787
	if value := os.Getenv("GATEWAY_PORT"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			log.Fatalf("GATEWAY_PORT: %v", err)
		}
		port = parsed
	}
	config := auth.Config{Mode: "password", Username: "admin", Iterations: 600000}
	if value := os.Getenv("GATEWAY_AUTH"); value != "" {
		var record struct {
			Mode       string `json:"mode"`
			Username   string `json:"username"`
			Salt       string `json:"salt"`
			Hash       string `json:"hash"`
			Iterations int    `json:"iterations"`
		}
		if err := json.Unmarshal([]byte(value), &record); err != nil {
			log.Fatalf("GATEWAY_AUTH: %v", err)
		}
		if record.Mode != "" {
			config.Mode = record.Mode
		}
		config.Username = record.Username
		config.Salt = record.Salt
		config.Hash = record.Hash
		config.Iterations = record.Iterations
	}
	instanceID := ""
	if value := os.Getenv("GATEWAY_INSTANCE_ID"); value != "" {
		instanceID = value
	} else {
		buffer := make([]byte, 16)
		if _, err := rand.Read(buffer); err != nil {
			log.Fatal(err)
		}
		instanceID = hex.EncodeToString(buffer)
	}

	authenticator := auth.NewAuth(config)
	authenticator.EnablePersistence(dataDir)
	server := httpd.New(authenticator, gateway.WebFS, port, instanceID)
	server.ArtifactRoots = sessionArtifactRoots
	commands, commandsErr := command.Open(filepath.Join(dataDir, "command-receipts.json"))
	if commandsErr != nil {
		log.Fatalf("command receipts: %v", commandsErr)
	}
	server.Commands = commands
	if os.Getenv("GATEWAY_DISABLE_STORE") == "1" && os.Getenv("GATEWAY_DISABLE_IPC") == "1" {
		server.Bridge = httpd.NewScriptedBridge()
	}
	preferences := desktopPreferences(dataDir)
	addresses := gatewayListenAddresses(dataDir)
	listeners := make([]net.Listener, 0, len(addresses)*2)
	if gatewayDynamicLAN(dataDir) {
		listener, listenErr := net.Listen("tcp", ":"+strconv.Itoa(port))
		if listenErr != nil {
			log.Fatalf("listen :%d: %v", port, listenErr)
		}
		listeners = append(listeners, listener)
		loopback := false
		for _, address := range addresses {
			server.AddListenHost(address, address == "127.0.0.1" || address == "::1" || address == "localhost")
			loopback = loopback || address == "127.0.0.1" || address == "::1" || address == "localhost"
		}
		if !loopback {
			for _, address := range []string{"127.0.0.1", "localhost", "::1"} {
				hostPort := net.JoinHostPort(address, strconv.Itoa(port))
				delete(server.Hosts, hostPort)
				delete(server.LocalHosts, hostPort)
				delete(server.Origins, "http://"+hostPort)
			}
		}
		server.AllowHost = func(host string) bool { return gatewayCurrentHost(dataDir, port, host) }
		server.AllowOrigin = func(origin string) bool {
			return strings.HasPrefix(origin, "http://") && gatewayCurrentHost(dataDir, port, strings.TrimPrefix(origin, "http://"))
		}
	} else {
		for _, address := range addresses {
			listener, listenErr := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
			if listenErr != nil {
				for _, opened := range listeners {
					_ = opened.Close()
				}
				log.Fatalf("listen %s: %v", address, listenErr)
			}
			listeners = append(listeners, listener)
			server.AddListenHost(address, address == "127.0.0.1" || address == "::1" || address == "localhost")
		}
	}
	server.NativeCandidates = func() []string { return gatewayNativeCandidates(dataDir, port) }
	direct, directErr := loadDirectSettings(dataDir, preferences)
	if directErr != nil {
		log.Printf("局域网直连已禁用: %v", directErr)
	}
	if direct != nil {
		directListeners := make([]net.Listener, 0, len(addresses))
		for _, address := range addresses {
			listener, listenErr := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(direct.port)))
			if listenErr != nil {
				directErr = listenErr
				break
			}
			directListeners = append(directListeners, listener)
		}
		if directErr != nil {
			for _, opened := range directListeners {
				_ = opened.Close()
			}
			log.Printf("局域网直连已禁用: %v", directErr)
		} else if err := server.AddDirect(direct.publicOrigin, direct.directOrigin); err != nil {
			for _, opened := range directListeners {
				_ = opened.Close()
			}
			log.Printf("局域网直连已禁用: %v", err)
		} else {
			tlsConfig := &tls.Config{Certificates: []tls.Certificate{direct.certificate}, MinVersion: tls.VersionTLS12}
			for _, listener := range directListeners {
				listeners = append(listeners, tls.NewListener(listener, tlsConfig))
			}
			log.Printf("局域网直连: %s", direct.directOrigin)
		}
	}
	server.Uploads = uploads.New(dataDir)
	server.CodexMediaDir = filepath.Join(dataDir, "agent-media")
	server.NotificationDir = dataDir
	server.Jev = jev.New(filepath.Join(dataDir, "jev.json"))
	if goalStore, goalErr := acpgoal.Open(filepath.Join(dataDir, "acp-goals.json")); goalErr != nil {
		log.Printf("ACP Goal 账本不可用: %v", goalErr)
	} else {
		server.ACPGoals = goalStore
	}
	if planStore, planErr := planstore.Open(filepath.Join(dataDir, "acp-plans.json")); planErr != nil {
		log.Printf("ACP 计划历史不可用: %v", planErr)
	} else {
		server.Plans = planStore
	}
	server.Conventions = conventions.New(filepath.Join(dataDir, "conventions.json"))
	server.UserSettings = usersettings.New(filepath.Join(dataDir, "user-settings.json"))
	var quickTunnel *tunnel.Quick
	sshForwards := []*tunnel.SSHForward{}
	fixedBase := registerGatewayOrigins(server, trustedOrigins(dataDir, preferences))
	if enabled, _ := preferences.MustGet("tunnel").(bool); enabled {
		cloudflared, _ := preferences.MustGet("cloudflared").(string)
		quickTunnel = &tunnel.Quick{Executable: cloudflared, DataDir: dataDir, Port: port}
		server.QuickOrigin = quickTunnel.CurrentURL
		if tunnelErr := quickTunnel.Start(); tunnelErr != nil {
			log.Printf("quick tunnel unavailable: %v", tunnelErr)
		}
	}
	if connections, ok := preferences.MustGet("connections").(*jsoncompat.Array); ok {
		for _, item := range connections.Items {
			entry, _ := item.(*jsoncompat.Object)
			if entry == nil || entry.MustGet("enabled") != true || entry.MustGet("accessMode") != "server" {
				continue
			}
			target, _ := entry.MustGet("sshTarget").(string)
			id, _ := entry.MustGet("id").(string)
			remotePort := 0
			if value, ok := entry.MustGet("sshRemotePort").(json.Number); ok {
				remotePort, _ = strconv.Atoi(value.String())
			}
			forward := &tunnel.SSHForward{Target: target, RemotePort: remotePort, LocalPort: port, DataDir: dataDir, ID: id}
			if forwardErr := forward.Start(); forwardErr != nil {
				log.Printf("SSH forward %s unavailable: %v", id, forwardErr)
				continue
			}
			sshForwards = append(sshForwards, forward)
		}
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			codexHome = filepath.Join(home, ".codex")
		}
	}
	server.CodexHome = codexHome
	if codexHome != "" && os.Getenv("GATEWAY_DISABLE_STORE") != "1" {
		server.Store = store.NewSessionStore(codexHome)
	}
	if codexHome != "" && os.Getenv("GATEWAY_DISABLE_IPC") != "1" {
		server.Codex = codex.New(codexHome, os.Getenv("GATEWAY_IPC_PATH"))
		server.Codex.Commands = server.Commands
		server.Codex.AsyncReplyPath = filepath.Join(dataDir, "codex-question-replies.json")
		server.Codex.CLIPath = filepath.Join(dataDir, "codex-cli.sock")
		server.Codex.Executable = os.Getenv("GATEWAY_CODEX_BIN")
		if server.Jev != nil {
			server.Codex.AutoApprove = jevCodexApprovalHook(server.Jev)
		}
	}
	server.Account = account.NewWithData(codexHome, dataDir, os.Getenv("GATEWAY_CODEX_BIN"))
	// ACP account pools (kimi first): snapshots imported from zcode-switcher,
	// quota polled in the background for whichever account occupies the
	// official slot. GATEWAY_ZCAS_DIR points at the zcode-switcher data dir.
	server.Pool = accpool.New(dataDir, os.Getenv("GATEWAY_ZCAS_DIR"))
	poolAuto := accpool.NewAutoSwitcher(server.Pool)
	poolAuto.Notify = func(title, body string) {
		config := notifications.ReadSettings(dataDir)
		publisher := notifications.NewPublisher(nil)
		for _, channel := range notifications.Channels(config).Keys() {
			if err := publisher.Publish(config, channel, title, body, ""); err != nil {
				log.Printf("账号池通知发送失败（%s）: %v", channel, err)
			}
		}
	}
	poolAuto.Sessions = func(kind string) accpool.SessionManager {
		if manager := server.ACPAgents[accpool.AgentKind(kind)]; manager != nil {
			return manager
		}
		return nil
	}
	poolPoller := accpool.NewPoller(server.Pool)
	poolPoller.OnExhausted = func(kind string) {
		switched, err := poolAuto.HandleQuotaExhaustion(context.Background(), kind, "")
		if err != nil {
			log.Printf("账号池: %s 预防性切换失败: %v", kind, err)
		}
		if switched {
			agentKind := accpool.AgentKind(kind)
			manager := server.ACPAgents[agentKind]
			resumePoolSessionsAfterSwitch(manager, jevContinueAfterSwitchHook(server.Jev, agentKind))
		}
	}
	poolPoller.OnBackupExhausted = func(kind, id string) {
		poolAuto.HandleBackupExhaustion(context.Background(), kind, id)
	}
	poolPoller.OnActiveChange = func(kind, fromID, toID string) {
		// An external tool (zcode-switcher) moved the slot. The kimi CLI
		// processes behind open phone sessions cached the previous account's
		// OAuth state and would fail with "Stored token rejected"; reload the
		// idle ones so they pick up the new credentials.
		log.Printf("账号池: %s 槽位账号变化 %s -> %s", kind, fromID, toID)
		if kind != "kimi" {
			return
		}
		manager := server.ACPAgents[accpool.AgentKind(kind)]
		if manager == nil {
			return
		}
		for id, cwd := range manager.IdleSessions() {
			if err := manager.Reattach(id, cwd, 30*time.Second); err != nil {
				log.Printf("账号池: kimi 槽位切换后重挂会话 %s 失败: %v", id, err)
			}
		}
	}
	poolPoller.Start()
	server.Goal = goal.New(codexHome, os.Getenv("GATEWAY_CODEX_BIN"))
	// ACP agent wiring. Explicit env (GATEWAY_ACP_BIN / GATEWAY_ACP_BINS)
	// wins; otherwise the gateway auto-detects locally installed agents the
	// way the Python gateway's --agents auto did, so a plain
	// `gateway serve` keeps exposing zcode/claude/… sessions on the phone.
	// The scripted parity mode (both disables set) must stay deterministic:
	// never probe the machine from the conformance harness.
	scriptedMode := os.Getenv("GATEWAY_DISABLE_STORE") == "1" && os.Getenv("GATEWAY_DISABLE_IPC") == "1"
	agentsValue := os.Getenv("GATEWAY_AGENTS")
	if agentsValue == "" {
		agentsValue = os.Getenv("MOBILE_BRIDGE_AGENTS")
	}
	if agentsValue == "" {
		agentsValue = "auto"
	}
	agentKinds, agentKindsErr := acpagents.ParseKinds(agentsValue)
	if agentKindsErr != nil {
		log.Fatalf("GATEWAY_AGENTS: %v", agentKindsErr)
	}
	if executable := os.Getenv("GATEWAY_ACP_BIN"); executable != "" {
		server.ACP = acpruntime.New(executable)
		server.ACP.Commands = server.Commands
		server.ACPAgents = map[string]*acpruntime.Manager{"acp": server.ACP}
	}
	home := ""
	if userHome, homeErr := os.UserHomeDir(); homeErr == nil {
		home = userHome
	}
	profiles := acpagents.Discover(os.Getenv, home)
	profileByKind := map[string]*acpagents.Profile{}
	for _, profile := range profiles {
		profileByKind[profile.Kind] = &profile
	}
	if raw := os.Getenv("GATEWAY_ACP_BINS"); raw != "" {
		var bins map[string]string
		if err := json.Unmarshal([]byte(raw), &bins); err != nil {
			log.Fatalf("GATEWAY_ACP_BINS: %v", err)
		}
		if server.ACPAgents == nil {
			server.ACPAgents = map[string]*acpruntime.Manager{}
		}
		for kind, executable := range bins {
			if strings.TrimSpace(kind) == "" || executable == "" {
				continue
			}
			// Multi-word values are full argv (wrappers that speak ACP
			// directly); single tokens keep the legacy "acp" subcommand.
			var manager *acpruntime.Manager
			if argv := acpagents.SplitArgv(executable); len(argv) > 1 {
				manager = acpruntime.NewCommand(argv)
			} else {
				manager = acpruntime.New(executable)
			}
			// Env managers keep the env's launch command but inherit the
			// kind's dialect constants (effort ladder, steer RPC, mode
			// mapping) — without them an env-configured dsh still refuses
			// every send and zcode/opencode lose their mode ids.
			if profile := profileByKind[kind]; profile != nil {
				manager.Label = profile.Label
				manager.Capabilities = profile.Capabilities
				manager.BuiltinCommands = profile.BuiltinCommands
				manager.EffortMap = profile.EffortMap
				manager.InitializeTimeout = profile.InitializeTimeout
				manager.SteerMethod = profile.SteerMethod
				manager.ModeMap = profile.ModeMap
				manager.ModeOptionID = profile.ModeOptionID
				manager.LazySessions = profile.LazySessions
			}
			manager.Commands = server.Commands
			server.ACPAgents[kind] = manager
		}
		if server.ACP == nil {
			if manager := server.ACPAgents["acp"]; manager != nil {
				server.ACP = manager
			}
		}
	}
	hostSockets := map[string]string{}
	if raw := os.Getenv("GATEWAY_ACP_HOST_SOCKETS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &hostSockets); err != nil {
			log.Fatalf("GATEWAY_ACP_HOST_SOCKETS: %v", err)
		}
	}
	if socket := os.Getenv("GATEWAY_ACP_HOST_SOCKET"); socket != "" {
		hostSockets["acp"] = socket
	}
	for kind, socket := range hostSockets {
		if manager := server.ACPAgents[kind]; manager != nil {
			manager.HostSocket = socket
		}
	}
	autoKinds := map[string]bool{}
	if agentKinds == nil {
		for _, profile := range profiles {
			autoKinds[profile.Kind] = true
		}
	} else {
		for _, kind := range agentKinds {
			autoKinds[kind] = true
		}
	}
	enabled := []string{"codex"}
	versions := acpagents.LoadVersionConfig(dataDir)
	if versions.Created {
		log.Printf("acp wrapper versions: created %s (all latest)", versions.Path)
	}
	if versions.Err != nil {
		log.Printf("acp wrapper versions: %v; wrappers will not be updated", versions.Err)
	}
	for kind, problem := range versions.Problems {
		log.Printf("acp wrapper %s: %s", kind, problem)
	}
	if len(versions.Unknown) > 0 {
		log.Printf("acp wrapper versions: ignoring unmanaged agents %v in %s", versions.Unknown, versions.Path)
	}
	for _, profile := range profiles {
		if scriptedMode || !autoKinds[profile.Kind] || profile.Command == nil {
			continue
		}
		if server.ACPAgents[profile.Kind] != nil {
			// An explicit env manager keeps its own launch command.
			continue
		}
		manager := acpruntime.NewCommand(profile.Command)
		manager.Prepare = profile.Prepare
		manager.CustomModels = profile.CustomModels
		manager.Commands = server.Commands
		manager.HostSocket = hostSockets[profile.Kind]
		manager.Label = profile.Label
		manager.Capabilities = profile.Capabilities
		manager.BuiltinCommands = profile.BuiltinCommands
		manager.EffortMap = profile.EffortMap
		manager.InitializeTimeout = profile.InitializeTimeout
		manager.SteerMethod = profile.SteerMethod
		manager.ModeMap = profile.ModeMap
		manager.ModeOptionID = profile.ModeOptionID
		manager.Canonical = profile.Canonical
		manager.LazySessions = profile.LazySessions
		manager.Subagents = subagentStoreFor(profile.Kind, home)
		if server.ACPAgents == nil {
			server.ACPAgents = map[string]*acpruntime.Manager{}
		}
		server.ACPAgents[profile.Kind] = manager
		enabled = append(enabled, profile.Kind)
		if wrapper := profile.Wrapper; wrapper != nil && manager.HostSocket == "" {
			// Bring the managed wrapper to the configured version now (install
			// a missing one, follow latest, honor a pin) so the first chat does
			// not wait for the download; launches block on Prepare meanwhile.
			versions.Apply(profile.Kind, wrapper)
			manager.WrapperStatus = func() *jsoncompat.Object { return wrapperStatusObject(wrapper.Status()) }
			go func(kind string, wrapper *acpagents.ManagedWrapper) {
				started := time.Now()
				status := wrapper.Sync()
				elapsed := time.Since(started).Round(time.Millisecond)
				if status.State == "failed" {
					log.Printf("acp wrapper %s: %s (%s)", kind, status.Message, elapsed)
					return
				}
				log.Printf("acp wrapper %s: %s %s ready (wanted %s) %s (%s)", kind, wrapper.Package(),
					status.Installed, status.Wanted, status.Message, elapsed)
			}(profile.Kind, wrapper)
		} else if _, managed := acpagents.ManagedPackages[profile.Kind]; managed && manager.HostSocket == "" {
			// PATH 或环境变量指定的包装层由用户自己维护，版本配置不生效。
			path := profile.Command[0]
			manager.WrapperStatus = func() *jsoncompat.Object {
				status := jsoncompat.NewObject()
				status.Set("state", "external")
				status.Set("path", path)
				status.Set("message", "使用本机安装的 "+filepath.Base(path)+"，"+acpagents.VersionsFileName+" 不管理它的版本")
				return status
			}
		}
		if profile.Kind == "zcode" {
			// Real launches (auto-discovered, not env-forced argv) keep the
			// coding-plan key slot healed, mirroring zcode.py's
			// ensure_and_watch(); explicit argv must not touch real state.
			go acpagents.EnsureAndWatch(os.Getenv, home, log.Printf)
		}
	}
	// ZCode's ACP wrapper only streams turns it runs itself. The desktop app
	// persists every turn to a shared SQLite store; following it keeps the
	// phone's live view in step with desktop-driven work. Scripted parity
	// mode never touches the machine.
	// DSH sessions the desktop app owns have no title in dsh-acp's list and a
	// creation-time updatedAt; the app's projection cache and transcript
	// mtime carry the truth. Read-only, never touches the app.
	if manager := server.ACPAgents["dsh"]; manager != nil && !scriptedMode {
		dshHome := acpagents.DshHome(os.Getenv, home)
		reader := dsh.NewTranscriptReader(dshHome)
		manager.NativeMeta = dsh.MetaReader(dshHome)
		manager.NativeList = func() []*jsoncompat.Object { return dsh.ListSessions(dshHome) }
		manager.NativeListExclusive = true
		manager.OwnerProbe = func(sessionID string) (owned, known bool) {
			return dsh.WriteOwner(dshHome, sessionID)
		}
		// Follow the transcript even when an ACP handle opened successfully:
		// the desktop app can keep driving the same session outside that
		// handle. A session the app owns outright falls back to the same
		// reader through NativeTranscript (read-only view).
		manager.Native = reader.Load
		manager.NativeReset = reader.Reset
		manager.NativeTranscript = reader.Load
		manager.NativeInterval = 1500 * time.Millisecond
		manager.NativeSettle = func(session *acpruntime.Session) {
			server.QueueSettleACP("dsh", session)
		}
	}
	if manager := server.ACPAgents["mcode"]; manager != nil && !scriptedMode {
		if source, err := mcode.OpenSource(mcode.DBPath(os.Getenv, home)); err == nil {
			manager.NativeTranscript = source.Load
			manager.NativeReset = source.Reset
			manager.NativeList = source.List
			manager.NativeListExclusive = true
			manager.NativeClose = source.Close
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("mcode native store: %v", err)
		}
	}
	if manager := server.ACPAgents["zcode"]; manager != nil && !scriptedMode {
		if source, err := zcode.OpenSource(acpagents.ZcodeDBPath(os.Getenv, home)); err == nil {
			source.SetMediaDir(filepath.Join(dataDir, "agent-media"))
			source.SetProcessAlive(lifecycle.ProcessAlive)
			manager.Native = source.Load
			manager.NativeReset = source.Reset
			manager.NativeTranscript = source.Load
			manager.NativeList = source.List
			manager.NativeListExclusive = true
			manager.NativeClose = source.Close
			manager.NativeMeta = source.Meta
			manager.NativeSettle = func(session *acpruntime.Session) {
				server.QueueSettleACP("zcode", session)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("zcode native store: %v", err)
		}
	}
	if manager := server.ACPAgents["kimi"]; manager != nil && !scriptedMode {
		kimiHome := os.Getenv("KIMI_CODE_HOME")
		if kimiHome == "" {
			kimiHome = filepath.Join(home, ".kimi-code")
		}
		manager.NativeList = func() []*jsoncompat.Object {
			return kimi.ListSessions(kimiHome)
		}
		manager.NativeListExclusive = true
		reader := kimi.NewTranscriptReader(kimiHome)
		manager.Native = reader.Load
		manager.NativeFresh = reader.LoadFresh
		manager.NativeTranscript = reader.Load
		manager.NativeReset = reader.Reset
		manager.NativeSettle = func(session *acpruntime.Session) {
			server.QueueSettleACP("kimi", session)
		}
		// Kimi Code rewrites state.json's updatedAt on every session/load, so
		// the startup preload restamped the recent chats as just-used after
		// each restart. The wire transcript's last event time is the real
		// last interaction; read-only, never touches the CLI.
		manager.NativeMeta = kimi.MetaReader(kimiHome)
		retries := kimi.NewRetrySource(kimiHome)
		manager.RetryStatus = retries.Status
	}
	if manager := server.ACPAgents["workbuddy"]; manager != nil && !scriptedMode {
		// codebuddy --acp implements session/load but not session/list
		// (-32601), so the CLI's own transcript store is the list source.
		manager.NativeList = func() []*jsoncompat.Object {
			return codebuddy.ListSessions(home)
		}
		manager.NativeListExclusive = true
		// WorkBuddy 桌面 App 的会话在 ~/.workbuddy，网关拉起的 codebuddy --acp
		// 用 ~/.codebuddy，无法 session/load 它们：按桌面会话只读跟随转录。
		manager.OwnerProbe = func(sessionID string) (owned, known bool) {
			return codebuddy.DesktopOwned(home, sessionID)
		}
		// 这类会话显示为 WorkBuddy；CLI 自己的会话沿用 CodeBuddy。
		manager.SessionLabel = func(sessionID string) string {
			return codebuddy.SessionLabel(home, sessionID)
		}
		cbReader := codebuddy.NewTranscriptReader(home)
		manager.NativeTranscript = cbReader.Load
		manager.NativeReset = cbReader.Reset
		// CodeBuddy CLI writes session-meta on every session/load, so the
		// startup preload restamped the recent chats as just-used after each
		// restart. The transcript's last message/tool event time is the real
		// last interaction; read-only, never touches the CLI.
		manager.NativeMeta = codebuddy.MetaReader(home)
	}
	if manager := server.ACPAgents["claude"]; manager != nil && !scriptedMode {
		// claude-agent-acp's session/list reports each transcript's mtime as
		// updatedAt, and resuming a session (the startup preload does, for
		// every recent chat) appends timestamp-less cost-state records, so a
		// restart restamped the preloaded chats as just-used. The transcript's
		// last timestamped record is the real last interaction. Read-only,
		// never touches the CLI.
		claudeRoot := claude.ProjectsRoot(os.Getenv, home)
		manager.NativeMeta = claude.MetaReader(claudeRoot)
		manager.NativeList = claude.NewSessionLister(claudeRoot).List
		manager.NativeListExclusive = true
		configureClaudeTranscript(manager, claudeRoot, filepath.Join(dataDir, "agent-media"))
		manager.TerminalWaiting = claude.TerminalWaiting(claudeRoot, lifecycle.ProcessAlive)
	}
	if manager := server.ACPAgents["opencode"]; manager != nil && !scriptedMode {
		if source, err := opencode.OpenSource(opencode.DBPath(os.Getenv, home)); err == nil {
			manager.NativeTranscript = source.Load
			manager.NativeReset = source.Reset
			manager.NativeList = source.List
			manager.NativeListExclusive = true
			manager.NativeClose = source.Close
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("opencode native store: %v", err)
		}
	}
	if !scriptedMode {
		for _, kind := range []string{"acpagent", "acpagent-review"} {
			if manager := server.ACPAgents[kind]; manager != nil {
				if history := acpagents.NewAgentHistory(manager.Command); history != nil {
					manager.NativeList, manager.NativeListExclusive = history.List, true
					manager.NativeTranscript, manager.NativeReset = history.Load, history.Reset
				}
			}
		}
	}
	if len(server.ACPAgents) > 0 {
		// Per-agent ledgers shared by every manager of the same kind. Agents
		// only report usage inside a live turn and only list a session after
		// its first turn, so these files are what keep a reopened chat's gauge
		// populated and a created-but-unused chat resolvable after a restart.
		contextUsage := acpruntime.LoadUsage(filepath.Join(dataDir, "context-usage.json"))
		createdSessions := acpruntime.LoadCreated(filepath.Join(dataDir, "created-sessions.json"))
		for kind, manager := range server.ACPAgents {
			if manager != nil {
				manager.Usage = contextUsage
				manager.Plans = server.Plans
				manager.Created = createdSessions
				manager.Kind = kind
				managedKind := kind
				manager.KeepAlive = func(sessionID string) bool {
					if server.ACPGoals == nil {
						return false
					}
					for _, candidate := range append([]string{sessionID}, manager.Aliases(sessionID)...) {
						goal, ok := server.ACPGoals.ForThread(managedKind, candidate)
						if ok && (goal.Status == acpgoal.StatusActive || goal.Status == acpgoal.StatusDispatching || goal.Status == acpgoal.StatusEvaluating || goal.Status == acpgoal.StatusWaitingInput) {
							return true
						}
					}
					return false
				}
			}
			if manager != nil && server.Jev != nil {
				manager.AutoApprove = jevApprovalHook(server.Jev, kind)
				manager.AutoContinue = jevContinueHook(server.Jev, kind)
			}
			if manager != nil {
				// Queued sends dispatch the moment a turn settles: chain the
				// queue hook onto whatever auto-continue hook is installed.
				prior := manager.AutoContinue
				managedKind := kind
				var resumeAfterSwitch func(*acpruntime.Session)
				if server.Jev != nil {
					resumeAfterSwitch = jevContinueAfterSwitchHook(server.Jev, managedKind)
				}
				quotaHook := poolQuotaHook(server.Pool, poolAuto, managedKind, manager, resumeAfterSwitch)
				manager.AutoContinue = func(session *acpruntime.Session) {
					if server.GoalSettleACP(managedKind, session) {
						return
					}
					// Quota failover owns the settle edge when it fired: the
					// resumed turn's next settle re-enters the chain.
					if quotaHook(session) {
						return
					}
					if prior != nil {
						prior(session)
					}
					server.QueueSettleACP(managedKind, session)
				}
				// Inline image blocks stream as base64; persisting them under the
				// data dir gives the phone a previewable path per session.
				manager.MediaDir = filepath.Join(dataDir, "agent-media")
			}
		}
		sort.Strings(enabled)
		log.Printf("agents enabled: %s", strings.Join(enabled, ", "))
		// Idle ACP sessions hold one child process each; sweep them like the
		// Python maintain loop's 300s eviction once nobody is reading them.
		// （§12 阶段四：Server 化补停止通道，关停序列可优雅退出。）
		server.StartIdleSweeper()
	}
	creations, creationsErr := httpd.LoadCreations(filepath.Join(dataDir, "creations.json"))
	if creationsErr != nil {
		log.Fatalf("creations ledger: %v", creationsErr)
	}
	server.Creations = creations
	server.RegisterCodexCLIThreads()
	// Durable feature ledgers: queued sends, hidden (deleted) sessions and
	// fork origins survive restarts like Python's submissions/actions files.
	queue, queueErr := httpd.LoadSubmissions(filepath.Join(dataDir, "submissions.json"))
	if queueErr != nil {
		log.Fatalf("submissions ledger: %v", queueErr)
	}
	server.Queue = queue
	// 过期上传清理要靠提交账本判断哪些附件仍被待处理发送引用，故在账本
	// 加载后启动。
	server.StartUploadGC()
	activity, activityErr := httpd.LoadActivity(filepath.Join(dataDir, "session-activity.json"))
	if activityErr != nil {
		log.Fatalf("session activity ledger: %v", activityErr)
	}
	server.Activity = activity
	followUps, followUpsErr := httpd.LoadFollowUps(filepath.Join(dataDir, "follow-ups.json"))
	if followUpsErr != nil {
		log.Fatalf("follow-up ledger: %v", followUpsErr)
	}
	server.FollowUps = followUps
	goalCommands, goalErr := httpd.NewGoalLedger(filepath.Join(dataDir, "goal-commands.json"))
	if goalErr != nil {
		log.Fatalf("goal command ledger: %v", goalErr)
	}
	server.GoalCmds = goalCommands
	server.Hidden = httpd.LoadHiddenSessions(filepath.Join(dataDir, "hidden-sessions.json"))
	server.HiddenProjects = httpd.LoadHiddenProjects(filepath.Join(dataDir, "hidden-projects.json"))
	server.Forks = httpd.LoadForks(filepath.Join(dataDir, "forks.json"))
	// Team 编排（docs/team-orchestration-plan.md §8.3 启动顺序）：账本与
	// journal 先装配，事件投影从 journal 预热后再对账恢复；恢复期产生的
	// journal 事件经 OnEvent 继续进入投影。全部注入在任何 ServeHTTP 之前
	//（Server 字段构造后直赋、无同步）。
	teamJournal, teamJournalErr := openTeamJournal(filepath.Join(dataDir, "team-journal.jsonl"))
	if teamJournalErr != nil {
		log.Fatalf("team journal: %v", teamJournalErr)
	}
	teamStore := team.LoadStore(filepath.Join(dataDir, "teams.json"), filepath.Join(dataDir, "team-runs.json"))
	if teamStore.RunsLedgerCorrupt() {
		// §8.1：team-runs.json 只是可重建的查询快照，journal 才是事实
		// 来源。损坏原件已在 LoadStore 内改名留存，此处按 journal 事实
		// 重建可恢复的 Run 记录。
		if events, replayErr := teamJournal.Replay(); replayErr != nil {
			log.Printf("team 运行账本损坏且 journal 重放失败，Run 记录按空账本启动: %v", replayErr)
		} else {
			teamStore.RebuildRunsFromJournal(events)
		}
	}
	server.TeamStore = teamStore
	// TeamJournal 供 /stats 端点全量重放 journal（§12 阶段四：内存投影每
	// Run 只留 500 条，长 Run 的早期事件只在磁盘）；与 TeamStore 同源装配。
	server.TeamJournal = teamJournal
	// 持久输入队列（docs/team-demand-queue-plan.md §3，阶段 1）：独立 journal
	//（team-inputs.jsonl）+ 可重建快照（team-inputs.json）；queueVersion:2
	// 入口先记账再返回，旧 TeamInput 路径不受影响。
	inputJournal, inputJournalErr := openTeamJournal(filepath.Join(dataDir, "team-inputs.jsonl"))
	if inputJournalErr != nil {
		log.Fatalf("team input journal: %v", inputJournalErr)
	}
	server.TeamInputs = team.LoadInputLedger(filepath.Join(dataDir, "team-inputs.json"), inputJournal)
	server.TeamFeeds = httpd.NewTeamFeedRegistry(teamJournal, teamStore)
	teamQueue, teamResolver := httpd.NewTeamAdapters(server)
	server.Teams = team.NewService(teamStore, teamJournal, teamQueue, teamResolver)
	server.Teams.SwarmRunner = &swarmeval.Runner{Root: filepath.Join(dataDir, "team-artifacts")}
	// 网关所有团队同时在用的工作线会话总上限（docs/team-member-profiles-design.md
	// §5）：每个 ACP 会话一个子进程，20 路并行叠加多个团队时防进程/内存失控。
	server.Teams.MaxLiveSessions = teamMaxLiveSessions()
	// 输入路由器（阶段 2）：账本装配后重泵全部 Team——崩溃窗口里停在
	// routing 的输入按 intent 对账补齐（inputroute.go 的幂等创建路径）。
	server.Teams.SetInputs(server.TeamInputs)
	server.TeamQueueAutoRoute = true
	// 审查版本绑定（阶段 5）：共享 cwd 的 git 指纹（rev-parse HEAD + diff
	// 哈希）——审查派发与验证执行据此绑定工作区版本。
	server.Teams.Fingerprints = httpd.NewGitFingerprinter()
	for _, teamRow := range teamStore.Teams() {
		server.Teams.RoutePendingInputs(teamRow.ID)
	}
	server.Teams.Transcripts = httpd.NewTeamTranscriptSource(server)
	server.Teams.LeadBriefing = httpd.NewTeamLeadBriefingSource(server)
	// worktree 注册表（§6.4 + §16 默认决策 6）：注册/列表端点与 Service 的
	// Resolve/HeadRevision/Diff/Cleanup 共用同一实例（一份注册表文件）。
	teamWorkspaces := httpd.NewTeamWorkspaceRegistry(filepath.Join(dataDir, "team-workspaces.json"))
	server.TeamWorkspaceRegistry = teamWorkspaces
	server.Teams.Workspaces = teamWorkspaces
	server.Teams.OnEvent = server.TeamFeeds.Ingest
	// 手机伴侣后端（docs/ios.md 的下一阶段）：通知收件箱 feed（长轮询数据
	// 面）+ 原生推送注册表。事件源复用团队 Run 通知漏斗——OnRunStatus 同时
	// 落 ntfy/Bark 账本与收件箱 feed，不另建平行扫描。
	mobileFeed := notifications.NewMobileEvents(dataDir)
	server.Mobile = mobileFeed
	server.MobilePush = notifications.NewMobilePush(dataDir, mobileFeed)
	server.MobilePush.SessionValidator(func(key string) bool { return server.Auth.SessionValidKey(key) })
	server.ComputerName, _ = os.Hostname()
	advertiser := lan.NewMDNSAdvertiser()
	advertiserStop := make(chan struct{})
	advertiserDone := make(chan struct{})
	go func() {
		defer close(advertiserDone)
		defer advertiser.Stop()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		var previous *lan.AdvertiseSpec
		for {
			spec := gatewayAdvertiseSpec(dataDir, port, server.ComputerName, authenticator.DeviceID(), gatewayHasTrustedDevice(authenticator))
			if previous == nil || !reflect.DeepEqual(*previous, spec) {
				if err := advertiser.Update(spec); err != nil {
					log.Printf("局域网发现广播不可用: %v", err)
					previous = nil
				} else {
					copy := spec
					previous = &copy
				}
			}
			select {
			case <-ticker.C:
			case <-advertiserStop:
				return
			}
		}
	}()
	// Run 通知（编排计划 §12 阶段四工作项 3/5，§6.3/§9）：完成/失败/取消/
	// 停止/waiting_input 事件经 ntfy/Bark 推送（click deep link），stall 只
	// 通知不停止。OnRunStatus 在 run 状态事件落账点同步回调（notify.go 的
	// commitRun 收口）——先装配再 RecoverAll：恢复期对账产生的 waiting_input
	// 迁移（recovery.go）同样入账，重启补发由下方水位扫描兜底。
	runNotifyLedger := notifications.NewRunNotificationLedger(dataDir)
	server.Teams.OnRunStatus = func(runID, kind string) {
		recordTeamRunNotification(runNotifyLedger, teamStore, runID, kind, time.Now())
		appendTeamRunMobileEvent(mobileFeed, teamStore, runID, kind, time.Now())
	}
	if err := server.TeamFeeds.PrimeFromJournal(); err != nil {
		log.Printf("team 事件投影预热失败: %v", err)
	}
	if err := server.Teams.RecoverAll(); err != nil {
		log.Printf("team 运行恢复失败: %v", err)
	}
	// 启动补发扫描（评审缺失项④：水位定案）：优雅关停时账本记下 watermark，
	// 重启后只考虑 UpdatedAt≥watermark−5min 的 Run（停机期间完结的 Run 覆盖
	// 在内）；送达痕迹（7 天内）仍在的跳过——两道合并后扫描集合有界
	// （team-runs.json 不裁剪，无水位会随历史 Run 无界轰炸，评审问题⑤）。
	// 首启（从未优雅关停、水位为零）不回扫历史。stall 不参与补发（运行期
	// 事实，补发只会轰炸）。
	backfillTeamRunNotifications(runNotifyLedger, teamStore, time.Now())
	// 补发 worker（仿 outcomeWorker 的 StartPublisher 形态）：每分钟对未达
	// 通知重试，带每键指数退避（stall 类下限 20 分钟）；Record 即时唤醒，
	// 首次尝试不必等整周期。启动即 reconcile 一次，上方扫描补记的行随首轮
	// 立即发出。
	runNotifyWorker := runNotifyLedger.StartWorker(time.Minute, notifications.NewPublisher(nil))
	// 定时触发（编排计划 §12 阶段四工作项 1）：team-schedules.json 账本 +
	// 按 tick 扫描的触发器。装配在 RecoverAll 之后——先让既有 Run 回到可
	// 确认状态，到期判定才不会撞上恢复前的假非终态；启动首轮 sweep 兼作
	// PendingTriggerID 的 journal 回扫对账（崩溃/重启不重复触发）。CreateRun
	// 恒传新 runID（每次触发都是全新 Run）、autoPlan=false 与
	// scheduledFrom=triggerID（打标可追溯，触发幂等由 journal 裁决）。
	teamSchedules := team.LoadScheduleStore(filepath.Join(dataDir, "team-schedules.json"))
	// TeamSchedules 供 /api/teams/:id/schedule 配置端点读写（§12 阶段四
	// 工作项 1 的 HTTP 配置面）；与触发器共用同一份账本——单实例、单事实
	// 来源，HTTP 写与调度器读天然互见（账本自身的锁串行化）。
	server.TeamSchedules = teamSchedules
	teamScheduler := team.NewScheduler(teamSchedules, teamStore, teamJournal,
		func(scheduledTeam *team.Team, goal, mode, collect string, verifyCommand []string, plan []team.PlanTaskInput, scheduledFrom string) (*team.Run, error) {
			return server.Teams.CreateRun(scheduledTeam, "", goal, mode, collect, verifyCommand, plan, false, scheduledFrom)
		})
	teamScheduler.Start()
	// 运行中状态刷新（编排计划 §12 阶段四工作项 2）：周期对全部 waiting_input
	// Run 依次 RefreshRun——收养在途任务的 watcher（重启后重新有人观察）+
	// outcome_unknown 任务只读重探（探到确定事实才单向纠正，绝不重发、不改
	// run 状态）。装配在 RecoverAll 之后；间隔默认 60s，env
	// GATEWAY_TEAM_RECONCILE_SECONDS 可调（正整数秒）。
	server.Teams.StartReconciler(teamReconcileIntervalFromEnv(os.Getenv))
	server.StartQueueWorker()
	controller, controlErr := lifecycle.NewController(dataDir, os.Getpid(), instanceID)
	if controlErr != nil {
		log.Fatalf("control file: %v", controlErr)
	}
	outcomeLedger := notifications.NewOutcomeLedger(dataDir)
	outcomeLedger.FallbackBase = notificationFallbackBase(fixedBase, server)
	outcomeLedger.AgentLabel = func(host, id string) string {
		provider := mobileFeed.ProviderOf(&notifications.MobileEvent{Host: host, ThreadID: id})
		if manager := server.ACPAgents[provider]; manager != nil {
			return manager.Label
		}
		if host == "local" {
			for _, manager := range server.ACPAgents {
				if manager != nil && manager.Knows(id) {
					return manager.Label
				}
			}
		}
		return "Codex"
	}
	outcomeCtx, stopOutcomes := context.WithCancel(context.Background())
	outcomeDone := outcomeLedger.StartPublisher(outcomeCtx, time.Minute, notifications.NewPublisher(nil))
	// 推送 drain：每设备独立游标与退避；慢/离线设备只推迟自己（每设备
	// next/attempts 记账，互不持有锁等待）。收件箱开关关闭时整轮跳过。
	pushStop, pushDone := server.MobilePush.StartWorker(time.Minute,
		func() bool { return notifications.MobileInboxEnabled(dataDir) })
	server.StartDiscovery()
	go server.PreloadRecentSessions()
	httpServer := &http.Server{Handler: server}
	httpServer.RegisterOnShutdown(server.CloseStreams)
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if controller.StopRequested() {
					stopOutcomes()
					_ = httpServer.Shutdown(context.Background())
					return
				}
			case <-shutdown:
				stopOutcomes()
				_ = httpServer.Shutdown(context.Background())
				return
			}
		}
	}()
	serveErrors := make(chan error, len(listeners))
	for _, listener := range listeners {
		go func(opened net.Listener) {
			serveErrors <- httpServer.Serve(opened)
		}(listener)
	}
	log.Printf("gateway listening on %s", strings.Join(addresses, ","))
	err := <-serveErrors
	stopOutcomes()
	if err != nil && err != http.ErrServerClosed {
		_ = httpServer.Shutdown(context.Background())
	}
	// 后台循环按序优雅退出（§12 阶段四：此前 queue worker 与 idle sweeper 是
	// 裸 ticker goroutine，进程关停只能靠整体退出）：HTTP 已停 → 队列 worker
	// → 空闲 sweeper → 过期上传清理 → team 对账 reconciler → 定时触发 →
	// 会话发现；其余收尾随后。
	server.StopQueueWorker()
	server.StopIdleSweeper()
	server.StopUploadGC()
	// ! 命令的结果只能由本进程入队：关停时终止仍在运行的命令。
	server.StopShellRuns()
	server.Teams.StopReconciler()
	// 定时触发器优雅退出（ctx 取消 + 等待循环返回，仿 accpool Poller）：
	// sweep 中断处即停，进行中的触发留标记，重启后按 journal 回扫收尾。
	teamScheduler.Stop()
	close(advertiserStop)
	<-advertiserDone
	server.StopDiscovery()
	<-outcomeDone
	// Run 通知收尾：等待在途投递结束，再把未入账事实与关停水位一同保存。
	// 保存失败沿用旧水位，重启扫描按已落盘的送达痕迹去重。
	runNotifyWorker.Close()
	if err := runNotifyLedger.SetWatermark(time.Now()); err != nil {
		log.Printf("team run 通知水位更新失败: %v", err)
	}
	close(pushStop)
	<-pushDone
	mobileFeed.Close()
	poolPoller.Stop()
	if quickTunnel != nil {
		quickTunnel.Close()
	}
	for _, forward := range sshForwards {
		forward.Close()
	}
	controller.Close()
	if err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func gatewayLANDiscovery(dataDir string) bool {
	switch os.Getenv("GATEWAY_LAN_DISCOVERY") {
	case "1":
		return true
	case "0":
		return false
	}
	enabled := false
	lanEnabled := true
	if raw, err := os.ReadFile(filepath.Join(dataDir, "desktop.json")); err == nil {
		if value, decodeErr := jsoncompat.Unmarshal(raw); decodeErr == nil {
			if root, ok := value.(*jsoncompat.Object); ok {
				if flag, ok := root.MustGet("lanDiscovery").(bool); ok {
					enabled = flag
				}
				if flag, ok := root.MustGet("lan").(bool); ok {
					lanEnabled = flag
				}
			}
		}
	}
	return enabled && lanEnabled
}

func gatewayHasTrustedDevice(authenticator *auth.Auth) bool {
	found := false
	authenticator.EachSession(func(_ string, session *jsoncompat.Object) bool {
		trusted, _ := session.MustGet("trustedDevice").(bool)
		found = trusted
		return !found
	})
	return found
}

func gatewayAdvertiseInterfaces(dataDir string) []net.Interface {
	selected := map[string]bool{}
	for _, address := range gatewayListenAddresses(dataDir) {
		ip := net.ParseIP(address)
		if ip != nil && ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			selected[ip.String()] = true
		}
	}
	interfaces, _ := net.Interfaces()
	result := []net.Interface{}
	for _, iface := range lan.PublishableInterfaces(interfaces) {
		addresses, _ := iface.Addrs()
		for _, raw := range addresses {
			ip := net.ParseIP(strings.Split(raw.String(), "/")[0])
			if ip != nil && selected[ip.String()] {
				result = append(result, iface)
				break
			}
		}
	}
	return result
}

func gatewayAdvertiseSpec(dataDir string, port int, instance, deviceID string, trusted bool) lan.AdvertiseSpec {
	interfaces := gatewayAdvertiseInterfaces(dataDir)
	return lan.AdvertiseSpec{
		Enabled:    gatewayLANDiscovery(dataDir) && trusted && strings.TrimSpace(instance) != "" && len(interfaces) > 0,
		Service:    lan.ServiceType,
		Instance:   lan.InstanceName(instance),
		DeviceID:   deviceID,
		Port:       port,
		Interfaces: interfaces,
	}
}

func gatewayDynamicLAN(dataDir string) bool {
	if raw, err := os.ReadFile(filepath.Join(dataDir, "desktop.json")); err == nil {
		if value, decodeErr := jsoncompat.Unmarshal(raw); decodeErr == nil {
			if root, ok := value.(*jsoncompat.Object); ok {
				if lan, ok := root.MustGet("lan").(bool); ok && !lan {
					return false
				}
				if values, ok := root.MustGet("lanAddresses").(*jsoncompat.Array); ok && len(values.Items) > 0 {
					return false
				}
			}
		}
	}
	return true
}

func gatewayCurrentHost(dataDir string, port int, host string) bool {
	address, portValue, err := net.SplitHostPort(host)
	if err != nil || portValue != strconv.Itoa(port) {
		return false
	}
	for _, current := range gatewayListenAddresses(dataDir) {
		if address == current {
			return true
		}
	}
	return false
}

func gatewayNativeCandidates(dataDir string, port int) []string {
	candidates := []string{}
	for _, address := range gatewayListenAddresses(dataDir) {
		ip := net.ParseIP(address)
		if ip == nil || ip.IsLoopback() {
			continue
		}
		candidates = append(candidates, "http://"+net.JoinHostPort(address, strconv.Itoa(port)))
	}
	return candidates
}

// gatewayListenAddresses mirrors the desktop network defaults without
// depending on a Python helper. Explicit lanAddresses are honored exactly;
// when omitted, all non-loopback interface addresses are selected.
func gatewayListenAddresses(dataDir string) []string {
	lan := true
	localAccess := true
	var selected []string
	if raw, err := os.ReadFile(filepath.Join(dataDir, "desktop.json")); err == nil {
		if value, decodeErr := jsoncompat.Unmarshal(raw); decodeErr == nil {
			if root, ok := value.(*jsoncompat.Object); ok {
				if flag, ok := root.MustGet("lan").(bool); ok {
					lan = flag
				}
				if flag, ok := root.MustGet("localAccess").(bool); ok {
					localAccess = flag
				}
				if values, ok := root.MustGet("lanAddresses").(*jsoncompat.Array); ok {
					for _, item := range values.Items {
						if address, ok := item.(string); ok && net.ParseIP(address) != nil {
							selected = append(selected, address)
						}
					}
				}
			}
		}
	}
	if !lan {
		return []string{"127.0.0.1"}
	}
	if len(selected) == 0 {
		interfaces, _ := net.Interfaces()
		for _, iface := range interfaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addresses, _ := iface.Addrs()
			for _, raw := range addresses {
				value := strings.Split(raw.String(), "/")[0]
				ip := net.ParseIP(value)
				if ip != nil && !ip.IsLinkLocalUnicast() {
					selected = append(selected, value)
				}
			}
		}
	}
	if localAccess {
		selected = append([]string{"127.0.0.1"}, selected...)
	}
	if len(selected) == 0 {
		selected = []string{"127.0.0.1"}
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(selected))
	for _, address := range selected {
		if !seen[address] {
			seen[address] = true
			result = append(result, address)
		}
	}
	return result
}

// teamReconcileIntervalFromEnv 解析 team 对账刷新循环的间隔（编排计划 §12
// 阶段四工作项 2）：env GATEWAY_TEAM_RECONCILE_SECONDS 取正整数秒，未设置/
// 非法/非正一律回 team.DefaultReconcileInterval（默认 60s；非法值不打断启动，
// 回默认即可观察可修）。
func teamReconcileIntervalFromEnv(getenv func(string) string) time.Duration {
	if raw := getenv("GATEWAY_TEAM_RECONCILE_SECONDS"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	return team.DefaultReconcileInterval
}

// recordTeamRunNotification 是 OnRunStatus 回调的主体（§12 阶段四工作项
// 3/5）：从 store 补读 Run（事件落账点之后，快照已是终局形态），经
// team.RunNotificationText 组装标题（goal 截 60 rune+任务计数+结果摘要）并
// 写入 Run 通知账本——键=run+kind 幂等去重，实际发送与退避在账本 worker。
// 回调在 Run 的 state.mu 下同步执行，只做读 store+写账本；Run 已被删除
// （随 Team 级联）时静默跳过。
func recordTeamRunNotification(ledger *notifications.RunNotificationLedger, store *team.Store, runID, kind string, at time.Time) {
	run := store.Run(runID)
	if run == nil {
		return
	}
	title, body := team.RunNotificationText(run, store.Team(run.TeamID), kind)
	if title == "" {
		return
	}
	if err := ledger.Record(runID, run.TeamID, kind, title, body, at); err != nil {
		log.Printf("team run %s 通知记账失败（%s，待 worker 重试写入）: %v", runID, kind, err)
	}
}

// appendTeamRunMobileEvent 把团队 Run 状态事件投影进手机收件箱 feed：
// 与 recordTeamRunNotification 同一漏斗（OnRunStatus），ntfy/Bark 账本之外
// 的第三目的地。深链指向主控成员会话（threadId=主控 SessionID）；幂等键
// 与 Run 账本同形（runID+kind），漏斗重放不会重复入箱；可重复类别
// （waiting_input/stall）的键再带发生时刻，同一 Run 的每次停靠各入箱一次。kind 映射上游收件
// 约定：waiting_input→request（等待确认），failed/stall→attention，
// completed/cancelled/stopped→completion。
func appendTeamRunMobileEvent(feed *notifications.MobileEvents, store *team.Store, runID, kind string, at time.Time) {
	run := store.Run(runID)
	if run == nil {
		return
	}
	title, body := team.RunNotificationText(run, store.Team(run.TeamID), kind)
	if title == "" {
		return
	}
	inboxKind := "completion"
	switch kind {
	case runnotification.RunNotifyWaitingInput:
		inboxKind = "request"
	case runnotification.RunNotifyFailed, runnotification.RunNotifyStall:
		inboxKind = "attention"
	}
	provider, thread := "codex", ""
	if group := store.Team(run.TeamID); group != nil {
		for index := range group.Members {
			member := &group.Members[index]
			if member.ID == group.LeadID && member.Enabled {
				provider, thread = member.AgentKind, group.LeadSessionID
				break
			}
		}
	}
	if thread == "" {
		// 没有可用主控会话时退回 run 标识：事件仍可读，只是深链不可用。
		thread = runID
	}
	keys := []string{"run", runID, kind}
	if runnotification.Recurring(kind) {
		keys = append(keys, strconv.FormatInt(at.UnixNano(), 10))
	}
	if err := feed.Append(keys, thread, "local", title, body, inboxKind, provider); err != nil {
		log.Printf("team run %s 收件箱写入失败（%s）: %v", runID, kind, err)
	}
}

// backfillTeamRunNotifications 是水位制启动补发扫描（评审缺失项④）：把
// team-runs.json 快照里 UpdatedAt 落在水位窗口（≥watermark−5min）内的终态/
// waiting_input Run 投影成补发候选（文案组装复用 RunNotificationText），
// 交给 ledger.Backfill 裁决——送达痕迹仍在的跳过、首启无水位不回扫。
// PrimeFromJournal 只喂 TeamFeed 不重放 OnEvent，运行期挂点对停机期间完结
// 的 Run 无能为力，靠本扫描自建「未通知」索引（勘察结论）。
func backfillTeamRunNotifications(ledger *notifications.RunNotificationLedger, store *team.Store, now time.Time) {
	candidates := []notifications.RunBackfillCandidate{}
	for _, run := range store.Runs() {
		if run.IsIssueClassificationOnly() {
			continue
		}
		kind := team.RunNotificationKindOfStatus(run.Status)
		if kind == "" {
			continue
		}
		title, body := team.RunNotificationText(run, store.Team(run.TeamID), kind)
		if title == "" {
			continue
		}
		candidates = append(candidates, notifications.RunBackfillCandidate{
			RunID:     run.ID,
			TeamID:    run.TeamID,
			Kind:      kind,
			UpdatedAt: run.UpdatedAt,
			Title:     title,
			Body:      body,
		})
	}
	if recorded := ledger.Backfill(now, notifications.RunBackfillMargin, candidates); recorded > 0 {
		log.Printf("team run 通知补发扫描：%d 条待发通知已入账", recorded)
	}
}

// sessionArtifactRoots extends a session's artifact roots with Claude Code's
// memory directory and the system temp directories: agents routinely save
// screenshots and scratch output under /tmp (or $TMPDIR), and a reply linking
// them should render instead of degrading to plain text. Only files a reply
// actually references are exposed; nonexistent roots are skipped by Roots.
func sessionArtifactRoots(cwd string) []string {
	return append(claudeArtifactRoots(cwd), tempArtifactRoots()...)
}

func tempArtifactRoots() []string {
	roots := []string{os.TempDir()}
	if filepath.Separator == '/' && filepath.Clean(os.TempDir()) != "/tmp" {
		roots = append(roots, "/tmp")
	}
	return roots
}

// claudeArtifactRoots lets a chat link Claude Code's own auto-memory notes for
// its cwd (projects/<slug>/memory); other projects' memory stays outside the
// session roots. Resolved per call so CLAUDE_CONFIG_DIR is honored like the
// other Claude readers.
func claudeArtifactRoots(cwd string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	if dir := claude.MemoryDir(claude.ProjectsRoot(os.Getenv, home), cwd); dir != "" {
		return []string{dir}
	}
	return nil
}

// openTeamJournal 打开团队 journal；中途损坏时先完整备份、丢弃坏记录后重新打开，
// 而不是让整个网关启动失败（与团队无关的功能也会一并不可用）。修复仍失败才返回错误。
func openTeamJournal(path string) (*team.Journal, error) {
	journal, err := team.OpenJournal(path)
	if err == nil {
		return journal, nil
	}
	log.Printf("team journal 损坏，尝试修复: path=%s err=%v", path, err)
	kept, dropped, backup, repairErr := team.RepairJournal(path)
	if repairErr != nil {
		return nil, fmt.Errorf("%v；修复失败: %w", err, repairErr)
	}
	if dropped > 0 {
		log.Printf("team journal 已修复：保留 %d 条、丢弃 %d 条无法读取的记录，原文件备份 %s，丢弃明细（缺口清单）%s", kept, dropped, backup, backup+".dropped.json")
	} else {
		log.Printf("team journal 已修复：保留 %d 条记录，原文件备份 %s", kept, backup)
	}
	return team.OpenJournal(path)
}

// teamMaxLiveSessions 读取 GATEWAY_TEAM_MAX_LIVE_SESSIONS（默认 24；0 不限）。
func teamMaxLiveSessions() int {
	if value := strings.TrimSpace(os.Getenv("GATEWAY_TEAM_MAX_LIVE_SESSIONS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed >= 0 {
			return parsed
		}
		log.Printf("GATEWAY_TEAM_MAX_LIVE_SESSIONS 无效（%q），使用默认 24", value)
	}
	return 24
}
