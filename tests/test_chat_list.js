'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

class FakeNode{
  constructor(tag){this.tag=tag;this.children=[];this.dataset={};this.className='';this.textContent='';}
  append(...nodes){this.children.push(...nodes);}
  replaceChildren(...nodes){this.children=[...nodes];}
  setAttribute(){}
}
function find(node,cls){
  const rows=[];
  const visit=current=>{if(typeof current==='string')return;if(current.className.split(/\s+/).includes(cls))rows.push(current);for(const child of current.children)visit(child);};
  visit(node);return rows;
}
function loadList(listMode,overrides={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const elStart=source.indexOf('function el('),elEnd=source.indexOf('\n',elStart);
  const start=source.indexOf('const TIME_BUCKETS='),end=source.indexOf('async function loadList',start);
  const sessions=new FakeNode('div');
  const context={
    listMode,listRows:[{id:'chat-1',host:'local',recency:Date.now(),title:'最近聊天',projectKey:'codex|/work',projectName:'work',agent:'codex'}],
    projectDirectory:[{key:'codex|/work',cwd:'/work',name:'work',agent:'codex'}],
    listQuery:'',currentId:null,currentHost:'local',currentTeam:null,teamChat:null,state:null,
    $:id=>{if(id==='archived')return{checked:!!overrides.archived};assert.equal(id,'sessions');return sessions;},
    document:{createElement:tag=>new FakeNode(tag)},localStorage:{getItem:()=>null,setItem(){}},
    BridgeIcons:{close:()=>new FakeNode('svg'),plus:()=>new FakeNode('svg'),flag:()=>new FakeNode('svg')},
    t:value=>value,BridgeI18n:{agentLabel:value=>value,agentTag:(value,label)=>label||value},
    dateText:()=> '刚刚',renderActivity(){},openNewChat(){},openChat:async()=>{},
    chatKey:(id,host)=>host+'|'+id,
    hiddenProjectCwds:new Set(),newChatProjects:[],projectCwdKey:project=>String(project?.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'')||'/',
    newChatPins:()=>[],saveNewChatPins(){},teamRequest:async()=>({status:'hidden'}),window:{confirm:()=>true},toast(){},
  };
  Object.assign(context,overrides);
  vm.runInNewContext(source.slice(elStart,elEnd)+'\n'+source.slice(start,end)+'\nthis.render=renderList;'+(overrides.marked?'followUps=new Set(this.marked);':''),context);
  context.render();
  return sessions;
}

test('recent activity does not pin default project teams above time buckets',()=>{
  const sessions=loadList('recent');
  assert.equal(find(sessions,'default-team').length,0);
  assert.equal(find(sessions,'project-group').length,1);
  assert.equal(find(sessions,'session').length,1);
});

test('list badge names the app a chat came from',()=>{
  const row={id:'chat-1',host:'local',recency:Date.now(),title:'桌面对话',projectKey:'local|/work',projectName:'work',agent:'workbuddy'};
  assert.equal(find(loadList('recent',{listRows:[{...row,agentLabel:'WorkBuddy'}]}),'agent-badge')[0].textContent,'WorkBuddy');
  assert.equal(find(loadList('recent',{listRows:[row]}),'agent-badge')[0].textContent,'workbuddy');
});

test('current chat title replaces the list content fallback',()=>{
  const row={id:'chat-1',host:'local',recency:Date.now(),title:'Last login: Fri Nov 27 19:41:11 on ttys009',projectKey:'claude|/work',projectName:'work',agent:'claude'};
  const sessions=loadList('recent',{listRows:[row],currentId:'chat-1',state:{title:'Modern Web Guidance legacy-scan',loadingHistory:false}});
  assert.equal(row.title,'Modern Web Guidance legacy-scan');
  assert.equal(find(sessions,'session')[0].children[0].textContent,'Modern Web Guidance legacy-scan');
});

test('loading and empty titles keep the list content fallback',()=>{
  for(const state of [{title:'正式标题',loadingHistory:true},{title:'  ',loadingHistory:false},null]){
    const row={id:'chat-1',host:'local',recency:Date.now(),title:'首条消息兜底',projectKey:'claude|/work',projectName:'work',agent:'claude'};
    const sessions=loadList('recent',{listRows:[row],currentId:'chat-1',state});
    assert.equal(row.title,'首条消息兜底');
    assert.equal(find(sessions,'session')[0].children[0].textContent,'首条消息兜底');
  }
});

test('current chat title sync preserves the team display name',()=>{
  const row={id:'chat-1',host:'local',recency:Date.now(),title:'首条消息兜底',projectKey:'claude|/work',projectName:'work',agent:'claude'};
  const team={id:'team-1',name:'产品团队'};
  const sessions=loadList('recent',{listRows:[row],currentId:'chat-1',state:{title:'Lead 会话正式标题',loadingHistory:false},teamChat:{teamForSession:()=>team}});
  assert.equal(row.title,'Lead 会话正式标题');
  assert.equal(find(sessions,'session')[0].children[0].textContent,'产品团队');
});

test('project groups retain their default team entry',()=>{
  const sessions=loadList('project');
  assert.equal(find(sessions,'default-team').length,1);
  assert.equal(find(sessions,'session').length,2);
});

test('a child-directory chat keeps the existing project team above the conversation list',async()=>{
  const cwd='/work',groupKey='local|desktop-work';
  const team={id:'team-1',project:'acp:work',projectCwd:cwd,defaultForProject:true,
    leadId:'lead',members:[{id:'lead',agentKind:'claude'}]};
  const listRows=[
    {id:'worker',host:'local',title:'子目录会话',projectKey:'local|/work/api',projectName:'api',groupKey,groupName:'work',groupCwd:cwd,cwd:'/work/api'},
    {id:'team-lead',host:'local',title:'主控会话',projectKey:'local|/work',projectName:'work',groupKey,groupName:'work',groupCwd:cwd,cwd},
    {id:'remote',host:'ssh',hostLabel:'SSH',title:'远程会话',projectKey:'ssh|/work',projectName:'work',groupCwd:cwd,cwd},
  ];
  const teamChat={
    teamForProject:project=>project.cwd===cwd?team:null,
    teamForSession:id=>id==='team-lead'?team:null,
  };
  for(const projectDirectory of [[{key:'codex:work',cwd,name:'work',host:'local'}],[]]){
    const opened=[];
    const sessions=loadList('project',{listRows,projectDirectory,teamChat,currentTeam:team,openTeamChat:async item=>opened.push(item)});
    const cards=find(sessions,'default-team');
    assert.equal(cards.length,1);
    assert.equal(cards[0].dataset.teamId,team.id);
    assert.match(cards[0].className,/selected/);
    assert.deepEqual(find(sessions,'session').map(node=>node.dataset.id),[undefined,'worker','remote']);
    await cards[0].onclick();
    assert.deepEqual(opened,[team]);
  }
});

test('default team uses a distinct selected background in light and dark themes',()=>{
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.session\.selected,\.team-sidebar-item\.selected\{background:var\(--raised\)/);
  assert.match(css,/\.default-team\{background:var\(--soft\)\}/);
  assert.match(css,/\.default-team\.selected\{background:color-mix\(in srgb,var\(--signal\) 14%,var\(--surface\)\)\}/);
  assert.match(css,/:root\[data-theme=dark\] \.default-team\.selected\{background:color-mix\(in srgb,var\(--signal\) 22%,var\(--raised\)\)\}/);
  assert.match(css,/\.default-team\.selected\{border-color:color-mix\(in srgb,var\(--accent\) 50%,transparent\);box-shadow:var\(--shadow-2\),inset 3px 0 var\(--accent\)\}/);
});

test('project groups hide only the pinned team lead from conversation history',()=>{
  const team={id:'team-1',name:'work团队'};
  const listRows=[
    {id:'lead-chat',host:'local',recency:Date.now(),title:'团队 Lead 会话',projectKey:'codex|/work',projectName:'work',agent:'kimi'},
    {id:'member-chat',host:'local',recency:Date.now(),title:'成员会话',projectKey:'codex|/work',projectName:'work',agent:'mcode'},
  ];
  const teamChat={teamForProject:()=>team,teamForSession:id=>id==='lead-chat'?team:null};
  const grouped=loadList('project',{listRows,teamChat});
  assert.equal(find(grouped,'default-team').length,1);
  const rows=find(grouped,'session');
  assert.equal(rows.length,2);
  assert.equal(rows[1].children[0].textContent,'成员会话');
  const recent=loadList('recent',{listRows,teamChat});
  assert.equal(find(recent,'session').length,2);
});

// 同一目录跨 Agent：Codex 桌面项目（groupKey=项目 ID）与该目录下其他
// Agent 的会话（projectKey=目录）合并为一个组、一个组头、一个团队入口。
test('agents in one project directory share a single group',()=>{
  const listRows=[
    {id:'codex-chat',host:'local',recency:Date.now(),title:'Codex 会话',projectKey:'local|p1',projectName:'mobile-bridge',groupKey:'local|p1',groupName:'mobile-bridge',cwd:'/w/mobile-bridge',agent:'codex'},
    {id:'kimi-chat',host:'local',recency:Date.now()-1000,title:'Kimi 会话',projectKey:'local|/w/mobile-bridge',projectName:'mobile-bridge',groupKey:'local|p1',groupName:'mobile-bridge',cwd:'/w/mobile-bridge',agent:'kimi'},
  ];
  const projectDirectory=[{key:'acp:h1',cwd:'/w/mobile-bridge',name:'mobile-bridge',agent:'kimi'}];
  const sessions=loadList('project',{listRows,projectDirectory});
  assert.equal(find(sessions,'project-group').length,1);
  // default-team 按钮也带 session class：2 条会话 + 1 个团队入口。
  assert.equal(find(sessions,'session').length,3);
  assert.equal(find(sessions,'default-team').length,1);
  assert.equal(find(sessions,'group-name')[0].textContent,'mobile-bridge · 此电脑');
});

// 同名不同目录不合组；不同主机的同路径也各自成组（groupKey 缺省回退
// projectKey，其中已含主机前缀）。
test('same project name or path on different directories and hosts stays separate',()=>{
  const listRows=[
    {id:'a',host:'local',recency:Date.now(),title:'A',projectKey:'local|/a/work',projectName:'work',cwd:'/a/work',agent:'kimi'},
    {id:'b',host:'local',recency:Date.now(),title:'B',projectKey:'local|/b/work',projectName:'work',cwd:'/b/work',agent:'kimi'},
    {id:'c',host:'nas',recency:Date.now(),title:'C',projectKey:'nas|/work',projectName:'work',hostLabel:'NAS',cwd:'/work',agent:'kimi'},
  ];
  const sessions=loadList('project',{listRows,projectDirectory:[]});
  assert.equal(find(sessions,'project-group').length,3);
});

test('merged group keys collapse state and add button by groupKey',()=>{
  const listRows=[
    {id:'codex-chat',host:'local',recency:Date.now(),title:'Codex 会话',projectKey:'local|p1',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:'codex'},
    {id:'kimi-chat',host:'local',recency:Date.now()-1000,title:'Kimi 会话',projectKey:'local|/p',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:'kimi'},
  ];
  const stored=new Map();
  let opened=null;
  const sessions=loadList('project',{listRows,projectDirectory:[],
    localStorage:{getItem:key=>stored.get(key)??null,setItem:(key,value)=>stored.set(key,value)},
    openNewChat:chat=>{opened=chat;}});
  const group=find(sessions,'project-group')[0];
  group.ontoggle();
  assert.deepEqual([...stored.keys()],['group:local|p1']);
  find(sessions,'group-add')[0].onclick({preventDefault(){},stopPropagation(){}});
  assert.equal(opened&&opened.id,'codex-chat');
});

test('project group remove calls the gateway and clears the merged group and pin',async()=>{
  const listRows=[
    {id:'codex-chat',host:'local',recency:Date.now(),title:'Codex 会话',projectKey:'local|p1',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:'codex'},
    {id:'kimi-chat',host:'local',recency:Date.now()-1000,title:'Kimi 会话',projectKey:'local|/p',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:'kimi'},
  ];
  const project={key:'acp:p',cwd:'/p',name:'P',agent:'kimi'},calls=[],hidden=new Set();
  let pins=[project];
  const sessions=loadList('project',{listRows,projectDirectory:[project],newChatProjects:[project],hiddenProjectCwds:hidden,
    newChatPins:()=>pins,saveNewChatPins:value=>{pins=value;},
    teamRequest:async(path,options)=>{calls.push({path,options});return{status:'hidden'};},
  });
  const remove=find(sessions,'group-remove')[0];
  assert.equal(remove.children[0].tag,'svg');assert.equal(remove.title,'从列表移除项目');
  await remove.onclick({preventDefault(){},stopPropagation(){}});
  assert.equal(calls.length,1);assert.equal(calls[0].path,'/api/projects/acp%3Ap?cwd=%2Fp');assert.equal(calls[0].options.method,'DELETE');
  assert.equal(find(sessions,'project-group').length,0);
  assert.deepEqual(pins,[]);assert.equal(hidden.has('/p'),true);
});

test('failed project removal keeps the group and re-enables the button',async()=>{
  const project={key:'codex|/work',cwd:'/work',name:'work',agent:'codex'};
  const sessions=loadList('project',{projectDirectory:[project],teamRequest:async()=>{throw new Error('网关不可用');}});
  const remove=find(sessions,'group-remove')[0];
  await remove.onclick({preventDefault(){},stopPropagation(){}});
  assert.equal(find(sessions,'project-group').length,1);
  assert.equal(remove.disabled,false);
});

test('local groups outside the project directory can be removed without hiding remote paths',async()=>{
  const listRows=[
    {id:'old',host:'local',recency:Date.now(),title:'旧项目',projectKey:'local|/old',projectName:'old',cwd:'/old',agent:'kimi'},
    {id:'remote',host:'nas',recency:Date.now(),title:'远程项目',projectKey:'nas|/old',projectName:'old',hostLabel:'NAS',cwd:'/old',agent:'kimi'},
  ],calls=[];
  const sessions=loadList('project',{listRows,projectDirectory:[],teamRequest:async(path,options)=>{calls.push({path,options});return{status:'hidden'};}});
  assert.equal(find(sessions,'group-remove').length,1);
  assert.equal(find(sessions,'default-team').length,0);
  await find(sessions,'group-remove')[0].onclick({preventDefault(){},stopPropagation(){}});
  assert.equal(calls[0].path,'/api/projects/local%7C%2Fold?cwd=%2Fold');
  assert.equal(calls[0].options.method,'DELETE');
  assert.equal(find(sessions,'project-group').length,1);
  assert.equal(find(sessions,'group-name')[0].textContent,'old · NAS');
});

test('merged group shares one show-more paging budget',()=>{
  const listRows=Array.from({length:7},(_,index)=>({
    id:'chat-'+index,host:'local',recency:Date.now()-index*1000,title:'会话'+index,
    projectKey:index%2?'local|/p':'local|p1',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:index%2?'kimi':'codex',
  }));
  const sessions=loadList('project',{listRows,projectDirectory:[]});
  assert.equal(find(sessions,'project-group').length,1);
  assert.equal(find(sessions,'session').length,5);
  const more=find(sessions,'group-more')[0];
  assert.equal(more.textContent,'显示更多 · 2');
  more.onclick();
  assert.equal(find(sessions,'session').length,7);
  const less=find(sessions,'group-more')[0];
  assert.equal(less.textContent,'收起');
  less.onclick();
  assert.equal(find(sessions,'session').length,5);
  assert.equal(find(sessions,'group-more')[0].textContent,'显示更多 · 2');
});

test('show more and show less share one row at opposite ends',()=>{
  const listRows=Array.from({length:16},(_,index)=>({
    id:'chat-'+index,host:'local',recency:Date.now()-index*1000,title:'会话'+index,
    projectKey:'local|/p',projectName:'P',groupKey:'local|p1',groupName:'P',cwd:'/p',agent:'kimi',
  }));
  const sessions=loadList('project',{listRows,projectDirectory:[]});
  find(sessions,'group-more')[0].onclick();
  const controls=find(sessions,'group-pagination');
  assert.equal(controls.length,1);
  assert.deepEqual(Array.from(controls[0].children,button=>button.textContent),['显示更多 · 1','收起']);
  const css=readFileSync(require.resolve('../web/style.css'),'utf8');
  assert.match(css,/\.group-pagination\{display:flex;align-items:center;justify-content:space-between\}/);
});

test('marked chats move to one follow-up group and leave their usual one',()=>{
  const now=Date.now(),team={id:'team-1',name:'work团队',leadId:'lead',members:[]};
  const listRows=[
    {id:'lead',host:'local',recency:now,title:'主控',projectKey:'local|/work',projectName:'work',cwd:'/work'},
    {id:'plain',host:'local',recency:now,title:'普通',projectKey:'local|/work',projectName:'work',cwd:'/work'},
    {id:'old',host:'local',recency:now-200*864e5,title:'很久以前',projectKey:'local|/work',projectName:'work',cwd:'/work'},
    {id:'removed',host:'local',recency:now,title:'项目已移除',projectKey:'local|/gone',projectName:'gone',cwd:'/gone'},
  ];
  const teamChat={teamForProject:project=>project.cwd==='/work'?team:null,teamForSession:id=>id==='lead'?team:null};
  const options={listRows,teamChat,marked:['local|lead','local|old','local|removed'],hiddenProjectCwds:new Set(['/gone']),
    currentId:'lead',currentTeam:team};
  for(const mode of ['recent','project']){
    const sessions=loadList(mode,options),[first,...rest]=sessions.children;
    assert.match(first.className,/follow-up-group/);
    assert.equal(first.children[0].textContent,'待跟进 · 3');
    assert.deepEqual(find(first,'session').map(node=>node.dataset.id),['lead','old','removed']);
    assert.equal(find(first,'follow-up-button').length,3);
    assert.deepEqual(rest.flatMap(group=>find(group,'session')).map(node=>node.dataset.id),mode==='project'?[undefined,'plain']:['plain']);
    // 主控会话被标记后由那一行代表团队，默认团队行不再高亮。
    assert.deepEqual(find(sessions,'selected').map(node=>node.dataset.id),['lead']);
  }
  assert.equal(find(loadList('recent',{...options,marked:[]}),'follow-up-group').length,0);
});

test('hidden projects stay out of reloaded local lists without hiding remote paths',async()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('async function loadList'),end=source.indexOf('function loadListOnScroll',start);
  const visible=source.match(/function listRowVisible\(.*\n/)[0],marks=new Set();
  const nodes={search:{value:''},archived:{checked:false},'host-errors':{textContent:'',hidden:false}};
  const context={
    listLoading:false,listGeneration:0,listOffset:0,listRows:[],listHasMore:false,listQuery:'',hiddenProjectCwds:new Set(['/work']),
    $:id=>nodes[id],api:async()=>({sessions:[
      {id:'hidden',host:'local',projectKey:'local|/work',cwd:'/work',recency:3},
      {id:'visible',host:'local',projectKey:'local|/other',cwd:'/other',recency:2},
      {id:'remote',host:'nas',projectKey:'nas|/work',cwd:'/work',recency:1},
    ],followUps:[...marks].map(id=>({host:'local',id})),
    followUpSessions:marks.size?[{id:'older',host:'local',projectKey:'local|/other',cwd:'/other',recency:0}]:[]}),
    followUpChange:0,applyFollowUps(){},isFollowUp:row=>marks.has(row.id),
    chatProjectCwd:chat=>String(chat.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'')||'/',
    chatKey:(id,host)=>host+'|'+id,recentInteractions:new Map(),renderList(){},refreshActivity(){},loadListOnScroll(){},
  };
  vm.runInNewContext(visible+source.slice(start,end),context);
  await context.loadList(true);
  assert.deepEqual(Array.from(context.listRows,row=>row.id),['visible','remote']);
  // 待跟进的会话不随项目隐藏；第一页之外的单独带上，但不推进分页偏移。
  marks.add('hidden').add('older');
  await context.loadList(true);
  assert.deepEqual(Array.from(context.listRows,row=>row.id),['hidden','visible','remote','older']);
  assert.equal(context.listOffset,3);
});

test('working status sits top left and Goal sits bottom left above the timeline',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  const shell=html.match(/<div class="timeline-shell">[\s\S]*?<form id="composer"/)[0];
  assert(shell.indexOf('id="timeline"')<shell.indexOf('class="timeline-overlay"'));
  assert(shell.indexOf('class="timeline-overlay"')<shell.indexOf('id="working"'));
  assert(shell.indexOf('id="working"')<shell.indexOf('id="newer"'));
  assert(shell.indexOf('id="newer"')<shell.indexOf('id="goal-state"'));
  const css=readFileSync(require.resolve('../web/presentation.css'),'utf8');
  assert.match(css,/\.timeline-shell\{position:relative;flex:1;min-height:0\}/);
  assert.match(css,/\.timeline-overlay\{position:absolute;z-index:3;inset:0;[^}]*display:grid/);
  assert.match(css,/\.timeline-overlay\{[^}]*padding:8px 24px/);
  assert.match(css,/\.timeline-overlay \.newer\{[^}]*right:max\(24px,calc\(\(100% - 780px\)\/2\)\)/);
  assert.match(css,/\.timeline-overlay\{padding-left:[^}]*padding-bottom:8px\}/);
  assert.match(css,/\.timeline-overlay \.working\{grid-area:1\/1/);
  assert.match(css,/\.timeline-overlay \.goal-state\{grid-area:3\/1;[^}]*pointer-events:auto/);
  assert.match(css,/\.timeline-overlay \.newer\{position:absolute;[^}]*pointer-events:auto/);
  assert.match(css,/\.goal-state:not\(:has\(details\[open\]\)\) \.goal-close\{top:50%;translate:0 -50%\}/);
});
