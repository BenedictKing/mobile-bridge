# Web 界面导航状态规格

> 本文是 `tests/test_navigation_states.js` 的判定依据：测试按下表逐格、逐转移断言。
> 改导航行为时先改这里，再改测试和代码；测试锁定的是本规格，不是某次实现。

## 1. 状态维度

| 维度 | 取值 | 谁能改变它 |
|---|---|---|
| T 左侧 Tab | `chats` / `teams` | **只有**用户点 Tab；刷新后从 sessionStorage 还原 |
| R 右侧内容 | `welcome` / `chat(id)` / `teamChat(team)` / `dashboard` / `run(team,run)` / `runChat(id)`（从 Run 打开的成员会话） | 列表点击、画布/工作台链接、hash 深链、返回 |
| S 进入来源 | 聊天列表普通行 / 聊天列表团队行（主控会话行、项目默认团队行）/ 团队列表团队行 / 团队列表「团队运行总览」/ 画布或工作台里的 Run 链接 / hash 直达 / 返回 / 刷新 | — |
| L 布局 | `desktop`（两栏并排）/ `compact`（≤720px，列表与详情互斥） | 视口 |

T 与 R 必须正交：R 的任何变化都不能改写 T，T 的变化也不能改写 R。
S 不属于状态，只是转移的入口：同一个 R 从不同 S 进入，结果（URL、高亮、返回目标）必须相同。

## 2. 右侧内容与 URL、高亮的对应

URL 与高亮都是 R 的函数，和 S、T 无关。

| R | `location.hash` | 聊天列表高亮 | 团队列表高亮 |
|---|---|---|---|
| `welcome` | 空 | 无 | 无 |
| `chat(id)` | `#<id>~<host>` | 该会话行 | 无 |
| `teamChat(team)` | `#team=<teamId>` | 代表该团队的那一行（最近交互模式是主控会话行；按项目模式是项目默认团队行，主控会话已标记待跟进时是该会话行），恰好一行 | 该团队行 |
| `dashboard` | `#teams` | 无 | 「团队运行总览」 |
| `run(team,run)` | `#run=<teamId>/<runId>` | 无 | 无 |
| `runChat(id)` | `#<id>~local`，`history.state.chatRunOrigin` 记录来源 Run | 该会话行（若在列表中） | 无 |

已标记「待跟进」的会话行移到聊天列表顶部的「待跟进」分组，高亮随该行移动。按项目模式下，主控会话被标记时由这一行代表团队，项目默认团队行不再高亮。

每份列表最多一行高亮；隐藏的那份列表在切换到它时按此规则重新渲染，不得残留旧高亮。

## 3. 转移表

| 动作 | R' | T' | 历史栈 |
|---|---|---|---|
| 点 Tab「聊天」/「团队」 | 不变 | 所点 Tab | 不变 |
| 聊天列表点普通会话行 | `chat(id)` | 不变 | compact 且当前无 hash：push；其余 replace |
| 聊天列表点团队行（主控会话行或项目默认团队行） | `teamChat(team)` | 不变 | 同上 |
| 团队列表点团队行 | `teamChat(team)` | 不变 | 同上 |
| 团队列表点「团队运行总览」 | `dashboard` | 不变 | push `#teams` |
| 工作台点团队 / Run | `teamChat` / `run` | 不变 | push（返回回到工作台） |
| 画布或团队聊天里点 Run | `run(team,run)` | 不变 | push（返回回到团队聊天） |
| Run 页点成员会话 | `runChat(id)` | 不变 | push（返回回到 Run 页或画布） |
| Run 页返回按钮 | 所属 `teamChat`；从工作台进入则回 `dashboard` | 不变 | 有压栈来源（工作台 / 团队聊天）则 back，其余 replace |
| 浏览器 / 手势返回 | 栈中上一条对应的 R；compact 下回到列表时右侧关闭 | 不变 | back |
| 刷新 | 由 hash 还原同一个 R | 由 sessionStorage 还原 | 不变 |
| hash 深链直达 | hash 对应的 R | 不变 | replace |

desktop 下列表→详情只 replace（两栏并排，没有「退回列表」这一步）；compact 下从列表进入详情只压一条，详情内互跳只替换，所以返回一次必回列表。例外：团队聊天 → Run 与工作台 → 团队 / Run 一样压栈，让 Run 页的返回按钮与浏览器 / 手势返回落到同一处（团队聊天），桌面上浏览器后退也不会直接离开应用。

## 4. 不变量

每一步转移之后都必须成立：

- **N1 Tab 只由用户改变**：除点 Tab 外，任何动作前后 T 相同。
- **N2 切 Tab 不动右侧**：点 Tab 前后 R 和 `location.hash` 相同。
- **N3 URL 由 R 决定**：`location.hash` 等于第 2 节表中 R 对应的值，与进入来源无关。
- **N4 高亮由 R 决定**：两份列表的高亮行等于第 2 节表中 R 对应的行，每份最多一行。
- **N5 刷新还原**：在任意状态刷新，R、T 与刷新前相同。
- **N6 返回可预期**：compact 下从列表进入任何详情后返回一次，回到进入前的列表（T 不变、右侧关闭）；从工作台进入的团队 / Run 返回回到工作台；从团队聊天打开的 Run 返回回到该团队聊天（返回按钮与浏览器返回一致）；从 Run 打开的成员会话返回回到该 Run 或画布。
- **N7 Run 可达**：团队 `/runs` 返回的每个 Run，都能从该团队的团队聊天经界面点击打开（不要求用户手输 URL 或切到工作台）。

第 5 节另有工作台与 Run 生命周期的不变量 W1–W3。

## 5. 团队工作台与 Run 生命周期

工作台多一个维度 V（视图）：`issues` 事项看板 / `records` 执行记录 / `plans` 计划执行。

- **W1 计数口径不随视图漂移**：页头摘要（`团队 · 运行中 · 需处理`）与 V 无关，始终按 Run 统计。
  KPI 和筛选按 V 统计，因此必须排在视图切换之下，并在标签上写明计数对象（「需处理事项」/「需处理 Run」），
  不能出现同一个「需处理」在不同视图给出不同数字。
- **W2 需处理必有出口**：Run 分组为 `attention` 时，打开它的 Run 页必须至少有一个可用操作能让它离开 `attention`：

| Run 状态 | 分组 | Run 页上的出口 |
|---|---|---|
| `created` `planning` `dispatching` `collecting` `reducing` | active | 无需用户操作；有待答问题时归入 attention，出口是回答卡 |
| `waiting_input` `paused` | attention | 回答卡 / 继续 |
| `failed` `outcome_unknown` | attention | 关闭追踪（必须填原因）；可重试的任务另有重试 |
| `completed` 且目标未满足、未关闭 | attention | 确认符合要求（检查未就绪时禁用）/ 补充验收条件 / 关闭追踪 |
| `completed` 已满足、已关闭的终态、`cancelled` `stopped` | terminal | 无 |

- **W3 出口可达**：工作台和团队聊天里展示为「需处理」的 Run，点一次进入 Run 页后就能看到 W2 的出口，不需要再找入口。

## 6. 测试夹具与覆盖

- 测试：`tests/test_navigation_states.js`，随 `npm run test:web` / `check:web` 运行。
- 驱动：`tests/helpers/nav-browser.js` 用 `playwright-core` 启动本机或 CI 自带的 Chrome/Chromium（不下载浏览器，可用 `CHROME_PATH` 指定），
  直接打开 `web/` 源码；本地没有浏览器时整组跳过并标注「环境未就绪」，CI 上没有浏览器直接失败。
- 夹具：`tests/helpers/nav-gateway.js` 在 Node 侧应答 `/api/*`。两个团队（各有主控会话）、两条普通聊天、一条成员会话；
  `网页团队` 有三个 Run：消息触发且执行中、网页新建且失败、旧数据且结果待确认（目标结果形状取自真实账本经 `EvaluateGoal` 的投影）。
- 状态全部从 DOM 读出（`observe()`），不读内部变量：右侧内容、Tab、hash、两份列表的高亮、compact 下列表是否可见。

| 用例组 | 覆盖 |
|---|---|
| 入口 × 布局（5 × 2） | N1–N5；desktop 另测 N2 与两份列表的 N4，compact 另测 N6 |
| 深链 × 布局（5 × 2） | N1、N3（含主控会话深链归一为 `#team=`） |
| 工作台进入团队 / Run、Run 打开成员会话（各 × 2） | N6 |
| 团队聊天「执行记录」 | N7 |
| 需处理 Run 的出口 | W2、W3 |
| 工作台三个视图 | W1 |

新增入口、右侧内容或布局时，先在第 1–3 节加行，再在测试里加对应的格子。
