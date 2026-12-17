'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

// 从 app.js 抽出用户习惯的读写段（与 test_new_chat.js 的抽取惯例一致）。
// 默认压缩档与新建聊天的 worktree 默认随网关保存、各设备一致，不再属于按浏览器保存的外观设置。
// gateway 给出网关里已有的值（undefined = 用户从没保存过这一项）；stored 是旧版留在本机的原始键值。
function load({compact,worktree,stored={},failRead=false,failSave=false}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const line=marker=>source.slice(source.indexOf(marker),source.indexOf('\n',source.indexOf(marker)));
  const start=source.indexOf('let compactDefault='),end=source.indexOf('// The one save button for every server-persisted setting',start);
  assert.ok(start>=0&&end>start,'user settings block not found in app.js');
  const prefStart=source.indexOf('// compactDefault 来自网关'),prefEnd=source.indexOf('function resolveDefaultCompact',prefStart);
  assert.ok(prefStart>=0&&prefEnd>prefStart,'defaultCompactPreference not found in app.js');
  const nodes={},calls=[],writes=[],toasts=[];
  for(const id of ['appearance-compact','compact-default-error','app','appearance-dialog'])
    nodes[id]={value:'main',textContent:'',disabled:false,hidden:id==='app',open:false,onchange:null};
  const storage=new Map(Object.entries(stored));
  const state={compact,worktree},flags={failRead,failSave};
  const view=()=>({defaultCompact:state.compact??'main',newChatWorktree:state.worktree??{enabled:false,base:'fresh'},
    saved:{defaultCompact:state.compact!==undefined,newChatWorktree:state.worktree!==undefined}});
  const context={
    $:id=>nodes[id],t:value=>value,window:{},toast:message=>toasts.push(message),
    worktreeDefault:{enabled:false,base:'fresh'},
    localStorage:{getItem:key=>storage.get(key)??null,setItem:(key,value)=>writes.push([key,value])},
    api:async(path,body)=>{
      calls.push({path,body});
      assert.equal(path,'/api/user-settings');
      if(body===undefined){
        if(flags.failRead)throw new Error('read failed');
        return view();
      }
      if(flags.failSave)throw new Error('save failed');
      if(body.defaultCompact!==undefined)state.compact=body.defaultCompact;
      if(body.newChatWorktree!==undefined)state.worktree=body.newChatWorktree;
      return view();
    },
  };
  vm.runInNewContext(line('const COMPACT_PREF_LABELS=')+'\n'+source.slice(prefStart,prefEnd)+source.slice(start,end)
    +'\nthis.loadUserSettings=window.loadUserSettings;this.saveCompactDefault=saveCompactDefault;this.refreshUserSettings=refreshUserSettings;this.defaultCompactPreference=defaultCompactPreference;this.dirty=()=>compactDirty;',context);
  return{nodes,calls,writes,toasts,context,flags,select:nodes['appearance-compact'],error:nodes['compact-default-error'],worktree:()=>context.worktreeDefault};
}
// 请求体产生自另一个 vm 上下文，原型不同；统一转成字符串比较。
const bodies=calls=>calls.map(call=>call.body===undefined?'read':JSON.stringify(call.body));
const compactBody=level=>JSON.stringify({defaultCompact:level});
const worktreeBody=choice=>JSON.stringify({newChatWorktree:choice});
// 读回的对象产生自另一个 vm 上下文，原型不同；按 JSON 结构比较。
const plain=value=>JSON.parse(JSON.stringify(value));
const legacyAppearanceFull={'bridge-appearance':JSON.stringify({theme:'dark',defaultCompact:'full'})};

test('the gateway value applies as is; a legacy browser value neither wins nor is rewritten',async()=>{
  const {calls,writes,context,select,worktree}=load({compact:'gateway-full',worktree:{enabled:true,base:'head'},stored:legacyAppearanceFull});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read']);
  assert.equal(select.value,'gateway-full');
  assert.equal(select.disabled,false);
  assert.equal(context.defaultCompactPreference(),'gateway-full');
  assert.deepEqual(writes,[]);
  assert.deepEqual(plain(worktree()),{enabled:true,base:'head'});
});

test('an unsaved gateway adopts a non-default legacy compaction level once',async()=>{
  const {calls,context,select}=load({stored:legacyAppearanceFull});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read',compactBody('full')]);
  assert.equal(select.value,'full');
  assert.equal(select.disabled,false);
  assert.equal(context.defaultCompactPreference(),'full');
});

test('an unsaved gateway stays unsaved without a usable legacy compaction level',async()=>{
  for(const stored of [{},{'bridge-appearance':JSON.stringify({theme:'dark'})},{'bridge-appearance':JSON.stringify({defaultCompact:'main'})},
    {'bridge-appearance':JSON.stringify({defaultCompact:'nope'})},{'bridge-appearance':JSON.stringify({defaultCompact:3})},{'bridge-appearance':'{not json'}]){
    const {calls,context,select}=load({stored});
    await context.loadUserSettings();
    assert.deepEqual(bodies(calls),['read'],'legacy '+JSON.stringify(stored));
    assert.equal(select.value,'main','legacy '+JSON.stringify(stored));
    assert.equal(select.disabled,false,'legacy '+JSON.stringify(stored));
    assert.equal(context.defaultCompactPreference(),'main');
  }
});

test('a retired native latest level falls back to native main',async()=>{
  // 原生「最新」档已取消：旧网关或旧浏览器留下的值都按原生主要处理，不再上传。
  const {calls,context,select}=load({compact:'latest',stored:{'bridge-appearance':JSON.stringify({defaultCompact:'latest'})}});
  await context.loadUserSettings();
  assert.equal(select.value,'main');
  assert.equal(context.defaultCompactPreference(),'main');
  assert.deepEqual(bodies(calls),['read']);
  const fresh=load({stored:{'bridge-appearance':JSON.stringify({defaultCompact:'latest'})}});
  await fresh.context.loadUserSettings();
  assert.deepEqual(bodies(fresh.calls),['read'],'retired legacy value must not be uploaded');
});

test('before the gateway answers, bare /compress falls back to main',()=>{
  const {context}=load({compact:'full'});
  assert.equal(context.defaultCompactPreference(),'main');
});

test('a failed read keeps the last value and shows the reason',async()=>{
  const {context,select,error,flags}=load({compact:'full'});
  await context.loadUserSettings();
  assert.equal(select.value,'full');
  flags.failRead=true;
  await context.loadUserSettings();
  assert.equal(select.value,'full');
  assert.equal(error.textContent,'read failed');
  assert.equal(context.defaultCompactPreference(),'full');
});

test('changes stage locally and commit only on save',async()=>{
  const {calls,context,select,error}=load({compact:'main'});
  await context.loadUserSettings();
  select.value='full';select.onchange();
  assert.equal(context.dirty(),true);
  assert.deepEqual(bodies(calls),['read']);
  assert.equal(await context.saveCompactDefault(),true);
  assert.deepEqual(bodies(calls),['read',compactBody('full')]);
  assert.equal(context.dirty(),false);
  assert.equal(select.disabled,false);
  assert.equal(error.textContent,'');
  assert.equal(context.defaultCompactPreference(),'full');
});

test('an untouched select is not submitted',async()=>{
  const {calls,context}=load({compact:'main'});
  await context.loadUserSettings();
  assert.equal(await context.saveCompactDefault(),true);
  assert.equal(calls.length,1);
});

test('a failed save reports the reason and returns to the gateway value',async()=>{
  const {calls,context,select,error}=load({compact:'main',failSave:true});
  await context.loadUserSettings();
  select.value='bare';select.onchange();
  assert.equal(await context.saveCompactDefault(),false);
  assert.equal(error.textContent,'save failed');
  // 保存失败后回到网关的值：选择不再停留在没存上的一档。
  assert.equal(select.value,'main');
  assert.equal(select.disabled,false);
  assert.equal(context.dirty(),false);
  assert.deepEqual(bodies(calls),['read',compactBody('bare'),'read']);
});

test('returning to the foreground rereads unless on the login page or in the settings dialog',async()=>{
  const settle=()=>new Promise(resolve=>setImmediate(resolve));
  const visible=load({compact:'main'});
  visible.nodes.app.hidden=false;
  visible.context.refreshUserSettings();
  await settle();
  assert.equal(visible.calls.length,1);

  // 设置弹窗开着时不重读，免得盖掉还没保存的选择。
  const dialogOpen=load({compact:'main'});
  dialogOpen.nodes.app.hidden=false;dialogOpen.nodes['appearance-dialog'].open=true;
  dialogOpen.context.refreshUserSettings();
  await settle();
  assert.equal(dialogOpen.calls.length,0);

  const loginPage=load({compact:'main'});
  loginPage.context.refreshUserSettings();
  await settle();
  assert.equal(loginPage.calls.length,0);
});

test('the gateway worktree default applies as is; legacy browser keys neither win nor are rewritten',async()=>{
  const {calls,writes,context,worktree}=load({compact:'main',worktree:{enabled:false,base:'head'},stored:{'new-chat-worktree':'1','new-chat-worktree-base':'fresh'}});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read']);
  assert.deepEqual(plain(worktree()),{enabled:false,base:'head'});
  assert.deepEqual(writes,[]);
});

test('an unsaved gateway adopts a non-default legacy worktree choice once',async()=>{
  for(const [stored,body] of [
    [{'new-chat-worktree':'1'},worktreeBody({enabled:true,base:'fresh'})],
    [{'new-chat-worktree':'1','new-chat-worktree-base':'head'},worktreeBody({enabled:true,base:'head'})],
    [{'new-chat-worktree':'0','new-chat-worktree-base':'head'},worktreeBody({enabled:false,base:'head'})],
    [{'new-chat-worktree-base':'head'},worktreeBody({enabled:false,base:'head'})],
  ]){
    const {calls,context,worktree}=load({stored});
    await context.loadUserSettings();
    assert.deepEqual(bodies(calls),['read',body],'legacy '+JSON.stringify(stored));
    assert.deepEqual(plain(worktree()),JSON.parse(body).newChatWorktree,'legacy '+JSON.stringify(stored));
  }
});

test('an unsaved gateway stays unsaved without a non-default legacy worktree choice',async()=>{
  for(const stored of [{},{'new-chat-worktree':'0'},{'new-chat-worktree':'0','new-chat-worktree-base':'fresh'},{'new-chat-worktree':'yes'},{'new-chat-worktree-base':'nope'}]){
    const {calls,context,worktree}=load({stored});
    await context.loadUserSettings();
    assert.deepEqual(bodies(calls),['read'],'legacy '+JSON.stringify(stored));
    assert.deepEqual(plain(worktree()),{enabled:false,base:'fresh'},'legacy '+JSON.stringify(stored));
  }
});

test('legacy values are adopted item by item, never over a saved one',async()=>{
  // 默认压缩档已保存、worktree 默认没保存：只上传 worktree。
  const compactSaved=load({compact:'full',stored:{...legacyAppearanceFull,'new-chat-worktree':'1'}});
  await compactSaved.context.loadUserSettings();
  assert.deepEqual(bodies(compactSaved.calls),['read',worktreeBody({enabled:true,base:'fresh'})]);
  assert.equal(compactSaved.context.defaultCompactPreference(),'full');

  // worktree 默认已保存、默认压缩档没保存：只上传默认压缩档。
  const worktreeSaved=load({worktree:{enabled:true,base:'head'},stored:{...legacyAppearanceFull,'new-chat-worktree':'1'}});
  await worktreeSaved.context.loadUserSettings();
  assert.deepEqual(bodies(worktreeSaved.calls),['read',compactBody('full')]);
  assert.deepEqual(plain(worktreeSaved.worktree()),{enabled:true,base:'head'});
});

test('both unsaved legacy values go up in one request',async()=>{
  const {calls,context,worktree}=load({stored:{...legacyAppearanceFull,'new-chat-worktree':'1','new-chat-worktree-base':'head'}});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read',JSON.stringify({defaultCompact:'full',newChatWorktree:{enabled:true,base:'head'}})]);
  assert.equal(context.defaultCompactPreference(),'full');
  assert.deepEqual(plain(worktree()),{enabled:true,base:'head'});
});

test('unknown gateway worktree values fall back to the defaults',async()=>{
  const {calls,context,worktree}=load({worktree:{enabled:'yes',base:'nope'}});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read']);
  assert.deepEqual(plain(worktree()),{enabled:false,base:'fresh'});
});
