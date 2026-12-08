# 团队功能的上下文节约研究：会话续用与交接包

> 状态：研究 · 2026-12-08 · 未实现

## 1. 结论摘要

普通聊天的迁移/网关压缩之所以省 token，是因为它把"长历史"换成"有界转录 + 新会话"。团队功能目前在两个相反方向上浪费：

1. **太长**：成员会话与 Lead 控制会话跨 Run 无限复用，只有用户手动压缩 Lead 才会轮换；成员根本没有压缩入口。
2. **太冷**：Lead 执行会话、workflow/worktree/Swarm 会话每个 Run 新建，只拿到一行协议、任务正文和 ≤12000 字的依赖结果；会话恢复（`Recreate`）新建的会话什么都不带。新会话因此反复读代码、重新定位文件。

推荐四个互补机制，按投入产出排序：

| 序 | 机制 | 解决 | 额外 token | 风险 |
| --- | --- | --- | --- | --- |
| A | 交接包：新建会话首条注入网关确定性组装的结构化上下文 | 太冷 | 0（纯拼装） | 低 |
| B | 会话亲和：新 Run 按 Issue/workflow/成员自动续用上一个执行会话 | 太冷 | 负 | 中（并发/cwd） |
| C | Run 边界自动轮换：上下文占用超阈值时复用迁移管线压缩并换绑 | 太长 | 一次转录 | 中 |
| D | 简报去重：同一会话已收过同版本协议时只发短指纹 | 太长 | 负 | 低-中 |

决策规则一句话：**能续用就续用（B），不能续用就带交接包新建（A），续用对象太满就在 Run 边界轮换（C）。**

### 1.1 价值定位（约束所有方案）

- **对用户：省事。** 用户不决定"这条要求给哪个 Agent""要不要开新对话""什么时候压缩"。下文所有判定都由网关按账本事实自动完成，默认开启；界面只展示结果（续用了哪个会话、注入了什么），不弹选择。
- **对 Agent：省 token。** 重点压缩"上下文获取阶段"——读目录、搜索、读文件、回忆前情。方案 A/B 让前情不必重找，方案 E（第 11 节）把仍需的探索交给便宜的侦察 Agent，主对话只做判断和修改。

完整链路：**L0 网关确定性拼装（零模型）→ L1 侦察 Agent 便宜模型预取 → L2 主对话处理**，每一层只在上一层不够时才启用。

## 2. 现状：团队里的会话从哪来、带什么上下文

派发入口在 [runner.go](../internal/team/runner.go)（约 1680–1830 行）。会话选择分四类：

| 任务类型 | Provider 会话来源 | 生命周期 | 派发时注入 |
| --- | --- | --- | --- |
| 普通成员任务 | `TeamMember.SessionID` | 跨 Run 永久 | 任务正文 + 依赖结果（`BuildTaskContext`，默认 `MaxContextChars=12000`） |
| Lead 控制回合（`lead_control`） | Lead 的 `SessionID` | 跨 Run 永久，仅手动压缩/`/new` 换绑 | 完整 `BuildLeadBriefing`（成员表 + 动作协议）+ `continuationBriefing`（≤6000）+ Issue 归类简报 |
| Lead 执行 / workflow / Swarm / auto worktree | `EnsureExecutionSession`，键为 `team:run[-workflow/-task/-owner]:member` | 每个 Run（或更细）新建 | `[Lead execution]` 一行 + 任务正文 + 依赖结果；**显式排除** continuation |
| 会话丢失恢复 | `SessionRecreator.Recreate`，标题"团队会话恢复" | 替换成员绑定 | 无任何上下文 |

相关代码：

- 线程 ID 派生：`ExecutionThreadIDForContext`（[model.go](../internal/team/model.go)）、`executionThreadIDForTask`（[dispatcher.go](../internal/team/dispatcher.go)）。
- 执行会话供给：`teamExecutionSessionProvisioner.EnsureExecutionSession`（[teams_adapter.go](../internal/httpd/teams_adapter.go)），会继承成员模型设置（`inheritSessionSettings`），但不继承任何对话内容。
- 续轮血缘：`continuationBriefing`（[continuation.go](../internal/team/continuation.go)）只给 Lead 控制回合，内容为前轮目标/状态/最近结果各数百字。
- 主控压缩：前端 `leadContextAction('rebind')`（[app.js](../web/app.js)）+ 后端 `leadContextGuard`（[migrate.go](../internal/httpd/migrate.go)），要求无活跃 Run、无待处理输入。

## 3. Token 浪费点诊断

| 编号 | 浪费点 | 机理 | 证据 |
| --- | --- | --- | --- |
| W1 | 冷启动重复探索 | 同一 Issue 第 2、3 轮的 Lead 执行会话都是新会话，只知道任务正文，必须重新读目录、搜索、读文件才能动手 | `EnsureExecutionSession` 按 run 派生 requestID；`continuationBriefing` 对 `lead_execution` 直接返回空 |
| W2 | 长寿控制会话 | Lead 控制会话每回合重放全部历史；团队任务间隔常超过 provider 提示缓存 TTL（Anthropic 默认 5 分钟），长历史按全价重计 | 只有手动压缩/`/new` 会轮换 |
| W3 | 协议重复注入 | 每次 Lead 控制派发都注入完整成员表 + 动作协议；协议主串单行即约 1.5k 字（`actions.go` 动作格式说明），整段估计数千字，在长寿会话历史里堆叠 N 份 | `BuildLeadBriefing` 无"已注入"判定 |
| W4 | 成员会话无压缩入口 | 普通成员跨 Run 复用同一会话，只能依赖 Agent 原生自动压缩（不可控、可能丢细节、部分 ACP Agent 不支持） | `leadContextGuard` 只覆盖 Lead |
| W5 | 恢复会话零上下文 | 会话被后端清理后重建的替代会话等同于新人入职 | `Recreate` 只传 cwd 与标题 |
| W6 | 依赖结果只截前不分层 | `BuildTaskContext` 按字符预算保最新，没有"文件清单/决策/失败尝试"这类高密度结构，新会话仍需自己翻代码确认 | `appendSourceSummaries` 只附两行各 400 字 |

W1/W5/W6 对应用户说的"新对话重复查找上下文"，W2/W3/W4 对应"长对话越来越贵"。

## 4. 可复用的既有资产

方案不需要新的 Agent runtime，现有部件已基本齐备：

| 资产 | 位置 | 可用于 |
| --- | --- | --- |
| Issue 账本（Issue → 输入原文区间 → Run） | [issueproposal.go](../internal/team/issueproposal.go) | 判定"同一主题"，作为会话亲和的主键（B）与交接包的目标段（A） |
| `Run.Threads`（thread → providerSessionId 快照，含 `thread_bound` journal 事实） | [model.go](../internal/team/model.go) | 回溯"上一次谁在哪个会话做了这件事"（B） |
| `TaskResult`：`Result` / `FileSummary` / `CommandSummary` / `SessionID` | [model.go](../internal/team/model.go) | 交接包的已完成工作、关键文件、已执行命令（A） |
| 上下文占用账本 `UsageStore`（used/size，按 agent+session） | [usage.go](../internal/acpruntime/usage.go) | 续用前判断"是否太满"、轮换阈值（B/C） |
| Codex rollout `token_count` / `compacted` | [token_usage.go](../internal/store/token_usage.go) | Codex 会话的同等判断（B/C） |
| 有界转录 `TranscriptSource.BoundedTranscript(main/full/latest)` | [teams_adapter.go](../internal/httpd/teams_adapter.go) | 交接包的可选"近期对话"段；`request_context` 已在用 |
| 迁移/网关压缩管线（创建账本、幂等、结果不明保护） | [migrate.go](../internal/httpd/migrate.go)、[creations.go](../internal/httpd/creations.go) | 自动轮换（C），无需另写可靠投递 |
| 执行会话设置继承 `inheritSessionSettings` | [teams_adapter.go](../internal/httpd/teams_adapter.go) | 新会话沿用模型/思考强度 |

缺口：团队统计明确不做 token 成本归因（[stats.go](../internal/team/stats.go) 文件头：各 Agent 无可审计的 per-task 用量）。因此本方案的阈值只用**上下文占用率**，不用成本；收益评估用代理指标（第 10 节）。

## 5. 方案 A：交接包（冷启动会话的充足上下文）

**触发**：任何新建的团队会话的首个任务——Lead 执行会话、workflow/worktree/Swarm 会话、`Recreate` 替代会话、方案 C 轮换出的新会话。已续用（方案 B）的会话不注入。

**组装方式**：网关从账本**确定性拼装**，纯函数、零模型调用，与 `BuildTaskContext` 同层（新增 `BuildHandoffPack`，放在 `internal/team/handoff.go`）。版式：

```text
[Team handoff]
目标：<Issue 标题>；用户原话（截头尾）：<IssueInputLink.SourceText…>
完成条件：<doneWhen / 前轮验收结论>
已完成：
- run=<id> task=<id> 成员=<m>：<Result 摘要 ≤600 字>
关键文件：<聚合 FileSummary + ownedPaths，去重，按出现次数排序，≤40 条>
已执行命令：<聚合 CommandSummary，≤10 条>
失败与否决：<StopReason / 审查 verdict 拒绝理由 / 被拒动作原因>
未完成：<前轮未完成任务的 InstructionsHead>
原始记录：会话 <sessionId…>；需要细节时用 request_context 续读，不要凭摘要补写。
```

**预算**：独立于 `MaxContextChars`，建议默认 8000 字、上限 16000，并与依赖上下文共享 `promptHardLimit` 字节兜底。截断优先级：保留目标与关键文件 > 失败与否决 > 已完成摘要（旧的先丢）> 命令。

**范围选择**（谁的历史算"前情"）：

1. 有 Issue：该 Issue 关联的全部 Run（按时间，最多 8 个，复用 `continuationBriefing` 的环检测）。
2. 无 Issue：`ParentRunID` 血缘链。
3. 都没有（首轮）：不注入，保持现状。

**为什么不默认让旧会话写摘要**：让旧会话产出"交接说明"质量更高，但要额外一次输出回合、旧会话可能已被清理、结果不可确定性重放。可作为方案 C 的可选"退休回合"，交接包本身保持确定性，保证 `SentText`/`InputHash` 冻结语义不变。

**收益**：直接消除 W1/W5/W6 的大部分重复探索——关键文件清单通常就是新会话前 10 次工具调用要找的东西。

## 6. 方案 B：会话亲和续用（自动找到该继续的对话）

**目标**：新 Run 的执行任务不再无条件新建会话，而是先找"上次做这件事的会话"继续。原生会话里已有读过的文件、试过的命令和模型自己的推理，这些都不必重付。

**候选查找**（在 `EnsureExecutionSession` 之前，新增 `AffinityResolver`）：

1. 亲和键按优先级：`Issue ID` → `WorkflowID`（跨 Run 的同一 workflow 分支）→ `ParentRunID` 链 → 无。
2. 沿键找到最近的 Run，在其 `Threads` 里取同 `memberId` + 同 `executionContext` 的 `ProviderSessionID`。
3. 逐项校验，任一不满足即放弃续用、转方案 A：
   - 同 `agentKind`，会话可 `Resolve` 且不是 `sessionRecreationNeeded`；
   - cwd 一致（worktree 已被清理时必然不一致 → 放弃）；
   - 无在途回合，且未被其他未终态 Run 的线程持有（需要租约，见下）；
   - 上下文占用 `used/size < 0.6`（无用量数据时按"距上次活动 < 24h 且该会话回合数 < N"兜底）；
   - 用户策略允许（新增 `TeamPolicy.SessionAffinity`：`off` / `issue` / `lineage`，默认 `issue`）。

**租约**：续用即把会话从旧 Run 的线程"移交"给新 Run——落 `thread_bound` 事件并带 `reusedFrom: {runId, threadId}`。同一 providerSession 同时只能被一个未终态 Run 绑定；判定在 `commitRun` 内完成，保证并发 Run 不会把同一会话派两次。

**续用时注入**：不发交接包，只发增量简报：`[Team resume] 本会话上次参与 run=<id>，之后新增：<父 Run 之后的新结果/用户新指令摘要>`，通常几百字。

**与现有设计的关系**：总体设计（[team-overall-design.md](team-overall-design.md) §1）要求 ExecutionThread 随 Run 结束、避免污染成员私人上下文。续用只发生在团队自己创建的执行会话之间（`project=team-execution:<teamId>`），不动成员的私人会话，线程关闭语义仍由 Run 终态派生，只是 provider 会话可被下一个线程认领。

## 7. 方案 C：长寿会话的 Run 边界自动轮换

**对象**：Lead 控制会话、普通成员绑定会话，以及被方案 B 反复续用的执行会话。

**触发**（全部满足）：

1. 上下文占用 `used/size ≥ 0.7`（`TeamPolicy.RotateAtContextRatio`，0 表示关闭）；无用量数据的 Agent 不自动轮换，只在 UI 提示。
2. 处于安全边界：该会话无在途回合；Lead 控制会话还要满足现有 `leadContextGuard`（无未结束 Run、无待处理 TeamInput）。成员会话的条件放宽为"该成员在所有未终态 Run 中都没有 ready/dispatching/running 任务"。
3. 冷却：同一会话 30 分钟内最多一次，失败不循环（沿用网关压缩"每回合最多一次自动恢复"的思路）。

**执行**：直接复用迁移管线的 `compact` 操作，`scope=main`，后续指示固定为"你是团队成员 <id>，此会话由网关轮换承接，继续等待团队派发"。成功（`sent`）后：

- Lead：走现有 `rebind` 逻辑，从前端搬到后端（当前换绑在 [app.js](../web/app.js) 的 `onMigrated` 里，必须移到网关侧才能无人值守）。
- 成员：新增对称的 member rebind，带 `expectedSessionId` 乐观锁；失败只报告，源会话保持绑定不变。
- 源会话照常获得"网关压缩已完成"提示，与普通聊天行为一致。

**可选退休回合**：轮换前向旧会话发一条"写交接说明"任务（输出上限约 2k 字），结果作为后续指示附在转录末尾。质量更高但多一次输出回合，建议默认关闭、按团队开启。

**与 Agent 原生压缩的关系**：Claude/Codex 自带自动压缩，但时机在回合中途、内容不受控。网关轮换发生在 Run 边界、转录可审计，且对没有原生压缩的 ACP Agent 同样有效。两者可以共存：只要网关阈值低于各 Agent 原生压缩的触发点，就能在 Run 边界抢先完成轮换（各 Agent 原生阈值需逐个核实）。

## 8. 方案 D：重复简报去重

**问题**：Lead 控制会话每回合都收到完整的 `[Team delegation]`（成员表 + 动作协议 + 评审规则 + 自动派发说明）。会话越长，同一协议在历史里的副本越多，每回合都要重放。

**做法**：

1. 把简报拆成"静态协议"（成员表、动作格式、规则）和"动态部分"（continuation、Issue 归类、后台任务、本轮任务）。
2. 对静态协议算 `briefingDigest = sha256(协议文本)`，按 `providerSessionId` 记录"最后一次完整注入的 digest"（存在 Team store 侧，随 journal 事件 `briefing_injected` 重建）。
3. 派发时 digest 相同 → 只发 `[Team delegation v=<digest 前 8 位>] 协议与成员表未变，沿用本会话此前的完整说明。`；不同或无记录 → 完整注入并更新记录。
4. **失效条件**：会话发生原生压缩（acpview 的 `contextCompaction` 完成、Codex rollout 出现 `compacted`）、会话轮换或恢复、成员表或策略变化 → 清除记录，下次完整注入。
5. 每隔 K 次（如 20 次）强制完整注入一次，防止模型在长历史中"遗忘"。

**冻结语义**：去重决策必须在首次派发前做出并写入 `Task.SentText`；重派和 journal 重放沿用已冻结文本，不重新判定，与 [continuation.go](../internal/team/continuation.go) 注释中"由 `Task.SentText` 固定首次派发内容"的约定一致。

**收益估计**：单回合可省去数千字的协议副本；长寿 Lead 会话越长省得越多。风险在于检测不到压缩事件时，协议可能已经被压缩掉，靠第 5 条的周期性完整注入兜底。

## 9. 隐藏约束与反例

| 约束 / 反例 | 影响 | 处理 |
| --- | --- | --- |
| 派发文本必须确定（`InputHash`、`SentText` 冻结、journal 重放） | A/B/D 的注入内容不能在重派时漂移 | 所有判定在首次派发前完成并冻结；交接包只读快照，不读实时会话 |
| 续用的会话被两个并发 Run 同时认领 | 同一会话收到交错任务，结果归属错乱 | 租约在 `commitRun` 内判定，`thread_bound.reusedFrom` 落 journal |
| auto worktree 在 Run 结束后清理并反注册 | 续用会话的 cwd 已不存在 | cwd 校验失败即转方案 A；worktree 会话默认不参与亲和 |
| Swarm 写任务要求隔离执行 | 续用会破坏"独立执行"的证据前提 | Swarm worker 与独立审查会话排除在 B 之外 |
| 独立审查需要"未参与实现"的上下文 | 审查会话续用实现会话 = 自审 | 审查任务（`IsReviewTask`）永不续用、交接包不带实现者推理，只带 diff/文件清单 |
| 续用会话里可能有过时结论 | 旧会话按旧代码状态推理 | 增量简报写明"代码可能已被其他成员修改，以工作区为准"，并附自上次以来的 `FileSummary` 变更 |
| 有用量数据的 Agent 只有部分 | 只有在回合内上报 `usage_update` 的 ACP Agent 和 Codex rollout 有占用数据，其余 Agent 需逐个核实 | 无数据 → B 用时间/回合数兜底，C 只提示不自动执行 |
| 提示缓存 TTL | 续用长会话不一定便宜：缓存过期后整段历史按全价计 | B 的占用阈值 0.6 本身就限制了续用会话的规模；超阈值时交接包更划算 |
| 原生压缩后续用 | 会话还在，但细节已经丢了 | 检测到 `compacted` 后续用仍可进行，同时附交接包的"关键文件/失败与否决"两段 |
| 结果未知（`dispatching`）的会话 | 续用可能叠加到未确认回合上 | 存在结果未知任务的会话不参与 B/C |
| 成员私人会话 | 用户手工绑定的会话里可能有私人内容 | B 只在 `team-execution:*` 会话间续用；C 对成员会话的轮换需要团队级开关，默认关闭 |

## 10. 度量与分阶段落地

### 10.1 代理指标（不依赖 token 成本归因）

1. **冷启动探索回合数**：新执行会话首个任务里第一次写文件/给出结论之前的只读工具调用次数（读文件、搜索、列目录），从 acpview 活动轮统计。这是"重复查找"的直接度量。
2. **派发注入字符数**：`task_dispatching` 已记录 `InjectedChars`，增加交接包与简报（完整/去重）两项。
3. **会话占用曲线**：按 Run 结束时采样 `UsageStore` 的 used/size，观察长寿会话是否被控制在阈值以下。
4. **续用命中率**：带亲和键的任务中实际续用的比例，以及各放弃原因的分布。

### 10.2 分阶段

| 阶段 | 内容 | 改动面 | 验收 |
| --- | --- | --- | --- |
| 0 | 指标 1、2 先落地，拿到基线 | `stats.go` 增字段、dispatch 事件 payload | 现有 Run 可回看冷启动探索回合数 |
| 1 | 方案 A：`BuildHandoffPack` + 在 `EnsureExecutionSession`/`Recreate` 新建分支注入 | `internal/team` 纯函数 + runner 一处接线 | 冷启动探索回合数显著下降；派发文本确定性测试通过 |
| 2 | 方案 D：简报拆分 + digest 去重 + 压缩事件失效 | `actions.go`、新 journal 事件 | Lead 控制回合注入字符数下降；原生压缩后首回合必完整注入 |
| 3 | 方案 B：`AffinityResolver` + 租约 + `SessionAffinity` 策略 | runner 会话选择、`thread_bound` 事件扩展、teams_adapter | 并发 Run 不共享会话；worktree/审查/Swarm 永不续用 |
| 4 | 方案 C：后端 rebind（Lead 从前端下沉 + 成员对称）+ 阈值轮换 | migrate 管线调用方、lead-context 端点 | 无人值守轮换成功；结果不明不重发、不循环 |

建议先做阶段 0+1：风险最低，不改变会话拓扑，直接解决"新对话重复找上下文"这个最主要的痛点。B 和 C 改变的是会话归属，做之前应在阶段 0 的数据上确认收益。

**落地状态（2026-12-08）**：阶段 0 与阶段 1 已实现。

- 指标：`TaskResult.ExplorationCalls` 统计第一次编辑前的工具调用数（TodoWrite 类不计），`task_completed` 总是写入该字段（包括 0），缺字段即旧账本，统计记 -1；`task_dispatching` 新增 `handoffChars`。`RunStats.Context` 与 `TaskStat.Context` 汇总 `contextChars`、`handoffChars`、`explorationCalls`。前端暂未展示。
- 交接包：`handoff.go`（纯函数）与 `handoff_source.go`（按 Issue 链接取前情 Run，没有 Issue 时沿 ParentRunID 修订链，检测环并丢弃跨团队 Run）。注入条件：新建执行会话的首派（线程未绑定该会话），或恢复重建的成员会话；审查、顾问、分类、汇总任务和 Swarm 审查产物不注入。交接包在依赖上下文定稿后才拼入，超过账本字节上限时只截断交接包，结果随首派冻结进 SentText。
- 尚未实现：在任务详情界面展示交接包（10.3 第 3 条）、阶段 2～4、方案 E。

**落地状态（2026-12-08，续）**：方案 B（会话续用）与方案 E（侦察 Agent）已实现。

- 会话续用（`continuity.go`）：独立执行任务首派前按事项与修订链找上一轮同成员的执行会话，按旧会话状态分流：
  - 仍在进行（有在途回合，或被其他未结束 Run 占用）→ 新建会话 + 交接包；
  - 30 分钟内结束且占用低于 60% → 直接续用，只发 `[Team resume]` 增量简报；
  - 闲置超过 30 分钟但历史不足 2 万 tokens → 续用；
  - 闲置已久且历史长、或占用 ≥60% → 网关迁移：新建会话，交接包后附旧会话 main 范围转录（`[Team migrated context]`，保留尾部 12000 字）。
  - 闲置时长取终态 Run 的最后更新时间与旧会话最后一个回合开始时间的较晚者。会话认领原子且随 Run 结束失效；线程记录 `resumedFromRunId`，重派沿用。策略 `sessionContinuity: off` 可关闭。
- 侦察 Agent（`scout.go`）：成员角色 `scout`（团队设置可勾选）。新建执行会话去做写任务时，网关先插入只读侦察任务（`scout-<主任务>`），侦察在主任务的项目目录里进行、从侦察成员会话继承模型设置；主任务以软依赖等待侦察结束，侦察失败不级联、不影响 Run 终局。侦察结果由网关校验（cwd 内存在的文件、行号不越界、丢弃契约外字段）后以 `[Team context pack]` 冻结进主任务首派。Lead 成员表不列出侦察成员，也不能委派它。最近 3 次命中率都低于 30% 时自动停用。
- 统计新增：`continuity`、`resumed`、`migrated`、`scoutFiles`、`scoutHits`。
- 尚未实现：侦察结果的工作区版本绑定（11.4 第 3 条）、同版本同任务的侦察缓存复用、方案 C 与 D。

### 10.3 默认决策（按 1.1 价值定位）

1. `SessionAffinity` 默认 `issue`，不让用户选择是否开新对话；放弃续用的原因只在任务详情里展示。
2. 自动轮换默认开启：轮换不改写源会话（与网关压缩契约相同），属于非破坏操作。用户手工绑定的成员会话同样适用，但轮换后在团队界面给一次性提示。
3. 交接包与侦察结果在任务详情里只读可见（透明），不要求用户确认或编辑。

## 11. 方案 E：侦察 Agent 上下文预取

### 11.1 是否真的省：成本模型与反例

主对话自己探索的开销有三部分：

1. 贵模型处理每次工具调用的新内容；
2. 每次工具调用都要重读一遍不断变长的历史（有提示缓存时按缓存价，但仍随调用次数累积）；
3. 探索内容会一直留在主会话里，之后每一回合都要再付一次，还会让压缩更早到来。

侦察 Agent 用便宜模型完成 1 和 2，只把蒸馏后的几千字交给主对话，第 3 部分也随之缩小。

但它不是无条件划算，反例必须写进触发规则：

| 反例 | 原因 | 对策 |
| --- | --- | --- |
| 主对话仍要读改动目标文件 | 改文件前必须看到真实内容（Claude Code 强制先读后改） | 省的是**搜索/导航**，不是最终读取；侦察结果必须给出 `路径 + 行范围`，让主对话只读这些片段 |
| 侦察漏找 | 主对话照样要自己找，等于付两次 | 低置信度时明确列出"未找到/不确定"；命中率低的团队或 Agent 自动停用侦察（11.6） |
| 小任务 | 新开会话和多一个回合的固定开销大于节省 | 任务已给出明确路径、改动范围小、会话已续用（B）时不侦察 |
| Agent 自带子 Agent | Claude Code 的 Explore、Codex 的子任务本来就会用便宜模型探索 | 对自带子 Agent 的主对话降低触发优先级；侦察的独特价值在于**跨成员共享**和**无子 Agent 的 Agent** |
| 结论锚定 | 侦察给出"建议改法"会让主对话和审查失去独立判断 | 侦察只报事实（文件、符号、约定、测试），禁止给方案 |
| 结果过期 | 侦察之后其他成员改了代码 | 结果绑定工作区版本（HEAD + 未提交改动哈希），版本变化即失效 |

### 11.2 三层金字塔：先用零模型手段

| 层 | 执行者 | 内容 | 成本 |
| --- | --- | --- | --- |
| L0 | 网关确定性拼装 | 交接包（A）；上次参与以来的 `git diff --stat`；仓库有 `.codegraph/` 时用任务正文查询 `codegraph explore` 取符号源码与调用关系；对任务里出现的标识符、路径做 `rg` 定位 | 零模型 |
| L1 | 侦察 Agent（便宜/快速模型，只读） | L0 不够时，按任务探索并输出结构化上下文包 | 便宜模型 |
| L2 | 主对话 | 拿 L0+L1 结果，只读目标片段，然后判断与修改 | 贵模型 |

L0 往往已经能覆盖相当一部分导航需求，而且结果可审计、可复现，所以 L1 是补充而不是默认。

### 11.3 触发规则（网关判定，用户与 Lead 都不参与）

侦察**会**触发，当：写任务（`WriteLock != none`）派发到冷会话（新建或刚轮换），且 L0 结果不足（关键文件不足 3 个，或没有命中任务里提到的符号）。

侦察**不**触发，当：

- 会话已续用（B）且占用正常；
- 审查、顾问、Issue 归类、Lead 控制回合；
- 任务已经带了 `ownedPaths`，且这些路径都存在；
- 同一版本、同一任务文本已有缓存的侦察结果（直接复用）；
- 团队没有配置侦察成员，或侦察已因命中率低被自动停用。

不让 Lead 决定是否侦察：一来让 Lead 判断本身就要消耗 Lead 的 token，二来违背 1.1"用户不操心"的定位。

### 11.4 输出契约与网关校验

侦察 Agent 只输出一个机器块，不写文件、不执行改变状态的命令：

```text
<team-context-pack>
{"files":[{"path":"internal/team/runner.go","lines":"1680-1830","why":"派发时的会话选择"}],
 "symbols":[{"name":"EnsureExecutionSession","path":"internal/httpd/teams_adapter.go"}],
 "conventions":["注释用中文","派发文本须确定性冻结"],
 "tests":["go test ./internal/team -run TestThread"],
 "notFound":["没找到成员 rebind 的后端入口"],
 "confidence":"medium"}
</team-context-pack>
```

网关校验后再注入，不信任模型原文：

1. 路径必须是工作区内的相对路径且文件存在，行范围不超过文件长度；不合格条目直接丢弃并计数（计入命中率）。
2. 不接受 `files/symbols/conventions/tests/notFound/confidence` 以外的字段，不接受"建议改法"类内容。
3. 记录侦察时的工作区版本；派发主任务前版本已变化，就把结果降级为"仅供参考"，不阻塞派发。
4. 渲染进 `[Team context]` 时固定加一行：`以下是导航线索，不是结论；修改前请读取所列片段并以实际文件为准。`

### 11.5 落在现有机制上（几乎不需要新的运行时）

| 需要 | 复用 |
| --- | --- |
| 侦察身份 | 新增成员角色 `scout`，与 `advisor` 并列：只读协议在派发时由网关附加（参照 `BuildMemberBriefing`）；Lead 简报的成员表不列出 scout，避免 Lead 委派它 |
| 便宜模型 | 用 `EnsureExecutionSession` 建侦察会话后调用 `manager.UpdateSettings` 设置模型与思考强度（`inheritSessionSettings` 已有同样调用）；模型由团队配置给定，网关不硬编码 |
| 先侦察后执行 | 网关自动插入 `phase=scout`、`WriteLock=none` 的任务，并把主任务的 `DependsOn` 指向它；`BuildTaskContext` 已经会把依赖结果按预算注入、剥离嵌套信封 |
| 不阻塞 | 侦察超时或失败时依赖按"可跳过"处理，主任务照常派发并记录原因（需要给 DependsOn 增加软依赖语义，这是唯一新的调度概念） |
| 跨成员共享 | 缓存键 = 工作区版本 + 规范化任务文本哈希；同一 Run 内多个写任务、续轮主任务都可复用 |
| 冻结 | 侦察结果作为依赖结果进入首次派发的 `SentText`，重派不重新侦察 |

与 `phase=plan` 门禁的关系：现有门禁要求 implement 写任务依赖 plan 任务（[phase.go](../internal/team/phase.go)）。侦察放在 plan 之前，由 plan 任务消费侦察结果，Lead 规划也能少找一次上下文；两者不冲突。

### 11.6 反馈闭环与指标

- **命中率** = 主任务实际改动的文件（`FileSummary`）中出现在侦察 `files` 里的比例。
- **导航节省** = 主任务第一次写文件之前的只读工具调用次数，与 10.1 的冷启动基线对比。
- **侦察成本** = 侦察回合数与注入字数（有用量数据时加上下文占用）。
- **自动停用**：某团队 + 主 Agent 组合连续 N 次命中率低于阈值（如 30%）时自动停用侦察，只留 L0，并在团队设置里显示原因；不需要用户手动调参。

### 11.7 落地位置

把侦察插在第 10.2 节阶段 1（交接包 + L0）之后、阶段 2（简报去重）之前：L0 先上线并拿到命中率基线，再决定 L1 是否值得默认开启。
