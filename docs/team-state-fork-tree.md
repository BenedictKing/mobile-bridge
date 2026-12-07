# 团队功能完全状态分叉树

> 目的：把团队功能所有可能的状态与分支一次列全，标出每个叶子节点上用户看到什么、能做什么、怎么离开，进而定位死路和界面缺口。
> 依据：`internal/team`、`internal/httpd/team*.go`、`web/team*.js` 源码（2026-12-04，HEAD `5b3b3f13`）。每条结论附 `文件:行号`；标「未核实」的为推断。
> 2026-12-07 在 HEAD `e132217` 上全量复核过一次，复核后的状态树、「已修」声明的核对结果和新发现的缺口 N1–N30 见 §10。§1–§7 的正文仍是旧基线时的快照。

## 0. 阅读方式与总览

- 标记：⚠ = 有缺口；⚠⚠ = 死路，或会给出错误结论；✓ = 路径完整。
- 一条用户消息在系统里依次经过这几层，每层都可能分叉：

```
用户消息 ─► §1 输入队列（queued → routing → routed / waiting_input）
              │ 新建 / 追加 / 修订
              ▼
           §2 Run（created → dispatching ⇄ waiting_input / paused → reducing → 终态）
              │ 主控回合输出动作
              ▼
           §5 提议闸门（proposed → executed / rejected）── §5.3 成员问题
              │ delegate
              ▼
           §3 Task（planned → dispatching → running → 终态）
              │ 全部 completed
              ▼
           §4 目标评估（evaluating → complete / continue / blocked → goal_loop 停靠）
              │
              ▼
           结果卡（尚未评估 / 待验证 / 结果待确认 / 部分达成 / 已达成 / 已关闭）
§6 策略、§7 Swarm / 定时 / 重启，横跨以上各层。
```

- 当前实例对照：`second-brain-app团队` 的 Run `2fcf031b` 同时命中 §8 的 #9（到上限后点「继续」报 409）和 #1（修订 Run 建好后父 Run 永驻）；12 个任务名额里有 3 个是 actfix 修复任务（#21）。

## 1. 消息入口：输入队列与路由

### 1.1 受理（`httpd/team_inputs_queue.go:105-124`）
- 前端固定带 `teamIssueRoutingVersion:'2'`（`team-chat.js:14-18`）→ 所有团队消息都走持久队列 + Issue 归类，响应里**不再返回 runId**。
- 以下情况拒绝受理：正文为空或超过 10000 字 / 附件不属于主控会话 → 400；同 ID 不同内容 → 409；已删除的 ID → 404；待处理消息数达到 `maxPendingInputs`（64）→ **429**。

### 1.2 路由决策树（`inputroute.go:114-227`，每 15s 一轮 + 有事件时唤醒）
- **A. 已有固定意图**（routing / waiting_input 且 RouteStatus 非空）→ 跳过重新判断，直接去建 Run 或任务 ⚠（见 G1）
- **B. 还没有意图** → 先算出未结束、且没到 goal_loop 上限的 Run
  - B1 指定了目标任务 → **生产环境里不可达**（没有 API 会写 TargetTaskID）
  - B2 指定了目标 Run（用户在面板上选了归属）：Run 不存在或已结束 → 停靠；Run 到了 goal_loop 上限 → 修订 Run；Run 是显式计划 → 停靠；否则追加到该 Run
  - B3 有多个未结束的 Run → 停靠「请选择归属」（附可选的 Run 列表 `routeChoices`）
  - B4 只有 1 个未结束的 Run：是显式计划 → 停靠；否则 **追加**（follow_up）
  - B5 所有 Run 都已结束或到上限 → **修订 Run**（amend，父 Run 取最近一个）
  - B6 团队还没有任何 Run → **新建 Run**
- 停靠原因附加：24 小时内派发次数超过 `queueDispatchBudget`（48）→ 停靠，**已有意图的消息也受这条限制**
- 建 Run 或任务失败 → 停靠，**意图保留不清**（`inputroute.go:201-208`）

### 1.3 队列状态

| 状态 | 用户能做的操作 | 备注 |
|---|---|---|
| queued | 修改、优先、取消 | — |
| routing | 无（只有 `revoke-route`，**前端没有调用**） | — |
| waiting_input，无意图 | 选择归属 Run、取消 | 每轮重新判断，能自愈 |
| waiting_input，有意图 | 只有 `revoke-route`（**前端没有调用**） | **永久卡住** ⚠⚠ |
| routed | 删除（要求关联的 Run 已结束、消息未关联 Issue） | — |
| cancelled | 删除 | — |
| failed | — | **常量存在但全仓没有任何地方赋值，不可达**；前端却有「失败」这个词条 |

### 1.4 Issue 归类（`issueproposal.go`）
- 由模型（主控输出的 `<team-issues>`）决定，网关只做机械校验：必须覆盖全部原文、片段不能重叠、标题长度合规等。
- 结果：有任一 clarify 片段 → clarification；有 create/link → linked；全是 ignore → ignored。
- 校验失败 → actfix 修复；修复用完 → **failed，没有重试，也没有手工关联入口** ⚠。
- clarification：**没有「已澄清」这个出口**，只能另发一条新消息；原气泡永远显示「需要澄清」，所属 Issue 一直显示「等待处理」⚠。

### 1.5 消息遇到不同 Run 状态时
- reducing（验证中）→ 意图固定为 follow_up，被拒「正在验证」→ 验证结束后 Run 变成 completed → 每轮报「**运行已结束，不能取消**」→ 永久卡住，并且一直占着 64 条待处理名额 ⚠⚠（G1）
- paused / waiting_input（没到上限）→ 追加，并显式恢复为 dispatching。
- 因预算或额度停靠的 Run → 新消息会清掉停靠原因，但不补预算 → 下一轮又停靠，状态来回抖动 ⚠
- goal_loop 到上限 → 修订 Run；**旧 Run 永远停在 waiting_input**，一直挂在「需要关注」分组里 ⚠
- 达到 `maxActiveRuns`（2）→ 路由层不检查，新 Run 显示已受理，但任务一直 planned，**没有任何提示** ⚠
- 网关重启后：只做一次重新路由，**15s 的定时轮询不会自动启动**；之前停靠的消息要等下一条消息进来才会重试 ⚠

## 2. Run 生命周期

终态：completed / failed / cancelled / stopped / outcome_unknown（`runner.go:4452`）。终态之间的优先级是 failed > cancelled > outcome_unknown > stopped（`reducer.go:361-370`）。`planning`、`collecting` **没有任何地方写入**，前端对应的标签和「收集分支结果」分支是死代码。

- **created** → 第一轮推进时变成 dispatching（`runner.go:731-737`）
- **dispatching**（执行中）
  - 所有任务都结束 → 依次补收尾任务、目标评估、失败分诊 → 判定为 completed 且配置了验证命令 → **reducing**；否则收尾为对应终态
  - 预算用完 / 任务停靠 / 结果未知 / 工作区丢失 / 转发违规 / goal_loop → **waiting_input**
  - Run 超时 → 非终态任务置 failed 后收尾；**有未回答问题的任务不受超时影响，Run 也不会结束** ⚠
  - 卡住不动 → 只发通知，不改状态
- **reducing**（验证闸门）：退出码 0 → completed；非 0 → waiting_input `verify_failed`；有规划但还没 complete → 回到 dispatching
  - 这期间发聊天消息会被拒「正在验证」（并引出 §1.5 的永久卡住）⚠
  - 验证还在跑时点暂停，验证结果落账前又点继续 → 回到 dispatching → 验证结果落账但判定不执行 → **退出码非 0 也会被收尾成 completed** ⚠（`runner.go:3971` + `verify.go:362` + `runner.go:1494`，代码推导已核对，未实测）
- **paused**：继续 → dispatching / reducing；在途任务出问题 → 升级为 waiting_input；超时和卡住计时都暂停
- **waiting_input**：详情页固定显示「继续 / 取消 / 创建修订 Run」三个按钮（`team.js:2312-2347`），**前端不根据 nextAction.kind 渲染专门按钮**

| 停靠原因 | 下一步提示 | 点「继续」 | 问题 |
|---|---|---|---|
| goal_loop（还没到上限） | 查看阻塞原因 | 重新评估 | 提示太泛 |
| goal_loop（任务数或轮次到上限） | 查看阻塞原因 | **409 报错** | 按钮照常显示；要去聊天发消息这件事用户发现不了 ⚠⚠ |
| goal_loop（自动派发关闭） | 查看阻塞原因 | 继续后又停 | 不引导去设置页 ⚠ |
| verify_failed | 重新验证 | 重跑验证 | ✓ |
| budget_exhausted | 追加预算后继续 | 追加预算 | ✓ |
| 停靠：额度 / 认证 / 未配置 / 成员下线 | 处理…后继续 | 重新派发 | ✓ |
| 停靠：workspace_unresolvable | 处理执行环境问题后继续 | **不重新派发，Run 变 stopped** | 界面和后端行为不一致 ⚠⚠ |
| 结果未知 | 核查原会话结果 | 结果未知的任务转 stopped | 任务从没派发过时，核查是空操作；中断更新的意图会被悄悄丢掉 ⚠ |
| 工作区丢失 | 恢复工作区或创建修订 Run | 依赖它的任务全部终止 | ✓（提示正确） |
| 转发违规 / 哈希漂移 / 计划外任务 | 查看阻塞原因 | 重新规划后继续 | 提示太泛 |
| 有未回答的问题 | 回答成员的问题 | — | 会话失联时没法回答 ⚠ |

- **修订 Run 建好后，父 Run 永远停在 waiting_input**（`amend.go:108`，不会改父 Run 状态）⚠⚠，连带挡住：
  - 删除团队、换主控、换审查成员、移除成员 → 409（`httpd/teams.go:453-520`）
  - 定时任务被永久跳过（`schedule.go:743-883`）
  - **关闭目标追踪被拒**「请先停止执行」（`goal_review.go:241`）
  - 停靠消息的「选择归属 Run」列表里仍然列出它，选了却被改判为修订 Run
- waiting_input 时批准主控提议：只唤醒推进循环，但推进段一看到 waiting_input 就退出 → 提议不会执行，界面也没有反馈 ⚠
- 状态行直接显示机器前缀 `goal_loop:`、`verify_failed（…）`、`budget_exhausted（…）` ⚠
- **completed**：下一步提示按目标结论生成（`team_goals.go:142-161`）；能做的只有目标评估和创建修订 Run
- **failed / stopped / cancelled**：只能创建修订 Run；**没有原地重试**
- **outcome_unknown**：核查原会话后可以回到 waiting_input（这是唯一一条从终态回到非终态的路径）；**这个状态不发通知**（`runner.go:4436-4450`）⚠

## 3. Task 生命周期

终态只有 5 个：completed / failed / cancelled / outcome_unknown / stopped（`runner.go:4464`）。前端任务卡上，所有状态都只有「打开原会话」这个按钮；completed 且 Run 未结束时可以「转发」；isolated 工作区任务另有「查看改动 / 清理」（`team.js:2454-2486`）。**任务级 retry / cancel / reassign / apply 的接口都不存在**（`httpd/teams.go:208-219`）。

- **planned / ready**
  - 依赖未完成 → 原地等待；依赖终止 → stopped「依赖分支已终止」
  - 成员忙、并发满、AIMD 冷却、写锁被占 → 本轮跳过
  - exclusive 写锁且成员 cwd 解析不到 → 不派发，直到 Run 超时（7200s）；~~不报错~~ 下一步已说明原因 ✓ `d64773a1`
  - 派发时出现确定性错误（成员不存在、内容超长、worktree 绑定失败）→ failed；成员下线 → stopped（可以重新上线）
- **dispatching**
  - 出现 turn → running；队列显示 failed → 按失败分类处理；被移出队列 → stopped
  - 账本条目丢失，或会话空闲但找不到对应 turn → **outcome_unknown** + Run waiting_input
  - 超时 → failed
- **running**
  - 有未回答的问题 → 任务超时计时被重置，Run 超时也跳过 → 会话失联时**永久挂起，写锁也不释放，波及其他 Run** ⚠⚠
  - 会话不可达 / 找不到 turn → 只能等任务超时（1800s）
  - 成员中途被下线 → **完全感知不到**（只在派发时检查一次），要等超时后 failed ⚠
  - 主控执行任务返回了 team-actions → failed
- **completed**
  - 写任务完成后，涉及同一路径的旧审查结论标为 stale（过期）→ **没有重新审查的路径，目标会一直卡在待验证** ⚠
  - 审查任务没给出结论 → 追加一次 `revfix-` 修复（上限 1 次），用完后记为 unknown
  - ~~审查任务**没声明 reviewOf** → 即使结论是 passed 也被降为 unknown → **目标永远确认不了**~~ ✓ 已修 `f21be8cd`（`goal_outcome.go:335`；与 `model.go:492`「保持旧行为」的注释矛盾）
- **failed**
  - 来源：确定性失败 / context_overflow / 重试用完（默认 `maxTaskRetries=1`）/ 超时
  - 自动恢复：**无**；只有自动派发开启时，主控会分诊第一个失败任务（上限 2 次，只看第一个，`triage.go:62-69`）
  - Run 因此变为 failed；界面明确提示「失败的任务不会重试」，只能新建修订 Run ⚠
- **stopped**（按 Outcome 分叉）
  - 额度 / 认证 / 未配置 / 成员被禁用 → Run waiting_input；点「继续」后用新 submission 重新派发 ✓
  - `workspace_unresolvable`（工作区解析不了）→ **不在可重新派发的白名单里**；界面却提示「处理后继续」，点了以后 Run 直接变 stopped ⚠⚠（`aimd.go:173-177` 与 `team.js:2282` 对不上）
  - 工作区丢失 → 界面正确提示「需要修订 Run」✓
- **cancelled** → 界面上只有「创建修订 Run」
- **outcome_unknown**
  - 后台周期对账只会单向纠正为 failed / cancelled，不会把任务改回 ready
  - 用户能做的：核查原会话（recheck）、继续（全部转 stopped，不再重发）、取消
  - 核查对「主控控制任务」**结构性无效**（`recheck.go:54-57`）⚠；同一条原文出现多个回合时也无效
  - Run 已经结束后**核查入口就消失**（只在 outcome_unknown / waiting_input 状态下出现）⚠
- **update_pending**（插入或中断更新）：前端**没有任何调用和展示**；网关重启后没有人收口，从 journal 重建时还会被落成 stopped ⚠
  - 对 failed 的任务做更新 → 新任务依赖原任务 → 立刻被级联 stopped，但接口返回的是 accepted ⚠
- **worktree 改动**：没有 apply 接口，`autoApplyChanges` 被拒绝；直接点「清理」，未合并的改动就没了，界面也没有引导 ⚠

## 4. 目标规划、续做与评估

### 4.1 是否带规划
- 团队聊天发起的 Run（`planningVersion=1`）带 `Planning{MaxIterations:3}`（`runner.go:431-434`，`httpd/teams.go:996-999`）。
- Run 对话框创建的 Run、开了 Swarm 的团队的 Run：`Planning==nil`，走无规划分支。

### 4.2 Planning.Status 分叉
- **planning**（`runner.go:433`）→ 主控首轮有动作 → running（`goal_planning.go:161-163`）
- **running** → 所有任务 completed → 自动加一个 `lead-goal-check-N` 评估任务，Iteration+1 → evaluating（`goal_feedback.go:83-126`）
  - 有任务不是 completed（例如 first_success 模式下被取消的败选者）→ 不评估（`goal_feedback.go:94-96`）⚠ 未核实是否可达
- **evaluating** → 主控回复里的 feedback 决定：
  - **complete**：所有条件都 met 且有证据，verify/review 也通过 → 自动判为「目标已达成」（`goal_outcome.go:510`）→ 验证闸门；验证失败时回到 running（`verify.go:367-375`）
  - **continue**：必须写明剩余工作并派出至少一个 delegate（`goal_planning.go:311-326`）
    - Iteration≥3 或 NoProgress≥2 → 强制转为 blocked，**本轮动作被丢弃**（`runner.go:3139-3143`）⚠
  - **blocked** → 停靠（下一节）
  - 输出不合规 → actfix 修复任务（§5.2）
  - 评估期间用户发了新消息 → 本轮评估过期作废，回到 running，但 Iteration 已经加过 1（`runner.go:3036-3046`）⚠

### 4.3 停靠：`waiting_input` + `goal_loop:`（`goal_feedback.go:149-164`）

| 停靠原因 | 点「继续」 | 发聊天消息 |
|---|---|---|
| blocked 的阻塞项（Iteration<3） | 重新评估 | 追加到原 Run |
| 自动派发关闭 | 刚继续又以同一原因停靠 ⚠ | 主控只出提议，又停靠 ⚠ |
| 任务数量已达上限 | **报错**「目标续做上限已到」（`runner.go:3940`） | 新建修订 Run（`inputroute.go:129-160`） |
| 评估轮次已达上限 | **报错** | 新建修订 Run |

界面：这四种原因都落到兜底的「查看阻塞原因」（`waiting.go:14`）；「继续」按钮一直显示，提示文案也一直是「继续会派发剩余可运行的任务」（`team.js:2286,2321`）。

### 4.4 结果标签判定顺序（`goal_outcome.go:399-527`）
1. 默认：尚未评估，原因「尚无可查看的最终结果。」
2. Run 已取消 → 已取消（直接返回，**跳过后面的关闭处理**）
3. 满足任一条件即算 blocked：Run 不是 completed、有任务 outcome_unknown、有未回答的问题
4. completed 且有结果 → 结果待确认
5. 必要的 verify/review 没通过 → 待验证
6. `CanConfirm = !blocked && 有结果`；Swarm 没通过时强制为 false
7. 有用户确认记录：证据没变 → 按用户逐条结论得出部分达成/未达成/已达成；证据变了 → 清空条件，提示「目标或执行证据已变化」
8. 有规划且没有用户记录：规划没到 complete → CanConfirm=false，原因取 StopReason（会带着 `goal_loop:` 前缀直接显示）
9. 已关闭 → 标签改为「已关闭」，CanConfirm=false

### 4.5 各种 Run 状态下用户在结果卡上能做什么（`team.js:140-198`，只有 `executionStatus==='completed'` 才可操作）

| Run 状态 / 条件 | 标签 | 可确认 | 界面操作 |
|---|---|---|---|
| waiting_input，无规划 | 尚未评估（原因写「尚无结果」，同一张卡却显示「已有结果」）⚠ | 否 | 无 |
| waiting_input，有规划 | 尚未评估 / 部分达成（原因带 `goal_loop:` 原文）⚠ | 否 | 无 |
| 进行中 | 尚未评估 / 部分达成 | 否 | 无 |
| failed / stopped / outcome_unknown | 尚未评估（原因写「将继续评估」，实际不会再评估）⚠ | 否 | **无，也不能关闭追踪**（服务端其实允许关闭，`goal_review.go:241`）⚠ |
| completed，有结果 | 结果待确认 | 是 | 确认符合要求、关闭追踪（**没有「不符合」选项**）⚠ |
| completed，必要检查没过 | 待验证 | 否 | 关闭追踪 |
| completed，规划已 complete | 目标已达成（由主控判定） | — | 无 |
| cancelled | 已取消 | 否 | 无；通过 API 关闭后界面也不显示「已关闭」⚠ |

### 4.6 用户的操作入口
- assess：前端只会发「全部 met」（`team.js:177`）；部分达成、未达成只能走 API。
- close：要求 Run 已结束（`goal_review.go:241`）。
- define（修改验收条件）：**前端没有入口**。

### 4.7 多个目标范围的聚合（`httpd/team_goals.go:111-161`）
- 每个关联的 Issue 是一个范围，未归类的输入合成一个 `run` 范围。列表显示其中最差的一个。
- 只有 `run` 范围会套用规划投影（第 8 步），Issue 范围不套用 → 同一个 Run 里可能一张卡显示「尚未评估」，另一张显示「结果待确认」且可以确认 ⚠。

## 5. 主控提议与成员请求

### 5.1 主控动作（delegate / request_context / summarize）
- 合法动作一律先记为 `proposed`（`runner.go:3152-3189`）。`passActions` 只在 Run 处于 dispatching 时运行（`runner.go:833`）。
- 执行闸门：`AutoDispatch || Approved`（`actions.go:1766`）；summarize 总是执行。
- 执行前再校验一次，不通过就标为 rejected，并用红字显示原因（`team.js:2690`）。
- **闸门关闭的提议不会拦住 Run 收尾**（`actions.go:1738-1761`，刻意设计，为了让关闭自动派发的 Run 能收尾）。

| 场景 | 结局 |
|---|---|
| 自动派发开启 | 执行或被系统拒绝 |
| 自动派发关闭 + 无规划 + 主控任务是最后一个 | **当轮就收尾为 completed，提议作废；主控的文字被当成结果，用户可以「确认符合要求」** ⚠⚠ |
| 自动派发关闭 + 有规划 | 停靠为「自动派发关闭」；批准后显示「已批准，等待执行」，但要再点「继续」才执行；执行完又停靠，永远评估不到 ⚠⚠ |
| 自动派发关闭 + 还有成员任务在跑 | 能批准，下一轮执行 |

### 5.2 主控输出不合规时的修复循环
- 以下情况都会触发修复：没有动作也没有正文、控制回合里编辑了文件、任务型输入没派出 delegate、字段违规（例如 request_context 带了 workflowId，`actions.go:617`）。
- 修复任务 `actfix-*-n` 最多 3 次（`actions.go:44`）；第 4 次失败 → 主控任务失败 →（分诊会跳过主控任务，`triage.go:63`）→ Run 失败 ⚠。
- 修复任务**也算进 maxTasksPerRun**，会提前把 Run 推到「任务数已达上限」（本次 `2fcf031b` 就有 3 个 actfix 任务）⚠。

### 5.3 成员问题、权限审批与输入请求（`questions.go`）
- 分类：ACP 提问 → question；权限 → permission（有 10 秒宽限）；requestInput → input；Codex 审批 → permission / session；其他 → session。
- 每个任务最多 3 个未回答问题；第 4 个不登记，团队界面看不到（`questions.go:400`）⚠。
- 状态：
  - **open**：任务仍是 running，Run 不进入 waiting_input；任务超时计时会被重置，Run 超时也会跳过这个任务。
  - **answered**：已回答。
  - **withdrawn**：分三种，task_terminal（任务进入终态）、run_finished（Run 终局）、stale（会话里的卡片消失）。
- 界面：question/permission 显示选项按钮；input 显示文本框；session 只给「打开成员会话」。
- **成员会话失联**：回答始终送不到（`questions.go:617`），问题撤不掉，任务和 Run 都不会超时 → 无限挂起，只能取消 Run ⚠⚠。
- Run 暂停时，「下一步」只显示「等待继续」，不提还有未回答的问题（`httpd/teams.go:3193`）。

## 6. 团队、成员与策略

### 6.1 团队与成员操作
- 创建：名称 1–120 字、最多 50 个成员、成员必须属于同一个项目、主控不能是 codex（`httpd/teams.go:239-365`）。
- **有未结束的 Run 时会被拦（409）**：删除团队、换主控、换审查成员、移除成员。由于 §2 的父 Run 永驻问题，这些操作可能**永久**被挡 ⚠⚠。
- **运行中可以随意改**：停用成员、换绑会话、改角色（`httpd/teams.go:621-725`，没有守卫）。
  - 停用后 → 派发时停靠「请重新上线或换绑其他 Agent」，但**换绑会话没有界面入口** ⚠
  - 正在运行的任务感知不到停用（§3）
- 「移除成员」没有二次确认（`team-chat.js:745`）。
- 设置面板遇到 409 后不会自动刷新，要关掉重新打开（`team-chat.js:818-820`）。
- 默认值不一致：界面新建团队时自动派发默认开，API 的 DefaultPolicy 默认关（`model.go:343` vs `team.js:1447`）。

### 6.2 策略字段：会导致什么状态、界面能不能改

| 字段（默认值） | 会导致的状态 | 界面能改 |
|---|---|---|
| autoDispatch | 关闭时：提议需要批准（§5.1）、规划停靠、失败不分诊；**开启后不会自动恢复**，仍要手动点「继续」 | 能 |
| autoWorktree / swarmEnabled | 关闭时 `workspaceId:"auto"` 被拒 / Swarm 只对新 Run 生效 | 能 |
| budgetUnits（0） | 用完 → budget_exhausted | 能 |
| maxTasksPerRun（12） | goal_loop 上限 → 只能走修订 Run；actfix 修复任务也计入 | **不能**，卡片上也不显示 ⚠ |
| maxActiveRuns（2） | 满了以后任务静默停在 planned，没有事件也没有提示 | **不能** ⚠ |
| queueDispatchBudget（48/24h）/ maxPendingInputs（64） | 消息停靠 / 429；**提示文案叫用户「去调整」，界面却没有入口** | **不能** ⚠ |
| taskTimeoutSecs / runTimeoutSecs / maxTaskRetries / 并发相关 | 超时转 failed、重试次数 | 不能 |
| writePolicy / autoApplyChanges | **全仓没有读取点**（死字段）；后者设为 true 直接 400 | 不能 |
| workspaceMode=isolated | 团队级被拒「后续阶段提供」，但任务级其实已经支持 | 不能 |

- 运行中改策略：普通 Run 每轮读取最新值，立即生效；Swarm Run 用创建时的快照，改了不生效。

## 7. Swarm、定时与重启恢复

### 7.1 Swarm（`swarm.go`、`swarm_runner.go`、`team-swarm.js`）
- awaiting_contract → 用户提出验收契约 → awaiting_confirmation → 接受并冻结 → running → 评测 evaluating
  - passed + 证据校验通过 → pending_confirmation → Run completed
  - failed → repair_needed → 自动创建 `swfix-` 修复任务 → 重新评测；超过 MaxRepairs 或同一问题出现 2 次以上 → blocked
  - inconclusive / 契约不符 / 范围变更 / 审查不独立 / 容量不足 / 越界写 / 集成失败 → **blocked**
  - MaxEvals 用完或到达截止时间 → **budget_exhausted**（契约已冻结，不能原地加额度）
- 界面不显示 `swarm.status`，标签表里也缺 blocked / evaluating / repair_needed / budget_exhausted（`team-swarm.js:100-106`）⚠
- **blocked 或预算用完时，Run 不会收尾**，一直显示「执行中」，也不发通知；**等到 Run 超时，又被直接收尾为 completed，并发出完成通知**（`runner.go:2588-2590` 没有判断 Swarm 是否通过）⚠⚠
- 修订 Run 继承父 Run 的 ChainID 和截止时间，评测和修复预算按整条链累计 → 新建的修订 Run **可能一启动就 budget_exhausted** ⚠
- 评测结果为 outcome_unknown → 复验被拒「待核查」，全仓也没有任何代码会把这次评测迁走 → 死路 ⚠

### 7.2 定时（`schedule.go`）
- 未配置 → 启用 / 停用；间隔不少于 300s
- 到期时：
  - 团队已删 → 清理定时记录
  - **团队有任何未结束的 Run（包括 waiting_input / paused）→ 跳过本次，不排队**
  - 团队空闲 → 新建 Run（autoPlan=false）
- 挂起的旧触发会在团队空闲后立刻执行，与「错过不补跑」的语义不一致
- 创建失败 3 次后放弃；cron 没有可达时间时自动停用 → **都只写日志，界面只显示「启用中 · 下次…」** ⚠
- 叠加 §2 的父 Run 永驻 → **定时永远不触发** ⚠⚠
- 与 maxActiveRuns 叠加：照常建 Run，但任务不派发，超时计时却已经开始（未精确核实）

### 7.3 重启与持久化
- 重启时：终态 Run 跳过；waiting_input / paused 的 Run 只对账、不自动继续；执行中的 Run 重新计时并启动推进循环。
- 任务对账（`recovery.go:98-391`）：
  - 以 journal 里的终态为准
  - 快照显示终态但 journal 没有佐证 → outcome_unknown
  - 账本里没有条目 → 回到 ready 重新发送（如果 submissions 账本本身丢了，会重复下发，未核实）
  - 会话已失联 → outcome_unknown
  - 输入哈希漂移 → stopped
- **journal 损坏 → 网关直接 Fatal 起不来**，没有修复入口（`main.go:1082`）⚠
- `teams.json` 损坏或某个条目解析失败 → 那个团队**静默消失**，也不隔离备份，下次保存会覆盖原文件；它名下的 Run 变成孤儿 ⚠⚠
- ~~`team-runs.json` 只在整个文件损坏时才会从 journal 重建；单个条目损坏，那个 Run 就直接消失~~ **已修 `82284a0`**：条目原文隔离保留、留备份、写盘（含删除团队与孤儿清理）原样写回，缺失 Run 按 journal 补回且不覆盖完好快照，团队列表提示。
- 通知只覆盖 completed / failed / cancelled / stopped / waiting_input 和卡住；paused / reducing / outcome_unknown / Swarm blocked 都**不通知**。

## 8. 死路与缺口清单（按严重度）

「已核」= 主会话逐行复核过源码；其余来自子代理读码，附行号，未实测。

### P0：永久卡死，或给出错误结论
| # | 问题 | 证据 | 状态 |
|---|---|---|---|
| 1 | ~~建了修订 Run 以后，父 Run 永远停在 waiting_input~~ **已修 `1fd45a87`、`322608b4`**：对话修订接替时收尾父 Run，重启恢复补偿存量；显式「创建修订 Run」按契约仍不写父 Run | `amend.go:108`，`goal_review.go:241`，`httpd/teams.go:516`，`schedule.go:743` | 已核 |
| 2 | ~~消息停靠时意图不清 → 目标 Run 结束后每一轮都失败，永久卡住~~ **已修 `80aabd5c`**：过时意图自动释放并在本轮重新决定，验证中不固定意图 | `inputroute.go:117,201-208`，`inputqueue.go:887` | 已核 |
| 3 | ~~审查任务没声明 reviewOf → passed 也被降为 unknown → 目标永远确认不了~~ **已修 `f21be8cd`**：派发时绑定全工作区版本，通过以版本绑定为准；非 git 工作区仍按未取得结论并说明原因 | `review.go:51-57`，`goal_outcome.go:335` | 已核 |
| 4 | ~~自动派发关闭 + 无规划 → 提议当轮作废、Run 判为 completed，一个什么都没执行的 Run 可以被「确认符合要求」~~ **已修 `4c00a2f5`**：停靠等批准或拒绝，决定后自动续跑 | `actions.go:1738-1761`，`goal_outcome.go:431-440` | 已核（刻意设计带来的副作用） |
| 5 | ~~Swarm 没通过的 Run，超时后被收尾为 completed，并发出完成通知~~ **已修 `4c00a2f5`**：超时停靠说明原因；resume 也不再直接收尾 | `runner.go:2588-2590` | 已核 |
| 6 | ~~在验证闸门窗口里暂停再继续 → 退出码非 0 也会被收尾成 completed~~ **已修 `4c00a2f5`**：未通过的结果不在闸门态时清掉重验；verify_failed 停靠后追加任务的同类路径一并覆盖 | `runner.go:3971`，`verify.go:362`，`runner.go:1494` | 已核（时序推导） |
| 7 | ~~有未回答问题时成员会话失联 → 任务和 Run 都不会超时，写锁也不释放，波及同一 cwd 的其他 Run~~ **已修 `d64773a1`**：任务超时线到达且会话不可达时撤回问题、记结果未知并释放写锁（taskTimeoutSecs≤0 时仍无兜底） | `runner.go:2288,2532`，`questions.go:617` | 3 个代理交叉印证 |
| 8 | ~~`teams.json` 条目解析失败 → 团队静默消失，下次保存还会覆盖原文件~~ **已修 `be1ab18f`**：条目隔离保留并原样写回、留备份；整文件损坏改名留存；`01fac499` 起进入应用时提示损坏与备份位置 | `store.go:94-108,141-160` | 代理 |

### P1：界面引导和后端行为不一致，用户不知道下一步
| # | 问题 | 证据 |
|---|---|---|
| 9 | ~~goal_loop 到上限：「继续」按钮照常显示，点了 409；要去聊天发消息这条路发现不了~~ **已修 `4394a89c`**：下一步按原因给出指引，到上限时隐藏「继续」 | `runner.go:3940`，`waiting.go` |
| 10 | ~~workspace_unresolvable：界面提示「处理后继续」，点了 Run 直接 stopped~~ **已修 `2f56957b`**：加入重派白名单 | `aimd.go:172-178`，`reducer.go:593`（已核） |
| 11 | ~~自动派发关闭 + 有规划：每轮都停靠，永远评估不到；waiting_input 时批准提议也没有反馈~~ **已修 `2f56957b`**：有待确认提议才停靠等批准，否则照常评估；批准后续跑（含旧停靠） | `goal_feedback.go:100`，`runner.go:696,833` |
| 12 | ~~结果未知：核查对主控任务、对从没派发过的任务都是空操作~~ **已修 `2f56957b`**：只对可核查任务给入口；「Run 结束后入口消失」未改（outcome_unknown 终态仍可核查） | `recheck.go:15-57` |
| 13 | ~~结果卡：非 completed 状态下原因文案自相矛盾；failed / stopped 不能关闭追踪~~ **已修 `f21be8cd`**；「只能确认符合」是刻意设计（`f90112dc`：问题回团队聊天补充），保留 | `goal_outcome.go:400,505`，`team.js:143,177` |
| 14 | ~~审查结论过期（stale）后没有重新审查的路径~~ **已修 `f21be8cd`**（部分）：主控 complete 被拒时附具体原因并要求重新派发审查，结果卡显示原因；无规划 Run 结束后仍需在聊天发起修订 | `runner.go:2797-2825` |
| 15 | ~~Issue 归类 failed / clarification 是单向的，没有重试或「已澄清」出口~~ **已修 `d8f3aac2`**：失败可「重新归类」（新归类 Run、失败幂等键按次数区分），需要澄清可「标记已澄清」 | `issueproposal.go:234`，`team-canvas.js:592` |
| 16 | ~~maxActiveRuns 满、exclusive 写锁解析不到 cwd → 任务静默停在 planned~~ **已修 `d64773a1`**（可见性）：下一步说明阻塞原因，工作目录解析不到给 configure；仍不自动失败 | `runner.go:1391,803`，`scheduler.go:221` |
| 17 | ~~因预算或额度停靠的 Run 被聊天消息「假恢复」，状态来回抖动~~ **已修 `2f56957b`**：预算、额度、认证、成员下线、执行环境停靠只追加任务不解除；结果未知按既有设计仍由补充消息续跑 | `conversation.go:94-97` |
| 18 | ~~队列面板把可以取消、可以选择归属的停靠消息误报成「排队操作不可用」~~ **已修 `80aabd5c`** | `team-chat.js:352-360` |
| 26 | ~~Run 暂停时「下一步」只显示「等待继续」，不提还有未回答的成员请求~~ **已修 `82284a0`**：暂停也优先显示待答请求，没有待答请求才显示「等待继续」 | `httpd/teams.go:3234` |
| 27 | ~~团队设置遇到 409 后不同步，继续用旧版本号反复失败~~ **已修 `82284a0`**：冲突后自动拉取最新团队并提示重试 | `team-chat.js` `TeamSettingsDialog.mutate` |

### P2：能力缺失、死代码、可观测性
- 19 ~~策略界面缺失：maxTasksPerRun、maxActiveRuns、queueDispatchBudget、maxPendingInputs 都只能走 API，提示文案却叫用户去「调整」~~ **已修 `ad5a75a4`**：团队管理 →「策略」完整编辑，提示文案指向该入口。
- 20 死状态和死字段：Run 的 `planning` / `collecting`、`InputFailed`、`writePolicy`、`autoApplyChanges`、TargetTaskID 分支、`/propose` 仍保留（未删）；~~update_pending 前端完全没有接入~~ **已修 `4b32b470`**：任务状态显示「等待原任务中断」，收口见下方补充表。
- 21 ~~failed 没有任何重试入口~~ **已修 `7f1c8d10`**：失败 Run 的下一步改为「创建修订 Run」并说明复用已完成结果；分诊只看第一个失败任务、修复任务计入 maxTasksPerRun 仍按现状。
- 22 ~~定时失败、跳过、自动停用都只写日志；通知不覆盖 outcome_unknown / Swarm blocked~~ **已修 `f6f9bcfa`、`4c00a2f5`**：定时卡显示最近未触发原因；结果待核查终局发事件并按「等待处理」通知；Swarm 未通过改为停靠（随 waiting_input 通知）。paused（用户主动）/ reducing（瞬态）仍不通知。
- 23 ~~机器前缀外泄：`verify_failed（…）`、`budget_exhausted（…）` 原样显示在界面上~~ **已修 `2f56957b`**（`goal_loop:` 已在 `4394a89c` 去掉）。
- 24 ~~网关重启后，路由的 15s 定时轮询不会自动启动~~ **已修 `be1ab18f`**；~~journal 损坏时网关直接 Fatal~~ **已修 `cb126f97`**：启动时整份备份后只保留可解析且序号递增的记录，再正常打开。
- 25 worktree 改动没有 apply 路径（仍未提供，需自行合并分支；`1c9d62af` 起任务卡给出交接指引：在原会话提交到分支，再在目标分支合并）；~~直接点「清理」就丢了~~ **已修 `f653abcf`**：未提交改动、未保存到分支的提交都会拒绝清理；`1c9d62af` 起任何未结束的 Run 引用该工作区（或其写锁仍被持有）时，界面禁用清理、服务端也拒绝；~~成员换绑会话后端已支持（成员 PATCH `sessionId`，仅 ACP），界面入口仍未提供~~ **已修本轮**：设置中可选择同项目可用 ACP 会话换绑；Codex 仍须重新添加专用会话；~~「移除成员」没有二次确认~~ **已修 `f653abcf`**。

- 28 ~~重启对账的「输入哈希与派发记录不一致」「对账发现计划外任务」停靠落到兜底「查看阻塞原因」~~ **已修 `00520de`**：下一步改为「创建修订 Run 重新执行」（`recovery_drift`），界面说明继续不会自动修复，不再提供「继续」。
- 29 ~~修改验收条件没有前端入口~~ **已修 `00520de`**：已完成 Run 的结果卡提供「补充验收条件」（`define`，只追加、保留检查要求，保存后需重新确认）。~~`revoke-route` 前端仍没有调用~~ **已修本轮**：队列面板和画布对未落成、非用户显式选择的路由决定提供撤销入口。
- 30 ~~团队级 `workspaceMode=isolated` 文案与任务级能力不一致~~ **已修 `00520de`**：拒绝文案改为说明团队级暂未开放，并指向任务级 `workspaceId:"auto"`。

### 补充：正文各节缺口的处理情况

| 位置 | 缺口 | 处理 |
|---|---|---|
| §1.2 路由决策树 | 正文快照未含后续新增的分支与归属保持规则 | **`1c9d62af` 新增**：「新事项」输入优先于所有分支，直接新建独立 Run（无父 Run），Issue 归类禁止关联旧事项、主控路由提议不能改写；用户显式选择的归属在路由决定失效（版本冲突或意图释放）后保留，目标已结束则停靠等重选，达续做上限则修订该目标。B1 仍不可达：B2 路径的 `sourceTaskID` 为空，释放后回写的 `selectedTaskId` 也为空 |
| §3 running | 成员中途被下线完全感知不到，要等超时后 failed | **更正**：前端没有「下线」入口（只能走 API），停用不中断成员会话，在途任务照常收回结果；停用只影响之后的派发（派发时停靠并引导重新上线） |
| §3 update_pending | 前端不展示；重启后无人收口；对已失败任务的更新返回 accepted 后立刻被级联终止 | **已修 `bed8f766`、`4b32b470`**：未完成终态的目标拒绝排队更新；中断更新继承原任务依赖并改接下游；重启遗留的中断意图记为结果未知；前端显示「等待原任务中断」 |
| §4.2 running | 有任务不是 completed（first_success 被取消的败选者）→ 不评估 | **核实不可达**：带规划的 Run 只来自聊天，固定 single 模式 + all 收集；first_success 仅限并行分派模式 |
| §4.2 continue | Iteration 或 NoProgress 到上限强制 blocked，本轮动作被丢弃 | **已修 `7360c505`**：本轮提议记为已拒绝并写明原因（轮次用完 → 聊天补充需求；连续无进展 → 可继续重新评估），重建一致 |
| §4.2 评估过期 | 用户新消息让评估作废，但 Iteration 已加 1 | **已修 `7360c505`**：作废的评估退还轮次，下一轮评估任务序号自动避让已占用的 ID |
| §4.5 cancelled | 通过 API 关闭后界面不显示「已关闭」 | **已修 `7360c505`**：已取消的执行关闭追踪后显示「已关闭」及原因 |
| §4.7 | Issue 范围不套用规划投影，两张卡结论不一致 | **已修 `7360c505`**：Issue 范围保留自己的条件，但同样服从「规划未完成不能确认」；用户已作出的结论不被覆盖 |
| §5.3 | 第 4 个问题不登记，团队界面看不到 | **已修 `7360c505`**：Run 详情提示「任务 X 还有 N 个成员请求未显示」，并说明回答已有问题后自动出现或到成员会话处理 |
| §7.1 Swarm | 界面不显示 swarm.status、标签缺失；blocked / 预算用完时超时收尾为 completed；修订 Run 继承截止时间；评测 outcome_unknown 死路 | **已修 `f1cca4f1`、`4c00a2f5`**：显示状态与补齐标签；未通过时停靠说明原因；修订 Run 只继承 ChainID 不继承截止时间；outcome_unknown 评测给出处理指引（不再给无效的复验按钮） |
| §7.2 定时 | 创建失败放弃、自动停用只写日志 | **已修 `f6f9bcfa`**：定时卡显示最近未触发原因，成功后清除 |

## 9. 建议的修复顺序

按「一个根因能消掉多少条缺口」排序，每批独立可验证：

1. **修订 Run 接管父 Run**（解决 #1、#9，并间接缓解 #2、#22）
   - 修订 Run 创建成功的同一批里，把 goal_loop 停靠的父 Run 收尾为 stopped，原因写「已由修订 Run X 接替」；或者新增一个「已被接替」终态。
   - waiting_input + goal_loop 到上限时，`RunWaitingAction` 返回专门的 kind（如 `amend`），前端隐藏「继续」，改成「发送补充需求 / 创建修订 Run」。
2. **停靠消息可自愈**（解决 #2、#18）
   - 建 Run 或任务失败、且目标 Run 已结束时，清掉意图回到 queued，重新判断（走 B5 修订 Run）。
   - 前端接入 `revoke-route`；队列面板对没有意图的停靠消息显示「取消 / 选择归属」。
3. **目标证据口径修正**（解决 #3、#13、#14）
   - 没声明 reviewOf 的审查任务不参与必要审查判定，或者派发时绑定全工作区。
   - 结果卡按 Run 状态给出准确原因；failed / stopped 允许关闭追踪；增加「不符合 / 部分符合」选项；结论过期时提供「重新审查」。
4. **收尾守卫**（解决 #4、#5、#6）
   - expireRun 的 default 分支补上 Swarm 是否通过的判断；暂停后继续时，闸门在飞也要回到 reducing。
   - 自动派发关闭且有未批准的提议时，不收尾为 completed，改为 waiting_input「等待批准提议」。
5. **挂起兜底**（解决 #7、#16）
   - 问题所属会话不可达持续 N 分钟 → 撤回问题，并把任务记为 outcome_unknown。
   - planned 任务被准入或写锁挡住时，写入 stall 归因，并在下一步提示里说明原因。
6. **停靠分类补齐**（解决 #10、#11、#12、#17、#23）
   - workspace_unresolvable 加入可重新派发的白名单。
   - 自动派发关闭导致的停靠返回 `configure` 并直达设置页。
   - 核查按钮只在真有可核查的任务时显示。
   - 聊天消息不清除 budget / quota 停靠。
   - 状态行把机器前缀翻译成中文。
7. **持久化安全**（解决 #8、#24）：`teams.json` 条目损坏时隔离备份并告警；启动时启动路由定时轮询。
8. 其余 P2 按需排期。建议先删掉死代码（#20），减少后续推理的噪音。

每一批都应附上对应的状态测试：在 `internal/team/*_test.go` 里构造该分叉的前置状态，断言出口存在、并且界面拿到的 nextAction 可以执行。

## 10. 2026-12-07 复核（HEAD `e132217`）

> 方法：按输入队列、Run、Task 与成员请求、目标评估/提议/Swarm/定时、文档与策略 5 个域分别逐行读码，然后由主会话复核所有 P1 条目。「已核」表示主会话亲自读过对应源码；「推断」表示时序或窗口依赖推导，尚未实测。基线测试 `go test ./internal/team/... ./internal/httpd/...` 通过。
> 编号 N1–N30 是本节新增的缺口，与 §8 的 #1–#30 互不重叠。

### 10.1 当前状态树（只列与 §1–§7 有出入的分叉）

```
TeamInput
├ queued ── 编辑 / 优先 / 取消 ✓
├ routing ──（新事项 > 显式任务 > 显式 Run > 引用 Issue > 多 Run 停靠 > 单 Run 追加 > 修订 > 新建）→ routed ✓
│   └ 建 Run/任务失败 → waiting_input；过时的追加/修订意图释放后本轮重新决定 ✓（#2）
├ waiting_input·无意图 ── 选归属 / 取消；显式目标全部结束时没有可选归属，只能取消 ⚠ N13
├ waiting_input·有意图 ── 自动决定可撤销；显式选择不能撤销、不能取消、不能删除，持续占用待处理名额 ⚠⚠ N10
├ routed ── 删除（守卫漏掉重新归类 Run）⚠ N14
├ cancelled ── 删除 ✓
└ failed ── 仍不可达（死常量）
Issue 归类：pending → linked / clarification / ignored ┃ failed →（重新归类）pending ┃ clarification →（标记已澄清）ignored
  ⚠ 投影把 Run 暂停/停靠也当成归类失败 N6；重新归类丢附件 N7；活跃 Run 满时归类 Run 不派发 N8

Run
created → dispatching ⇄ paused；dispatching → reducing → completed ┃ waiting_input(verify_failed) ┃ dispatching（规划未 complete）
dispatching → waiting_input：额度/认证/成员/环境、工作区丢失、结果未知、预算、verify_failed、goal_loop、
  待批准提议、Swarm 未通过（仅超时时）、重启对账、中断更新 —— 共 11 个入口
waiting_input → dispatching：继续 ┃ 聊天追加 ┃ 提议决定后自动续跑；不会自动收尾
终态 completed / failed / cancelled / stopped / outcome_unknown；只有 outcome_unknown 能经「核查」回到 waiting_input
⚠ Swarm blocked / 预算用完：Run 仍是 dispatching，要等 runTimeout 才停靠 N9
⚠ 显式「创建修订 Run」不收尾父 Run N1

Task
planned/ready → dispatching → running → completed / failed / stopped / cancelled / outcome_unknown；update_pending（中断更新）
├ stopped(quota/auth/not_configured/member_disabled/workspace_unresolvable) ─继续→ ready(attempt+1) ⚠ 消耗重试名额 N17
├ 分诊改派沿用同一任务 ID 新派一次 ⚠ 重启时被误判为哈希漂移 N5
├ outcome_unknown：撤回问题、释放写锁，但不取消可能还在跑的回合 ⚠ N19
└ paused 期间任务超时仍然计时 ⚠ N18
```

### 10.2 waiting_input：停靠原因 × 下一步 × 按钮 × 点击结果

下一步来自 `waiting.go` 的 `RunWaitingAction`，按钮来自 `team.js:2378-2451`。

| 停靠原因 | nextAction | 前端按钮 | 点击结果 | 一致 |
|---|---|---|---|---|
| 结果未知·可核查 | recheck | 核查 + 继续 + 取消 | 核查后回到 waiting_input；继续把结果未知的任务转 stopped | ✓ |
| 结果未知·不可核查 | inspect | 提示 + 继续 + 取消 | 不重发 | ✓ |
| 有待答问题 | answer | 问题卡 + 继续 | 继续只恢复派发，问题仍在 | ✓ |
| budget_exhausted | resume | 继续 | 追加预算（Swarm 例外，见 N23） | ✓ |
| verify_failed | verify | 重新验证 | 清掉验证结果后重跑 | ✓ |
| 待批准提议 | approve_actions | 不给继续，只有提议卡 | 决定后自动续跑；**停靠期间打开自动派发，两个入口同时消失** | ⚠⚠ N2 |
| goal_loop 任务数/轮次到上限（纯文案） | revise | 不给继续 | 聊天补充 → 修订 Run，并收尾父 Run | ✓ |
| goal_loop 评估中被强制 blocked（轮次用尽） | inspect/goal_blocked | **继续** | Resume 409 | ⚠⚠ N3 |
| goal_loop 自动派发关闭 | configure | 继续 | 重新评估 | ✓ |
| goal_loop 其他阻塞 | inspect | 继续 | 重新评估 | 提示偏泛 |
| 额度/认证/未配置/成员下线 | configure | 继续（+ 就地让成员重新上线） | 新 submission 重派 | ✓ |
| workspace_unresolvable | inspect | 继续 | 重派 | ✓ |
| 工作区丢失 | revise | 继续 | 依赖它的分支终止 | ✓ |
| 对账漂移/计划外任务 | revise/recovery_drift | 不给继续 | 只能修订或取消；**修订后父 Run 不收尾** | ⚠ N1 |
| Swarm 未通过（超时） | inspect | 继续 | 回到 dispatching，下次超时再停靠 | 提示偏弱 |
| 转发违规、核查后、空原因 | inspect（兜底） | 继续 | 按现状收尾 | 提示偏泛 |


### 10.3 「已修」声明复核

**成立**：#2、#3、#4、#6、#7、#8、#10、#12、#13、#17、#18、#21、#23、#24、#25、#26、#27、#28，`team-runs.json` 条目隔离，补充表里的 §3 running、§3 update_pending、§4.2、§4.5、§4.7、§5.3、§7.2。

**部分成立**：

| 条目 | 缺口 | 证据 |
|---|---|---|
| #1 修订 Run 接管父 Run | 只覆盖两种情况：对话修订，以及 goal_loop 到上限的父 Run。显式「创建修订 Run」不收尾父 Run（N1） | `goal_feedback.go:211-213`，`httpd/teams.go:1509` |
| #5 Swarm 未通过 | 错误收尾为 completed 的问题已消除；但 blocked 后仍要等 Run 超时才停靠（N9） | `runner.go:1536-1538` |
| #9 goal_loop 到上限 | 评估回合里因轮次用尽被强制 blocked 的情况没有覆盖（N3） | `waiting.go:56`，`runner.go:4040` |
| #11 关闭自动派发且有规划 | 循环已解开；但停靠期间打开自动派发后界面没有出口（N2） | `team.js:2403,2776` |
| #15 归类失败/澄清出口 | 入口齐全，但投影、附件、原子性都有问题（N6、N7、N15） | `httpd/team_inputs_queue.go:415,659` |
| #16 planned 静默 | 原因只在「本轮零派发且本 Run 没有在途任务」时写入；只要有在途任务，被写锁或工作目录挡住的任务仍只显示「等待 X 完成」 | `runner.go:1445-1447`，`httpd/teams.go:3294` |
| #22 通知覆盖 | paused、reducing 仍不通知（刻意）；Swarm blocked 要等超时停靠后才通知 | `notify.go:57` |
| #29 补充验收条件、撤销路由 | 带规划条件的 Run 上补充验收条件必定 400（N4）；撤销按钮的可用性投影不准（N16） | `goal_outcome.go:631`，`httpd/team_inputs_queue.go:325` |
| §1.2 路由补充 | B1 仍不可达；显式目标全部结束后没有可选归属（N13） | `inputqueue.go:1256` |

**注释与实现矛盾**：`model.go:492` 写着「保持旧行为」，实际已改为按版本绑定判定审查（`goal_outcome.go:349-351`）。


### 10.4 新发现的设计缺陷 · P1（界面引导与后端行为不一致，或没有出口）

| # | 问题 | 触发 → 后果 | 证据 | 置信 |
|---|---|---|---|---|
| N1 | 显式「创建修订 Run」不收尾父 Run | verify_failed、预算、额度、工作区丢失、对账漂移等停靠的父 Run 在修订后永远是 waiting_input → 删除团队、换主控、换评审、移除成员都 409，定时永久跳过，run 范围不能关闭追踪。#21、#28 的新指引恰好把用户引向这条路径 | `httpd/teams.go:1509`，`goal_feedback.go:211-213`，`schedule.go:889` | 已核 |
| N2 | 待批准提议停靠期间打开自动派发，界面没有出口 | 前端在 actions_pending 时隐藏「继续」，提议卡又只在 `autoDispatch!==true` 时给批准按钮 → 只剩取消或修订；策略变更也不会唤醒停靠中的 Run | `team.js:2403,2776` | 已核（两个域独立发现） |
| N3 | 轮次用尽被强制 blocked 后，界面仍显示「继续」，点了 409 | Resume 按数值判断（`Iteration>=Max`），`RunWaitingAction` 按 StopReason 文案相等判断；强制 blocked 的文案带着模型写的阻塞项，于是落到 goal_blocked | `runner.go:3211-3221,4040`，`waiting.go:56` | 已核 |
| N4 | 带规划条件的 Run 上「补充验收条件」必定 400 | 前端提交投影后的条件（规划 Checks），后端要求 `criteria[0].ID=="original"` 且正文等于原文 | `team.js:209`，`goal_outcome.go:517-529,631` | 已核；审计时用 overlay 单测复现 |
| N5 | 重启对账把合法的分诊改派误判为「输入哈希漂移」 | 改派沿用原任务 ID，换了成员和 prompt；`hashes[taskID]` 跨 attempt 累积，出现 2 个哈希就判漂移 → 在途时重启，任务 stopped，只能修订 Run。测试把这个行为当成正确结果写死了 | `triage.go:104`，`recovery.go:146-152,539`，`recovery_test.go:202` | 已核 |
| N6 | 归类投影把 Run 暂停/停靠当成归类失败，「重新归类」必定 409 | `failedRun` 包含 waiting_input/paused；账本状态仍是 pending，重试只接受 failed。重试后投影仍查原 Run，继续显示失败 | `httpd/team_inputs_queue.go:398,415-420`，`issueproposal.go:665` | 已核 |
| N7 | 重新归类丢附件 | 重试只传 `input.Text`，归类 Run 的附件固定为 nil；靠图片表达的消息会被错误归类 | `httpd/team_inputs_queue.go:659-660`，`runner.go:391-395` | 已核 |
| N8 | 活跃 Run 数满时，Issue 归类 Run 也被准入挡住 | 归类 Run 不计入活跃数，但同样要过准入；新消息停在「正在关联」，归类 Run 不在列表里，也没有提示，超时后 failed | `runner.go:1411-1424`，`httpd/teams.go:793` | 已核 |
| N9 | Swarm blocked / 预算用完时 Run 不停靠 | `passFold` 只是返回 → 最长 7200s 显示「执行中」，不通知、没有处理入口，同时挡住定时和团队设置 | `runner.go:1536-1538`，`swarm_runner.go:221-234` | 已核 |
| N10 | 有意图的停靠消息没有人工出口 | 典型场景：maxTasksPerRun 已满，追加被拒，但意图没有过时，所以不释放；显式选择不能撤销，取消和删除都被拒；消息持续占用 maxPendingInputs | `inputroute.go:298-312`，`inputqueue.go:584`，`conversation.go:90` | 子代理读码 |
| N11 | 团队设置把守卫型 409 改写成「已在其他页面更新」 | 有未结束的 Run 时换主控、换评审或移除成员：真实原因被覆盖，用户按提示重试仍然失败 | `team-chat.js:917-929`，`httpd/teams.go:464` | 已核 |
| N12 | 换默认评审或停用 reviewer 后，历史审查不再被认作审查 | `IsReviewTask` 读的是当前的 reviewer → 审查没通过的 Run 可能变成「结果待确认」并可确认；已持久化为 required 的条件则永远停在「待验证」 | `review.go:32-58`，`goal_outcome.go:283-330` | 判定逻辑已核；后果为推导 |
| N13 | 显式目标全部结束后，停靠消息没有可选归属 | 候选列表只投影未结束的 Run → 只能取消，不能改选修订或新事项 | `httpd/team_inputs_queue.go:343-359`，`inputroute.go:189` | 子代理读码 |


### 10.5 新发现的设计缺陷 · P2

| # | 问题 | 证据 | 置信 |
|---|---|---|---|
| N14 | 删除消息的守卫漏掉重新归类 Run（`inputId~retry-N`），重新归类还在跑时就能删掉消息；反过来，活跃 Run 时画布仍显示删除按钮 | `httpd/team_inputs_queue.go:54`，`team-canvas.js:623` | 已核 |
| N15 | 重新归类先写 pending 再建 Run，两步不原子；中间崩溃后无法自愈 | `httpd/team_inputs_queue.go:653-665` | 推断 |
| N16 | 撤销路由的可用性只看状态，目标已建好但还没 routed 时后端必拒；直接调 API 能撤销显式选择，并清空 selectedRunId | `httpd/team_inputs_queue.go:325`，`inputroute.go:121-141` | 子代理读码 |
| N17 | 停靠后重派会把 attempt+1，消耗 maxTaskRetries（默认 1）：点一次「继续」后，任何瞬断都直接 failed | `dispatcher.go:262-268`，`runner.go:3420` | 子代理读码 |
| N18 | 暂停不冻结任务超时：watcher 仍会把在途任务置 failed 并取消回合 | `runner.go:725-732` 对比 `2316-2319` | 子代理读码 |
| N19 | outcome_unknown 释放写锁，但不取消可能仍在跑的回合；之后同目录的 exclusive 任务会与它并发写 | `runner.go:2344,3672-3674` | 推断 |
| N20 | 中断更新的 outcome_unknown 下次重启时被重放成 stopped，绕过「结果未知只能由用户确认」 | `taskupdate.go:276-279`，`recovery.go:214-220` | 子代理读码 |
| N21 | 清理 worktree 不删注册表项，同一 `workspaceId` 之后无法再次供给 | `worktree.go:74-96`，`httpd/teams_workspace_provision.go:44-50` | 子代理读码 |
| N22 | 同一段文本重派时，旧的 failed turn 可能结算到新 attempt 上 | `dispatcher.go:525-528`，`runner.go:2389-2448` | 推断 |
| N23 | Swarm Run 的预算停靠用快照里的 units，续跑用实时 units：把 budgetUnits 改成 0 再继续，会立刻再次停靠 | `runner.go:1349,3593`，`stats.go:89-98` | 子代理读码 |
| N24 | Swarm 修订 Run 的评测按整条链累计，新契约默认 maxEvals=12 不扣减已用次数 → 父链已用尽时一进评测就 budget_exhausted | `swarm.go:626-634`，`team-swarm.js:120` | 子代理读码 |
| N25 | Issue 范围的标签借用整条 Run 的 Planning.Checks：别的事项条件 met，会把本事项标成「部分达成」 | `goal_outcome.go:532-545` | 子代理实测 |
| N26 | 被隔离的孤儿 Run 条目每次重启都重新判损坏、再生成一份备份，并且永久提示「已按 journal 补回」 | `store.go:160-195,665-668` | 子代理读码 |
| N27 | RepairJournal 静默丢弃记录，不留缺口标记；一条序号被改大的坏记录会让其后的记录全部被丢 | `journal.go:215-245` | 推断 |
| N28 | 派发执行与记账只复查任务状态、不查 run.Status：已进入派发池的任务在暂停或停靠后仍会入队 | `runner.go:1606-1613`，`dispatcher.go:295` | 子代理读码 |
| N29 | 手机收件箱按 run+kind 永久去重，同一 Run 第二次停靠不会出现新条目，文案停在第一次 | `mobileevents.go:330-334` | 子代理读码 |
| N30 | `RunWaitingAction` 先判结果未知、后判 goal_loop 上限：任务被对账改成未知后，到上限的 Run 会显示「继续」，点了 409 | `waiting.go:19-27,53` | 推断 |

零星问题：
- 任务名额满时无法创建 actfix，评估任务直接失败（`runner.go:3070`）。
- goal_loop 上限停靠里已批准的提议永久显示「已批准，等待执行」（`team.js:2778`）。
- 定时的挂起触发不写 LastNotice（`schedule.go:794`）。
- 「创建修订 Run」按钮不继承 Planning，与聊天修订的评估口径不同（`amend.go:191-206`）。
- 队列 cancelled/ignored：在线路径记 stopped，恢复路径记 cancelled（`runner.go:2395`，`recovery.go:360`）。
- 未核查时也会显示「结果未知任务已核查」（`team.js:2359`）。
- 历史归类提示是繁体中文（`httpd/team_issues.go:121`）。
- 可以把已停用的成员设为主控或默认评审（`httpd/teams.go:461-492`）。
- 换绑会话不中断在途任务，也没有提示（`dispatcher.go:61-75`）。


### 10.6 仍未完成

**接口与入口**
- 任务级 retry / cancel / reassign / apply 接口仍不存在（`httpd/teams.go:212-223`）。任务更新（enqueue/interrupt）只有 API，前端没有入口。
- worktree 没有 apply 或合并路径，`autoApplyChanges=true` 仍直接 400；工作区注册表没有反注册入口（N21）。
- 终态 Run 不能原地重试，只能修订（刻意设计）。outcome_unknown 终态的 Run 不能继续（`runner.go:4037`）。
- 前端没有「下线成员」入口，只有「重新上线」。

**死状态与死字段**
- Run 的 `planning` / `collecting`、`InputFailed`、TargetTaskID（B1）仍然保留。
- `writePolicy`、`autoApplyChanges` 两个字段仍没有任何读取点。
- `/propose` 没有前端调用。
- 路由层建 Run 前不检查 maxActiveRuns。

**策略**
- 界面不能改：maxRounds、maxTaskRetries、taskTimeoutSecs、runTimeoutSecs、maxContextChars、maxResultChars、maxProviderConcurrency。
- 生效时机：taskTimeoutSecs 在派发时固定（`runner.go:2291`）；runTimeoutSecs 只在 startLoop/resume 时重新计时（`runner.go:589`）；Swarm 派发用快照，但续跑时的预算追加和上限检查读的是实时值。§6.2「Swarm 一律用快照」的说法不精确。
- 默认值不一致：API 默认关闭 autoDispatch，界面新建默认开启。

**刻意保留**
- 分诊只看第一个失败任务，主控修复失败会直接让 Run failed。
- actfix 修复任务计入 maxTasksPerRun。
- 结果卡「只能确认符合」。
- paused / reducing 不发通知。

**Codex 成员**（`95a840a` 已支持普通成员）
- 不能换绑会话，只能重新添加。
- 会话丢失后的重建只查 ACP Manager（`httpd/teams_adapter.go:263-280`）。
- 不能担任主控或默认评审。

**特性文档承诺但尚未实现**
- 自治字段：autoRouteFeedback、autoProvisionMembers、autoReview、autoVerify、maxReviewRounds。
- 成员供给 `ensure_member`。
- `integration_conflict` / `base_stale`。
- 审查结论体系：approved / changes_requested + findings（现为 passed / failed / unknown，revfix 上限 1 次）。
- steer：路由注入正在执行的回合。
- 结果 schema 与 `result_not_submitted`。
- 开启自动派发时保留首批动作预览。
- Run 级 workspaceMode / writePolicy。
- 任务卡显示输入哈希状态。
- 实时面板：聊天旁常驻面板与手机底栏（现已嵌入画布详情）。
- Review 侧 `<team-checks>` 逐项协议。
- Pi RPC、OpenCode 原生驱动。

### 10.7 特性文档状态头过时

| 文档 | 现状态头 | 应改为 |
|---|---|---|
| `TODO.md`（Codex 成员） | 待实施 | 已完成（`95a840a`），只保留 §10.6 列出的三项 Codex 限制 |
| `team-orchestration-brainstorm.md` | 尚未实现 | 阶段 0–6 已实施（2026-11-12） |
| `team-requirement-checks.md` | 设计草案，未实施 | 核心判定已由目标规划落地（冻结条件、逐项 met、证据引用）；Review 侧逐项协议未实施 |
| `team-live-run-panel-plan.md` | 待评审 | 已实施，并入画布详情；聊天旁常驻面板未做 |
| `team-orchestration-plan.md` | 设计中 | 阶段一–四已实现；Policy 表、runId 返回值、Codex 主控验收、跨项目绑定等描述已过时 |
| `team-autonomous-feedback-plan.md` | 设计中 | 机械路由与 autoWorktree 已实现；成员供给、自动审查/验证策略、集成冲突未实现 |
| `team-swarm-riding-design.md` / `team-swarm-implementation.md` | 自动工作区供给为后续 | 需要补注 autoWorktree 已落地（单 Run 上限 16） |
| `team-overall-design.md` §8 | 成员遇到问题时 Task 进 waiting_input | 实际是任务保持 running、Run 不停靠 |

### 10.8 建议修复顺序

多数 P1 的根因相同：**同一件事由两处各自判断**。例如 `RunWaitingAction` 与 `Resume`、前端按钮条件与后端守卫、归类投影与账本状态。修复时应收敛成同一个谓词，不要各自打补丁。

1. **停靠出口一致性**（N2、N3、N30）：`waiting.go` 与 `Resume` 共用一个 `resumeBlocked(run, policy)`。actions_pending 下，提议卡的批准按钮不再看 autoDispatch，或者在打开自动派发时唤醒停靠中的 Run。
2. **父 Run 接替统一**（N1）：显式修订与对话修订走同一个 `supersede`，接替条件从「goal_loop 到上限」放宽到「父 Run 为 waiting_input，且所有任务都已终态」。
3. **归类链**（N6、N7、N8、N14、N15）：投影以账本状态和最新的 `ClassificationRunID` 为准；重新归类时带上附件；归类 Run 免于 maxActiveRuns 准入；删除守卫覆盖重新归类 Run。
4. **补充验收条件**（N4）：前端提交原始契约（以 `original` 开头），或者后端接受带规划条件的投影。
5. **重启对账**（N5、N20）：哈希漂移只比较同一 attempt 内的记录；task_stopped 重放时保留 outcome_unknown。
6. **Swarm 停靠**（N9、N23、N24）：blocked / budget_exhausted 立即停靠并通知；预算口径统一用快照，或统一用实时值。
7. **设置与评审**（N11、N12）：只有版本冲突才触发同步与改写文案；审查任务在派发时固化身份标记，不在事后按当前 reviewer 推导。
8. **队列出口**（N10、N13、N16）：显式选择允许撤销或改选；候选列表加入「修订」和「新事项」。

每一批都要补上前置状态测试，断言 nextAction 与按钮可以执行。N5 需要同时修正 `recovery_test.go:202`。


### 10.9 修复记录（2026-12-07）

| 批次 | 问题 | 提交 | 做法 |
|---|---|---|---|
| 1 | N2、N3、N30 | `8d5a385` | `RunWaitingAction` 与 `Resume` 共用 `goalLoopRequiresAmend`，上限先于结果未知判定；开启自动派发后续跑待确认停靠 |
| 2 | N1 | `40bc30d` | 显式修订与对话修订共用接替父 Run 的逻辑 |
| 3 | N6、N7、N8、N14、N15 | `627034d`、`576ec69` | 归类投影以账本与最新归类 Run 为准；重新归类带附件；归类 Run 免于活跃数准入；删除守卫覆盖重新归类 Run |
| 4 | N4 | `db9f397` | 补充验收条件时后端补齐原始要求 |
| 5 | N5、N20 | `7972788` | 哈希漂移只比较同一 attempt；结果未知的中断更新重放后保持未知（`recovery_test.go:202` 同步修正） |
| 6 | N9、N23、N24 | `1614baf` | Swarm 评测 blocked / 预算用尽即停靠；预算与修订链评测上限口径统一 |
| 7 | N11、N12 | `66dd9ae` | 版本冲突 409 带 `code=version_conflict`，其余 409 保留真实原因；缺省 review 的任务派发时固化 `ReviewRole` 并落 journal |
| 8 | N10、N13、N16 | `0c4fb8f` | 撤销/取消的可用性投影与接口共用 `routeMaterialized`；目标未落成的带意图停靠可取消；选定的 Run 结束后以它为父 Run 修订 |
| 9 | N17、N18、N28 | `c4525d2` | 停靠重派记 `ParkedRedispatches`（随派发事实落 journal），受限重试预算按 `Attempt-ParkedRedispatches` 计；暂停期间任务超时重臂、resume 后重新起算；`runHaltsDispatch`（暂停/停靠/闸门/终局）在获槽复查与记账两处拦截在途派发 |
| 10 | N29 | `ed2b9b2` | 手机收件箱对 waiting_input/stall 的幂等键附发生时刻，与 ntfy 账本共用 `runnotification.Recurring` |
| 11 | N21 | `69ca027` | `TeamWorkspaceRegistry.Cleanup` 删除 worktree 成功后反注册；分支保留，再次供给检出原分支 |
| 12 | N19 | `ddc0a90` | 结果未知不释放写锁；用户继续本 Run（`startLoopLocked`）或 Run 终局（`finishLocked` 统一释放）时才释放。重启后内存锁表清空，结果未知任务不再持锁：受 ACP 子进程随网关退出约束，残留风险限于外部会话 |
| 13 | N25 | `003357c` | 规划未完成时的进度状态收敛为 `plannedProgressStatus`：Run 范围按规划检查，Issue 范围只看本事项自己的条件 |
| 14 | N26、N27 | `bae0054` | 账本副本按损坏条目（键与原文）指纹命名并原子落盘，重启不再累积；所属团队已不存在的损坏条目在副本留成后停止写回并立即移出账本，提示区分已补回与未补回。`RepairJournal` 保留按序号严格递增的最长一段（序号重复取先写入的），被丢弃的记录写入 `<备份>.dropped.json` 缺口清单 |

**N13 的取舍**：没有在候选列表里加「修订 / 新事项」两个选项，而是让「选定的 Run 已结束」走未指定目标时同样的修订路径。用户的选择决定修订的父 Run，不会落到无关的 Run 上（`TestRouterPreservesExplicitChoiceWhenTargetEnds` 已改为断言这一点）。

**N16 的取舍**：显式选择也可以撤销。撤销后输入回到排队，由路由器按当前状态重新决定，界面与接口一致。

**验证中修掉的测试问题**：
- `TestRunTimeoutExemptionStackingClosesViaAnswer` 断言的是与驻留 pass 竞速的中间状态（`66dd9ae`）。
- 两个重新归类测试在没有执行会话端口的环境里断言「归类进行中」，`-race` 下稳定失败（`576ec69`）。
- 团队测试环境的数据目录会被常驻路由循环在测试返回后写入，`t.TempDir` 清理偶发报错（`badca65`）。

**N27 的取舍**：缺口标记没有写进 journal 本身。journal 有十余处重放方（Run 恢复、统计、输入队列等），新增事件类型需要逐个兼容；改为在备份旁留缺口清单，逐条列出被丢弃记录的行号、序号、Run、类型与原文。

**本轮复查**：N22 的影响不只限于失败回合，旧的成功回合也会误结算。ACP 队列记录本次派发的回合凭据；历史正文相同不再构成结算或停止依据。N19 的重启缺口以全 Run 对账和守卫恢复补齐：开放调度前恢复在途及未知的写任务，同目录的守卫分任务释放。当前契约见[团队、Run 与编排交付](specs/teams-and-orchestration.md)。

**仍未处理**：§10.5 的其他问题；§10.6 的产品扩展；§10.7 的文档状态头。
