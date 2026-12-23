# 团队成员能力档（Member Profile）重构设计

> 状态：已实施（2026-12-08～09，P1～P6 完成，线上三轮 12 路只读任务验证通过）。不兼容旧数据，旧团队数据已备份后清空。

## 1. 目标与约束

- **成员 = 能力档**：用户添加的是“用某种 Agent、某个模型、某档推理强度干活的能力”，不是某一个会话。团队可以用同一能力档同时开任意多个会话。
- **规模**：一次 Run 可能同时派出约 20 个会话，跨多种 Agent（kimi / claude / zcode / acpagent / codex …）和多档模型能力。
- **用户省事**：用户只描述能力档（Agent、模型、强度、角色、标签、一句能力说明），不选会话、不换绑、不决定开新对话。
- **省 token**：沿用交接包、会话续用、侦察三件套；续用粒度从“成员”细化到“工作线”。
- **不兼容旧数据**：旧 `teams.json` / `team-runs.json` / `team-journal.jsonl` / `team-inputs.*` 整体移入备份目录后清空，不写迁移代码。

## 2. 现状差距

| 现状 | 位置 | 后果 |
|---|---|---|
| `TeamMember.SessionID` 必填，成员“引用一个既有会话” | `internal/team/model.go:262`、`internal/httpd/teams.go:3884` | 加成员 = 建一个专用会话 |
| 普通成员任务直接发进 `member.SessionID` | `runner.go:1693`、`dispatcher.go:61-75` 回退链（14 处调用） | 同一成员只能串行 |
| 调度占位按成员 ID（`taskLeaseKey`） | `workflow_execution.go:14`、`scheduler.go:252` | “§5.2 同一成员单活动任务” |
| 执行会话按 `team:run:member` 建 | `teams_adapter.go:179` | 同一 Run 同一成员只有一个执行会话 |
| 模型设置靠复制绑定会话（且要求它在线） | `teams_adapter.go:233`、`teams_lead_context.go:256` | 没有绑定会话就没有模型设置 |
| 会话失效走 `Recreate` 改写成员绑定 | `session_recovery.go` | 与“会话由网关管理”重复 |
| 团队聊天身份 = Lead 成员的 `sessionId` | `web/app.js:336/755/2592/2642`、`teams.go:821` | 需改为团队级字段 |
| 并发默认 `maxParallelTasks=3`、桶 `5`，AIMD 准入在建会话之后 | `model.go:336`、`runner.go:1817 vs 1869` | 被拒时留下空闲会话 |
| 团队执行会话出现在主聊天列表，无回收 | `httpd.go:1352` | 20 个会话会淹没侧栏 |

## 3. 核心模型

```go
type TeamMember struct {          // 能力档
    ID, Name   string
    AgentKind  string             // kimi / claude / zcode / acpagent / codex …
    Model      string             // 空 = Agent 默认模型
    Effort     string             // 网关 8 档词表，空 = 默认
    Role       string             // lead / member / reviewer / advisor / scout
    Tags       []string
    Note       string             // 一句能力说明，给 Lead 选人用（如“便宜快，适合查找”）
    MaxSessions int               // 本档同时在途会话上限，0 = 只受全局上限约束
    Enabled    bool
}
type Team struct { …; LeadSessionID string }   // 唯一保留的长期会话：Lead 控制会话
```

- **同 Agent 多档合法**：`claude·opus·high` 与 `claude·sonnet·low` 是两个能力档；同一能力档不需要也不允许重复添加（Agent+模型+强度+角色相同即视为重复）。
- **工作线（thread）是会话的归属单位**：每个任务属于一条工作线，工作线绑定一个网关创建的会话。线程 ID 规则：
  - 新委派任务：`th_<member>_<taskID>`（各自独立，可并行）；
  - 返工 / 追问 / 评审修复 / 依赖它的同档后续任务：沿用来源任务的工作线（同一会话，上下文最热）。排队更新与中断更新沿用原任务的工作线（中断更新靠同一会话看到被中断任务的提示与进展）；审查格式修复 `revfix-*` 沿用审查任务的工作线，Swarm 候选的格式修复 `swfmt-*` 例外——有意新开会话并内联上一轮输出；
  - workflow：沿用 `workflowThreadID`。
- **Lead 控制会话**挂在 `Team.LeadSessionID`，由网关建团时创建、按 Lead 能力档设置模型；压缩 / `/new` 轮换它。团队聊天身份改用这个字段。

## 4. 会话生命周期与续用

1. **派发前选会话**（统一入口，取代 `member.SessionID` 回退链）：
   - 工作线已绑定会话 → 同档重派沿用；失败分诊换成员则清除任务的旧绑定，下一次派发选择新成员的工作线；
   - 绑定不等于送达：工作线另外记录确实收到过本工作线 prompt 的会话（`deliveredSessionId`，随 `task_running` 事实落账，可由 journal 重建）。已绑定但从未送达（首派记账后入队失败、停靠后 resume、崩溃在记账与入队之间）时，重派沿用绑定会话，并按首派重新附带交接包、迁移转录、续用简报与侦察结果；只有送达过的会话才不重复注入；
   - 本 Run 内同档有空闲会话、且它做过本任务的依赖 → 续用（任务内续用，最热）；
   - 跨 Run：沿事项 / 修订链找同档、同工作目录、已空闲且绑定时记录的模型与强度都匹配的会话，按现有 `decideContinuity` 规则（30 分钟热、5 万 tokens、60% 占用）续用或迁移；工作目录在会话打开后才查得到时（重启后未加载），打开后复查，目录不同的不续用；
   - 否则新建：交接包 + 写任务先侦察。
   - 会话设置随工作线绑定和 journal 保存；旧记录缺少设置时仍可恢复既有绑定，但不参与跨 Run 续用。交接包与增量简报过滤同批无依赖任务的各项任务记录。
2. **建会话**：`EnsureExecutionSession(team, threadKey, profile, cwd)`，键改为 `team:run:thread`；建好后按能力档 `UpdateSettings(model, effort)`，Codex 走 `Codex.UpdateSettings`。设置失败 → 派发失败并给出“模型不可用”原因，不静默降级。
3. **会话失效**（被清理 / 进程退出且无法 load）：工作线换新会话 + 交接包，不再有“成员会话恢复”。
4. **空闲回收**：沿用 `SweepIdle(5min)` 关进程（会话本身仍可 load；Claude 会话有后台任务在跑时暂不关闭）；Run 结束后的会话保留给续用，不删除。
5. **可见性**：团队工作线会话不进主聊天列表，只从团队的 Run / 任务卡“打开会话”进入。

## 5. 并发与资源上限

四层上限，取最小值：

| 层 | 字段 | 默认 | 说明 |
|---|---|---|---|
| Run | `maxParallelTasks` | 8（可调到 32） | 单个 Run 同时在途任务数 |
| 能力档 | `member.maxSessions` | 0（不限） | 用户想限制某个贵模型时用 |
| 供应商桶 | `maxProviderConcurrency` + AIMD | 6 | 键 `agentKind:model`，直接取能力档，不再读会话快照；遇限流自动收紧。空模型与显式默认模型经内存目录规范化为同桶；默认模型未知时按 Agent 保守聚桶，不得产生双倍上限 |
| 网关 | `GATEWAY_TEAM_MAX_LIVE_SESSIONS` | 24 | 所有团队同时在途会话总数，防止进程 / 内存失控 |

- **准入先于建会话**：先过 Run / 档 / 桶 / 网关四层准入并预留名额，再建会话，避免建了会话却派不出去。重启收养在途任务时补登记桶键与 AIMD 在途；watcher 启动前先记在途，退出时对称收尾。
- **AIMD 空闲重置**：5 分钟无活动表示旧限流信号已过期，窗口回到初始 ceiling（不低于当前在途+预留）并清冷却/lastGood，不回到 floor。空闲重置与同原因准入拒绝按状态变化打日志，包含桶键、window、inFlight、reserved。
- **阻塞归因**：能力档满、供应商桶满/冷却、网关满分别使用 `profile_capacity`、`provider_bucket`、`gateway_capacity`；工作线占用为 `thread_busy`。原因变化（含解除）落 `dispatch_block_changed` 审计事件与一行日志，相同原因不重复记录，不参与 Run 投影。
- **转发同样受限**：显式转发与 `request_context` 不创建 Task，但入队前仍取得四层名额与共享项目写锁；名额/写锁不足时动作保持 proposed 延后重试。缺省指派语为只读分析，转发回合终态后归还名额与锁，Run 不提前 fold。重启时按 `task_forwarded` 与提交账本恢复在途转发的名额、写锁和 AIMD 在途；未入队、账本终态或目标会话不可达的回合按已结算收口。
- **占位键改为工作线**：成员级“同一成员单活动任务”删除；写锁（共享工作区独占写）保持不变——并行写需要 worktree 模式。
- **资源事实**（见调研）：ACP 每个会话一个子进程（kimi 经 agent-host 共享一个子进程）；claude 每个会话约两个进程。网关上限是这里的保险丝。

## 6. 模型目录与设置

- **现状**：模型列表只能从某个在线会话的 `configOptions` 读（`/api/sessions/<id>/catalog`），没有按 Agent 的缓存；Codex 有与会话无关的 `Catalog().Models`。
- **新增按 Agent 的模型目录缓存** `agent-models.json`：
  - 任何该 Agent 的会话完成 `session/new|load` 时，把 `configOptions` 里的模型和强度表写入缓存（零额外成本）；
  - 缓存为空时，`GET /api/agents/<kind>/models?probe=1` 建一个隐藏的探测会话读取后丢弃；
  - Codex 直接用 `Catalog().Models`。
- **校验**：保存能力档时校验模型在目录中；目录过期导致派发时 `UpdateSettings` 失败 → 任务失败并提示“能力档模型不可用，请在团队设置中更换”。
- **强度**：沿用网关 8 档词表与各 Agent 的 `EffortMap`。

## 7. Lead 规划与派发规则

- **成员表**列出 `id / Agent / 模型 / 强度 / 角色 / 标签 / 能力说明`，并明确：
  - “同一能力档可同时承担多个任务，每个任务独立会话；相互独立的子任务应并行派出”；
  - “按能力说明和标签选档：查找、批量机械改动用便宜档，架构判断、疑难调试用强档”。
- **名额快照**随可委派的 Lead 回合落盘，包含显式计划的失败分诊。所有档都不单独限额时仍列出在途数，以及有上限时的网关总用量。
- **委派动作不变**（`delegate member=<profile>`），去掉“成员已有运行中任务”的拒绝；超出上限的任务排队，由调度器在名额空出后派发。
- **单 Run 任务数上限** `maxTasksPerRun` 默认从 12 提到 40，以容纳 20 路并行 + 返工。
- **转发 / 追问**（`forward.go`）：目标成员 → 来源任务的工作线（有）或新工作线，不再写 `member.SessionID`。
- **评审独立性**：评审任务永远是新工作线；默认评审档与作者同档时仍允许，但独立性等级标为“同档不同会话”。

## 8. 前端

- **建团表单 / 团队设置**：每个能力档一行：Agent、模型（目录下拉，含“默认”）、强度、角色、标签、能力说明、并发上限；Lead 选择不变。
- **删除**：成员会话相关的一切（换绑已删、`available` 改为“Agent 未安装 / 未登录”状态、移除确认里的“会话保留”文案）。
- **团队聊天身份**：`teamForSession`、`openTeamChat`、派发选择器、侧栏团队行全部改用 `team.leadSessionId`。
- **会话入口**：任务卡 / 实时面板“打开会话”继续用 `task.result.sessionId → dispatchSessionId → thread.providerSessionId`，去掉 `member.sessionId` 兜底。
- **主聊天列表**过滤团队工作线会话；团队页的“本 Run 会话”计数（在途 / 上限）使用调度的并行上限，Swarm 还受冻结策略和硬上限约束。
- 演示站 `site/demo-product` 同步。

## 9. 删除清单

- 后端：`TeamMember.SessionID`；`taskProviderSessionID` 与 `accountDispatch…` 的 `member.SessionID` 回退；`session_recovery.go` 与 `SessionRecreator` 端口；成员级 `taskLeaseKey` / `actionLeaseKey` / `teamMemberPending` / `DispatchBlockMemberBusy`；`actions.go` 的“绑定会话已失效 / 已有运行中任务”校验；`resolver.Cwd(member.SessionID)` 的 8 处 cwd 推断（改用 `Team.ProjectCwd` 或工作线会话 cwd）；`inheritSessionSettings` 用于成员的调用；`continuity.go` 中 `== member.SessionID` 排除。
- httpd：成员 `sessionId` 的校验 / 解析 / 唯一性 / 换绑 PATCH；`createTeamProjectSession(s)` 为成员建会话；`teamMemberKind/Available` 按会话判定；默认项目团队的“候选会话”。
- 前端：上述第 8 节所列。
- 测试：约 21 个 `internal/team/*_test.go`、37 个 `internal/httpd/*_test.go`、5 个 JS 测试中的成员会话夹具随之重写。

## 10. 实施阶段与验证

| 阶段 | 内容 | 验证 |
|---|---|---|
| P1 模型与 API | `TeamMember` 能力档、`Team.LeadSessionID`、httpd 建团 / 成员增改、模型目录缓存与接口 | httpd 单测 |
| P2 派发核心 | 统一选会话入口、工作线键、准入前置、四层上限、任务内续用、删除成员会话恢复 | team 单测：同档 6 任务并行各开会话；返工回同一会话；超限排队 |
| P3 Lead 与转发 | 能力档成员表、委派校验、转发 / 追问 / 评审线程规则 | team 单测 |
| P4 会话卫生 | 主列表过滤、网关在途上限 | httpd 单测 |
| P5 前端 | 建团 / 设置能力档编辑、模型下拉、团队聊天身份 | 前端测试 + 浏览器 |
| P6 清理与线上验证 | 备份并清空旧团队数据；新建团队（3 种 Agent × 多档模型），发一个可拆 8～12 路的只读任务 | 账本：并行会话数、各档桶、续用与侦察是否按预期 |

每个阶段 `make check` 通过后单独提交。

## 11. 风险

- **资源**：20 个 claude 会话约 40 个进程，内存可达数 GB；网关上限默认 24，可按机器调整。
- **账号池**：kimi / zcode 等每种 Agent 同时只有一个活动账号；切号要求该 Agent 所有会话都空闲，并行多时切号会被长期阻塞，额度用尽时整档任务可能一起失败。本次不改账号池，只在派发失败原因里标明。
- **惰性 Agent**（zcode、workbuddy）：会话建好后若 5 分钟内没收到首条消息会被回收且无法 load。准入前置后“建好即派”，风险降低；仍保留预热兜底。
- **写冲突**：共享工作区下写任务仍串行；20 路并行主要惠及只读、侦察和 worktree 隔离写。
- **限流**：同一供应商并行过多会触发 429；AIMD 会自动收紧，但首轮可能有一批任务被延后。
