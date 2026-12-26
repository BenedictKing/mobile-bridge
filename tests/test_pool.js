'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {PoolPanel}=require('../web/pool.js');

test('a legacy hidden account shortcut is no longer a browser appearance preference',()=>{
  const appearance=require('../web/presentation.js');
  const settings=appearance.normalize({showAccounts:false,theme:'dark'});
  assert.equal(settings.showAccounts,undefined);
  assert.equal(settings.theme,'dark');
});

class FakeNode{
  constructor(tag){this.tag=tag;this.children=[];this.dataset={};this.className='';this.textContent='';}
  append(...nodes){this.children.push(...nodes);}
  replaceChildren(...nodes){this.children=[...nodes];}
  setAttribute(){}
}
function find(node,predicate,rows=[]){
  if(predicate(node))rows.push(node);
  for(const child of node.children||[])find(child,predicate,rows);
  return rows;
}
function fixture(kind){
  const root=new FakeNode('div'),calls=[];
  const panel=new PoolPanel({
    root,kind,label:kind,
    read:async()=>({}),
    request:async(action,payload)=>{
      calls.push({action,payload});
      return {...panel.value,thresholds:payload.thresholds||panel.value.thresholds};
    },
  });
  panel.value={kind,autoSwitch:true,accounts:[],history:[],thresholds:{switch:99,longTerm:99,resetCard:98}};
  panel.render();
  return {panel,root,calls};
}
function inputs(root){return find(root,node=>node.className==='pool-threshold-input');}

test('threshold fields are per agent and reset cards are zcode-only',()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const zcode=fixture('zcode'),kimi=fixture('kimi');
  assert.deepEqual(inputs(zcode.root).map(input=>input.dataset.key),['switch','longTerm','resetCard']);
  assert.deepEqual(inputs(kimi.root).map(input=>input.dataset.key),['switch','longTerm']);
  assert.equal(inputs(zcode.root)[2].value,98);
});

test('saving thresholds sends percentages through the settings action',async()=>{
  const {panel,root,calls}=fixture('zcode');
  const controls=inputs(root);
  controls[0].value='97.5';controls[1].value='99.5';controls[2].value='96';
  const save=find(root,node=>node.textContent==='保存阈值')[0];
  await save.onclick();
  assert.equal(calls.length,1);
  assert.equal(calls[0].action,'settings');
  assert.deepEqual(calls[0].payload,{thresholds:{switch:97.5,longTerm:99.5,resetCard:96}});
  assert.equal(panel.error,'');
});

test('invalid percentages stay local and show an error',async()=>{
  const {panel,root,calls}=fixture('kimi');
  inputs(root)[0].value='0';
  const save=find(root,node=>node.textContent==='保存阈值')[0];
  await save.onclick();
  assert.equal(calls.length,0);
  assert.equal(panel.error,'阈值必须大于 0 且不超过 100');
});

test('login copy button hands the challenge URL to BridgeClipboard',async()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const {panel,root}=fixture('kimi');
  const copies=[];
  globalThis.window={BridgeClipboard:{copy:async(getText,button)=>{copies.push({text:await getText(),button});}}};
  const url='https://example.com/device?user_code=ABCD';
  panel.login={phase:'waiting',challenge:{url,userCode:'ABCD'},deadline:Date.now()+60000,provider:'',error:''};
  panel.render();
  const copy=find(root,node=>node.textContent==='复制链接')[0];
  assert.ok(copy,'login box should render a copy button');
  await copy.onclick();
  assert.equal(copies.length,1);
  assert.equal(copies[0].text,url);
  assert.equal(copies[0].button,copy);
});

test('a failed login cancellation keeps the box open and shows the error',async()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const {panel,root}=fixture('kimi');
  panel.request=async action=>{if(action==='login/cancel')throw Error('网关不可达');return {};};
  panel.login={phase:'waiting',challenge:{url:'https://example.com/device'},deadline:Date.now()+60000,provider:'',error:''};
  panel.render();
  await find(root,node=>node.textContent==='取消登录')[0].onclick();
  assert.ok(panel.login,'登录框必须保留：服务端可能仍在等待授权');
  assert.equal(panel.error,'网关不可达');
  assert.equal(find(root,node=>node.textContent==='取消登录').length,1,'按钮必须恢复可点');
});

test('a successful login cancellation closes the box and confirms',async()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const {panel,root}=fixture('kimi');
  const calls=[];
  panel.request=async action=>{calls.push(action);return {};};
  panel.login={phase:'waiting',challenge:{url:'https://example.com/device'},deadline:Date.now()+60000,provider:'',error:''};
  panel.render();
  await find(root,node=>node.textContent==='取消登录')[0].onclick();
  assert.equal(panel.login,null);
  assert.deepEqual(calls,['login/cancel']);
  assert.equal(find(root,node=>node.textContent==='登录已取消').length,1);
});

test('successful pool actions confirm, failures never report success',async()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const notices=[];
  globalThis.BridgeFeedback={ok:text=>notices.push(text)};
  try{
    const {panel}=fixture('kimi');
    await panel.perform('refresh');
    await panel.perform('switch',{id:'a',confirmed:true});
    await panel.perform('settings',{autoSwitch:false});
    assert.deepEqual(notices,['额度已刷新','账号已切换','自动切换设置已保存']);
    // 阈值保存已有 notice，不应再叠一条通用提示。
    await panel.perform('settings',{thresholds:{switch:99}});
    assert.equal(notices.length,3);
    panel.request=async()=>{throw Error('网关不可达');};
    await panel.perform('remove',{id:'a',confirmed:true});
    assert.equal(notices.length,3,'失败时不得报成功');
    assert.equal(panel.error,'网关不可达');
  }finally{delete globalThis.BridgeFeedback;}
});

test('shared success feedback delegates to the main toast, with a #toast fallback',()=>{
  const vm=require('node:vm'),fs=require('node:fs'),path=require('node:path');
  const toasts=[],timers=[],classes=[],button={classList:{add:name=>classes.push('+'+name),remove:name=>classes.push('-'+name)}};
  const context={
    window:{toast:text=>toasts.push(text)},
    document:{getElementById:()=>null},
    BridgeI18n:{t:source=>source==='已保存'?'Saved':source},
    setTimeout:(fn,ms)=>{timers.push({fn,ms});return timers.length;},
    clearTimeout:()=>{},
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync(path.join(__dirname,'..','web','message-actions.js'),'utf8'),context);
  context.window.BridgeFeedback.ok('已保存',button);
  assert.deepEqual(toasts,['Saved'],'成功提示应复用主界面 toast');
  assert.deepEqual(classes,['+copied']);
  timers[0].fn();
  assert.deepEqual(classes,['+copied','-copied']);
  // 没有 app.js 的全局 toast 时，退回页面自带的 #toast 元素。
  const fallback={hidden:true,textContent:''};
  context.window.toast=undefined;
  context.document.getElementById=id=>id==='toast'?fallback:null;
  context.window.BridgeFeedback.ok('额度已刷新');
  assert.equal(fallback.hidden,false);
  assert.equal(fallback.textContent,'额度已刷新');
});

test('icon copy buttons signal success through state and labels, keeping their icon markup',async()=>{
  const vm=require('node:vm'),fs=require('node:fs'),path=require('node:path');
  const timers=[],copied=[],classes=new Set(['icon-action']);
  const button={innerHTML:'<svg></svg>',textContent:'',title:'复制',attributes:{'aria-label':'复制'},disabled:false,
    classList:{contains:name=>classes.has(name),add:name=>classes.add(name),remove:name=>classes.delete(name)},
    getAttribute(name){return this.attributes[name];},setAttribute(name,value){this.attributes[name]=String(value);}};
  const context={
    window:{},document:{},navigator:{clipboard:{writeText:async text=>{copied.push(text);}}},
    BridgeI18n:{t:source=>source},
    setTimeout:(fn,ms)=>{timers.push({fn,ms});return timers.length;},
    clearTimeout:()=>{},
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync(path.join(__dirname,'..','web','message-actions.js'),'utf8'),context);
  await context.window.BridgeClipboard.copy(()=>'正文',button);
  assert.deepEqual(copied,['正文']);
  assert.equal(button.innerHTML,'<svg></svg>','不能用文字覆盖图标');
  assert.equal(button.textContent,'');
  assert.equal(button.attributes['aria-label'],'已复制');
  assert.ok(classes.has('copied'));
  timers[0].fn();
  assert.equal(button.attributes['aria-label'],'复制');
  assert.equal(button.title,'复制');
  assert.ok(!classes.has('copied'));
});

test('overview groups every saved account by current / saved / needs sign-in',()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const {PoolOverview}=require('../web/pool.js');
  const kimi=fixture('kimi').panel,minimax=fixture('minimax').panel;
  kimi.label='Kimi';minimax.label='MiniMax';
  kimi.value.accounts=[{id:'k2',label:'备用号',status:'active'},{id:'k1',label:'主号',active:true,status:'active',quota:{limits:[]}}];
  minimax.value.accounts=[{id:'m1',label:'失效号',status:'reauth_required'}];
  const root=new FakeNode('div');
  const overview=new PoolOverview({root,panels:[kimi,minimax],codex:{value:()=>({activeId:'c1',accounts:[{id:'c1',name:'Codex 号',kind:'api',baseUrl:'https://x',model:'m'}]}),refresh(){}}});
  overview.render();
  const groups=find(root,node=>node.className==='pool-group').map(group=>({
    title:group.children[0].children[0].textContent,
    ids:group.children[1].children.map(card=>card.dataset.account),
  }));
  assert.deepEqual(groups,[
    {title:'当前账号',ids:['c1','k1']},
    {title:'其他已保存',ids:['k2']},
    {title:'需要重新登录',ids:['m1']},
  ]);
  const expired=find(root,node=>node.dataset?.account==='m1')[0];
  const labels=find(expired,node=>node.tag==='button').map(node=>node.textContent);
  assert.ok(labels.includes('重新登录'),'失效账号只给重新登录出口');
  assert.ok(!labels.includes('切换到此账号'),'失效账号不能切换');
});

/* ---- 备注名 ---- */

class MarkedNode extends FakeNode{
  constructor(tag){super(tag);this.parentElement=null;this.attributes={};}
  // 够用的 DOM 片段：父子链 + closest / contains，让「输入框持有焦点」的判定能在测试里成立。
  append(...nodes){super.append(...nodes);for(const node of nodes)node.parentElement=this;}
  setAttribute(name,value){this.attributes[name]=String(value);}
  closest(selector){for(let node=this;node;node=node.parentElement){const names=String(node.className||'').split(/\s+/);if(selector.split('.').filter(Boolean).every(name=>names.includes(name)))return node;}return null;}
  contains(node){for(;node;node=node.parentElement)if(node===this)return true;return false;}
}
function remarkFixture(){
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new MarkedNode(tag)};
  const root=new MarkedNode('div'),calls=[];
  const panel=new PoolPanel({root,kind:'kimi',label:'Kimi',read:async()=>({}),
    request:async(action,payload)=>{calls.push({action,payload});return {...panel.value,thresholds:payload.thresholds||panel.value.thresholds};}});
  panel.value={kind:'kimi',autoSwitch:true,history:[],thresholds:{switch:99,longTerm:99},accounts:[
    {id:'k1',label:'登月者8108',nickname:'登月者8108',region:'REGION_CN',status:'active',quota:{limits:[]}},
    {id:'k2',label:'账号-21451766',nickname:'tangzy0223',status:'active',quota:{limits:[]}},
  ]};
  return {panel,root,calls};
}
const cardOf=(root,id)=>find(root,node=>node.dataset?.account===id)[0];
const editorOf=(root,id)=>find(cardOf(root,id),node=>node.className==='pool-remark')[0];

test('a card is titled by its remark and keeps the provider name as subtitle',()=>{
  const {panel,root}=remarkFixture();
  panel.value.accounts[0].remark='小米 14';
  panel.value.accounts[1].remark='备用号';
  panel.render();
  const first=cardOf(root,'k1'),second=cardOf(root,'k2');
  assert.equal(find(first,node=>node.tag==='h3')[0].textContent,'小米 14');
  assert.equal(find(first,node=>node.className==='pool-card-meta')[0].textContent,'登月者8108 · REGION_CN');
  assert.equal(find(second,node=>node.tag==='h3')[0].textContent,'备用号');
  assert.equal(find(second,node=>node.className==='pool-card-meta')[0].textContent,'账号-21451766 · tangzy0223');
  // 没设备注的账号仍显示原名；备注与原名相同时不重复显示。
  panel.value.accounts[1].remark='账号-21451766';
  panel.render();
  assert.equal(find(cardOf(root,'k2'),node=>node.className==='pool-card-meta')[0].textContent,'tangzy0223');
  // 「全部」里的卡片在副标题前带接入名。
  assert.equal(find(panel.card(panel.value.accounts[0],{prefix:true}),node=>node.className==='pool-card-meta')[0].textContent,'Kimi · 登月者8108 · REGION_CN');
});

test('confirmations and the re-login box name a renamed account by remark and original name',()=>{
  const {panel}=remarkFixture();
  panel.value.accounts[1].remark='备用号';
  const prompts=[];
  globalThis.window={confirm:message=>{prompts.push(message);return false;}};
  panel.switchTo(panel.value.accounts[1]);
  panel.removeAccount(panel.value.accounts[0]);
  assert.ok(prompts[0].endsWith('\n备用号（账号-21451766）'),prompts[0]);
  assert.ok(prompts[1].endsWith('\n登月者8108'),prompts[1]);
  panel.login={phase:'pick',reauthId:'k2',provider:'',error:''};
  panel.render();
  assert.equal(find(panel.root,node=>node.tag==='h3'&&node.className==='')[0].textContent,'重新登录 · 备用号（账号-21451766）');
});

test('ZCode switch asks to finish desktop tasks before force-quitting the app',async()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const prompts=[];
  globalThis.window={confirm:message=>{prompts.push(message);return true;}};
  const {panel,calls}=fixture('zcode');
  await panel.switchTo({id:'z-target',name:'备用账号'});
  assert.ok(prompts[0].startsWith('确认已结束 ZCode 桌面端所有任务（包括未在网关打开的会话）？'));
  assert.ok(prompts[0].includes('切换会强制退出并重启桌面端'));
  assert.deepEqual(calls,[{action:'switch',payload:{id:'z-target',confirmed:true}}]);
  const {panel:kimi}=fixture('kimi');
  prompts.length=0;
  kimi.switchTo({id:'k-target',name:'Kimi账号'});
  assert.ok(prompts[0].startsWith('确认切换账号？有回合进行中时无法切换'));
});

test('the ⋯ menu opens an inline remark editor and saving posts the remark action',async()=>{
  const {panel,root,calls}=remarkFixture();
  const notices=[];
  globalThis.BridgeFeedback={ok:text=>notices.push(text)};
  try{
    panel.render();
    const open=find(cardOf(root,'k1'),node=>node.textContent==='设置备注名')[0];
    await open.onclick();
    assert.equal(panel.editing.id,'k1');
    let form=editorOf(root,'k1');
    assert.ok(form,'the editor renders inside the card, without a dialog');
    const input=find(form,node=>node.tag==='input')[0];
    assert.equal(input.value,'');
    assert.equal(input.maxLength,40);
    input.value='  小米 14 注册  ';input.oninput();
    await form.onsubmit({preventDefault(){}});
    assert.deepEqual(calls,[{action:'remark',payload:{id:'k1',name:'小米 14 注册'}}]);
    assert.equal(panel.editing,null);
    assert.equal(editorOf(root,'k1'),undefined);
    assert.deepEqual(notices,['备注已保存']);
    // 菜单项随已有备注改名；清空后保存即删除备注。
    panel.value.accounts[0].remark='小米 14 注册';panel.render();
    assert.ok(find(cardOf(root,'k1'),node=>node.textContent==='修改备注名')[0]);
    assert.equal(find(cardOf(root,'k1'),node=>node.textContent==='设置备注名').length,0);
    await find(cardOf(root,'k1'),node=>node.textContent==='修改备注名')[0].onclick();
    form=editorOf(root,'k1');
    assert.equal(find(form,node=>node.tag==='input')[0].value,'小米 14 注册','再打开时输入框预填现有备注');
    const clear=find(form,node=>node.tag==='input')[0];clear.value='   ';clear.oninput();
    await find(form,node=>node.textContent==='保存')[0].onclick();
    assert.deepEqual(calls[1],{action:'remark',payload:{id:'k1',name:''}});
    assert.deepEqual(notices,['备注已保存','已清除备注名']);
  }finally{delete globalThis.BridgeFeedback;}
});

test('a failed save keeps the editor open with the text and shows the error',async()=>{
  const {panel,root,calls}=remarkFixture();
  panel.render();
  panel.openEditor('k2');
  let form=editorOf(root,'k2');
  find(form,node=>node.tag==='input')[0].value='备用号';
  find(form,node=>node.tag==='input')[0].oninput();
  panel.request=async()=>{throw Error('网关不可达');};
  await panel.saveRemark();
  assert.equal(calls.length,0);
  assert.equal(panel.editing.id,'k2');
  assert.equal(panel.editing.value,'备用号');
  form=editorOf(root,'k2');
  assert.equal(find(form,node=>node.tag==='input')[0].value,'备用号');
  const alert=find(form,node=>node.attributes?.role==='alert')[0];
  assert.ok(alert,'the save error is shown inside the editor');
  assert.equal(alert.textContent,'网关不可达');
  assert.equal(panel.busy,false);
  // 取消丢弃草稿，不发请求。
  find(form,node=>node.textContent==='取消')[0].onclick();
  assert.equal(panel.editing,null);
  assert.equal(calls.length,0);
});

test('Enter saves unless it confirms an IME composition; Escape cancels',async()=>{
  const {panel,root,calls}=remarkFixture();
  panel.render();
  panel.openEditor('k1');
  let form=editorOf(root,'k1');
  const input=find(form,node=>node.tag==='input')[0];
  const event={key:'Enter',preventDefault(){this.prevented=true;}};
  input.value='小米 14';input.oninput();
  form.onkeydown({...event,isComposing:true});
  form.onkeydown({...event,keyCode:229});
  panel.composedAt=Date.now();
  form.onkeydown({...event});
  await new Promise(resolve=>setTimeout(resolve,120));
  assert.equal(calls.length,0,'IME 确认候选词的回车不能保存');
  panel.composedAt=0;
  await form.onkeydown(event);
  assert.equal(event.prevented,true,'回车不能触发表单的隐式提交两次');
  assert.equal(calls.length,1);
  assert.equal(panel.editing,null);
  panel.openEditor('k1');
  form=editorOf(root,'k1');
  const escape={key:'Escape',preventDefault(){this.prevented=true;},stopPropagation(){this.stopped=true;}};
  form.onkeydown({...escape,isComposing:true});
  assert.ok(panel.editing,'组词中的 Esc 属于输入法');
  form.onkeydown(escape);
  assert.equal(panel.editing,null);
  assert.ok(escape.prevented&&escape.stopped,'Esc 只关编辑框，不能连带关掉账号对话框');
});

test('re-renders wait while the remark input has focus and catch up after it blurs',()=>{
  const {panel,root}=remarkFixture();
  const {PoolOverview}=require('../web/pool.js');
  const overviewRoot=new MarkedNode('div');
  const overview=new PoolOverview({root:overviewRoot,panels:[panel],codex:{value:()=>({accounts:[]}),refresh(){}}});
  // 与 app.js 的接线一致：池面板每次重绘后同步「全部」。
  panel.onRender=()=>overview.render();
  panel.render();
  const before=panel.root.children,overviewBefore=overviewRoot.children;
  panel.openEditor('k1');
  assert.notEqual(panel.root.children,before);
  assert.notEqual(overviewRoot.children,overviewBefore);
  // 输入框获得焦点：额度刷新完成等后台重绘全部推迟，否则输入法组词会被打断。
  const overviewInput=find(editorOf(overviewRoot,'k1'),node=>node.tag==='input')[0];
  const typingOverview=overviewRoot.children;
  document.activeElement=overviewInput;
  panel.render();overview.render();
  assert.equal(overviewRoot.children,typingOverview,'「全部」不在输入时重建');
  assert.equal(panel.renderPending,false,'别的容器里的输入框不挡本池标签的重绘');
  const input=find(editorOf(panel.root,'k1'),node=>node.tag==='input')[0];
  const typing=panel.root.children;
  document.activeElement=input;
  panel.render();
  assert.equal(panel.root.children,typing,'池标签不在输入时重建');
  assert.equal(panel.renderPending,true);
  // 失焦后补上（点别处时输入框先失焦，随后才触发各种点击处理，这里直接走补绘）。
  document.activeElement=null;
  panel.flushEdit();
  assert.notEqual(panel.root.children,typing);
  assert.equal(panel.renderPending,false);
  // 保存中即使输入框仍有焦点也要重绘（按钮要变成保存中的状态）。
  document.activeElement=input;
  panel.editing.saving=true;
  panel.render();
  assert.equal(panel.renderPending,false);
  assert.notEqual(panel.root.children,typing);
  // 数据没变时「全部」不重建：Codex 面板每 2 秒轮询一次，不能把刚打开的 ⋯ 菜单冲掉。
  document.activeElement=null;
  overview.render();
  const stable=overviewRoot.children;
  overview.render();
  assert.equal(overviewRoot.children,stable);
  panel.value.accounts[0].quota={limits:[{name:'',used:50,limit:100}]};
  overview.render();
  assert.notEqual(overviewRoot.children,stable);
});

test('a remark draft follows its account and is dropped once the account is gone',()=>{
  const {panel,root}=remarkFixture();
  panel.render();
  panel.openEditor('k2');
  find(editorOf(root,'k2'),node=>node.tag==='input')[0].value='备用号';
  find(editorOf(root,'k2'),node=>node.tag==='input')[0].oninput();
  // 任何一次重绘（切换标签、后台刷新）之后，草稿都还在。
  panel.render();
  assert.equal(find(editorOf(root,'k2'),node=>node.tag==='input')[0].value,'备用号');
  // 同一账号再点一次菜单只是把焦点放回输入框，不清草稿。
  panel.openEditor('k2');
  assert.equal(panel.editing.value,'备用号');
  // 账号被删掉后（比如在另一台设备上），编辑状态随之清理。
  panel.value.accounts=[panel.value.accounts[0]];
  panel.render();
  assert.equal(panel.editing,null);
});

/* ---- 账号池标签 ---- */

// 标签按钮比卡片多用到一个 DOM 面：选中态的 classList.toggle。
class TabNode extends FakeNode{
  constructor(tag){super(tag);this.classList={toggle(){}};}
}
const poolOf=(kind,size)=>({kind,autoSwitch:true,thresholds:{switch:99,longTerm:99,resetCard:98},history:[],
  accounts:Array.from({length:size},(_,index)=>({id:kind+(index+1),label:'账号 '+(index+1),status:'active'}))});

// 「账号与接入」的标签栏（app.js）配上真实的 PoolPanel / PoolOverview；各接入的读取由测试逐个放行，
// 模拟有的接入先回来、有的后回来。
function poolTabsFixture({tab='zcode'}={}){
  const vm=require('node:vm'),fs=require('node:fs');
  const {PoolPanel,PoolOverview}=require('../web/pool.js');
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new TabNode(tag)};
  const nodes={};
  const $=id=>nodes[id]||(nodes[id]=Object.assign(new TabNode('div'),{id,open:false,showModal(){this.open=true;}}));
  const reads=[];
  const take=url=>{
    const read=reads.find(item=>item.url===url&&!item.settled);
    assert.ok(read,`没有挂起的 ${url} 读取`);
    read.settled=true;
    return read;
  };
  const settle=async()=>{for(let round=0;round<8;round++)await new Promise(resolve=>setImmediate(resolve));};
  class AccountsPanel{
    constructor(options){Object.assign(this,options);this.value=null;}
    async refresh(){const value=await this.read();this.value=value;this.onUpdate(value);}
  }
  const app=fs.readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=app.indexOf('function initializeAccounts'),end=app.indexOf("$('accounts-button').onclick",start);
  assert.ok(start>0&&end>start,'pool tab slice exists');
  const context={
    $,t:value=>value,api:url=>new Promise((resolve,reject)=>reads.push({url,resolve,reject})),
    PoolPanel,PoolOverview,AccountsPanel,AccountPanel:class{schedule(){}clear(){}},
    ignoreSubmission:()=>{},BridgeLazy:{load:async()=>{}},lazyFailed:(_message,error)=>{throw error;},
    document:globalThis.document,localStorage:{getItem:()=>tab,setItem(){}},
    accountPanel:null,accountsPanel:null,poolTabSections:[],activePool:0,accountsLoading:false,
  };
  vm.runInNewContext(app.slice(start,end),context);
  return {
    context,reads,$,
    open:()=>context.openAccounts(),
    reply:(url,value)=>{take(url).resolve(value);return settle();},
    fail:(url,message)=>{take(url).reject(Error(message));return settle();},
    // 标签上显示的数字：'' 即不显示。
    counts:()=>Object.fromEntries(context.poolTabSections.map(section=>[section.key,section.countNode.textContent])),
    // 窄屏标签栏：可视区 358px，标签按「基础宽度 + 数字宽度」排开，位置随 scrollLeft 变化。面板首次打开后调用。
    narrow(scrollStart=0){
      const bar=$('pool-tabs'),base={all:60,codex:72,zcode:66,kimi:58,minimax:82,workbuddy:150};
      bar.scrollLeft=scrollStart;bar.getBoundingClientRect=()=>({left:0,right:358});
      for(const section of context.poolTabSections){
        const width=item=>base[item.key]+7*item.countNode.textContent.length;
        const start=()=>context.poolTabSections.slice(0,context.poolTabSections.indexOf(section)).reduce((sum,item)=>sum+width(item)+4,0);
        section.button.offsetWidth=1;
        section.button.getBoundingClientRect=()=>{const left=start();return{left:left-bar.scrollLeft,right:left+width(section)-bar.scrollLeft};};
      }
      return bar;
    },
  };
}

test('opening the accounts panel reads every access, not only the active tab',async()=>{
  const app=poolTabsFixture({tab:'zcode'});
  await app.open();
  assert.equal(app.$('accounts-dialog').open,true);
  // 每个接入各读一次，与当前停在哪个标签无关。
  assert.deepEqual(app.reads.map(read=>read.url),['/api/accounts','/api/pool/zcode','/api/pool/kimi','/api/pool/minimax','/api/pool/workbuddy']);
  // 读到之前谁都不显示数字，包括「全部」。
  assert.deepEqual(app.counts(),{all:'',codex:'',zcode:'',kimi:'',minimax:'',workbuddy:''});
  await app.reply('/api/accounts',{accounts:[]});
  await app.reply('/api/pool/zcode',poolOf('zcode',4));
  // 还有接入没回来：它们和「全部」继续空着，不把没读到的按 0 计。
  assert.deepEqual(app.counts(),{all:'',codex:'0',zcode:'4',kimi:'',minimax:'',workbuddy:''});
  await app.reply('/api/pool/kimi',poolOf('kimi',2));
  await app.reply('/api/pool/minimax',poolOf('minimax',5));
  assert.deepEqual(app.counts(),{all:'',codex:'0',zcode:'4',kimi:'2',minimax:'5',workbuddy:''});
  // 没点过 CodeBuddy / WorkBuddy 标签，数字照样在，合计也齐了。
  await app.reply('/api/pool/workbuddy',poolOf('workbuddy',1));
  assert.deepEqual(app.counts(),{all:'12',codex:'0',zcode:'4',kimi:'2',minimax:'5',workbuddy:'1'});
});

test('reopening the panel re-reads every access so counts follow the pools without a tab visit',async()=>{
  // 停在「全部」和停在具体池两种情况都读全部接入，且各读一次。
  for(const tab of ['all','zcode']){
    const app=poolTabsFixture({tab});
    await app.open();
    await app.reply('/api/accounts',{accounts:[]});
    for(const kind of ['zcode','kimi','minimax','workbuddy'])await app.reply('/api/pool/'+kind,poolOf(kind,2));
    assert.deepEqual(app.counts(),{all:'8',codex:'0',zcode:'2',kimi:'2',minimax:'2',workbuddy:'2'});
    // 每次打开都重新读取，不沿用上一次打开时的数字。
    await app.open();
    assert.equal(app.reads.length,10);
    await app.reply('/api/accounts',{accounts:[{id:'c1',name:'Codex 号',kind:'api',baseUrl:'https://x',model:'m'}]});
    await app.reply('/api/pool/zcode',poolOf('zcode',1));
    await app.reply('/api/pool/kimi',poolOf('kimi',2));
    await app.reply('/api/pool/minimax',poolOf('minimax',2));
    await app.reply('/api/pool/workbuddy',poolOf('workbuddy',5));
    assert.deepEqual(app.counts(),{all:'11',codex:'1',zcode:'1',kimi:'2',minimax:'2',workbuddy:'5'});
  }
});

test('an access that has never been read stays blank and keeps the total hidden',async()=>{
  const app=poolTabsFixture({tab:'zcode'});
  await app.open();
  await app.reply('/api/accounts',{accounts:[]});
  await app.reply('/api/pool/zcode',poolOf('zcode',4));
  await app.reply('/api/pool/kimi',poolOf('kimi',2));
  await app.reply('/api/pool/minimax',poolOf('minimax',2));
  await app.fail('/api/pool/workbuddy','网络异常');
  // 读失败的接入没有数字，也不能被当成 0 混进合计。
  assert.deepEqual(app.counts(),{all:'',codex:'0',zcode:'4',kimi:'2',minimax:'2',workbuddy:''});
  // 读到过之后，再次打开时读取失败就沿用上次读到的数字。
  await app.open();
  await app.reply('/api/accounts',{accounts:[]});
  for(const kind of ['zcode','kimi','minimax'])await app.reply('/api/pool/'+kind,poolOf(kind,kind==='zcode'?4:2));
  await app.reply('/api/pool/workbuddy',poolOf('workbuddy',1));
  assert.equal(app.counts().all,'9');
  await app.open();
  await app.reply('/api/accounts',{accounts:[]});
  for(const kind of ['zcode','kimi','minimax'])await app.reply('/api/pool/'+kind,poolOf(kind,kind==='zcode'?4:2));
  await app.fail('/api/pool/workbuddy','网络异常');
  assert.deepEqual(app.counts(),{all:'9',codex:'0',zcode:'4',kimi:'2',minimax:'2',workbuddy:'1'});
});

test('a narrow tab bar keeps the active tab in view as the counts widen the tabs',async()=>{
  const minimax=poolTabsFixture({tab:'minimax'});
  await minimax.open();
  // 数字到之前 MiniMax 刚好完整可见。
  const bar=minimax.narrow();
  assert.equal(bar.scrollLeft,0);
  await minimax.reply('/api/accounts',{accounts:[]});
  for(const kind of ['zcode','kimi','minimax','workbuddy'])await minimax.reply('/api/pool/'+kind,poolOf(kind,kind==='minimax'?5:2));
  // 左边的标签带上数字后变宽，把 MiniMax 挤出可视区：再校正一次。
  assert.deepEqual(minimax.counts(),{all:'11',codex:'0',zcode:'2',kimi:'2',minimax:'5',workbuddy:'2'});
  assert.equal(bar.scrollLeft,38);
  // 再次打开时数字已知，打开即滚到位。
  bar.scrollLeft=0;await minimax.open();
  assert.equal(bar.scrollLeft,38);
  // 被滚出左侧的当前标签往回滚；已在可视区内的不动。
  const codex=poolTabsFixture({tab:'codex'});
  await codex.open();
  const codexBar=codex.narrow(200);
  await codex.open();
  assert.equal(codexBar.scrollLeft,64);
  const all=poolTabsFixture({tab:'all'});
  await all.open();
  const allBar=all.narrow();
  await all.open();
  assert.equal(allBar.scrollLeft,0);
});

test('a quota window is labelled by name and length without repeating the length',()=>{
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const {panel,root}=fixture('zcode');
  panel.value.accounts=[{id:'z1',label:'账号',status:'active',quota:{
    limits:[
      {name:'Token 用量',used:10,limit:1000,windowUnit:'minute',windowDuration:300},
      {name:'积分用量',used:10,limit:1000,windowUnit:'minute',windowDuration:300},
      {name:'5小时额度',used:10,limit:1000,windowUnit:'minute',windowDuration:300},
      {name:'MCP 用量',used:0,limit:1000,windowUnit:'',auxiliary:true},
      {name:'',used:10,limit:100,windowUnit:'minute',windowDuration:300},
    ],
    weekly:{name:'周额度',used:10,limit:1000,windowUnit:'week'},
  }}];
  panel.render();
  const text=find(root,node=>!!node.textContent).map(node=>node.textContent);
  for(const label of ['Token 用量 · 5 小时','积分用量 · 5 小时','5小时额度','MCP 用量 · 辅助','5 小时','周额度'])
    assert.ok(text.includes(label),`missing ${label} in ${JSON.stringify(text)}`);
});

function zcodeAccount(extra={},quota={}){
  return {id:'z1',label:'账号-1766',status:'active',levelName:'Pro',plan:{version:'V2',billingCycle:'monthly',renewDate:'2027-01-24',expireDate:''},...extra,quota:{
    levelName:'Pro',limits:[{name:'Token 用量',used:1000,limit:1000,windowUnit:'minute',windowDuration:300,resetAt:'2099-01-01T00:00:00Z'},{name:'MCP 用量',used:0,limit:1000,auxiliary:true}],
    weekly:{name:'周额度',used:320,limit:1000,windowUnit:'week'},
    resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:Date.UTC(2099,0,20),weekExpireAt:null},...quota}};
}
function zcodeCards(row){
  globalThis.BridgeI18n={t:value=>value};
  globalThis.document={createElement:tag=>new FakeNode(tag)};
  const made=fixture('zcode');
  made.panel.value.accounts=[row];made.panel.render();
  made.texts=()=>find(made.root,node=>!!node.textContent).map(node=>node.textContent);
  made.buttons=()=>find(made.root,node=>node.tag==='button'&&/卡$/.test(node.textContent));
  return made;
}

test('a ZCode card shows the plan generation, level and subscription date',()=>{
  let made=zcodeCards(zcodeAccount());
  // 「套餐」后面紧跟套餐名，再接计费周期与日期，一行从左连排：这一行只有标题，没有另起的说明。
  const planWindow=()=>find(made.root,node=>node.className==='pool-window'&&find(node,n=>n.textContent==='套餐').length)[0];
  const planLine=()=>find(planWindow(),n=>!!n.textContent).map(n=>n.textContent);
  assert.deepEqual(planLine(),['套餐','V2 Pro',' · 包月 · 2027-01-24 自动续费']);
  assert.deepEqual(planWindow().children.map(n=>n.className),['pool-window-title inline']);
  // 官方对包年返回 ANNUALLY，不是 YEARLY。
  made=zcodeCards(zcodeAccount({levelName:'Lite',plan:{version:'V1',billingCycle:'annually',renewDate:'',expireDate:'2027-03-28'}},{levelName:'Lite',weekly:null}));
  assert.deepEqual(planLine(),['套餐','V1 Lite',' · 包年 · 2027-03-28 到期']);
  made=zcodeCards(zcodeAccount({levelName:'Lite',plan:{version:'V1',billingCycle:'',renewDate:'',expireDate:'2027-02-01'}},{levelName:'Lite',weekly:null}));
  assert.deepEqual(planLine(),['套餐','V1 Lite',' · 2027-02-01 到期']);
  // 版本或订阅读不到时只显示能确定的部分。
  made=zcodeCards(zcodeAccount({plan:undefined,levelName:'Start Plan'},{levelName:'Start Plan'}));
  assert.deepEqual(planLine(),['套餐','Start Plan']);
});

test('a ZCode card holding a Coding Plan and a Start Plan keeps the subscription first and lists the Start Plan balance apart',()=>{
  const made=zcodeCards(zcodeAccount({},{startPlan:{levelName:'Start Plan',limits:[{name:'GLM-5.4',used:99,limit:100,resetAt:'2099-01-01T05:00:00Z'}]}}));
  const texts=made.texts();
  const planWindow=find(made.root,node=>node.className==='pool-window'&&find(node,n=>n.textContent==='套餐').length)[0];
  assert.deepEqual(find(planWindow,n=>!!n.textContent).map(n=>n.textContent),['套餐','V2 Pro',' · 包月 · 2027-01-24 自动续费'],'套餐行仍是订阅');
  // 订阅的窗口在前，Start Plan 余额在后，标题点名归属。
  const at=label=>texts.indexOf(label);
  assert.ok(at('Token 用量 · 5 小时')>=0&&at('MCP 用量 · 辅助')>=0&&at('周额度')>=0,'订阅窗口仍在');
  assert.ok(at('Token 用量 · 5 小时')<at('MCP 用量 · 辅助')&&at('MCP 用量 · 辅助')<at('周额度')&&at('周额度')<at('Start Plan · GLM-5.4'),'Start Plan 余额排在订阅窗口之后');
  const startWindow=find(made.root,node=>(node.className==='pool-window'||node.className==='pool-window high')&&find(node,n=>n.textContent==='Start Plan · GLM-5.4').length)[0];
  // 体验额度不参与切换：已用 99% 也不用警示色，说明收在标题提示里。
  assert.equal(startWindow.className,'pool-window');
  assert.equal(find(startWindow,n=>n.textContent==='Start Plan · GLM-5.4')[0].title,'免费体验额度，不影响切换');
  assert.equal(find(startWindow,n=>n.textContent==='已用 99%').length,1);
});

test('a held reset card can be used from the card after confirmation, standby accounts included',async()=>{
  const {panel,root,calls,buttons}=zcodeCards(zcodeAccount()),prompts=[],notices=[];
  let agree=false;
  globalThis.window={confirm:text=>{prompts.push(text);return agree;}};
  globalThis.BridgeFeedback={ok:text=>notices.push(text)};
  try{
    assert.deepEqual(buttons().map(button=>[button.textContent,button.disabled]),[['使用 5 小时卡',false]],'只列出持有的卡');
    // 重置卡与套餐同样只占一行：张数后面接各类型张数与最早到期日，没有另起的说明。
    const cardWindow=find(root,node=>node.className==='pool-window'&&find(node,n=>n.textContent==='重置卡').length)[0];
    assert.deepEqual(cardWindow.children.map(n=>n.className),['pool-window-title inline']);
    const [label,count,note]=cardWindow.children[0].children.map(n=>n.textContent);
    assert.deepEqual([label,count],['重置卡','1']);
    // 没有周卡就不列周卡。
    assert.match(note,/^ · 5 小时 1 · 最早 .+ 到期$/);
    await buttons()[0].onclick();
    assert.equal(calls.length,0,'取消确认不发请求');
    assert.match(prompts[0],/账号-1766/);assert.match(prompts[0],/5 小时额度已用 100%/);assert.doesNotMatch(prompts[0],/周额度已用尽/);
    agree=true;
    await buttons()[0].onclick();
    assert.equal(calls[0].action,'reset-card');
    assert.deepEqual({...calls[0].payload,requestId:''},{id:'z1',resetType:'FIVE_HOUR',requestId:'',confirmed:true});
    assert.match(calls[0].payload.requestId,/^[a-zA-Z0-9-]{8,64}$/);
    assert.deepEqual(notices,['已使用重置卡，额度已刷新']);
    await buttons()[0].onclick();
    assert.notEqual(calls[1].payload.requestId,calls[0].payload.requestId,'成功后的下一次是新请求');
    assert.equal(panel.resets.size,0);
  }finally{delete globalThis.BridgeFeedback;}
});

test('a failed reset stays on its card and is retried under the same request id',async()=>{
  const {panel,buttons,texts}=zcodeCards(zcodeAccount()),ids=[],notices=[];
  globalThis.window={confirm:()=>true};
  globalThis.BridgeFeedback={ok:text=>notices.push(text)};
  try{
    const value=panel.value;
    panel.read=async()=>value;
    panel.request=async(action,payload)=>{ids.push(payload.requestId);if(ids.length===1)throw Error('重置结果不明，请稍后重试：HTTP 502');return {...value,resetCard:{id:'z1',outcome:'used',refreshed:false}};};
    await buttons()[0].onclick();
    assert.ok(texts().includes('重置结果不明，请稍后重试：HTTP 502'));
    assert.deepEqual(notices,[]);
    await buttons()[0].onclick();
    assert.equal(ids[1],ids[0]);
    assert.deepEqual(notices,['已使用重置卡，额度稍后更新']);
    assert.ok(!texts().some(text=>text.startsWith('重置结果不明')));
  }finally{delete globalThis.BridgeFeedback;}
});

test('an untouched window disables its card and a used-up week is pointed out',async()=>{
  const cards={availableCount:2,fiveHourCards:1,weekCards:1},idle=zcodeAccount({}, {resetCredits:cards});
  idle.quota.limits[0].used=0;
  let made=zcodeCards(idle);
  assert.deepEqual(made.buttons().map(button=>[button.textContent,button.disabled]),[['使用 5 小时卡',true],['使用周卡',false]]);
  assert.ok(made.texts().includes('5 小时额度还没有使用，暂时不用重置'));
  // 两种卡都持有才都列出；只持有周卡时不列 5 小时卡的 0。
  assert.ok(made.texts().includes(' · 5 小时 1 · 周卡 1'));
  made=zcodeCards(zcodeAccount({}, {resetCredits:{availableCount:1,fiveHourCards:0,weekCards:1}}));
  assert.deepEqual(made.buttons().map(button=>button.textContent),['使用周卡']);
  assert.ok(made.texts().includes(' · 周卡 1'));
  const prompts=[];
  globalThis.window={confirm:text=>{prompts.push(text);return false;}};
  made=zcodeCards(zcodeAccount({}, {resetCredits:cards,weekly:{name:'周额度',used:995,limit:1000,windowUnit:'week'}}));
  await made.buttons()[0].onclick();
  await made.buttons()[1].onclick();
  assert.match(prompts[0],/周额度已用尽，恢复 5 小时额度后仍然无法使用/);
  assert.match(prompts[1],/5 小时额度会一起恢复/);
  // V1 没有周额度窗口，周卡不提供按钮；没有卡时不显示按钮，重置卡一行也只有总张数，不列各类型的 0。
  assert.deepEqual(zcodeCards(zcodeAccount({}, {resetCredits:cards,weekly:null})).buttons().map(button=>button.textContent),['使用 5 小时卡']);
  const empty=zcodeCards(zcodeAccount({}, {resetCredits:{availableCount:0,fiveHourCards:0,weekCards:0}}));
  assert.equal(empty.buttons().length,0);
  const emptyLine=find(empty.root,node=>node.className==='pool-window'&&find(node,n=>n.textContent==='重置卡').length)[0].children[0];
  assert.deepEqual(emptyLine.children.map(n=>n.textContent),['重置卡','0']);
});

test('automatic card use has its own switch on the ZCode panel only',async()=>{
  const {panel,root,calls}=zcodeCards(zcodeAccount());
  const boxes=()=>find(root,node=>node.type==='checkbox');
  assert.deepEqual(boxes().map(box=>box.checked),[true,true]);
  assert.ok(find(root,node=>node.textContent==='自动使用 5 小时重置卡（含备用账号）').length);
  panel.value.autoSwitch=false;panel.render();
  assert.deepEqual(boxes().map(box=>box.checked),[false,true],'关闭自动切换不影响自动用卡');
  boxes()[1].checked=false;boxes()[1].onchange();
  assert.deepEqual(calls[0],{action:'settings',payload:{autoResetCard:false}});
  assert.equal(find(fixture('kimi').root,node=>node.type==='checkbox').length,1);
});
