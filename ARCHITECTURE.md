# 实现说明

当前 Go 网关的总体结构及关键状态见 [项目级运行图册](docs/system-runtime-diagrams.md)；团队编排的组件、执行/恢复流程与持久状态转换见 [团队编排运行图册](docs/team-runtime-diagrams.md)。两份图册均与规划文档中的后续能力分开。各功能域的现行特性契约见 [特性文档总索引](docs/specs/README.md)。持续架构治理状态、依赖基线与优化任务见[架构治理台账](docs/architecture-governance.md)。

团队执行状态与用户目标达成分别判定，具体见 [Run 执行状态与目标达成契约](docs/team-run-outcome-contract.md)。`goal_reviewed` 随 Run journal 保存按事项范围的完成条件、证据绑定和用户判断；Task.completed / Run.completed 仅表示执行事实，事项 resolved 需要当前目标的有效确认。

## 目标与执行边界

手机网页控制 Codex App 聊天，并可在已保存项目中新建空聊天。网关不拥有模型执行器，不替换已有聊天。已有聊天的执行与审批操作绑定 `hostId + conversationId + ownerClientId`，由 App 中相应 owner 执行。重命名是独立的元数据操作，使用所选主机的短期官方运行时调用 `thread/name/set`，不加载执行任务、不调用 `turn/start`，也不改变 provider、认证或审批策略。

默认继承已有会话的设置。显式选择模型时更新 `model`、`effort` 或速度档位。账号切换是独立的全局操作：仅桌面端添加凭据，双端选择已保存接入，退出官方桌面后替换本机认证及默认 provider，再启动核验。已有聊天的 provider 和审批策略不直接迁移；详情见 [账号与接入](docs/account-switching.md)。

## 原生 Goal 控制

本地 Goal 元数据通过受限的官方运行时连接读写，只允许 `initialize` 和 `thread/goal/get/set/clear`；该连接不加载或恢复聊天，不调用 `turn/start`，也不修改 provider、认证或审批设置。原桌面 owner 继续拥有实际执行和审批。当前 follower IPC 没有 Goal 写接口，SSH Goal 因此禁用；不能把此通路当作任意 App Server RPC 代理。

创建和每一次恢复有独立的持久化操作 ID；该操作的重试沿用 ID 和启动消息，后续恢复不能复用历史启动 ID。写入断连、超时和重启遗留的 sent/pending 均作为结果未知处理，只依据可确认的原生状态核验，不自动重放写入。手机提交所见目标的身份和状态，拒绝对已经变化的目标执行新操作；原生接口尚无原子条件更新，桌面与手机同时修改仍应避免。

修改目标要求 paused，通过官方 set 替换内容，重置统计、保留预算且保持 paused。暂停、修改和关闭撤销未发送的启动消息；队列派发前再次要求匹配的 active 目标。暂停/关闭本身不发送 turn interrupt，用户需要立即中断当前回复时使用独立的停止操作。

## 会话发现

本地通过只读 SQLite 连接读取 `$CODEX_HOME/state_*.sqlite`，筛选桌面聊天并排除子代理。尚无 IPC 快照时，可读取原始会话记录作为历史展示。WAL 模式且 `-wal` 缺失时，先复制到私有临时目录，并核对复制前后主文件的身份、大小和修改时间以及 WAL 仍不存在，再读取副本；并发变化时丢弃副本并等待重试。已有 WAL 时直接只读查询，保留最新提交。发现与历史读取不直接写入原数据库或会话文件；只有用户新建聊天会由网关新增独立的会话记录和索引行，已有记录始终只读。

发现兼容 `Codex Desktop`、`codex_work_desktop`、网关创建来源 `codex_mobile_bridge` 与 `mobile_bridge_go`、CLI 来源 `codex_cli_rs`/`codex-tui`/`codex_exec`，以及 `originator` 为空且 `source` 为 `vscode`/`cli`/`exec` 的旧记录。列表与单会话读取使用同样的来源和子代理限制。

HTTP 阅读请求先返回，保存历史和实时连接在后台加载，通过原有 SSE/长轮询更新页面。每条会话只发起一个后台连接任务，失败后间隔重试，手动重新连接可跳过重试间隔。SSH/SQLite 元数据读取不占用会话总锁；写操作仍须确认原生 owner 已连接。只读超时与写入结果未知使用不同提示。

网页点击或打开会话时，并行读取渐进历史并通过带 CSRF 的重连接口自动连接原生 owner。首屏不等待激活完成，切换会话取消旧页面请求，首次历史读取失败会自动重试。后台阅读、轮询和通知监听本身只订阅状态。打开会话、发送、处理授权或点击“重新连接”时，优先等待后台订阅；仍无 owner 才通过已有 `codex://threads/…` 链接让原 App 加载聊天，最多等待约 20 秒。该兜底可能切换桌面当前聊天，不调用第二个 app-server，不改 provider。连接失败时操作尚未发送，草稿保留。原 App 因 provider 缺失等配置问题无法恢复的聊天，网关也不会擅自迁移。

项目与 SSH 主机映射来自 App 的 `.codex-global-state.json`。远端只读取 App 已保存且有关联项目/会话的 SSH 别名；只读辅助脚本使用 `ssh` 和远端 Python，不向远端安装文件。主机与项目发现见 `internal/httpd/remote_hosts.go`，远端只读读取见 `internal/store/remote.go`：辅助脚本只执行网关生成的只读查询并读取远端 Codex 数据目录内的会话记录，解析、时间线投影与分页都在本机网关完成。

SSH 参数包含非交互认证、严格主机指纹检查和禁用额外转发。远端会话目前只读：网关未接入远端的运行 owner 与模型/Skill 目录，因此不展示目录控件，也不以本机目录代替；发送等写操作被明确拒绝。

本地与远端列表在合并后按最近交互时间排序、分页。项目优先采用显式归属，其次按最长工作目录前缀匹配。项目键带主机 ID，避免同名项目相互混淆。

`internal/httpd/discovery.go` 提供定时发现：后台协程每 10 秒重读各 Agent 的本机会话列表（Codex 直读 SQLite，ACP 强制刷新 `session/list` 读缓存），把身份、标题或项目的变化折叠成单调递增的 `listRevision`。`/api/activity` 响应随行携带该值，网页的 activity 轮询发现版本变化即自动重载列表，因此在终端或桌面 App 中新开的会话约一个发现周期内自行出现，无需手动刷新；空列表同样轮询。发现只读取本网关自己的原生来源，SSH 远端列表仍由显式请求驱动；没有任何客户端轮询 activity 超过 120 秒时循环暂停，不再为无人观看的列表反复 spawn Agent 进程。新会话 ID 由此进入 ACP manager 的列表缓存路由集合，深链打开也无需逐个探测。

## 新建聊天

登录后的 `GET /api/projects` 返回 App 已保存的本机及 SSH 项目；`POST /api/sessions` 接受项目键或显式 `cwd`、名称和请求 UUID。服务端重新解析已保存项目；显式 `cwd` 仅用于本机创建，必须是当前电脑已存在的目录，并在创建前经 `os.Stat` 校验。客户端不能指定任意主机、程序路径或配置覆盖。SSH 项目只用于展示与分组，手机端在 SSH 项目中新建聊天目前会被拒绝。创建接口沿用 Host、Origin、登录和 CSRF 校验。

`internal/codex/create.go` 优先由 `SessionStore.CreateThread` 在 `$CODEX_HOME/sessions/年/月/日/` 新建只含 `session_meta` 的 legacy rollout，并向现有 `state_*.sqlite` 插入同一 UUID 的新行，省掉临时 `app-server` 的冷启动与握手。标题同时写入 `name`/`title`；完整解析 `config.toml` 的 TOML 语法后，映射根级 `model_provider`（缺省 `openai`）、`sandbox_mode`、`approval_policy`，支持带引号和转义的键。启用 profile、复杂权限、历史或记忆配置、项目级配置覆盖或配置无法可靠解析时回退官方运行时，避免固化错误接入、权限或隐私偏好。写入前要求数据库候选唯一并核对所有必填列；缺少现有数据库、存在多个索引候选、遇到不认识的必填结构时，在任何写入前退回所选主机官方运行时的 `initialize → thread/start(ephemeral=false) → thread/name/set`，不能凭文件修改时间选择写入目标。索引插入失败会清理本次新建的 rollout，不影响已有会话。此路径不调用 `turn/start`，不会发送模型任务；新线程使用工作目录的当前运行时默认配置，不克隆已有聊天的临时设置。

创建结果和执行归属写入网关自己的 `creations.json`，重试复用同一聊天；请求可能提交但结果未知时不自动重放。Unix 平台网页新建默认选择独立的官方 CLI app-server，不自动打开 App；Windows 保留桌面路径。打开聊天只读历史，发送或显式重新连接时才恢复所选运行时。已有桌面聊天连接失败不静默改用 CLI。

`POST /api/sessions/<id>/execution` 显式交接执行方，保持聊天 ID、目录和 provider。交给 CLI 时先验证历史并取得原生写锁，成功持久化后才注册路由；交给桌面时先检查任务、审批、待处理提交、后台终端和子代理，释放 CLI 订阅后再持久化桌面归属并打开 App。交接不发送消息。`executionTarget` 表示选择的路径，`executionOwner` 仅表示已连接的原生写入者，两者分别展示。显式归属覆盖历史 CLI 回退条目，网关重启只恢复路由。

新建入口与原生 IPC 均受 App/运行时版本影响。官方运行时创建及 Mac 实际 App 接管已验证；直写记录另以隔离目录通过真实 `codex app-server` 的 `thread/resume` 回归，覆盖默认权限、`workspace-write + never`、带引号的自定义提供方，以及多库回退后的标题保留，不发送模型任务。权限断言读取恢复响应外层的 `approvalPolicy` 和 `sandbox`，先确认字段存在，再与官方对照比较。Windows 及 SSH 创建目前只有模拟路径检查，不能视为实机通过。

## 原生 IPC

macOS 使用 `$CODEX_HOME/ipc/ipc.sock`，Windows 使用 `\\.\pipe\codex-ipc`，两者均为 4 字节小端长度前缀，后接 UTF-8 JSON 帧。`--ipc-path` 可覆盖地址。

Windows 使用 CPython 标准库 `_winapi` 的 overlapped I/O 读取原始字节流，不使用 multiprocessing 的消息封装。关闭时先取消未完成 I/O，等待其结束后再释放 handle；发送有超时，空闲读取可被停止操作唤醒。不会另起 agent 替代桌面 owner。

| 操作 | 当前实现 |
| --- | --- |
| 初始化 | `initialize`，获得当前 IPC client ID |
| owner 识别 | 匹配 host / conversation 的订阅快照来源 |
| 会话订阅 | `thread-stream-following-changed` |
| 状态 | `thread-stream-state-changed` 的 snapshot / patches |
| 新消息 | `thread-follower-start-turn` |
| 编辑上一条用户消息 | `thread-follower-edit-last-user-turn` |
| 补充与停止 | `thread-follower-steer-turn` / `thread-follower-interrupt-turn` |
| 模型设置 | `thread-follower-update-thread-settings` |
| 历史加载 | `thread-follower-load-complete-history` |
| 授权与回答 | 对应的 command/file/permissions/user-input/MCP follower 方法 |

本地和 SSH 均先广播带 `hostId` 的订阅，从匹配会话的快照识别 owner，后续只接受该 owner 的状态。首次短等待结束后保留订阅，以接收延迟到达的快照；不把尚未加载的聊天当作历史读取错误。远端 follower 操作携带外层 `hostId`，协议版本按当前 App 约定调整。

这些方法来自当前安装版本的协议适配，不代表 OpenAI 对该接口稳定性的承诺。仓库仅分发网关实现，不分发 App 包或提取出的 App 源文件。

## 状态与重连

网页接收规范化后的会话快照。原生 patches 只有在 `baseRevision` 与本地一致时应用；失配时重新订阅完整快照。历史、工具输出、文件差异和待回答请求来自该状态。

桌面分页快照只含最近若干轮时，展示层按首个重合 turn ID 保留保存历史的前缀，再接上实时内容；完整快照仍具有最终权威，可正确反映回退或删除。此合并不改变原生 patch 基础，也不从保存历史推断新的待授权请求。

局域网默认使用 SSE，Cloudflare Quick Tunnel 使用有登录校验的长轮询；传输方式由 `/api/auth` 按入口宣告，SSE 断开后按封顶退避重连（带 `?since=` 游标续传），不回退轮询。切换聊天时用代次标识排除旧连接回包，浏览器草稿和 Skill 选择按主机与会话隔离。

### 固定公网入口下的局域网直连

`desktop.json` 的可选 `direct` 配置把一个固定公网 HTTPS origin 与一个局域网 HTTPS origin 绑定。原 HTTP 监听和 Cloudflare Tunnel 不变，网关另起 TLS listener，复用同一认证与业务实例。公网页面地址不跳转；`web/connection.js` 默认走公网，只有一次性 grant 交换成功且 `/api/auth` 返回相同 `instanceId` 后，才把 API、附件和 SSE 切到直连 origin。

公网会话与直连会话相互独立，不把 Cookie 放宽到父域。`POST /api/direct/grant` 要求公网已登录同源请求与 CSRF；短期单次 grant 绑定 public/direct origin，服务端只保存摘要。`POST /api/direct/exchange` 只接受对应公网 origin，直连 Cookie 为 HostOnly、HttpOnly、Secure、SameSite=None；公网 Cookie 继续 SameSite=Strict。CORS 只允许配置的 origin 和必要请求头，并支持 Private Network Access 预检，公网页面 CSP 只额外加入配置的直连 origin。

直连不可用、认证失效或图片加载失败时立即回到公网，并按退避和前台/online 事件重新探测。GET 与实时游标可以安全续读；POST/PATCH/DELETE 不跨链路自动重放，沿用原有结果未知与人工重试约定。退出登录会尝试撤销两个会话。未配置、配置无效或 TLS 端口不可用时只记录日志，原公网链路不受影响。一次性 DNS、证书与端口配置见 [固定域名教程](docs/fixed-domain.md)。

### 原生动态局域网发现与恢复

默认 LAN 模式且未显式设置 `lanAddresses` 时，HTTP 使用通配监听，Host/Origin 校验回调按当前网卡动态放行，热点导致 IP 变化后无需重启网关。显式地址列表仍保持静态绑定。已登录且携带 `X-Mobile-Bridge-Native: 1` 的 `/api/auth` 响应额外返回排除回环地址的 `nativeDirect` 候选；普通浏览器响应不变。

`internal/lan` 通过 `_mobile-bridge._tcp` 广播 TXT `v=1` 和稳定 `DeviceID`，端口复用现有 LAN listener。`desktop.json` 的 `lanDiscovery` 或 `GATEWAY_LAN_DISCOVERY=1` 显式开启，默认关闭；只有存在可信手机且有可发布物理网卡时才注册，配置、网卡和可信设备变化会更新广播，停机会撤销。广播失败不影响 HTTP。

Android 使用 `NsdManager`，iOS 使用 `NWBrowser`；两端把历史 origin 与 mDNS 结果并入现有候选竞速。mDNS/缓存候选先走匿名 `/api/connection/prove`，通过后才允许一次根凭据 `/api/auth` 引导，业务读取使用目标 origin 的派生 route Cookie。Android 的 `LocalRecoveryCoordinator` 与 iOS 既有 `moveChannel` 在公网主文档失败时安装 HostOnly route Cookie 并加载 LAN shell。正常公网页面仍只把 GET/HEAD/SSE 切到 LAN，写请求不跨链路重放；恢复后的 LAN 页面按同源方式提交写请求，服务端继续执行 CSRF 与幂等校验。该模式面向可信热点，详见 [Android 文档](docs/android.md)和 [iOS 文档](docs/ios.md)。

## 消息与审批

每条手机消息携带唯一提交 ID；发送前把状态写入私有记录。确认失败时保留 unknown 状态，不自动重放。排队消息在原会话空闲时发送，用户可撤回。SSH 主机分别保存提交记录。

审批回应绑定当前仍存在的 request ID，不允许通过 HTTP 发起任意 RPC。命令、文件和权限请求仅支持实现中明确允许的决定；过期或不支持的请求不会转发。

App 的异步问题通过原生 questionItemId 格式回答。若原任务仍在运行，则补充当前任务；否则在同一聊天启动回答该问题的新一轮。

## 自动继续

Jev 设置中的 `autoContinue` 开关让网关在回合结束后自动补发一条「继续」。维护循环按「活跃→空闲」的边沿触发（派发时写入时间戳锚点，因此短于一个维护周期的回合也能被察觉结束），触发后先跑确定性的额度关键词扫描，再由 Jev 以选择题判断任务是否完成与停止原因；无密钥时仅对意外中断（超时、进程退出、`max_tokens` 截断）恢复。额度或账单耗尽、用户手动停止、有待回答请求、原生 Goal 运行中或存在排队消息时一律不继续；任何人工消息、队列操作、审批或表单回应都会重置连续自动继续计数（上限 5 次）。自动继续本身是一条带 `autoContinue` 标记、确定性 ID 的普通提交记录，手机端可见且幂等。

## 账号池与额度自动切换

`internal/accpool` 为 ACP agent（kimi、zcode、minimax、workbuddy）维护多账号池：账号快照存于 `<dataDir>/pool/<kind>/`（kimi 单文件凭证；zcode `enc:v1:` 加密快照，Go 侧 AES-256-GCM 解密与 zcode-switcher 的 JS 实现交叉验证；minimax/workbuddy 导入 zcode-switcher 数据目录的单文件快照，workbuddy 的 `{$wbEncrypted}` 信封态凭据原样保留但不能调 API、也不能作为切换目标），`QuotaProvider` 接口按 agent 适配官方额度 API（kimi `usages`；zcode billing + BigModel monitor 兜底，429 渐进退避、全 401 重试一次；minimax remains 剩余百分比；workbuddy 积分三路查询合成单窗「积分」并附明细）。当前槽位账号按周期轮询（默认 5 分钟，`GATEWAY_POOL_POLL_SECONDS` 可调，负值关闭；剩余额度跌破 20%/10%/5% 时轮询自动加密为基数的 5/10/20 倍——默认 1 分钟/30 秒/15 秒，下限 10 秒，zcode 槽位剩余不足 2% 时直接主动核销一张 5 小时重置卡（coding-plan/reset 双 token 契约）而不等回合撞墙；kimi 槽位识别按 access token 的 `user_id` claim 匹配、token 链精确匹配兜底——官方 CLI 每 15 分钟轮换 token，精确匹配很快失配会让轮询静默跳过整个 kind），备用账号各自独立排期（`poller_backup.go`）：没有消耗时按低频间隔刷新（默认 1 小时，`GATEWAY_POOL_POLL_ALL_SECONDS` 可调，负值关闭，同时也是间隔上限）；与上次快照相比有主窗口已用比例上升时 10 分钟后复查，复查确认消耗后按「预计耗尽时间 ÷ 4」安排下次刷新（最快 5 分钟）；同一 Agent 的备用账号一次最多刷新一个、至少间隔 30 秒；速度状态在内存，重启后按「上次刷新时间加低频间隔」排期，不重复打仍然新鲜的快照。标记为 `auxiliary` 的辅助额度窗口（如 zcode 的 MCP 用量）不参与耗尽与自动切换判定——只有主 AI 额度能把账号踢出候选。

切换器（`switch.go`）拒绝在回合进行中或有待答审批时切换（409，列出来源会话）；切走前回读槽位漂移（官方 CLI 会轮换 refresh token），原子写入后通过 `Reconcile`/`session/load` 重挂存活会话，重挂失败自动回滚槽位并反向重挂；zcode 的 `project.session-lineage-invalid` 表示旧会话血缘永久损坏，此时关闭旧句柄并保留已验证的新账号，避免回滚到耗尽账号。zcode 活跃账号每次刷新额度前把官方 slot 回收到自己的池快照（仅在指纹明确匹配时覆盖），不再于运行时读取 zcode-switcher 快照；ZCode 没有客户端 `zcodeJWT` 续期接口，确认过期后必须重新登录。切换前用官方 billing 接口验证目标登录态，校验失败不关闭桌面、不改写当前 slot；验证通过后先 SIGTERM 关闭（8s 超时拒绝），关闭后重读并保存旧账号最后的 slot 回写，原子写入后还要核对目标账号指纹，不匹配立即回滚，完成后 best-effort 重启；workbuddy 同样先优雅退出桌面 App（osascript → 残留进程 kill），且自动切换有保守门控——桌面 App 运行中且 CLI 有心跳新鲜（120s）的活会话时拒绝仅通知，其 CLI 会话生效路径是 `apiKeyHelper`（`~/.codebuddy-rotate/helper.cjs` 从池里打印当前账号 token，切换即改写 `state.json` 与区域 env，首次切换才接管 `settings.json` 且拒绝覆盖他人 helper）。minimax 的槽位是 `~/.minimax` 六文件登录态（auth token + 投影文件 generation 保持一致、identity 缓存删除、loginEpoch 更换）。每次切换（含失败与拒绝）记入 `history.jsonl`，重启不丢。

自动切换（`auto.go`）有两条入口：`poolQuotaHook` 挂在自动继续钩子链首位，对疑似额度故障先用 jev 规则初筛、再实时刷新额度复确认（瞬时 429 不误切）；轮询越过 95% 阈值走同一路径。确认耗尽后 zcode 先试重置卡（官方 `coding-plan/reset` API，ZCode 桌面端契约：zcode JWT + provider family OAuth 双 token 鉴权，`FIVE_HOUR` 核销带幂等键）——有卡先消耗一张原地恢复（会话不动，无 coding plan 的 403 账号安全跳过），无卡或失败才走切换；距自然重置不足宽限期的窗口不烧卡。备用账号由各自的后台刷新触发（`Poller.OnBackupExhausted` → `HandleBackupExhaustion`），先申领再用卡，只恢复额度不切换，距自然重置不足 30 分钟或读不到重置时间时不用。自动用卡有独立开关 `autoResetCard`，对当前与备用账号都生效，关闭自动切换不影响它；手动用卡走 `POST /api/pool/zcode/reset-card`（`zcode_reset.go`），与自动用卡共用一把锁，先重读额度再消耗，请求标识即官方幂等键。重置卡另有闲时申领（`zcode_opportunity.go`）：额度刷新后若 5 小时 Token 窗口已用达到 50%（固定值）且处于闲时（中国标准时间周一至周五 14:00–18:00 之外），向官方 `POST /coding-plan/reset/opportunity` 触发一次服务端资格判断；被拒（3301）按 `next_try_at` 退避，网络错误 5 分钟后复用幂等键重试，其余 10 分钟后换键；不同账号的申领至少间隔 1 分钟。节奏上另有用量门槛（`zcodeOpportunitySchedule.pacingDue`）：距上次得到答复的申领，5 小时已用比例再升 5 个百分点且间隔不少于 5 分钟，或间隔不少于 1 小时才再问；当日观察到 2 张发放后只保留每小时一次。门控从 `history.jsonl` 派生：10 分钟冷却、每小时至多 6 次、24h 内切走 3 次即弃用该账号、最紧窗口距重置不足 5 分钟宁可等待。目标选最紧窗口余量最大的账号，并列取最久未用。切换成功后会对每个存活会话显式调用一次 Jev，旧回合的额度错误按已恢复背景处理；需要续跑时按 `ResumeAfterSwitchPrompt` 发送，独立预算 `MaxSwitchResume=3` 不占自动继续的 5 次额度；人为操作同时重置两个计数。开关持久化于 `pool/settings.json`（默认启用，`GATEWAY_POOL_AUTOSWITCH=0` 全局关闭），切换结果走既有通知渠道。HTTP 面为 `/api/pool` 与 `/api/pool/{kind}` 系列路由（`internal/httpd/pool.go`，含 `capture` 捕获/更新本机当前登录态与 `remove` 删除快照——后者只删池中副本、不动官方槽位），前端 `web/pool.js` 参数化为 Kimi/ZCode/MiniMax/WorkBuddy 四面板；Codex 在统一视图中只读，写操作 400 并指向「账号与接入」的既有切换流程。

登录也可以在网关内完成，不再依赖 zcode-switcher 桌面版：`login.go` 的登录状态机（`StartLogin`/`LoginStatus`/`CancelLogin`，新登录取代同 kind 的旧登录、迟到完成不落盘、`reauthId` 原位替换 token）挂载各家驱动——kimi/MiniMax 走 OAuth device flow（MiniMax 带 PKCE S256 与 cn/en 双区域），WorkBuddy 走扫码（重登直接得到明文 token，信封态账号由此恢复），zcode 走代理 OAuth（cli/init → poll，z.ai 专属 business token 交换，enc:v1 落盘与 zcode-switcher 同机互通）。路由挂在 `/api/pool/{kind}/login`（开始/轮询/取消），前端各面板有「添加账号」与 `reauth_required` 行的「重新登录」。

## 模型与 Skill

Windows 自动发现用户目录中的 App 运行时、常见安装目录、MSIX 包及 PATH；`--codex-bin` 可明确选择桌面对应版本。仅本机辅助运行时（目录、Goal、账号、新建）使用该覆盖，SSH 目录仍由远端运行时读取。

目录辅助进程只允许只读方法：`initialize`、`model/list`、`skills/list`、`config/read`、`account/read`、`configRequirements/read`。它不会调用 `thread/start`、`thread/resume` 或 `turn/start`。

网页选择的 Skill ID 来自目录，服务端按 ID 解析受信目录项，再转为原生 `{type: "skill", name, path}` 输入；网页不能直接传入任意技能文件路径。

## HTTP 与文件

账号密码采用 PBKDF2-HMAC-SHA256，登录 Cookie 使用 HttpOnly、SameSite，HTTPS 入口加 Secure。Host 和 Origin 必须在允许列表；写操作还需 CSRF 令牌（预认证的 `/api/login`、`/api/pair` 除外，二者依赖强制 Origin 校验）；`GET /` 的跨站导航（`Sec-Fetch-Mode: navigate`）放行静态页面，API 仍受保护。

静态网页由 `internal/httpd/static_assets.go` 在创建 Server 时从嵌入 FS 装配：JS/CSS 经 Go minifier 压缩一次，按最终内容生成哈希地址并重写 `index.html` 引用；旧地址继续可用。HTML 使用 `no-store`，原始地址通过 ETag 重新验证，哈希地址使用 `private, max-age=31536000, immutable`。所有静态响应保留统一安全头并按 Accept-Encoding 使用预生成 gzip；条件命中返回 304。装配失败由静态请求显式报告 500，不混用其他来源或半成品资源。

`web/lazy.js` 统一管理非首屏资源：生产 HTML 的非执行 JSON 清单把延迟组的原始 URL 映射到同次装配的哈希 URL。账号面板在点击入口后初始化，Markdown/KaTeX 与 Diff 在打开聊天前加载，Dagre 和团队画布在团队会话打开前初始化，Swarm 在进入 Run 详情后按需加载；普通团队 Lead 深链也经过画布初始化，图布局保留无图形库时的列表回退。加载器按依赖顺序去重，失败项可在下次进入时重试，不清空已成功的资源，也不触发任何业务写请求。既有脚本仍保持经典全局/CommonJS 兼容层，没有把本轮拆包等同于框架或 ES Module 全量重写。开发期可用锁定的 TypeScript 依赖解析全部自有 JS，并对以 `@ts-check` 显式纳入的文件执行 `checkJs`；新加载器、`SessionActivity` 与 `PendingCommands` 已纳入，既有动态模块按类型收敛进度逐步增加。该检查不进入 Go 构建或网关运行链路。

`web/team.js` 是 `TEAM_TERMINAL_RUN_STATUSES` 的唯一来源，`web/lazy.js` 保证团队画布在其后加载。`web/team-canvas.js` 直接读取此集合，不维护终态回退副本。`tests/test_lazy_assets.js` 固定主脚本顺序和延迟画布入口。

聊天内容、事件流、长轮询和附件接口均需要登录。文件访问仅允许当前聊天引用的本地工作目录或 visualizations 文件，并校验解析后的真实路径及大小；例外是运行时事件产生的 ImageView 条目（桌面截图可在工作目录之外），其路径按事件记录受信。远端文件不映射到 本机文件系统。

## 模块

桌面控制器通过绑定方法调用 Go 网关的独立 action 进程；网关启停和网络配置管理不监听网络。通知配置只在电脑端修改，沿用 Host、Origin、登录及写入 CSRF 校验，不返回 Token。网关以独立后台进程运行，退出控制器不会停止网关。

桌面服务管理托盘状态、手机地址和退出动作；仅显式停止才调用网关的协作停止协议。状态请求合并，停止失败保留控制器并显示错误。

网关停止使用带随机实例令牌的本地控制文件，退出时关闭隧道、IPC 和 HTTP。启动、停止入口以 `cmd/gateway` 与 `Makefile` 为准；文件统一使用 UTF-8，Windows 权限继承目录 ACL。

| 模块 | 职责 |
| --- | --- |
| `cmd/gateway`、`internal/lifecycle` | Go 网关启动、退出与实例控制 |
| `internal/httpd`、`internal/auth` | HTTP 路由、登录、同源与 CSRF 校验、事件流 |
| `internal/codex`、`internal/ipc`、`internal/store` | Codex 原生 owner 控制、IPC 与 SQLite 只读发现 |
| `internal/acpruntime`、`internal/acp`、`internal/acpagents` | ACP 会话、线协议与 Agent 方言装配 |
| `internal/acphost`、`cmd/agent-host` | 可选独立 Agent Host 与 socket 转发 |
| `internal/team` | Team/Run/Task 模型、调度、journal、恢复与验证 |
| `internal/jev`、`internal/conventions` | 权限预判与产物可见性约定 |
| `internal/subagents` | 按各 Agent 磁盘布局发现子 Agent 记录 |
| `internal/httpd/queue.go`、`internal/httpd/creations.go` | 提交与创建的持久幂等账本 |
| `internal/goal`、`internal/httpd/goal_send.go` | Codex 与 mcode 原生 Goal RPC、命令账本 |
| `internal/acpgoal`、`internal/httpd/acp_goal.go` | ACP 网关托管 Goal 的持久状态机、Jev 评估与有界派发 |
| `internal/account`、`internal/accpool` | Codex 接入切换与 ACP 账号池 |
| `internal/notifications`、`internal/tunnel` | 通知对账、Quick Tunnel 与 SSH 转发 |
| `internal/agentmedia` | ACP 实时与 Claude 原生历史的内联图片落盘、内容去重和编码剥离 |
| `internal/uploads`、`web/`、`android/` | 附件、网页与 Android WebView |
| `deploy/nas/` | NAS HTTPS 反代教程及可选 Docker 入口 |

`internal/team.RunTerminal` 是 Run 是否到达执行终态的唯一谓词。HTTP 投影、输入队列和 Lead 上下文都调用此谓词；`internal/team.terminalRun` 是同一包内的实现。暂停与等待输入不属于执行终态。恢复资格、事件映射和目标是否达成仍由各自状态规则判断。

`team.SessionResolver` 返回会话归属是否已知、当前 ACP Session 和打开错误。HTTP 适配器拥有 Agent Manager 的选择与开启流程；Team 不需要 Manager 类型来区分未知归属和暂时不可用。

ACP 原生历史读取器（`internal/claude`、`codebuddy`、`dsh`、`kimi`、`mcode`、`opencode`、`zcode`）由 `cmd/gateway` 装配。它们只依赖共享投影、媒体、JSON 和展示文本包，不互相依赖，也不反向依赖 HTTP、Team 或 ACP runtime。

## 多 Agent 适配

本节先说明当前 Go 控制面；随后保留的 Python Adapter 方言记录仅作迁移背景，已不是运行入口。当前代码定位以 [项目级运行图册](docs/system-runtime-diagrams.md)、`cmd/gateway/main.go`、`internal/httpd`、`internal/codex` 和 `internal/acpruntime` 为准。

### 控制模型

当前 Go 网关通过 `internal/codex` 与原桌面 App 的 IPC owner 控制 Codex 会话，通过 `internal/acpruntime` / `internal/acp` 控制 ACP 会话。`internal/acpagents` 根据 Agent kind 装配命令、能力和方言；会话可由网关直接启动子进程，也可经 `internal/acphost` 的独立 Agent Host 持有。`internal/httpd` 按会话归属路由读写，规范化视图交给网页时间线。下方历史段落中的 `bridge/*.py` 路径不参与现行网关执行。

Codex 提问分两种协议：原生反向请求通过对应 follower RPC 的嵌套 `response` 回答；`agentMessage.questions` 则投影为 `bridge/requestUserInputAsync`，答案以 `send_user_message_question_reply` 用户消息绑定原问题身份，运行中 steer、结束后启动后续回合。异步答复在外部发送前持久保存 pending 收据，同一问题的并发/重复提交复用收据；重启后的未决记录按结果未知处理，不自动重发。身份验证类原生请求仅允许在桌面处理。

ACP 的内联图片 `data` 与 Claude 历史的 `source.data` 共用 `internal/agentmedia`，在进入视图前保存为有大小上限、按会话隔离且按内容去重的本地文件。图片块不参与文字提取；用户、助手和工具消息通过附件 ID 接入既有预览与放大界面，编码和文件路径不进入网页消息流。Claude 原始历史只读，媒体文件保存在网关数据目录；会话列表扫描不写媒体文件。

### 历史 Python Adapter 记录（已退役）

Codex 与 ACP 两类 Agent 的控制面完全不同。Codex 由桌面 App 宿主：网关只读其 SQLite 会话库做发现，运行控制走桌面 App 暴露的原生 IPC（`bridge/ipc.py` 帧协议），任务存续依赖桌面 App 进程。Kimi（`kimi`）、MiniMax（`mcode`）、Claude（`claude`，经 `@agentclientprotocol/claude-agent-acp` 包装层）、DeepSeek（`dsh`，经 `@openma/deepseek-harness-acp` 包装层）、ZCode（`zcode`，经 `zcode-acp-server` 包装层）与 WorkBuddy（`workbuddy`，`codebuddy --acp`，握手超时 60s 以容纳技能目录冷启动）是 CLI 型 Agent，没有桌面宿主：网关在进程内直接 spawn 它们的 ACP 子进程，会话发现、历史、发送、审批、中断全部走 ACP JSON-RPC。`GATEWAY_AGENTS`（或 `MOBILE_BRIDGE_AGENTS`）环境变量决定注册哪些后端，默认 `auto` 自动探测本机已安装的 Agent。

### Adapter 接口与路由

`bridge/agents/base.py` 定义 `AgentAdapter` 抽象：会话列表/元数据、历史快照、发送与排队、审批响应、中断、目录（模型/Skill）、能力集合（`Capability`）与 `label`。`bridge/agents/codex.py` 是既有实现；`acp_adapter.py` 是 ACP 通用基类，`kimi.py`/`mcode.py`/`claude.py`/`dsh.py`/`zcode.py` 只声明启动命令、能力与方言差异。claude 的发现依次读 `CLAUDE_ACP_BIN` 环境变量、PATH 上的 `claude-agent-acp`、`npx -y @agentclientprotocol/claude-agent-acp`；dsh 同理（`DSH_ACP_BIN` → `dsh-acp` → `npx -y @openma/deepseek-harness-acp`）；zcode 同理（`ZCODE_ACP_BIN` → PATH 上的 `zcode-acp-server`/`zcode-acp` → `npx -y zcode-acp-server`，凭据取自 `~/.zcode`，包装层需要 Node.js 22+）；npx 首次运行要下载包装层，握手机超时随子类上调。

每个后端包装为一个 `Bridge`（`bridge/service.py`），`Registry` 维护 kind → bridge 映射。会话路由先查各 bridge 的 `listed` 集合（列表时填充）；未命中时（如重启后直接打开深链）逐个探测非 codex adapter 的 `session_meta`，命中即缓存，避免 `session_*`/`mvs_*` 标识落入 codex 的 UUID 校验而误报 400。HTTP 层按 `?agent=` 或该路由选择 bridge。

### ACP 传输与视图

`bridge/agents/acp.py` 实现 NDJSON JSON-RPC 传输：initialize 能力协商、`session/new`/`list`/`load`/`prompt`/`cancel`、`session/set_config_option` 与 `session/set_mode`，入向 `session/update` 通知与 `session/request_permission` 请求。`acp_view.py` 把 ACP 更新流规范化成与 codex 相同的 view 形状（turns/items/requests/状态），前端因此无需感知传输差异；`available_commands_update` 不进时间线，但逐会话缓存下来供 Skill 目录使用——kimi 把可激活的 Skill 广告为斜杠命令（用户级 Skill 带 `skill:` 前缀，内置 Skill 用裸名，另有 compact/status/usage/mcp/tasks/help 六个固定命令不视为 Skill）。ACP 没有原生 Skill 块，发送选中 Skill 时把首文本块改写为 `/<命令名> <正文>`，每次 prompt 只识别一个前导斜杠命令，因此 ACP 会话一次只能选一个 Skill。`session/list` 按 `nextCursor` 拉取全部页面并按 sessionId 去重（重复游标终止、最多 100 页），结果带 30 秒缓存（网关在启动时预热一次），避免每请求 spawn。`session_info_update` 同步自动命名/重命名后的标题；Agent 通过 `$/cancel_request` 撤销权限或提问时，网关移除对应待答卡而不影响其他请求。回合完成/失败不删除仍存活的反向请求，Kimi 后台提问、DeepSeek 超时提问可在 prompt 返回后继续回答；显式停止和空闲超时仍统一取消。客户端声明 plan 能力，`plan_update` 按 planId 更新 Markdown 计划，`plan_removed` 精准移除。Kimi 当前 ACP listSessions 未把 cursor 透传到底层 before；网关因此在 ACP 页读完后只读扫描 `KIMI_CODE_HOME`（默认 `~/.kimi-code`）下的 session state.json（含 session-meta 旧布局），按 sessionId 补齐缺失行，ACP 行优先，不依赖上游修复。prompt 等待按空闲判定：持续有 `session/update` 或存在待答复审批时不计超时；空闲超过上限即发送 `session/cancel`、把挂起审批答复为 cancelled，再标记 turn 失败，避免 agent 侧遗留孤立 turn 拒绝后续消息。

claude-agent-acp 只在首条消息后才把会话落盘：零消息会话跨进程 `session/load`/`resume`/`prompt` 均报 "Resource not found"。因此 `AcpAdapter.create_session` 对 `KEEP_CREATED_PROCESS` 的子类（claude）把创建进程保活为会话 handle（配置在 `session/new` 响应里直接播种，跳过 load/replay），首条消息就在创建进程内发出；会话入列前由 `_pending_created` 占位补进列表与 `session_meta`，agent 一旦列出即撤占位（占位 id 与入列 id 不一致时经 `_canonical_id` 钩子解析后撤），保活进程被 detach 的未入列会话同时撤占位。

dsh 的语义与 kimi 相反方向地不同：modes 与 `mode` 配置项是权限预设（read-only/workspace-write/danger-full-access），计划模式在独立的 `collaboration_mode` 配置项（default/plan）里。`DshAdapter._set_mode` 因此把桥接层 plan/default 映射为 `session/set_config_option` 写 `collaboration_mode`（服务端内部执行 `/plan` 命令），绝不调用会改权限预设的 `session/set_mode`；`AcpAdapter.VIEW_CLASS` seam 让 `DshSessionView` 忽略 modes、`mode` 配置项与 `current_mode_update`，只把 `collaboration_mode` 映射进 view.mode。claude 与 dsh 的 steer 走 `_session/steering` 扩展（`prompt` 块加 `_meta.steering.idleBehavior: promptRequired`），返回 `{outcome: 'injected'}` 或 `{outcome: 'promptRequired'}`——后者说明任务恰在竞态间隙结束，适配器回落为普通 prompt。dsh 创建会话即入列，优雅关闭释放写句柄后跨进程 load 正常，故 `KEEP_CREATED_PROCESS=False`（强杀进程会留下 "already owned by an active write handle" 残留，需避免）。

zcode（经 `zcode-acp-server` 接入 ZCode CLI 的 app-server）的方言：`session/new` 返回惰性占位 id，后端会话在首次 prompt 前不存在，占位因此从不入列——与 claude 同因走 `KEEP_CREATED_PROCESS=True`（创建进程保活为 handle）。实体化后 `session/list` 只出现后端 `sess_*` id（映射记录在 `~/.zcode/v2/acp-lazy-sessions.json`），占位 id 永不原样入列，`ZcodeAdapter._canonical_id` 按该映射把占位解析到已入列的后端 id 后撤销占位，避免列表重复。ZCode 3.3.0 的会话模式是 plan/build/edit/yolo/auto，没有桥接层的 `default`：`ZcodeAdapter._set_mode` 把 plan 原样透传、default 映射为包装层建会话时硬编码的 `yolo`，统一走标准 `session/set_mode`（zcode 的 `mode` 配置项与 modes 是同一状态，无需 dsh 式的视图隔离）。推理强度词表按模型变化（GLM-5.3 为 low/high/max 恒等映射；GLM-5-Turbo 只有 enabled/off，折叠到桥接层 minimal/none 两档），模型值形如 `providerId\modelId`（服务层模型 ID 校验因此放行反斜杠）。上游 ZCode CLI ≥0.16 删除了 steer/rewind，zcode 不声明 STEER 能力。

dsh 会话被桌面 App 持有时（dsh-acp 报 `already owned by an active write handle`）没有第二写者：网关改读 App 自己的 JSONL 会话转录（`~/.dsh/sessions/*/<id>/session.v4.jsonl[.zstd]`，zstd 用 `klauspost/compress/zstd` 解压，`compression:none` 的明文直接读取），把可见的 user/assistant/tool/todo 事件映射成 `acpview.NativeSnapshot` 并 1.5s 轮询，作为**只读**视图返回（`readOnly`、能力只留 fork，写操作 409）。能打开 ACP 句柄的 dsh 会话也挂同一个转录 follower：App 绕过该句柄继续驱动的回合仍会实时上屏，首个快照在打开时替换 ACP 回放一次；只读视图的「尝试接入」在空闲时可换成可写句柄，运行中的桌面回合会拒绝。

同一个 zcode 会话也可能被桌面 ZCode App 直接驱动：zcode-acp 只为它自己发出的 prompt 推送 `session/update`，桌面回合只落到两者共享的 `~/.zcode/cli/db/db.sqlite`（可用 `ZCODE_SESSION_DB_PATH` 或旧名 `ZCODE_SESSION_DB` 覆盖）。网关因此对该库做只读跟随（`internal/zcode`）：按变更签名轮询会话的 `message`/`part`/`turn_usage`/`todo`，把可见的用户消息、思考、正文、工具状态/输出、计划与会话标题重建成 `acpview.ApplyNative` 的轮次列表；桌面端回合在手机端一秒内显示「运行中」与步骤，回合结束把状态收回 idle 并触发排队派发（不触发自动继续）。ACP 仍是唯一控制面；原生库缺席或不可读时静默退回 ACP 回放，脚本化对拍模式不读该库。

### 当前 Go Capability 门控

Codex 与 ACP 的 user/assistant 文本在展示层统一移除完整的 `<system-reminder>…</system-reminder>` 块，内部提醒不会进入手机时间线，发送给 Agent 的原文不变。view 的可选 `usage: {used, size, stale?}` 统一表示当前上下文 token 用量：ACP 来自 `usage_update`，Codex 来自 `latestTokenUsageInfo.last.totalTokens` 与 `modelContextWindow`，其中 `last` 是最近一次请求的上下文占用而非累计计费用量；`tokenUsageFromHistory` 映射为 `stale`。前端在模型按钮上显示已用/总窗口，未上报时显示占位。

view 携带 `capabilities` 字符串数组与 `agent` 字段，前端据此门控：无 `steer` 隐藏"补充当前任务"选项；无 `goals` 隐藏目标模式；无 `skills` 隐藏 Skill 按钮；fork/edit 按钮依赖每行 `forkable`/`editable`（ACP 由 `internal/httpd/acp_fork.go` 的 `annotateACPForkability` 按轮次是否落定重新放开，分支实现为同 Agent、同目录的新会话加转录注入）；Fast 模式与额度档位随目录 `fastMode.allowed` 隐藏；`fullHistory` 由快照 `historyComplete` 决定。审批卡片对 `acp/requestPermission` 按 agent 返回的 `options` 动态渲染，kimi 的 AskUserQuestion 也走此通道并标记为提问卡片（问题文本 + 选项 + 跳过）；网页回应仍只回传 `optionId`（或 `cancel`），由 `Session.Respond` 统一翻译成 ACP 的 `{outcome:{outcome,optionId}}` 线格式（optionId 先对请求选项校验，非法回应保留卡片可重答）。`elicitation/create` 表单支持单选、多选及 Other 文本字段，数组按 `minItems`/`maxItems` 校验，OpenCode 的 `format`/`pattern` 字段保持可渲染，文本 pattern 由浏览器原生校验。状态文案与会话行标题按 `BridgeI18n.agentLabel(view.agent)` 显示 Agent 名称。通知路由见 `bridge/notifications.py`：watch/policy 接受非 UUID 会话标识，经 Registry 路由到对应 bridge；推送标题使用 adapter 的 `label`；`notification_candidates` 的 SQLite 全局发现仍是 codex-only，ACP 会话依赖显式关注。

### 生命周期限制（首段为 Python 历史记录）

ACP 会话的任务存续依赖网关进程：网关停止时其 spawn 的 Agent 子进程随之退出，进行中的 turn 中断且不续跑。网关重启后，`Notifications.resume_watched`（`bridge/notifications.py`）在后台对每个 watched 的 ACP 会话重新 `session(background=True)` 附接，通知监控随之恢复；单个会话失败只记日志，不影响其他会话或启动。未被关注的会话不自动重连，打开聊天时再附接。codex 会话不受此限（任务由桌面 App 持有）；经 Agent Host socket 接入的 ACP Agent（见下节）也不受此限——其子进程由 launchd 托管的 Host 持有，网关重启只断开 socket 连接，进行中的 turn 在 Host 侧继续跑，重连后经 `session/load` 恢复视图。

多 Agent 启用（Go 网关，`cmd/gateway/main.go` + `internal/acpagents`）：默认像 Python 网关的 `--agents auto` 一样自动探测本机已安装的 agent（kimi/mcode/opencode/workbuddy 走 env 覆盖→`~/.<dir>/bin/<name>`→PATH，CLI 自带 `acp` 子命令，workbuddy 的 `CODEBUDDY_BIN` 覆盖与 OpenCode 的 `OPENCODE_BIN` 一样不以数据目录为已安装凭据；zcode/claude/dsh 走 env 覆盖→PATH 二进制→网关托管安装（`internal/acpagents/managed.go`：`~/.local/share/mobile-bridge/acp/<包名>`，每次启动进程前确认已装，缺失则 `npm install` 到临时目录再整体改名替换，运行中的 Agent 不会读到半写文件；不自动升级，升级须停网关后删除该目录。取代原 `npx -y` 回退——其 `~/.npm/_npx` 缓存会被清理工具删除并在 Agent 运行中原地重装，导致 `spawn Unknown system error -88`），`~/.zcode`、`~/.dsh` 目录或对应 CLI 在 PATH 也算已安装）。`GATEWAY_AGENTS`（或沿用 `MOBILE_BRIDGE_AGENTS`）可显式指定逗号列表或 `auto`；`GATEWAY_ACP_BIN`/`GATEWAY_ACP_BINS` JSON 映射仍然优先（多词值按完整 argv 启动，单词值保留旧 `acp` 子命令语义）。会话路由按「归属」而非 id 前缀：活跃子进程、缓存的 `session/list` 行（30 秒 TTL）与 zcode 惰性占位（经 `~/.zcode/v2/acp-lazy-sessions.json` 解析到后端 `sess_*`）都能命中 ACP 分支，与 codex 共用同一套持久时间线投影（视图/时间线/变更/轮询/SSE）。新建会话在首条消息物化后端会话前由网关的 pending 集合兜底显示。workbuddy 的 `codebuddy --acp` 只实现 `session/load`、不实现 `session/list`（-32601），其会话清单改由 `internal/codebuddy` 直读 CLI 的原生记录目录（`~/.codebuddy/projects/<cwd slug>/<sessionId>.jsonl`，与 Claude Code 同布局）经 `Manager.NativeList` 回退产出：标题取 CLI 自产的 `ai-title`（缺省回退首条用户消息），cwd 取消息行（无 cwd 的记录不可 `session/load`，不入列），recency 取记录文件 mtime。WorkBuddy 的 `stopReason:"refusal"` 若携带 `_meta["codebuddy.ai/errorMessage"]`，网关解析嵌套错误并生成可见失败行；401/auth 显示 CLI `/login` 指引，不再静默结束为空白回合。opencode 不发 legacy `modes` 字段而以 `mode` 配置项（build/plan/自定义 agent）广播，`Session.SetMode` 对无 modes 对象的 agent 回退走 `session/set_config_option`，桥接层 default/plan 映射为 build/plan。zcode 自动启用时同步拉起 coding-plan 凭据自愈（`internal/acpagents/zcodecreds.go`，原生 AES-256-GCM 解密 `enc:v1:`，含模型阵容同步与幽灵套餐禁用，2 秒轮询重愈）。桌面服务继承网关进程的 Agent 配置；脚本化对拍模式（`GATEWAY_DISABLE_STORE=1` 且 `GATEWAY_DISABLE_IPC=1`）不探测本机，保持 golden 确定。

Agent Host（`cmd/agent-host` + `internal/acphost`）：把某个 ACP Agent 的子进程从网关进程剥离到独立的常驻 Host 进程，网关经 Unix socket 接入（`acpruntime.Manager.HostSocket` 非空时走 `acp.StartSocket`，否则照旧直接 spawn）。Host 持有 Agent 子进程并复用多条网关连接：页面打开一个会话时网关会并发发起 `initialize`/`session/load`/`session/list` 等多条 ACP 连接，Host 为每条连接维护独立的请求 id 转发映射，响应按来源连接送回原处；Agent 反向请求（如 `session/request_permission`）按会话 id 绑定到发起该会话的网关连接，避免应答串线。配置侧 `GATEWAY_ACP_HOST_SOCKETS` 是 kind→socket 的 JSON 映射（`GATEWAY_ACP_HOST_SOCKET` 是仅 `acp` 一种的简写），每种 Agent 一份 launchd 服务；Makefile 以 `ACP_HOST_KIND`（默认 `kimi`）参数化生成 `make start-agent-host` 的 plist 与 socket 路径。采用 Host 模式的理由是三类：Host 二进制签名身份稳定，macOS TCC 目录授权跨网关重编译不失效；Agent 子进程由 Host 持有，网关重启/崩溃不杀会话；常驻子进程省掉每次 spawn 的冷启动（Kimi 的主要动机）。不满足这些诉求的 Agent 维持网关内直连 spawn，两种路径可混用。

### 会话迁移

权限请求保留 Agent 提供的具体命令、工作目录、网络上下文和文件变更，前端按请求类型显示可审计详情及风险标签；批准动作仍由 Agent 原生选项和用户明确点击决定。Jev 判断模型（TypeSafe `/v1/systemone`）对需要手动确认的权限请求做顾问式预判：风险分级（常规/低/中/高）、可撤销性、建议选项与置信度；高风险请求在待确认列表中排前，建议选项在按钮上加星标记。默认只做标注；开启自动审核后，仅对 Jev 推荐的一次/本次会话允许、风险不高于低风险、可撤销性和置信度均至少 80% 的请求自动调用原生回应接口，永久授权和其他请求仍需用户点击。评估按请求指纹缓存、失败静默回退本地确定性标签；未配置时不产生任何网络请求。配置存于网关数据目录的 `jev.json`（0600），经 `GET/POST /api/jev` 读写（密钥只回显掩码，POST 需登录 CSRF，空提交保留现值、`clearApiKey` 显式清除），保存即时生效于所有 Agent 的 Bridge；`TYPESAFE_API_KEY`/`TYPESAFE_BASE_URL`/`JEV_MODEL` 环境变量仅作启动兜底，文件值优先、显式清除后即使环境变量存在也不启用。

`GET/POST /api/sessions/<sid>/permissions` 读取或切换 Agent 暴露的权限模式。当前仅 DeepSeek Harness 的 `mode` 配置明确作为权限预设；其他 ACP Agent 的 `mode` 可能是协作模式，不能误当权限设置。Codex 当前只保留桌面权限上下文并显示单次审批，未通过未经确认的 IPC 字段写入桌面权限策略。

`POST /api/sessions/<sid>/queue`（body `{id, action, text?}`）管理排队消息：`send` 在当前任务运行中先停止该任务，再立即发送选中的排队消息（空闲时直接发送），`edit` 修改待发送文本，`delete` 删除排队项。Codex 入队与维护循环共用 `autoSteerQueued`，只有队首可补充到运行中的回合；原生 app-server 可一并提交图片和文件引用。明确拒绝则等回合结束，结果未知时停止派发。目标/计划激活消息不可编辑。

子 Agent：Codex 本地与 SSH 会话从 `thread_spawn_edges` 读取 child thread；ACP Agent 从 `tool_call` 的嵌套输出读取子 Agent transcript。此外，把子 Agent 存为独立落盘会话的 Agent 由各自的原生存储补充发现（`bridge/agents/native_subagents.py`）：kimi 读会话目录 `state.json` 的 agents 表与每子 `wire.jsonl`（子 ID 带 `父会话/` 前缀去重）；zcode 经 `~/.zcode/v2/acp-lazy-sessions.json` 把 ACP 会话映射到后端 `sess_*` 后读 `~/.zcode/cli/agents/<sid>/agent_*/` 的 metadata 与 transcript；claude 按 `~/.claude/projects/<slug>/<父会话>/subagents/*.jsonl` 目录约定发现 sidechain。读取均为只读、带字节与条目上限、按 mtime 缓存，布局缺失时静默返回空。dsh 的子会话是 zstd 压缩事件流，网关所用的 stdlib-only Python 无 zstd 解压能力，保持不可发现。时间线保留子 Agent ID、类型、状态、停止原因和命令输出，并将其作为可展开 activity 展示。

`POST /api/sessions/<sid>/migrate`（body `{agent, scope?, project?, id, uiLocale?, instructions?}`）把当前会话的上下文搬到另一个（或同一个）Agent 的新会话。`instructions` 是最多 8000 字的可选后续指示，去除首尾空白后作为独立段落追加在注入消息末尾；缺省或空白时注入消息保持原样。`scope` 选择复制范围，默认 `main`：

- `main`：主要历史。user/assistant 保留全文，普通工具调用与只读检查命令省略，其余 activity 压缩成"标题+首行"一行，输出丢弃；上限为最近 50 条且总量 60k 字符（非对话单条 6k 截断），超出从头部丢弃并注明。
- `full`：完全复制历史。同样的摊平规则但保留普通工具调用，预算放大到 500 条 / 90k 字符（非对话单条 12k，总量仍低于 send 的 100k 上限）。codex 源的保存历史是分页的，`Bridge.migrate` 会先把 `history_limit` 置为 None 重读完整 rollout（读取失败直接报错，不静默截断头部）；ACP 源附接时已是完整历史，无需扩展。
- `latest`：只复制最新提问和回答。仅保留 user/assistant 角色且不按单条长度截断，从最后一条 user 消息截到结尾（无 user 时只留最后一条助手消息），预算 12 条 / 40k 字符；注入消息使用独立的"最新问答"头尾文案。

源会话只读：`Bridge.migrate` 先阻塞附接取到规范化 view，`migration_transcript` 按 scope 摊平转录。目标项目默认按源会话 cwd 匹配目标 adapter 的 `projects()`；本机源匹配不到时自动以源目录在目标上创建（合成与 `AcpAdapter.projects()` 同构的 resolved 项目，key 为 `kind:sha256(cwd)[:12]`，结果带 `projectCreated: true`，目标随后列出该会话即自然收录该目录），远端源的 cwd 是远端路径、无法在本机目标上创建，仍报错并要求显式传 `project`。新会话经目标 `create_chat`（按请求 id 幂等）创建，转录作为首条消息经 `send` 注入（submission id 由请求 id 派生，重试不会重复创建或重复发送）。注入失败（如 codex 桌面尚未加载新会话）不视为迁移失败：返回 `{status: 'created', sent: false, warning}`，会话已可用。源会话保持不变。

聊天详情把“迁移到其他 Agent”和“上下文压缩”分成前后平级的独立区域。迁移与网关转录压缩都会创建新会话，只要求源会话历史已加载且当前展示仍对应该会话；源会话只读、离线、运行中或存在待答请求时也可使用；Agent 原生压缩在当前会话发送新提示，因此仍要求空闲且无待答请求。“迁移到其他 Agent”按 view 注入的 `agents` 列表显示当前以外的已启用 Agent，选择目标后再选择复制范围；迁移设置与两种压缩都允许填写可选后续指示。快捷命令 `/migrate <目标Agent> [full|main|latest] [后续指示]` 复用同一迁移接口，缺省 `main` 与目标默认模型，不走模型设置预备步骤，目标必须是当前以外的已启用 Agent；`/<目标Agent>` 是等价简写，只对启用列表中的 Agent 拦截，其他斜杠文本仍按普通消息处理。“上下文压缩”要求先显式选择执行方式，不默认调用任何压缩：`Agent 原生压缩` 在当前会话通过既有 `send` 发送 `/compact <对应保留策略>`，有指示时追加“压缩完成后”的用户指示段落；`网关转录压缩` 直接显示复制范围，固定以当前 Agent 调用上述迁移接口创建转录新会话，并通过 `instructions` 传递指示，不承担跨 Agent 迁移入口。快捷命令 `/compress [gateway] [scope] [后续指示]` 复用同一路径。原生压缩的未知送达结果不自动重试；任一压缩或迁移请求期间，相关操作均禁止重复提交。

### 能力矩阵

| 能力 | Codex | Kimi | MiniMax | Claude | DeepSeek | ZCode | OpenCode | WorkBuddy |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 列表/历史/发送/审批/中断/排队/通知 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| 模型与档位切换 | ✓ | ✓（configOptions） | ✓（configOptions，按模型动态增删） | ✓（configOptions：model + effort） | ✓（configOptions：model + effort，off/low/high/max） | ✓（configOptions：model + thought，词表按模型变化） | ✓（configOptions：`provider/model` + 按模型 effort 变体） | ✗（未验证） |
| 新建会话 | ✓ | ✓ | ✓ | ✓（创建进程保活至首条消息落盘） | ✓ | ✓（创建进程保活至首条消息，惰性占位） | ✓ | ✓ |
| 计划模式 | ✓ | ✓ | ✓ | ✓ | ✓（collaboration_mode 配置项，非 session/set_mode） | ✓（default 映射为 yolo） | ✓（`mode` 配置项走 set_config_option 回退，default 映射为 build） | ✗（未验证） |
| steer（补充当前任务） | ✓ | ✗（前端隐藏，后端拒绝） | ✓（扩展 RPC） | ✓（`_session/steering`，promptRequired 回落普通发送） | ✓（`_session/steering`，promptRequired 回落普通发送） | ✗（上游 ≥0.16 已删除） | ✗（无扩展 RPC） | ✗（未验证） |
| goal 模式 | ✓（原生） | ✓（网关托管） | ✓（扩展 RPC） | ✓（网关托管） | ✓（网关托管） | ✓（网关托管） | ✓（网关托管） | ✓（网关托管） |
| rename/fork | ✓ | fork（网关合成） | fork（网关合成） | fork（网关合成） | fork（网关合成） | fork（网关合成） | fork（网关合成） | ✗（未验证） |
| Skill 选择 | ✓ | ✓（available_commands 斜杠命令，每次一条） | ✗ | ✓（available_commands_update 斜杠命令，每次一条） | ✓（同上） | ✓（同上） | ✓（available_commands_update 斜杠命令，每次一条） | ✗ |
| Fast 模式/账号切换 | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ |
| 账号池（多账号切换） | 只读 | ✓ | ✓ | ✗ | ✗ | ✓ | ✗ | ✓（保守门控） |

## 固定 HTTPS 入口

桌面 `connections` 保存可独立启用的 Quick Tunnel、自有服务器 SSH 和 NAS 配置，局域网监听由 `lan` 控制，`lanAddresses: null` 保持所有 IPv4 网卡监听，数组仅绑定选中地址，空数组只保留回环。各监听器共享同一个认证、配对、通知和会话状态。`localAccess: false` 关闭本机网页入口，回环仅允许无会话信息的私有 `/api/health` 检查和保留 Host 的已授权 HTTPS 隧道；停机关闭全部监听器。桌面用系统网卡名称和 IPv4 地址呈现选择，地址不可绑定时失败，不回退至全网卡。旧单入口配置在读取时转换，保存前不改写文件。`bridge/access.py` 验证地址，生成不含凭据的 Caddy/Nginx Compose 部署包；所有启用的固定 URL 自动加入允许源，第一个启用的固定 URL 优先用于通知链接（显式 clickBase 仍优先）。停用或删除配置时移除对应托管固定源，保留其他手动 HTTPS 源。

`bridge/ssh_tunnel.py` 管理独立 OpenSSH 子进程，复用已有 SSH 目标和身份，以 `-R 127.0.0.1:服务器端口:127.0.0.1:电脑端口` 回程。启用 BatchMode、StrictHostKeyChecking、ExitOnForwardFailure 与保活，不复用 ControlMaster。失败后台退避重连，不阻塞 LAN 服务。各 SSH 配置独立保存状态与日志，状态关联当前网关 PID；服务器 GatewayPorts 应使用 no/clientspecified，不能强制公网绑定。

`/api/auth` 返回非秘密的本次运行 instanceId。固定入口检测仅从本机管理进程请求本机与已保存 HTTPS 地址，核对实例一致，不携带登录凭据，不跟随重定向。配置包导出、剪贴板和入口检测仅经受保护的本机控制面板提供，手机 HTTP 不提供这些操作。

临时 Cloudflare 握手在后台进行，避免等待外网隧道拖延 LAN 和其他入口的服务。关闭网关时停止各隧道。

`web/i18n.js` 是电脑与手机共享的简体中文 / English 文案表，无外部翻译服务。静态节点通过 data-i18n 标记，动态界面显式翻译；聊天正文、命令、用户输入及外部模型/Skill 描述不进入翻译流程。语言保存在各界面的 localStorage，切换不重载会话或提交表单。日志按源展示最新记录优先，保留多行错误记录的内部顺序。


## PR8 验收反馈调整

Goal 元数据写入后立即读取原生状态确认，不再打开桌面页面或同步调用完整历史 RPC。暂停、修改和清除不依赖 owner 激活；创建与恢复的实际执行仍由原 owner 发送，并保留未知结果不重放和持久化操作 ID。

保存历史从 rollout 末尾按完整轮次读取，首批 20 轮，向前翻页按 50 轮扩展；本地缓存按路径、inode、大小和修改时间失效，最多保留 8 个不超过 4 MB 的解析结果。远端沿用相同读取器。历史 IO 与 owner 订阅独立推进；向前补页保留已有消息键、游标和顺序。历史可读不代表 owner 已就绪。

全会话通知策略保存在 `notification-policies.json`，请求处理默认开启、运行完毕默认关闭，通道本身仍默认关闭。已有显式 watches 保留其选择，每个聊天可对两种事件独立继承或覆盖。通知通过只读列表发现聊天，并仅 follow 原 owner 状态；不读取 rollout、不激活聊天。首次实时状态作为完成通知边界，不补发旧完成事件。网页关闭后网关继续监听；依赖桌面 owner 与相关 SSH 主机可用。

主页快捷入口属于浏览器显示偏好。最近排序在发送或回复被接受后立即更新，并通过活动查询中的数据库时间校准；仅阅读不更新交互时间。计划意见非空时只允许继续规划，避免执行按钮忽略意见。
