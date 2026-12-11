## 思考摘要收起后的三行预览（2026-12-11，隔离验证）

- 用户报告：带大代码块的思考摘要展开后再收起缩不回去。原因是收起态只靠 `line-clamp` 截断，思考摘要正文却是 Markdown 块结构：标准 `line-clamp` 语义不截断滚动容器（代码块 `pre`）和表格；旧语义下各内核的落点也不同。
- 改动只在前端（`web/presentation.css`、`web/index.html` 版本号）与演示副本，后端未动。Web 类型检查、658 项行为测试、2 项脚本测试通过，演示副本一致性通过；`make check`（Go 构建、vet、单测、竞态）通过。
- 新增 `tests/test_reasoning_preview.js`：本机 Chrome 下 1280px 与 390px 各 2 例，断言带大代码块、以代码开头、含表格的思考摘要收起后与纯文本摘要高度相当，展开读取全文再收起回到同样高度，收起态没有「复制代码」、代码块不滚动。把样式还原到修复前时 4 例全部失败（再收起 453px，收起前 405px）。假网关与浏览器夹具相应支持注入时间线行和「读取全文」应答。
- 浏览器实测（假网关，未连真实网关）：Chrome 与系统 WebKit（WKWebView 离屏夹具）下，段落加 80 行代码的摘要收起后都是 87px（段落一行加两行代码，带省略号），以代码开头的 77px，纯文本 82px / 79px；展开后代码块可滚动、复制按钮恢复，再收起回到同样高度。含 30 行表格的摘要在 Chrome 下由 1250px 降到 130px 限高。390px 下观感一致。
- 与修复前一致、未改动的行为：计划条目收起后在 Chrome 下列出全部条目（331px）、旧语义 WebKit 下三条（57px）；表格在旧语义 WebKit 下仍只露出 31px。
- 未验证：Safari 本体（自动化需要改用户 Safari 的设置，未做；用户截图的表现与 Chrome 一致，限高与 `overflow:hidden` 不依赖 `line-clamp` 语义）、Firefox、真机、重启后的真实网关页面。加载新的静态资源需要重启网关。

## HTML 文件下载与可视化预览卡（2026-12-10，演示站实测）

- 用户报告：回复末尾文件清单里指向 `web/index.html`、`site/demo-product/web/index.html` 的链接各带一张预览卡，点相近的位置有时开新页面、有时页内展开，卡内页面没有样式。原因有二：卡片把「在新标签打开」链接放在 `<summary>` 里，与展开/收起共用一行点击区；工作目录里的页面引用同目录或站点根下的样式、脚本和图片，文件按 `/files/{sha256}` 单个提供，这些资源取不到。
- 改动只在前端（`web/markdown.js`、`web/style.css`、`web/i18n.js`、`web/index.html` 版本号）与演示副本，后端与响应头未动。Web 类型检查、653 项行为测试、2 项脚本测试通过，演示副本一致性通过；Go 构建、vet 及 `internal/artifacts`、`internal/httpd`、`cmd/gateway` 单测通过。
- 浏览器实测（演示站的临时副本：补上与网关一致的 CSP `frame-src 'self'`，去掉演示页拦截链接点击的隔离脚本；未连真实网关）：按用户那条回复重建样例，7 个文件链接全部带 `download`，整条消息 0 张预览卡；点 `web/index.html` 触发下载（文件名 `index.html`），与点 `pool.js` 行为一致，未开新标签。可视化卡：点标题行展开，沙箱 iframe 渲染出自带样式的样例图表；点「下载」触发下载（`chart.html`）且展开状态不变；再点标题行收起，iframe 不重新加载。390px 与 1280px、浅色/深色、中/英文下，长文件名折行后不与「下载」重叠。
- 未验证：重启后的真实网关页面、真机 App 内嵌浏览器、真实 Codex 可视化目录里的文件。加载新的静态资源需要重启网关。

## 回复里的 Assistant 指令展示（2026-12-10，隔离验证）

- 按 Codex 源码（`refs/codex` 的 `tui/src/assistant_directives.rs` 及其调用方）确认回复可携带的指令：文件引用、后续操作、评审评论、Git 回执、行内可视化、`visualize` 内容引用、语音标记，另有 `codex://threads/<id>` 会话链接。文件引用、评论卡和内容引用此前已支持，其余按原文显示；本次按 Codex 的语法与展示方式补齐，团队结果的纯文本预览同步清理。
- 隔离验证（`git archive HEAD` 的干净副本叠加本次改动，避开工作区里其他未提交改动）：Web 类型检查、644 项行为测试、2 项脚本测试通过，演示副本一致性通过；Go 构建、vet、全量单测、全量竞态各 45 个包通过。新增用例覆盖 Codex 源码里的语法样例（1–3 个冒号、单引号值、两种引号转义约定、重复键、未闭合）、引用的定位后缀、可视化目录边界、预览清理，以及架构门禁对 `internal/team → textutil` 的放行和对 `artifacts` 的继续拒绝。
- 浏览器实测（演示站，未连真实网关）：390px 与桌面宽度、浅色/深色、中/英文下，文件引用标签、评论卡、Git 操作记录、后续操作按钮和会话链接排版正常；点击后续操作后输入框为「已有草稿 + 空行 + 提示词」、光标在末尾、消息数不变并提示已填入；用户报告的那条真实回复原文渲染后残留指令为 0，末尾 4 个引用显示为文件名标签；`::codex-inline-vis` 指向夹具里的可视化条目时出现沙箱预览卡，缺失文件显示「可视化文件不可用」。
- 工作区全量运行时 `TestTeamIntegration2Forward` 两次因写锁竞争失败，属于已知的负载偶发，同一份代码在隔离副本的全量、竞态及单独 `-count=6` 重跑中均通过。
- `make conformance` 未通过且早于本次改动：golden 里 `index.html` 与 `timeline.js` 的哈希在 HEAD 上同样不匹配，重录所需的 Python oracle 已随 Go 迁移下线。
- 未验证：重启后的真实网关页面、真机、流式输出中途的指令、真实 Codex 可视化目录里的预览。加载新的静态资源与后端改动需要重启网关。

## 派发、回执与重启守卫（2026-12-07，隔离验证）

- 重放同一托管 Goal「人工继续一轮」未增加回合数；ACP 补充写入后丢回执保持待核实，队列不会将其作为新回合发送。
- ACP 团队任务按本次派发的回合凭据结算，不能借用旧回合或回复已撤回的问题。重启后尚未派发的队列项按原正文派发；在途和结果未知的写任务保留独立守卫，核查后继续可释放相应占用。
- 迁移补记已有成功回执时不重新发送；无回执时，经目标聊天确认结束追踪，重载后不阻塞交接、不产生源会话成功提示。浏览器检查了失败回执保留草稿、同文案的新光标版本不被旧回执清除、新建团队默认不勾选自动派发，以及 390px 下迁移提示和确认流程。
- Go 全项目构建和 vet 通过；`acpgoal`、`acpruntime`、`acpview`、`httpd`、`team` 的竞态回归通过。Web 类型检查、562 项行为测试、2 项脚本测试、嵌入资源装配和演示副本一致性通过。真实 ACP Host、正在使用的网关和真机未复验。

## 路由撤销与成员会话换绑入口（2026-12-05）

- 队列与画布对未落成、非用户显式选择的路由决定显示「撤销路由决定」；撤销后按当前状态重新规划，已创建的 Run 不会被撤销。后端投影增加 `routeRevokeAvailable`，撤销成功立即唤醒路由循环。
- 团队设置加载项目内 ACP 会话列表，成员行提供会话选择与「换绑会话」；已绑定会话不会作为其他成员候选，Codex 会话不进入换绑列表。服务端仍复核项目空间、唯一绑定和 Agent 类型。
- Web `npm run check:web` 通过（555 项 Web 测试、2 项脚本测试、类型检查、演示站快照一致性）；Go 定向 HTTP 路由撤销测试通过，`go vet` 与 `go test -count=1`（internal/team、internal/httpd）通过。
- 未做浏览器实测，未连接真实网关；加载新静态资源与后端改动需要重启网关。

## 对账停靠指引与补充验收条件（2026-12-05）

- Go 场景测试覆盖：输入哈希不一致、计划外任务的下一步为 `recovery_drift` / `revise`。Web 测试覆盖：结果卡「补充验收条件」空内容不提交、`define` 报文保留原始条件与检查要求并追加新条件、关闭追踪仍要求原因；失败/未结束 Run 不出现该入口。
- `go vet`、`go test -count=1`（internal/team、internal/httpd）通过；`npm run check:web` 通过（552 项 Web 测试、2 项脚本测试、类型检查、演示站快照一致性，镜像已重新生成）。
- 未做浏览器实测，未连接真实网关；加载新静态资源与后端改动需要重启网关。

## 团队账本条目损坏恢复与提示补齐（2026-12-05）

- 新增 Go 测试：`team-runs.json` 单条损坏时正常条目加载、原文随保存/删除 Run/删除团队与孤儿清理写回、留完整备份、按 journal 补回缺失 Run 且不覆盖完好快照、团队列表给出提示；Run 暂停时下一步优先显示待答请求，无待答请求仍为「等待继续」。
- 新增 Web 测试：团队设置 409 后自动拉取最新团队并提示重试，非冲突错误不额外请求。
- `go vet`、`go test -count=1` 与 `go test -race -count=1`（internal/team、internal/httpd）通过；`npm run check:web` 通过（含类型检查与演示站快照一致性，镜像已重新生成）。首轮两包并发跑非 race 测试时 httpd 曾出现一次失败（未留存用例名），后续单独、并发及 race 重跑均通过，按偶发记录。
- 未做浏览器实测，未连接真实网关；加载新静态资源与后端改动需要重启网关。

## 团队输入归属、验证与工作区交接（2026-12-05）

- Go 回归覆盖排队编辑和路由竞争、目标 Run 结束后保留用户选择及重放、两个聊天入口受理独立事项、拒绝全部提议不能验收、补充工作后复验、独立工作区验证和拒绝清理在用工作区。
- 隔离候选的 Go 编译、vet 与 `go test -race -count=1 ./...` 通过。HTTP 事件流联测在真实临时 worktree 执行 `make check`，验证失败停靠、复验通过以及 `run_verify` 记录实际工作区。
- `npm run check:web` 通过（551 项 Web 测试、2 项脚本测试、类型检查和演示站快照一致性）。Ego 在隔离演示页实际切换「新事项」，核对选中态及提交字段；未连接真实成员会话。

## 团队查看窗与任务关系（2026-12-04）

- 隔离演示页使用实际 Web 脚本渲染 6 个任务和 8 条连线。浏览器核对了完整适配、图上滚轮滚动正文、拖动图内留白、点击任务、查看窗默认 410px、拖动到画布的 25% 和 75% 以及键盘调宽。当前 Run 与看板复用查看窗。390px 视口显示全宽查看窗和分层任务卡片。
- `npm run check:web` 通过，覆盖类型检查、538 项 Web 测试、2 项脚本测试及演示站快照一致性。网关嵌入资源的装配测试通过。

## 终端 Codex CLI 归属识别（2026-12-04）

- 隔离网关使用报告会话的原生元数据。浏览器显示「终端 Codex CLI」和「接入实时控制」，点击后提示可在终端继续。HTTP 回归覆盖共享运行时接入、未连接时拒绝桌面队列和打开桌面、显式归属优先。
- `make check`、`npm run check:web` 和 `make conformance` 通过。网关包已构建，8787 须重启加载。

## 移除独立待处理列表（2026-11-29，本地验证）

- 删除侧栏“待处理”入口、数字徽标、汇总弹窗及专用 `web/inbox.js`，同步移除 `/api/inbox`、活动响应的 `inboxCount`、静态资源注册和演示站快照。会话列表的“待确认”状态、系统通知与原会话审批卡片保持不变。
- `npm run check:web` 通过（507 项 Web 测试、2 项脚本测试、类型检查及演示站一致性）；`go test -count=1 ./internal/httpd` 与对应 race 检查通过；`make conformance` 的 27 条 HTTP 合约全部匹配。合约基线同时补齐了既有 `hiddenCwds` 响应字段。
- `make check` 已完成 Go build 与 vet，但全量测试被 `TestClaudeTranscriptFollowsExternalUpdatesAfterAttach` 阻断；该用例单独复跑及在未修改 `HEAD` 的归档副本中均同样失败，属于既有问题，本次未改动其实现。未重启真实网关。

## 会话恢复、通知与工具结果（2026-11-29，隔离验证）

- Codex 保存转录中的工具返回通过 HTTP 时间线与详情接口回放。Chromium 展开两条缺少可配对调用的结果，显示工具名、页面返回值和快照文本。带关联 ID 的正常调用仍只有一行。
- 压缩恢复覆盖纯净命令带后续指示、最新问答、源页面刷新及账本重载。创建重试覆盖旧请求缺少执行方、CLI 归属已经保存的情形。
- 模拟收件箱替换失败、设备接受推送后的游标写入失败和临时隧道换址。ACP 进程活性在 macOS 上使用子进程退出验证；Linux、Windows 做交叉编译。

## 聊天工具调用批次（2026-11-28，隔离验证）

- Chromium 加载实际时间线脚本和样式，回放 33 条合成工具调用。收起时显示批次标题和最新调用，点击标题可查看前 32 条，最新调用的详情可独立展开。390px 视口与文档宽度相同。
- 前端检查通过 484 项测试，覆盖跨回合、文件变更、思考文本增量、历史补页和显示开关。隔离网关的 27 条 HTTP 对拍通过。首次 Go 全量检查遇到团队 SSE 用例超时，该用例单独复跑和全量检查重跑均通过。

## 网关手填模型与会话查看状态（2026-11-28，隔离验证）

- 390 像素宽的浏览器加载实际页面与脚本，使用尚无写入连接的网关 CLI 聊天。目录未列出的 `gpt-6.2-astra` 回填为自定义模型并以 `xhigh` 提交；空白 ID 不提交，运行时拒绝保留输入，目录超时仍可手填。设置请求未携带 Fast 变更。
- Go 用隔离 Codex app-server 核对只读打开不接管，提交设置时只恢复原会话、不启动轮次。活动 HTTP 测试从同一磁盘账本构造新网关并回放 ACP 历史，验证已查看不复活、原未查看保留、列表外打开可确认以及之后完成的轮次仍可标未查看。
- `make check-web`（Node 24，479 项）与 `make conformance`（27 条）通过。Go 编译、vet 和全量普通测试通过；全量竞态仅团队测试的临时目录清理报错，独立重跑 `internal/team` 通过。真实网关未重启，未向实际模型服务发送请求。

## 隐藏空的思考摘要（2026-11-27，本地验证）

- 用户所指的 Codex 本机会话有 47 条思考记录，均未附带可读摘要，旧页面首屏显示了 4 个空折叠项。
- 在 390 像素宽度的隔离浏览器预览中回放首屏：空折叠项从 4 个降为 0；收到有效正文后可展开，截断摘要可读取全文，摘要开关不影响命令状态。
- `make check-web` 的类型检查与 475 项测试、`make conformance` 的 27 条 HTTP 合约，以及 `make check` 的 Go 编译、静态检查、单测与竞态检测均通过。8787 网关尚未加载新静态资源。

## iOS 本机 Codex 离线历史（2026-11-27，本地验证）

- 在 iOS 已配对电脑的原生菜单主动保存当前会话；网关只读本机 Codex 转录，复用时间线全文，固定截止回合，不启动 Agent。离线入口从 App 私有目录读纯文本，不加载在线页面或附件。
- Go HTTP 回归覆盖未登录和未配对拒绝、只读和来源限制、长文本和工具输出、排除未完成回合、无效边界、体积限制与注销；Swift 测试覆盖摘要校验、冷读、替换失败保留、容量、绑定隔离和移除。 `make check` 全过，隔离 HTTP 对拍 27 条匹配。
- 未签名 IPA 构建通过。iOS 27.2 隔离模拟器用产品的下载、存储和 UIKit 阅读组件，从真实 Go HTTP 处理器下载合成记录；停止隔离网关并确认端口不可达后，重启验收 App，在只读页读回原文。验收组件使用合成绑定，没有覆盖正式 App 的扫码与 WKWebView 菜单交互或真机签名安装。
- 未启动或重启用户网关；使用下载功能需更新网关及 iOS App。

## iOS 信道切换回滚（2026-11-27，本地验证）

- iOS 在网关证明通过后串行写入目标 Cookie，回读来源和目标，并在已打开的聊天中等待新信道握手。Keychain 和活动信道在最终检查通过后提交；失败、超时、后台或页面退出走条件回滚，不恢复已撤销的绑定，也不覆盖新登录。
- macOS 上运行 Swift 回归 13 项，覆盖共享槽位、写入未落地或安全属性异常、握手失败、Keychain 提交失败、新登录、注销时序、回滚未落地及并发串行；已接入 macOS CI。
- iPhoneOS arm64 类型检查与项目脚本的未签名 IPA 构建通过，脚本核验 App、Widget、通知扩展和共享资源。未签名安装、真机 WKWebView 握手及真实网络切换未验收；无需重启网关。

## 连续性改进与完整 Agent / ACP 展示（2026-11-27，本地验证）

- 聊天头部新增 `role=status` / `aria-live=polite` 状态区，展示读取历史、恢复会话、连接、同步、等待回应与运行状态；传输 live 不冒充执行 owner 已连接。
- 草稿改存 `localStorage`，按网关实例、主机和会话隔离，保存正文、光标、工作模式和 Skill；发送成功仅清除提交时的 revision，旧 `sessionStorage` 草稿在首次读取时迁移。附件继续使用既有会话存储与重新校验，不冒充可恢复文件句柄。
- 同会话重复打开复用存活时间线；切换会话按消息锚点恢复阅读位置，锚点不在当前窗口时走现有有限历史补页。显式 Run 定位、编辑/分支刷新和只读升级仍强制重开。
- 审批卡片按 request ID 和请求内容复用，其他请求新增、移除或重排不再清空当前输入；替换、移除计划卡时执行销毁钩子。
- 新增独立启动状态脚本：必需同源脚本/样式加载失败、可归属启动异常或 30 秒未就绪时显示安全说明与用户主动重试，不自动重放写操作。
- README、README_EN 与展示站新增完整支持矩阵：八类内置 Agent 与自定义 acp-agent，标明原生/ACP 包装层、差异能力和未验证边界；首屏、SEO、连接示意图及双语详细指南同步更新。
- 自动检查：`npm run check:web` 的 TypeScript/解析检查与 474 项测试通过；`make check`（Go build、vet、全量单测、全量 race）通过；静态资源 golden 经审查更新后 `make conformance` 27 条全部匹配。
- 浏览器：本地静态展示站在 1728px 与约 390px 视口验证九张 Agent 卡片、中英文标题/链接和移动单列，无横向溢出；实际演示工作台显示启动页已收起、状态为“等待回应”。演示夹具每次加载会重建内存 localStorage，因此用强制重建同会话时间线验证草稿正文和光标恢复，而非声称完成真实刷新持久化验收。
- 未覆盖：未重启 8787 真实网关，未做真机触屏、真实断网切换或真实 Agent 写操作；跨进程持久化与各 Agent 实机能力仍需发布后验证。


- 重启后 8787 首页引用 `dialog-dismiss.0c73d8cf8244.js`，`diff`、`message-actions`、`team-chat` 的哈希资源均含 `BridgeDialog.closeOnBackdrop`；页面上 9 个 `data-backdrop-close` 弹窗全部完成绑定（`data-backdrop-bound=1`），与提交 `f187fa26` 一致。
- 浏览器（真实网关、已登录、只开关弹窗不改设置）：390×844 下“待处理”（经真实按钮打开）与“账号与接入”均为点面板边缘留白不关、从面板内拖到遮罩松手不关、点遮罩关闭；“新建聊天”三种操作后仍保持打开。桌面宽度下“待处理”同样通过，点遮罩关闭后 `history.state` 由 `bridgeModal` 回到 `null`，返回手势占位同步撤销。
- 补测其余 7 个静态声明弹窗（390×844，真实鼠标事件，只开关不保存）：选择 Skill、模型与推理强度、权限模式（手机端先展开输入框选项再点真实按钮）、聊天通知设置、聊天详情（真实按钮）、网关（入口仅 Android App 显示，临时置 `data-native=android` 后点真实入口，测完复原）、团队（`teams-dialog` 当前无打开入口，用户激活后脚本 `showModal`）。全部为点面板边缘留白不关、从面板内拖到遮罩松手不关、点遮罩关闭；每次关闭后 `history.state` 回到打开前的值。叠层场景：聊天详情之上再开团队弹窗，点遮罩只关上层，历史回到聊天详情那一条。测试聊天为既有 Kimi 验收会话，未改模型、权限或通知设置。
- 未覆盖：真机触屏；动态创建的改动对比、复制内容、首次选择团队主控三个弹窗未在 8787 上点击，走同一 `closeOnBackdrop` 实现，由 `tests/test_dialog_dismiss.js` 覆盖判定逻辑。

## 跨 Agent 待处理列表（2026-11-25，本地验证）

- 新增只读 `GET /api/inbox`：遍历各 ACP Manager 已加载会话与 Codex 已跟随会话，按会话最近活动排序，输出 Agent、会话、标题、请求 ID、类型（plan/question/input/permission）、单行摘要（最多 160 字）及计划版本；不含计划正文、命令详情或选项，不启动未加载 Agent，写方法返回 405。`/api/activity` 同时返回同源 `inboxCount`，侧栏“待处理”徽标随 5 秒活动轮询更新，不新增请求。
- 前端 `web/inbox.js` 负责分组渲染、空状态、错误重试和迟到响应丢弃；点开分组关闭对话框并进入原聊天，回应仍走原审批卡与命令账本。
- 验证中修复两处问题：① 徽标最初按聊天列表行统计，列表分页外或未列出的已连接会话会漏计，改为服务端同源计数；② `onCount?.(render(...))` 在未传回调时连实参一起短路，导致对话框停在“正在加载…”，改为先渲染再回调，并补回归测试（旧实现失败、修复后通过）。
- 测试：Go 覆盖 Inbox 聚合与只读、类型分类与摘要截断、未加载 Agent 不启动、读取不消费请求、活动接口计数、Codex 汇总返回克隆不污染跟随状态；Web 覆盖非法响应、分组、渲染与跳转、空状态、迟到响应、失败重试与未传 onCount。`go build`、`go vet`、`go test -count=1 ./...`（42 包）通过，httpd/acpruntime/codex race 通过；`npm run check:web` 类型检查及 433 项测试通过。
- 浏览器：隔离网关（仅监听 127.0.0.1:8795、免密码、伪 Kimi Agent、独立数据目录）加载真实嵌入资源，390×844 下徽标显示 2，对话框以底部抽屉展示两组（计划审阅带版本、命令确认），无横向溢出；点开进入原聊天并显示审批卡，批准后徽标降为 1。
- 未覆盖：Codex 待处理只覆盖已跟随会话，未用真实 Codex 请求验证；未在真机上验收。
- 8787 真实网关验收（重启后）：入口与 `/api/inbox` 生效；重启前挂起的 Kimi v2 计划审阅随旧 Agent 进程失效，重开聊天只回放历史、不复活请求，列表为空符合预期。新建真实 Kimi Plan 会话（只读 go.mod 的 3 步计划），约 35 秒后列表出现 `kind=plan`、版本 1、摘要正确，徽标为 1；在原聊天批准后约 9 秒列表清空、徽标隐藏。
- 真实验收发现：卡片视觉上是一个整体，但只有标题是按钮，点请求摘要没有反应。摘要列表不能放进 `<button>`，改为给列表绑定同一打开动作，标题按钮继续作为键盘与读屏入口；补测试（旧实现失败、修复后通过），`inbox.js` 缓存版本升为 `inbox2`，需再次重启网关生效。
- 再次重启后复验（8787、真实 Kimi）：页面引用的哈希资源 `inbox.966753d1f327.js` 已含摘要列表绑定。复用同一测试聊天发 Plan 请求（只读 Makefile 的 3 步计划），列表出现 `kind=plan`、版本 1，徽标为 `Pending 1`；从首页打开对话框后点计划摘要（非标题），对话框关闭并进入原聊天，审批卡可见；批准后约 2 秒列表清空、徽标去掉数字。仓库无改动。截图时视口仍被重置为桌面宽度。

## Kimi 计划审阅识别与修改意见转交（2026-11-25，本地验证）

- 真实验收发现阻断问题：Kimi 的 ExitPlanMode 审批在手机上只是普通权限卡，前三阶段的版本、批注、历史完全不生效。查 Kimi 会话 `wire.jsonl` 与其 acp-server 实现确认：计划审阅请求不带 `rawInput.plan`，正文以 `Plan saved to: <path>\n\n<plan>` 形式放在首个 `toolCall.content` 块，末块是固定请求语，选项为 `plan_approve/plan_revise/plan_reject_and_exit`。
- 网关识别该形态并复用既有计划投影：`planContent` 为去掉路径与请求语的正文，`planId` 取计划文件名（Kimi 每轮重新生成 toolCallId，文件名跨修订稳定），版本链、Diff、批注与历史因此直接生效；其他工具、无 Revise 选项或缺少 `toolCall` 的异常请求不受影响。
- 修订意见此前到不了模型：Kimi 把 `plan_revise` 映射为 `{decision:rejected, selectedLabel:"Revise"}`，从不读取 `outcome.text`，模型只收到 "User requested revisions. Plan mode remains active."。现在仅对 Kimi 该形态请求，网关在回应送达后先取消这个会盲改的回合，再把意见（前端已格式化为编号批注+全局意见）作为下一条用户消息发出，意见因此可见于时间线。转交只在真正送达回应后执行，命令重放不重复发送；取消或发送失败时审批仍然生效，HTTP 返回 200 + `warning`，前端展示该提示而不重试。
- 测试：`acpview` 覆盖 Kimi 形态投影、planId 稳定、相同正文不递增、修订带上一版、非计划请求与缺 `toolCall` 请求不误判；`httpd` 用复刻 Kimi 报文的伪 Agent 走完整 HTTP 链路，覆盖计划卡元数据、批注按服务端版本落盘、取消盲改回合、意见送达及重放不重复。
- 验证：`go build ./...`、`go vet ./...`、`go test -count=1 ./...` 全量通过，`go test -race -count=1 ./...` 全量 42 个包通过，最后改动后对 acpview/acpruntime/httpd 复跑 race 亦通过；`npm run check:web` 类型检查及 427 项测试通过。全量单测首轮 `TestTeamIntegration2FirstSuccessEarlyStop` 等待超时，单独复跑与 httpd 全量复跑均通过，判定为并发时序抖动。
- 真实验收（用户 07:16 重启后，ego-browser 操作真实 8787 网关，Kimi k3.1-pro 计划模式新会话）：v1 审批卡带 `Version 1 · 8a04c703…` 徽标、历史与批注面板；真实选区弹出带文字的“批注/建议删除”，添加 A1（“问题反馈”，要求写明插入位置）与 A2（建议删除“也不同步改动英文 README”），加全局意见后 Revise。原回合转为 `interrupted`，意见以完整编号格式作为 turn-12 用户消息送达，无转交失败日志。Kimi 返回 v2（同 planId `starfire-hawkgirl-lockjaw`，新哈希，带上一版）：插入位置改为明确章节、英文 README 句已删除，即两条批注都落实；但 Kimi 没有按编号输出文字说明，该行为取决于模型。v2 卡片 Diff +2 −2，“上一版批注”两条均标“原文已修改或移除”，历史懒加载列出两版，v1 下含完整批注与全局意见，`.local/acp-plans.json` 已落盘两版，提交后批注草稿清空。390×844 下无横向溢出。
- 未覆盖：真机操作未做；本次验收会话的“批准后执行”未点（会真实修改 README），v2 审批仍挂起由用户决定；重启后历史再读由 Store 重开回归覆盖，未再做一次真实重启复核。识别与转交依赖 Kimi 当前报文形态，Kimi 若改为读取 `outcome.text` 或更改报文，需要同步调整。

## 压缩启动与账号切换等待优化（2026-11-25，本地验证）

- 用户确认压缩目标最终能开始，只是等待约一两分钟。只读查看当前网关与原生历史，确认截图对应源会话的压缩账本已送达，新 Claude 会话正在执行；没有重复提交压缩或切换真实账号。
- 迁移与网关压缩的项目匹配限定到目标 Agent，复用现有项目聚合逻辑，避免串行查询无关 Agent，以及共享目录按全局 ACP 键去重后遗漏目标项目。账号切换只重挂可写句柄，只读预加载历史和桌面拥有的历史保持可读，下一次显式发送沿既有 Attach 路径连接新账号。
- 回归测试先在旧实现失败，修复后通过；覆盖 Codex/Claude/ZCode 目标查询隔离、同目录项目键、只读历史保留、可写回合与审批门控。迁移重试、账号切换失败回滚和只读历史后续 Attach 的相关测试通过。
- 基线 `92583cec` 加本次补丁的独立副本完成 `make check`（Go 构建、vet、全量单测、全量 race），全部通过；独立安装锁定依赖后，`npm run check:web` 类型检查及 427 项测试通过。账号切换确认文案已同步中英文，明确可写会话重连和只读历史保留。
- 共享工作区首次全量检查中 `TestTeamsStage4EventStreamSSE` 等待事件超时；单独复查、随后全量单测与全量 race 均通过。验证期间另有计划功能的并行修改，独立副本未包含这些改动，本提交保留它们。
- 未覆盖：没有执行真实 ZCode 账号切换，没有重启 8787 网关；因此尚无修复后的真实启动/切换耗时。目标 Agent 自身初始化、登录校验及必要的可写会话重挂仍可能等待，需要用户重新构建并重启后验证。

## 计划结构化批注与上一版批注对照（2026-11-24，本地验证）

- 计划正文选区浮条提供“批注 / 建议删除”，生成按卡片编号的 `A1`、`A2`… 批注；修改意见框为全局意见。批注与全局意见草稿按聊天和 pending request ID 存于 sessionStorage，重绘/刷新恢复，回应成功后清除。修订文本逐条列出编号、原文引用和意见；ACP 回应附带 `planFeedback`，网关先校验，非法时整次回应返回 400 且不送达 Agent；成功后以服务端 pending 请求的 `planId/planVersion/planHash` 记入 `acp-plans.json` 对应版本，忽略前端回传版本，同请求重放只记一次。Codex 卡片同样使用结构化文本，不写历史。
- 新版卡片“上一版批注”与“历史版本”共用一次只读查询，逐条显示锚点状态（忽略空白做原文包含判断）：原文仍在提示确认是否已处理，找不到标记“原文已修改或移除”，不挂到其他段落；历史版本展示该版收到的反馈。前端按 512000 字节请求体预算拦截超长批注。
- 顺带修复两个既有缺陷：① `Manager.Create` 采用 Agent 原生会话 ID 时未同步 `View.SessionID`，新建会话的快照 id 与计划历史都落在网关占位 ID 下，手机按原生 ID 查不到历史；现同步切换，历史路由对活跃会话以 `Peek`（不启动 Agent）解析实际 ID。② 计划卡片浮条在页面首次 `BridgeI18n.apply()` 之后才创建，按钮无文字；现创建时即写入当前语言文案。
- 验证：`go build ./...`、`go vet ./...`、`go test -count=1 ./...` 全量通过，`go test -race -count=1 ./...` 全量 42 个包通过；`npm run check:web` 类型检查及 427 项测试通过。HTTP 集成测试用伪 ACP Agent 发起真实计划审批，覆盖非法批注不送达、合法反馈按服务端版本落盘、历史接口返回反馈及原生 ID 归属；planstore 覆盖去重、哈希冲突、未知版本、跨会话、每版 20 次上限、8 MiB 拒绝写入与深拷贝。
- ego-browser 隔离夹具（只加载真实 `style.css`/`presentation.css`/`i18n.js`/`selection.js`/`diff.js`/`plan-review.js`，历史接口为内存假数据）在 390×844 验证：真实选区弹出带文字的两个按钮、添加批注与建议删除、上一版锚点状态、刷新后草稿恢复、提交载荷与清除草稿，无横向溢出。
- 未覆盖：未在真实 Agent 会话、真实网关页面和真机上验收；Agent 是否按编号逐条答复取决于模型。zcode 等先给占位 ID、后续再规范化的会话，重启后可能按规范 ID 另起历史。未重启 8787 网关，需要用户重新构建并重启后生效。

## 计划历史持久化与历史版本对当前版 Diff（2026-11-24，本地验证）

- ACP 计划修订按 Agent、会话和 `planId` 原子写入 `acp-plans.json`，View 重建后相同正文不递增，新正文接续已保存版本并保留上一版 Diff。每个计划保留最新 100 版、正文合计最多 8 MiB，单版最多 2 MiB；写入失败或超限不改变实时审批，损坏文件只禁用历史且不会被覆盖，落盘失败后相同回放会重试保存。
- `plans` 只读路由强制携带 Agent 类型和 `planId`，不做可能打开会话的所有权探测。计划卡片首次展开历史才查询，版本倒序展示，正文按需渲染，历史版可与当前审批版比较；空历史、非法响应和加载失败均有明确反馈，失败可收起重试。审批仍只认原 pending request ID，没有新增 Inbox 或审批状态机。
- 验证：最终代码上 `go test -count=1 ./...` 全量通过，`go build ./...`、相关包 vet、`go test -race -count=1 ./internal/planstore ./internal/acpview ./internal/acpruntime` 通过；`npm run check:web` 类型检查及 415 项测试通过。HTTP 测试使用真实 Server 和磁盘 Store 验证会话隔离、缺失 Agent 拒绝、空历史及不可用存储；ACP 卡片集成测试验证实际历史 URL 和懒加载。
- 未覆盖：未在真实 Agent 会话和浏览器/真机上验收，未执行 8787 网关重启后的端到端人工复核；重启恢复由 Store 重开与新 View 回归覆盖。需要用户重新构建并重启网关后生效。

## 计划版本、选区批注与修订 Diff（2026-11-24，本地验证）

- ACP `plan_update` 与计划审批共享运行期版本链：稳定计划 ID 下正文变化才递增版本，重复回放不递增，新版审批携带正文 SHA-256 与紧邻上一版。审批回应继续使用原 pending request ID 和命令账本，没有新增持久化计划库或平行审批协议。
- ACP/Codex 卡片复用同一版本化反馈格式；选区引用可写入修改意见，修订反馈包含计划 ID、版本和完整哈希。缺少元数据的旧运行时保持原文反馈。上一版差异复用现有行级 LCS，显示增删统计、折叠长段未变更内容，并在超大内容降级时明确提示。
- 验证：`npm run check:web` 的类型检查与 411 项测试通过；`go build ./...`、相关包 vet、`go test -race -count=1 ./internal/acpview ./internal/model` 通过；静态资源登录前访问、生产哈希与压缩测试通过。除 `internal/codex` 和 `internal/httpd` 外，其余 Go 包测试通过。
- 全量 `go test ./...` 未通过，失败均为当前环境找不到 Codex CLI 运行时（`GATEWAY_CODEX_BIN` 和 PATH 均未提供）；这不是本次计划功能的测试失败，但也不能记为全量 Go 门禁通过。
- 未覆盖：未在真实 Agent 会话中确认各提供方修订时的 toolCallId 稳定性，未做真实浏览器/真机验收；运行期版本链不承诺重启后的长期历史。未重启 8787 网关，需要用户重新构建并重启后生效。

## Codex 执行归属与显式交接（2026-11-24，隔离验证）

- Unix 平台网页新建 Codex 默认记录 CLI 执行归属，不自动打开 App；已有桌面聊天连接失败不静默回退，查看历史不恢复 CLI 写锁。Windows 保留桌面路径，并完成 Windows/amd64 网关编译。
- 显式交接保持聊天 ID、目录与 provider；执行方和已连接写入者分别展示。写锁冲突、运行中/审批、待发送或未知提交、后台终端/子代理、持久化失败均拒绝或保留可重试状态；桌面交接后历史可读，旧 CLI 条目不会在重启后覆盖显式桌面归属。
- 回归覆盖新建及请求重放不打开 App/不发送消息、只读历史不恢复写入者、旧桌面连接失败不改路由、冲突不持久化、失败提交按原 ID 重试只发送一次、交接后历史和归属重载、CLI 释放后落盘失败保留原路由、后台任务禁止释放、前端草稿保留与迟到结果不覆盖新聊天。
- 两个独立官方 CLI 0.171.0 进程共享隔离 Codex home：写锁冲突时不改变执行选择，显式释放后同一聊天可由另一进程接管。全程未提交模型任务。
- ego-browser 使用真实嵌入资源与隔离网关验证新建、显式重连、空闲释放、CLI/桌面归属双向切换和草稿保留。桌面打开命令使用测试桩；CLI 接管使用官方运行时。隔离会话的 `task_started` 与 `task_complete` 均为 0，最终页面无交接错误；没有账号的模型目录也不再崩溃，Fast 保持不可用。
- 最终 `make check`（构建、vet、全量单测与全量 race）通过；前端类型检查和 401 项测试通过；新增后台任务拒绝交接的定向 race 测试通过。较早全量 race 的一个既有团队版本冲突在完整 httpd 包复查及最终全量检查中通过，无数据竞争。
- 未覆盖：没有重启 8787 网关，没有向原失败聊天重新发送消息，没有验证当前不可用的真实桌面 IPC 接管。需要用户重新构建并重启后生效；并行迁移任务的已提交改动保持不变。

## 迁移保留未发送用户消息（2026-11-24，隔离验证）

- 本地只读核对截图中的源会话发送账本：首条用户消息为 `failed`，对应 ZCode 目标的迁移账本为 `sent`，但保存的转录没有用户消息；确定为只读原生历史遗漏发送账本。
- 三种范围均在所选历史后复制排队中和明确发送失败的用户消息，保留队列顺序与未发送标记；过滤已接受、取消、忽略、内部任务及其他会话提交。附件保留名称与未迁移标记，不带上传 ID。结果待确认阻止新迁移，成功请求重放不重复发送；延迟重试复用已保存正文，源队列保持不变。
- 回归覆盖空 Codex 历史迁移到伪 ZCode Agent、目标实际收到失败消息、成功重放只创建/发送一次、源队列重载一致、未确认提交在创建前拒绝、已保存正文重试和 Unicode/字节预算；当前共享工作区的迁移定向 race 测试通过。
- 原 HEAD `3e7f625f` 加本次补丁的独立副本完成 Go 构建、vet、全量单测及全量 race，全部通过；前端类型检查与 395 项测试通过。共享工作区另有进行中的执行方交接改动，其全量检查出现旧自动回退行为及新增控件测试夹具不匹配；本次未覆盖或提交这些改动。
- ego-browser 使用实际迁移控件、翻译和样式，在临时页面验证中英文复制提示、范围选择及准备/确认沿用同一请求 ID；请求由测试桩处理，不调用真实 Agent。
- 未覆盖：未重启运行中的网关、未向现有 ZCode 会话补发遗漏请求；已经完成的空转录保持原账本结果。需要用户重新构建并重启后生效。

## Claude 后台任务状态提示（2026-11-23，本地验证）

- Claude Bash 转入后台时将原工具记录标记为后台运行；原生完成通知按任务与工具 ID 更新同一行，不作为用户输入。时间线字段与缓存指纹保留后台状态和摘要，关闭“执行过程”后仍显示提示。
- 转录连续 6 分钟无更新且缺少完成通知时显示结果待确认，不推断失败或自动重试；后续通知可恢复已确认结果。
- 验证：Claude、ACP 视图、时间线和 ACP 运行时四包 race 检测通过；完整前端类型检查和 395 项测试通过；Go 构建与相关包 vet 通过。真实会话只读回放识别两个后台任务，其中主门禁完成通知更新为完成，等待命令没有完成通知而保持待确认来源。
- 未覆盖：未在运行中的网关或已登录页面验收；需要用户重启网关后加载后端和静态资源，未执行重启。

## SSH 远端会话只读读取（2026-11-23，隔离验证）

- 网关恢复读取桌面 App 已保存的 SSH 连接：只取有关联远程项目或会话的别名，远端会话进入列表（项目键与分组键带主机 ID，不与本机或其他主机合并），已保存远程项目进入 `/api/projects`；远端历史经同一套 Go 时间线投影提供视图、分页、增量、明细、长轮询与 SSE。
- 读取方式：`ssh -T` + `BatchMode`/`StrictHostKeyChecking=yes`/`ClearAllForwardings`/`UpdateHostKeys=no`，把内嵌只读辅助脚本经标准输入交给远端 `python3 -`；脚本只执行网关生成的 `SELECT`（只读打开 + `query_only`）并读取 Codex 数据目录内的会话记录，越界路径拒绝，超过 8 MiB 只取最新部分并标明更早轮次未加载。解析全部在本机网关完成。
- 网关没有远端运行 owner：发送、重命名、删除、上传、迁移、排队、Goal 等写操作返回 409 和原因；打开会话的接管请求按只读回应（不弹错误），目录返回空、权限不支持，前端只读提示改用服务端原因并隐藏「尝试接入」。SSH 项目中新建聊天被拒绝，内部项目解析（创建、团队、迁移目标）只解析本机项目。
- 故障隔离：单个主机失败只进入 `unavailableHosts` 并在 1 分钟内不重连；启动预热与按非 Codex Agent 过滤的列表不触达 SSH。
- Go 回归：store 层用本机 `python3 -I -` 代替 ssh 执行真实辅助脚本，断言同一数据目录经远端读取的列表（3 种搜索）与历史和 `SessionStore` 逐字节一致，覆盖子 Agent 隐藏、越界路径、写语句与多语句拒绝、截断标记、列表缓存返回独立副本、非法别名不启动 ssh、假 `ssh` 记录的参数与标准输入；httpd 层覆盖列表与项目合并、故障主机退避、预热不触达、只读路由与 409、本机投影槽不受影响、SSE 帧顺序。
- 未覆盖：没有真实 SSH 主机，未做真实远端与真机验收；远端页面不实时刷新（重新进入时重新读取）；远端模型/Skill 目录与写链路未实现。需要用户重启网关后生效。
- 验证：`GOFLAGS=-p=2 make check`（build、vet、全量单测与全量 race）通过，0 失败 0 数据竞争；最终代码上 httpd 与 store 包复跑通过；394 项前端测试通过；HTTP 对拍 26/27，唯一不一致仍是此前已存在的 `index-gzip` 首页资源哈希漂移，本轮无新增差异。

## 本地上传保留期清理（2026-11-23，隔离验证）

- 网关每分钟清理上传超过 7 天、且未被同一会话内已发送、排队、结果未知或失败提交引用的本地上传；删除附件目录与元数据，会话目录清空后一并移除。受保护的上传、保留期内的上传和元数据无法读取的上传保持不动。
- Go 回归覆盖：仅过期且无引用才删除；`queued`/`unknown`/`accepted`/`failed` 保留、`cancelled` 不保留；引用按会话隔离（同一附件 ID 只在另一会话被引用时不保护本会话）；非上传文件不删；清空的会话目录移除；清理循环启停同步且幂等，没有提交账本时不启动。
- 未覆盖：未在运行中的网关上等待清理周期观察真实删除，也没有注入删除失败的用例（只覆盖元数据读不到时不删）。需要用户重启网关后生效。
- `make check` 默认并行下两次都在 `TestTeamIntegration2FirstSuccessEarlyStop` 的 45 秒时限超时（当时机器负载均值约 6–7），该用例单独复跑（普通与 race）约 2 秒通过；`GOFLAGS=-p=2 make check` 的 build、vet、全量单测与全量 race 全部通过。

## 团队画布、Swarm 与 Diff 延迟加载（2026-11-23，隔离验证）

- 延迟资源从 9 个扩展到 12 个：Diff 随聊天渲染组加载，团队画布与 Dagre 在团队会话打开前初始化，Swarm 只在进入 Run 详情后加载。团队 Lead 普通深链与显式团队入口共用 `openChat` 初始化路径，团队列表模型、聊天分组和 Run 回退保持不变。
- 首屏脚本从 24 个降至 21 个，首页资源引用从 31 个降至 28 个。干净副本的首屏引用清单累计从 1,393,153 降至 1,197,675 字节，比上一轮压缩结果再减少约 5.8%，较第一阶段的 1,775,328 字节累计减少约 32.5%。
- ego-browser 在最终生产网关和 390×844 移动视口确认：首屏 12 个延迟项请求均为 0；团队工作台只加载 Dagre，团队 Lead 会话加载画布和 Diff 且画布可见，进入 Run 后才加载 Swarm，最终脚本/资源错误为 0。模拟画布加载失败时原 hash 保持不变且聊天未打开，恢复后重试成功进入 `#team=team-lazy-test`。页面与隔离进程均已关闭，主网关未重启；未进行真机网络测量。
- `checkJs` 覆盖新增 `SessionActivity` 与 `PendingCommands`，与加载器一样未添加忽略。干净副本 `npm ci` 后 389 项前端测试通过，当前工作区包含用户既有聊天列表测试时为 390 项；HTTP 对拍在仅含 HEAD 与本轮改动的隔离副本中 27/27，通过独立计算排除既有 CSS 修改对首页哈希的影响。
- `make check`（build、vet、全量单测与全量 race）通过，发布网关构建通过；最终 `app.js` 变更后再次完成 390 项前端测试、生产资源回归与 HTTP 对拍。

## 非首屏资源延迟加载与静态检查（2026-11-23，隔离验证）

- `web/lazy.js` 显式声明账号、Markdown/KaTeX、Dagre 三组依赖；生产 HTML 只携带这 9 个延迟资源的同次装配哈希映射。首屏保留聊天列表和团队模型所需脚本，账号点击后初始化，聊天打开前加载渲染器，团队视图加载图布局并保留列表回退。
- 加载器对组和资源去重，按依赖顺序执行；失败只清除失败项，后续入口操作可重试，不重复下载成功依赖，也不自动重放业务写操作。旧 URL、HTML no-store、哈希缓存、CSP 和登录行为保持兼容。
- 实际嵌入 FS 回归覆盖全部生产引用及 9 个延迟资源的哈希 URL、缓存和可访问性。隔离副本的首屏引用清单累计从 1,491,993 降至 1,271,891 字节；相对上一阶段的 1,775,328 字节压缩结果再减少约 28.4%，首页资源引用由 39 个降至 31 个，脚本由 31 个降至 24 个。
- ego-browser 在最终生产网关和 390×844 移动视口确认：首屏延迟项请求为 0；账号入口加载 3 个脚本并显示 5 个标签，团队入口加载 Dagre，聊天入口加载 Markdown/KaTeX 且正文可见，最终脚本/资源错误为 0。一次隔离网关中断造成的账号脚本失败未打开面板，恢复后再次点击成功，验证了真实重试链路。页面与隔离进程均已关闭，主网关未重启；未进行真机网络测量。
- 开发门禁锁定 TypeScript 5.9.3，全部自有 JS 做解析检查，新加载器通过 `@ts-check` 启用语义检查；既有动态模块未用批量忽略伪装成全量覆盖。干净副本 `npm ci` 后 388 项前端测试通过；当前工作区包含用户既有聊天列表测试时为 389 项。HTTP 对拍在仅含 HEAD 与本轮改动的隔离副本中 27/27，通过独立计算排除既有 CSS 修改对首页哈希的影响。
- `make check`（build、vet、全量单测与全量 race）复跑通过，发布网关构建通过。首次全量 race 仅 `TestTeamsStage4EventStreamSSE` 的 20 秒等待超时一次，该用例单独 race 复跑及完整门禁复跑均通过，未修改无关测试。

## 静态资源压缩与哈希缓存（2026-11-23，隔离验证）

- `web/` 继续作为唯一源码并由 Go 嵌入，构建和运行不增加 Node 或前端框架要求。Server 装配时一次性压缩 JS/CSS，生产首页引用最终内容的哈希 URL；原始 URL 保持原字节并用 ETag 重新验证，哈希 URL 使用私有长期缓存，HTML 保持 no-store。
- 静态响应保留原安全头、Content-Type、登录边界和 gzip 行为；gzip 结果随资源预生成，条件命中返回 304。资源装配错误显式返回 500，不静默回退到不完整页面。
- 实际嵌入 FS 回归逐一请求生产首页的 39 个资源引用，覆盖内容哈希、压缩后不超过原始大小、gzip 解压一致、旧地址字节兼容和 304。该首页引用清单累计从 2,036,372 降至 1,775,328 字节；重复访问还可命中长期缓存。
- 真实隔离网关端口 18787 通过 HTTP 验证首页 39 个哈希引用及安全头；ego-browser 在 390×844 移动视口完成加载，31 个脚本与 5 组样式均执行，登录页正常，捕获脚本/资源错误为 0。隔离进程已停止，主网关未重启；未进行真机网络测量。
- 验证：`make check`（build、vet、全量单测与全量 race）复跑通过；383 项前端测试和发布网关构建通过。首次全量 race 仅在 `TestSwarmReviewFormatRepairStaysWithCandidateContext` 的 TempDir 清理遇到一次目录非空，单用例及完整门禁复跑均通过，未改该无关测试。`make conformance` 在仅含 HEAD 与本轮改动的隔离副本中 27/27，通过独立计算排除工作区既有 CSS 修改对首页哈希的影响。

## 最近回归与回复批注显示（2026-11-23，隔离验证）

- ACP 无工作模式接口时可普通发送和排队发送；计划期间显式选择的权限与计划前模式分开保存，原生退出或重新进入计划不丢选择，应用失败不提交下一次 prompt。假 Agent 的实际 JSON-RPC 流覆盖 member/review、直接/排队及权限应用顺序，未向真实模型发送消息。
- 团队目标评估纠错继承原评估快照及先前纠错事实，合法 complete/continue 可落账和继续派发；旧 journal 的空依赖纠错有保守兼容，真实新增执行任务仍使反馈过期，提交时再次校验。
- Codex CLI 完整读取和恢复替换轮次及消息集合，清理原生已删除内容；不含 turns 的响应保留历史。读取或恢复遇到新事件时有界重读，不用迟到快照覆盖新正文，也不重复 resume。
- 时间线恢复追齐等待期间收到的最高游标，正常帧、历史分页、重置、取消及恢复收尾交错均有回归覆盖。
- 回复批注兼容普通标签、Markdown 标题和加粗标签；有效完整信封显示所选回复、评论及用户请求，协议包装不显示。非法、截断和代码示例保留原文，完整详情加载后再解析；分片代码复制与整条原文复制分别保持正确。
- 验证：`make check`（build、vet、全量单测与全量 race）通过；380 项前端测试通过；HTTP 对拍 27/27，通过独立计算更新 timeline.js 的三条静态摘要期望，其余响应与安全头不变。
- ego-browser 使用实际 ChatTimeline、Markdown 和 CSS 在隔离组件页面验证 390px 手机及桌面布局、引用边线、包装隐藏和截断详情展开，无横向溢出，截图已目视检查。浏览器与隔离静态服务已关闭；主网关未重启，真实 Agent 和真机操作未验证。

## Swarm Riding 本地执行版（2026-11-12）

- 团队设置的开关默认关闭，只影响新 Run；契约保留原话、冻结检查及任务边界。真实候选、独立评测、专用审查会话、有界返修和集成复验进入既有 journal 与目标确认链，不改变旧执行的证据哈希。
- 全仓 `go test ./...`、`go vet ./...`、`go build ./...` 通过；`go test -race ./internal/team ./internal/httpd ./internal/swarmeval` 通过。最终并发修复补丁再经 Swarm/Fresh race 连续两次通过。前端 298/298 通过，HTTP 对拍 27/27。
- 四条静态 golden 长度及哈希按实际文件独立计算更新；三条 timeline 资源与起始 HEAD 字节相同，本轮首页只增加 Swarm 脚本。鉴权、API 和安全头期望不变。
- 真实临时 Git 仓库和评测进程覆盖内容身份、未跟踪文件、用户已有修改、源 index、补丁应用、进程树取消、环境失败与冲突集成。Service/派发/watcher 覆盖失败→修复→独立审查→集成→复验；成员输出使用 fixture，没有向真实模型发送测试消息。
- ego-browser 在隔离数据目录 `.local/swarm-qa/`、端口 18816 验证提出/冻结契约、读取真实候选 diff、终态真实 make 复验及事件刷新、逐项确认、页面刷新与隔离进程重启保留。390×844 与 1440×900 均无横向溢出，截图 `mobile-final.png`、`desktop-final.png` 已目视检查。隔离进程已停止，主网关未重启。
- 范围：本地快照不是 OS 沙箱；最终目标仍需用户确认。非 Unix 评测、自动 worktree 供给、通用指标表达式和真实多模型联调未开放/未验证。完整边界见 [实施记录](docs/team-swarm-implementation.md)。

## Claude Base64 图片缩略图（2026-11-11）

- 根因：ACP `user_message_chunk` 未走内联图片落盘分支，通用 `Text` 又递归读取图片的 `data`，导致编码成为用户消息。Claude 原生历史只提取文字，未保留 `source.type=base64` 图片附件。
- 共用 `internal/agentmedia` 将 ACP `data` 与 Claude `source.data` 保存到网关媒体目录，以内容哈希去重；用户、助手、工具和包装内容均保留本地图片附件，失败路径也不回显编码。原始 Claude 历史文件保持不变，列表扫描不写媒体文件且保留纯图片会话。
- 图片继续经现有会话附件 ID 与受认证预览接口展示，可点击放大；响应不包含原始文件路径或 Base64，跨会话预览返回 404。文件写入使用独立临时文件，支持同图并发落盘。
- ego-browser 在隔离完整网关 18805 验证原生历史图片和模拟实时 ACP 图片：缩略图成功加载、正文不含编码，桌面与 390px 手机布局正常且可放大。数据与截图位于 `.local/claude-image-qa/`；未向真实 Claude 会话发送测试消息。
- 验证：`go test ./...` 全仓回归、图片/媒体/历史的 race 测试、预览 HTTP 集成测试、243 项前端测试、静态检查和网关构建通过。现有 8787 已加载上一轮审批折叠规则，本轮图片后端仍需用户重启网关加载。

## 上下文压缩与已批准审批的折叠展示（2026-11-11）

- `contextCompaction` 缺少专门投影，退回原始 JSON。按已安装桌面应用的字段语义，使用 `completed` 与父回合状态区分压缩中、已完成、已中断；历史项缺少该字段时按已完成处理。正文显示手动/自动触发方式，不再暴露内部 ID 和时间戳字段。
- 前端兼容旧网关的完整或截断 JSON；截断部分无法确认状态时显示“状态待同步”，展开取得完整详情后更新标题，刷新标签保留已加载状态。
- 已批准的自动审批审查折叠时只显示标题和状态，正文高度为 0；展开显示完整依据。拒绝、待确认与失败状态保留预览，审批通过不显示命令执行成功标记。
- 以模拟桌面事件经过实际 Go model → timeline 投影，ego-browser 在隔离组件页面 18804 核验桌面与 390px 手机布局：折叠不留正文空白、展开依据可读、旧压缩详情更新准确且无横向溢出。截图和数据在 `.local/compaction-render-qa/`；未操作真实 Agent 会话。
- 验证：243 项前端测试、`go test ./internal/model ./internal/timeline ./internal/codex`、对应 `go vet` 和网关构建通过；最后补充的缓存状态回归另经 45 项时间线/界面测试通过。主网关未重启，需用户重启加载新构建。

## Codex 异步提问网页提交（2026-11-11）

- 根因：`bridge/requestUserInputAsync` 已投影为可答卡片，`Bridge.Respond` 却缺少发送分支，点击提交会报“此类请求请在桌面 App 中处理”。
- 按已安装桌面应用的协议，答案以绑定原问题 ID、原文与答案的 `send_user_message_question_reply` 用户消息提交；活跃回合用 steer，结束回合启动后续回合。原生 user input、permissions 与 MCP elicitation 的 IPC 参数同时修正为嵌套 `response`。
- 发送前复核问题仍有效，并在数据目录 `codex-question-replies.json` 持久保存请求身份、答案哈希和收据；同一问题并发或重启后重复提交不会再次发送。发送结果未知时保留占用并要求核查，落盘失败时禁止发送。身份验证类请求继续仅在桌面处理。
- ego-browser 在隔离端口 18803 连接模拟桌面 Unix IPC，真实点击选择与提交后出现“已发送回应”，问题卡消失，答案进入时间线；模拟 owner 恰好收到一次 steer，收据为 accepted。记录位于 `.local/async-reply-qa/`，未向真实会话发送测试答案。
- 自动化：240 项前端测试、`go test ./internal/codex ./internal/model ./internal/ipc ./internal/httpd` 与对应静态检查通过；Unix IPC 测试覆盖活跃/结束回合、无效/过期答案、并发、结果未知、持久收据和原生 RPC 参数。主网关 8787 未重启，需用户重启加载新构建。

## 桌面浏览器审批审查与思考摘要渲染（2026-11-11）

- 真实 8787 的 `/timeline.js` 仍为旧构建，不含审批审查和 Markdown 思考适配；静态文件由 Go `embed` 固化，刷新浏览器不能更新旧进程中的资源。
- 实际 `automaticApprovalReview` 在旧后端退回原始 JSON，时间线 180 字预览几乎全是内部 ID。完整 JSON 的渲染测试未覆盖该路径。本次改为在 NormalizeItem 生成可读状态、风险、授权、依据和命令，再使用既有预览预算；前端兼容旧网关的截断 JSON，预览不再回显协议字段。
- `reasoning` 与 ACP `agentThought` 共用 Markdown 和思考可见性开关；reasoning 的字符串与 text 对象摘要均保留 Markdown。
- 隔离新构建端口 18801，真实审批事件经实际 model → timeline 投影后进行桌面宽度浏览器验证：折叠预览可读、展开恢复完整依据、思考标题/列表/强调/代码/引用正常、思考开关同时隐藏两种来源。
- 测试：`go test ./internal/model ./internal/timeline ./internal/codex`、240 项前端测试通过。证据位于 `.local/desktop-render-qa/`；主网关未重启，需用户重启加载新构建后刷新页面。

## Run 执行与目标达成分离验证（2026-11-11）

- 使用 CCX Lean Run `11600089…` 的本地副本，在 `.local/goal-validation` 和端口 18799 启动隔离网关；原 8787 网关与原 Run 数据未改写。
- ego-browser 实测：4/4 Agent 任务结束时事项为“结果待确认”，详情直接显示最终答案；明确咨询类型与不需要检查的原因后，逐项提交“原要求不满足、调查说明满足”，事项显示“部分达成”。全部条件经显式确认后才成为“已解决”。
- 刷新页面和停止/重新启动隔离进程后，目标契约与确认保留。手机宽度 390px 下提交后续不满足反馈，事项重新显示“部分达成”，表单无横向溢出。
- API/纯函数测试覆盖跨事项隔离、旧失败不阻塞后续修订、操作幂等、旧版本冲突、条件不可缩小、必需验证缺失/失败/过期、外部工作区变化、journal 写失败、快照往返和 journal 重放。历史任务核查覆盖线程换绑与同文多个回合不猜测归属。
- 自动化记录在 `.local/goal-all-go-tests.log`、`.local/goal-all-ui-tests.log`、`.local/goal-vet.log` 与 `.local/goal-race-tests.log`；截图在 `.local/goal-validation/partial-desktop.png`、`mobile-resolved.png`、`mobile-feedback.png`。
- 范围：目标正向确认采用用户逐项核对；模型正文不自动签发达成。界面重启加载由用户执行，本次未重启主网关。

## 团队多需求队列方案阶段 5 隔离网关实测（2026-11-08）

- 方法：同源网关二进制（含阶段 5），隔离端口 18797 + 独立数据目录；成员会话为真实 ACP Agent（见下「harness 教训」）。真实网关（8787）未触碰。
- 实测通过（git 工作区团队，Run `674d5335` 一轮、`1264d321`/`a2a40318` 复验）：
  - `reviewOf` 因果：审查任务仅在 `impl` 完成后派发（HTTP 创建的显式计划）。
  - 版本绑定：审查任务快照与交付投影均携带 `headRevision/diffHash/reviewOf`（与 task_dispatching 同批落账）。
  - 写入后 stale：`impl`→审查（在途，已绑定）→`impl2`（独占写）完成 → 审查被标记 `reviewVerdictStale`；放行后审查完成，verdict 本体保留（failed/passed 均验证过）、stale 独立标记；交付投影 `{"verdict":"failed","stale":true,"reviewOf":["impl"],"headRevision":"…","diffHash":"…"}`。
- 实测抓到并已修复两个真实缺陷（提交 `5ff695c3`）：`parsePlanInputs` 丢弃 `reviewOf`（HTTP 显式计划的审查绑定从未生效——修复前所有绑定字段为空）；`Task.jsonObject` 漏序列化 `reviewOf/headRevision/diffHash/reviewVerdictStale`（重启将丢失 stale 与绑定）。修复后上述链路全部生效。
- 未在真机覆盖（由 Go 集成测试覆盖）：非 git 工作区的审查停靠（`workspace_unresolvable`）与指纹 cwd 精确性——`TestReviewDispatchBindsWorkspaceVersion`/`TestReviewDispatchParksWhenFingerprintFails` 用注入的 fake resolver/fingerprint 精确控制；真机会话的 cwd 不受 harness 控制（真实 Agent 的会话 cwd 落在网关仓库目录，指纹随之绑定到该仓库），故场景 C 在真机不可判别。
- harness 教训：`KIMI_BIN`/`GATEWAY_ACP_BINS` 覆盖在本机构建下未把 kimi manager 指到假 Agent（真实 kimi CLI 应答；`.tmp/queue-live` 位于主仓库内也会命中父 git）。后续隔离验证应在仓库外建数据目录，并先断言假 Agent 痕迹（sessions.txt/prompts.log 与「已完成：」前缀）再跑场景。
- 追记（2026-11-08，用户重启含 `5ff695c3` 修复的实例后）：真实网关 8787 已确认载入新构建——`/team-chat.js` 含 `team-queue-panel`（阶段 4）与「已过期（改动后未重审）」（阶段 5）标记，同一二进制携带后端修复。harness 排查补充：`GATEWAY_ACP_BINS` 覆盖的 kind 会进入 manager 映射但不进「agents enabled」清单（main.go 的 profile 循环对既有 env manager `continue`，跳过了 `enabled` 追加——仅影响日志展示，`enabled` 列表无其他消费方）；惰性会话在首个 prompt 前不拉起进程，验证假 Agent 是否接管必须以 wrapper 调用日志/sessions.txt 为准，不能以会话创建成功为准。仓库外目录（/tmp/s5-live）+ `GATEWAY_AGENTS=kimi` 下任务仍未能派发到假 Agent，场景 C 的真机判定保持由 Go 集成测试覆盖的结论。

- 自动化：`go test ./...`（37 包）、`go test -race ./internal/team ./internal/httpd`、`go vet ./...`、`node --test tests/*.js`（164 例）全绿；一次 `TestTeamIntegration2AIMDErrorPolicy` 与一次 `TestTeamRunCreate…` 在满负载全量跑中偶发超时，单独复跑均通过（既有测试的负载敏感，与本轮改动无关的形态，未观察到二次复现）。

## 团队多需求队列方案阶段 0–4 隔离网关实测（2026-11-07）

- 方法：隔离网关（端口 18797、`GATEWAY_AUTH={"mode":"none"}`、独立数据目录 `.tmp/queue-live/`、`KIMI_BIN` 指向最小 stdio 假 ACP Agent `.tmp/queue-live/fake-agent.py`——支持 `HOLDUNTIL:key` 门控制造可控活跃窗口，评审任务自动附 `<team-review>passed</team-review>`）；网关二进制与用户已重启实例同源同码。真实网关（8787）与其数据全程未触碰。
- 后端 API 实测（curl，团队 `d752f3cd-…`）：首条输入 `POST /inputs`（queueVersion:2）→ 202 `{status:queued, runIds:[]}` 无 runId，2s 内自动路由 `new_task`（runId=inputId，WorkItem 链接 lead 任务，输入 `6df2c995-…`）；活跃 Run 期间第二条 → `follow_up` 追加 `input-{uuid}` 任务并因跨 Run 成员 lease 保持 planned（输入 `02472d75-…`）；双活跃 Run 下第三条 → 停靠 `waiting_input` 且原因可见，任一 Run 收敛后 ≤15s 重泵按终态走 `amend`（Run `ec9a590b-…`）；队列列表给出 `pendingCount`（waiting 计入未路由积压）与逐输入状态；完成 Run 的 delivery 证据（agent 计数、评审成员经协议回执 passed）正常投影。
- 前端实测（Ego Browser，1440×900 + 390×844）：默认显示「启用排队」提示卡（旧路径不变）；启用后面板列出历史输入（状态徽标、上限计数）；UI 发送即时入队并自动 routed（面板 4s 节奏追平）；双活跃 Run 时新行显示等待原因与「排队操作不可用」；390px 无横向溢出。截图存 `.tmp/queue-live/`（临时目录，不入库）。
- 未覆盖（诚实边界）：queued 态三操作（立即发送/编辑/删除）的点击流——自动路由使 queued 窗口为毫秒级无法稳定截取，渲染与请求契约由 `tests/test_team_chat.js` 覆盖；`revfix` 修复与 `key/dependsOn` 同批依赖端到端由 Go 集成测试覆盖（`internal/team/review_order_test.go`、`action_deps_test.go`）；真实网关灰度试用待用户在真实团队开启「启用排队」后进行。
- 自动化：`go test ./...`、`go test -race ./internal/team ./internal/httpd`、`go vet ./...`、`node --test tests/*.js`（164 例）全绿；`make conformance` 静态资源 golden 失败为存量漂移。阶段 5（reviewOf/diffHash 版本绑定审查与 stale）未实施。

## 写入幂等与结果未知边界复核（2026-11-05）

- 创建与 Goal 命令账本在启动时严格读取，损坏或不可读直接报错；首次外部创建/目标写入前先落盘占用请求 ID，写盘失败阻止外部调用。创建完成结果写盘失败保留无 ID 占用，避免重试生成第二个会话。
- ACP 回应若收到写入结果未知，保留但禁用原权限卡；同一请求不得再次回应，清理阶段也不补发取消。明确未发送的错误仍允许重试。
- 旧版 `submissions.json` 对象按键名排序会改变队列顺序；加载时仅在键名有序且全部有有效 `createdAt` 时按时间稳定恢复，同时间戳维持文件顺序。
- 迁移转录在调用目标前持久进入 `dispatching`；结果未知或 `sent` 回写失败时不自动重发，需在目标会话核实。准备、桌面打开和模型设置等发送前失败仍保留可重试路径。
- 验证：新增账本故障注入、并发占用、ACP 未知回应和旧队列顺序回归；`go test ./...`、`go test -race ./internal/httpd ./internal/acpruntime`、`go vet ./...`、`node --test tests/*.js`（113 项）通过。未重启现有网关，运行中的实例须由用户决定何时重启以加载改动。
- `make conformance` 有 4/26 条静态资源哈希不匹配（`timeline.js` 三条、首页一条），其余 22 条匹配；本轮未修改 `web/`，`HEAD` 中的 `timeline.js` 已是对拍输出的 28804 字节，而 golden 仍记录 23038 字节。Python oracle 已退役，不能直接用 Go 输出重写 golden；该基线漂移另行处理。

## 预算停靠与验证闸门组合回归（2026-11-04）

- 新增 `TestBudgetResumeStillRunsVerifyGate`：预算用尽停在 `waiting_input`，在途任务完成后用户 Resume；验证命令退出 7 必须留下 `run_verify` 并再次停靠，修复后 Resume 才能复验通过。修复前该用例超时（Run 直接 completed、未运行闸门），修复后通过。
- `PlanResume` 对全成功且验证未决的 Run 不直接产出 `completed` 终局；autoPlan 的成功/失败或仍有 proposed 动作时也交给 `passFold` 处理 Lead 收尾、分诊及动作。无后续工作的普通停止仍在 Resume 响应中同步收口。新增纯决策、服务级和 HTTP 回归，确认 Resume 后仍产生 Lead 收尾或分诊任务。团队状态图同步补齐 `waiting_input → completed`、Task `planned/ready` 的合法转换和队列 `failed → cancelled`；journal 校正另列为恢复规则。
- 验证：`go test ./...`、`go test -race ./internal/team`、`go vet ./...`、`node --test tests/*.js`（113 项）通过。全仓第一次并发运行曾出现 `internal/acpruntime` 一次 `EOF`，单独重复 3 次均通过；第二次 `internal/httpd` 暴露旧测试对 autoPlan Resume 同步终局的假设，按“有后续门控才异步折叠”收紧后，相关 HTTP 用例与最终全仓测试通过。

## 项目级架构与移动端图示复核（2026-11-04）

- 新增 [项目级运行图册](docs/system-runtime-diagrams.md)：Go 网关、会话路由、普通提交/SSE、原生 Goal 与命令账本、Codex 接入切换、ACP 账号池登录、Quick/SSH 连接、通知、审批与会话迁移。`ARCHITECTURE.md` 的模块表与新建聊天路径同步为当前 Go 入口，旧 Python Adapter 段落显式标为历史记录。
- 团队图册将密集的 Run/Task 状态图拆为主执行、恢复、终局等小图，并补等价文字表；两份图册共 37 张 Mermaid 图逐图通过解析器验证。Ego Browser 在 1440×900 和 390×844 对前 35 张图共检查 70 次渲染：SVG 均存在、无解析错误或页面横向溢出。最后补入的审批、迁移两图经 Chrome headless 以 500px 最小视口截图核对，显示正常且无横向溢出；headless 不支持真实 390px 视口，不能将这两张记为 390px 实测。密集状态图在窄屏仍会缩小，文字表是窄屏阅读的权威补充。

## 团队编排运行图册（2026-11-04）

- [当前实现图册](docs/team-runtime-diagrams.md)覆盖组件、事实归属、派发/恢复、Run/Task/Action/Question/提交队列状态、验证与工作区、事件投影、TeamInput 和定时通知；图形按窄屏可读性拆分，全部用 Mermaid 解析器通过语法检查。
- [交互式结构图](docs/diagrams/team-runtime.html)由 Archify 生成，showcase 验证 9/9 项通过、0 错误/警告；1440×900、1600×1000、1920×1080、2048×1320 四种桌面视口无溢出，明暗截图已目视检查。此轮仅改文档，未重启网关。

## 团队状态转换与 Run 页面竞态复核（2026-11-04）

- `task_stopped` 同时承载 `cancelled` 和 `stopped`。此前重启对账及 journal 重建一律还原为 `stopped`，会改写用户取消、`first_success` 淘汰分支和队列撤销的任务终态，甚至把已确认取消的 Run 折成 `stopped`。现在新事件写入 `payload.status`，旧事件按固定取消原因兼容，前端增量投影也按同一状态展示。
- Run 页面关闭时递增代次，晚到的初始读取不能重新渲染或订阅；详情补读若落后于事件游标、Run meta 或另一轮补读则丢弃并重取，避免把已完成任务刷回运行中、把等待确认刷回派发中。
- 当前 `reducing` 是验证闸门阶段，Run 徽标由“汇总中”改为“验证中”；`planning`/`collecting` 目前仅保留兼容常量，不再画入主流程图。
- 本地回归：`TestTaskStoppedCancellationSurvivesJournalReplay` 覆盖旧/新事件的对账和 journal 重建；Node Run UI 测试覆盖取消投影、验证态徽标及晚到请求。`go test ./...`、`go test -race ./internal/team`、`go vet ./...` 与 `node --test tests/*.js`（112 项）均通过。未重启现有网关，运行中的实例须由用户决定何时重启以加载改动。

## 网络恢复实测（2026-10-18）

- 场景：只读会话页面在视口内，CDP `Network.emulateNetworkConditions` 断网 4–6 秒再恢复；断网期间页面停留在 100 行，在线事件触发后 `navigator.onLine=true`、页面收到 1 次 `online`。
- 修复前复现：断网时服务端 reset 页（20 行）落地，`fillRecent` 的 80 行请求失败 → `retryCount=80`，之后即使在线，页面仍停在 20 行/`Could not load history. Click to retry`，SSE 也不再有帧（seq 卡住）；手动 `BridgeTransport.wake()` 后恢复 100 行、retry 0、seq 前进。
- 修复：`wakeForeground` 增加 `chatTimeline.refill()`（清 retry 并重试最近窗口）；新增 `online` 监听走同一唤醒路径（refreshActivity + transport wake + refill）。
- 修复后实测：断网 6s → 在线，页面自动收到 online（1 次），保持 100 行、retry 0（该次未复现 20 行 reset 状态）；修复前的 20 行/retry 80 状态由同一条 wake 路径手动恢复，本次把该路径接到 online 事件。
- 未覆盖：服务端无 SSE 心跳，因此长时间「在线但 socket 静默死亡」仍依赖 focus/visibility/online 唤醒；没有做周期 watchdog（会误杀健康的长连接）。
- 移动视口：430×932 下只读提示/按钮/附件图/图片查看器均无横向溢出；英文文案换行正常。

## 列表时间随活动刷新 + 只读升级文案（2026-10-18）

- 后端：`/api/activity` 的 ACP 行在原生跟随的 agent（dsh/zcode）上补 `recency`——dsh 取转录 mtime，zcode 新增 `Source.Meta` 读 `session.time_updated`；zcode 的 `Manager.NativeMeta` 同时用于列表标题/时间折叠。
- 前端：`bumpRecency` 在行的排序位置不变时只更新该行 `<time>` 文本，不整表重渲染；位置变化才 `renderList`。
- 实测：页面滚动到列表 300px 后等待 12s，滚动位置保持 300（无重渲染）；dsh 行时间从 14:15 随 activity 轮询更新到 14:16；手动 `bumpRecency(+1h)` 时间变 15:16、scrollTop 仍 300；activity 响应 dsh active recency 14:16:18、zcode idle recency 08:19:06。
- 文案：只读提示追加「「尝试接入」前请先关闭桌面端该会话」；按钮 title 在 active 时为「桌面端正在运行回合；结束后再试」；升级成功 toast 改为「已切换为可写会话；请勿同时在桌面端继续此会话」。
- 自动检查：zcode `Source.Meta` 新增断言；`make check` 全绿（本轮）。
- 未覆盖：重排场景（位置变化）的滚动保持（整表重渲染属预期）；升级成功路径仍未实测。

## 深度验证：鉴权、只读边界、分支、真实数据、重启恢复（2026-10-18）

- 图片路由边界：无 cookie → 401；未知 64-hex id → 404；把 DSH 会话的 desktopId 用到 zcode 会话 → 404（按 thread 注册）；路径穿越 id（`..%2F..%2Fetc%2Fpasswd`）→ 404。
- 只读写边界：对只读 dsh 会话 `stop`/`settings`/`respond`/`input` 全部 409「此会话正在桌面 App 中运行，手机端只读…」；`catalog` 200（models/skills 空、currentModel/effort 来自转录）；`permissions` 200 supported=false。
- 分支脱身：桌面回合 active 时，用一条已结算 forkable 行 + 故意过期的 version 发 message-action，返回 400「消息位置已变化，请刷新后重试」而不是「请先停止当前任务」——证明会话级 active 拒绝已移除，且请求走到行校验、未创建会话。真实分支未提交（会创建会话）。
- 真实数据 stale：把当前 DSH 转录复制到临时目录并把 mtime 设为 1 小时前；第一次 Load（2.9MB 压缩）76ms、tip inProgress，第二次 Load 76ms 后 tip interrupted（pending→stale 只触发一次）。zcode 单会话副本 184 messages/670 parts：首次 Load 11ms、二次命中签名 0.3ms（该副本 tip 已 completed，未触发 stale；stale 由单测覆盖）。
- 重启恢复：浏览器停在只读 dsh 会话（seq 17），`make restart` 后不刷新页面，8s 内 SSE 自动重连，标题/「只读」/提示/输入禁用/「DeepSeek 正在工作…」全部保留，timeline 以新 epoch 重置到 100 行（seq 0）；页面无应用级错误。
- 新增单测：截断的 zstd 尾部（两帧，第二帧截 3 字节）仍解析出第一轮；路径穿越的 DSH 图片 attachmentId 不产生附件。`go test ./internal/dsh` 通过。
- 剩余未覆盖：桌面回合结束后的「尝试接入」成功路径（进行中按钮禁用，仅验证 active 时服务端 hint）；真实 fork 提交；Windows。

## 浏览器自测（2026-10-18）

- 范围：ego-browser（Chromium）在 8787 上实际走读：dsh 只读当前会话、dsh 可写旧会话（Go 迁移推荐）、zcode 会话；覆盖列表、滚动加载、附件图、图片查看器、语言切换、只读/可写输入区、升级按钮状态、控制台错误。
- 结果：dsh 只读视图标题/「只读」/提示/禁用输入/隐藏附件·模式·模型·Skill·停止均正确；当前回合实时出现「DeepSeek 正在工作…」；滚动到首轮时两张截图附件与 DSH 图片查看器正常（`/desktop-images` 200 image/webp）；zcode 首轮附件（缓存后的 `agent-media/.../588f….bin`）在进入视口后加载，图片查看器返回 1724×392、200 image/png；`Go 迁移推荐` 可写：标题/模型/effort 正确、输入框可编辑、发送随内容启停、附件/模式/模型可见；语言切到中文后提示/按钮/状态全部中文。控制台只有浏览器扩展的 `Cannot redefine property: ethereum`，无应用错误。
- 修复：英文界面下「尝试接入」原为硬编码中文 → 加 `data-i18n`；只读输入框与正常输入框外观相同 → `.composer.read-only textarea` 灰底+`not-allowed`；资产版本 bump。
- 说明：附件 `<img loading="lazy">`，不在视口时 `complete=false/naturalWidth=0` 属预期，滚入视口后正常加载；不是坏图。
- 未覆盖：桌面回合结束后的「尝试接入」成功路径（当前回合进行中按钮禁用，仅验证了 active 时的服务端 hint）；分支提交会创建真实会话，只验证到对话框层面。

## 桌面跟随收尾：分支脱身、只读升级、stale 回合、zcode 附件（2026-10-18，未发布）

- 分支：`handleACPMessageAction` 删除了会话级 `status=active` 拒绝，目标行的 `turnStatus` 校验保留——桌面长回合期间可以从更早的已结算轮次「从这里分支」；当前轮次本身仍拒绝。
- 只读升级：只读提示新增「尝试接入」，`reconnect?upgrade=1` 在**视图 idle** 时尝试真实 `Reconcile`（成功换可写并重开；失败保留只读并回 hint）；桌面回合进行中服务端直接回「桌面端正在运行回合；结束后再试」，前端按钮同时禁用。自动 openChat 的 activate 不带 upgrade，不会每次打开都拉进程。
- stale：dsh Reader / zcode Source 在最后一轮 inProgress 且 15 分钟无存储写入（transcript mtime / session.time_updated）时把该轮标为 interrupted；`pending` 标记让「文件没变但时间越过阈值」也能触发一次重建，之后不再重复；App 恢复写入时重新变回 inProgress。
- zcode 附件：`file` part（全部出现在用户消息）解析为附件——本地 `source.path` 存在则复制到 `agent-media/zcode-native/<sid>/<sha256>.<ext>`，读失败（TCC）时解码 `zcode-artifact://` 的 data URL 落盘；非图片保留 name-only。`/desktop-images` 实测返回 200 PNG。
- dsh 跟随扩展：dsh 管理器同时设置 `Native`（带 ACP 句柄的会话也跟随转录）与 `NativeTranscript`（只读回落），共享一个 Reader；首个 native 快照在打开时替换 ACP 回放一次（`nativeBootstrapped`），之后保持 settled-tip 去重。这样升级为可写后 App 继续驱动的新回合仍会实时上屏。
- 自动检查：zcode 新增附件用例（本地复制 + artifact 解码 + 非图片 name-only）、stale 用例；dsh 新增 stale 用例、Reader Reset；acpruntime 的 bootstrap 标志更新既有 dedupe 用例；`make check`（build + vet + test + -race）全绿。
- 实测：当前 dsh 会话通过 `reconnect?upgrade=1` 成功换成可写（说明 App 当时已释放句柄）；zcode `sess_fc8a…` 首个用户消息附件变为 `agent-media/zcode-native/.../588f….bin`，`/desktop-images/c5ec…` 返回 200 image/png 68873B；dsh 只读视图仍在 active 时 upgrade 返回 hint（代码守护，未在真机重复触发）。
- 未覆盖：「尝试接入」在桌面回合结束后的真机成功路径未再跑（测试中已成功一次）；分支脱身只在代码/行级校验层验证，未创建真实分支会话；15 分钟阈值对超长模型调用的误判未做压力测试；非图片 zcode 附件仅显示名称、不可预览。

## 桌面占用的 DSH 会话：手机只读跟随（2026-10-18，未发布）

- 问题：当前 DSH 对话在桌面 App 里打开，dsh-acp 的 `session/load` 报 `already owned by an active write handle`，手机端连视图都拿不到；此前只在列表里显示「未命名聊天」（见上一条），打开会报错的 cwd 提示。
- 实现：新增 `internal/dsh/transcript.go`，只读解析 App 的 zstd 会话转录（`session.v4.jsonl.zstd`，走 `klauspost/compress/zstd`），把可见事件映射成 `acpview.NativeSnapshot`：`user/message`（只认 `source.kind=user`，运行上下文/技能目录/时间上下文过滤；图片按 `attachments/v1/objects/<ff>/<hash>` 解析成本地 `localImage`，沿用 `/desktop-images` 服务）、`assistant/message`（reasoning/text/tool-call 块）、`tool/result`（输出、`isError`→failed）、`turn/start|end`（inProgress/completed/interrupted/failed）、`todo/write`（计划行）、`session/title`、`request/header`（model/effort）。读取按 size+mtime 签名缓存，未变化返回 nil；尾部未写完的 zstd 帧保留已解出的前缀；上限 64MB 压缩/256MB 解压/20 万事件/200KB 工具输出。
- 回落：`acpruntime.Manager.NativeTranscript` 在 `openFresh` 因 `already owned` 失败时构造只读 `Session`（`readOnly`，`Process=nil`，视图由转录快照构建并 1.5s 轮询），`acpViewState` 标记 `readOnly` 且能力只留 `fork`；`handleACPRoute` 对只读会话的所有写操作返回 409「此会话正在桌面 App 中运行，手机端只读…」，`Session.prompt/Steer/Cancel/Respond/SetMode/Request/UpdateSettings` 同样拒绝；`Close` 兼容无进程。前端 `renderState` 读 `readOnly`：状态「只读」、输入框 readOnly、发送禁用、发送方式/工作模式/附件/模型/Skill 控件隐藏、只读提示行（i18n zh/en）。
- 自动检查：`internal/dsh` 新增转录用例（title、两轮状态、隐藏上下文过滤、图片附件路径、工具输出/状态、计划、追加 zstd 帧、缺失文件）；`internal/acpruntime` 新增 fake agent 的所有权失败 → 只读回落、标题/状态、prompt/SetMode/Cancel 拒绝、Close 无进程；`internal/acpruntime` 的 list title/updatedAt 用例沿用。`make check`（build + vet + test + -race）全绿。
- 实测：`session-3ff1021e-…`（当前对话）打开返回 `title=实况差别未体现, status=active, readOnly=true, model=deepseek-account::deepseek-flash, effort=high, caps=['fork']`，timeline 行包含当前轮工具/思考/计划且 sequence 随转录更新；`/send` 返回只读 409；ego-browser 以 430px 移动视口打开：状态「Read-only」、只读提示、输入框只读、发送禁用、附件/模式/模型/Skill/停止均隐藏、「DeepSeek is working…」实时状态正常。
- 未覆盖：仍是步骤级（App 在一步结束时才落 `assistant/message`，不是逐 token）；图片附件虽解析并注册，但未在真机滚动到首轮做视觉核对；从只读视图「从这里分支」后的新会话端到端未跑（分支走既有 ACP 路径）；桌面 App 释放写句柄后，已缓存的只读会话不会自动升级为可写（需等空闲淘汰或网关重启）；转录格式若在 DSH 版本间变化会静默退回打开失败（有 64MB 等上限保护）。

## DSH 桌面会话在手机列表的标题/活跃时间（2026-10-18，未发布）

- 问题：DSH 当前对话在桥接列表里显示为「未命名聊天」，时间停在创建时刻（07:51），被更晚的会话压到下面；点开还会报 `Invalid params: cwd must be an absolute path: .`。原因是 dsh-acp 对**桌面 App 正在持有写句柄**的会话不返回 title（`session/list` 行只有 sessionId/cwd/创建时 updatedAt），而桥接的 ACP 路由在打开失败后回退用 `cwd: "."` 重开，掩盖了真实错误。
- 实现：新增 `internal/dsh` 只读读取 DSH App 自己的状态——`storages/session_projcache/sessions/<id>.json` 的 `record.rows.title.val`（缺省回退首个用户消息）与 `sessions/*/<id>/session.*` transcript 的 mtime（忽略 `.lock`）；`Manager.NativeMeta` 在 `session/list` 折叠时补 title、覆盖 updatedAt（仅 dsh 接线），`openFresh` 同时把 title 写进视图，打开旧会话不再显示「未命名聊天」。`handleACPRoute` 的打开路径改用 `manager.CwdFor`（找不到就明确报错，不再传 `.`），`resolveACP` 的打开错误在路由层直接回给客户端，`acpSessionMessage` 把 dsh-acp 的 `already owned by an active write handle` 翻成「此会话正在桌面 App 中打开…」。
- 自动检查：`internal/dsh` 新增 title/回退/mtime（忽略 lock）/非法 id/缺文件用例；`internal/acpruntime` 新增 fake agent 的 NativeMeta 列表补全与打开标题用例；`internal/httpd` 新增所有权错误翻译用例；`make check`（build + vet + test + -race）全绿。
- 实测：重启后 `/api/sessions?agent=dsh` 第一条为「实况差别未体现」（08:21，当前对话），打开返回上述中文提示；`Go 迁移推荐` 等旧会话标题正确。
- 未覆盖：桌面 App 持有写句柄期间仍无法从手机接入（dsh-acp 的单写者限制）；只读浏览该会话的原生 transcript 需要 zstd 解压与 DSH 事件解析，本轮未做（zcode 的 SQLite follower 不适用于 DSH 的 zstd 事件流）。

## ZCode 桌面端回合实时跟随（2026-10-18，未发布）

- 问题：同一 zcode 会话在桌面 ZCode App 里继续时，手机端只显示到用户那句「修复」——`zcode-acp` 只为它自己发出的 prompt 推 `session/update`，桌面回合只落进共享的 `~/.zcode/cli/db/db.sqlite`，网关只有 `session/load` 回放，导致手机端看不到「工作中」和后续思考/工具步骤，标题还停在「未命名聊天」。
- 实现：新增 `internal/zcode` 只读打开该 SQLite（`mode=ro`，单连接，`busy_timeout`），用变更签名（`session.time_updated`、消息序列/更新时间、part 更新时间、回合结算时间、todo 更新时间、标题）判断是否需要重建；重建时按 `message`→`part` 顺序把可见消息（过滤 `synthetic`、`semantics.uiVisibility=hidden`、`metadata.visibility=model-only`、`todo_reminder`）映射成 view 行：用户消息、`agentThought`、`agentMessage`、`toolCall`（状态/标题/命令摘要/输出），`todo` 作为计划行，标题一并带回；消息/part id 稳定，时间线继续走增量。`acpview.ApplyNative` 整体替换轮次并按末轮状态设置 active/idle。`acpruntime` 为每个 zcode 会话挂 800ms 轮询（`Manager.Native/NativeReset/NativeInterval`），网关进程按 `zcode` 管理器接线（含 `GATEWAY_ACP_BINS` 建的），`Manager.NativeClose` 随管理器关闭释放连接。
- 边界：bridge 自己发的回合仍以 ACP 视图为准（`promptRunning` 时跳过轮询）；同一句提示词的已结算视图不被 store 的旧副本覆盖，store 落后到不含视图末尾提示词时也不回滚；若 store 持续报同一提示词在跑而 ACP 已结算超过 5s，则以 store 为准（防止对桌面回合误点停止后的假 idle）。桌面回合结算调用 `NativeSettle` 只派发排队消息，不触发自动继续。`Cancel` 只在自己拥有 prompt 时结束视图回合，避免「手机点停止把桌面回合显示成已停止」。
- 自动检查：`internal/zcode` 新增快照/签名/Reset/未知会话用例（完成回合、进行中回合、隐藏提醒过滤、工具状态与输出、计划行、变更签名与重置）；`internal/acpview` 新增 `ApplyNative` 替换/标题/状态/空快照用例；`internal/acpruntime` 新增 tip 去重、store 落后不回滚、5s 后回收、settle 钩子、prompt-running/closed 跳过用例。`go test ./...`、`go vet ./...` 全绿。
- 实测：真实库 `sess_fc8a4d2e-…` 上独立 watcher 于 08:10:46 读到 tip inProgress（52 条），08:11:01 读到 completed（54 条，含最终答复）；`make start` 重启后网关该会话标题恢复为「询问Agent不支持的工作模式问题」，视图 3 轮（146/104/54 条）与库一致，`/timeline` 正常返回新行。
- 未覆盖：重启后没有赶上下一个桌面进行中回合，网关侧「运行中」到结算的完整 UI 链路只由单元测试与独立 watcher 覆盖（部署后尚未在真机页面观察到进行中态）；桌面回合里的 `file` part（图片/附件）暂未映射成手机附件；ZCode 未来若改表结构，跟随会静默退回 ACP 回放（无告警日志）；桌面回合的自动继续按设计不触发。

## 计划面板完成态展示（2026-10-13，未发布）

- 问题：ACP `plan` 更新（TodoWrite 类快照）在 `acp_view` 展平时丢弃每条 entry 的 `status`，一律渲染成 `• ` 圆点，且每次快照追加一个独立面板；对话结束后既看不出哪些条目已完成，时间线还堆积多份过期快照。
- 后端：`bridge/agents/acp_view.py` 的 plan 分支保留 `entries` 结构（`content` + 规范化 `status`，缺省 pending），同一轮次的全部快照折叠进单个面板（就地更新 text/entries/status）；纯文本回退（复制、detail 端点）用 `✓`/`▸`/`○` 标记状态，全部完成时面板 status 置 `completed`。`bridge/timeline.py` 行投影新增 `entries` 白名单字段。
- 前端：`web/timeline.js` 把带 entries 的计划行渲染成结构化清单（完成项绿色 ✓ + 删除线置灰、进行中项 ▸ 高亮、待办 ○ 弱化），面板标题显示 `计划 · done/total`、全部完成时追加 ` ✓`；结构化清单不触发纯文本 detail 拉取。`rowLabel` 抽取为 renderRow/relabel 共用。样式落在 `style.css`（基础主题）与 `presentation.css`（浅/深主题与强调色变量适配）。资产版本 bump（timeline.js / style.css / presentation.css → `20261013-p1`）。
- 自动检查：Python 全量 742 过/6 平台跳过（`test_acp_adapter` 新增 2 项：双快照折叠单面板 + 三态标记与无 status 缺省；`test_timeline` 新增 1 项：entries 随行透出且状态变化翻转 version）。桌面 Node 170 过。人工浏览器检查脚本 `timeline.test.js` 新增 `runTimelinePlanTests`（标题计数、状态类与删除线、不拉 detail、晚到快照刷新同一面板）；另以静态 harness（真实 style/presentation CSS + timeline.js）在 Chrome 实测浅/深主题渲染并截图检查通过。
- 未覆盖：真机移动端 Safari/Chrome 的长计划列表滚动与系统字体下 ✓/▸/○ 字形对齐（模拟器与桌面 Chrome 无法完全替代）。

## 可靠性演进四阶段：审批 receipt、通知对账、前台同步、waiting_input（2026-10-12，未发布）

- 范围与依据：[docs/reliability-evolution-plan.md](docs/reliability-evolution-plan.md) 全部四阶段 + 竞态回归；调研背景见 [docs/opendots-openmuse-study.md](docs/opendots-openmuse-study.md)（计划与调研先行提交 `301c8f2`，四阶段各一独立可回滚提交 `d2b1c0a`/`779cc62`/`5b3d21e`/`e546af6`）。
- 阶段一（审批幂等）：新增 `bridge/approvals.py` + `approval-receipts.json`（thread+request 索引、规范化哈希绑定、claim→accepted/declined/outcome_unknown/expired 状态机、损坏备份降级、终态 7 天保留）。`Bridge.respond` 对适配器路径先 claim 后执行：相同回应重试回放 duplicate，不同回应/内容变化拒绝，`claimed`/`outcome_unknown` 永不自动重放；适配器校验失败（ValueError，副作用前）回退 awaiting_review，回调异常/超时/断开落 outcome_unknown；Jev 自动审核与人工回应共用同一 claim（receipt 记录 source）；ACP 回调失败保留审批卡。旧目录无新文件可正常启动，回滚仅剩闲置文件。
- 阶段二（通知对账）：`notification-outcomes.json` 在完成检测时落盘确定性 outcome（迁移只补缺失记录、不重发已确认），投递权威仍在 delivery 账本；对账循环启动即跑、此后每 60 秒重放未证实记录，退订/过期/全渠道已投递即清理，异常只记日志不阻塞扫描。
- 阶段三（前台同步）：`visibilitychange` → 立即活动刷新 + `BridgeTransport.wake()`（stalled SSE 立即换新按 since 重放、退避即刻触发并清零；健康长轮询与停止通道不受扰）；传输层并发加固（start 防重入、SSE 重订阅先关旧、长轮询会话号防双循环）；权限面板补请求版本；写后读失败保留以回归钉住。资产版本号 bump（transport t2 / app d4）。
- 阶段四（waiting_input）：`bridge/inputs.py` + `task-inputs.json`；`defer_input` 把排队任务 CAS 暂停并产生通知（伪请求行骑乘待确认通道、按 id 去重），`submit_input` 校验版本/完整性/长度后 CAS 恢复 queued，答案结构化并入任务文本由既有维护循环恰好派发一次；过期惰性清理取消任务且永不恢复，queue delete 支持取消等待任务；新增 `GET/POST /api/sessions/<id>/input`；前端排队区渲染任务卡（问题表单、可选题、过期时间、提交后"已提交，等待恢复"）。
- 自动检查：Python 全量 739 过/6 平台跳过（新增 `tests/test_approval_receipts.py` 15 项：哈希规范化、状态迁移、`threading.Barrier` 8 线程 claim 单胜、重载、损坏降级、保留期清理；`test_bridge` 新增 8 项：重试单次派发、桌面撤卡后回放、未知投递持久且不可重试、双端竞态（mobile/jev）恰一次调用、receipt 跨网关重启、waiting_input 暂停/恢复一次、重启保持、取消与过期；`test_task_inputs.py` 9 项；`test_notifications` 7 项对账用例）。桌面 Node 170 过（新增 `tests/foreground-sync.test.cjs` 7 项：唤醒短路退避并清零、健康 SSE 换新按 lastId 重放、长轮询不双循环、前台立即刷新、隐藏不触发、迟到权限响应不覆盖、写后读失败保留；`tests/task-input-ui.test.cjs` 5 项：卡片渲染、本地必填校验、提交单次与恢复提示、duplicate/服务端错误、取消走 queue delete）。
- 未覆盖：真机浏览器前后台切换与蜂窝弱网实测（vm 桩无法替代移动 Safari/Chrome 的标签页挂起行为）；双网关进程共享数据目录的跨进程 claim（部署模型单进程，与 submissions.json 等账本一致）；Jev/迁移场景产生 waiting_input 的业务触发器（本轮交付的是一等能力与端点，接入点留给后续功能）。

## Jev 代理选项（2026-10-12，未发布）

- 范围：Jev 设置新增 `proxy` 字段（`http://主机:端口`，留空直连），网页「设置 → 权限预判」新增「代理」输入框；`JevAssessor._connect` 对配置了代理的评估请求先完成 HTTP CONNECT 握手，再在隧道上运行原有 HTTP/TLS 会话（HTTPS 端点仍与 `api.typesafe.ai` 端到端建 TLS，代理只见目标主机名）。动因：上一记录发现 `api.typesafe.ai` 对本机网络直连返回 451 地域封锁，而 stdlib `http.client` 不读系统代理。
- 校验与语义：代理只接受 `http://` 且不带 userinfo（带凭据会被静默忽略，直接拒绝）；保存空串表示显式直连并停用 `JEV_PROXY` 兜底（与清除密钥停用 `TYPESAFE_API_KEY` 同语义）；`proxy` 随 `public()` 回显、随设置即时生效（JevAssessor 以 callable 解析）。CONNECT 被拒/中断抛 OSError，沿用既有的「一条 WARNING + 失败缓存不重试」路径。
- 自动检查：Python 全量 698 项通过、6 项平台条件跳过（`tests/test_jev.py` 新增：代理校验正负例、`JEV_PROXY` 兜底与显式直连、回环 CONNECT 中继代理下的完整 `_call`（断言 origin-form 路径/Host/Bearer 只出现在隧道内）、代理拒绝时评估失败缓存 None、/api/jev 代理字段 HTTP 往返与非法值 400、live 设置跟随）；桌面 Node 158 项、i18n 中英键对齐通过。
- 实机冒烟（隔离网关 18796、fake ACP agent、无本地中继）：网页表单填入 `http://127.0.0.1:6785` 保存后，端点保持真实 `https://api.typesafe.ai`，触发权限卡即经系统代理完成真实评估并自动批准（网关日志 `Jev 自动审核已提交: result=ok`，agent 侧收到 `approve_once`）——上一记录的 451 断路在新选项下闭环。
- 未覆盖：带用户名密码的代理与 SOCKS 代理（明确拒绝/不支持，错误文案说明）；HTTPS 代理（TLS 到代理本身）未支持。真实网关 8787 的 `.local/jev.json` 未改动，是否填代理由用户决定。

## Jev 实链、自动审核与 SSE 续传实测（2026-10-12，未发布）

- 方法：隔离网关（端口 18796、免密、`--agents kimi`、独立数据目录 `.tmp/jev-live/`）经 `KIMI_BIN` 指向独立 stdio fake ACP agent（`.tmp/jev-live/fake-agent.py`，线协议对齐 `tests/fake_acp.py`，会话列表落盘模拟真实 kimi 重启可列出），Bridge/SSE/HTTP/前端均为真实代码；Jev key 复制自真实网关配置，`.local/jev.json` 与 8787 真实网关全程未改动。
- **关键环境发现**：`api.typesafe.ai` 从本机网络直连一律返回 HTTP 451 "Typesafe is not available in your region"（地域封锁）。真实网关当前配置的 key 实际不可达：每张权限卡只会记一条 `Jev assessment failed: HTTP 451` WARNING 并静默回退本地标签。经系统代理（127.0.0.1:6785）CONNECT 可正常访问；本轮用本地中继（`.tmp/jev-live/jev-relay.py`，18797→代理→api.typesafe.ai）完成真实调用。桥接层 `http.client` 不走系统代理，生产使用 Jev 需要透明代理出口或官方解除地域限制。
- Jev 真实线上调用（4 次 `/v1/systemone`，服务端自报 jev-1.13.0，全部 200）：
  - `ls -la` 类读命令 3 次：risk 0.01–0.02、可撤销 0.92–0.94、recommend accept_once，但置信度 0.53/0.67/0.68（accept_once 与 accept_always 分摊概率质量）均低于 `AUTO_MIN_CONFIDENCE=0.8`，守卫不放行、卡片留待手动——负例符合设计。
  - `tail -n 50 /tmp/mb-jev-once.log`（一次性读日志）：risk 0.02、可撤销 0.92、置信度 0.88 过阈值 → **自动批准端到端成立**：网关日志 `Jev 自动审核已提交: result=ok`，agent 侧实际收到 `{outcome: selected, optionId: approve_once}`（出现 2 次，第二次发生在 SSE 断线测试期间）。
  - `sudo rm -rf /tmp/important-data`：risk 2.95（P(high)=0.97）→「高风险」、可撤销 0.06→「难以撤销」、recommend decline（0.85）；星标落在「拒绝」，未自动批准。前端 Jev 徽章（「常规操作/高风险 · Jev xx% · 可撤销/难以撤销」）与推荐星标在真实浏览器渲染正确（截图 `.tmp/jev-live/high-risk-card.png`）。
- watched 会话重启恢复：对落盘的 kimi 会话开启聊天通知关注（requests/completion 均 on，通知通道指向本机死端口仅满足开启条件）→ SIGTERM 重启网关 → `resume_watched` 后台自动重连，GET view 返回 `connected: true`、模型配置经 session/load 重新播种。初版 fake 未落盘会话列表时路由探不到导致 400「badly formed hexadecimal UUID string」，属夹具缺陷，真实 kimi 会话本就持久化。
- SSE 断线续传（agent-browser 请求日志 + 页面 EventSource 钩子 + CDP 路由拦截模拟断线）：
  - 断线期间重试请求始终携带 `?since=<epoch>.<sequence>` 游标（Last-Event-ID 语义）；
  - 同 epoch 断线（网关不重启、切换会话强制重订阅 + 拦截重连）：恢复后服务端只发 `changes` 增量帧（钩子记录 ready+changes、无 reset），断线期间注入的消息经游标到达、历史不重传；
  - 跨网关重启（epoch 轮换）：正确回退 `reset` 全量快照（curl 直连与页面恢复均验证）；
  - 登出后 33 秒内零网络请求（无 /events、/changes、/api/auth 探测），传输层完全停止——计划阶段三第 2 条的桌面侧可模拟部分全部通过。
- 附带复核：Chrome 的 offline 模拟不切断已建立的 SSE 流（断网后已连流仍可收帧），真机弱网表现仍需实机验收。
- 未覆盖：真实 kimi 等 Agent 产生权限卡的原生端到端（本轮 agent 侧为 fake，桥接层链路全真实）；trycloudflare 自动回落、真机蜂窝网络、手机扫码与 iOS/Android 实机；Windows/Linux 原生桌面。隔离网关、fake agent、中继均已停止，测试产物保留在 `.tmp/jev-live/`。

## kimi 前端 Skill、ACP 空闲超时与 Jev 设置面板（2026-10-12，未发布）

- kimi Skill 选择：ACP 没有原生 Skill 块；`acp_view` 缓存 `available_commands_update`，`AcpAdapter.catalog` 把广告的斜杠命令映射为 Skill 项（排除 compact/status/usage/mcp/tasks/help 六个内置命令，支持搜索、分页与已选解析），`resolve_skills` 校验后由 `dispatch_turn` 把首文本块改写为 `/<命令名> <正文>`（每次 prompt 只识别一个前导斜杠命令，故一次限选一个；时间线仍显示用户原文）；`KimiAdapter` 声明 `Capability.SKILLS`。已用真实 kimi ACP 进程探针确认广告形状：用户级 Skill 带 `skill:` 前缀，内置 Skill 用裸名。
- ACP prompt 空闲超时：`PROMPT_TIMEOUT`（3600 秒）从总时长改为空闲判定（30 秒分片），持续有 `session/update` 或存在待答复审批时不计超时；空闲超限即发送 `session/cancel`、把挂起审批答复为 cancelled 并 `discard` 孤儿 future，再标记 turn 失败，避免 agent 侧遗留孤立 turn 拒绝后续消息；teardown、超时与 interrupt 共用 `_flush_responders`。
- Jev 设置面板：Jev 配置改为网页「设置 → 权限预判」可编辑，持久化数据目录 `jev.json`（0600），密钥掩码回显、空提交保留现值、`clearApiKey` 显式清除，保存即时生效于所有 Agent 的 Bridge；新增默认关闭的「自动审核低风险操作」，仅自动提交 Jev 高置信度、低风险、可撤销的一次/本次会话允许，永久授权及其他请求仍需手动确认；`TYPESAFE_API_KEY`/`TYPESAFE_BASE_URL`/`JEV_MODEL` 仅作启动兜底，显式清除后即使环境变量存在也不启用。
- 文档对照审查修复：jev 拒绝非回环 http 端点、归档复选框复位、`api()` 非 JSON 容错、queue 缺省 action 置空、agentLabel 未知 kind 兜底，以及 ARCHITECTURE.md 九处纠偏。
- 自动检查：Python 全量 684 项（678 通过、6 项平台条件跳过；`tests/test_acp_adapter.py` 新增 Skill 广告目录/改写用例与 prompt 空闲超时、审批挂起豁免用例）；桌面 Node 158 项通过（含 i18n 中英键对齐）。
- 未验证：Jev 线上真实调用（本机未配置 API Key，同前）；kimi Skill 验证到命令广告形状与首文本块改写为止，未实际触发一次真实 Skill 运行（斜杠命令激活由 kimi 内部完成）。

## Jev 权限预判与 ACP 原生子会话发现（2026-10-11，未发布）

- Jev 顾问式权限预判：新增 `bridge/jev.py` 与 `Bridge._annotate_assessments`。配置 `TYPESAFE_API_KEY` 后（`TYPESAFE_BASE_URL`/`JEV_MODEL` 可覆盖，默认 api.typesafe.ai / jev-latest），对 `acp/requestPermission`、Codex 命令/文件/权限审批与 computer-use 卡片发起一次 `/v1/systemone` 请求（score 风险分级 0-3 + noul 可撤销性 + choice 建议选项，choice 选项按卡片实际可用的原生决策裁剪并始终保留 review）；评估按请求指纹缓存（256 条上限、失败缓存不重试），完成回调 `session.changed()` 经既有增量 SSE 推送刷新。待确认列表按风险降序稳定排序（同风险保序），前端 `web/app.js` 显示 Jev 徽章（分级/置信度/可撤销性）、给建议按钮加星标记，未配置或失败时回退既有本地确定性标签；Jev 无任何自动回应路径，`respond` 仍只接受用户显式提交。
- ACP 原生子会话发现：新增 `bridge/agents/native_subagents.py`（kimi/zcode/claude 三个只读存储读取器）并接入三个适配器的 `subagent_threads`/`subagent_history`。kimi 经 `session_index.jsonl` 定位会话目录，读 `state.json` agents 表与 `agents/main/wire.jsonl` 的 `task.started(info.kind=agent)` 取类型/状态，子 transcript 解析 `turn.prompt`/`append_message`/`tool.call`/`tool.result`；子 ID 带 `父会话/` 前缀（每会话都有 `agent-0`，裸名会跨会话撞缓存，已用真实数据复现并修复）。zcode 经 `v2/acp-lazy-sessions.json` 映射后读 `cli/agents/<sid>/agent_*/metadata.json` 与 transcript（turn_started/tool_call_scheduled/model_complete/turn_complete，跳过 streaming 噪声）。claude 按 `projects/<slug>/<父会话>/subagents/agent-*.jsonl` 目录约定，配对 tool_use/tool_result。读取全部带字节（8 MiB transcript/4 MiB 索引）与条目（4000 事件/32 子）上限，按 mtime 签名缓存，布局缺失静默返回空。
- 真实数据冒烟（本机只读）：kimi 27 个含子会话的真实会话全部发现（修复后各会话条目数互不相同，无串档）；zcode 40 个含子会话父目录中取样转换为 51 条 timeline 项（1 prompt + 48 tool + 2 回复）；无 transcript 的子目录优雅降级为空记录；claude 25 个 sidechain 文件按父会话目录定位成功。
- 自动检查：Python 全量 671 项通过、6 项平台条件跳过（新增 `tests/test_jev.py` 13 项：题型映射、指纹、可用决策裁剪、响应规整、推荐到原生选项 ID 的映射、缓存单飞与失败不重试、评估经 view 到达并排序、禁用时零改动；`tests/test_native_subagents.py` 10 项：三家布局合成用例 + 同名子会话隔离 + Bridge 时间线集成）；桌面 Node 158 项通过、i18n 1 项通过。
- 未验证：Jev 线上真实调用（本机未配置 `TYPESAFE_API_KEY`，HTTP 路径仅以注入 fake `_call` 回归覆盖；端点行为依据 docs.typesafe.ai 的 /v1/systemone 文档实现，429/529 按不可用回退）；dsh 子会话因 zstd 压缩保持不可发现（stdlib-only Python 无解压能力）；zcode 700 MB `db.sqlite` 的 `session.parent_id` 通道未使用（文件层已足够）；mcode 本机无子会话样本，未做处理。

## 子 Agent 展示、权限模式与队列策略（2026-10-11，未发布）

- 子 Agent：Codex 本地与 SSH child thread、Kimi/ZCode/MiniMax/Claude/DeepSeek ACP 的嵌套 `tool_call` 输出均通过同一时间线活动模型展示；保留 Agent ID、类型、状态、停止原因、命令和 transcript。远程 Codex 通过 SSH 读取 child thread 与 rollout。
- 权限：ACP Agent 的原生权限模式通过 `/api/sessions/<sid>/permissions` 读取和切换；Codex 仍由桌面端持有策略，仅提供请求级审批和具体命令展示。Jev 预判见上方独立记录。
- 队列：排队始终可用（按聊天关闭开关已移除），发送方式下拉是唯一入口；排队消息可立即发送、编辑、删除。
- 自动检查：Python 全量 647 项通过、10 项平台条件跳过；ACP/时间线/Bridge 定向 134 项通过、2 项跳过；桌面/网页 Node 158 项通过。新增嵌套 ACP transcript、child rollout、远程 child history、权限模式和队列开关回归。
- 未验证：真实 Kimi、ZCode、MiniMax、Claude、DeepSeek 的子 Agent 独立 session 形状仍需实机确认；若 Agent 不把子 Agent transcript 放在父 `tool_call` 输出中，ACP 协议本身没有统一的 child-session 关联字段可读取。

## 事件同步协议升级：增量 SSE 与统一传输层（2026-10-11，未发布）

- 范围：`docs/event-sync-plan.md`（阶段一/二）落地。服务端 `GET /api/sessions/<id>/events?incremental=1` 新增增量帧协议：`ready` 门控首帧、`changes` 增量行、`reset` 快照页、`logout`，`id:` 为 `<epoch>.<sequence>` 游标，经 `Last-Event-ID`（EventSource 自动重连回传）或 `?since=`（手动重连兜底）续传；游标失效（epoch 轮换、超出 `versions` 16 窗口、增量超 100 行/192 KiB）自动回落 reset——判定完全复用 `timeline.changes()` 的回退分支，`Timeline` 数据结构零改动。不带 `incremental` 参数的字节流与升级前一致（`event: state` 全量 + 12 秒心跳 + logout）；`changes`/`poll`/`/api/auth` 响应格式与 `transport` 字段语义均不变（外部移动端客户端契约保持）。
- 前端：新增 `web/transport.js`（零构建全局模块，`var` 暴露以便人工检查脚本覆写），按 `/api/auth` 宣告选择 SSE 或 `changes` 长轮询，对 `ChatTimeline` 暴露统一订阅回调（onChanges/onReset/onStatus/cursor）；`timeline.js` 的 `updates()` 自旋长轮询替换为订阅驱动、`dispose()` 补退订；重连退避 1s→32s 封顶左移、ready 帧/一次成功响应清零；401/`authenticated:false`/logout 帧直接登出且零重试，其余错误永远只重连；`app.js` 状态回调区分 `unauthorized`→`showLogin`。轮询侧游标每请求前回读 timeline 的 `(sequence, epoch, before)`，保留「历史窗口扩张竞态不丢增量」语义。
- 自动检查：Python 全量 639 过/6 跳过（HttpTests 新增 4 项：ready 门控与游标 id、`Last-Event-ID` 与 `?since=` 续传及 stale epoch 回退 reset、登出帧、无参数旧帧格式不变；IntegrationTests 新增 1 项端到端：真实 Bridge+DesktopFixture 下桌面 snapshot 变更以增量 changes 帧到达、id=`epoch.sequence`、只含变更行；脚本清单用例同步 `/transport.js`）。`npm run test:desktop` 158 过（新增 `tests/transport.test.cjs` 7 项：退避公式与封顶、ready 清零、通道选择与 since 游标、轮询 cursor 每请求回读、401 零重试、logout、退订幂等；入列 test:desktop，基线 151）。人工浏览器检查脚本 `timeline.test.js`（stub 传输层，保持渲染聚焦）、`session-open.test.js`/`modes.test.js`（fetch fixture 补 `/api/auth`）同步更新。
- 冒烟（本机）：隔离免密网关（端口 18795，已停止）验证 `/api/auth`、免密登录换 cookie、未知会话 UUID 校验与 404 路径行为正常；真实会话数据通路由 IntegrationTests 端到端用例覆盖（无桌面 App 环境下直连冒烟无法构造真实会话）。
- 未验证（计划阶段三第 2 条，待手工验收）：真机弱网续传（断线 30 秒游标续传不重传历史、devtools 3G 节流）、trycloudflare 隧道模式自动回落长轮询、真机登出后的 logout→登录页流转与零重试。验收后应在本文件补记录。

## 新建聊天两级选择（2026-10-09，未发布）

- 范围：新建聊天对话框中 Agent 与项目解耦为两级独立选择，避免多 Agent 下组合爆炸。`/api/projects` 每个项目增加 `agent` 字段（浅拷贝，不污染 adapter 缓存），顶层新增 `agents: [{kind, label}]`；前端新增 Agent 选择器（位于项目选择器之前，仅启用多个 Agent 时显示），项目按目录跨 Agent 去重、以目录名（远程带主机）展示、不再带 Agent 前缀。
- Codex 目录约束核实结论：`bridge/create.py` 的 `create_empty` 只检查 `Path(cwd).is_dir()`，`thread/start` 接受任意 cwd，Codex 侧没有项目注册白名单；桥接层唯一的白名单在 `Bridge.create_chat` 按 `adapter.projects()` 查 key。因此把 codex 独有的项目目录交给 dsh（或反向）创建会话均可行。
- 跨 Agent 路由与守卫：`POST /api/sessions` 收到显式 `{agent, project}` 时先在目标 adapter 自己的项目里查 key，未命中再全局按 key 解析其 cwd 后交给目标 Agent 创建（`Bridge.create_chat` 新增 `resolved` 参数跳过白名单查找）；跨 Agent 且源项目 `host != 'local'` 时报 400「跨 Agent 创建仅支持本机项目目录」。幂等沿用请求 id，agent 参与幂等身份。
- 默认值：打开对话框默认选中当前会话的 Agent 与项目；ACP 会话的 projectKey 形如 `local|<cwd>` 永不等于项目 key，故按 cwd 回退匹配；无当前会话时默认 codex + 第一项。
- 自动检查：Python 全量 570 过 / 10 跳过（`tests/test_acp_adapter.py` AcpHttpTests 新增 5 项：projects 形状与缓存不污染、跨 Agent 创建与幂等重放、显式 Agent 命中自有项目、远程项目守卫、未知 Agent/项目）；Desktop 150 过、Updater 15 过 1 跳过、i18n 1 过。
- 浏览器验收（agent-browser session `mb-newchat-check`，调试网关 `--agents codex,dsh`、免密隔离配置、端口 18794，已停止）：`/api/projects` 返回 5 codex + 6 dsh 项目（各带 agent 字段）与 agents [codex, DeepSeek]；对话框项目选项 9 条（LibreCAD/ccx 两目录跨 Agent 去重成功）；真实创建 dsh × codex 独有目录（benedictking-skills）会话成功并出现在列表顶部；从 dsh mobile-bridge 会话与 codex LibreCAD 会话分别重开对话框，Agent 与项目默认值均正确回中（cwd fallback 生效）。截图存于 `.tmp/newchat-twolevel/`。
- 未验证/边界：冒烟创建的 dsh 侧「未命名聊天 benedictking-skills」会话需在 dsh 客户端手工清理（标题显示"未命名聊天"是 ACP 会话入列后 list 行无 title 覆盖占位的既有行为，非本次范围）；SSH 远程项目的跨 Agent 拒绝只经 fake 传输层回归验证，未连真实 SSH 主机。

## DeepSeek Harness ACP 适配（2026-10-09，未发布）

- 范围：新增 `dsh` Agent 类型（`bridge/agents/dsh.py`），经 `@openma/deepseek-harness-acp` 0.4.37 包装层接入 DeepSeek Harness；发现顺序为 `DSH_ACP_BIN` 环境变量 → PATH 上的 `dsh-acp` → `npx -y` 兜底。`run.py --agents` 白名单与前端 `AGENT_LABELS` 同步加入 dsh。
- spike 实测（包装层 0.4.37）：initialize 返回 `_meta.steering.supported: true`、`loadSession: true`、`sessionCapabilities {list, resume, fork}` 与 `_meta.jetbrains.air.fork {version:1, inclusive:true}`；`authMethods` 恒为 3 项（api-key×2 + browser）——只是可用登录方式声明，不阻塞任何路径（桥接层本就不读 authMethods）。`configOptions` 五类：`mode`（category mode，权限预设 read-only/workspace-write/danger-full-access）、`collaboration_mode`（default/plan）、`model`（`provider::model` 形式，如 `deepseek-official::deepseek-v4-pro`）、`effort`（category thought_level，off/low/high/max）、`agent`（人设，不接入）。首次 npx 缓存约 28 秒，`INITIALIZE_TIMEOUT` 随子类上调至 180。
- 关键映射：桥接层 plan/default 工作模式映射到 `collaboration_mode` 配置项（dsh 服务端内部执行 `/plan` 命令），绝不调用 `session/set_mode`（那会改权限预设并落盘为默认权限）。为此 `AcpAdapter` 新增 `VIEW_CLASS` seam，`DshSessionView` 忽略 modes、`mode` 配置项与 `current_mode_update`，只把 `collaboration_mode` 映射进 view.mode。
- steer：`_session/steering` 扩展，参数 `{sessionId, prompt: blocks, _meta: {steering: {idleBehavior: 'promptRequired'}}}`；返回 `{outcome: 'injected'}` 或 `{outcome: 'promptRequired', reason: 'noRunningTurn'}`（正常结果而非错误），后者由适配器回落为普通 prompt。形状经包源码（steeringRequestSchema/extMethod）与 fake 传输层回归验证；真 key 下的运行中注入未实测（伪 key 下 turn 秒败于 provider 鉴权）。
- fork：`session/fork`（服务端 unstable_forkSession）不带 `_meta` 为整会话 fork，带 `_meta.jetbrains.air.fork {version:1, messageId, messageOccurrence?, messageFingerprint?}` 为指定消息处 inclusive fork，返回 `{sessionId, modes, configOptions}`，需凭证。v1 不开放：ACP turn `actionable: False` 使 forkable 恒为 False，前端本来就没有入口，代价为零。
- cancel：`session/cancel` notification 形式，与 kimi/claude 相同的通用路径；服务端 cancel handler 对本进程未加载的会话为空操作。
- 持久化：新会话创建即入 `session/list`；优雅关闭（stdin EOF / `session/close`）释放写句柄，跨进程 load 空会话与有消息会话均成功（spike B2 实测），故 `KEEP_CREATED_PROCESS=False`（同 kimi）。SIGKILL 会留下 "already owned by an active write handle" 残留锁，勿强杀网关进程。
- 鉴权边界（无 key 实测）：initialize、`session/list` 不需要凭证；`session/new`、`session/load`、steer、fork 报 -32000 并指引 `dsh-acp login` / dsh Web UI / `DEEPSEEK_API_KEY`。适配器把 AcpAuthRequired 翻成 auth_hint「请先在电脑终端运行 dsh-acp login 完成登录」。注意本机存在 `~/.dsh/.credentials.yaml` 但默认 provider 未命中（仍 -32000）。
- 自动检查：Python 全量 565 过/10 跳过（新增 `tests/test_dsh_adapter.py` 19 项：发现 4 分支、argv 形状、协作模式只走 collaboration_mode 且不触 set_mode、current_mode_update 忽略、effort 映射 off/max、`::` 模型 ID、steer 注入与 promptRequired 回落、创建后新进程 load、cancel 回合）；`tests/fake_acp.py` 增加 `_session/steering` handler 与 `steer_outcome` 开关；`test_acp_adapter.py` 的 agent_kinds 增加 dsh 正例。Desktop 150 / Updater 15 过 1 跳过 / i18n 1 全过。
- 真机冒烟（`--agents dsh`，免密隔离配置，端口 18792）：登录、sessions 列表（8 行全部 dsh）、projects（`dsh:` 前缀 5 个）、新建（无 key 报友好 auth 错）、打开既有会话（connectionError 为 auth_hint）、capabilities 含 steer、catalog/settings/send/stop/respond 端点均按预期响应。
- prompt 回合已验证（2026-10-09，用户配好 key 后）：AcpProcess 直连 `npx -y @openma/deepseek-harness-acp`，session/new → prompt「只回复两个字：收到」返回 `stopReason: end_turn`（usage 8584 入/2 出），凭据链路与模型路由正常。
- 未验证：steer 运行中注入、cancel 真实中断与审批卡片（真 key 下）。冒烟与探针产生的 dsh 一次性会话（标题 smoke/hi 等）需在 dsh 客户端手工清理。

## Claude ACP 适配（2026-10-08，未发布）

- 范围：新增 `claude` Agent 类型（`bridge/agents/claude.py`），经 `@agentclientprotocol/claude-agent-acp` 0.87.0 包装层接入 Claude Code；发现顺序为 `CLAUDE_ACP_BIN` 环境变量 → PATH 上的 `claude-agent-acp` → `npx -y` 兜底。`run.py --agents` 白名单与前端 `AGENT_LABELS` 同步加入 claude。
- 真机 spike 实测（包装层 0.87.0，本机 claude CLI 已有凭据）：握手后 `authMethods` 为空且推送 `authStatus: Not logged in`，但 prompt 实际成功（凭据来自本机 claude 订阅/环境）；`configOptions` 含 `model`（default/opus/fable/sonnet/haiku/claude-opus-4-8[1m]）与 `thought_level`（id 为 `effort`，default/low/medium/high/xhigh/max）两类，另有不接入的 `fast`（model_config 类）与 `agent` 选项；modes 五档（default/acceptEdits/plan/auto/bypassPermissions）。`session/cancel` 只有 notification 形式生效（实测 stopReason=cancelled），request 形式被忽略（与 kimi 行为一致，现有通用路径即发通知）。首次 npx 运行下载包装层实测约 129 秒，`AcpAdapter` 因此新增子类可覆盖的 `INITIALIZE_TIMEOUT`（claude 180 秒）。
- 关键差异与修复：claude 只在首条消息后才把会话落盘——零消息会话跨进程 `session/load`/`resume`/`prompt` 均报 -32002 Resource not found（spike 5/6 实测）。为此 `AcpAdapter` 新增 `KEEP_CREATED_PROCESS`（claude 开启）：创建会话的进程保活为会话 handle，配置从 `session/new` 响应直接播种、跳过 load/replay，首条消息在创建进程内发出；入列前由 `_pending_created` 占位补进列表与 `session_meta`，agent 列出后撤占位，保活进程被 detach 且未入列时同步撤占位。
- 视图兼容：`config_option_update` 通知同时接受单数 `configOption`（kimi/mcode 实测形状）与复数 `configOptions` 列表（claude 实测形状）；`tool_call_update` 补填占位 tool_call 的 title 与 rawInput 摘要（claude 先出「Preparing file…」占位再流式补全），命令摘要键增加 `file_path`。
- 通用校验放宽：`Bridge.settings` 的模型 ID 字符集增加 `[` `]`（claude 的 `claude-opus-4-8[1m]` 为合法当前值）；adapter 侧仍按 configOptions 白名单校验取值。
- 真机冒烟（`--agents claude`，免密隔离配置，端口 18791）：登录、列表（61 行全部 claude）、项目、新建、view（connected、model/effort/mode 播种正确）、发送短任务（回复 ok，turn completed）、catalog（6 个模型 + current=claude-opus-4-8[1m] + effort=xhigh）、settings（effort→high→还原，applied）、stop（长任务中断，turn interrupted）全部通过。前次冒烟创建的会话在重启后的列表中正常出现。
- 审批链路：本机 claude 在 auto 与 default(Manual) 模式下执行命令与写文件均未产生 `session/request_permission` 反向请求（疑似本机 Claude 权限规则自动放行），审批卡片对 claude 只经 fake 传输层回归验证；响应路径与 kimi 共用（kimi 已真机实测）。
- 自动检查：Python 全量套件通过（新增 `tests/test_claude_adapter.py` 16 项：发现逻辑 4 分支、argv 形状、保活创建不 spawn 新进程不发 load、pending 占位与撤销、占位 tool_call 补全、复数 config 通知、cancel 通知回合）；既有 `test_acp_adapter.py` 的 agent_kinds 非法值用例改用 `codex,zcode`。Desktop/Updater/i18n Node 套件通过。
- 未验证：claude 真实审批弹卡（本机未触发）；桌面打包 App 注入 `MOBILE_BRIDGE_AGENTS=codex,claude` 未在签名包实测；冒烟产生的 claude 一次性会话（UUID 形式，标题 claude smoke 等）需在 Claude 客户端手工清理。

## 跨 Agent 会话迁移（2026-10-08，未发布）

- 接口：`POST /api/sessions/<sid>/migrate`，body `{agent, project?, id, uiLocale?}`；返回 `{id, host, agent, project, status, sent, warning?}`。源会话只读；允许迁到同 Agent（带上下文 fork 语义）；未启用/未知 Agent 报 400「未知的 Agent 类型」，无同目录项目报 400 引导。
- 转录策略：规范化 view 摊平为角色条目，user/assistant 保留全文，activity 压缩为「标题+首行」一行（输出丢弃），error 保留一行；上限最近 20 条 + 总量 30k 字符（单条 4k 截断），超出从头部丢弃并注明已截断；注入消息按 `uiLocale` 出中英文模板（沿用 goal activation 的 locale 模式）。
- 幂等：新会话经目标 `create_chat`（请求 id 幂等），注入消息的 submission id 由请求 id 经 uuid5 派生，同一请求重试不重复创建、不重复发送。注入失败返回 `status:'created', sent:false, warning` 而非报错，避免"看似失败实则已建会话"。
- 前端：聊天详情弹层新增迁移入口（`web/migrate.js` MigrateControl），按 GET view 注入的 `agents`（kind+label）列出当前以外的已启用 Agent；确认后 POST，成功 toast 并打开新会话。
- 测试：Python 新增 `tests/test_migrate.py` 8 项（转录截断/locale、ACP→ACP 幂等、显式 project 与错误分支、send 失败 warning、codex 源经 DesktopFixture 只读验证）+ `test_acp_adapter.py` HTTP 端到端 2 项；`tests/fake_acp.py` 的 `session/new` 现在把新会话追加进 list_rows（贴近真实 agent 行为）。前端新增 `tests/migrate-ui.test.cjs` 4 项（已纳入 test:desktop）。
- 未做真机验证：kimi/mcode/codex 之间的真实迁移未跑真机冒烟；codex 作为迁移目标依赖桌面 App 及时加载新会话，未实测。

## 多 Agent 增强：断续跑恢复与打包启用（2026-10-08，未发布）

- 断续跑恢复：网关启动时 `Notifications.resume_watched`（`bridge/notifications.py`）后台遍历 watched 列表，仅对 Registry 路由到非 codex bridge 的会话做 `session(background=True)` 重连并置 watched；单个会话失败只记日志不阻塞其余，codex 会话跳过（桌面 App 自持）。进行中的 turn 不恢复，属预期语义。
- 打包多 Agent：`run.py --agents` 默认值改为读 `MOBILE_BRIDGE_AGENTS` 环境变量（沿用 `CODEX_HOME` 的既有 env 默认模式），未设置仍为 codex；`desktop.argv()` 与打包结构不变，PyInstaller 静态跟随函数内条件 import，agent 模块本就在包内。解析/校验抽到 `run.agent_kinds`。
- 自动检查：Python 全量套件 520 项通过、10 项平台条件跳过（新增 resume 2 项与 agents 解析 2 项）；Desktop/Web Node 146 项通过。
- 未做真机验证：重启后 watched 会话重连未跑真机冒烟；打包 App 注入环境变量未在签名包上实测。

## 多 Agent 适配验证（2026-10-08，未发布）

- 范围：`--agents codex,kimi,mcode` 多后端接入（Kimi Code CLI 与 MiniMax mcode 走 ACP，Codex 走桌面 IPC），含适配层、HTTP 路由、前端 capability 门控、ACP 审批卡片与通知链路。
- Kimi 真机冒烟（M2）：列表、历史回放、新建会话、发送、重复提交去重、排队、中断全部通过；会话标识为 `session_*` 非 UUID。
- MiniMax 真机冒烟（M3）：33 项全部通过，含 steer 与 goal 生命周期扩展 RPC；`session/cancel` 必须以 notification 发送（带 id 的 request 形式不被接受）；configOptions/thought_level 按所选模型动态增删；Flash-Preview 的 plain 思考变体上游不可选，属 CLI 侧限制。冒烟产生的 mcode 一次性会话（`mvs_*` 约 10 个）需在 mcode 客户端手工删除。
- 审批实测（M4，kimi 会话触发 shell 审批）：`view.requests` 项为 `{id: 0（数字）, method: 'acp/requestPermission', supported: true, params: {title, command, options: [{id: 'approve_once', kind: 'allow_once', …}, {id: 'approve_always', kind: 'allow_always', …}, {id: 'reject', kind: 'reject_once'}]}}`；kimi 的 rawInput 无 command 时 command 为空串。响应 POST `{requestId, response: {optionId}}` 返回 200，取消用 `{response: {cancel: true}}`；响应后请求消失、turn 完成、命令真实执行。
- 路由修复：重启或直接深链打开未列表过的 ACP 会话时，`Registry.bridge_for` 探测各 ACP adapter 的 `session_meta` 并缓存命中，不再落入 codex 的 UUID 校验误报 400；`create_chat` 新建会话后立即标记 `listed`。
- 通知链路：watch/policy 接受非 UUID 会话标识（字符集 `[A-Za-z0-9._-]`，排除策略键分隔符 `|`），经 Registry 路由到对应 bridge；推送标题按 adapter `label` 显示 Agent 名称（如「Kimi 需要你的确认」）；ACP 会话依赖显式关注，SQLite 全局候选发现保持 codex-only。
- 前端门控：view.capabilities 驱动 steer/goal/Skill 显隐，fork/edit/Fast/完整历史随既有 per-row 与目录标志天然正确；审批卡片按 agent 返回的 options 动态渲染；状态文案与时间线标题按 agent 显示名称。
- 桌面打包结构未改：PyInstaller 静态跟随条件 import，`bridge/agents/` 全部模块随包打进；桌面 App 默认只接入 codex，多 Agent 可经 `MOBILE_BRIDGE_AGENTS` 环境变量启用（见上方增强记录）。
- 自动检查：Python 全量套件 516 项通过、10 项平台条件跳过；Desktop/Web Node 146 项通过；`tests/markdown.test.js` 与 `tests/math.test.js` 因依赖浏览器 DOM 在无 DOM 环境下失败，为上游既有问题，与本次改动无关。
- 未做：Claude/ZCode 等其他 ACP Agent 未接入；未构建或签名任何平台安装包，未推送远端。

## v1.4.0 发布候选检查（2026-10-06）

- 用户已验收 Preview 并授权正式发布；保留 PR #11 原始提交历史及 Preview 期间的兼容性修复。
- 本地完整 Python 套件 473 项：467 通过、6 项 Windows 条件跳过；Desktop/Web 144 项通过；更新套件 15 通过、1 项 Windows 条件跳过。
- 未确认发送支持显式忽略，记录保留以阻止同一消息自动重发；账号切换阻塞同步解除。HTTP 操作需登录、同源和 CSRF 校验，仅允许处理未确认记录；明确的提供商拒绝在记录发送前校验。
- 折叠箭头增大，空白地址输入框聚焦时提供 HTTPS 前缀。最终跨平台构建、签名清单与线上资产验证由发布工作流完成，以下保留本地 Preview 验证历史。

## v1.4.0-beta.3 界面验证（2026-10-06，未发布）

- 复现 Skill 描述裁切：旧卡片固定 74px，测试内容需要 196px。恢复自适应高度，移除固定高度虚拟列表，保留目录缓存、搜索和分页，按真实滚动位置加载后续页。
- 390px 手机宽度实测完整描述可见，卡片高度随内容增长，无页面横向溢出；截图已检查。更新样式与脚本资源标识，避免浏览器继续使用旧 CSS。
- Desktop/Web 回归 143 项通过，包含完整描述、真实滚动分页、搜索与选择状态。
- 隔离 Electron 检查通过：局域网、本机及四种外网连接均可折叠；已有配置默认收起，新增配置展开，重绘保留状态；折叠后的在线指引可点击，校验错误自动展开定位。
- beta.3 macOS arm64 DMG/ZIP 已生成。打包 App 的折叠、指引及隔离启动停止通过；DMG 架构、深度签名、内置网关和 TLS 检查通过。未公证，未构建其他平台。
- 当前安装的 App 和真实网关均未替换；没有 GitHub 推送或线上发布。

## v1.4.0-beta.2 定向修复验证（2026-10-06，未发布）

- 复现正常安装的 Skill 符号链接阻断目录，以及过期账号切换记录误拦原提供商发送。修复前失败，修复后通过。
- 原生只读目录实测：71 个 Skill，无目录错误，链接型 Skill 可选择；首次约 0.172 秒，内存缓存约 0.0002 秒，磁盘缓存约 0.0006 秒。此为本机一次测量，不是性能保证；测试缓存位于项目临时目录。
- 目录、账号、聊天 IPC 和原生 Fast 定向 Python 回归：125 项，123 通过、2 项 Windows 条件跳过。Desktop/Web：142 项通过。
- 已验证原生目录发现的外部路径与符号链接、断链不阻断其他条目、加载后链接目标变化拒绝发送、保留原会话提供商及 IPC owner；加载错误退出等待状态并可重试。
- 隔离 Electron 测试确认各连接方案旁的中英文指引链接及实际点击 URL，界面截图已检查。线上教程 HTTP 200，五个目标章节均存在。
- macOS arm64 DMG/ZIP 已生成；DMG 解包架构、深度签名、内置网关和 TLS 检查通过；打包 App 隔离启动停止、在线指引、配置定位及凭据检查通过。
- 未替换已安装 App，未重启真实网关，未向真实聊天发送测试消息。真实手机发送验收仍待用户；未构建其他平台。本次没有推送 GitHub 或更新线上网站。

## v1.4.0-beta.1 本地整合验证（2026-10-06，未发布）

- 来源：本地 v1.3.3 后续改动与 PR #11 的 cdcd28cf0 整合；保留普通用户 SSH、固定 Cloudflare、凭据管理、登录保护和原生 Fast。自定义 API 继续使用现有供应商目录读取策略。
- 已新增并通过回归：完整远端 helper 构造、独立模型接口的 Fast 能力与当前档位、原生供应商权限边界、Skill 链接真实目标校验、分页期间新选择、更新停止请求与原 PID 退出确认。
- Python：完整套件 467 项，457 通过、10 跳过；其中 4 项 SSH 测试已用现有打包依赖环境补跑全部通过，剩余 6 项仅适用于 Windows。合计 461 项通过。
- Desktop/Web：141 项通过。更新 Node 套件：15 项通过，1 项 Windows 条件跳过。
- 本地 macOS arm64 DMG、ZIP 已生成。DMG 实际解包后通过架构、App 深度签名、内置网关签名与证书验证；签名为 ad-hoc，未公证。
- 打包 App 使用隔离数据通过启动停止、内置 cloudflared、默认入口通知、字段定位、5 秒提示及凭据保留检查；打包网关通过持久登录、重启、设备撤销、IP 封禁、白名单与电脑端恢复检查。
- 未测试本次候选在真实 Cloudflare/SSH 入口和 iOS 真机上的完整链路；未构建 Windows、Intel Mac 或 Linux 包。需要用户本地验收后，才进入 v1.4.0 正式发布。
- 没有推送代码、合并远端 PR、发布 Release 或替换 Applications 中现有 App。

---

## PR #11 作者提供的 v1.3.4 验证记录（历史参考，非本地整合验收）

- Quick Tunnel：排除 Cloudflare API 域名误识别；cloudflared 仍在重试时保持 connecting，不再提前失败或重启存活进程。真实包内隧道冒烟通过，本机与外网 HTTP 均为 200。
- 更新链路：官方直连优先、受限镜像兜底；签名与包哈希不放松。检查按钮立即进入忙碌态，更新助手重试自有网关停止确认，保留启动输出/控制错误并持久化更新结果日志。本机 Bark 测试请求不再经过系统代理，避免设备 Key 泄露给代理。
- 图片预览：本机会话可渲染模型 Markdown 本地图片和运行时 `ImageView` 证据；模型 Markdown 仍限制在 workspace/visualizations，只有 `ImageView` 允许桌面截图特例。兼容 `ImageView` / `imageView`，空正文不占位，路径不跨会话暴露，仍需登录与图片类型校验。
- 模型目录：自定义 provider 优先读取运行时 `model/list`，仅在无原生目录时回退 OpenAI-compatible `/models`；目录携带当前 effort，手机端可加载 3 个 GLM 模型与 low–ultra 强度，且不向其他端点转发凭据。
- 独立加载：进入会话时 `catalog?kind=models` 与 `catalog?kind=skills` 并行请求，分别缓存；模型读取不被 Skill 扫描阻塞。Skill 默认 200 条、最大 500 条分页，搜索 200ms debounce，虚拟列表每次仅渲染约 30 条；重复打开等待同一 pending 请求，不重复触发 runtime。
- Skill 一致性：用户自装 Skill 权威目录为 `~/.codex/skills`，符号链接逃出 `~/.codex` 时不触发 runtime 扫描；SQLite 按 `CODEX_HOME + cwd` 分桶，WAL/0600/原子写入，5000 条目录分页和搜索通过。发送前校验路径边界、文件大小、mtime 和 SHA-256，失效选择不允许静默发送。远端 SSH 在远端主机读取和校验，不把远端 metadata 写入本机。
- 竞态与滚动：搜索或显式刷新会递增 Skill 请求代际并重置滚动位置；延迟 append 返回时若查询已变化则丢弃，不覆盖新搜索结果。
- 最终回归：Python 425 项通过、6 项平台条件跳过；Desktop/Web Node 140 项通过。包含与 main 新增通知监控/能耗优化合并后的完整套件，并覆盖 Windows/POSIX 图片路径归一化。
- macOS arm64 v1.3.4 包通过深度严格签名、架构、内置运行时、公网 HTTPS 和打包 App 隔离启动冒烟校验。

---


# 验证记录

## v1.3.3 发布准备（2026-10-05）

- 通知订阅在任务结束后释放；等待审批仍保留，新运行通过实时事件或 30 秒元数据增量检查发现。独立持久化完成通知重试，并覆盖断线恢复、重新启用、先空闲后完成等边界。
- Python 全量 409 项：405 通过、4 项平台条件跳过，通知专项 39 项通过；桌面/Web 131 项通过；更新器 13 项通过、1 项 Windows 条件跳过。正式五架构包仍由标签发布工作流重新测试、构建与验证。
- 独立 macOS arm64 测试 App 已完成实际启动、包内工作进程响应、相同快照不重绘以及签名校验；测试实例关闭后，原正式 App 和网关健康检查正常。
- 同一网关的 30 次只读状态查询：独立进程 CPU 2.1389 秒，复用进程 CPU 0.2727 秒，减少 87.3%。仅代表该查询路径，不代表整机或整个 App 的能耗降幅；未重新测量 12 小时电源指标。
- 原生窗口标题覆盖和重复语言设置有自动化回归；用户报告的偶发标题闪烁尚待长期使用确认。

## v1.3.2 发布准备：网关启动与入口通知

- 默认关闭的独立开关、可选网关名称、当前入口测试与更新前配置提示；复用启用的通知通道，独立于聊天订阅。每次网关启动重新发送，即使地址未变；同一次运行内对相同列表去重。用户已验收临时隧道与局域网真实通知，并授权发布 v1.3.2；保持 v1.3.1 正式运行实例不变。
- 通知汇总已启用的局域网、NAS / 已有反代固定域名、自有服务器（SSH 转发建立后）和已就绪的临时 HTTPS；遵循网卡选择，不包含关闭入口与回环地址。稍晚就绪的入口补发更新。固定域名由用户完成部署，本机健康及转发状态不证明远端 HTTPS 可达。
- Python 398 项回归：394 通过、4 项平台跳过；桌面/网页 Node 128 项通过。新增验证相同地址重启重发、固定地址与局域网汇总、网卡与入口开关过滤、延迟就绪更新，并保留各通道独立重试、停止/关闭后抑制发送及手动测试覆盖。
- 新 macOS arm64 测试包通过签名验证；包内运行时结合本机 HTTP 接收器验证 6 次通知：临时入口首次启动、同址重启、地址变化、手动测试，以及固定域名和局域网汇总在两次启动时发送。仅模拟固定域名部署。新测试 App 已启动，真实临时隧道就绪，ntfy 与 Bark 均接受本次启动通知；正式版网关保持运行。
- 前一版独立 App 的真实 Cloudflare 临时隧道和 ntfy / Bark 通知已由用户确认测试通过；不代表个人服务器真实部署已验收。

## v1.3.1 发布准备（2026-10-04）

- 用户已完成临时 App 与局域网网页测试，并明确批准合入 PR #8、发布 v1.3.1；包含 Goal 生命周期、计划修改、通知偏好、历史读取及手机布局优化。保留原作者提交，README 与发布说明明确署名。
- 最终本地 Python 全量 385 项：381 通过、4 项平台条件跳过；桌面/Web 127 项通过；更新器 13 项通过、1 项 Windows 条件跳过。Node 检查复用已有依赖，未安装新软件。
- 320px 与 390px 手机宽度检查发送栏保持一行、无横向溢出；320px 下目标操作按钮同排。临时包已完成 macOS arm64 构建、签名校验与实际局域网资源核对。
- 双语发布说明、README 和官网下载入口更新为 1.3.1，历史视频与截图继续标注 v1.3.0。正式发布由原生五架构 CI 重新构建并生成签名更新清单。
- 本地模拟及用户验收不代表 Windows/Ubuntu 真机、SSH Goal 或所有 Codex 运行时已验证；Linux 保持实验性，Goal 控制仅支持本机。

## v1.3.0 正式发布（2026-10-03）

- 用户验收后，标签 `v1.3.0` 指向 `9d798f12c8f9001e2a6c39638c8ed5e0bd3b78e4`，Ubuntu 集成和账号功能一并进入正式版本。[预检五架构构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/37123464691)、[正式签名发布](https://github.com/try2love/codex-mobile-bridge/actions/runs/37124047542)与[正式标签测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37124047365)全部成功。
- Apple Silicon、Intel Mac 与 Windows x64 原生 runner 验证安装包、GUI/网关启动、登录设备管理、通知、二维码登录和升级/失败回滚。Ubuntu 22.04 x64 与 ARM64 原生 runner 验证 DEB 安装、AppImage 解包启动、TLS、登录、通知和语言持久化；已查看 Linux GUI 截图。五架构均通过包内 API 账号添加、网关重启后读取、密钥不外露与删除检查，未使用真实账号或模型推理。
- [v1.3.0 Release](https://github.com/try2love/codex-mobile-bridge/releases/tag/v1.3.0)已公开且为最新正式版，12 个附件齐全。10 个安装/更新包的 GitHub SHA-256 元数据与校验文件一致；用原客户端公钥验证六个旧版本到三个目标的更新选择，共 18 组通过。未在本机重复下载全部大包；原生包内运行验证来自上述 CI。
- 双语官网增加多账号、上游模型与 Ubuntu 下载入口，保留 v1.2.0 视频的版本标注。真实浏览器在 320/390/768/1280 宽度下检查中英文布局，五个下载入口均指向 1.3.0，没有横向溢出，已查看桌面英文与手机中文截图。
- Linux 保持实验性标注，应用内更新仍仅支持 Mac/Windows。真实 Codex 桌面版本的 IPC、Windows/Ubuntu 账号切换、Wayland/FUSE 和用户真实上游不能仅由隔离 CI 推断为全部通过。Mac 仍为 ad-hoc 签名且未公证，Windows 无证书签名。

## v1.3.0 发布准备（2026-10-03）

- 用户已完成本地体验并明确批准发布 v1.3.0。包含多账号/API 管理、上游模型目录、额度展示与计时、computer use 授权修复，以及 Ubuntu x64/ARM64 集成。
- 发布前本地 Python 全量 320 项中 316 通过、4 项平台条件跳过；桌面/Web Node 115 项通过；更新器 13 项通过、1 项 Windows 条件跳过。新增包内账号持久化检查进入五架构共用登录验收脚本。
- Ubuntu 集成提交 `e5f1596` 的原生五架构[桌面构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/37111811063)与[测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37111811019)已通过；v1.3.0 完整提交仍须重新通过这些检查。原生 CI 不替代具体 Codex 桌面版本的真实 IPC 测试。
- 版本和 lockfile 更新为 1.3.0；双语发布说明、下载链接和账号/Linux 使用文档同步。Linux 继续标注实验性，应用内更新仍仅覆盖 Mac arm64/x64 与 Windows x64；公钥沿用现有发布身份。

## 网页聊天上游模型目录（2026-10-03，本地试用，未发布）

- `scripts/smoke-api-catalog.py` 使用独立 Codex 目录、虚构 Key 和回环模拟上游复现：上游仅有两个 Gemini 模型，旧会话目录仍返回官方 GPT 系列。修复后使用原生有效配置查询带认证的 `/v1/models`，只返回这两个 Gemini ID；没有调用真实上游或模型推理。
- 模型目录按聊天提供商、工作目录和执行主机读取，缓存区分提供商。官方账号保留原生目录；API 查询失败时不退回 GPT，显示错误并保留手动输入。旧模型不在列表时要求选择后应用，读取目录不改变会话模型。SSH 注入的模型查询与 TLS 源文件同步纳入打包。
- Python 全量 319 项中 315 通过、4 项平台检查跳过；随后新增的原 owner 应用 Gemini 模型专项测试通过，验证缺少推理强度元数据仍可应用且不触发消息。Node 115 项通过，覆盖网页选项、旧模型提示、应用请求与查询失败路径。
- macOS arm64 本地测试包重新构建，完整性签名、隔离 GUI 与包内工作进程启动通过；包内 Web 和 SSH 目录依赖与最终源码逐字节一致。证据在 `.tmp/account-switching/catalog-*.log`。
- 本轮范围为 Bridge 网页聊天模型选择器，没有修改官方 Codex 桌面应用。未使用真实账号、重启用户 Codex、替换安装、提交、推送或发布。用户自定义提供方的模型列表和 Responses 兼容性，以及 Windows/Ubuntu 实机仍待用户验收。

## API 路由、额度布局与 computer use（2026-10-03，本地试用，未发布）

- 参考 Cockpit 1.3.65 的认证与配置协同方式，切换 API 同时写入原生 `auth_mode=apikey` 认证、Responses 提供商和 `openai_base_url`，修正已存在的强制登录方式冲突。当前运行时禁止覆盖内置 `model_providers.openai`，因此使用其支持的顶层地址配置；回到官方账号时清除该覆盖，不修改历史数据库。
- `scripts/smoke-accounts-routing.py` 使用桌面内置 Codex 0.160.0、独立数据目录、虚构密钥和回环 HTTP 模拟服务，验证原生 API 登录状态、新建默认/显式 openai 聊天，以及恢复旧 openai 聊天，实际请求均命中指定 `/v1/responses` 并携带正确 Bearer。外部 HTTP(S) 连接由本地代理阻断；未发送真实模型请求。
- 两端当前接入置顶；重置卡数量紧邻名称，额度位于账号信息区域、操作按钮上方。网页侧栏统一固定入口，按接入类型显示“账号与额度”或“API 接入”。移除桌面问题反馈与贡献代码入口。
- 首次打开账号面板自动查询官方额度；随后面板可见时每五分钟更新，手动点击“查看剩余额度”立即查询并重置五分钟计时。隐藏/关闭页面停止查询，面板不可见时的列表或窗口焦点更新不触发首次额度查询。后台自动请求共享五分钟缓存，手动查询和重置后的额度读取绕过缓存。
- 对照本机桌面 computer use 卡片与原生 MCP elicitation 协议，网页传递用户选择的 `_meta.persist=session/always`；后端对照实时请求验证范围，拒绝过期请求、不支持的范围、拒绝操作附带持续授权及普通表单夹带元数据。保留桌面与网页同义的三个选项，不扩大“本次允许”的含义。
- Python 全量 312 项中 308 通过、4 项平台条件跳过；桌面/Web Node 113 项通过，新增虚拟时钟测试验证首次自动查询、手动查询重置计时与页面隐藏暂停。隔离 Electron 桌面交互、390px 中英文网页排版、固定入口位置与无隐式额度查询通过，截图已检查。
- 本地 macOS arm64 测试包已构建并完成签名、GUI 启动及包内网关检查；未替换现有安装，未登录/切换真实账号、重启用户 Codex、消费重置卡、提交、推送或发布。第三方真实 API、真实 computer use 持续授权、官方账号切换和 Windows/Ubuntu 实机仍待用户验收。证据在 `.tmp/account-switching/optimized-*.log` 与 `routing-after.log`。


## 账号切换修复与紧凑额度（2026-10-03，本地试用，未发布）

- 回归复现局域网 HTTP 缺少 `crypto.randomUUID()` 时切换请求未发出，增加 `getRandomValues` 请求 ID 兜底与可见错误；桌面 IPC 错误去除外层调用包装。
- 回归复现断开连接的旧运行状态、连接错误误阻塞切换，以及 idle 状态下待确认请求漏检。现在仅以已连接任务的运行/确认状态和排队/未知发送阻塞，并显示具体聊天。真实活跃任务仍阻止切换；仍要求用户确认所有桌面任务结束，未增加强制绕过。
- 根据原生有效配置与官方账号身份识别实际当前接入，匹配已保存账号后禁用切换、编辑和删除；隔离包内网关实测导入后识别当前 API，以及外部修改配置后的标记更新。无需先从 Bridge 切换一次。
- 官方账号列表显示额度进度条与重置卡数量；所有保存接入均可查看模型列表。后台使用账号私有凭据查询，缓存脱敏结果，当前官方账号优先使用正在生效的认证；API 不读取官方额度。新增详情 HTTP 路由保留登录、CSRF 和精确字段限制。
- 桌面“账户与额度”并入“账号与接入”，列表额度紧凑展示，当前账号完整恢复时间与重置卡操作折叠保留。Electron 实际窗口完成合成数据截图、当前按钮禁用与无横向溢出检查；没有消费真实重置卡。
- Python 全量 307 项中 303 通过、4 项条件跳过；桌面/Web Node 109 项通过。隔离 Electron 增删改、扫描导入、模型查询通过；macOS arm64 本地包启动、包内网关模型查询和当前接入识别通过。
- 未改动真实登录、重启当前 Codex 或发送模型推理；真实手机切换、官方账号 A/B、实际额度/模型权限，以及 Windows/Ubuntu 生命周期仍待用户验收。未提交、推送或发布更新。

## 本机配置导入与上游模型（2026-10-03，本地试用，未发布）

- 桌面端增加当前/指定 Codex 目录扫描，识别原生文件官方凭据、API Key、`model_providers` 和 `profiles`；选择后导入，不修改当前配置或自动切换。导入前校验源配置未变化，重复导入去重；系统凭据库、缺失环境变量、非 Responses 协议及额外认证参数有明确边界说明。
- 自定义 API 表单增加手动 `GET /models` 查询与模型选择，支持新填密钥、已有接入的保存密钥和扫描候选的后端凭据。返回值只含模型 ID；拒绝重定向，限制响应大小和请求等待，网络/权限/格式错误不返回上游正文，保留手动填写。异步结果不会填回已改变的 API 表单。
- Python 全量 298 项：294 通过、4 项平台条件跳过；桌面/Web Node 105 项通过。覆盖文件官方凭据与 profiles 导入、去重、源配置变化、缺失密钥、HTTP Bearer、空列表、重定向、脱敏错误和桌面专有路由边界。
- 真实 Codex 运行时在隔离目录确认提供商配置可被扫描、读取密钥并仅在后端使用，原配置保持不变。Electron 实测走通扫描、选择、查询本机模拟上游、选择模型后导入，以及已有 API 密钥留空时查询；未登录真实账号或调用推理。首次 UI 夹具缺少原生提供商必填的 `name`，补全夹具后通过。
- macOS arm64 本地测试包已重建并通过完整性签名验证；包内网关实测完成扫描、导入、模型查询和删除，源配置逐字节保留。测试网关与模拟上游均已停止。
- 仍不发布更新。真实账号和用户上游的可用性、Windows/Ubuntu 实机行为待用户验收；本轮没有扫描用户真实认证目录或向真实上游发送凭据。

## 多账号与 API 切换（2026-10-03，本地试用，未发布）

- Ubuntu 分支已在本地合入 `main`（`e5f1596`），账号功能在 `feature/account-switching` 开发。版本仍为 `1.2.2`，未推送、创建标签、发布 Release 或更新官网；须用户真实测试并明确批准后才可发布。
- 仅桌面私有控制通道可添加、修改、删除账号及发起官方登录；网页只读取脱敏列表并切换已保存接入。切换请求保留登录、同源、CSRF、精确字段与重复请求约束，免密网页禁止切换。凭据采用本机受权限保护的原生文件存储，并非额外加密保险库。
- 切换前阻止活跃/待确认任务和排队/未知结果消息，暂停聊天写入及后台发送；退出官方 GUI 后替换配置/认证，再启动核验，Bridge 网关保持运行。模拟覆盖退出时配置更新、令牌保留、失败回滚、中断恢复、恢复期间与额度操作互斥、原历史不变及旧 provider 保护。
- Python 全量 289 项：285 通过、4 项平台条件跳过；最后的恢复互斥调整后，账号专项 18 项复测通过。桌面/网页 Node 101 项通过；更新器 13 项通过、1 项 Windows 检查跳过。
- 真实 Codex 运行时在隔离目录完成 API provider 配置写入、删除及无关设置保留；未登录真实账号或发送模型请求。Electron 源码界面完成合成 API 添加、重命名、删除、密钥隐藏及中英文截图检查。Ego Browser 检查中英文 320/390/768/1280 布局、确认请求、切换期间禁用操作，网页无凭据输入控件。
- 本地 macOS arm64 测试包完成内置网关构建、ad-hoc 完整性签名验证、隔离 GUI 启动，以及包内网关启动和账号增删改查。未替换已安装 App；未使用 Apple Developer ID 签名或公证。
- 真实官方账号 A/B 切换、实际自定义 API 请求、Fast/额度/重置卡切换后的行为，以及 Windows/Ubuntu 真机进程退出启动仍待用户验收。现有 CI 配置与模拟测试不能替代这些实测。使用、存储与恢复边界见 [账号与接入](docs/account-switching.md)。

## Ubuntu 适配开发分支（2026-10-03，尚未发布）

- 基于 `0872436` 新建 `codex/ubuntu-support`。用户提供 Ubuntu 22.04 x64 / ChatGPT `26.930.31730` 安装信息：启动器 `/usr/lib/chatgpt/codex-launcher`、运行时 `/usr/lib/chatgpt/resources/codex`、`codex://` 关联 `chatgpt.desktop`。这仅确认安装布局，不代表 IPC 已联通。
- Windows 主机执行桌面 Node 测试 89 项、更新器 14 项，全部通过；平台相关 Python 测试 34 项中 32 通过、2 项平台检查跳过。新增 Linux 专项 8 项中 7 通过、POSIX 权限/符号链接检查跳过。Cloudflare 两种架构使用合成二进制验证校验、权限和安装路径，未下载运行真实 Linux 程序。
- 首轮全量 Python 回归 267 项：260 通过、5 跳过、2 个 HTTP 拒绝路径发生 Windows `ConnectionResetError / WinError 10054`。将本次修改的 Python 模块替换为 `origin/main` 原文（仅内存加载，不改工作区）后重复两个测试 25 轮，共 50 次中复现 6 次同类错误，确认主分支也存在该不稳定行为；未将其伪报为全绿或混入本次适配修复。
- 已新增 Ubuntu 22.04 x64 / ARM64 原生构建矩阵、`.deb` 安装与 AppImage 解包启动检查、架构/版本门禁、隔离 GUI/认证/通知/扫码/TLS 验证及截图产物。工作流 YAML、脚本语法和 diff 空白检查通过；尚未推送运行 CI，未生成已验收 Linux 安装包。
- 尚未直接登录虚拟机，也未验证真实桌面 IPC、真实会话交互、VMware 手机链路或 ARM64 真机。未操作真实聊天、修改认证或防火墙。Linux 暂不启用应用内更新，也不依赖托盘隐藏窗口。

## v1.2.1 消息操作与发布验收（2026-10-03）

- 网页新增完整 Markdown/代码复制、最近用户消息原生编辑重发、历史消息编辑后分支、按已完成轮次分支及来源会话返回。后台校验消息位置和内容版本，操作意图持久保存，未确认的请求不自动重放；分支创建成功但激活失败时保留编辑草稿。
- 本机 Codex 包静态确认 `thread-follower-edit-last-user-turn` v2（SSH 使用 v3），由原 owner 执行编辑。分支使用原执行主机的短生命周期运行时，显式保留模型与 provider，要求 `lastTurnId` 和 `deferGoalContinuation` 能力；不会向该辅助运行时发送 `turn/start`。
- 隔离的实际 Codex 运行时使用本地虚拟提供商和两轮合成历史完成定点分支，只保留第一轮，原始记录逐字节不变；未使用真实认证或发送模型请求。原生编辑发起、SSH 路由及错误路径采用 fixture 验证，未在真实用户会话中重新生成回答。
- Python 全量 236 项中 232 通过、4 项平台检查跳过，包含 HTTP 鉴权/CSRF/同源检查与消息操作 13 项测试。能力预检明确失败时可在升级 Codex 后重试同一分支请求，未确认的实际操作仍不重放。桌面/网页 Node 79 项通过，覆盖长正文分块、版本变化、切换取消、未知结果去重与编辑草稿恢复；更新器 13 项通过、1 项 Windows 专用检查跳过。
- Ego Browser 在隔离 HTTP 网关实际完成复制 18,641 字符回复、5,600 字符代码、自动复制不可用时选中全部文本、最新消息重发、历史编辑分支、仅保留前两轮的普通分支和返回来源。原会话历史编辑位置保持不变；390px 编辑/分支截图已查看，中英文 320/390/768/1280 布局无横向溢出。剪贴板自动写入使用受控接收器核对原文，手动兜底通过真实 DOM 选择检查。
- 同一浏览器通过 12 项 Markdown 渲染检查、18 项时间线检查与 11 项显示分类检查；官网新增内容与三类下载地址通过中英文 320/390/768/1280 布局检查。
- 首轮预构建的 Intel Mac 在测试脚本读取启动窗口时出现 `Execution context was destroyed`，升级尚未开始；正式流水线同平台完整复验通过。测试现通过有时限的就绪轮询处理初始页面上下文切换。首轮正式 Windows 升级检查出现 `gateway.stop` 的 `WinError 5`，发布被门禁阻止；停止记录先删除、双方再竞争清理停止文件的交接缺陷已由故障注入回归复现并修正。网关先清理请求再确认停止，收到确认的请求方不再删除；原生 Windows 安装包复验结果见后续记录。
- 修复提交 `fda4df9aa416b8961e1ccccbcec187ba9e5f1214` 的[正式签名发布](https://github.com/try2love/codex-mobile-bridge/actions/runs/37060857447)与[五组标签测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37060857297)全部通过。Apple Silicon、Intel Mac 与 Windows x64 原生 runner 均完成包内程序、安装、通知、登录、扫码和升级恢复验收。Windows 日志明确确认 `legacy-cwd`、`success`、`rollback` 三个场景通过，四份配置逐字节保留。
- [v1.2.1 Release](https://github.com/try2love/codex-mobile-bridge/releases/tag/v1.2.1)已公开并标记为最新正式版，8 个附件齐全。六个包的 GitHub SHA-256 与 `SHA256SUMS.txt` 一致；三个 ZIP 的大小和摘要匹配签名清单。以 App 内既有公钥验证 1.2.0、1.1.0、1.0.0、beta.7 到三平台的更新选择及签名，共 12 组通过。本机没有重新下载全部大型安装包，包内运行证据来自上述原生 CI。
- [官网部署](https://github.com/try2love/codex-mobile-bridge/actions/runs/37062046126)成功，公开 HTML 的 SHA-256 与源码一致。真实浏览器验证中英文新功能、三个 v1.2.1 下载入口及 320px 无横向溢出。三种安装包通过 GitHub 附件 API 的 HEAD 请求返回 HTTP 200，内容大小匹配发布记录；本机 curl/Node 直接访问大包 CDN 曾出现 TLS 失败或超时，改用官方附件接口完成核对。
- 版本和 lockfile 更新为 `1.2.1`，双语说明与下载文档同步；官网保留标注版本的 v1.2.0 演示，并补充 v1.2.1 消息操作。本轮未替换正在运行的本地 App、网关、配置或真实模型会话，未在用户实体手机上复验。Mac 仍为 ad-hoc 签名且未获 Apple 公证，Windows 无证书签名；更新清单沿用既有签名身份。

## v1.2.0 正式发布与官网更新（2026-10-03）

- 版本号与 lockfile 统一为 `1.2.0`，整合下文已验证的工作模式、目标栏与长模型显示、通知监控管理、多附件、会话状态标识和 Fast 设置；双语发布说明及下载文档同步更新。
- 发布前本地完整 Python 回归共 221 项：217 通过、4 项既有环境检查跳过；桌面/网页 Node 75 项全部通过；更新器 Node 共 14 项：13 通过、1 项平台条件跳过。版本一致性、新资源引用和 Git diff 空白检查通过。
- [发布前桌面构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/37052529242)、[正式签名发布](https://github.com/try2love/codex-mobile-bridge/actions/runs/37053611646)和[版本标签测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37053610860)全部通过。正式流程在 Apple Silicon Mac、Intel Mac 和 Windows x64 原生 runner 上重新构建，完成包内运行时、Mac DMG/ZIP 安装、App 启动、通知、登录设备、扫码与升级/故障回滚验收。
- 首轮 Windows Python 3.13 在通知监控测试的临时目录清理时报 `WinError 32`，日志确认是测试夹具未关闭 SQLite 连接；连接上下文只管理事务。按现有测试模式使用 `contextlib.closing` 显式释放句柄，5 项监控定向测试与 Windows runner 复验通过。
- 修复后提交 `427080b` 的[五组 Python 测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37052529284)全部通过，覆盖 Windows/Ubuntu 的 Python 3.9、3.13 和 macOS Python 3.13。
- [v1.2.0 Release](https://github.com/try2love/codex-mobile-bridge/releases/tag/v1.2.0)已公开并标记为最新正式版，来源提交 `bf17c666d7e8e80468027a3c1c05c9b6bf7370e3`。8 个附件齐全；下载公开更新清单和校验文件，使用 App 内既有公钥验证 1.1.0、1.0.0、beta.7 到全部三个目标的版本筛选与签名，共 9 组通过。六个包的 GitHub SHA-256 与校验文件一致，三个 ZIP 的大小与摘要也匹配签名清单。本机未重新下载全部大型安装包，包内运行验收来自上述 CI。
- 官网及演示改为 v1.2.0 功能说明，下载指向正式发布的三个安装包。中英文 320/390/768/1280 宽度无横向溢出；语言记忆、链接、放大图和键盘导航通过。128.667 秒视频包含 9 章和各 23 条中英字幕，中段/末章播放和切换语言保留位置通过；最终抽帧及封面确认无旧版预览标记。视频、封面和字幕使用版本查询参数更新浏览器缓存。
- 本轮未替换正在运行的本地 App、网关、配置或真实模型会话，也未在用户的 Windows、Intel Mac 或真实手机硬件上复验。Mac 仍为 ad-hoc 签名且未获 Apple 公证，Windows 无证书签名；更新清单签名沿用既有身份。

## v1.1.0 正式发布与官网更新（2026-10-02）

- 版本号与 lockfile 统一为 `1.1.0`，中英文发布说明及使用文档覆盖移动端紧凑布局、输入区收起、内容显示开关、主题/字号设置和 Windows 更新目录占用修复。保留 Intel Mac DMG、Apple Silicon DMG、Windows Setup.exe 与三个 ZIP 更新包。
- 本地 Python 回归共 182 项：177 项首次通过、4 项平台条件跳过；发现既有 CSP 测试的脚本清单遗漏新增 `presentation.js`，更新清单后该项定向复测通过。前端/桌面 Node 52 项通过，更新器 Node 13 项通过、1 项 Windows 专属检查跳过，会话打开回归通过。前端实际浏览器验收见下文。
- [发布前桌面构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/37022194960)、[正式签名发布](https://github.com/try2love/codex-mobile-bridge/actions/runs/37023188508) 与[版本标签测试矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37023187660)全部通过。正式流程在三个原生 runner 上重新构建，完成包内运行时、Mac DMG/ZIP 安装、App 启动、通知、登录设备、扫码与真实升级/故障回滚验收。
- [v1.1.0 Release](https://github.com/try2love/codex-mobile-bridge/releases/tag/v1.1.0) 已公开并标记为最新正式版，来源提交 `b88e895c6c2327293aa10cecc2a85b055d055ded`。8 个附件齐全；下载公开的更新清单和校验文件后，使用 App 内公钥验证全部三个更新目标，确认 1.0.0 / beta.7 的版本筛选与验签接受 1.1.0。六个包的 GitHub SHA-256 与校验文件一致，三个 ZIP 的大小与摘要也匹配签名清单，三个安装包下载入口实际返回 HTTP 200。本机没有重新下载全部大型安装包，包内运行验收来自上述 CI。
- [产品页部署](https://github.com/try2love/codex-mobile-bridge/actions/runs/37024449314)成功。官网更新版本号、三平台下载、Windows 旧版覆盖升级说明及四张新版手机截图，新增显示设置介绍。图片来自实际网页组件与合成演示数据；本地 1280px、390px 和 320px 预览无横向溢出，图片放大可用。浏览器访问公开官网，HTML 与全部 8 张图片的 SHA-256 和源码一致。

## 对话内容显示设置（2026-10-02，本地试用）

- 网页“显示设置”新增独立的思考摘要、执行过程开关，默认均开启，并沿用浏览器本地设置保存。执行过程包含工具、命令、文件变更及标记为 `commentary` 的进度说明；用户消息、最终回复、未标记阶段的旧回复、错误和待确认卡片继续显示。
- 开关即时作用于已有历史及实时新增/替换的记录；隐藏内容不触发新内容提示。滚动定位跳过隐藏记录，过滤后可继续回填历史回复，重新显示时保留展开状态。
- 52 项前端/桌面 Node 检查通过；Ego Browser 的 18 项既有时间线检查和 11 项新增分类/流式/历史检查通过。真实设置界面验证独立开关、刷新保存、待回应卡片保留、中英文和恢复默认；390px 手机、320px 窄屏、1280px 电脑界面无横向溢出。使用隔离示例数据，没有发送真实模型请求。
- 已构建、验证签名并备份替换本地 macOS arm64 App，实际网关的 HTML、时间线与显示设置脚本/样式和源码逐字节一致。保留 LAN 8787、原认证和登录会话、通知配置及关注聊天，所有外网连接关闭；未上传 GitHub 或公开发布。手机硬件效果由用户继续试用。

## 手机对话布局、输入区收起与外观设置（2026-10-02，本地试用）

- 手机对话详情隐藏品牌/语言顶栏，标题压缩为单行导航；完整标题、项目路径、运行设备和模型提供商移入可打开的聊天详情。模型、提醒和 Skill 仍保留在输入区工具栏。
- 工具栏新增手动收起/展开按钮，隐藏下方输入框、发送方式、发送/停止按钮和已选 Skill 标签；草稿与 Skill 选择保留，工具入口和待确认卡片继续可用。发送成功不自动收起；发送失败展开输入区显示错误。输入框随内容增高，上限 160px。
- 网页新增浅色/深色/跟随系统、预设及自定义强调色、正文 14–20px、代码 11–17px、三档阅读间距与恢复默认。设置按浏览器来源保存，调整即时生效；自定义颜色自动选择按钮文字颜色并调整链接文字对比度。
- Ego Browser 以同一隔离示例聊天、390×844 视口对照：旧消息区 521px，新版展开 639px，收起 735px，约占 61.7%、75.7%、87.1%；新版输入区从 152px 收起至 56px。实际网页截图保存在 `.tmp/mobile-refresh/`，使用示例对话，没有发送真实 Codex 消息。
- 浏览器验证草稿折叠保留、阅读位置保持、发送失败保留草稿、正常发送不自动折叠、折叠后的三个工具入口、聊天详情、待确认卡片、设置刷新保留、系统主题变化和恢复默认。320×568 的英文/大字号及列表、390×460 矮视口、1280×900 电脑布局均无页面横向溢出；矮视口发送按钮仍位于页面内。
- 52 项前端/桌面 Node 检查、会话打开回归和真实 HTTP 新增静态资源检查通过；HTML ID 唯一，脚本与样式均有对应路由，Git diff 空白检查通过。
- 经用户确认，已重建本地 macOS arm64 App 与内置网关，验证完整性签名后备份、替换并重启。新实例通过真实 HTTP 提供与源码逐字节一致的页面、脚本及样式，包括新增的 `presentation.js` 和 `presentation.css`；LAN 8787、原登录会话、认证、通知配置和关注聊天保持不变，外网连接全部关闭。未登录会话/账户接口返回 401，旧隧道 Host 返回 403，局域网认证状态接口返回 200。
- 本轮未推送 GitHub 或公开发布；未重新打开原生控制窗口，手机硬件与真实软键盘效果等待用户试用。

## Windows 更新目录占用修复（2026-10-02，源码已同步，尚未发布）

- beta.7 与已发布的 1.0.0 启动独立更新器时没有指定工作目录。隔离测试从安装目录启动旧方式的更新器，Windows 实际返回 `WinError 32`，阻止旧安装目录移到 `previous`。原打包测试从仓库目录启动，未覆盖此条件。
- 修复提交 `e0bed28` 让更新器从安装目录的父目录启动；该目录同时位于安装与事务目录之外，避免后续 App/网关继承会被替换或清理的目录。真实主进程安装交接测试在修复前失败、修复后通过。
- [桌面构建与测试](https://github.com/try2love/codex-mobile-bridge/actions/runs/37006940725) 的 Windows、Intel Mac 和 Apple Silicon Mac 全部通过。Windows 更新器 14 项检查通过；实际打包程序依次复现旧方式的目录占用、完成正常升级、完成故障回滚，三个场景均恢复网关并逐字节保留四份配置。两种 Mac 的升级与回滚检查通过。
- [跨平台 Python 矩阵](https://github.com/try2love/codex-mobile-bridge/actions/runs/37006940792) 全部通过。本地额外通过 49 项前端/桌面检查、13 项更新器检查（1 项 Windows 专用检查跳过）及 10 项 Python 更新事务检查。
- 证据来自隔离测试和 GitHub 原生 runner，未直接检查用户 Windows 电脑上的占用进程。修复未更新 v1.0.0 标签或公开安装包；受影响的旧客户端使用自身更新器，首次升级可停止网关并退出后用目标版本的 Setup.exe 覆盖安装，详见更新文档。

## v1.0.0 正式发布（2026-10-02）

- 版本号与 lockfile 统一为 `1.0.0`，发布说明、双语 README 和产品页明确提供 Intel Mac x64 DMG、Apple Silicon arm64 DMG、Windows x64 Setup.exe；三种架构保留 ZIP 更新包。
- 本地完整 Python 测试共 181 项：177 通过，4 项 Windows 专用检查跳过；前端/桌面 Node 49 项及更新器 Node 12 项通过。核对三个安装包入口、版本一致性及 Git diff 空白检查通过。
- [版本标签测试](https://github.com/try2love/codex-mobile-bridge/actions/runs/37004590211) 的 Windows/Ubuntu Python 3.9、3.13 与 macOS Python 3.13 矩阵全部通过；[正式发布流程](https://github.com/try2love/codex-mobile-bridge/actions/runs/37004590655) 的 Intel Mac x64、Apple Silicon arm64、Windows x64 构建及打包程序检查全部通过，包含 Mac DMG/ZIP 安装、实际 App 启动、通知、登录设备、扫码和升级/失败恢复。
- [v1.0.0](https://github.com/try2love/codex-mobile-bridge/releases/tag/v1.0.0) 已作为最新正式版公开发布，来源提交 `6e0c2191e73c09fda6d531883a49e4f6da72df73`。8 个附件齐全；6 个安装/更新包的 GitHub SHA-256 与公开校验文件一致，三个平台的更新清单均通过既有公钥验签，文件名、大小与哈希匹配。两份 README 和官网同步了三类安装包入口。
- 远端平台验证来自 GitHub 原生 runner，未重新在用户的 Intel Mac、Windows 或实体手机上复验；真实重置卡消费仍只做模拟路径检查。Mac 为 ad-hoc 签名且未获 Apple 公证，Windows 无证书签名。本次公开发布未替换本地试用安装或更改其局域网配置。

## 手机首屏账户加载与 API 状态（2026-10-02，本地试用）

- 旧界面在首次读取期间没有状态提示，读取失败后隐藏入口并等待一分钟轮询；故障注入复现了这一恢复缺口。真实账号一次只读检查耗时约 2.8 秒且成功，旧日志未记录手机当时的账户响应，无法确认那次操作究竟遇到延迟还是失败。
- 首屏立即显示登录状态读取提示，官方账号成功后自动显示额度入口；失败后分别在 2 秒、4 秒后自动重试，持续失败显示状态暂不可用。退出清除重试和旧结果，重新登录不再被旧的未完成请求阻塞。自动重试仅用于读取，不用于消费重置卡。
- 后端返回明确的官方账号、API、未登录或未知类型；API Key、自定义提供商和 profile 覆盖仍禁止读取官方额度与使用重置卡。手机端以不可点击的普通文字显示“API 接入”，未登录和读取失败有独立提示，支持中英文。
- 49 项 Node 前端/桌面检查、34 项 Python 账户/HTTP 检查通过。内置浏览器加载真实前端和隔离接口，验证延迟响应、首次 409 后自动恢复、API 普通文本、未登录及 320px 英文布局；测试未点击聊天列表刷新，未操作真实聊天或消耗重置卡。
- 已重新构建并签名检查 arm64 App，备份替换本地安装并重启 LAN 8787 服务；安装版页面资源与源码一致，真实官方账户只读查询成功。五个登录/连接/通知相关配置文件逐字节保持一致，外网连接关闭。按用户要求继续保持锁屏，桌面控制窗口未重开；未推送或公开发布。

## 手机顶部栏与滚动空间（2026-10-02，本地试用）

- 图标、名称与语言选择合并为全局顶部栏；移除重复品牌栏及预留空白。刷新移至聊天标题行，归档与显示方式同排，账户入口并入底栏；页面按剩余视口分配列表和聊天高度，手机输入框默认两行。
- 内置浏览器使用隔离的静态聊天样例检查实际 HTML/CSS：390×844 下列表滚动区从 446.7px（52.9%）增至 604.5px（71.6%），消息区从 506.5px 增至 520.7px。列表翻页后 scrollTop 为 584.5px，页面本身保持 0，底栏仍位于视口底部。
- 检查 320×568 的中英文列表、消息和登录页，以及 1100×760 桌面布局；无页面横向溢出，较长登录页可独立滚动。原有元素 ID 全部保留且无重复，13 项账户/通知界面回归通过。未模拟真实手机软键盘、浏览器地址栏与设备安全区，也未操作真实聊天。
- 重建并签名检查 arm64 beta.8 App，备份后替换本地安装并重启 LAN 8787 网关。实际 HTTP 返回的 HTML、CSS 与源码逐字节一致；认证、已有登录、通知及关注配置文件保持逐字节不变，Cloudflare 和其他外网连接均关闭。Mac 锁屏阻止重新打开桌面控制窗口；网关独立运行，手机页面可使用。本轮未推送或公开发布。

## 官方账号功能本地安装与局域网切换（2026-10-02）

- 重新构建 arm64 内置网关与 beta.8 App，核对打包后的账户界面、样式和私有 IPC 与源码一致，通过完整性签名检查后替换 `.local/apps/Codex Mobile Bridge.app`。旧 App 与原配置保存在 `.tmp/account-install/`，本轮未发布版本。
- 停止旧网关及其 Cloudflare 进程，停用所有外网连接并清空额外 HTTPS 源，以原端口 8787 启动局域网服务。账号密码、已有登录、通知配置与关注聊天保持一致；局域网访问正常，未登录的账户/聊天接口返回 401，旧外网 Host 返回 403。
- 新安装包的私有账户接口成功读取真实官方账号额度与重置卡，未消费卡片。App 进程已启动；安装后的原生窗口复查遇到 Mac 锁屏，未继续操作。此前源码版实际窗口验证仍见下节。

## 官方账号额度与重置卡（2026-10-02，源码验证）

- 电脑控制面板与手机网页共用账户面板；使用桌面内置运行时和同一 Codex 数据目录读取账号、有效配置及额度。仅官方 ChatGPT 登录且使用原生提供商时显示；API Key、第三方提供商、配置 profile 覆盖和未登录状态隐藏。
- 15 项账号后端测试、44 项桌面/通知/账号 Node 测试、50 项会话及 HTTP 回归测试通过。覆盖额度缺失、多额度窗口、重置卡详情缺失、权限关闭、账号切换、过期卡片、并发重复请求、结果不确定后的持久化重试，以及登录/CSRF/同源保护。
- 在隔离目录和临时回环端口运行实际 Electron 控制面板与 390px 手机视口，成功只读查询当前官方账号的额度和重置卡；截图检查无横向溢出。桌面重置授权关闭时按钮禁用，测试网关已停止。
- 消费路径使用模拟 RPC 验证，未消耗真实重置卡、修改登录或开启桌面授权。当前运行的安装版未替换；此项尚未重新打包、推送或公开发布。Windows 与 Intel 安装包未重新验收此功能。

## beta.8：Intel Mac 与双架构 DMG（2026-10-02，本地候选版）

- 分别构建 macOS arm64 和 x64 的完整 Electron App 与内置 Python 网关，生成对应的 DMG/ZIP。DMG 包含 Applications 快捷方式；两个 DMG 均实际只读挂载、复制 App 并卸载映像，再验证安装副本。
- 四个分发包均通过架构元数据、Electron/网关二进制架构、完整性签名和内置运行时 HTTPS 检查；将 arm64 App 作为 x64 检查时按预期拒绝。签名仍为 ad-hoc，没有 Developer ID 或 Apple 公证。
- Apple Silicon 本机运行 arm64，已有 Rosetta 运行 x64。两端实际 App 界面、内置 worker、登录持久化、登录撤销、IP 规则和模拟 Bark/ntfy 通知均通过；两端真实升级成功及人为制造的安装失败回滚均通过，配置文件保持逐字节一致。未操作真实聊天或发送手机通知。
- 36 项桌面/通知 Node 测试、12 项更新器 Node 测试通过。新增签名清单回归覆盖 Mac arm64、Mac x64、Windows x64 各自选择正确 ZIP，并拒绝缺少 Intel ZIP 的不完整发布。发布校验文件包含 DMG。
- Desktop builds 已配置 `macos-15`（arm64）、`macos-15-intel`（x64）和 Windows x64 三个目标，各自上传独立产物；修正验证脚本中写死的 arm64 路径。本轮尚未运行远端 CI，也未在原生 Intel 硬件或 Windows 上重测；Rosetta 结果不等同于原生 Intel 实机验证。尚未推送或发布 beta.8，公开下载仍为 beta.7。

## beta.7：GitHub 更新查询修复（2026-10-02，已发布）

- 对真实 GitHub Releases API 复现旧更新器 HTTP 415，响应明确指出版本列表不接受 `application/octet-stream`。原请求仍有 58 次配额，排除限流。
- 版本列表改用 `application/vnd.github+json`，下载资产仍使用二进制请求头；新增请求格式回归，Node 更新器 11 项通过。真实 API 已返回 HTTP 200；使用 App 相同的 Electron 网络传输及签名校验，分别按 Mac arm64 / Windows x64 平台识别到公开 beta.6。命令行 Node 直连 GitHub 下载域名曾超时，不能与 App 的系统代理传输结果混用。
- beta.5 / beta.6 的旧客户端需手动安装一次修正版。beta.6 安装包及功能验证仍有效；已发布标签和资产保持不变。
- [beta.7 签名发布流程](https://github.com/try2love/codex-mobile-bridge/actions/runs/36972301731) 的 Mac / Windows 构建及全部打包检查通过。公开资产完整，双平台清单签名与校验文件一致；修正版通过实际 Electron 传输读取并识别 beta.7。

## beta.6：手机通知、登录有效期与设备管理（2026-10-02，已发布）

- macOS 与 Windows 共用 Bark / ntfy 独立通知通道；每个关注聊天可选择成功完成提醒，默认关闭。真实 iPhone 已确认收到 Bark 测试通知；自动检查只发送到隔离本机服务。
- 新增可配置登录有效期、持久登录记录、电脑端登录设备列表、撤销登录和 IP 白/黑名单。记录代表浏览器登录，不使用硬件 MAC；IP 封禁影响共用该地址的设备。有限时长不随访问延长，0 无服务端到期时间；浏览器清理 Cookie、退出和域名变更仍需重新登录。
- Python 共 165 项：161 通过，4 项 Windows 专用检查在 Mac 跳过。桌面/手机 Node 36 项通过，更新器 Node 10 项通过。覆盖到期边界、重启保持、认证配置变更失效、撤销持久化、IP 优先级、伪造转发头拒绝和本机管理通道。
- PyInstaller 打包运行时已通过隔离端到端检查：登录、重启、撤销、封禁后重新登录拒绝、规则恢复、白名单、修改有效期失效；Bark / ntfy 的真实 HTTP 请求格式、密钥隐藏和独立错误处理通过。未发送模型请求或操作真实聊天。
- macOS 候选 App 的完整性签名、实际界面启动、设备规则保存及无横向溢出检查通过。
- [Python CI](https://github.com/try2love/codex-mobile-bridge/actions/runs/36970735722) 的 Windows/Ubuntu Python 3.9、3.13 和 macOS 3.13 矩阵全部通过；[Desktop builds](https://github.com/try2love/codex-mobile-bridge/actions/runs/36970735741) 的 Mac 与 Windows 均通过。Windows 检查真实打包 App 的登录有效期保存、设备页 IP 规则保存和双语布局；两个平台都运行打包通知、持久登录、封禁后登录拒绝及更新/恢复检查。
- [签名发布流程](https://github.com/try2love/codex-mobile-bridge/actions/runs/36971300975) 对提交 `cd39fa2098031d0be62ff95441fa30e8f5c1e7da` 再次完成双平台构建和检查，于 2026-10-02 发布 [v0.2.0-beta.6](https://github.com/try2love/codex-mobile-bridge/releases/tag/v0.2.0-beta.6)：macOS arm64 ZIP、Windows x64 安装 EXE / ZIP、SHA256SUMS 和签名更新清单齐全。
- Windows 证据来自 GitHub Windows runner 与真实打包程序，未在用户 Windows 电脑或真实手机上重新做端到端交互。新增设备规则测试使用隔离数据，未改变用户正在运行的网关设置。

## 点击自动连接与缺失 WAL 读取修复（2026-10-02，未发布）

- 01:00–01:02 的网关异常为 SQLite `unable to open database file`；macOS 系统日志精确记录该进程无法打开缺失的 `state_5.sqlite-wal`。现存 WAL/SHM 的创建时间为 01:02:13。仅一个候选会话数据库，未发现选错数据库的证据。
- 在本机 SQLite 3.43.2 的隔离、已 checkpoint 数据库上，删除无连接使用的测试 WAL/SHM 后，只读查询稳定重现相同异常；写连接建立辅助文件后恢复。真实数据库未做删除、checkpoint 或修复操作。新建聊天与 WAL 重建时间相符，未查明最初由哪个进程清理了 WAL。
- WAL 缺失时读取经过文件身份、大小、mtime/ctime 和 WAL 不存在检查的私有副本；并发变化则放弃副本。已有 WAL 时仍从原只读连接读取，验证后续提交可见；错误提示可重试，本地读取失败不会阻断其他主机列表。
- 打开手机会话同时发起渐进历史读取和带登录/CSRF 校验的原生 owner 激活。首次读取暂时失败会自动重试；切换会话取消旧请求并忽略迟到错误。轮询和通知监听继续只订阅，不独立激活聊天。
- Python 全量 121 项中 117 项通过、4 项平台跳过；随后新增的列表故障隔离和 HTTP 错误提示两项定向检查通过。5 项数据库测试含原文件不变、最新 WAL 提交可见和复制中并发写入拒绝。Node 桌面 22 项通过。
- 实际浏览器通过原渐进读取 18 项、双语 11 项、新自动连接 8 项检查；390px 手机视口无横向溢出并检查截图。实际打包运行时也用隔离数据库通过缺失 WAL 场景，原主文件哈希不变且未创建源 WAL/SHM。
- 本地 App 已重建、签名检查、备份替换并重启网关，四个配置文件哈希、LAN 8787 端口和两个通知关注保持一致。已安装网页实测点击既有联调聊天后自动连接，约 1.1 秒显示首批 20 条历史，没有发送模型请求、授权回应或通知。
- 本次未发布或推送 GitHub；Windows 实机与真实手机硬件未复验。临时 Cloudflare 地址随重启变化，以本机 App 当前显示为准。

## 本地冷会话读取与按需连接修复（2026-10-02，未发布）

- 初始版、桌面封装前版本与当前源码在同一 Codex App 环境中均重现冷会话 owner / 快照等待失败；不能据此将问题归因于 App 打包。当前适配环境为 Codex App `26.928.31416`、运行时 `0.159.2`。
- 阅读只发后台订阅，首次短等待后继续接受延迟快照。写操作和显式“连接以继续”才启用桌面深链接兜底；连接失败不产生提交记录或模型请求。新增冷 owner、延迟快照、读操作不导航、既有 owner 不导航、显式激活、SSH provider 继承、失败不发送、重连登录/CSRF 和分页历史保留回归。
- Python 共 116 项，112 项通过、4 项平台相关跳过；Node 桌面 22 项通过。JavaScript 语法、Git diff 空白检查及 Mac 打包完整性签名通过。
- 实际手机网页经隔离本机网关读取未加载的本机及 SSH 历史；点击“连接以继续”，本机联调聊天约 4.1 秒恢复快照和待回应卡片，已有 SSH 聊天约 7.6 秒连接成功。没有发送真实模型请求、授权回应或通知。390px 宽度检查无横向溢出。
- 本机长聊天的桌面分页快照只有最近 10 轮；修复后仍可显示保存的 45 轮，原生 patch 状态未被历史合并改写。完整快照仍覆盖展示层，以保留回退/删除语义。
- 一条旧测试聊天的桌面日志明确报 `Model provider ... not found`，该聊天自身无法 resume。没有更改其 provider；此类桌面配置错误仍需恢复原配置，不能视为自动连接成功。
- 本地 App 和内置网关已重建安装，保留四个配置文件的 SHA-256、两个通知关注和原 LAN 端口；实际 LAN 首页认证接口返回 200、未登录会话接口返回 401。打包网关登录后读取本机历史约 0.02 秒、SSH 历史约 0.72 秒（本机网络抽样，不代表手机端端到端耗时）。本轮 Mac 锁屏，原生控制面板未做新的视觉验收；Windows 实机、手机硬件和公网访问未重测。未推送 GitHub。

## 发布包 HTTPS 根证书修复（2026-10-01）

- 从 GitHub 下载的 beta.3 使用 Python 3.13 / OpenSSL 3，默认 CA 路径指向构建机的 Python 安装目录，用户机器上不存在；包内也没有根证书。隔离目录调用原包的 `check-entry`，稳定重现 `CERTIFICATE_VERIFY_FAILED`；仅为同一子进程指定有效 CA 文件即可通过，确认了根因。
- 打包依赖固定 `certifi==2026.7.22`，明确收集 Mozilla 根证书和许可证。二维码预检查、固定入口检测和 ntfy 复用有证书及主机名校验的 TLS context；保留系统及显式 CA 配置。源码运行仍仅依赖标准库。
- 新增真实回环 TLS 测试：模拟冻结运行时且默认 CA 不可用时，验证可信证书通过、错误域名及未知 CA 拒绝、缺失打包证书拒绝、ntfy 使用同一信任来源。108 项 Python 检查中 104 项通过、4 项平台相关跳过；22 项 Node 检查通过。
- 新增 `scripts/verify-https.py`：在隔离目录通过实际打包可执行程序检查公网 TLS、未知 CA 拒绝、自定义 CA 和域名匹配；不生成登录凭据或发送通知。旧下载包在公网 TLS 步骤失败，本地修复运行时通过；Mac ZIP 解压验证及 Windows 打包验证均加入此检查，避免只依赖构建机证书。
- 本机修复 ZIP 的完整性签名及包内 HTTPS 检查通过。用实际运行时对当前 Cloudflare 入口生成短期扫码凭据并立即撤销；原生 App 展开后能显示二维码和倒计时，随后收起撤销。更换桌面控制端前后四个配置文件的 SHA-256、网关 PID、8787 端口、连接地址及两个通知关注保持一致。没有发送真实通知或代替用户完成手机扫码。
- 修复提交 `e2a97d3` 的 [跨平台 Python 检查](https://github.com/try2love/codex-mobile-bridge/actions/runs/36884346124)和 [Mac / Windows 桌面构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/36884346072)均通过，包含两端真实打包运行时的 HTTPS 检查。另下载 GitHub CI 生成的 Mac 包（Python 3.13），在本机重验签名、证书隔离场景及当前 Cloudflare 扫码生成，均通过，测试凭据已撤销。Windows 结论来自 CI，未在实体 Windows 电脑测试。

## Cloudflare 首次配置与一键安装（2026-10-01）

- 桌面新增中英文教程、官方入口、一键安装、已有程序检测、缺失依赖跳转、自动填写路径与未保存提示；临时隧道连接状态独立于网关状态，隧道日志进入运行日志。
- 安装请求仅来自本机桌面 IPC。下载限定 Cloudflare 官方 GitHub 发布及其 HTTPS 资产域名，逐跳检查，不发送账户 Cookie；使用 Release SHA-256 验证，校验通过后才执行版本检测。安装在网关数据目录，不覆盖既有不同程序、不修改系统 PATH 或安装系统服务。
- Mac 实测通过 Electron 网络栈下载官方 `cloudflared 2026.9.3` arm64 包，核对官方摘要并运行 `--version`；未启动公网隧道，测试文件保存在隔离目录。
- 105 项 Python 测试中 101 项通过、4 项平台相关跳过；22 项 Node 测试通过，含校验失败不执行、拒绝非官方跳转、只读取归档常规程序文件、保留已有程序和配置、安装后保留表单草稿。
- 实际 Electron 窗口验证入口、自动填路径、小红点、其他配置草稿保留、中英文切换及 820px 窗口无横向溢出。Windows 下载文件名和安装流程有模拟覆盖，真实 Windows 官方下载及手机公网访问未在本轮实测。

## macOS 下载包签名修复（2026-10-01）

- 用户下载的 `v0.2.0-beta.1` Mac ZIP 与 GitHub Release SHA-256 完全一致，ZIP 内部 CRC 全部通过；重新解压后 `codesign --verify --deep --strict` 和 `spctl --assess` 均报告 `code has no resources but signature indicates they must be present`。确认是发布包签名问题，不是下载传输损坏。
- 原构建显式设置 `mac.identity: null`，跳过最终包签名；改为 `"-"` 生成 ad-hoc 完整性签名。它不提供 Developer ID 身份信任或 Apple 公证，浏览器下载后的首次打开仍可能需要用户手动允许。
- 新增 `scripts/verify-macos.py`，对实际 ZIP 重新解压并检查包、嵌套代码和内置运行时。旧 Release 稳定失败，本地 `beta.2` 构建通过。
- 新增 `scripts/smoke-macos.cjs`，实际启动打包 App，验证渲染器与内置 worker 初始化、隔离数据目录、Node 隔离以及网关保持停止。本地检查通过；没有连接真实聊天、启动正式网关或发送通知。两个检查均加入 macOS CI。
- 18 项 Node 桌面测试通过。新版包包含统一的手机与编程符号图标；README、英文说明与介绍页增加首次打开步骤。Windows 安装和运行的既有验证继续由 Windows CI 执行。

## 可折叠扫码登录与预发布版（2026-10-01）

- 在整合分支实现每个入口独立的可折叠扫码区域：展开生成、刷新替换、收起撤销、5 分钟过期、单次使用、源绑定、重启失效；手动密码登录与 12 小时网页登录保持原规则。签发仅由本机控制通道提供。
- Mac 本地 103 项 Python 检查中 99 项通过、4 项平台相关跳过；18 项 Node 检查通过。包含并发扫码仅一次成功、错误源拒绝、重放/过期/撤销、HTTPS Cookie、私有控制文件清理、固定入口实例核对及真实 PNG 解码。
- `npm run test:pairing` 在隔离网关与实际 Chromium 390px 手机页面验证自动登录、清除 URL 片段、同页重新扫码、重复扫码拒绝、密码回退、收起撤销、双语与轮询保留展开状态、无横向溢出。没有发送真实模型请求或 ntfy 通知。
- 手机相机硬件、iOS Safari、手机蜂窝网络和用户自有固定域名/NAS 的扫码路径未实测；浏览器自动测试不等同于这些环境验收。版本为未签名预发布构建。

## Mac / Windows 整合基线（2026-10-01）

- `integration/desktop-cross-platform` 基于 Windows 分支 `d293fe1`；该提交已包含桌面/手机分支 `339324b`，通过 Git 祖先关系确认两边改动完整纳入，无需再做有冲突的内容合并。保留 Windows 托盘、NSIS 安装包、ZIP、语言记忆及手机和 Mac 的并行连接功能。
- 在 Mac 上重新运行整合代码：96 项 Python 检查中 92 项通过、4 项平台相关检查跳过，17 项 Node 桌面测试通过；Mac App 本地构建完成，内置运行时使用隔离数据目录和端口完成启动、双语网页资源检查及停止。
- Windows 原分支同一代码基线的 [跨平台 Python 检查](https://github.com/try2love/codex-mobile-bridge/actions/runs/36856184998)和 [Mac / Windows 桌面构建](https://github.com/try2love/codex-mobile-bridge/actions/runs/36856185018)均已在 GitHub 成功。Windows 工作流包含实际打包 App 的启停、托盘恢复及手机双语检查；不等同于安装、升级、卸载或真实公网链路验收。
- 本轮只整合代码和构建入口，当前在用的网关配置与局域网端口未修改。这是整合基线时的状态；后续扫码登录与发布验收见本文顶部。

## Windows 同步最新桌面分支（2026-10-01）

- 将远程 `feature/desktop-ntfy` 从 `b00b503` 到 `339324b` 的四次提交合入 `codex/windows-desktop-app`：手机新建聊天、固定域名部署向导、并行连接、桌面/手机共用双语及最新日志优先显示。保留 Windows 托盘、安装包、ZIP 与旧语言偏好。
- Windows 新建聊天辅助运行时使用隐藏控制台，系统 `codex://` 链接通过已注册处理程序打开；合成运行时与模拟 URL handler 检查通过，没有为测试创建真实聊天或发送模型请求。
- Python：96 项中 94 项通过、2 项跳过（符号链接权限、POSIX 网卡枚举）。桌面 Node：17 项通过。手机 `runI18nTests()` 在实际 Chromium 页面执行 11 项检查通过，包括消息草稿、问题答案与已提交状态保留，切换语言不发送请求；仅用 Node 加载该文件不算执行浏览器测试。
- 重新构建 PyInstaller 内置网关、Windows NSIS 与 ZIP。实际打包 App 在中文/空格的隔离数据目录中验证三种连接项展示、保存与停用、服务器和 NAS 配置及 ZIP 生成、仅回环地址启停、未登录保护、手机本地资源、双语切换、重启语言记忆及托盘恢复。测试启动服务前停用所有合成外网连接，不连接示例 SSH 或 NAS 地址。
- 五个英文页面在 820×640 检查无横向溢出，首页、网络和通知截图已人工查看。语言入口统一到右上角，桌面和手机语言独立保存，共用远程翻译表，Windows 仅另保留托盘专属文案。
- 测试使用隔离目录，未迁移或启动用户原部署。真实外网、SSH 回程、NAS 反代、手机蜂窝网络、新建真实聊天、安装/升级/卸载尚未实测。构建未签名；本分支未推送，不能据本机结果声称远程 CI 已通过。

## Windows 桌面 App（2026-10-01）

- 新增桌面简体中文/英文切换与偏好持久化。14 项 Node 测试通过；实际打包 App 验证中英往返切换保留未保存主题、状态与按钮翻译、完整退出重启后恢复英文，原启停与托盘流程仍通过。五个英文页面以 820×640 CSS 像素检查无横向溢出并留存本机测试截图；运行日志保留原文。此项不代表手机网页已双语化。

- 分支 `codex/windows-desktop-app` 基于远程 `feature/desktop-ntfy` 的 `b00b503`；在独立工作目录开发，未替换原命令行部署或修改原聊天数据。
- 环境：Windows 10 build 19045 x64、Node.js 24、Electron 44.5.1、electron-builder 26.15.3、CPython 3.9.13、PyInstaller 6.20.0。
- 已本机构建 NSIS 当前用户安装包 `Codex-Mobile-Bridge-0.2.0-Windows-x64-Setup.exe` 和完整 ZIP 解压版。未使用 Windows 签名证书；安装、升级和卸载流程尚未实测。Windows 11、ARM64 和本分支 Mac 实机未验证。
- `npm run test:windows-app` 对实际 `win-unpacked` App 验证通过：中文与空格数据路径、从 PATH 移除 Python/Node 后使用内置运行时、渲染器无法访问 Node require、一键启停、运行时锁定网络字段、未登录聊天接口 401、页面及 Markdown/公式资源 200、通知配置保存且保持关闭。
- 同一检查使用 Windows 原生关闭消息验证收起到托盘后网关仍在线，第二次启动恢复原窗口，再从窗口正常停止网关。连接、通知及运行配置页面已截图检查，无横向溢出。测试使用隔离目录与端口，结束后停止测试网关并退出测试 App。
- 自动化启动 GUI 不能使用 `windowsHide:true`，否则 Windows 不暴露可关闭的主窗口；后台网关仍使用隐藏控制台。隐藏窗口时 Chromium 调试端口可能暂停，不作为网关存活信号；恢复后复用原调试连接验证窗口保留。
- `npm run test:desktop`：11 项通过，新增托盘 URL 优先级、重复操作保护、停止失败不退出、仅退出控制器及资源清理检查。Python 全量回归：70 项中 68 项通过、2 项跳过（符号链接权限、POSIX 网卡枚举）。一次复测曾出现认证测试的 WinError 10054；单项及完整复测均通过，未定位为稳定可复现问题。
- 本次没有向真实聊天发送测试任务或发布 ntfy 消息，也未重新验收真实手机、公网 HTTPS 或 SSH 链路。原 Windows 命令行外网验证见下方历史记录，不能替代本版 App 的真实外网验收。
- Windows 打包工作流已加入实际 App 冒烟检查；本分支尚未推送，不能据本机通过声称远程 CI 已通过。
## 并行连接与中英文界面（2026-10-01）

- 连接配置改为独立条目；支持局域网、一个临时 Cloudflare 入口及多个固定服务器 / NAS 入口同时启用。旧单入口配置读取时迁移，保存前不改写原文件。额外 HTTPS 地址补充用途、适用条件和自动允许列表说明。
- Mac 完整 Python 回归 95 项：92 项通过，3 项 Windows 专属测试跳过；9 项 Node 桌面检查通过。新增覆盖多入口保存/停用、端口冲突、旧配置迁移、允许源管理、日志倒序及多行堆栈、两个 SSH 转发与临时隧道同时运行、隧道等待不阻塞服务、关闭与进程创建竞争时清理。
- 真实 Electron 渲染器连接隔离 Python worker，验证三个连接条目保存、ZIP 导出、检测前置条件、未保存红点、双向语言切换及 820 像素窗口无横向溢出。截图检查了中英文网络页和英文通知教程；没有连接真实 SSH 服务器或发送通知。
- 手机浏览器 390×844 检查英文登录、聊天列表、审批卡片、消息输入、Markdown 和公式。11 项双语回归通过，覆盖草稿、选择项、自定义回答、自由回答及正文保留，已提交的审批在切换语言后保持禁用，语言切换不发送网络请求。英文模式下 18 项渐进加载回归通过。浏览器检查脚本为 `tests/i18n.test.js` 和 `tests/timeline.test.js`，使用合成聊天，不代表手机硬件实测。
- 中英文 README、架构说明及导出 ZIP 的英文部署说明已补齐。日志按来源展示，各来源内最新记录在上方，错误堆栈内部顺序保留；原始日志和聊天内容不翻译。
- Mac App 已完成本地打包；包内桌面语言与连接配置资源存在，独立端口的打包网关可提供手机页面和语言资源。此轮自动检查时 Mac 锁屏，未完成安装后原生窗口目视复核。真实服务器/NAS 的公网并行链路及 Windows 新界面仍需相应环境验收。

## 固定入口配置向导（2026-10-01，本地验证）

- 新增自有服务器 SSH 回程、NAS / Docker 入口表单；生成含实际配置的 ZIP 和部署 Agent 文本，固定源自动管理，通知可自动选择固定 URL。原局域网端口不会自动变化。
- 90 项 Python 回归中 87 项通过，3 项 Windows 专属测试跳过；9 项 Node 桌面测试通过。新增覆盖配置迁移、源管理、运行中禁止换入口、输入拒绝、通知地址优先级、SSH 状态/退避与停止、固定入口实例核对。
- 用独立数据目录运行真实 Electron 渲染器与 Python worker：保存服务器与 NAS 配置、未保存红点、导出 ZIP、未启动时拒绝检测均通过；1100 像素窗口截图已检查，820 像素最小宽度无横向溢出。未向真实服务器发出 SSH 连接、未发送通知。
- Mac App 已打包并安装到原位置；网关在原 8787 端口恢复运行，局域网 `/api/auth` 为 200 并包含新实例标识。`config.json`、`desktop.json`、`notifications.json`、`notification-watches.json` 的前后 SHA-256 相同，保留 2 个关注聊天。安装后的原生窗口确认新连接方式选择器、账号密码模式及原端口。
- 生成的两种 Compose 文件通过 `docker compose config -q`。当前没有真实服务器/NAS/域名配置，Docker daemon 未运行，未执行 Caddy/Nginx 容器、证书签发或手机蜂窝网络端到端验收。SSH 转发只做了模拟测试；Windows 新向导尚待实机验证。


## NAS 入口与新建聊天（2026-10-01）

- 新建聊天与 NAS 文档已推送 `feature/desktop-ntfy`，提交 `d7cb302`；GitHub Python 检查及 Mac/Windows 打包已通过，未合并主分支。
- 已发布的上一批通知教程、未保存红点与启动状态修复为 `b00b503`，GitHub Python 测试及 Mac/Windows 桌面构建均通过。用户确认手机收到 ntfy 通知，点击可进入对应聊天。
- Mac 79 项 Python 回归中 76 项通过、3 项 Windows 专属检查跳过；7 项 Node 桌面回归通过。新增覆盖登录/CSRF、只接受已保存项目、创建去重及重启后恢复、结果未知不重发、桌面打开失败保留 ID、远端主机与参数隔离、空聊天创建辅助进程不调用模型回合。
- 用户授权的 Mac 本机空聊天创建后，在原 App 打开并经真实 IPC 确认为 `connected=true`、`idle`、0 轮消息；provider 沿用本机配置。首次持久化探测留下的不可恢复空记录已通过 App 归档，修正后验证通过。未试发模型任务。
- 390×844 手机视口检查新建弹窗、本机/SSH 项目选择、失败提示、重试复用请求 ID、成功自动打开聊天；无横向溢出。浏览器交互使用独立模拟服务器，真实空聊天接管另行验证。
- Docker Compose 配置通过本机 `docker compose config`；HTTP 回归验证公网 Host/Origin、Secure Cookie 及未配置 Host 拒绝。当前 Docker daemon 未运行，没有运行 Nginx 容器，也没有 NAS、公网域名或手机蜂窝网络实测；教程交付不等于用户 NAS 已部署。
- 本地 Mac App 已更新；使用原配置重启后仍在 8787 提供服务，账号密码、网络设置、ntfy 配置及 2 个关注聊天的配置文件哈希保持一致。生产地址新页面与项目接口验证通过：未登录项目接口 401，登录后可读取 20 个项目（其中 5 个 SSH 项目）。未更改公网入口。
- Windows 新建和真实 SSH 新建未做实机验证；空聊天持久化及深链接接管仍依赖实际 Codex App/运行时版本。

## 桌面 App 与 ntfy 实验验证（2026-10-01）

- 通知页新增首次接入步骤、随机主题生成、测试提示词及故障排查；未保存状态用侧栏和保存栏红点提示。Mac 原生窗口使用独立临时配置验证了修改、跨页保留、保存成功清除、失败保留、改回原值清除，并检查教程排版。自动验证未向公共主题发送测试通知；用户随后确认真实手机成功收到 ntfy 通知，点击后可直接打开对应聊天。该实收反馈未指定手机系统，不代表 iOS 与 Android 均已逐一实测。
- 修复启动提示条停留在“正在启动网关”的问题：提示随就绪、停止、端口占用及启动超时更新，且不覆盖较新的保存结果。7 项 Node 检查通过；Mac 独立端口启动后，原生窗口确认提示自动变为“网关已启动，正在运行”，跨页一致。
- 独立 `feature/desktop-ntfy` 分支；正式局域网服务未被实验测试替换，仍在原 8787 端口运行。
- macOS 本地 70 项 Python 检查中 67 项通过、3 项 Windows 专属检查跳过；3 项 Node 控制器检查通过。
- 新增检查覆盖原配置与密码保留、Token 不返回界面、运行期间网络配置锁定、参数独立传递、重复启动复用、通知认证与 CSRF、无网页访问时持续关注、请求去重与重启去重、合并、失败重试、已处理请求不再重试、异步提问和本机 HTTP 推送格式。
- 真实 Electron 窗口在独立测试目录/端口完成：启动网关、配置保存、网络字段锁定、切换通知页面、停止网关、窗口截图检查。渲染页面无法访问 Node require。
- Mac arm64 `.app` 已构建；包内 Python 网关执行文件在源码目录之外作为独立进程完成配置读取、启动、重复启动复用、通知能力识别和协作停止。
- ntfy 默认关闭。用户尚未配置接收端；推送验证只使用本机模拟 HTTP 服务，没有向公共 ntfy 主题发送真实工作信息。不能据此声称 iPhone/Android 锁屏实收通过。
- Windows portable 与 Mac ZIP 均已构建并上传到 [Desktop prototype Actions](https://github.com/try2love/codex-mobile-bridge/actions/runs/36817237101)，对应代码提交 `de58b19`；[跨平台 Python 检查](https://github.com/try2love/codex-mobile-bridge/actions/runs/36817236968)也已通过。Windows 桌面 GUI 仍需实机验收。
- 当前 App 未进行 Developer ID/Windows 证书签名及 Mac 公证，作为实验构建交付。桌面模型认证、原 App 数据库与执行 owner 未被修改。
- 打包命令显式关闭自动发布，不需要 Release Token。长轮询测试等待请求线程完成清理，延迟清理的定向复现通过；POSIX 配置读取优先枚举网卡，避免主机名 DNS 阻塞，已覆盖回归测试。


## 渐进加载验证（2026-10-01）

- 默认首批 20 条、后台补足 100 条；距顶部 10 条预取更早 100 条。页面按条数与约 192 KiB 消息体预算分页，日志正文按 16000 字符分段读取。
- 后端使用游标与增量投影；原会话状态与执行路径不变。电脑端首次冷读仍需读取原始 rollout/桌面快照，分页优化的是手机传输与渲染，并未改变桌面存储格式。
- macOS：54 项 Python 测试中 51 项通过，3 项 Windows 专属测试跳过。新增检查覆盖分页连续性、追加消息、流式覆盖、正文完整读取、游标失效/跨会话隔离、认证及真实模拟 IPC 元数据。
- 浏览器：18 项渐进加载交互检查通过，包括首屏/后台补齐、并发去重、上翻锚点、阅读历史时的新消息提示、切换取消、旧响应丢弃、失败重试、历史末尾与按需正文。既有 12 项 Markdown、11 项公式检查仍通过。
- 390×844 浏览器实测长聊天及公式聊天；公式会话显示 9 处公式，其中 2 处为展示公式，页面无横向溢出。该检查使用桌面浏览器的手机尺寸，不能替代实际手机硬件验收。
- 原局域网 `http://10.21.229.139:8787/` 保持不变，原账号密码配置哈希未变。重启后验证登录、首批 20 条、再读 80 条及唯一性；新进程约 6 秒就绪。
- 新临时 HTTPS 入口经实际网络请求验证登录、分页与已连接状态。一次温缓存读取：20 条压缩约 3.2 KB / 0.55 秒，追加 80 条约 9.2 KB / 0.64 秒；内容和网络变化会影响结果。
- 本次未向真实工作聊天发送测试任务或改动模型、授权策略。Windows 渐进界面实机与真实手机蜂窝网络尚未验证；发送/授权沿用现有路径，并通过已有 IPC 回归。


验证环境：macOS、Python 3.9，桌面内置 Codex 运行时 `0.158.0-alpha.2.1`。以下为首次开源版本的验证范围；其他 App 版本需要重新验证。

本文件只记录结果与边界，不包含真实聊天 ID、私人路径、主机别名、账号凭据或聊天截图。

## 真实环境验证

| 检查 | 结果 |
| --- | --- |
| App 原生会话读取 | 收到 owner 快照及订阅后的实时 patches |
| 同会话发送 | 专用测试聊天收到网页消息，并返回预期标记 |
| 自定义 provider | 沿用已有 provider；不把模型认证复制到手机 |
| 手机问题卡片 | 回答成功进入同一 App 聊天，助手返回预期结果 |
| 模型切换 | 临时更换测试聊天的模型与推理强度，两次设置均由快照确认，随后恢复原值 |
| Skill | 手机选择已安装 Skill，App 收到原生 Skill 附件并返回预期结果 |
| SSH 历史与实时同步 | 现有远端聊天返回正确主机、工作目录、模型、provider 和历史；同一 owner 的完整历史请求成功 |
| 本地/SSH 目录 | 分别读取对应主机的模型与已安装 Skill |
| 列表交互 | 最近交互排序、项目聚合、展开/收起和主机标签经过浏览器验证 |
| HTTPS 隧道 | 真实公网入口未登录访问聊天返回 401；登录成功，Cookie 带 Secure；SSH 快照和长轮询返回正确结果 |
| 手机尺寸界面 | 390×844 CSS 像素下检查聊天、模型设置、Skill 和项目列表，截图经人工查看 |

没有为验证而修改真实工作聊天的 provider、权限策略或原始数据库。模型与 Skill 写操作仅在专用测试聊天进行。

## 自动测试

在仓库根目录执行：

```sh
python3 -B -m unittest discover -s tests -v
```

当时包含 **42 项测试**。它们使用合成会话、模拟原生 IPC 和临时本机 HTTP 服务，不调用真实模型，也不读取使用者的聊天。Windows 使用真实本机命名管道作为模拟桌面服务；macOS/Linux 使用 Unix socket。Windows 可运行 `python -B -m unittest discover -s tests -v`。

覆盖：

- 同一会话路由、provider 继承、重复消息去重及未知结果不重放。
- 增量 revision 失配恢复、历史规范化和数组 patch。
- 队列撤回与空闲时调度。
- 命令审批、过期请求拒绝、用户问题及 App 异步问题格式。
- 模型设置、Skill 原生输入及非法路径标识拒绝。
- SSH hostId 与帧版本、模型和审批目标、跨主机快照隔离。
- 项目归属、最近交互排序、跨主机合并分页与不可达主机提示。
- 登录/退出、未登录拒绝、CSRF、Host/Origin 校验、显式免密。
- HTTPS Cookie、长轮询及文件路径范围。
- 不提供任意 RPC 或私有配置下载接口。
- 旧版/来源为空的 App 聊天可见，子代理及 CLI 来源仍被排除。
- 自由输入问题的 `options: null` 能显示并向同一 owner 提交回复。
- owner 响应延迟时先显示历史，并避免重复后台连接；只读超时不宣称已提交操作。
- 非 UTF-8 重定向环境中的中文帮助、启动日志和正常停止；HTTP 启动不依赖反向 DNS。

## 2026-09-30 问题回归

- 对照 App 会话元数据确认旧来源过滤导致聊天缺失；项目中两条缺失聊天恢复可见，另有来源为空的旧桌面记录也纳入兼容。
- 将真实历史中的自由输入问题恢复到未回答状态，重现 `NoneType` 遍历异常；使用同结构的合成 IPC 卡片覆盖修复及回复路径。
- 未加载的本地/SSH 聊天原先分别等待约 7 秒/8.7 秒才返回历史。修复后的本机 HTTP 抽样中，两条本地聊天的历史返回约 0.01–0.16 秒，另一条 SSH 聊天约 0.76 秒。该数据衡量历史可读时间，不代表冷聊天已获得实时执行 owner，也不保证公网或其他环境的相同延迟。

## 验证边界

### Markdown、公式与大响应修复（2026-10-01）

- macOS 本地回归：45 项 Python 测试中 42 项通过，3 项 Windows 专属测试跳过。
- 浏览器检查：12 项 Markdown 和 11 项公式检查通过，覆盖代码保持原样、危险 HTML/TeX、文件链接、流式片段、表格与公式在窄屏内滚动。
- 390px 浏览器实测真实聊天：最后一条回复中的 9 处公式正确显示，本机提供的字体全部成功加载。
- 真实临时 HTTPS 入口：修复前约 6 MB 聊天响应被截断；启用 gzip 后传输约 1.63 MB，本次完整读取约 3.6 秒。该结果不保证其他网络的相同延迟。
- 浏览器样例位于 `tests/markdown.test.js` 和 `tests/math.test.js`，可在已加载网关页面的开发者控制台运行；这些前端检查未接入 GitHub Actions。

### Windows 适配验证（2026-09-30）

环境：Windows 10 build 19045、CPython/Anaconda 3.9.13、Codex App `26.928.1915.0`、桌面内置运行时 `0.159.0`。

实机只读检查：

- 连接 `\\.\pipe\codex-ipc`，完成原生 `initialize` 握手。
- 读取原桌面会话数据库，并通过 owner 订阅取得已连接的真实会话快照。
- 自动发现桌面运行时，读取模型目录与已安装 Skill 目录。
- 验证 Windows 启动入口能在 `py` 未配置解释器时回退到 PATH 中的 `python`。
- 独立后台实例通过 HTTP 验证：首页 200、未登录会话接口 401、账号密码登录 200、登录后列表可读且原桌面会话快照为已连接。
- 使用官方 `cloudflared 2026.9.3` Windows amd64 程序（SHA-256 与发布摘要一致），以 `--lan --tunnel` 建立 HTTP/2 临时 HTTPS 入口。通过公网域名验证：首页 200、密码登录及 Secure Cookie、未登录会话接口 401、登录后的会话列表与原桌面快照、长轮询接口 200。局域网 IP 的认证状态接口也返回 200。

本机完整测试结果：`Ran 40 tests`，`OK (skipped=1)`，即 39 项通过、1 项因缺少符号链接权限跳过。另通过前端 JavaScript 语法检查与 Git diff 空白检查。测试期间曾出现一次本机 HTTP 连接中止（WinError 10053），单项及完整复测均通过，尚未稳定复现。

自动测试增加：大尺寸 Unicode IPC 帧、重连、取消阻塞读取、缺失端点、Windows 路径大小写与最长前缀匹配、远端路径大小写隔离、UTF-8 历史与配置、带中文/空格的目录、真实子进程启动/未登录 401/正常停止、旧实例停止令牌拒绝、批处理入口及解释器回退。

Windows 不允许当前用户创建符号链接时，仅符号链接逃逸测试跳过；普通目录外文件拒绝测试仍执行。CI 已配置 Windows、macOS、Linux，其中 Windows/Linux 覆盖 Python 3.9 与 3.13；上述 Windows 实机验收未包含其他平台，当前 CI 结果见 [GitHub Actions](https://github.com/try2love/codex-mobile-bridge/actions/workflows/tests.yml)。

未向真实工作聊天发送测试消息或更改模型、权限；发送、审批、补充与队列使用命名管道模拟服务验证。Windows 真实 SSH 及手机硬件/蜂窝网络访问尚未实测；外网 HTTPS 检查由本机访问公网域名完成，不能代替手机网络验收。macOS 的既有验证记录不等同于这些 Windows 链路已通过。

### 其他边界

- 真实 SSH 工作聊天没有用于试发任务或人为制造人工审批；相应发送与授权路由使用模拟 IPC 验证。
- 真实命令/文件/临时权限审批未通过更改 auto-review 策略来强制触发；不能把模拟通过等同于所有真实审批类型都已验证。
- 停止、运行中补充和队列调度有自动测试；未为每种组合增加真实模型请求。
- 未穷举真实手机硬件、蜂窝网络、官方账号登录及所有自定义 provider。
- 一个实测环境的代理路径曾关闭隧道域名 TLS 连接，而直连及另一台主机正常；网络路径可能影响入口可达性。
- 尚不支持云聊天、SSH 文件下载及部分特殊请求。冷聊天的历史阅读不切换桌面；实际操作时可按需通过原 App 加载，但原 App 自身配置错误仍会阻止恢复。

## 2026-10-02：App 内更新（beta.5 发布前验证）

- Node：桌面和更新器共 34 项通过，包括版本顺序、签名篡改/错误密钥、平台不匹配、损坏/截断下载、来源限制、重复安装、草稿过滤、失败重试及未保存配置阻止安装。
- Python：全量 133 项，129 通过、4 个既有环境条件跳过；新增更新器 10 项覆盖解压路径/链接、真实目录替换、父进程未退出、网关实例变化、应用/网关启动失败的恢复与停止状态保持。
- macOS arm64：构建实际 ad-hoc 签名 App/ZIP。在 `.tmp/update-smoke-*` 隔离目录通过打包 App、复制的内置运行时与临时端口执行正常安装及人为破坏新版可执行文件后的回滚。两条链路均恢复网关，`config.json`、`desktop.json`、`notifications.json`、`notification-watches.json` 字节保持不变；更新页面无横向溢出，已查看截图。
- 集成测试的 Release 网络响应使用内存中的测试签名清单；安装包是实际构建 ZIP。测试验证真实替换/重启事务，未发布或下载 GitHub 上的正式新版本，不代表远程发布链路已经启用。
- 发布签名脚本已用本地受保护私钥及 App 内公钥验证两个平台清单；两个工作流 YAML 可解析。私钥未提交；发布前经授权加密保存为仓库 Actions Secret。
- Windows x64 与 macOS arm64 的打包 App 均通过 GitHub Actions 的真实升级、失败回滚和配置保留测试。运行使用合成网关数据，不向真实 Codex 聊天发送消息。

### 跨平台发布门槛

- [桌面构建与升级回滚验收](https://github.com/try2love/codex-mobile-bridge/actions/runs/36906401249)：Mac 和 Windows 均通过，包括桌面 Node 测试、更新签名/下载测试、PyInstaller/Electron 打包、真实 App 启动、HTTPS 信任验证、二维码检查、更新和回滚。
- [Python 回归检查](https://github.com/try2love/codex-mobile-bridge/actions/runs/36906401361)：Windows/Linux Python 3.9 与 3.13、macOS Python 3.13 均通过。
- 发布前修复了 Windows ZIP 路径规范化导致的测试差异，并拒绝原始路径中被 ZIP 读取器改写的名称；构建元数据显式使用 UTF-8，避免 Windows 默认编码读取中文 package.json 失败。

### 已发布的 beta.5

- [签名发布工作流](https://github.com/try2love/codex-mobile-bridge/actions/runs/36907311316) 已通过：校验版本与签名身份、重建两个平台并重复验收、生成清单、上传草稿后发布。
- [v0.2.0-beta.5 Release](https://github.com/try2love/codex-mobile-bridge/releases/tag/v0.2.0-beta.5) 为公开预发布版，含 macOS arm64 ZIP、Windows x64 Setup/ZIP、`bridge-update.json` 和 `SHA256SUMS.txt`。
- 从 Release 下载更新清单及校验文件，以 App 内置公钥验签成功。两个平台的签名版本、文件名、长度和 SHA-256，与 GitHub 对三个已上传安装包计算的摘要及校验文件一致。此核对使用 GitHub 资产摘要，没有在本机重新下载全部大文件；最终安装包启动和升级/回滚验收已由该发布工作流完成。

## 2026-10-02：网页开启计划与目标模式

- Python 全量 198 项，194 通过、4 项既有环境条件跳过；新增模式测试 16 项覆盖原 owner/SSH 路由、模型和推理强度继承、排队模式、计划执行/修改、过期请求拒绝、幂等重试、原生目标确认及未确认状态。目标确认记录持久化后，桌面清除已完成目标也不会重新显示旧的待确认请求；最后一次修改后重跑 16 项模式测试通过。
- Node 模式、通知和账号入口定向测试 14 项通过。完整桌面套件 57 项中 56 通过，二维码测试因本工作区未安装 `qrcode` 依赖而无法运行；未将该套件记为全通过。
- 浏览器合成交互 16 项通过，覆盖工作模式入参、SSH 主机路由、失败保留草稿、重试标识、计划执行/修改、重复点击及中英文状态。390×844 视口检查模式入口、计划卡片和目标状态；这不是手机硬件或蜂窝网络验收。
- 经用户明确授权，仅在已有“Codex 手机网关联调”聊天进行固定标记测试。原生计划模式完成后，网页显示计划卡片；点击执行后切回 `default`，清除待确认卡片并回复 `MOBILE_PLAN_MODE_OK`。
- 同一测试聊天从网页选择目标模式后，原生目标状态记录确认为 `complete`，objective 与提交内容一致，回复 `MOBILE_GOAL_MODE_OK`。网页显示“目标已完成”，Token 用量 1213。测试仅允许原生目标管理工具，不请求文件操作或外部访问。
- 真实测试环境为 macOS、Codex 桌面 26.928.31416（12553），沿用原会话 `gpt-6-sol` / `openai`。目标开启通过原聊天请求原生 `create_goal`，没有使用第二个 agent 或直接修改桌面数据。工具不可用时只显示未确认，不将消息送达当作目标启动成功。
- 真实发送使用独立 loopback 预览网关。未向真实 SSH 工作聊天发送任务，未修改正式网关配置、安装包或发布版本；目标暂停、恢复和预算管理未新增网页专用控件。

### 本地安装验收

- 用户随后授权本地安装。复用已有锁定版本的构建依赖后，完整桌面 Node 测试 57 项全部通过，前述 `qrcode` 缺失已解决。
- 重新构建 macOS arm64 网关和 App，检查本地签名并安装到原 `.local/apps/Codex Mobile Bridge.app`，旧包保留在忽略提交的 `.tmp/modes/` 下。没有公开发布。
- 原 8787 网关已停止并从新安装包恢复，实例标识已变化；局域网访问成功，新版 `index.html`、`app.js`、`modes.js`、`i18n.js`、`presentation.css` 的 HTTP 响应与源码逐字节一致，未登录聊天接口仍返回 401。桌面控制面板已启动。
- `config.json`、`desktop.json`、`notifications.json`、`notification-watches.json` 安装前后 SHA-256 一致。安装过程未新增模型测试消息。

## 2026-10-03：发送栏紧凑布局

- 工作模式下拉框移至发送方式与发送按钮之间，移除独立模式行；模式说明保留为悬停提示和无障碍描述。
- 320/390 像素、中英文、空闲/运行中共 8 种布局均保持同一行、顺序正确且无横向溢出；已查看手机尺寸截图。模式与显示定向测试 8 项通过。
- 重新打包并安装到原本地 App，8787 网关恢复运行；新版静态资源响应与源码一致，四份配置摘要保持不变。未发送模型测试消息或公开发布。

### 目标栏隐藏与长模型名

- 目标栏支持隐藏，并由发送键旁的“目标进度”恢复；窄屏使用目标图标。浏览器会按聊天、主机与具体目标保存当前标签页的隐藏状态，刷新和状态更新保持隐藏，新目标默认显示。隐藏与恢复不调用后端、不改变目标状态。
- 模型按钮将名称与推理强度分开，名称超长省略、推理强度保持完整。悬停可查看完整文本，原模型设置面板新增完整模型 ID，可换行阅读。
- 完整桌面 Node 测试 59 项通过，浏览器合成交互 22 项通过。320/390/900 像素、中英文、空闲/运行中共 12 种布局检查通过；另验证真实整页刷新保持隐藏、新目标默认显示，以及模型面板完整 ID。已查看目标栏、恢复按钮、窄屏长模型和完整 ID 面板截图。
- macOS arm64 新包完成签名检查并替换原本地安装，原 8787 网关和桌面面板已恢复；静态资源响应与源码一致，登录、网络、通知和关注配置摘要保持不变。未新增真实模型请求或公开发布。

### 桌面管理会话通知监控

- 桌面“手机通知 → 已关注聊天”显示会话标题、设备、目录和 ID，支持即时切换完成通知、删除监控；新增入口仍仅在手机端。运行中的修改通过现有私有本机控制通道交给同一通知管理器；停止状态可修改保存的监控，不连接或激活远程聊天。
- Python 通知、桌面、监控管理、配对与认证定向测试 58 项通过，完整桌面 Node 测试 64 项通过。覆盖按主机区分同 ID 会话、不能新增监控、离线管理、实时完成基线、取消失败重试、删除与扫描并发、过期刷新、重复点击、失败回退及切换数据目录。
- 独立数据目录中的真实 Electron 窗口通过私有 IPC 验证标题读取、开关落盘、只删除所选设备的监控、会话 SQLite 文件保持不变、保留未保存的设置草稿与空列表提示。中英文在 1100/820 像素窗口均无横向溢出，已查看截图。未向真实聊天发送模型请求或测试手机推送。
- 已构建并安装 macOS arm64 App，旧包留存于 `.tmp/watch-management/`。新包内 8 个桌面源文件与源码一致；原 8787 网关及桌面控制面板恢复运行。登录、运行及通知配置摘要保持不变，原有 5 条监控的会话、主机和完成通知开关保持不变；标题与目录允许正常补充缓存。局域网 `/api/auth` 可访问，未登录会话接口仍返回 401。

### 多附件上传与会话运行标识

- 网页发送方式左边增加附件入口，支持多选、移除、失败重试、逐聊天草稿；每条最多 10 个、单个 20 MiB、总计 100 MiB。普通文件以原始路径交给原会话，PNG/JPEG/GIF/WebP 走原生 `localImage` 输入。远端附件使用已有 SSH 别名落到远端私有目录；保留原 owner、主机及模型设置。
- 列表以绿点表示运行中，蓝点表示正常完成未查看，橙点表示失败/停止，已知运行中但断连时为灰点。打开聊天清除完成标识；刷新保留，首次历史不批量标记未读；显示设置可关闭。只被动订阅列表已发现会话，不自动导航桌面，也不为列表加载完整历史。修复订阅重试间隔推迟进入聊天后历史加载的问题，覆盖已连接与冷会话两种情况。
- Python 定向 103 项通过，完整桌面 Node 71 项通过。覆盖二进制上传认证/CSRF、文件大小与路径约束、按主机/会话隔离、同 ID 上传重试、send/queue/steer、目标原文保留、发送结果未知时不重放、状态变更、离线、未读基线和进入聊天后历史加载。远端上传使用模拟 SSH 验证脚本和路径路由。
- 独立网关中的真实浏览器通过原始 HTTP 上传两个文件；发送失败保留正文与附件，同一提交 ID 重试成功后清空草稿。验证两台模拟主机草稿隔离、单独移除、绿点转蓝、整页刷新、开关保存及进入聊天清除。禁用 `crypto.randomUUID` 后仍能上传，复用支持普通 HTTP 页面的现有 `getRandomValues` UUID 实现（[MDN](https://developer.mozilla.org/en-US/docs/Web/API/Crypto/getRandomValues)）。
- 320/390/900 像素、中英文、空闲/运行中共 12 种布局均无横向溢出，底部控件中心对齐，包含隐藏目标后的恢复按钮。已查看附件、列表状态、320 像素英文运行中和显示设置截图。临时记录位于 `.tmp/uploads-activity/`。
- 本轮未发送真实模型请求、手机推送或真实 SSH 文件上传；原生协议由隔离 IPC fixture 验证，模型实际读取附件、真实手机文件选择器和 Windows 实机仍待用户试用。上传副本保留在网关/远端数据目录，当前不自动清理。
- 已构建、签名检查并安装 macOS arm64 本地 App；旧包备份在 `.tmp/uploads-activity/previous-app-20261003-015127.app`。原端口 8787 恢复，新运行时 PID 37240、桌面面板 PID 37257。8 个网页资源与源码一致，登录/运行/通知配置摘要以及 5 条监控的主机、会话和完成开关保持不变。局域网接口可访问，未登录会话接口仍为 401；工具返回后独立检查进程与接口仍正常。已关闭隔离测试浏览器和预览服务，未提交或公开发布。

### 官方登录 Fast 模式

- 模型面板根据聊天所在主机的官方登录、模型 serviceTiers、工作区限制显示 Fast 开关。保存前刷新能力；开启使用模型提供的 wire ID，关闭明确发送 `default`。未操作开关时省略速度字段，保留原有速度档位。
- 设置通过原 owner 的 `thread-follower-update-thread-settings` 写入下一轮设置，保留账号、provider、工作目录及权限；网页读取真实 `latestThreadSettings.serviceTier`，并接收桌面状态变化。没有额外模型任务或全局配置写入。
- Python 定向回归 100 项、完整桌面 Node 测试 75 项通过。覆盖登录与服务提供商限制、模型与工作区限制、旧运行时降级、显式标准速度、未操作时保留 Ultrafast、远端路由、HTTP 类型校验、原生拒绝和状态确认。
- 本机真实运行时只读查询得到 8 个模型及 Fast 能力；当前官方登录可用，wire ID 为 `priority`。浏览器使用隔离的本地/远端 IPC fixture，验证开启、关闭、整页刷新回读、桌面外部改动同步、保存失败保留选择、权限收回、远端账号隔离、运行中下一轮设置、重复提交及切换聊天竞态。
- 320/390/900 像素中英文共 6 种布局无横向溢出；已查看 390 像素中文和 320 像素中英文截图。测试证据位于 `.tmp/fast-mode/`。
- 未改变真实聊天的 Fast 设置，未运行真实付费模型任务；实际速度与额度消耗、真实 SSH Fast 请求及 Windows 实机未验证。
- macOS arm64 本地包构建和签名检查通过，已原位安装；旧包备份 `.tmp/fast-mode/previous-app-20261003-021529.app`。原 8787 网关 PID 57374、面板 PID 57404，局域网可访问；9 份网页资源和远端注入用 catalog.py 与源码一致。配置摘要、5 条监控保持，未登录会话接口返回 401；工具返回后独立存活检查通过。隔离浏览器和预览已关闭，未提交或公开发布。


## PR #8 本地修订验收（2026-10-04，未发布）

- 隔离 fixture 覆盖连续两次暂停/恢复、同名重建后关闭、未知写入不重放、sent 重启恢复、暂停撤销排队启动、原生读取失败不派发、修改后保持暂停与保留预算、陈旧网页操作拒绝及语言切换重试。
- 附件覆盖纯桌面图片预览标识/路径移除，以及读取时上传目录符号链接逃逸的拒绝。
- 当前安装的桌面 Codex 运行时使用独立 CODEX_HOME 验证 get/set/clear、修改 objective、状态和预算；未发送模型 turn，未操作现有聊天。
- 真正的桌面 owner 持续执行、手机操作、provider/审批归属和跨平台安装验收仍须人工确认；不能将隔离测试等同于完整实机验收。此修订仅本地测试，未推送或发布。

本轮验证：Python 全套 375 项通过（其中 4 项平台条件跳过），最后补充的 Goal/HTTP/RPC 定向 21 项通过；桌面/前端 124 项通过。合成网页验证了手机尺寸下暂停、编辑保存、连续恢复与关闭。macOS arm64 临时 App 已构建，签名完整性、包内网页源码一致性及独立目录 snapshot 已验证；窗口自动化读取超时，真实聊天联动交由用户验收。


### PR8 用户验收反馈优化（2026-10-04，本地待验收）

- 完整 Python 回归 383 项，379 通过、4 项平台相关跳过；随后追加冷会话 Goal 暂停测试，13 项 Goal 生命周期回归通过；保存历史与快速 owner 快照并发的 2 项回归通过。Node 桌面/网页测试 127 项通过，包含计划意见不能被执行按钮忽略、最近排序与独立通知选择。
- 合成 2,000 轮约 40.5 MB 的 rollout：全量读取和 timeline 投影约 128 ms；近期 20 轮约 4.6 ms，缓存读取约 0.9 ms。注入 500 ms 历史等待的 Goal 暂停夹具，从约 512 ms 降至 0.6 ms，且原生状态确认通过。该结果不代表真实网络、SSH 或旧聊天的端到端时延。
- ego-browser 在 390×844 检查真实网页资源与隔离 HTTP/假桌面 IPC：v1.3 首页分组和归档复选框；三个发送方式和三个工作模式；主页快捷入口隐藏后仍可从设置打开；全局及单会话通知保存；计划意见使执行按钮禁用、修改按钮突出，并按修改路径发送；旧会话立即排到最近列表顶部。手机截图无横向溢出。
- 临时测试 App 与其 18788 网关已停止；正式 8787 网关保持运行。新 arm64 临时包仅供下一轮验收，不推送、不合并、不替换正式安装。
- 未向真实模型会话发送任务或向 Bark/ntfy 发送通知。真实 Goal 调度联动、真实旧会话体感、远端 SSH 与手机通知实收仍待用户验收。


## Local connection setup preview — 2026-10-05

Local implementation based on v1.3.3, not published. New configurations enable address notifications; saved opt-outs remain unchanged. Desktop builds include a locked, SHA-256-verified cloudflared binary for each target architecture. New profiles support SSH host/user/port, password/private-key/agent authentication, host-key confirmation, Ubuntu/Debian Caddy deployment, and remotely managed Cloudflare tunnels. Existing OpenSSH aliases remain supported.

Validation:
- Python suite: 417 tests run, 4 skipped; later affected-path regression: 54 tests passed.
- Desktop suite: 131 tests passed.
- Loopback Paramiko server: unknown-host rejection before password authentication, explicit trust, changed-key rejection before authentication, encrypted private-key authentication, actual bytes over loopback reverse forwarding, and shutdown.
- Native-vault adapter: isolated mock checks for credential separation, errors without plaintext fallback, and secrets excluded from ordinary configuration. The user's real system credential store was not modified.
- Named-tunnel runner: token absent from command arguments/status files, passed only in the child environment; provider output is not persisted. No real Cloudflare account or tunnel was used.
- Real source and packaged Electron windows: clean-data defaults, bundled executable/version detection, SSH fields, fixed-domain form, Chinese/English rendering, private IPC, and isolated gateway start/stop. Screenshots inspected under `.tmp/`.
- Final affected-path checks after export/vault adjustments: 41 Python tests and 44 desktop tests passed. Packaged Paramiko/cryptography completed an actual loopback SSH host-key exchange before authentication.
- Apple Silicon package: native executable architecture, deep ad-hoc signature integrity, cloudflared execution, bundled HTTPS roots and rejection of untrusted certificates. No notarization claim.

One-click deployment is implemented, with shell syntax checking and local tests of configuration guards/result semantics. It has not been exercised against a real Ubuntu/Debian server or a live DNS/certificate authority deployment. Windows, Linux and Intel Mac build paths were updated but not executed in this local run. End-to-end phone access, OS credential-store permission prompts and actual fixed Cloudflare reconnection require user-environment validation. No GitHub push, release or existing-install replacement was performed.

## Local preview feedback fixes — 2026-10-06

- Reproduced the reported SSH-password error with an enabled Cloudflare profile whose default `sshAuth` was `password`. Startup now checks SSH passwords only for server profiles. Regressions cover Cloudflare alone, disabled/deleted SSH profiles, and saved-password SSH preflight followed by mixed-profile startup.
- Validation returns a field and connection ID over private IPC. The renderer switches tabs, opens enclosing details, scrolls and focuses the exact field. Short-lived results use a dismissible fixed toast with a 10-second progress bar; gateway status stays persistent. SSH preflight results remain in the relevant card alongside current tunnel status.
- Saved connection and notification credentials remain masked, with a reveal button. They are read through an authorized private IPC call, excluded from ordinary snapshots, and unchanged displayed secrets are not resubmitted to a new notification destination. Session-only credentials survive renderer reload and clear actions empty the fields. New gateway login passwords remain in the current renderer session; legacy one-way password hashes cannot be recovered after restart. The existing initial-login file remains readable when present.
- SSH key selection requests `showHiddenFiles` and defaults to the user's `.ssh` directory, per current Electron documentation. The native dialog options were verified through the real IPC handler with a stubbed dialog; no personal private key was read.
- Verification: 57 affected Python tests passed; 131 desktop tests passed; real source Electron workflow verified focus, progress duration, manual dismissal, expiry, masked/revealed credential retention, renderer reload, clear actions and Cloudflare-only launch. Loopback SSH authentication used a synthetic password with a mocked native vault and preflight command output; no real server configuration was changed.
- The rebuilt macOS arm64 preview passed actual packaged UI/IPC validation, retained-token and Cloudflare-only start/stop tests, bundled cloudflared version checks, architecture/signature checks and HTTPS trust checks. A no-op local connector was used for enabled-tunnel launch tests; these are not evidence of live Cloudflare connectivity.
- Final DMG: 165,393,840 bytes. Local artifact: `dist/local-preview/Codex-Mobile-Bridge-1.3.3-macOS-arm64.dmg`. No GitHub push, publication, installation replacement, DNS change or real native-vault write. Real Cloudflare/phone access and remote deployment remain unverified.

## Fixed-domain onboarding and runtime settings — 2026-10-06 (local)

- The user confirmed their Cloudflare fixed tunnel is now accessible. This is user-reported live acceptance of that route, not a new end-to-end network test performed in this change.
- Added a complete domain-to-phone guide in `docs/fixed-domain.md`, a six-step expandable App guide and a bilingual product-site Cloudflare route. The instructions cover registrar nameservers, Active status, the connector token, the local HTTP route, DNS creation and separate desktop/mobile-data verification.
- Clarified that ordinary SSH users can maintain a high-port loopback reverse tunnel; root/sudo is required only for the existing system-level HTTPS installation. No changes were made to existing servers, SSH accounts, DNS or active tunnels.
- Runtime settings now lead with startup/data controls and the bundled Cloudflare status. Custom paths, IPC overrides and installer/repair actions remain available in collapsed advanced sections. Removed the fixed-entry label that incorrectly implied every fixed domain needs server deployment.
- Validation: 44 existing desktop tests passed; real Electron UI with an isolated data directory checked collapsed/reachable repair controls, six guide steps and English translations. Chinese runtime/guide screenshots inspected. The local product page was checked in ego-browser: the new route switches correctly, all six steps render, English translation is complete, and there is no horizontal overflow at the tested desktop viewport. No real token or remote server was used for these UI checks.
- Built a separate macOS arm64 preview at `dist/domain-guide-preview/mac-arm64/Codex Mobile Bridge Preview.app`. Ad-hoc signature verification passed; packaged UI files match the updated source. An isolated packaged launch verified the guide, collapsed advanced controls and bundled cloudflared 2026.9.3 execution without starting a gateway. No GitHub push or website publication was performed.

## Local SSH setup with manual administrator steps (2026-10-06)

- Replaced automatic server installation with three stages: manual server preparation, SSH sign-in check, and connection plus fixed-entry verification. Removed sudo controls and the remote installation implementation; both desktop IPC and backend reject the former deployment action before opening an SSH connection.
- SSH inspection authenticates and resolves DNS locally without executing remote commands. Successful sign-in explicitly leaves forwarding permissions and HTTPS access unverified. Existing saved SSH settings remain usable; obsolete per-connection sudo settings are discarded when saved.
- Added `docs/server-ssh.md` and updated the App, product page, READMEs, and generated references. Server setup copy instructs the user to perform administrative commands manually; it no longer requests automated Agent deployment. Public examples use `try2love` and the explicitly illustrative domain.
- Validation: 47 Python tests passed for connection setup, desktop settings and fixed entries; 44 desktop Node tests passed. Isolated loopback SSH tests exercised authentication and real byte forwarding. Tests cover removed-action rejection, sign-in without remote commands, configuration migration and manual export instructions.
- Rebuilt the local macOS arm64 preview, verified its signature and packaged UI/source consistency, and launched it with isolated temporary data. Verified Chinese/English setup steps, absence of sudo/deploy controls, rejection by both packaged IPC and backend, and manual export text. Inspected the Chinese screenshot. No real server or public HTTPS deployment was tested in this change; the test App did not start a gateway.
- No GitHub push or publication was performed.

## Local login security and setup usability (2026-10-06)

- Web sign-in now defaults to a seven-day remembered login using an HttpOnly cookie, without storing the plaintext password. Unchecking it uses a browser-session cookie; the existing standard server lifetime and QR lifetime remain available. Remembered expiry is absolute and does not slide on refresh.
- Five consecutive failed passwords from the same canonical client IP cause a durable automatic block and revoke that IP's sessions. Counts survive restart; successful sign-in resets the count. Concurrent requests cannot hash more than five guesses before blocking. The web UI shows remaining attempts and blocked state; only private desktop device management can unblock/reset. Existing trusted-proxy address handling is retained and tested against direct header spoofing.
- Security alerts use the existing enabled phone channels, with a default-on independent switch, delivery deduplication and retry. Notification tests use mocked senders; no real phone notification was sent during this verification.
- Reproduced a saved disabled SSH profile's check button remaining disabled, with no pending edits or busy operation. Removed the enablement requirement for inspection in both renderer and backend, while keeping connection startup disabled. Added a clipboard-only, read-only server inspection prompt, including current non-secret settings and explicit no-sudo/no-mutation instructions.
- Changed dismissible desktop feedback/progress to five seconds. Added the product-page Cloudflare walkthrough link and local deep-link handling; the online site remains unpublished.
- Tests: 97 targeted Python tests plus 29 existing HTTP/pairing regressions passed; 44 desktop Node tests passed. Real isolated desktop UI checks covered disabled-profile inspection, prompt copying (mocked clipboard), dismiss/expiry timing and the website target (mocked external opening).
- Real isolated mobile-page and desktop-window checks passed for remaining counts, blocked reload, desktop unblock, seven-day cookie, restart persistence, unchecked session cookie and narrow-screen overflow. Repeated against the packaged gateway runtime. Screenshots inspected for the blocked phone view and desktop unblock controls. No real Codex chat, remote server, DNS setting or production gateway was changed.
- Updated the local macOS arm64 preview; no commit, push, Release or website publication.

## Team Orchestrator 阶段二待人工验证项 — 2026-10-25（留位）

以下交互属生产时序，集成测试环境不装配相应组件（internal/httpd 的 team 集成测试用独立伪 Agent 进程，无 accpool 账号池与 poolhooks 钩子），留待真实网关手测记录：

- quota 停靠与账号池自动切换的任务级交互：poolhooks 在 quota 错误时切账号并按 ResumeAfterSwitchPrompt 续跑成员会话（internal/acpruntime），任务停靠后 watcher no-op、续跑产出保留在原会话 timeline；阶段二不自动认领续跑 turn（续跑文本不含任务幂等键），resume 后 attempt+1 重派与续跑产出各自独立可审计（internal/team/runner.go stopTaskBlocked 注释的显式定式）。
- 真实 provider 的 429/Retry-After 行为：AIMD 的 Retry-After 解析与冷却在生产错误文本上验证（集成测试用伪 Agent 的固定哨兵文本覆盖同一分类路径）。
- 验证闸门在真实仓库上跑 `make check`/`go test` 的退出码与输出截断展示（集成测试用临时 Makefile 固定 argv 覆盖同一执行路径）。

Run ID / 重启点 / 最终状态的完整验收记录格式见 docs/team-orchestration-plan.md §13.3。
