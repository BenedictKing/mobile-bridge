'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

class FakeNode{
  constructor(tag){this.tag=tag;this.className='';this.children=[];this.dataset={};this.title='';this.textContent='';}
  append(...nodes){this.children.push(...nodes);}
  prepend(...nodes){this.children.unshift(...nodes);}
  setAttribute(){}
  remove(){this.removed=true;}
  // 支持 .class 与标签两种选择器；文本子节点跳过。
  querySelector(selector){
    const match=node=>typeof node!=='string'&&(selector.startsWith('.')?
      node.className.split(/\s+/).includes(selector.slice(1)):node.tag===selector);
    return this.children.find(match)||null;
  }
}

// 模拟浏览器的 querySelectorAll：'.session[data-id]' 只命中带 data-id 的会话行，
// 回归成 '.session' 时项目团队入口也会被返回，测试即失败。
function queryAll(nodes,selector){
  const [base,attr]=selector.split('[');
  const attribute=attr?attr.replace(']',''):null;
  // data-id 在 DOM 里映射为 dataset.id（连字符转驼峰）。
  const key=attribute?attribute.replace(/^data-/,'').replace(/-(\w)/g,(_,letter)=>letter.toUpperCase()):null;
  return nodes.filter(node=>node.className.split(/\s+/).includes(base.slice(1))&&
    (!key||node.dataset[key]!==undefined));
}

function loadRender(){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const elStart=source.indexOf('function el('),elEnd=source.indexOf('\n',elStart);
  const keyStart=source.indexOf('function chatKey('),keyEnd=source.indexOf('\n',keyStart);
  const start=source.indexOf('function renderActivity()'),end=source.indexOf('const pendingInbox=',start);
  const chat=row('session',{id:'chat-1',host:'local'},'最近聊天');
  const team=row('session default-team',{project:'codex|/work'},'项目团队');
  const context={
    sessionActivity:{indicator:key=>(key==='local|chat-1'?{kind:'running',label:'运行中'}:null)},
    document:{
      createElement:tag=>new FakeNode(tag),
      querySelectorAll:selector=>queryAll([chat.button,team.button],selector),
    },
    t:value=>value,
  };
  vm.runInNewContext(source.slice(elStart,elEnd)+'\n'+source.slice(keyStart,keyEnd)+'\n'+
    source.slice(start,end)+'\nthis.render=renderActivity;',context);
  context.render();
  return{chat,team};
}

function row(className,dataset,label){
  const button=new FakeNode('button');
  button.className=className;button.dataset=dataset;
  const strong=new FakeNode('strong');
  strong.textContent=label;button.append(strong);
  return{button,strong};
}

test('project team entry never inherits the open chat activity badge',()=>{
  const{chat,team}=loadRender();
  assert.deepEqual(chat.strong.children.map(node=>node.textContent||node.title),['运行中','运行中']);
  assert.equal(chat.strong.children[0].className,'session-activity-label');
  assert.equal(team.strong.children.length,0);
  assert.equal(team.strong.textContent,'项目团队');
});

test('terminal turn badges use the gateway unread state without browser storage',()=>{
  const {SessionActivity}=require('../web/activity.js');
  const cases=[
    ['completed','completed','已完成，未查看'],
    ['failed','ended','运行失败，未查看'],
    ['interrupted','ended','已停止，未查看'],
  ];
  for(const [turnStatus,kind,label] of cases){
    const activity=new SessionActivity();
    const row={host:'local',id:'chat-'+turnStatus,connected:true,status:'idle',turnId:'turn-'+turnStatus,turnStatus,pending:true,pendingRequests:0};
    activity.update([row]);
    const key=activity.id(row);
    assert.deepEqual(activity.indicator(key),{kind,label});
    activity.update([{...row,connected:false}]);
    assert.deepEqual(activity.indicator(key),{kind,label},turnStatus+' offline badge');
    assert.equal(activity.read(key),true);
    assert.equal(activity.indicator(key),null);
    activity.update([{...row,pending:false}]);
    assert.equal(activity.read(key),false);
    assert.equal(activity.indicator(key),null);
  }
});

test('first activity poll after Codex release shows the unread completion',()=>{
  const {SessionActivity}=require('../web/activity.js');
  for(const turnStatus of ['completed','failed','interrupted']){
    const activity=new SessionActivity();
    const row={host:'local',id:'released',connected:false,status:'unknown',turnId:'turn-1',turnStatus,pending:true};
    activity.update([row]);
    const key=activity.id(row);
    assert.equal(activity.indicator(key)?.kind,turnStatus==='completed'?'completed':'ended');
    activity.update([{...row,pending:false}]);
    assert.equal(activity.indicator(key),null);
    activity.update([{...row,turnId:'turn-2'}],key);
    assert.equal(activity.indicator(key),null,'visible disconnected completion is already viewed');
  }
});

test('opening loaded history acknowledges the gateway before the list has polled',async()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function visibleChat()'),end=source.indexOf('function renderActivity()',start);
  const requests=[];
  const context={currentId:'deep-linked',currentHost:'local',openChatRequest:1,activityReadVisit:-1,state:{loadingHistory:true},
    $:()=>({hidden:false,classList:{contains:()=>true}}),document:{hidden:false},chatKey:()=> 'local|deep-linked',
    sessionUrl:(id,action,host)=>`/api/sessions/${id}/${action}?host=${host}`,
    api:async url=>{requests.push(url);if(requests.length===1)throw Error('offline');},
    sessionActivity:new (require('../web/activity.js').SessionActivity)(),renderActivity:()=>{},
  };
  vm.runInNewContext(source.slice(start,end),context);
  context.acknowledgeVisibleActivity();
  assert.equal(requests.length,0);
  context.state={connected:false};
  context.document.hidden=true;context.acknowledgeVisibleActivity();
  assert.equal(requests.length,0);
  context.document.hidden=false;context.acknowledgeVisibleActivity();
  assert.deepEqual(requests,['/api/sessions/deep-linked/read?host=local']);
  await Promise.resolve();
  context.acknowledgeVisibleActivity();context.acknowledgeVisibleActivity();
  assert.equal(requests.length,2,'the failed write can retry; a successful visit writes once');
});

test('a persisted historical status without a turn does not trigger a new completion notification',()=>{
  const {SessionActivity}=require('../web/activity.js');
  const activity=new SessionActivity();
  const row={id:'recent-chat',host:'local',notify:{completion:true}};
  assert.deepEqual(activity.localNotifications([row],null,true),[]);
  assert.deepEqual(activity.localNotifications([{...row,turnStatus:'completed',pending:false}],null,true),[]);
  assert.equal(activity.localNotifications([{...row,turnId:'turn-1',turnKey:'fresh:turn-1',turnStatus:'completed'}],null,true).length,1);
});

test('session activity stays visible without an appearance toggle',()=>{
  const appearance=require('../web/presentation.js');
  assert.equal(appearance.normalize({showActivity:false}).showActivity,undefined);
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.doesNotMatch(html,/appearance-activity|显示会话运行和完成标识/);
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.doesNotMatch(css,/data-show-activity=false/);
});
