'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

// 从 app.js 抽出默认压缩档的读写段（与 test_new_chat.js 的抽取惯例一致）。
// 默认压缩档随网关保存、各设备一致，不再属于按浏览器保存的外观设置。
function load(gateway,legacy){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const line=marker=>source.slice(source.indexOf(marker),source.indexOf('\n',source.indexOf(marker)));
  const start=source.indexOf('let compactDefault='),end=source.indexOf('// The one save button for every server-persisted setting',start);
  assert.ok(start>=0&&end>start,'user settings block not found in app.js');
  const prefStart=source.indexOf('// compactDefault 来自网关'),prefEnd=source.indexOf('function resolveDefaultCompact',prefStart);
  assert.ok(prefStart>=0&&prefEnd>prefStart,'defaultCompactPreference not found in app.js');
  const nodes={},calls=[],writes=[];
  for(const id of ['appearance-compact','compact-default-error','app','appearance-dialog'])
    nodes[id]={value:'main',textContent:'',disabled:false,hidden:id==='app',open:false,onchange:null};
  const storage=new Map();
  if(legacy!==undefined)storage.set('bridge-appearance',typeof legacy==='string'?legacy:JSON.stringify(legacy));
  let saved='';
  const context={
    $:id=>nodes[id],t:value=>value,window:{},
    localStorage:{getItem:key=>storage.get(key)??null,setItem:(key,value)=>writes.push([key,value])},
    api:async(path,body)=>{
      calls.push({path,body});
      assert.equal(path,'/api/user-settings');
      if(body===undefined){
        if(gateway.failRead)throw new Error('read failed');
        return saved?{defaultCompact:saved,configured:true}:gateway;
      }
      if(gateway.failSave)throw new Error('save failed');
      saved=body.defaultCompact;
      return{defaultCompact:saved,configured:true};
    },
  };
  vm.runInNewContext(line('const COMPACT_PREF_LABELS=')+'\n'+source.slice(prefStart,prefEnd)+source.slice(start,end)
    +'\nthis.loadUserSettings=window.loadUserSettings;this.saveCompactDefault=saveCompactDefault;this.refreshUserSettings=refreshUserSettings;this.defaultCompactPreference=defaultCompactPreference;this.dirty=()=>compactDirty;',context);
  return{nodes,calls,writes,context,select:nodes['appearance-compact'],error:nodes['compact-default-error']};
}
// 请求体产生自另一个 vm 上下文，原型不同；统一转成字符串比较。
const bodies=calls=>calls.map(call=>call.body===undefined?'read':JSON.stringify(call.body));

test('the gateway value applies as is; a legacy browser value neither wins nor is rewritten',async()=>{
  const {calls,writes,context,select}=load({defaultCompact:'gateway-full',configured:true},{theme:'dark',defaultCompact:'latest'});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read']);
  assert.equal(select.value,'gateway-full');
  assert.equal(select.disabled,false);
  assert.equal(context.defaultCompactPreference(),'gateway-full');
  assert.deepEqual(writes,[]);
});

test('an unsaved gateway adopts a non-default legacy browser value once',async()=>{
  const {calls,context,select}=load({defaultCompact:'main',configured:false},{theme:'dark',defaultCompact:'latest'});
  await context.loadUserSettings();
  assert.deepEqual(bodies(calls),['read','{"defaultCompact":"latest"}']);
  assert.equal(select.value,'latest');
  assert.equal(select.disabled,false);
  assert.equal(context.defaultCompactPreference(),'latest');
});

test('an unsaved gateway stays unsaved without a usable legacy value',async()=>{
  for(const legacy of [undefined,{theme:'dark'},{defaultCompact:'main'},{defaultCompact:'nope'},{defaultCompact:3},'{not json']){
    const {calls,context,select}=load({defaultCompact:'main',configured:false},legacy);
    await context.loadUserSettings();
    assert.deepEqual(bodies(calls),['read'],'legacy '+JSON.stringify(legacy));
    assert.equal(select.value,'main','legacy '+JSON.stringify(legacy));
    assert.equal(select.disabled,false,'legacy '+JSON.stringify(legacy));
    assert.equal(context.defaultCompactPreference(),'main');
  }
});

test('before the gateway answers, bare /compress falls back to main',()=>{
  const {context}=load({defaultCompact:'latest',configured:true});
  assert.equal(context.defaultCompactPreference(),'main');
});

test('a failed read keeps the last value and shows the reason',async()=>{
  const gateway={defaultCompact:'latest',configured:true};
  const {context,select,error}=load(gateway);
  await context.loadUserSettings();
  assert.equal(select.value,'latest');
  gateway.failRead=true;
  await context.loadUserSettings();
  assert.equal(select.value,'latest');
  assert.equal(error.textContent,'read failed');
  assert.equal(context.defaultCompactPreference(),'latest');
});

test('changes stage locally and commit only on save',async()=>{
  const {calls,context,select,error}=load({defaultCompact:'main',configured:true});
  await context.loadUserSettings();
  select.value='latest';select.onchange();
  assert.equal(context.dirty(),true);
  assert.deepEqual(bodies(calls),['read']);
  assert.equal(await context.saveCompactDefault(),true);
  assert.deepEqual(bodies(calls),['read','{"defaultCompact":"latest"}']);
  assert.equal(context.dirty(),false);
  assert.equal(select.disabled,false);
  assert.equal(error.textContent,'');
  assert.equal(context.defaultCompactPreference(),'latest');
});

test('an untouched select is not submitted',async()=>{
  const {calls,context}=load({defaultCompact:'main',configured:true});
  await context.loadUserSettings();
  assert.equal(await context.saveCompactDefault(),true);
  assert.equal(calls.length,1);
});

test('a failed save reports the reason and returns to the gateway value',async()=>{
  const gateway={defaultCompact:'main',configured:true,failSave:true};
  const {calls,context,select,error}=load(gateway);
  await context.loadUserSettings();
  select.value='bare';select.onchange();
  assert.equal(await context.saveCompactDefault(),false);
  assert.equal(error.textContent,'save failed');
  // 保存失败后回到网关的值：选择不再停留在没存上的一档。
  assert.equal(select.value,'main');
  assert.equal(select.disabled,false);
  assert.equal(context.dirty(),false);
  assert.deepEqual(bodies(calls),['read','{"defaultCompact":"bare"}','read']);
});

test('returning to the foreground rereads unless on the login page or in the settings dialog',async()=>{
  const settle=()=>new Promise(resolve=>setImmediate(resolve));
  const visible=load({defaultCompact:'main',configured:true});
  visible.nodes.app.hidden=false;
  visible.context.refreshUserSettings();
  await settle();
  assert.equal(visible.calls.length,1);

  // 设置弹窗开着时不重读，免得盖掉还没保存的选择。
  const dialogOpen=load({defaultCompact:'main',configured:true});
  dialogOpen.nodes.app.hidden=false;dialogOpen.nodes['appearance-dialog'].open=true;
  dialogOpen.context.refreshUserSettings();
  await settle();
  assert.equal(dialogOpen.calls.length,0);

  const loginPage=load({defaultCompact:'main',configured:true});
  loginPage.context.refreshUserSettings();
  await settle();
  assert.equal(loginPage.calls.length,0);
});
