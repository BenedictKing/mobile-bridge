<p align="center">
  <img src="site/assets/icon.png" alt="Mobile / Bridge" width="112" height="112">
</p>

# Mobile / Bridge · 手机网关

[简体中文](README.md) · [English](README_EN.md)

**[双语介绍与使用演示 ↗](https://BenedictKing.github.io/mobile-bridge/?lang=zh)** · **[获取网关](https://github.com/BenedictKing/mobile-bridge/releases)**

在手机浏览器里，继续电脑 **Codex App 已有的聊天**，或在已保存项目及自定义本机目录中新建聊天。除 Codex 外，也可通过 ACP 运行时接入 Kimi、Claude Code、MiniMax、DeepSeek、ZCode、OpenCode、WorkBuddy 等 Agent，并支持团队编排、账号池与会话迁移，详见[多 Agent](#multi-agent)一节。

手机与电脑打开同一个会话，查看回复、发送消息、选择模型与 Skill、回应待确认操作。本地任务继续在原电脑执行；模型请求沿用该会话的提供商与认证配置。Codex 会话由 Codex App 持有，其他 ACP Agent 由网关子进程执行；桌面 App 已保存的 SSH 远程会话目前只能在手机查看列表与历史，发送等操作尚未接入。

**不要求手机登录与电脑相同的 OpenAI 账号。** 网关提供独立的账号密码登录，也支持显式开启免密访问。可以通过局域网、临时 HTTPS 隧道或自己的反向代理连接。

> 社区项目，与 OpenAI 无隶属关系。网关支持 macOS、Windows 与 Linux；Codex 会话可通过 Codex CLI（Unix）或 Codex App 内部 IPC 接入，其他 Agent 经 ACP 运行时接入。各平台的实测范围见 [验证记录](VERIFICATION.md)。App 与各 Agent CLI 更新后可能需要适配。

### 支持的 Agent 与 ACP 接入

内置支持 **Codex、Kimi、MiniMax mcode、Claude Code、DeepSeek Harness、ZCode、OpenCode、WorkBuddy（CodeBuddy）**，也可接入自建的 **acp-agent**（装好并写好配置文件即自动发现）。八类内置 Agent 共用会话列表、历史、发送、审批、中断、排队和通知界面；差异能力按下表展示，完整协议约束以 [ARCHITECTURE 能力矩阵](ARCHITECTURE.md#能力矩阵)为准。

| Agent | 接入方式 | 差异化能力 | 重要边界 |
| --- | --- | --- | --- |
| Codex | 原生 App / CLI | 模型与档位、原生 Skill、Plan、原生 Goal、Fast、编辑与原生分支 | App 会话由原桌面 owner 持有 |
| Kimi | ACP | Plan、斜杠命令 Skill、托管 Goal、账号池 | 不支持 steer；Skill 每次一条 |
| MiniMax mcode | ACP | 动态模型档位、Plan、扩展 steer / Goal、账号池 | 不提供 Skill 选择 |
| Claude Code | ACP 包装层 | 模型与 effort、Plan、steer、斜杠命令 Skill、托管 Goal | 不提供账号池 |
| DeepSeek Harness | ACP 包装层 | 模型与 effort、权限、Plan、steer、斜杠命令 Skill、托管 Goal | 不提供账号池 |
| ZCode | ACP 包装层 | 动态模型档位、Plan、斜杠命令 Skill、托管 Goal、账号池与重置卡 | 不支持 steer |
| OpenCode | CLI 自带 ACP | 模型变体、Plan、斜杠命令 Skill、托管 Goal | 不支持 steer / Fast；Skill 每次一条 |
| WorkBuddy（CodeBuddy） | `codebuddy --acp` | 新建会话、托管 Goal、账号池 | 模型、Plan、分支等部分能力尚未验证 |
| 自定义 acp-agent | PATH 上的 `acp-agent` + 用户配置文件，或显式 `ACP_AGENT_BIN` / `ACP_AGENT_REVIEW_BIN` | 独立执行成员与审核成员 | 角色使用独立状态目录，不建议担任团队 Lead |

安装、登录、环境变量、Agent Host 和账号池操作见[多 Agent 使用说明](#multi-agent)。“已接入”不等于所有客户端都具有原生桌面控制或相同能力；未验证项目不会按已支持宣传。

网关整体结构与关键状态见 [项目级运行图册](docs/system-runtime-diagrams.md)；团队编排的执行/恢复流程与状态转换见 [团队编排运行图册](docs/team-runtime-diagrams.md)。各功能域的现行行为、异常边界与验收标准见 [特性文档总索引](docs/specs/README.md)。

## 消息编辑、分支与复制

- 用户消息下方可复制内容。最近一条选择「编辑并重新发送」；更早的消息选择「编辑并新建分支」，原会话保留。
- 在回复里划选一段文字会浮出「评论」，点一下就把选中内容作为引用写进输入框，直接对着这段写修改意见，不用先复制粘贴。引用只认同一条消息内的选区，发出去就是普通 Markdown 引用块。
- 已完成的回答下选择「从这里分支」，新会话保留截至该轮的历史，等待你继续输入。聊天详情中可返回来源会话。
- 回复支持完整 Markdown 复制，代码块单独复制；长回复自动读取完整正文。浏览器限制剪贴板时显示可选中的文本，支持系统复制操作。
- 原地编辑要求任务已停止，会重新生成回答。编辑和分支不会撤销既有文件修改；新旧会话共享工作目录。
- 分支在 Codex 会话上使用运行时原生能力，需要同时支持指定轮次与目标续跑延迟；旧版会提示更新 Codex App。ACP 会话没有原生会话复制，分支由网关在同一 Agent、同一工作目录新建会话，并把截至所选轮次的转录作为首条消息注入。复制与最近消息编辑不受此分支能力限制。创建分支不会主动发送模型请求。
- 结果不确定时先检查聊天列表，重复提交同一请求不会再次执行。分支已创建但连接失败时，修改保留为该分支的编辑草稿。

## 快速开始

网关是单一 Go 二进制：在运行 Agent 的电脑上启动，手机浏览器打开地址即可使用，无需 Python 或 Node.js。从源码构建运行（需要 Go），或从 Release 直接下载五平台网关二进制（`gateway-<系统>-<架构>`）运行。

```bash
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
make build-gateway-package   # 产物 dist/gateway/codex-mobile-gateway
./dist/gateway/codex-mobile-gateway
```

macOS 检出源码后也可 `make start` 以 launchd 常驻托管（`make stop` 停止、`make status` 查看状态）。网关接受 `--data-dir`、`--port`、`--codex-home`、`--ipc-path`、`--codex-bin` 参数。浏览器下载的网关二进制首次运行若被 macOS 拦截，核对 SHA-256 后执行 `xattr -d com.apple.quarantine <文件>` 放行。

1. 在电脑上打开原来的 **Codex App**（只用其他 Agent 时改为确认对应 CLI 已安装并登录），再启动网关。首次启动会在数据目录（默认 `.local`）生成 `config.json` 与 `首次登录.txt`（账号 `admin` 与随机密码）。
2. 手机连接同一局域网，浏览器打开 `http://<电脑 IP>:8787`，用 `首次登录.txt` 中的凭据登录。
3. 在手机网页选择已有聊天或新建聊天，即可继续交互。使用期间保持电脑唤醒与网关运行；Codex 会话另需 Codex App 运行，其他 Agent 只需对应 CLI 已安装并登录。

Android 原生容器支持热点网络下自动发现局域网网关并加速读取，无需证书或修改 DNS；可直接从 [Releases](https://github.com/BenedictKing/mobile-bridge/releases) 下载 `mobile-bridge-android-debug.apk`（debug 签名），或 `make android-build` 自行构建，详见 [Android 使用说明](docs/android.md)。

iOS 原生容器复用同一套网关网页，已接入上游的多电脑、Keychain、信道、通知、下载和 Live Activity 壳；Releases 提供未签名 `mobile-bridge-<version>-iOS-unsigned.ipa`，需自行签名安装，当前网关端到端支持范围与待补 API 见 [iOS 使用说明](docs/ios.md)。构建与签名也见该文档。

需要外网访问时，可配置临时 HTTPS 隧道、自有服务器或 NAS 反向代理（`cloudflared` 需自行安装），详见[连接方式说明](#connections)。自定义部署或需要 Agent 协助时，使用后面的[部署 Agent 执行说明](#agent-deployment)。

### 手机阅读与显示设置

- 对话页收拢顶部导航，点击标题可查看完整名称、项目、运行设备和模型信息。
- 点击模型、提醒、Skill 右侧的箭头，可收起或展开下方输入框与发送/停止栏。收起保留草稿，发送成功不会自动收起；失败时展开错误提示。
- 草稿仅保存在当前浏览器的 `localStorage`，包含正文、光标、工作模式和 Skill，不包含可复用的本地文件句柄；重新打开页面或同会话时间线后恢复。发送成功只清除未被再次编辑的草稿版本，退出登录会清理本网关草稿。共享设备使用后请退出，不要把敏感内容长期留在草稿中。
- 在右上角 **“··· → 显示设置”** 独立开关 **思考摘要**、**执行过程**。执行过程包含命令、工具调用、文件变更与中途进度说明；关闭两项可专注阅读回复。用户消息、错误和待确认卡片仍保留；缺少阶段标记的旧回复也会显示。
- 可选浅色、深色或跟随系统，自定义强调色、正文字号、代码字号和阅读间距。设置即时生效并保存在当前浏览器；电脑网页同样可用。

### 多账号与 API 切换

「账号与接入」面板可添加官方账号、自定义 API 或扫描导入本机配置；添加、修改与删除在电脑端完成，手机与浏览器端切换已保存的接入。切换会重启官方 Codex 桌面应用，Bridge 网关保持运行。当前接入置顶；官方账号旁显示额度与重置卡数量，API 聊天按上游提供模型列表。参见[使用与恢复说明](docs/account-switching.md)。

「账号与接入」面板可扫描当前或指定 Codex 数据目录，选择导入已有官方凭据、API 提供商和 profiles；API 表单支持从上游获取模型列表并选择默认模型，也可手动填写。

### 官方账号额度与重置卡

启动新版网关后，手机聊天列表会显示「账户与额度」。仅在此电脑使用官方 ChatGPT 登录时显示可点击入口；手机端在 API Key 或第三方提供商模式显示不可点击的“API 接入”，未登录时显示对应状态。首次进入自动读取，临时失败会自动重试。额度属于此电脑的账号，不随 SSH 聊天切换。

可查看剩余百分比、恢复时间和可用重置卡。缺失的数据会标为暂未提供。使用重置卡前需在 Codex 桌面设置允许额度重置，并逐次确认；请求中断后可重试原请求，不会重新生成消费标识。账号凭据由本机 Codex 运行时管理，不传给手机。

### 登录有效期与设备管理

- 网页登录默认勾选 **记住密码（7 天免登录）**：保存登录 Cookie，不保存明文密码，7 天后需重新登录；取消勾选使用浏览器会话 Cookie。
- 同一 IP **连续输错 5 次即自动封禁**，网页显示剩余次数，失败计数与封禁记录在重启后保留。正确登录会重置连续失败次数；封禁与登录记录保存在数据目录 `auth-sessions.json`，删除该文件并重启网关可清空全部登录与封禁记录。
- 登录安全通知默认开启（`notifications.json` 的 `securityEnabled`），封禁时通过已启用的 Bark、ntfy 发送通知；关闭通知不关闭封禁。
- 普通登录有效期在 `~/.mobile-bridge/config.json` 的 `auth.sessionHours` 设置（默认 12 小时），重启网关生效；修改账号、密码或有效期会撤销此前登录。网关重启保留未过期登录。
- `0` 表示不自动过期。浏览器仍可能清理长期未使用的 Cookie；退出登录、清除浏览器数据或更换访问域名后需要重新验证。
- 网页无法读取手机网卡 MAC，iPhone 还可能使用轮换的私有 MAC。记录代表浏览器登录，并非不可变的硬件身份。手机切换网络可能更换 IP；多个设备共用公网 IP 时会一起受 IP 规则影响。
- 局域网直连使用连接来源 IP。本机 HTTPS 隧道受信任；NAS 等外部反向代理须经可信代理配置，正确追加或覆盖 `X-Forwarded-For`；网关只从可信来源读取转发头。未转发客户端地址时会标注代理 IP，封禁代理 IP 会影响其所有客户端。

<a id="connections"></a>

### 固定域名、自有服务器和 NAS / Docker

连接在 `~/.mobile-bridge/config.json` 的 `connections` 中配置，每条可命名、启用或停用；局域网与临时 Cloudflare、多个自有服务器 / NAS 入口可同时启用。一个网关只需一个临时 Cloudflare 入口；同一 SSH 目标的不同配置须使用不同回环端口。正在运行时请先停止网关再改配置，保存后重新启动；不会自动更换原局域网端口。

| 方式 | 适用场景 | 首次配置 |
| --- | --- | --- |
| 仅局域网 | 手机与电脑在同一网络 | 保留局域网开关与端口 |
| 临时 HTTPS | 无域名，愿意使用 Cloudflare | 启用连接并启动；使用已安装的 cloudflared |
| Cloudflare 固定隧道 | 有私人域名，没有服务器 | 在 Cloudflare 配置 DNS 与公开主机名，填写域名和 Tunnel Token |
| 自有服务器 + SSH | 有 Linux 公网服务器和域名；电脑在校园网或 NAT 后 | 按教程手动准备 HTTPS 与转发权限，再填普通用户 SSH 配置、检查登录并启动连接 |
| NAS / 已有反代 / Docker | NAS 已能访问电脑，已有域名和 HTTPS 反代 | 填固定 HTTPS 地址、NAS 可达的电脑 HTTP 地址；直接反代或使用 Nginx Docker 包 |

本文使用 `your-user` 作为示例用户名，`https://codex.example.com` 作为示例地址，仅用于配置演示，不代表可访问的演示站点；请替换为自己的配置。

**只有域名、没有服务器？** 阅读[固定域名完整教程](docs/fixed-domain.md)：从注册商修改 NS、创建 Cloudflare 隧道、填写 Token 到手机蜂窝网络验收，也包括常见错误排查。

自有服务器方案：`手机 → 服务器 HTTPS → 服务器回环端口 → SSH → 电脑网关 → 原 Codex App`。SSH 随网关启停、断线自动重试，不占用电脑 LAN 端口以外的新监听端口。支持密码、本地私钥（含口令）、SSH Agent 和已有 SSH 配置；保存配置后核对主机指纹，指纹改变会拒绝连接。旧系统 SSH 别名继续兼容。密码和 Token 不写入普通配置；服务器需允许远程转发、保持回环绑定；自动证书方案需 DNS 指向服务器，80/443 可达且空闲。已有反代占用 80/443 时，把上游指向网关地址接入现有站点。

**SSH 日常连接不要求 root。** 使用普通用户（例如 `your-user`），按[服务器 SSH 分步教程](docs/server-ssh.md)完成：① 手动准备 DNS、HTTPS 和转发权限；② 保存配置并检查 SSH 登录；③ 启动连接、检测固定入口，再用手机蜂窝网络验收。

服务器软件安装、防火墙及 SSH 权限配置由用户或管理员手动完成。网关不接收 sudo 密码、不执行远端安装命令；已有网站接入原反向代理。SSH 登录通过只代表认证成功，不代表转发权限或公网入口已经可用。

只有私人域名时，选择 **固定域名 · Cloudflare Tunnel**：通常先将域名 DNS 托管到 Cloudflare（注册商不必迁移），创建隧道并添加公开主机名，如 `codex.example.com` → `http://localhost:8787`，在配置中保存域名和 Tunnel Token 后启动。Token 仅运行已有隧道，不自动创建 DNS；不需要公网服务器或电脑入站端口。建议独立子域名，不使用 `/codex/` 路径。电脑、Codex App 和网关仍需在线。

NAS 方案：Docker 只部署 HTTP 入口，原电脑仍需保持唤醒并运行 Codex App 与网关。NAS 反代已有 HTTPS 时可直接转发到电脑，通常无需增加容器。跨网络且不互通时，仅填写域名无法连接，应选择服务器 SSH 方案或先准备可用 VPN 路由。详见 [NAS 部署说明](deploy/nas/README.md)。

启动后核验 HTTPS 返回的是当前网关实例（而非其他服务），仍需手机关闭 Wi-Fi 后用蜂窝网络验证。通知跳转地址留空时优先使用第一个启用的固定地址，再选临时 HTTPS 或局域网；也可在 `notifications.json` 的 `clickBase` 明确指定。域名和服务器费用由所选服务商决定，本项目不会代购或自动开通资源。

### 按网卡选择访问地址

网关默认监听 `127.0.0.1` 与所有网卡的非链路本地 IPv4 地址。需要排除 WSL、VMware 等虚拟网卡时，在数据目录 `desktop.json` 中将 `lanAddresses` 设为要监听的 IPv4 地址列表（停止网关后修改，重启生效）；绑定到具体 IP 时，DHCP 地址变化后需重新修改。`lan` 置 `false` 时仅监听 `127.0.0.1`；`localAccess` 置 `false` 时不监听本机回环。关闭局域网不影响已配置的外网入口。

### 额外 HTTPS 地址有什么用？

这是网关的 **访问地址允许列表**。只有已经在其他地方配置好反向代理或隧道、希望额外域名访问同一网关时，才需要填写，例如 `https://codex.example.com`，每行一个，不含路径。

填写域名不会建立隧道、配置 DNS 或申请证书。代理必须能到达电脑网关，并保留该域名的 Host 请求头。只用局域网或临时 Cloudflare 时留空即可。

### 中英文界面

手机网页顶部有 **Language / 语言** 选择器，会记住选择。无需重启网关；切换时保留消息草稿和待确认表单的输入。翻译仅覆盖界面文案，聊天原文、模型 / Skill 内容、命令和日志原文保持不变。

### 配置手机通知：Bark 与 ntfy

通知通道在数据目录的 `notifications.json` 中配置（发送时读取，修改保存后生效）。主要配置键：Bark 用 `barkEnabled` / `barkServer`（默认 `https://api.day.app`）/ `barkKey`；ntfy 用 `enabled` / `server`（默认 `https://ntfy.sh`）/ `topic` / `token`；通知跳转地址与标题隐私用 `clickBase` / `includeTitle`。

1. **iPhone 推荐 Bark**：安装 Bark 并允许通知。例如手机展示 `https://api.day.app/你的密钥`，`barkServer` 填 `https://api.day.app`，`barkKey` 只填密钥。也支持自建服务；手机须在对应服务器注册。参阅 [Bark 官方说明](https://bark.day.app/#/tutorial)。
2. **Android 使用 ntfy**：安装 ntfy 并允许系统通知、锁屏显示和后台运行。首次测试可用 `https://ntfy.sh`：`topic` 填随机长主题，在手机 ntfy 订阅相同的服务和完整主题名，公共匿名主题的 `token` 留空。主题自动创建，无需单独注册。匿名主题没有访问控制，知道名字的人可读写；使用随机长名称并保持聊天标题关闭。正式使用可选择受访问控制保护的主题，按服务要求填写 Token。
3. 启用需要的通道并保存。两个通道可单独启用或同时开启，接收相同的会话提醒；服务器接受请求不等于手机已经收到。
4. 启动网关，在网页 **设置 → 全会话通知** 分别选择请求处理通知和运行完毕通知。新配置默认开启请求处理通知、关闭运行完毕通知；必须先配置并开启至少一个推送通道。
5. 新出现的命令、文件、权限请求或提问会触发通知；点击通知回到该聊天，沿用网页登录与确认卡片。
6. 每个聊天的 **提醒** 中，两类通知均可选择 **跟随全局设置、开启、关闭**，彼此独立；升级时保留已有关注聊天的明确选择。完成通知从首次实时连接建立边界，失败、手动停止和开启前已结束的历史不触发。
7. 已关注聊天的监控随网关保存；在对应聊天的 **提醒** 中可关闭单会话通知。远程会话显示最近获取的名称，尚未获取时保留设备和会话 ID。

被关注聊天在手机网页关闭后继续监听，前提是电脑、网关、原 Codex App 及相关 SSH 连接仍可用。每个通道、接收目标、聊天和事件分别记录投递状态，网关重连或重启后去重；一个通道失败不影响另一个。更换接收目标或新增通道不补发已完成历史；首次实时连接时仍在运行的任务及之后的新完成事件可触发通知。旧 ntfy 配置和已投递记录会保留。发送失败会退避重试，并在重试前重新核对请求是否仍待处理；完成通知在该会话仍开启此选项时重试，关闭后取消重试。首次实时连接建立前的已完成历史不会补发。网络中断时不承诺严格恰好投递一次。

通知跳转地址留空时优先使用已配置的固定 HTTPS 入口，再选临时 HTTPS 或局域网地址；手动填写的通知地址始终优先。临时域名变更不会改变 ntfy 订阅，但旧通知中的旧链接可能失效。自建 ntfy 的 iPhone 即时通知需要 APNs 上游配置；Android 后台接收也受系统电池与网络设置影响。参阅 [ntfy 手机说明](https://docs.ntfy.sh/subscribe/phone/)及 [iOS 即时推送配置](https://docs.ntfy.sh/config/#ios-instant-notifications)。

### 网关启动与入口通知

新配置默认开启地址通知（`notifications.json` 的 `addressEnabled`，`addressName` 可填网关名称）。先启用至少一个 Bark 或 ntfy 通道并保存，再启动网关，以手机实际收到为验收。

每次启动网关都会汇总发送已启用的访问地址，即使地址未变。包括局域网、NAS / 已有反代固定域名、自有服务器（SSH 转发建立后）和临时 HTTPS（隧道就绪后）；稍晚就绪的入口和地址变化会补发更新。关闭的网卡、关闭的入口和回环地址不在通知中。局域网链接需同一网络，固定域名需已完成部署。

此开关与聊天提醒独立。通知使用当前入口，忽略聊天通知的固定跳转地址，不包含密码或登录令牌；各通道分别重试，停止网关或关闭开关后停止新的发送。启用后请先配置并实测，再依靠通知获取后续重启的新入口。

### 从源码运行与打包

网关为单一 Go 二进制，目标系统需要 Go；ACP 多 Agent 的 npm 包装层（Claude/DeepSeek/ZCode）需要 Node.js 22+。

```bash
git switch main
make build-gateway-package
```

运行 `go test ./...`、`go test -race ./internal/...` 和 `make conformance` 验证网关。Go 网关产物位于 `dist/gateway/codex-mobile-gateway`。

网关启停与网络配置通过本机命令行和配置文件管理，不对局域网或隧道开放，沿用 Host、Origin、登录与 CSRF 校验。配置、通知密钥、凭据和投递记录位于网关数据目录，推送通道默认关闭；打包与提交不包含 `.local`、`.tmp` 或个人配置。

## 功能

| 功能 | 说明 |
| --- | --- |
| 新建聊天 | 选择已保存的本机或 SSH 项目，也可输入自定义本机目录；创建空聊天并交给电脑接管，创建本身不调用模型 |
| 同步会话 | 读取 Codex App 与各 ACP Agent 的已有聊天、历史、实时回复和工具输出 |
| Markdown 与公式 | 标题、列表、引用、表格、代码块及 LaTeX 公式；资源与字体本地提供，无需 CDN |
| 渐进加载 | 先显示最近 20 条，后台补齐到 100 条；上翻至顶部附近自动再读 100 条，工具正文按需展开 |
| 同一会话执行 | 发送新消息、补充当前任务、排队；排队可按聊天关闭，排队消息可立即发送、修改或删除；停止任务 |
| 上传附件 | 多选文件或图片，随消息发送到原会话，支持排队和补充任务 |
| 手机回应 | 支持命令、文件、临时权限、提问卡片与电脑使用授权；MCP elicitation 在 form 模式且 schema 受支持时可在线填写，其余复杂请求提示回到桌面处理 |
| 权限预判（Jev） | 为待确认请求补充风险等级、可逆性、置信度与建议选项（星标），高风险排在前面；可选自动放行低风险、可撤销、高置信度的一次性操作 |
| 团队编排 | 按项目空间组队：负责人拆解目标并派发、成员并行执行、评审收口；Run 详情可看阶段、依赖与结果，支持暂停、继续、取消与修订 |
| SSH 会话（只读） | 经桌面 App 保存的 SSH 连接读取远端主机的聊天列表与历史；发送、审批、模型与权限设置请在电脑 App 中完成，网页输入区由只读提示替代 |
| 聊天列表 | 最近交互或项目视图、主机标签、运行中与完成未查看标识 |
| 模型设置 | 更改当前聊天的模型与推理强度，支持自定义模型 ID；符合条件的官方账号可开关 Fast 模式 |
| 计划与目标模式 | 从网页开启计划、原生目标或 ACP 网关托管目标；计划完成后可直接执行或继续修改，支持计划版本历史、行级 Diff、划选引用与结构化批注 |
| Skill | Codex 按会话所在主机与工作目录读取已安装技能，随消息发送原生 Skill 引用；Kimi、Claude Code、DeepSeek、ZCode 列出会话广告的技能，不含 Agent 自带的 model、config 等控制命令，每条消息限选一个；OpenCode 列出会话广告的全部命令 |
| ACP 账号池 | Kimi / ZCode / MiniMax / WorkBuddy 多账号池，按 Agent 分 tab 展示：面板内添加账号/重登（设备授权/扫码/OAuth）、捕获本机当前登录、删除快照、查看各账号窗口额度、手动切换；窗口限额（如 Kimi 5 小时窗口）耗尽时自动切到可用账号并续跑中断会话（ZCode 先消耗重置卡），可在面板关闭；Codex 账号只读展示，切换走「账号与接入」 |
| 登录方式 | 独立账号密码；可配置免密 |
| 连接方式 | 局域网、临时 Cloudflare 与多个固定 HTTPS 入口可并行；配置可添加、命名、启停和删除 |
| 双语界面 | 手机网页支持简体中文 / English 切换 |
| 本设备通知 | 设置 → 通知与结果：页面转入后台时对本机弹出待确认与完成提醒，独立于 Bark / ntfy |
| 阅读与手势 | 图片双指缩放与平移、返回手势先关最上层弹窗、回车键行为可配 |
| 命令面板 | 输入 `/` 唤起：`/new [agent]` 按当前配置新建会话（团队里换成空白主控），`/compress` 压缩当前上下文，`/compact` 原样交给当前 Agent 自己压缩，`/migrate <Agent>` 或 `/<Agent>` 简写迁移会话，均可带范围与后续指示 |
| 用户消息定位 | 长聊天里展开「用户消息」，点任意一条跳回该条提问 |
| 响应压缩 | 支持 gzip，减少大聊天通过外网传输的数据量 |
| 文件预览 | 查看本地聊天引用的工作目录内文件；点图片可预览、缩放、查看原图或在新标签打开；单个文件不超过 50 MiB（APK 安装包例外为 512 MiB，页内提供下载入口） |
| 会话迁移 | 聊天详情或 `/migrate` 把会话迁到另一个已启用 Agent，可选复制范围与后续指示，源会话保持不变 |
| 待跟进标记 | 点聊天标题栏的旗标，把聊天置顶到列表顶部的「待跟进」分组；打开、已读或新回合都不清除，再点一次旗标才清除，多台设备同步 |
| 列表检索 | 聊天搜索、已归档筛选、项目分组展开收起；新建对话框支持项目置顶（最多 20 个）与移除 |

默认继承桌面会话的模型、provider 和权限策略。手动切换模型时更新模型与推理强度；只有主动切换 Fast 开关才更新速度设置。模型是否可用取决于当前 provider。

### 阅读长聊天

打开聊天后先显示最近 20 条，再在后台补齐最近 100 条。上翻至距已加载内容顶部约 10 条时，自动读取更早的 100 条；也可点击“查看更早内容”。加载失败可在顶部重试，补入历史时保留当前阅读位置。

工具调用与结果合为活动记录，展开时才读取正文。子 Agent 的调用单独成行，完成后仍然保留，展开可看它自己的输出。超长回复和日志分段读取，点击“继续加载正文”可继续阅读；单页同时受条数和体积限制，因此内容很长时可能分多次补齐。正在生成的回复更新原消息；阅读旧内容时显示“有新内容”或“有待确认请求”入口。

实时同步在局域网通过增量 SSE 传递变化，Cloudflare 临时隧道等不支持 SSE 的入口回退为增量长轮询，均不重复传输整段聊天。桌面重新提供不同历史快照或网关重启时，过期游标会触发重新同步最近内容。电脑端仍保留完整会话上下文。

## 运行要求

- 网关可在 macOS、Windows 10/11 与 Linux 上运行；访问端只需现代浏览器，系统不必与电脑相同。
- 使用 Codex 会话时需要 Codex App（Unix 平台也可由网关专用 Codex CLI 执行新建聊天）；使用其他 Agent 时需要对应 CLI 已安装并完成登录，见[多 Agent](#multi-agent)。
- 网关为单一 Go 二进制：直接运行无需 Python；从源码构建需要 Go（`make build-gateway-package`）。
- ACP 多 Agent 的 npm 包装层（Claude/DeepSeek/ZCode）需要 Node.js 22+。
- 电脑保持唤醒、联网，网关进程保持运行；ACP 会话的进行中的回合由网关（或 Agent Host）子进程持有，停止网关会中断它们。
- 外网隧道：`cloudflared` 需自行安装（`scripts/bundle-cloudflared.py` 按锁定版本与 SHA-256 获取）；不提交到仓库。

## 命令行启动：局域网（进阶）

以下为直接启动网关（源码构建或 Release 二进制）的说明。

### Windows

在 PowerShell 中执行：

```powershell
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
go build -trimpath -ldflags="-s -w" -o dist\gateway\codex-mobile-gateway.exe .\cmd\gateway
.\dist\gateway\codex-mobile-gateway.exe serve --data-dir ".local"
```

也可以双击 `start.cmd`（自动使用 `dist\gateway\codex-mobile-gateway.exe`，缺失时提示先构建）。保持启动窗口打开，手机连接同一局域网后访问终端显示的 IP 地址。

停止时按 `Ctrl+C`，或在另一个终端运行 `stop.cmd`（即 `codex-mobile-gateway stop`，等网关退出后返回）。网关收到停止请求后会清理连接及隧道，不会按旧 PID 强制终止其他进程。

默认读取 `%USERPROFILE%\.codex`（或 `CODEX_HOME`），使用本机命名管道 `\\.\pipe\codex-ipc`。网关与 App 应使用同一个 Windows 用户运行。自定义数据目录可通过 `--codex-home` 指定；命名管道名不随该目录改变。

模型/Skill 目录会查找 `%LOCALAPPDATA%\OpenAI\Codex\bin` 下的运行时、常见安装路径、当前用户的 MSIX 包及 PATH 中的 `codex.exe`。自定义安装或同时安装多个版本时，可明确指定 App 对应的程序：

```powershell
$env:GATEWAY_CODEX_BIN = 'C:\path\to\codex.exe'
.\dist\gateway\codex-mobile-gateway.exe serve --data-dir ".local"
```

`--ipc-path` 可覆盖本机命名管道地址。它不是 TCP 入口，不能用于连接其他电脑。

Windows 防火墙若弹出提示，仅按需要允许专用网络访问。凭据、发送记录均以 UTF-8 保存在 `%USERPROFILE%\.mobile-bridge\`；Windows 文件访问权限继承目录 ACL，请勿把数据目录放到他人可读的位置，POSIX `chmod` 不会替代 Windows ACL。

### macOS

```sh
git clone https://github.com/BenedictKing/mobile-bridge.git
cd mobile-bridge
make serve          # 前台运行（自动构建 dist/gateway/codex-mobile-gateway）
```

生产常驻建议改用 launchd 托管（崩溃自动拉活、开机自启）：

```sh
make dev-cert       # 一次性生成本机签名证书（稳定 TCC 身份，免重复弹目录授权）
make start          # 编译→安装到 ~/.local/bin/→签名→launchd 常驻网关与 ACP Agent Host
make status         # 查看服务状态与健康探测
make logs           # 跟随日志（~/Library/Logs/mobile-bridge-gateway.log）
make stop           # 彻底停止并卸载网关与 Agent Host
make restart        # 重新编译部署
```

launchd 始终运行固定文件 `~/.local/bin/mobile-bridge-gateway`：macOS 按签名身份授予文稿/文件目录访问，重编译会改变 ad-hoc 哈希、导致每次重启重新弹"允许访问文稿文件夹"。`make dev-cert` 生成的 `mobile-bridge-dev` 证书让签名身份跨重编译稳定，此后目录授权只需允许一次。

1. 打开电脑上的 Codex App。
2. 启动网关，在终端找到局域网地址，例如 `http://192.168.1.10:8787`。
3. 手机连接同一局域网，用浏览器打开该地址。
4. 账号为 `admin`，首次生成的随机密码保存在 `~/.mobile-bridge/首次登录.txt`。
5. 选择聊天，看到 **已连接** 后即可发送消息。

打开聊天时先显示保存的历史，同时在后台连接桌面；“连接桌面中”不影响阅读历史。列表兼容旧版 App 的来源标记和来源为空的旧桌面记录，并继续排除子代理。

如果聊天只显示历史记录，请先在电脑 Codex App 打开该聊天，再点击手机页面的“重新连接”。网关不会自动为尚未加载的聊天启动新的执行实例。看到“桌面读取超时”表示实时状态尚未取得，不代表已经发送消息；只有发送操作结果不明时才会提示“操作可能已提交”，此时请先查看聊天，避免重复发送。

网关默认同时监听 `127.0.0.1` 和所有已启用网卡的非链路本地地址；命令行没有 `--lan` 开关，监听范围读取数据目录 `desktop.json` 中的 `lan`（`false` 时仅监听 `127.0.0.1`）、`lanAddresses`（指定后只监听所列地址）与 `localAccess`（`false` 时不监听本机回环）。`serve` 只接受 `--data-dir`、`--port`、`--codex-home`、`--ipc-path`、`--codex-bin`，其他参数会报错退出。前台运行按 `Ctrl+C` 停止；`make start` 的 launchd 服务用 `make stop` 停止。

launchd 托管（`make start`）开机自启、崩溃自动拉活；登录会话持久化在数据目录，重启网关后手机不掉线。

<a id="multi-agent"></a>

### 多 Agent（源码运行）

默认 `auto` 会自动探测本机已安装的 Agent（Codex 始终启用；Kimi Code CLI、MiniMax mcode、Claude Code、DeepSeek Harness dsh、ZCode、OpenCode、WorkBuddy codebuddy 按本机安装情况启用，仅能由 npm 现装包装层的不算已安装）。也可以用 `GATEWAY_AGENTS` 环境变量显式声明，多个类型用逗号分隔：

```sh
GATEWAY_AGENTS=codex,kimi,mcode,claude,dsh,zcode,opencode,workbuddy make serve
```

前提是对应 CLI 已安装并位于 PATH（`kimi` / `mcode` / `npm`，Claude 经 `@agentclientprotocol/claude-agent-acp` 包装层接入，可用 `CLAUDE_ACP_BIN` 环境变量指定其他启动命令；DeepSeek 经 `@openma/deepseek-harness-acp` 包装层接入，可用 `DSH_ACP_BIN` 指定启动命令；ZCode 经 `zcode-acp-server` 包装层接入，可用 `ZCODE_ACP_BIN` 指定启动命令，凭据取自 `~/.zcode`，包装层需要 Node.js 22+；OpenCode 自带 ACP 子命令，经 `opencode acp` 接入，可用 `OPENCODE_BIN` 指定其他启动命令，须先用 `opencode auth login` 登录；WorkBuddy 经 `codebuddy --acp` 接入，可用 `CODEBUDDY_BIN` 指定 CLI 路径），且已完成各自登录（dsh 用 `dsh-acp login` 或 `DEEPSEEK_API_KEY` 环境变量；ZCode 在桌面 App 或 CLI 登录即可；WorkBuddy 在 WorkBuddy 桌面 App 或 CLI 登录即可）。网关会在进程内启动这些 Agent 的子进程，网页会话列表为每条会话标注所属 Agent；列表、历史、发送、审批、中断、排队与通知在多 Agent 间一致。补充当前任务、Skill、Fast 模式等能力按 Agent 支持情况自动隐藏；Goal 的 provider 分流见 `ARCHITECTURE.md` 的能力矩阵。新建聊天时 Agent 与项目两级独立选择，指向同一目录的项目跨 Agent 自动去重，也可以把一个 Agent 已有的本机项目目录交给另一个 Agent 创建会话。

**ACP 包装层版本**：Claude、DeepSeek、ZCode 的 npm 包装层在 PATH 上找不到时，由网关安装到 `~/.local/share/mobile-bridge/acp/`，版本由数据目录下的 `acp-versions.json` 决定（首次启动自动生成，默认全部 `latest`）：

```json
{
  "agents": {
    "claude": "latest",
    "dsh": "0.5.2",
    "zcode": "manual"
  }
}
```

`latest`（或其他 npm dist-tag）在每次启动网关时查询并升级到该标签当前的版本；具体版本号固定到该版本，不一致时安装（包括降级）；`manual` 不自动更新，只在缺失时安装。修改后重启网关生效。安装后会核对本机平台的二进制包（如 Claude 约 340MB 的原生程序）是否装上：新版本缺包算安装失败；已有安装缺包时，下次启动网关会重装，`manual` 重装原版本。检查或安装失败时保留旧版本继续可用，原因写入网关日志，模型对话框显示包装层版本与失败原因，打开该 Agent 的聊天时也会提示一次。经 `CLAUDE_ACP_BIN` 等环境变量或 PATH 找到的包装层由你自己维护，不受此文件管理。

**切换模型**：模型列表来自 Agent 自己公布的选项，对话框按 Agent 当前生效的选项预选（Claude 的选项是 Default、Opus 等别名，聊天标题处显示的是实际模型 ID）。Claude 还接受选项外的完整模型 ID：选“自定义模型…”输入如 `claude-opus-5-5`，由包装层解析，认不出时报“Agent 未接受模型”。其他 ACP Agent 只能选列表里的模型，不提供自定义入口。

自建的 acp-agent 运行时分执行成员 `acpagent` 与审核成员 `acpagent-review` 两个类型，因为角色由启动参数固定。`auto` 只在 PATH 上有 `acp-agent` 且存在用户级配置文件（`ACP_AGENT_CONFIG` 指定的文件，否则 `$XDG_CONFIG_HOME/acp-agent/config.json`，未设时为 `~/.config/acp-agent/config.json`；模型端点与凭据写在其中）时启用它，两个类型分别以 `acp-agent acp --role member|reviewer --state-dir ~/.local/share/mobile-bridge/acp-agent/{member,review}` 启动；只装了二进制不会启用。请求次数与时长预算也写进配置文件（`budget.maxRequests` / `budget.maxDurationMs`）。需要自定义启动参数时，用环境变量给出完整启动命令（优先于自动发现）；`--state-dir` 必须是绝对路径，且两个类型各用一个目录（共用时双方的 `session/list` 会列出对方会话）；团队任务建议调大默认的 40 次请求、30 分钟预算；模型凭据从 `--api-key-env` 指定的变量读取（默认 `MODEL_API_KEY`）。不建议让它担任团队 Lead。

```sh
ACP_AGENT_BIN='acp-agent acp --role member --state-dir /abs/acp-agent/member --base-url https://… --model MODEL_ID --max-requests 200 --max-duration-minutes 120' \
ACP_AGENT_REVIEW_BIN='acp-agent acp --role reviewer --state-dir /abs/acp-agent/review --base-url https://… --model MODEL_ID' \
make serve
```

Kimi、ZCode、MiniMax 与 WorkBuddy 另有多账号池。网页账号对话框默认打开「全部」：每个已保存账号一张详细卡片（完整额度窗口、重置时间、更新时间），按当前账号、其他已保存、需要重新登录分组，桌面最多两列、手机单列；卡片上可直接切换或重新登录，删除保存记录收在 `⋯` 里。添加、导入与刷新在对应 Agent 的 tab 中进行，tab 就是要操作的 Agent，不另弹选择框：

- **添加账号 / 重新登录**：直接在面板内完成（Kimi/MiniMax 为设备授权流，WorkBuddy 为扫码，ZCode 为网页 OAuth），不依赖 zcode-switcher 桌面版。
- **导入当前登录**：读取本机 CLI 当前登录态，新账号直接入池，已有账号更新其凭证。WorkBuddy 桌面槽位为加密信封态时会提示扫码重登以换取明文凭据。
- **删除**：只删除池中保存的快照，不影响本机当前登录态。
- **备注名**：账号卡片上点 `⋯` →「设置备注名」，给账号起一个好认的名字（比如「小米 14 上注册的号」）。卡片标题换成备注，服务商返回的原名保留在副标题；切换、删除的确认和自动切换通知也用备注称呼账号。备注只保存在网关的账号池里，不改服务商那边的昵称，重新登录或刷新凭据后仍然保留。
- **额度与切换**：查看各账号窗口/积分额度并手动切换。当前账号默认每 5 分钟轮询（`GATEWAY_POOL_POLL_SECONDS`），负值关闭；剩余额度跌破 20%/10%/5% 时轮询自动加密 5/10/20 倍（下限 10 秒）。备用账号没有消耗时默认每小时刷新一次（`GATEWAY_POOL_POLL_ALL_SECONDS`，负值关闭），看到额度在消耗就按速度加密（最快 5 分钟）；同一 Agent 的备用账号逐个刷新、至少间隔 30 秒，不整池同时请求。
- **自动切换**：窗口限额（如 Kimi 的 5 小时窗口）耗尽时，网关自动切到池内可用账号并让中断的会话续跑（面板可按 Agent 关闭）。ZCode 剩余额度不足 2% 时即主动核销一张 5 小时重置卡原地恢复（不必等回合撞墙；回合已死则立即核销救活）；两线之间且持卡时按兵不动，无卡或核销失败才换号；V2/V3 套餐的周额度用完时不核销，直接换号。没有 5 小时重置卡且 5 小时额度已用达到 50% 时，网关在闲时（中国标准时间周一至周五 14:00–18:00 以外）自动向官方申领，是否发放由官方判定。申领跟着用量走：已用比例每再上升 5 个百分点且距上次申领不少于 5 分钟才问一次，用量静止时每小时至多一次；当天看到 2 张新卡后降到每小时一次。辅助额度（如 ZCode 的 MCP 用量）不参与判定。Kimi 切换前会先刷新 token 验证凭证链有效，失效则拒切并标记需重新登录。

Codex 账号在该对话框中只读展示，切换仍走「账号与接入」面板的既有流程。旧版的「从 zcode-switcher 导入」按钮已移除，`/api/pool/{kind}/import` 接口保留供脚本使用（导入目录由 `GATEWAY_ZCAS_DIR` 指定）。

注意：Kimi/MiniMax/Claude/DeepSeek/ZCode/OpenCode/WorkBuddy 会话的任务默认由网关进程内的子进程执行，停止网关会中断其进行中的运行且不再续跑（历史保留）；重启网关后，已开启通知关注的会话会自动后台重连，未关注的会话打开聊天时才重连。Codex 会话的任务由 Codex App 持有，不受网关启停影响。

**Agent Host（macOS 可选）**：`make start` 会同时以 launchd 托管一个独立的 ACP Agent Host（默认 Kimi，`ACP_HOST_KIND=<kind> make start-agent-host` 可换），网关经 Unix socket（`GATEWAY_ACP_HOST_SOCKETS`）接入。Agent 子进程由 Host 持有，网关重启或崩溃不会中断进行中的回合，重连后恢复视图；Host 签名身份稳定，TCC 目录授权不随网关重编译失效。未配置 Host 的 Agent 仍在网关内直接启动，两种方式可混用。细节见 `ARCHITECTURE.md`。

聊天详情里可以把当前会话“迁移到”另一个已启用的 Agent：在目标 Agent 上按同目录创建新会话，并把标题与最近消息转录作为首条消息注入，源会话保持不变；目标没有同目录项目时会直接按源目录创建本机项目。远端源会话的目录无法在本机目标上创建，仍需显式选择目标项目。

未设置环境变量时按 `auto` 探测本机已安装的 Agent。需要限定范围时：前台运行直接在启动命令前注入 `GATEWAY_AGENTS=codex,kimi make serve`（也接受别名 `MOBILE_BRIDGE_AGENTS`，前者优先）；launchd 托管不会继承 shell 环境，先 `launchctl setenv GATEWAY_AGENTS codex,kimi` 再 `make start`，该设置属于当前用户的 launchd 域，重启后需重新设置。网关没有 `--agents` 命令行参数。

可选：Jev 权限预判（TypeSafe AI 的判断模型）在网页「设置 → 权限预判（Jev）」中配置 API Key（保存在网关数据目录 `jev.json`，0600 权限，密钥只回显掩码），保存后立即对所有会话生效，无需重启网关。启用后，手机端的权限确认卡片会获得风险分级、可撤销性、置信度和建议选项（星标），高风险请求排在待确认列表最前。勾选「自动审核低风险操作」后，仅当 Jev 明确建议允许一次/本次会话、风险不高于低风险、可撤销性和置信度均至少为 80% 时自动提交；永久授权、高风险、难以撤销、低置信度或 Jev 失败的请求仍需手动确认。默认关闭自动审核。未配置时保持本地确定性风险标签。同一表单可覆盖端点（默认 `https://api.typesafe.ai`）、模型（默认 `jev-latest`）与代理（`http://主机:端口`，留空直连）；评估请求经代理的 CONNECT 隧道转发，供 `api.typesafe.ai` 被地域封锁（HTTP 451）等直连不可达的网络使用，端到端 TLS 仍与目标端点建立。`TYPESAFE_API_KEY`/`TYPESAFE_BASE_URL`/`JEV_MODEL`/`JEV_PROXY` 环境变量仍作为启动时兜底，网页保存的值优先，清除密钥或保存空代理后即使环境变量仍在也不再启用。

同一表单里的 **自动继续未完成任务** 与权限预判相互独立：任务意外中断（超时、进程退出、输出截断）时网关会自动补发一条「继续」，无需 API Key；配置密钥后还会判断任务是否真正完成。额度或计费耗尽、等待你回答、手动停止时不会继续，连续自动继续最多 5 次，且会话需保持在线（页面打开或已开启提醒）。

## 外网访问：临时 HTTPS 隧道

适合没有公网 IP、没有域名，或手机无法接入校园/公司 VPN 的情况。电脑主动向隧道服务建立出站连接，手机访问生成的 HTTPS 地址。

### 安装 cloudflared

1. 在 `~/.mobile-bridge/config.json` 的 `connections` 中启用“临时 HTTPS · Cloudflare”。
2. 启动网关（`make serve` / `make start`），等待临时 HTTPS 就绪。
3. 用手机打开地址登录。需要长期不变的地址时，使用[Cloudflare 固定域名教程](docs/fixed-domain.md)。

隧道组件由用户自行安装：`scripts/bundle-cloudflared.py` 按锁定版本与官方 Release 的 SHA-256 下载，安装在网关数据目录，不需要管理员权限；网络或校验失败不会覆盖已有程序。隧道失败时局域网入口仍可独立使用，故障细节见 `make logs` 或数据目录的 `tunnel.log`。

**源码 / 命令行部署**：

使用 Homebrew：

```sh
brew install cloudflared
```

也可以从 [Cloudflare 官方下载页](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/) 获取对应 macOS 或 Windows 程序。

Quick Tunnel 由网关在检测到 `cloudflared` 时自动拉起：Windows 将 `cloudflared.exe` 放在 `.local\bin\cloudflared.exe` 或 PATH 中；macOS 安装 Homebrew 版 `cloudflared` 即可。

### 启动

先停止已经占用同一端口的网关（`make stop`），再在 `~/.mobile-bridge/config.json` 的 `connections` 中启用隧道，然后 `make serve` / `make start`。

终端或 `make logs` 会打印随机的 `https://…trycloudflare.com` 地址，同时写入 `~/.mobile-bridge/外网地址.txt`。手机使用同一套网关账号密码登录，无需登录 Cloudflare。

临时隧道的使用边界：

- 地址在重启后会变化；停止网关也会停止隧道。
- 流量经过 Cloudflare；它是临时入口，没有持续可用性保证。
- Quick Tunnel 不支持 SSE，该入口使用经登录校验的增量长轮询；局域网入口使用增量 SSE。
- 当前隧道使用 HTTP/2，网络需要允许向 Cloudflare 的 TCP 7844 出站连接。
- 如果代理下打不开、直连可以访问，请检查客户端代理规则。

## 自有 HTTPS 入口

将自己的隧道或反向代理指向 `http://127.0.0.1:8787`，保留外部 `Host`；HTTPS 源写入 `~/.mobile-bridge/config.json` 的 `origins` 数组后 `make serve` / `make start`。值必须是完整 HTTPS 源，不带路径和末尾 `/`。

反向代理读取超时建议不少于 300 秒。局域网网页使用增量 SSE，反代需放行并不缓冲 `text/event-stream`；Cloudflare 临时隧道等入口回退为最长等待 12 秒的增量长轮询。HTTPS 入口的登录 Cookie 带 `Secure` 属性。

## NAS / Docker 公网访问

已有家用 NAS、域名和 HTTPS 反向代理时，可以直接将反代上游指向电脑的局域网网关地址，无需 Cloudflare。也提供 [Docker Compose 入口与完整配置教程](deploy/nas/README.md)。

链路是：**手机 → NAS 的 HTTPS 入口 → 电脑网关 → Codex App 或对应 ACP Agent**。Docker 容器负责代理入口；Agent 运行时和网关继续运行在原 Mac / Windows 电脑上，不能仅把项目装在 NAS 就远程接管另一台电脑的 App。NAS 必须能访问电脑 IP；如果电脑在校园网、NAS 在家中，仍需先建立两者之间的网络连接。

电脑端开启局域网访问，并将固定 HTTPS 域名加入允许的源；NAS 保留外部 Host、关闭缓存，读取超时设为 300 秒。手机使用原网关账号密码；手机通知的跳转地址也可以填写固定域名。

## 手机上的操作

### 新建聊天

点击列表上方 **“＋ 新建”**，选择已保存的项目（标签显示本机或 SSH 主机），或选择 **“自定义项目目录…”** 并输入电脑上已存在的目录绝对路径，填写聊天名称后点击 **“创建并打开”**。自定义目录仅用于本机创建，服务端会检查目录存在且确为目录；SSH 创建仍使用已保存项目。Unix 平台的新 Codex 聊天由网关 CLI 执行，Windows 使用桌面 App；可输入任务、选择模型与 Skill，发送时接入所选运行时。项目旁的 **“移除”** 可通过 `DELETE /api/projects/:key` 隐藏整个工作目录的项目入口，同时覆盖 Codex 与 ACP 别名及置顶项；`GET /api/projects` 与 `GET /api/sessions` 另返回 `hiddenCwds` 供客户端过滤，不删除磁盘目录、历史会话或团队。已隐藏的项目有两种方式自动找回：在“自定义项目目录…”里输入同一路径并成功创建聊天；或在该目录新建了非空会话（Codex 按 `first_user_message` 与创建时间判断，ACP 按隐藏之后的会话活动时间判断）后刷新列表。隐藏账本按 `{cwd, hiddenAt}` 记录隐藏时间，隐藏之前已有的会话不会让项目自动回来。

创建时沿用项目目录的 Codex 默认配置，不复制旧聊天临时修改的模型设置。Unix 平台网页新建默认由网关专用 Codex CLI 执行，不自动打开桌面 App；Windows 使用桌面路径。创建和查看历史不启动任务，发送或点击“重新连接”时才接入所选执行方。

聊天标题与详情分别显示执行方和连接状态。已有 App 聊天保持桌面归属，连接失败不自动切换 CLI。可在聊天详情中显式“交给网关执行”或“交给桌面执行”；交接前需任务、审批、队列及后台活动落定，原应用仍占用时不会强行抢锁。交接不发送失败消息，完成后需另行重试；执行归属在网关重启后保留。

超时后先刷新列表检查，重复提交同一创建请求不会再次创建。若提示“已创建，但需要在电脑打开”，请在 App 打开对应聊天后点手机“重新连接”。新建聊天必须落在已有项目目录中，不包含无项目聊天；本机 Git 项目可勾选「在新 worktree 中进行」，在 `<项目>/.agents/worktrees/` 下创建独立工作区与新分支，`fresh` 基于远程默认分支最新提交，`head` 基于当前本地 HEAD（含未推送的提交）。新建入口仍依赖 App 内部协议与运行时版本，平台实测范围见[验证记录](VERIFICATION.md)。

### 列表与 SSH

点击“显示方式”按钮即可在 **最近交互** 与 **按项目** 之间直接切换，无需打开下拉菜单。项目分组可以展开/收起，浏览器会记住选择；主机名与项目名一起展示。列表上方支持按标题搜索聊天、筛选 **已归档**，新建对话框里的 **★** 可置顶常用项目（最多 20 个），**移除** 只隐藏项目入口。

SSH 列表复用桌面 App 保存的连接与项目配置，网关通过 `ssh` 把只读辅助脚本 `bridge/remote.py` 交给远端 `python3` 读取列表与历史；不写入远端、不创建远端执行 owner，也不保存 SSH 私钥到手机。服务器暂不可达时，列表会显示对应错误，本机会话仍可使用。

**SSH 远端会话是只读的**：输入区显示“SSH 远端会话目前只能查看；发送等操作请在电脑 App 中进行”，所有写请求（发送、排队、审批回应、模型与权限设置、附件上传、重命名、删除、目标操作）都被网关拒绝；仍可读取历史、展开工具输出，并配置该会话的通知关注与已读标记。

### 模型与 Skill

点击输入框上方的模型按钮，选择模型与推理强度。当前任务正在运行时，新设置从下一轮使用。自定义模型 ID 必须由当前 provider 支持。

使用官方 ChatGPT 账号，且当前聊天的模型与工作区允许时，面板显示 **Fast 模式** 开关。勾选或取消后点击 **应用到此聊天**，从下一轮生效；取消会明确切回标准速度。开关同步桌面实际设置，刷新后仍可查看。只调整模型或推理强度而未操作开关时，会保留原有速度档位。

Fast 会增加额度消耗，具体以[官方速度说明](https://learn.chatgpt.com/docs/agent-configuration/speed)为准。API、自定义服务或不支持的模型不显示该开关；SSH 远端会话为只读，不提供模型目录与 Fast 开关。设置只作用于当前聊天。

较长的模型名称会在工具栏中省略，推理强度完整保留。点击按钮可在设置面板查看完整模型 ID，电脑端也可悬停查看。

点击 **Skill**，或在消息行首输入 `/` 后从候选中选择当前会话可用的技能；候选支持名称与描述过滤，以及方向键、Enter / Tab 和触控选择。Codex 会话按会话所在主机与工作目录读取已安装技能，最多选 8 个，选中项随下一条消息以原生 Skill 输入传给会话；Kimi 等 ACP 会话列出 Agent 广告的技能，每条消息限选一个，由网关以斜杠命令形式发送。选择后输入框中的 `/关键字` 会自动移除，发送成功后清空选择。SSH 远端会话没有模型与技能目录，不显示 Skill 入口。

DeepSeek Harness 会话中，点击发送栏的 **权限** 可查看并切换当前会话的权限预设，保存后写入该聊天；可选项由 Agent 提供。其他 Agent 的通用模式可能是工作模式，因此不显示此按钮。

### 计划与目标模式

在底部发送栏中间选择 **工作模式**，再输入任务并发送：

- **普通模式**：直接处理任务。
- **计划模式**：先讨论并制定计划。计划完成后，可在网页展开全文、点击 **按照当前规划结果执行计划**，或填写修改意见后点击 **按照修改意见继续规划**。有修改意见时强调继续规划，并禁用直接执行，避免忽略意见。执行计划会切回普通模式，继续规划保留计划模式。计划支持版本历史与行级 Diff，可划选一段计划文本引用评论、添加结构化批注后一并交回 Agent。
- **目标模式**：输入不超过 4000 字的目标。Codex 走桌面原生 Goal，MiniMax/mcode 走 Agent 扩展 RPC；其余本机 ACP Agent 由网关托管目标，每轮完成后让 Jev 评估，只有明确判断“未完成且可安全继续”、置信度至少 80% 时才自动派发下一轮。目标和最近输出摘要会发往配置的 Jev 服务；未配置 Jev 时首轮照常运行，随后停在“等待复核”，不会自动续跑。自动续轮最多 5 次。

目标栏右侧的 **×** 可隐藏该栏，目标继续运行。隐藏后，点击发送键旁的 **目标进度** 恢复显示；窄屏下显示为目标图标。同一目标在当前浏览器标签页刷新后保持隐藏，新目标默认显示。

模式选择跟随当前聊天，并保留手动选择。补充正在运行的任务会沿用该任务的模式；普通和计划消息可排队，目标需等当前任务结束后直接发送，最多 4000 字。已有未完成目标或尚未确认的目标请求时，不能重复开启。

模式操作使用聊天原有的主机、模型、provider 和权限设置。目标提交成功后，后续消息恢复普通输入；这不会取消已经创建的目标。本机聊天的目标栏提供暂停、恢复、修改和关闭；SSH 远端会话只读，不提供这些操作。修改内容前须先暂停。Codex 原生目标的修改会重置用量统计并保留原 Token 预算；网关托管目标保留累计自动轮数和旧目标修订记录。暂停和关闭目标不等于中断当前回复；需要立即中断时使用“停止”。Codex 预算仍使用原有操作。原生能力依赖桌面运行时支持，实测范围见[验证记录](VERIFICATION.md)。

网关托管 Goal 另提供“人工继续一轮”和“标记完成”（仅等待复核时）；暂停、取消只停止后续自动派发，不打断当前 Agent 回复。每次操作带目标修订号，旧页面的冲突操作会被拒绝。派发结果未知、Jev 失败、低置信度、额度或权限问题均不会自动重发；网关重启后未确认派发会停在结果未知。用户核实上一轮后可显式进入人工复核，再选择完成或继续一轮；执行中的目标重启后也停在等待复核。

### 团队

Run 的“执行结束”表示本轮 Agent 调度已经结束；事项另按原始要求显示“结果待确认”“部分达成”或“已解决”。在事项或 Run 详情中可直接阅读最终结果，明确交付类型、完成条件和检查要求，再逐项记录满足、不满足或待确认。`4/4` 表示 Agent 任务正常结束数。缺少必要验证或审查时不能确认全部达成；确认不会自动合入、部署或回滚文件。状态定义见 [Run 执行状态与目标达成契约](docs/team-run-outcome-contract.md)。

点击侧边栏的 **团队** 打开团队面板，按项目空间新建团队：填写团队名称、选择项目空间，再添加成员并分别指定负责人、评审与执行 Agent（至少一位负责人）。可勾选 **允许负责人自动派发任务**；需要按节奏推进时，在团队设置的 **定时运行配置** 里勾选 **启用定时运行**，用固定间隔（至少 300 秒）或 cron 表达式触发。

打开团队聊天后直接发送目标，页面按 Workflow 阶段显示负责人拆解、成员派发与评审结果。Run 详情列出任务、依赖与结果摘要，可应答成员提问、把任务 **转发到成员**，也提供 **暂停 / 继续 / 取消** 与 **创建修订 Run**，预算与停靠原因同样在这里查看。

团队工作区另有 **画布 / 看板** 两种视图：画布展示事项与回复的关联关系，支持缩放、平移与删除事项，看板按事项列出状态；**当前 Run** 按钮打开独立 Run 页，从成员会话可 **返回 Run**。`#teams` 深链可直接打开团队工作台，聊天里的 **交给团队** 可把当前任务派发给项目团队（有附件时需先移除附件）。

成员会话复用已保存的项目与 Agent，每个项目会记住自己的默认团队与首次主控，之后可在团队设置里更换。删除团队会一并移除它的 Run 记录；仍有未结束的 Run 时删除会被拒绝。设计与状态转换见[团队编排运行图册](docs/team-runtime-diagrams.md)。

[Swarm Riding](docs/team-swarm-riding-design.md) 的本地执行版支持冻结完成条件、候选快照、独立评测、审查返修和集成复验。在团队设置中启用“目标契约与评测”（默认关闭，仅影响新运行），到 Run 详情核对并接受负责人提案或自行填写条件。检查结果和候选差异可直接查看；目标仍需用户确认。工作区由用户预备，本地快照不等同于操作系统沙箱，自动创建工作区暂未开放。范围和验证见 [实施记录](docs/team-swarm-implementation.md)。

### 命令与压缩

在输入框行首输入 `/` 会列出命令，可用方向键、Enter / Tab 或触控选择：

- `/new`：普通会话按当前配置新建一条对话并切换过去；团队会话换成空白主控，原会话与 Run 历史保留。
- `/compact`：原生压缩，由当前 Agent 自带的压缩处理。裸 `/compact` 原样发送、不跟随默认档；`/compact full`（完整）、`/compact main`（主要）附上保留范围的要求。可加后续指示，例如 `/compact main 继续补测试`。原生压缩不提供「最新」档，只保留最新问答请用 `/compress gateway latest`。
- `/compress`：裸命令执行 **设置 → 输入 → 默认压缩** 里的档位；加 `gateway` 前缀（可再指定 `full`、`main`、`latest`），让网关按所选范围创建转录压缩的新会话（团队里同时把主控换绑过去）。
- `/migrate <目标Agent> [full|main|latest] [后续指示]`：迁移到另一个已启用 Agent，默认复制主要历史并使用目标默认模型。也可简写为 `/<目标Agent> [full|main|latest] [后续指示]`，比如 `/zcode main 继续补完测试`；指示随转录注入新会话。

压缩命令后可以直接跟后续指示，例如 `/compress main 继续补完测试并修复失败项`；指示会随压缩请求交给后续 Agent。`/new` 仍只接受整句命令，带附加文字时按普通消息发送。有附件时先移除再压缩或迁移。团队聊天暂不支持 Skill。

聊天详情里也提供 **上下文压缩**：原生压缩在当前会话执行，网关转录压缩按所选范围新建压缩会话、源会话保持不变。迁移和压缩都可填写可选的后续指示，留空则保持原有行为。

多次迁移或网关转录压缩会先展开已有的迁移转录，保留原始用户问题、助手回复与后续指示，再按所选范围和长度预算裁剪，避免反复嵌套迁移标题。`latest` 只保留展开后的最新提问及其后续回复；旧转录已经截掉的正文无法恢复，截断提示会继续保留。

### 文件与图片附件

点击发送方式左边的 **回形针**，可一次选择多个文件或图片。每条消息最多 10 个附件，单个 1 字节至 20 MiB，总计不超过 100 MiB。上传完成后，可单独移除、失败重试，或随消息直接发送、排队、补充当前任务；普通消息可只发附件。发送失败保留草稿和已上传附件，重试沿用原提交标识。

附件跟随当前聊天和主机，切换聊天保留各自草稿。PNG、JPEG、GIF、WebP 使用原生图片输入；其他文件提供原始文件路径，能否读取取决于模型、工具和会话权限。SSH 远端会话只读，不提供附件上传。上传本身不会启动模型任务。

在 **设置 → 结果可见** 勾选 **要求 Agent 附上产物路径** 后，手机发出的消息会附带一条约定，请 Agent 在回复末尾用 Markdown 链接列出产出或修改的文件，便于在手机上预览与下载；仅对 ACP Agent 生效。

### 长聊天定位与图片

手机上的长聊天在输入区上方提供默认收起的 **用户消息** 列表，展开后点任意一条直接跳回该条提问，不必一路回滚；宽屏下列表悬浮在会话右侧。

点聊天里的图片打开预览：双指捏合以两指中点为锚缩放（1–6 倍），放大后单指拖动平移，双击在放大与适配尺寸之间切换，桌面端支持滚轮 / 触控板缩放；可选择查看原图或在新标签打开，关闭预览回到原来的阅读位置。

打开图片预览或各类对话框时，安卓返回手势、iOS 侧滑与浏览器后退会先关闭最上层弹窗（嵌套弹窗逐层关闭），而不是直接退出聊天页；点击遮罩或 Esc 同样只关闭当前弹窗。

### 会话运行标识

聊天列表默认显示 **绿点（运行中）**、**蓝点（正常完成、未查看）**，失败或停止为橙色。进入聊天清除完成标识，运行中的绿点保留。已知运行中的会话暂时断开时显示灰点，重新连接后更新。

在 **设置 → 聊天列表** 可关闭标识；显示偏好和已查看状态保存在当前浏览器。首次使用不把已完成历史全部标为未读；网页可见时约每 5 秒刷新已加载列表中的状态。关闭网页不会取消任务，后台手机推送仍由单独的聊天通知配置管理。

要提醒自己之后处理某条聊天，点标题栏铃铛旁的旗标。聊天会置顶到列表顶部的 **待跟进** 分组，打开、已读或有新回复都不会清除；处理完后点标题栏或该行右侧的旗标手动清除。标记保存在电脑网关，所有登录设备共用。它与侧栏的 **待处理**（等你批准或回答的请求）是两件事。

### 聊天通知与重命名

- **设置 → 全会话通知** 控制所有聊天的请求处理与运行完毕通知；每个聊天的 **提醒** 可独立覆盖。网关持续运行时，关闭网页仍会发送通知。Bark 与 ntfy 可同时使用。
- **本设备系统通知**：在 **设置 → 通知与结果** 开启后，浏览器（或 Android 原生桥）在页面转入后台时对本机弹出待确认与轮次结束提醒，独立于 Bark / ntfy；它依赖 App 或浏览器进程存活，不能保证锁屏与杀进程后的送达，远程提醒仍应配置 Bark 或 ntfy。
- **设置 → 主页快捷入口** 可隐藏账户管理入口；功能仍可从设置打开，显示偏好仅保存在当前浏览器。通知策略保存在网关，各设备共享。
- 点击聊天顶部标题，在聊天详情中选择 **修改聊天名称**，输入新名称并保存（最多 120 个字符）。名称写入该聊天所在主机的 Codex；仅支持本机聊天（SSH 远端会话只读），网页列表与标题同步更新。
- 聊天详情里可 **删除会话**：本机 Codex 会话优先通过原生 `thread/delete` 从电脑端永久删除、无法撤销；若运行时不支持或原生删除失败，会降级为仅从列表移除，并明确提示电脑端记录可能仍保留。ACP 会话只从列表移除，Agent 侧记录保留。

### 发送与回应

- **SSH 远端会话**：只读，不提供发送、排队、补充任务与审批回应；请在电脑 App 中操作。
- **发送新消息**：启动下一轮任务。
- **完成后发送**：等待当前任务结束，再发送队列中的消息；发送前可以撤回。等待中的图片附件显示缩略图，点击可查看原图。
- **补充当前任务**：向正在执行的任务追加输入。
- **停止**：请求停止当前任务。
- **回应卡片**：查看请求内容后，批准本次操作、拒绝或回答问题。配置 Jev 后，卡片同时显示风险等级、可逆性、置信度与建议选项（星标），高风险请求排在待确认列表最前。
- **上下文用量**：输入框下方显示当前会话的上下文占用（如 `73k/200k`）。没有实时数值时，网关从 Agent 自己的历史记录推算当前占用（Kimi、Claude、DeepSeek、ZCode、CodeBuddy、Codex），桌面端发起的会话打开即有数值；`~` 前缀表示网关重启或重连前记录的上次数值，或窗口大小为推算（历史里只有 token 数时借用该 Agent 最近上报的窗口），`· —` 表示暂无数据、完成一轮后更新。

支持 `Ctrl/Cmd + Enter` 发送（桌面端始终可用，输入法选字的回车不会发送）。**设置 → 输入 → 回车键行为** 可在「回车发送、Shift+Enter 换行」与「回车换行、Shift+Enter 发送」之间切换。手机可把网页添加到主屏幕；没有离线缓存聊天的 Service Worker。

## 账号密码与免密

登录账号与 Codex 模型认证相互独立，不需要把模型 API key 放到手机。

### 修改密码

停止网关（`make stop`）后，按 `~/.mobile-bridge/config.json` 中 `auth` 的格式写入新的 `salt`/`hash`（PBKDF2-SHA256，至少 12 位密码）；然后 `make start`。账号名可修改配置中的 `auth.username`。

### 显式免密

将 `~/.mobile-bridge/config.json` 中的 `auth.mode` 设置为 `none` 后启动。免密页面仍需点击连接，以建立会话和 CSRF 令牌。**免密时，任何能访问网关的人都能读取聊天并控制对应 Codex 会话**，仅适合受控网络。

默认密码以独立随机 salt 和 PBKDF2-HMAC-SHA256 保存，普通登录有效期默认 12 小时（网页勾选“记住密码”时固定为 7 天），可在 `~/.mobile-bridge/config.json` 的 `auth.sessionHours` 设置为 0–87600 的整数小时；0 表示网关不设到期时间。有限时长从登录时算起，访问不会延长到期时间。HTTP API、SSE 和长轮询都需要登录，并校验 Host、Origin；写操作另校验 CSRF。该网关面向个人使用，没有多用户角色隔离，不应共享账号。

## 实现原理

```mermaid
flowchart TD
    Client[手机与桌面浏览器<br/>Android / iOS 壳] -->|HTTP / HTTPS + 独立登录|Gateway[电脑上的 Go 网关<br/>内嵌 web/ 工作台]
    Gateway -->|原生 IPC 订阅与操作|App[Codex App 会话 owner]
    Gateway -->|ACP over stdio 子进程|ACP[Kimi · Claude Code · MiniMax<br/>DeepSeek · ZCode · OpenCode · WorkBuddy]
    Gateway -. macOS 可选 .->|Unix socket|Host[Agent Host<br/>独立持有 ACP 子进程]
    Gateway --> Team[团队编排<br/>负责人拆解 · 成员执行 · 评审收口]
    Team --> App
    Team --> ACP
    App --> Local[本机与 SSH 主机上的原会话]
```

- **多运行时**：Codex 会话由 Codex App（或 Unix 上的 Codex CLI）持有，其余 Agent 由网关按需启动的 ACP 子进程持有。列表、历史、发送、审批、中断、排队与通知在各 Agent 间走同一套网关接口，能力差异（Skill、Fast、补充当前任务等）按 Agent 支持情况显示。
- **发现与历史**：Codex 侧只读查询 SQLite 和会话记录；SSH 远端主机的列表与历史由网关通过桌面 App 保存的 SSH 别名调用只读辅助脚本（`bridge/remote.py` 经 `ssh` stdin 交给远端 `python3`）读取，不写入远端、不创建远端执行 owner，远端会话因此只读。ACP 侧历史由各 Agent 的 `session/load` 提供。
- **实时状态**：Codex 通过 macOS Unix socket 或 Windows 命名管道连接 App，订阅快照与增量更新；远端会话由请求触发读取，后台任务不跨 SSH。ACP 会话消费子进程的通知流（含 `usage_update` 上下文用量）。
- **执行与授权**：消息、模型设置、停止与审批回应都路由到原 owner，保留会话 ID、工作目录、provider 和权限上下文。
- **进程生命周期**：Codex 任务随 Codex App 存续，不受网关启停影响；ACP 任务随网关子进程存续，停止网关会中断进行中的回合（历史保留），重连后恢复视图。需要网关重启也不断回合时，用 `make start` 托管的 Agent Host 持有子进程。
- **团队编排**：网关保存团队、Run 与输入队列台账，负责人拆解目标并派发、成员复用各自已保存的项目与 Agent 会话执行、评审收口；定时运行与 Swarm Riding 评测也在网关内调度。
- **模型/Skill 目录**：Codex 侧使用短时 `app-server` 元数据辅助进程，仅调用初始化、`model/list` 和 `skills/list`；它不恢复会话或执行任务。ACP 侧读取各 Agent 广告的模型与技能。
- **传输**：前端 `web/` 经 `go:embed` 内嵌进网关二进制；局域网用增量 SSE，不支持 SSE 的隧道入口回退为增量长轮询，均不重复传输整段聊天。

实现不修改 Codex App 程序、不写原始聊天数据库。聊天操作使用 Codex 原生认证；显式使用“账号与接入”时，凭据只在电脑本地保存和切换，不发送给手机。

更多协议与模块说明见 [实现说明](ARCHITECTURE.md)，验证范围见 [验证记录](VERIFICATION.md)。

## 数据保存

所有运行数据默认保存在用户主目录的 `~/.mobile-bridge/`（Windows 为 `%USERPROFILE%\.mobile-bridge\`）中，可用 `--data-dir` 或 `GATEWAY_DATA_DIR` 另指。旧版本默认放在项目内 `.local/`：以默认目录启动（`make start` / `make serve` / `start.cmd`）时，网关会把下表这些网关自有数据自动迁过去，附件路径随之改写；验证截图、测试日志等其他文件留在 `.local/`，确认无用后可自行删除。旧目录仍被运行中的网关占用时拒绝迁移，请先 `make stop`。

| 文件 | 用途 |
| --- | --- |
| `config.json` | 网关账号、密码摘要与允许的入口 |
| `desktop.json` | 本机运行配置：监听网卡 `lanAddresses`、`lan` / `localAccess`、局域网广播 `lanDiscovery` |
| `notifications.json` | Bark / ntfy 通道、通知跳转地址、地址与安全通知开关 |
| `首次登录.txt` | 首次生成的网关密码；修改密码后删除 |
| `submissions.json` | 本地聊天的发送去重记录、正文与队列 |
| `creations.json` | 新建聊天、团队成员和迁移目标的创建占用与结果；发送中迁移不会自动重发 |
| `hidden-projects.json` | 新建聊天项目列表中隐藏的工作目录；不包含项目或会话内容 |
| `goal-commands.json` | 原生目标操作的请求占用、确认与结果未知记录 |
| `acp-goals.json` | ACP 网关托管 Goal 的目标、修订、派发与评估状态（0600）；与原生 Goal 账本独立 |
| `hosts/<主机哈希>/submissions.json` | 按 SSH 主机隔离的发送记录 |
| `uploads/`、`hosts/<主机哈希>/uploads/` | 本地附件和远端附件的本机副本，按会话隔离 |
| `gateway.pid` | 本网关进程记录 |
| `gateway-control.json`、`gateway.stop` | 本次实例的本地控制令牌与停止请求，退出时清理 |
| `auth-sessions.json` | 私有登录记录（令牌只保存哈希）、IP 访问规则；请勿分享，正常更新保留 |
| `.pairing-*` | 本机控制通道使用的短期配对请求/响应文件；正常退出时清理，不复制到其他设备 |
| `外网地址.txt`、`tunnel.log` | 临时隧道地址与日志 |
| `pool/<kind>/`、`pool/settings.json` | ACP 账号池快照（目录 0700、文件 0600）与自动切换设置 |
| `jev.json` | Jev 权限预判配置（0600，含 API Key） |
| `teams.json`、`team-runs.json`、`team-journal.jsonl` | 团队与成员定义、Run 状态与结果、团队事件日志 |
| `team-inputs.json`（+`.jsonl`）、`team-schedules.json`、`team-workspaces.json` | 团队输入队列台账与日志、定时运行配置、团队工作区登记 |
| `context-usage.json` | 按 Agent + 会话记录的上下文用量（0600），重启或重连后回填并标记为上次记录 |
| `acp-plans.json`、`forks.json`、`codex-question-replies.json` | ACP 计划内容、从已完成轮次分支的记录、提问卡片回应 |
| `session-activity.json`、`follow-ups.json`、`hidden-sessions.json`、`created-sessions.json` | 会话活动与未读状态、待跟进标记、列表中隐藏的会话、新建会话登记 |
| `command-receipts.json`、`conventions.json` | 斜杠命令回执、「要求 Agent 附上产物路径」等输出约定 |

服务前台日志输出到启动终端。数据目录不在项目内；项目里的 `.local/`、`.tmp/`、环境文件与本地开发记录均已加入 `.gitignore`，不要把它们上传到 issue 或公开仓库。

上述创建与目标命令账本若损坏或不可读，网关会拒绝启动，以免丢失幂等记录后重复执行。历史 `submissions.json` 的字典序对象在加载时按有效创建时间恢复队列先后；时间缺失时保留文件顺序。

上传文件保留在网关数据目录；远端副本位于该主机 `$CODEX_HOME/mobile-bridge/uploads/`（默认 `~/.codex/mobile-bridge/uploads/`）。移除草稿附件不会立即删除已上传文件；网关会清理超过七天且未被发送记录引用的本地上传，保留已发送、排队和结果未知消息引用的附件。远端副本不会自动清理。手动删除仍会使依赖该文件的历史或待发送消息无法再读取附件。

如果发送的确认响应丢失，页面会显示“发送结果待确认”，网关不会自动重发。删除发送记录会丢失去重信息与队列。

## 已知限制

- macOS 与 Windows 的真实验证范围分别记录在 [验证记录](VERIFICATION.md)；Linux 的网关构建与检查由 CI 覆盖，各 Agent CLI 在不同发行版上的实际表现仍需实机验证。
- 内部 IPC 与各 Agent 的 ACP 包装层都不是稳定的公开 API；Codex App 或 Agent CLI 更新后可能出现不兼容。
- 尚未加载的聊天可查看保存历史，发送前可能需要在 App 中打开一次。
- **SSH 远端会话只读**：可读取列表与历史、配置通知与已读，不能发送、审批、改设置或上传附件；SSH 文件下载尚未接入。远端读取复用桌面 App 保存的非交互 SSH 配置，未新增 MFA 或跳板机部署支持。
- 自有服务器入口支持密码、私钥及主机指纹交互。
- 云聊天尚未接入。
- 本地文件默认只允许访问聊天引用的工作目录及 Codex visualizations 内文件；运行时事件里的桌面截图（ImageView）与 ACP 内联图片的落盘副本另有受信通道，目录外附件只显示描述。
- MCP elicitation 仅在 form 模式且 schema 受支持时可在网页填写提交；`openai/userVerification` 身份验证挑战、非 form 模式或不受支持 schema 的表单仍需在桌面处理。
- 网关内 ACP 子进程的进行中回合随网关停止而中断（历史保留）；需要跨网关重启保活时，使用 macOS 的 Agent Host。
- 保存历史的格式可能含上下文注入文本，手机排版与桌面不保证完全一致。
- 设计上复用 API、自定义 provider 和官方登录配置；实测覆盖自定义 provider，未穷举所有登录方式与服务商。

<a id="agent-deployment"></a>

## 给部署 Agent 的执行说明

网关日常使用无需 Agent。需要源码部署、自定义网络入口或 Agent 协助排错时，见 [部署 Agent 执行说明](docs/deployment-agent.md)：内含可直接复制给电脑上 Agent 的部署指令，以及环境检查、启动、验收、排错与交付模板（附英文摘要）。

## 开发与测试

项目图文介绍页位于 `site/`，使用 GitHub Pages 托管。修改 `site/` 并推送到 `main` 后，**Product website** 工作流自动发布；无需额外构建步骤。

```sh
make test           # go test ./...
make test-race      # go test -race ./...
make check          # build + vet + test + test-race 回归门禁
make check-web      # 前端解析、checkJs、Node 测试与官网演示快照核验（先 npm ci）
make conformance    # HTTP 差分对拍 golden
make android-build  # Android JVM 测试并生成 dist/mobile-bridge-android-debug.apk
make build-ios      # macOS + Xcode 生成未签名 IPA
```

修改 `web/` 后运行 `python3 scripts/build-site-demo.py` 可重新生成 `site/demo-product/web/` 的官网演示副本；该脚本会把懒加载资源写入 `#bridge-assets` 相对路径清单，直接复制文件会让子路径下的演示加载失败。

`make check-web` 会只读核验生成副本与 `web/` 一致，并覆盖缺失、多余和过期文件。

测试使用合成数据和本机临时 TCP/Unix socket，不需要真实账号、运行中的 Codex App 或模型请求。请在仓库根目录执行。

前端为原生 HTML/CSS/JavaScript，无构建步骤，但 `web/` 经 `go:embed` 打进网关二进制：修改前端或后端后都需重新编译并重启网关（`make serve` 或 `make restart`）。

## 问题反馈

欢迎提交 [Issue](https://github.com/BenedictKing/mobile-bridge/issues) 或 Pull Request。请附上系统、App/运行时版本、连接方式和脱敏后的错误信息。不要提交 API key、网关密码、完整聊天记录或私有配置文件。

## 致谢

感谢 [LINUX DO](https://linux.do/) 社区及各位佬友的支持。

感谢 [@qybgh（Luoran Yau）](https://github.com/qybgh) 在 [PR #8](https://github.com/try2love/codex-mobile-bridge/pull/8) 中对移动端计划、目标模式、附件预览和界面体验的贡献。v1.3.1 在该贡献基础上完成目标控制、通知和交互优化。

## 许可证与参考

项目源码使用 [MIT License](LICENSE)。Codex App 与各 ACP Agent CLI 均为独立软件，不随本项目分发。`cloudflared` 由用户自行安装或由 `scripts/bundle-cloudflared.py` 按锁定版本与 SHA-256 获取，附带其自身许可证；二进制不提交到源码仓库。

- [OpenAI Codex App Server 文档](https://learn.chatgpt.com/docs/app-server)
- [Cloudflare Quick Tunnel 文档](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/do-more-with-tunnels/trycloudflare/)
- [cloudflared 官方源码](https://github.com/cloudflare/cloudflared)

