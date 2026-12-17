'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');
const terminalRunStatuses=require('./helpers/team-terminal-statuses');

// 从 app.js 抽出命令面板的纯函数段（与 test_queue.js 的抽取惯例一致）。
// defaultCompact 模拟网关保存的默认压缩档：正式代码里是 app.js 上方的 compactDefault
// 变量（由 loadUserSettings 写入），这里直接作为全局量注入。
function extract({team=false,defaultCompact}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('const COMPACT_PROMPTS=');
  const end=source.indexOf('function compactGateway',start);
  assert.ok(start>=0&&end>start,'composer command block not found in app.js');
  const context={t:value=>value,currentId:'chat',compactChat:{busy:false},currentTeam:team,state:{id:'chat',agent:'kimi',agents:[{kind:'kimi'}]},compactDefault:defaultCompact||''};
  vm.runInNewContext(source.slice(start,end)+'\nthis.composerCommandRows=composerCommandRows;this.parseTeamCommand=parseTeamCommand;this.parseCompactCommand=parseCompactCommand;this.parsePlainCommand=parsePlainCommand;this.parseMigrateCommand=parseMigrateCommand;this.runMigrateCommand=runMigrateCommand;this.runGatewayCompact=runGatewayCompact;this.transcriptMaintenanceAvailable=transcriptMaintenanceAvailable;this.compactAvailable=compactAvailable;this.nativeCompactBlockReason=nativeCompactBlockReason;this.resolveDefaultCompact=resolveDefaultCompact;this.defaultCompactPreference=defaultCompactPreference;this.nativeCompactPrompt=nativeCompactPrompt;this.nativeCompactionDetails=nativeCompactionDetails;this.recoverNativeCompaction=recoverNativeCompaction;',context);
  return context;
}
const same=(actual,expected)=>assert.deepEqual(JSON.parse(JSON.stringify(actual)),expected);

test('team chat leaves maintenance and slash commands to TeamInput routing',()=>{
  const {parseTeamCommand}=extract({team:true});
  assert.equal(parseTeamCommand('/new'),null);
  assert.equal(parseTeamCommand('  /new \n'),null);
  assert.equal(parseTeamCommand('/compress'),null);
  assert.equal(parseTeamCommand('/compress main 继续实现'),null);
  assert.equal(parseTeamCommand('/migrate kimi'),null);
  assert.equal(parseTeamCommand('/new 现在'),null);
  assert.equal(parseTeamCommand('普通消息'),null);
  assert.equal(parseTeamCommand(''),null);
});

test('bare /compress follows the configured default level',()=>{
  same(extract().parseCompactCommand('/compress'),{kind:'native',scope:'main'});
  same(extract({defaultCompact:'bare'}).parseCompactCommand('/compress'),{kind:'native',scope:'bare'});
  same(extract({defaultCompact:'gateway-full'}).parseCompactCommand('/compress'),{kind:'gateway',scope:'full'});
  // 显式范围始终覆盖默认档；未知默认档回退 main。
  same(extract({defaultCompact:'bare'}).parseCompactCommand('/compress full'),{kind:'native',scope:'full'});
  same(extract({defaultCompact:'nope'}).defaultCompactPreference(),'main');
});

test('bare /compact always lets the current agent compact itself',()=>{
  // 不跟随默认档：默认档是网关或带说明的原生档时，/compact 仍原样交给 Agent。
  for(const defaultCompact of ['','main','latest','gateway','gateway-full'])
    same(extract({defaultCompact}).parseCompactCommand('/compact'),{kind:'native',scope:'bare'});
  const flow=extract({defaultCompact:'gateway'});
  same(flow.parseCompactCommand('/compact  先跑完测试'),{kind:'native',scope:'bare',instructions:'先跑完测试'});
  assert.equal(flow.nativeCompactPrompt('bare',''),'/compact');
  // 显式范围与 gateway 前缀照旧可用；/compactness 之类不是命令。
  same(flow.parseCompactCommand('/compact full'),{kind:'native',scope:'full'});
  same(flow.parseCompactCommand('/compact gateway full'),{kind:'gateway',scope:'full'});
  same(flow.parseCompactCommand('/compact gateway latest'),{kind:'gateway',scope:'latest'});
  same(flow.parseCompactCommand('/compact main 接着修'),{kind:'native',scope:'main',instructions:'接着修'});
  // 旧写法 /compress full|main|bare 仍是原生档。
  same(flow.parseCompactCommand('/compress main'),{kind:'native',scope:'main'});
  same(flow.parseCompactCommand('/compress bare'),{kind:'native',scope:'bare'});
  // 原生「最新」档已取消：不能把 latest 当作后续指示发给 Agent，提示改用网关。
  for(const text of ['/compact latest','/compress latest 继续','/compact latest\n继续'])
    assert.equal(flow.parseCompactCommand(text).kind,'unsupported',text);
  assert.match(flow.parseCompactCommand('/compact latest').message,/gateway latest/);
  assert.equal(flow.nativeCompactPrompt('latest',''),'');
  assert.equal(flow.parseCompactCommand('/compactness'),null);
  same(flow.parsePlainCommand('/compact'),{kind:'native',scope:'bare'});
});

test('encrypted native compaction automatically recovers once with equivalent gateway settings',async()=>{
  const flow=extract(),turnId='01a22136-aaaa-7df3-bd8c-e1f08612a78d';
  const recovery={turnId,requestId:turnId,prompt:flow.nativeCompactPrompt('main','继续补测试')};
  same(flow.nativeCompactionDetails(recovery),{scope:'main',instructions:'继续补测试',id:turnId});
  same(flow.nativeCompactionDetails({...recovery,prompt:'/compact'}),{scope:'main',instructions:'',id:turnId});
  // 升级前发出的原生「最新」压缩仍能按网关最新档恢复。
  same(flow.nativeCompactionDetails({...recovery,prompt:'/compact 只保留最新提问和结果，其余历史尽量压缩。'}),{scope:'latest',instructions:'',id:turnId});

  const calls=[],messages=[];
  flow.toast=message=>messages.push(message);
  flow.runGatewayCompact=async(...args)=>{calls.push(args);return true;};
  const view={id:'chat',nativeCompactionRecovery:recovery};
  assert.equal(await flow.recoverNativeCompaction(view),true);
  assert.equal(await flow.recoverNativeCompaction(view),false,'重复渲染不得再次创建目标');
  same(calls,[['main','继续补测试',turnId]]);
  assert.match(messages[0],/自动改用网关转录压缩/);
});

test('failed automatic gateway recovery does not retry in a loop',async()=>{
  const flow=extract(),turnId='01a22136-bbbb-7df3-bd8c-e1f08612a78d';
  let calls=0;flow.toast=()=>{};flow.runGatewayCompact=async()=>{calls++;return false;};
  const view={id:'chat',nativeCompactionRecovery:{turnId,requestId:turnId,prompt:flow.nativeCompactPrompt('full','')}};
  assert.equal(await flow.recoverNativeCompaction(view),false);
  assert.equal(await flow.recoverNativeCompaction(view),false);
  assert.equal(calls,1);
});

test('reopening the source after recovery stays on the source page',async()=>{
  const turnId='01a22136-bbbb-7df3-bd8c-e1f08612a78d';
  const view={id:'chat',host:'local',nativeCompactionRecovery:{turnId,requestId:turnId,prompt:'/compact'}};
  const saved=new Map();
  const storage={getItem:key=>saved.get(key),setItem:(key,value)=>saved.set(key,value)};
  async function open(source,localStorage){
    const page=extract();page.localStorage=localStorage;page.toast=()=>{};
    page.runGatewayCompact=async()=>true;
    return page.recoverNativeCompaction(source);
  }
  assert.equal(await open(view,storage),true);
  assert.equal(await open(view,storage),false);
  view.nativeCompactionRecovery.completed=true;
  assert.equal(await open(view,undefined),false,'a fresh client must honor the gateway receipt');
});

test('native compaction appends optional instructions without changing the bare prompt',()=>{
  const {nativeCompactPrompt}=extract();
  assert.equal(nativeCompactPrompt('bare',''),'/compact');
  assert.equal(nativeCompactPrompt('main','  继续补测试  '),'/compact 保留主要历史、当前目标、关键决策和最新结果，重点压缩执行过程与工具输出。\n\n压缩完成后，请按以下用户指示继续：\n继续补测试');
});

test('plain chats parse /new as new-chat, /new stays un-interceptable via compact',()=>{
  const {parsePlainCommand,parseCompactCommand}=extract();
  same(parsePlainCommand('/new'),{kind:'newchat',agent:''});
  same(parsePlainCommand('/new kimi'),{kind:'newchat',agent:'kimi'});
  assert.equal(parsePlainCommand('/new 顺便'),null);
  assert.equal(parsePlainCommand('/new 未启用agent'),null);
  assert.equal(parsePlainCommand('/new unknown-agent'),null,'未启用的 Agent 名不当作 /new 命令');
  same(parsePlainCommand('/compress'),{kind:'native',scope:'main'});
  assert.equal(parseCompactCommand('/new'),null);
});

test('plain /new creates a fresh title and inherits settings only',async()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const parseStart=source.indexOf('function parsePlainCommand'),parseEnd=source.indexOf('function compactInstructions',parseStart);
  const submitStart=source.indexOf("$('composer').onsubmit="),submitEnd=source.indexOf("$('message').onkeydown",submitStart);
  const nodes={composer:{},message:{value:'/new'}},calls=[],opened=[];
  const context={
    $:id=>nodes[id],t:value=>value,currentId:'old-chat',currentHost:'local',currentTeam:null,sending:false,
    state:{agent:'kimi',cwd:'/work',title:'旧对话标题'},closeSkillSuggestions(){},syncSendButton(){},
    attachments:{ready:()=>true,ids:()=>[]},uuid:()=> 'request-1',chatKey:(id,host)=>host+'|'+id,
    sessionStorage:{removeItem(){}},composerDrafts:{clear(){}},loadList:async()=>{},openChat:async(...args)=>opened.push(args),toast(){},
    api:async(path,body)=>{calls.push({path,body});return{id:'fresh-chat',host:'local'};},
  };
  vm.runInNewContext(source.slice(parseStart,parseEnd)+'\n'+source.slice(submitStart,submitEnd),context);
  await nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(calls.length,1);
  assert.equal(calls[0].path,'/api/sessions');
  same(calls[0].body,{id:'request-1',agent:'kimi',cwd:'/work',title:'新聊天',inheritFrom:'old-chat'});
  assert.notEqual(calls[0].body.title,context.state.title);
  same(opened,[['fresh-chat','local']]);
});

test('goal command parses objectives and is suggested only for capable plain chats',()=>{
  const flow=extract();
  same(flow.parsePlainCommand('/goal'),{kind:'goal',objective:''});
  same(flow.parsePlainCommand(' /goal  完成迁移\n并运行测试 '),{kind:'goal',objective:'完成迁移\n并运行测试'});
  assert.equal(flow.parsePlainCommand('/goalkeeper'),null);
  assert.equal(extract({team:true}).parseTeamCommand('/goal 团队目标'),null);
  flow.state={agent:'kimi',agents:[],host:'local',capabilities:['goals'],goalRuntimeAvailable:true};
  const rows=flow.composerCommandRows('goal');
  assert.equal(rows.length,1);
  assert.equal(rows[0].token,'/goal ');
  assert.equal(rows[0].label,'设定目标');
  flow.state.capabilities=[];
  assert.equal(flow.composerCommandRows('goal').length,0);
});

test('migrate command parses long and shorthand targets with multiline instructions',()=>{
  const flow=extract({team:true});
  flow.state={agent:'kimi',agents:[{kind:'kimi'},{kind:'zcode'},{kind:'codex'}]};
  same(flow.parsePlainCommand('/migrate zcode'),{kind:'migrate',agent:'zcode',scope:'main'});
  same(flow.parsePlainCommand('/migrate zcode full 继续补测试\n并修复失败项'),{kind:'migrate',agent:'zcode',scope:'full',instructions:'继续补测试\n并修复失败项'});
  same(flow.parsePlainCommand('/migrate'),{kind:'migrate',agent:'',scope:'main'});
  same(flow.parsePlainCommand('/zcode'),{kind:'migrate',agent:'zcode',scope:'main'});
  same(flow.parsePlainCommand('/zcode latest 继续补测试'),{kind:'migrate',agent:'zcode',scope:'latest',instructions:'继续补测试'});
  same(flow.parsePlainCommand('/codex main 接着实现'),{kind:'migrate',agent:'codex',scope:'main',instructions:'接着实现'});
  same(flow.parsePlainCommand('/kimi full 压缩后继续'),{kind:'migrate',agent:'kimi',scope:'full',instructions:'压缩后继续'});
  assert.equal(flow.parsePlainCommand('/unknown 普通消息'),null);
});

test('migrate command suggestions include the current agent as gateway compaction',()=>{
  const flow=extract();
  flow.state={agent:'kimi',agents:[{kind:'kimi',label:'Kimi'},{kind:'zcode',label:'ZCode'},{kind:'codex',label:'Codex'}]};
  const rows=flow.composerCommandRows('migrate');
  same(rows.map(row=>row.token),['/kimi','/zcode','/codex']);
  assert.match(rows[0].label,/当前 Agent 压缩并新建会话/);
  assert.match(rows[0].description,/网关创建压缩新会话并打开/);
  assert.match(rows[1].label,/ZCode/);
  assert.match(rows[1].description,/后续指示/);
});

test('transcript migration and gateway compaction allow an active source with pending requests',async()=>{
  const flow=extract();
  flow.state={id:'chat',agent:'kimi',status:'active',connected:true,readOnly:false,requests:[{id:'approval'}]};
  assert.equal(flow.transcriptMaintenanceAvailable(),true);
  assert.equal(flow.compactAvailable(),false);
  flow.state.status='idle';
  assert.equal(flow.transcriptMaintenanceAvailable(),true);
  assert.equal(flow.compactAvailable(),false);
  flow.state.requests=[];
  assert.equal(flow.compactAvailable(),true);
  flow.state.connected=false;
  assert.equal(flow.transcriptMaintenanceAvailable(),true);
  assert.equal(flow.compactAvailable(),true,'native compaction can reconnect the selected execution target');
  flow.state.connected=true;flow.state.readOnly=true;
  assert.equal(flow.transcriptMaintenanceAvailable(),true);
  assert.equal(flow.compactAvailable(),false);

  const calls=[];
  flow.currentId='chat';flow.currentTeam=null;flow.$=()=>({textContent:''});
  flow.migrateControl={migrate:async(...args)=>{calls.push(args);return true;}};
  flow.state.readOnly=false;flow.state.status='active';flow.state.requests=[{id:'approval'}];
  assert.equal(await flow.runGatewayCompact('main','继续实现'),true);
  same(calls,[['kimi','main','compact',{instructions:'继续实现'}]]);
});

test('native compaction explains each blocker and allows reconnecting loaded history',()=>{
  const flow=extract();
  for(const [patch,reason] of [
    [{},''],[{status:'notLoaded'},''],[{loadingHistory:true},'会话历史尚未就绪，暂时无法压缩'],
    [{readOnly:true},'当前会话为只读，无法执行原生压缩'],
    [{readOnly:true,readOnlyHint:'此聊天已归档'},'此聊天已归档'],
    [{requests:[{id:'approval'}]},'当前会话有待处理请求，请先处理后再压缩'],
    [{status:'active'},'当前会话正在运行，请等待本轮结束后再压缩'],
    [{connected:true,status:'notLoaded'},'会话状态尚未就绪，暂时无法原生压缩'],
  ]){
    flow.state={agent:'codex',connected:false,status:'idle',requests:[],...patch};
    assert.equal(flow.nativeCompactBlockReason(),reason);
    assert.equal(flow.compactAvailable(),!reason);
  }
});

test('migrate command validates the target and delegates with instructions',async()=>{
  const flow=extract(),calls=[],messages=[];
  flow.toast=message=>messages.push(message);
  flow.state={id:'chat',agent:'kimi',status:'active',connected:true,readOnly:false,requests:[{id:'approval'}],agents:[{kind:'kimi'},{kind:'zcode'}]};
  flow.migrateControl={migrate:async(...args)=>{calls.push(args);return true;}};
  assert.equal(await flow.runMigrateCommand({agent:'',scope:'main'}),false);
  assert.equal(await flow.runMigrateCommand({agent:'codex',scope:'main'}),false);
  assert.equal(calls.length,0);
  assert.match(messages[0],/^用法：\/migrate/);
  assert.match(messages[1],/未启用/);
  assert.equal(await flow.runMigrateCommand({agent:'kimi',scope:'full',instructions:'压缩后继续'}),true);
  assert.equal(await flow.runMigrateCommand({agent:'zcode',scope:'latest',instructions:'继续完成剩余测试'}),true);
  same(calls,[
    ['kimi','full','compact',{instructions:'压缩后继续'}],
    ['zcode','latest','migrate',{instructions:'继续完成剩余测试'}],
  ]);
});

test('command suggestions follow the chat mode',()=>{
  const team=extract({team:true}),plain=extract({team:false});
  const teamRows=team.composerCommandRows(''),plainRows=plain.composerCommandRows('');
  assert.equal(teamRows.length,0);
  // /new、原生三档 /compact、默认档 /compress、网关三档和当前 Agent 的迁移行，共 9 行。
  assert.equal(plainRows.length,9);
  assert.equal(plainRows[0].token,'/new');
  assert.match(plainRows[0].label,/新建会话/);
  // 默认档 main：/compress 打头，其后是等价的 /compact main、原生其余档位，网关族排最后。
  same(plainRows.slice(1,8).map(row=>row.token),
    ['/compress','/compact main','/compact','/compact full','/compress gateway','/compress gateway full','/compress gateway latest']);
  assert.match(plainRows.find(row=>row.token==='/compact').label,/Agent 自己压缩/);
  assert.ok(!plainRows.some(row=>/latest/.test(row.token)&&!row.token.startsWith('/compress gateway')),'原生不再列出最新档');
  // 默认档行展示当前生效档位。
  const customizedRows=extract({defaultCompact:'gateway-full'}).composerCommandRows('');
  const customized=customizedRows[1];
  assert.equal(customized.token,'/compress');
  assert.match(customized.description,/网关 · 完整/);
  // 默认档为网关时网关族前置，与默认档等价的显式写法紧跟 /compress。
  same(customizedRows.slice(1,8).map(row=>row.token),
    ['/compress','/compress gateway full','/compress gateway','/compress gateway latest','/compact','/compact full','/compact main']);
  same(extract({defaultCompact:'bare'}).composerCommandRows('').slice(1,5).map(row=>row.token),
    ['/compress','/compact','/compact full','/compact main']);
  // 网关三档齐全，描述按模式区分「换绑主控/并打开」。
  const gateways=plainRows.filter(row=>row.token.startsWith('/compress gateway'));
  assert.equal(gateways.length,3);
  assert.match(gateways.find(row=>row.token==='/compress gateway full').label,/完整/);
  assert.match(gateways[0].description,/并打开/);
  assert.equal(team.composerCommandRows('gateway').length,0);
  // 前缀与别名过滤：输入 compact 只出原生三档；旧写法 /compress full|main|bare 作为别名仍能筛出对应的 /compact 行。
  // 完整命中的命令排第一，其余仍按默认档自适应。
  same(plain.composerCommandRows('compact').map(row=>row.token),['/compact','/compact main','/compact full']);
  same(plain.composerCommandRows('compress').map(row=>row.token)[0],'/compress');
  // 命令本身前缀命中优先于旧别名命中：输入 compr / compress 时 /compress 系列排在 /compact 前面。
  for(const query of ['compr','compress'])
    same(plain.composerCommandRows(query).map(row=>row.token),
      ['/compress','/compress gateway','/compress gateway full','/compress gateway latest','/compact main','/compact','/compact full']);
  same(plain.composerCommandRows('comp').map(row=>row.token).slice(0,2),['/compress','/compact main']);
  same(plain.composerCommandRows('compress main').map(row=>row.token),['/compact main']);
  assert.equal(plain.composerCommandRows('gateway').length,3);
  same(plain.composerCommandRows('bare').map(row=>row.token),['/compact']);
  assert.equal(plain.composerCommandRows('nothing').length,0);
  assert.ok(plainRows.every(row=>row.label&&row.description),'rows need visible label and description');
});

test('enabled agents never push compression commands out of the suggestions',()=>{
  const flow=extract();
  flow.state={id:'chat',agent:'kimi',host:'local',capabilities:['goals'],goalRuntimeAvailable:true,
    agents:['acpagent','acpagent-review','claude','codex','dsh','kimi','mcode','opencode','workbuddy','zcode'].map(kind=>({kind,label:kind}))};
  // 固定不变的命令在前：/new、/goal 和 7 个压缩命令；随启用 Agent 增多的迁移快捷命令跟在后面。
  // 此前整表截断在 10 行，启用的 Agent 一多，压缩命令就被迁移行整个挤出列表。
  const tokens=flow.composerCommandRows('').map(row=>row.token);
  same(tokens.slice(0,9),[
    '/new','/goal ','/compress','/compact main','/compact','/compact full',
    '/compress gateway','/compress gateway full','/compress gateway latest',
  ]);
  same(tokens.slice(9),['/acpagent','/acpagent-review','/claude','/codex','/dsh','/kimi','/mcode','/opencode','/workbuddy','/zcode']);
});

function extractNewContext({runs=[],confirm=true,cancelError}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('async function teamContextState(');
  const end=source.indexOf('// 命令面板只服务普通会话',start);
  assert.ok(start>=0&&end>start,'team /new flow not found in app.js');
  const calls=[];
  const context={
    t:value=>value,encodeURIComponent,TEAM_TERMINAL_RUN_STATUSES:new Set(terminalRunStatuses),
    window:{confirm:message=>{calls.push(['confirm',message]);return confirm;}},
    teamChat:{
      refreshRun:()=>calls.push(['refresh']),
      resetWorkflow:(teamId,rows)=>calls.push(['reset',teamId,rows.map(run=>run.id)]),
    },
    teamRequest:async(path,options)=>{
      calls.push(['request',path,options]);
      if(path.endsWith('/runs'))return{runs};
      if(path.endsWith('/inputs?limit=1'))return{pendingCount:0};
      if(cancelError)throw cancelError;
      return{status:'cancelled'};
    },
    leadContextAction:async()=>{calls.push(['new']);return{sessionId:'fresh'};},
  };
  vm.runInNewContext(source.slice(start,end)+'\nthis.newTeamLeadContext=newTeamLeadContext;',context);
  return{run:()=>context.newTeamLeadContext({id:'team'},'old'),calls};
}

test('team /new cancels a confirmed parked run before switching lead',async()=>{
  const flow=extractNewContext({runs:[{id:'run-1',status:'waiting_input',version:7}]});
  assert.equal((await flow.run()).sessionId,'fresh');
  assert.deepEqual(flow.calls.map(call=>call[0]),['request','request','confirm','request','refresh','new','reset']);
  assert.deepEqual(JSON.parse(JSON.stringify(flow.calls[3])),['request','/api/teams/team/runs/run-1/cancel-parked',{method:'POST',body:{version:7}}]);
  assert.deepEqual(flow.calls[6],['reset','team',['run-1']]);
  assert.match(flow.calls[2][1],/取消该 Run/);
});

test('team /new keeps a parked run when confirmation is declined',async()=>{
  const flow=extractNewContext({runs:[{id:'run-1',status:'paused',version:4}],confirm:false});
  assert.equal(await flow.run(),null);
  assert.deepEqual(flow.calls.map(call=>call[0]),['request','request','confirm']);
});

test('team /new refuses an active run without cancelling it',async()=>{
  const flow=extractNewContext({runs:[{id:'run-1',status:'dispatching',version:3}]});
  await assert.rejects(flow.run(),/仍在执行/);
  assert.deepEqual(flow.calls.map(call=>call[0]),['request','request']);
});

test('team /new cannot cancel a parked run while TeamInputs are pending',async()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('async function teamContextState('),end=source.indexOf('// 命令面板只服务普通会话',start),calls=[];
  const context={
    t:value=>value,encodeURIComponent,TEAM_TERMINAL_RUN_STATUSES:new Set(terminalRunStatuses),
    window:{confirm:()=>{calls.push(['confirm']);return true;}},
    teamRequest:async path=>{calls.push(['request',path]);return path.endsWith('/runs')?{runs:[{id:'run-1',status:'paused',version:2}]}:{pendingCount:1};},
    teamChat:{refreshRun(){calls.push(['refresh']);}},leadContextAction:async()=>{calls.push(['new']);},
  };
  vm.runInNewContext(source.slice(start,end)+'\nthis.newTeamLeadContext=newTeamLeadContext;',context);
  await assert.rejects(context.newTeamLeadContext({id:'team'},'lead'),/待路由或等待处理/);
  assert.deepEqual(calls.map(call=>call[0]),['request','request']);
});

test('team /new does not switch lead when parked cancellation fails',async()=>{
  const flow=extractNewContext({runs:[{id:'run-1',status:'waiting_input',version:7}],cancelError:Error('版本冲突')});
  await assert.rejects(flow.run(),/版本冲突/);
  assert.deepEqual(flow.calls.map(call=>call[0]),['request','request','confirm','request']);
});
