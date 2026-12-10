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

当前 Go module 包含 45 个 `internal/` 包（含一个仅测试包）、两个命令入口和根嵌入包，共 48 个包。以下按代码所有权分组，依赖边以 `go list` 的直接 imports 为准。

| 所有者 | 包 | 对外职责 |
| --- | --- | --- |
| 组合入口 | `cmd/gateway` | 装配网关、Agent provider 与服务生命周期。 |
| 进程宿主 | `cmd/agent-host`、`internal/acphost` | 独立持有 ACP 子进程并通过本机 socket 复用。 |
| HTTP 边界 | `internal/httpd` | 认证后的 API、事件流、静态资源和域服务装配。 |
| 消息提交 | `internal/submission` | 定义提交账本状态字符串和拼装后消息的字节上限，供 HTTP 队列、Team 及迁移入口共用。包本身无依赖。 |
| Team 通知类别 | `internal/runnotification` | 定义 Run 事实生产方与通知投递账本共用的类别词汇。包本身无依赖。 |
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
| 会话模型 | `internal/model` | 归一化状态与请求。 |
| 历史契约测试 | `internal/service` | 仅测试时编译的历史服务模型，回放会话、提交和时间线的冻结场景。 |
| 时间线 | `internal/timeline` | 有界分页、详情与增量投影。 |
| 产物与上传 | `internal/artifacts`、`internal/uploads` | 会话引用的输出文件与不可变手机附件。 |
| 计划存储 | `internal/planstore` | 计划版本、批注与修订数据。 |
| 数据格式 | `internal/jsoncompat`、`internal/textutil` | 保序兼容 JSON 编解码和仅用于展示的文本清理。 |
| 生命周期 | `internal/lifecycle` | 网关控制文件、协作停止协议与配对响应。 |
| 网络发现 | `internal/lan` | 网关局域网服务发现与广播。 |
| 字节流 | `internal/transport` | 平台本机 socket/pipe 的连接封装。 |
| 私有文件替换 | `internal/atomicfile` | 同目录创建独占临时文件，写完并关闭后替换目标；提供保留缺目录错误和创建父目录两个入口。 |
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
| UI、构建 | 基线演示快照有 5 个过期脚本，生成器还尝试读取已迁走的原生资源路径。快照现已刷新，`check:web` 会检测缺失、多余及过期文件；手机预览保留独立浏览器 shim。 |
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

### ADR-001 官网预览保留静态快照

状态为已接受。Pages 与本地预览直接发布 `site/`，内嵌工作台必须适配子路径、CSP 和隔离 fixtures，因此产品 `web/` 继续作为唯一源码，`site/demo-product/web` 作为可再生输出。生成器提供只读 `--check`，并由 `check:web` 自动执行。手机首页使用 `site/demo-data/mobile-ui.js` 浏览器 shim，不注入原生 WebView 脚本。

### ADR-002 Run 终态规则由 Team 持有

状态为已接受。HTTP、输入队列、Lead 上下文和恢复对账共用 `internal/team.RunTerminal` 的执行终态规则。事件映射和目标完成分别保留自身规则。

### ADR-003 Team resolver 只暴露归属事实

状态为已接受。Team 需要区分未知会话和归属明确但当前不可用，因此端口返回 `known`、ACP Session 和错误。Manager 选择与开启归 HTTP adapter 所有。Team 当前只接收 ACP 成员，Session 生命周期仍由 ACP runtime 提供。

### ADR-004 ACP 原生历史适配器保持叶子边界

状态为已接受。七个 provider 的原生存储布局独立演进，`cmd/gateway` 是唯一装配者。适配器仅依赖 `acpview`、`agentmedia`、`jsoncompat` 和 `textutil`，不得相互依赖或反向依赖业务层。`cmd/gateway/architecture_test.go` 在 `go test ./...` 中自动检查此边界。

### ADR-005 Web Run 终态集合由团队主模块持有

状态为已接受。`web/team.js` 定义 `TEAM_TERMINAL_RUN_STATUSES`，懒加载顺序保证团队画布随后执行。`web/team-canvas.js` 直接使用该集合。Web 门禁用 `tests/test_shell_scripts.py` 检查产品和官网的脚本顺序及执行属性，用 `tests/test_lazy_assets.js` 检查延迟入口的实际加载行为。

### ADR-006 私有文件替换由存储基础设施负责

Team、Run 通知及工作区注册表的重复实现已迁入 `atomicfile`。文件格式、内存提交时机和读改写锁由各自业务包持有。需要显式 chmod 的 ACP Goal、认证会话，以及要求文件或目录 fsync 的回执继续执行各自的发布契约。

账号池 24 个写入点、ACP 创建与用量记录、计划、上传和内联图片也使用同一实现。HTTP 创建、提交、活动、目标命令四种账本仍分别编码数据，并保留“写入失败”和“替换失败”的区别及底层错误链。提交队列沿用自己的存储错误类型。

### ADR-007 Team Run 通知词汇与投递基础设施分离

Team 独立持有 Run 状态到通知类别的映射和通知文案。internal/runnotification 只定义 Team 事件生产方与 internal/notifications 投递账本共用的类别词汇；Gateway 负责把类别交给持久账本。Team 内部依赖白名单限于 acpruntime、atomicfile、jsoncompat、runnotification、submission、swarmeval、textutil；textutil 只做无依赖的展示文本清理，team 用它把成员结果里的回复指令（文件引用、后续操作、Git 回执）收成纯文本预览，不借此接触通知账本或 HTTP。

### ADR-008 Team 核心通过端口隔离 HTTP 与历史夹具

internal/team 只能通过自身声明的端口访问提交队列、会话及工作区能力，不依赖 internal/httpd 或 internal/service；内存/持久化模拟由 Go 测试文件提供。通知类别通过 internal/runnotification 共享，Team 不导入通知账本。ACP Session 运行时能力继续按现有端口契约使用。

### ADR-009 HTTP 组合入口与基础包依赖方向

internal/httpd 只能由 cmd/gateway 装配。atomicfile、jsoncompat、textutil、runnotification、submission 不依赖其他 internal 包；model、timeline 只依赖 jsoncompat/textutil，command、auth 只依赖 jsoncompat。ACP 投影 acpview 只依赖 jsoncompat、planstore、textutil；ACP 运行时 acpruntime 只依赖 acp、acpadapter、acpview、agentmedia、atomicfile、command、jsoncompat、planstore、subagents、textutil。该清单按当前生产 import 固化，由 Go AST 门禁检查。

## 优化任务池

| 优先级 | 工作项与退出条件 |
| --- | --- |
| 已完成 | 官网快照已刷新，`check:web` 对缺失、多余或过期资源报错；ego-browser 确认 Android 演示可切换到团队场景，浏览器 shim 已加载且没有打开原生对话框。 |
| 已完成一部分 | Resolver 不再泄漏 ACP Manager；Team 仍使用 ACP Session 的同步、取消、快照和回应能力。仅在成员执行方扩展后再评估通用会话端口。 |
| 已完成 | Go 测试约束 ACP 原生历史适配器的唯一装配入口与共享依赖白名单，阻止跨 provider 和向其他业务包反向依赖。 |
| 已完成 | Go AST 门禁固定 HTTP 装配入口、Team 与 ACP 运行时/投影的 internal 依赖白名单、历史适配器唯一入口及共享依赖；`check:web` 验证共享终态契约和官网生成快照。新增跨包依赖须经所有者核实后纳入清单。 |
| 已完成 | Web 团队画布直接使用 `team.js` 的 Run 终态集合；Node 画布测试显式注入 fixture，生成副本已同步。 |
| 已完成 | Team 验证命令的退出码由 `VerifyResult.ExitStatus` 解释。Run 列表、详情和目标证据复用它；目标验收继续单独检查工作区版本绑定。 |
| 已完成 | 七个原生历史读取器共用 `acpview.NativeSnapshot.LastTurnInProgress`。Claude 后台任务、ZCode 静默超时、各 provider 的读取缓存继续由原适配器负责。 |
| 已完成 | Team 快照、Run 通知、工作区注册表及隐藏项目已共用文件替换原语。目录契约、并发写入、旧读者的文件内容、失败后临时文件清理均有回归；限额进程实测写入 4 KiB 失败后旧版仍在。 |
| 已完成 | 全局通知设置只由 `notifications.SaveSettings` 合并和写入。HTTP 部分更新保留手机收件箱的显式关闭状态；进程内读写共用一把锁。原有配置文件的原地写入及权限语义保留。 |
| 已完成 | Run 通知先保存待发行再投递。首次写失败后的本地补写、关停水位与重启补记都通过生产入口验证；投递已成功时，下一轮只补写失败的回执。 |
| 已完成 | 删除会话先保存隐藏事实，再释放 ACP 句柄。查归属与打开句柄分开；打开中的会话和关闭时才生成的别名纳入回归。维护循环按隐藏记录过滤旧队列，兼容隐藏文件与队列使用不同别名。 |
| 已核实 | 通知设置、聊天策略和旧版普通完成账本保留原地写入。临时目录实测覆盖 0640 旧文件、符号链接、硬链接和不可写父目录。原地写入能维持这些配置，写入中断仍可能留下残缺 JSON；读取损坏文件时阻止后续保存并保留原始字节。 |
| 已完成 | 普通完成通知按旧版事件与接收地址分别记账。轮询与关停共用一次待写账本补存；已送达、部分失败、更换收件人和存储恢复后重启均有回归。聊天策略统一从当前设置及旧关注记录解析。 |
| 已完成 | HTTP 提交队列与 Team 恢复共用 `internal/submission` 的六个状态字符串。手写旧 Go 账本回归覆盖 HTTP 重复回执、队列卡与 Team 启动恢复，逐字检查原文件，并区分已有 `waiting_input` 与确实缺行。 |
| 已完成 | 队列发送与编辑、Team 上下文信封预算及聊天迁移共用 `submission.MaxBytes`。ASCII、CJK、四字节 UTF-8 临界值验证上限以字节计算，超限编辑保留原账本行。Codex 与 ACP 分支消息沿用其独立 Unicode 字符契约。 |
| 已完成 | Team 持有 Run 通知类别映射与文案。投递账本消费 `internal/runnotification` 的共同词汇；依赖边界测试阻止 Team 重新导入投递包。 |
| 已完成 | Codex 原地编辑、Codex 编辑分支和 ACP 编辑分支共用非空文本及 Unicode 字符数校验；普通提交账本继续执行 UTF-8 字节上限。 |
| 已完成 | Gateway 的 Go 源码边界门禁固定 internal/team 的内部依赖白名单，并用允许、拒绝及外部依赖样例验证规则。 |
| 已完成 | 手机收件箱内置 Provider 桶清单由 notifications 包私有值持有，不再通过可变导出切片暴露；新 Provider 仍按账本事件动态添加。 |
| 已完成 | GoalOutcome 状态标签由 Team 的只读查询函数提供，HTTP 聚合不再读取可变导出 map；未知状态仍返回空标签。 |
| 已完成 | AST 架构门禁固定 Team、HTTP 组合入口、ACP 运行时与投影、历史适配器及 jsoncompat/model/timeline/command/auth 等底层包的已验证依赖方向，并覆盖允许与拒绝的 import 样本。 |
| 已修复 | Issue scope hash 改变时，当前投影清除旧条件判断、确认、关闭和工作区证据，保留契约定义及幂等操作记录；旧持久历史只在新的目标操作发生时更新。 |
| 待确认 | 规划器 complete 是否可替代 Issue 范围的用户验收；不同 Issue 结果聚合为 Run 总结时，各状态的优先级和 next action 应如何定义。现有规则见[目标结果契约](team-run-outcome-contract.md)，待产品语义明确后执行。 |

## 批次记录

基线 `9e665509` 在隔离 worktree 通过 `make check`（编译、vet、单测和 race）及 480 项 Web 测试。第 23 项 `index-gzip` 的差异只涉及响应长度、SHA-256 与 ETag，已同步当前嵌入首页并通过 27 条 HTTP 对拍。

首个代码批次把 HTTP Run 终态判断迁移到 `team.RunTerminal` 并删除重复枚举，测试逐项覆盖所有已定义状态和未知状态。Go 全量编译、vet、单测及 race 门禁通过。

第二批把 `SessionResolver` 的 Manager 泄漏替换为归属事实 `known`，保留已知会话暂不可用时的重试语义。完整 Go 门禁再次通过。ACP Session 能力仍留在现有端口，未引入通用会话层。

第三批修复官网生成快照，并将只读漂移核验和浏览器 shim 约束接入 `check:web`。TypeScript 检查、482 项 Web 测试和快照核验全部通过。

第三批的浏览器回归在重生成的官网副本中切换到 Android 团队场景。内嵌工作台打开 `scene=team`，显示 Team 阶段和示例内容；页面加载浏览器专用 shim，未出现原生桥接对话框。

第四批在 Go 测试中固定 ACP 原生历史适配器的唯一组合入口和共享依赖白名单，定向测试通过。

第五批删除 Web 画布中的终态 fallback 集合，所有生产调用由 `team.js` 的集合驱动。484 项 Web 测试、TypeScript 检查和快照核验通过，浏览器确认 Android 团队演示继续工作。

第六批在 `test_lazy_assets.js` 固定 `team.js → app.js → lazy teamCanvas` 加载顺序，验证直接依赖不再需要终态回退副本。

恢复对账已删除独立的五项 Run 终态列表。七组用例以同一条完成事件验证终态跳过、暂停及等待输入结算任务，覆盖恢复与终态的定向单测和 race 均通过。

独立复审核对了截至 `fde7b7f9` 的全分支差异。画布资源更新后的首页摘要与 ETag 已通过 27 条 HTTP 对拍。演示生成器在清理输出前读取必需资源，保留首页源文件行尾。临时目录 CLI 回归覆盖缺少源目录、缺少加载器及 CRLF，485 项 Web 测试通过。

适配器依赖检查现覆盖模块根包、新顶层包和各平台源文件。用独立 Go 模块验证：合法装配通过，顶层 Windows 文件引用历史适配器和适配器引用模块根包同时被拦截。嵌套模块、vendor、测试文件和 testdata 均不参与生产依赖判定。

合入主线 `3a4d3a39` 后，`cmd/gateway` 还为自托管 ACP Agent 的成员、评审两个 profile 装配 `acpagents.AgentHistory`，共用同一读取器。ADR-004 的白名单覆盖上表列出的七个独立 provider 包。官网有五个生成文件随主线更新。27 条 HTTP 对拍中，三条 timeline.js 响应与主线源码字节一致，首页摘要反映合并后的资源；其余 23 条响应逐字一致。

官网新建聊天夹具从所选项目构建会话，并把执行方保存在该会话上。浏览器先在 ops 创建 CLI 聊天，再在 website 创建桌面聊天，重新打开第一条后仍显示 ops 和网关 CLI；Web 门禁 497 项测试通过。

首页加载顺序改由标准 HTML 解析器核验，同时覆盖官网子路径。给 team.js 增加 async、移除 app.js 的 defer、改成 module 或只保留 data-defer 的四个样本均被门禁拒绝。画布消费状态和延迟加载行为继续由 Node 测试执行。

HTTP 对拍的 SSE 读取器改为收齐一帧后解码 UTF-8。逐字节读取时，原测试把“脚本会话”固化成了十二个替换字符。修复后只调整 sse-state 的标题，27 条响应全部匹配。

独立复审补测了从空缓存直接加载团队画布，以及 MCode、OpenCode 在 SQLite 内容未变时跨过静默阈值的重读。官网自定义目录连续创建两条聊天后保留同一项目。验证未取得退出码的停靠 Run 现提供环境检查和重试提示；浏览器用模拟超时记录核实了未知徽标和可查看的命令输出。

`internal/service` 的三个模型文件已改为仅测试编译。Go 枚举得到 0 个生产文件和 8 个测试文件，直接生产构建该包被编译器拒绝，历史场景回放和 race 均通过。

同步 `main@fcdd8d12` 后从产品源码重建官网副本。三个静态时间线响应与脚本原文的 SHA-256 一致。首页的 33 个直接资源地址均匹配对应内容的哈希，还原资源地址和内联清单后，响应与源码逐字节一致。其余 23 条 HTTP 记录保持原样。合并树通过 Go 全量检查、506 项 Node 测试和 2 项 Python 测试。
