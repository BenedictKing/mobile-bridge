'use strict';
/* Team 编排前端（阶段一 + 阶段二）：TeamsPanel 负责团队列表、新建/重命名/删除与
   Run 创建入口（照 PoolPanel 的 loading/error/render 全量重建模式）；TeamRunScreen
   挂在 #main 的 #team-run 区块内展示单个 Run 的任务卡与 salvage 结果，事件经
   BridgeTransport.subscribe 增量上屏（changes 长轮询 / SSE 同一套回调）。
   阶段二增量：broadcast 创建、成员转发、worktree diff 审查（复用 BridgeDiff，
   只读、不改 diff.js）、验证闸门徽标；meta 消费面扩展 mode/verify 摘要。
   阶段三增量：Lead 动作预览卡（detail.pendingActions 三态）、成员提问 decision
   卡（POST runUrl(decision)，questionId+version）、修订 Run 入口（amend 复用
   同一 runDialog 三段流，从 detail 预填）、任务缓存命中标记；顺路修阶段二
   遗留：verify 徽标改读顶层 verifyCommand、任务工作区清理入口。
   阶段四增量：阶段图（GET runUrl(graph) Kahn 分层，点击节点定位任务卡，
   404/空回退平铺列表）、统计卡（GET runUrl(stats)，coverage=none 明示无耗时
   记录、Token 固定文案）、paused 徽标与暂停/继续（同一 resume 端点）、
   run_stalled 顶部提示条、预算停靠（stopReason=budget_exhausted）继续即上调
   上限；TeamsPanel 增预算策略编辑（PATCH policy.budgetUnits）与「定时运行」
   卡（GET/PUT /schedule，模板编辑复用 runDialog 三段流，PUT 400 直出）。
   依赖 BridgeConnection 选择传输与 CSRF，以及 app.js 的 showLogin（仅运行时引用）。 */

const TEAM_ROLE_LABELS={lead:'负责人',member:'成员',reviewer:'评审'};
const TEAM_COLLABORATION_PATTERN_LABELS={
  'custom-dag':'自定义 DAG','single-agent':'单 Agent','classify-and-act':'分类执行',
  'fan-out-and-synthesize':'并行汇总','adversarial-verification':'对抗验证',
  'tournament':'多候选择优','loop-until-done':'循环改进',
};
/* 任务停靠分类（task_stopped/task_failed payload 的 outcome，§6.3 错误策略表）：
   quota/auth/not_configured 类停靠落 run waiting_input，处理后 resume 重派。 */
// 停滞归因（run_stalled payload.reasonCode，notify.go DiagnoseStall）：说明卡在哪、该谁处理。
const TEAM_STALL_REASON_LABELS={verify_gate:'验证闸门迟迟未结束',question:'成员问题待回答',lead_running:'负责人回合未结束',member_running:'成员任务长时间未回报',queued:'已派发，会话尚未开始执行',ready_blocked:'任务就绪但未能派发',no_progress:'没有可推进的任务'};
const TEAM_TASK_OUTCOME_LABELS={rate_limited:'触发限流',quota:'额度不足',auth:'成员认证失败',not_configured:'成员未配置',context_overflow:'上下文超限',transient:'临时错误',member_disabled:'成员已下线',workspace_unresolvable:'执行环境未就绪'};
// 停靠类 outcome（runner.go blockedStopReason）：Run/任务的 stopReason 是服务端中文整句。中文界面
// 照原文（保留「登录过期」等细节）；其他语言按停靠任务的结构化 outcome 组装，匹配不上再查固定词条。
const TEAM_BLOCKED_OUTCOMES=new Set(['quota','auth','not_configured']);
const TEAM_STOP_REASON_PREFIXES={verify_failed:'验证未通过',budget_exhausted:'预算已用完'};
// 停止原因与任务错误是写进 Run/任务记录的整句（failTask 两处写同一句），改文案后旧记录
// 不会跟着变：旧版本句子在展示时换成现行句子（中英文界面都生效），旧句里暴露的内部协议名不再给用户看到。
const TEAM_LEGACY_STOP_REASONS={'Lead 执行任务返回了 team-actions，而不是结果正文；请重试该任务':'主控在执行任务中只给出了委派指令，没有给出结果正文；请重试该任务'};
function teamStopReasonSource(reason){return TEAM_LEGACY_STOP_REASONS[reason]||reason;}
/* 团队策略中可就地修改的数值项（服务端 teamPolicyIntFields 同口径的下限）。 */
const TEAM_POLICY_FIELDS=[
  {key:'budgetUnits',min:0,label:'预算',note:'按任务派发次数计量；0 表示只统计、不因预算暂停。'},
  {key:'maxParallelTasks',min:1,label:'最大并行任务',note:'团队同时执行的任务数上限。'},
  {key:'maxTasksPerRun',min:1,label:'单个 Run 任务上限',note:'达到上限后自动续做停止，需在团队聊天发送补充需求启动修订 Run。'},
  {key:'maxActiveRuns',min:0,label:'同时活跃 Run 上限',note:'超出时新 Run 的任务排队等待；0 表示不限。'},
  {key:'queueDispatchBudget',min:0,label:'24 小时队列派发上限',note:'用完后新消息停靠到额度重置；0 表示不限。'},
  {key:'maxPendingInputs',min:0,label:'排队消息上限',note:'超出时拒绝新消息；0 表示不限。'},
];
function teamRunStopReasonText(run){
  // goal_loop: 前缀只供服务端识别续做语义（goal_feedback.go GoalLoopStopPrefix），不展示。
  const t=BridgeI18n.t,reason=teamStopReasonSource(String(run&&run.stopReason||'').replace(/^goal_loop: /,''));
  if(reason.startsWith('verify_failed')&&run?.delivery?.verify?.status==='unknown')return t('检查验证环境并重新验证');
  // verify_failed / budget_exhausted 前缀供服务端路由续跑语义（goal_feedback.go DisplayStopReason 同口径），展示时换成中文。
  const prefix=Object.keys(TEAM_STOP_REASON_PREFIXES).find(key=>reason.startsWith(key));
  if(prefix)return t(TEAM_STOP_REASON_PREFIXES[prefix])+reason.slice(prefix.length);
  if(!BridgeI18n.language||BridgeI18n.language()==='zh')return reason;
  const task=(run&&run.tasks||[]).find(x=>x.status==='stopped'&&TEAM_BLOCKED_OUTCOMES.has(x.outcome)&&reason.startsWith('任务 '+x.id+' 停靠：'));
  if(task)return t('任务 ')+task.id+t(' 停靠：')+t(TEAM_TASK_OUTCOME_LABELS[task.outcome])+t('（处理账号或配置后可继续）');
  // 列表行不带 tasks：按 runner.go 的固定版式拆开，中段是 blockedStopReason 的固定词条。
  const parsed=/^任务 (\S+) 停靠：(.+)（处理账号或配置后可继续）$/.exec(reason);
  if(parsed)return t('任务 ')+parsed[1]+t(' 停靠：')+t(parsed[2])+t('（处理账号或配置后可继续）');
  return t(reason);
}
/* broadcast 收集策略（§6.5）：all 保留每个分支结果；first_success 首个成功后取消其余。 */
const TEAM_COLLECT_OPTIONS=[
  {key:'all',label:'全部结果（保留每个分支的结果）'},
  {key:'first_success',label:'首个成功即止（成功后取消其余分支）'}];
/* 转发会话转录的范围（与迁移转录同口径：migrate.go main/full/latest）。 */
const TEAM_FORWARD_SCOPES=[
  {key:'main',label:'主要历史（标题与最近消息）'},
  {key:'full',label:'完整历史'},
  {key:'latest',label:'最新一轮提问与结果'}];
/* Lead 动作（§5.2）：delegate 委派成员任务、request_context 请求另一成员的
   已有结果、summarize 请求 Lead 汇总。状态三态：proposed 待执行（autoDispatch
   关闭的 Team 仅预览）、executed 已执行（可跳转派生任务）、rejected 已拒绝
   （reason 醒目展示）。拒绝与执行状态一律从 detail.pendingActions 读——
   action_* 是 run 级事件，applyEvent 早退不留 payload，400ms 兜底整页补读后
   detail 即权威。 */
const TEAM_ACTION_TYPE_LABELS={delegate:'委派任务',request_context:'请求上下文',summarize:'请求汇总'};
const TEAM_ACTION_STATUS_BADGES={proposed:{cls:'planned',label:'待执行'},executed:{cls:'completed',label:'已执行'},rejected:{cls:'failed',label:'已拒绝'}};
/* 成员（能力档）展示名：Agent · 模型 · 强度，由配置派生、随配置更新；与后端
   internal/team/member_label.go 同口径。旧数据里的备注名 name 不再参与。 */
function teamShortModel(model){
  const value=String(model||'').trim();
  return value.slice(Math.max(value.lastIndexOf('/'),value.lastIndexOf('\\'))+1);
}
function teamMemberAgentLabel(member){
  if(!member)return '';
  const kind=String(member.agentKind||'').trim();
  const parts=[kind?BridgeI18n.agentLabel(kind):'',teamShortModel(member.model),String(member.effort||'').trim()].filter(Boolean);
  return parts.length?parts.join(' · '):String(member.id||'');
}
/* 客户端幂等键（Run 创建与成员转发）：crypto.randomUUID 不可用时降级；
   app.js 的 uuid() 属其模块内部，这里独立实现避免加载顺序耦合。 */
function teamUUID(){
  if(typeof crypto!=='undefined'&&typeof crypto.randomUUID==='function')return crypto.randomUUID();
  return Date.now().toString(16)+'-'+Math.random().toString(16).slice(2)+'-'+Math.random().toString(16).slice(2,10);
}
const TEAM_RUN_STATUS_LABELS={created:'已受理',planning:'规划中',dispatching:'执行中',collecting:'收集结果中',reducing:'收口中',completed:'执行结束',waiting_input:'等待处理',paused:'已暂停',failed:'执行失败',cancelled:'已取消',stopped:'已停止',outcome_unknown:'执行结果待核查'};
const TEAM_TASK_STATUS_LABELS={planned:'已规划',ready:'就绪',dispatching:'派发中',running:'运行中',completed:'已完成',failed:'已失败',cancelled:'已取消',outcome_unknown:'结果未知',stopped:'已停止',update_pending:'等待原任务中断'};
const TEAM_TERMINAL_RUN_STATUSES=new Set(['completed','failed','cancelled','stopped','outcome_unknown']);
/* 闭环契约（docs/team-dashboard-design.md §4）：Run 状态分组与轻量摘要派生。
   currentOwner/lastUpdate/nextAction/delivery 全部由服务端投影（teams.go
   teamRunSummary），前端只消费不猜测；服务端整句（下一步/回音摘要）按
   teamRunStopReasonText 同款纪律：中文照原文，其他语言交给 t() 的原文回落。 */
const TEAM_ACTIVE_RUN_STATUSES=new Set(['created','planning','dispatching','collecting','reducing']);
const TEAM_ATTENTION_RUN_STATUSES=new Set(['waiting_input','paused','failed','outcome_unknown']);
// 越界写入（与 internal/team/scope.go ForbiddenPathHits 同口径）：编辑过的文件
// 落在禁改路径或其目录下。禁改只是协作声明，事后核对让越界在任务卡上可见。
function teamForbiddenPathHits(task){
  const clean=path=>String(path||'').trim().replace(/^\.\//,'').replace(/\/$/,'');
  const forbidden=(task?.forbiddenPaths||[]).map(clean).filter(path=>path&&path!=='.');
  const touched=(task?.result&&typeof task.result==='object'?task.result.touchedPaths:null)||[];
  if(!forbidden.length)return [];
  return touched.map(clean).filter(path=>forbidden.some(rule=>path===rule||path.startsWith(rule+'/')));
}
function teamRunGroup(status){
  if(status&&typeof status==='object'){
    const run=status;status=run.status;
    if(status==='completed'&&run.outcome&&!run.outcome.closed&&run.outcome.status!=='satisfied')return 'attention';
    // 失败、结果未知的 Run 关闭目标追踪后不再需要处理。
    if(run.outcome?.closed&&TEAM_TERMINAL_RUN_STATUSES.has(status))return 'terminal';
    // 执行中但成员请求在等用户（提问、输入、未被 Jev 放行的权限卡）。
    if(run.nextAction?.kind==='answer'||run.nextAction?.kind==='approve_actions')return 'attention';
  }
  if(TEAM_ATTENTION_RUN_STATUSES.has(status))return 'attention';
  if(TEAM_ACTIVE_RUN_STATUSES.has(status))return 'active';
  return TEAM_TERMINAL_RUN_STATUSES.has(status)?'terminal':'attention';
}
/* taskCounts → {total,completed}；缺 taskCounts 显示「进度待同步」，不猜 0。 */
function teamRunProgress(run){
  const counts=run&&run.taskCounts;
  if(!counts||typeof counts!=='object')return null;
  let total=0,completed=0;
  for(const [status,value] of Object.entries(counts)){
    const count=Number(value)||0;
    total+=count;
    if(status==='completed')completed=count;
  }
  return total>0?{total,completed}:null;
}
// 最近回音：服务端给中文模板 + 参数（teams.go teamEchoEvent），按当前语言翻译模板再填参数；
// 原因码、停止原因、Run 状态按前端词表翻译，其余（任务 ID、成员、提问摘要）原样。旧数据只有 summary。
function teamLastUpdateText(update){
  if(!update)return '';
  if(!update.template)return t_safe(update.summary||'');
  const params=update.params||{};
  return t_safe(update.template).replace(/\{(\w+)\}/g,(match,key)=>{
    const value=params[key];
    if(value===undefined)return '';
    if(key==='stall')return t_safe(TEAM_STALL_REASON_LABELS[value]||value);
    if(key==='stopReason')return teamRunStopReasonText({stopReason:value});
    if(key==='status')return t_safe(teamRunStatusLabel(value));
    return value;
  });
}
/* 活动行/团队卡的回音短句：负责人 · 最近回音 · 下一步。缺哪段跳哪段，
   不编造；都没有时不输出（卡片显示进度即可）。 */
function teamRunEchoLine(run){
  const bits=[];
  if(run&&run.currentOwner&&run.currentOwner.name){
    const ownerState=teamRunGroup(run)==='active'?t_safe(' 执行中'):' · '+t_safe('负责人');
    bits.push(run.currentOwner.name+ownerState);
  }
  if(run&&run.lastUpdate&&run.lastUpdate.summary)bits.push(teamLastUpdateText(run.lastUpdate));
  if(run&&run.nextAction&&run.nextAction.label)bits.push(t_safe('下一步：')+t_safe(run.nextAction.label));
  return bits.join(' · ');
}
/* 事件类型 → 任务状态；task_stopped 的 payload.status 区分 cancelled/stopped，
   旧 journal 的取消原因由下方兼容。task_cache_hit 是 amend 缓存命中：任务直接携带父 Run 结果
   完成（§6.4.1）；action、question、invalid_action_block 事件的 payload.taskId
   指向来源任务、无任务状态语义，不进此表）。 */
const TEAM_EVENT_TASK_STATUS={task_dispatching:'dispatching',task_running:'running',task_completed:'completed',task_failed:'failed',task_stopped:'stopped',task_outcome_unknown:'outcome_unknown',task_retry_scheduled:'ready',task_cache_hit:'completed'};

function teamRunStatusLabel(status){return TEAM_RUN_STATUS_LABELS[status]||status;}
function teamTaskStatusLabel(status){return TEAM_TASK_STATUS_LABELS[status]||status;}
// 任务所在会话：结果归属 → 派发会话 → 工作线会话。成员是能力档、不绑定
// 会话，没有成员级兜底；尚未派发的任务没有会话。
function teamTaskSessionId(task,detail){
  if(!task)return '';
  const thread=(detail?.threads||[]).find(row=>row.id===task.executionThreadId);
  return task.result?.sessionId||task.dispatchSessionId||thread?.providerSessionId||'';
}

// Run 的会话用量标签：运行中显示「会话 在途 M / 上限 L · 已开 N」，结束后只显示
// 已开会话数；悬停说明上限含义与团队、网关的在途总数。没有会话时不显示。
// 在途是在途任务数（与并行上限的准入口径一致），含 Lead 控制回合；已开只数
// 工作线会话。纯主控回合在途而已开为 0，写成「0 + 主控」而不是「在途 1 ·
// 已开 0」。leadInFlight / teamInFlight 是新网关字段，旧响应没有时按原样显示。
function teamRunSessionsLabel(sessions,running){
  const t=BridgeI18n.t;
  if(!sessions)return null;
  const opened=Number(sessions.opened)||0,inFlight=Number(sessions.inFlight)||0,limit=Number(sessions.limit)||0;
  if(!opened&&!inFlight)return null;
  const leadInFlight=sessions.leadInFlight==null?0:Math.min(Number(sessions.leadInFlight)||0,inFlight);
  const inFlightText=leadInFlight?(inFlight-leadInFlight)+t(' + 主控'):String(inFlight);
  const text=running?t('会话 在途 ')+inFlightText+(limit?' / '+limit:'')+t(' · 已开 ')+opened:t('已开 ')+opened+t(' 个会话');
  const title=[t('每个任务一个会话；同一能力档可同时开多个。'),t('在途含主控回合；已开只数工作线会话，不含主控会话。')];
  if(limit){
    // 并行上限按团队内各 Run 的在途合计准入：多个 Run 并行时，单个 Run 的
    // 在途数解释不了名额为什么没放出来。
    if(sessions.teamInFlight==null)title.push(t('本 Run 同时在途上限 ')+limit);
    else title.push(t('并行上限 ')+limit+t('，按团队内各 Run 的在途合计：当前 ')+sessions.teamInFlight);
  }
  if(sessions.gatewayLive!=null){
    const gatewayLimit=Number(sessions.gatewayLimit)||0;
    title.push(t('网关所有团队在途 ')+sessions.gatewayLive+(gatewayLimit?' / '+gatewayLimit:t('（不限）')));
  }
  return {text,title:title.join('\n')};
}

// Run 与事项共用的结果投影。传入 submit 时提供「确认符合要求」入口（走
// goal-review assess，全部条件记为满足）；补充需求仍统一由聊天入口归集，
// feedback 回调负责把用户带到团队聊天。
// 目标操作的接口错误是服务端固定文案；参数校验错误带「目标评估参数无效：」前缀（goal_review.go goalInvalid），前后两段分别翻译。
function teamGoalErrorText(message){
  const t=BridgeI18n.t,prefix='目标评估参数无效：';
  if(!message.startsWith(prefix))return t(message);
  return t('目标评估参数无效')+(BridgeI18n.language()==='en'?': ':'：')+t(message.slice(prefix.length));
}
const teamGoalOperationIDs=new Map(); // 请求签名 -> 操作 ID：失败重试沿用同一 ID，服务端按幂等处理
// stopReasonShown：调用方已在别处展示了同一个 Run 的停止原因（Run 页页头），此处不再重复。
function renderTeamGoalReview(outcome,{executionStatus=outcome.executionStatus,runVersion,submit,updated,feedback,stopReasonShown=false}={}){
  const t=BridgeI18n.t,node=(tag,text,cls)=>{const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;};
  const box=node('section',undefined,'team-goal-review');
  const reviewable=!executionStatus||executionStatus==='completed';
  // 未正常完成的终局（失败、停止、结果未知）不能确认，但可以关闭追踪，结束「需要处理」。
  const ended=['failed','stopped','outcome_unknown'].includes(executionStatus);
  if(!reviewable&&!ended&&!outcome.closed&&!outcome.result?.text){box.hidden=true;return box;}
  // reason 是服务端固定文案（用户写的关闭理由等原文查不到词条，按原文显示）。
  box.append(node('h3',t(outcome.label||'目标结果')),node('p',t(outcome.reason||''),'muted'));
  if(outcome.stopReason&&!stopReasonShown)box.append(node('p',t('停止原因：')+teamRunStopReasonText({stopReason:outcome.stopReason}),'muted'));
  if(outcome.result?.text){
    const result=node('details',undefined,'team-goal-result');result.open=true;
    result.append(node('summary',t(reviewable?'最终结果':'已有结果')));
    result.append(teamMarkdownBody(outcome.result.text,'task-result-text'));
    if(outcome.result.truncated)result.append(node('p',t('结果摘要已截断，请在来源任务查看完整内容。'),'muted'));
    if(outcome.result.includesShared)result.append(node('p',t('包含共享任务输出'),'muted'));
    box.append(result);
  }
  if(outcome.workspaceChange){
    const change=outcome.workspaceChange,confirmed=String(change.confirmedHead||'?').slice(0,12),current=String(change.currentHead||'?').slice(0,12);
    box.append(node('p',t('工作区已变化，确认时的结论仍保留。')+' '+confirmed+' → '+current+(change.reason?' · '+change.reason:''),'muted'));
  }
  const labels={passed:'已通过',failed:'未通过',pending:'待执行',stale:'证据已过期',unknown:'未取得结论',not_configured:'未配置'};
  const checks=[['验证',outcome.contract?.verify],['审查',outcome.contract?.review]].filter(([,check])=>check&&(check.requirement==='required'||check.status!=='not_configured'));
  if(checks.length)box.append(node('p',checks.map(([label,check])=>t(label)+' · '+(check.requirement==='not_required'?t('本次不需要')+' · '+(check.reason||''):t(labels[check.status]||'未配置'))).join(' / '),'muted'));
  // 未有效通过的检查给出具体原因（如审查结论过期、未绑定工作区版本），告诉用户下一步。
  for(const [,check] of checks)if(check.requirement!=='not_required'&&check.status!=='passed'&&check.reason)box.append(node('p',t(check.reason)+(check.taskId?' · '+check.taskId:''),'muted'));
  if(submit&&(reviewable||ended)&&!outcome.closed&&outcome.status!=='satisfied'&&outcome.contract?.criteria?.length){
    const actions=node('div',undefined,'team-run-actions team-goal-actions'),notice=node('p','','muted'),error=node('p','','error');
    // 同一请求签名沿用同一操作 ID：失败重试由服务端幂等处理。
    const send=async(control,fields,done)=>{
      const payload={version:runVersion,goalRevision:outcome.contract.revision,scopeId:outcome.scope.id,scopeHash:outcome.scope.hash,evidenceHash:outcome.evidenceHash,reason:'',...fields};
      const signature=JSON.stringify(payload);
      if(!teamGoalOperationIDs.has(signature))teamGoalOperationIDs.set(signature,typeof uuid==='function'?uuid():crypto.randomUUID());
      payload.id=teamGoalOperationIDs.get(signature);
      control.disabled=true;error.textContent='';notice.textContent=t('正在处理…');
      try{const result=await submit(payload);teamGoalOperationIDs.delete(signature);notice.textContent=t(done);updated?.(result);}
      catch(failure){notice.textContent='';error.textContent=failure.status===409?t('结果已更新，请刷新后重新确认'):teamGoalErrorText(failure.message||String(failure));control.disabled=false;}
    };
    if(reviewable){
      const confirm=node('button',t('确认符合要求'),'primary');confirm.type='button';confirm.disabled=!outcome.canConfirm;
      confirm.addEventListener('click',()=>{if(!confirm.disabled)send(confirm,{action:'assess',states:Object.fromEntries(outcome.contract.criteria.map(item=>[item.id,'met']))},'已确认结果符合要求');});
      actions.append(confirm);
    }
    if(feedback){const more=node('button',t('还有问题'));more.type='button';more.addEventListener('click',feedback);actions.append(more);}
    // 补充验收条件（goal-review define）：只追加，不删改已有条件；保存后服务端
    // 重置逐项结论，需重新确认。报文保留原有验证/审查要求，不在此降级。
    const defineForm=node('div',undefined,'team-goal-define');defineForm.hidden=true;
    if(reviewable){
      defineForm.append(node('p',t('已有条件不能删除或缩小；每行一条新条件，保存后需重新确认结果。'),'muted'));
      const defineText=node('textarea');defineText.rows=3;defineText.value='';defineText.placeholder=t('每行一条新的验收条件');
      const defineSubmit=node('button',t('保存验收条件'));defineSubmit.type='button';
      defineSubmit.addEventListener('click',()=>{
        const additions=defineText.value.split('\n').map(line=>line.trim()).filter(Boolean);
        if(!additions.length){error.textContent=t('请填写要补充的验收条件');return;}
        const contract=outcome.contract,criteria=contract.criteria.map(item=>({id:item.id,text:item.text}));
        const used=new Set(criteria.map(item=>item.id));
        additions.forEach(textValue=>{
          let serial=criteria.length+1,id=`user-${serial}`;
          while(used.has(id)){serial++;id=`user-${serial}`;}
          used.add(id);criteria.push({id,text:textValue});
        });
        const check=check=>({requirement:check.requirement,reason:check.reason||''});
        send(defineSubmit,{action:'define',contract:{deliverableKind:contract.deliverableKind||'result',criteria,verify:check(contract.verify),review:check(contract.review)}},'已更新验收条件，请重新确认结果');
      });
      defineForm.append(defineText,defineSubmit);
      const define=node('button',t('补充验收条件'));define.type='button';
      define.addEventListener('click',()=>{defineForm.hidden=!defineForm.hidden;if(!defineForm.hidden)defineText.focus?.();});
      actions.append(define);
    }
    // 关闭追踪：结果不再推进时（不做了、已另行处理）结束目标追踪，必须记录原因。
    const closeForm=node('div',undefined,'team-goal-close');closeForm.hidden=true;
    const reason=node('textarea');reason.rows=2;reason.maxLength=2000;reason.value='';reason.placeholder=t('关闭原因');
    const closeSubmit=node('button',t('确认关闭'));closeSubmit.type='button';
    closeSubmit.addEventListener('click',()=>{
      if(!reason.value.trim()){error.textContent=t('请记录关闭原因');return;}
      send(closeSubmit,{action:'close',reason:reason.value.trim()},'已关闭目标追踪');
    });
    closeForm.append(reason,closeSubmit);
    const close=node('button',t('关闭追踪'));close.type='button';
    close.addEventListener('click',()=>{closeForm.hidden=!closeForm.hidden;if(!closeForm.hidden)reason.focus?.();});
    actions.append(close);
    box.append(actions,defineForm,closeForm);
    if(reviewable&&!outcome.canConfirm)box.append(node('p',t('当前结果或必要检查尚未就绪，暂不能确认。'),'muted'));
    box.append(notice,error);
  }
  if(!outcome.closed)box.append(node('p',t('补充需求请在团队聊天中发送，AI 会归集到对应工作流。'),'muted'));
  return box;
}
/* 成员请求卡（提问、输入、未被 Jev 放行的权限卡），Run 详情与事项详情共用。
   state={busy,error,draft} 由调用方持有（帧重渲染不丢草稿与错误）；decide
   提交 decision 报文 response：选项类 {optionId}/{cancel:true}，输入类
   {action,content}。open 用 .approval 琥珀卡（需要你处理），已解决退成灰卡。 */
// Agent 写的正文（结果、提问）按 Markdown 渲染，和聊天时间线一致；渲染器尚未加载时退回原文 pre，
// Run 页加载完成后会整页重绘（app.js loadMarkdownRenderer）。fallbackClass 给 pre 的样式类，
// bodyClass 给渲染后容器追加的样式类（任务结果用带边框、限高滚动的 task-result-markdown）。
function teamMarkdownBody(text,fallbackClass,bodyClass=''){
  if(typeof renderMarkdown!=='function'){const pre=document.createElement('pre');pre.textContent=text;if(fallbackClass)pre.className=fallbackClass;return pre;}
  const body=document.createElement('div');body.className='message-body team-markdown-body'+(bodyClass?' '+bodyClass:'');
  renderMarkdown(body,text,[],()=>'',{});
  return body;
}
function renderTeamQuestionCard(question,{state,decide,rerender,openSession}){
  const t=BridgeI18n.t,node=(tag,text,cls)=>{const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;};
  const button=text=>{const n=node('button',text);n.type='button';return n;};
  const status=question.status||'open',open=status==='open';
  const card=node('section',undefined,open?'approval':'task-card');
  if(open)card.append(node('h3',t(question.kind==='permission'?'需要你确认':question.kind==='session'?'需要到成员会话处理':'成员提问')));
  else{
    // 「问题已撤回」不复用聊天队列的「已撤回」键（那里指排队消息撤回）。
    const head=node('div',undefined,'task-head');
    head.append(teamStatusBadge('stopped',{stopped:status==='answered'?'已回答':status==='withdrawn'?'问题已撤回':status}));
    card.append(head);
  }
  if(question.summary)card.append(teamMarkdownBody(question.summary,open?undefined:'task-result-text'));
  // 权限卡的命令或待审批计划正文：确认前必须能看到要批准的内容。
  if(open&&question.detail){
    const detail=node('details',undefined,'team-question-detail');detail.open=true;
    detail.append(node('summary',t('请求详情')),node('pre',question.detail));
    card.append(detail);
  }
  const bits=[];
  if(question.taskId)bits.push(t('来源任务：')+question.taskId);
  if(typeof question.version==='number')bits.push(t('版本：')+question.version);
  if(bits.length)card.append(node('p',bits.join(' · '),open?'muted':'task-meta'));
  if(!open)return card;
  // 结构化表单类请求（Codex 补充输入、MCP 表单、计划实施等）只能在成员会话里
  // 填写：展示并引导，打开成员会话由调用方提供（openSession）。
  if(question.kind==='session'){
    card.append(node('p',t('这个请求需要在成员会话里填写，处理后这里会自动消失。'),'muted'));
    if(openSession){const go=button(t('打开成员会话'));go.className='secondary';go.onclick=()=>openSession(question);card.append(go);}
    return card;
  }
  const options=Array.isArray(question.options)?question.options:[];
  const actionsBox=node('div',undefined,'actions');
  if(options.length){
    // 选项即答：每个选项一个按钮直接提交 {optionId}，无独立「提交」步。
    for(const option of options){
      const optionButton=button(option.label||option.id||'');
      optionButton.className='secondary';optionButton.disabled=state.busy;
      optionButton.onclick=()=>decide({optionId:option.id});
      actionsBox.append(optionButton);
    }
  }else if(question.kind==='input'&&question.schema&&typeof BridgeSchemaForm!=='undefined'){
    // 问题本体在表单 schema 里（summary 只是“请回答 N 个问题”之类的概述）：
    // 逐题渲染，回答按字段回传对象；state.values 跨重渲染保留草稿。
    const form=BridgeSchemaForm.build(question.schema,{t,values:state.values||{},onChange:values=>{state.values=values;}});
    const fields=node('div',undefined,'team-question-form');fields.append(...form.fields);card.append(fields);
    const submit=button(t('提交回答'));
    submit.className='primary';submit.disabled=state.busy;
    submit.onclick=()=>{
      const answer=form.collect();
      if(answer.missing){state.error=t('请填写所有必填项');rerender();return;}
      decide({action:'accept',content:answer.content});
    };
    actionsBox.append(submit);
  }else if(question.kind==='input'){
    const label=node('label'),input=document.createElement('textarea');
    input.rows=3;input.maxLength=100000;input.value=state.draft;
    input.oninput=()=>{state.draft=input.value;};
    label.append(input);card.append(label);
    const submit=button(t('提交回答'));
    submit.className='primary';submit.disabled=state.busy;
    submit.onclick=()=>{
      if(!state.draft.trim()){state.error=t('请输入回复内容。');rerender();return;}
      decide({action:'accept',content:state.draft});
    };
    actionsBox.append(submit);
  }
  // 无选项的提问卡（服务端契约下不该出现）：只保留取消，卡不失效。
  const cancel=button(t('取消'));
  cancel.className='secondary';cancel.disabled=state.busy;
  cancel.onclick=()=>decide(question.kind==='input'?{action:'cancel'}:{cancel:true});
  actionsBox.append(cancel);
  card.append(actionsBox);
  if(state.error)card.append(node('p',state.error,'error'));
  return card;
}
/* 停靠输入的归属选择（多个活跃 Run 等用户决定）：每个可追加的 Run 一个按钮
   （retarget(runId)），另给「取消这条消息」（cancel()，此时尚未派发任何内容）。
   队列面板与画布消息共用；input.routeChoices 由服务端投影直出。 */
function renderTeamRouteChoices(input,{retarget,cancel}){
  const t=BridgeI18n.t,box=document.createElement('div');box.className='team-route-choices';
  const label=document.createElement('p');label.className='muted';label.textContent=t('这条消息归属哪个 Run？');box.append(label);
  for(const choice of input.routeChoices||[]){
    const pick=document.createElement('button');pick.type='button';pick.className='secondary';
    pick.textContent=t('归入')+' · '+(choice.goal||String(choice.runId||'').slice(0,8));
    pick.title=String(choice.runId||'');
    pick.onclick=event=>{event?.stopPropagation?.();retarget(choice.runId);};
    box.append(pick);
  }
  if(cancel){
    const drop=document.createElement('button');drop.type='button';drop.className='plain';
    drop.textContent=t('取消这条消息');
    drop.onclick=event=>{event?.stopPropagation?.();cancel();};
    box.append(drop);
  }
  return box;
}
// decision 报文：decisionId 每次提交新生成——答案只允许消费一次，重复或过期
// 提交由服务端按问题状态拒绝（409），客户端幂等键不承担去重职责。
function teamDecisionBody(question,response){
  return{decisionId:teamUUID(),questionId:question.questionId,version:question.version,response};
}
// 状态徽标：label 同时写进 data-i18n，切语言时 BridgeI18n.apply 可热刷新。
function teamStatusBadge(status,labels){
  const label=(labels&&labels[status])||status;
  const node=document.createElement('span');
  node.className='team-badge b-'+status;
  node.textContent=BridgeI18n.t(label);
  node.setAttribute('data-i18n',label);
  return node;
}
function teamTimeText(value){
  if(!value)return '';
  const date=new Date(value);
  return isNaN(date.getTime())?String(value):date.toLocaleString(BridgeI18n.locale());
}
/* 毫秒 → 短时长文案（统计卡与 stall 提示用）：<1min 以 0.1s 粒度、<1h 分秒、
   以上时分；后缀字母两种语言通用（照「第 N 轮」的拼接先例，不整句翻写）。 */
function teamDurationText(ms){
  if(typeof ms!=='number'||!isFinite(ms)||ms<0)return '';
  if(ms<60000)return (Math.round(ms/100)/10).toLocaleString(BridgeI18n.locale(),{maximumFractionDigits:1})+'s';
  const minutes=Math.floor(ms/60000);
  if(minutes<60)return minutes+'m '+Math.floor((ms%60000)/1000)+'s';
  return Math.floor(minutes/60)+'h '+(minutes%60)+'m';
}
function t_safe(text){return typeof BridgeI18n!=='undefined'&&BridgeI18n.t?BridgeI18n.t(text):text;}
/* 与 app.js 的 api() 同语义，但支持 PATCH/DELETE（Team 契约使用真实 HTTP 方法）：
   GET 无 body；其余方法发 JSON body（缺省 {}）并携带 X-CSRF-Token。 */
async function teamRequest(path,{method='GET',body}={}){
  const options={credentials:'same-origin',cache:'no-store',headers:{}};
  if(method==='GET')options.method='GET';
  else{
    options.method=method;
    options.headers={'Content-Type':'application/json','X-CSRF-Token':typeof csrf==='string'?csrf:''};
    options.body=JSON.stringify(body===undefined?{}:body);
  }
  const response=await BridgeConnection.request(path,options);
  const data=await response.json().catch(()=>({}));
  if(!response.ok){
    if(response.status===401&&typeof showLogin==='function')showLogin();
    // 挂 HTTP 状态码：decision 端点按 409（问题已过期/已回答，整页补读）与
    // 400（选项/格式错误，保持卡可重答）分流；既有调用方只读 message 不受影响。
    const error=Error(data.error||(typeof t==='function'?t('请求失败'):'请求失败'));
    error.status=response.status;
    // 版本冲突（团队已在别处修改）带 code：设置对话框据此同步最新团队，其它 409
    // （如仍有未结束的 Run）保留服务端给出的真实原因。
    error.code=data.code;
    throw error;
  }
  return data;
}

/* Run 创建/修订对话框宿主（<dialog class="picker"> 动态创建，照 openQueueEditor
   惯例）：TeamsPanel（新建 Run）与 TeamRunScreen（创建修订 Run）共用同一模块
   级实例——同一时刻至多打开一个，状态挂 dialog.runState；提交端点与成功回调
   随 state 注入（submit/onSuccess），宿主自身不持有 request 依赖。第一屏填
   goal/mode/任务行（修订模式另有验证命令输入），第二屏按提交顺序+依赖做
   确认预览（§11 默认保留预览）；修订模式的预填行由调用方从旧 Run detail
   组装（broadcast 的逐成员展开任务先聚合回条目行）。 */
class TeamRunDialogHost{
  constructor(){this._dialog=null;}
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  button(text,fn){const n=this.node('button',text);n.type='button';n.onclick=fn;return n;}
  runDialog(){
    if(this._dialog)return this._dialog;
    const dialog=document.createElement('dialog');
    dialog.id='team-run-dialog';dialog.className='picker';
    dialog.setAttribute('aria-labelledby','team-run-dialog-heading');
    const head=document.createElement('div');head.className='picker-head';
    const heading=document.createElement('h2');heading.id='team-run-dialog-heading';
    const close=document.createElement('button');
    close.type='button';close.className='icon-button';close.append(BridgeIcons.close());
    close.setAttribute('aria-label',t_safe('关闭'));
    close.setAttribute('data-i18n-aria-label','关闭');
    close.onclick=()=>{dialog.runState=null;dialog.close();};
    head.append(heading,close);
    const body=document.createElement('div');body.className='picker-body';
    dialog.append(head,body);
    document.body.append(dialog);
    this._dialog=dialog;
    return dialog;
  }
  open(state){
    const dialog=this.runDialog();
    state.phase='edit';state.busy=false;state.error='';state.parsed=[];state.requestId=null;
    dialog.runState=state;
    this.render();
    dialog.showModal();
  }
  /* 计划行 → 提交 plan（single 模式不用）：pipeline 单成员（memberId），
     broadcast 多成员（memberIds ≥2，服务端按 BroadcastGroup 展开为逐成员任务）。
     workspaceMode/workspaceId 由修订预填行透传（创建流程不产生这两个字段，
     留空即默认 shared_workspace）。 */
  parseRunTasks(state){
    const t=BridgeI18n.t;
    const broadcast=state.mode==='broadcast';
    const ids=new Set();
    for(const row of state.tasks){
      const id=row.id.trim();
      if(!id){state.error=t('请为每条任务填写任务 ID。');return null;}
      if(ids.has(id)){state.error=t('任务 ID 重复：')+id;return null;}
      ids.add(id);
    }
    const tasks=[];
    for(const row of state.tasks){
      if(broadcast){
        if(row.memberIds.size<2){state.error=t('并行分派的每条任务至少选择 2 名成员。');return null;}
      }else if(!row.memberId){
        state.error=t('请为每条任务选择成员。');return null;
      }
      if(!row.prompt.trim()){state.error=t('请为每条任务填写提示词。');return null;}
      const dependsOn=[...row.deps].filter(dep=>dep!==row.id.trim()&&ids.has(dep));
      const task={id:row.id.trim(),prompt:row.prompt,writeLock:row.writeLock};
      if(broadcast)task.memberIds=[...row.memberIds];
      else task.memberId=row.memberId;
      if(dependsOn.length)task.dependsOn=dependsOn;
      if(row.workspaceMode)task.workspaceMode=row.workspaceMode;
      if(row.workspaceId)task.workspaceId=row.workspaceId;
      tasks.push(task);
    }
    return tasks;
  }
  render(){
    const dialog=this._dialog,state=dialog&&dialog.runState;
    if(!state)return;
    const t=BridgeI18n.t;
    dialog.querySelector('h2').textContent=state.phase==='preview'
      ?t('确认 Run 计划')
      :(state.schedule?t('定时运行配置'):(state.amend?t('创建修订 Run'):t('新建 Run')))+' · '+state.team.name;
    const body=dialog.querySelector('.picker-body');
    body.replaceChildren();
    const form=document.createElement('form');
    if(state.phase==='edit'){
      // 定时运行触发字段（schedule 模式独有，插在 goal 之前）：间隔与 cron
      // 二选一由触发方式下拉控制——契约要求 PUT 时恰一非空（都空/都非空 400），
      // 客户端用单输入规避「都非空」，间隔下限 300 先行本地校验。
      if(state.schedule){
        const enableLabel=this.node('label',undefined,'team-schedule-enable');
        const enableBox=document.createElement('input');
        enableBox.type='checkbox';
        enableBox.checked=state.schedule.enabled;
        enableBox.onchange=()=>{state.schedule.enabled=enableBox.checked;};
        enableLabel.append(enableBox);
        enableLabel.append(this.node('span',t('启用定时运行')));
        form.append(enableLabel);
        const kindLabel=this.node('label');
        kindLabel.append(this.node('span',t('触发方式')));
        const kind=document.createElement('select');
        kind.append(new Option(t('固定间隔（秒）'),'interval'));
        kind.append(new Option(t('cron 表达式（分 时 日 月 周）'),'cron'));
        kind.value=state.schedule.kind;
        kind.onchange=()=>{state.schedule.kind=kind.value;this.render();};
        kindLabel.append(kind);
        form.append(kindLabel);
        if(state.schedule.kind==='interval'){
          const intervalLabel=this.node('label');
          intervalLabel.append(this.node('span',t('间隔秒数（下限 300）')));
          const interval=document.createElement('input');
          interval.type='number';interval.min='300';interval.step='1';
          interval.value=state.schedule.interval;
          interval.oninput=()=>{state.schedule.interval=interval.value;};
          intervalLabel.append(interval);
          form.append(intervalLabel);
        }else{
          const cronLabel=this.node('label');
          cronLabel.append(this.node('span',t('cron 表达式')));
          const cron=document.createElement('input');
          cron.value=state.schedule.cron;cron.maxLength=64;
          cron.placeholder='*/30 9-18 * * 1-5';
          cron.oninput=()=>{state.schedule.cron=cron.value;};
          cronLabel.append(cron);
          form.append(cronLabel);
        }
      }
      const goalLabel=this.node('label');
      goalLabel.append(this.node('span',t('目标')));
      const goal=document.createElement('textarea');
      goal.rows=3;goal.maxLength=10000;
      goal.value=state.goal;
      goal.oninput=()=>{state.goal=goal.value;};
      goalLabel.append(goal);
      form.append(goalLabel);
      const modeLabel=this.node('label');
      modeLabel.append(this.node('span',t('运行模式')));
      const mode=document.createElement('select');
      mode.append(new Option(t('单任务（自动合成负责人任务）'),'single'));
      mode.append(new Option(t('流水线（自定义任务与依赖）'),'pipeline'));
      mode.append(new Option(t('并行分派（同一任务发多名成员）'),'broadcast'));
      mode.value=state.mode;
      mode.onchange=()=>{state.mode=mode.value;this.render();};
      modeLabel.append(mode);
      form.append(modeLabel);
      if(state.mode==='broadcast'){
        const collectLabel=this.node('label');
        collectLabel.append(this.node('span',t('收集策略')));
        const collect=document.createElement('select');
        for(const option of TEAM_COLLECT_OPTIONS)collect.append(new Option(t(option.label),option.key));
        collect.value=state.collect;
        collect.onchange=()=>{state.collect=collect.value;};
        collectLabel.append(collect);
        form.append(collectLabel);
      }
      if(state.amend||state.schedule){
        // 修订/定时模式独有：验证命令随 Run 声明（§6.4.1），修订从父 Run 的
        // verifyCommand 预填、定时从快照预填；创建流程不带此字段。
        const verifyLabel=this.node('label');
        verifyLabel.append(this.node('span',t('验证命令（可选，空格分隔，如 make check）')));
        const verify=document.createElement('input');
        verify.value=state.verifyText||'';
        verify.placeholder='make check';
        verify.oninput=()=>{state.verifyText=verify.value;};
        verifyLabel.append(verify);
        form.append(verifyLabel);
      }
      if(state.mode!=='single'){
        const broadcast=state.mode==='broadcast';
        const rowsBox=this.node('div',undefined,'team-member-rows');
        for(const [index,row] of state.tasks.entries()){
          const box=this.node('div',undefined,'member-row team-task-row');
          const head=this.node('div',undefined,'member-row-head');
          const idLabel=this.node('label');
          idLabel.append(this.node('span',t('任务 ID')));
          const idInput=document.createElement('input');
          idInput.value=row.id;idInput.maxLength=64;
          idInput.oninput=()=>{row.id=idInput.value;};
          idLabel.append(idInput);
          head.append(idLabel);
          if(!broadcast){
            const memberLabel=this.node('label');
            memberLabel.append(this.node('span',t('成员')));
            const memberSelect=document.createElement('select');
            const members=(state.team.members||[]).filter(m=>m.enabled!==false);
            memberSelect.append(new Option(t('请选择成员…'),''));
            for(const member of members)memberSelect.append(new Option((member.id===state.team.leadId?t('负责')+' · ':'')+teamMemberAgentLabel(member),member.id));
            memberSelect.value=row.memberId||'';
            memberSelect.onchange=()=>{row.memberId=memberSelect.value;};
            memberLabel.append(memberSelect);
            head.append(memberLabel);
          }
          const lockLabel=this.node('label');
          lockLabel.append(this.node('span',t('写锁')));
          const lockSelect=document.createElement('select');
          lockSelect.append(new Option(t('无（只读/无副作用）'),'none'));
          lockSelect.append(new Option(t('独占（持有项目写锁）'),'exclusive'));
          lockSelect.value=row.writeLock;
          lockSelect.onchange=()=>{row.writeLock=lockSelect.value;};
          lockLabel.append(lockSelect);
          head.append(lockLabel);
          if(state.tasks.length>1){
            const remove=this.button(t('移除'),()=>{state.tasks.splice(index,1);for(const other of state.tasks)other.deps.delete(row.id);this.render();});
            remove.className='plain member-remove';
            head.append(remove);
          }
          box.append(head);
          if(broadcast){
            // 并行分派：成员多选 chip（≥2 校验在 parseRunTasks），放在 head 下方
            // 独立区块（head 是定宽字段行），复用依赖 chip 的样式保持视觉一致。
            const memberLabel=this.node('label');
            memberLabel.append(this.node('span',t('成员（点选 ≥2 名）')));
            const chips=this.node('div',undefined,'task-deps');
            const enabled=(state.team.members||[]).filter(m=>m.enabled!==false);
            if(!enabled.length)chips.append(this.node('span',t('没有可用成员'),'muted'));
            for(const member of enabled){
              const name=(member.id===state.team.leadId?t('负责')+' · ':'')+teamMemberAgentLabel(member);
              const chip=this.button((row.memberIds.has(member.id)?'✓ ':'')+name,'');
              chip.className='task-dep-chip'+(row.memberIds.has(member.id)?' on':'');
              chip.onclick=()=>{
                if(row.memberIds.has(member.id))row.memberIds.delete(member.id);
                else row.memberIds.add(member.id);
                this.render();
              };
              chips.append(chip);
            }
            memberLabel.append(chips);
            box.append(memberLabel);
          }
          const promptLabel=this.node('label');
          promptLabel.append(this.node('span',t('提示词')));
          const prompt=document.createElement('textarea');
          prompt.rows=3;prompt.maxLength=100000;
          prompt.value=row.prompt;
          prompt.oninput=()=>{row.prompt=prompt.value;};
          promptLabel.append(prompt);
          box.append(promptLabel);
          const others=state.tasks.filter(other=>other!==row);
          if(others.length){
            const deps=this.node('div',undefined,'task-deps');
            deps.append(this.node('span',t('依赖：'),'task-deps-label'));
            for(const other of others){
              const otherId=other.id.trim();
              const chip=this.button((row.deps.has(otherId)?'✓ ':'')+otherId,'');
              chip.className='task-dep-chip'+(row.deps.has(otherId)?' on':'');
              chip.disabled=!otherId;
              chip.onclick=()=>{
                if(row.deps.has(otherId))row.deps.delete(otherId);
                else row.deps.add(otherId);
                this.render();
              };
              deps.append(chip);
            }
            box.append(deps);
          }
          rowsBox.append(box);
        }
        form.append(rowsBox);
        const addTask=this.button(t('＋ 添加任务'),()=>{
          state.tasks.push({id:'t'+(state.tasks.length+1),memberId:'',memberIds:new Set(),deps:new Set(),prompt:'',writeLock:'none'});
          this.render();
        });
        addTask.className='team-add-member';
        form.append(addTask);
      }
    }else{
      const preview=this.node('ol',undefined,'team-plan-preview');
      const memberName=memberId=>{
        const member=(state.team.members||[]).find(m=>m.id===memberId);
        return member?teamMemberAgentLabel(member):memberId;
      };
      if(state.schedule){
        const trigger=state.schedule.kind==='interval'
          ?t('每 ')+parseInt(state.schedule.interval,10)+t(' 秒')
          :t('cron：')+state.schedule.cron.trim();
        const item=this.node('li');
        item.append(this.node('strong',(state.schedule.enabled?t('启用中'):t('已停用'))+' · '+trigger));
        preview.append(item);
      }
      if(state.mode==='single'){
        const lead=(state.team.members||[]).find(m=>m.id===state.team.leadId)||((state.team.members||[])[0]||null);
        const item=this.node('li');
        item.append(this.node('strong',t('单任务')+' · '+(lead?teamMemberAgentLabel(lead):t('未指定'))));
        item.append(this.node('p',t('将为负责人自动合成一条任务，提示词即目标内容。'),'muted'));
        preview.append(item);
      }else if(state.mode==='broadcast'){
        // 按 BroadcastGroup 分组预览：每条计划任务展开为逐成员并行任务，
        // 同组共用同一段提示词（服务端展开，taskId 粒度按成员细化）。
        for(const [index,task] of state.parsed.entries()){
          const item=this.node('li');
          item.append(this.node('strong',(index+1)+'. '+task.id+' · '+t('并行分派')+' '+task.memberIds.length+' '+t('名成员')));
          const meta=this.node('p',undefined,'muted');
          const bits=[t('写锁：')+(task.writeLock==='exclusive'?t('独占'):t('无'))];
          if(task.dependsOn?.length)bits.push(t('依赖：')+task.dependsOn.join(t('、')));
          bits.push(t('展开为：')+task.memberIds.map(memberName).join(t('、')));
          meta.textContent=bits.join(' · ');
          item.append(meta);
          const head=task.prompt.length>80?task.prompt.slice(0,80)+'…':task.prompt;
          item.append(this.node('p',head,'task-instructions'));
          preview.append(item);
        }
        const collect=TEAM_COLLECT_OPTIONS.find(option=>option.key===state.collect);
        const summary=this.node('li');
        summary.append(this.node('p',t('收集策略：')+(collect?t(collect.label):state.collect),'muted'));
        preview.append(summary);
      }else{
        for(const [index,task] of state.parsed.entries()){
          const item=this.node('li');
          item.append(this.node('strong',(index+1)+'. '+task.id+' · '+memberName(task.memberId)));
          const meta=this.node('p',undefined,'muted');
          const bits=[t('写锁：')+(task.writeLock==='exclusive'?t('独占'):t('无'))];
          if(task.dependsOn?.length)bits.push(t('依赖：')+task.dependsOn.join(t('、')));
          meta.textContent=bits.join(' · ');
          item.append(meta);
          const head=task.prompt.length>80?task.prompt.slice(0,80)+'…':task.prompt;
          item.append(this.node('p',head,'task-instructions'));
          preview.append(item);
        }
      }
      form.append(preview);
      form.append(this.node('p',state.schedule
        ?t('保存后按此模板自动创建 Run；可随时停用或编辑。')
        :state.amend
        ?t('修订会创建一个新 Run；与父 Run 输入一致且无依赖变化的任务将直接复用其结果（缓存命中）。')+(state.amend.supersedes?' '+t('父 Run 正在等待处理：创建后由修订 Run 接替，父 Run 停止，未派发的任务不再执行。'):'')
        :state.mode==='broadcast'
          ?t('同组任务并行执行，互不等待；收集策略为「首个成功即止」时，首个成功会取消其余分支。创建后可在 Run 页随时取消。')
          :t('任务按以上顺序派发；依赖就绪后才实际发送。创建后可在 Run 页随时取消。'),'muted'));
    }
    if(state.error)form.append(this.node('p',state.error,'error'));
    const actions=this.node('div',undefined,'picker-actions');
    if(state.phase==='preview'){
      const back=this.button(t('返回修改'),()=>{
        // 返回编辑即放弃当前幂等键：内容可能变化，重用同 id 会被「同 id 异内容」拒绝。
        state.requestId=null;
        state.phase='edit';
        this.render();
      });
      back.className='plain';
      back.disabled=state.busy;
      actions.append(back);
    }
    const submit=document.createElement('button');
    submit.type='submit';submit.className='primary';
    submit.textContent=state.phase==='preview'?(state.amend?t('创建修订 Run'):t('开始运行')):t('预览计划');
    submit.disabled=state.busy;
    actions.append(submit);
    form.append(actions);
    form.onsubmit=async event=>{
      event.preventDefault();
      if(state.busy)return;
      state.error='';
      if(!state.goal.trim()){state.error=t('请填写目标。');this.render();return;}
      if(state.phase==='edit'){
        if(state.schedule){
          // 触发字段本地校验（服务端同口径 400 兜底）：间隔 ≥300、cron 非空。
          if(state.schedule.kind==='interval'){
            const interval=parseInt(state.schedule.interval,10);
            if(!Number.isFinite(interval)||interval<300){state.error=t('定时间隔至少 300 秒。');this.render();return;}
          }else if(!state.schedule.cron.trim()){state.error=t('请填写 cron 表达式。');this.render();return;}
        }
        if(state.mode!=='single'){
          const tasks=this.parseRunTasks(state);
          if(!tasks){this.render();return;}
          state.parsed=tasks;
        }else state.parsed=[];
        state.phase='preview';
        this.render();
        return;
      }
      const payload=state.schedule
        ?{enabled:state.schedule.enabled===true,goal:state.goal.trim(),mode:state.mode}
        :{goal:state.goal.trim(),mode:state.mode};
      if(state.schedule&&state.schedule.kind==='interval')payload.intervalSecs=parseInt(state.schedule.interval,10);
      else if(state.schedule)payload.cron=state.schedule.cron.trim();
      if(state.mode!=='single'){
        payload.plan=state.parsed;
        // 服务端契约读取 collectPolicy（teams.go handleRunCreate 的
        // stringField(body,"collectPolicy")；测试 teams_test.go:407 同键）。
        if(state.mode==='broadcast')payload.collectPolicy=state.collect;
      }
      if(state.amend||state.schedule){
        // 验证命令（§6.4.1）：文本按空白切段（服务端固定 argv 白名单校验，
        // 非法段 400 直出）；空文本不携带该键，等同未声明。
        const argv=(state.verifyText||'').trim().split(/\s+/).filter(Boolean);
        if(argv.length)payload.verifyCommand=argv;
      }
      // 请求幂等键（可选 UUID）：失败后直接再点提交复用同 id 重放，不会在
      // 网络抖动下重复建 Run；返回编辑则重生成。Run 创建键名是 id（POST /runs
      // 契约），定时保存键名是 requestId（PUT /schedule 契约），两处不可混用。
      if(!state.requestId)state.requestId=teamUUID();
      if(state.schedule)payload.requestId=state.requestId;
      else payload.id=state.requestId;
      state.busy=true;this.render();
      try{
        const run=await state.submit(payload);
        dialog.runState=null;
        dialog.close();
        state.onSuccess&&state.onSuccess(run);
      }catch(error){
        state.busy=false;state.error=error.message;
        this.render();
      }
    };
    body.append(form);
  }
}
const teamRunDialogHost=new TeamRunDialogHost();

class TeamsPanel{
  constructor({root,request,openRun,openChat,onChange,onRender,teamId=null}){
    Object.assign(this,{root,request,openRun,openChat,onChange,onRender,teamId});
    this.teams=[];this.loading=false;this.busy=false;this.error='';this.notice='';
    this.create=null;       // 新建团队表单状态
    this.renaming=null;     // 重命名中的 teamId
    this.renameValue='';
    this.expanded=new Set(); // Run 列表展开的 teamId
    this.runs=new Map();    // teamId -> {loading,error,rows}
    this.issues=new Map();  // teamId -> {loading,error,rows}
    this.view='issues';     // issues=事项看板；records=执行记录；plans=显式计划
    this.scheduleOpen=new Set(); // 定时运行卡展开的 teamId
    this.schedules=new Map();    // teamId -> {loading,error,cfg,busy,notice}
    this.policyEdit=null;   // 预算策略编辑中的 teamId（§11.7，0=只统计）
    this.policyBudgetValue='';
    this.projects=null;     // 新建表单可用的项目空间（打开面板时快照）
    this.agents=[];         // 可创建团队成员会话的 ACP Agent
    this.filter='all';      // 工作台筛选：all/active/attention（刷新不重置）
    this.lastSynced='';     // 最近一次 Run 摘要同步时间（头部显示）
    this.pollTimer=null;    // 打开期间 15s 轻量轮询（§5 刷新与实时性）
  }
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  button(text,fn){const n=this.node('button',text);n.type='button';n.onclick=fn;return n;}
  runBadge(status){return teamStatusBadge(status,TEAM_RUN_STATUS_LABELS);}
  runBadges(run){
    const badges=this.node('div',undefined,'team-run-badges');badges.append(this.runBadge(run.status));
    if(run.outcome)badges.append(this.node('span',BridgeI18n.t(run.outcome.label||'尚未评估'),'team-badge '+(run.outcome.status==='satisfied'?'b-completed':'b-waiting_input')));
    return badges;
  }
  async refresh(){
    if(this.loading)return false;
    this.loading=true;this.error='';this.render();let succeeded=false;
    try{const value=await this.request('/api/teams');this.teams=(value.teams||[]).filter(team=>!this.teamId||team.id===this.teamId);this.onChange&&this.onChange(this.teams);succeeded=true;}
    catch(error){this.error=error.message;}
    finally{this.loading=false;this.render();}
    return succeeded;
  }
  /* 工作台打开入口（app.js teams-button）：团队 + 全部团队的 Run 摘要一次
     拉齐；KPI、活动列表与团队卡都消费同一份轻量摘要（§3 并行读取）。 */
  async refreshAll(){
    if(await this.refresh())await Promise.all([this.loadAllRuns(),this.loadAllIssues()]);
  }
  /* 并行拉取所有团队的 Run 摘要：单个团队失败只影响该团队的 Run 区域
     （entry.error 就地展示），不拖垮整页。 */
  async loadAllRuns(){
    if(this._runsLoading)return;
    this._runsLoading=true;
    const teams=this.teams.slice();
    await Promise.allSettled(teams.map(async team=>{
      const entry=this.runs.get(team.id)||{loading:false,error:'',rows:[]};
      entry.loading=true;this.runs.set(team.id,entry);
      try{
        const result=await this.request('/api/teams/'+encodeURIComponent(team.id)+'/runs?includeClassification=1');
        entry.rows=result.runs||[];entry.error='';
      }catch(error){entry.error=error.message;}
      finally{entry.loading=false;}
    }));
    this._runsLoading=false;
    this.lastSynced=new Date().toLocaleTimeString(BridgeI18n.locale());
    this.render();
  }
  async loadAllIssues(){
    if(this._issuesLoading)return;
    this._issuesLoading=true;
    const teams=this.teams.slice();
    await Promise.allSettled(teams.map(async team=>{
      const entry=this.issues.get(team.id)||{loading:false,error:'',rows:[]};
      entry.loading=true;this.issues.set(team.id,entry);
      try{
        const result=await this.request('/api/teams/'+encodeURIComponent(team.id)+'/issues');
        entry.rows=result.issues||[];entry.error='';
      }catch(error){entry.error=error.message;}
      finally{entry.loading=false;}
    }));
    this._issuesLoading=false;
    this.render();
  }
  startPolling(){
    this.stopPolling();
    this.pollTimer=setInterval(()=>{this.refreshAll();},15000);
  }
  stopPolling(){
    if(this.pollTimer){clearInterval(this.pollTimer);this.pollTimer=null;}
  }
  teamRuns(teamId){return (this.runs.get(teamId)||{}).rows||[];}
  teamIssues(teamId){return (this.issues.get(teamId)||{}).rows||[];}
  explicitPlan(run){return run.autoPlan===false&&!run.scheduledFrom&&!run.classificationOnly;}
  teamViewRuns(teamId,view=this.view){
    const rows=this.teamRuns(teamId);
    return view==='plans'?rows.filter(run=>this.explicitPlan(run)):rows;
  }
  /* 团队卡先展示需处理项，其次运行中项，最后才展示最近终态。 */
  teamLatestRun(teamId){
    const rows=this.teamViewRuns(teamId);
    const latest=[...rows].reverse();
    return latest.find(run=>teamRunGroup(run)==='attention')
      ||latest.find(run=>teamRunGroup(run)==='active')
      ||latest[0]
      ||null;
  }
  /* 按视图统计；页头摘要固定传 'records'，口径不随所选视图漂移（navigation-states W1）。 */
  runStats(view=this.view){
    const stats={teams:this.teams.length,members:0,active:0,attention:0,total:0};
    for(const team of this.teams)stats.members+=(team.members||[]).length;
    if(view==='issues'){
      for(const entry of this.issues.values())for(const issue of entry.rows||[]){
        stats.total++;
        if(issue.status==='in_progress')stats.active++;
        else if(issue.status==='waiting')stats.attention++;
      }
      return stats;
    }
    for(const team of this.teams)for(const run of this.teamViewRuns(team.id,view)){
      stats.total++;
      const group=teamRunGroup(run);
      if(group==='attention')stats.attention++;
      else if(group==='active')stats.active++;
    }
    return stats;
  }
  filteredTeams(){
    if(this.view==='issues'){
      if(this.filter==='active')return this.teams.filter(team=>this.teamIssues(team.id).some(issue=>issue.status==='in_progress'));
      if(this.filter==='attention')return this.teams.filter(team=>this.teamIssues(team.id).some(issue=>issue.status==='waiting'));
      return this.teams;
    }
    if(this.filter==='active')return this.teams.filter(team=>this.teamViewRuns(team.id).some(run=>teamRunGroup(run)==='active'));
    if(this.filter==='attention')return this.teams.filter(team=>this.teamViewRuns(team.id).some(run=>teamRunGroup(run)==='attention'));
    return this.teams;
  }
  async send(method,path,body){
    if(this.busy)return null;
    this.busy=true;this.error='';this.render();
    try{return await this.request(path,{method,body});}
    catch(error){this.error=error.message;return null;}
    finally{this.busy=false;this.render();}
  }
  // 变更成功后先刷新列表，再贴提示：提示要在最终渲染里存活，不能被 loading 中间帧消费掉。
  async notify(message){
    await this.refresh();
    this.notice=message;
    this.render();
  }
  async loadRuns(teamId){
    if(this.busy)return;
    const entry={loading:true,error:'',rows:this.runs.get(teamId)?.rows||[]};
    this.runs.set(teamId,entry);
    this.render();
    try{const result=await this.request('/api/teams/'+encodeURIComponent(teamId)+'/runs');entry.rows=result.runs||[];}
    catch(error){entry.error=error.message;}
    finally{entry.loading=false;this.render();}
  }
  render(){
    const t=BridgeI18n.t,root=this.root;
    this.onRender&&this.onRender(this);
    root.replaceChildren();
    const toolbar=this.node('div',undefined,'team-toolbar');
    if(this.lastSynced)toolbar.append(this.node('span',t('同步于')+' '+this.lastSynced,'team-synced muted'));
    const refresh=this.button(t('刷新'),async()=>{await this.refreshAll();});
    refresh.disabled=this.loading||this.busy||this._runsLoading;
    refresh.classList.toggle('spinning',!!this._runsLoading);
    const create=this.button(this.create?t('收起新建'):t('新建团队'),()=>{
      this.create=this.create?null:{name:'',project:'',autoDispatch:false,error:'',requestId:teamUUID(),attempt:'',members:[{agent:'',role:'lead'}]};
      if(this.create)this.loadProjects();
      this.render();
    });
    create.disabled=this.busy;
    if(!this.teamId)toolbar.append(refresh,create);
    root.append(toolbar);
    if(this.error)root.append(this.node('p',this.error,'error'));
    if(this.notice){root.append(this.node('p',this.notice,'team-notice'));this.notice='';}
    if(this.loading&&!this.teams.length){root.append(this.node('p',t('正在读取团队…'),'muted'));return;}
    if(this.create)root.append(this.renderCreateForm());
    if(!this.teams.length){
      if(!this.create)root.append(this.node('p',t(this.teamId?'团队不存在或已删除':'还没有团队。点击「新建团队」，按项目空间添加成员。'),'muted'));
      return;
    }
    const stats=this.runStats();
    // KPI 与筛选按所选视图统计，放在视图切换之下，标签写明计数对象。
    root.append(this.renderViewTabs());
    root.append(this.renderKpis(stats));
    root.append(this.renderFilters(stats));
    root.append(this.renderActivity());
    if(this.teamId)return;
    const teams=this.filteredTeams();
    const grid=this.node('div',undefined,'team-grid');
    if(teams.length){
      for(const team of teams)grid.append(this.renderTeam(team));
    }else{
      const empty=this.node('div',undefined,'team-grid-empty');
      empty.setAttribute('role','status');
      empty.append(this.node('p',t('当前筛选没有匹配的团队。'),'muted'));
      const clear=this.button(t('清除筛选'),()=>{this.filter='all';this.render();});
      empty.append(clear);
      grid.append(empty);
    }
    root.append(grid);
  }
  /* KPI 条（§3 状态 KPI）：四个数字一屏回答「现在有没有运行中、哪里需要
     我处理」；运行中/需处理两格可点按切筛选。 */
  renderKpis(stats){
    const t=BridgeI18n.t,box=this.node('div',undefined,'team-kpis');
    const cell=(value,label,filter)=>{
      const item=this.button('');
      item.className='team-kpi'+(filter&&this.filter===filter?' on':'');
      item.append(this.node('strong',String(value)));
      item.append(this.node('span',t(label)));
      if(filter){
        item.setAttribute('aria-pressed',String(this.filter===filter));
        item.onclick=()=>{this.filter=this.filter===filter?'all':filter;this.render();};
      }
      return item;
    };
    box.append(cell(this.teamId?stats.total:stats.teams,this.teamId?(this.view==='issues'?'事项':'Run 记录'):'团队'),cell(stats.members,'成员人数'),
      cell(stats.active,this.view==='issues'?'运行中事项':'运行中 Run','active'),
      cell(stats.attention,this.view==='issues'?'需处理事项':'需处理 Run','attention'));
    return box;
  }
  renderFilters(stats){
    const t=BridgeI18n.t,box=this.node('div',undefined,'team-filters');
    box.setAttribute('role','group');
    box.setAttribute('aria-label',t('运行筛选'));
    const counts={all:stats.total,active:stats.active,attention:stats.attention};
    const options=[['all',t('全部')],['active',t('运行中')],['attention',t('需处理')]];
    for(const [key,label] of options){
      const item=this.button(label+' '+counts[key]);
      item.className='team-filter'+(this.filter===key?' on':'');
      item.setAttribute('aria-pressed',String(this.filter===key));
      item.onclick=()=>{this.filter=key;this.render();};
      box.append(item);
    }
    return box;
  }
  renderViewTabs(){
    const t=BridgeI18n.t,box=this.node('div',undefined,'team-view-tabs');
    box.setAttribute('role','group');
    const options=[['issues',t('事项')],['records',t('执行记录')],['plans',t('计划执行')]];
    for(const [view,label] of options){
      const button=this.button(label);button.className='team-view-tab'+(this.view===view?' on':'');
      button.setAttribute('aria-pressed',String(this.view===view));
      button.onclick=()=>{this.view=view;this.render();};
      box.append(button);
    }
    return box;
  }
  /* 最近活动（§3）：全部团队聚合的轻量 Run 摘要，按 updatedAt 倒序 ≤6 条；
     每行回答四个问题——谁负责/做到哪/下一步/结果在哪（点击即达）。 */
  renderActivity(){
    if(this.view==='issues')return this.renderIssueActivity();
    const t=BridgeI18n.t,box=this.node('section',undefined,'team-activity');
    box.append(this.node('h3',t(this.view==='plans'?'计划执行':'执行记录')));
    const rows=[];
    for(const team of this.teams){
      for(const run of this.teamViewRuns(team.id)){
        const at=run.updatedAt?new Date(run.updatedAt).getTime():0;
        if(Number.isFinite(at))rows.push({team,run,at});
      }
    }
    rows.sort((a,b)=>b.at-a.at);
    if(rows.length){
      const groupOf=run=>teamRunGroup(run);
      const groups=this.filter==='all'
        ?[['attention',t('需处理')],['active',t('运行中')],['terminal',t('最近结束')]]
        :[[this.filter,this.filter==='attention'?t('需处理'):t('运行中')]];
      let renderedGroup=false;
      for(const [key,label] of groups){
        const matching=rows.filter(({run})=>groupOf(run)===key);
        if(!matching.length)continue;
        renderedGroup=true;
        const section=this.node('section',undefined,'team-activity-group');
        const heading=this.node('h4',undefined,'team-activity-group-title');
        heading.append(this.node('span',label));
        heading.append(this.node('small',String(matching.length),'muted'));
        section.append(heading);
        const list=this.node('div',undefined,'team-activity-list');
        for(const {team,run} of matching)list.append(this.renderActivityRow(team,run));
        section.append(list);
        box.append(section);
      }
      if(renderedGroup)return box;
      const empty=this.node('p',t('当前筛选没有匹配的 Run。'),'muted');
      empty.setAttribute('role','status');
      box.append(empty);
      return box;
    }
    // 没有 Run 数据：区分「还没拉到」与「确实没有」。
    const loading=this.teams.some(team=>(this.runs.get(team.id)||{}).loading);
    const failed=this.teams.some(team=>((this.runs.get(team.id)||{}).error));
    const hint=loading?t('正在读取 Run 摘要…'):failed?t('部分团队的 Run 读取失败，可点击「刷新」重试。'):t(this.teamId?'还没有 Run。发送一条团队消息开始。':'还没有 Run。从团队卡片「新建 Run」开始。');
    const line=this.node('p',hint,'muted');
    line.setAttribute('role','status');
    box.append(line);
    return box;
  }
  renderIssueActivity(){
    const t=BridgeI18n.t,box=this.node('section',undefined,'team-activity team-issue-activity');
    box.append(this.node('h3',t('事项看板')));
    const current=[],historical=[];
    for(const team of this.teams){
      for(const issue of this.teamIssues(team.id)){
        const at=issue.updatedAt?new Date(issue.updatedAt).getTime():0;
        (issue.historical?historical:current).push({team,issue,at:Number.isFinite(at)?at:0});
      }
    }
    current.sort((a,b)=>b.at-a.at);historical.sort((a,b)=>b.at-a.at);
    const stages=[['open',t('待开始')],['in_progress',t('处理中')],['waiting',t('等待处理')],['resolved',t('已解决')],['closed',t('已关闭')]].filter(([id])=>this.filter==='all'||this.filter===id);
    const visibleCurrent=current.filter(({issue})=>this.filter==='all'||(issue.status||'waiting')===this.filter);
    for(const [status,label] of stages){
      const matching=visibleCurrent.filter(({issue})=>(issue.status||'waiting')===status);
      if(matching.length)box.append(this.renderIssueSection(label,matching));
    }
    const visibleHistory=historical.filter(({issue})=>this.filter==='all'||(issue.status||'waiting')===this.filter);
    if(visibleHistory.length){
      const history=this.node('details',undefined,'team-activity-group team-issue-history');
      const summary=this.node('summary',t('历史记录')+' · '+visibleHistory.length);
      history.append(summary);
      for(const row of visibleHistory)history.append(this.renderIssueRow(row.team,row.issue));
      box.append(history);
    }
    if(!visibleCurrent.length&&!visibleHistory.length){
      const loading=this.teams.some(team=>(this.issues.get(team.id)||{}).loading);
      const failed=this.teams.some(team=>((this.issues.get(team.id)||{}).error));
      const empty=this.filter!=='all'?t('当前筛选没有匹配的事项。'):loading?t('正在读取事项…'):failed?t('部分团队的事项读取失败，可点击「刷新」重试。'):t('还没有事项。');
      box.append(this.node('p',empty,'muted'));
    }
    return box;
  }
  renderIssueSection(label,rows){
    const section=this.node('section',undefined,'team-activity-group');
    const heading=this.node('h4',undefined,'team-activity-group-title');
    heading.append(this.node('span',label),this.node('small',String(rows.length),'muted'));
    section.append(heading);
    const list=this.node('div',undefined,'team-activity-list');
    for(const {team,issue} of rows)list.append(this.renderIssueRow(team,issue));
    section.append(list);
    return section;
  }
  renderIssueRow(team,issue){
    const t=BridgeI18n.t,labels={open:t('待开始'),in_progress:t('处理中'),waiting:t('等待处理'),resolved:t('已解决'),closed:t('已关闭')};
    const details=this.node('details',undefined,'team-issue-row');
    details.dataset.issueId=issue.id;
    const summary=this.node('summary',undefined,'team-issue-summary');
    summary.append(this.node('strong',issue.title||issue.id));
    const progress=issue.progress||{},progressText=progress.known===false||!progress.total?t('进度待同步'):(progress.completed||0)+'/'+progress.total;
    summary.append(this.node('small',team.name+' · '+(issue.scheduled?t('定时事项')+' · ':'')+(labels[issue.status]||labels.waiting)+' · '+progressText,'muted'));
    details.append(summary);
    if(issue.nextAction?.label)details.append(this.node('p',t('下一步')+' · '+t(issue.nextAction.label),'muted'));
    const runs=[...(issue.runs||[])].reverse();
    if(!runs.length)details.append(this.node('p',t('暂无关联 Run'),'muted'));
    for(const run of runs){
      const button=this.button('Run '+String(run.id||'').replace(/-/g,'').slice(0,8).toUpperCase()+' · '+t(teamRunStatusLabel(run.status))+' · '+(run.goal||run.id));
      button.className='team-issue-run-link';button.onclick=()=>this.openRun&&this.openRun(team.id,run.id);
      details.append(button);
    }
    return details;
  }
  runKindLabel(run){
    const t=BridgeI18n.t;
    if(run.classificationOnly)return t('归类');
    if(run.scheduledFrom)return t('定时');
    if(run.autoPlan===false)return t('显式计划');
    return '';
  }
  renderActivityRow(team,run){
    const t=BridgeI18n.t,row=this.button('');
    row.className='team-activity-row';
    row.dataset.group=teamRunGroup(run);
    row.append(this.runBadges(run));
    const main=this.node('div',undefined,'team-activity-main');
    const title=this.node('span',run.goal||run.id,'team-activity-goal');
    title.title=run.goal||run.id;
    main.append(title);
    const meta=this.node('small',undefined,'team-activity-meta muted');
    const bits=[team.name],kind=this.runKindLabel(run);
    if(kind)bits.push(kind);
    bits.push((run.issueIds||[]).length?t('关联')+' '+run.issueIds.length+' '+t('个事项'):t('未分类执行'));
    const progress=teamRunProgress(run);
    bits.push(progress?progress.completed+'/'+progress.total:t('进度待同步'));
    if(run.currentOwner&&run.currentOwner.name)bits.push(run.currentOwner.name+t(' · 负责人'));
    meta.textContent=bits.join(' · ');
    main.append(meta);
    row.append(main);
    const echo=this.node('div',undefined,'team-activity-echo');
    const line=teamRunEchoLine(run);
    if(line)echo.append(this.node('small',line,'muted'));
    const at=teamTimeText(run.updatedAt);
    if(at)echo.append(this.node('small',at,'team-activity-time'));
    row.append(echo);
    if(run.nextAction&&run.nextAction.label){
      const next=this.node('span',t_safe(run.nextAction.label),'team-activity-next');
      next.dataset.kind=run.nextAction.kind||'';
      row.append(next);
    }
    row.onclick=()=>this.openRun&&this.openRun(team.id,run.id);
    return row;
  }
  renderTeam(team){
    const t=BridgeI18n.t;
    const card=this.node('section',undefined,'team-card');
    card.dataset.id=team.id;
    const head=this.node('div',undefined,'team-card-head');
    if(this.renaming===team.id){
      const input=document.createElement('input');
      input.value=this.renameValue;input.maxLength=120;
      input.oninput=()=>{this.renameValue=input.value;};
      const save=this.button(t('保存'),async()=>{
        const name=this.renameValue.trim();
        if(!name)return;
        const result=await this.send('PATCH','/api/teams/'+encodeURIComponent(team.id),{name,version:team.version});
        if(result){this.renaming=null;await this.notify(t('团队已重命名。'));}
      });
      const cancel=this.button(t('取消'),()=>{this.renaming=null;this.render();});
      head.append(input,save,cancel);
    }else head.append(this.node('h3',team.name));
    card.append(head);
    const members=team.members||[];
    const meta=this.node('p',undefined,'muted team-card-meta');
    const parts=[members.length+' '+t('名成员')];
    // 项目名同侧栏取 cwd 末段（newProjectEntry 的 filepath.Base），无 cwd 才回落内部 key。
    const projectName=(team.projectCwd||'').replace(/\\/g,'/').replace(/\/+$/,'').split('/').pop();
    if(projectName||team.project)parts.push(t('项目 ')+(projectName||team.project));
    const updated=teamTimeText(team.updatedAt);
    if(updated)parts.push(t('更新于 ')+updated);
    meta.textContent=parts.join(' · ');
    card.append(meta);
    /* 卡片级状态行（闭环契约·有着落）：需处理 > 运行中 > 最近完成 的代表
       Run，带负责人/最近回音/下一步，点击直达 Run 详情——卡片先回答「这个
       团队现在谁在做什么、下一步是什么」。 */
    const latest=this.teamLatestRun(team.id);
    if(latest){
      const runRow=this.button('');
      runRow.className='team-card-run';
      runRow.dataset.group=teamRunGroup(latest);
      runRow.append(this.runBadges(latest));
      const info=this.node('div',undefined,'team-card-run-info');
      const goal=this.node('span',latest.goal||latest.id,'team-card-run-goal');
      goal.title=latest.goal||latest.id;
      info.append(goal);
      const echo=teamRunEchoLine(latest);
      if(echo)info.append(this.node('small',echo,'muted'));
      runRow.append(info);
      const open=this.node('span',t('打开 Run'),'team-card-run-open');
      runRow.append(open);
      runRow.onclick=()=>this.openRun&&this.openRun(team.id,latest.id);
      card.append(runRow);
    }
    const chips=this.node('div',undefined,'team-members');
    for(const m of members){
      const chip=this.node('span',undefined,'team-member'+(m.available===false?' unavailable':'')+(m.enabled===false?' disabled':''));
      // 主控以 leadId 为准（与团队设置一致）；旧数据里换主控后残留的 role=lead 按成员显示。
      const roleKey=m.id===team.leadId?'lead':m.role==='lead'?'member':m.role||'member';
      const role=t(TEAM_ROLE_LABELS[roleKey]||roleKey);
      chip.textContent=(roleKey==='lead'?'★ ':'')+role+' · '+teamMemberAgentLabel(m)
        +(m.available===false?' · '+t('不可用'):'')+(m.enabled===false?' · '+t('已停用'):'');
      chip.title=[m.model||t('默认模型'),m.effort,m.note].filter(Boolean).join(' · ');
      chips.append(chip);
    }
    if(members.length)card.append(chips);
    const policy=team.policy||{};
    const budget=policy.budgetUnits;
    card.append(this.node('p',t('最大并行 ')+(policy.maxParallelTasks??'-')+' · '+t('最大轮次 ')+(policy.maxRounds??'-')+' · '+t('自动派发 ')+(policy.autoDispatch?t('开'):t('关'))
      +' · '+t('预算 ')+(typeof budget==='number'&&budget>0?budget:t('只统计')),'muted team-policy'));
    // 预算策略编辑（§11.7/§9「修订预算」的手机入口）：PATCH policy.budgetUnits
    // 走既有 team PATCH 通道（version 冲突 409 的中文文案由服务端透出）。
    if(this.policyEdit===team.id)card.append(this.renderPolicyEdit(team));
    const actions=this.node('div',undefined,'team-actions team-primary-actions');
    const runsBtn=this.button(this.expanded.has(team.id)?t('收起 Run'):t('Run 记录'),()=>{
      if(this.expanded.has(team.id))this.expanded.delete(team.id);
      else{this.expanded.add(team.id);this.loadRuns(team.id);}
      this.render();
    });
    const createRun=this.button(t('新建 Run'),()=>this.openRunCreate(team));
    const openChat=this.button(t('打开团队聊天'),()=>this.openChat&&this.openChat(team));
    openChat.classList.add('primary');
    actions.append(openChat,createRun);
    const management=document.createElement('details');
    management.className='team-management';
    const manageLabel=this.node('summary',t('团队管理'));
    management.append(manageLabel);
    const manageActions=this.node('div',undefined,'team-actions team-management-actions');
    manageActions.append(runsBtn);
    manageActions.append(this.button(t('策略'),()=>{
      if(this.policyEdit===team.id)this.policyEdit=null;
      else{
        this.policyEdit=team.id;
        this.policyDraft={autoDispatch:policy.autoDispatch===true};
        for(const field of TEAM_POLICY_FIELDS)this.policyDraft[field.key]=String(policy[field.key]??field.min);
      }
      this.render();
    }));
    manageActions.append(this.button(this.scheduleOpen.has(team.id)?t('收起定时'):t('定时运行'),()=>{
      if(this.scheduleOpen.has(team.id))this.scheduleOpen.delete(team.id);
      else{this.scheduleOpen.add(team.id);this.loadSchedule(team.id);}
      this.render();
    }));
    if(this.renaming!==team.id){
      manageActions.append(this.button(t('重命名'),()=>{this.renaming=team.id;this.renameValue=team.name;this.render();}));
    }
    manageActions.append(this.button(t('删除'),async()=>{
      if(!window.confirm(t('删除团队会移除它的 Run 记录；仍有未结束的 Run 时会被拒绝。确认删除？')+'\n'+team.name))return;
      const result=await this.send('DELETE','/api/teams/'+encodeURIComponent(team.id));
      if(result)await this.notify(t('团队已删除。'));
    }));
    if(this.busy)manageActions.querySelectorAll('button').forEach(b=>b.disabled=true);
    management.append(manageActions);
    card.append(actions,management);
    if(this.expanded.has(team.id))card.append(this.renderRuns(team));
    if(this.scheduleOpen.has(team.id))card.append(this.renderSchedule(team));
    return card;
  }
  renderRuns(team){
    const t=BridgeI18n.t;
    const box=this.node('div',undefined,'team-runs');
    const entry=this.runs.get(team.id);
    if(!entry||entry.loading){box.append(this.node('p',t('正在读取 Run…'),'muted'));return box;}
    if(entry.error){box.append(this.node('p',entry.error,'error'));return box;}
    if(!entry.rows.length){box.append(this.node('p',t('还没有 Run。'),'muted'));return box;}
    // 新的在上：RunsByTeam 按创建序返回，Run 多了最新的会沉到底部。
    for(const run of [...entry.rows].reverse()){
      const row=this.button('');
      row.className='team-run-row';
      row.append(this.runBadges(run));
      row.append(this.node('span',run.goal||run.id,'team-run-goal'));
      const progress=teamRunProgress(run);
      if(progress)row.append(this.node('small',progress.completed+'/'+progress.total,'team-run-progress muted'));
      const updated=teamTimeText(run.updatedAt);
      if(updated)row.append(this.node('small',updated,'muted'));
      if(run.stopReason)row.title=t(teamRunStatusLabel(run.status))+' · '+teamRunStopReasonText(run);
      if(run.nextAction&&run.nextAction.label)row.title=(row.title?row.title+'\n':'')+t_safe('下一步：')+t_safe(run.nextAction.label);
      row.onclick=()=>this.openRun&&this.openRun(team.id,run.id);
      box.append(row);
    }
    return box;
  }
  /* ---- 团队策略编辑（§11.7）----
     预算、并发、单 Run 任务上限、活跃 Run 上限、队列派发预算、排队消息上限与自动派发
     都可就地修改（原先只有预算可改，界面提示却让用户「调整」其余几项）。保存只提交
     有变化的字段：PATCH {policy:{...},version}，校验与版本冲突的中文错误由服务端透出。 */
  renderPolicyEdit(team){
    const t=BridgeI18n.t;
    const policy=team.policy||{},draft=this.policyDraft||{};
    const wrap=this.node('div',undefined,'team-policy-edit-wrap');
    for(const field of TEAM_POLICY_FIELDS){
      const row=this.node('label',undefined,'team-policy-edit');
      const input=document.createElement('input');
      input.type='number';input.min=String(field.min);input.step='1';
      input.value=draft[field.key]??'';
      input.oninput=()=>{draft[field.key]=input.value;};
      row.append(this.node('span',t(field.label)),input);
      wrap.append(row,this.node('p',t(field.note),'muted team-budget-note'));
    }
    const auto=this.node('label',undefined,'team-policy-edit');
    const autoInput=document.createElement('input');autoInput.type='checkbox';autoInput.checked=draft.autoDispatch===true;
    autoInput.onchange=()=>{draft.autoDispatch=autoInput.checked;};
    auto.append(autoInput,this.node('span',t('自动派发（关闭时主控提议的派发需逐条批准）')));
    wrap.append(auto);
    const save=this.button(t('保存策略'),async()=>{
      const changes={};
      for(const field of TEAM_POLICY_FIELDS){
        const value=Number(draft[field.key]);
        if(!Number.isInteger(value)||value<field.min){
          this.notice='';this.error=t(field.label)+t('需为不小于 ')+field.min+t(' 的整数。');
          this.render();
          return;
        }
        if(value!==policy[field.key])changes[field.key]=value;
      }
      if(draft.autoDispatch!==(policy.autoDispatch===true))changes.autoDispatch=draft.autoDispatch===true;
      if(!Object.keys(changes).length){this.policyEdit=null;this.render();return;}
      const result=await this.send('PATCH','/api/teams/'+encodeURIComponent(team.id),{policy:changes,version:team.version});
      if(result){this.policyEdit=null;await this.notify(t('团队策略已保存。'));}
    });
    const cancel=this.button(t('取消'),()=>{this.policyEdit=null;this.render();});
    const actions=this.node('div',undefined,'team-policy-edit');
    actions.append(save,cancel);
    wrap.append(actions);
    return wrap;
  }
  /* ---- 定时运行（§12 阶段四工作项 1 的配置入口）----
     GET /api/teams/:id/schedule 无配置 404（契约）→ 展示未配置态；已有配置
     展示摘要（启用/触发/nextDue/lastRun）+ lastRunId 直达 Run 页 + 编辑（复用
     runDialog 三段流的 schedule 模式）+ 启停快捷开关（PUT 全量模板，400 直出
     toast）。 */
  async loadSchedule(teamId){
    const entry={loading:true,error:'',cfg:null,busy:false,notice:''};
    this.schedules.set(teamId,entry);
    this.render();
    try{
      const result=await this.request('/api/teams/'+encodeURIComponent(teamId)+'/schedule');
      entry.cfg=(result&&result.schedule)||result||null;
    }catch(error){
      if(error.status===404)entry.cfg=null; // 未配置：契约里 GET 无配置即 404
      else entry.error=error.message;
    }finally{
      entry.loading=false;
      this.render();
    }
  }
  renderSchedule(team){
    const t=BridgeI18n.t;
    const box=this.node('div',undefined,'team-schedule');
    box.append(this.node('h4',t('定时运行')));
    const entry=this.schedules.get(team.id);
    if(!entry||entry.loading){box.append(this.node('p',t('正在读取定时配置…'),'muted'));return box;}
    if(entry.error){box.append(this.node('p',entry.error,'error'));return box;}
    const cfg=entry.cfg;
    if(!cfg||typeof cfg!=='object'){
      box.append(this.node('p',t('未配置定时运行；可按固定间隔或 cron 自动创建 Run。'),'muted'));
      const setup=this.button(t('配置定时运行'),()=>this.openScheduleEdit(team,null));
      setup.disabled=this.busy;
      box.append(setup);
      return box;
    }
    const bits=[cfg.enabled?t('启用中'):t('已停用')];
    if(cfg.intervalSecs)bits.push(t('每 ')+cfg.intervalSecs+t(' 秒'));
    else if(cfg.cron)bits.push(t('cron：')+cfg.cron);
    const next=teamTimeText(cfg.nextDue);
    if(next)bits.push(t('下次 ')+next);
    const last=teamTimeText(cfg.lastRunAt);
    if(last)bits.push(t('上次 ')+last);
    box.append(this.node('p',bits.join(' · '),'team-schedule-summary'));
    // 最近一次没有按计划触发的原因（创建失败、放弃触发点、团队忙跳过、自动停用）：原先只写日志。
    if(cfg.lastNotice){
      const at=teamTimeText(cfg.lastNoticeAt);
      box.append(this.node('p',(at?at+' · ':'')+cfg.lastNotice,'error team-schedule-notice'));
    }
    if(cfg.lastRunId){
      const lastBtn=this.button(t('上次 Run：')+cfg.lastRunId);
      lastBtn.className='task-dep-chip';
      lastBtn.onclick=()=>this.openRun&&this.openRun(team.id,cfg.lastRunId);
      box.append(lastBtn);
    }
    const actions=this.node('div',undefined,'team-actions');
    const edit=this.button(t('编辑'),()=>this.openScheduleEdit(team,cfg));
    const toggle=this.button(cfg.enabled?t('停用'):t('启用'),()=>this.toggleSchedule(team,cfg));
    toggle.disabled=entry.busy||this.busy;
    actions.append(edit,toggle);
    box.append(actions);
    if(entry.notice){box.append(this.node('p',entry.notice,'team-notice'));entry.notice='';}
    return box;
  }
  /* 快捷启停：PUT 全量模板（enabled 翻转，其余原样带回）；契约要求 PUT 校验
     全字段，400（间隔/cron/goal 等）直接 toast + 卡内提示。 */
  async toggleSchedule(team,cfg){
    const t=BridgeI18n.t;
    const entry=this.schedules.get(team.id);
    if(!entry||entry.busy)return;
    entry.busy=true;this.render();
    const body={enabled:cfg.enabled!==true,goal:cfg.goal,mode:cfg.mode,requestId:teamUUID()};
    if(cfg.intervalSecs)body.intervalSecs=cfg.intervalSecs;
    if(cfg.cron)body.cron=cfg.cron;
    if(cfg.collectPolicy)body.collectPolicy=cfg.collectPolicy;
    if(Array.isArray(cfg.verifyCommand)&&cfg.verifyCommand.length)body.verifyCommand=cfg.verifyCommand;
    if(Array.isArray(cfg.plan))body.plan=cfg.plan;
    try{
      const result=await this.request('/api/teams/'+encodeURIComponent(team.id)+'/schedule',{method:'PUT',body});
      entry.cfg=(result&&result.schedule)||result;
      entry.notice=t('定时配置已更新。');
    }catch(error){
      if(typeof toast==='function')toast(error.message); // app.js 全局（运行时可用）
      entry.notice=error.message;
    }finally{
      entry.busy=false;
      this.render();
    }
  }
  /* 模板编辑：复用 runDialog 三段流（edit→preview→PUT）的 schedule 模式，
     从 GET 快照预填 goal/mode/collect/plan/verifyCommand 与触发字段。 */
  openScheduleEdit(team,cfg){
    const schedule={
      enabled:cfg?cfg.enabled===true:true,
      kind:cfg&&cfg.cron&&!cfg.intervalSecs?'cron':'interval',
      interval:cfg&&cfg.intervalSecs?String(cfg.intervalSecs):'',
      cron:cfg&&cfg.cron?String(cfg.cron):'',
    };
    const mode=['single','pipeline','broadcast'].includes(cfg&&cfg.mode)?cfg.mode:'single';
    const tasks=mode==='single'?[]:(cfg&&Array.isArray(cfg.plan)?cfg.plan:[]).map(row=>({
      id:row.id||'',memberId:row.memberId||'',memberIds:new Set(row.memberIds||[]),
      deps:new Set(row.dependsOn||[]),prompt:row.prompt||'',writeLock:row.writeLock||'none',
      workspaceMode:row.workspaceMode||'',workspaceId:row.workspaceId||'',
    }));
    const teamId=team.id;
    teamRunDialogHost.open({
      team,schedule,
      goal:(cfg&&cfg.goal)||'',mode,collect:(cfg&&cfg.collectPolicy)||'all',tasks,
      verifyText:cfg&&Array.isArray(cfg.verifyCommand)?cfg.verifyCommand.join(' '):'',
      submit:payload=>this.request('/api/teams/'+encodeURIComponent(teamId)+'/schedule',{method:'PUT',body:payload}),
      onSuccess:()=>{this.loadSchedule(teamId);this.notify(t_safe('定时配置已保存。'));},
    });
  }
  // 团队成员与新建聊天一致：选择项目空间和 Agent，由网关创建专用会话。
  async loadProjects(){
    if(this.projects||this._projectsLoading)return;
    this._projectsLoading=true;
    try{
      const result=await this.request('/api/projects');
      this.projects=(result.projects||[]).filter(row=>row.cwd);
      this.agents=(result.agents||[]).filter(row=>row.kind&&(row.kind!=='codex'||result.codexTeamMemberSupported));
    }catch(error){this.projects=[];this.agents=[];if(this.create)this.create.error=error.message;}
    finally{
      this._projectsLoading=false;
      if(this.create)this.render();
    }
  }
  projectLabel(row){return (row.name||row.cwd)+' · '+row.cwd;}
  renderCreateForm(){
    const t=BridgeI18n.t,create=this.create,projects=this.projects,agents=this.agents;
    const roleHelp={lead:t('接收团队目标，协调任务并汇总结果。'),member:t('接收分派的任务，在项目空间中执行。'),reviewer:t('检查其他成员的结果并给出评审意见。')};
    const form=this.node('form',undefined,'team-create');
    form.append(this.node('h3',t('新建团队')));
    form.append(this.node('p',t('无需先创建对话。团队共用一个项目空间；为每位成员选择执行 Agent，网关会自动创建专用会话。'),'muted team-create-intro'));
    const nameLabel=this.node('label');
    nameLabel.append(this.node('span',t('团队名称')));
    const nameInput=document.createElement('input');
    nameInput.value=create.name;nameInput.maxLength=120;nameInput.placeholder=t('例如：App 开发团队');
    nameInput.oninput=()=>{create.name=nameInput.value;};
    nameLabel.append(nameInput);
    form.append(nameLabel);
    const projectLabel=this.node('label',undefined,'team-project-field');
    projectLabel.append(this.node('span',t('项目空间')));
    const projectSelect=document.createElement('select');
    if(!projects){
      projectSelect.disabled=true;projectSelect.append(new Option(t('正在读取项目空间…'),''));
    }else if(!projects.length){
      projectSelect.disabled=true;projectSelect.append(new Option(t('没有可用的项目空间'),''));
    }else{
      projectSelect.append(new Option(t('请选择项目空间…'),''));
      for(const project of projects)projectSelect.append(new Option(this.projectLabel(project),project.key));
      projectSelect.value=create.project||'';
    }
    projectSelect.onchange=()=>{create.project=projectSelect.value;this.render();};
    projectLabel.append(projectSelect);form.append(projectLabel);
    const selectedProject=projects?.find(project=>project.key===create.project);
    if(selectedProject)form.append(this.node('p',selectedProject.cwd,'muted team-project-path'));
    const autoLabel=this.node('label',undefined,'notification-option');
    const autoInput=document.createElement('input');autoInput.type='checkbox';autoInput.checked=create.autoDispatch===true;
    autoInput.onchange=()=>{create.autoDispatch=autoInput.checked;};
    autoLabel.append(autoInput,this.node('span',t('允许负责人自动派发任务')));form.append(autoLabel);
    const memberHeading=this.node('div',undefined,'team-create-section-title');
    memberHeading.append(this.node('strong',t('团队成员')));
    memberHeading.append(this.node('span',t('至少一位负责人；可继续添加成员或评审。'),'muted'));
    form.append(memberHeading);
    const rowsBox=this.node('div',undefined,'team-member-rows');
    for(const [index,row] of create.members.entries()){
      const box=this.node('section',undefined,'member-row');
      const head=this.node('div',undefined,'member-row-title');
      head.append(this.node('strong',t('成员 ')+(index+1)+' · '+t(TEAM_ROLE_LABELS[row.role]||row.role)));
      if(create.members.length>1){
        const remove=this.button(t('移除'),()=>{create.members.splice(index,1);this.render();});
        remove.className='plain member-remove';head.append(remove);
      }
      box.append(head);
      const agentLabel=this.node('label');
      agentLabel.append(this.node('span',t('执行 Agent')));
      const agentSelect=document.createElement('select');
      const roleAgents=agents.filter(agent=>agent.kind!=='codex'||row.role==='member');
      if(!projects){agentSelect.disabled=true;agentSelect.append(new Option(t('正在读取 Agent…'),''));}
      else if(!roleAgents.length){agentSelect.disabled=true;agentSelect.append(new Option(t('没有可用的 ACP Agent'),''));}
      else{
        if(!roleAgents.some(agent=>agent.kind===row.agent))row.agent='';
        if(roleAgents.length===1&&!row.agent)row.agent=roleAgents[0].kind;
        if(roleAgents.length>1)agentSelect.append(new Option(t('请选择 Agent…'),''));
        for(const agent of roleAgents)agentSelect.append(new Option(agent.label||agent.kind,agent.kind));
        agentSelect.value=row.agent||'';
      }
      agentSelect.onchange=()=>{row.agent=agentSelect.value;};
      agentLabel.append(agentSelect);box.append(agentLabel);
      const roleLabel=this.node('label');
      roleLabel.append(this.node('span',t('角色')));
      const roleSelect=document.createElement('select');
      for(const [value,label] of Object.entries(TEAM_ROLE_LABELS))roleSelect.append(new Option(t(label),value));
      roleSelect.value=row.role;
      roleSelect.onchange=()=>{row.role=roleSelect.value;this.render();};
      roleLabel.append(roleSelect);box.append(roleLabel);
      box.append(this.node('p',roleHelp[row.role],'muted member-role-help'));
      rowsBox.append(box);
    }
    form.append(rowsBox);
    if(create.error)form.append(this.node('p',create.error,'error'));
    const actions=this.node('div',undefined,'team-create-actions');
    const add=this.button(t('＋ 添加成员'),()=>{
      create.members.push({agent:agents.length===1?agents[0].kind:'',role:'member'});
      this.render();
    });
    add.className='team-add-member';
    const submit=document.createElement('button');
    submit.type='submit';submit.className='primary';submit.textContent=this.busy?t('正在创建…'):t('创建团队');
    submit.disabled=this.busy||!projects||!projects.length||!agents.length;
    actions.append(add,submit);form.append(actions);
    form.onsubmit=async event=>{
      event.preventDefault();
      if(this.busy)return;
      create.error='';
      const name=create.name.trim();
      if(!name){create.error=t('请填写团队名称。');this.render();return;}
      if(!create.project){create.error=t('请选择团队的项目空间。');this.render();return;}
      const members=[];
      for(const [i,item] of create.members.entries()){
        if(!item.agent){create.error=t('请为每位成员选择执行 Agent。');this.render();return;}
        const member={id:'member-'+(i+1),project:create.project,agent:item.agent,role:item.role};
        members.push(member);
      }
      const lead=members.find(m=>m.role==='lead')||members.find(m=>m.agent!=='codex');
      if(!lead){create.error=t('至少一位负责人；可继续添加成员或评审。');this.render();return;}
      const payload={name,project:create.project,members,leadId:lead.id,policy:{autoDispatch:create.autoDispatch===true}},fingerprint=JSON.stringify(payload);
      if(create.attempt!==fingerprint){create.requestId=teamUUID();create.attempt=fingerprint;}
      payload.id=create.requestId;
      const team=await this.send('POST','/api/teams',payload);
      if(team){
        this.create=null;
        await this.notify(team.duplicate?t('团队已存在（内容一致），未重复创建。'):t('团队已创建。'));
        this.openChat&&this.openChat(team);
      }
    };
    return form;
  }
  /* Run 创建入口：三段流对话框（edit→preview→提交）由模块级 teamRunDialogHost
     承载（修订 Run 复用同一宿主，见 TeamRunScreen.openAmend）；提交端点与成功
     回调随 state 注入，宿主不感知调用方。 */
  openRunCreate(team){
    teamRunDialogHost.open({
      team,
      goal:'',mode:'single',collect:'all',
      tasks:[{id:'t1',memberId:'',memberIds:new Set(),deps:new Set(),prompt:'',writeLock:'none'}],
      submit:payload=>this.request('/api/teams/'+encodeURIComponent(team.id)+'/runs',{method:'POST',body:payload}),
      onSuccess:run=>{this.openRun&&this.openRun(team.id,run.id);this.loadRuns(team.id);globalThis.BridgeFeedback?.ok('Run 已创建');},
    });
  }
}

const TEAM_GRAPH_NODE_WIDTH=208;
// Dagre 只计算布局；节点仍由 TeamRunScreen 渲染成可交互 DOM，连线由 SVG 绘制。
// 布局库未加载时返回 null，调用方回退到原有的分层列表，不阻塞 Run 详情。
function teamGraphLayout(nodes,direction='LR',heightFor=()=>76,verticalNodeWidth=180){
  const dagre=globalThis.dagre;
  if(!dagre?.graphlib?.Graph||!Array.isArray(nodes)||!nodes.length)return null;
  const vertical=direction==='TB',nodeWidth=vertical?verticalNodeWidth:TEAM_GRAPH_NODE_WIDTH;
  const graph=new dagre.graphlib.Graph().setGraph({
    rankdir:direction,nodesep:vertical?12:26,ranksep:vertical?36:44,
    marginx:vertical?8:16,marginy:16,
  }).setDefaultEdgeLabel(()=>({}));
  const ids=new Set(nodes.map(node=>node.id));
  for(const node of nodes)graph.setNode(node.id,{width:nodeWidth,height:Math.max(64,heightFor(node))});
  for(const node of nodes)for(const dep of node.dependsOn||[])if(ids.has(dep))graph.setEdge(dep,node.id);
  dagre.layout(graph);
  const positioned={};
  for(const node of nodes){
    const value=graph.node(node.id);
    positioned[node.id]={x:value.x,y:value.y,width:value.width,height:value.height};
  }
  return{
    width:graph.graph().width,height:graph.graph().height,nodes:positioned,
    edges:graph.edges().map(edge=>({from:edge.v,to:edge.w,points:graph.edge(edge).points||[]})),
  };
}

function teamGraphNodeHeight(node,expandedMemberCount=0){
  return 104+(node.resultHead?48:0)+(expandedMemberCount?expandedMemberCount*22+12:0);
}

function appendTeamGraphNodeContent(card,node,{title,status,memberLabels=[],expandedMemberLabels=[]}){
  const t=BridgeI18n.t,create=(tag,text,cls)=>{const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;};
  const head=create('div',undefined,'team-graph-node-head');
  head.append(create('strong',title));
  if(typeof node.runCount==='number'&&node.runCount>1)head.append(create('span','×'+node.runCount,'team-graph-runs'));
  card.append(head);
  const meta=create('div',undefined,'team-graph-node-meta'),chips=create('div',undefined,'team-graph-kinds');
  for(const label of memberLabels.filter(Boolean))chips.append(create('span',label,'team-graph-kind'));
  meta.append(chips,teamStatusBadge(status,TEAM_TASK_STATUS_LABELS));card.append(meta);
  if(node.resultHead){
    card.append(create('p',node.resultHead,'task-instructions'));
    if(node.truncated)card.append(create('span',t('已截断'),'team-truncated'));
  }
  if(expandedMemberLabels.length){
    const list=create('div',undefined,'team-graph-members');
    for(const label of expandedMemberLabels)list.append(create('span',label,'team-graph-member'));
    card.append(list);
  }
  return card;
}

class TeamRunScreen{
  constructor({root,request,openChat,onUnauthorized,onNavigateAway}){
    Object.assign(this,{root,request,openChat,onUnauthorized,onNavigateAway});
    this.teamId=null;this.runId=null;this.team=null;this.detail=null;this.meta=null;
    this.swarmDrafts=new Map();
    this.epoch='';this.lastSeq=-1;this.generation=0;this.refetchRequest=0;
    this.stopFn=null;this.refetchTimer=null;this.actionError='';
    this.actionBusy=false;     // Run 控制按钮的请求中状态（防连点重复 POST）
    this.refetchError='';      // 补读重试耗尽后的就地告警
    this.terminalSynced=false; // 终态后的整页补读只做一次
    this.refetchFailures=0;    // 补读失败的有限重试计数
    this.reconnecting=false;   // 断线 chip：由 'reconnecting' 置位、成功帧自清
    this._lastMetaJSON='';     // 空帧守卫的 meta 内容比较基准
    this.taskDiffs=new Map();  // taskId -> {loading,error,data}：diff 拉取缓存（帧重渲染不丢展开态）
    this.diffOpen=new Set();   // 已展开「查看改动」的 taskId
    this.actionNotice='';      // 动作成功提示（转发等），随下一次动作/打开清空
    this.questionState=new Map(); // questionId -> {busy,error,draft}：decision 卡本地态（帧重渲染不丢已填内容与错误）
    this.taskCleanup=new Map();   // taskId -> {busy,error,done}：工作区清理的就地反馈（错误照 forwardDialog 内联风格）
    this.taskActionKeys=new Map();// taskId -> actionKey：派生任务落地凭据（task_planned 载荷；Run detail 的任务对象不携带该字段）
    this.stats=null;         // /stats 快照：{loading,error,data}（进页拉一次+手动刷新）
    this.graph=null;         // /graph 快照：{loading,error,data}（404/空回退平铺任务列表）
    this.graphOpen=new Set(); // 阶段图聚合节点展开的 node id（帧重渲染不丢展开态）
    this.stalled=null;       // run_stalled 事件载荷 {sinceMs,lastCompletedTaskId,reasonCode,taskId,memberId}：任一 task_* 事件即清
    this._forwardDialog=null;
  }
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  button(text,fn){const n=this.node('button',text);n.type='button';n.onclick=fn;return n;}
  runBadge(status){return teamStatusBadge(status,TEAM_RUN_STATUS_LABELS);}
  taskBadge(status){return teamStatusBadge(status,TEAM_TASK_STATUS_LABELS);}
  teamMember(memberId){
    if(!this.team)return null;
    return (this.team.members||[]).find(m=>m.id===memberId)||null;
  }
  runUrl(action){return '/api/teams/'+encodeURIComponent(this.teamId)+'/runs/'+encodeURIComponent(this.runId)+(action?'/'+action:'');}
  async openRun(teamId,runId){
    this.close();
    const generation=++this.generation;
    this.teamId=teamId;this.runId=runId;
    this.team=null;this.detail=null;this.meta=null;this.actionError='';this.actionNotice='';
    this.actionBusy=false;this.refetchError='';
    this.epoch='';this.lastSeq=-1;this._lastMetaJSON='';
    this.terminalSynced=false;this.refetchFailures=0;
    this.reconnecting=false;this.taskDiffs.clear();this.diffOpen.clear();
    this.questionState.clear();this.taskCleanup.clear();this.taskActionKeys.clear();
    this.stats=null;this.graph=null;this.graphOpen.clear();this.stalled=null;
    this.root.replaceChildren();
    const loading=this.node('div',undefined,'team-run-body');
    loading.append(this.node('p',BridgeI18n.t('正在读取 Run…'),'muted'));
    this.root.append(loading);
    try{
      // 团队信息用于成员名/会话映射；读取失败不阻塞 Run 展示。
      const [team,detail]=await Promise.all([
        this.request('/api/teams/'+encodeURIComponent(teamId)).catch(()=>null),
        this.request('/api/teams/'+encodeURIComponent(teamId)+'/runs/'+encodeURIComponent(runId)),
      ]);
      if(generation!==this.generation)return;
      this.team=team;this.detail=detail;
      this.render();
      this.subscribe();
      // 阶段四补充视图：图/统计各拉一次（generation 守卫内防串台）；404（旧
      // 网关无该端点）时静默回退——图缺省即平铺任务列表，统计缺省不显示区块。
      this.loadGraph();
      this.loadStats();
    }catch(error){
      if(generation!==this.generation)return;
      this.root.replaceChildren();
      const body=this.node('div',undefined,'team-run-body');
      body.append(this.node('p',error.message,'error'));
      const back=this.button(BridgeI18n.t('返回'),()=>this.leave());back.className='plain';
      body.append(back);
      this.root.append(body);
    }
  }
  subscribe(){
    if(this.stopFn)this.stopFn();
    const generation=this.generation;
    this.stopFn=BridgeTransport.subscribe(
      action=>'/api/teams/'+encodeURIComponent(this.teamId)+'/runs/'+encodeURIComponent(this.runId)+'/'+action,
      {
        onChanges:page=>{if(generation===this.generation)this.applyFrame(page);},
        onReset:page=>{if(generation===this.generation)this.applyFrame(page);},
        onStatus:text=>{
          if(generation!==this.generation)return;
          if(text==='unauthorized'){this.close();this.onUnauthorized&&this.onUnauthorized();return;}
          // transport 只有 reconnecting/unauthorized 两态、无「已恢复」信号
          // （transport.js retry() 每次重试发 reconnecting）；置位断线 chip，
          // 恢复由 applyFrame 入口按「成功帧到达」自清。
          if(text==='reconnecting'&&!this.reconnecting){this.reconnecting=true;this.render();}
        },
        cursor:()=>({after:this.lastSeq,epoch:this.epoch}),
      });
  }
  /* 事件载荷是有限摘要（§10.3）。服务端事件行契约（model.go eventToObject）：
     顶层只有 id/runId/type/source/payload/idempotencyKey?/sequence/createdAt，
     任务 id 在 payload.taskId、游标在 sequence——就地更新任务卡按事件类型
     推导状态，随后补一次完整 RunDetail 读取兜底细节；reset 帧直接全量重读。
     run 级事件（task_forwarded、run_verify、workspace_bound 等无 taskId 事件）
     无 taskId，在 applyEvent 早退后由 400ms 兜底补读整页刷新，不重建任务卡。
     空帧（轮询传输的超时返回、SSE 心跳后的空增量）不重渲染。 */
  applyFrame(page){
    if(!this.detail||!page||typeof page!=='object')return;
    // 成功帧到达即代表通道恢复：在此自清断线 chip（无独立「已恢复」信号）。
    const wasReconnecting=this.reconnecting;
    this.reconnecting=false;
    const frameEpoch=typeof page.epoch==='string'?page.epoch:'';
    // epoch 换代（journal 重建/Run 删除重建）后序号口径重置：无条件采用帧内
    // sequence。只升不降守卫仅在同 epoch 下防回退；换代时若沿用旧高 lastSeq，
    // 新纪元的小序号会被判「落后」，每轮收 reset→scheduleRefetch(0) 风暴。
    const epochChanged=frameEpoch!==''&&this.epoch!==''&&frameEpoch!==this.epoch;
    if(page.reset){
      // 游标/epoch 失效后的整页重置：采用新游标并全量重读 RunDetail。
      if(frameEpoch)this.epoch=frameEpoch;
      if(typeof page.sequence==='number'&&(epochChanged||page.sequence>this.lastSeq))this.lastSeq=page.sequence;
      this.scheduleRefetch(0);
      return;
    }
    const beforeEpoch=this.epoch,beforeSeq=this.lastSeq;
    if(frameEpoch)this.epoch=frameEpoch;
    const rows=Array.isArray(page.rows)?page.rows:[];
    for(const event of rows){
      if(event&&typeof event.sequence==='number'&&(epochChanged||event.sequence>this.lastSeq))this.lastSeq=event.sequence;
      // stall 提示条（§6.3）：run_stalled 到达置位；任何 task_* 事件都代表编排
      // 仍在推进，即撤下。重开 Run 页经 after=-1 回放历史事件会自然恢复该态。
      if(event&&event.type==='run_stalled'){
        const stallPayload=event.payload&&typeof event.payload==='object'?event.payload:{};
        this.stalled={
          sinceMs:typeof stallPayload.sinceMs==='number'?stallPayload.sinceMs:null,
          lastCompletedTaskId:typeof stallPayload.lastCompletedTaskId==='string'?stallPayload.lastCompletedTaskId:'',
          reasonCode:typeof stallPayload.reasonCode==='string'?stallPayload.reasonCode:'',
          taskId:typeof stallPayload.taskId==='string'?stallPayload.taskId:'',
          memberId:typeof stallPayload.memberId==='string'?stallPayload.memberId:'',
        };
      }else if(event&&typeof event.type==='string'&&event.type.indexOf('task_')===0){
        this.stalled=null;
      }
      this.applyEvent(event);
    }
    if(typeof page.sequence==='number'&&(epochChanged||page.sequence>this.lastSeq))this.lastSeq=page.sequence;
    const meta=page.meta;
    let metaChanged=false;
    if(meta&&typeof meta==='object'){
      const serialized=JSON.stringify(meta);
      metaChanged=serialized!==this._lastMetaJSON;
      this._lastMetaJSON=serialized;
      this.meta=meta;
      if(meta.status)this.detail.status=meta.status;
      if(meta.stopReason!==undefined)this.detail.stopReason=meta.stopReason||'';
      if(meta.workspace)this.detail.workspace=meta.workspace;
    }
    // 变更检测守卫：epoch 未变、游标未前进、无事件行且 meta 内容未变的空帧直接
    // 跳过——无条件全量重渲染会在轮询传输（隧道主机）下每 ~200ms 重建 DOM、把
    // 滚动位置重置回顶部，终态 Run 还会每帧触发一次全量 RunDetail 重读。
    // 阶段二 meta 新增 mode/verify 等字段：只看游标不动会把 meta 变化静默丢弃
    // （如 verifying true→false 的闸门完成瞬间），故 meta 按序列化内容比较。
    if(beforeEpoch===this.epoch&&this.lastSeq===beforeSeq&&!rows.length&&!metaChanged){
      if(wasReconnecting)this.render();
      return;
    }
    this.render();
    // meta 只带未决问题计数（无文本，§5.4）：与本地 detail 的 open 数不一致说明
    // 快照落后于 meta（事件行被环形缓冲裁掉等），补一次整页读校准——问题的
    // 权威展示源是 detail.pendingQuestions，不进 meta。
    if(typeof this.meta?.pendingQuestions==='number'){
      const openNow=(this.detail.pendingQuestions||[]).filter(question=>(question.status||'open')==='open').length;
      if(this.meta.pendingQuestions!==openNow)this.scheduleRefetch(400);
    }
    const status=this.meta?.status||this.detail.status;
    if(TEAM_TERMINAL_RUN_STATUSES.has(status)){
      // 只在转入终态后补读一次完整 RunDetail；后续空帧不再重读。
      if(!this.terminalSynced){this.terminalSynced=true;this.scheduleRefetch(0);}
      else if(rows.some(event=>event?.type==='goal_reviewed'||event?.type==='swarm_updated'))this.scheduleRefetch(0);
    }else{
      this.terminalSynced=false;
      if(rows.length)this.scheduleRefetch(400);
    }
  }
  applyEvent(event){
    if(!event||!this.detail)return;
    const payload=event.payload&&typeof event.payload==='object'?event.payload:{};
    // 契约：taskId 只在 payload 内（runner/dispatcher 的事件构造），顶层从未出现。
    const taskID=typeof payload.taskId==='string'?payload.taskId:'';
    // 派生任务落地凭据（§12 阶段三执行流）：task_planned 载荷携带 actionKey，而
    // Run detail 的任务对象不外发该字段——先于下方「未知任务早退」记账内存映射
    // taskId→actionKey，供 executed 动作卡的「派生任务」跳转；页面打开时
    // after=-1 的全量事件行（环形缓冲近 500 条）回放会补齐，被裁剪的旧历史
    // 无链接、只显示徽标。task_forwarded 虽也载 actionKey 但是 run 级事件
    // （无 taskId），无法进此映射。
    if(event.type==='task_planned'&&taskID&&typeof payload.actionKey==='string'&&payload.actionKey){
      this.taskActionKeys.set(taskID,payload.actionKey);
    }
    if(!taskID)return;
    const tasks=this.detail.tasks||(this.detail.tasks=[]);
    const task=tasks.find(x=>x.id===taskID);
    if(!task)return; // 计划外/未知任务：交给整页重读兜底
    let status=TEAM_EVENT_TASK_STATUS[event.type];
    if(event.type==='task_stopped'){
      const reason=payload.stopReason;
      const legacyCancelled=reason==='用户取消运行'||reason==='队列消息已被取消'||reason==='superseded_by_first_success';
      status=payload.status==='cancelled'||payload.status!=='stopped'&&legacyCancelled?'cancelled':'stopped';
    }
    if(status)task.status=status;
    if(payload.submissionId)task.submissionId=payload.submissionId;
    // 阶段二 payload 增量：停靠分类（错误策略表）与 worktree 基线（diff 入口）。
    if(payload.outcome!==undefined)task.outcome=payload.outcome||'';
    if(payload.baseRevision!==undefined)task.baseRevision=payload.baseRevision||'';
    if(payload.error!==undefined)task.error=payload.error||'';
    if(payload.stopReason!==undefined)task.stopReason=payload.stopReason||'';
    if(event.type==='task_completed'||event.type==='task_cache_hit'){
      task.result={sessionId:payload.sessionId,turnId:payload.turnId,
        result:payload.result,resultChars:payload.resultChars,truncated:payload.truncated};
      // amend 缓存命中（§6.4.1）：任务携带父 Run 结果直接完成，cachedFrom 指向
      // 父任务；就地补标记供任务卡显示，400ms 兜底整页补读后以 detail 为准。
      if(event.type==='task_cache_hit'&&payload.parentTaskId)task.cachedFrom=payload.parentTaskId;
    }
  }
  scheduleRefetch(delay){
    clearTimeout(this.refetchTimer);
    this.refetchTimer=setTimeout(()=>this.refetch(),delay);
  }
  async refetch(){
    const generation=this.generation,request=++this.refetchRequest;
    const epoch=this.epoch,sequence=this.lastSeq,metaJSON=this._lastMetaJSON;
    if(!this.teamId||!this.runId)return;
    try{
      const detail=await this.request(this.runUrl(''));
      if(generation!==this.generation)return;
      if(request!==this.refetchRequest)return;
      if(epoch!==this.epoch||sequence!==this.lastSeq||metaJSON!==this._lastMetaJSON){this.scheduleRefetch(0);return;}
      this.detail=detail;
      this.refetchFailures=0;this.refetchError='';
      // 拿到权威快照后解除 decision 卡的 busy：已作答的问题转灰态；仍 open 的
      // 可重新作答（答案只允许消费一次，重复提交由服务端 409 拦截后整页补读）。
      for(const entry of this.questionState.values())entry.busy=false;
      this.render();
    }catch{
      // 连接问题交给 transport 重连；此处有限重试，避免终态帧后的唯一一次
      // 补读失败把任务卡永远留在旧状态。
      if(generation!==this.generation||request!==this.refetchRequest||!this.stopFn)return;
      if(++this.refetchFailures<=5){this.scheduleRefetch(1000);return;}
      // 重试耗尽：解除决策卡 busy 并就地报错，否则按钮会永久变灰且用户不知情。
      for(const entry of this.questionState.values())entry.busy=false;
      this.refetchError=BridgeI18n.t('同步 Run 状态失败，请刷新页面后重试');
      this.render();
    }
  }
  /* ---- 阶段图（§11.3，GET runUrl(graph)）----
     节点卡：状态徽标（单任务节点——非聚合且 runCount===1——用 detail 实时
     状态覆盖服务端快照；修复链聚合节点 runCount>1 时以服务端归并状态为准，
     本地 detail 只含根任务本人的陈旧终态，覆盖会误显；动作派生任务各自成
     节点）、成员 agentKind 徽标、
     runCount「×N」（循环阶段只显示一个稳定节点+运行次数）、依赖以文本表达；
     broadcast/autoPlan 聚合节点（memberIds>1）点击展开成员小列表，普通节点
     点击 scrollIntoView 高亮对应任务卡（revealTask）。 */
  loadGraph(){
    const generation=this.generation;
    this.graph={loading:true};
    this.request(this.runUrl('graph')).then(data=>{
      if(generation!==this.generation)return;
      this.graph={loading:false,data};
      this.render();
    }).catch(error=>{
      if(generation!==this.generation)return;
      // 404=旧快照/旧网关无图数据：静默回退平铺任务列表；其余错误小字提示。
      this.graph={loading:false,error:error.status===404?null:error.message};
      if(this.graph.error)this.render();
    });
  }
  /* ---- 统计（GET runUrl(stats)）----
     总耗时/每任务耗时条（相对最长任务的比例）/预算 used/ceiling；coverage=none
     明示旧版本数据无耗时记录；tokens 恒 null，固定文案「按任务归因暂不支持」。 */
  loadStats(){
    const generation=this.generation;
    this.stats={loading:true};
    this.render();
    this.request(this.runUrl('stats')).then(data=>{
      if(generation!==this.generation)return;
      this.stats={loading:false,data};
      this.render();
    }).catch(error=>{
      if(generation!==this.generation)return;
      // 404=旧网关无 stats 端点：整块隐藏（progressive）；其余错误就地提示。
      this.stats=error.status===404?null:{loading:false,error:error.message};
      this.render();
    });
  }
  renderStats(){
    const t=BridgeI18n.t;
    const box=this.node('section',undefined,'team-stats');
    const head=this.node('div',undefined,'team-stats-head');
    head.append(this.node('h3',t('统计')));
    const refresh=this.button(t('刷新'),()=>this.loadStats());
    refresh.disabled=this.stats.loading;
    head.append(refresh);
    box.append(head);
    if(this.stats.loading){box.append(this.node('p',t('正在读取统计…'),'muted'));return box;}
    if(this.stats.error){box.append(this.node('p',this.stats.error,'error'));return box;}
    const data=this.stats.data&&typeof this.stats.data==='object'?this.stats.data:{};
    if(data.coverage==='none'){
      box.append(this.node('p',t('旧版本数据无耗时记录。'),'muted'));
    }else{
      const bits=[];
      if(typeof data.runElapsedMs==='number')bits.push(t('总耗时 ')+teamDurationText(data.runElapsedMs));
      if(typeof data.dispatchCount==='number')bits.push(t('派发 ')+data.dispatchCount+t(' 次'));
      if(bits.length)box.append(this.node('p',bits.join(' · '),'muted'));
      const rows=Array.isArray(data.tasks)?data.tasks:[];
      if(rows.length){
        const grid=this.node('div',undefined,'team-stats-tasks');
        const max=Math.max(0,...rows.map(row=>typeof row.elapsedMs==='number'?row.elapsedMs:0));
        for(const row of rows){
          const line=this.node('div',undefined,'team-stat-row');
          const label=this.node('span',undefined,'team-stat-label');
          label.append(document.createTextNode(row.taskId||''));
          if(typeof row.attempt==='number'&&row.attempt>1)label.append(document.createTextNode(' · ×'+row.attempt));
          const bar=this.node('div',undefined,'team-stat-bar');
          const fill=this.node('i');
          if(typeof row.elapsedMs==='number'&&max>0)fill.style.width=Math.max(2,Math.round(row.elapsedMs/max*100))+'%';
          bar.append(fill);
          line.append(label,bar,this.node('span',teamDurationText(row.elapsedMs)||'—','team-stat-value'));
          grid.append(line);
        }
        box.append(grid);
      }
    }
    const collaboration=data.collaboration;
    if(collaboration&&typeof collaboration==='object'){
      const bits=[collaboration.singleDelivery?t('单助手端到端闭环'):t('多成员协作')];
      if(typeof collaboration.forwardCount==='number')bits.push(t('转交 ')+collaboration.forwardCount+t(' 次'));
      if(typeof collaboration.failureTriageCount==='number')bits.push(t('失败分诊 ')+collaboration.failureTriageCount+t(' 次'));
      if(typeof collaboration.contextTruncationCount==='number')bits.push(t('上下文截断 ')+collaboration.contextTruncationCount+t(' 次'));
      box.append(this.node('p',bits.join(' · '),'muted'));
    }
    const budget=data.budget;
    if(budget&&typeof budget==='object'){
      const line=this.node('p',undefined,'muted');
      const used=typeof budget.used==='number'?budget.used:0;
      if(typeof budget.ceiling==='number'&&budget.ceiling>0){
        line.append(document.createTextNode(t('预算：')+used+'/'+budget.ceiling));
      }else{
        line.append(document.createTextNode(t('预算：只统计，已用 ')+used+t(' 次')));
      }
      if(budget.exhausted)line.append(this.node('span',t('预算已用尽'),'team-truncated'));
      box.append(line);
    }
    box.append(this.node('p',t('Token 按任务归因暂不支持。'),'muted'));
    return box;
  }
  renderCollaboration(){
    const data=this.detail&&this.detail.collaboration;
    if(!data||data.schemaVersion!==1)return null;
    const t=BridgeI18n.t,box=this.node('details',undefined,'team-collaboration');
    const pattern=t(TEAM_COLLABORATION_PATTERN_LABELS[data.pattern]||data.pattern||'');
    const revision=typeof data.revision==='number'?' · r'+data.revision:'';
    const summary=this.node('summary',t('协作协议')+' · '+pattern+revision);
    box.append(summary);
    const patternNote=data.patternSource==='lead-declared'?t('Lead 声明的模式；实际依赖仍由 DAG 决定'):t('只读投影，不参与调度');
    box.append(this.node('p',patternNote,'muted'));
    const participants=[data.orchestrator,...(Array.isArray(data.members)?data.members:[])].filter(member=>member&&member.memberId);
    const names=new Map(participants.map(member=>[member.memberId,member.name||member.memberId]));
    const relations=ids=>(Array.isArray(ids)?ids:[]).map(id=>names.get(id)||id).join(t('、'))||t('无');
    const list=this.node('div',undefined,'team-collaboration-members');
    for(const member of participants){
      const row=this.node('section',undefined,'team-collaboration-member');
      const head=this.node('div',undefined,'team-collaboration-member-head');
      head.append(this.node('strong',member.name||member.memberId));
      head.append(this.node('span',t(TEAM_ROLE_LABELS[member.role]||member.role||'member'),'team-member'));
      row.append(head);
      row.append(this.node('p',t('接收自')+t('：')+relations(member.receiveFrom),'muted'));
      row.append(this.node('p',t('汇报给')+t('：')+relations(member.reportTo),'muted'));
      list.append(row);
    }
    if(!participants.length)list.append(this.node('p',t('当前 Run 还没有实际参与成员。'),'muted'));
    box.append(list);
    const source=this.node('details',undefined,'team-collaboration-source');
    source.append(this.node('summary',t('协议原文')));
    source.append(this.node('pre',String(data.rawMarkdown||'')));
    box.append(source);
    return box;
  }
  renderGraph(){
    if(!this.graph||this.graph.loading||this.graph.error||!this.graph.data)return null;
    const nodes=Array.isArray(this.graph.data.nodes)?this.graph.data.nodes.filter(node=>node&&typeof node.id==='string'):[];
    if(!nodes.length)return null;
    const t=BridgeI18n.t;
    const box=this.node('section',undefined,'team-graph');
    box.setAttribute('data-ui','');
    const head=this.node('div',undefined,'team-graph-head');
    head.append(this.node('h3',t('阶段图')));
    head.append(this.node('span',nodes.length+' '+t('个任务'),'team-graph-count'));
    box.append(head);
    // Run 正文中央列约 760px：三节点链可横向完整展示，更长链改纵向；
    // 手机使用全宽分层卡片，避免并行分支的 DAG 画布超出内容区。
    const compact=typeof globalThis.matchMedia==='function'&&globalThis.matchMedia('(max-width:720px)').matches;
    const direction=compact||nodes.length>3?'TB':'LR';
    const heightFor=node=>{
      const aggregate=Array.isArray(node.memberIds)&&node.memberIds.length>1;
      return teamGraphNodeHeight(node,aggregate&&this.graphOpen.has(node.id)?node.memberIds.length:0);
    };
    const layout=compact?null:teamGraphLayout(nodes,direction,heightFor,direction==='TB'?240:180);
    if(layout){
      const canvas=this.node('div',undefined,'team-graph-canvas');
      const stage=this.node('div',undefined,'team-graph-stage');
      stage.style.width=layout.width+'px';stage.style.height=layout.height+'px';
      const svg=document.createElementNS('http://www.w3.org/2000/svg','svg');
      svg.setAttribute('class','team-graph-edges');svg.setAttribute('width',layout.width);svg.setAttribute('height',layout.height);
      svg.setAttribute('viewBox','0 0 '+layout.width+' '+layout.height);svg.setAttribute('aria-hidden','true');
      const defs=document.createElementNS('http://www.w3.org/2000/svg','defs');
      const marker=document.createElementNS('http://www.w3.org/2000/svg','marker');
      const markerID='team-graph-arrowhead-'+this.generation;
      for(const [name,value] of Object.entries({id:markerID,markerWidth:8,markerHeight:8,refX:7,refY:4,orient:'auto',markerUnits:'strokeWidth'}))marker.setAttribute(name,value);
      const arrowhead=document.createElementNS('http://www.w3.org/2000/svg','path');
      arrowhead.setAttribute('d','M0,0 L8,4 L0,8 z');arrowhead.setAttribute('class','team-graph-arrowhead');
      marker.append(arrowhead);defs.append(marker);svg.append(defs);
      for(const edge of layout.edges){
        if(edge.points.length<2)continue;
        const path=document.createElementNS('http://www.w3.org/2000/svg','path');
        path.setAttribute('class','team-graph-edge');
        path.setAttribute('d',edge.points.map((point,index)=>(index?'L':'M')+point.x+','+point.y).join(' '));
        path.setAttribute('marker-end','url(#'+markerID+')');svg.append(path);
      }
      for(const node of nodes){
        const position=layout.nodes[node.id],card=this.renderGraphNode(node);
        card.className+=' positioned';
        card.style.left=(position.x-position.width/2)+'px';card.style.top=(position.y-position.height/2)+'px';
        card.style.width=position.width+'px';card.style.height=position.height+'px';
        stage.append(card);
      }
      stage.prepend(svg);canvas.append(stage);box.append(canvas);
      return box;
    }
    const layers=this.graphLayers(nodes);
    for(const [index,layer] of layers.entries()){
      if(index){
        const arrow=this.node('div',undefined,'team-graph-arrow');
        arrow.textContent='↓';
        box.append(arrow);
      }
      const row=this.node('div',undefined,'team-graph-layer');
      for(const node of layer)row.append(this.renderGraphNode(node));
      box.append(row);
    }
    return box;
  }
  /* Kahn 分层：每层一行，节点入层当且仅当其（在节点集内的）依赖全部落在更早
     层。显式 Plan 由 planner 拒绝环；防御性兜底把无法分层的剩余节点按原顺序
     追加为最后一行，绝不因图数据异常阻塞整页渲染。 */
  graphLayers(nodes){
    const byId=new Map(nodes.map(node=>[node.id,node]));
    const remaining=[...byId.keys()];
    const placed=new Set();
    const layers=[];
    while(remaining.length){
      const layerIDs=remaining.filter(id=>{
        const deps=(byId.get(id).dependsOn||[]).filter(dep=>byId.has(dep));
        return deps.every(dep=>placed.has(dep));
      });
      if(!layerIDs.length){
        layers.push(remaining.map(id=>byId.get(id)));
        break;
      }
      for(const id of layerIDs){
        remaining.splice(remaining.indexOf(id),1);
        placed.add(id);
      }
      layers.push(layerIDs.map(id=>byId.get(id)));
    }
    return layers;
  }
  renderGraphNode(node){
    const aggregate=Array.isArray(node.memberIds)&&node.memberIds.length>1;
    // 本地 detail 实时覆盖仅限单任务节点（非聚合且 runCount===1）：派生链/
    // 修复链聚合节点的 id=根任务 ID，findTask 命中的是根任务本人的陈旧终态，
    // 会盖掉服务端按「链上最新执行」归并出的 node.status——循环阶段进行中
    //（根任务已终态、派生任务 running）会误显「已完成 ×N」而非「进行中」。
    const single=!aggregate&&!(typeof node.runCount==='number'&&node.runCount>1);
    const detailTask=single?this.findTask(node.id):null;
    const status=detailTask?detailTask.status:node.status;
    const card=this.node('div',undefined,'team-graph-node'+(aggregate?' aggregate':''));
    card.dataset.status=status;
    card.setAttribute('role','button');
    card.tabIndex=0;
    const activate=()=>{
      if(aggregate){
        if(this.graphOpen.has(node.id))this.graphOpen.delete(node.id);
        else this.graphOpen.add(node.id);
        this.render();
        return;
      }
      this.revealTask(node.id);
    };
    card.onclick=activate;
    card.onkeydown=event=>{
      if(event.key==='Enter'||event.key===' '){event.preventDefault();activate();}
    };
    const title=detailTask&&typeof teamWorkflowTaskTitle==='function'?teamWorkflowTaskTitle(detailTask):node.label||node.id;
    const kinds=Array.isArray(node.agentKinds)?node.agentKinds:[],memberIds=Array.isArray(node.memberIds)?node.memberIds:[];
    const memberLabels=memberIds.length?memberIds.map(memberId=>{
      const member=this.teamMember(memberId);
      return member?teamMemberAgentLabel(member):memberId;
    }):kinds.map(kind=>BridgeI18n.agentLabel(kind));
    const expandedMemberLabels=aggregate&&this.graphOpen.has(node.id)?memberIds.map(memberId=>{
      const member=this.teamMember(memberId);
      return member?teamMemberAgentLabel(member):memberId;
    }):[];
    return appendTeamGraphNodeContent(card,node,{title,status,memberLabels,expandedMemberLabels});
  }
  leave(){
    this.close();
    this.onNavigateAway&&this.onNavigateAway();
  }
  close(){
    this.generation++;
    clearTimeout(this.refetchTimer);this.refetchTimer=null;
    if(this.stopFn){this.stopFn();this.stopFn=null;}
  }
  revealPendingRequest({questionId,actionKey}){
    return questionId?BridgePendingInbox.reveal(this.root,'question-id',questionId)
      :BridgePendingInbox.reveal(this.root,'action-key',actionKey);
  }
  render(){
    const t=BridgeI18n.t,detail=this.detail;
    if(!detail)return;
    const root=this.root;
    const active=document.activeElement;
    const focusedRequest=active?.dataset;
    // 阶段图、统计与实时帧会重建原卡；仅在用户仍停留在定位卡时恢复焦点。
    const restorePendingFocus=(focusedRequest?.questionId||focusedRequest?.actionKey)&&root.contains(active);
    // 滚动位置保持：全量重建会新建滚动容器 .team-run-body，先把旧容器的
    // scrollTop 带过去——否则每个事件帧都把用户甩回顶部，运行中的 Run 页
    // 基本无法滚动阅读。
    const prevBody=root.querySelector('.team-run-body');
    const scrollTop=prevBody?prevBody.scrollTop:0;
    root.replaceChildren();
    const head=this.node('header',undefined,'team-run-head');
    const back=this.button('‹ '+t('返回'),()=>this.leave());
    back.className='icon-button team-run-back';
    back.setAttribute('aria-label',t('返回'));
    back.title=t('返回');
    const info=this.node('div',undefined,'team-run-info');
    info.append(this.node('h1',detail.goal||detail.id));
    const statusLine=this.node('p',undefined,'team-run-status');
    statusLine.append(this.runBadge(detail.status));
    if(detail.outcome&&detail.status==='completed')statusLine.append(this.node('span',t(detail.outcome.label),'team-badge '+(detail.outcome.status==='satisfied'?'b-completed':'b-waiting_input')));
    if(detail.scheduledFrom)statusLine.append(this.node('span',t('定时触发'),'team-badge b-ready'));
    if(detail.stopReason){const reason=this.node('span',teamRunStopReasonText(detail),'team-stop-reason');reason.title=detail.stopReason;statusLine.append(reason);}
    if(this.reconnecting){
      // 断线提示 chip：transport 重试期间置位，成功帧到达自清，Run 页就地展示。
      statusLine.append(this.node('span',t('连接中断，重连中…'),'status offline'));
    }
    const verifyBadge=this.renderVerifyBadge();
    if(verifyBadge)statusLine.append(verifyBadge);
    if(detail.round)statusLine.append(this.node('span',t('第 ')+detail.round+t(' 轮'),'muted'));
    const sessionsLabel=teamRunSessionsLabel(detail.sessions,!TEAM_TERMINAL_RUN_STATUSES.has(detail.status));
    if(sessionsLabel){const chip=this.node('span',sessionsLabel.text,'muted team-run-sessions');chip.title=sessionsLabel.title;statusLine.append(chip);}
    info.append(statusLine);
    head.append(back,info,this.renderActions());
    root.append(head);
    const body=this.node('div',undefined,'team-run-body');
    if(detail.swarm&&typeof TeamSwarmPanel!=='undefined')body.append(new TeamSwarmPanel({run:detail,teamId:this.teamId,request:this.request,drafts:this.swarmDrafts,onChange:()=>this.scheduleRefetch(0)}).render());
    for(const outcome of detail.goalOutcomes||[]){
      // 执行状态取 outcome 自带的视角（事项目标在共享 Run 中可先于整轮收尾）。
      const generation=this.generation;
      body.append(renderTeamGoalReview(outcome,{runVersion:detail.version,stopReasonShown:!!detail.stopReason,
        submit:payload=>this.request(this.runUrl('goal-review'),{method:'POST',body:payload}),
        updated:result=>{if(this.generation!==generation)return;this.detail=result;this.meta=null;this.render();}}));
    }
    if(this.stalled){
      // stall 顶部提示条（§6.3「20 分钟无成功只通知不停止」）：事件到达展示，
      // 后续任何任务事件推进即由 applyFrame 撤下；sinceMs 为当时已停时长。
      const banner=this.node('div',undefined,'team-stall-banner');
      banner.append(this.node('span',t('超过 20 分钟无进展（通知已发送）')));
      const since=teamDurationText(this.stalled.sinceMs);
      if(since)banner.append(this.node('span',since,'muted'));
      // 归因（旧事件无 reasonCode 时不显示）：原因 + 责任任务/成员。
      const reason=TEAM_STALL_REASON_LABELS[this.stalled.reasonCode];
      if(reason){
        const member=this.stalled.memberId?this.teamMember(this.stalled.memberId):null;
        const owner=[this.stalled.taskId,member?teamMemberAgentLabel(member):this.stalled.memberId].filter(Boolean).join(' · ');
        banner.append(this.node('span',t('停滞原因：')+t(reason)+(owner?' · '+owner:'')));
      }
      if(this.stalled.lastCompletedTaskId){
        banner.append(this.node('span',t('最近完成：')+this.stalled.lastCompletedTaskId,'muted'));
      }
      body.append(banner);
    }
    const counts=this.meta?.taskCounts;
    if(counts&&typeof counts==='object'){
      const summary=Object.entries(counts).map(([key,value])=>t(teamTaskStatusLabel(key))+' '+value).filter(Boolean).join(' · ');
      if(summary)body.append(this.node('p',summary,'muted'));
    }
    const workspace=detail.workspace;
    if(workspace&&typeof workspace==='object'){
      const line=this.node('p',undefined,'muted team-workspace');
      line.append(document.createTextNode(t('当前写入者：')));
      const holder=workspace.writeLockHeldBy||null;
      line.append(holder?this.node('code',holder):this.node('span',t('无')));
      body.append(line);
    }
    // 交付证据（§8 阶段三）：完成的 Run 展示 Agent / 审查 / 验证各维度，不设验收。
    if(detail.status==='completed'&&detail.delivery)body.append(this.renderDelivery());
    // 成员提问（§5.4，detail.pendingQuestions 是权威快照）：open 画应答卡，
    // answered/withdrawn 画灰态徽标——放在任务列表前，等待输入最先被看到。
    const questions=detail.pendingQuestions;
    if(Array.isArray(questions)&&questions.length){
      this.pruneQuestionState(questions);
      body.append(this.renderQuestions(questions));
    }
    // 未决问题达上限：成员会话里还有请求没进团队界面，明确告诉用户去哪处理。
    const capped=detail.cappedQuestions&&typeof detail.cappedQuestions==='object'?Object.entries(detail.cappedQuestions):[];
    for(const [taskId,count] of capped)body.append(this.node('p',t('任务 ')+taskId+t(' 还有 ')+count+t(' 个成员请求未显示：每个任务最多同时显示 3 个，回答已有问题后会自动出现，也可以到成员会话直接处理。'),'muted'));
    // Lead 动作预览（§5.2/§11）：任务列表上方展示三态（proposed/executed/
    // rejected），拒绝原因与派生任务引用从 detail 读（run 级事件不留 payload）。
    const pendingActions=detail.pendingActions;
    if(Array.isArray(pendingActions)&&pendingActions.length)body.append(this.renderPendingActions(pendingActions));
    // 阶段图（§11.3）：Kahn 分层节点卡，点击定位下方任务卡；404/空（旧快照）
    // 回退平铺列表——图是补充视图，缺省时任务卡照常渲染。
    const graphSection=this.renderGraph();
    if(graphSection)body.append(graphSection);
    const collaboration=this.renderCollaboration();
    if(collaboration)body.append(collaboration);
    // 统计是次要信息，排在执行路径之后；404（旧网关）整块不显示。
    if(this.stats)body.append(this.renderStats());
    const tasks=detail.tasks||[];
    if(!tasks.length)body.append(this.node('p',t('还没有任务。'),'muted'));
    if(tasks.length)body.append(this.renderTaskGroups(tasks));
    root.append(body);
    body.scrollTop=scrollTop;
    if(restorePendingFocus)this.revealPendingRequest(focusedRequest);
  }
  /* 合并验证事实：命令读 Run 声明的顶层 verifyCommand（string[]，阶段二遗留
   * 修复——detail.verify 是 VerifyResult（exitCode/outputHead/truncated），没有
   * command 字段，旧代码读 detailVerify.command 恒空）；实时态读随帧
   * meta.verify（verifying/exitCode 摘要）。postAction 后 meta 置空，回落 detail。 */
  verifyInfo(){
    const detail=this.detail;
    const detailVerify=detail&&detail.verify&&typeof detail.verify==='object'?detail.verify:null;
    const metaVerify=this.meta&&this.meta.verify&&typeof this.meta.verify==='object'?this.meta.verify:null;
    const command=detail&&Array.isArray(detail.verifyCommand)?detail.verifyCommand.join(' '):'';
    if(!command&&!detailVerify&&!metaVerify)return null;
    const exitCode=typeof metaVerify?.exitCode==='number'?metaVerify.exitCode
      :(typeof detailVerify?.exitCode==='number'?detailVerify.exitCode:null);
    return {
      command,
      exitCode,
      status:typeof metaVerify?.exitCode==='number'?metaVerify.status:detail?.delivery?.verify?.status,
      verifying:!!metaVerify?.verifying,
      outputHead:detailVerify?.outputHead||'',
      truncated:!!detailVerify?.truncated,
    };
  }
  /* 验证闸门徽标（§6.4.1）：未跑显示命令（等宽）；verifying 复用 .working 脉冲点；
   * 完成显示结果徽标，未取得退出码时标示结果未知，outputHead 可展开。 */
  renderVerifyBadge(){
    const t=BridgeI18n.t;
    const verify=this.verifyInfo();
    if(!verify)return null;
    const box=this.node('span',undefined,'team-verify');
    if(verify.verifying){
      const working=this.node('span',undefined,'working');
      working.append(this.node('i'));
      working.append(document.createTextNode(t('验证中…')));
      box.append(working);
      return box;
    }
    if(typeof verify.exitCode==='number'){
      const status=verify.status||(verify.exitCode===-1?'unknown':verify.exitCode===0?'passed':'failed');
      const tone={passed:'b-completed',failed:'b-failed',unknown:'b-waiting_input'};
      const badge=this.node('span',undefined,'team-badge '+tone[status]);
      badge.textContent=status==='unknown'?t('结果未知'):t('验证退出码')+' '+verify.exitCode;
      box.append(badge);
      if(verify.outputHead){
        const details=document.createElement('details');
        details.className='team-verify-output';
        const summary=document.createElement('summary');
        summary.textContent=t('验证输出');
        details.append(summary);
        details.append(this.node('pre',verify.outputHead,'task-result-text'));
        if(verify.truncated)details.append(this.node('p',t('输出已截断'),'muted'));
        box.append(details);
      }
      return box;
    }
    const badge=this.node('span',undefined,'team-badge b-ready');
    badge.append(document.createTextNode(t('验证')+' '));
    badge.append(this.node('code',verify.command));
    return badge;
  }
  /* 「继续」提示按停靠原因分流（与 Runner.Resume/PlanResume 同口径）：预算停靠上调上限
     （服务端额外落 run_budget_resumed）；verify_failed 重跑闸门；quota/auth/not_configured
     停靠按 attempt+1 重派；outcome_unknown 落 stopped 不重发；已失败任务不重试，依赖它的分支终止。 */
  resumeHint(){
    const t=BridgeI18n.t,stopReason=this.detail.stopReason||'',tasks=Array.isArray(this.detail.tasks)?this.detail.tasks:[];
    if(stopReason.startsWith('budget_exhausted'))return t('预算已用尽；继续会提高预算上限并恢复运行。');
    if(stopReason.startsWith('verify_failed'))return t('继续会重新运行验证命令。');
    const parts=[];
    if(tasks.some(task=>task.status==='stopped'&&TEAM_BLOCKED_OUTCOMES.has(task.outcome)))parts.push(t('处理账号或配置后，继续会重新派发停靠的任务。'));
    if(tasks.some(task=>task.status==='stopped'&&task.outcome==='member_disabled'))parts.push(t('成员已下线：先让成员重新上线，继续才会重新派发。'));
    if(tasks.some(task=>task.status==='stopped'&&task.outcome==='workspace_unresolvable'))parts.push(t('执行环境未就绪：按任务里的原因处理后再继续。'));
    if(tasks.some(task=>task.status==='stopped'&&task.stopReason==='工作区丢失或基线变更，任务已停靠'))parts.push(t('工作区已丢失：继续不会重建工作区，依赖它的任务会终止；请先恢复工作区，或创建修订 Run 重新执行。'));
    if(tasks.some(task=>task.status==='outcome_unknown'))parts.push(t('结果未知任务已核查，不再重发；继续可继续的分支。'));
    if(tasks.some(task=>task.status==='failed'))parts.push(t('失败的任务不会重试，依赖它的分支会终止；需要重跑时创建修订 Run，已完成的任务直接复用结果。'));
    return parts.join(' ')||t('继续会派发剩余可运行的任务。');
  }
  // 停靠任务引用、且当前处于下线状态的成员（去重）。
  disabledBlockingMembers(){
    const ids=new Set((this.detail?.tasks||[]).filter(task=>task.status==='stopped'&&task.outcome==='member_disabled').map(task=>task.memberId));
    return (this.team?.members||[]).filter(member=>ids.has(member.id)&&member.enabled===false);
  }
  async enableMember(member){
    if(this.actionBusy||!this.team)return;
    this.actionBusy=true;this.actionError='';this.actionNotice=BridgeI18n.t('正在处理…');this.render();
    const generation=this.generation;
    try{
      this.team=await this.request('/api/teams/'+encodeURIComponent(this.teamId)+'/members/'+encodeURIComponent(member.id),{method:'PATCH',body:{enabled:true,version:this.team.version}});
      if(generation===this.generation)this.actionNotice=BridgeI18n.t('成员已重新上线，点击继续重新派发。');
    }catch(error){if(generation===this.generation){this.actionNotice='';this.actionError=error.message;}}
    finally{this.actionBusy=false;this.render();}
  }
  renderActions(){
    const t=BridgeI18n.t;
    const box=this.node('div',undefined,'team-run-actions');
    const status=this.detail.status;
    const stopReason=this.detail.stopReason||'';
    if((status==='outcome_unknown'||status==='waiting_input')&&(this.detail.tasks||[]).some(task=>task.status==='outcome_unknown')){
      // 只对可核查的任务给核查入口（recheck.go RecheckableTask）：主控控制回合、从未派发的
      // 任务核查必然无结果。旧服务端不带 recheckableTaskIds 时保持原行为。
      const recheckable=Array.isArray(this.detail.recheckableTaskIds)?this.detail.recheckableTaskIds.length>0:true;
      if(recheckable){
        box.append(this.node('span',t('先打开原会话核查，再重新读取完成结果；不会重发任务。'),'muted team-resume-hint'));
        box.append(this.button(t('核查原会话结果'),()=>this.postAction('recheck')));
      }else{
        box.append(this.node('span',t('结果未知的任务无法自动核查：请打开原会话确认，再选择继续（不再重发）或取消。'),'muted team-resume-hint'));
      }
    }
    if(status==='waiting_input'){
      // 目标续做已到上限（waiting.go goal_loop_capped）：Resume 必然被拒，不给「继续」，
      // 直接说明要在团队聊天发送补充需求以启动修订 Run。
      if(this.detail.nextAction?.reasonCode==='goal_loop_capped'){
        box.append(this.node('span',t('自动续做已到上限，继续无法恢复。请在团队聊天发送补充需求，系统会以本 Run 为父 Run 启动修订 Run，并沿用已有结果。'),'muted team-resume-hint'));
      }else if(this.detail.nextAction?.reasonCode==='recovery_drift'||this.detail.nextAction?.reasonCode==='swarm_budget_exhausted'){
        // 重启对账发现的记录不一致（waiting.go recovery_drift）：漂移任务已停止，
        // 「继续」只按现状收尾，不能修复；Swarm 评测预算用尽时契约已冻结，继续只会再次
        // 停靠。两者都引导修订 Run 重新执行。
        box.append(this.node('span',this.detail.nextAction.reasonCode==='swarm_budget_exhausted'
          ?t('Swarm 评测预算或期限已用尽，继续无法恢复。请创建修订 Run，并在新契约中放宽评测次数上限。')
          :t('对账发现任务记录与派发事实不一致，继续不会自动修复。请创建修订 Run 重新执行，或取消本 Run。'),'muted team-resume-hint'));
      }else if(this.detail.nextAction?.reasonCode==='actions_pending'){
        // 自动派发关闭时主控的提议等确认（waiting.go actions_pending）：在下方提议卡逐条处理，
        // 决定后 Run 自动继续；「继续」只会再次停靠，不提供。
        box.append(this.node('span',t('主控提议的动作等待你确认：在下方提议卡逐条批准或拒绝，处理后 Run 会自动继续。'),'muted team-resume-hint'));
      }else{
        const hint=this.resumeHint();
        if(hint)box.append(this.node('span',hint,'muted team-resume-hint'));
        // 下线成员导致的停靠：就地让成员重新上线（PATCH members/:id {enabled}）。
        for(const member of this.disabledBlockingMembers()){
          box.append(this.button(t('让成员重新上线')+' · '+teamMemberAgentLabel(member),()=>this.enableMember(member)));
        }
        // 验证闸门失败停靠（stopReason 以 verify_failed 开头）时，resume 即重跑闸门。
        const verifyFailed=stopReason.startsWith('verify_failed');
        const resume=this.button(verifyFailed?t('重新验证'):t('继续'),async()=>{
          await this.postAction('resume');
        });
        box.append(resume);
      }
    }
    if(status==='paused'){
      // 暂停态（阶段四）：同一 resume 端点恢复（契约 waiting_input|paused→200）。
      box.append(this.node('span',t('已暂停；继续会从停止处恢复。'),'muted team-resume-hint'));
      box.append(this.button(t('继续'),async()=>{
        await this.postAction('resume');
      }));
    }
    if(!TEAM_TERMINAL_RUN_STATUSES.has(status)){
      // 暂停仅对进行中的 Run 有意义（waiting_input 本就停靠、paused 已停）。
      if(status!=='paused'&&status!=='waiting_input'){
        box.append(this.button(t('暂停'),async()=>{
          await this.postAction('pause');
        }));
      }
      const cancel=this.button(t('取消'),async()=>{
        await this.postAction('cancel');
      });
      box.append(cancel);
    }
    // 修订 Run（§10.2 amend）：从当前 Run detail 预填三段流对话框，任何状态
    // 都可派生修订（典型时点是终态看完结果后决定下一步）。
    if(status==='failed')box.append(this.node('span',t('失败的任务不会自动重试：创建修订 Run 会复用已完成任务的结果，只重跑失败与未执行的部分。'),'muted team-resume-hint'));
    box.append(this.button(t('创建修订 Run'),()=>this.openAmend()));
    if(this.actionNotice)box.append(this.node('span',this.actionNotice,'team-notice'));
    if(this.actionError)box.append(this.node('span',this.actionError,'error'));
    if(this.refetchError)box.append(this.node('span',this.refetchError,'error'));
    // 动作进行中禁用整排控制按钮：之前 postAction 全程无 busy 态，连点会重复 POST。
    if(this.actionBusy)for(const button of box.querySelectorAll('button'))button.disabled=true;
    return box;
  }
  renderDelivery(){
    const box=this.node('section',undefined,'team-delivery team-delivery-card');
    if(typeof renderTeamDeliveryEvidence==='function')renderTeamDeliveryEvidence(box,this.detail.delivery,(tag,text,cls)=>this.node(tag,text,cls));
    return box;
  }
  async postAction(action,body){
    if(!this.detail||this.actionBusy)return;
    this.actionBusy=true;this.actionError='';this.actionNotice=BridgeI18n.t('正在处理…');
    const runId=this.runId,teamId=this.teamId,generation=this.generation;
    this.render(); // 立即进入 busy 态：按钮禁用 + 「正在处理…」
    try{
      const detail=await this.request(this.runUrl(action),body===undefined?{method:'POST'}:{method:'POST',body});
      if(teamId!==this.teamId||runId!==this.runId||generation!==this.generation)return;
      this.detail=detail;this.meta=null;
      this.actionNotice=({resume:BridgeI18n.t('已继续运行'),pause:BridgeI18n.t('已暂停运行'),cancel:BridgeI18n.t('已取消运行'),actions:BridgeI18n.t('已记录你的决定')})[action]||BridgeI18n.t('操作已完成');
      if(action==='recheck')this.actionNotice=BridgeI18n.t((detail.tasks||[]).some(task=>task.status==='outcome_unknown')?'仍有任务缺少可确认的完成回合，请打开原会话核查或创建修订 Run。':'已核查原会话结果，请检查任务并继续运行。');
      // 暂停/继续/取消会改变图节点状态与统计口径：动作成功后补拉一次补充视图
      //（404 静默回退，旧网关不报错）。
      this.loadGraph();
      this.loadStats();
    }catch(error){
      if(teamId!==this.teamId||runId!==this.runId||generation!==this.generation)return;
      this.actionNotice='';this.actionError=error.message;
    }finally{
      // 切页后也必须复位，否则新 Run 的控制按钮会一直保持禁用；旧 Run 的提示不串页。
      if(generation!==this.generation){this.actionNotice='';this.actionError='';}
      this.actionBusy=false;this.render();
    }
  }
  renderTaskGroups(tasks){
    const t=BridgeI18n.t,groups=new Map();
    for(const task of tasks){
      const phase=task.phase||t('其他');
      if(!groups.has(phase))groups.set(phase,[]);
      groups.get(phase).push(task);
    }
    const box=this.node('div',undefined,'team-phases');
    for(const [phase,items] of groups){
      const completed=items.filter(task=>task.status==='completed').length;
      const details=this.node('details',undefined,'team-phase');
      details.dataset.phase=phase;details.open=true;
      details.append(this.node('summary',phase+' · '+completed+'/'+items.length));
      for(const task of items)details.append(this.renderTask(task));
      box.append(details);
    }
    return box;
  }
  renderTask(task){
    const t=BridgeI18n.t;
    const member=this.teamMember(task.memberId);
    const card=this.node('section',undefined,'task-card');
    card.dataset.taskId=task.id; // 动作卡/问题卡的来源任务与派生任务跳转锚点
    const head=this.node('div',undefined,'task-head');
    head.append(this.node('strong',task.id));
    head.append(this.node('span',member?teamMemberAgentLabel(member):task.memberId,'task-member'));
    head.append(this.taskBadge(task.status));
    card.append(head);
    if(task.instructionsHead)card.append(this.node('p',task.instructionsHead,'task-instructions'));
    const metaBits=[];
    if(task.broadcastGroup)metaBits.push(t('并行组：')+task.broadcastGroup);
    if(task.dependsOn&&task.dependsOn.length)metaBits.push(t('依赖：')+task.dependsOn.join(t('、')));
    if(task.writeLock&&task.writeLock!=='none')metaBits.push(t('写锁：')+(task.writeLock==='exclusive'?t('独占'):task.writeLock));
    if(task.baseRevision)metaBits.push(t('基线：')+String(task.baseRevision).slice(0,12));
    if(task.cachedFrom)metaBits.push(t('缓存复用：')+task.cachedFrom);
    if(task.executionThreadId)metaBits.push(t('执行线程：')+task.executionThreadId);
    // 三要素（scope.go）：并行成员可见的负责范围、禁改范围与完成条件。
    const scopePaths=paths=>paths.length>3?paths.slice(0,3).join(t('、'))+t(' 等')+' '+paths.length+t(' 条'):paths.join(t('、'));
    if(task.ownedPaths?.length)metaBits.push(t('负责范围：')+scopePaths(task.ownedPaths));
    if(task.forbiddenPaths?.length)metaBits.push(t('禁改：')+scopePaths(task.forbiddenPaths));
    if(task.doneWhen)metaBits.push(t('完成条件：')+(task.doneWhen.length>160?task.doneWhen.slice(0,160)+'…':task.doneWhen));
    if(task.reviewIndependence===false)metaBits.push(t('非独立审查'));
    else if(task.reviewIndependenceLevel==='same_agent')metaBits.push(t('同类 Agent 审查'));
    if(this.detail.workspace?.writeLockHeldBy===task.id)metaBits.push(t('持有项目写锁'));
    if(metaBits.length)card.append(this.node('p',metaBits.join(' · '),'muted task-meta'));
    const forbiddenHits=teamForbiddenPathHits(task);
    if(forbiddenHits.length)card.append(this.node('p',t('改动了禁改文件：')+scopePaths(forbiddenHits),'error task-forbidden-hits'));
    // 停靠类 outcome 已由下方「停靠原因」按结构化码本地化，服务端整句不再重复展示。
    if(task.stopReason&&task.status!=='completed'&&!TEAM_BLOCKED_OUTCOMES.has(task.outcome))card.append(this.node('p',t('停止原因：')+t(teamStopReasonSource(task.stopReason)),'muted'));
    // 停靠分类（§6.3 错误策略表）：quota/auth/not_configured 等停靠的任务停在
    // 当前分支并等用户处理，提示原因而不自动重试。
    const outcomeLabel=task.outcome?TEAM_TASK_OUTCOME_LABELS[task.outcome]:'';
    if(outcomeLabel)card.append(this.node('p',t('停靠原因：')+t(outcomeLabel),'muted'));
    if(task.error)card.append(this.node('p',t(teamStopReasonSource(task.error)),'error'));
    const result=task.result;
    if(result&&typeof result==='object'){
      const box=this.node('div',undefined,'task-result');
      const resultHead=this.node('p',undefined,'task-result-head');
      resultHead.append(this.node('strong',t('结果')));
      const chars=typeof result.resultChars==='number'?result.resultChars:String(result.result||'').length;
      resultHead.append(this.node('span',chars+' '+t('字符'),'muted'));
      if(result.truncated)resultHead.append(this.node('span',t('已截断'),'team-truncated'));
      box.append(resultHead);
      // Lead 结果里的动作信封折叠为卡片（与聊天时间线同一解析），正文按 Markdown 渲染。
      if(result.result){
        const parts=typeof splitTeamActions==='function'?splitTeamActions(result.result):[{type:'text',text:result.result}];
        for(const part of parts){
          if(part.type==='actions'){box.append(renderTeamActionsCard(part,t));continue;}
          const text=part.text.trim();
          if(text)box.append(teamMarkdownBody(text,'task-result-text','task-result-markdown'));
        }
      }
      card.append(box);
    }
    const actions=this.node('div',undefined,'task-actions');
    // 实时面板与完整 Run 共用会话解析，避免两处跳转口径漂移。
    const sessionId=teamTaskSessionId(task,this.detail,member);
    if(sessionId){
      const open=this.button(t('打开原会话'),()=>{
        // 不先 leave() 退栈；由会话入口记录来源 Run 和结果回合，提供准确的返回路径。
        const source={teamId:this.teamId,runId:this.runId,taskId:task.id,...(result?.turnId?{turnId:result.turnId}:{})};
        this.close();
        this.openChat&&this.openChat(sessionId,source);
      });
      actions.append(open);
    }
    // 转发入口：服务端对终态 Run 一律 409（forward.go terminalRun 拒绝），
    // 只在 Run 未终态时展示——结果卡最常见的查看时点（Run 已完成/失败）上
    // 该按钮必然失败，是死入口（§11 第 6 条的转发入口以 Run 仍在交互态为前提）。
    if(task.status==='completed'&&!TEAM_TERMINAL_RUN_STATUSES.has(this.detail.status)){
      actions.append(this.button(t('转发到成员'),()=>this.openForwardDialog(task)));
    }
    if(task.workspaceMode==='isolated_worktree'&&task.baseRevision){
      const cleanup=this.taskCleanup.get(task.id);
      if(cleanup&&cleanup.done){
        // 工作区已删除：diff 端点随 worktree 消失，查看/清理入口都撤下。
        actions.append(this.node('span',t('工作区已清理'),'muted'));
      }else{
        actions.append(this.button(this.diffOpen.has(task.id)?t('收起改动'):t('查看改动'),()=>this.toggleTaskDiff(task)));
        // 清理是用户显式触发的删除（§6.4 红线：编排器绝不自动清理）；脏区被
        // 服务端拒绝（409）时就地展示原因，改动保留。
        const cleanupButton=this.button(t('清理工作区'),()=>this.cleanupTaskWorkspace(task));
        const inUse=!TEAM_TERMINAL_RUN_STATUSES.has(this.detail.status);
        cleanupButton.disabled=inUse||!!cleanup?.busy;
        if(inUse)cleanupButton.title=t('Run 结束后才能清理工作区');
        actions.append(cleanupButton);
        if(!inUse)card.append(this.node('p',t('交接改动：在原会话提交到分支，再在目标分支合并。合并前请保留此工作区。'),'muted'));
      }
    }
    if(actions.childNodes.length)card.append(actions);
    const cleanupState=this.taskCleanup.get(task.id);
    if(cleanupState&&cleanupState.error)card.append(this.node('p',cleanupState.error,'error'));
    if(this.diffOpen.has(task.id))card.append(this.renderTaskDiff(task));
    return card;
  }
  /* ---- worktree diff 审查（§6.4：第一版只展示、不自动合并）----
     复用 BridgeDiff.fileCards/open（只读；{path,diff} 入参与 unified 文本直接
     映射）。截断双口径：顶层 truncated 是整包提示条（文件列表上方），单文件
     files[].truncated 由 BridgeDiff 的文件级「已截断」标记消费——绝不把整包
     截断塞进每张文件卡误标未截断文件。 */
  async toggleTaskDiff(task){
    if(this.diffOpen.has(task.id)){
      this.diffOpen.delete(task.id);
      this.render();
      return;
    }
    this.diffOpen.add(task.id);
    // 终态任务的 diff 不再变化：命中缓存直接展示；运行中/失败任务每次展开
    // 重拉，避免展示陈旧截断内容。
    const cached=this.taskDiffs.get(task.id);
    const taskFinal=task.status&&['completed','failed','cancelled','stopped','outcome_unknown'].includes(task.status);
    if(cached&&!cached.loading&&cached.data&&taskFinal){
      this.render();
      return;
    }
    const generation=this.generation;
    this.taskDiffs.set(task.id,{loading:true});
    this.render();
    try{
      const data=await this.request(this.runUrl('tasks/'+encodeURIComponent(task.id)+'/diff'));
      if(generation!==this.generation)return;
      this.taskDiffs.set(task.id,{loading:false,data});
    }catch(error){
      if(generation!==this.generation)return;
      this.taskDiffs.set(task.id,{loading:false,error:error.message});
    }
    this.render();
  }
  renderTaskDiff(task){
    const t=BridgeI18n.t;
    const box=this.node('div',undefined,'task-diff');
    const entry=this.taskDiffs.get(task.id);
    if(!entry||entry.loading){box.append(this.node('p',t('正在读取改动…'),'muted'));return box;}
    if(entry.error){box.append(this.node('p',entry.error,'error'));return box;}
    const data=entry.data&&typeof entry.data==='object'?entry.data:{};
    const files=Array.isArray(data.files)?data.files:[];
    if(data.truncated){
      const bar=this.node('p',undefined,'muted');
      bar.append(this.node('span',t('diff 过大已截断，仅显示部分文件。'),'team-truncated'));
      box.append(bar);
    }
    if(!files.length){box.append(this.node('p',t('暂无差异内容'),'muted'));return box;}
    if(typeof window.BridgeDiff==='undefined'){
      box.append(this.node('p',files.map(file=>file.path).join('\n'),'task-result-text'));
      return box;
    }
    // cwd 未知：文件路径按服务端输出原样展示；点开单文件走 BridgeDiff 单例弹窗，
    // 多文件靠文件卡列表逐个打开。
    box.append(window.BridgeDiff.fileCards(files,undefined,change=>window.BridgeDiff.open(change)));
    return box;
  }
  /* ---- 工作区清理（§6.4）----
     用户显式触发的 worktree 删除（服务端 git worktree remove 不带 --force，
     脏区 409 拒绝且改动保留）；成功后任务快照的 workspaceId/baseRevision 仍在
     （审计），但 diff 与清理入口随 worktree 消失撤下。反馈照 forwardDialog 的
     内联错误风格落在任务卡内。 */
  async cleanupTaskWorkspace(task){
    const t=BridgeI18n.t;
    if(!window.confirm(t('将删除该任务的独立 worktree 目录：有未提交改动、或提交未保存到任何分支时会拒绝并保留；分支上的提交会保留，需要时自行合并。确认清理？')))return;
    const entry=this.taskCleanup.get(task.id)||{busy:false,error:'',done:false};
    if(entry.busy)return;
    entry.busy=true;entry.error='';
    this.taskCleanup.set(task.id,entry);
    this.render();
    const generation=this.generation;
    try{
      await this.request(this.runUrl('tasks/'+encodeURIComponent(task.id)+'/workspace/cleanup'),{method:'POST'});
      if(generation!==this.generation)return;
      this.taskCleanup.set(task.id,{busy:false,error:'',done:true});
      this.diffOpen.delete(task.id);
      this.taskDiffs.delete(task.id);
      this.render();
    }catch(error){
      if(generation!==this.generation)return;
      this.taskCleanup.set(task.id,{busy:false,error:error.message,done:entry.done});
      this.render();
    }
  }
  /* ---- 成员提问（§5.4 escalate → decision）----
     问题快照在 RunDetail.pendingQuestions（权威，不进 meta）：open 画应答卡
     （summary 等宽、来源任务、版本号小字、选项即答），answered/withdrawn 画
     灰态徽标。提交走 POST runUrl(decision)——绝不能复用 /api/sessions/:id/
     respond（那是会话侧 pendingID 通道，无 questionId+version 版本保护）；
     response 形态按 respondWire 口径：question 类（AskUserQuestion→permission）
     用 {optionId}/{cancel:true}，input 类（elicitation）用 {action,content}。
     409（版本不匹配/已回答/已撤回）提示后整页补读；400（选项无效/格式不正确）
     提示但保持卡可重答——草稿与错误存 questionState，帧重渲染不丢。 */
  renderQuestions(questions){
    const box=this.node('div',undefined,'team-questions');
    for(const question of questions)box.append(this.renderQuestionCard(question));
    return box;
  }
  // questionState 是 Map 字段（构造器），取条目的方法另名 questionEntry。
  questionEntry(question){
    const key=String(question.questionId||'');
    let entry=this.questionState.get(key);
    if(!entry){entry={busy:false,error:'',draft:''};this.questionState.set(key,entry);}
    return entry;
  }
  // 只保留当前快照里仍存在的问题的本地态：撤走的问题连同错误/草稿一并丢弃。
  pruneQuestionState(questions){
    const live=new Set();
    for(const question of questions)if(question.questionId)live.add(String(question.questionId));
    for(const key of this.questionState.keys())if(!live.has(key))this.questionState.delete(key);
  }
  renderQuestionCard(question){
    const open=(question.status||'open')==='open';
    const card=renderTeamQuestionCard(question,{state:open?this.questionEntry(question):null,
      decide:response=>this.submitDecision(question,response),rerender:()=>this.render(),
      openSession:()=>{
        const task=this.findTask(question.taskId),member=task&&this.teamMember(task.memberId);
        const sessionId=task&&teamTaskSessionId(task,this.detail,member);
        if(!sessionId)return;
        this.close();this.openChat&&this.openChat(sessionId,{teamId:this.teamId,runId:this.runId,taskId:task.id});
      }});
    if(open)card.dataset.questionId=question.questionId;
    return card;
  }
  submitDecision(question,response){
    const state=this.questionEntry(question);
    if(state.busy||!question.questionId)return;
    state.busy=true;state.error='';
    this.render();
    const generation=this.generation;
    // 返回 promise 链（自带 catch 不外抛）：调用方可等待，测试可断言落点。
    return this.request(this.runUrl('decision'),{method:'POST',body:{
      // decisionId 每次点击新生成：答案只允许消费一次（§5.4），重复/过期提交
      // 由服务端按问题状态拒绝（409），客户端幂等键不承担去重职责。
      ...teamDecisionBody(question,response),
    }}).then(()=>{
      if(generation!==this.generation)return;
      // decision 响应是 {ok,duplicate?} 而非 RunDetail：不能走 postAction 的整
      // 替换，手动补读刷新问题态（busy 保持到补读落地，防止双击重复作答）。
      this.scheduleRefetch(0);
    }).catch(error=>{
      if(generation!==this.generation)return;
      state.busy=false;state.error=error.message;
      this.render();
      // 409=版本不匹配/已回答/已撤回：本地快照已过期，整页补读拿权威态。
      if(error.status===409)this.scheduleRefetch(0);
    });
  }
  /* ---- Lead 动作预览（§5.2/§11）----
     每条：type 徽标、目标成员、轮次、task 摘要、来源任务（可跳转）；状态三态
     ——proposed 在 autoDispatch 关闭的 Team 标注「仅预览」，executed 给派生任务
     跳转，rejected 醒目展示 reason。全部字段从 detail.pendingActions 读。 */
  renderPendingActions(actions){
    const t=BridgeI18n.t;
    const box=this.node('div',undefined,'team-pending-actions');
    box.append(this.node('p',t('Lead 动作'),'muted'));
    for(const action of actions)box.append(this.renderActionCard(action));
    return box;
  }
  renderActionCard(action){
    const t=BridgeI18n.t;
    const card=this.node('section',undefined,'task-card');
    const head=this.node('div',undefined,'task-head');
    head.append(teamStatusBadge(action.type||'',TEAM_ACTION_TYPE_LABELS));
    const statusBadge=TEAM_ACTION_STATUS_BADGES[action.status];
    if(statusBadge)head.append(teamStatusBadge(statusBadge.cls,{[statusBadge.cls]:statusBadge.label}));
    else if(action.status)head.append(teamStatusBadge(action.status,{[action.status]:action.status}));
    if(action.member){
      const member=this.teamMember(action.member);
      head.append(this.node('span',member?teamMemberAgentLabel(member):action.member,'task-member'));
    }
    if(action.round)head.append(this.node('span',t('第 ')+action.round+t(' 轮'),'task-member'));
    card.append(head);
    if(action.task)card.append(this.node('p',action.task,'task-instructions'));
    const actionsBox=this.node('div',undefined,'task-actions');
    if(action.sourceTaskId){
      if(this.findTask(action.sourceTaskId)){
        actionsBox.append(this.button(t('来源任务：')+action.sourceTaskId,()=>this.revealTask(action.sourceTaskId)));
      }else{
        actionsBox.append(this.node('span',t('来源任务：')+action.sourceTaskId,'muted'));
      }
    }
    if(action.status==='executed'){
      const derived=this.derivedTaskFor(action);
      if(derived)actionsBox.append(this.button(t('派生任务：')+derived.id,()=>this.revealTask(derived.id)));
    }
    if(actionsBox.childNodes.length)card.append(actionsBox);
    if(action.status==='proposed'&&this.team?.policy?.autoDispatch!==true&&action.type!=='summarize'){
      // 自动派发关闭：主控提议的派发等你确认。Run 结束后预览作废。
      if(action.approved)card.append(this.node('p',t('已批准，等待执行。'),'muted'));
      else if(TEAM_TERMINAL_RUN_STATUSES.has(this.detail?.status))card.append(this.node('p',t('Run 已结束，未执行的提议已作废。'),'muted'));
      else{
        card.dataset.actionKey=action.actionKey;
        const decide=this.node('div',undefined,'task-actions team-action-decision');
        const approve=this.button(t('批准执行'),()=>this.postAction('actions',{actionKey:action.actionKey,decision:'approve'}));
        approve.className='primary';approve.disabled=this.actionBusy;
        const reject=this.button(t('拒绝'),()=>this.postAction('actions',{actionKey:action.actionKey,decision:'reject'}));
        reject.disabled=this.actionBusy;
        decide.append(approve,reject);
        card.append(this.node('p',t('自动派发未开启，这条提议需要你确认。'),'muted'),decide);
      }
    }
    if(action.status==='rejected'&&action.reason){
      card.append(this.node('p',t('拒绝原因：')+action.reason,'error'));
    }
    return card;
  }
  findTask(taskId){
    return ((this.detail&&this.detail.tasks)||[]).find(task=>task.id===taskId)||null;
  }
  /* executed 动作的派生任务定位：actionKey 是动作幂等键（team:{t}:run:{r}:
     action:{sourceTaskID}:{round}:{index}），执行流的 task_planned 事件载荷携带
     同键（store 重建据此标 executed）——按 applyEvent 记账的 taskId→actionKey
     映射反查派生任务。fromTaskId 是 request_context 的结果来源任务（非派生
     任务，model.go Action 注释），不作派生链接；映射缺失（事件被环形缓冲裁
     剪）时只显示徽标不硬造链接。 */
  derivedTaskFor(action){
    if(!action.actionKey)return null;
    const tasks=(this.detail&&this.detail.tasks)||[];
    return tasks.find(task=>this.taskActionKeys.get(task.id)===action.actionKey)||null;
  }
  revealTask(taskId){
    const selector=typeof CSS!=='undefined'&&CSS.escape
      ?'.task-card[data-task-id="'+CSS.escape(taskId)+'"]'
      :'.task-card[data-task-id="'+taskId+'"]';
    const target=this.root.querySelector(selector);
    if(!target)return;
    target.scrollIntoView({block:'center',behavior:'smooth'});
    // 就地高亮 1.6s（帧重渲染可能换掉节点，超时回调摸到的是游离节点，无害）。
    target.style.outline='2px solid #478767';
    setTimeout(()=>{target.style.outline='';},1600);
  }
  /* ---- 修订 Run（§10.2/§6.4.1 amend 缓存）----
     从当前 Run detail 预填三段流对话框（teamRunDialogHost 复用）：goal/mode/
     collectPolicy/verifyCommand 原样带回；任务行由 detail.tasks 反填——
     broadcast 的逐成员展开任务按 broadcastGroup 聚合回条目行（展开 ID 是
     {entryID}-{memberID}，依赖映射回调目 ID），workspaceMode/workspaceId 透传。
     提交打 POST runUrl(amend)，幂等键沿用对话框 requestId 机制（失败重试同 id
     重放，返回编辑重生成）；成功 openRun 新 Run 并提示 cacheImports 摘要。 */
  async openAmend(){
    const t=BridgeI18n.t;
    const detail=this.detail;
    if(!detail)return;
    if(!this.team){
      // openRun 时团队读取失败不阻塞展示；修订需要成员映射，这里补读一次。
      try{this.team=await this.request('/api/teams/'+encodeURIComponent(this.teamId));}
      catch{this.team=null;}
    }
    if(!this.team){
      this.actionError=t('团队信息不可用，无法创建修订 Run。');
      this.render();
      return;
    }
    const mode=['single','pipeline','broadcast'].includes(detail.mode)?detail.mode:'single';
    const tasks=mode==='single'?[]
      :mode==='broadcast'?this.amendBroadcastRows(detail)
      :this.amendPipelineRows(detail);
    const teamId=this.teamId;
    teamRunDialogHost.open({
      team:this.team,
      amend:{runId:this.runId,supersedes:detail.status==='waiting_input'},
      goal:detail.goal||'',
      mode,
      collect:detail.collectPolicy||'all',
      tasks,
      verifyText:Array.isArray(detail.verifyCommand)?detail.verifyCommand.join(' '):'',
      submit:payload=>this.request(this.runUrl('amend'),{method:'POST',body:payload}),
      onSuccess:run=>{
        // 响应是新 Run 的 RunDetail + parentRunId/cacheImports；openRun 的同步
        // 段会清 actionNotice，此处紧随其后赋值，晚到的首帧 render 仍会带上。
        this.openRun(teamId,run.id);
        const imports=Array.isArray(run.cacheImports)?run.cacheImports.length:0;
        if(imports)this.actionNotice=t('已创建修订 Run；')+imports+t(' 个任务命中缓存，未重复执行。');
      },
    });
  }
  amendPipelineRows(detail){
    return (detail.tasks||[]).map(task=>({
      id:task.id,
      memberId:task.memberId||'',
      memberIds:new Set(),
      deps:new Set(task.dependsOn||[]),
      prompt:task.prompt||'',
      writeLock:task.writeLock||'none',
      workspaceMode:task.workspaceMode||'',
      workspaceId:task.workspaceId||'',
    }));
  }
  amendBroadcastRows(detail){
    const rows=new Map();    // broadcastGroup（条目 ID）→ 聚合行
    const groupOf=new Map(); // 展开任务 ID → broadcastGroup（依赖回调目用）
    for(const task of detail.tasks||[])if(task.broadcastGroup)groupOf.set(task.id,task.broadcastGroup);
    for(const task of detail.tasks||[]){
      const groupId=task.broadcastGroup||task.id;
      let row=rows.get(groupId);
      if(!row){
        row={id:groupId,memberId:'',memberIds:new Set(),deps:new Set(),
          prompt:task.prompt||'',writeLock:task.writeLock||'none',
          workspaceMode:task.workspaceMode||'',workspaceId:task.workspaceId||''};
        rows.set(groupId,row);
      }
      if(task.memberId)row.memberIds.add(task.memberId);
      for(const dep of task.dependsOn||[]){
        const depGroup=groupOf.get(dep)||dep;
        if(depGroup!==groupId)row.deps.add(depGroup); // 组内互依赖不回填
      }
    }
    return [...rows.values()];
  }
  /* ---- 成员转发（§12 阶段二工作项 4）----
     轻量 <dialog class="picker">（照 runDialog/openQueueEditor 惯例；确认流与
     busy 禁用照 migrate.js 模式但独立实现——MigrateControl 装配绑死
     sessionUrl('migrate')，Run 页无「当前聊天」上下文，不可复用装配）。
     请求带客户端 UUID 作 id 幂等键：失败重试复用同 id 重放，字段变更时重生成；
     source 支持任务结果（sourceTaskId）与会话转录（sourceSessionId+scope）。 */
  forwardDialog(){
    if(this._forwardDialog)return this._forwardDialog;
    const dialog=document.createElement('dialog');
    dialog.id='team-forward-dialog';dialog.className='picker';
    dialog.setAttribute('aria-labelledby','team-forward-dialog-heading');
    const head=document.createElement('div');head.className='picker-head';
    const heading=document.createElement('h2');heading.id='team-forward-dialog-heading';
    const close=document.createElement('button');
    close.type='button';close.className='icon-button';close.append(BridgeIcons.close());
    close.setAttribute('aria-label',t_safe('关闭'));
    close.setAttribute('data-i18n-aria-label','关闭');
    close.onclick=()=>{dialog.forwardState=null;dialog.close();};
    head.append(heading,close);
    const body=document.createElement('div');body.className='picker-body';
    dialog.append(head,body);
    document.body.append(dialog);
    this._forwardDialog=dialog;
    return dialog;
  }
  openForwardDialog(task){
    const dialog=this.forwardDialog();
    const member=this.teamMember(task.memberId);
    // 来源会话与任务卡、实时面板使用同一兜底链。
    dialog.forwardState={
      taskId:task.id,
      sourceSessionId:teamTaskSessionId(task,this.detail,member),
      source:'task',scope:'main',
      target:'',note:'',
      busy:false,error:'',
      id:teamUUID(),
    };
    this.renderForwardDialog();
    dialog.showModal();
  }
  renderForwardDialog(){
    const dialog=this._forwardDialog,state=dialog&&dialog.forwardState;
    if(!state)return;
    const t=BridgeI18n.t;
    dialog.querySelector('h2').textContent=t('转发到成员');
    const body=dialog.querySelector('.picker-body');
    body.replaceChildren();
    const form=document.createElement('form');
    const sourceLabel=this.node('label');
    sourceLabel.append(this.node('span',t('来源')));
    const source=document.createElement('select');
    source.append(new Option(t('任务结果（有界摘要）'),'task'));
    const sessionOption=new Option(t('会话转录'),'session');
    if(!state.sourceSessionId)sessionOption.disabled=true;
    source.append(sessionOption);
    source.value=state.source;
    source.onchange=()=>{state.source=source.value;state.id=teamUUID();this.renderForwardDialog();};
    sourceLabel.append(source);
    form.append(sourceLabel);
    if(state.source==='session'){
      const scopeLabel=this.node('label');
      scopeLabel.append(this.node('span',t('转录范围')));
      const scope=document.createElement('select');
      for(const item of TEAM_FORWARD_SCOPES)scope.append(new Option(t(item.label),item.key));
      scope.value=state.scope;
      scope.onchange=()=>{state.scope=scope.value;state.id=teamUUID();};
      scopeLabel.append(scope);
      form.append(scopeLabel);
    }
    const targetLabel=this.node('label');
    targetLabel.append(this.node('span',t('目标成员')));
    const target=document.createElement('select');
    target.append(new Option(t('请选择成员…'),''));
    for(const m of (this.team?.members||[]).filter(m=>m.enabled!==false)){
      target.append(new Option((m.id===(this.team?.leadId||'')?t('负责')+' · ':'')+teamMemberAgentLabel(m),m.id));
    }
    target.value=state.target;
    target.onchange=()=>{state.target=target.value;state.id=teamUUID();};
    targetLabel.append(target);
    form.append(targetLabel);
    const noteLabel=this.node('label');
    noteLabel.append(this.node('span',t('备注（可选，随转发文本一并注入）')));
    const note=document.createElement('textarea');
    note.rows=2;note.maxLength=2000;
    note.value=state.note;
    note.oninput=()=>{state.note=note.value;state.id=teamUUID();};
    noteLabel.append(note);
    form.append(noteLabel);
    if(state.error)form.append(this.node('p',state.error,'error'));
    const actions=this.node('div',undefined,'picker-actions');
    const submit=document.createElement('button');
    submit.type='submit';submit.className='primary';
    submit.textContent=t('转发');
    submit.disabled=state.busy;
    actions.append(submit);
    form.append(actions);
    form.onsubmit=async event=>{
      event.preventDefault();
      if(state.busy)return;
      state.error='';
      if(!state.target){state.error=t('请选择目标成员。');this.renderForwardDialog();return;}
      const body={id:state.id,targetMemberId:state.target};
      if(state.source==='session'){
        if(!state.sourceSessionId){state.error=t('没有可用的源会话。');this.renderForwardDialog();return;}
        body.sourceSessionId=state.sourceSessionId;
        body.scope=state.scope;
      }else body.sourceTaskId=state.taskId;
      if(state.note.trim())body.note=state.note.trim();
      const runId=this.runId;
      state.busy=true;this.renderForwardDialog();
      try{
        await this.request(this.runUrl('forward'),{method:'POST',body});
        if(runId!==this.runId)return;
        // task_forwarded 是 run 级事件（无 taskId）：applyEvent 早退，靠这里的
        // 主动补读刷新 Run 页；事件流 400ms 兜底是备份路径。
        dialog.forwardState=null;
        dialog.close();
        this.actionNotice=t('已转发，文本已进入目标成员的会话队列。');
        this.render();
        this.scheduleRefetch(0);
      }catch(error){
        if(runId!==this.runId)return;
        // 幂等键保留：直接点「转发」重试即同 id 重放，不会重复注入。
        state.busy=false;state.error=error.message;
        this.renderForwardDialog();
      }
    };
    body.append(form);
  }
}
if(typeof module!=='undefined')module.exports={TeamsPanel,TeamRunScreen,TeamRunDialogHost,teamMemberAgentLabel,teamRunStopReasonText,teamStopReasonSource,teamLastUpdateText,teamMarkdownBody,teamGoalErrorText,teamRunEchoLine,teamGraphLayout,teamGraphNodeHeight,appendTeamGraphNodeContent,renderTeamGoalReview,renderTeamQuestionCard,teamDecisionBody,renderTeamRouteChoices,teamRunGroup,teamForbiddenPathHits,teamTaskSessionId,teamRunSessionsLabel};
