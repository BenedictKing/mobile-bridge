'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

function fixture(){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('let switchingExecution=false;'),end=source.indexOf("$('reconnect').onclick=",start);
  const nodes=new Map(),calls=[];
  const context={currentId:'original',currentHost:'local',state:{agent:'codex',host:'local',executionTarget:'desktop',executionOwner:'',executionSwitchSupported:true},sending:false,
    $:id=>{if(!nodes.has(id))nodes.set(id,{textContent:'',hidden:false,disabled:false});return nodes.get(id);},
    t:value=>value,chatProjectLabel:()=> 'Project',usesDesktopRuntime:view=>view.executionTarget==='desktop',
    sessionUrl:(id,action)=>id+'/'+action,api:async(url,payload)=>{calls.push({url,payload});return context.state;},
    renderState:view=>{context.state=view;},toast:()=>{},
  };
  vm.createContext(context);vm.runInContext(source.slice(start,end),context);
  return {context,nodes,calls};
}

test('execution target stays visible without implying a connected writer',()=>{
  const {context,nodes}=fixture();
  context.state.executionTarget='cli';context.renderExecutionState(context.state);
  assert.match(nodes.get('execution-status').textContent,/网关 Codex CLI.*未连接/);
  assert.equal(nodes.get('execution-switch').textContent,'交给桌面执行');
});

test('connection failure explains the blocked writer and offers execution details without sending',()=>{
  const {context,nodes,calls}=fixture();
  const failure='其他 Codex 客户端仍占用此聊天';
  context.state={...context.state,executionTarget:'cli',connected:false,connectionError:failure};
  context.renderExecutionState(context.state);
  assert.match(nodes.get('execution-status').textContent,/网关 Codex CLI.*连接失败/);
  assert.equal(nodes.get('execution-connection-error').textContent,failure);
  assert.equal(nodes.get('choose-execution').hidden,false);
  let opened=0;context.$('chat-details-button').click=()=>opened++;
  nodes.get('choose-execution').onclick();
  assert.equal(opened,1);assert.equal(calls.length,0);
  for(const patch of [{connected:true,connectionError:''},{connected:false,connectionError:''},{agent:'kimi'},{host:'ssh'},{executionSwitchSupported:false}]){
    context.renderExecutionState({...context.state,...patch});
    assert.equal(nodes.get('choose-execution').hidden,true);
  }
});

test('chat status only labels states that need attention, never the connection',()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function syncChatStatus('),end=source.indexOf('\n}',start)+2;
  let label;
  const context={setChatStatus:value=>{label=value;}};
  vm.createContext(context);vm.runInContext(source.slice(start,end),context);
  for(const view of [{connected:false,connectionError:'writer conflict'},{connected:false},{connected:true},{connecting:true},{loadingHistory:true}]){
    context.syncChatStatus(view);assert.equal(label,'',JSON.stringify(view));
  }
  context.syncChatStatus({connected:true,status:'active'});assert.equal(label,'运行中');
  context.syncChatStatus({connected:true,status:'active',requests:[{id:1}]});assert.equal(label,'等待回应');
  context.syncChatStatus({connected:false,recordedTurnOpen:true});assert.equal(label,'最近回合尚无结束记录');
  context.syncChatStatus({archived:true});assert.equal(label,'已归档');
});

test('terminal Codex CLI keeps its label and hands off to the gateway',async()=>{
  const {context,nodes,calls}=fixture();
  context.state.executionTarget='terminal';
  context.renderExecutionState(context.state);
  assert.equal(nodes.get('chat-context').textContent,'Project · 终端 Codex CLI');
  assert.match(nodes.get('execution-status').textContent,/终端 Codex CLI.*未连接/);
  assert.equal(nodes.get('execution-switch').textContent,'交给网关执行');
  await nodes.get('execution-switch').onclick();
  assert.equal(calls[0].payload.target,'cli');
});

test('chat header context names project, host and agent for every agent',()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function chatProjectLabel('),end=source.indexOf('\n',source.indexOf('function chatContextLabel(',start))+1;
  const labels={codex:'Codex',claude:'Claude',zcode:'ZCode'};
  const context={listRows:[],currentId:'c1',currentHost:'local',t:value=>value,BridgeI18n:{agentTag:(kind,label)=>label||labels[kind]||''}};
  vm.createContext(context);vm.runInContext(source.slice(start,end),context);
  assert.equal(context.chatContextLabel({agent:'codex',host:'local',cwd:'/w/feed-docs',executionTarget:'cli'}),'feed-docs · 此电脑 · Codex');
  assert.equal(context.chatContextLabel({agent:'claude',host:'local',cwd:'/w/mobile-bridge'}),'mobile-bridge · 此电脑 · Claude');
  assert.equal(context.chatContextLabel({agent:'zcode',host:'ssh',hostLabel:'la1',projectName:'ccx'}),'ccx · la1 · ZCode');
  assert.equal(context.chatContextLabel({host:'local',cwd:'/w/x'}),'x · 此电脑');
  // 桌面 App 的聊天与 CLI 同类型，名称以网关按来源给出的为准。
  assert.equal(context.chatContextLabel({agent:'workbuddy',agentLabel:'WorkBuddy',host:'local',cwd:'/w/zcode'}),'zcode · 此电脑 · WorkBuddy');
});

test('handoff sends only the execution operation and preserves the message draft',async()=>{
  const {context,nodes,calls}=fixture();
  context.$('message').value='unsent draft';
  await nodes.get('execution-switch').onclick();
  assert.equal(calls[0].url,'original/execution');
  assert.equal(calls[0].payload.target,'cli');
  assert.equal(calls.some(call=>call.url.endsWith('/send')||call.url.endsWith('/reconnect')),false);
  assert.equal(nodes.get('message').value,'unsent draft');
});

test('handoff completion cannot overwrite a newer chat selection',async()=>{
  const {context,nodes}=fixture();let complete;
  context.api=()=>new Promise(resolve=>{complete=resolve;});
  const operation=nodes.get('execution-switch').onclick();
  context.currentId='newer';context.state={...context.state,title:'newer'};
  complete({executionTarget:'cli'});await operation;
  assert.equal(context.state.title,'newer');
});

test('running, approval and queued or unknown messages disable handoff',()=>{
  const {context,nodes}=fixture();
  for(const patch of [{status:'active'},{requests:[{}]},{submissions:[{status:'queued'}]},{submissions:[{status:'unknown'}]}]){
    context.renderExecutionState({...context.state,...patch});
    assert.equal(nodes.get('execution-switch').disabled,true);
  }
  context.renderExecutionState({...context.state,submissions:[{status:'failed'}]});
  assert.equal(nodes.get('execution-switch').disabled,false);
});

test('ACP and remote chats do not expose Codex handoff',()=>{
  const {context,nodes}=fixture();
  for(const patch of [{agent:'kimi'},{host:'ssh'},{executionSwitchSupported:false}]){
    context.renderExecutionState({...context.state,...patch});
    assert.equal(nodes.get('execution-control').hidden,true);
  }
});

test('terminal can request desktop directly without sending or claiming a gateway writer',async()=>{
  const {nodes,context,calls}=fixture();context.state.executionTarget='terminal';
  context.renderExecutionState(context.state);
  assert.equal(nodes.get('execution-desktop').hidden,false);
  await nodes.get('execution-desktop').onclick();
  assert.equal(calls[0].payload.target,'desktop');assert.equal(calls.length,2);
  assert.equal(calls[1].payload,undefined);
});

test('desktop to terminal keeps the same ID and only prepares a resume command',async()=>{
  const {nodes,context,calls}=fixture();
  context.renderExecutionState(context.state);
  assert.equal(nodes.get('execution-terminal').hidden,false);
  context.state.executionTarget='terminal';
  await nodes.get('execution-terminal').onclick();
  assert.equal(calls[0].payload.target,'terminal');assert.equal(calls.length,2);
  assert.equal(nodes.get('terminal-command').textContent,'codex resume original');
  assert.equal(nodes.get('terminal-resume').hidden,false);
  assert.equal(nodes.get('execution-terminal').hidden,true);
});
