'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

class FakeNode{
  constructor(tag){
    this.tag=tag;this.children=[];this.dataset={};this.value='';this.textContent='';this.hidden=false;
    this.disabled=false;this.checked=false;this.open=false;this.classList={toggle(){}};
  }
  get options(){return this.children;}
  append(...nodes){
    this.children.push(...nodes);
    if(this.tag==='select'&&this.value===''&&nodes[0]?.value!==undefined)this.value=nodes[0].value;
  }
  replaceChildren(...nodes){this.children=[...nodes];this.value='';}
  querySelectorAll(){return[];}
  addEventListener(){}
  showModal(){this.open=true;}
  close(){this.open=false;}
}

function loadNewChat(data,create,failSettingsWrite=false){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('let newChatProjects='),end=source.indexOf('const messageActions=',start);
  const nodes={},calls=[],toasts=[];
  for(const id of [
    'new-chat-error','new-chat-submit','new-chat-worktree-row','new-chat-worktree-base-row',
    'new-chat-project','new-chat-path','new-chat-dialog','new-chat-filter','new-chat-filter-row','new-chat-pin','new-chat-remove',
    'new-chat-title','new-chat-agent-row','new-chat-agent','new-chat-execution-row','new-chat-execution','new-chat-worktree',
    'new-chat-worktree-base','new-chat-custom-row','new-chat-custom-path','new-chat-desc',
    'new-chat-form','search','archived','new-chat','welcome-new-chat',
  ])nodes[id]=new FakeNode(id==='new-chat-project'||id==='new-chat-agent'||id==='new-chat-execution'?'select':'div');
  const closeButton=new FakeNode('button'),storage=new Map();
  let nextId=0;
  const context={
    $:id=>nodes[id],document:{querySelector:()=>closeButton},t:value=>value,
    Option:class{constructor(text,value){this.textContent=text;this.value=value;}},
    BridgeI18n:{agentTag:value=>value},listRows:[],projectDirectory:[],currentId:null,currentHost:'local',window:{confirm:()=>true},
    localStorage:{getItem:key=>storage.get('local:'+key)||null,setItem:(key,value)=>storage.set('local:'+key,value)},
    sessionStorage:{getItem:key=>storage.get(key)||null,setItem:(key,value)=>storage.set(key,value),removeItem:key=>storage.delete(key)},
    api:async(path,body)=>{
      calls.push({path,body});
      if(path==='/api/projects')return data;
      // worktree 默认随网关保存；写回失败由用例指定。
      if(path==='/api/user-settings'){
        if(failSettingsWrite)throw Error('offline');
        return{newChatWorktree:body?.newChatWorktree,saved:{newChatWorktree:true}};
      }
      if(create)return create(body);
      return{id:'created-chat',host:'local',message:'created'};
    },
    teamRequest:async(path,options)=>{calls.push({path,options});return{status:'hidden'};},
    uuid:()=>`request-${++nextId}`,setLanguageBusy(){},toast:message=>toasts.push(message),openChat:async()=>{},loadList:async()=>{},renderList(){},
    chatProjectCwd:chat=>String(chat.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'')||'/',
    listRowVisible:()=>true,
  };
  const hideStart=source.indexOf('async function hideProject'),hideEnd=source.indexOf('async function removeProjectGroup',hideStart);
  vm.runInNewContext(source.slice(hideStart,hideEnd)+'\n'+source.slice(start,end)+'\nthis.openNewChat=openNewChat;this.customKey=newChatCustomKey;this.remembered=value=>{worktreeDefault=value;};this.rememberedNow=()=>worktreeDefault;this.pendingWrites=()=>worktreeWrites;',context);
  return{nodes,calls,storage,toasts,open:preferred=>context.openNewChat(preferred),customKey:context.customKey,remembered:context.remembered,rememberedNow:context.rememberedNow,pendingWrites:context.pendingWrites};
}

const savedData={
  projects:[{key:'codex:abc',cwd:'/work',name:'work',host:'local',agent:'codex'}],
  agents:[{kind:'codex',label:'Codex'}],
};

test('custom directory stays available without saved projects',async()=>{
  const {nodes,open,customKey}=loadNewChat({projects:[],agents:[{kind:'codex',label:'Codex'}]});
  await open();
  assert.equal(nodes['new-chat-project'].options.length,1);
  assert.equal(nodes['new-chat-project'].value,customKey);
  assert.equal(nodes['new-chat-custom-row'].hidden,false);
  assert.equal(nodes['new-chat-filter-row'].hidden,true);
  assert.equal(nodes['new-chat-filter'].disabled,true);
  assert.equal(nodes['new-chat-path'].hidden,true);
  assert.equal(nodes['new-chat-pin'].hidden,true);
  assert.equal(nodes['new-chat-submit'].disabled,false);
  assert.equal(nodes['new-chat-error'].textContent,'');
});

test('filtering out saved projects shows a usable custom directory field',async()=>{
  const {nodes,calls,open,customKey}=loadNewChat(savedData);
  await open();
  assert.equal(nodes['new-chat-custom-row'].hidden,true);
  assert.equal(nodes['new-chat-filter-row'].hidden,false);
  assert.equal(nodes['new-chat-filter'].disabled,false);
  assert.equal(nodes['new-chat-path'].hidden,false);
  assert.equal(nodes['new-chat-path'].textContent,'/work');

  nodes['new-chat-filter'].value='/tmp/movie-maker';nodes['new-chat-filter'].oninput();
  assert.equal(nodes['new-chat-project'].value,customKey);
  assert.equal(nodes['new-chat-custom-row'].hidden,false);
  assert.equal(nodes['new-chat-filter-row'].hidden,true);
  assert.equal(nodes['new-chat-filter'].disabled,true);
  assert.equal(nodes['new-chat-path'].hidden,true);
  assert.equal(nodes['new-chat-path'].textContent,'');
  assert.equal(nodes['new-chat-pin'].hidden,true);
  assert.equal(nodes['new-chat-remove'].hidden,true);
  assert.equal(nodes['new-chat-worktree-row'].hidden,false);

  nodes['new-chat-custom-path'].value=' /tmp/movie-maker ';
  assert.equal(nodes['new-chat-path'].textContent,'');
  assert.equal(nodes['new-chat-path'].hidden,true);
  nodes['new-chat-filter'].value='';nodes['new-chat-filter'].oninput();
  assert.equal(nodes['new-chat-project'].value,customKey);
  assert.equal(nodes['new-chat-custom-row'].hidden,false);
  assert.equal(nodes['new-chat-custom-path'].value,' /tmp/movie-maker ');

  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const created=calls.find(call=>call.path==='/api/sessions');
  assert.equal(created.body.project,'/tmp/movie-maker');
  assert.equal(created.body.cwd,'/tmp/movie-maker');
});

test('switching back from a custom directory restores search and the saved path',async()=>{
  const {nodes,open,customKey}=loadNewChat(savedData);
  await open();
  nodes['new-chat-project'].value=customKey;nodes['new-chat-project'].onchange();
  nodes['new-chat-custom-path'].value='/tmp/custom';
  assert.equal(nodes['new-chat-filter-row'].hidden,true);
  assert.equal(nodes['new-chat-filter'].disabled,true);
  assert.equal(nodes['new-chat-path'].hidden,true);
  assert.equal(nodes['new-chat-path'].textContent,'');

  nodes['new-chat-project'].value='codex:abc';nodes['new-chat-project'].onchange();
  assert.equal(nodes['new-chat-custom-row'].hidden,true);
  assert.equal(nodes['new-chat-filter-row'].hidden,false);
  assert.equal(nodes['new-chat-filter'].disabled,false);
  assert.equal(nodes['new-chat-path'].hidden,false);
  assert.equal(nodes['new-chat-path'].textContent,'/work');
});

test('filtering to another saved project updates its path and worktree availability',async()=>{
  const remote={key:'codex:remote',cwd:'/srv/remote-project',name:'remote-project',host:'ssh',hostLabel:'SSH',agent:'codex'};
  const {nodes,open}=loadNewChat({...savedData,projects:[...savedData.projects,remote]});
  await open();
  nodes['new-chat-worktree'].checked=true;nodes['new-chat-worktree'].onchange();
  assert.equal(nodes['new-chat-worktree-base-row'].hidden,false);

  nodes['new-chat-filter'].value='remote-project';nodes['new-chat-filter'].oninput();
  assert.equal(nodes['new-chat-project'].value,remote.key);
  assert.equal(nodes['new-chat-custom-row'].hidden,true);
  assert.equal(nodes['new-chat-path'].textContent,remote.cwd);
  assert.equal(nodes['new-chat-worktree-row'].hidden,true);
  assert.equal(nodes['new-chat-worktree-base-row'].hidden,true);
  assert.equal(nodes['new-chat-worktree'].checked,false);
});

test('custom directory submits cwd and changes the idempotency key',async()=>{
  const {nodes,calls,storage,open,customKey}=loadNewChat(savedData);
  await open();
  nodes['new-chat-project'].value=customKey;nodes['new-chat-project'].onchange();
  nodes['new-chat-title'].value='自定义聊天';nodes['new-chat-custom-path'].value='relative/path';
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  assert.equal(calls.filter(call=>call.path==='/api/sessions').length,0);
  assert.equal(nodes['new-chat-error'].textContent,'请输入电脑上已存在的目录绝对路径。');

  storage.set('new-chat-attempt',JSON.stringify({id:'old-request',project:'/tmp/new',cwd:'/tmp/old',title:'自定义聊天'}));
  nodes['new-chat-custom-path'].value=' /tmp/new ';
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const created=calls.find(call=>call.path==='/api/sessions');
  assert.equal(created.body.id,'request-1');
  assert.equal(created.body.project,'/tmp/new');
  assert.equal(created.body.cwd,'/tmp/new');
  assert.equal(created.body.title,'自定义聊天');
});

test('saved project creation keeps its existing request shape',async()=>{
  const {nodes,calls,open}=loadNewChat(savedData);
  await open();
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const created=calls.find(call=>call.path==='/api/sessions');
  assert.equal(created.body.project,'codex:abc');
  assert.equal(Object.hasOwn(created.body,'cwd'),false);
});

test('retrying after a lost creation response keeps optional fields and the request ID',async()=>{
  const multi={...savedData,codexCLISupported:true,agents:[...savedData.agents,{kind:'kimi',label:'Kimi'}]};
  for(const data of [savedData,multi]){
    const {nodes,calls,open}=loadNewChat(data,()=>{throw Error('response lost');});
    await open();
    if(data===multi){nodes['new-chat-agent'].value='kimi';nodes['new-chat-agent'].onchange();}
    nodes['new-chat-worktree'].checked=true;
    for(let i=0;i<2;i++)await nodes['new-chat-form'].onsubmit({preventDefault(){}});
    const [first,retry]=calls.filter(call=>call.path==='/api/sessions');
    assert.equal(Object.hasOwn(first.body,'execution'),false);
    assert.deepEqual(retry.body,first.body);
  }
});

test('a saved creation request predating execution selection survives a default retry',async()=>{
  const {nodes,calls,storage,open}=loadNewChat({...savedData,codexCLISupported:true},()=>{throw Error('response lost');});
  await open();
  const old={id:'old-request',project:'codex:abc',title:nodes['new-chat-title'].value};
  storage.set('new-chat-attempt',JSON.stringify(old));
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const [retry]=calls.filter(call=>call.path==='/api/sessions');
  assert.deepEqual({...retry.body},old);
  nodes['new-chat-execution'].value='desktop';
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const changed=calls.at(-1).body;
  assert.notEqual(changed.id,old.id);assert.equal(changed.execution,'desktop');
});

test('Codex chat offers explicit App and CLI execution choices',async()=>{
  const {nodes,calls,open}=loadNewChat({...savedData,codexCLISupported:true});
  await open();
  assert.equal(nodes['new-chat-execution-row'].hidden,false);
  assert.equal(nodes['new-chat-execution'].value,'cli');
  nodes['new-chat-execution'].value='desktop';
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  const created=calls.find(call=>call.path==='/api/sessions');
  assert.equal(created.body.execution,'desktop');
});

test('remove project calls the gateway and clears its pin',async()=>{
  const {nodes,calls,storage,open,customKey}=loadNewChat(savedData);
  storage.set('local:new-chat-pins',JSON.stringify([{key:'codex:abc',cwd:'/work',name:'work',host:'local',agent:'codex'}]));
  await open();
  assert.equal(nodes['new-chat-project'].options.length,2);
  await nodes['new-chat-remove'].onclick();
  const removed=calls.find(call=>call.path==='/api/projects/codex%3Aabc?cwd=%2Fwork');
  assert.deepEqual({...removed.options},{method:'DELETE'});
  assert.equal(nodes['new-chat-project'].options.length,1);
  assert.equal(nodes['new-chat-project'].value,customKey);
  assert.deepEqual(JSON.parse(storage.get('local:new-chat-pins')),[]);
});

test('hidden projects are not restored from pins',async()=>{
  const {nodes,storage,open,customKey}=loadNewChat({projects:[],hiddenCwds:['/work'],agents:[{kind:'codex',label:'Codex'}]});
  storage.set('local:new-chat-pins',JSON.stringify([{key:'codex:abc',cwd:'/work',name:'work',host:'local',agent:'codex'}]));
  await open();
  assert.equal(nodes['new-chat-project'].options.length,1);
  assert.equal(nodes['new-chat-project'].value,customKey);
});

test('CLI agents use gateway connection wording instead of desktop wording',async()=>{
  const {nodes,open}=loadNewChat({projects:[{key:'kimi:abc',cwd:'/work',name:'work',host:'local',agent:'kimi'}],agents:[{kind:'kimi',label:'Kimi'}]});
  await open();
  assert.match(nodes['new-chat-desc'].textContent,/网关会直接启动/);
  assert.doesNotMatch(nodes['new-chat-desc'].textContent,/桌面|电脑会打开/);

  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function usesDesktopRuntime'),end=source.indexOf('function renderState',start);
  const context={};vm.runInNewContext(source.slice(start,end)+'\nthis.usesDesktopRuntime=usesDesktopRuntime;',context);
  assert.equal(context.usesDesktopRuntime({agent:'kimi'}),false);
  assert.equal(context.usesDesktopRuntime({agent:'codex',executionOwner:'cli'}),false);
  assert.equal(context.usesDesktopRuntime({agent:'codex',executionOwner:'desktop'}),true);
});

// worktree 默认随网关保存（docs/specs/connections-clients-notifications.md §4.1）：
// 打开对话框时按它预选，改动即写回，不再存浏览器本地。
const settingsWrites=calls=>calls.filter(call=>call.path==='/api/user-settings').map(call=>JSON.stringify(call.body));

test('the worktree choice is preselected from the gateway and written back on change',async()=>{
  const {nodes,calls,open,remembered,rememberedNow,pendingWrites}=loadNewChat(savedData);
  remembered({enabled:true,base:'head'});
  await open();
  assert.equal(nodes['new-chat-worktree'].checked,true);
  assert.equal(nodes['new-chat-worktree-base'].value,'head');
  assert.equal(nodes['new-chat-worktree-base-row'].hidden,false);
  assert.deepEqual(settingsWrites(calls),[]);

  // 写回的值取自对话框里的实际选择，按改动顺序逐次提交。
  nodes['new-chat-worktree-base'].value='fresh';nodes['new-chat-worktree-base'].onchange();
  nodes['new-chat-worktree'].checked=false;nodes['new-chat-worktree'].onchange();
  await pendingWrites();
  assert.deepEqual(settingsWrites(calls),[
    JSON.stringify({newChatWorktree:{enabled:true,base:'fresh'}}),
    JSON.stringify({newChatWorktree:{enabled:false,base:'fresh'}}),
  ]);
  assert.deepEqual(JSON.parse(JSON.stringify(rememberedNow())),{enabled:false,base:'fresh'});
  assert.equal(nodes['new-chat-worktree-base-row'].hidden,true);

  // 新建请求仍按对话框里的选择走。
  nodes['new-chat-worktree'].checked=true;nodes['new-chat-worktree-base'].value='head';nodes['new-chat-worktree'].onchange();
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  assert.deepEqual(JSON.parse(JSON.stringify(calls.find(call=>call.path==='/api/sessions').body.worktree)),{base:'head'});
});

test('without a remembered choice the worktree option stays unchecked and fresh',async()=>{
  const {nodes,open}=loadNewChat(savedData);
  await open();
  assert.equal(nodes['new-chat-worktree'].checked,false);
  assert.equal(nodes['new-chat-worktree-base'].value,'fresh');
});

test('an SSH project hides the worktree choice without rewriting the remembered one',async()=>{
  const remote={...savedData,projects:[{key:'codex:remote',cwd:'/work',name:'work',host:'server',agent:'codex'},{...savedData.projects[0],key:'codex:abc'}]};
  const {nodes,calls,open,remembered,rememberedNow,pendingWrites}=loadNewChat(remote);
  remembered({enabled:true,base:'head'});
  await open();
  nodes['new-chat-project'].value='codex:remote';nodes['new-chat-project'].onchange();
  assert.equal(nodes['new-chat-worktree-row'].hidden,true);
  assert.equal(nodes['new-chat-worktree'].checked,false);
  nodes['new-chat-project'].value='codex:abc';nodes['new-chat-project'].onchange();
  assert.equal(nodes['new-chat-worktree-row'].hidden,false);
  assert.equal(nodes['new-chat-worktree'].checked,true);
  assert.equal(nodes['new-chat-worktree-base'].value,'head');
  await pendingWrites();
  assert.deepEqual(settingsWrites(calls),[]);
  assert.deepEqual(JSON.parse(JSON.stringify(rememberedNow())),{enabled:true,base:'head'});
});

test('a failed write-back is reported and does not block the dialog',async()=>{
  const {nodes,calls,toasts,open,remembered,rememberedNow,pendingWrites}=loadNewChat(savedData,undefined,true);
  remembered({enabled:false,base:'fresh'});
  await open();
  nodes['new-chat-worktree-base'].value='head';nodes['new-chat-worktree'].checked=true;nodes['new-chat-worktree'].onchange();
  await pendingWrites();
  assert.deepEqual(settingsWrites(calls),[JSON.stringify({newChatWorktree:{enabled:true,base:'head'}})]);
  assert.deepEqual(toasts,['worktree 默认未能保存：offline']);
  // 这一次创建仍按对话框里的选择走。
  assert.deepEqual(JSON.parse(JSON.stringify(rememberedNow())),{enabled:true,base:'head'});
  assert.equal(nodes['new-chat-worktree'].checked,true);
  assert.equal(nodes['new-chat-worktree-base-row'].hidden,false);
});

test('project group uses the local root creation key, never the list identity or an SSH twin',async()=>{
  const data={...savedData,projects:[{...savedData.projects[0],host:'ssh',key:'ssh:abc'},...savedData.projects],agents:[...savedData.agents,{kind:'kimi',label:'Kimi'}]};
  const {open,nodes,calls}=loadNewChat(data);
  await open({agent:'codex',projectKey:'local|native',cwd:'/work/src',groupCwd:'/work',host:'local'});
  assert.equal(nodes['new-chat-project'].value,'codex:abc');
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  assert.equal(calls.find(c=>c.path==='/api/sessions').body.project,'codex:abc');
});

test('an unlisted local project is submitted as a directory, not a fabricated key',async()=>{
  const {open,nodes,calls}=loadNewChat(savedData);
  await open({projectKey:'local|native',cwd:'/other/src',groupCwd:'/other',host:'local'});
  await nodes['new-chat-form'].onsubmit({preventDefault(){}});
  assert.equal(calls.find(c=>c.path==='/api/sessions').body.cwd,'/other');
});
