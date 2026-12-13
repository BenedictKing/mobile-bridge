'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

class FakeNode {
  constructor(tag){this.tag=tag;this.children=[];this.dataset={};this.hidden=false;this.disabled=false;}
  append(...nodes){this.children.push(...nodes);}
  replaceChildren(...nodes){this.children=[...nodes];}
  querySelectorAll(selector){
    const matches=[];
    const visit=node=>{if(selector==='button'&&node.tag==='button')matches.push(node);for(const child of node.children)visit(child);};
    visit(this);
    return matches;
  }
}

function loadControl(overrides={},cryptoApi={randomUUID:()=>'request-id'}){
  const context={
    BridgeI18n:{t:value=>value,locale:()=>'zh-CN',agentLabel:value=>value},
    crypto:cryptoApi,
    document:{createElement:tag=>new FakeNode(tag)}
  };
  vm.runInNewContext(readFileSync(require.resolve('../web/migrate.js'),'utf8')+'\nthis.MigrateControl=MigrateControl;',context);
  const root=new FakeNode('div'),requests=[],busy=[],completed=[];
  const control=new context.MigrateControl({
    root,
    request:async body=>{requests.push(body);return {sent:true};},
    onMigrated:(...args)=>completed.push(args),
    onBusy:value=>busy.push(value),
    ...overrides
  });
  const view={id:'source',agent:'claude',agents:[{kind:'claude'},{kind:'codex'},{kind:'kimi'}]};
  control.render(view);
  return {control,root,requests,busy,completed,view};
}

test('migration stays busy until the target retry callback completes',async()=>{
  let finish;
  const retry=new Promise(resolve=>{finish=resolve;});
  const {control}=loadControl({onMigrated:()=>retry});
  const pending=control.migrate('codex');
  await Promise.resolve();
  assert.equal(control.busy,true);
  assert.equal(await control.migrate('codex'),undefined);
  finish();
  assert.equal(await pending,true);
  assert.equal(control.busy,false);
});

test('migration prepares with a UUID when randomUUID is unavailable',async()=>{
  const {root,requests}=loadControl({}, {getRandomValues(bytes){bytes.fill(1);return bytes;}});
  find(root,button=>button.dataset.agent==='codex').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  assert.equal(requests[0].phase,'prepare');
  assert.equal(requests[0].id,'01010101-0101-4101-8101-010101010101');
});

test('migration notices distinguish saved text from unconfirmed delivery',()=>{
  const context={BridgeI18n:{t:value=>value}};
  vm.runInNewContext(readFileSync(require.resolve('../web/migrate.js'),'utf8'),context);
  assert.equal(context.migrationNotice(null),'');
  assert.match(context.migrationNotice({state:'waiting_for_target',warning:'desktop unavailable'}),/正文已保存.*desktop unavailable/);
  assert.match(context.migrationNotice({state:'dispatching'}),/结果待确认.*不会自动重复发送/);
  assert.match(context.migrationNotice({state:'tracking_closed'}),/追踪已结束.*未确认.*不会重发/);
});

test('migration targets exclude the current agent',()=>{
  const {control,root}=loadControl();
  assert.deepEqual(Array.from(control.targets(),agent=>agent.kind),['codex','kimi']);
  assert.deepEqual(root.querySelectorAll('button').map(button=>button.dataset.agent),['codex','kimi']);
  assert.equal(root.children[0].textContent,'迁移到其他 Agent');
});

const CATALOG={models:[
  {id:'m1',name:'Model One',efforts:['low','high'],defaultEffort:'low'},
  {id:'m2',name:'Model Two',efforts:['medium','xhigh'],defaultEffort:'xhigh'}],currentEffort:'high'};
const find=(root,selector)=>root.querySelectorAll('button').find(selector);
function byClass(node,name,found=[]){if(node.className&&node.className.split(' ').includes(name))found.push(node);for(const child of node.children)byClass(child,name,found);return found;}

test('scope click prepares the target, then confirm migrates with the chosen settings',async()=>{
  const requests=[];
  const {control,root,completed}=loadControl({request:async body=>{requests.push(body);return body.phase==='prepare'?{catalog:CATALOG}:{sent:true};}});
  find(root,button=>button.dataset.agent==='codex').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  assert.equal(requests.length,1);
  assert.equal(requests[0].phase,'prepare');
  assert.equal(requests[0].agent,'codex');
  assert.equal(requests[0].scope,'main');
  assert.equal(completed.length,0);  // Nothing is migrated before the settings step.

  const [model]=byClass(root,'migrate-model'),[effort]=byClass(root,'migrate-effort');
  assert.deepEqual(Array.from(model.children,option=>option.value),['','m1','m2']);
  assert.equal(effort.disabled,true);  // No model chosen: the target keeps its defaults.
  model.value='m2';model.onchange();
  assert.deepEqual(Array.from(effort.children,option=>option.value),['medium','xhigh']);
  assert.equal(effort.value,'xhigh');  // The picked model's default effort.
  const [instructions]=byClass(root,'migrate-instructions');
  instructions.value='  继续补完测试并修复失败项  ';instructions.oninput();

  const accepted=await byClass(root,'migrate-start')[0].onclick();
  assert.equal(accepted,true);
  assert.equal(requests.length,2);
  assert.equal(requests[1].phase,undefined);
  assert.equal(requests[1].id,requests[0].id);  // Confirm reuses the prepared session.
  assert.equal(requests[1].model,'m2');
  assert.equal(requests[1].effort,'xhigh');
  assert.equal(requests[1].instructions,'继续补完测试并修复失败项');
  assert.equal(completed[0][3],'migrate');
});

test('migrating on target defaults sends no model or effort',async()=>{
  const requests=[];
  const {root}=loadControl({request:async body=>{requests.push(body);return body.phase==='prepare'?{catalog:CATALOG}:{sent:true};}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='full').onclick();
  await byClass(root,'migrate-start')[0].onclick();
  assert.equal('model' in requests[1],false);
  assert.equal('effort' in requests[1],false);
  assert.equal('instructions' in requests[1],false);
});

test('an empty or failed catalog still migrates, on the target defaults',async()=>{
  const requests=[];
  const {root}=loadControl({request:async body=>{requests.push(body);return body.phase==='prepare'?{catalog:{models:[],catalogError:'boom'}}:{sent:true};}});
  find(root,button=>button.dataset.agent==='codex').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  assert.equal(byClass(root,'migrate-model').length,0);
  await byClass(root,'migrate-start')[0].onclick();
  assert.equal(requests.length,2);
  assert.equal('model' in requests[1],false);
});

test('going back from the settings step abandons the prepared session',async()=>{
  const requests=[];
  const {control,root}=loadControl({request:async body=>{requests.push(body);return {catalog:CATALOG};}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='latest').onclick();
  byClass(root,'migrate-back')[0].onclick();
  assert.equal(requests.length,2);
  assert.equal(requests[1].phase,'abandon');
  assert.equal(requests[1].id,requests[0].id);
  assert.equal(requests[1].agent,'kimi');
  assert.equal(control.prepared,null);
  assert.equal(byClass(root,'migrate-scope').length,3);  // Back on the scope step.
});

test('a rejected confirm keeps the settings step so another model can be picked',async()=>{
  const errors=[],requests=[];
  const {control,root}=loadControl({
    onError:error=>errors.push(error.message),
    request:async body=>{requests.push(body);if(body.phase==='prepare')return {catalog:CATALOG};throw Error('此 Agent 不支持所选模型');}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  const [model]=byClass(root,'migrate-model');model.value='m1';model.onchange();
  const accepted=await byClass(root,'migrate-start')[0].onclick();
  assert.equal(accepted,false);
  assert.deepEqual(errors,['此 Agent 不支持所选模型']);
  assert.notEqual(control.prepared,null);
  assert.equal(byClass(root,'migrate-start').length,1);
  assert.equal(byClass(root,'migrate-model')[0].value,'m1');  // The choice survives the error.
});

test('switching to another chat abandons a prepared session',async()=>{
  const requests=[];
  const {control,root}=loadControl({request:async body=>{requests.push(body);return {catalog:CATALOG};}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  control.instructions='不要带到其他会话';
  control.render({id:'other',agent:'claude',agents:[{kind:'claude'},{kind:'codex'},{kind:'kimi'}]});
  assert.equal(requests.at(-1).phase,'abandon');
  assert.equal(control.prepared,null);
  assert.equal(control.instructions,'');
});

test('gateway compaction keeps its operation type and rejects duplicate submission',async()=>{
  let release;
  const {control,requests,busy,completed}=loadControl({request:body=>{requests.push(body);return new Promise(resolve=>{release=resolve;});}});
  const pending=control.migrate('claude','latest','compact',{instructions:'继续完成剩余测试'});
  await control.migrate('claude','full','compact');
  assert.equal(control.busy,true);
  assert.equal(requests.length,1);
  assert.equal(requests[0].agent,'claude');
  assert.equal(requests[0].scope,'latest');
  assert.equal(requests[0].instructions,'继续完成剩余测试');
  release({sent:true});
  await pending;
  assert.equal(completed[0][3],'compact');
  assert.deepEqual(busy,[true,false]);
  assert.equal(control.busy,false);
});

test('team gateway compaction carries its maintenance guard through migration',async()=>{
  const requests=[];
  const {control,root}=loadControl({request:async body=>{requests.push(body);return {sent:true};}});
  await control.migrate('claude','main','compact',{instructions:'压缩后继续',teamMaintenance:'compact',teamId:'team-1'});
  assert.equal(requests[0].teamMaintenance,'compact');
  assert.equal(requests[0].teamId,'team-1');
});

test('chat details keep migration before and outside the compaction section',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  const compact=html.match(/<section id="compact-control"[\s\S]*?<\/section>/)[0];
  assert(!compact.includes('id="migrate-control"'));
  assert.equal((compact.match(/data-gateway-compact=/g)||[]).length,3);
  assert(compact.includes('id="compact-instructions"'));
  assert(compact.includes('id="compact-instructions-field" class="migrate-field" hidden'));
  assert(compact.includes('id="compact-confirm"'));
  assert(compact.indexOf('id="compact-gateway-scopes"')<compact.indexOf('id="compact-instructions-field"'));
  assert(compact.includes('maxlength="8000"'));
  assert(compact.includes('在当前 Agent 创建转录压缩的新会话'));
  assert(html.indexOf('id="migrate-control"')<html.indexOf('id="compact-control"'));
});

test('chat details allow transcript operations while only native compaction waits for idle',()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  assert(source.includes("enabled:()=>transcriptMaintenanceAvailable()&&!compactChat.busy"));
  const start=source.indexOf('function transcriptMaintenanceAvailable'),end=source.indexOf('// leadContextAction',start);
  const node=()=>({hidden:false,disabled:false,dataset:{},classList:{toggle(){}}});
  const nodes=Object.fromEntries(['compact-control','compact-instructions-field','compact-confirm','compact-native-hint','compact-native-scopes','compact-gateway'].map(id=>[id,node()]));
  const methods=[node()],nativeScopes=[node()],gatewayScopes=[node()];
  const context={
    currentId:'source',currentHost:'local',state:{id:'source',status:'active',connected:true,readOnly:false,requests:[{id:'approval'}]},compactMethod:'gateway',compactScope:'main',currentTeam:null,teamCompactOpen:false,
    compactChat:{busy:false},migrateControl:{busy:false,render(){}},$:id=>nodes[id],t:value=>value,
    document:{querySelectorAll:selector=>selector==='[data-compact-method]'?methods:selector==='[data-compact]'?nativeScopes:gatewayScopes},
  };
  vm.runInNewContext(source.slice(start,end)+'\nthis.renderCompactState=renderCompactState;',context);
  context.renderCompactState();
  assert.equal(nodes['compact-confirm'].disabled,false);
  assert.equal(gatewayScopes[0].disabled,false);
  context.compactMethod='native';context.renderCompactState();
  assert.equal(nodes['compact-confirm'].disabled,true);
  assert.equal(nativeScopes[0].disabled,true);
  context.state={agent:'codex',connected:false,agents:[{kind:'codex'},{kind:'kimi'}]};context.compactMethod='gateway';
  context.renderCompactState();
  assert.equal(gatewayScopes[0].disabled,false);
  context.state.loadingHistory=true;
  context.renderCompactState();
  assert.equal(gatewayScopes[0].disabled,true);
  assert.equal(nodes['compact-control'].hidden,false);
  // 团队主控：「···」详情不重复提供压缩，只有团队设置入口打开时才显示。
  context.currentTeam={id:'team'};context.renderCompactState();
  assert.equal(nodes['compact-control'].hidden,true);
  context.teamCompactOpen=true;context.renderCompactState();
  assert.equal(nodes['compact-control'].hidden,false);
});

test('team lead details never offer cross-agent migration',()=>{
  let team=true;
  const {control}=loadControl({allowed:()=>!team});
  control.view={agent:'claude',agents:[{kind:'claude'},{kind:'kimi'}]};
  assert.equal(control.targets().length,0);
  team=false;
  assert.equal(control.targets().map(agent=>agent.kind).join(),'kimi');
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  assert(source.includes("allowed:()=>!currentTeam"));
});

test('offline notice keeps reconnect without duplicating migration or compaction entries',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  const notice=html.match(/<div id="notice"[\s\S]*?<\/div>/)[0];
  assert(notice.includes('id="reconnect"'));
  assert(!notice.includes('id="notice-compact"'));
  assert(!notice.includes('id="notice-migrate"'));
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  assert(!source.includes("$('notice-compact')"));
  assert(!source.includes("$('notice-migrate')"));
});

function loadMigrationCommands(view={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8'),notices=[];
  const availability=source.slice(source.indexOf('function transcriptMaintenanceAvailable'),source.indexOf('function selectCompactMethod'));
  const command=source.slice(source.indexOf('async function runMigrateCommand'),source.indexOf('async function runGatewayCompact'));
  const context={currentId:'source',compactChat:{busy:false},state:{agent:'claude',status:'idle',connected:false,readOnly:false,agents:[{kind:'kimi'}],...view},toast:text=>notices.push(text)};
  vm.runInNewContext(availability+'\n'+command,context);
  const loaded=loadControl({enabled:()=>context.transcriptMaintenanceAvailable()});
  context.migrateControl=loaded.control;
  return {...loaded,context,notices};
}

test('loaded disconnected and read-only history can migrate from details and commands',async()=>{
  for(const view of [{connected:false},{connected:false,readOnly:true},{connected:true,readOnly:true}]){
    const {context,root,requests,notices}=loadMigrationCommands(view);
    assert(root.querySelectorAll('button').every(button=>!button.disabled));
    assert.equal(context.compactAvailable(),!view.readOnly,'disconnected writable history can reconnect for native compaction');
    find(root,button=>button.dataset.agent==='kimi').onclick();
    await find(root,button=>button.dataset.scope==='main').onclick();
    assert.equal(byClass(root,'migrate-start')[0].disabled,false);
    await byClass(root,'migrate-start')[0].onclick();
    assert.equal(requests[0].phase,'prepare');
    assert.equal(requests[1].agent,'kimi');
    assert.equal(await context.runMigrateCommand({agent:'kimi',scope:'main',instructions:'还有没有遗漏'}),true);
    assert.equal(requests[2].instructions,'还有没有遗漏');
    assert.deepEqual(notices,[]);
  }
});

test('migration waits for the current history and still checks target availability',async()=>{
  const {context,control,root,requests,notices}=loadMigrationCommands({loadingHistory:true});
  assert(root.querySelectorAll('button').every(button=>button.disabled));
  assert.equal(await context.runMigrateCommand({agent:'kimi'}),false);
  assert.equal(requests.length,0);
  // 视图 id 是 Agent 原生会话 id（Kimi 首回合后 sess_* 替换占位 session_*），
  // 与列表 id 不同不应再拦截迁移。
  context.state.loadingHistory=false;context.state.id='sess_17f133a2-native';
  assert.equal(context.transcriptMaintenanceAvailable(),true);
  context.currentId=null;
  assert.equal(context.transcriptMaintenanceAvailable(),false);
  context.currentId='source';control.render();
  assert(root.querySelectorAll('button').every(button=>!button.disabled));
  assert.equal(await context.runMigrateCommand({agent:'disabled'}),false);
  assert.equal(requests.length,0);
  assert.match(notices.at(-1),/目标 Agent 未启用/);
});

test('dismissing the dialog abandons a prepared session and resets the picker',async()=>{
  const requests=[];
  const {control,root}=loadControl({request:async body=>{requests.push(body);return {catalog:CATALOG};}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  control.dismiss();
  assert.equal(requests.at(-1).phase,'abandon');
  assert.equal(control.picked,null);
  assert.deepEqual(root.querySelectorAll('button').map(button=>button.dataset.agent),['codex','kimi']);
});

test('dismissing while the target is still being prepared abandons it once ready',async()=>{
  let release;
  const requests=[];
  const {control,root}=loadControl({request:body=>{requests.push(body);return body.phase==='prepare'?new Promise(resolve=>{release=()=>resolve({catalog:CATALOG});}):Promise.resolve({});}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  const pending=find(root,button=>button.dataset.scope==='main').onclick();
  control.dismiss();
  release();
  await pending;
  assert.equal(control.prepared,null);
  assert.equal(requests.length,2);
  assert.equal(requests[1].phase,'abandon');
  assert.equal(requests[1].id,requests[0].id);
});

test('dismissing during a running confirm never abandons the session being sent',async()=>{
  let release;
  const requests=[];
  const {control,root}=loadControl({request:body=>{requests.push(body);return body.phase==='prepare'?Promise.resolve({catalog:CATALOG}):new Promise(resolve=>{release=()=>resolve({sent:true});});}});
  find(root,button=>button.dataset.agent==='kimi').onclick();
  await find(root,button=>button.dataset.scope==='main').onclick();
  const running=byClass(root,'migrate-start')[0].onclick();
  control.dismiss();
  release();
  await running;
  assert.deepEqual(requests.map(body=>body.phase),['prepare',undefined]);
});

test('slash migration reports why nothing happened instead of staying silent',async()=>{
  for(const kind of ['busy','no-view']){
    const source=readFileSync(require.resolve('../web/app.js'),'utf8'),notices=[];
    const availability=source.slice(source.indexOf('function transcriptMaintenanceAvailable'),source.indexOf('function selectCompactMethod'));
    const command=source.slice(source.indexOf('async function runMigrateCommand'),source.indexOf('async function runGatewayCompact'));
    const context={
      currentId:'source',state:{id:'source',agent:'claude',status:'idle',agents:[{kind:'kimi'}]},
      compactChat:{busy:false},toast:text=>notices.push(text),
    };
    // 不依赖沙箱全局对象上的 migrateControl：直接在函数体里绑定 stub。
    const stub=kind==='busy'?'{busy:true}':'{busy:false,migrate:()=>undefined}';
    vm.runInNewContext('const migrateControl='+stub+';\n'+availability+'\n'+command,context);
    assert.equal(await context.runMigrateCommand({agent:'kimi',scope:'main'}),false);
    assert.equal(notices.length,1,kind+' 应给出一条说明');
  }
});

test('gateway maintenance reuses its request id only while the outcome is unknown',async()=>{
  const outcomes=[];
  const {control,requests}=loadControl({request:async body=>{requests.push(body);const next=outcomes.shift();if(next)throw next;return {sent:true};}});
  let counter=0;control.newId=()=>'id-'+(++counter);
  const lost=Error('network');
  const gatewayTimeout=Object.assign(Error('bad gateway'),{status:502});
  const rejected=Object.assign(Error('conflict'),{status:409});
  outcomes.push(lost,gatewayTimeout);
  assert.equal(await control.migrate('claude','main','compact',{instructions:'继续'}),false);
  assert.equal(await control.migrate('claude','main','compact',{instructions:'继续'}),false);
  assert.equal(await control.migrate('claude','main','compact',{instructions:'继续'}),true);
  assert.deepEqual(requests.map(body=>body.id),['id-1','id-1','id-1']);
  // A confirmed success or a definite rejection starts a fresh request.
  outcomes.push(rejected);
  assert.equal(await control.migrate('claude','main','compact',{instructions:'继续'}),false);
  assert.equal(await control.migrate('claude','main','compact',{instructions:'继续'}),true);
  // Different content never inherits an unknown request id.
  outcomes.push(lost);
  assert.equal(await control.migrate('claude','latest','compact'),false);
  assert.equal(await control.migrate('claude','main','compact'),true);
  assert.deepEqual(requests.slice(3).map(body=>body.id),['id-2','id-3','id-4','id-5']);
});
