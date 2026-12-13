'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');
const {WorkModes}=require('../web/modes.js');
const {PendingCommands,MemoryStorage}=require('./helpers/pending_commands.js');
const {ComposerDrafts}=require('../web/drafts.js');

class Node {
  constructor(tag='div') {this.tag=tag;this.children=[];this.hidden=false;this.disabled=false;this.value='';this.textContent='';this.open=false;this.dataset={};this.attributes={};this.classList={toggle(){}};}
  append(...children){this.children.push(...children);}
  replaceChildren(...children){this.children=[...children];}
  get firstElementChild(){return this.children[0];}
  querySelector(){return this.option||null;}
  querySelectorAll(){return this.items||[];}
  setAttribute(name,value){this.attributes[name]=value;}
  focus(){}
}

function setup(provider='gateway'){
  const values=new Map(),calls=[];
  const storage={getItem:key=>values.get(key)||null,setItem:(key,value)=>values.set(key,value),removeItem:key=>values.delete(key)};
  const select=new Node('select');select.option=new Node('option');
  const items=['default','plan','goal'].map(workMode=>Object.assign(new Node('button'),{dataset:{workMode}}));
  const control=new Node('div');control.items=items;
  const root=new Node(),toggle=new Node('button');
  global.document={createElement:tag=>new Node(tag),createElementNS:(ns,tag)=>new Node(tag)};
  global.BridgeI18n={t:value=>value,locale:()=>"zh-CN"};
  global.BridgeIcons=require('../web/icons.js');
  const modes=new WorkModes({select,control,goalRoot:root,goalToggle:toggle,storage,newId:()=>"op-1",
    onStatus:async payload=>calls.push(payload),onCancel:async()=>{},onEdit:async()=>{},onContinue:async()=>{},onComplete:async()=>{},onReview:async payload=>calls.push(payload)});
  modes.open('chat');
  modes.render({host:'local',status:'idle',capabilities:['goals'],goalRuntimeAvailable:true,
    goal:{provider,goalId:'goal-1',objective:'整理仓库',status:'waiting_review',revision:7,autoStepsUsed:1,autoStepsLimit:5}},'send',false);
  return {modes,root,calls,select,items};
}

test('gateway Goal actions carry state and revision for CAS',async()=>{
  const {modes,calls}=setup();
  await modes.setStatus('paused');
  assert.equal(calls.length,1);
  assert.equal(calls[0].id,'op-1');
  assert.equal(calls[0].expectedState,'waiting_review');
  assert.equal(calls[0].revision,7);
});

test('native Goal actions keep their existing request shape',async()=>{
  const {modes,calls}=setup('native');
  await modes.setStatus('paused');
  assert.equal(Object.hasOwn(calls[0],'expectedState'),false);
  assert.equal(Object.hasOwn(calls[0],'revision'),false);
});

test('waiting-review Goal offers manual decision controls',()=>{
  const {root}=setup();
  const actions=root.firstElementChild.children.find(node=>node.className==='goal-actions');
  assert.ok(actions);
  assert.ok(actions.children.some(node=>node.textContent==='人工继续一轮'));
  assert.ok(actions.children.some(node=>node.textContent==='标记完成'));
});

test('unknown delivery requires an explicit verified review action',async()=>{
  const {modes,root,calls}=setup();
  modes.render({...modes.view,goal:{...modes.view.goal,status:'outcome_unknown'}},'send',false);
  const actions=root.firstElementChild.children.find(node=>node.className==='goal-actions');
  const review=actions.children.find(node=>node.textContent==='已核实，进入复核');
  assert.ok(review);
  await review.onclick();
  assert.equal(calls[0].verified,true);
  assert.equal(calls[0].expectedState,'outcome_unknown');
  assert.equal(calls[0].revision,7);
});

test('running replies explain why Goal cannot be selected',()=>{
  const {modes,select}=setup();
  modes.render({host:'local',status:'active',capabilities:['goals'],goalRuntimeAvailable:true},'steer',false);
  assert.equal(select.option.disabled,true);
  assert.equal(select.option.title,'当前回复结束后可开启目标模式');
});

test('segmented mode control keeps selection and exposes gateway Goal on remote hosts without helper copy',()=>{
  const {modes,select,items}=setup();
  modes.render({host:'ssh',status:'idle',capabilities:['goals'],goalRuntimeAvailable:true},'send',false);
  assert.equal(items[2].hidden,false);
  assert.equal(items[2].disabled,false);
  items[1].onclick();
  assert.equal(modes.storage.getItem('work-mode:chat'),'plan');
  assert.equal(select.value,'plan');
  assert.equal(items[1].attributes['aria-pressed'],'true');
  assert.equal(items[1].title,'');
  assert.equal(items[2].title,'');
});

function goalCommandSuggestions(view){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('const COMPACT_PREF_LABELS='),end=source.indexOf('// parseCompactCommand',start);
  // compactDefault 是网关保存的默认压缩档（app.js 上方由 loadUserSettings 写入），这里按「还没读到」注入。
  const context={window:{},currentTeam:null,state:view,t:value=>value,compactDefault:''};
  vm.runInNewContext(source.slice(start,end),context);
  return context.composerCommandRows('goal');
}

test('/goal suggestion follows gateway capability for remote sessions',()=>{
  const view={host:'ssh',capabilities:['goals'],goalRuntimeAvailable:true};
  assert.ok(goalCommandSuggestions(view).some(row=>row.token==='/goal '));
  assert.equal(goalCommandSuggestions({...view,goalRuntimeAvailable:false}).some(row=>row.token==='/goal '),false);
  assert.equal(goalCommandSuggestions({...view,capabilities:[]}).some(row=>row.token==='/goal '),false);
});

function goalComposer({active=false,host='local'}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const goalStart=source.indexOf('function parseGoalCommand'),goalEnd=source.indexOf('function compactInstructions',goalStart);
  const submitStart=source.indexOf("$('composer').onsubmit="),submitEnd=source.indexOf("$('message').onkeydown",submitStart);
  const steerGuard=source.slice(source.indexOf('function canSteerCurrentTurn('),source.indexOf('function syncSendButton()'));
  const composerStart=source.indexOf('function composerFields()'),composerEnd=source.indexOf('function loadComposerDraft(',composerStart);
  const receiptStart=source.indexOf('function clearComposerDraft('),receiptEnd=source.indexOf('async function runShellSubmission',receiptStart);
  const nodes={composer:new Node('form'),message:Object.assign(new Node('textarea'),{selectionStart:0,selectionEnd:0}),'work-mode':new Node('select'),'send-mode':new Node('select'),send:new Node('button'),'send-error':new Node()};
  nodes['work-mode'].option=Object.assign(new Node('option'),{disabled:active,hidden:false});nodes['send-mode'].value='send';
  const values=new Map(),calls=[],drafts=new ComposerDrafts(new MemoryStorage(),'instance');
  const context={
    $:id=>nodes[id],t:value=>value,BridgeI18n:{locale:()=> 'zh-CN'},window:{BridgePresentation:{resizeMessage(){},showError(){}}},
    sending:false,currentId:'chat',currentHost:host,currentTeam:null,state:{host,status:active?'active':'idle',capabilities:['goals'],goalRuntimeAvailable:true},
    closeSkillSuggestions(){},parseCompactCommand:()=>null,parseMigrateCommand:()=>null,attachments:{ready:()=>true,ids:()=>[],names:()=>[],setLocked(){},clear(){}},
    invalidSkills:new Set(),selectedSkills:new Set(),sessionStorage:{getItem:key=>values.get(key)||null,setItem:(key,value)=>values.set(key,value),removeItem:key=>values.delete(key)},
    workModes:{selection:null,value:mode=>mode==='steer'?null:nodes['work-mode'].value,render(){},submitted(){}},
    chatKey:()=> host+'|chat',sessionUrl:()=> '/api/sessions/chat/send?host='+host,uuid:()=> 'request-1',
    composerDrafts:drafts,
    api:async(path,body)=>{calls.push({path,body});return{status:'accepted'};},bumpRecency(){},renderSkillPills(){},renderQueue(){},startLocalSend(){},finishLocalSend(){},finishObservedLocalSend(){return false;},showLocalSendError(){},composerSendsInFlight:new Set(),toast(){},syncSendButton(){},
  };
  context.window.BridgePendingCommands=new PendingCommands(new MemoryStorage(),context.sessionStorage);
  vm.runInNewContext(source.slice(goalStart,goalEnd)+'\n'+source.slice(composerStart,composerEnd)+'\n'+source.slice(receiptStart,receiptEnd)+'\n'+steerGuard+'\n'+source.slice(submitStart,submitEnd),context);
  return{nodes,calls,context};
}

test('/goal submits its objective through the real composer path',async()=>{
  const {nodes,calls,context}=goalComposer();
  nodes.message.value='/goal 完成迁移\n并运行测试';
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(calls.length,1);
  assert.equal(calls[0].body.text,'完成迁移\n并运行测试');
  assert.equal(calls[0].body.workMode,'goal');
  assert.equal(calls[0].body.mode,'send');
  assert.equal(nodes.message.value,'');
  assert.equal(context.workModes.selection,'goal');
});

test('an accepted send keeps a newer draft typed while its ACK was pending',async()=>{
  const {nodes,context}=goalComposer();let acknowledge;
  context.api=()=>new Promise(resolve=>{acknowledge=resolve;});
  nodes.message.value='原消息';
  const submission=context.$('composer').onsubmit({preventDefault(){}});
  nodes.message.value='后来输入';context.saveDraft();
  acknowledge({status:'accepted'});await submission;
  assert.equal(nodes.message.value,'后来输入');
  assert.equal(context.composerDrafts.load('chat','local').text,'后来输入');
  assert.equal(context.composerDrafts.load('chat','local').revision,2);
});

test('a failed duplicate receipt keeps the composer draft and reports failure',async()=>{
  const {nodes,context}=goalComposer();
  context.window.BridgePresentation.showError=()=>{};
  context.api=async()=>({status:'failed',duplicate:true,id:'request-1'});
  nodes.message.value='原消息';
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(nodes.message.value,'原消息');
  assert.equal(context.composerDrafts.load('chat','local').text,'原消息');
  assert.match(nodes['send-error'].textContent,/消息尚未送达/);
});

test('an accepted send preserves a same-text draft with a newer selection revision',async()=>{
  const {nodes,context}=goalComposer();
  let acknowledge;
  context.api=()=>new Promise(resolve=>{acknowledge=resolve;});
  nodes.message.value='同一正文';
  const send=context.$('composer').onsubmit({preventDefault(){}});
  context.composerDrafts.save('chat','local',{text:'同一正文',selectionStart:2,selectionEnd:2,workMode:'default',skills:[]});
  acknowledge({status:'accepted'});
  await send;
  assert.equal(nodes.message.value,'同一正文');
  assert.equal(context.composerDrafts.load('chat','local').selectionStart,2);
});

test('submitting again with the same operation id does not transfer ownership to a newer draft',async()=>{
  const {nodes,context}=goalComposer();
  const ids=[];
  context.uuid=()=>`send-${ids.length+1}`;
  context.api=async(path,body)=>{
    ids.push(body.id);
    return {status:ids.length===1?'unknown':'accepted',duplicate:true};
  };
  nodes.message.value='同一正文';
  await nodes.composer.onsubmit({preventDefault(){}});
  nodes.message.selectionStart=nodes.message.selectionEnd=2;
  context.saveDraft();
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.deepEqual(ids,['send-1','send-1']);
  assert.equal(nodes.message.value,'同一正文');
  assert.equal(context.composerDrafts.load('chat','local').revision,2);
});

test('/goal submits on remote hosts when the gateway advertises Goal fallback',async()=>{
  const {nodes,calls}=goalComposer({host:'ssh'});
  nodes.message.value='/goal 完成远端任务';
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(calls.length,1);
  assert.equal(calls[0].path,'/api/sessions/chat/send?host=ssh');
  assert.equal(calls[0].body.workMode,'goal');
});

test('bare /goal only selects Goal and active replies reject the command',async()=>{
  const bare=goalComposer();bare.nodes.message.value='/goal';
  await bare.nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(bare.calls.length,0);
  assert.equal(bare.nodes['work-mode'].value,'goal');
  assert.equal(bare.nodes.message.value,'');
  const active=goalComposer({active:true});active.nodes.message.value='/goal 不应发送';
  await active.nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(active.calls.length,0);
  assert.equal(active.nodes['send-error'].textContent,'当前回复结束后可开启目标模式');
});


test('Goal starts collapsed and expands to its objective and controls',()=>{
  const {modes,root}=setup(),details=root.firstElementChild;
  assert.equal(details.tag,'details');
  assert.equal(details.open,false);
  assert.equal(root.children.some(node=>node.className==='goal-actions'),false);
  assert.equal(details.children[1].className,'goal-objective');
  assert.equal(details.children[1].textContent,'整理仓库');
  assert.ok(details.children.some(node=>node.className==='goal-actions'));
  details.open=true;
  modes.render(modes.view,'send',false);
  assert.equal(root.firstElementChild.open,true);
  assert.equal(root.firstElementChild.children[1].textContent,'整理仓库');
});

test('Goal status cannot be dismissed until it reaches a terminal state',()=>{
  const {modes,root}=setup();
  for(const status of ['active','dispatching','evaluating','waiting_input','waiting_review','outcome_unknown','paused','blocked','usageLimited','budgetLimited']){
    modes.render({...modes.view,goal:{...modes.view.goal,status}},'send',false);
    assert.equal(root.children.some(node=>node.className==='goal-close'),false,status);
  }
  for(const status of ['completed','cancelled','complete']){
    modes.render({...modes.view,goal:{...modes.view.goal,status}},'send',false);
    assert.equal(root.children.some(node=>node.className==='goal-close'),true,status);
  }
});

test('pending goal creation cannot be dismissed before confirmation',()=>{
  const {modes,root}=setup();
  modes.render({...modes.view,goal:null,goalSubmission:{id:'request-1',status:'pending'}},'send',false);
  assert.equal(root.children.some(node=>node.className==='goal-close'),false);
  modes.render({...modes.view,goal:null,goalSubmission:{id:'request-1',status:'unknown'}},'send',false);
  assert.equal(root.children.some(node=>node.className==='goal-close'),true);
});

function maintenanceComposer(command,run){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const helperStart=source.indexOf('async function runComposerMaintenance'),helperEnd=source.indexOf('function renderState',helperStart);
  const submitStart=source.indexOf('function canSteerCurrentTurn('),submitEnd=source.indexOf("$('message').onkeydown",submitStart);
  const nodes={composer:new Node('form'),message:new Node('textarea'),'work-mode':new Node('select'),'send-mode':new Node('select'),send:new Node('button'),'send-label':new Node('span'),'send-error':new Node()};
  const values=new Map([['draft:local|chat','/migrate kimi']]),toasts=[];
  const context={
    $:id=>nodes[id],t:value=>value,window:{BridgePresentation:{resizeMessage(){}}},sending:false,currentId:'chat',currentHost:'local',currentTeam:null,
    state:{agent:'kimi',status:'idle',connected:true,agents:[{kind:'kimi'}]},attachments:{ready:()=>true,ids:()=>[]},toast:message=>toasts.push(message),
    closeSkillSuggestions(){},parsePlainCommand:()=>command,parseTeamCommand:()=>null,compactAvailable:()=>true,chatKey:()=> 'local|chat',composerDrafts:new ComposerDrafts(new MemoryStorage(),'instance'),
    sessionStorage:{getItem:key=>values.get(key)||null,setItem:(key,value)=>values.set(key,value),removeItem:key=>values.delete(key)},
    runMigrateCommand:run,runGatewayCompact:run,runNativeCompact:run,updateSkillSuggestions(){},
  };
  // runComposerMaintenance 用 saveDraft/clearComposerDraft 记录并清除草稿，与真实输入框共用同一实现。
  const composerStart=source.indexOf('function composerFields()'),composerEnd=source.indexOf('function loadComposerDraft(',composerStart);
  const clearStart=source.indexOf('function clearComposerDraft('),clearEnd=source.indexOf('function clearAcceptedComposer(',clearStart);
  Object.assign(context,{selectedSkills:new Set(),workModes:{selection:null,submitted(){}},renderSkillPills(){}});
  vm.runInNewContext(source.slice(composerStart,composerEnd)+'\n'+source.slice(clearStart,clearEnd)+'\n'+source.slice(helperStart,helperEnd)+'\n'+source.slice(submitStart,submitEnd),context);
  return{nodes,values,context,toasts};
}

test('maintenance commands show progress and clear the draft only after acceptance',async()=>{
  let accept;
  const flow=maintenanceComposer({kind:'migrate',agent:'kimi',scope:'main'},()=>new Promise(resolve=>{accept=resolve;}));
  flow.nodes.message.value='/migrate kimi';
  const pending=flow.nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(flow.context.sending,true);
  assert.equal(flow.nodes.send.dataset.pending,'true');
  assert.equal(flow.nodes.send.attributes['aria-busy'],'true');
  assert.equal(flow.nodes['send-label'].textContent,'正在提交…');
  assert.equal(flow.nodes.message.value,'/migrate kimi');
  accept(true);await pending;
  assert.equal(flow.nodes.message.value,'');
  assert.equal(flow.values.has('draft:local|chat'),false);
  assert.equal(flow.context.sending,false);
  assert.equal(flow.nodes.send.dataset.pending,'false');
  assert.equal(flow.nodes['send-label'].textContent,'发送');

  const failed=maintenanceComposer({kind:'native',scope:'main'},async()=>false);
  failed.nodes.message.value='/compress main';
  await failed.nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(failed.nodes.message.value,'/compress main');
  assert.equal(failed.values.has('draft:local|chat'),true);
  assert.equal(failed.nodes.send.dataset.pending,'false');
  const html=readFileSync(require.resolve('../web/index.html'),'utf8'),css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(html,/class="send-spinner" aria-hidden="true"/);
  assert.match(css,/#send\[data-pending=true\] \.send-spinner\{display:inline-block\}/);
});

test('composer leaves the running and pending-request guard to the native compaction runner',async()=>{
  for(const kind of ['migrate','gateway']){
    const flow=maintenanceComposer({kind,agent:'kimi',scope:'main'},async()=>true);
    flow.context.compactAvailable=()=>false;
    flow.context.state.status='active';flow.context.state.requests=[{id:'approval'}];
    flow.nodes.message.value=kind==='migrate'?'/migrate kimi':'/compress gateway';
    await flow.nodes.composer.onsubmit({preventDefault(){}});
    assert.equal(flow.nodes.message.value,'',kind);
    assert.deepEqual(flow.toasts,[],kind);
  }
  let nativeCalls=0;
  const native=maintenanceComposer({kind:'native',scope:'main'},async()=>{nativeCalls++;return true;});
  native.context.compactAvailable=()=>false;
  native.context.state.status='active';native.context.state.requests=[{id:'approval'}];
  native.nodes.message.value='/compress main';
  await native.nodes.composer.onsubmit({preventDefault(){}});
  // 运行中与待处理请求的拦截在 runNativeCompact 内（先恢复连接再判断，见 test_team_commands），输入框只负责转交。
  assert.equal(nativeCalls,1);
  assert.deepEqual(native.toasts,[]);
});

test('running composer sends through the queue without a send-mode menu',async()=>{
  const {nodes,calls}=goalComposer({active:true});
  nodes.message.value='继续处理';
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(calls.length,1);
  assert.equal(calls[0].body.mode,'queue');
  assert.equal(nodes['send-mode'].value,'queue');
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.equal(html.includes('id="send-menu-button"'),false);
  assert.equal(html.includes('id="send-mode-menu"'),false);
  assert.match(html,/<span id="send-label">发送<\/span>/);
});

test('explicit steer sends to a live Codex turn and keeps a disconnected draft',async()=>{
  const {nodes,calls,context}=goalComposer({active:true});
  Object.assign(context.state,{agent:'codex',connected:false,executionOwner:'desktop',capabilities:['steer']});
  nodes.message.value='补充本轮';
  const event={preventDefault(){},submitter:{id:'steer-current'}};
  await nodes.composer.onsubmit(event);
  assert.equal(calls.length,0);
  assert.equal(nodes.message.value,'补充本轮');
  context.state.connected=true;
  await nodes.composer.onsubmit(event);
  assert.equal(calls.length,1);
  assert.equal(calls[0].body.mode,'steer');
  assert.ok(!calls[0].body.workMode);
});

test('outcome_unknown Goal names when it lost track, what to check and which button fits each answer',()=>{
  const {modes,root}=setup();
  modes.render({...modes.view,goal:{...modes.view.goal,status:'outcome_unknown',stopReason:'dispatch outcome unknown',updatedAt:'2026-12-10T01:02:03Z'}},'send',false);
  const texts=[];
  const walk=node=>{if(node.textContent)texts.push(node.textContent);(node.children||[]).forEach(walk);};
  walk(root);
  const all=texts.join('\n');
  assert.match(all,/提示已发出但未确认送达/,'固定停止原因要换成可读文案，不能直出英文码');
  assert.doesNotMatch(all,/dispatch outcome unknown/);
  assert.match(all,/失联时间：.+ · 网关不会自动重发。/);
  assert.match(all,/核实方法：/);
  assert.match(all,/已核实，进入复核.+人工继续一轮/);
});
