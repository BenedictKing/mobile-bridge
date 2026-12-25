// Package httpd is the Go port of bridge/httpd.py's request pipeline:
// host/origin validation, the auth + CSRF gate, embedded assets, production
// session routes, JSON output with Python-default separators, and error
// mapping. The HTTP differential golden is the compatibility gate.
package httpd

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/account"
	"github.com/BenedictKing/mobile-bridge/internal/accpool"
	"github.com/BenedictKing/mobile-bridge/internal/acpgoal"
	"github.com/BenedictKing/mobile-bridge/internal/acpruntime"
	"github.com/BenedictKing/mobile-bridge/internal/auth"
	"github.com/BenedictKing/mobile-bridge/internal/codex"
	"github.com/BenedictKing/mobile-bridge/internal/command"
	"github.com/BenedictKing/mobile-bridge/internal/conventions"
	"github.com/BenedictKing/mobile-bridge/internal/goal"
	"github.com/BenedictKing/mobile-bridge/internal/jev"
	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/notifications"
	"github.com/BenedictKing/mobile-bridge/internal/planstore"
	"github.com/BenedictKing/mobile-bridge/internal/store"
	"github.com/BenedictKing/mobile-bridge/internal/subagents"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/BenedictKing/mobile-bridge/internal/textutil"
	"github.com/BenedictKing/mobile-bridge/internal/uploads"
	"github.com/BenedictKing/mobile-bridge/internal/usersettings"
	"github.com/google/uuid"
)

const contentTypeJSON = "application/json; charset=utf-8"

// contentSecurityPolicy is the shell CSP shared by every output() response
// and the SSE stream: frame-src 'self' admits the same-origin /files iframe
// previews while frame-ancestors 'none' still blocks third-party framing.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

// Bridge supplies the business responses behind the routes.
type Bridge interface {
	SessionsList() any
	AccountsPublic() any
}

type stubBridge struct{}

func (stubBridge) SessionsList() any {
	sessions := jsoncompat.NewObject()
	sessions.Set("sessions", &jsoncompat.Array{})
	sessions.Set("unavailableHosts", &jsoncompat.Array{})
	return sessions
}

func (stubBridge) AccountsPublic() any {
	public := jsoncompat.NewObject()
	public.Set("accounts", &jsoncompat.Array{})
	public.Set("activeId", nil)
	switchState := jsoncompat.NewObject()
	switchState.Set("phase", "idle")
	public.Set("switch", switchState)
	public.Set("canSwitch", true)
	return public
}

// Server mirrors GatewayServer's request-facing behavior.
type Server struct {
	streamsClosed    chan struct{}
	streamsCloseOnce sync.Once
	Auth             *auth.Auth
	Creations        *creations
	Queue            *submissions
	Activity         *activityStore
	FollowUps        *followUpStore
	GoalCmds         *goalLedger
	ACPGoals         *acpgoal.Store
	Plans            *planstore.Store
	Hidden           *hiddenSessions
	// agentModels 按 Agent 缓存模型目录（团队能力档设置用，team_profiles.go）。
	agentModels      *agentModelCache
	HiddenProjects   *hiddenProjects
	Forks            *forkLedger
	WebFS            fs.FS
	assets           *staticAssetSet
	InstanceID       string
	Port             int
	LocalHosts       map[string]bool // "127.0.0.1:port", "localhost:port"
	Hosts            map[string]bool
	Origins          map[string]bool
	AllowHost        func(string) bool
	AllowOrigin      func(string) bool
	QuickOrigin      func() string // Current HTTPS origin of this gateway's connected Quick Tunnel.
	NativeCandidates func() []string
	ComputerName     string
	// Mobile 是手机伴侣收件箱（/api/mobile/events 数据面）；main.go 装配。
	Mobile          *notifications.MobileEvents
	MobilePush      *notifications.MobilePush
	Bridge          SessionBridge
	Store           *store.SessionStore
	Codex           *codex.Bridge
	CodexHome       string
	SecureHosts     map[string]bool // netloc of trusted HTTPS origins (secure_hosts)
	DirectByPublic  map[string]string
	PublicByDirect  map[string]string
	directGrants    *directGrantStore
	Uploads         *uploads.Manager
	CodexMediaDir   string
	ACP             *acpruntime.Manager
	ACPAgents       map[string]*acpruntime.Manager
	NotificationDir string
	Jev             *jev.Settings
	Conventions     *conventions.Settings
	UserSettings    *usersettings.Settings
	Account         *account.Manager
	Pool            *accpool.Manager
	Goal            *goal.Manager
	// Team 编排（docs/team-orchestration-plan.md §10）：服务、账本与每 Run
	// 事件投影由 main.go 装配（构造后直赋，必须在任何 ServeHTTP 之前完成）。
	Teams     *team.Service
	TeamStore team.TeamStore
	TeamFeeds *TeamFeedRegistry
	// TeamInputs 是持久输入队列账本（docs/team-demand-queue-plan.md §3，
	// 阶段 1）：{dataDir}/team-inputs.jsonl 事实 + team-inputs.json 快照，
	// main.go 构造后直赋；未装配（nil）时 queueVersion:2 入口报 409，旧
	// TeamInput 路径不受影响。
	TeamInputs *team.InputLedger
	// TeamQueueAutoRoute 控制受理后是否自动泵路由（阶段 2 灰度开关）：
	// main.go 置 true（无歧义输入自动派发）；测试环境保持 false 以获得
	// 确定的排队态，路由用例显式置 true 或直调 RoutePendingInputs。
	TeamQueueAutoRoute bool
	// TeamWorkspaceRegistry 是 /api/teams/workspaces 注册/列表端点的读写面
	//（§6.4 + §16 默认决策 6），与 Service.Workspaces 共用同一份
	// {dataDir}/team-workspaces.json；main.go 构造后直赋，未装配（nil）时
	// 端点报 409。
	TeamWorkspaceRegistry *TeamWorkspaceRegistry
	// TeamJournal 是 team-journal.jsonl 的只读出口（§12 阶段四：/stats 统计
	// 必须走 journal.Replay 全量事件——内存投影每 Run 只留最近 500 条，长
	// Run 的早期事件只在磁盘）。main.go 与 TeamStore 同源装配。
	TeamJournal *team.Journal
	// TeamSchedules 是 /api/teams/:id/schedule 配置端点的读写面（§12 阶段
	// 四工作项 1 的 HTTP 配置面），与定时触发器（team.Scheduler）共用同一份
	// {dataDir}/team-schedules.json；main.go 构造后直赋，未装配（nil）时
	// 端点报 409。
	TeamSchedules *team.ScheduleStore
	// teamSchedulePuts* 是 schedule PUT 的 requestId 幂等重放登记（照 Team
	// 创建先例：同 id 同内容 duplicate、异内容 400；schedule 的存储键是
	// teamID 而非 requestId，故在内存另记指纹，FIFO 封顶防无界增长）。
	teamSchedulePutsMu    sync.Mutex
	teamSchedulePuts      map[string]teamSchedulePutRecord
	teamSchedulePutsOrder []string
	// TeamChangesWait 是 changes 端点长轮询的等待上限（sessions.go 的
	// sessionRouteChanges 同款 12s）。仅测试用：生产保持零值走默认。
	TeamChangesWait time.Duration
	Commands        *command.Ledger
	threadCommands  command.Serial
	projectionsMu   sync.Mutex
	projections     map[string]*projectionSlot // per-thread timeline + lock
	artifactMu      sync.Mutex
	artifactCache   map[string]*artifactMemo
	// ArtifactRoots 由 cmd/gateway 注入：返回某个会话 cwd 额外可信的产物目录
	// （如 Claude Code 该 cwd 的自动记忆目录）。适配器包只能由组合根引用，
	// 因此不在 artifacts 内直接推导。nil 表示没有额外目录。
	ArtifactRoots  func(cwd string) []string
	desktopMu      sync.Mutex
	desktopPaths   map[string]map[string]string
	subagentOnce   sync.Once
	codexSubagents *subagents.Flattener
	discovery      *listDiscovery
	// SSH 远端读取（remote_hosts.go）：每主机一个只读 reader 与失败退避；
	// remoteRun 仅测试替换，生产为 nil 走 store.SSHRunner。
	remoteMu     sync.Mutex
	remoteStores map[string]*store.RemoteStore
	remoteFailed map[string]remoteFailure
	remoteRun    store.RemoteRunner
	// queueWorker / idleSweeper / uploadGC 是 Python maintain loop 的几部分
	// （3s 排队派发、30s 空闲会话清扫、60s 过期上传清理）的启停句柄（§12
	// 阶段四：补停止通道，关停序列可优雅退出）。main.go 在任何 ServeHTTP
	// 之前 Start、HTTP 关停后 Stop，与 discovery 同款无锁装配惯例。
	queueWorker *maintainLoop
	idleSweeper *maintainLoop
	uploadGC    *maintainLoop
	// shellThreads 按会话保存 ! 命令的运行记录（shell_run.go）：卡片状态随时间线
	// meta 下发，命令结束后由网关把结果入队。只在内存中，网关重启即清空。
	shellMu      sync.Mutex
	shellThreads map[string]*shellRunThread
	shellChanged chan struct{} // closed on every run change; see shellRunWatch
}

func New(authenticator *auth.Auth, webFS fs.FS, port int, instanceID string) *Server {
	server := &Server{Auth: authenticator, WebFS: webFS, Port: port, InstanceID: instanceID, agentModels: &agentModelCache{},
		streamsClosed: make(chan struct{}),
		LocalHosts: map[string]bool{"127.0.0.1:" + strconv.Itoa(port): true,
			"localhost:" + strconv.Itoa(port): true},
		Hosts: map[string]bool{"127.0.0.1:" + strconv.Itoa(port): true,
			"localhost:" + strconv.Itoa(port): true},
		Origins: map[string]bool{"http://127.0.0.1:" + strconv.Itoa(port): true,
			"http://localhost:" + strconv.Itoa(port): true},
		SecureHosts:    map[string]bool{},
		DirectByPublic: map[string]string{}, PublicByDirect: map[string]string{},
		Activity:      &activityStore{entries: map[string]*activityEntry{}},
		directGrants:  newDirectGrantStore(),
		projections:   map[string]*projectionSlot{},
		artifactCache: map[string]*artifactMemo{}, desktopPaths: map[string]map[string]string{}}
	server.assets = prepareStaticAssets(webFS)
	server.Bridge = server
	return server
}

// AddListenHost extends the local gateway allowlist for a listener created by
// the process. Keeping this explicit prevents an arbitrary Host header from
// becoming an accepted origin when LAN mode is enabled.
func (s *Server) AddListenHost(host string, local bool) {
	hostPort := net.JoinHostPort(host, strconv.Itoa(s.Port))
	s.Hosts[hostPort] = true
	s.Origins["http://"+hostPort] = true
	if local {
		s.LocalHosts[hostPort] = true
	}
}

func (s *Server) ACPManager(kind string) *acpruntime.Manager {
	if kind != "" && s.ACPAgents != nil {
		return s.ACPAgents[kind]
	}
	return s.ACP
}

// StartDiscovery 启动定时会话发现循环（listRevision 的来源）；重复调用无
// 副作用。发现只读本网关自己的原生来源，SSH 远端列表仍由显式请求驱动。
func (s *Server) StartDiscovery() {
	if s.discovery != nil {
		return
	}
	s.discovery = newListDiscovery(s)
	go s.discovery.run()
}

// StopDiscovery 停止定时会话发现循环。
func (s *Server) StopDiscovery() {
	if s.discovery != nil {
		s.discovery.close()
	}
}

var acceptsGzip = regexp.MustCompile(`(?:^|,)\s*gzip\s*(?:;\s*q=([01](?:\.\d+)?))?\s*(?:,|$)`)

// permissionError / output mirror the handler contract.
type handler struct {
	tunnelOrigin    string // snapshot for the entire request, including cookie issuance
	server          *Server
	writer          http.ResponseWriter
	request         *http.Request
	closeConnection bool
	failure         string // error text of the last fail(), for the operation log
}

// trackedWriter remembers whether the handler already committed a status or
// body, so a recovered panic can still answer with JSON when nothing went out.
// Flush keeps SSE (which type-asserts http.Flusher) working through it.
type trackedWriter struct {
	http.ResponseWriter
	wrote  bool
	status int
}

func (w *trackedWriter) WriteHeader(status int) {
	if !w.wrote {
		w.status = status
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *trackedWriter) Write(body []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
	}
	w.wrote = true
	return w.ResponseWriter.Write(body)
}

func (w *trackedWriter) Flush() {
	_ = w.FlushError()
}

func (w *trackedWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *trackedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recoverRequest turns a handler panic into a JSON 500 instead of letting
// net/http drop the connection: a dropped connection reaches the web client as
// a bare "Failed to fetch" with no status code, which is indistinguishable
// from a network outage and leaves nothing to debug from the UI side.
func recoverRequest(writer *trackedWriter, request *http.Request) {
	problem := recover()
	if problem == nil {
		return
	}
	log.Printf("panic serving %s %s: %v\n%s", request.Method, request.URL.Path, problem, debug.Stack())
	if writer.wrote {
		return // already committed; nothing safe left to send
	}
	header := writer.Header()
	header.Set("Content-Type", contentTypeJSON)
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(http.StatusInternalServerError)
	_, _ = writer.Write(jsoncompat.EncodePythonDefault(errorBody("网关内部错误，请重试")))
}

func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	tracked := &trackedWriter{ResponseWriter: writer}
	defer recoverRequest(tracked, request)
	h := &handler{server: s, writer: tracked, request: request}
	if s.QuickOrigin != nil {
		h.tunnelOrigin = s.QuickOrigin()
	}
	h.decorateDirectResponse()
	if h.handleDirectPreflight() {
		return
	}
	started := time.Now()
	h.handleMethod(request.Method == http.MethodPost)
	if h.closeConnection {
		writer.Header().Set("Connection", "close")
	}
	logOperation(request, tracked.status, h.failure, started)
}

// quietOperations are background POSTs too frequent for the operation log.
var quietOperations = map[string]bool{"/api/activity": true}

// logOperation records each write request (method, path, status, latency and
// the error shown to the user) so the steps behind a reported failure can be
// reconstructed from the gateway log. Bodies and queries are never logged.
func logOperation(request *http.Request, status int, failure string, started time.Time) {
	if request.Method != http.MethodPost || quietOperations[request.URL.Path] {
		return
	}
	line := fmt.Sprintf("op %s %s status=%d took=%s", request.Method, request.URL.Path, status,
		time.Since(started).Round(time.Millisecond))
	if failure != "" {
		line += fmt.Sprintf(" err=%q", failure)
	}
	log.Print(line)
}

// output mirrors BaseHTTPRequestHandler.output: serialize with json.dumps
// defaults (", "/": "), shared security headers, optional gzip.
func (h *handler) output(status int, data any, contentType string, cookie string) {
	var body []byte
	if raw, ok := data.([]byte); ok {
		body = raw
	} else {
		body = jsoncompat.EncodePythonDefault(data)
	}
	compressible := strings.HasPrefix(contentType, "text/") ||
		strings.HasPrefix(contentType, "application/json") ||
		contentType == "image/svg+xml"
	header := h.writer.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Content-Security-Policy", h.contentSecurityPolicy())
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("Content-Type", contentType)
	header.Add("Vary", "Accept-Encoding")
	if compressible && len(body) >= 1024 && gzipAccepted(h.request) {
		compressed := gzipBytes(body)
		if len(compressed) < len(body) {
			body = compressed
			header.Set("Content-Encoding", "gzip")
		}
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	if cookie != "" {
		header.Add("Set-Cookie", cookie)
	}
	h.writer.WriteHeader(status)
	_, _ = h.writer.Write(body)
}

func gzipAccepted(request *http.Request) bool {
	match := acceptsGzip.FindStringSubmatch(request.Header.Get("Accept-Encoding"))
	if match == nil {
		return false
	}
	if match[1] == "" {
		return true
	}
	quality, err := strconv.ParseFloat(match[1], 64)
	return err == nil && quality > 0
}

func gzipBytes(data []byte) []byte {
	var buffer sliceWriter
	compressor, _ := gzip.NewWriterLevel(&buffer, 5)
	_, _ = compressor.Write(data)
	_ = compressor.Close()
	return buffer.data
}

type sliceWriter struct{ data []byte }

func (w *sliceWriter) Write(p []byte) (int, error) {
	w.data = append(w.data, p...)
	return len(p), nil
}

// errorBody builds an ordered {"error": ...} body (Python dict literal order).
func errorBody(message string) *jsoncompat.Object {
	body := jsoncompat.NewObject()
	body.Set("error", message)
	return body
}

// uncertainCreationBody answers a retry whose earlier claim never recorded a
// created id. The code lets the dialog drop that request id: the user has now
// been warned, so a deliberate resubmit is a new request instead of hitting
// the same unresolvable claim forever.
func uncertainCreationBody() *jsoncompat.Object {
	body := errorBody("上次创建结果尚不确定，请先刷新聊天列表并检查电脑 App，避免重复创建")
	body.Set("code", "creation_uncertain")
	return body
}

func (h *handler) fail(status int, body *jsoncompat.Object) {
	if body != nil {
		h.failure, _ = body.MustGet("error").(string)
	}
	h.closeConnection = true
	h.output(status, body, contentTypeJSON, "")
}

func unauthenticatedBody() *jsoncompat.Object {
	body := jsoncompat.NewObject()
	body.Set("error", "请登录")
	body.Set("code", "unauthenticated")
	return body
}

func (h *handler) cookieToken() string {
	if cookie, err := h.request.Cookie(h.server.Auth.CookieName()); err == nil && cookie.Value != "" {
		return cookie.Value
	}
	// Sessions issued before the per-directory cookie namespace stay usable
	// until their next renewal re-issues under the namespaced name.
	if cookie, err := h.request.Cookie(auth.CookieName); err == nil && cookie.Value != "" {
		return cookie.Value
	}
	return ""
}

func (h *handler) session(write bool) *jsoncompat.Object {
	return h.sessionValue(write)
}

func (h *handler) checkRequest(write bool) bool {
	host := h.request.Host
	if h.tunnelOrigin != "https://"+host && !h.server.Hosts[host] && (h.server.AllowHost == nil || !h.server.AllowHost(host)) {
		h.fail(http.StatusForbidden, errorBody("此访问地址未在网关配置中允许"))
		return false
	}
	origin := h.request.Header.Get("Origin")
	if (origin != "" && !h.trustedOrigin(origin)) || (write && origin == "") {
		h.fail(http.StatusForbidden, errorBody("不允许跨站请求"))
		return false
	}
	if h.request.Header.Get("Sec-Fetch-Site") == "cross-site" {
		h.fail(http.StatusForbidden, errorBody("不允许跨站请求"))
		return false
	}
	return true
}

type staticRoute struct {
	file        string
	contentType string
}

// staticRoutes mirrors bridge/httpd.py's STATIC table exactly, content types
// included: the pre-login shell needs every one of these without a session.
var staticRoutes = map[string]staticRoute{
	"/":                           {"index.html", "text/html; charset=utf-8"},
	"/bootstrap.js":               {"bootstrap.js", "text/javascript; charset=utf-8"},
	"/drafts.js":                  {"drafts.js", "text/javascript; charset=utf-8"},
	"/shell-command.js":           {"shell-command.js", "text/javascript; charset=utf-8"},
	"/i18n.js":                    {"i18n.js", "text/javascript; charset=utf-8"},
	"/icons.js":                   {"icons.js", "text/javascript; charset=utf-8"},
	"/pending-inbox.js":           {"pending-inbox.js", "text/javascript; charset=utf-8"},
	"/schema-form.js":             {"schema-form.js", "text/javascript; charset=utf-8"},
	"/app.js":                     {"app.js", "text/javascript; charset=utf-8"},
	"/lazy.js":                    {"lazy.js", "text/javascript; charset=utf-8"},
	"/pending-commands.js":        {"pending-commands.js", "text/javascript; charset=utf-8"},
	"/outbox.js":                  {"outbox.js", "text/javascript; charset=utf-8"},
	"/modes.js":                   {"modes.js", "text/javascript; charset=utf-8"},
	"/attachments.js":             {"attachments.js", "text/javascript; charset=utf-8"},
	"/activity.js":                {"activity.js", "text/javascript; charset=utf-8"},
	"/local-notify.js":            {"local-notify.js", "text/javascript; charset=utf-8"},
	"/fast-mode.js":               {"fast-mode.js", "text/javascript; charset=utf-8"},
	"/accounts.js":                {"accounts.js", "text/javascript; charset=utf-8"},
	"/pool.js":                    {"pool.js", "text/javascript; charset=utf-8"},
	"/team.js":                    {"team.js", "text/javascript; charset=utf-8"},
	"/team-swarm.js":              {"team-swarm.js", "text/javascript; charset=utf-8"},
	"/team-chat.js":               {"team-chat.js", "text/javascript; charset=utf-8"},
	"/team-live-panel.js":         {"team-live-panel.js", "text/javascript; charset=utf-8"},
	"/team-canvas.js":             {"team-canvas.js", "text/javascript; charset=utf-8"},
	"/migrate.js":                 {"migrate.js", "text/javascript; charset=utf-8"},
	"/account.js":                 {"account.js", "text/javascript; charset=utf-8"},
	"/account.css":                {"account.css", "text/css; charset=utf-8"},
	"/presentation.js":            {"presentation.js", "text/javascript; charset=utf-8"},
	"/presentation.css":           {"presentation.css", "text/css; charset=utf-8"},
	"/markdown.js":                {"markdown.js", "text/javascript; charset=utf-8"},
	"/image-viewer.js":            {"image-viewer.js", "text/javascript; charset=utf-8"},
	"/modal-back.js":              {"modal-back.js", "text/javascript; charset=utf-8"},
	"/dialog-dismiss.js":          {"dialog-dismiss.js", "text/javascript; charset=utf-8"},
	"/message-actions.js":         {"message-actions.js", "text/javascript; charset=utf-8"},
	"/timeline.js":                {"timeline.js", "text/javascript; charset=utf-8"},
	"/workflow.js":                {"workflow.js", "text/javascript; charset=utf-8"},
	"/selection.js":               {"selection.js", "text/javascript; charset=utf-8"},
	"/plan-review.js":             {"plan-review.js", "text/javascript; charset=utf-8"},
	"/diff.js":                    {"diff.js", "text/javascript; charset=utf-8"},
	"/transport.js":               {"transport.js", "text/javascript; charset=utf-8"},
	"/connection.js":              {"connection.js", "text/javascript; charset=utf-8"},
	"/vendor/markdown-it.min.js":  {"vendor/markdown-it.min.js", "text/javascript; charset=utf-8"},
	"/vendor/texmath.js":          {"vendor/texmath.js", "text/javascript; charset=utf-8"},
	"/vendor/katex/katex.min.js":  {"vendor/katex/katex.min.js", "text/javascript; charset=utf-8"},
	"/vendor/katex/katex.min.css": {"vendor/katex/katex.min.css", "text/css; charset=utf-8"},
	"/style.css":                  {"style.css", "text/css; charset=utf-8"},
	"/manifest.webmanifest":       {"manifest.webmanifest", "application/manifest+json"},
	"/icon.png":                   {"icon.png", "image/png"},
}

func (h *handler) readJSON() (any, error) {
	body, err := io.ReadAll(io.LimitReader(h.request.Body, 512001))
	if err != nil {
		return nil, errJSON("需要 JSON 请求")
	}
	if len(body) == 0 || len(body) > 512000 {
		return nil, errJSON("请求过大或为空")
	}
	value, err := jsoncompat.Unmarshal(body)
	if err != nil {
		return nil, errJSON("请求内容格式不正确")
	}
	if _, isObject := value.(*jsoncompat.Object); !isObject {
		return nil, errJSON("请求内容必须为对象")
	}
	return value, nil
}

type errJSON string

func (e errJSON) Error() string { return string(e) }

func (h *handler) handleMethod(write bool) {
	if !write && h.request.URL.Path == "/api/health" {
		if h.request.Header.Get("Origin") != "" ||
			h.request.Header.Get("Sec-Fetch-Site") == "cross-site" ||
			!h.server.LocalHosts[h.request.Host] {
			h.fail(http.StatusForbidden, errorBody("仅允许本机状态检查"))
			return
		}
		body := jsoncompat.NewObject()
		body.Set("service", "codex-mobile-bridge")
		body.Set("instanceId", h.server.InstanceID)
		body.Set("notifications", h.server.Mobile != nil)
		h.output(http.StatusOK, body, contentTypeJSON, "")
		return
	}
	if !h.checkRequest(write) {
		return
	}
	path := h.request.URL.Path
	if !write && h.serveStatic() {
		return
	}
	switch {
	case !write && path == "/api/auth":
		h.handleAuth()
	case !write && path == "/api/connection/prove":
		// Anonymous ownership proof: no session, IP policy still applies.
		h.handleConnectionProve()
	case path == "/api/connection/routes":
		h.handleConnectionRoutes(write)
	case path == "/api/mobile/offline-history":
		h.handleOfflineHistory()
	case !write && path == "/api/mobile/events":
		if h.sessionValue(false) == nil {
			return
		}
		h.handleMobileEvents()
	case write && path == "/api/mobile/events/read":
		if h.sessionValue(true) == nil {
			return
		}
		h.handleMobileEventsRead()
	case path == "/api/mobile/push":
		if h.sessionValue(write) == nil {
			return
		}
		h.handleMobilePush(write)
	case !write && path == "/mobile-channel":
		h.handleMobileChannel()
	case write && path == "/api/login":
		h.handleLogin()
	case write && path == "/api/direct/grant":
		if h.session(write) == nil {
			return
		}
		h.handleDirectGrant()
	case write && path == "/api/direct/exchange":
		h.handleDirectExchange()
	case write && path == "/api/logout":
		if h.session(write) == nil {
			return
		}
		if _, sessionKey, viaRoute := h.routeSessionKey(); viaRoute && sessionKey != "" {
			h.server.Auth.LogoutKey(sessionKey)
		} else if token, _, _ := h.routeSessionKey(); token != "" && !strings.HasPrefix(token, "cmbroute1_") {
			h.server.Auth.Logout(token)
		}
		result := jsoncompat.NewObject()
		result.Set("ok", true)
		h.output(http.StatusOK, result, contentTypeJSON, h.cookieValue(""))
	case !write && path == "/api/sessions":
		if h.session(write) == nil {
			return
		}
		h.server.reviveHiddenProjects()
		result, err := h.sessionList(h.request.URL.Query(), true)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
		// 客户端按 hiddenCwds 过滤列表；随列表下发让自动恢复的项目立即可见。
		result.Set("hiddenCwds", h.server.HiddenProjects.list())
		if h.server.Mobile != nil {
			checkpoint := jsoncompat.NewObject()
			for key, value := range h.server.Mobile.Checkpoint() {
				checkpoint.Set(key, value)
			}
			result.Set("notificationRead", checkpoint)
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case write && path == "/api/sessions":
		if h.session(write) == nil {
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		body := value.(*jsoncompat.Object)
		worktree, err := parseCreationWorktree(body.MustGet("worktree"))
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		agent, _ := body.MustGet("agent").(string)
		requestedExecution := stringField(body, "execution")
		execution := ""
		if agent == "codex" || agent == "" && h.server.Codex != nil {
			execution = requestedExecution
			if execution == "" {
				execution = defaultCodexExecution()
			}
			if execution != "cli" && execution != "desktop" || execution == "cli" && !codex.CLISupported() {
				h.fail(http.StatusBadRequest, errorBody("当前平台不支持所选 Codex 执行方"))
				return
			}
			if execution == "cli" && h.server.Creations == nil {
				h.fail(http.StatusServiceUnavailable, errorBody("网关 CLI 执行需要持久化创建账本"))
				return
			}
		}
		// Validation mirrors service.Bridge.create_chat: the request id is a
		// UUID, the title is 1–120 chars, the project must resolve to a real
		// directory (explicit cwd or a known project key).
		requestID, _ := body.MustGet("id").(string)
		if _, parseErr := uuid.Parse(requestID); parseErr != nil {
			h.fail(http.StatusBadRequest, errorBody("创建请求标识无效"))
			return
		}
		title, _ := body.MustGet("title").(string)
		title = strings.TrimSpace(title)
		if title == "" || len([]rune(title)) > 120 {
			h.fail(http.StatusBadRequest, errorBody("请输入 1–120 字的聊天名称"))
			return
		}
		project, _ := body.MustGet("project").(string)
		cwd, _ := body.MustGet("cwd").(string)
		explicitCwd := cwd != ""
		if cwd == "" {
			cwd = h.resolveProjectCwd(body.MustGet("project"))
		}
		if (cwd == "" || worktree != nil) && readAppHosts(h.server.CodexHome).isProjectKey(project) {
			h.fail(http.StatusConflict, errorBody("SSH 项目暂不支持在手机端新建聊天，请在电脑 App 中创建"))
			return
		}
		if cwd == "" {
			h.fail(http.StatusBadRequest, errorBody("请选择电脑 App 中已保存的项目"))
			return
		}
		if explicitCwd {
			info, statErr := os.Stat(cwd)
			if statErr != nil || !info.IsDir() {
				h.fail(http.StatusBadRequest, errorBody("项目目录不存在或不是目录，请输入电脑上已存在的目录"))
				return
			}
		}
		if project == "" {
			project = cwd
		}
		kind := agent
		var manager *acpruntime.Manager
		if agent != "" && agent != "codex" {
			manager = h.server.acpAgentSet()[agent]
			if manager == nil {
				h.fail(http.StatusBadRequest, errorBody("未知的 Agent 类型或当前网关未启用创建服务"))
				return
			}
		} else if h.server.Codex == nil {
			if agent == "" {
				// A single generic ACP manager serves agent-less requests
				// when Codex is not configured.
				manager = h.server.ACPManager("")
				kind = "acp"
			}
			if manager == nil {
				h.fail(http.StatusBadRequest, errorBody("未知的 Agent 类型或当前网关未启用创建服务"))
				return
			}
		}
		// Idempotency ledger: the same phone request retried after a network
		// hiccup must return the same chat, never a duplicate.
		started := time.Now()
		ledger := h.server.Creations
		if worktree != nil && ledger == nil {
			h.fail(http.StatusServiceUnavailable, errorBody("创建 worktree 需要持久化创建账本"))
			return
		}
		creation := &creationEntry{Agent: agent, Project: project, Title: title,
			Host: "local", ProjectCwd: cwd, Worktree: worktree, Execution: execution}
		if ledger != nil {
			creation.At = ledger.now()
			entry, claimed, claimErr := ledger.begin(requestID, creation)
			if claimErr != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(claimErr.Error()))
				return
			}
			if !claimed {
				// A previously claimed request without an explicit runtime keeps its saved owner across default changes.
				executionChanged := requestedExecution != "" && entry.Execution != "" && entry.Execution != execution
				worktreeProjectChanged := worktree != nil && entry.ProjectCwd != "" && filepath.Clean(entry.ProjectCwd) != filepath.Clean(cwd)
				if entry.Agent != agent || entry.Project != project || entry.Title != title || executionChanged ||
					!sameCreationWorktree(entry.Worktree, worktree) || worktreeProjectChanged {
					h.fail(http.StatusBadRequest, errorBody("同一创建请求不能用于不同内容"))
					return
				}
				if entry.ID == "" || entry.Worktree != nil && entry.Worktree.Cwd == "" {
					logCreation(requestID, agent, cwd, "uncertain-retry", "", started, nil)
					h.fail(http.StatusConflict, uncertainCreationBody())
					return
				}
				if entry.Worktree != nil {
					cwd = entry.sessionCwd()
				}
				if h.server.Creations.executionForTarget(entry.ID) == "cli" {
					h.server.Codex.RegisterCLI(entry.ID, cwd)
				}
				logCreation(requestID, agent, cwd, "replayed", entry.ID, started, nil)
				h.output(http.StatusOK, h.createResponse(entry.ID, kind, title, cwd), contentTypeJSON, "")
				return
			}
		}
		if worktree != nil {
			path, createErr := createSessionWorktree(cwd, title, worktree.Base)
			creation.Worktree = &creationWorktree{Base: worktree.Base, Cwd: path}
			if createErr != nil {
				h.failSessionCreate(requestID, creation, started, http.StatusConflict, createErr, true)
				return
			}
			// Record the actual directory before starting an Agent: an unknown
			// creation outcome must leave enough information for inspection.
			if err := ledger.update(requestID, func(entry *creationEntry) {
				entry.Worktree = creation.Worktree
			}); err != nil {
				h.failSessionCreate(requestID, creation, started, http.StatusServiceUnavailable, err, true)
				return
			}
		}
		sessionCwd := creation.sessionCwd()
		created := ""
		if manager != nil {
			// ACP creation keeps the creating process as the session handle
			// (zcode's lazy placeholder can only be served by the process
			// that minted it).
			session, createErr := manager.Create("sess_"+uuid.NewString(), sessionCwd, title, 60*time.Second)
			if createErr != nil {
				h.failSessionCreate(requestID, creation, started, http.StatusConflict, createErr, definiteCreateFailure(createErr))
				return
			}
			created = session.ID
			// /new（普通会话）：用当前配置再起一个对话——模型与推理强度随源
			// 会话迁移；尽力而为，失败只记日志不阻断创建。
			if inheritFrom, _ := body.MustGet("inheritFrom").(string); inheritFrom != "" {
				h.inheritSessionSettings(manager, inheritFrom, session)
			}
		} else {
			id, createErr := h.server.createCodexChat(sessionCwd, title, execution)
			if createErr != nil {
				h.failSessionCreate(requestID, creation, started, http.StatusConflict, createErr, false)
				return
			}
			created = id
		}
		if ledger != nil {
			if err := ledger.complete(requestID, created); err != nil {
				logCreation(requestID, agent, sessionCwd, "ledger-error", created, started, err)
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
		}
		logCreation(requestID, agent, sessionCwd, "created", created, started, nil)
		if execution == "cli" {
			h.server.Codex.RegisterCLI(created, sessionCwd)
		}
		if explicitCwd {
			// 自定义目录表示用户重新选择了该项目：已隐藏的同目录项目随之恢复。
			h.server.restoreHiddenProject(cwd)
		}
		h.output(http.StatusOK, h.createResponse(created, kind, title, sessionCwd), contentTypeJSON, "")
	case write && path == "/api/activity":
		if h.session(write) == nil {
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		body := value.(*jsoncompat.Object)
		visible, _ := body.MustGet("visible").(string)
		groups, ok := body.MustGet("hosts").(*jsoncompat.Object)
		if !ok || groups.Len() > 20 {
			h.fail(http.StatusBadRequest, errorBody("会话状态请求无效"))
			return
		}
		rows := &jsoncompat.Array{}
		for _, host := range groups.Keys() {
			if host != "local" {
				continue
			}
			identifiers, ok := groups.MustGet(host).(*jsoncompat.Array)
			if !ok || len(identifiers.Items) > 500 {
				h.fail(http.StatusBadRequest, errorBody("会话状态请求无效"))
				return
			}
			ids := make([]string, 0, len(identifiers.Items))
			for _, item := range identifiers.Items {
				id, valid := item.(string)
				if !valid {
					h.fail(http.StatusBadRequest, errorBody("会话状态请求无效"))
					return
				}
				ids = append(ids, id)
			}
			// Split the ids by owning agent first (Python's registry split):
			// ACP-owned ids must not reach the Codex activity probe, whose
			// unknown-row shape would shadow the agent's real status.
			// Deleted (hidden) sessions never surface a dot again.
			visible := ids[:0]
			for _, id := range ids {
				if !h.server.hiddenSession(id) {
					visible = append(visible, id)
				}
			}
			ids = visible
			agents := h.server.acpAgentSet()
			owned, remaining := splitACPOwned(agents, ids)
			if h.server.Codex != nil {
				for _, row := range h.server.Codex.Activity(remaining) {
					rows.Items = append(rows.Items, row)
				}
			}
			for kind, manager := range agents {
				if manager == nil {
					continue
				}
				for _, id := range owned {
					if !manager.Knows(id) {
						continue
					}
					// Ownership follows the agent's roster, not an id prefix:
					// zcode placeholders are bare UUIDs until materialized.
					// Without a live handle the row reports offline (Python's
					// detached shape) so the phone clears stale dots instead
					// of resurrecting them.
					row := jsoncompat.NewObject()
					row.Set("id", id)
					row.Set("host", "local")
					row.Set("agent", kind)
					row.Set("connected", false)
					row.Set("status", "unknown")
					// Status dots cover every listed row, so reading them is not
					// interest: Peek leaves idle handles to the sweeper. A running
					// turn stays touched — the sweeper cancels running turns, and a
					// long silent tool call must not die while a client is open.
					if session := manager.Peek(id); session != nil {
						activity := session.Activity()
						if activity.Connected && activity.Status == "active" {
							session.Touch()
						}
						row.Set("connected", activity.Connected)
						if activity.Connected {
							row.Set("status", activity.Status)
						}
						if activity.Recency > 0 {
							row.Set("recency", jsoncompat.Num(int(activity.Recency)))
						}
						if activity.TurnID != "" {
							row.Set("turnId", activity.TurnID)
							row.Set("turnStatus", activity.TurnStatus)
							row.Set("turnKey", activity.TurnKey)
						}
						if activity.PendingRequests > 0 {
							row.Set("pendingRequests", activity.PendingRequests)
						}
					}
					// Native-followed agents carry the real last-activity
					// time in their own store; include it so the list's
					// recency/time refreshes with the 5s activity poll
					// instead of waiting for a full list reload.
					if manager.NativeMeta != nil {
						if _, updated := manager.NativeMeta(id); updated > 0 {
							row.Set("recency", jsoncompat.Num(int(updated)))
						}
					}
					rows.Items = append(rows.Items, row)
				}
			}
		}
		if err := h.server.observeActivity(rows, visible); err != nil {
			h.fail(http.StatusInternalServerError, errorBody(err.Error()))
			return
		}
		// 网页据此决定本设备系统通知是否弹出，与 Bark/ntfy 共用同一份聊天策略。
		policies := notifications.NewPolicyManager(h.server.NotificationDir).Snapshot()
		for _, item := range rows.Items {
			if row, _ := item.(*jsoncompat.Object); row != nil {
				host, _ := row.MustGet("host").(string)
				id, _ := row.MustGet("id").(string)
				requests, completion := notifications.Effective(policies, host, id)
				notify := jsoncompat.NewObject()
				notify.Set("requests", requests)
				notify.Set("completion", completion)
				row.Set("notify", notify)
			}
		}
		result := jsoncompat.NewObject()
		result.Set("sessions", rows)
		if body.MustGet("includePendingInbox") == true {
			result.Set("pendingInbox", h.server.pendingInbox())
		}
		if discovery := h.server.discovery; discovery != nil {
			discovery.touch()
			result.Set("listRevision", discovery.Revision())
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case strings.HasPrefix(path, "/api/projects/"):
		if h.session(h.request.Method != http.MethodGet) == nil {
			return
		}
		if h.request.Method == http.MethodDelete {
			h.handleProjectDelete(path)
			return
		}
		if h.server.Teams == nil || h.server.TeamStore == nil {
			h.fail(http.StatusConflict, errorBody("请启动支持团队编排的新版网关"))
			return
		}
		h.handleProjectTeamRoute(path)
	case !write && path == "/api/projects":
		if h.session(write) == nil {
			return
		}
		h.server.reviveHiddenProjects()
		h.output(http.StatusOK, h.projectList(projectListLimit), contentTypeJSON, "")
	case !write && path == "/api/accounts":
		if h.session(write) == nil {
			return
		}
		if h.server.Account != nil {
			h.output(http.StatusOK, h.server.Account.AccountsPublic(), contentTypeJSON, "")
		} else {
			h.output(http.StatusOK, h.server.Bridge.AccountsPublic(), contentTypeJSON, "")
		}
	case !write && (path == "/api/pool" || strings.HasPrefix(path, "/api/pool/")):
		if h.session(write) == nil {
			return
		}
		h.handlePool(false)
	case write && strings.HasPrefix(path, "/api/pool/"):
		if h.session(write) == nil {
			return
		}
		h.handlePool(true)
	case !write && agentModelsRoute(path) != "":
		if h.session(write) == nil {
			return
		}
		h.handleAgentModels(agentModelsRoute(path))
	case path == "/api/teams" || strings.HasPrefix(path, "/api/teams/"):
		// Team 编排（§10）：PATCH/DELETE 是 web/team.js 契约使用的真实 HTTP
		// 方法，写判定与 CSRF 校验按「非 GET 即写」在 case 内重算（挂载点
		// 必须先于 default，否则被 Bridge.ForHost 拦成 404）。
		if h.session(h.request.Method != http.MethodGet) == nil {
			return
		}
		if h.server.Teams == nil || h.server.TeamStore == nil || h.server.TeamFeeds == nil {
			h.fail(http.StatusConflict, errorBody("请启动支持团队编排的新版网关"))
			return
		}
		h.handleTeams(h.request.Method)
	case write && path == "/api/accounts/details":
		if h.session(write) == nil {
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		id, _ := value.(*jsoncompat.Object).MustGet("id").(string)
		if h.server.Account == nil {
			h.fail(http.StatusConflict, errorBody("请启动支持账号管理的新版网关"))
			return
		}
		row := h.server.Account.AccountDetails(id)
		if row == nil {
			h.fail(http.StatusNotFound, errorBody("账号不存在，请刷新列表"))
			return
		}
		h.output(http.StatusAccepted, row, contentTypeJSON, "")
	case write && path == "/api/accounts/ignore-submission":
		if h.session(write) == nil {
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		body := value.(*jsoncompat.Object)
		// The phone hides an uncertain submission outcome from the queue
		// cards; the ledger owns that decision, the account panel only
		// carries the request.
		if h.server.Queue != nil {
			threadID, _ := body.MustGet("threadId").(string)
			submissionID, _ := body.MustGet("submissionId").(string)
			if err := h.server.Queue.ignore(threadID, submissionID); err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
		} else if h.server.Account == nil {
			h.fail(http.StatusConflict, errorBody("请启动支持账号管理的新版网关"))
			return
		}
		if h.server.Account != nil {
			h.output(http.StatusOK, h.server.Account.AccountsPublic(), contentTypeJSON, "")
		} else {
			h.output(http.StatusOK, h.server.Bridge.AccountsPublic(), contentTypeJSON, "")
		}
	case write && path == "/api/accounts/switch":
		if h.session(write) == nil {
			return
		}
		if h.server.Account == nil {
			h.fail(http.StatusConflict, errorBody("账号切换需要桌面端协调，请在电脑端操作"))
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		// The panel's 恢复原接入 control rides the same route with
		// action:"recover" (Python accounts.switch dispatches it the same
		// way): it replays rollback.json after an interrupted switch.
		if action, _ := value.(*jsoncompat.Object).MustGet("action").(string); action == "recover" {
			result, recoverErr := h.server.Account.Recover(value.(*jsoncompat.Object))
			if recoverErr != nil {
				h.fail(http.StatusBadRequest, errorBody(recoverErr.Error()))
				return
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
		// Manager.Switch validates the target, refuses a second concurrent
		// switch (409) or a blocked desktop (400), and drives the restart in
		// the background; the response is the fresh panel status either way.
		result, switchErr := h.server.Account.Switch(value.(*jsoncompat.Object), h.server.accountIdleGate())
		if switchErr != nil {
			var conflict *account.ConflictError
			if errors.As(switchErr, &conflict) {
				h.fail(http.StatusConflict, errorBody(switchErr.Error()))
			} else {
				h.fail(http.StatusBadRequest, errorBody(switchErr.Error()))
			}
			return
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case !write && path == "/api/account":
		if h.session(write) == nil {
			return
		}
		if h.server.Account == nil {
			h.output(http.StatusOK, stubAccount(), contentTypeJSON, "")
		} else {
			h.output(http.StatusOK, h.server.Account.Read(h.request.URL.Query().Get("cached") != "1"), contentTypeJSON, "")
		}
	case write && path == "/api/account/reset":
		if h.session(write) == nil {
			return
		}
		if h.server.Account == nil {
			h.fail(http.StatusConflict, errorBody("请启动支持账号管理的新版网关"))
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		result, consumeErr := h.server.Account.Consume(value.(*jsoncompat.Object))
		if consumeErr != nil {
			h.fail(http.StatusConflict, errorBody(consumeErr.Error()))
			return
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case path == "/api/notifications/policy/defaults":
		if h.session(write) == nil {
			return
		}
		if h.server.NotificationDir == "" {
			h.fail(http.StatusBadRequest, errorBody("当前网关未启用通知服务"))
			return
		}
		var policy *jsoncompat.Object
		switch h.request.Method {
		case http.MethodPost:
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
			policy = value.(*jsoncompat.Object)
		case http.MethodGet:
		default:
			h.writer.Header().Set("Allow", "GET, POST")
			h.fail(http.StatusMethodNotAllowed, errorBody("通知策略只支持读取和保存"))
			return
		}
		result, err := notifications.NewPolicyManager(h.server.NotificationDir).Defaults(policy)
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		h.output(http.StatusOK, result, contentTypeJSON, "")
	case path == "/api/notifications/defaults":
		if h.session(write) == nil {
			return
		}
		if h.server.NotificationDir == "" {
			h.fail(http.StatusBadRequest, errorBody("当前网关未启用通知服务"))
			return
		}
		if write {
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
			result, saveErr := notifications.SaveSettings(h.server.NotificationDir, value.(*jsoncompat.Object))
			if saveErr != nil {
				h.fail(http.StatusBadRequest, errorBody(saveErr.Error()))
				return
			}
			result.Set("mobileEnabled", notifications.MobileInboxEnabledIn(result))
			h.output(http.StatusOK, result, contentTypeJSON, "")
		} else {
			settings, err := notifications.ReadSettingsChecked(h.server.NotificationDir)
			if err != nil {
				h.fail(http.StatusServiceUnavailable, errorBody(err.Error()))
				return
			}
			settings.Set("mobileEnabled", notifications.MobileInboxEnabledIn(settings))
			h.output(http.StatusOK, settings, contentTypeJSON, "")
		}
	case write && path == "/api/jev/trial":
		if h.session(write) == nil {
			return
		}
		if h.server.Jev == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用 Jev 设置"))
			return
		}
		value, err := h.readJSON()
		if err != nil {
			h.fail(http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		body := value.(*jsoncompat.Object)
		// Two shapes: a raw {method, params} pair, or a bare command the
		// gateway wraps into a simulated permission card (options included
		// so the response mapping matches the live chain).
		method := ""
		if raw, exists := body.Get("method"); exists {
			if text, isString := raw.(string); isString {
				method = strings.TrimSpace(text)
			}
		}
		var params *jsoncompat.Object
		if method != "" {
			params, _ = body.MustGet("params").(*jsoncompat.Object)
			if params == nil {
				h.fail(http.StatusBadRequest, errorBody("params 格式不正确"))
				return
			}
		} else if raw, exists := body.Get("command"); exists {
			text, isString := raw.(string)
			if !isString {
				h.fail(http.StatusBadRequest, errorBody("请提供试评命令或完整请求"))
				return
			}
			command := strings.TrimSpace(text)
			if command == "" {
				h.fail(http.StatusBadRequest, errorBody("试评命令不能为空"))
				return
			}
			method = "session/request_permission"
			params = jsoncompat.NewObject()
			params.Set("command", command)
			allow := jsoncompat.NewObject()
			allow.Set("optionId", "allow_once")
			allow.Set("kind", "allow_once")
			reject := jsoncompat.NewObject()
			reject.Set("optionId", "reject")
			reject.Set("kind", "reject_once")
			params.Set("options", &jsoncompat.Array{Items: []any{allow, reject}})
		} else {
			h.fail(http.StatusBadRequest, errorBody("请提供试评命令或完整请求"))
			return
		}
		decision, err := h.server.Jev.TrialEvaluate(method, params)
		if err != nil {
			h.fail(http.StatusConflict, errorBody(err.Error()))
			return
		}
		h.output(http.StatusOK, jev.DecisionPayload(decision), contentTypeJSON, "")
	case path == "/api/jev":
		if h.session(write) == nil {
			return
		}
		if h.server.Jev == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用 Jev 设置"))
			return
		}
		if write {
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
			result, updateErr := h.server.Jev.Update(value.(*jsoncompat.Object))
			if updateErr != nil {
				h.fail(http.StatusBadRequest, errorBody(updateErr.Error()))
				return
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
		h.output(http.StatusOK, h.server.Jev.Public(), contentTypeJSON, "")
	case path == "/api/conventions":
		if h.session(write) == nil {
			return
		}
		if h.server.Conventions == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用结果可见设置"))
			return
		}
		if write {
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
			result, updateErr := h.server.Conventions.Update(value.(*jsoncompat.Object))
			if updateErr != nil {
				h.fail(http.StatusBadRequest, errorBody(updateErr.Error()))
				return
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
		h.output(http.StatusOK, h.server.Conventions.Public(), contentTypeJSON, "")
	case path == "/api/user-settings":
		// Cross-device user habits (the default compaction level). The gateway
		// only stores them; clients read the value to act on it.
		if h.session(write) == nil {
			return
		}
		if h.server.UserSettings == nil {
			h.fail(http.StatusConflict, errorBody("当前网关未启用用户设置"))
			return
		}
		if write {
			value, err := h.readJSON()
			if err != nil {
				h.fail(http.StatusBadRequest, errorBody(err.Error()))
				return
			}
			result, updateErr := h.server.UserSettings.Update(value.(*jsoncompat.Object))
			if updateErr != nil {
				h.fail(http.StatusBadRequest, errorBody(updateErr.Error()))
				return
			}
			h.output(http.StatusOK, result, contentTypeJSON, "")
			return
		}
		h.output(http.StatusOK, h.server.UserSettings.Public(), contentTypeJSON, "")
	default:
		// The auth gate runs before every unmatched path (Python's
		// authorized() precedes all remaining routing).
		if h.session(write) == nil {
			return
		}
		query := map[string][]string(h.request.URL.Query())
		if host := queryValue(query, "host", "local"); host != "local" && h.handleRemoteSessionRoute(host, write, path, query) {
			return
		}
		if h.handleGoalHTTP(write, path) {
			return
		}
		if h.handleUploadHTTP(write, path, query) {
			return
		}
		bridge, err := h.server.Bridge.ForHost(queryValue(query, "host", "local"))
		if err != nil {
			h.fail(http.StatusNotFound, errorBody("找不到这个会话"))
			return
		}
		if h.handleSessionRoutes(bridge, write, path, query) {
			return
		}
		h.fail(http.StatusNotFound, errorBody("页面不存在"))
	}
}

// splitACPOwned partitions ids by ACP ownership: agent-owned ids and the
// remainder routed to codex.
func splitACPOwned(agents map[string]*acpruntime.Manager, ids []string) (owned, remaining []string) {
	ownedSet := map[string]bool{}
	for _, id := range ids {
		for _, manager := range agents {
			if manager != nil && manager.Knows(id) {
				ownedSet[id] = true
				break
			}
		}
	}
	owned = []string{}
	remaining = []string{}
	for _, id := range ids {
		if ownedSet[id] {
			owned = append(owned, id)
		} else {
			remaining = append(remaining, id)
		}
	}
	return owned, remaining
}

// sessionList merges local Codex, SSH hosts (only when remote is set: the
// startup warm-up must never reach over SSH) and ACP agents into one page.
func (h *handler) sessionList(query map[string][]string, remote bool) (*jsoncompat.Object, error) {
	text := queryValue(query, "q", "")
	if len([]rune(text)) > 200 {
		text = string([]rune(text)[:200])
	}
	offset, err := strconv.Atoi(queryValue(query, "offset", "0"))
	if err != nil || offset < 0 {
		return nil, errors.New("分页参数无效")
	}
	archived := queryValue(query, "archived", "false") == "true"
	sessions := &jsoncompat.Array{}
	agent := queryValue(query, "agent", "")
	// 桌面项目归属同时服务 codex 行（显式归属优先）与 ACP 行（按根目录
	// 匹配），两边的 groupKey 由同一份状态解析，保证同目录合组。
	projects := readLocalProjects(h.server.CodexHome)
	teamWork := h.server.Creations.teamWorkSessionIDs() // 团队工作线会话只从任务卡进入
	codexRows := func(limit int, wanted func(id string) bool) error {
		rows, err := h.server.Store.List(text, limit, 0, archived)
		if err != nil {
			return err
		}
		for _, row := range rows {
			id, _ := row.MustGet("id").(string)
			if h.server.hiddenSession(id) || teamWork[id] || (wanted != nil && !wanted(id)) {
				continue
			}
			if _, ok := row.Get("host"); !ok {
				row.Set("host", "local")
			}
			if _, ok := row.Get("agent"); !ok {
				row.Set("agent", "codex")
			}
			decorateCodexRow(projects, row)
			row.Set("connected", false)
			sessions.Items = append(sessions.Items, row)
		}
		return nil
	}
	if h.server.Store != nil && (agent == "" || agent == "codex") {
		if err := codexRows(100+offset, nil); err != nil {
			return nil, err
		}
	}
	unavailable := &jsoncompat.Array{}
	if remote && (agent == "" || agent == "codex") {
		rows, failed := h.server.remoteSessionRows(text, 100+offset, archived)
		for _, row := range rows {
			sessions.Items = append(sessions.Items, row)
		}
		for _, entry := range failed {
			unavailable.Items = append(unavailable.Items, entry)
		}
	}
	acpAgents := h.server.ACPAgents
	if len(acpAgents) == 0 && h.server.ACP != nil {
		acpAgents = map[string]*acpruntime.Manager{"acp": h.server.ACP}
	}
	if !archived {
		for kind, manager := range acpAgents {
			if agent != "" && agent != kind {
				continue
			}
			// 别名（懒物化占位 ↔ 后端 id）每次刷新只解析一遍，见 teamWorkAliases。
			kindWork := teamWorkAliases(teamWork, manager)
			rows, err := manager.List(15 * time.Second)
			if err != nil {
				entry := jsoncompat.NewObject()
				entry.Set("host", "local")
				entry.Set("label", "此电脑")
				entry.Set("error", err.Error())
				unavailable.Items = append(unavailable.Items, entry)
			} else {
				// Merge sessions created here that the agent's own list does
				// not cover yet (zcode's lazy placeholder before the first
				// prompt) so a fresh chat is visible immediately.
				rows = manager.MergePending(rows)
				capabilities := &jsoncompat.Array{}
				for _, capability := range manager.Capabilities {
					capabilities.Items = append(capabilities.Items, capability)
				}
				for _, row := range rows {
					id, _ := row.MustGet("sessionId").(string)
					title, _ := row.MustGet("title").(string)
					// Agent-generated titles (kimi state.json, ACP session/list) may echo
					// protocol text; clean before search filtering and the 未命名聊天 fallback.
					title = textutil.CleanTitle(title)
					cwd, _ := row.MustGet("cwd").(string)
					if id == "" || h.server.hiddenSession(id) || kindWork[id] || (text != "" && !strings.Contains(strings.ToLower(title+" "+cwd), strings.ToLower(text))) {
						continue
					}
					if title == "" {
						title = "未命名聊天"
					}
					item := jsoncompat.NewObject()
					item.Set("id", id)
					item.Set("title", title)
					item.Set("name", title)
					item.Set("cwd", cwd)
					item.Set("host", "local")
					item.Set("hostLabel", "此电脑")
					item.Set("agent", kind)
					if label, _ := row.MustGet("agentLabel").(string); label != "" {
						item.Set("agentLabel", label)
					}
					item.Set("capabilities", capabilities)
					projectName := projectBaseName(cwd)
					if projectName == "" {
						projectName = "未归类"
					}
					projectKey := cwd
					if projectKey == "" {
						projectKey = "unassigned"
					}
					// projectKey 维持按工作目录（新建聊天与预热按它分桶），
					// groupKey/groupName 才是列表分组身份：落在桌面项目根
					// 目录下的会话与其他 Agent 合到同一组。
					groupKey, groupName, groupCwd := groupIdentity(projects, "", cwd, false)
					item.Set("projectKey", "local|"+projectKey)
					item.Set("projectName", projectName)
					item.Set("groupKey", groupKey)
					item.Set("groupName", groupName)
					item.Set("groupCwd", groupCwd)
					item.Set("recency", acpRecencyOf(row))
					item.Set("connected", false)
					sessions.Items = append(sessions.Items, item)
				}
			}
		}
	}
	// 待跟进的会话不受分页影响：首页把第一页之外的已标记行单独带上。
	var followUps map[string]int64
	firstPage := offset == 0 && text == "" && agent == ""
	if remote && h.server.FollowUps != nil {
		followUps = h.server.followUpMarks()
		if firstPage && h.server.Store != nil {
			if missing := unlistedFollowUps(followUps, sessions.Items); len(missing) > 0 {
				if err := codexRows(100000, func(id string) bool { return missing[id] }); err != nil {
					return nil, err
				}
			}
		}
	}
	sortSessionRows(sessions.Items)
	var beyondPage []any
	if firstPage && len(followUps) > 0 && len(sessions.Items) > 100 {
		beyondPage = followUpRows(followUps, sessions.Items[100:])
	}
	// Python slices the merged, sorted rows: one page of 100 from offset.
	if offset >= len(sessions.Items) {
		sessions.Items = nil
	} else {
		sessions.Items = sessions.Items[offset:]
		if len(sessions.Items) > 100 {
			sessions.Items = sessions.Items[:100]
		}
	}
	result := jsoncompat.NewObject()
	result.Set("sessions", sessions)
	result.Set("unavailableHosts", unavailable)
	if followUps != nil {
		result.Set("followUps", followUpList(followUps))
		result.Set("followUpSessions", &jsoncompat.Array{Items: beyondPage})
	}
	return result, nil
}

func (s *Server) createCodexChat(cwd, title, execution string) (string, error) {
	if execution != "desktop" {
		return s.Codex.CreateConversation(cwd, title)
	}
	var projectID string
	if projects := readLocalProjects(s.CodexHome); projects.native {
		projectID, _, _ = projects.rootFor(cwd)
	}
	return s.Codex.CreateDesktopConversation(cwd, title, projectID)
}

func (h *handler) createResponse(id, kind, title, cwd string) *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("id", id)
	result.Set("title", title)
	result.Set("cwd", cwd)
	result.Set("host", "local")
	if kind == "" || kind == "codex" {
		result.Set("agent", "codex")
		h.server.annotateCodexExecution(id, result, nil)
		if result.MustGet("executionTarget") == "terminal" {
			result.Set("opened", false)
			result.Set("message", "请在电脑终端执行聊天详情中的命令")
			return result
		}
		if result.MustGet("executionTarget") == "cli" {
			result.Set("opened", false)
			result.Set("message", "聊天已创建，由网关 Codex CLI 执行；发送消息后开始任务")
			return result
		}
		if codex.OpenInDesktop(id) == nil {
			result.Set("opened", true)
			result.Set("message", "聊天已创建，已请求在桌面 App 打开")
		} else {
			result.Set("opened", false)
			result.Set("message", "聊天已创建，请在电脑 App 打开后重新连接")
		}
		return result
	}
	result.Set("agent", kind)
	result.Set("opened", true)
	result.Set("message", "已创建，网关正在启动会话")
	return result
}

// resolveProjectCwd maps a /api/projects key ("codex:<hash>", "acp:<hash>")
// back to its working directory, mirroring Python's project resolution before
// create_chat. Unknown keys resolve to "" so callers reject them.
func (h *handler) resolveProjectCwd(key any) string {
	text, _ := key.(string)
	if text == "" {
		return ""
	}
	projects, _ := h.projectList(0).MustGet("projects").(*jsoncompat.Array)
	if projects == nil {
		return ""
	}
	for _, item := range projects.Items {
		project, ok := item.(*jsoncompat.Object)
		if !ok {
			continue
		}
		if candidate, _ := project.MustGet("key").(string); candidate == text {
			cwd, _ := project.MustGet("cwd").(string)
			return cwd
		}
	}
	return ""
}

// projectListLimit caps how many recent projects /api/projects returns. Saved
// desktop projects are returned in addition to this window. Internal callers
// (resolveProjectCwd, migration targets) pass 0 for the full list so projects
// that aged out of the recent window still resolve by key; that list is local
// only, so a saved SSH project never resolves to a local working directory.
const projectListLimit = 30

type projectEntry struct {
	item    *jsoncompat.Object
	recency int64
}

// rowMillis reads the first available timestamp from a session list row as
// milliseconds; second-precision fields are scaled up.
func rowMillis(row *jsoncompat.Object, fields ...string) int64 {
	for _, field := range fields {
		number, ok := row.MustGet(field).(json.Number)
		if !ok {
			continue
		}
		value, err := number.Int64()
		if err != nil || value <= 0 {
			continue
		}
		if !strings.HasSuffix(field, "_ms") && field != "updatedAt" {
			value *= 1000
		}
		return value
	}
	return 0
}

func newProjectEntry(key, cwd, agent string, recency int64) *projectEntry {
	item := jsoncompat.NewObject()
	item.Set("key", key)
	item.Set("host", "local")
	item.Set("hostLabel", "此电脑")
	item.Set("name", filepath.Base(filepath.Clean(cwd)))
	item.Set("cwd", cwd)
	item.Set("agent", agent)
	return &projectEntry{item: item, recency: recency}
}

func (h *handler) projectList(limit int) *jsoncompat.Object {
	return h.projectListForAgent(limit, "")
}

// projectListForAgent keeps target resolution independent of unrelated agents'
// startup, list timeouts and shared-directory deduplication.
func (h *handler) projectListForAgent(limit int, agentKind string) *jsoncompat.Object {
	localProjects := readLocalProjects(h.server.CodexHome)
	// 子目录里的会话（如 project/refs、worktree）不单独成为项目：与会话列表
	// 的 groupIdentity 同源，按桌面项目根目录归并，项目名沿用 App 里保存的名字。
	fold := func(cwd string) (string, string) {
		id, root, ok := localProjects.rootFor(cwd)
		if !ok || root == cwd {
			return cwd, ""
		}
		return root, localProjects.names[id]
	}
	entries := []*projectEntry{}
	seen := map[string]*projectEntry{}
	add := func(entry *projectEntry) {
		key, _ := entry.item.MustGet("key").(string)
		if existing := seen[key]; existing != nil {
			existing.recency = max(existing.recency, entry.recency)
			return
		}
		seen[key] = entry
		entries = append(entries, entry)
	}
	if h.server.Store != nil && (agentKind == "" || agentKind == "codex") {
		if rows, err := h.server.Store.List("", 200, 0, false); err == nil {
			for _, row := range rows {
				cwd, _ := row.MustGet("cwd").(string)
				if cwd == "" {
					continue
				}
				cwd, name := fold(cwd)
				entry := newProjectEntry("codex:"+hashProject(cwd), cwd, "codex", rowMillis(row, "updated_at_ms", "updated_at", "recency_at_ms", "recency_at"))
				if name != "" {
					entry.item.Set("name", name)
				}
				add(entry)
			}
		}
	}
	acpAgents := h.server.ACPAgents
	if len(acpAgents) == 0 && h.server.ACP != nil {
		acpAgents = map[string]*acpruntime.Manager{"acp": h.server.ACP}
	}
	for kind, manager := range acpAgents {
		if agentKind != "" && kind != agentKind {
			continue
		}
		if rows, err := manager.List(15 * time.Second); err == nil {
			for _, row := range rows {
				cwd, _ := row.MustGet("cwd").(string)
				if cwd == "" {
					continue
				}
				cwd, name := fold(cwd)
				entry := newProjectEntry("acp:"+hashProject(cwd), cwd, kind, rowMillis(row, "updatedAt"))
				if name != "" {
					entry.item.Set("name", name)
				}
				add(entry)
			}
		}
	}
	saved := []*projectEntry{}
	savedSeen := map[string]bool{}
	for id, roots := range localProjects.roots {
		if agentKind != "" && agentKind != "codex" {
			continue
		}
		for _, cwd := range roots {
			if cwd == "" {
				continue
			}
			key := "codex:" + hashProject(cwd)
			if savedSeen[key] {
				continue
			}
			savedSeen[key] = true
			entry := newProjectEntry(key, cwd, "codex", 0)
			if name := localProjects.names[id]; name != "" {
				entry.item.Set("name", name)
			}
			saved = append(saved, entry)
			if limit == 0 && seen[key] == nil {
				add(entry)
			}
		}
	}
	sort.Slice(saved, func(i, j int) bool {
		left, _ := saved[i].item.MustGet("cwd").(string)
		right, _ := saved[j].item.MustGet("cwd").(string)
		return left < right
	})
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].recency > entries[j].recency })
	if limit > 0 {
		entries = recentProjectEntries(entries, limit)
		visible := map[string]bool{}
		for _, entry := range entries {
			cwd, _ := entry.item.MustGet("cwd").(string)
			visible[filepath.Clean(cwd)] = true
		}
		for _, entry := range saved {
			cwd, _ := entry.item.MustGet("cwd").(string)
			if visible[filepath.Clean(cwd)] {
				continue
			}
			entries = append(entries, entry)
			visible[filepath.Clean(cwd)] = true
		}
		entries = append(entries, readAppHosts(h.server.CodexHome).projectEntries()...)
	}
	projects := &jsoncompat.Array{}
	for _, entry := range entries {
		cwd, _ := entry.item.MustGet("cwd").(string)
		if h.server.hiddenProject(cwd) {
			continue
		}
		projects.Items = append(projects.Items, entry.item)
	}
	result := jsoncompat.NewObject()
	result.Set("projects", projects)
	result.Set("hiddenCwds", h.server.HiddenProjects.list())
	// The new-chat agent picker is capability-driven: with no ACP agents
	// configured the roster stays empty (single-agent codex UX); otherwise it
	// mirrors Python's registry.kinds() — every enabled agent plus codex.
	result.Set("agents", h.server.agentRoster())
	result.Set("codexCLISupported", codex.CLISupported() && h.server.Codex != nil)
	result.Set("codexTeamMemberSupported", h.server.codexTeamMemberSupported())
	return result
}

// recentProjectEntries 按目录去重已按活跃时间排序的项目；内部全量查询保留
// 各 Agent 的原始键，供迁移和旧项目键解析使用。
func recentProjectEntries(entries []*projectEntry, limit int) []*projectEntry {
	unique := make([]*projectEntry, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		cwd, _ := entry.item.MustGet("cwd").(string)
		if seen[cwd] {
			continue
		}
		seen[cwd] = true
		unique = append(unique, entry)
		if len(unique) == limit {
			break
		}
	}
	return unique
}

func stubAccount() *jsoncompat.Object {
	result := jsoncompat.NewObject()
	result.Set("visible", false)
	result.Set("loginType", "unknown")
	return result
}

func hashProject(cwd string) string {
	sum := sha256.Sum256([]byte(cwd))
	return hex.EncodeToString(sum[:])[:12]
}

func (h *handler) handleAuth() {
	token, sessionKey, viaRoute := h.routeSessionKey()
	session := h.authenticatedSession(token, sessionKey, viaRoute)
	address, _ := h.client().MustGet("ip").(string)
	body := jsoncompat.NewObject()
	body.Set("authenticated", session != nil)
	body.Set("cookieName", h.server.Auth.CookieName())
	if session != nil {
		body.Set("csrf", session.MustGet("csrf"))
		if trusted, ok := session.MustGet("trustedDevice").(bool); ok {
			body.Set("trustedDevice", trusted)
		} else {
			body.Set("trustedDevice", false)
		}
	} else {
		body.Set("csrf", nil)
		body.Set("trustedDevice", false)
	}
	if session != nil && auth.MobileClient(h.request.UserAgent()) {
		if routes := h.mobileRoutes(sessionKey, token, viaRoute); routes != nil {
			body.Set("mobileRoutes", routes)
		}
	}
	body.Set("loginStatus", h.server.Auth.LoginStatus(address))
	body.Set("instanceId", h.server.InstanceID)
	body.Set("notifications", false)
	body.Set("passwordless", h.server.Auth.Config.Mode == "none")
	transport := "sse"
	if strings.HasSuffix(h.request.Host, ".trycloudflare.com") {
		transport = "poll"
	}
	body.Set("transport", transport)
	if directOrigin := h.directCandidate(); directOrigin != "" {
		body.Set("direct", directOrigin)
	}
	if session != nil && h.request.Header.Get("X-Mobile-Bridge-Native") == "1" && h.server.NativeCandidates != nil {
		candidates := &jsoncompat.Array{}
		for _, candidate := range h.server.NativeCandidates() {
			candidates.Items = append(candidates.Items, candidate)
		}
		body.Set("nativeDirect", candidates)
	}
	cookie := ""
	if session != nil && !viaRoute {
		// Route credentials are installed by the verified companion. The root
		// cookie formatter cannot renew them and would emit Max-Age=0.
		cookie = h.cookieValue(token)
	}
	h.output(http.StatusOK, body, contentTypeJSON, cookie)
}

func (h *handler) handleLogin() {
	value, err := h.readJSON()
	if err != nil {
		h.fail(http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	body := value.(*jsoncompat.Object)
	username, _ := body.MustGet("username").(string)
	password, _ := body.MustGet("password").(string)
	if len(username) > 200 || len(password) > 1000 {
		h.fail(http.StatusBadRequest, errorBody("账号或密码格式不正确"))
		return
	}
	var remember any
	if raw, ok := body.Get("remember"); ok {
		remember = raw
	}
	token, session, loginErr := h.server.Auth.LoginClient(username, password, h.client(), h.request.UserAgent(), remember)
	if loginErr != nil {
		rejected := loginErr.(*auth.LoginRejected)
		status := jsoncompat.NewObject()
		status.Set("error", rejected.Message)
		status.Set("loginStatus", rejected.Status)
		h.fail(http.StatusForbidden, status)
		return
	}
	// A fresh login replaces the caller's previous session.
	h.server.Auth.Logout(h.cookieToken())
	result := jsoncompat.NewObject()
	result.Set("csrf", session.MustGet("csrf"))
	h.output(http.StatusOK, result, contentTypeJSON, h.cookieValue(token))
}

func clientIP(request *http.Request) string {
	if host, _, err := net.SplitHostPort(request.RemoteAddr); err == nil {
		return host
	}
	return request.RemoteAddr
}

// client mirrors httpd.py's client(): the resolved client record, trusting
// forwarded IPs only on a secure HTTPS-tunnel host via a trusted proxy.
func (h *handler) client() *jsoncompat.Object {
	secure := h.secureHost()
	return h.server.Auth.Client(clientIP(h.request), h.request.Host,
		h.request.Header.Get("X-Forwarded-For"),
		h.request.Header.Get("CF-Connecting-IP"), secure)
}

// cookieValue mirrors httpd.py's cookie(): the Secure attribute rides along
// when the Host is an HTTPS tunnel origin. A direct session is intentionally
// cross-origin from the public page, so its HostOnly cookie uses SameSite=None.
// authenticatedSession resolves the request's session across both cookie
// forms (root login and route-scoped).
func (h *handler) authenticatedSession(token, sessionKey string, viaRoute bool) *jsoncompat.Object {
	if token == "" {
		return nil
	}
	if viaRoute {
		if sessionKey == "" {
			return nil
		}
		return h.server.Auth.GetSessionByKey(sessionKey, h.client(), h.request.UserAgent())
	}
	return h.server.Auth.GetForClient(token, h.client(), h.request.UserAgent())
}

func (h *handler) cookieValue(token string) string {
	value := h.server.Auth.CookieValueForHost(token, h.secureHost())
	if h.directPublicOrigin() != "" {
		value = strings.Replace(value, "SameSite=Strict", "SameSite=None", 1)
	}
	return value
}

var _ = json.Marshal
