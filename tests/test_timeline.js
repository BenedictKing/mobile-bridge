'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const {ChatTimeline}=require('../web/timeline.js');

class FakeClassList{
  constructor(node){this.node=node;}
  toggle(name,on){const names=new Set(this.node.className.split(/\s+/).filter(Boolean));if(on)names.add(name);else names.delete(name);this.node.className=[...names].join(' ');}
  contains(name){return this.node.className.split(/\s+/).includes(name);}
}
class FakeNode{
  constructor(tag='div'){
    this.tagName=tag.toUpperCase();this.children=[];this.parentNode=null;this.dataset={};this.className='';this.classList=new FakeClassList(this);
    this.attributes={};this.style={};this.hidden=false;this.textContent='';this.scrollTop=0;this.scrollHeight=2000;this.clientHeight=600;
    this.rect={top:100,bottom:700};this.listeners=new Map();
  }
  get firstChild(){return this.children[0]||null;}
  get nextSibling(){if(!this.parentNode)return null;return this.parentNode.children[this.parentNode.children.indexOf(this)+1]||null;}
  append(...nodes){for(const node of nodes)this.insertBefore(node,null);}
  insertBefore(node,before){
    if(node===before)return node;
    node.remove?.();
    const index=before==null?-1:this.children.indexOf(before);
    this.children.splice(index<0?this.children.length:index,0,node);
    if(typeof node!=='string')node.parentNode=this;
    return node;
  }
  replaceChildren(...nodes){this.textContent='';for(const child of this.children)if(typeof child!=='string')child.parentNode=null;this.children=[];this.append(...nodes);}
  remove(){if(!this.parentNode)return;const index=this.parentNode.children.indexOf(this);if(index>=0)this.parentNode.children.splice(index,1);this.parentNode=null;}
  replaceWith(node){if(!this.parentNode)return;this.parentNode.insertBefore(node,this);this.remove();}
  after(...nodes){if(!this.parentNode)return;let next=this.nextSibling;for(const node of nodes){this.parentNode.insertBefore(node,next);next=node.nextSibling;}}
  querySelector(){return null;}
  querySelectorAll(){return [];}
  addEventListener(type,handler){this.listeners.set(type,handler);}
  removeEventListener(type){this.listeners.delete(type);}
  setAttribute(name,value){this.attributes[name]=String(value);}
  removeAttribute(name){delete this.attributes[name];}
  getBoundingClientRect(){return this.rect;}
}

function setup(options={}){
  const ids={};
  for(const id of ['timeline','messages','older','newer','user-jump','user-jump-list','user-jump-count'])ids[id]=new FakeNode(id==='user-jump'?'details':'div');
  ids['user-jump'].hidden=true;
  global.document={documentElement:new FakeNode(),getElementById:id=>ids[id],createElement:tag=>new FakeNode(tag)};
  global.ResizeObserver=class{observe(){}disconnect(){}};
  global.requestAnimationFrame=callback=>{callback();return 1;};
  const timeline=new ChatTimeline({url:action=>action,request:async()=>({}),renderMeta(){},renderText(){},status(){},...options});
  return{timeline,ids};
}

function setupRecovery(){
  const fixture=setup(),container=fixture.ids.messages;
  container.insertBefore=(node,before)=>{
    const prior=container.children.indexOf(node);if(prior>=0)container.children.splice(prior,1);
    const index=container.children.indexOf(before);container.children.splice(index<0?container.children.length:index,0,node);
    node.replaceWith=replacement=>{const index=container.children.indexOf(node);if(index>=0)container.children.splice(index,1,replacement);};
  };
  return fixture;
}

test('duplicate and stale delta frames cannot append text twice or regress a cursor',()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=4;
  const row={key:'a',version:'v4',text:'once'};timeline.rows.set('a',{row,sequence:4});
  timeline.applyDelta({epoch:'e',sequence:4,rows:[{key:'a',prevVersion:'v3',version:'v4',append:'once'}]});
  timeline.applyDelta({epoch:'old',sequence:100,rows:[{key:'a',prevVersion:'v4',version:'v5',append:'wrong'}]});
  assert.equal(row.text,'once');assert.equal(timeline.sequence,4);timeline.dispose();
});

test('one mismatched delta keeps all rows and the cursor unchanged until recovery',async()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=1;
  const row={key:'a',version:'v1',text:'before'};timeline.rows.set('a',{row,sequence:1});
  let recover;timeline.read=()=>new Promise(resolve=>{recover=resolve;});
  timeline.apply=page=>{timeline.sequence=page.sequence;};
  const done=timeline.applyDelta({epoch:'e',sequence:2,meta:{status:'active'},rows:[{key:'a',prevVersion:'v1',version:'v2',append:'after'},{key:'missing',prevVersion:'x',version:'y',append:'lost'}]});
  assert.equal(row.text,'before');assert.equal(timeline.sequence,1);
  recover({epoch:'e',sequence:2,rows:[],meta:{}});await done;
  assert.equal(timeline.sequence,2);timeline.dispose();
});

test('delta recovery reads again until it covers frames received while awaiting the first snapshot',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';timeline.sequence=1;
  const reads=[],replies=[];timeline.read=(action,cursor)=>{reads.push({...cursor});return new Promise(resolve=>replies.push(resolve));};
  const first=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1',version:'v2',append:'A'}]});
  const second=timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'a',prevVersion:'v2',version:'v3',append:'B'}]});
  assert.equal(first,second);
  replies[0]({epoch:'e',sequence:2,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'A',version:'v2'}]});await Promise.resolve();
  assert.deepEqual(reads.map(cursor=>cursor.after),[1,2]);
  replies[1]({epoch:'e',sequence:3,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'AB',version:'v3'}]});await first;
  assert.equal(timeline.sequence,3);assert.equal(timeline.rows.get('a').row.text,'AB');timeline.dispose();
});

test('a delta arriving after the recovered snapshot can apply before promise cleanup',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';timeline.sequence=1;
  let reply;timeline.read=()=>new Promise(resolve=>{reply=resolve;});
  const done=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1',version:'v2',append:'A'}]});
  reply({epoch:'e',sequence:2,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'A',version:'v2'}]});await Promise.resolve();
  timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'a',prevVersion:'v2',version:'v3',append:'B'}]});await done;
  assert.equal(timeline.sequence,3);assert.equal(timeline.rows.get('a').row.text,'AB');timeline.dispose();
});

for(const kind of ['delta','changes'])test('a valid '+kind+' frame cannot advance past a delta recovery gap',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[{key:'b',role:'assistant',order:0,text:'before',version:'v1'}]});
  const reads=[],replies=[];timeline.read=(action,cursor)=>{reads.push(cursor.after);return new Promise(resolve=>replies.push(resolve));};
  const done=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1',version:'v2',append:'A'}]});
  if(kind==='delta')timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'b',prevVersion:'v1',version:'v2',append:'B'}]});
  else timeline.apply({epoch:'e',sequence:3,meta:{},rows:[{key:'b',role:'assistant',order:0,text:'beforeB',version:'v2'}]});
  assert.equal(timeline.sequence,1);assert.equal(timeline.rows.get('b').row.text,'before');
  replies[0]({epoch:'e',sequence:2,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'A',version:'v2'}]});await Promise.resolve();
  replies[1]({epoch:'e',sequence:3,meta:{},rows:[{key:'b',role:'assistant',order:0,text:'beforeB',version:'v2'}]});await done;
  assert.deepEqual(reads,[1,2]);assert.equal(timeline.rows.get('a').row.text,'A');assert.equal(timeline.rows.get('b').row.text,'beforeB');assert.equal(timeline.sequence,3);timeline.dispose();
});

test('history from a newer snapshot merges rows without advancing over a live recovery gap',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';timeline.sequence=1;
  const reads=[],replies=[];timeline.read=(action,cursor)=>{reads.push(cursor.after);return new Promise(resolve=>replies.push(resolve));};
  const done=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1',version:'v2',append:'A'}]});
  timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'a',prevVersion:'v2',version:'v3',append:'B'}]});
  timeline.apply({epoch:'e',sequence:4,meta:{},rows:[{key:'historical',role:'assistant',order:0,text:'newer historical snapshot',version:'v4'}]},false,true);
  assert.equal(timeline.sequence,1);assert.equal(timeline.rows.get('historical').sequence,4);
  replies[0]({epoch:'e',sequence:2,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'A',version:'v2'}]});await Promise.resolve();
  replies[1]({epoch:'e',sequence:3,meta:{},rows:[{key:'a',role:'assistant',order:1,text:'AB',version:'v3'}]});await done;
  assert.deepEqual(reads,[1,2]);assert.equal(timeline.sequence,3);assert.equal(timeline.rows.get('a').row.text,'AB');assert.equal(timeline.rows.get('historical').row.text,'newer historical snapshot');timeline.dispose();
});

test('reset starts a new recovery without an old response or cleanup replacing it',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';timeline.sequence=1;
  const replies=[];timeline.read=()=>new Promise(resolve=>replies.push(resolve));
  const old=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'old',prevVersion:'v1'}]});
  timeline.apply({epoch:'new',sequence:1,meta:{},rows:[]},true);
  const current=timeline.applyDelta({epoch:'new',sequence:2,rows:[{key:'new',prevVersion:'v1'}]});
  replies[0]({epoch:'e',sequence:2,meta:{},rows:[{key:'old',role:'assistant',order:0,text:'old',version:'v2'}]});await old;
  assert.equal(timeline.deltaRecovery,current);assert.equal(timeline.rows.has('old'),false);
  replies[1]({epoch:'new',sequence:2,meta:{},rows:[{key:'new',role:'assistant',order:0,text:'new',version:'v2'}]});await current;
  assert.equal(timeline.rows.get('new').row.text,'new');assert.equal(timeline.epoch,'new');timeline.dispose();
});

test('disposing during delta recovery discards the response without another read',async()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=1;
  let reply,reads=0;timeline.read=()=>{reads++;return new Promise(resolve=>{reply=resolve;});};
  const done=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1'}]});
  timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'a',prevVersion:'v2'}]});timeline.dispose();
  reply({epoch:'e',sequence:2,meta:{},rows:[]});await done;
  assert.equal(reads,1);assert.equal(timeline.sequence,1);assert.equal(timeline.deltaRecovery,null);
});

test('a recovery snapshot without progress reconnects instead of reading indefinitely',async()=>{
  const statuses=[],{timeline}=setupRecovery();timeline.status=text=>statuses.push(text);timeline.epoch='e';timeline.sequence=1;
  let reads=0,closed=0;timeline.subscription=()=>{closed++;};timeline.read=async()=>{reads++;return{epoch:'e',sequence:1,meta:{},rows:[]};};
  await timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1'}]});
  assert.equal(reads,1);assert.equal(timeline.sequence,1);assert.equal(closed,1);assert.deepEqual(statuses,['重新连接中']);timeline.dispose();
});

test('transport receives the recovery promise and waits until every deferred frame is applied',async()=>{
  const{timeline}=setupRecovery();timeline.epoch='e';timeline.sequence=1;
  let handlers;const previous=global.BridgeTransport;
  global.BridgeTransport={subscribe(url,value){handlers=value;return()=>{};}};
  try{
    timeline.updates();const replies=[];timeline.read=()=>new Promise(resolve=>replies.push(resolve));
    const done=handlers.onDelta({epoch:'e',sequence:2,rows:[{key:'a',prevVersion:'v1'}]});
    const deferred=handlers.onChanges({epoch:'e',sequence:3,meta:{},rows:[]});assert.equal(done,deferred);
    let synchronized=false;done.then(()=>{synchronized=true;});
    replies[0]({epoch:'e',sequence:2,meta:{},rows:[]});await Promise.resolve();assert.equal(synchronized,false);
    replies[1]({epoch:'e',sequence:3,meta:{},rows:[]});await done;assert.equal(synchronized,true);assert.equal(timeline.sequence,3);
  }finally{timeline.dispose();if(previous===undefined)delete global.BridgeTransport;else global.BridgeTransport=previous;}
});

test('an old delta recovery cannot reset a newer timeline generation',async()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=1;
  let recover,applied=0;timeline.read=()=>new Promise(resolve=>{recover=resolve;});timeline.apply=()=>{applied++;};
  const done=timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'missing',prevVersion:'x'}]});
  timeline.generation++;timeline.epoch='new';timeline.sequence=3;
  recover({epoch:'e',sequence:2,reset:true,rows:[],meta:{}});await done;
  assert.equal(applied,0);assert.equal(timeline.epoch,'new');assert.equal(timeline.sequence,3);timeline.dispose();
});

test('an old full frame cannot overwrite metadata or files',()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=4;timeline.meta={status:'idle'};
  timeline.apply({epoch:'e',sequence:3,rows:[],files:[{id:'old'}],meta:{status:'active'}});
  assert.deepEqual(timeline.meta,{status:'idle'});assert.equal(timeline.files.size,0);timeline.dispose();
});

test('history already ahead of the live cursor cannot receive an older append',async()=>{
  const{timeline}=setup();timeline.epoch='e';timeline.sequence=1;
  const row={key:'a',version:'same-prefix',text:'newer'};timeline.rows.set('a',{row,sequence:5});
  let recovered=0;timeline.read=async()=>{recovered++;return{epoch:'e',sequence:5};};timeline.apply=page=>{timeline.sequence=page.sequence;};
  await timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'a',prevVersion:'same-prefix',version:'old',append:'old append'}]});
  assert.equal(row.text,'newer');assert.equal(timeline.sequence,5);assert.equal(recovered,1);timeline.dispose();
});

function addUser(timeline,ids,key,text,top){
  const row={key,role:'user',text,order:timeline.rows.size};
  const node=new FakeNode();node.dataset.key=key;node.rect={top,bottom:top+80};
  timeline.rows.set(key,{row,sequence:1});timeline.nodes.set(key,{node,stamp:''});ids.messages.children.push(node);
  return row;
}

test('user jump lists only user messages and marks the latest at bottom',()=>{
  const{timeline,ids}=setup();
  const first=addUser(timeline,ids,'u1','第一条\n需要换行的消息',120);
  const second=addUser(timeline,ids,'u2','第二条消息',500);
  timeline.renderUserJump([first,{key:'a1',role:'assistant',text:'回复',order:1.5},second],true);
  assert.equal(ids['user-jump'].hidden,false);
  assert.equal(ids['user-jump-count'].textContent,'2');
  assert.equal(ids['user-jump-list'].children.length,2);
  assert.equal(ids['user-jump-list'].children[0].children[1].textContent,'第一条 需要换行的消息');
  assert.equal(ids['user-jump-list'].children[1].attributes['aria-current'],'location');
  assert.equal(ids['user-jump-list'].scrollTop,ids['user-jump-list'].scrollHeight);
  timeline.dispose();
});

test('Run source navigation loads older history and targets its original turn',async()=>{
  const{timeline,ids}=setup();
  const newer=addUser(timeline,ids,'newer','其他任务',500);newer.turnId='other-turn';
  timeline.hasMore=true;
  let pages=0;
  timeline.loadOlder=async()=>{pages++;const target=addUser(timeline,ids,'original','本任务',300);target.turnId='source-turn';timeline.hasMore=false;};
  assert.equal(await timeline.jumpToTurn('source-turn'),true);
  assert.equal(pages,1);
  assert.equal(ids.timeline.scrollTop,188);
  assert.equal(timeline.following,false);
  timeline.dispose();
});

test('Run source turn navigation waits for cold history to become available',()=>{
  const{timeline,ids}=setup({initialTurnId:'source-turn'}),jumped=[];
  ids.messages.insertBefore=node=>ids.messages.children.push(node);
  timeline.fillRecent=()=>{};
  timeline.jumpToTurn=id=>jumped.push(id);
  const page={epoch:'e',sequence:1,rows:[],files:[],meta:{loadingHistory:true},hasMore:false};
  timeline.apply(page,true);
  assert.deepEqual(jumped,[],'空历史占位不能消耗任务定位请求');
  timeline.apply({...page,sequence:2,meta:{loadingHistory:false},rows:[{key:'original',role:'user',text:'本任务',turnId:'source-turn',order:0}]});
  assert.deepEqual(jumped,['source-turn']);
  timeline.apply({...page,sequence:3,meta:{loadingHistory:false}});
  assert.deepEqual(jumped,['source-turn'],'后续更新不能把用户拉回原位置');
  timeline.dispose();
});

test('Run source navigation loads the beginning of a partially visible turn',async()=>{
  const{timeline,ids}=setup(),jumped=[];
  const later=addUser(timeline,ids,'later','任务进行中的补充',500);
  Object.assign(later,{turnId:'source-turn',order:30});
  timeline.hasMore=true;
  timeline.jumpToUser=async key=>jumped.push(key);
  timeline.loadOlder=async()=>{
    const first=addUser(timeline,ids,'first','原始任务',300);
    Object.assign(first,{turnId:'source-turn',order:10});
    const prior=addUser(timeline,ids,'prior','上一回合',100);
    Object.assign(prior,{turnId:'prior-turn',order:0});
  };
  assert.equal(await timeline.jumpToTurn('source-turn'),true);
  assert.deepEqual(jumped,['first'],'不能把当前加载到的后续补充误当成原始任务');
  timeline.dispose();
});

test('team conversations hide gateway protocol rows without hiding ordinary user messages',()=>{
  const{timeline,ids}=setup();
  timeline.hideInternalTeamMessages=true;
  const internal=[
    '[Team review] review instructions',
    '[Team context] delegated task context',
    '[Team delegation] planner instructions',
    '[Team historical issue routing] issue instructions',
    '[Team account quotas] usage context',
  ].map((text,index)=>({key:'internal-'+index,role:'user',text,order:index}));
  const ordinary={key:'ordinary',role:'user',text:'请检查团队画布',order:1};
  assert.ok(internal.every(row=>timeline.rowVisible(row)===false));
  assert.equal(timeline.rowVisible(ordinary),true);
  timeline.userIndex=[...internal.map(({key,text})=>({key,text})),ordinary];
  timeline.renderUserJump([ordinary]);
  assert.equal(ids['user-jump-count'].textContent,'1');
  assert.equal(ids['user-jump-list'].children[0].dataset.key,'ordinary');
  timeline.dispose();
});

test('Codex control envelopes stay out of the timeline and user jump index',()=>{
  const{timeline,ids}=setup();timeline.meta={agent:'codex'};
  const controls=[
    '<codex_internal_context source="user_goal">\nUser set goal status: "active".\n</codex_internal_context>',
    '<codex_internal_context source="goal">\nContinue working toward the active thread goal.',
    '<turn_aborted>\nThe user interrupted the previous turn on purpose.\n</turn_aborted>',
  ].map((text,index)=>({key:'control-'+index,role:'user',text,truncated:index===1,editable:true,order:index}));
  assert.ok(controls.every(row=>timeline.rowVisible(row)===false));
  const ordinary=[
    {key:'after',role:'user',text:'<turn_aborted>\n协议示例\n</turn_aborted>\n请保留这段正文'},
    {key:'mention',role:'user',text:'请解释 <codex_internal_context> 标签'},
    {key:'incomplete',role:'user',text:'<turn_aborted> 这个标记如何闭合？',truncated:false},
    {key:'assistant',role:'assistant',text:'<turn_aborted>助手正文</turn_aborted>'},
  ];
  assert.ok(ordinary.every(row=>timeline.rowVisible(row)===true));
  timeline.userIndex=controls.map(({key,text,truncated})=>({key,text,truncated}));
  timeline.renderUserJump(ordinary);
  assert.deepEqual(ids['user-jump-list'].children.map(button=>button.dataset.key),['after','mention','incomplete']);
  timeline.meta.agent='kimi';
  assert.ok(controls.every(row=>timeline.rowVisible(row)));
  timeline.renderUserJump(ordinary);
  assert.equal(ids['user-jump-list'].children.length,6);
  timeline.dispose();
});

test('user jump click scrolls to the message and scroll tracking updates the active item',()=>{
  const{timeline,ids}=setup();
  const first=addUser(timeline,ids,'u1','第一条',120),second=addUser(timeline,ids,'u2','第二条',500);
  timeline.renderUserJump([first,second]);
  ids['user-jump-list'].children[1].onclick();
  assert.equal(ids.timeline.scrollTop,388);
  assert.equal(timeline.following,false);
  assert.equal(ids['user-jump-list'].children[1].classList.contains('active'),true);
  timeline.updateUserJumpActive();
  assert.equal(ids['user-jump-list'].children[0].attributes['aria-current'],'location');
  assert.equal(ids['user-jump-list'].children[1].attributes['aria-current'],undefined);
  timeline.renderUserJump([]);
  assert.equal(ids['user-jump'].hidden,true);
  timeline.dispose();
});

test('user jump floats at the top right on phones and large screens',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.match(html,/<div class="timeline-shell">\s*<details id="user-jump"/);
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.chat\{position:relative\}/);
  assert.match(css,/\.user-jump\{position:absolute;z-index:4;top:8px;right:max\(16px,env\(safe-area-inset-right\)\)/);
  assert.match(css,/\.user-jump\{[^}]*margin:0/);
  assert.match(css,/\.composer\{position:relative;padding:6px 0 max\(8px,env\(safe-area-inset-bottom\)\)/);
  assert.match(css,/\.composer-options\.is-open\{display:grid\}/);
  assert.match(css,/\.user-jump-list\{max-height:min\(30dvh,280px\)/);
  assert.match(css,/@media\(min-width:721px\)\{\s*\.user-jump\{position:absolute/);
  assert.doesNotMatch(css,/\.user-jump\{display:none\}/);
});

test('composer tools and work modes use separate, labeled controls',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  const tools=html.match(/<button id="composer-options-button"[\s\S]*?<\/button>/)[0];
  const mode=html.match(/<div id="work-mode-button"[\s\S]*?<\/div>\s*<\/div>/)[0];
  assert.match(tools,/<rect x="4" y="4"/);
  assert.match(mode,/role="group" aria-label="工作模式"/);
  for(const workMode of ['default','plan','goal'])assert.match(mode,new RegExp('data-work-mode="'+workMode+'"'));
  assert.match(mode,/class="mode-label-full" data-i18n="普通模式">普通模式/);
  assert.match(mode,/class="mode-label-short" data-i18n="普通">普通/);
  assert.match(mode,/class="mode-label-full" data-i18n="计划模式">计划模式/);
  assert.match(mode,/class="mode-label-short" data-i18n="计划">计划/);
  assert.match(mode,/class="mode-label-full" data-i18n="目标模式">目标模式/);
  assert.match(mode,/class="mode-label-short" data-i18n="目标">目标/);
  assert.doesNotMatch(mode,/\stitle=/);
  assert.doesNotMatch(mode,/<svg/);
  assert.doesNotMatch(html,/id="mode-hint"/);
  assert.match(css,/\.mode-label-short\{display:none\}/);
  assert.match(css,/@media\(max-width:720px\)\{[\s\S]*?\.mode-label-full\{display:none\}[\s\S]*?\.mode-label-short\{display:inline\}/);
  assert.doesNotMatch(css,/mode-hint/);
});

test('user jump lists prompts from the meta index beyond the loaded window',()=>{
  const{timeline,ids}=setup();
  timeline.userIndex=[{key:'u-old',text:'很早的一条消息'},{key:'u1',text:'最新消息'}];
  const row=addUser(timeline,ids,'u1','最新消息',120);
  timeline.renderUserJump([row]);
  assert.equal(ids['user-jump'].hidden,false);
  assert.equal(ids['user-jump-count'].textContent,'2');
  assert.equal(ids['user-jump-list'].children.length,2);
  assert.equal(ids['user-jump-list'].children[0].children[1].textContent,'很早的一条消息');
  timeline.dispose();
});

test('jumping to an unloaded prompt pages history until the node exists',async()=>{
  const{timeline,ids}=setup();
  const newest=addUser(timeline,ids,'u1','最新消息',120);
  timeline.epoch='e1';timeline.sequence=1;timeline.hasMore=true;timeline.before=null;
  timeline.userIndex=[{key:'u-old',text:'很早的一条消息'},newest];
  timeline.renderUserJump([newest]);
  timeline.read=async()=>({epoch:'e1',sequence:2,before:'b0',hasMore:false,meta:{},
    rows:[{key:'u-old',role:'user',text:'很早的一条消息',order:0}]});
  const originalRender=timeline.renderRow.bind(timeline);
  timeline.renderRow=(row,open)=>{const node=originalRender(row,open);if(row.key==='u-old')node.getBoundingClientRect=()=>({top:300-ids.timeline.scrollTop,bottom:380-ids.timeline.scrollTop});return node;};
  await timeline.jumpToUser('u-old');
  assert.ok(timeline.nodes.has('u-old'),'paged row not loaded');
  assert.equal(ids.timeline.scrollTop,188,'viewport did not scroll to the row');
  assert.equal(timeline.userJumpButtons.get('u-old').classList.contains('active'),true);
  timeline.dispose();
});

test('ACP latest user edits use a branch while Codex keeps in-place edits',()=>{
  for(const testCase of [
    {agent:'kimi',label:'编辑并新建分支',action:'edit-fork'},
    {agent:'zcode',label:'编辑并新建分支',action:'edit-fork'},
    {agent:'codex',label:'编辑并重新发送',action:'edit'},
  ]){
    const{timeline}=setup();
    const node=new FakeNode(),bar=new FakeNode();
    node.querySelector=selector=>selector==='.message-actions'?bar:null;
    timeline.nodes.set('u1',{node,stamp:''});
    timeline.rows.set('u1',{row:{key:'u1',turnId:'turn-1',editable:true,turnStatus:'completed'},sequence:1});
    timeline.meta={agent:testCase.agent,latestUserTurnId:'turn-1',status:'idle'};
    let action='';timeline.onAction=value=>{action=value;};
    timeline.refreshActions();
    assert.equal(bar.children.length,1);
    // 图标按钮：文案只在无障碍名称与悬停提示上，不再撑出一行文字。
    assert.equal(bar.children[0].attributes['aria-label'],testCase.label);
    assert.equal(bar.children[0].title,testCase.label);
    assert.equal(bar.children[0].textContent,'');
    assert.match(bar.children[0].innerHTML,/<svg/);
    bar.children[0].onclick();
    assert.equal(action,testCase.action);
    timeline.dispose();
  }
});

test('scrolling away from the latest message shows a persistent jump-to-latest button',()=>{
  const{timeline,ids}=setup();
  assert.equal(ids.newer.hidden,true);
  assert.equal(ids.newer.textContent,'跳转到最后 ↓');
  ids.timeline.scrollTop=0;
  timeline.onScroll();
  assert.equal(timeline.following,false);
  assert.equal(ids.newer.hidden,false);
  assert.equal(ids.newer.textContent,'跳转到最后 ↓');
  ids.newer.textContent='有新内容 ↓';
  ids.timeline.scrollTop=20;
  timeline.onScroll();
  assert.equal(ids.newer.textContent,'有新内容 ↓','scrolling must not erase the new-content hint');
  ids.newer.onclick();
  assert.equal(ids.timeline.scrollTop,ids.timeline.scrollHeight);
  assert.equal(timeline.following,true);
  assert.equal(ids.newer.hidden,true);
  assert.equal(ids.newer.textContent,'跳转到最后 ↓');
  timeline.dispose();
});

const annotationPrefix='Response annotations:\n\nEach item contains text selected from an earlier Codex response and may include a user comment. Treat items as Annotation 1, Annotation 2, and so on in array order. Use every selection as context and address every comment. For every annotation you address, include ::codex-annotation{index="N" id="ID"}, where N is its one-based array position and ID is its exact id (omit the id attribute if absent). Do not use unstructured annotation labels.\n\n';
const annotatedMessage=(items,request='不需要')=>annotationPrefix+'<response-annotations>'+JSON.stringify(items)+'</response-annotations>\n\nMy request:\n\n'+request;

test('Codex response annotations display literal selections, every comment and the user request',async()=>{
  const rendered=[],{timeline,ids}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});
  const raw=annotatedMessage([{id:'internal-id',text:'<img src=x onerror=alert(1)>\n所选回复',comment:'第一条 **评论**',source:{messageId:'private-message',startOffset:1,endOffset:20}},{text:'第二条选择',comment:'第二条评论'}],'不需要\n\n保留其他正文。');
  const row={key:'u1',role:'user',text:raw,version:'v1'},node=timeline.renderRow(row,false),body=node.children[1];
  assert.equal(body.classList.contains('markdown-body'),true);
  assert.deepEqual(body.children.map(child=>child.tagName),['BLOCKQUOTE','DIV','BLOCKQUOTE','DIV','DIV']);
  assert.equal(body.children[0].textContent,'<img src=x onerror=alert(1)>\n所选回复');
  assert.equal(body.children[0].style.whiteSpace,'pre-wrap');assert.equal(body.children[0].children.length,0);
  assert.deepEqual(rendered,['第一条 **评论**','第二条评论','不需要\n\n保留其他正文。']);
  timeline.rows.set(row.key,{row,sequence:1});assert.equal(row.text,raw);assert.equal(await timeline.fullText(row),raw);
  timeline.renderUserJump([row]);assert.equal(ids['user-jump-list'].children[0].children[1].textContent,'不需要 保留其他正文。');
  timeline.dispose();
});

test('slash commands render as a command chip, not as Markdown prose',()=>{
  const rendered=[],{timeline}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});
  const node=timeline.renderRow({key:'u1',role:'user',text:'/doctor prompt-audit',slashCommand:{name:'/doctor',args:'prompt-audit'},version:'v1'},false),body=node.children[1];
  assert.equal(node.dataset.slashCommand,'');
  const chip=body.children[0];
  assert.equal(chip.className,'slash-command');
  assert.deepEqual(chip.children.map(child=>[child.className,child.textContent]),[['slash-command-name','/doctor'],['slash-command-args','prompt-audit']]);
  assert.deepEqual(rendered,[]);
  const bare=timeline.renderRow({key:'u2',role:'user',text:'/compact',slashCommand:{name:'/compact'},version:'v1'},false);
  assert.deepEqual(bare.children[1].children[0].children.map(child=>child.className),['slash-command-name']);
  // 没有结构化字段的普通提问，即使以斜杠开头也按正文渲染。
  const prose=timeline.renderRow({key:'u3',role:'user',text:'/tmp 下有什么',version:'v1'},false);
  assert.equal(prose.dataset.slashCommand,undefined);assert.deepEqual(rendered,['/tmp 下有什么']);
  timeline.dispose();
});

test('mentioned files render as attachment cards, outside the message text',()=>{
  const rendered=[],{timeline}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});
  const node=timeline.renderRow({key:'u1',role:'user',text:'长文章中间的 title 衔接没做好',version:'v1',attachments:[{type:'file',name:'组织OS.md',size:27652},{type:'localImage',name:'a.png'}]},false);
  assert.deepEqual(rendered,['长文章中间的 title 衔接没做好']);
  const box=node.children.find(child=>child.className==='timeline-attachments');
  const card=box.children.find(child=>child.className==='attachment-chip timeline-file');
  assert.deepEqual(card.children[0].children.map(child=>child.textContent),['组织OS.md','28 KB']);
  // 文件已经有卡片，摘要只列其余附件；全是文件时不再追加「附件：」。
  assert.equal(box.children.at(-1).textContent,'附件：a.png');
  const only=timeline.renderRow({key:'u2',role:'user',text:'看看',version:'v1',attachments:[{type:'file',name:'b.md'}]},false);
  const onlyBox=only.children.find(child=>child.className==='timeline-attachments');
  assert.deepEqual(onlyBox.children.map(child=>child.className),['attachment-chip timeline-file']);
  timeline.dispose();
});

for(let level=1;level<=6;level++)test('annotation labels support Markdown heading level '+level,()=>{
  const rendered=[],{timeline,ids}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});
  const raw=annotatedMessage([{text:'所选回复'}]).replace(/^Response annotations:/,'#'.repeat(level)+' Response annotations:').replace('\nMy request:\n','\n'+'#'.repeat(7-level)+' My request:\n'),row={key:'u',role:'user',text:raw};
  const node=timeline.renderRow(row,false);assert.equal(node.children[1].children[0].tagName,'BLOCKQUOTE');assert.equal(node.children[1].children[0].textContent,'所选回复');assert.deepEqual(rendered,['不需要']);
  timeline.renderUserJump([row]);assert.equal(ids['user-jump-list'].children[0].children[1].textContent,'不需要');assert.equal(row.text,raw);timeline.dispose();
});

test('annotation labels support strong text and headings containing strong text',()=>{
  for(const [responseLabel,requestLabel] of [['**Response annotations:**','**My request:**'],['## **Response annotations:**','# **My request:**']]){
    const rendered=[],{timeline}=setup({renderText(node,text){rendered.push(text);}}),raw=annotatedMessage([{text:'所选回复',comment:'评论'}]).replace(/^Response annotations:/,responseLabel).replace('\nMy request:\n','\n'+requestLabel+'\n');
    const node=timeline.renderRow({key:'u',role:'user',text:raw},false);assert.equal(node.children[1].children[0].textContent,'所选回复');assert.deepEqual(rendered,['评论','不需要']);timeline.dispose();
  }
});

test('invalid or incomplete annotation envelopes and ordinary messages preserve their entire text',()=>{
  const valid=annotatedMessage([{text:'selection'}]),cases=[
    valid.replace('Each item contains','Additional user prose. Each item contains'),
    valid.replace('[{"text":"selection"}]','invalid JSON'),
    annotatedMessage([{text:42}]),annotatedMessage([{text:'selection',comment:{text:'comment'}}]),
    valid.replace('</response-annotations>',''),valid.replace('My request:','More user text:'),
    '普通正文\n'+valid,
    valid.replace(/^Response annotations:/,'#Response annotations:'),valid.replace(/^Response annotations:/,'####### Response annotations:'),
    '    '+valid,'```text\n'+valid+'\n```',valid.replace('</response-annotations>\n\n','</response-annotations>\n\n其他正文\n\n'),
  ];
  for(const text of cases){
    const rendered=[],{timeline}=setup({renderText(node,text){rendered.push(text);}});
    const node=timeline.renderRow({key:'u',role:'user',text},false);
    assert.deepEqual(rendered,[text]);assert.equal(node.children[1].children.length,0);assert.equal(node.children[1].classList.contains('markdown-body'),false);timeline.dispose();
  }
  const rendered=[],{timeline}=setup({renderText(node,text){rendered.push(text);}});
  timeline.renderRow({key:'assistant',role:'assistant',text:valid},false);assert.deepEqual(rendered,[valid]);timeline.dispose();
});

test('annotation rendering preserves indentation and all request text after the wrapper',()=>{
  const rendered=[],{timeline}=setup({renderText(node,text){rendered.push(text);}}),request='    indented code\n\n正文\n<response-annotations>用户原文</response-annotations>';
  timeline.renderRow({key:'u',role:'user',text:annotatedMessage([{text:'selection'}],request)},false);
  assert.deepEqual(rendered,[request]);timeline.dispose();
});

test('annotation Markdown code-copy suppliers return each rendered fragment while message copy stays raw',async()=>{
  const fragments=[],{timeline}=setup({renderText(node,text,files,fullText){fragments.push({text,fullText});}});
  const comment='评论\n```js\ncommentCode();\n```',request='请求\n```sh\nrequest-code\n```',raw=annotatedMessage([{text:'所选回复',comment}],request),row={key:'u',role:'user',version:'v1',text:raw};
  timeline.rows.set(row.key,{row,sequence:1});timeline.renderRow(row,false);
  assert.deepEqual(fragments.map(fragment=>fragment.text),[comment,request]);
  assert.equal(await fragments[0].fullText(),comment);assert.equal(await fragments[1].fullText(),request);assert.equal(await timeline.fullText(row),raw);timeline.dispose();
});

test('message copy runs the full text through the reply directive cleanup when it is loaded',async()=>{
  const descendants=(node,cls,out=[])=>{if(String(node.className).split(/\s+/).includes(cls))out.push(node);node.children.filter(child=>typeof child!=='string').forEach(child=>descendants(child,cls,out));return out;};
  const raw='Next\n\n- :codex-followup[Add charts]{prompt="secret"}\n\nDone ::git-stage{cwd="/repo"}';
  for(const loaded of [true,false]){
    const {timeline}=setup({renderText(){}});
    const row={key:'a',role:'assistant',order:0,text:raw,version:'v1'};
    timeline.rows.set(row.key,{row,sequence:1});
    let producer=null;
    global.window={BridgeClipboard:{copy:getText=>{producer=getText;}},...(loaded?{markdownCopyText:text=>text.replace('secret','<label>')}:{})};
    try{
      descendants(timeline.renderRow(row,false),'message-copy')[0].onclick();
      assert.equal(await producer(),loaded?'Next\n\n- :codex-followup[Add charts]{prompt="<label>"}\n\nDone ::git-stage{cwd="/repo"}':raw);
    }finally{delete global.window;timeline.dispose();}
  }
});

test('truncated annotations remain raw until all detail pages arrive, then update the jump label',async()=>{
  const rendered=[],{timeline,ids}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});timeline.epoch='e';
  const raw=annotatedMessage([{id:'hidden',text:'所选回复',comment:'用户评论'}]),cut=raw.indexOf('</response-annotations>')+5;
  const row={key:'u',role:'user',version:'v1',text:raw.slice(0,cut),truncated:true},node=timeline.renderRow(row,false),body=node.children[1],more=node.children[2];
  node.isConnected=true;timeline.rows.set(row.key,{row,sequence:1});timeline.nodes.set(row.key,{node,stamp:''});
  const pages=[{version:'v1',offset:0,text:raw.slice(0,cut),next:cut},{version:'v1',offset:cut,text:raw.slice(cut),next:null}];
  timeline.read=async()=>pages.shift();
  assert.deepEqual(rendered,[raw.slice(0,cut)]);assert.equal(body.classList.contains('markdown-body'),false);await more.onclick();assert.equal(body.children.length,0);
  await more.onclick();assert.deepEqual(body.children.map(child=>child.tagName),['BLOCKQUOTE','DIV','DIV']);
  assert.equal(body.classList.contains('markdown-body'),true);
  assert.equal(body.children[0].textContent,'所选回复');assert.equal(body.children[1].textContent,'用户评论');assert.equal(body.children[2].textContent,'不需要');
  assert.equal(ids['user-jump-list'].children[0].children[1].textContent,'不需要');
  timeline.read=async()=>({key:row.key,version:'v1',offset:0,text:raw,next:null});
  assert.equal(await timeline.fullText(row),raw);assert.equal(row.text,raw.slice(0,cut));timeline.dispose();
});

test('Codex error envelopes render their readable message without raw JSON',()=>{
  const rendered=[],{timeline}=setup({renderText(node,text){node.textContent=text;rendered.push(text);}});
  const upstream='All upstream channels are currently unavailable, url: http://127.0.0.1:3399/v1/responses';
  const nested='The encrypted content could not be verified. [trace_id=abc code=30000]';
  const rows=[
    {key:'outer',role:'error',text:JSON.stringify({message:'unexpected status 503 Service Unavailable: '+upstream,codex_error_info:{http_connection_failed:{http_status_code:503}}})},
    {key:'nested',role:'error',text:JSON.stringify({message:JSON.stringify({error:{code:'invalid_request_unclassified',message:nested}}),codex_error_info:'other'})},
  ];
  for(const row of rows){
    const node=timeline.renderRow(row,false);
    assert.equal(node.children[0].textContent,'执行错误');
    assert.equal(node.className,'message timeline-row error');
  }
  assert.deepEqual(rendered,['unexpected status 503 Service Unavailable: '+upstream,nested]);
  assert.ok(rendered.every(text=>!text.includes('codex_error_info')&&!text.includes('http_status_code')));
  for(const [index,text] of ['普通执行错误','{"message":','{"codex_error_info":"other"}'].entries()){
    timeline.renderRow({key:'fallback-'+index,role:'error',text},false);
    assert.equal(rendered.at(-1),text);
  }
  timeline.dispose();
});

test('Kimi background task notifications render as notices instead of user prompts',()=>{
  const{timeline,ids}=setup();
  const text='<notification id="task:bash-1:lost" category="task" type="task.lost" source_kind="background_task" source_id="bash-1">\nTitle: Background process lost\nSeverity: warning\nWall time: 6366.357 seconds\n运行本地工作台 lost.\n</notification>';
  const row={key:'n1',role:'user',turnId:'t2',editable:true,text};
  const node=timeline.renderRow(row,false);
  assert.equal(node.tagName,'DETAILS');
  assert.equal(node.dataset.kind,'taskNotification');
  assert.equal(node.dataset.severity,'warning');
  assert.equal(node.children[0].textContent,'后台任务通知 · Background process lost');
  assert.equal(node.children[1].textContent,'Severity: warning\nWall time: 6366.357 seconds\n运行本地工作台 lost.');
  assert.ok(!node.children.some(child=>child.className==='message-actions'),'notices offer no copy/edit/branch actions');
  assert.equal(timeline.rowVisible(row),true);
  timeline.userIndex=[{key:'n1',text},{key:'u1',text:'真实问题'}];
  timeline.renderUserJump([]);
  assert.deepEqual(ids['user-jump-list'].children.map(button=>button.dataset.key),['u1']);
  timeline.dispose();
});

test('Claude scheduled monitor notifications render as folded notices instead of user prompts',()=>{
  const{timeline,ids}=setup();
  const text='<task-notification>\n<task-id>bab2pqytz</task-id>\n<summary>Monitor event: "每3分钟汇报改名扫描进度及异常"</summary>\n<event>19:06:05 la1=运行中 la2=运行中 la3=未运行或不可达</event>\n</task-notification>';
  const row={key:'cron1',role:'user',turnId:'t3',editable:true,forkable:true,text};
  const node=timeline.renderRow(row,false);
  assert.equal(node.tagName,'DETAILS');
  assert.equal(node.dataset.kind,'taskNotification');
  assert.equal(node.dataset.severity,undefined);
  assert.equal(node.children[0].textContent,'定时触发 · 每3分钟汇报改名扫描进度及异常');
  assert.equal(node.children[1].textContent,'19:06:05 la1=运行中 la2=运行中 la3=未运行或不可达');
  assert.ok(!node.textContent.includes('bab2pqytz'),'task ids stay out of the rendered notice');
  timeline.refreshActions();
  assert.ok(!node.children.some(child=>child.className==='message-actions'),'scheduled notices offer no copy/edit/branch actions');
  assert.equal(timeline.rowVisible(row),true);
  timeline.userIndex=[{key:'cron1',text},{key:'u1',text:'真实问题'}];
  timeline.renderUserJump([]);
  assert.deepEqual(ids['user-jump-list'].children.map(button=>button.dataset.key),['u1']);
  timeline.dispose();
});

test('Claude leftover background task notices keep the explanation but drop local paths',()=>{
  const{timeline}=setup();
  const text='<task-notification>\n<task-id>a6623360fa733897e</task-id>\n<output-file>/private/tmp/claude-501/session/tasks/a6623360fa733897e.output</output-file>\n<status>stopped</status>\n<summary>Background agent "Review previs and delivery code" didn\'t finish before the previous session ended</summary>\n<note>No completion record was found for it in the previous session.</note>\n</task-notification>';
  const node=timeline.renderRow({key:'leftover',role:'user',text},false);
  assert.equal(node.tagName,'DETAILS');
  assert.equal(node.dataset.kind,'taskNotification');
  assert.equal(node.dataset.severity,'warning');
  assert.equal(node.children[0].textContent,'后台任务通知 · Background agent "Review previs and delivery code" didn\'t finish before the previous session ended');
  assert.equal(node.children[1].textContent,'No completion record was found for it in the previous session.');
  assert.ok(!node.textContent.includes('/private/tmp'),'local output paths are not rendered');
  assert.ok(!node.textContent.includes('a6623360fa733897e'));
  timeline.dispose();
});

test('Truncated scheduled notices fold without leaking the unclosed field tag',()=>{
  const{timeline}=setup();
  const full='<task-notification>\n<task-id>bab2pqytz</task-id>\n<summary>Monitor event: "每3分钟汇报改名扫描进度及异常"</summary>\n<event>19:06:05 la1=运行中</event>\n</task-notification>';
  const row={key:'cron-truncated',role:'user',text:full.slice(0,full.indexOf('</event>')),truncated:true};
  const node=timeline.renderRow(row,false);
  assert.equal(node.tagName,'DETAILS');
  assert.equal(node.children[0].textContent,'定时触发 · 每3分钟汇报改名扫描进度及异常');
  assert.equal(node.children[1].textContent,'19:06:05 la1=运行中');
  assert.equal(timeline.rowVisible(row),true);
  timeline.dispose();
});

test('Task notification markup quoted inside real user text stays a user prompt',()=>{
  const{timeline}=setup();
  // 迁移会话把整段历史打包成一条用户消息，里面的通知只是引用，不是系统事件。
  const migrated='【从 Claude 迁移的会话】\n标题：每日回测\n<task-notification>\n<task-id>bab2pqytz</task-id>\n<summary>Monitor event: "每3分钟汇报"</summary>\n<event>done</event>\n</task-notification>';
  const trailing='<task-notification>\n<task-id>bab2pqytz</task-id>\n<summary>Monitor event: "每3分钟汇报"</summary>\n<event>done</event>\n</task-notification>\n请继续';
  for(const [index,text] of [migrated,trailing].entries()){
    const row={key:'quoted-'+index,role:'user',text};
    const node=timeline.renderRow(row,false);
    assert.equal(node.tagName,'DIV');
    assert.equal(node.dataset.kind,undefined);
    assert.ok(node.children.some(child=>child.className==='message-actions'));
    assert.equal(timeline.rowVisible(row),true);
  }
  timeline.dispose();
});

test('Claude background task status stays visible and updates without looking like a user prompt',()=>{
  const{timeline}=setup();
  const running={key:'claude-bg',role:'activity',kind:'toolCall',title:'Bash',text:'GOFLAGS=-p=2 make check',status:'inProgress',backgroundTask:true,backgroundTaskSummary:'命令已转入后台，Claude 将在完成后继续。'};
  const node=timeline.renderRow(running,false);
  assert.equal(node.tagName,'DIV');
  assert.equal(node.children[0].textContent,'后台任务 · 进行中');
  assert.equal(node.children[1].textContent,running.backgroundTaskSummary);
  timeline.showProcess=false;
  assert.equal(timeline.rowVisible(running),true);
  const completed={...running,status:'completed',backgroundTaskSummary:'后台任务结果：Background command completed (exit code 0)'};
  const done=timeline.renderRow(completed,false);
  assert.equal(done.children[0].textContent,'后台任务 · 已完成');
  assert.equal(done.children[1].textContent,completed.backgroundTaskSummary);
  timeline.dispose();
});

test('Claude background task output loads on expand and follows new output until the task ends',async()=>{
  const reads=[];let respond=()=>{throw Error('unexpected read');};
  const{timeline}=setup({request:async target=>{reads.push(target);return respond(target);}});
  const settle=()=>new Promise(resolve=>setImmediate(resolve));
  const running={key:'claude-bg',role:'activity',kind:'toolCall',title:'后台任务',text:'make check',status:'inProgress',backgroundTask:true,backgroundTaskId:'b6k5',backgroundTaskSummary:'命令已转入后台，Claude 将在完成后继续。'};
  timeline.rows.set(running.key,{row:running,sequence:1});
  const node=timeline.renderRow(running,false);
  assert.equal(node.children[1].textContent,running.backgroundTaskSummary);
  const panel=node.children.find(child=>child.className==='background-output');
  assert.equal(panel.tagName,'DETAILS');
  assert.equal(panel.children[0].textContent,'查看输出');
  assert.equal(reads.length,0,'collapsed output is not read');
  respond=()=>({task:'b6k5',text:'step 1\n',offset:0,next:7,size:7,more:false,clipped:false});
  panel.open=true;panel.ontoggle();await settle();
  assert.deepEqual(reads,['task-output&task=b6k5&after=-1']);
  const body=panel.children[2],state=timeline.backgroundOutputs.get('b6k5');
  assert.equal(body.textContent,'step 1\n');
  assert.ok(state.timer,'a running task keeps following its output');
  respond=()=>({task:'b6k5',text:'step 2\n',offset:7,next:14,size:14,more:false});
  await timeline.followBackgroundOutput(state);
  assert.equal(reads[1],'task-output&task=b6k5&after=7');
  assert.equal(body.textContent,'step 1\nstep 2\n');
  // 状态变化会重绘这一行：展开状态与已读内容沿用，结束后的最后一次读取补齐结尾即停止。
  const completed={...running,status:'completed',backgroundTaskSummary:'后台任务结果：Background command completed (exit code 0)'};
  timeline.rows.set(running.key,{row:completed,sequence:2});
  const redrawn=timeline.renderRow(completed,false).children.find(child=>child.className==='background-output');
  assert.equal(redrawn.open,true);
  assert.equal(redrawn.children[2].textContent,'step 1\nstep 2\n');
  respond=()=>({task:'b6k5',text:'[exited with code 0]\n',offset:14,next:35,size:35,more:false});
  await timeline.followBackgroundOutput(state);
  assert.equal(redrawn.children[2].textContent,'step 1\nstep 2\n[exited with code 0]\n');
  assert.equal(state.timer,0,'a finished task stops polling');
  timeline.dispose();
});

test('background task output reports cleaned files and refused reads without retrying',async()=>{
  let respond;
  const{timeline}=setup({request:async()=>respond()});
  const row={key:'bg',role:'activity',kind:'toolCall',status:'inProgress',backgroundTask:true,backgroundTaskId:'gone1',backgroundTaskSummary:'命令已转入后台，Claude 将在完成后继续。'};
  timeline.rows.set(row.key,{row,sequence:1});
  const panel=timeline.renderRow(row,false).children.find(child=>child.className==='background-output'),state=timeline.backgroundOutputs.get('gone1');
  state.open=panel.open=true;
  respond=()=>({task:'gone1',gone:true});
  await timeline.followBackgroundOutput(state);
  assert.equal(panel.children[1].textContent,'输出文件已被清理');
  assert.equal(state.timer,0);
  state.gone=false;
  respond=()=>{throw Object.assign(Error('找不到这个后台任务的输出'),{status:404});};
  await timeline.followBackgroundOutput(state);
  assert.equal(panel.children[1].textContent,'找不到这个后台任务的输出');
  assert.equal(state.timer,0,'a refused read is not retried');
  const plain=timeline.renderRow({...row,key:'bg2',backgroundTaskId:undefined},false);
  assert.ok(!plain.children.some(child=>child.className==='background-output'),'rows without a task id offer no output');
  timeline.dispose();
});

test('background agent keeps its card, stays visible and follows its steps while the card is open',async()=>{
  const reads=[];let respond=()=>{throw Error('unexpected read');};
  const{timeline}=setup({request:async target=>{reads.push(target);return respond(target);}});
  const settle=()=>new Promise(resolve=>setImmediate(resolve));
  const row={key:'bg-agent',role:'activity',kind:'subagent',title:'整理材料',subagentDescription:'整理材料',subagentPrompt:'整理第一项',text:'整理第一项',status:'inProgress',backgroundTaskId:'a1'};
  timeline.rows.set(row.key,{row,sequence:1});
  const node=timeline.renderRow(row,false);
  assert.deepEqual(node.children[0].children.map(child=>child.textContent),['子 Agent · 整理材料','进行中']);
  timeline.showProcess=false;
  assert.equal(timeline.rowVisible(row),true,'running background work is never hidden');
  assert.equal(timeline.rowVisible({...row,backgroundTaskId:undefined}),false);
  const panel=node.children.find(child=>child.className==='background-output'),state=timeline.backgroundOutputs.get('a1');
  assert.equal(panel.children[0].textContent,'查看执行过程');
  panel.ontoggle();await settle();
  assert.equal(reads.length,0,'a collapsed card reads nothing');
  // 刚启动时还没有记录：继续等，不提示已清理。
  respond=()=>({task:'a1',gone:true});
  node.open=true;node.ontoggle();await settle();
  assert.equal(panel.children[1].textContent,'暂无输出');
  assert.ok(state.timer);
  respond=()=>({task:'a1',text:'▸ 列出目录\n',offset:0,next:9,size:9,more:false,clipped:false});
  await timeline.followBackgroundOutput(state);
  assert.equal(panel.children[2].textContent,'▸ 列出目录\n');
  assert.ok(state.timer,'a running agent keeps following');
  node.open=false;node.ontoggle();
  assert.equal(state.timer,0,'collapsing the card stops reading');
  timeline.dispose();
});

test('a finished background agent does not open its steps by itself',()=>{
  const{timeline}=setup();
  const row={key:'bg-done',role:'activity',kind:'subagent',title:'整理材料',subagentPrompt:'整理第一项',text:'整理第一项\n三份材料已完成',status:'completed',backgroundTaskId:'a2'};
  timeline.rows.set(row.key,{row,sequence:1});
  const node=timeline.renderRow(row,false);
  assert.equal(node.children.find(child=>child.className==='background-output').open,false);
  assert.equal(node.children.find(child=>child.className==='subagent-collapsed').children[0].textContent,'三份材料已完成');
  assert.equal(timeline.renderRow({...row,key:'bg-unknown',status:'outcome_unknown'},false).children[0].children[1].textContent,'结果待确认');
  timeline.dispose();
});

test('background command card names its command',()=>{
  const{timeline}=setup();
  const row={key:'bg-cmd',role:'activity',kind:'toolCall',toolKind:'execute',title:'运行门禁',text:'make check',status:'inProgress',backgroundTask:true,backgroundTaskSummary:'命令已转入后台，Claude 将在完成后继续。'};
  const heading=timeline.renderRow(row,false).children[0];
  assert.equal(heading.children.find(child=>child.className==='tool-target').textContent,'运行门禁');
  assert.ok(!timeline.renderRow({...row,key:'old',title:'后台任务'},false).children[0].children.some(child=>child.className==='tool-target'));
  timeline.dispose();
});

test('notification-like user text stays a normal prompt',()=>{
  const{timeline}=setup();
  for(const text of ['请解释 <notification>标签','<notification>a</notification> 之后还有正文']){
    const node=timeline.renderRow({key:'u',role:'user',text},false);
    assert.equal(node.tagName,'DIV');
    assert.match(node.className,/message timeline-row user/);
  }
  const bare=timeline.renderRow({key:'n',role:'user',text:'<notification>后台任务已停止</notification>'},false);
  assert.equal(bare.children[0].textContent,'后台任务通知');
  assert.equal(bare.children[1].textContent,'后台任务已停止');
  timeline.dispose();
});

test('steered event is a readable status without raw JSON',()=>{
  const{timeline}=setup();
  const node=timeline.renderRow({role:'activity',kind:'steered',title:'steered',text:'{"type":"steered","id":"internal"}'},false);
  assert.equal(node.tagName,'DIV');
  assert.equal(node.children.length,1);
  assert.equal(node.children[0].textContent,'已向进行中的对话补充指示');
  timeline.dispose();
});

test('gateway migration and compaction stay visible as source-chat status records',()=>{
  for(const kind of ['gatewayMigration','gatewayCompaction']){
    const{timeline}=setup();
    const text=kind==='gatewayMigration'?'会话迁移已完成：后续请在新会话继续。':'网关压缩已完成：后续请在新会话继续。';
    const row={key:kind,role:'activity',kind,title:kind,status:'completed',text};
    const node=timeline.renderRow(row,false);
    assert.equal(node.tagName,'DIV');
    assert.match(node.className,/status-event/);
    assert.equal(node.children.length,1);
    assert.equal(node.children[0].textContent,text);
    timeline.showProcess=false;
    assert.equal(timeline.rowVisible(row),true,'maintenance records do not depend on tool activity visibility');
    timeline.dispose();
  }
});

test('sleep rows show readable durations without exposing raw JSON',async()=>{
  const{timeline}=setup();
  const full=JSON.stringify({type:'sleep',id:'call-internal',durationMs:45000});
  const node=timeline.renderRow({key:'sleep',role:'activity',kind:'sleep',title:'sleep',text:full},false);
  assert.equal(node.dataset.tool,'');
  assert.equal(node.children[0].textContent,'等待');
  assert.equal(node.children[1].textContent,'等待 45 秒');
  assert.doesNotMatch(node.children[1].textContent,/call-internal|durationMs|\{/);

  const row={key:'legacy-sleep',version:'v1',role:'activity',kind:'sleep',title:'sleep',truncated:true,text:full.slice(0,40)};
  timeline.rows.set(row.key,{row,sequence:1});
  const legacy=timeline.renderRow(row,false);legacy.isConnected=true;
  assert.equal(legacy.children[1].textContent,'等待时长未知');
  assert.doesNotMatch(legacy.children[1].textContent,/\{/);
  timeline.read=async()=>({version:'v1',text:full,offset:0,next:null});
  await legacy.children[2].onclick();
  assert.equal(legacy.children[1].textContent,'等待 45 秒');
  timeline.dispose();
});

test('command rows are collapsed to an accessible status and expand to full text',()=>{
  const cases=[
    [{kind:'commandExecution',status:'inProgress',text:'go test ./...'},'执行命令（进行中）','inProgress'],
    [{kind:'commandExecution',status:'completed',exitCode:0,text:'go test ./...\nPASS'},'执行命令','completed'],
    [{kind:'commandExecution',status:'completed',exitCode:2,text:'a very long command\nmultiple\noutput lines'},'执行命令','failed'],
    [{kind:'CommandExecution',status:'cancelled',text:'stop this'},'执行命令（已取消）','cancelled'],
    [{kind:'commandExecution',status:'completed',text:'missing exit code'},'执行命令（结果未知）','unknown'],
    [{kind:'commandExecution',status:'outcome_unknown',exitCode:0,text:'uncertain'},'执行命令（结果未知）','unknown'],
    [{kind:'toolCall',toolKind:'execute',status:'completed',text:'git diff --check'},'执行命令','completed'],
    [{kind:'toolCall',toolKind:'execute',status:'failed',text:'make check'},'执行命令','failed'],
  ];
  for(const [fixture,label,state] of cases){
    const{timeline}=setup();
    const row={key:'command-1',role:'activity',version:1,truncated:true,...fixture};
    const node=timeline.renderRow(row,false);
    assert.equal(node.tagName,'DETAILS');
    assert.equal(node.open,false,'new commands must start collapsed');
    assert.equal(node.dataset.tool,'');
    assert.equal(node.dataset.command,'');
    assert.equal(node.dataset.commandStatus,state);
    assert.equal(node.children[0].tagName,'SUMMARY');
    assert.equal(node.children[0].textContent,label);
    if(state==='completed'||state==='failed'){
      const icon=node.children[0].children.at(-1);
      assert.equal(icon.className,'diff-exit '+(state==='failed'?'fail':'ok'));
      const exitText=(state==='failed'?'✗':'✓')+(typeof fixture.exitCode==='number'?' exit '+fixture.exitCode:'');
      assert.equal(icon.textContent,exitText);
    }
    assert.ok(!node.children[0].textContent.includes(row.text),'summary must not expose command or output');
    assert.equal(node.children[1].textContent,row.text,'expanded body keeps command and output');
    assert.equal(node.children[1].hidden,false);
    assert.equal(node.children[2].hidden,false,'truncated rows keep continuation control');
    const opened=timeline.renderRow(row,true);
    assert.equal(opened.open,true,'redraw preserves an open command');
    timeline.dispose();
  }
});

test('consecutive tool calls collapse into a live batch with the latest call visible',()=>{
  const{timeline,ids}=setup();timeline.fillRecent=()=>{};
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[1,2,3].map((index)=>({
    key:'tool-'+index,version:'v1',role:'activity',kind:'toolCall',title:'Read: file-'+index+'.go',text:'content '+index,
    turnId:'turn-1',turnStatus:'inProgress',order:index,
  }))},true);

  let batch=ids.messages.children[0],batchState=timeline.toolBatches.values().next().value;
  assert.equal(batch.className,'tool-call-batch');
  assert.equal(batchState.toggle.textContent,'处理中（3 次工具调用）');
  assert.equal(batch.dataset.key,'tool-3');
  assert.equal(batchState.previous.hidden,true);
  assert.equal(batchState.latest.children[0].dataset.key,'tool-3');
  assert.equal(batchState.latest.children[0].tagName,'DETAILS');
  assert.equal(batchState.latest.children[0].children[0].textContent,'Read');

  batchState.toggle.onclick();
  assert.equal(batchState.previous.hidden,false);
  assert.equal(batchState.toggle.attributes['aria-expanded'],'true');
  assert.equal(batchState.previous.children.length,2);

  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[{
    key:'tool-4',version:'v1',role:'activity',kind:'toolCall',title:'Edit: file-4.go',text:'content 4',
    turnId:'turn-1',turnStatus:'completed',order:4,
  }]});
  assert.equal(ids.messages.children[0],batch);
  assert.equal(batchState.toggle.textContent,'已完成（4 次工具调用）');
  assert.equal(batchState.toggle.attributes['aria-expanded'],'true','live updates preserve the expanded batch');
  assert.deepEqual(batchState.previous.children.map(node=>node.dataset.key),['tool-1','tool-2','tool-3','tool-4'],'a finished batch keeps every call behind its title');
  assert.equal(batchState.latest.children.length,0);
  assert.equal(batchState.latest.hidden,true);
  timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'tool-4',prevVersion:'v1',version:'v2',append:' delta'}]});
  assert.equal(batchState.previous.children[3].children[1].textContent,'content 4 delta');
  timeline.setVisibility({showReasoning:true,showProcess:false});
  assert.equal(batchState.node.hidden,true,'process visibility hides the whole batch');
  timeline.setVisibility({showReasoning:true,showProcess:true});
  assert.equal(batchState.node.hidden,false,'restoring process visibility reveals the batch');
  timeline.dispose();
});

const batchTool=(index,extra={})=>({key:'tool-'+index,version:'v1',role:'activity',kind:'commandExecution',title:'执行命令',text:'content '+index,
  status:'completed',exitCode:0,turnId:'turn-1',turnStatus:'inProgress',order:index,...extra});
const batchReply=(order,extra={})=>({key:'reply-'+order,version:'v1',role:'assistant',text:'阶段说明',turnId:'turn-1',turnStatus:'inProgress',order,...extra});
const batchView=timeline=>[...timeline.toolBatches].map(batch=>[batch.toggle.textContent,batch.previous.children.map(node=>node.dataset.key).join(),batch.latest.children.map(node=>node.dataset.key).join(),batch.latest.hidden]);

test('only the batch at the end of a running turn shows progress and its latest call',()=>{
  const{timeline}=setup();timeline.fillRecent=()=>{};
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[1,2,3].map(index=>batchTool(index))},true);
  assert.deepEqual(batchView(timeline),[['处理中（3 次工具调用）','tool-1,tool-2','tool-3',false]]);
  // 下一段说明刚建立、还没有正文：页面上看不到变化，这一批照旧。
  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[batchReply(4,{text:''})]});
  assert.deepEqual(batchView(timeline),[['处理中（3 次工具调用）','tool-1,tool-2','tool-3',false]]);
  // 正文以增量到达，前一批随即收成一行。
  timeline.applyDelta({epoch:'e',sequence:3,rows:[{key:'reply-4',prevVersion:'v1',version:'v2',append:'再查两件事'}]});
  assert.deepEqual(batchView(timeline),[['已完成（3 次工具调用）','tool-1,tool-2,tool-3','',true]]);
  timeline.apply({epoch:'e',sequence:4,meta:{},rows:[5,6,7].map(index=>batchTool(index,index===7?{status:'inProgress',exitCode:undefined}:{}))});
  assert.deepEqual(batchView(timeline),[
    ['已完成（3 次工具调用）','tool-1,tool-2,tool-3','',true],
    ['处理中（3 次工具调用）','tool-5,tool-6','tool-7',false],
  ]);
  // 回合被中断：只有末尾那一批没跑完，前面的仍是已完成。
  timeline.apply({epoch:'e',sequence:5,meta:{},rows:[1,2,3,5,6,7].map(index=>batchTool(index,{version:'v3',turnStatus:'interrupted'}))});
  timeline.relabel();
  assert.deepEqual(batchView(timeline),[
    ['已完成（3 次工具调用）','tool-1,tool-2,tool-3','',true],
    ['已中断（3 次工具调用）','tool-5,tool-6,tool-7','',true],
  ]);
  timeline.dispose();
});

test('parallel work does not mislabel a batch',()=>{
  const{timeline}=setup();timeline.fillRecent=()=>{};
  // 运行中的子 Agent 固定排在末尾，主流程的这一批仍是最近的一批。
  const child={key:'child',version:'v1',role:'activity',kind:'subagent',title:'子 Agent · 复审',subagentId:'child',status:'inProgress',text:'',turnId:'turn-1',turnStatus:'inProgress',order:9};
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[...[1,2,3].map(index=>batchTool(index)),child]},true);
  assert.deepEqual(batchView(timeline),[['处理中（3 次工具调用）','tool-1,tool-2','tool-3',false]]);
  // 后台终端还在跑就不能写成已完成，但它不是最近的一批，不露出命令。
  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[batchTool(2,{version:'v2',status:'inProgress',exitCode:undefined}),batchReply(4)]});
  assert.deepEqual(batchView(timeline),[['处理中（3 次工具调用）','tool-1,tool-2,tool-3','',true]]);
  timeline.apply({epoch:'e',sequence:3,meta:{},rows:[batchTool(2,{version:'v3'})]});
  assert.deepEqual(batchView(timeline),[['已完成（3 次工具调用）','tool-1,tool-2,tool-3','',true]]);
  timeline.dispose();
});

test('collaboration tools and subagents stay outside tool batches',()=>{
  const{timeline,ids}=setup();timeline.fillRecent=()=>{};
  const rows=[
    {key:'read',role:'activity',kind:'toolCall',title:'Read: model.go',text:'source'},
    {key:'spawn',role:'activity',kind:'collabAgentToolCall',title:'spawnAgent',status:'completed',text:'独立只读复审当前未提交改动'},
    {key:'child',role:'activity',kind:'subagent',title:'子 Agent · subagent · 独立只读复审',subagentId:'01a22138-0e7d-7cf0-a679-408375bba955',subagentType:'subagent',status:'open',text:'完整任务与执行结果'},
  ].map((row,index)=>({...row,version:'v1',turnId:'turn-1',turnStatus:'inProgress',order:index}));
  timeline.apply({epoch:'e',sequence:1,meta:{},rows},true);

  assert.equal(timeline.toolBatches.size,0);
  assert.deepEqual(ids.messages.children.map(node=>node.dataset.key),['read','spawn','child']);
  assert.equal(timeline.nodes.get('spawn').node.children[0].textContent,'创建子 Agent');
  const child=timeline.nodes.get('child').node;
  assert.equal(child.dataset.tool,undefined);
  assert.equal(child.children[0].children.map(node=>node.textContent).join(' · '),'子 Agent · 独立只读复审 · 进行中');
  assert.doesNotMatch(child.children[0].textContent,/01a22138|subagent|open/);

  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[{...rows[2],version:'v2',status:'closed'}]});
  assert.equal(timeline.nodes.get('child').node.children[0].children.map(node=>node.textContent).join(' · '),'子 Agent · 独立只读复审 · 已完成');
  assert.doesNotMatch(timeline.nodes.get('child').node.children[0].textContent,/closed/);
  timeline.dispose();
});

test('open subagents stay individually at the bottom and closed results keep their close position',()=>{
  const{timeline,ids}=setup();timeline.fillRecent=()=>{};
  const message=(key,order)=>({key,role:'assistant',kind:'agentMessage',text:key,version:'v1',turnId:'turn-1',turnStatus:'inProgress',order});
  const child=(key,order,status='open')=>({key,role:'activity',kind:'subagent',title:'子 Agent · '+key,subagentId:key,status,text:key+' 结果',version:'v1',turnId:'turn-1',turnStatus:'inProgress',order});
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[message('message',0),child('a',1),child('b',2)]},true);

  assert.equal(timeline.toolBatches.size,0);
  assert.deepEqual(ids.messages.children.map(node=>node.dataset.key),['message','a','b']);
  assert.equal(ids.messages.children[1].open,false);assert.equal(ids.messages.children[2].open,false);

  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[message('progress',3)]});
  assert.deepEqual(ids.messages.children.map(node=>node.dataset.key),['message','progress','a','b']);

  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[message('older',-1)]},false,true);

  timeline.apply({epoch:'e',sequence:3,meta:{},rows:[{...child('a',1,'closed'),version:'v2'},message('after-close',4)]});
  assert.deepEqual(ids.messages.children.map(node=>node.dataset.key),['older','message','progress','a','after-close','b']);
  assert.equal(timeline.nodes.get('a').node.children[0].children.map(node=>node.textContent).join(' · '),'子 Agent · a · 已完成');

  timeline.apply({epoch:'e',sequence:4,meta:{},rows:[message('later',5)]});
  assert.deepEqual(ids.messages.children.map(node=>node.dataset.key),['older','message','progress','a','after-close','later','b']);
  timeline.dispose();
});

test('collapsed subagents use the last Agent reply and only render full content on expansion',()=>{
  const{timeline}=setup({renderText(node,text){node.textContent=text;}}),prompt='检查目录 '+'很长的提示词'.repeat(30),result='完整执行结果'.repeat(40);
  const text='[用户]\n'+prompt+'\n\n[Agent]\n我会先检查 Web。\n\n[exec_command]\n{"cmd":"git diff"}\n\n[执行命令]\nlarge log\n\n[Agent]\n'+result+'\n\n[Agent]\n  ';
  const row={key:'child',role:'activity',kind:'subagent',title:'子 Agent · 复审',status:'closed',subagentPrompt:prompt,text,version:'v1'};
  timeline.details.set(row.key,{version:'v1',text,next:null});
  const node=timeline.renderRow(row,false),preview=node.children[1],body=node.children[2];
  assert.equal(preview.children.length,1,'no repeated prompt preview');
  assert.equal(preview.children[0].className,'subagent-rest');
  assert.equal(preview.children[0].textContent,[...result].slice(0,160).join('')+'…');
  assert.equal(body.textContent,'','collapsed records do not render the transcript');
  node.open=true;node.ontoggle();
  assert.match(body.textContent,/\*\*任务\*\*/);assert.match(body.textContent,/large log/);assert.ok(body.textContent.includes(result));
  const full=body.textContent;
  node.open=false;node.ontoggle();assert.equal(body.textContent,'','collapsing releases rendered content');
  assert.equal(timeline.renderRow(row,true).children[2].textContent,full,'restored open rows still render cached details');
  const markdown=timeline.renderRow({...row,key:'markdown',text:'[Agent]\n# 报告\n\n- **通过** `web/ui.js:42`，见 [说明](https://example.com)'},false);
  assert.equal(markdown.children[1].children[0].textContent,'报告 通过 web/ui.js:42，见 说明');
  const partial=timeline.renderRow({...row,key:'partial',text:'[Agent]\n旧回复',truncated:true},false);
  assert.equal(partial.children[1].hidden,true,'incomplete pages do not masquerade as the last reply');
  const toolsOnly=timeline.renderRow({...row,key:'tools',text:'[用户]\n任务\n\n[exec_command]\n{"cmd":"git diff"}'},false);
  assert.equal(toolsOnly.children[1].hidden,true,'tool output is never a reply');
  timeline.dispose();
});

test('subagent headings bound the first sentence and keep status separate',()=>{
  const{timeline}=setup();
  const row={key:'child',role:'activity',kind:'subagent',status:'open',version:'v1',text:''};
  const node=timeline.renderRow({...row,subagentDescription:'检查 web/timeline.js 与 mobile.go。后面是完整说明。'},false);
  assert.deepEqual(node.children[0].children.map(child=>child.textContent),['子 Agent · 检查 web/timeline.js 与 mobile.go','进行中']);
  const long=timeline.renderRow({...row,subagentDescription:'很长的任务'.repeat(100)},false);
  assert.equal([...long.children[0].children[0].textContent].length,59);
  assert.match(long.children[0].children[0].textContent,/…$/);
  assert.equal(long.children[0].children[1].className,'subagent-status');
  timeline.dispose();
});

test('completed subagents preserve their result and legacy text after the task',()=>{
  const{timeline}=setup({renderText(node,text){node.textContent=text;}});timeline.fillRecent=()=>{};
  const task='Desktop 接入检查',result='发现 3 项问题，已附文件与行号';
  const row={key:'desktop-check',role:'activity',kind:'subagent',title:'子 Agent · '+task,status:'completed',subagentPrompt:task,text:'[任务]\n'+task+'\n\n[Agent]\n'+result,version:'v1',order:1};
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[row]},true);
  const [heading,preview]=timeline.nodes.get(row.key).node.children;
  assert.deepEqual(heading.children.map(node=>node.textContent),['子 Agent · '+task,'已完成']);
  assert.equal(preview.children[0].textContent,result);
  assert.equal(timeline.container.children[0].dataset.key,row.key);
  const legacy=timeline.renderRow({...row,key:'legacy',text:task+'\n\n'+result},false);
  assert.equal(legacy.children[1].children[0].textContent,result);
  const quote=timeline.renderRow({...row,key:'quote',text:'[用户]\n'+task+'\n\n[Agent]\n'+task},false);
  assert.equal(quote.children[1].children[0].textContent,task,'a quote in an actual reply is preserved');
  timeline.dispose();
});

test('subagent summaries drop Codex content references',()=>{
  const{timeline}=setup({renderText(node,text){node.textContent=text;}});
  // 行为本身在 tests/test_markdown_actions.js 里验证；这里只确认摘要走同一个入口。
  global.window={markdownStripReferences:text=>text.replace(/\uE200cite\uE202[^\s\uE200\uE201]*(?:\uE201|$)/g,'')};
  try{
    const task='查文档',result='结论\uE200cite\uE202turn707658807view1\uE202turn707658807view0\uE201';
    const row={key:'cited',role:'activity',kind:'subagent',title:'子 Agent · '+task,status:'completed',subagentPrompt:task,text:task+'\n\n'+result,version:'v1'};
    assert.equal(timeline.renderRow(row,false).children[1].children[0].textContent,'结论');
  }finally{delete global.window;timeline.dispose();}
});

test('collapsed subagents hide async launch receipts and preserve them in expanded details',()=>{
  const{timeline}=setup({renderText(node,text){node.textContent=text;}});
  const receipt=['Async agent launched successfully. (This tool result is internal metadata.)',
    'agentId: a0576d1ffb8675a1d',
    'The agent is working in the background. You will be notified automatically when it completes.',
    "Do not duplicate this agent's work — avoid working with the same files or topics it is using.",
    'output_file: /private/tmp/tasks/a0576d1ffb8675a1d.output',
    'Do NOT Read or tail this file via the shell tool — it is the full subagent JSONL transcript.'].join('\n');
  const prompt='写剧本\n'+'补充要求'.repeat(30);
  const row={key:'async',role:'activity',kind:'subagent',title:'子 Agent · 写剧本',status:'open',subagentPrompt:prompt,text:prompt+'\n\n'+receipt,version:'v1'};
  assert.equal(timeline.renderRow(row,false).children[1].hidden,true);
  assert.equal(timeline.renderRow(row,true).children[2].textContent,row.text);
  const withResult=timeline.renderRow({...row,key:'done',status:'closed',text:prompt+'\n\n'+receipt+'\n\n剧本已完成'},false);
  assert.equal(withResult.children[1].children[0].textContent,'剧本已完成');
  assert.equal(timeline.renderRow({...row,key:'orphan',subagentPrompt:undefined,text:receipt},false).children[1].hidden,true);
  timeline.dispose();
});

test('visible subagents load complete non-prompt content individually',async()=>{
  const requests=[],full='[任务]\n提示\n\n[Agent]\n'+'完整结果'.repeat(80);
  const{timeline}=setup({renderText(node,text){node.textContent=text;},request:async url=>{requests.push(url);return{version:'v1',offset:0,next:null,text:full};}});timeline.fillRecent=()=>{};
  const create=document.createElement;document.createElement=tag=>{const node=create(tag);node.isConnected=true;return node;};
  const rows=['a','b'].map((key,index)=>({key,role:'activity',kind:'subagent',title:'子 Agent · '+key,status:'open',subagentPrompt:'提示',text:'[任务]\n提示',truncated:true,version:'v1',turnId:'turn-1',turnStatus:'inProgress',order:index}));
  timeline.apply({epoch:'e',sequence:1,meta:{},rows},true);
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(requests.length,2);
  for(const node of ['a','b'].map(key=>timeline.nodes.get(key).node)){
    assert.equal(node.children[1].children[0].textContent,'完整结果'.repeat(40)+'…');
    assert.equal(node.children[2].textContent,'');
  }
  assert.equal(requests.length,2,'loaded details are not fetched again');
  timeline.dispose();
});

test('visible subagents read every detail page and share an in-flight page across redraws',async()=>{
  const {timeline}=setup({renderText(node,text){node.textContent=text;}});timeline.fillRecent=()=>{};
  const create=document.createElement;document.createElement=tag=>Object.assign(create(tag),{isConnected:true});
  const prompt='长'.repeat(16800),text=prompt+'\n最终结果',requests=[];
  let release;
  timeline.read=async(action,{offset})=>{
    requests.push(offset);
    if(offset===0)await new Promise(resolve=>{release=resolve;});
    return {version:'v1',offset,next:offset===0?16000:null,text:text.slice(offset,offset+16000)};
  };
  const row={key:'child',order:0,turnId:'turn',role:'activity',kind:'subagent',status:'closed',title:'检查',text:prompt.slice(0,180),subagentPrompt:prompt,truncated:true,version:'v1'};
  timeline.setVisibility({showProcess:false,showReasoning:true});
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[row]},true);
  assert.deepEqual(requests,[]);
  timeline.setVisibility({showProcess:true,showReasoning:true});
  const old=timeline.nodes.get(row.key).node;
  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[{...row,order:1}]});
  old.isConnected=false;
  assert.deepEqual(requests,[0]);
  release();await new Promise(resolve=>setImmediate(resolve));
  assert.deepEqual(requests,[0,16000]);
  assert.equal(timeline.details.get(row.key).next,null);
  assert.equal(timeline.nodes.get(row.key).node.children[1].children[0].textContent,'最终结果');
  timeline.dispose();
});

test('stored tool results show their tool name and output even without call arguments',async()=>{
  const{timeline}=setup();timeline.fillRecent=()=>{};
  const output='目录中有两个文件\nREADME.md\nmain.go';
  for(const [key,title] of [['named','list_files'],['orphan','工具结果']]){
    const row={key,order:0,role:'activity',kind:'storedToolEvent',title,text:output,truncated:true,version:'v1'};
    timeline.read=async()=>({offset:0,next:null,text:output,version:'v1'});
    timeline.apply({epoch:'e',sequence:1,meta:{agent:'codex'},rows:[row]},true);
    const node=timeline.nodes.get(key).node;
    assert.equal(node.tagName,'DETAILS');assert.equal(node.children[0].textContent,title);
    node.isConnected=true;node.open=true;await node.children[2].onclick();
    assert.equal(node.children[1].textContent,output);
  }
  timeline.dispose();
});

test('web actions show readable targets, group as tools and hide with process rows',()=>{
  const{timeline}=setup();timeline.fillRecent=()=>{};
  const url='https://github.com/openai/tiktoken/blob/main/tiktoken/_educational.py';
  const rows=[
    {title:'网页搜索',text:'o200k_base\nbyte pairs'},
    {title:'打开网页',text:url},
    {title:'页内查找',text:'individual bytes\n'+url},
  ].map((row,order)=>({...row,key:'s'+order,role:'activity',kind:'webSearch',turnId:'t',order}));
  timeline.apply({epoch:'e',sequence:1,meta:{agent:'codex'},rows},true);
  const nodes=rows.map(row=>timeline.nodes.get(row.key).node);
  assert.deepEqual(nodes.map(node=>node.children[0].textContent),['网页搜索 · o200k_base','打开网页 · github.com','页内查找 · individual bytes']);
  assert.deepEqual(nodes[0].children[1].children,['o200k_base','\n','byte pairs']);
  assert.equal(nodes[2].children[1].children[2].href,url);
  assert(nodes.every(node=>node.dataset.tool===''&&!node.open));
  assert.equal(timeline.toolBatches.size,1);
  timeline.setVisibility({showProcess:false,showReasoning:true});
  assert(timeline.toolBatches.values().next().value.node.hidden);
  const raw=timeline.renderRow({...rows[0],text:'javascript:alert(1)\n<img src=x>'},true);
  assert.deepEqual(raw.children[1].children,['javascript:alert(1)','\n','<img src=x>']);
  timeline.dispose();
});

test('web search previews never show legacy JSON or link to incomplete URLs',async()=>{
  const{timeline}=setup();
  const url='https://example.org/'+('a'.repeat(240));
  for(const [title,full] of [['打开网页',url],['webSearch',JSON.stringify({type:'webSearch',id:'ws_123',query:url,action:{type:'openPage',url}})]]){
    const row={key:title,role:'activity',kind:'webSearch',title,text:full.slice(0,180),truncated:true,version:'v1'};
    timeline.rows.set(row.key,{row,sequence:1});
    const node=timeline.renderRow(row,false);node.isConnected=true;
    assert.doesNotMatch(node.children[0].textContent+node.children[1].children.join(''),/ws_123|webSearch|\{/);
    assert(!node.children[1].children.some(child=>child.href));
    timeline.read=async()=>({offset:0,next:null,text:full,version:'v1'});
    await node.children[2].onclick();
    assert.equal(node.children[0].textContent,'打开网页 · example.org');
    assert.equal(node.children[1].firstChild.href,url);
  }
  timeline.dispose();
});

test('tool-call batches do not cross turns or include calls separated by a message',()=>{
  const{timeline,ids}=setup();timeline.fillRecent=()=>{};
  const rows=[
    {key:'a1',turnId:'turn-a',order:1},{key:'a2',turnId:'turn-a',order:2},
    {key:'b1',turnId:'turn-b',order:3},{key:'b2',turnId:'turn-b',order:4},
    {key:'message',role:'assistant',text:'阶段说明',order:5},
    {key:'b3',turnId:'turn-b',order:6},{key:'b4',turnId:'turn-b',order:7},{key:'b5',turnId:'turn-b',order:8},
  ].map(row=>row.key==='message'?row:{
    ...row,role:'activity',kind:'toolCall',title:'Read: '+row.key,text:row.key,turnStatus:'completed',
  });
  timeline.apply({epoch:'e',sequence:1,meta:{},rows},true);

  assert.equal(timeline.toolBatches.size,1);
  const batch=timeline.toolBatches.values().next().value;
  assert.deepEqual(batch.rows.map(row=>row.key),['b3','b4','b5']);
  assert.equal(batch.toggle.textContent,'已完成（3 次工具调用）');
  timeline.dispose();
});

test('history pagination extends a finished tool-call batch without dropping rows',()=>{
  const{timeline,ids}=setup();timeline.fillRecent=()=>{};
  const tool=index=>({key:'tool-'+index,role:'activity',kind:'toolCall',title:'Read: '+index,text:'content '+index,
    turnId:'turn-1',turnStatus:'completed',order:index});
  timeline.apply({epoch:'e',sequence:2,meta:{},rows:[tool(3),tool(4),tool(5)]},true);
  const first=timeline.toolBatches.values().next().value;
  first.toggle.onclick();
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[tool(1),tool(2)]},false,true);
  assert.equal(first.previous.hidden,false);

  assert.equal(ids.messages.children.length,1);
  const batch=timeline.toolBatches.values().next().value;
  assert.equal(batch.toggle.textContent,'已完成（5 次工具调用）');
  assert.deepEqual(batch.rows.map(row=>row.key),['tool-1','tool-2','tool-3','tool-4','tool-5']);
  assert.deepEqual(batch.previous.children.map(node=>node.dataset.key),['tool-1','tool-2','tool-3','tool-4','tool-5']);
  assert.equal(batch.latest.hidden,true);
  timeline.dispose();
});

test('Codex history groups commands and file edits across empty reasoning until its text arrives',()=>{
  const {timeline,ids}=setup();
  const rows=['commandExecution','reasoning','storedToolEvent','fileChange'].map((kind,index)=>({
    key:String(index),kind,role:'activity',turnId:'t',order:index,version:'v1',text:kind==='reasoning'?'':'detail',
  }));
  timeline.apply({epoch:'e',sequence:1,meta:{},rows},true);
  const visible=()=>ids.messages.children.filter(node=>!node.hidden);
  assert.equal(visible().length,1);
  assert.deepEqual(visible()[0].children[1].children.map(node=>node.dataset.kind),['commandExecution','storedToolEvent','fileChange']);
  timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'1',prevVersion:'v1',version:'v2',append:'有新思路'}]});
  assert.deepEqual(visible().map(node=>node.dataset.key),['0','1','2','3']);
  timeline.dispose();
});

test('command CSS hides all body preview and keeps non-command activities unchanged',()=>{
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.activity\[data-command\]:not\(\[open\]\) \.activity-body/);
  assert.match(css,/\.activity summary:focus-visible/);
  const{timeline}=setup();
  const thought=timeline.renderRow({key:'thought',role:'activity',kind:'reasoning',title:'思考摘要',text:'摘要'},false);
  assert.equal(thought.dataset.command,undefined);
  assert.equal(thought.dataset.tool,undefined);
  timeline.dispose();
});

test('collapsed reasoning previews cap their height instead of relying on line-clamp alone',()=>{
  // 布局行为由 test_reasoning_preview.js 在真实引擎里判定；这里守住规则本身。
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  const collapsed=':not([data-approval-status=approved]):not([open])';
  const preview=css.indexOf(collapsed+' .activity-body{'),cap=css.indexOf(collapsed+'>.reasoning-body{max-height:9em}');
  assert.ok(preview>0&&cap>preview,'思考摘要限高与三行预览规则同优先级，必须排在它之后才盖得住 max-height:none');
  assert.match(css,/\.activity:not\(\[open\]\)>\.reasoning-body pre\{overflow:visible;max-height:none;padding-top:13px;padding-bottom:0\}/);
  assert.match(css,/\.activity:not\(\[open\]\)>\.reasoning-body \.code-copy\{display:none\}/);
});

test('tool-call batch toggle keeps its desktop hit area stable while pressed',()=>{
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.tool-call-batch-toggle:not\(:disabled\):active\{transform:none\}/);
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.match(html,/\/presentation\.css\?v=[^"]+/);
  assert.match(html,/\/timeline\.js\?v=[^"]+/);
  assert.match(css,/\.activity\[data-kind=subagent\]:not\(\[open\]\)>\.subagent-collapsed\{display:block\}/);
  assert.match(css,/\.subagent-title\{[^}]*white-space:nowrap[^}]*text-overflow:ellipsis\}/);
  assert.match(css,/\.subagent-rest\{[^}]*white-space:nowrap[^}]*text-overflow:ellipsis/,'collapsed reply occupies one line');
});

test('tool-call batches and activities use typography without vertical rails',()=>{
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.tool-call-batch\{[^}]*border-left:0/);
  assert.match(css,/\.tool-call-batch-previous,\.tool-call-batch-latest\{margin-left:8px;padding-left:0;border-left:0\}/);
  assert.match(css,/\.activity\.timeline-row:has\(summary:first-child\)\{border-left:0;padding-left:0\}/);
});

test('empty tool activity has no disclosure affordance',()=>{
  const{timeline}=setup();
  const empty=timeline.renderRow({key:'empty-tool',role:'activity',kind:'toolCall',title:'Read file',text:'',version:'v1'},false);
  const useful=timeline.renderRow({key:'useful-tool',role:'activity',kind:'toolCall',title:'Read file',text:'file contents',version:'v1'},false);
  assert.equal(empty.tagName,'DIV');assert.equal(empty.children[0].tagName,'SPAN');
  assert.equal(useful.tagName,'DETAILS');assert.equal(useful.children[0].tagName,'SUMMARY');
  timeline.dispose();
});

test('reasoning uses the Markdown renderer while command output stays literal',()=>{
  const calls=[];
  const{timeline}=setup({renderText:(body,text)=>calls.push({body,text})});
  const row={key:'md-thought',role:'activity',kind:'reasoning',text:'## Plan\n\n- **Check** `code`'};
  timeline.renderRow(row,false);
  assert.equal(calls.length,1);
  assert.equal(calls[0].body.tagName,'DIV');
  assert.equal(calls[0].text,row.text);
  timeline.renderRow({key:'cmd',role:'activity',kind:'commandExecution',text:'**literal**'},false);
  assert.equal(calls.length,1);
  timeline.dispose();
});

test('empty reasoning rows stay hidden until a live update adds readable text',()=>{
  const{timeline,ids}=setupRecovery();
  const reasoning={key:'empty',role:'activity',kind:'reasoning',text:'',version:'v1',order:1};
  const streamed={...reasoning,key:'streamed',kind:'agentThought',text:' \n\t',order:2};
  const command={...reasoning,key:'command',kind:'commandExecution',status:'completed',exitCode:0,order:3};
  const truncated={...reasoning,key:'truncated',text:'\n',truncated:true,order:4};
  const visible=()=>ids.messages.children.filter(node=>!node.hidden).map(node=>node.dataset.key);
  timeline.apply({epoch:'e',sequence:1,meta:{},rows:[reasoning,streamed,command,truncated]},true);
  assert.deepEqual(visible(),['command','truncated']);
  assert.equal(timeline.nodes.get('truncated').node.children[2].hidden,false);

  timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'streamed',prevVersion:'v1',version:'v2',append:'准备检查。'}]});
  assert.deepEqual(visible(),['streamed','command','truncated']);

  timeline.setVisibility({showReasoning:false,showProcess:true});
  assert.deepEqual(visible(),['command']);
  timeline.setVisibility({showReasoning:true,showProcess:true});
  assert.deepEqual(visible(),['streamed','command','truncated']);
  timeline.dispose();
});

test('automatic approval reviews have readable labels and keep untrusted content literal',()=>{
  const{timeline}=setup();
  const node=timeline.renderRow({key:'approval',role:'activity',kind:'automaticApprovalReview',title:'automaticApprovalReview',
    text:JSON.stringify({id:'internal',type:'automaticApprovalReview',status:'completed',review:{decision:'allow',reason:'<img src=x onerror=alert(1)>'}})},false);
  assert.equal(node.children[0].textContent,'自动审批审查');
  const body=node.children[1];
  assert.match(body.textContent,/审批决定：已批准/);
  assert.match(body.textContent,/原因：<img src=x onerror=alert\(1\)>/);
  assert.doesNotMatch(body.textContent,/automaticApprovalReview|internal/);
  assert.equal(body.children.length,0,'审查内容不能当作 HTML 执行');
  timeline.dispose();
});

test('ACP agentThought normalizes adjacent Markdown emphasis only for display',()=>{
  const painted=[];
  const{timeline}=setup({renderText:(body,text)=>painted.push({body,text})});
  const row={key:'acp-thought',role:'activity',kind:'agentThought',title:'思考摘要',text:'**第一段****第二段**'};
  const node=timeline.renderRow(row,false);
  assert.equal(painted.length,1);assert.equal(painted[0].body.tagName,'DIV');
  assert.equal(painted[0].text,'**第一段** **第二段**');assert.match(painted[0].body.className,/reasoning-body/);
  timeline.showProcess=true;timeline.showReasoning=false;
  assert.equal(timeline.rowVisible(row),false,'思考开关应覆盖 ACP 的 agentThought');
  timeline.showReasoning=true;assert.equal(timeline.rowVisible(row),true);
  assert.equal(node.children[0].textContent,'思考摘要');
  timeline.dispose();
});

test('reasoning display normalization leaves non-boundary stars unchanged',()=>{
  const painted=[];
  const{timeline}=setup({renderText:(body,text)=>painted.push(text)});
  timeline.renderRow({key:'reasoning',role:'activity',kind:'reasoning',text:'**** **独立内容** ****'},false);
  timeline.renderRow({key:'assistant',role:'assistant',text:'**第一段****第二段**'},false);
  assert.equal(painted[0],'**** **独立内容** ****');
  assert.equal(painted[1],'**第一段****第二段**');
  timeline.dispose();
});

test('truncated legacy approval JSON stays readable and expands to full rationale',async()=>{
  const{timeline}=setup();
  const full=JSON.stringify({type:'automaticApprovalReview',id:'automatic-approval-review:'+('i'.repeat(150)),targetItemId:'internal-target',startedAtMs:123,
    status:'approved',riskLevel:'low',rationale:'已核对目标和范围。',action:{type:'command',source:'unifiedExec',command:'kill -INT 123',cwd:'/workspace'}});
  const row={key:'review-preview',version:'v1',role:'activity',kind:'automaticApprovalReview',title:'automaticApprovalReview',status:'approved',truncated:true,text:full.slice(0,180)};
  timeline.rows.set(row.key,{row,sequence:1});
  const node=timeline.renderRow(row,false);node.isConnected=true;
  assert.equal(node.children[0].textContent,'自动审批审查 · 已批准');
  const body=node.children[1];
  assert.match(body.textContent,/审批状态：已批准/);assert.match(body.textContent,/展开查看审查依据/);
  assert.doesNotMatch(body.textContent,/automaticApprovalReview|internal-target|\{/);
  timeline.read=async()=>({version:'v1',text:full,offset:0,next:null});
  await node.children[2].onclick();
  assert.match(body.textContent,/审查依据：已核对目标和范围。/);
  assert.match(body.textContent,/命令：kill -INT 123/);
  assert.doesNotMatch(body.textContent,/startedAtMs|internal-target|unifiedExec/);
  timeline.dispose();
});

test('approved reviews hide their collapsed bodies without pretending the command succeeded',()=>{
  const{timeline}=setup();
  const node=timeline.renderRow({key:'normalized',role:'activity',kind:'automaticApprovalReview',status:'approved',title:'自动审批审查',
    text:'审批状态：已批准\n风险等级：低\n审查依据：检查已授权。',truncated:true},false);
  assert.equal(node.children[0].textContent,'自动审批审查 · 已批准');
  assert.equal(node.children[0].children.length,0,'审批通过不能当作执行命令成功');
  assert.equal(node.dataset.approvalStatus,'approved');
  assert.match(node.children[1].textContent,/风险等级：低/);
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.activity\[data-approval-status=approved\]:not\(\[open\]\) \.activity-body\{display:none\}/);
  assert.match(css,/:not\(\[data-approval-status=approved\]\)/,'三行预览规则必须排除已批准审查');
  timeline.dispose();
});

test('denied and pending reviews retain their previews and legacy approved decisions collapse',()=>{
  const{timeline}=setup();
  for(const status of ['denied','pending','inProgress','failed']){
    const node=timeline.renderRow({key:status,role:'activity',kind:'automaticApprovalReview',status,text:'审查依据：需要确认。'},false);
    assert.equal(node.dataset.approvalStatus,'');
    assert.match(node.children[1].textContent,/需要确认/);
  }
  const node=timeline.renderRow({key:'legacy-allow',role:'activity',kind:'automaticApprovalReview',
    text:JSON.stringify({status:'completed',review:{decision:'allow',reason:'已确认。'}})},true);
  assert.equal(node.dataset.approvalStatus,'approved');
  assert.equal(node.open,true);
  assert.match(node.children[1].textContent,/原因：已确认。/);
  timeline.dispose();
});

test('context compaction renders the actual completion flag and trigger without raw fields',()=>{
  const{timeline}=setup();
  for(const [completed,turnStatus,status] of [[false,'inProgress','压缩中'],[true,'inProgress','已完成'],[false,'interrupted','已中断'],[false,'completed','已完成']]){
    const node=timeline.renderRow({key:'compaction',role:'activity',kind:'contextCompaction',turnStatus,
      text:JSON.stringify({type:'contextCompaction',id:'internal-id',startedAtMs:123,completed,source:'manual'})},false);
    assert.equal(node.children[0].textContent,'上下文压缩 · '+status+' · 手动触发');
    assert.equal(node.children[1].hidden,true);
    assert.doesNotMatch(node.children[0].textContent,/contextCompaction|internal-id|startedAtMs|\{/);
  }
  timeline.dispose();
});

test('Claude compaction summary folds behind a heading with its trigger',()=>{
  const{timeline}=setup();
  const node=timeline.renderRow({key:'claude-compaction',role:'activity',kind:'contextCompaction',title:'contextCompaction',status:'completed',compactionSource:'manual',
    text:'This session is being continued from a previous conversation.'},false);
  assert.equal(node.tagName,'DETAILS');
  assert.equal(node.open,false);
  assert.equal(node.children[0].tagName,'SUMMARY');
  assert.equal(node.children[0].textContent,'上下文压缩 · 已完成 · 手动触发');
  assert.equal(node.children[1].hidden,false);
  assert.equal(node.children[1].textContent,'This session is being continued from a previous conversation.');
  timeline.dispose();
});

test('live Claude compaction reports read as the compaction status line',()=>{
  const{timeline}=setup();
  // claude-agent-acp 的合成工具调用由网关归一成压缩行：进行中、完成后带触发方式、
  // 失败可展开原因、被打断记为已中断。完成后不能只剩标题，也不能停在「压缩中」。
  const row={role:'activity',kind:'contextCompaction',title:'contextCompaction'};
  for(const [status,label] of [['inProgress','上下文压缩 · 压缩中'],['completed','上下文压缩 · 已完成'],['interrupted','上下文压缩 · 已中断']]){
    const node=timeline.renderRow({...row,key:status,status},false);
    assert.equal(node.tagName,'DIV');
    assert.equal(node.children[0].textContent,label);
    assert.equal(node.children[1].hidden,true);
  }
  const manual=timeline.renderRow({...row,key:'manual',status:'completed',compactionSource:'manual'},false);
  assert.equal(manual.children[0].textContent,'上下文压缩 · 已完成 · 手动触发');
  const automatic=timeline.renderRow({...row,key:'automatic',status:'completed',compactionSource:'automatic'},false);
  assert.equal(automatic.children[0].textContent,'上下文压缩 · 已完成 · 自动触发');
  const failed=timeline.renderRow({...row,key:'failed',status:'failed',truncated:true,text:'Compaction failed: prompt is too long'},false);
  assert.equal(failed.tagName,'DETAILS');
  assert.equal(failed.children[0].textContent,'上下文压缩 · 失败');
  assert.equal(failed.children[1].hidden,false);
  assert.equal(failed.children[1].textContent,'Compaction failed: prompt is too long');
  timeline.dispose();
});

test('short local command output shows in full without a fold triangle',()=>{
  const{timeline}=setup();
  // 活动行一律标 truncated；不足 180 字的预览已是全文，不该再给折叠三角和「展开完整内容」。
  const node=timeline.renderRow({key:'model-output',role:'activity',kind:'localCommandOutput',status:'completed',truncated:true,
    text:'Set model to `opus (claude-opus-5-5)`'},false);
  assert.equal(node.tagName,'DIV');
  assert.equal(node.attributes.open,'');
  assert.equal(node.children[0].tagName,'SPAN');
  assert.equal(node.children[0].textContent,'命令输出');
  assert.equal(node.children[1].hidden,false);
  assert.equal(node.children[1].textContent,'Set model to `opus (claude-opus-5-5)`');
  assert.equal(node.children[2].hidden,true);
  // 预览到了上限，可能还有后文：保留折叠，展开时读取全文。
  const long=timeline.renderRow({key:'context-output',role:'activity',kind:'localCommandOutput',status:'completed',truncated:true,text:'x'.repeat(180)},false);
  assert.equal(long.tagName,'DETAILS');
  assert.equal(long.children[0].tagName,'SUMMARY');
  assert.equal(long.children[2].hidden,false);
  timeline.dispose();
});

test('truncated legacy compaction stays conservative then updates on full detail',async()=>{
  const{timeline}=setup();
  const full=JSON.stringify({type:'contextCompaction',id:'i'.repeat(200),completed:true,source:'automatic'});
  const row={key:'legacy-compaction',version:'v1',role:'activity',kind:'contextCompaction',turnStatus:'inProgress',truncated:true,text:full.slice(0,180)};
  timeline.rows.set(row.key,{row,sequence:1});
  const node=timeline.renderRow(row,false);node.isConnected=true;
  assert.equal(node.children[0].textContent,'上下文压缩 · 状态待同步');
  assert.doesNotMatch(node.children[1].textContent,/contextCompaction|\{/);
  timeline.read=async()=>({version:'v1',text:full,offset:0,next:null});
  await node.children[2].onclick();
  assert.equal(node.children[0].textContent,'上下文压缩 · 已完成 · 自动触发');
  assert.equal(node.children[1].hidden,true);
  timeline.nodes.set(row.key,{node});
  node.querySelector=selector=>selector===':scope>.who,:scope>summary'?node.children[0]:null;
  timeline.relabel();
  assert.equal(node.children[0].textContent,'上下文压缩 · 已完成 · 自动触发','刷新标签时保留已加载详情的压缩状态');
  timeline.dispose();
});

test('native shell result messages render as command cards and load truncated output',async t=>{
  const previous=global.BridgeShellCommand;global.BridgeShellCommand=require('../web/shell-command.js');
  t.after(()=>{if(previous===undefined)delete global.BridgeShellCommand;else global.BridgeShellCommand=previous;});
  const{timeline,ids}=setup();
  const full=BridgeShellCommand.format({command:'printf test',cwd:'/work',exitCode:7,stdout:'x'.repeat(6000),stderr:'bad </stderr>',stdoutTruncated:true,stderrTruncated:false});
  const row={key:'shell-1',version:'v1',role:'user',truncated:true,text:full.slice(0,full.indexOf('</stdout>'))};
  timeline.rows.set(row.key,{row,sequence:1});
  const node=timeline.renderRow(row,false);node.isConnected=true;
  assert.equal(node.tagName,'DETAILS');assert.equal(node.dataset.commandStatus,'failed');
  assert.match(node.children[0].textContent,/执行命令 · ! printf test/);
  assert.equal(node.children[0].children.at(-1).textContent,'✗ exit 7');
  assert.match(node.children[1].textContent,/^! printf test\nx+/);
  assert.doesNotMatch(node.children[1].textContent,/mobile-bridge-shell|exit-code/);
  timeline.renderUserJump([row]);assert.match(ids['user-jump-list'].children[0].children[1].textContent,/^! printf test$/);
  timeline.read=async()=>({version:'v1',text:full,offset:0,next:null});
  await node.children[2].onclick();
  assert.match(node.children[1].textContent,/\[stderr\]\nbad <\/stderr>/);
  assert.match(node.children[1].textContent,/\[output truncated\]$/);
  timeline.dispose();
});

test('completed plans collapse to their title while running plans keep their entries',()=>{
  const{timeline}=setup();
  const entries=[{content:'入队',status:'completed'},{content:'核对',status:'completed'}];
  const done=timeline.renderRow({key:'plan-done',role:'activity',kind:'plan',entries,text:'',version:'v1'},false);
  assert.equal(done.dataset.planDone,'');
  const running=timeline.renderRow({key:'plan-run',role:'activity',kind:'plan',entries:[entries[0],{content:'核对',status:'in_progress'}],text:'',version:'v1'},false);
  assert.equal(running.dataset.planDone,undefined);
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.activity\[data-plan-done\]:not\(\[open\]\) \.activity-body,/);
  timeline.dispose();
});

// 运行中的 ! 命令卡（docs/specs/chat-and-timeline.md §4.3）：状态来自 timeline meta，固定在
// 消息流末尾；展开才读取输出；结果消息进入记录、网关撤下记录后卡片消失。
test('running ! commands render as a command card at the end of the flow',async t=>{
  const shellCards=require('../web/shell-command.js').BridgeShellCards;
  global.BridgeShellCards=shellCards;
  t.after(()=>{delete global.BridgeShellCards;});
  let server={id:'run-1',status:'running',stdout:'hi\n',stderr:'',stdoutTruncated:false,stderrTruncated:false,revision:1},release=null;
  const reads=[];
  const{timeline,ids}=setup({request:async target=>{
    reads.push(target);
    // 首次读取立即应答；之后像长轮询一样挂起，直到测试推进服务端状态。
    if(reads.length>1)await new Promise(resolve=>{release=resolve;});
    return{...server};
  }});
  t.after(()=>timeline.dispose());
  const container=ids.messages,settled=()=>new Promise(resolve=>setImmediate(resolve));
  const run={id:'run-1',command:'printf hi',cwd:'/work',status:'running',exitCode:0,startedAt:Date.now(),delivery:''};
  const page=(sequence,rows,shellRuns)=>({epoch:'e1',sequence,rows,meta:{agent:'claude',shellRuns}});
  timeline.apply(page(1,[{key:'a',version:'v1',role:'user',text:'第一问',turnId:'t1'}],[run]),true);
  assert.equal(container.children.length,2);
  const card=container.children[1];
  assert.equal(card.tagName,'DETAILS');
  assert.equal(card.dataset.shellRun,'run-1','the card is the last element of the flow');
  assert.equal(card.dataset.key,'shell-run-run-1');
  assert.equal(card.dataset.kind,'commandExecution');
  assert.equal(card.dataset.tool,'');
  assert.equal(card.dataset.commandStatus,'inProgress');
  const [title,badge,state,stop,note]=card.children[0].children;
  assert.equal(title.textContent,'执行命令 · ! printf hi');
  assert.equal(badge.hidden,true);
  assert.match(state.textContent,/^进行中 · \d+s$/);
  assert.equal(stop.hidden,false);
  assert.equal(note.hidden,true);
  assert.equal(reads.length,0,'a collapsed card reads nothing');
  assert.equal(timeline.shellCards.entry('run-1').output,null);

  // 展开后才读取输出；选区评论靠 data-key 与 .activity-body 认领这张卡。
  card.open=true;card.ontoggle();await settled();
  assert.equal(reads.length,2,'one read at once, then a long-poll for the next output');
  assert.match(reads[1],/^shell&run=run-1&after=1&wait=10$/);
  assert.equal(card.children[1].textContent,'! printf hi\nhi\n');
  assert.equal(card.children[1].className,'activity-body');

  // 命令结束：读取应答先把卡片更新为结果。
  server={...server,status:'completed',exitCode:0,revision:2};release();await settled();await settled();
  assert.equal(card.dataset.commandStatus,'completed');
  assert.equal(badge.textContent,'✓ exit 0');
  assert.equal(badge.className,'diff-exit shell-run-badge ok');
  assert.equal(stop.hidden,true);

  // 晚到的旧帧不能把已结束的命令退回进行中；新消息只排在卡片前面。
  timeline.apply(page(2,[{key:'b',version:'v1',role:'assistant',text:'回答',turnId:'t1'}],[run]),false);
  assert.equal(card.dataset.commandStatus,'completed');
  assert.equal(container.children.at(-1),card);
  assert.equal(timeline.shellCards.size,1);

  // 交付状态跟在标题后面，收起时也看得到。
  timeline.apply(page(3,[],[{...run,status:'completed',exitCode:0,durationMs:5,delivery:'queued'}]),false);
  assert.equal(note.hidden,false);
  assert.equal(note.textContent,'等待当前任务完成后发给 AI');
  timeline.setVisibility({showReasoning:true,showProcess:false});
  for(const node of container.children)if(node!==card)node.hidden=true;
  assert.equal(timeline.capture(),null,'the card is not a row and never anchors scrolling');
  assert.equal(card.hidden,false,'the card stays when the process feed is hidden');

  // 结果消息进入记录后网关撤下运行记录，卡片随之消失。最后一张记录撤下时
  // meta 里没有 shellRuns 键（不是空数组）：同样表示没有运行中的命令。
  timeline.apply({epoch:'e1',sequence:4,rows:[],meta:{agent:'claude'}},false);
  await settled();
  assert.equal(timeline.shellCards.size,0);
  assert.deepEqual(container.children.map(node=>node.dataset.key),['a','b']);
  assert.equal(reads.length,2,'a finished card stops reading');
  timeline.dispose();
});

test('a failed output read is retried while its card is open, and a dropped card never reads again',async t=>{
  const shellCards=require('../web/shell-command.js').BridgeShellCards;
  global.BridgeShellCards=shellCards;
  t.after(()=>{delete global.BridgeShellCards;});
  t.mock.timers.enable({apis:['setTimeout']});
  let attempts=0,fail=()=>{};
  const{timeline,ids}=setup({request:async()=>{attempts++;return new Promise((resolve,reject)=>{fail=reject;});}});
  t.after(()=>timeline.dispose());
  const settled=()=>new Promise(resolve=>setImmediate(resolve));
  const run={id:'run-1',command:'printf hi',cwd:'/work',status:'running',exitCode:0,startedAt:Date.now(),delivery:''};
  const page=(sequence,shellRuns)=>({epoch:'e1',sequence,rows:[],meta:{agent:'claude',shellRuns}});
  timeline.apply(page(1,[run]),true);
  const card=ids.messages.children[0];
  card.open=true;card.ontoggle();await settled();
  assert.equal(attempts,1);

  // 网络抖动：卡片还在，稍后重读。
  fail(new Error('网络异常'));await settled();
  t.mock.timers.tick(1499);await settled();
  assert.equal(attempts,1);
  t.mock.timers.tick(1);await settled();
  assert.equal(attempts,2);

  // 网关撤下运行记录：在途读取中止，之后不再读取。
  timeline.apply(page(2),false);
  fail(Object.assign(new Error('aborted'),{name:'AbortError'}));await settled();
  t.mock.timers.tick(10000);await settled();
  assert.equal(attempts,2);
  assert.equal(timeline.shellCards.size,0);
});

test('browser completion markers follow the process toggle whatever phase they carry',()=>{
  const marker='::browser-complete{title="Checked browser availability"}';
  for(const phase of ['commentary','final_answer',undefined]){
    const {timeline}=setup();
    const row={key:'m',role:'assistant',phase,order:1,turnId:'t1',text:marker,version:'v1'};
    timeline.rows.set('m',{row,sequence:1});
    assert.equal(timeline.rowVisible(row),true,'shown while the process is visible');
    timeline.showProcess=false;
    assert.equal(timeline.rowVisible(row),false,String(phase)+' is not a reply');
    timeline.dispose();
  }
  // 与别的文字同行、代码块里的不是整行标记，仍按普通消息的规则显示。
  const {timeline}=setup();timeline.showProcess=false;
  for(const text of ['Note '+marker,'```\n'+marker+'\n```']){
    const row={key:'x',role:'assistant',phase:'final_answer',order:1,turnId:'t1',text,version:'v1'};
    timeline.rows.set('x',{row,sequence:1});
    assert.equal(timeline.rowVisible(row),true);
  }
  timeline.dispose();
});

test('a browser marker that is the last reply text of a finished turn stays without the process toggle',()=>{
  const {timeline}=setup();timeline.showProcess=false;
  const marker={key:'m',role:'assistant',phase:'final_answer',order:1,turnId:'t1',text:'::browser-complete{title="Found no browser session"}',version:'v1'};
  timeline.apply({epoch:'e',sequence:1,meta:{status:'active',latestUserTurnId:'t1'},rows:[{key:'u',role:'user',order:0,turnId:'t1',text:'open the site',version:'v1'},marker]});
  assert.equal(timeline.nodes.get('m').node.hidden,true,'hidden while the turn may still produce a reply');
  timeline.apply({epoch:'e',sequence:2,meta:{status:'idle',latestUserTurnId:'t1'},rows:[{key:'blank',role:'assistant',order:2,turnId:'t1',text:'\u200b',version:'v1'}]});
  assert.equal(timeline.nodes.get('m').node.hidden,false,'the turn ended without any other reply text');
  timeline.setVisibility({showReasoning:true,showProcess:false});
  assert.equal(timeline.nodes.get('m').node.hidden,false);
  // 正文随后补到：标记退回“执行过程”。
  timeline.apply({epoch:'e',sequence:3,meta:{status:'idle',latestUserTurnId:'t1'},rows:[{key:'a',role:'assistant',order:2,turnId:'t1',text:'All set',version:'v1'}]});
  assert.equal(timeline.nodes.get('a').node.hidden,false);
  assert.equal(timeline.nodes.get('m').node.hidden,true);
  timeline.dispose();
});

test('a browser marker followed by a real reply is ordinary process',()=>{
  const {timeline}=setup();timeline.showProcess=false;
  timeline.apply({epoch:'e',sequence:1,meta:{status:'idle',latestUserTurnId:'t1'},rows:[
    {key:'u',role:'user',order:0,turnId:'t1',text:'check the layout',version:'v1'},
    {key:'m',role:'assistant',phase:'commentary',order:1,turnId:'t1',text:'::browser-complete{title="Checked browser availability"}',version:'v1'},
    {key:'a',role:'assistant',order:2,turnId:'t1',text:'Done',version:'v1'}]});
  assert.equal(timeline.nodes.get('m').node.hidden,true);
  timeline.dispose();
});

test('a reply made only of browser markers has no copy button',()=>{
  const descendants=(node,cls,out=[])=>{if(String(node.className).split(/\s+/).includes(cls))out.push(node);node.children.filter(child=>typeof child!=='string').forEach(child=>descendants(child,cls,out));return out;};
  const {timeline}=setup();
  global.window={markdownCopyText:text=>text.replace(/^::browser-complete\{[^}\n]*\}[ \t]*\n?/gm,'')};
  try{
    for(const text of ['::browser-complete{title="A"}','::browser-complete{title="A"}\n\n::browser-complete{title="B"}']){
      const row={key:'m',role:'assistant',phase:'commentary',order:0,text,version:'v1'};
      assert.equal(descendants(timeline.renderRow(row,false),'message-copy').length,0);
    }
    const body={key:'a',role:'assistant',order:0,text:'::browser-complete{title="A"}\n\nAll set',version:'v1'};
    assert.equal(descendants(timeline.renderRow(body,false),'message-copy').length,1,'a reply with text keeps its copy button');
  }finally{delete global.window;timeline.dispose();}
});

test('blank assistant rows take no space until a live delta adds visible text',()=>{
  const {timeline}=setup(),meta={status:'active',requests:[]};
  const row=(key,text,extra={})=>({key,role:'assistant',text,turnId:'t1',order:0,version:'v1',...extra});
  timeline.apply({epoch:'e',sequence:1,meta,rows:[row('blank',' \n\u200b\u200e'),row('file','\u200b',{attachments:[{type:'file',name:'output.txt'}]}),row('detail','\u200b',{truncated:true})]},true);
  const node=key=>timeline.nodes.get(key).node;
  const copies=key=>node(key).children.find(child=>child.className==='message-actions').children.length;
  assert.equal(node('blank').hidden,true);
  assert.equal(copies('blank'),0);
  assert.equal(node('file').hidden,false);
  assert.equal(copies('file'),0);
  assert.equal(node('detail').hidden,false);
  timeline.applyDelta({epoch:'e',sequence:2,rows:[{key:'blank',prevVersion:'v1',version:'v2',append:'正文'}]});
  assert.equal(node('blank').hidden,false);
  assert.equal(copies('blank'),1);
  timeline.dispose();
});

test('messages added while a turn runs keep a source label inside the bubble',()=>{
  const{timeline}=setup();
  const plain=timeline.renderRow({key:'ask',role:'user',text:'检查问题',version:'v1'},false);
  const steered=timeline.renderRow({key:'steer',role:'user',text:'发送会重复',steered:true,version:'v1'},false);
  assert.equal(plain.dataset.steered,undefined);
  assert.equal(plain.children[0].textContent,'你');
  assert.equal(steered.dataset.steered,'');
  assert.equal(steered.children[0].textContent,'运行中补充');
  timeline.dispose();
});

test('an image view without text is a static row, not an empty disclosure',()=>{
  const{timeline}=setup();
  const node=timeline.renderRow({key:'img',role:'activity',kind:'ImageView',title:'图片预览',text:'',version:'v1'},false);
  assert.notEqual(node.tagName,'DETAILS');
  assert.equal(node.children[0].tagName,'SPAN');
  assert.equal(node.children[0].textContent,'图片预览');
  const described=timeline.renderRow({key:'img2',role:'activity',kind:'ImageView',title:'图片预览',text:'说明',version:'v1'},false);
  assert.equal(described.tagName,'DETAILS');
  timeline.dispose();
});

test('images shown as thumbnails are not listed again in the attachment summary',()=>{
  const{timeline}=setup();
  globalThis.BridgeConnection={url:value=>value};
  try{
    const node=timeline.renderRow({key:'u-img',role:'user',text:'看图',version:'v1',attachments:[{type:'image',uploadId:'up-1',name:'截屏.png'},{type:'localImage',name:'未上传.png'}]},false);
    const box=node.children.find(child=>child.className==='timeline-attachments');
    assert.equal(box.children.at(-1).textContent,'附件：未上传.png');
    const thumbOnly=timeline.renderRow({key:'u-img2',role:'user',text:'看图',version:'v1',attachments:[{type:'image',desktopId:'d1',name:'original.png'}]},false);
    const thumbBox=thumbOnly.children.find(child=>child.className==='timeline-attachments');
    assert.equal(thumbBox.children.some(child=>child.className==='muted'),false);
  }finally{delete globalThis.BridgeConnection;timeline.dispose();}
});

test('collapsed tool rows name a short, muted target after the tool',()=>{
  const{timeline}=setup();
  const target=row=>{
    const heading=timeline.renderRow({key:'k'+Math.random(),role:'activity',version:'v1',truncated:true,...row},false).children[0];
    return [heading.children.find(child=>child.className==='tool-target')?.textContent||'',heading];
  };
  const cases=[
    [{kind:'commandExecution',status:'completed',exitCode:0,title:'执行命令',text:"/bin/zsh -lc rg -n 'x|y' web\n\nout"},'rg'],
    // 多行脚本首行只剩 shell 包装的左引号：不能把它带进目标。
    [{kind:'commandExecution',status:'completed',exitCode:0,title:'执行命令',text:"/bin/zsh -lc \"sed -n '1,20p' web/app.js\nsed -n '1,9p' x\"\n\nout"},'sed'],
    [{kind:'commandExecution',status:'completed',exitCode:0,text:"bash -lc 'cd /work && git status\necho done'"},'git status'],
    [{kind:'commandExecution',status:'completed',exitCode:0,text:'cd /work && git push origin main'},'git push'],
    [{kind:'commandExecution',status:'completed',exitCode:0,text:'FOO=1 go test ./...'},'go test'],
    [{kind:'toolCall',toolKind:'execute',status:'completed',title:'Open real gateway at phone width',text:"ego-browser nodejs <<'EOF'"},'Open real gateway at phone width'],
    [{kind:'toolCall',title:'Read: internal/model/model.go',text:'source'},'model.go'],
    [{kind:'storedToolEvent',title:'codegraph_explore',text:'{"query":"send flow reconcile","maxFiles":8}'},'send flow reconcile'],
    [{kind:'storedToolEvent',title:'write_stdin',text:'{"session_id":3}'},''],
    [{kind:'webSearch',title:'网页搜索',text:'query'},''],
  ];
  for(const [row,want] of cases)assert.equal(target(row)[0],want,JSON.stringify(row));
  // 工具名加路径的标题：名称加粗，目标只留文件名（行号范围保留）。
  assert.equal(target({kind:'toolCall',toolKind:'read',title:'Read /tmp/uxaudit/real/01-home.png',text:'/tmp/uxaudit/real/01-home.png'})[0],'01-home.png');
  assert.equal(target({kind:'toolCall',toolKind:'read',title:'Read /work/web/app.js (1838 - 1867)',text:'/work/web/app.js'})[0],'app.js (1838 - 1867)');
  // 长说明交给 CSS 按宽度截断，只在超出上限时才在文字层面截断。
  assert.equal(target({kind:'toolCall',toolKind:'execute',title:'x'.repeat(50),text:'ls'})[0],'x'.repeat(50));
  assert.equal(target({kind:'toolCall',toolKind:'execute',title:'x'.repeat(200),text:'ls'})[0],'x'.repeat(160)+'…');
  // 超长标题本身已截断成名称：不能再把截断点之后的残段当目标（曾吞掉第 61 个字符）。
  const long='In step 2 of the relay-site wizard, groups can only be checked after a target model is picked';
  const [longTarget,longHeading]=target({kind:'toolCall',title:long,text:'body'});
  assert.equal(longTarget,'');
  assert.equal(longHeading.textContent,[...long].slice(0,60).join('')+'…');
  timeline.dispose();
});

test('generic tool titles go through the UI language, unknown names stay as-is',()=>{
  const{timeline}=setup();
  global.BridgeI18n={t:source=>({'等待命令输出':'Waiting for command output','向命令输入':'Send input to command'})[source]||source};
  try{
    const label=row=>timeline.renderRow({key:'k'+Math.random(),role:'activity',version:'v1',truncated:true,...row},false).children[0].textContent;
    assert.match(label({kind:'storedToolEvent',title:'等待命令输出',text:''}),/^Waiting for command output/);
    assert.match(label({kind:'storedToolEvent',title:'向命令输入',text:'y'}),/^Send input to command/);
    assert.match(label({kind:'storedToolEvent',title:'codegraph_explore',text:''}),/^codegraph_explore/);
  }finally{delete global.BridgeI18n;timeline.dispose();}
});
