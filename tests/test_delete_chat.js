'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

function loadDeleteHelpers(){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function deleteChatConfirmation'),end=source.indexOf('let deleteChatBusy',start);
  const context={t:value=>value};
  vm.runInNewContext(source.slice(start,end),context);
  return context;
}

test('Codex confirmation discloses the hidden-record fallback',()=>{
  const text=loadDeleteHelpers().deleteChatConfirmation(true);
  assert.match(text,/尝试/);
  assert.match(text,/原生删除失败/);
  assert.match(text,/记录可能保留/);
});

test('delete result distinguishes native deletion and each hidden mode',()=>{
  const {deleteChatMessage}=loadDeleteHelpers();
  assert.equal(deleteChatMessage({mode:'deleted'},true),'会话已删除');
  assert.equal(deleteChatMessage({mode:'hidden',warning:'unsupported'},true),'原生删除失败，已从列表移除；电脑端记录可能仍保留');
  assert.equal(deleteChatMessage({mode:'hidden'},true),'已从列表移除；电脑端记录可能仍保留');
  assert.equal(deleteChatMessage({mode:'hidden'},false),'已从列表移除；Agent 侧记录仍保留');
});

// 团队主控会话是团队聊天的身份，不能当普通聊天删除：详情里隐藏删除入口并
// 说明去处，点击也被拦下（服务端同样拒绝）。
function loadDeleteGuard({session,teamForSession}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function deleteChatConfirmation'),end=source.indexOf('function initializeAccounts',start);
  assert.ok(start>0&&end>start,'delete guard slice exists');
  const nodes={},calls=[];
  const context={t:value=>value,toasted:[],sending:false,switchingExecution:false,chatTransferBlocked:()=>false,
    listRows:[{id:session,host:'local'}],chatKey:id=>id,chatReadPositions:new Map(),recentInteractions:new Map(),localSends:new Map(),
    sessionUrl:(id,action)=>id+'/'+action,clearComposerDraft(){},saveDraft(){},invalidatePendingChatOpen(){},
    selectionQuote:null,chatTimeline:{dispose(){context.disposed=true;}},chatOpenPending:{},currentTeam:null,
    closeSkillSuggestions(){},syncDocumentTitle(){},syncSendButton(){},renderList(){},loadList:async()=>{},
    detailPushed:false,history:{replaceState(_,__,url){context.route=url;},back(){context.back=true;}},location:{pathname:'/',search:''},
    $:id=>nodes[id]||(nodes[id]={hidden:false,disabled:false,textContent:'',close(){},classList:{remove(){}},replaceChildren(){}}),
    currentHost:'local',currentId:session,state:{agent:'kimi'},listRevision:null,
    teamChat:teamForSession?{teamForSession}:null,
    toast:text=>context.toasted.push(text),
    window:{confirm:()=>true,BridgeModalBack:{closeAndReplace(dialog,url,back){dialog.close();context.route=url;context.back=back;}}},
    api:async(...args)=>{calls.push(args);return{mode:'hidden'};},
  };
  vm.runInNewContext(source.slice(start,end),context);
  return{context,nodes,calls};
}

test('team lead session hides the delete entry and explains where to change it',()=>{
  const {context,nodes}=loadDeleteGuard({session:'sess-lead',teamForSession:id=>id==='sess-lead'?{id:'team-1'}:null});
  assert.equal(context.chatDetailsDeleteBlocked(),true);
  context.syncChatDetailsDelete();
  assert.equal(nodes['delete-chat'].hidden,true);
  assert.equal(nodes['delete-chat-hint'].hidden,false);
  assert.match(nodes['delete-chat-hint'].textContent,/主控会话.*团队设置/);
});

test('plain chats keep the delete entry, including rotated-out lead sessions',()=>{
  const {context,nodes}=loadDeleteGuard({session:'sess-plain',teamForSession:id=>id==='sess-lead'?{id:'team-1'}:null});
  assert.equal(context.chatDetailsDeleteBlocked(),false);
  context.syncChatDetailsDelete();
  assert.equal(nodes['delete-chat'].hidden,false);
  assert.equal(nodes['delete-chat-hint'].hidden,true);
  // 远端会话不做团队判定。
  context.currentHost='ssh-box';context.currentId='sess-lead';
  assert.equal(context.chatDetailsDeleteBlocked(),false);
});

test('clicking delete on a team lead session never reaches the API',async()=>{
  const {context,calls}=loadDeleteGuard({session:'sess-lead',teamForSession:id=>id==='sess-lead'?{id:'team-1'}:null});
  await context.$('delete-chat').onclick();
  assert.deepEqual(calls,[],'no delete request is sent');
  assert.equal(context.toasted.length,1);
  assert.match(context.toasted[0],/主控会话/);
});

test('opening chat details syncs the delete entry with the current session',()=>{
  const source=readFileSync(require.resolve('../web/presentation.js'),'utf8');
  assert.match(source,/chat-details-button'\)\.onclick=\(\)=>\{[^}]*?window\.syncChatDetailsDelete\?\.\(\);[^}]*?showModal\(\)/);
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.match(html,/id="delete-chat-hint"[^>]*hidden/);
});

test('deleting an open chat clears its timeline, selection and route before refresh',async()=>{
  const {context,nodes}=loadDeleteGuard({session:'old'});
  context.loadList=async()=>{throw Error('offline');};
  await context.$('delete-chat').onclick();
  assert.equal(context.currentId,null);assert.equal(context.state,null);
  assert.equal(context.disposed,true);assert.equal(context.chatOpenPending,null);
  assert.equal(nodes.chat.hidden,true);assert.equal(nodes.welcome.hidden,false);
  assert.equal(context.route,'/');assert.equal(context.listRows.length,0);
});

test('a late archive response cannot clear another chat or its draft',async()=>{
  const {context}=loadDeleteGuard({session:'old'});let done;
  context.state={agent:'codex',archived:false};
  context.api=()=>new Promise(resolve=>{done=resolve;});
  const pending=context.$('archive-chat').onclick();
  context.currentId='new';context.$('message').value='unsent';
  done({archived:true});await pending;
  assert.equal(context.currentId,'new');assert.equal(context.$('message').value,'unsent');
  assert.equal(context.disposed,undefined);assert.equal(context.listRows.length,0);
});

test('leaving an archived view preserves the original draft mode and skills',()=>{
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('function composerFields()'),end=source.indexOf('function loadComposerDraft(',start);
  const {context}=loadDeleteGuard({session:'saved'});
  let saved;
  context.composerDrafts={save:(id,host,fields)=>{saved=fields;}};
  context.selectedSkills=new Set(['review']);context.$('message').value='draft';context.$('work-mode').value='plan';
  vm.runInNewContext(source.slice(start,end),context);
  context.saveDraft();
  context.state={agent:'codex',archived:true};context.selectedSkills.clear();context.$('work-mode').value='default';
  context.saveDraft();
  assert.equal(saved.text,'draft');assert.equal(saved.workMode,'plan');assert.deepEqual([...saved.skills],['review']);
});

test('removing a pushed mobile detail returns to the list without leaving a dead chat in forward history',async()=>{
  const {context}=loadDeleteGuard({session:'old'});
  context.detailPushed=true;await context.$('delete-chat').onclick();
  assert.equal(context.route,'/');assert.equal(context.back,true);
});
