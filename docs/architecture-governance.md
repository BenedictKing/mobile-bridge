# 架构治理台账

基线提交为 `9e665509`，建立于 2026-11-28。本文记录系统架构现状、治理决策、优化任务和已验证批次。用户可见行为与协议仍以 [现行特性文档索引](specs/README.md) 为准。

## 目的与范围

以当前 checkout 的业务契约和真实调用为基线。逐批核对调用方、异常和恢复语义，优先迁移能减少多处同步修改的规则。包大小只用于选择审查区域。

## 系统结构与权威资料

| 修改对象 | 权威入口与边界 |
| --- | --- |
| 运行装配 | `cmd/gateway` 连接 HTTP、Codex、ACP、Team、账号与通知。`cmd/agent-host` 持有可复用的 ACP 进程。 |
| 协议与投影 | `httpd` 负责 HTTP/SSE，`ipc` 和 `acp` 负责各自的线协议；`model`、`acpview`、`timeline` 处理投影。 |
| 终端适配 | `store` 读取 Codex 历史，七种 ACP 原生历史读取器由 `cmd/gateway` 注入。`acpagents` 选择方言与命令。 |
| 业务域 | `team` 管编排和恢复，`account` 与 `accpool` 分别管理 Codex 接入和 ACP 池，`goal` 与 `acpgoal` 处理各自的 Goal。 |
| 客户端 | `web/` 提供共享页面，`mobile/shared/web/` 提供 WebView 增强，`android/` 和 `mobile/ios/` 管原生权限与桥接。 |
| 构建与验证 | 根 Makefile、`package-lock.json`、Android Gradle 与 Xcode 项目定义构建。`site/` 是 Pages 静态发布目录。 |

运行路径见[系统图册](system-runtime-diagrams.md)，调度与恢复见[团队图册](team-runtime-diagrams.md)。

### Go 包所有权地图

当前 Go module 包含 42 个 `internal/` 包、两个命令入口和根嵌入包。以下按代码所有权分组，依赖边以 `go list` 的直接 imports 为准。

| 所有者 | 包 | 对外职责 |
| --- | --- | --- |
| 组合入口 | `cmd/gateway` | 装配网关、Agent provider 与服务生命周期。 |
| 进程宿主 | `cmd/agent-host`、`internal/acphost` | 独立持有 ACP 子进程并通过本机 socket 复用。 |
| HTTP 边界 | `internal/httpd` | 认证后的 API、事件流、静态资源和域服务装配。 |
| 安全边界 | `internal/auth` | 会话时限、地址规范化、口令记录和访问策略纯逻辑。 |
| Team 域 | `internal/team` | Team、Run、Task、journal、队列、调度和恢复。 |
| Codex 运行时 | `internal/codex`、`internal/ipc` | 桌面 owner、显式 CLI 执行路由及本机 IPC 帧协议。 |
| Codex 接入 | `internal/account`、`internal/goal` | 接入与账号状态，读取原生 Goal，并限制可调用的运行时操作。 |
| ACP 账号 | `internal/accpool` | ACP 凭证池、额度查询、切换与脱敏投影。 |
| ACP Goal | `internal/acpgoal` | 网关托管 Goal 状态机、持久记录与受限派发。 |
| 自动评估 | `internal/jev`、`internal/swarmeval` | Jev 配置与评估、隔离候选副本及受控集成。 |
| 通知 | `internal/notifications` | 有界通知账本、游标、未读态和投递重试。 |
| 控制账本 | `internal/command`、`internal/conventions` | provider I/O 前记录控制意图；集中持久结果可见性约定。 |

| 所有者 | 包 | 对外职责 |
| --- | --- | --- |
| ACP 协议 | `internal/acp` | 标准输入输出上的 NDJSON JSON-RPC 传输。 |
| ACP 适配 | `internal/acpadapter`、`internal/acpagents` | 方言共用决策、附件构造、模式切换与本机 Agent 发现。 |
| ACP 会话 | `internal/acpruntime` | 子进程、会话、状态订阅、请求回应和配置能力。 |
| ACP 投影 | `internal/acpview` | 把 ACP 更新归一为网关会话视图并校验表单。 |
| Agent 历史 | `internal/claude`、`internal/codebuddy`、`internal/dsh`、`internal/kimi`、`internal/mcode`、`internal/opencode`、`internal/zcode` | 按各 CLI 自有磁盘格式只读索引历史和媒体。 |
| 内联媒体 | `internal/agentmedia` | 有大小限制、会话隔离和内容去重的本地媒体文件。 |
| 子 Agent | `internal/subagents` | 按各 Agent 原生存储布局只读发现子会话。 |
| Codex 历史 | `internal/store` | Codex rollout 与 SQLite 会话索引读取。 |

| 所有者 | 包 | 对外职责 |
| --- | --- | --- |
| 会话模型 | `internal/model`、`internal/service` | 归一化状态、请求并提供带注释的时间线读取。 |
| 时间线 | `internal/timeline` | 有界分页、详情与增量投影。 |
| 产物与上传 | `internal/artifacts`、`internal/uploads` | 会话引用的输出文件与不可变手机附件。 |
| 计划存储 | `internal/planstore` | 计划版本、批注与修订数据。 |
| 数据格式 | `internal/jsoncompat`、`internal/textutil` | 保序兼容 JSON 编解码和仅用于展示的文本清理。 |
| 生命周期 | `internal/lifecycle` | 网关控制文件、协作停止协议与配对响应。 |
| 网络发现 | `internal/lan` | 网关局域网服务发现与广播。 |
| 字节流 | `internal/transport` | 平台本机 socket/pipe 的连接封装。 |
| 隧道 | `internal/tunnel` | Quick Tunnel 与 SSH 转发进程。 |

## 依赖基线

对基线运行 `go list -f '{{.ImportPath}} {{join .Imports ","}}' ./...` 得到 45 个包、131 条直接指向 `internal/` 的依赖。Go 编译器检查包循环。`cmd/gateway` 有 30 条直接内部依赖，`httpd` 有 24 条，`acpruntime` 有 9 条；`jsoncompat` 有 36 个直接依赖方。

```text
cmd/gateway → httpd → team → acpruntime → acp / acpview
cmd/gateway → claude / codebuddy / dsh / kimi / mcode / opencode / zcode → acpview
Web / Android / iOS → 网关 HTTP API → 会话执行方、账本与历史存储
普通 Web 资源 → embed.go → 网关静态响应；Web 资源 → 生成脚本 → 官网演示
```

## 复杂度与规范偏离

| 治理面 | 基线证据与核查方向 |
| --- | --- |
| UI、构建 | 演示 Web 目录包含 121 个文件，除转换的首页外有 5 个脚本偏离源码。移动演示脚本仍从已迁走的路径生成。 |
| 领域模型、接口、状态、命名 | 基线中的 HTTP 终态镜像已删除，改由 `team.RunTerminal` 提供。Run/Task 主流程与 HTTP 团队接口仍是高复杂度区域。 |
| 数据、缓存、重试 | 原生历史与投影、可重建缓存与幂等账本分别核查。特别保留“结果未知”与“明确未送达”的区别。 |
| 配置、权限、日志 | 启动装配、持久配置和客户端投影分别有不同读者。核实优先级、脱敏和错误归属后才合并规则。 |
| 公共设施、测试 | `jsoncompat` 支撑有序对象与兼容序列化；调用数本身不构成替换依据。HTTP golden 冻结线协议与静态响应。 |

## 状态所有权与技术方案

| 事实 | 写入方 | 消费者与边界 |
| --- | --- | --- |
| 执行归属、创建与普通提交 | 网关创建/提交账本 | HTTP 依据账本路由与去重。当前连接状态另由对应运行时提供。 |
| 历史与当前回合 | Codex App、显式 CLI 或 ACP 会话 | SQLite/文件读取器和实时订阅提供输入，时间线、SSE 游标是读模型。 |
| Team、Run、Task、人工目标判断 | `internal/team` 的持久模型、journal 与服务 | HTTP、通知、Web 各自投影。Run 执行终态与目标判定分开。 |
| 登录、路由、通知 | 网关认证与通知记录，各原生壳管理本地路由凭据 | HTTP 写操作检查同源和 CSRF；通知投递记录单独重试。 |
| 草稿与会话视图 | Web 会话/本地存储；移动端保管恢复上下文 | 重连时恢复阅读位置和输入；业务写入保留提交 ID。 |

具体数据位置与恢复约束见[数据与可靠性](specs/deployment-data-reliability.md)。

## 决策记录

1. 保留独立的官网离线预览契约。考虑过发布时临时生成和保留静态快照并验证两种方式。现有本地预览、Pages 和测试都直接读取 `site/`，由同一个生成器负责写入和只读核对。
2. Run 状态分类属于 `internal/team`。已有公开谓词足以服务 HTTP、调度与恢复；恢复资格、事件类型和目标完成状态各有独立语义。
3. `team.SessionResolver` 暴露归属事实和 ACP Session，不暴露运行时 Manager。Team 当前只接受 ACP 成员，会话生命周期调用仍归 ACP runtime。

## 优化任务池

| 优先级 | 工作项与退出条件 |
| --- | --- |
| 高，待确认 | 官网快照可重现，CI 对缺失、多余或过期资源报错，离线移动端无真实桥接；同步涉及多个受版本控制的生成文件。 |
| 已完成一部分 | Resolver 不再泄漏 ACP Manager；Team 仍使用 ACP Session 的同步、取消、快照和回应能力。仅在成员执行方扩展后再评估通用会话端口。 |
| 中 | 比对 Web 画布的状态集、API 已有字段与独立加载契约。 |
| 中 | 按实际调用检查 ACP 历史解析、配置和存储公共设施中可安全合并的实现。 |

## 批次记录

基线 `9e665509` 在隔离 worktree 通过 `make check`（编译、vet、单测和 race）及 480 项 Web 测试。第 23 项 `index-gzip` 的差异只涉及响应长度、SHA-256 与 ETag，已同步当前嵌入首页并通过 27 条 HTTP 对拍。

首个代码批次把 HTTP Run 终态判断迁移到 `team.RunTerminal` 并删除重复枚举，测试逐项覆盖所有已定义状态和未知状态。Go 全量编译、vet、单测及 race 门禁通过。

第二批把 `SessionResolver` 的 Manager 泄漏替换为归属事实 `known`，保留已知会话暂不可用时的重试语义。完整 Go 门禁再次通过。ACP Session 能力仍留在现有端口，未引入通用会话层。
