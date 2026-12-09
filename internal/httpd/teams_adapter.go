package httpd

// teams_adapter.go 把 Server 的既有能力适配成 internal/team 的端口
//（docs/team-orchestration-plan.md §3.1 原则 3：team 只依赖接口，生产实现由
// httpd 装配提供，team 严禁 import internal/httpd）：
//   - QueueAdapter → submissions 账本（queue.go）：Enqueue 固定 mode="queue"，
//     绝不立即派发——派发时机完全交给既有 3s worker 与 settle 钩子；
//   - SessionResolver → resolveACP 的归属解析（server_bridge.go）与
//     manager.CwdFor 的工作目录读取；
//   - TranscriptSource → 迁移的源视图解析与转录压平（§7 成员间转发的
//     来源侧，只读会话快照）。
//
// 本文件不做任何调度决策；成员归属与 cwd 的「免 spawn」判定也在这里
//（teamMemberKind / teamMemberAvailable），供 teams.go 的成员绑定与列表
// available 标记复用。

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
	"github.com/BenedictKing/mobile-bridge/internal/team"
	"github.com/google/uuid"
)

// NewTeamAdapters 返回 team 服务所需的队列与会话解析端口。装配发生在任何
// ServeHTTP 之前（构造后直赋无同步的既有惯例）。
func NewTeamAdapters(server *Server) (team.QueueAdapter, team.SessionResolver) {
	return teamQueueAdapter{server: server}, teamSessionResolver{server: server,
		executionSessions: &teamExecutionSessionProvisioner{server: server}}
}

// NewTeamTranscriptSource 返回成员间转发（§7）所需的会话转录提取端口。
// 装配方在 NewService 之后直赋 Service.Transcripts。
func NewTeamTranscriptSource(server *Server) team.TranscriptSource {
	return teamTranscriptSource{server: server}
}

// teamTranscriptSource 只读解析成员会话的有界转录：源视图复用迁移的
// migrationSourceView（ACP 快照 > codex 历史/视图），压平复用
// migrationTranscript（按 scope 尾部偏置截断），但绝不用 migrationMessage——
// 它自带 migrate 专属头/标题/目录行并以「继续」指令尾行收束，套进
// [Team context] 会形成双层信封且尾行语义不当。这里由 teamTranscriptText
// 自拼正文行（role 标签复用 migrationTextsByLocale 的 roles 表）。
type teamTranscriptSource struct{ server *Server }

// BoundedTranscript 返回 sessionID 按 scope 裁剪的转录正文（无任何信封）。
// 找不到会话时返回错误（迁移的同款文案）。
func (t teamTranscriptSource) BoundedTranscript(sessionID, scope string) (string, bool, error) {
	normalized, valid := migrationScope(scope)
	if !valid {
		return "", false, fmt.Errorf("未知的转录范围：%s", scope)
	}
	view, err := t.server.migrationSourceView(sessionID)
	if err != nil {
		return "", false, err
	}
	return teamTranscriptText(view, normalized)
}

// teamTranscriptText 把规范化视图压平为转发正文：每条转录一行「角色：文本」，
// 复用 migrationTranscript 的 scope 预算与截断标记。role 标签固定 zh-CN
// （[Team context] 信封是中文，roles 表与信封语言保持一致）。
func teamTranscriptText(view *jsoncompat.Object, scope string) (string, bool, error) {
	entries, truncated := migrationTranscript(view, scope)
	if len(entries) == 0 {
		return "", truncated, nil
	}
	roles := migrationTextsByLocale["zh-CN"].roles
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		role := roles[entry.role]
		if role == "" {
			role = entry.role
		}
		lines = append(lines, role+"："+entry.text)
	}
	return strings.Join(lines, "\n"), truncated, nil
}

// teamQueueAdapter 把任务投递对接到生产 submissions 账本。
type teamQueueAdapter struct{ server *Server }

// Enqueue 以 mode="queue" 入账（queue.go enqueue）：同 id 同内容返回 prior 与
// duplicate=true 且零副作用；同 id 不同内容报「同一消息标识不能用于不同内容」；
// 文本超过 submissions.MaxBytes 字节硬上限同样报错——都映射为任务的确定性失败。
func (a teamQueueAdapter) Enqueue(threadID, submissionID, text string, attachments ...string) (string, bool, error) {
	if a.server.Queue == nil {
		return "", false, errors.New("当前网关未启用排队发送")
	}
	names := (&handler{server: a.server}).resolveAttachmentNames(threadID, attachments)
	entry, duplicate, err := a.server.Queue.enqueue(threadID, submissionID, text,
		"queue", "", nil, attachments, names, true)
	if err != nil {
		return "", false, err
	}
	return entry.Status, duplicate, nil
}

// Submission 返回账本条目；ok=false 只表示账本确无该条目（queue.go get 的语义）。
func (a teamQueueAdapter) Submission(threadID, submissionID string) (team.TeamSubmission, bool) {
	if a.server.Queue == nil {
		return team.TeamSubmission{}, false
	}
	receipt := team.TeamSubmission{
		NativeTurn: a.server.Creations.teamCodexTarget(threadID) != nil, ReceiptRequired: true,
	}
	entry := a.server.Queue.get(threadID, submissionID)
	if entry == nil {
		return receipt, false
	}
	// 爬梯耗尽（requeueEntry 第 10 次置 failed）只写 LastQueueError、Error 为空：带上
	// 底层原因（账本已截断至 500 rune），保留「队列派发失败」前缀，否则 team 侧只剩
	// 兜底文案，用户无从处理。
	errorText := entry.Error
	if errorText == "" && entry.Status == SubFailed && entry.LastQueueError != "" {
		errorText = fmt.Sprintf("队列派发失败（重试 %d 次）：%s", entry.QueueAttempts, entry.LastQueueError)
	}
	receipt.Status, receipt.Error, receipt.TurnID = entry.Status, errorText, entry.TurnID
	receipt.SentText, receipt.ACPTurnReceipt = entry.Text, entry.ACPTurnReceipt
	return receipt, true
}

// CancelSubmission 撤销仍处 queued 的条目（queue.go cancel）；条目已离开队列
// 时返回错误，team 侧按良性处理（副作用目标已不存在）。
func (a teamQueueAdapter) CancelSubmission(threadID, submissionID string) error {
	if a.server.Queue == nil {
		return errSubmissionGone
	}
	// A native start in flight may publish its turn ID before cancellation can proceed.
	if a.server.Creations.teamCodexTarget(threadID) != nil {
		unlock, err := a.server.lockThreadCommand(context.Background(), threadID)
		if err != nil {
			return err
		}
		defer unlock()
	}
	return a.server.Queue.cancel(threadID, submissionID)
}

// teamSessionResolver 映射 resolveACP：live session > manager.Knows > 冷 List
// 探测（server_bridge.go:81-138），不在此另写归属解析。
type teamSessionResolver struct {
	server            *Server
	executionSessions *teamExecutionSessionProvisioner
}

func (r teamSessionResolver) EnsureExecutionSession(teamID, key string, member *team.TeamMember, cwd string) (string, error) {
	provisioner := r.executionSessions
	if provisioner == nil {
		provisioner = &teamExecutionSessionProvisioner{server: r.server}
	}
	return provisioner.EnsureExecutionSession(teamID, key, member, cwd)
}

// DefaultProviderModel 让 NewService 在构造期取得内存默认模型查询，派发热路径
// 不再读取 ExecutionSessions 端口。
func (r teamSessionResolver) DefaultProviderModel(kind string) string {
	if r.executionSessions == nil {
		return ""
	}
	return r.executionSessions.DefaultProviderModel(kind)
}

// RecoverEmptyLeadSession 实现 team.LeadSessionRecoverer（见 recoverEmptyLeadSession）。
func (r teamSessionResolver) RecoverEmptyLeadSession(teamID, sessionID string) (string, bool, error) {
	return r.server.recoverEmptyLeadSession(teamID, sessionID)
}

// teamExecutionSessionProvisioner 为工作线创建会话（team.ExecutionSessionProvisioner）。
// 同一工作线键串行（同一请求的重试不能看到创建中的空认领），不同工作线
// 并行创建——20 路并行派发不会被一把全局锁串成排队。
type teamExecutionSessionProvisioner struct {
	server *Server
	locks  sync.Map // creationID → *sync.Mutex
}

func (p *teamExecutionSessionProvisioner) EnsureExecutionSession(teamID, key string, member *team.TeamMember, cwd string) (string, error) {
	if member == nil || teamID == "" || key == "" || cwd == "" {
		return "", errors.New("工作线会话缺少团队、工作线、成员或项目目录")
	}
	creationID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("mobile-bridge:team-execution:"+teamID+":"+key+":"+member.ID)).String()
	lock, _ := p.locks.LoadOrStore(creationID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	memberName := strings.TrimSpace(member.Name)
	if memberName == "" {
		memberName = member.ID
	}
	label := key
	if index := strings.LastIndex(label, "/"); index >= 0 {
		label = label[index+1:]
	}
	label = strings.TrimPrefix(label, "th_"+member.ID+"_")
	id, _, err := p.server.createProfileSession(profileSessionRequest{
		creationID: creationID, teamID: teamID, member: member, project: "team-execution:" + teamID,
		cwd: cwd, title: truncateSubText("团队执行 · "+memberName+" · "+label, 120),
	})
	return id, err
}

// DefaultProviderModel 从既有模型目录缓存读取 Agent 默认模型，供团队供应商桶
// 规范化桶键。只做内存查询；缓存未命中时返回空串，由 team 包保守聚桶。
func (p *teamExecutionSessionProvisioner) DefaultProviderModel(kind string) string {
	if p == nil || p.server == nil {
		return ""
	}
	catalog := p.server.agentModels.get(kind)
	if catalog == nil {
		return ""
	}
	value, _ := catalog.Get("defaultModel")
	model, _ := value.(string)
	return model
}

// Resolve 返回成员会话归属事实、当前 ACP Session 和打开错误。只读历史必须
// 在这里接入控制句柄，让不可恢复错误进入团队会话重建路径，而不是延迟到队列
// watcher 中变成普通任务失败。
func (r teamSessionResolver) Resolve(threadID string) (bool, team.Session, error) {
	if r.server.teamCodexSession(threadID) != nil {
		bridge := r.server.Codex
		_, _, ready, connected := bridge.FollowerStatus(threadID)
		if !ready || !connected {
			if _, err := bridge.Watch(threadID, 1500*time.Millisecond); err != nil {
				return true, nil, err
			}
		}
		return true, teamCodexSession{bridge: bridge, id: threadID}, nil
	}
	resolution := r.server.resolveACP(threadID)
	if resolution.err == nil && resolution.manager != nil && resolution.session != nil && resolution.session.ReadOnly() {
		session, err := resolution.manager.Attach(threadID, resolution.session.Cwd, resolution.manager.InitializeTimeout)
		resolution.session, resolution.err = session, err
	}
	if resolution.session == nil {
		return resolution.manager != nil, nil, resolution.err
	}
	resolution.session.Touch()
	return resolution.manager != nil, resolution.session, resolution.err
}

// Cwd 返回成员会话的工作目录：只查 live 句柄与既有 list 缓存（CwdFor），
// 绝不为了拿 cwd 去开进程——resolveACP 的 openACP 分支会 spawn，调度循环
// 每轮都会走到这里。解析不到返回空串（exclusive 写任务缺 cwd 时本轮跳过）。
func (r teamSessionResolver) Cwd(threadID string) string {
	if entry := r.server.teamCodexSession(threadID); entry != nil {
		return entry.ProjectCwd
	}
	agents := r.server.acpAgentSet()
	kinds := make([]string, 0, len(agents))
	for kind := range agents {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		manager := agents[kind]
		if manager == nil {
			continue
		}
		if manager.Get(threadID) == nil && !manager.Knows(threadID) {
			continue
		}
		if cwd := manager.CwdFor(threadID); cwd != "" {
			return cwd
		}
	}
	return ""
}

// teamMemberKind 解析成员会话归属的 agent kind：live 句柄或既有 list 缓存
// （含 canonical 占位）命中即得。绝不 spawn、绝不冷 List 探测——绑定成员是
// 创建请求的一部分，不允许以拉起 Agent 进程为副作用。前端只能从 /api/sessions
// 列表选择成员会话，而该列表本身来自各 manager 的 list 缓存，所以正常路径
// 总能命中；解析不到（未接入或已删除）时拒绝。
func (s *Server) teamMemberKind(sessionID string) (string, bool) {
	if s.teamCodexSession(sessionID) != nil {
		return "codex", true
	}
	agents := s.acpAgentSet()
	kinds := make([]string, 0, len(agents))
	for kind := range agents {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		manager := agents[kind]
		if manager == nil {
			continue
		}
		if manager.Get(sessionID) != nil || manager.Knows(sessionID) {
			return kind, true
		}
	}
	return "", false
}

// teamAgentAvailable 报告能力档的 Agent 当前是否可用（网关已配置该 Agent；
// Codex 需本机支持 CLI 团队成员），作为 Team 列表/详情里成员的 available
// 标记。不做探测，避免列表读取被阻塞。
func (s *Server) teamAgentAvailable(kind string) bool {
	if kind == "codex" {
		return s.codexTeamMemberSupported()
	}
	return s.acpAgentSet()[kind] != nil
}
