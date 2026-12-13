'use strict';
// 团队页（web/team.js）在英文界面下的展示：角色标签、项目名、停靠原因与任务错误的本地化，
// 以及 team.js / team-chat.js 里 t()/t_safe() 包裹的中文字面量都已登记英文词条。
const test=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
global.localStorage={getItem:()=>'en',setItem(){}};
global.BridgeI18n=require('../web/i18n.js');

class FakeNode{
  constructor(tag){this.tag=tag;this.children=[];this.attributes={};this.style={};this.hidden=false;this.className='';this.textContent='';this.dataset={};}
  append(...nodes){this.children.push(...nodes);}
  prepend(...nodes){this.children.unshift(...nodes);}
  replaceChildren(...nodes){this.children=[...nodes];}
  setAttribute(name,value){this.attributes[name]=value;if(name==='class')this.className=value;}
  addEventListener(name,handler){this.listeners=this.listeners||{};this.listeners[name]=handler;}
  querySelector(){return null;}
  querySelectorAll(selector){const rows=[];const visit=current=>{for(const child of current.children||[]){if(selector==='*'||child.tag===selector)rows.push(child);visit(child);}};visit(this);return rows;}
  get childNodes(){return this.children;}
  get classList(){const node=this;return{add(name){node.className+=(node.className?' ':'')+name;},remove(){},toggle(){},contains(name){return node.className.split(/\s+/).includes(name);}};}
}
global.document={createElement:tag=>new FakeNode(tag),createElementNS:(namespace,tag)=>new FakeNode(tag),body:new FakeNode('body'),querySelectorAll:()=>[]};
global.BridgeIcons=require('../web/icons.js');
global.dagre=require('../web/vendor/dagre.min.js');
const {TeamsPanel,TeamRunScreen,teamRunStopReasonText,teamGraphLayout}=require('../web/team.js');

test('verification badges distinguish missing exit evidence from a failed command',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.detail={verifyCommand:['make','test'],verify:{exitCode:2},delivery:{verify:{status:'failed'}}};
  assert.equal(find(screen.renderVerifyBadge(),'team-badge')[0].className,'team-badge b-failed');
  for(const meta of [{exitCode:-1,status:'unknown'},{exitCode:-1}]){
    screen.meta={verify:meta};
    const badge=find(screen.renderVerifyBadge(),'team-badge')[0];
    assert.equal(badge.className,'team-badge b-waiting_input');
    assert.equal(badge.textContent,BridgeI18n.t('结果未知'));
  }
});

test('completed execution with an unconfirmed goal remains actionable',()=>{
  const {teamRunGroup}=require('../web/team.js');
  assert.equal(teamRunGroup({status:'completed',outcome:{status:'pending_confirmation'}}),'attention');
  assert.equal(teamRunGroup({status:'completed',outcome:{status:'satisfied'}}),'terminal');
  assert.equal(teamRunGroup({status:'completed',outcome:{status:'unsatisfied',closed:true}}),'terminal');
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  const row=panel.renderActivityRow({id:'team',name:'Team'},{id:'run',status:'completed',outcome:{status:'partial',label:'部分达成'}});
  assert.equal(row.dataset.group,'attention');
  assert.match(text(row),/Execution ended/);assert.match(text(row),/Partially satisfied/);
});

function find(node,cls){const rows=[];const visit=current=>{if(String(current.className).split(/\s+/).includes(cls))rows.push(current);for(const child of current.children)visit(child);};visit(node);return rows;}
function text(node){return node.textContent+node.children.map(text).join('');}
function feedbackOutcome(overrides={}){
  return{scope:{id:'run',hash:'scope'},evidenceHash:'evidence',executionStatus:'completed',status:'pending_confirmation',label:'结果待确认',reason:'查看结果',canConfirm:true,
    result:{text:'回答已经给出'},contract:{revision:1,criteria:[{id:'original',text:'原始要求',state:'unknown'}],verify:{requirement:'auto',status:'not_configured'},review:{requirement:'auto',status:'not_configured'}},...overrides};
}
test('finished goals offer a one-click confirmation; supplements still go through chat',async()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  for(const scope of [{id:'run',hash:'scope'},{id:'issue-a',hash:'scope'}]){
    for(const executionStatus of ['completed','dispatching','waiting_input','failed','cancelled']){
      const sent=[];let feedback=0;
      const panel=renderTeamGoalReview(feedbackOutcome({scope,executionStatus}),{runVersion:7,submit:async body=>{sent.push(body);return{};},feedback:()=>feedback++});
      assert.match(text(panel),/回答已经给出/);
      assert.match(text(panel),/Send additional requirements in team chat/);
      for(const tag of ['select','fieldset'])assert.equal(panel.querySelectorAll(tag).length,0,tag+' form must stay removed');
      const buttons=panel.querySelectorAll('button');
      if(executionStatus==='failed'){
        // 未正常完成：不能确认，只能补充或关闭追踪。
        assert.deepEqual(buttons.map(button=>button.textContent),['Still has issues','Close tracking','Confirm close']);
        continue;
      }
      if(executionStatus!=='completed'){assert.equal(buttons.length,0);assert.equal(panel.querySelectorAll('textarea').length,0);continue;}
      assert.deepEqual(buttons.map(button=>button.textContent),['Confirm requirements are met','Still has issues','Add acceptance criteria','Close tracking','Save criteria','Confirm close']);
      await buttons[0].listeners.click();
      assert.equal(sent.length,1);
      assert.deepEqual({...sent[0],id:undefined},{action:'assess',version:7,goalRevision:1,scopeId:scope.id,scopeHash:'scope',evidenceHash:'evidence',reason:'',states:{original:'met'},id:undefined});
      assert.match(sent[0].id,/^[0-9a-f-]{36}$/);
      buttons[1].listeners.click();assert.equal(feedback,1);
      // 补充验收条件：报文 action=define，保留原始条件与检查要求，只追加新条件。
      buttons[2].listeners.click();
      await buttons[4].listeners.click();assert.equal(sent.length,1,'empty criteria must not submit');
      panel.querySelectorAll('textarea')[0].value='补充条件 A\n\n补充条件 B';
      await buttons[4].listeners.click();
      assert.equal(sent.length,2);
      assert.equal(sent[1].action,'define');
      assert.deepEqual(sent[1].contract,{deliverableKind:'result',criteria:[{id:'original',text:'原始要求'},{id:'user-2',text:'补充条件 A'},{id:'user-3',text:'补充条件 B'}],verify:{requirement:'auto',reason:''},review:{requirement:'auto',reason:''}});
      assert.equal(sent[1].scopeId,scope.id);
      // 关闭追踪必须记录原因，报文 action=close。
      buttons[3].listeners.click();
      await buttons[5].listeners.click();assert.equal(sent.length,2,'empty reason must not submit');
      panel.querySelectorAll('textarea').at(-1).value='需求取消';
      await buttons[5].listeners.click();
      assert.equal(sent[2].action,'close');assert.equal(sent[2].reason,'需求取消');assert.equal(sent[2].scopeId,scope.id);
    }
  }
  const blocked=renderTeamGoalReview(feedbackOutcome({canConfirm:false}),{submit:async()=>({})});
  assert.equal(blocked.querySelectorAll('button')[0].disabled,true);
  assert.equal(renderTeamGoalReview(feedbackOutcome({status:'satisfied'}),{submit:async()=>({})}).querySelectorAll('button').length,0);
  assert.equal(renderTeamGoalReview(feedbackOutcome()).querySelectorAll('button').length,0,'read-only without submit');
});
test('permission requests show what is being approved and answer with the chosen option',()=>{
  const {renderTeamQuestionCard,teamDecisionBody,teamRunGroup}=require('../web/team.js');
  const sent=[];
  const question={questionId:'t1:r1',taskId:'t1',version:4,kind:'permission',summary:'Bash',detail:'make deploy',status:'open',
    options:[{id:'allow',label:'允许'},{id:'reject',label:'拒绝'}]};
  const card=renderTeamQuestionCard(question,{state:{busy:false,error:'',draft:''},decide:response=>sent.push(response),rerender(){}});
  assert.match(text(card),/Needs your confirmation/);
  assert.match(text(card),/make deploy/);
  const buttons=card.querySelectorAll('button');
  assert.deepEqual(buttons.map(button=>button.textContent),['允许','拒绝','Cancel']);
  buttons[0].onclick();
  assert.deepEqual(sent,[{optionId:'allow'}]);
  const body=teamDecisionBody(question,{optionId:'allow'});
  assert.equal(body.questionId,'t1:r1');assert.equal(body.version,4);assert.match(body.decisionId,/^[0-9a-f-]{36}$/);
  assert.equal(teamRunGroup({status:'dispatching',nextAction:{kind:'answer'}}),'attention');
  assert.equal(teamRunGroup({status:'dispatching',nextAction:{kind:'await'}}),'active');
});
test('input questions render every schema question and answer with a field object',()=>{
  const {renderTeamQuestionCard}=require('../web/team.js');
  const previousOption=global.Option,previousForm=global.BridgeSchemaForm;
  global.Option=function(label,value){return Object.assign(new FakeNode('option'),{textContent:label,value});};
  global.BridgeSchemaForm=require('../web/schema-form.js');
  try{
    const sent=[],state={busy:false,error:'',draft:''};
    const question={questionId:'t1:r2',taskId:'t1',version:5,kind:'input',summary:'Please answer 3 questions.',status:'open',
      schema:{type:'object',required:['engine'],properties:{
        engine:{type:'string',title:'用哪个渲染引擎？',description:'影响后续依赖',oneOf:[{const:'forma',title:'Forma'},{const:'blender',title:'Blender'}]},
        extras:{type:'array',title:'需要哪些附加能力？',items:{anyOf:[{const:'audio',title:'音频'},{const:'mesh',title:'Instant Meshes'}]}},
        note:{type:'string',title:'其他补充'}}}};
    const rerender=()=>{};
    let card=renderTeamQuestionCard(question,{state,decide:response=>sent.push(response),rerender});
    assert.match(text(card),/用哪个渲染引擎？/);assert.match(text(card),/影响后续依赖/);
    assert.match(text(card),/需要哪些附加能力？/);assert.match(text(card),/其他补充/);
    assert.equal(card.querySelectorAll('textarea').length,0,'schema questions replace the free-form textarea');
    const submit=card.querySelectorAll('button').find(button=>button.textContent==='Submit answers');
    submit.onclick();
    assert.equal(sent.length,0,'required questions block submission');assert.ok(state.error);
    const [select]=card.querySelectorAll('select');select.value='blender';
    const boxes=card.querySelectorAll('input').filter(input=>input.type==='checkbox');boxes[1].checked=true;
    submit.onclick();
    assert.deepEqual(sent,[{action:'accept',content:{engine:'blender',extras:['mesh']}}]);
    state.values={engine:'forma'};card=renderTeamQuestionCard(question,{state,decide(){},rerender});
    assert.equal(card.querySelectorAll('select')[0].value,'forma','drafts survive rerenders');
  }finally{global.Option=previousOption;global.BridgeSchemaForm=previousForm;}
});
test('parked inputs let the user pick the target run or cancel',()=>{
  const {renderTeamRouteChoices}=require('../web/team.js');
  const picked=[];let cancelled=0;
  const box=renderTeamRouteChoices({routeChoices:[{runId:'run-a',goal:'修复抽取'},{runId:'run-b',goal:'项目转型'}]},
    {retarget:runId=>picked.push(runId),cancel:()=>cancelled++});
  assert.match(text(box),/Which run should this message go to/);
  const buttons=box.querySelectorAll('button');
  assert.deepEqual(buttons.map(button=>button.textContent),['Add to · 修复抽取','Add to · 项目转型','Cancel this message']);
  buttons[1].onclick();buttons[2].onclick();
  assert.deepEqual(picked,['run-b']);assert.equal(cancelled,1);
});
test('a park caused by an offline member offers to bring the member back online',async()=>{
  const {TeamRunScreen}=require('../web/team.js');
  const calls=[];
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async(path,options)=>{calls.push({path,options});return{id:'t1',version:8,members:[{id:'dev',agentKind:'claude',enabled:true}]};}});
  screen.render=()=>{};screen.teamId='t1';screen.runId='r1';
  screen.team={id:'t1',version:7,policy:{},members:[{id:'dev',agentKind:'claude',enabled:false}]};
  screen.detail={id:'r1',status:'waiting_input',tasks:[{id:'impl',memberId:'dev',status:'stopped',outcome:'member_disabled'}]};
  const actions=screen.renderActions();
  assert.match(text(actions),/The member is offline/);
  const online=actions.children.find(node=>node.textContent==='Bring member back online · Claude');
  assert.ok(online);
  await online.onclick();
  assert.equal(calls[0].path,'/api/teams/t1/members/dev');
  assert.deepEqual(calls[0].options,{method:'PATCH',body:{enabled:true,version:7}});
  assert.equal(screen.team.version,8);
});
test('a run parked at the goal continuation limit points to team chat instead of offering continue',()=>{
  const {TeamRunScreen,teamRunStopReasonText}=require('../web/team.js');
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>{throw new Error('不应发请求');}});
  screen.render=()=>{};screen.teamId='t1';screen.runId='r1';screen.team={id:'t1',version:1,policy:{},members:[]};
  screen.detail={id:'r1',status:'waiting_input',stopReason:'goal_loop: 任务数量已达上限，目标尚未验收完成',
    nextAction:{kind:'revise',reasonCode:'goal_loop_capped',label:'在团队聊天发送补充需求，启动修订 Run'},tasks:[{status:'completed'}]};
  const actions=screen.renderActions();
  assert.match(text(actions),/Send a follow-up request in team chat/);
  const labels=actions.children.filter(node=>node.tagName==='BUTTON'||node.textContent).map(node=>node.textContent);
  assert.ok(!labels.includes('Continue'),'到上限时不应再给必然被拒的「继续」');
  assert.ok(labels.includes('Cancel')&&labels.includes(BridgeI18n.t('创建修订 Run')));
  assert.equal(teamRunStopReasonText({stopReason:'goal_loop: 任务数量已达上限，目标尚未验收完成'}).startsWith('goal_loop'),false);
});
test('a run waiting for proposal decisions points to the proposal cards instead of offering continue',()=>{
  const {TeamRunScreen}=require('../web/team.js');
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>{throw new Error('不应发请求');}});
  screen.render=()=>{};screen.teamId='t1';screen.runId='r1';screen.team={id:'t1',version:1,policy:{},members:[]};
  screen.detail={id:'r1',status:'waiting_input',stopReason:'主控提议的动作等待确认：批准后执行，全部拒绝后收尾',
    nextAction:{kind:'approve_actions',reasonCode:'actions_pending',label:'批准或拒绝主控提议的动作'},tasks:[{status:'completed'}]};
  const actions=screen.renderActions();
  assert.match(text(actions),/approve or reject each one/);
  const labels=actions.children.map(node=>node.textContent);
  assert.ok(!labels.includes('Continue'),'等确认时「继续」只会再次停靠，不提供');
});
test('unknown results offer recheck only when a task can be rechecked; machine prefixes are translated',()=>{
  const {TeamRunScreen,teamRunStopReasonText}=require('../web/team.js');
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>{throw new Error('不应发请求');}});
  screen.render=()=>{};screen.teamId='t1';screen.runId='r1';screen.team={id:'t1',version:1,policy:{},members:[]};
  const base={id:'r1',status:'waiting_input',stopReason:'任务 lead 结果未知，等待用户处理',tasks:[{id:'lead',status:'outcome_unknown'}]};
  screen.detail={...base,recheckableTaskIds:[]};
  let labels=screen.renderActions().children.map(node=>node.textContent);
  assert.ok(!labels.includes('Recheck original chat result')&&!labels.includes(BridgeI18n.t('核查原会话结果')),'无可核查任务时不给核查入口');
  assert.match(text(screen.renderActions()),/cannot be rechecked automatically/);
  screen.detail={...base,recheckableTaskIds:['lead']};
  labels=screen.renderActions().children.map(node=>node.textContent);
  assert.ok(labels.includes(BridgeI18n.t('核查原会话结果')));
  assert.equal(teamRunStopReasonText({stopReason:'verify_failed（退出码 7）'}),BridgeI18n.t('验证未通过')+'（退出码 7）');
  assert.ok(teamRunStopReasonText({stopReason:'budget_exhausted（已派发 3 / 上限 3）'}).startsWith(BridgeI18n.t('预算已用完')));
});
test('team policy editor exposes every adjustable limit and saves only changed fields',async()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  const sent=[];panel.send=async(method,path,body)=>{sent.push({method,path,body});return{};};panel.notify=async()=>{};panel.render=()=>{};
  const team={id:'t1',version:3,policy:{budgetUnits:0,maxParallelTasks:3,maxTasksPerRun:12,maxActiveRuns:2,queueDispatchBudget:48,maxPendingInputs:64,autoDispatch:true}};
  panel.policyEdit='t1';panel.policyDraft={autoDispatch:true};
  for(const key of ['budgetUnits','maxParallelTasks','maxTasksPerRun','maxActiveRuns','queueDispatchBudget','maxPendingInputs'])panel.policyDraft[key]=String(team.policy[key]);
  const editor=panel.renderPolicyEdit(team);
  assert.equal(editor.querySelectorAll('input').length,7,'六个数值项加自动派发开关');
  panel.policyDraft.maxTasksPerRun='20';panel.policyDraft.autoDispatch=false;
  const save=editor.querySelectorAll('button').find(button=>button.textContent===BridgeI18n.t('保存策略'));
  await save.onclick();
  assert.deepEqual(sent,[{method:'PATCH',path:'/api/teams/t1',body:{policy:{maxTasksPerRun:20,autoDispatch:false},version:3}}]);
  panel.policyDraft.maxParallelTasks='0';
  await save.onclick();
  assert.equal(sent.length,1,'低于下限不提交');
});
test('new teams default to approval-gated auto dispatch',()=>{
  const previousOption=global.Option;
  global.Option=function(label,value){return Object.assign(new FakeNode('option'),{textContent:label,value});};
  try{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  panel.loadProjects=()=>{};
  panel.projects=[];panel.teams=[];
  panel.render();
  const createButton=panel.root.querySelectorAll('button').find(button=>button.textContent===BridgeI18n.t('新建团队'));
  createButton.onclick();
  assert.equal(panel.create.autoDispatch,false);
  const checkboxes=panel.renderCreateForm().querySelectorAll('input').filter(input=>input.type==='checkbox');
  assert.equal(checkboxes.length,1);
  assert.equal(checkboxes[0].checked,false);
  }finally{global.Option=previousOption;}
});
test('requests that need the member chat are shown with a way to open it',()=>{
  const {renderTeamQuestionCard}=require('../web/team.js');
  const opened=[];
  const question={questionId:'t1:8',taskId:'t1',kind:'session',summary:'Codex 需要补充输入',status:'open'};
  const card=renderTeamQuestionCard(question,{state:{busy:false,error:'',draft:''},decide(){throw new Error('must not answer');},rerender(){},openSession:q=>opened.push(q.questionId)});
  assert.match(text(card),/Handle in the member chat/);
  const buttons=card.querySelectorAll('button');
  assert.deepEqual(buttons.map(button=>button.textContent),['Open member chat']);
  buttons[0].onclick();assert.deepEqual(opened,['t1:8']);
});
test('ended runs without results can still close tracking and leave attention',()=>{
  const {renderTeamGoalReview,teamRunGroup}=require('../web/team.js');
  const panel=renderTeamGoalReview(feedbackOutcome({executionStatus:'stopped',result:null,canConfirm:false,reason:'本次执行未正常完成'}),{submit:async()=>({})});
  assert.equal(panel.hidden,false);
  assert.match(text(panel),/本次执行未正常完成/);
  assert.deepEqual(panel.querySelectorAll('button').map(button=>button.textContent),['Close tracking','Confirm close']);
  assert.equal(teamRunGroup({status:'failed',outcome:{status:'unassessed',closed:true}}),'terminal');
  assert.equal(teamRunGroup({status:'failed',outcome:{status:'unassessed'}}),'attention');
});
test('unpassed checks explain what to do next',()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  // 原因是固定文案（按词条翻译），具体审查任务 ID 单独放在 taskId。
  const reason='审查结论已因后续写入过期，需要重新审查';
  const panel=renderTeamGoalReview(feedbackOutcome({canConfirm:false,contract:{revision:1,criteria:[{id:'original',text:'原始要求'}],verify:{requirement:'auto',status:'not_configured'},review:{requirement:'required',status:'stale',reason,taskId:'review'}}}));
  assert.match(text(panel),/Evidence is stale/);
  assert.ok(text(panel).includes(BridgeI18n.t(reason)+' · review'),text(panel));
  assert.notEqual(BridgeI18n.t(reason),reason);
});
test('goal review shows the stop reason once, translated, and only where the page has not shown it',()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  const reason='本次执行未正常完成，已有结果保留；可在团队聊天发送补充需求继续，或关闭追踪。';
  const stop='主控在执行任务中只给出了委派指令，没有给出结果正文；请重试该任务';
  const outcome=feedbackOutcome({executionStatus:'failed',result:null,canConfirm:false,reason,stopReason:stop});
  // 事项详情没有 Run 页头：评估说明下补一行停止原因。
  const issuePanel=text(renderTeamGoalReview(outcome));
  assert.ok(issuePanel.includes(BridgeI18n.t(reason)),issuePanel);
  assert.ok(issuePanel.includes(BridgeI18n.t('停止原因：')+BridgeI18n.t(stop)),issuePanel);
  assert.doesNotMatch(issuePanel,/[一-鿿]/);
  // Run 页页头已显示停止原因：不再重复。
  const runPanel=text(renderTeamGoalReview(outcome,{stopReasonShown:true}));
  assert.ok(!runPanel.includes(BridgeI18n.t(stop)),runPanel);
});
test('legacy stop reasons display as the current wording without protocol names',()=>{
  const legacy='Lead 执行任务返回了 team-actions，而不是结果正文；请重试该任务';
  const current='主控在执行任务中只给出了委派指令，没有给出结果正文；请重试该任务';
  assert.equal(teamRunStopReasonText({stopReason:legacy}),BridgeI18n.t(current));
  assert.doesNotMatch(teamRunStopReasonText({stopReason:legacy}),/team-actions|[一-鿿]/);
  // failTask 把同一句也写进任务错误：任务卡同样按现行文案显示。
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',status:'failed',tasks:[],workspace:{}};
  const card=text(screen.renderTask({id:'lead-d1-0',memberId:'buddy',status:'failed',error:legacy}));
  assert.ok(card.includes(BridgeI18n.t(current)),card);
  assert.doesNotMatch(card,/team-actions/);
});
test('goal API validation errors translate prefix and message separately',()=>{
  const {teamGoalErrorText}=require('../web/team.js');
  assert.equal(teamGoalErrorText('目标评估参数无效：缺少完成条件'),BridgeI18n.t('目标评估参数无效')+': '+BridgeI18n.t('缺少完成条件'));
  assert.equal(teamGoalErrorText('目标范围已变化，请刷新后重试'),BridgeI18n.t('目标范围已变化，请刷新后重试'));
});
test('empty unfinished results remain hidden',()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  assert.equal(renderTeamGoalReview(feedbackOutcome({executionStatus:'cancelled',result:null})).hidden,true);
});
test('workspace changes preserve the confirmed outcome and show both versions',()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  const panel=renderTeamGoalReview(feedbackOutcome({status:'satisfied',workspaceChange:{confirmedHead:'1234567890abcdef',currentHead:'abcdef1234567890',reason:'工作区版本已变化'}}));
  assert.match(text(panel),/The workspace changed; the earlier assessment is preserved/);
  assert.match(text(panel),/1234567890ab → abcdef123456/);
});
test('shared output and real verification evidence remain visible',()=>{
  const {renderTeamGoalReview}=require('../web/team.js');
  const panel=renderTeamGoalReview(feedbackOutcome({result:{text:'共享汇总',includesShared:true},contract:{verify:{requirement:'required',status:'failed'},review:{requirement:'auto',status:'not_configured'}}}));
  assert.match(text(panel),/Includes output from shared tasks/);assert.match(text(panel),/Did not pass/);
  assert.equal(panel.querySelectorAll('button').length,0);
});

const team={id:'t1',name:'团队',leadId:'kimi',project:'codex:7015435b2c37',projectCwd:'/Users/me/mobile-bridge/',policy:{},members:[
  {id:'kimi',name:'kimi',role:'lead',agentKind:'kimi'},
  {id:'buddy',name:'workbuddy',role:'member',agentKind:'workbuddy'},
]};

test('project board defaults to issues and keeps run history in a separate execution view',async()=>{
  const root=new FakeNode('div'),calls=[],opened=[];
  const panel=new TeamsPanel({root,teamId:'t1',openRun:(...args)=>opened.push(args),request:async url=>{
    calls.push(url);
    if(url==='/api/teams')return{teams:[team,{...team,id:'t2',name:'别的团队'}]};
    if(url.endsWith('/issues'))return{issues:[{id:'i1',title:'本项目事项',status:'in_progress',progress:{known:true,total:1,completed:0},runs:[{id:'r1',goal:'本项目任务',status:'waiting_input'}]}]};
    return{runs:[{id:'r1',goal:'本项目任务',status:'waiting_input',updatedAt:'2026-11-10T00:00:00Z',taskCounts:{completed:1},issueIds:['i1']}]};
  }});
  await panel.refreshAll();
  assert.deepEqual(calls,['/api/teams','/api/teams/t1/runs?includeClassification=1','/api/teams/t1/issues']);
  assert.equal(find(root,'team-card').length,0,'项目看板不重复呈现团队卡片和跨团队管理');
  assert.ok(!text(root).includes('New team'));
  assert.ok(!text(root).includes('别的团队'));
  assert.equal(text(find(root,'team-kpi')[0]),'1Issue');
  assert.equal(find(root,'team-issue-row').length,1);
  assert.equal(find(root,'team-activity-row').length,0,'默认看板不再以 Run 为对象');
  find(root,'team-issue-run-link')[0].onclick();assert.deepEqual(opened,[['t1','r1']]);
  panel.view='records';panel.render();
  assert.equal(find(root,'team-activity-row').length,1);
  panel.filter='active';await panel.refreshAll();assert.equal(panel.filter,'active');
  assert.equal(find(root,'team-activity-row').length,0,'执行记录筛选不能混入其他状态或团队');
});

test('issue board collapses historical items and execution rows label run kinds',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  panel.teams=[team];
  panel.issues.set(team.id,{rows:[{id:'current',title:'当前事项',status:'open',runs:[]},{id:'old',title:'历史事项',status:'resolved',historical:true,runs:[]}]});
  const board=panel.renderIssueActivity();
  const history=find(board,'team-issue-history')[0];
  assert.ok(history);assert.equal(history.open,undefined,'历史事项默认折叠');
  assert.equal(find(board,'team-issue-row').length,2,'当前与历史事项只各出现一次');
  panel.filter='active';
  assert.match(text(panel.renderIssueActivity()),/No items match this filter/,'筛选同时作用于当前和历史事项');
  panel.filter='all';panel.view='records';
  const explicit=panel.renderActivityRow(team,{id:'explicit',status:'completed',autoPlan:false,issueIds:[]});
  assert.match(text(explicit),/Explicit plan/);assert.match(text(explicit),/Unclassified execution/);
  const scheduled=panel.renderActivityRow(team,{id:'scheduled',status:'completed',scheduledFrom:'trigger',issueIds:['current']});
  assert.match(text(scheduled),/Scheduled/);assert.match(text(scheduled),/Linked to 1 items/);
  const classifier=panel.renderActivityRow(team,{id:'classifier',status:'completed',classificationOnly:true,issueIds:[]});
  assert.match(text(classifier),/Classification/);
});

test('plan execution view excludes automatic and scheduled runs',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  panel.teams=[team];panel.view='plans';
  panel.runs.set(team.id,{rows:[
    {id:'automatic',goal:'自动',status:'completed',autoPlan:true},
    {id:'scheduled',goal:'定时',status:'completed',autoPlan:false,scheduledFrom:'trigger'},
    {id:'explicit',goal:'手动计划',status:'completed',autoPlan:false},
  ]});
  const activity=panel.renderActivity();
  assert.equal(find(activity,'team-activity-row').length,1);
  assert.match(text(activity),/Plan executions/);assert.match(text(activity),/手动计划/);
  assert.doesNotMatch(text(activity),/自动|定时/);
  assert.equal(panel.runStats().total,1);
  const tabs=find(panel.renderViewTabs(),'team-view-tab');
  assert.deepEqual(tabs.map(text),['Issue','Execution records','Plan executions']);
  assert.equal(tabs[2].attributes['aria-pressed'],'true');
});

test('scheduled pseudo issues are labelled in the issue board',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  const row=panel.renderIssueRow(team,{id:'schedule-t1',title:'每日巡检',scheduled:true,status:'in_progress',progress:{known:true,total:1,completed:0},runs:[]});
  assert.match(text(row),/Scheduled item/);
});

test('task source chat opens the execution session with its originating Run',()=>{
  const opened=[];
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({}),openChat:(id,source)=>opened.push({id,source})});
  screen.team=team;screen.teamId='t1';screen.runId='r1';
  screen.detail={id:'r1',status:'completed',tasks:[],threads:[{id:'thread-1',providerSessionId:'execution-1'}]};
  const task={id:'task-1',memberId:'kimi',status:'completed',executionThreadId:'thread-1'};
  const card=screen.renderTask(task);
  const button=find(card,'task-actions')[0].children.find(n=>n.textContent==='Open source chat');
  assert.ok(button);button.onclick();
  assert.deepEqual(opened,[{id:'execution-1',source:{teamId:'t1',runId:'r1',taskId:'task-1'}}]);
});

test('self review is visibly labelled as non-independent',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',status:'completed',tasks:[],workspace:{}};
  const card=screen.renderTask({id:'review',memberId:'buddy',status:'completed',reviewIndependence:false});
  assert.match(text(card),/Non-independent review/);
  const independent=screen.renderTask({id:'review-independent',memberId:'buddy',status:'completed',reviewIndependence:true});
  assert.doesNotMatch(text(independent),/Non-independent review/);
  const sameAgent=screen.renderTask({id:'review-same-agent',memberId:'buddy',status:'completed',reviewIndependence:true,reviewIndependenceLevel:'same_agent'});
  assert.match(text(sameAgent),/Same-agent review/);
  const crossAgent=screen.renderTask({id:'review-cross-agent',memberId:'buddy',status:'completed',reviewIndependence:true,reviewIndependenceLevel:'cross_agent'});
  assert.doesNotMatch(text(crossAgent),/Same-agent review|Non-independent review/);
});

test('tasks group by phase and legacy tasks fall back to other',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',status:'completed',tasks:[],workspace:{}};
  const box=screen.renderTaskGroups([
    {id:'design',memberId:'kimi',phase:'plan',status:'completed'},
    {id:'impl',memberId:'buddy',phase:'implement',status:'running'},
    {id:'legacy',memberId:'buddy',status:'completed'},
  ]);
  const groups=find(box,'team-phase');
  assert.equal(groups.length,3);
  assert.deepEqual(groups.map(group=>group.dataset.phase),['plan','implement','Other']);
  assert.match(text(groups[0]),/plan · 1\/1/);
  assert.match(text(groups[1]),/implement · 0\/1/);
  assert.match(text(groups[2]),/Other · 1\/1/);
  assert.ok(groups.every(group=>group.open));
});

test('teams panel localizes member roles and shows the readable project name',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  const card=panel.renderTeam(team);
  assert.deepEqual(find(card,'team-member').map(text),['★ Lead · Kimi','Member · CodeBuddy']);
  assert.equal(text(find(card,'team-card-meta')[0]),'2 members · Project mobile-bridge');
  // 没有 cwd 时才回落内部 key。
  const bare=panel.renderTeam({...team,projectCwd:''});
  assert.match(text(find(bare,'team-card-meta')[0]),/Project codex:7015435b2c37/);
});

test('dashboard groups actionable, active and ended runs and keeps unknown states actionable',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  panel.teams=[team];panel.view='records';
  const run=(id,status,updatedAt)=>({id,teamId:team.id,goal:id,status,updatedAt,
    taskCounts:{completed:1},currentOwner:{name:'Kimi'},nextAction:{label:'Review result'}});
  panel.runs.set(team.id,{rows:[
    run('ended','completed','2026-11-09T10:00:00Z'),
    run('active','collecting','2026-11-09T11:00:00Z'),
    run('unknown','future_status','2026-11-09T12:00:00Z'),
    run('paused','paused','2026-11-09T09:00:00Z'),
  ]});
  const activity=panel.renderActivity();
  assert.deepEqual(find(activity,'team-activity-group-title').map(text),['Needs attention2','Running1','Recently ended1']);
  assert.deepEqual(find(activity,'team-activity-row').map(row=>row.dataset.group),['attention','attention','active','terminal']);
  assert.equal(panel.runStats().attention,2);
  assert.equal(panel.teamLatestRun(team.id).id,'paused','the newest attention run outranks newer active runs');
  const unknownPanel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  unknownPanel.runs.set(team.id,{rows:[run('unknown','future_status','2026-11-09T12:00:00Z')]});
  assert.equal(find(unknownPanel.renderTeam(team),'team-card-run')[0].dataset.group,'attention');
});

test('team cards keep frequent actions visible and group management controls',()=>{
  const panel=new TeamsPanel({root:new FakeNode('div'),request:async()=>({})});
  const card=panel.renderTeam(team);
  assert.equal(find(card,'team-primary-actions')[0].children.length,2);
  assert.equal(find(card,'team-management')[0].children[0].textContent,'Team management');
  assert.equal(find(card,'team-management-actions')[0].children.length,5);
});

test('run echoes do not claim that a paused or completed run is still executing',()=>{
  const teamUI=require('../web/team.js');
  assert.match(teamUI.teamRunEchoLine({status:'collecting',currentOwner:{name:'Kimi'}}),/Kimi is working/);
  assert.match(teamUI.teamRunEchoLine({status:'paused',currentOwner:{name:'Kimi'}}),/Kimi · Lead/);
  assert.match(teamUI.teamRunEchoLine({status:'completed',currentOwner:{name:'Kimi'}}),/Kimi · Lead/);
});

test('graph nodes place agent and task status on the same meta row',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;
  screen.detail={id:'r1',teamId:'t1',status:'completed',tasks:[]};
  const card=screen.renderGraphNode({id:'task-1',label:'任务',status:'completed',memberIds:['buddy'],agentKinds:['workbuddy']});
  assert.equal(find(find(card,'team-graph-node-head')[0],'team-badge').length,0);
  const meta=find(card,'team-graph-node-meta')[0];
  assert.equal(meta.children.length,2);
  assert.equal(text(meta.children[0]),'CodeBuddy');
  assert.equal(meta.children[1].className,'team-badge b-completed');
  assert.equal(meta.children[1].textContent,'Completed');
  const withoutAgent=screen.renderGraphNode({id:'task-2',label:'任务',status:'completed'});
  assert.equal(text(find(withoutAgent,'team-graph-node-meta')[0]),'Completed');
});

test('docked stop reasons and fixed task errors render in English',()=>{
  const reason='任务 lead-d1-0 停靠：账号认证失败或登录过期，任务已停靠（处理账号或配置后可继续）';
  const run={stopReason:reason,tasks:[{id:'lead-d1-0',status:'stopped',outcome:'auth'}]};
  assert.equal(teamRunStopReasonText(run),'Task lead-d1-0 docked: member sign-in failed (fix the account or configuration, then continue)');
  assert.equal(teamRunStopReasonText({stopReason:'用户取消运行'}),'Cancelled by user');
  // 列表行没有 tasks：按固定版式拆开翻译。
  assert.equal(teamRunStopReasonText({stopReason:reason}),'Task lead-d1-0 docked: account sign-in failed or expired; task parked (fix the account or configuration, then continue)');
  assert.equal(teamRunStopReasonText({stopReason:'未登记的原文'}),'未登记的原文');
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;
  screen.detail={id:'r1',teamId:'t1',status:'waiting_input',tasks:[]};
  const docked=text(screen.renderTask({id:'lead-d1-0',memberId:'buddy',status:'stopped',outcome:'auth',
    stopReason:'账号认证失败或登录过期，任务已停靠',error:'WorkBuddy 登录已失效，请在 CLI 中执行 /login 后重试',prompt:'检查'}));
  assert.match(docked,/Docked: member sign-in failed/);
  assert.match(docked,/WorkBuddy sign-in expired/);
  assert.doesNotMatch(docked,/账号认证失败|Stop reason/);
  const failed=text(screen.renderTask({id:'lead-d1-1',memberId:'buddy',status:'failed',error:'队列派发失败',prompt:'检查'}));
  assert.match(failed,/Queue dispatch failed/);
});

test('every wrapped Chinese literal in the web UI has an English entry',()=>{
  const missing=[];
  const files=fs.readdirSync(path.join(__dirname,'..','web')).filter(name=>name.endsWith('.js')&&name!=='i18n.js');
  for(const file of files){
    const source=fs.readFileSync(path.join(__dirname,'..','web',file),'utf8');
    // toast() 内部会 t()：它的字面量参数同样需要词条。
    for(const match of source.matchAll(/toast\(([^;]*?)\)(?=;|\)|,|\})/g)){
      for(const quoted of match[1].matchAll(/'([^']*[一-鿿][^']*)'/g))if(!(quoted[1] in BridgeI18n.dictionary))missing.push(file+': '+quoted[1]);
    }
    for(const match of source.matchAll(/\b(?:t|t_safe|BridgeI18n\.t)\('((?:[^'\\]|\\.)*)'\)/g)){
      const literal=match[1];
      if(/[一-鿿：、（）]/.test(literal)&&!(literal in BridgeI18n.dictionary))missing.push(file+': '+literal);
    }
    // 状态/字段映射表（labels={…}、*_LABELS={…}）的中文取值在显示时才 t()，上面的直接调用匹配不到。
    for(const match of source.matchAll(/\b(?:[A-Z_]*LABELS|labels)\s*=\s*\{([^{}]*)\}/g)){
      for(const quoted of match[1].matchAll(/:\s*'([^']*[一-鿿][^']*)'/g))if(!(quoted[1] in BridgeI18n.dictionary))missing.push(file+': '+quoted[1]);
    }
  }
  const html=fs.readFileSync(path.join(__dirname,'..','web','index.html'),'utf8');
  for(const match of html.matchAll(/data-i18n(?:-[a-z-]+)?="([^"]+)"/g)){
    if(/[一-鿿]/.test(match[1])&&!(match[1] in BridgeI18n.dictionary))missing.push('index.html: '+match[1]);
  }
  assert.deepEqual([...new Set(missing)],[]);
});

test('resume hint follows the actual stop cause',()=>{
  const hint=detail=>Object.assign(Object.create(TeamRunScreen.prototype),{detail}).resumeHint();
  // d157 形态：认证停靠 + 一个失败分支，不能再显示「结果未知」。
  const docked=hint({stopReason:'任务 lead-d1-0 停靠：…',tasks:[{status:'stopped',outcome:'auth'},{status:'failed'}]});
  assert.match(docked,/resends the parked tasks/);
  assert.match(docked,/Failed tasks are not retried/);
  assert.doesNotMatch(docked,/Outcome-unknown/);
  assert.match(hint({stopReason:'',tasks:[{status:'outcome_unknown'}]}),/Outcome-unknown tasks are treated as verified/);
  assert.match(hint({stopReason:'budget_exhausted（…）',tasks:[]}),/budget/i);
  assert.match(hint({stopReason:'verify_failed（退出码 1）',tasks:[]}),/reruns the verify command/);
  assert.equal(hint({stopReason:'',tasks:[{status:'planned'}]}),'Continue dispatches the remaining runnable tasks.');
});

test('run page shows delivery evidence without accept or discard',()=>{
  global.t_safe=value=>BridgeI18n.t(value);
  const chat=require('../web/team-chat.js');
  global.renderTeamDeliveryEvidence=chat.renderTeamDeliveryEvidence;
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>{throw new Error('不应发请求');}});
  screen.teamId='t1';screen.runId='r1';screen.team=team;
  screen.detail={id:'r1',teamId:'t1',status:'completed',version:2,tasks:[],
    delivery:{agent:{completed:1,total:1},verify:{configured:false},pendingQuestions:0}};
  const box=screen.renderDelivery();
  assert.match(text(box),/Agent tasks: 1\/1 finished normally/);
  assert.doesNotMatch(text(box),/Accept|Discard|review the result/);
  assert.equal(find(box,'team-delivery-actions').length,0);
  assert.equal(typeof screen.setDelivery,'undefined');
  screen.detail.delivery={agent:{completed:1,total:1},review:{verdict:'passed',reviewIndependence:false},verify:{configured:true,status:'unknown'},pendingQuestions:0};
  const warnings=screen.renderDelivery();
  assert.match(text(warnings),/Review: Passed · Non-independent review/);
  assert.match(text(warnings),/Verification: Unknown outcome/);
});

test('task card shows declared ownership, forbidden paths and done-when',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',status:'dispatching',tasks:[],workspace:{}};
  const card=screen.renderTask({id:'impl',memberId:'buddy',status:'running',ownedPaths:['internal/team/','internal/httpd/'],forbiddenPaths:['web/'],doneWhen:'go test ./internal/team passes'});
  const body=text(card);
  assert.match(body,/Owns: internal\/team\//);
  assert.match(body,/Must not modify: web\//);
  assert.match(body,/Done when: go test \.\/internal\/team passes/);
  const plain=screen.renderTask({id:'other',memberId:'buddy',status:'running'});
  assert.doesNotMatch(text(plain),/Owns:|Done when:/);
});

test('stall banner names the reason and the responsible member, and clears on task progress',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.teamId='t1';screen.runId='r1';
  screen.detail={id:'r1',teamId:'t1',status:'dispatching',tasks:[{id:'impl',memberId:'buddy',status:'running'}]};
  screen.applyFrame({rows:[{sequence:3,type:'run_stalled',payload:{sinceMs:1260000,reasonCode:'member_running',taskId:'impl',memberId:'buddy'}}]});
  clearTimeout(screen.refetchTimer);
  const banner=find(screen.root,'team-stall-banner')[0];
  assert.ok(banner,'停滞事件应显示提示条');
  // 成员名与任务卡头部同口径（teamMemberAgentLabel）。
  assert.match(text(banner),/Stall reason: A member task has not reported back · impl · CodeBuddy/);
  // 旧事件没有 reasonCode：只保留原提示，不显示空原因。
  screen.applyFrame({rows:[{sequence:4,type:'run_stalled',payload:{sinceMs:1260000}}]});
  clearTimeout(screen.refetchTimer);
  assert.doesNotMatch(text(find(screen.root,'team-stall-banner')[0]),/Stall reason/);
  screen.applyFrame({rows:[{sequence:5,type:'task_running',payload:{taskId:'impl'}}]});
  clearTimeout(screen.refetchTimer);
  assert.equal(find(screen.root,'team-stall-banner').length,0,'任务推进后撤下提示条');
});

test('run page shows a labeled back button that leaves the run',()=>{
  let left=false;
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({}),onNavigateAway:()=>{left=true;}});
  screen.team=team;
  screen.detail={id:'r1',teamId:'t1',status:'completed',tasks:[]};
  screen.render();
  const back=find(screen.root,'team-run-back')[0];
  assert.equal(back.textContent,'‹ Back');
  assert.equal(back.attributes['aria-label'],'Back');
  back.onclick();
  assert.equal(left,true);
});

test('dagre lays out task chains in reading direction with real dependency edges',()=>{
  const nodes=[
    {id:'lead',dependsOn:[]},
    {id:'review',dependsOn:['lead']},
    {id:'summary',dependsOn:['review']},
  ];
  const horizontal=teamGraphLayout(nodes,'LR');
  assert.ok(horizontal.nodes.lead.x<horizontal.nodes.review.x);
  assert.ok(horizontal.nodes.review.x<horizontal.nodes.summary.x);
  assert.equal(horizontal.nodes.lead.y,horizontal.nodes.summary.y);
  assert.deepEqual(horizontal.edges.map(edge=>[edge.from,edge.to]),[['lead','review'],['review','summary']]);
  assert.ok(horizontal.edges.every(edge=>edge.points.length>=2));
  const vertical=teamGraphLayout(nodes,'TB');
  assert.ok(vertical.nodes.lead.y<vertical.nodes.review.y);
  assert.ok(vertical.nodes.review.y<vertical.nodes.summary.y);
});

test('graph renders positioned DOM nodes and SVG edges without duplicate dependency captions',()=>{
  global.teamWorkflowTaskTitle=task=>task.prompt;
  global.teamWorkflowMemberLabel=(member,task)=>member?member.name+' · '+member.agentKind:task.memberId;
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',teamId:'t1',status:'running',tasks:[
    {id:'lead',memberId:'kimi',status:'completed',prompt:'理解目标'},
    {id:'review',memberId:'buddy',status:'running',prompt:'核对首页'},
    {id:'summary',memberId:'kimi',status:'planned',prompt:'汇总结果'},
  ]};
  screen.graph={loading:false,data:{nodes:[
    {id:'lead',label:'lead',status:'completed',memberIds:['kimi'],agentKinds:['kimi'],dependsOn:[]},
    {id:'review',label:'lead-d1-0',status:'running',memberIds:['buddy'],agentKinds:['workbuddy'],dependsOn:['lead']},
    {id:'summary',label:'lead-d1-1',status:'planned',memberIds:['kimi'],agentKinds:['kimi'],dependsOn:['lead','review']},
  ]}};
  const box=screen.renderGraph();
  const cards=find(box,'positioned');
  assert.equal(cards.length,3);
  assert.equal(find(box,'team-graph-edge').length,3);
  assert.equal(find(box,'team-graph-deps').length,0);
  assert.ok(cards.every(card=>card.style.left&&card.style.top&&card.style.height));
  assert.equal(cards[1].dataset.status,'running');
  assert.match(text(cards[0]),/理解目标/);
  assert.match(text(cards[1]),/核对首页/);
  assert.doesNotMatch(text(cards[1]),/lead-d1-0/);
  assert.match(text(cards[1]),/CodeBuddy/);
  assert.equal(find(find(box,'team-graph-stage')[0],'team-graph-edges').length,1,'SVG 与节点必须共享居中坐标容器');
  global.matchMedia=()=>({matches:true});
  const mobile=screen.renderGraph();
  assert.equal(find(mobile,'positioned').length,0,'手机端不使用超宽绝对定位画布');
  assert.ok(find(mobile,'team-graph-layer').length>0,'手机端回退为全宽分层卡片');
  delete global.matchMedia;
});

test('collaboration protocol renders member relationships and source with legacy fallback',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.detail={collaboration:{schemaVersion:1,pattern:'custom-dag',revision:4,
    orchestrator:{memberId:'kimi',name:'Coordinator',role:'lead',receiveFrom:['buddy'],reportTo:[]},
    members:[{memberId:'buddy',name:'Researcher',role:'member',receiveFrom:['kimi'],reportTo:['kimi']}],
    rawMarkdown:'---\ncollaborate_pattern: custom-dag\n---\n\n## Task Goal\n\nInvestigate'}};
  const box=screen.renderCollaboration();
  assert.match(text(box),/Collaboration protocol · Custom DAG · r4/);
  assert.match(text(box),/Read-only projection; not used for scheduling/);
  assert.match(text(box),/Receives from: Coordinator/);
  assert.match(text(box),/Reports to: Coordinator/);
  assert.match(text(box),/Protocol source/);
  assert.match(text(find(box,'team-collaboration-source')[0]),/collaborate_pattern: custom-dag/);
  screen.detail.collaboration.pattern='fan-out-and-synthesize';
  screen.detail.collaboration.patternSource='lead-declared';
  assert.match(text(screen.renderCollaboration()),/Fan out and synthesize/);
  assert.match(text(screen.renderCollaboration()),/Lead-declared pattern; the DAG remains the source of execution dependencies/);
  screen.detail={};assert.equal(screen.renderCollaboration(),null);
  screen.detail={collaboration:{schemaVersion:2}};assert.equal(screen.renderCollaboration(),null,'未知协议版本必须安全隐藏');
});

test('run screen places the execution graph before secondary statistics',()=>{
  const root=new FakeNode('div'),screen=new TeamRunScreen({root,request:async()=>({})});
  screen.detail={id:'r1',status:'running',tasks:[]};screen.stats={loading:false};
  screen.renderGraph=()=>screen.node('section','阶段图','team-graph');
  screen.renderStats=()=>screen.node('section','统计','team-stats');
  screen.render();
  const classes=find(root,'team-run-body')[0].children.map(node=>node.className);
  assert.ok(classes.indexOf('team-graph')<classes.indexOf('team-stats'));
});

test('vertical graph with skip dependencies fits the phone content width',()=>{
  const nodes=[
    {id:'lead',dependsOn:[]},
    {id:'lead-d1-0',dependsOn:['lead']},
    {id:'lead-d1-1',dependsOn:['lead','lead-d1-0']},
    {id:'lead-d1-1-s1-0',dependsOn:['lead','lead-d1-0','lead-d1-1']},
  ];
  const layout=teamGraphLayout(nodes,'TB',node=>node.id==='lead-d1-0'||node.id==='lead-d1-1-s1-0'?118:76);
  assert.ok(layout.width<=320,`纵向图宽度 ${layout.width} 超过手机内容区`);
  assert.ok(Object.values(layout.nodes).every(node=>node.width===180));
});

test('task_stopped projects cancelled without waiting for a detail refetch',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.detail={tasks:[{id:'a',status:'running'}]};
  screen.applyEvent({type:'task_stopped',payload:{taskId:'a',status:'cancelled',stopReason:'用户取消运行'}});
  assert.equal(screen.detail.tasks[0].status,'cancelled');
  screen.applyEvent({type:'task_stopped',payload:{taskId:'a',stopReason:'依赖分支已终止，任务不再执行'}});
  assert.equal(screen.detail.tasks[0].status,'stopped');
  screen.applyEvent({type:'task_stopped',payload:{taskId:'a',stopReason:'superseded_by_first_success'}});
  assert.equal(screen.detail.tasks[0].status,'cancelled');
});

test('the reducing run state describes finalization separately from check results',()=>{
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  assert.equal(screen.runBadge('reducing').textContent,'Finalizing');
});

test('closing a run invalidates its pending initial read',async()=>{
  let resolveDetail;
  const detail=new Promise(resolve=>{resolveDetail=resolve;});
  const root=new FakeNode('div');
  const screen=new TeamRunScreen({root,request:url=>url.endsWith('/r1')?detail:Promise.resolve(team)});
  const opening=screen.openRun('t1','r1');
  screen.close();
  resolveDetail({id:'r1',tasks:[]});
  await opening;
  assert.equal(screen.detail,null);
  assert.equal(screen.stopFn,null);
});

test('an older detail response cannot overwrite a newer event',async()=>{
  let resolveDetail;
  const detail=new Promise(resolve=>{resolveDetail=resolve;});
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:()=>detail});
  screen.teamId='t1';screen.runId='r1';
  screen.detail={tasks:[{id:'a',status:'running'}]};
  const reading=screen.refetch();
  screen.lastSeq=2;
  screen.applyEvent({type:'task_completed',payload:{taskId:'a'}});
  resolveDetail({tasks:[{id:'a',status:'running'}]});
  await reading;
  clearTimeout(screen.refetchTimer);
  assert.equal(screen.detail.tasks[0].status,'completed');
});

test('an older detail response cannot overwrite a meta-only run transition',async()=>{
  let resolveDetail;
  const detail=new Promise(resolve=>{resolveDetail=resolve;});
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:()=>detail});
  screen.teamId='t1';screen.runId='r1';
  screen.detail={status:'dispatching',tasks:[]};
  const reading=screen.refetch();
  screen._lastMetaJSON='{"status":"waiting_input"}';
  screen.detail.status='waiting_input';
  resolveDetail({status:'dispatching',tasks:[]});
  await reading;
  clearTimeout(screen.refetchTimer);
  assert.equal(screen.detail.status,'waiting_input');
});

test('run control actions are disabled in flight and confirm success',async()=>{
  let resolveAction;
  const action=new Promise(resolve=>{resolveAction=resolve;});
  const posts=[];
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async(url,options={})=>{
    if(options.method==='POST'){posts.push(url);return action;}
    throw Object.assign(Error('not found'),{status:404});
  }});
  screen.teamId='t1';screen.runId='r1';screen.team=team;
  screen.detail={id:'r1',teamId:'t1',status:'dispatching',version:1,tasks:[]};
  screen.render();
  assert.equal(screen.actionBusy,false);
  const running=screen.postAction('pause');
  assert.equal(screen.actionBusy,true);
  const buttons=find(screen.root,'team-run-actions')[0].children.filter(node=>node.tag==='button');
  assert.ok(buttons.length>=2);
  assert.equal(buttons.every(node=>node.disabled),true,'busy 时整排控制按钮必须禁用');
  assert.equal(posts.length,1);
  // 第二次点击在 busy 期间应被直接丢弃。
  await screen.postAction('pause');
  assert.equal(posts.length,1);
  resolveAction({...screen.detail,status:'paused'});
  await running;
  assert.equal(screen.actionBusy,false);
  assert.match(text(screen.root),/Run paused/);
});

test('task card flags edits inside forbidden paths with the same rules as the gateway',()=>{
  const {teamForbiddenPathHits}=require('../web/team.js');
  const task={forbiddenPaths:['internal/auth/','./go.mod'],result:{touchedPaths:['internal/auth/token.go','internal/authz/x.go','go.mod','web/app.js']}};
  assert.deepEqual(teamForbiddenPathHits(task),['internal/auth/token.go','go.mod']);
  assert.deepEqual(teamForbiddenPathHits({forbiddenPaths:['go.mod'],result:{touchedPaths:['web/app.js']}}),[]);
  assert.deepEqual(teamForbiddenPathHits({result:{touchedPaths:['go.mod']}}),[]);
  assert.deepEqual(teamForbiddenPathHits({forbiddenPaths:['go.mod'],result:'旧结果'}),[]);
});

test('agent-written text renders as markdown, falling back to source only before the renderer loads',()=>{
  const {renderTeamGoalReview,renderTeamQuestionCard}=require('../web/team.js');
  const screen=new TeamRunScreen({root:new FakeNode('div'),request:async()=>({})});
  screen.team=team;screen.detail={id:'r1',status:'completed',tasks:[],workspace:{}};
  const markdown='### 结论\n\n**通过**';
  const render=()=>({
    task:screen.renderTask({id:'t1',memberId:'buddy',status:'completed',result:{result:markdown,resultChars:markdown.length}}),
    question:renderTeamQuestionCard({id:'q1',status:'open',kind:'question',summary:markdown},{state:{},decide:async()=>{}}),
    goal:renderTeamGoalReview(feedbackOutcome({result:{text:markdown}})),
  });
  const classes=root=>root.querySelectorAll('*').map(node=>node.tag+'.'+node.className);
  global.renderMarkdown=(node,text)=>{node.textContent='rendered:'+text;};
  try{
    const {task,question,goal}=render();
    assert.ok(classes(task).includes('div.message-body team-markdown-body task-result-markdown'),classes(task).join(' '));
    assert.ok(classes(question).includes('div.message-body team-markdown-body'),classes(question).join(' '));
    assert.ok(classes(goal).includes('div.message-body team-markdown-body'),classes(goal).join(' '));
    for(const root of [task,question,goal])assert.ok(!classes(root).some(name=>name.startsWith('pre.')&&text(root).includes(markdown)),'不应再以 pre 显示 Markdown 源文');
  }finally{delete global.renderMarkdown;}
  // 渲染器尚未加载：退回原文 pre，不丢内容。
  const {task}=render();
  assert.ok(classes(task).includes('pre.task-result-text'));
});

test('last update echoes localize templates and keep dynamic values',()=>{
  const {teamLastUpdateText}=require('../web/team.js');
  const cases=[
    [{template:'任务 {task} 已完成',params:{task:'lead-d1-2'},summary:'任务 lead-d1-2 已完成'},'Task lead-d1-2 completed'],
    [{template:'{member} 开始执行 {task}',params:{task:'t1',member:'ZCode · low'}},'ZCode · low started t1'],
    [{template:'运行停滞：{stall} · {member}',params:{stall:'member_running',member:'Kimi'}},'Run stalled: '+BridgeI18n.t('成员任务长时间未回报')+' · Kimi'],
    [{template:'等待处理：{stopReason}',params:{stopReason:'budget_exhausted'}},'Waiting for action: '+teamRunStopReasonText({stopReason:'budget_exhausted'})],
    [{template:'状态：{status}',params:{status:'dispatching'}},'Status: '+BridgeI18n.t('执行中')],
    [{template:'本轮执行已结束'},'Execution ended'],
    // 旧数据只有中文整句：按整句查词条。
    [{summary:'运行已暂停'},'Run paused'],
  ];
  for(const [update,want] of cases){
    const got=teamLastUpdateText(update);
    assert.equal(got,want);
    assert.doesNotMatch(got,/[一-鿿]/,got);
  }
});
