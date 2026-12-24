'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');
const {ComposerDrafts}=require('../web/drafts.js');

function loadRecreate(overrides={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('let staleRecreating=null;'),end=source.indexOf('return staleRecreating;\n}',start)+'return staleRecreating;\n}'.length;
  assert.ok(start>0&&end>start);
  const storage=new Map(),calls=[],toasts=[],opened=[],moves=[],session={getItem:key=>storage.get(key)??null,setItem:(key,value)=>storage.set(key,value),removeItem:key=>storage.delete(key)};
  const context={
    t:value=>value,uuid:()=>'req-1',currentId:'old',currentHost:'local',currentTeam:null,listRevision:'r1',
    sessionUrl:(id,action)=>'/api/sessions/'+id+'/'+action,
    chatKey:(id,host)=>host+'|'+id,
    sessionStorage:session,composerDrafts:new ComposerDrafts(session,'instance'),
    saveDraft:()=>context.composerDrafts.save(context.currentId,'local',{text:'草稿'}),
    loadComposerDraft:(id,host)=>context.composerDrafts.load(id,host),
    attachments:{move:async(from,to)=>{moves.push([from,to,calls.length]);return [];}},
    api:async(path,body)=>{calls.push([path,body]);return path==='/api/sessions'?{id:'new',host:'local'}:{};},
    loadList:async()=>{},
    openChat:async(id,host)=>{opened.push([id,host]);context.currentId=id;},
    toast:message=>toasts.push(message),
    ...overrides,
  };
  vm.runInNewContext(source.slice(start,end),context);
  return {context,storage,calls,toasts,opened,moves};
}

test('stale empty chat is recreated in the same agent and cwd with its draft',async()=>{
  const {context,storage,calls,toasts,opened,moves}=loadRecreate();
  await context.recreateStaleChat('old','local',{agent:'claude',cwd:'/w',title:'旧标题'});
  assert.deepEqual(JSON.parse(JSON.stringify(calls[0])),['/api/sessions',{id:'req-1',agent:'claude',cwd:'/w',title:'旧标题'}]);
  assert.deepEqual(JSON.parse(JSON.stringify(calls[1])),['/api/sessions/old/delete',{}]);
  assert.equal(JSON.parse(storage.get('draft-v2:'+JSON.stringify(['instance','local','new']))).text,'草稿');
  assert.equal(storage.has('draft-v2:'+JSON.stringify(['instance','local','old'])),false);
  assert.deepEqual(opened,[['new','local']]);
  assert.deepEqual(toasts,['原空聊天已失效，已重新创建']);
  assert.deepEqual(moves,[['local|old','local|new',1]],'attachments move before the old chat is deleted');
});

test('only attachments that could not be carried over are mentioned',async()=>{
  const {context,toasts}=loadRecreate({attachments:{move:async()=>['截屏.png']}});
  await context.recreateStaleChat('old','local',{agent:'claude',cwd:'/w'});
  assert.deepEqual(toasts,['原空聊天已失效，已重新创建；部分附件需重新添加']);
});

test('concurrent stale signals create only one replacement',async()=>{
  const {context,calls}=loadRecreate();
  const info={agent:'claude',cwd:'/w',title:''};
  await Promise.all([context.recreateStaleChat('old','local',info),context.recreateStaleChat('old','local',info)]);
  assert.equal(calls.filter(([path])=>path==='/api/sessions').length,1);
});

test('team, remote or switched-away chats are not recreated',async()=>{
  const info={agent:'claude',cwd:'/w'};
  for(const [overrides,id,host] of [[{currentTeam:{id:'team'}},'old','local'],[{currentHost:'mac'},'old','mac'],[{},'other','local']]){
    const {context,calls}=loadRecreate(overrides);
    await context.recreateStaleChat(id,host,info);
    assert.equal(calls.length,0);
  }
});

test('creation failure keeps the old chat and reports the error',async()=>{
  const {context,calls,toasts,opened}=loadRecreate({api:async(path)=>{calls.push([path]);throw Error('创建失败');}});
  await context.recreateStaleChat('old','local',{agent:'claude',cwd:'/w'});
  assert.deepEqual(calls,[['/api/sessions']]);
  assert.deepEqual(opened,[]);
  assert.deepEqual(toasts,['创建失败']);
});

test('stale team lead delegates to lead recovery instead of creating a plain chat',async()=>{
  const recovered=[];
  const {context,calls}=loadRecreate({currentTeam:{id:'team',leadSessionId:'old',version:3},recoverStaleTeamLead:(id,team)=>{recovered.push([id,team.id]);return null;}});
  await context.recreateStaleChat('old','local',{agent:'claude',cwd:'/w'});
  assert.deepEqual(recovered,[['old','team']]);
  assert.equal(calls.length,0);
});

test('team lead recovery rebinds the team and reopens the team chat',async()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function recoverStaleTeamLead('),end=source.indexOf('return staleRecreating;\n}',start)+'return staleRecreating;\n}'.length;
  assert.ok(start>0&&end>start);
  const requests=[],opened=[],sidebar=[],statuses=[],moved=[],toasts=[];
  const team={id:'team',leadSessionId:'old',version:3};
  const fresh={id:'team',leadSessionId:'new',version:4};
  const context={
    uuid:()=>'req-1',currentId:'old',currentTeam:team,staleRecreating:null,
    teamRequest:async(path,options)=>{requests.push([path,options]);return {sessionId:'new',team:fresh};},
    teamChat:{teams:[team,{id:'other'}],setTeams(rows){this.teams=rows;}},
    renderTeamSidebarTeams:rows=>sidebar.push(rows.map(row=>row.leadSessionId||row.id)),
    openTeamChat:async row=>{opened.push(row.leadSessionId);},
    setChatStatus:(text,error)=>statuses.push([text,error]),
    moveChatDraft:async(...args)=>{moved.push([...args,opened.length]);return ['说明.md'];},toast:text=>toasts.push(text),
  };
  vm.runInNewContext('let staleRecreating=null;'+source.slice(start,end),context);
  await context.recoverStaleTeamLead('old',team);
  assert.deepEqual(JSON.parse(JSON.stringify(requests)),[['/api/teams/team/lead-context',{method:'POST',body:{id:'req-1',action:'recover',expectedSessionId:'old',version:3}}]]);
  assert.deepEqual(opened,['new']);
  assert.deepEqual(sidebar,[['other','new']]);
  assert.deepEqual(moved,[['old','local','new','local',0]],'the draft follows before the new lead opens');
  assert.deepEqual(toasts,['主控会话已换新；部分附件需重新添加']);
  assert.deepEqual(statuses,[]);
});
