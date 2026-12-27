'use strict';
const $ = id => document.getElementById(id),t=BridgeI18n.t;
let csrf='', currentId=null, currentTeam=null, state=null, listOffset=0, listQuery='', approvalStamp='', sending=false;
let openChatRequest=0;
let currentHost='local', listRows=[], projectDirectory=[], listGeneration=0, listLoading=false, listHasMore=false;
let chatTimeline=null;
BridgeConnection.onchange=()=>{BridgeTransport.wake?.();chatTimeline?.refill?.();refreshActivity();};
// Keep the tab title on the open chat; user content is never passed through t().
function syncDocumentTitle(){
  if(typeof teamRunScreen!=='undefined'&&!$('team-run').hidden&&teamRunScreen?.detail){
    document.title=(teamRunScreen.detail.goal||teamRunScreen.detail.id)+' · '+t('Mobile / Bridge');return;
  }
  const open=currentId&&!$('app').hidden&&$('app').classList.contains('chat-open'),title=currentTeam?.name||state?.title;
  document.title=open&&title&&!state?.loadingHistory?title+' · '+t('Mobile / Bridge'):t('Mobile / Bridge · 手机连接');
}
const submittedRequestIds=new Set();
const composerDrafts=new ComposerDrafts((()=>{try{return localStorage;}catch{return null;}})(),location.origin);
const chatReadPositions=new Map();
let chatOpenPending=null;
const sessionActivity=new SessionActivity();
// 本设备系统通知：浏览器走 Notification API，安卓 App 走 MobileBridgeNative。
// 页面或 App 进程存活期间才轮询提醒；关闭网页后的通知仍由 Bark/ntfy 通道负责。
function renderLocalNotify(){
  const status=window.localNotify?.state()||{supported:false,enabled:false,message:''};
  $('local-notify').checked=status.enabled;
  $('local-notify').disabled=!status.supported;
  $('local-notify-note').textContent=status.message;
}
window.localNotify=new LocalNotify({t,onChange:renderLocalNotify});
$('local-notify').onchange=async()=>{
  const box=$('local-notify');
  box.disabled=true;
  const wanted=box.checked;
  await window.localNotify.setEnabled(wanted);
  box.disabled=!window.localNotify.state().supported;
  renderLocalNotify();
};
// 点击安卓通知后由原生带回会话标识；浏览器点击走 local-notify 自己的 hash 跳转。
// 未登录时不能消费原生暂存，否则冷启动派发会抢在登录前丢掉目标会话。
function consumeNativeChat(fallback=null){
  if($('app').hidden)return null;
  try{
    const native=window.MobileBridgeNative;
    if(!native?.consumePendingChat)return fallback;
    return JSON.parse(native.consumePendingChat()||'null')||fallback;
  }catch{return fallback;}
}
window.addEventListener('mobilebridge-open-chat',event=>{
  const pending=consumeNativeChat(event.detail||null);
  if(pending?.id)openChat(pending.id,pending.host||'local').catch(error=>toast(error.message));
});
window.addEventListener('mobilebridge-notification-permission',()=>{
  // 原生授权返回后同步权限标记，local-notify 的等待回调也会处理同一事件。
  try{const native=window.MobileBridgeNative;if(native?.notifications)window.localNotify.permission=native.notificationPermission();}catch{}
  renderLocalNotify();
});
renderLocalNotify();
const recentInteractions=new Map();
function bumpRecency(id,host,at=Date.now()){
  const key=chatKey(id,host);recentInteractions.set(key,Math.max(at,recentInteractions.get(key)||0));
  const row=listRows.find(row=>row.id===id&&row.host===host);
  if(!row||at<=row.recency)return;
  const before=listRows.indexOf(row);
  row.recency=at;
  const sorted=[...listRows].sort((a,b)=>b.recency-a.recency);
  if(sorted[before]===row){
    // The row keeps its position: refresh just its timestamp so an active
    // chat does not re-render (and scroll-jump) the sidebar every 5s.
    const time=document.querySelector('.session[data-id="'+id+'"][data-host="'+host+'"] time');
    if(time)time.textContent=dateText(at/1000);
    return;
  }
  listRows=sorted;renderList();
}
let activityBusy=false,activityReadVisit=-1,listRevision=null;
const fastModeControl=new FastModeControl({root:$('fast-mode-control'),input:$('fast-mode-enabled'),status:$('fast-mode-status'),canApply:canApplyModelSettings});
let modelRequest=0,modelTarget=null,modelSaving=false;
async function goalAction(action,payload) {
  const id=currentId,host=currentHost;
  const result=await api(sessionUrl(id,'goal/'+action,host),payload);
  if(!result.confirmed)throw Error('目标操作结果尚未确认，请查看目标状态');
  if(currentId===id&&currentHost===host){state={...state,goal:result.goal||(action==='cancel'?null:(result.result?.goal||result.result))};workModes.render(state,$('send-mode').value,false);}
  if(result.goal?.pendingControl){toast('控制请求已记录，等待派发结果确认');return;}
  toast(action==='cancel'?'目标已关闭':action==='edit'?'目标已修改，保持暂停':action==='complete'?'目标已完成':action==='continue'?'已人工继续一轮':action==='review'?'已进入人工复核':payload.status==='paused'?'目标已暂停':'目标已恢复');
}
const workModes=new WorkModes({select:$('work-mode'),control:$('work-mode-button'),goalRoot:$('goal-state'),goalToggle:$('goal-toggle'),newId:uuid,onChange:()=>saveDraft(),
  onCancel:payload=>goalAction('cancel',payload),onStatus:payload=>goalAction('status',payload),onEdit:payload=>goalAction('edit',payload),
  onContinue:payload=>goalAction('continue',payload),onComplete:payload=>goalAction('complete',payload),onReview:payload=>goalAction('review',payload)});
let accountPanel=null,accountsPanel=null,poolTabSections=[],activePool=0,accountsLoading=false;
$('account-details').ontoggle=()=>{if($('account-details').open)accountPanel?.refresh();};
const migrateControl=typeof MigrateControl==='undefined'?null:new MigrateControl({root:$('migrate-control'),enabled:()=>transcriptMaintenanceAvailable()&&!compactChat.busy,allowed:()=>!currentTeam,
  request:body=>api(sessionUrl(currentId,'migrate',currentHost),body),
  onBusy:()=>renderCompactState(),
  onMigrated:async(result,label,body,operation)=>{$('chat-details-dialog').close();
    // 团队主控的网关转录压缩：新会话创建并送达后必须换绑 Lead，否则它会以
    // 普通聊天打开、退出团队模式。源会话 id 在重试舞蹈之前就要留底。
    const team=operation==='compact'?currentTeam:null,sourceId=currentId;
    if(!result.sent){
      try{
        const sourceHost=currentHost;
        await openChat(result.id,result.host||'local');
        await new Promise(resolve=>setTimeout(resolve,800));
        result=await api(sessionUrl(sourceId,'migrate',sourceHost),body);
      }catch(error){result.warning=error.message;}
    }
    if(team&&result.sent){
      try{
        const bound=await leadContextAction(team,'rebind',sourceId,{sessionId:result.id});
        toast(t('网关转录压缩已完成，主控已换绑到新会话'));
        if(currentId!==bound.sessionId)openChat(bound.sessionId,'local',team.id).catch(e=>toast(e.message));
      }catch(error){toast(t('压缩会话已创建，但主控换绑失败：')+error.message);}
      return;
    }
    toast(result.sent?(operation==='compact'?t('网关转录压缩已完成，正在打开新会话'):t('已迁移到 ')+label+t('，正在打开新会话')):t('目标会话已创建，正在等待 ')+label+t(' 加载：')+(result.warning||''));
    if(currentId!==result.id)openChat(result.id,result.host||'local').catch(e=>toast(e.message));},
  onError:(error,operation)=>{if(operation==='compact')$('compact-error').textContent=t(error.message);else toast(error.message);}});
$('chat-details-dialog').addEventListener('close',()=>{migrateControl?.dismiss();teamCompactOpen=false;compactMethod='';compactScope='';$('compact-instructions').value='';renderCompactState();});
window.addEventListener('focus',()=>{if(!$('app').hidden)accountsPanel?.refresh();});
function chatKey(id=currentId,host=currentHost){return host+'|'+id;}
function sessionUrl(id,action='',host=currentHost){return '/api/sessions/'+id+(action?'/'+action:'')+'?host='+encodeURIComponent(host);}
function hostUrl(path,host=currentHost){return /^\/api\/sessions\/[\w.-]+/.test(path)&&!/[?&]host=/.test(path)?path+(path.includes('?')?'&':'?')+'host='+encodeURIComponent(host):path;}
let catalogData={models:null,skills:null};let catalogResults={models:null,skills:null};let catalogTasks={models:null,skills:null};let selectedSkills=new Set(),invalidSkills=new Set(),skillIndex=new Map(),skillTotal=0,skillPages=[],skillQuery={q:'',offset:0,limit:200},skillSearchTimer,skillRequest=0;
let skillSuggestionRows=[],skillSuggestionIndex=0,skillSuggestionRange=null,skillSuggestionQuery='',skillSuggestionRendered=-1,skillSuggestionDismissed='';
function el(tag,cls,text){const node=document.createElement(tag);if(cls)node.className=cls;if(text!==undefined)node.textContent=text;return node;}
// 弹窗（showModal）在浏览器顶层，普通元素会被它的遮罩盖住。提示以 popover 进入顶层；每次先收起再打开，才会排到当前弹窗之上。
function toast(text){
  const node=$('toast'),layered=typeof node.showPopover==='function';
  const lower=()=>{if(layered&&node.matches(':popover-open'))node.hidePopover();};
  clearTimeout(toast.timer);lower();
  node.textContent=t(text);node.hidden=false;
  if(layered){node.popover='manual';node.showPopover();}
  toast.timer=setTimeout(()=>{lower();node.hidden=true;},4200);
}
// 页面过期时重试同一地址无济于事，直接提示刷新，不附带「重新打开重试」的引导。
function lazyFailed(prefix,error){toast(error?.outdated?error.message:t(prefix)+error.message);}
async function api(path,body,signal){const options={signal,credentials:'same-origin',cache:'no-store',headers:{}};if(body!==undefined){options.method='POST';options.headers={'Content-Type':'application/json','X-CSRF-Token':csrf};options.body=JSON.stringify(body);}const response=await BridgeConnection.request(hostUrl(path),options);const data=await response.json().catch(()=>({}));if(!response.ok){if(response.status===401)showLogin();throw Object.assign(Error(data.error||t('请求失败')),{loginStatus:data.loginStatus,code:data.code,status:response.status,body:data});}if((data.status==='accepted'||data.status==='queued')&&data.inputId&&data.teamId&&data.associationStatus)globalThis.BridgeTeamCanvas?.accepted(data);return data;}
async function uploadAttachment(key,id,file,folder){const separator=key.indexOf('|'),host=key.slice(0,separator),thread=key.slice(separator+1);const response=await BridgeConnection.request(sessionUrl(thread,'uploads',host)+'&id='+encodeURIComponent(id)+'&name='+encodeURIComponent(folder?.name||file.name)+(folder?'&path='+encodeURIComponent(folder.path):''),{method:'POST',credentials:'same-origin',headers:{'Content-Type':'application/octet-stream','X-CSRF-Token':csrf},body:file});const result=await response.json();if(!response.ok){if(response.status===401)showLogin();const error=Error(result.error||t('附件上传失败，请重试'));error.retryable=response.status>=500||response.status===429;throw error;}return result;}
async function uploadAttachmentWithRetry(key,id,file,folder){let last;for(let attempt=0;attempt<3;attempt++){try{return await uploadAttachment(key,id,file,folder);}catch(error){last=error;if(error.name==='AbortError'||error.retryable===false||attempt===2)throw error;await new Promise(resolve=>setTimeout(resolve,400*(attempt+1)));}}if(last instanceof TypeError)last.message=t('附件上传中断，请重试');throw last;}
const attachments=new ChatAttachments({root:$('attachment-list'),button:$('attach-button'),input:$('attachment-input'),paste:$('message'),drop:$('chat'),preview:(key,id)=>{const at=key.indexOf('|'),host=key.slice(0,at),thread=key.slice(at+1);return BridgeConnection.url(hostUrl(sessionUrl(thread,'uploads/'+encodeURIComponent(id)+'/preview',host)));},onChange:()=>{if(currentId)syncSendButton();},thumbnail:async(key,id,file)=>{
  const separator=key.indexOf('|'),host=key.slice(0,separator),thread=key.slice(separator+1);
  const image=await attachments.thumbnailBlob(file);
  const response=await BridgeConnection.request(sessionUrl(thread,'uploads/'+encodeURIComponent(id)+'/thumb',host)+'&width='+image.width+'&height='+image.height,{method:'POST',credentials:'same-origin',headers:{'Content-Type':image.mime,'X-CSRF-Token':csrf},body:image.data});
  const result=await response.json();if(!response.ok){if(response.status===401)showLogin();throw Error(result.error||t('缩略图生成失败'));}return result;
},upload:uploadAttachmentWithRetry,store:(()=>{try{return localStorage;}catch{return null;}})(),available:async(key,ids)=>{
  const at=key.indexOf('|'),result=await api(sessionUrl(key.slice(at+1),'uploads',key.slice(0,at))+'&ids='+ids.map(encodeURIComponent).join(','));
  return result.uploads.map(row=>row.id);
},adopt:async(from,to,ids)=>{
  const at=to.indexOf('|'),result=await api(sessionUrl(to.slice(at+1),'adopt-uploads',to.slice(0,at)),{from:from.slice(from.indexOf('|')+1),ids});
  return result.uploads.map(row=>row.id);
}});
function visibleChat(){return currentId&&state&&!state.loadingHistory&&!document.hidden&&!$('app').hidden&&$('app').classList.contains('chat-open')?chatKey():null;}
function acknowledgeVisibleActivity(){
  const key=visibleChat();if(!key)return;
  const visit=openChatRequest,pending=sessionActivity.read(key);
  if(visit!==activityReadVisit||pending){
    activityReadVisit=visit;
    // 直接打开或列表尚未轮询时，本地没有角标，仍要确认网关持久化的未查看状态。
    api(sessionUrl(currentId,'read',currentHost),{}).catch(()=>{if(activityReadVisit===visit)activityReadVisit=-1;});
  }
  renderActivity();
}
// 只有真正的会话行带 data-id；项目团队入口复用 .session 外壳但没有自己的聊天，
// chatKey() 会把它的空 id 兜底成当前打开的会话，于是把「运行中」标到团队卡上。
function renderActivity(){for(const button of document.querySelectorAll('.session[data-id]')){
  button.querySelector('.session-activity-label')?.remove();button.querySelector('.session-indicator')?.remove();const indicator=sessionActivity.indicator(chatKey(button.dataset.id,button.dataset.host));
  if(indicator){const dot=el('span','session-indicator '+indicator.kind);dot.title=t(indicator.label);dot.setAttribute('aria-hidden','true');const label=el('span','session-activity-label',t(indicator.label));button.querySelector('strong').prepend(label,dot);}
}}
const pendingInbox=BridgePendingInbox.create({
  button:$('pending-inbox-button'),badge:$('pending-inbox-count'),dialog:$('pending-inbox-dialog'),
  list:$('pending-inbox-items'),status:$('pending-inbox-status'),retry:$('pending-inbox-retry'),
  refresh:refreshActivity,open:openPendingInboxRow,empty:()=>toast('没有待处理的请求')
});
async function openPendingInboxRow(row){
  $('pending-inbox-dialog').close();
  if(row.runId){
    await openTeamRun(row.teamId,row.runId,false,'',row);
    return;
  }
  if(await openChat(row.sessionId,row.host)&&state){
    if(!BridgePendingInbox.reveal($('approvals'),'request',row.requestId)){
      toast('该请求已处理或撤回');
      refreshActivity();
    }
  }
}
async function refreshActivity(){
  // 后台标签页默认省流；本设备系统通知开启时仍需轮询才能发现待确认与完成。
  if(activityBusy||$('app').hidden||(document.hidden&&!window.localNotify?.enabled))return;activityBusy=true;
  const hosts={};for(const row of listRows)(hosts[row.host]??=[]).push(row.id);
  try{const result=await api('/api/activity',{hosts,visible:visibleChat(),includePendingInbox:true});
    if(!$('app').hidden){
      pendingInbox.received(result.pendingInbox);
      // 定时发现的列表版本变化（Agent 侧新开、重命名或删除会话）时自动重载列表；
      // 首次见到的版本只记录基线，不触发重载。空列表也继续轮询，好让第一个
      // 网页之外创建的会话被发现。
      if(result.listRevision!=null){
        if(listRevision===null)listRevision=result.listRevision;
        else if(result.listRevision!==listRevision){listRevision=result.listRevision;loadList(true).catch(e=>toast(e.message));}
      }
      sessionActivity.update(result.sessions,visibleChat());for(const row of result.sessions)if(row.recency)bumpRecency(row.id,row.host,row.recency);renderActivity();
      for(const event of sessionActivity.localNotifications(result.sessions,visibleChat(),document.hidden)){
        const chat=listRows.find(row=>row.id===event.id&&row.host===event.host);
        window.localNotify?.notify({key:event.key,title:event.kind==='requests'?t('需要你的确认'):event.kind==='completed'?t('运行完毕'):t('运行已结束'),body:chat?.title||t('Mobile / Bridge'),host:event.host,id:event.id});
      }
    }
  }catch{pendingInbox.fail();}finally{activityBusy=false;}
}
setInterval(refreshActivity,5000);
window.addEventListener('focus',refreshActivity);
// 前台恢复三件套之一：回前台立即刷新当前会话与列表，不等下一个轮询周期
// 或退避重连。focus 与 visibilitychange 常成对触发，1 秒内只执行一次。
let foregroundWakeAt=0;
function wakeForeground(){
  if(document.hidden)return;
  const now=Date.now();
  if(now-foregroundWakeAt<1000)return;
  foregroundWakeAt=now;
  refreshActivity();
  BridgeConnection.wake();
  BridgeTransport.wake?.();
  chatTimeline?.refill?.();
  window.BridgeOutbox?.flush(outboxChat());
  refreshUserSettings();
}
document.addEventListener('visibilitychange',()=>{if(!document.hidden)wakeForeground();});
// Cellular/Wi-Fi handoffs recover without a visibility change; the SSE can
// stay silently dead, so an online event must also wake the channel.
window.addEventListener('online',wakeForeground);
let loginStatus={attemptsRemaining:5,attemptLimit:5,blocked:false};
// 网络不通或网关没返回具体原因时，给出能照着做的提示，而不是“请求失败”。
function loginErrorText(error){return error instanceof TypeError||error?.message===t('请求失败')?t('无法连接电脑网关，请检查网络或确认电脑端正在运行。'):t(error?.message||'请求失败');}
function renderLoginStatus(status=loginStatus){
  loginStatus=status||loginStatus;
  // 还没输错过时不提示次数，免得第一次打开就像在警告。
  const failed=loginStatus.attemptsRemaining<loginStatus.attemptLimit;
  $('login-attempts').textContent=loginStatus.blocked?t('此 IP 已被封禁，请在电脑网关 App 的“登录设备”中解除。'):failed?t('剩余尝试次数：')+loginStatus.attemptsRemaining+'/'+loginStatus.attemptLimit+t('；连续输错 5 次将封禁此 IP。'):'';
  $('login-button').disabled=loginStatus.blocked;
}
function showLogin(passwordless=false,status){pendingInbox.reset();rememberChatPosition();BridgeConnection.unauthenticated();if(typeof accountsPanel!=='undefined')accountsPanel?.clear();accountPanel?.clear();chatTimeline?.dispose();chatTimeline=null;if(typeof teamDashboardPage!=='undefined'&&teamDashboardPage)teamDashboardPage.hidden=true;if(typeof teamsPanel!=='undefined')teamsPanel?.stopPolling();document.querySelectorAll('dialog[open]').forEach(d=>d.close());$('app').hidden=true;$('login').hidden=false;$('credentials').hidden=passwordless;$('noauth').hidden=!passwordless;$('username').required=!passwordless;$('password').required=!passwordless;$('password').value='';$('remember-login').parentElement.hidden=passwordless;$('login-attempts').hidden=passwordless;renderLoginStatus(status);BridgeBootstrap?.ready();}
async function start(){
  const auth=await api('/api/auth');BridgeConnection.configure(auth);if(auth.instanceId){composerDrafts.configure(auth.instanceId);attachments.configure(auth.instanceId);}
  if(!auth.authenticated){showLogin(auth.passwordless,auth.loginStatus);return;}csrf=auth.csrf;BridgeConnection.authenticated(csrf);await enter();
}
async function enter(){
  $('login').hidden=true;$('app').hidden=false;BridgeBootstrap?.ready();accountsPanel?.refresh();refreshUserSettings();
  if(teamChat)try{const value=await teamRequest('/api/teams');teamChat.setTeams(value.teams||[]);renderTeamSidebarTeams(value.teams||[]);if(value.ledgerWarning)toast(value.ledgerWarning);}catch(error){toast(error.message);}
  try{const value=await api('/api/projects');projectDirectory=value.projects||[];hiddenProjectCwds=new Set(value.hiddenCwds||[]);}catch(error){toast(error.message);}
  const list=loadList(true).catch(e=>toast(e.message)),dashboardRoute=location.hash==='#teams',runRoute=typeof parseRunHash==='function'?parseRunHash():null,teamRoute=typeof parseTeamHash==='function'?parseTeamHash():null;
  if(dashboardRoute)openTeamDashboard({fromRoute:true});
  else if(runRoute)openTeamRun(runRoute.teamId,runRoute.runId,true);
  else if(teamRoute){const team=teamChat?.teamById(teamRoute.teamId);if(team)openTeamChat(team);else toast('团队不存在或已删除');}
  else{const [id,host='local']=location.hash.slice(1).split('~');if(/^[\w.-]{1,128}$/.test(id))await openChat(id,decodeURIComponent(host));}
  // 冷启动点击安卓系统通知：原生把目标会话暂存到页面登录之后再交付。
  const pending=consumeNativeChat();
  if(pending?.id)await openChat(pending.id,pending.host||'local');
  await list;
}
$('login-form').addEventListener('submit',async event=>{event.preventDefault();if(loginStatus.blocked)return;$('login-button').disabled=true;$('login-error').textContent='';try{const result=await api('/api/login',{username:$('username').value,password:$('password').value,remember:$('remember-login').checked});renderLoginStatus({attemptsRemaining:5,attemptLimit:5,blocked:false});csrf=result.csrf;BridgeConnection.authenticated(csrf);$('password').value='';await enter();}catch(error){$('login-error').textContent=loginErrorText(error);renderLoginStatus(error.loginStatus);}finally{$('login-button').disabled=loginStatus.blocked;}});
// 注销失败时不能静默当成成功：本地凭据已清但服务端会话可能仍然有效，必须在登录页明确告警。
$('logout').onclick=async()=>{const button=$('logout'),label=button.querySelector('span');if(button.disabled)return;const original=label.textContent;button.disabled=true;label.textContent=t('正在退出…');let logoutFailed=false;try{logoutFailed=await BridgeConnection.logout();}catch(error){logoutFailed=true;}csrf='';state=null;currentId=null;currentTeam=null;teamChat?.close();listRevision=null;applyFollowUps();$('messages').replaceChildren();$('approvals').replaceChildren();$('queued').replaceChildren();selectionQuote?.close();$('sessions').replaceChildren();$('message').value='';composerDrafts.clearAll();sessionStorage.clear();try{window.BridgePendingCommands.clear();}catch{}attachments.forget();localSends.clear();renderLocalSends();sessionActivity.clear();recentInteractions.clear();showLogin();button.disabled=false;label.textContent=original;if(logoutFailed)$('login-error').textContent=t('本地已退出，但服务端注销失败；请重新登录后再退出一次，或关闭浏览器清除会话。');};
function dateText(value){if(!value)return '';const date=new Date(value*1000),now=new Date();if(date.getFullYear()===now.getFullYear()&&date.getMonth()===now.getMonth()&&date.getDate()===now.getDate())return date.toLocaleTimeString(BridgeI18n.locale(),{hour:'2-digit',minute:'2-digit'});return date.toLocaleDateString(BridgeI18n.locale(),{month:'numeric',day:'numeric'});}
let listMode=localStorage.getItem('list-mode')==='project'?'project':'recent';
function renderListMode(){const label=listMode==='project'?'按项目':'最近交互';$('list-mode-label').textContent=t(label);$('list-mode-label').dataset.i18n=label;}
renderListMode();
$('list-mode').onclick=()=>{listMode=listMode==='recent'?'project':'recent';localStorage.setItem('list-mode',listMode);renderListMode();renderList();};
// 最近交互视图按最后对话时间分段折叠；一周内的分段默认展开，更早的默认收起。
const TIME_BUCKETS=[{days:1,label:'24 小时内',open:true},{days:3,label:'3 天内',open:true},{days:7,label:'一周内',open:true},{days:15,label:'15 天内',open:false},{days:30,label:'一月内',open:false},{days:90,label:'三月内',open:false},{days:Infinity,label:'更早',open:false}];
// 项目分组每组默认只显示最近 5 条，点一次“显示更多”追加 10 条，平衡屏幕空间与
// 查找效率；展开量只在内存里，列表轮询重渲染不回跳，刷新页面后回到默认。
const PROJECT_GROUP_PAGE=5,PROJECT_GROUP_STEP=10,projectGroupLimits=new Map();
// 待跟进标记以网关账本为准（null 表示网关不支持）。打开聊天、已读和新回合都不改它，
// 只有用户点旗标才清除，规则见 docs/specs/connections-clients-notifications.md §5.5。
let followUps=null,followUpChange=0;
function isFollowUp(chat){return !!followUps?.has(chatKey(chat.id,chat.host));}
function applyFollowUps(marks){
  followUps=Array.isArray(marks)?new Set(marks.map(mark=>chatKey(mark.id,mark.host))):null;
  syncFollowUpButton();
}
function syncFollowUpButton(id=currentId,host=currentHost){
  const button=$('follow-up-button'),marked=!!id&&isFollowUp({id,host});
  // 从 Run 打开的成员会话不在聊天列表里，没有可置顶的行。
  button.hidden=!followUps||!!chatRunSource(id,host);
  button.setAttribute('aria-pressed',String(marked));
  button.title=t(marked?'清除待跟进':'标记待跟进');
}
async function setFollowUp(id,host,marked,button){
  if(button.disabled)return;
  button.disabled=true;
  try{
    const result=await api(sessionUrl(id,'follow-up',host),{marked});
    // 列表版本只因这次操作前进一步时不必重载；正在加载或另有变化时留给活动轮询重载。
    if(!listLoading&&result.listRevision===listRevision+1)listRevision=result.listRevision;
    followUpChange++;applyFollowUps(result.followUps);
    listRows=listRows.filter(listRowVisible);renderList();
    // 从链接打开、不在已加载列表中的聊天，标记后要重载才有可置顶的行。
    if(marked&&!listRows.some(row=>row.id===id&&row.host===host))loadList(true).catch(error=>toast(error.message));
    toast(t(marked?'已置顶到「待跟进」，需手动清除':'已清除待跟进'));
  }catch(error){toast(error.message);}
  finally{button.disabled=false;}
}
// 已从列表移除的项目不再显示其会话，待跟进的除外。
function listRowVisible(row){return row.host!=='local'||!hiddenProjectCwds.has(chatProjectCwd(row))||isFollowUp(row);}
function defaultTeamLeadLabel(team,project){
  const lead=(team?.members||[]).find(member=>member.id===team.leadId);
  return lead?BridgeI18n.agentLabel(lead.agentKind):BridgeI18n.agentLabel(project.agent);
}
function renderDefaultTeam(project,team){
  // 主控会话已标记待跟进时由那一行代表团队，每份列表最多一行高亮。
  const selected=team&&currentTeam?.id===team.id&&!listRows.some(row=>row.host==='local'&&isFollowUp(row)&&teamChat?.teamForSession(row.id)?.id===team.id);
  const button=el('button','session default-team'+(selected?' selected':''));
  button.dataset.project=project.key;if(team)button.dataset.teamId=team.id;
  // 已建团队显示团队名，与团队聊天标题、团队侧栏一致；未建时才用通用占位名。
  const title=el('strong','',team?.name||t('项目团队'));
  title.append(' ',el('span','team-inline-badge',t('默认')));
  const meta=el('small');
  meta.append(el('span','session-project',project.name+' · '+t('主控 ')+defaultTeamLeadLabel(team,project)));
  meta.append(el('time','',team?'':t('待创建')));
  button.append(title,meta);
  button.onclick=()=>(team?openTeamChat(team):openDefaultTeam(project)).catch(error=>toast(error.message));
  return button;
}
async function openDefaultTeam(project){
  let team=teamChat?.teamForProject(project);
  if(!team){
    const leadAgent=await new TeamLeadPicker({request:teamRequest}).open(project);
    if(!leadAgent)return;
    team=await teamRequest('/api/projects/'+encodeURIComponent(project.key)+'/team',{method:'PUT',body:{leadAgent}});
    const teams=(teamChat?.teams||[]).filter(row=>row.id!==team.id);teams.push(team);teamChat?.setTeams(teams);
  }
  openTeamChat(team);
}
async function hideProject(project){
  await teamRequest('/api/projects/'+encodeURIComponent(project.key)+'?cwd='+encodeURIComponent(project.cwd),{method:'DELETE'});
  const cwd=projectCwdKey(project);
  hiddenProjectCwds.add(cwd);
  saveNewChatPins(newChatPins().filter(pin=>projectCwdKey(pin)!==cwd));
  newChatProjects=newChatProjects.filter(item=>projectCwdKey(item)!==cwd);
  projectDirectory=projectDirectory.filter(item=>projectCwdKey(item)!==cwd);
  listRows=listRows.filter(listRowVisible);
}
async function removeProjectGroup(project,button,groupKey){
  if(!window.confirm(t('将从聊天列表和新建聊天项目列表移除，不删除磁盘目录、历史会话或团队。确定移除？')))return;
  button.disabled=true;
  try{
    await hideProject(project);
    projectGroupLimits.delete(groupKey);renderList();toast(t('项目已从列表移除'));
  }catch(error){toast(error.message);}
  finally{button.disabled=false;}
}
function chatProjectCwd(chat){return projectCwdKey({cwd:chat.cwd||chat.projectKey.slice(chat.projectKey.indexOf('|')+1)});}
function projectTeamEntries(){
  const entries=new Map();
  for(const chat of listRows){
    if(chat.host!=='local')continue;
    const groupKey=chat.groupKey||chat.projectKey;
    const groupCwd=chat.groupCwd??chat.cwd??chat.projectKey.slice(chat.projectKey.indexOf('|')+1);
    const cwd=groupCwd?projectCwdKey({cwd:groupCwd}):'';
    if(cwd&&hiddenProjectCwds.has(cwd))continue;
    const project=projectDirectory.find(row=>(!row.host||row.host==='local')&&
      ((chat.groupCwd===undefined&&row.key===chat.projectKey)||(cwd&&projectCwdKey(row)===cwd)));
    const team=teamChat?.teamForProject(project||{key:chat.projectKey,cwd});
    if(!project&&!team?.defaultForProject)continue;
    if(!entries.has(groupKey)||(!entries.get(groupKey).team&&team)){
      entries.set(groupKey,{project:project||{key:team.project,name:chat.groupName||chat.projectName},team});
    }
  }
  return entries;
}
// 详情里的正式标题优先于列表接口从首条消息提取的兜底；列表刷新后也用
// 当前已加载标题校正，避免轮询把可读标题重新覆盖成终端输出等内容。
function syncCurrentListTitle(view){
  if(!view||view.loadingHistory||typeof view.title!=='string'||!view.title.trim())return false;
  const row=listRows.find(row=>row.id===currentId&&row.host===currentHost);
  if(!row||row.title===view.title)return false;
  row.title=view.title;return true;
}
function renderSession(chat,team,showProject){
  const button=el('button','session'+(chat.id===currentId&&chat.host===currentHost?' selected':''));
  button.dataset.id=chat.id;button.dataset.host=chat.host;
  const title=el('strong','',team?team.name:chat.title);
  if(team)title.append(' ',el('span','team-inline-badge',t('团队')));
  button.append(title);
  const meta=el('small');
  const agentTag=BridgeI18n.agentTag(chat.agent,chat.agentLabel);
  if(agentTag)meta.append(el('em','agent-badge',agentTag));
  if(showProject)meta.append(el('span','session-project',chat.projectName+' · '+(chat.host==='local'?t('此电脑'):chat.hostLabel)));
  meta.append(el('time','',dateText(chat.recency/1000)));
  button.append(meta);button.onclick=()=>openChat(chat.id,chat.host).catch(e=>toast(e.message));
  return button;
}
function renderFollowUps(){
  const rows=listRows.filter(isFollowUp);
  if(!rows.length)return;
  const details=el('details','project-group follow-up-group');
  details.open=localStorage.getItem('tgroup:follow-up')!=='closed';
  details.append(el('summary','',t('待跟进')+' · '+rows.length));
  details.ontoggle=()=>localStorage.setItem('tgroup:follow-up',details.open?'open':'closed');
  for(const chat of rows){
    const row=el('div','follow-up-row'),clear=el('button','icon-button follow-up-button');
    clear.type='button';clear.title=t('清除待跟进');clear.setAttribute('aria-label',t('清除待跟进'));clear.setAttribute('aria-pressed','true');
    clear.append(BridgeIcons.flag());
    clear.onclick=()=>setFollowUp(chat.id,chat.host,false,clear);
    row.append(renderSession(chat,chat.host==='local'?teamChat?.teamForSession(chat.id):null,true),clear);
    details.append(row);
  }
  $('sessions').append(details);
}
function renderList(){
  syncCurrentListTitle(state);
  const grouped=listMode==='project';
  $('sessions').replaceChildren();
  renderFollowUps();
  const groups=new Map(), totals=new Map(), shown=new Map();
  const archived=$('archived').checked;
  const teamEntries=grouped&&!archived?projectTeamEntries():new Map();
  const now=Date.now();
  for(const chat of listRows){
    // 待跟进的会话已在顶部分组；按项目查看时仍由它带出项目组头和默认团队行。
    const followUp=isFollowUp(chat);
    if(followUp&&(!grouped||(chat.host==='local'&&hiddenProjectCwds.has(chatProjectCwd(chat)))))continue;
    const team=chat.host==='local'?teamChat?.teamForSession(chat.id):null;
    let parent=$('sessions');
    if(grouped){
      // 分组身份用后端 groupKey：Codex 桌面项目与其根目录下其他 Agent 的
      // 会话合为一个组；旧数据没有 groupKey 时退回 projectKey。
      const groupKey=chat.groupKey||chat.projectKey, groupName=chat.groupName||chat.projectName;
      const entry=teamEntries.get(groupKey);
      const cwd=chat.cwd||chat.projectKey.slice(chat.projectKey.indexOf('|')+1);
      const removable=chat.host==='local'&&cwd
        ?projectDirectory.find(row=>(!row.host||row.host==='local')&&(row.key===chat.projectKey||row.cwd===cwd))||{key:chat.projectKey,cwd}
        :null;
      if(!groups.has(groupKey)){
        const details=el('details','project-group');
        details.open=localStorage.getItem('group:'+groupKey)!=='closed';
        // 组头“＋”以组内最近会话预选项目打开新建聊天，省去在对话框里重新挑项目。
        const summary=el('summary');
        summary.append(el('span','group-name',groupName+' · '+(chat.host==='local'?t('此电脑'):chat.hostLabel)));
        if(removable&&!archived){
          const remove=el('button','group-action group-remove');
          remove.type='button';remove.title=t('从列表移除项目');remove.setAttribute('aria-label',t('从列表移除项目'));
          remove.append(BridgeIcons.close());
          remove.onclick=event=>{event.preventDefault();event.stopPropagation();return removeProjectGroup(removable,remove,groupKey);};
          summary.append(remove);
        }
        const add=el('button','group-action group-add');
        add.type='button';add.title=t('在此项目新建聊天');add.setAttribute('aria-label',t('在此项目新建聊天'));
        add.append(BridgeIcons.plus());
        add.onclick=event=>{event.preventDefault();event.stopPropagation();openNewChat(chat);};
        if(!archived)summary.append(add);
        details.append(summary);
        details.ontoggle=()=>localStorage.setItem('group:'+groupKey,details.open?'open':'closed');
        if(entry)details.append(renderDefaultTeam(entry.project,entry.team));
        groups.set(groupKey,details);$('sessions').append(details);
      }
      parent=groups.get(groupKey);
      if(followUp||(team&&entry?.team?.id===team.id))continue;
      totals.set(groupKey,(totals.get(groupKey)||0)+1);
      if((shown.get(groupKey)||0)>=(projectGroupLimits.get(groupKey)||PROJECT_GROUP_PAGE))continue;
      shown.set(groupKey,(shown.get(groupKey)||0)+1);
    }else{
      const days=(now-(chat.recency||0))/864e5;
      const bucket=TIME_BUCKETS.find(b=>days<=b.days)||TIME_BUCKETS[TIME_BUCKETS.length-1];
      if(!groups.has(bucket)){
        const details=el('details','project-group');
        const stored=localStorage.getItem('tgroup:'+bucket.label);
        details.open=stored===null?bucket.open:stored==='open';
        details.append(el('summary','',t(bucket.label)));
        details.ontoggle=()=>localStorage.setItem('tgroup:'+bucket.label,details.open?'open':'closed');
        groups.set(bucket,details);$('sessions').append(details);
      }
      parent=groups.get(bucket);
    }
    // 按项目分组时组头已写明项目与主机，行内只留 Agent 与时间，标题更好扫。
    parent.append(renderSession(chat,team,!grouped));
  }
  if(grouped)for(const [key,details] of groups){
    const hidden=(totals.get(key)||0)-(shown.get(key)||0),expanded=projectGroupLimits.has(key);
    if(hidden<=0&&!expanded)continue;
    const controls=el('div','group-pagination');
    if(hidden>0){
      const more=el('button','group-more',t('显示更多')+' · '+hidden);
      more.type='button';
      more.onclick=()=>{projectGroupLimits.set(key,(projectGroupLimits.get(key)||PROJECT_GROUP_PAGE)+PROJECT_GROUP_STEP);renderList();};
      controls.append(more);
    }
    if(expanded){
      const less=el('button','group-more',t('收起'));
      less.type='button';
      less.onclick=()=>{projectGroupLimits.delete(key);renderList();};
      controls.append(less);
    }
    details.append(controls);
  }
  if(!listRows.length){
    // 空列表要说清原因并给出下一步：搜索无结果和「电脑上还没有聊天」是两件事。
    const empty=el('div','list-empty');
    if(listQuery){
      empty.append(el('strong','',t('没有匹配的聊天')),el('p','',t('换个关键词，或清除搜索查看全部聊天。')));
      const clear=el('button','plain',t('清除搜索'));clear.type='button';
      clear.onclick=()=>{$('search').value='';loadList(true).catch(e=>toast(e.message));};
      empty.append(clear);
    }else if(archived){
      empty.append(el('strong','',t('还没有已归档的聊天')),el('p','',t('在本机 Codex 的聊天详情中可以归档聊天。')));
    }else{
      empty.append(el('strong','',t('还没有聊天')),el('p','',t('在电脑上的 Agent 里开始一条聊天，或点右上角「＋ 新建」。')));
      const fresh=el('button','plain',t('＋ 新建聊天'));fresh.type='button';
      fresh.onclick=()=>$('new-chat').click();
      empty.append(fresh);
    }
    $('sessions').append(empty);
  }
  renderActivity();
}
async function loadList(reset=false){
  if(listLoading&&!reset)return;
  const generation=++listGeneration;
  listLoading=true;
  if(reset){listOffset=0;listRows=[];listHasMore=false;}
  listQuery=$('search').value;
  const marksAt=followUpChange;
  try{
    const result=await api('/api/sessions?q='+encodeURIComponent(listQuery)+'&offset='+listOffset+'&archived='+$('archived').checked);
    if(generation!==listGeneration)return;
    const rows=new Map(listRows.map(row=>[chatKey(row.id,row.host),row]));
    if(Array.isArray(result.hiddenCwds))hiddenProjectCwds=new Set(result.hiddenCwds);
    // 请求途中用户改过标记时，这份响应里的标记可能是旧的，保留刚保存的结果。
    if(marksAt===followUpChange)applyFollowUps(result.followUps);
    // followUpSessions 是第一页之外的待跟进会话，不计入分页偏移。
    for(const row of [...result.sessions,...(result.followUpSessions||[])]){
      if(!listRowVisible(row))continue;
      const key=chatKey(row.id,row.host);row.recency=Math.max(row.recency,recentInteractions.get(key)||0);rows.set(key,row);
    }
    listRows=[...rows.values()];listRows.sort((a,b)=>b.recency-a.recency);
    listOffset+=result.sessions.length;listHasMore=result.sessions.length===100;
    $('host-errors').textContent=(result.unavailableHosts||[]).map(h=>h.label+'：'+h.error).join('\n');
    $('host-errors').hidden=!(result.unavailableHosts||[]).length;renderList();refreshActivity();
  }finally{if(generation===listGeneration)listLoading=false;}
  if(generation===listGeneration)loadListOnScroll();
}
function loadListOnScroll(){
  const list=$('sessions');
  if(listHasMore&&!listLoading&&list.scrollHeight-list.clientHeight-list.scrollTop<240)loadList().catch(e=>toast(e.message));
}
$('sessions').onscroll=loadListOnScroll;
$('search').oninput=()=>{clearTimeout(loadList.timer);loadList.timer=setTimeout(()=>loadList(true).catch(e=>toast(e.message)),300);};$('refresh').onclick=()=>loadList(true).then(()=>toast(t('会话列表已刷新'))).catch(e=>toast(e.message));
$('archived').onchange=()=>loadList(true).catch(e=>toast(e.message));
let newChatProjects=[],newChatAgents=[],hiddenProjectCwds=new Set(),creatingChat=false,approvalBusy=0,newChatCLISupported=false;
function projectCwdKey(project){return String(project?.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'')||'/';}
function projectLabel(project){const kind=project.agent||(project.key||'').split(':')[0];const tag=BridgeI18n.agentTag(kind);return (tag?tag+' · ':'')+project.name+' · '+(project.host==='local'?t('此电脑'):project.hostLabel);}
function dirLabel(project){const base=(project.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'').split('/').pop()||project.name;return base+' · '+(project.host==='local'?t('此电脑'):project.hostLabel);}
function chatProjectLabel(view){
  const row=listRows.find(item=>item.id===currentId&&item.host===currentHost),base=view.projectName||row?.projectName||(view.cwd||'').replace(/\\/g,'/').replace(/\/+$/,'').split('/').pop()||t('电脑上的聊天');
  // 会话还没加载出来（占位视图不带 host）时按当前打开的 host 判断，别把本机聊天标成 SSH 主机。
  const host=view.host||currentHost;
  return base+' · '+(host==='local'?t('此电脑'):view.hostLabel||t('SSH 主机'));
}
// 标题栏副标题统一为“项目 · 主机 · Agent”；Codex 加载完成后由 renderExecutionState 换成执行方。
function chatContextLabel(view){const tag=BridgeI18n.agentTag(view.agent,view.agentLabel);return chatProjectLabel(view)+(tag?' · '+tag:'');}
// 置顶项目存在 localStorage（按 host+cwd 识别，上限 20 个），渲染时排在最前并带 ★。
function newChatPins(){try{const pins=JSON.parse(localStorage.getItem('new-chat-pins')||'[]');return Array.isArray(pins)?pins:[];}catch{return[];}}
function saveNewChatPins(pins){localStorage.setItem('new-chat-pins',JSON.stringify(pins.slice(0,20)));}
function projectPinned(project){return newChatPins().some(pin=>pin.cwd===project.cwd&&pin.host===project.host);}
function newChatOptionLabel(project){return newChatAgents.length>1?dirLabel(project):projectLabel(project);}
const newChatCustomKey='__custom__';
function newChatCustomSelected(){return $('new-chat-project').value===newChatCustomKey;}
function renderNewChatProjects(){
  const select=$('new-chat-project'),previous=select.value,filter=$('new-chat-filter').value.trim().toLowerCase();
  select.replaceChildren();
  const pinned=[],rest=[];
  for(const project of newChatProjects){
    if(hiddenProjectCwds.has(projectCwdKey(project)))continue;
    if(filter&&!(newChatOptionLabel(project)+' '+(project.cwd||'')).toLowerCase().includes(filter))continue;
    (projectPinned(project)?pinned:rest).push(project);
  }
  for(const project of pinned)select.append(new Option('★ '+newChatOptionLabel(project),project.key));
  for(const project of rest)select.append(new Option(newChatOptionLabel(project),project.key));
  select.append(new Option(t('自定义项目目录…'),newChatCustomKey));
  if([...select.options].some(o=>o.value===previous))select.value=previous;
  $('new-chat-project').onchange();
}
function updateNewChatPin(){
  const custom=newChatCustomSelected(),project=newChatProjects.find(p=>p.key===$('new-chat-project').value);
  const pinned=!!project&&projectPinned(project);
  $('new-chat-pin').hidden=custom;
  $('new-chat-remove').hidden=custom||!project;
  $('new-chat-pin').classList.toggle('active',pinned);
  $('new-chat-pin').title=t(pinned?'取消置顶此项目':'置顶此项目');
}
$('new-chat-filter').oninput=renderNewChatProjects;
$('new-chat-pin').onclick=()=>{
  const project=newChatProjects.find(p=>p.key===$('new-chat-project').value);if(!project)return;
  let pins=newChatPins();
  if(projectPinned(project))pins=pins.filter(pin=>!(pin.cwd===project.cwd&&pin.host===project.host));
  else pins.unshift({key:project.key,cwd:project.cwd,name:project.name,host:project.host,hostLabel:project.hostLabel,agent:project.agent});
  saveNewChatPins(pins);renderNewChatProjects();
};
$('new-chat-remove').onclick=async()=>{
  const project=newChatProjects.find(p=>p.key===$('new-chat-project').value);if(!project)return;
  if(!window.confirm(t('将从聊天列表和新建聊天项目列表移除，不删除磁盘目录、历史会话或团队。确定移除？')))return;
  const button=$('new-chat-remove');button.disabled=true;
  try{
    await hideProject(project);
    renderNewChatProjects();$('new-chat-project').onchange();renderList();toast(t('项目已从列表移除'));
  }catch(error){toast(error.message);}
  finally{button.disabled=false;}
};
function updateNewChatDesc(){
  const kind=(newChatAgents.length>1?$('new-chat-agent').value:newChatAgents[0]?.kind)||'codex',runtimeRow=$('new-chat-execution-row');
  if(runtimeRow)runtimeRow.hidden=!newChatCLISupported||kind!=='codex';
  $('new-chat-desc').textContent=t(kind!=='codex'?'选择已保存项目或输入自定义目录来创建空聊天，之后可在手机发送消息。网关会直接启动该 Agent 的会话。':newChatCLISupported?'默认由网关 Codex CLI 执行；也可选择在桌面 Codex App 中打开。发送消息后开始任务。':'创建空聊天后会在桌面 Codex App 中打开。发送消息后开始任务。');
}
$('new-chat-title').value=t('新聊天');
$('new-chat-title').oninput=()=>{$('new-chat-title').dataset.edited='true';};
$('new-chat').onclick=()=>openNewChat();
$('welcome-new-chat').onclick=()=>openNewChat();
// preferred 是项目分组头“＋”传入的组内最近会话行：优先于当前打开的聊天，
// 用于预选项目（cwd 匹配）与 Agent。
async function openNewChat(preferred){
  $('new-chat-error').textContent='';$('new-chat-submit').disabled=true;
  $('new-chat-worktree-row').hidden=true;$('new-chat-worktree-base-row').hidden=true;
  $('new-chat-project').replaceChildren();$('new-chat-path').textContent=t('正在读取电脑项目…');
  $('new-chat-dialog').showModal();
  try{
    const data=await api('/api/projects');
    hiddenProjectCwds=new Set(data.hiddenCwds||[]);
    newChatProjects=(data.projects||[]).filter(project=>!hiddenProjectCwds.has(projectCwdKey(project)));newChatAgents=(data.agents||[]).filter(a=>a&&a.kind);newChatCLISupported=data.codexCLISupported===true;
    const multi=newChatAgents.length>1;
    $('new-chat-agent-row').hidden=!multi;
    const executionRow=$('new-chat-execution-row');if(executionRow)executionRow.hidden=!newChatCLISupported||!(newChatAgents.length===0||newChatAgents.some(a=>a.kind==='codex'));
    if($('new-chat-execution'))$('new-chat-execution').value=newChatCLISupported?'cli':'desktop';
    const agentSelect=$('new-chat-agent');agentSelect.replaceChildren();
    if(multi)for(const agent of newChatAgents)agentSelect.append(new Option(agent.label,agent.kind));
    // 多 Agent 时项目按目录去重：同目录跨 Agent 只显示一条，Agent 由上级选择器表达。
    const options=[],seen=new Set();
    for(const project of newChatProjects){
      if(multi){const key=project.host+'|'+projectCwdKey(project);if(seen.has(key))continue;seen.add(key);}
      options.push(project);
    }
    const ref=preferred||listRows.find(row=>row.id===currentId&&row.host===currentHost);
    // projectKey 是列表分组标识。只有 /api/projects 返回的 key 能用于新建。
    // 过期的本机置顶目录也走路径校验，不能把 SSH 路径当作本机路径。
    for(const pin of newChatPins().reverse()){
      if(pin?.cwd&&pin.host==='local'&&!options.some(p=>p.cwd===pin.cwd&&p.host===pin.host))
        options.unshift({...pin,key:'path:'+pin.cwd,byPath:true});
    }
    const visibleOptions=options.filter(project=>!hiddenProjectCwds.has(projectCwdKey(project)));
    newChatProjects=visibleOptions;
    $('new-chat-filter').value='';renderNewChatProjects();
    if(multi){
      if(newChatAgents.some(a=>a.kind===ref?.agent))agentSelect.value=ref.agent;
      else if(newChatAgents.some(a=>a.kind==='codex'))agentSelect.value='codex';
    }
    const cwd=ref?.groupCwd||ref?.cwd,host=ref?.host||'local';
    const selected=cwd&&visibleOptions.find(p=>p.host===host&&projectCwdKey(p)===projectCwdKey({cwd}));
    if(selected)$('new-chat-project').value=selected.key;
    else if(cwd&&host==='local'&&!hiddenProjectCwds.has(projectCwdKey({cwd}))){
      $('new-chat-project').value=newChatCustomKey;
      $('new-chat-custom-path').value=cwd;
    }else if(cwd&&host!=='local'){
      $('new-chat-project').value='';
      $('new-chat-error').textContent=t('SSH 项目暂不支持新建聊天，请选择本机项目');
    }
    $('new-chat-worktree').checked=worktreeDefault.enabled;
    $('new-chat-worktree-base').value=worktreeDefault.base;
    $('new-chat-project').onchange();updateNewChatDesc();
    $('new-chat-submit').disabled=false;
  }catch(e){$('new-chat-error').textContent=t(e.message);$('new-chat-path').textContent='';}
};
// 新建聊天里的 worktree 选择是「记住上次的选择」：随网关保存，下次打开（任何设备）按它预选。
let worktreeDefault={enabled:false,base:'fresh'};
// 改动即写回网关。写回逐次排队，后改的不会被先改的覆盖。
let worktreeWrites=Promise.resolve();
function rememberWorktree(){
  // 取当下这一次的选择：排队中的写回各发各的值，不受后一次改动影响。
  const choice={enabled:$('new-chat-worktree').checked,base:$('new-chat-worktree-base').value};
  worktreeDefault=choice;
  worktreeWrites=worktreeWrites.then(()=>api('/api/user-settings',{newChatWorktree:choice})).catch(error=>toast(t('worktree 默认未能保存：')+t(error.message)));
}
function updateWorktreeRow(){
  const project=newChatProjects.find(p=>p.key===$('new-chat-project').value);
  const local=newChatCustomSelected()||!!project&&project.host==='local';
  const row=$('new-chat-worktree-row'),checkbox=$('new-chat-worktree');
  if(!local)checkbox.checked=false;
  else if(row.hidden){
    // 切回本机项目时恢复预选，不让经过 SSH 项目成为一次「取消勾选」。
    checkbox.checked=worktreeDefault.enabled;
    $('new-chat-worktree-base').value=worktreeDefault.base;
  }
  row.hidden=!local;
  $('new-chat-worktree-base-row').hidden=!local||!checkbox.checked;
}
$('new-chat-project').onchange=()=>{
  const custom=newChatCustomSelected();
  $('new-chat-custom-row').hidden=!custom;
  $('new-chat-filter-row').hidden=custom;
  $('new-chat-filter').disabled=custom;
  $('new-chat-path').hidden=custom;
  $('new-chat-path').textContent=custom?'':(newChatProjects.find(p=>p.key===$('new-chat-project').value)?.cwd||'');
  updateWorktreeRow();updateNewChatPin();
};
$('new-chat-worktree').onchange=()=>{rememberWorktree();updateWorktreeRow();};
$('new-chat-worktree-base').onchange=rememberWorktree;
$('new-chat-agent').onchange=updateNewChatDesc;
$('new-chat-dialog').addEventListener('cancel',event=>{if(creatingChat)event.preventDefault();});
$('new-chat-form').onsubmit=async event=>{
  event.preventDefault();if(creatingChat)return;
  const selected=newChatProjects.find(p=>p.key===$('new-chat-project').value);
  const custom=newChatCustomSelected()||selected?.byPath,cwd=selected?.byPath?selected.cwd:custom?$('new-chat-custom-path').value.trim():'';
  const project=custom?cwd:$('new-chat-project').value,title=$('new-chat-title').value.trim(),agent=newChatAgents.length>1?$('new-chat-agent').value:null,execution=$('new-chat-execution-row')&&!$('new-chat-execution-row').hidden?$('new-chat-execution').value:null;
  const worktree=$('new-chat-worktree').checked&&!$('new-chat-worktree-row').hidden?{base:$('new-chat-worktree-base').value}:null;
  if(!project||!title){$('new-chat-error').textContent=t(custom?'请输入项目目录和聊天名称。':'请选择项目并填写聊天名称。');return;}
  if(custom&&!/^(?:\/|[A-Za-z]:[\\/]|\\\\)/.test(cwd)){$('new-chat-error').textContent=t('请输入电脑上已存在的目录绝对路径。');return;}
  let attempt;
  try{attempt=JSON.parse(sessionStorage.getItem('new-chat-attempt')||'null');}catch{}
  // 旧版请求没有执行方字段。重试默认选项时保留原请求，让网关返回已有的聊天。
  const executionMatches=(attempt?.execution??null)===execution||(!attempt?.execution&&execution==='cli');
  if(!attempt||attempt.project!==project||(attempt.cwd||'')!==cwd||attempt.title!==title||(attempt.agent??null)!==agent||!executionMatches||JSON.stringify(attempt.worktree||null)!==JSON.stringify(worktree))attempt={id:uuid(),project,title,...(custom?{cwd}:{}),...(agent?{agent}:{}),...(execution?{execution}:{}),...(worktree?{worktree}:{})};
  sessionStorage.setItem('new-chat-attempt',JSON.stringify(attempt));
  creatingChat=true;setLanguageBusy();$('new-chat-error').textContent='';$('new-chat-submit').textContent=t('正在创建…');
  $('new-chat-form').querySelectorAll('input,select,button').forEach(n=>n.disabled=true);
  document.querySelector('[data-close="new-chat-dialog"]').disabled=true;
  try{
    const result=await api('/api/sessions',attempt);
    sessionStorage.removeItem('new-chat-attempt');$('new-chat-dialog').close();
    $('search').value='';$('archived').checked=false;
    loadList(true).catch(e=>toast(e.message));toast(t(result.message));
    await openChat(result.id,result.host);
  }catch(e){
    // 网关已告知结果不确定：丢弃该请求标识，用户核对列表后再次提交即为新请求，
    // 不再永远命中同一个无法确认的占位。
    if(e.code==='creation_uncertain')sessionStorage.removeItem('new-chat-attempt');
    const hint=e.code==='creation_uncertain'?'；确认列表中没有这条聊天后，再次点击将重新创建。':'；若结果不确定，请先刷新列表检查，避免重复创建。';
    if($('new-chat-dialog').open)$('new-chat-error').textContent=t(e.message)+t(hint);
    else toast(t('聊天已创建，连接暂未完成：')+t(e.message));
  }finally{
    creatingChat=false;setLanguageBusy();$('new-chat-submit').textContent=t('创建并打开');
    $('new-chat-form').querySelectorAll('input,select,button').forEach(n=>n.disabled=false);
    document.querySelector('[data-close="new-chat-dialog"]').disabled=false;
  }
};
const messageActions=new MessageActions({request:api,openChat,refresh:()=>loadList(true).catch(e=>toast(e.message)),uuid,notify:toast,busy:value=>{approvalBusy+=value?1:-1;setLanguageBusy();}});
document.addEventListener('bridge-message-error',event=>toast(event.detail));
$('fork-source').onclick=()=>{const source=state?.forkedFrom;if(source){$('chat-details-dialog').close();openChat(source.id,source.host).catch(e=>toast(e.message));}};
/* 视图导航与历史栈。整个界面只有一份 HTML 文档，换屏只是切 #app.chat-open
   类名；若一律写 replaceState，WebView 的历史栈永远只有一条，安卓返回手势
   （webView.canGoBack）就会判成“没有可返回的页面”而直接退出 App，浏览器后退
   同样退不出聊天。因此从列表进详情压一条历史，详情内互跳（会话↔团队↔Run）
   仍只替换当前条目：返回一次必回列表，栈里也不会堆出中间层。 */
let detailPushed=false; // 当前详情条目是否由本次从列表压入；popstate 退回后清零
let teamDashboardPage=null,teamDashboardSummary=null,teamDashboardTitle=null;
let teamDashboardNavigation=false,teamDashboardPushed=false,teamRunReturnsBack=false;
// 只有窄屏（与 style.css 的 max-width:720px 同一断点）才是「列表 与 详情 互相
// 独占」的手机布局；桌面和平板是两栏并排，退回列表没有意义，仍沿用只替换
// hash 的老办法，避免浏览器后退把并排的聊天面板状态拆掉。
const compactLayout=()=>window.matchMedia('(max-width:720px)').matches;
function showDetailRoute(hash){
  if(teamDashboardNavigation){history.pushState(null,'',hash);detailPushed=true;teamDashboardNavigation=false;return;}
  // 只有“列表（hash 为空）→ 详情”这一次压栈；除此之外（详情内互跳、深链
  // 落 URL 后 enter() 补开）都替换当前条目，避免返回时多退一层。
  const routeState=location.hash===hash&&history.state?.chatRunOrigin?history.state:null;
  if(!compactLayout()||location.hash||detailPushed)history.replaceState(routeState,'',hash);
  else{history.pushState(null,'',hash);detailPushed=true;}
}
function invalidatePendingChatOpen(){openChatRequest++;}
function closeDetailView(){
  invalidatePendingChatOpen();rememberChatPosition();
  if(typeof teamRunScreen!=='undefined'&&teamRunScreen)teamRunScreen.close();
  $('team-run').hidden=true;openRunRoute='';
  $('app').classList.remove('chat-open','team-open');
  // 桌面端（无 chat-open 媒体查询）也走同一条退路：Run 页关闭后没有聊天面板
  // 可见时回欢迎页，避免主区留白。
  if($('chat').hidden)$('welcome').hidden=false;
  if(location.hash)history.replaceState(null,'',location.pathname+location.search);
  syncDocumentTitle();
  loadList(true).catch(error=>toast(error.message));
}
// 有本次压入的详情条目就交给历史栈退回，收尾统一在 popstate 里做；深链直接
// 落在详情页时栈里没有列表条目，退栈会退出页面，只能就地关面板。
function leaveDetail(){
  if(history.state?.chatRunOrigin){history.back();return;}
  if(detailPushed&&location.hash){history.back();return;}
  closeDetailView();
}
function chatRunSource(id,host){
  const source=history.state?.chatRunOrigin;
  return host==='local'&&source?.sessionId===id?source:null;
}
function syncChatRunSource(id,host){
  const source=chatRunSource(id,host);
  $('chat-run-origin').hidden=!source;
  $('chat-run-back').textContent=t(source?.returnTo==='canvas'?'返回画布':'返回 Run');
  $('chat-run-task').textContent=source?.taskId||'';
  syncFollowUpButton(id,host);
}
$('follow-up-button').onclick=event=>{if(currentId)setFollowUp(currentId,currentHost,!isFollowUp({id:currentId,host:currentHost}),event.currentTarget);};
$('chat-run-back').onclick=()=>{if(history.state?.chatRunOrigin)history.back();};
async function openRunConversation(sessionId,source){
  if(!source?.teamId||!source?.runId)return;
  history.pushState({chatRunOrigin:{...source,sessionId}},'','#'+sessionId+'~local');
  await openChat(sessionId,'local');
}
function composerFields(){
  return {text:$('message').value,selectionStart:$('message').selectionStart,selectionEnd:$('message').selectionEnd,workMode:$('work-mode').value,skills:[...selectedSkills].sort()};
}
function saveDraft(){
  // 归档视图没有工作模式和 Skill 控件，离开时不能用它的空值覆盖原草稿。
  if(!currentId||state?.archived)return null;
  return composerDrafts.save(currentId,currentHost,composerFields());
}
function loadComposerDraft(id,host){
  const key=chatKey(id,host),legacy=sessionStorage.getItem('draft:'+key);
  let draft=composerDrafts.load(id,host);
  if(!draft&&legacy){
    let skills=[];try{skills=JSON.parse(sessionStorage.getItem('skills:'+key)||'[]');}catch{}
    draft=composerDrafts.save(id,host,{text:legacy,selectionStart:legacy.length,selectionEnd:legacy.length,workMode:sessionStorage.getItem('work-mode:'+key)||'default',skills});
  }
  if(legacy!==null&&(draft||!legacy))sessionStorage.removeItem('draft:'+key);
  return draft;
}
function rememberChatPosition(){
  if(!currentId||!chatTimeline)return;
  const key=chatKey();chatReadPositions.delete(key);
  chatReadPositions.set(key,{anchor:chatTimeline.capture(),following:chatTimeline.following});
  if(chatReadPositions.size>16)chatReadPositions.delete(chatReadPositions.keys().next().value);
}
function setChatStatus(text,offline=false){
  const node=$('status');if(!node)return;
  const value=text?t(text):'';node.hidden=!value;node.title=value;node.classList.toggle('offline',offline);
  if(node.textContent!==value)node.textContent=value;
}
function syncChatStatus(view){
  if(view?.archived){setChatStatus('已归档');return;}
  // 标题栏只标需要留意的状态；连接情况由提示条与聊天详情说明，不挤占标题。
  // 落盘回合有开始、无结束（规格 3.1 第 7 条）不是连接状态，照常单独标出。
  const text=!view?'':view.requests?.length?'等待回应':view.status==='active'?'运行中':!view.connected&&view.recordedTurnOpen?'最近回合尚无结束记录':'';
  setChatStatus(text);
}
// 网关建过但从未发过消息的空聊天：Agent 没写转录，网关重启或空闲回收后既读不到
// 也无法恢复。移除这条失效记录，在同一 Agent、同一目录下重建，并把文字和附件草稿带过去。
let staleRecreating=null;
// 返回没能带过去的附件名。
function moveChatDraft(oldId,oldHost,newId,newHost){
  if(currentId===oldId&&currentHost===oldHost)saveDraft();
  if(loadComposerDraft(oldId,oldHost))composerDrafts.move(oldId,oldHost,newId,newHost);
  else{
    const oldKey='draft:'+chatKey(oldId,oldHost),legacy=sessionStorage.getItem(oldKey);
    if(legacy!==null)sessionStorage.setItem('draft:'+chatKey(newId,newHost),legacy);
    sessionStorage.removeItem(oldKey);
  }
  return attachments.move(chatKey(oldId,oldHost),chatKey(newId,newHost));
}
function recreateStaleChat(id,host,info){
  if(staleRecreating||currentId!==id||currentHost!==host)return staleRecreating;
  if(currentTeam&&host==='local'&&currentTeam.leadSessionId===id)return recoverStaleTeamLead(id,currentTeam);
  if(host!=='local'||currentTeam||!info?.agent||!info?.cwd)return null;
  staleRecreating=(async()=>{
    try{
      const result=await api('/api/sessions',{id:uuid(),agent:info.agent,cwd:info.cwd,title:info.title||t('新聊天')});
      // 附件存在旧聊天名下，接管之后才能移除旧聊天。
      const lost=await moveChatDraft(id,host,result.id,result.host||'local');
      await api(sessionUrl(id,'delete',host),{}).catch(()=>{});
      listRevision=null;loadList(true).catch(e=>toast(e.message));
      if(currentId===id&&currentHost===host)await openChat(result.id,result.host||'local');
      toast(lost.length?'原空聊天已失效，已重新创建；部分附件需重新添加':'原空聊天已失效，已重新创建');
    }catch(error){toast(error.message);}
    finally{staleRecreating=null;}
  })();
  return staleRecreating;
}
// 团队主控从未发过消息就失效（网关重启后 Agent 无转录可 load）：空会话没有
// 上下文可丢，由服务端换新并换绑，界面直接切到新主控，不再停在“正在连接”。
function recoverStaleTeamLead(id,team){
  staleRecreating=(async()=>{
    try{
      const result=await teamRequest('/api/teams/'+encodeURIComponent(team.id)+'/lead-context',{method:'POST',body:{id:uuid(),action:'recover',expectedSessionId:id,version:team.version}});
      const fresh=result.team||{...team,leadSessionId:result.sessionId};
      const lost=fresh.leadSessionId&&fresh.leadSessionId!==id?await moveChatDraft(id,'local',fresh.leadSessionId,'local'):[];
      const teams=(teamChat?.teams||[]).filter(row=>row.id!==fresh.id);teams.push(fresh);
      teamChat?.setTeams(teams);renderTeamSidebarTeams(teams);
      if(currentTeam?.id===team.id&&currentId===id)await openTeamChat(fresh);
      if(lost.length)toast('主控会话已换新；部分附件需重新添加');
    }catch(error){if(currentId===id)setChatStatus(error.message,true);}
    finally{staleRecreating=null;}
  })();
  return staleRecreating;
}
$('message').oninput=()=>{saveDraft();syncSendButton();updateSkillSuggestions();};
$('message').addEventListener('keyup',saveDraft);
$('message').addEventListener('select',saveDraft);
$('message').addEventListener('click',saveDraft);
// 选中消息正文即可引用评论：只读会话不给这个入口，避免往禁用输入框里塞文字。
const selectionQuote=BridgeSelection.attach({root:$('messages'),textarea:$('message'),enabled:()=>!!currentId&&!state?.readOnly,notify:toast});
async function openChat(id,host="local",teamId="",refresh=false){
  const request=++openChatRequest;
  const nextTeam=host==='local'&&!chatRunSource(id,host)?(teamId?teamChat?.teamById(teamId)||null:teamChat?.teamForSession(id)||null):null;
  const requestedTurn=chatRunSource(id,host)?.turnId;
  if(messageActions.pending&&messageActions.dialog.open)return;
  if(currentId===id&&currentHost===host&&currentTeam?.id===nextTeam?.id&&chatTimeline&&!chatTimeline.abort.signal.aborted&&!requestedTurn&&!refresh&&!$('chat').hidden&&$('app').classList.contains('chat-open')){
    syncChatStatus(state);syncDocumentTitle();return chatOpenPending?.reading?.then(()=>true)||true;
  }
  try{await BridgeLazy.load('markdown');}
  catch(error){if(request===openChatRequest)lazyFailed('消息渲染组件加载失败，请重新打开聊天重试：',error);return false;}
  if(request!==openChatRequest)return false;
  if(nextTeam)try{await ensureTeamCanvas();}
  catch(error){if(request===openChatRequest)lazyFailed('团队画布加载失败，请重新打开团队聊天重试：',error);return false;}
  if(request!==openChatRequest)return false;
  if(teamDashboardPage&&!teamDashboardPage.hidden)hideTeamDashboard({fromRoute:true});
  // 主控会话无论从哪一行、哪条深链进入都显示团队聊天，下方写 hash 时统一用 #team=
  // （URL 只由右侧内容决定，docs/navigation-states.md N3）。
  currentTeam=nextTeam;
  syncChatRunSource(id,host);
  $('app').classList.remove('team-open');
  syncWorkspaceNavigation();
  teamChat?.open(currentTeam);
  if(currentTeam)$('send-mode').value=teamQueueModeEnabled(currentTeam.id)?'queue':'send';
// Run 页与聊天互斥：任何 openChat 路径（含 messageActions pending 早退）都要先
// 收起 Run 页（停订阅、隐藏区块），否则两块 height:100% 的 section 叠层破版
// 且 Run 页在后台继续轮询。
if(typeof teamRunScreen!=='undefined'&&teamRunScreen)teamRunScreen.close();$('team-run').hidden=true;openRunRoute='';syncWorkspaceNavigation();
messageActions.dialog.close();saveDraft();rememberChatPosition();closeSkillSuggestions();skillSuggestionDismissed='';chatTimeline?.dispose();currentId=id;currentHost=host;state=null;renderAPKDownload([]);syncDocumentTitle();workModes.open(chatKey(id,host));const draft=loadComposerDraft(id,host);if(draft&&['default','plan','goal'].includes(draft.workMode))workModes.selection=draft.workMode;attachments.open(chatKey(id,host));catalogData={models:null,skills:null};catalogResults={models:null,skills:null};catalogTasks={models:null,skills:null};skillIndex=new Map();skillTotal=0;skillPages=[];skillQuery={q:'',offset:0,limit:200};invalidSkills=new Set();skillRequest++;modelRequest++;modelTarget=null;fastModeControl.reset();$('model-dialog').close();notificationState={available:false,watching:false,notifyOnCompletion:false};notificationRequest++;$('notify-dialog').close();$('permission-dialog').close();permissionState={supported:false,options:[],current:null};renderPermissionState();$('rename-dialog').close();$('chat-details-dialog').close();compactMethod='';renderCompactState();$('notify-button').disabled=true;renderNotificationState();try{selectedSkills=new Set(draft?draft.skills:JSON.parse(sessionStorage.getItem('skills:'+chatKey(id,host))||'[]'));}catch{selectedSkills=new Set();}renderSkillPills();approvalStamp='';submittedRequestIds.clear();$('messages').replaceChildren();$('approvals').replaceChildren();$('queued').replaceChildren();selectionQuote?.close();$('message').value=draft?.text||'';if(draft)requestAnimationFrame(()=>{if(currentId===id&&currentHost===host)$('message').setSelectionRange(draft.selectionStart,draft.selectionEnd);});$('send-error').textContent='';$('chat-title').textContent=currentTeam?currentTeam.name:t('正在连接…');setChatStatus('');$('chat-meta').textContent='';$('chat-context').textContent='';$('chat-context').removeAttribute('title');$('welcome').hidden=true;$('chat').hidden=false;$('app').classList.add('chat-open');syncSendButton();showDetailRoute(currentTeam?'#team='+encodeURIComponent(currentTeam.id):'#'+id+'~'+encodeURIComponent(host));document.querySelectorAll('.session').forEach(n=>n.classList.toggle('selected',n.dataset.teamId?currentTeam?.id===n.dataset.teamId:n.dataset.id===id&&n.dataset.host===host));const timeline=chatTimeline=new ChatTimeline({url:action=>sessionUrl(id,action,host),request:api,initialTurnId:chatRunSource(id,host)?.turnId,renderMeta:renderState,onUserSubmissions:(ids,shown)=>reconcileLocalSends(id,host,ids,shown),renderText:(node,text,files,fullText)=>renderMarkdown(node,text,files,file=>sessionUrl(id,'files/'+file.id,host),{fullText,followup:composeFollowup,threadUrl:thread=>'#'+thread+'~'+encodeURIComponent(host)}),onAction:(action,row,timeline)=>{const pendingKey='fork-edit:'+host+'|'+id;let pending;try{pending=JSON.parse(sessionStorage.getItem(pendingKey));}catch{}if(pending&&pending.sourceTurnId===row.turnId&&action==='edit'){sessionStorage.setItem('message-edit:'+timeline.url('message-action')+':'+row.key,pending.text);sessionStorage.removeItem(pendingKey);}return messageActions.open(action,row,timeline);},status:(text,error)=>{
  if(text==='unauthorized'){showLogin();return;}
  if(error?.code==='stale_empty_chat'){recreateStaleChat(id,host,error.body);return;}
  if(request!==openChatRequest||currentId!==id||currentHost!==host)return;
  if(text==='live'){if(state)syncChatStatus(state);window.BridgeOutbox?.flush(outboxChat(id,host));return;}
  // 重连、同步属于连接过程，不占标题栏；真正的错误仍然标出。
  if(error)setChatStatus(text,true);else if(state)syncChatStatus(state);else setChatStatus('');
}});
renderLocalSends();
teamCanvas?.open(currentTeam);
if(currentTeam)chatTimeline?.setViewportLocked(true);
  window.BridgePresentation?.openChat();
  $('execution-error').textContent='';
  startCatalog();
  const reading=timeline.start();chatOpenPending={id,host,request,reading};
  try{
    await reading;
    if(request!==openChatRequest)return false;
    const saved=chatReadPositions.get(chatKey(id,host));
    if(saved&&!requestedTurn&&!nextTeam){
      if(!saved.following&&saved.anchor&&timeline.nodes&&!timeline.nodes.has(saved.anchor.key)&&timeline.loadUntilKey)await timeline.loadUntilKey(saved.anchor.key);
      if(request!==openChatRequest)return false;
      timeline.restore(saved.anchor,saved.following);
    }
    if(!timeline.abort.signal.aborted){teamCanvas?.afterHistoryRead();loadNotificationState(id,host);loadPermissionSettings(id,host,true);}
    return true;
  }finally{if(chatOpenPending?.request===request)chatOpenPending=null;}
}
let permissionState={supported:false,options:[],current:null},permissionRequest=0;
function renderPermissionState(){
  const button=$('permission-button');
  button.hidden=!permissionState.supported&&!permissionState.deferred;
  if(!permissionState.supported)return;
  const select=$('permission-select');select.replaceChildren();
  for(const option of permissionState.options||[])select.append(new Option(t(option.name||option.value),option.value));
  select.value=permissionState.current||'';
  $('permission-plan-note').hidden=!permissionState.planActive;
  renderPermissionDescription();
}
// 网关为各 Agent 维护的模式说明（区分 AI 审核与规则审核、失败时是拒绝还是询问）。
function renderPermissionDescription(){
  const value=$('permission-select').value,option=(permissionState.options||[]).find(item=>item.value===value);
  $('permission-description').textContent=option?.description?t(option.description):'';
}
$('permission-select').onchange=renderPermissionDescription;
async function loadPermissionSettings(id=currentId,host=currentHost,preview=false){
  const target=id,targetHost=host;
  // 请求版本：迟到的旧响应不得覆盖新响应（权限面板可能在打开中被重复加载）。
  const request=++permissionRequest;
  try{
    const result=await api(sessionUrl(target,'permissions',targetHost)+(preview?'&preview=1':''));
    if(request!==permissionRequest||target!==currentId||targetHost!==currentHost)return true;
    permissionState=result;renderPermissionState();
    return true;
  }catch(error){
    if(request!==permissionRequest||target!==currentId||targetHost!==currentHost)return false;
    // 加载失败不能静默隐藏入口并把面板留成空白：对话框打开时就地报错、
    // 保存按钮保持禁用；后台预加载失败则保留上次状态，重新打开即可重试。
    if($('permission-dialog').open)$('permission-error').textContent=t(error.message)||t('权限设置加载失败，请重试');
    return false;
  }
}
$('permission-button').onclick=async()=>{
  const key=chatKey();
  $('permission-error').textContent='';$('permission-select').disabled=true;$('permission-save').disabled=true;
  $('permission-dialog').showModal();
  const loaded=await loadPermissionSettings();
  if(!$('permission-dialog').open||key!==chatKey()||!loaded)return;
  if(!permissionState.supported){$('permission-error').textContent=t('当前 Agent 不支持移动端权限模式设置');return;}
  $('permission-select').disabled=false;$('permission-save').disabled=false;
  $('permission-select').value=permissionState.current||'';renderPermissionDescription();
};
$('permission-form').onsubmit=async event=>{
  event.preventDefault();
  const id=currentId,host=currentHost,mode=$('permission-select').value;
  $('permission-save').disabled=true;$('permission-error').textContent='';
  try{
    permissionState=await api(sessionUrl(id,'permissions',host),{mode});
    renderPermissionState();$('permission-dialog').close();toast(t(permissionState.planActive?'权限将在退出计划后生效':'权限已更新'));
  }catch(error){$('permission-error').textContent=t(error.message);}
  finally{$('permission-save').disabled=false;}
};
let notificationState={available:false,watching:false,notifyOnCompletion:false},notificationRequest=0;
function renderNotificationState(){
  const button=$('notify-button'),active=!!notificationState.watching,label=t('聊天通知设置')+(active?' · '+t('提醒已开'):'');
  button.classList.toggle('active',active);button.title=label;button.setAttribute('aria-label',label);
  $('notify-dot').hidden=!active;
}
async function loadNotificationState(id=currentId,host=currentHost){
  const request=++notificationRequest;
  $('notify-button').disabled=true;
  try{const result=await api(sessionUrl(id,'notifications',host));if(request!==notificationRequest||id!==currentId||host!==currentHost)return;notificationState=result;renderNotificationState();return true;}
  catch(e){if(request===notificationRequest&&id===currentId&&host===currentHost){$('notify-error').textContent=t(e.message);notificationState={...notificationState,error:e.message};}return false;}
  finally{if(request===notificationRequest&&id===currentId&&host===currentHost)$('notify-button').disabled=false;}
}
$('notify-button').onclick=async()=>{
  const key=chatKey();
  $('notify-error').textContent='';$('notify-dialog').showModal();
  for(const id of ['notify-enabled','notify-completion','notify-save'])$(id).disabled=true;
  const loaded=await loadNotificationState();
  if(!$('notify-dialog').open||key!==chatKey()||!loaded)return;
  $('notify-enabled').value=notificationState.requests||'inherit';
  $('notify-completion').value=notificationState.completion||'inherit';
  for(const id of ['notify-enabled','notify-completion','notify-save'])$(id).disabled=false;
  $('notify-channel-status').textContent=t(notificationState.available?'通知通道已开启':'尚未配置通知通道，可在电脑端配置 Bark 或 ntfy。');
};
$('notify-form').onsubmit=async event=>{
  event.preventDefault();
  const id=currentId,host=currentHost,request=++notificationRequest;
  const body={requests:$('notify-enabled').value,completion:$('notify-completion').value};
  $('notify-button').disabled=true;$('notify-save').disabled=true;$('notify-error').textContent='';
  try{
    const result=await api(sessionUrl(id,'notifications',host),body);
    if(request!==notificationRequest||id!==currentId||host!==currentHost)return;
    notificationState=result;renderNotificationState();$('notify-dialog').close();toast('聊天提醒设置已保存');
  }catch(e){if(request===notificationRequest&&id===currentId&&host===currentHost)$('notify-error').textContent=t(e.message);}
  finally{if(request===notificationRequest&&id===currentId&&host===currentHost){$('notify-button').disabled=false;$('notify-save').disabled=false;}}
};
let notificationDefaultsRequest=0,notificationDirty=false;
const notificationPolicyDefaultsPath='/api/notifications/policy/defaults';
window.loadNotificationDefaults=async()=>{
  const request=++notificationDefaultsRequest;
  for(const id of ['notification-requests','notification-completions'])$(id).disabled=true;
  $('notification-settings-error').textContent='';
  if($('app').hidden)return;
  try{
    const result=await api(notificationPolicyDefaultsPath);if(request!==notificationDefaultsRequest)return;
    $('notification-requests').checked=result.requests;$('notification-completions').checked=result.completion;
    for(const id of ['notification-requests','notification-completions'])$(id).disabled=false;
    notificationDirty=false;
  }catch(error){$('notification-settings-error').textContent=t(error.message);}
};
async function saveNotificationDefaults(){
  const body={requests:$('notification-requests').checked,completion:$('notification-completions').checked};
  for(const id of ['notification-requests','notification-completions'])$(id).disabled=true;
  try{await api(notificationPolicyDefaultsPath,body);if(currentId)await loadNotificationState();}
  catch(error){await window.loadNotificationDefaults();$('notification-settings-error').textContent=t(error.message);return false;}
  await window.loadNotificationDefaults();
  return true;
}
$('notification-requests').onchange=$('notification-completions').onchange=()=>{notificationDirty=true;};
let jevSettingsRequest=0,jevFormReady=false,jevDirty=false,jevClearPending=false,jevPolicyDirty=false;
// The effective policy as last loaded; the trial view uses it to badge and
// sort categories by polarity.
let jevPolicyCategories=null;
window.loadJevSettings=async()=>{
  const request=++jevSettingsRequest;
  jevFormReady=false;
  $('jev-settings-error').textContent='';
  try{
    const result=await api('/api/jev');if(request!==jevSettingsRequest)return;
    $('jev-key').value='';
    const configured=Boolean(result.configured);
    // The capsule acts as the field's value: while it shows, the input is
    // closed for typing; clearing the capsule reopens the empty field.
    $('jev-key-pill').hidden=!configured;
    $('jev-key-field').classList.toggle('has-pill',configured);
    $('jev-key-pill-text').textContent=result.apiKeyMasked||t('已配置');
    $('jev-key').placeholder=configured?'':t('未配置');
    $('jev-key').readOnly=configured;
    $('jev-base-url').value=result.baseUrl;$('jev-model').value=result.model;$('jev-proxy').value=result.proxy||'';
    $('jev-auto-approve').checked=Boolean(result.autoApprove);
    $('jev-auto-continue').checked=Boolean(result.autoContinue);
    // Only an edited policy is submitted on save, so built-in defaults are
    // never frozen into jev.json and future default updates still apply.
    $('jev-policy').value=JSON.stringify({threshold:result.threshold,categories:result.policy},null,2);
    jevPolicyCategories=Array.isArray(result.policy)?result.policy:null;
    jevFormReady=true;
    jevDirty=false;jevClearPending=false;jevPolicyDirty=false;
  }catch(error){if(request===jevSettingsRequest)$('jev-settings-error').textContent=t(error.message);}
};
// Jev edits stage locally; the dialog's single 保存 button commits them.
async function saveJevChanges(){
  if(!jevFormReady||!jevDirty)return true;
  const body={baseUrl:$('jev-base-url').value.trim(),model:$('jev-model').value.trim(),proxy:$('jev-proxy').value.trim(),autoApprove:$('jev-auto-approve').checked,autoContinue:$('jev-auto-continue').checked};
  const key=$('jev-key').value.trim();
  if(key)body.apiKey=key;else if(jevClearPending)body.clearApiKey=true;
  if(jevPolicyDirty){
    let parsed;
    try{parsed=JSON.parse($('jev-policy').value);}
    catch(error){$('jev-settings-error').textContent=t('策略 JSON 解析失败')+error.message;return false;}
    if(!parsed||typeof parsed!=='object'||Array.isArray(parsed)||!Array.isArray(parsed.categories)||typeof parsed.threshold!=='number'||!Number.isFinite(parsed.threshold)){
      $('jev-settings-error').textContent=t('策略 JSON 必须包含 threshold 数值和 categories 数组');return false;
    }
    body.policy=parsed.categories;body.threshold=parsed.threshold;
  }
  try{await api('/api/jev',body);}
  catch(error){$('jev-settings-error').textContent=t(error.message);return false;}
  jevPolicyDirty=false;
  return true;
}
$('jev-key-remove').onclick=()=>{
  // Local only: reopening the field for a new key; 保存 commits the clear.
  $('jev-key-pill').hidden=true;
  $('jev-key-field').classList.remove('has-pill');
  $('jev-key').readOnly=false;$('jev-key').value='';$('jev-key').placeholder=t('未配置');
  jevClearPending=true;jevDirty=true;
};
['jev-auto-approve','jev-auto-continue','jev-base-url','jev-model','jev-proxy'].forEach(id=>$(id).onchange=()=>{jevDirty=true;});
$('jev-policy').onchange=()=>{jevDirty=true;jevPolicyDirty=true;};
// Jev trial: dry-run one permission card through the live policy. The server
// never touches a session cache or the decision journal for trials.
function jevTrialBody(){
  const text=$('jev-trial-command').value.trim();
  switch($('jev-trial-preset').value){
    case 'commandExecution':return {method:'item/commandExecution/requestApproval',params:{command:text,cwd:'/work'}};
    case 'fileChange':return {method:'item/fileChange/requestApproval',params:{changes:[{path:text,changeType:'modify'}]}};
    default:return {command:text};
  }
}
function renderJevTrial(result){
  const box=$('jev-trial-result');
  box.textContent='';
  if(!result.assessed){box.append(el('p','muted',t('未评估')+' · '+(result.reason||'')));return;}
  const pct=value=>(Math.round(value*1000)/10)+'%';
  box.append(el('p','muted',
    t('求和')+' '+pct(result.negative_sum)+' · '+t('阈值')+' '+pct(result.threshold)+' · '+
    t('可逆性')+' '+pct(result.reversible)+' · '+t('置信度')+' '+pct(result.confidence)+' · '+
    t('建议')+' '+(result.recommend||'-')+' · '+(result.reason||'')));
  const sumBar=el('div','jev-trial-bar');
  const sumFill=el('span','jev-trial-bar-fill negative');
  sumFill.style.width=pct(Math.min(1,result.negative_sum));
  sumBar.append(sumFill);
  const threshold=el('span','jev-trial-threshold');
  threshold.style.left=pct(Math.min(1,result.threshold));
  sumBar.append(threshold);
  box.append(sumBar);
  const polarityOf=name=>{const hit=(jevPolicyCategories||[]).find(category=>category.name===name);return hit?hit.polarity:'';};
  const entries=Object.entries(result.categories||{}).sort((a,b)=>{
    const negativeA=polarityOf(a[0])==='negative'?1:0,negativeB=polarityOf(b[0])==='negative'?1:0;
    if(negativeA!==negativeB)return negativeB-negativeA;
    return b[1]-a[1];
  });
  for(const[name,value]of entries){
    const polarity=polarityOf(name);
    const row=el('div','jev-trial-row');
    const label=el('span','jev-trial-row-name',name);
    if(polarity==='negative'||polarity==='positive')
      label.append(el('span','jev-trial-badge '+polarity,polarity==='negative'?t('拦截倾向'):t('放行倾向')));
    row.append(label);
    const bar=el('div','jev-trial-bar');
    const fill=el('span','jev-trial-bar-fill '+polarity);
    fill.style.width=pct(value);
    bar.append(fill);
    row.append(bar,el('span','jev-trial-row-value',pct(value)));
    box.append(row);
  }
}
$('jev-trial-run').onclick=async()=>{
  const button=$('jev-trial-run');
  if(button.disabled)return;
  $('jev-trial-error').textContent='';
  $('jev-trial-result').textContent='';
  const text=$('jev-trial-command').value.trim();
  if(!text){$('jev-trial-error').textContent=t('试评命令不能为空');return;}
  button.disabled=true;
  try{renderJevTrial(await api('/api/jev/trial',jevTrialBody()));}
  catch(error){$('jev-trial-error').textContent=t(error.message);}
  finally{button.disabled=false;}
};
$('jev-key').onchange=()=>{if($('jev-key').value.trim())jevDirty=true;};
let conventionsRequest=0,conventionsDirty=false;
window.loadConventions=async()=>{
  const request=++conventionsRequest;
  $('conventions-artifact-paths').disabled=true;
  $('conventions-error').textContent='';
  try{
    const result=await api('/api/conventions');if(request!==conventionsRequest)return;
    $('conventions-artifact-paths').checked=Boolean(result.artifactPaths);
    $('conventions-artifact-paths').disabled=false;
    conventionsDirty=false;
  }catch(error){if(request===conventionsRequest)$('conventions-error').textContent=t(error.message);}
};
// Conventions stage locally like every server-persisted item in this dialog.
async function saveConventions(){
  if(!conventionsDirty)return true;
  $('conventions-artifact-paths').disabled=true;
  try{
    await api('/api/conventions',{artifactPaths:$('conventions-artifact-paths').checked});
    $('conventions-artifact-paths').disabled=false;
    conventionsDirty=false;
    return true;
  }
  // 先重读再写原因：重读会清掉旧的错误文字。
  catch(error){await window.loadConventions();$('conventions-error').textContent=t(error.message);return false;}
}
$('conventions-artifact-paths').onchange=()=>{conventionsDirty=true;};
// 默认压缩档与新建聊天的 worktree 默认是跟着用户走的习惯：随网关保存，各设备一致。
// compactDefault 为 '' 表示本页还没读到网关的值。
let compactDefault='',userSettingsRequest=0,compactDirty=false;
window.loadUserSettings=async()=>{
  const request=++userSettingsRequest;
  $('appearance-compact').disabled=true;$('compact-default-error').textContent='';
  try{
    let result=await api('/api/user-settings');if(request!==userSettingsRequest)return;
    // 旧版把这两项存在浏览器里。网关从没保存过某一项时沿用本机的旧值并上传，之后以网关为准。
    const legacy=legacyUserSettings(result.saved||{});
    if(Object.keys(legacy).length)result=await api('/api/user-settings',legacy);
    if(request!==userSettingsRequest)return;
    compactDefault=result.defaultCompact||'';
    worktreeDefault=worktreeChoice(result.newChatWorktree);
    $('appearance-compact').value=defaultCompactPreference();$('appearance-compact').disabled=false;compactDirty=false;
  }catch(error){if(request===userSettingsRequest)$('compact-default-error').textContent=t(error.message);}
};
// 旧版存在浏览器里的值：默认压缩档在外观设置里，worktree 选择是新建聊天的记住项。只取非缺省的。
function legacyUserSettings(saved){
  const legacy={};
  if(!saved.defaultCompact){
    let level='';
    try{level=JSON.parse(localStorage.getItem('bridge-appearance')||'null')?.defaultCompact;}catch{}
    if(COMPACT_PREF_LABELS[level]&&level!=='main')legacy.defaultCompact=level;
  }
  if(!saved.newChatWorktree){
    let enabled=false,base='';
    try{enabled=localStorage.getItem('new-chat-worktree')==='1';base=localStorage.getItem('new-chat-worktree-base')||'';}catch{}
    if(enabled||base==='head')legacy.newChatWorktree={enabled,base:base==='head'?'head':'fresh'};
  }
  return legacy;
}
// 网关的值只认已知的基线；缺省不勾选、基于 fresh。
function worktreeChoice(value){return {enabled:value?.enabled===true,base:value?.base==='head'?'head':'fresh'};}
// 与其余服务端设置一样先暂存，点「保存」才提交。
async function saveCompactDefault(){
  if(!compactDirty)return true;
  $('appearance-compact').disabled=true;
  try{
    await api('/api/user-settings',{defaultCompact:$('appearance-compact').value});
    compactDefault=$('appearance-compact').value;$('appearance-compact').disabled=false;compactDirty=false;
    return true;
  }
  // 先重读再写原因：重读会清掉旧的错误文字。
  catch(error){await window.loadUserSettings();$('compact-default-error').textContent=t(error.message);return false;}
}
$('appearance-compact').onchange=()=>{compactDirty=true;};
// 进入工作台和回到前台时重读，另一台设备改过的档位不继续沿用；设置弹窗开着时不重读，免得盖掉未保存的选择。
function refreshUserSettings(){if(!$('app').hidden&&!$('appearance-dialog').open)window.loadUserSettings?.();}
// The one save button for every server-persisted setting in this dialog;
// appearance stays browser-local and immediate.
$('settings-save').onclick=async()=>{
  const button=$('settings-save');button.disabled=true;
  let ok=true;
  if(await saveJevChanges()){jevDirty=false;jevClearPending=false;await window.loadJevSettings();}
  else ok=false;
  if(notificationDirty&&!await saveNotificationDefaults())ok=false;
  if(await saveConventions()){await window.loadConventions();}
  else ok=false;
  if(!await saveCompactDefault())ok=false;
  button.disabled=false;
  if(ok)$('appearance-dialog').close();
  else{
    const error=[...document.querySelectorAll('#appearance-dialog .error')].find(node=>node.textContent.trim());
    const section=error?.closest('details');if(section)section.open=true;
    error?.scrollIntoView({block:'nearest'});
  }
  toast(ok?t('设置已保存'):t('部分设置保存失败，请检查表单错误'));
};
$('back').onclick=()=>leaveDetail();
let apkDownloadKey='',apkDownloadTimer=null;
function renderAPKDownload(files){
  const latest=(files||[]).filter(file=>/\.apk$/i.test(file.reference||file.name||'')&&file.id).sort((a,b)=>(b.modifiedAt||0)-(a.modifiedAt||0))[0];
  const card=$('apk-download');
  if(!latest){clearTimeout(apkDownloadTimer);apkDownloadKey='';card.hidden=true;card.removeAttribute('href');return;}
  card.href=sessionUrl(currentId,'files/'+latest.id,currentHost);card.download=latest.name||'app.apk';
  const size=Number(latest.size),label=latest.name||'app.apk';
  $('apk-download-meta').textContent=label+(size>0?' · '+(size>=1048576?(size/1048576).toFixed(1)+' MB':Math.ceil(size/1024)+' KB'):'');
  const key=chatKey()+'|'+latest.id;if(key===apkDownloadKey)return;
  clearTimeout(apkDownloadTimer);apkDownloadKey=key;card.hidden=false;
  apkDownloadTimer=setTimeout(()=>{card.hidden=true;},5000);
}
$('apk-download').onclick=()=>{$('apk-download').hidden=true;};
// 原生压缩只有三档：纯净（原样 /compact）、完整、主要。「只保留最新」交给网关
// 转录压缩，按规则确定截断，不靠 Agent 自己的摘要器领会。
const COMPACT_PROMPTS={
  bare:'/compact',
  full:'/compact 保留完整关键历史、决策与结果，仅压缩冗余表述和工具输出。',
  main:'/compact 保留主要历史、当前目标、关键决策和最新结果，重点压缩执行过程与工具输出。'
};
const GATEWAY_COMPACT_SCOPES=new Set(['full','main','latest']);
// 升级前发出的原生「最新」压缩若遇加密上下文失效，仍按网关最新档自动恢复。
const RETIRED_NATIVE_COMPACT_PROMPTS={latest:'/compact 只保留最新提问和结果，其余历史尽量压缩。'};
// teamCompactOpen：团队主控的压缩只从团队设置「压缩主控上下文」进入（带 Run/输入
// 守卫），「···」聊天详情里不重复提供；关闭详情时复位。
let compactMethod='',compactScope='',teamCompactOpen=false;
function formatTokenCount(value){if(value<1000)return String(value);if(value<1000000)return (value/1000).toFixed(value<10000?1:0).replace(/\.0$/,'')+'k';return (value/1000000).toFixed(value<10000000?1:0).replace(/\.0$/,'')+'M';}
function renderContextUsage(view){
  const node=$('context-usage'),used=Number(view.usage?.used),size=Number(view.usage?.size),valid=Number.isFinite(used)&&used>=0&&Number.isFinite(size)&&size>0;
  node.hidden=false;
  if(!valid){node.textContent='· —';node.title=t('当前会话暂无上下文用量，完成一轮后更新');return;}
  // A restored value is the last count the agent reported before the chat was
  // reopened (gateway restart / idle eviction / reconnect). Mark it so it is
  // not read as the live context of a session that may have compacted since.
  // An estimated value counts the transcript's tokens but borrows the window
  // from the agent's last report, so its percentage is approximate too.
  const stale=view.usage?.stale===true,estimated=view.usage?.estimated===true,percent=Math.round(used/size*100),locale=BridgeI18n.locale();
  node.textContent='· '+(stale||estimated?'~':'')+formatTokenCount(used)+'/'+formatTokenCount(size);
  node.title=(stale?t('上次记录的上下文用量：'):estimated?t('上下文用量（窗口为推算）：'):t('上下文用量：'))+used.toLocaleString(locale)+' / '+size.toLocaleString(locale)+' tokens · '+percent+'%';
}
// 转录迁移只读取源历史；原生压缩才需要源会话的写连接。
// 只依赖「当前会话已有视图且历史不在加载」：view.id 是 Agent 原生会话 id，
// Kimi 这类 Agent 首回合后会把占位 session_* 换成 sess_*，与列表 id 不同；
// renderState 的两个来源（timeline meta、发送后刷新）都已绑定当前会话，
// 额外比较 id 会把已就绪的历史误判成未就绪。
function transcriptMaintenanceAvailable(){return !!currentId&&!!state&&!state.loadingHistory;}
function nativeCompactBlockReason(){
  if(!transcriptMaintenanceAvailable())return '会话历史尚未就绪，暂时无法压缩';
  if(state.readOnly)return state.readOnlyHint||'当前会话为只读，无法执行原生压缩';
  if((state.requests||[]).length)return '当前会话有待处理请求，请先处理后再压缩';
  if(state.status==='active')return '当前会话正在运行，请等待本轮结束后再压缩';
  if(state.connected&&state.status!=='idle')return '会话状态尚未就绪，暂时无法原生压缩';
  return '';
}
function compactAvailable(){return !nativeCompactBlockReason();}
function selectCompactMethod(method){if(!['native','gateway'].includes(method))return;if(compactMethod!==method){compactScope='';$('compact-instructions').value='';}compactMethod=method;$('compact-error').textContent='';renderCompactState();}
function selectCompactScope(scope){if(!compactMethod||!(compactMethod==='gateway'?GATEWAY_COMPACT_SCOPES.has(scope):COMPACT_PROMPTS[scope]))return;compactScope=scope;$('compact-error').textContent='';renderCompactState();}
function renderCompactState(){
  $('compact-control').hidden=!!currentTeam&&!teamCompactOpen;
  const busy=compactChat.busy||migrateControl?.busy,nativeDisabled=busy||!compactAvailable(),gatewayDisabled=busy||!transcriptMaintenanceAvailable();
  $('compact-instructions-field').hidden=!compactScope;
  $('compact-confirm').hidden=!compactScope;
  $('compact-confirm').disabled=compactMethod==='gateway'?gatewayDisabled:nativeDisabled;
  $('compact-native-hint').hidden=compactMethod!=='native';$('compact-native-scopes').hidden=compactMethod!=='native';$('compact-gateway').hidden=compactMethod!=='gateway';
  $('compact-native-hint').textContent=t(nativeCompactBlockReason()||(state?.connected?'在当前会话由 Agent 执行原生压缩。':'未连接，开始压缩时会尝试连接当前执行方。'));
  document.querySelectorAll('[data-compact-method]').forEach(button=>button.classList.toggle('selected',button.dataset.compactMethod===compactMethod));
  document.querySelectorAll('[data-compact]').forEach(button=>{button.disabled=nativeDisabled||compactMethod!=='native';button.classList.toggle('selected',compactMethod==='native'&&button.dataset.compact===compactScope);});
  document.querySelectorAll('[data-gateway-compact]').forEach(button=>{button.disabled=gatewayDisabled||compactMethod!=='gateway';button.classList.toggle('selected',compactMethod==='gateway'&&button.dataset.gatewayCompact===compactScope);});
  migrateControl?.render();
}
// leadContextAction 调用主控上下文管理端点（/new 换绑与网关压缩后的 rebind），
// 成功后刷新本地团队账本并返回 {sessionId, team}。expectedSessionId 必须由调用
// 方在切换会话之前留底传入。
async function leadContextAction(team,action,expectedSessionId,extra={}){
  const result=await teamRequest('/api/teams/'+encodeURIComponent(team.id)+'/lead-context',{method:'POST',body:{id:uuid(),action,version:team.version,expectedSessionId,...extra}});
  if(result.team){const teams=(teamChat?.teams||[]).filter(row=>row.id!==result.team.id);teams.push(result.team);teamChat?.setTeams(teams);}
  return result;
}
async function teamContextState(teamID){
  const base='/api/teams/'+encodeURIComponent(teamID);
  const [{runs=[]},inputs]=await Promise.all([teamRequest(base+'/runs'),teamRequest(base+'/inputs?limit=1')]);
  return{runs,pendingInputs:Number(inputs.pendingCount||0)};
}
async function newTeamLeadContext(team,expectedSessionId){
  const base='/api/teams/'+encodeURIComponent(team.id);
  const {runs,pendingInputs}=await teamContextState(team.id);
  if(pendingInputs>0)
    throw Error(t('团队仍有待路由或等待处理的输入，请先处理后再重置主控会话'));
  const active=runs.filter(run=>!TEAM_TERMINAL_RUN_STATUSES.has(run.status));
  if(active.length>1||active.length===1&&!['waiting_input','paused'].includes(active[0].status))
    throw Error(t('团队 Run 仍在执行，请等待完成或在 Run 详情中取消后重试'));
  const parked=active[0];
  const prompt=parked
    ?'当前 Run 已停靠。取消该 Run 并切换为空白主控？未完成任务将停止，原会话和 Run 历史会保留。'
    :'主控将切换为空白会话，之后的团队任务不再携带当前对话上下文。原会话和历史 Run 会保留。';
  if(!window.confirm(t(prompt)))return null;
  if(parked){
    await teamRequest(base+'/runs/'+encodeURIComponent(parked.id)+'/cancel-parked',{method:'POST',body:{version:parked.version}});
    teamChat?.refreshRun(true);
  }
  try{
    const result=await leadContextAction(team,'new',expectedSessionId);
    teamChat?.resetWorkflow(team.id,runs);
    return result;
  }catch(error){if(parked)throw Error(t('旧 Run 已取消，但空白主控创建失败：')+error.message);throw error;}
}
// 命令面板只服务普通会话；团队输入始终交给 Lead 路由。
const COMPACT_PREF_LABELS={bare:'原生 · 纯净',full:'原生 · 完整',main:'原生 · 主要',gateway:'网关 · 主要','gateway-full':'网关 · 完整','gateway-latest':'网关 · 最新'};
// compactDefault 来自网关（见 loadUserSettings）；本页还没读到或值未知时按 main。
function defaultCompactPreference(){
  return COMPACT_PREF_LABELS[compactDefault]?compactDefault:'main';
}
function resolveDefaultCompact(){
  const pref=defaultCompactPreference();
  if(pref==='gateway')return{kind:'gateway',scope:'main'};
  if(pref==='gateway-full')return{kind:'gateway',scope:'full'};
  if(pref==='gateway-latest')return{kind:'gateway',scope:'latest'};
  return{kind:'native',scope:pref};
}
function composerCommandRows(query){
  if(currentTeam)return[];
  const gatewayDescription=t(currentTeam?'网关创建压缩新会话并换绑主控':'网关创建压缩新会话并打开');
  const pref=defaultCompactPreference();
  // 原生压缩三档用 /compact 写法：裸 /compact 原样交给当前 Agent，不跟随默认档；
  // 旧写法 /compress bare|full|main 只作别名参与筛选，不单独成行。pref 标出每行对应的默认档。
  const nativeRows=[
    {command:true,token:'/compact',aliases:['/compress bare'],pref:'bare',label:t('Agent 自己压缩'),description:t('原样发送 /compact，由当前 Agent 自带的压缩处理；不跟随默认压缩档')},
    {command:true,token:'/compact full',aliases:['/compress full'],pref:'full',label:t('原生压缩 · 完整'),description:t('保留完整关键历史、决策与结果')},
    {command:true,token:'/compact main',aliases:['/compress main'],pref:'main',label:t('原生压缩 · 主要'),description:t('保留主要历史、当前目标与最新结果')},
  ];
  const gatewayRows=[
    {command:true,token:'/compress gateway',pref:'gateway',label:t('网关转录压缩 · 主要'),description:gatewayDescription},
    {command:true,token:'/compress gateway full',pref:'gateway-full',label:t('网关转录压缩 · 完整'),description:gatewayDescription},
    {command:true,token:'/compress gateway latest',pref:'gateway-latest',label:t('网关转录压缩 · 最新'),description:gatewayDescription},
  ];
  // 压缩命令按默认档自适应排序：默认档 /compress 打头，其后是与默认档等价的显式写法、
  // 同族（原生/网关）其余档位，另一族排最后。
  const preferred=pref.startsWith('gateway')?[gatewayRows,nativeRows]:[nativeRows,gatewayRows];
  const compactRows=[
    {command:true,token:'/compress',label:t('默认压缩档'),description:t('当前：')+t(COMPACT_PREF_LABELS[pref])+t('；在设置中更改')},
    ...preferred[0].filter(row=>row.pref===pref),...preferred[0].filter(row=>row.pref!==pref),...preferred[1],
  ];
  const rows=[
    {command:true,token:'/new',label:t(currentTeam?'更换空白主控':'新建会话'),description:t(currentTeam?'清空主控上下文；原会话与 Run 历史保留':'用当前配置新建对话并切换过去；可写 /new <agent> 指定 Agent')},
    ...compactRows,
  ];
  if(!currentTeam&&state?.goalRuntimeAvailable!==false&&(state?.capabilities||[]).includes('goals'))
    rows.splice(1,0,{command:true,token:'/goal ',label:t('设定目标'),description:t('以目标模式发送，持续执行直到完成、暂停或取消')});
  const agents=typeof state==='undefined'?[]:(state?.agents||[]),migrationRows=[];
  for(const agent of agents){
    if(!agent?.kind)continue;
    const current=agent.kind===state?.agent;
    migrationRows.push({command:true,token:'/'+agent.kind,aliases:['/migrate '+agent.kind],label:current?t('当前 Agent 压缩并新建会话'):t('迁移到 ')+(agent.label||agent.kind),description:(current?gatewayDescription+'；':'')+t('默认复制主要历史；可追加范围与后续指示')});
  }
  // 迁移快捷命令随启用的 Agent 增多，排在固定不变的压缩命令之后；命令完整列出、
  // 不截断，否则 Agent 一多压缩命令就被挤出列表。
  rows.push(...migrationRows);
  const q=String(query||'').toLocaleLowerCase();
  // 匹配度分档后稳定排序：完整命中命令 > 命令本身以输入开头 > 别名以输入开头 > 命令包含输入 > 只在说明里命中。
  // 输入 /compr 时 /compress 系列排在仅靠旧别名命中的 /compact 前面；打全 /compact 时回车选中的就是它；
  // 同档内保持上面的自适应顺序。
  const rank=row=>{
    const token=row.token.toLocaleLowerCase(),aliases=(row.aliases||[]).map(alias=>alias.toLocaleLowerCase());
    if(q&&token.trim()==='/'+q)return -1;
    if(token.startsWith('/'+q))return 0;
    if(aliases.some(alias=>alias.startsWith('/'+q)))return 1;
    if(token.includes(q)||aliases.some(alias=>alias.includes(q)))return 2;
    return 3;
  };
  return rows.filter(row=>[row.token,...(row.aliases||[]),row.label,row.description].join(' ').toLocaleLowerCase().includes(q))
    .map((row,index)=>({row,index,rank:rank(row)})).sort((a,b)=>a.rank-b.rank||a.index-b.index).map(item=>item.row);
}
// parseCompactCommand 识别压缩命令（所有会话）：范围后的附加文字是交给
// 后续 Agent 的指示。网关压缩缺省 main；裸 /compress 执行设置的默认档，
// 裸 /compact 始终原样交给当前 Agent 自己压缩（纯净档），不跟随默认档。
// 原生档位以 /compact full|main 为准，/compress full|main|bare 作为旧写法保留；
// 原生「最新」档已取消，写了也不当作后续指示发出去，提示改用网关压缩。
function compactCommand(kind,scope,instructions){
  const result={kind,scope},text=String(instructions||'').trim();if(text)result.instructions=text;return result;
}
function parseCompactCommand(raw){
  const text=String(raw||'').trim();
  let match=/^\/(?:compress|compact)\s+gateway(?:\s+(full|main|latest))?(?:\s+([\s\S]+))?$/.exec(text);
  if(match)return compactCommand('gateway',match[1]||'main',match[2]);
  if(/^\/(?:compress|compact)\s+latest(?:\s|$)/.test(text))
    return{kind:'unsupported',message:t('原生压缩不再提供「最新」档；只保留最新请用 /compress gateway latest')};
  match=/^\/(compress|compact)(?:\s+(bare|full|main))?(?:\s+([\s\S]+))?$/.exec(text);
  if(!match)return null;
  const fallback=match[2]?{kind:'native',scope:match[2]}:match[1]==='compact'?{kind:'native',scope:'bare'}:resolveDefaultCompact();
  return compactCommand(fallback.kind,fallback.scope,match[3]);
}
function migrationCommand(agent,scope,instructions){
  const command={kind:'migrate',agent:agent||'',scope:scope||'main'},text=String(instructions||'').trim();
  if(text)command.instructions=text;
  return command;
}
function parseMigrateCommand(raw){
  const text=String(raw||'').trim();
  let match=/^\/migrate(?:\s+([A-Za-z][A-Za-z0-9_-]*))?(?:\s+(full|main|latest))?(?:\s+([\s\S]+))?$/.exec(text);
  if(match)return migrationCommand(match[1],match[2],match[3]);
  match=/^\/([A-Za-z][A-Za-z0-9_-]*)(?:\s+(full|main|latest))?(?:\s+([\s\S]+))?$/.exec(text);
  if(!match)return null;
  const agent=match[1];
  if(!(state?.agents||[]).some(candidate=>candidate?.kind===agent))return null;
  return migrationCommand(agent,match[2],match[3]);
}
function parseGoalCommand(raw){
  const match=/^\/goal(?:\s+([\s\S]+))?$/.exec(String(raw||'').trim());
  return match?{kind:'goal',objective:String(match[1]||'').trim()}:null;
}
// Team chat treats all entered text as team input; maintenance lives in team settings.
function parseTeamCommand(raw){
  return null;
}
// parsePlainCommand 普通会话的 /new：按当前配置再起一个对话并切换过去。
function parsePlainCommand(raw){
  const newChat=/^\/new(?:\s+([A-Za-z][A-Za-z0-9_-]*))?\s*$/.exec(String(raw||'').trim());
  if(newChat){
    // /new 可选带 Agent；未启用的名字不当命令，避免把普通文本误吃成新建。
    if(newChat[1]&&!(state?.agents||[]).some(agent=>agent?.kind===newChat[1]))return null;
    return{kind:'newchat',agent:newChat[1]||''};
  }
  return parseGoalCommand(raw)||parseCompactCommand(raw)||parseMigrateCommand(raw);
}
function compactInstructions(){return $('compact-instructions').value.trim();}
function nativeCompactPrompt(scope,instructions){
  const prompt=COMPACT_PROMPTS[scope],extra=String(instructions||'').trim();
  if(!prompt)return '';
  return prompt+(extra?'\n\n'+t('压缩完成后，请按以下用户指示继续：')+'\n'+extra:'');
}
// runNativeCompact 在当前会话发送原生压缩提示（团队模式直达主控，不建 Run）；
// onError 缺省用 toast，详情页入口沿用 compact-error 展示。
async function runNativeCompact(scope,onError,instructions=''){
  const text=nativeCompactPrompt(scope,instructions),target=currentId,targetHost=currentHost,targetKey=chatKey();
  if(!text||!target)return false;
  const report=onError||(message=>{$('send-error').textContent=message;toast(message);}),blocked=nativeCompactBlockReason();
  if(blocked){report(t(blocked));return false;}
  if(compactChat.busy||migrateControl?.busy){report(t('已有迁移或压缩正在进行，请稍候'));return false;}
  compactChat.busy=true;$('compact-error').textContent='';renderCompactState();
  try{
    if(!state.connected){
      await api(sessionUrl(target,'reconnect',targetHost),{activate:true});
      if(currentId!==target||currentHost!==targetHost)return false;
      const view=await api(sessionUrl(target,'',targetHost));
      if(currentId!==target||currentHost!==targetHost)return false;
      renderState(view);
      if(!view.connected)throw Error(t(view.connectionError||'原生压缩需要实时执行连接，请连接当前执行方后重试。'));
      const reason=nativeCompactBlockReason();
      if(reason)throw Error(t(reason));
    }
    const result=await api(sessionUrl(target,'send',targetHost),{id:uuid(),text,mode:'send',skills:[],workMode:'default',attachments:[],uiLocale:BridgeI18n.locale(),...(currentTeam?{teamMode:'direct',teamId:currentTeam.id,teamMaintenance:'compact'}:{})});
    if(result.status==='unknown')throw Error(t('压缩请求可能已送达，请检查聊天记录后再重试。'));
    bumpRecency(target,targetHost);
    if(currentId===target&&currentHost===targetHost)$('chat-details-dialog').close();
    toast('已发送上下文压缩请求');
    return true;
  }catch(error){if(currentId===target&&currentHost===targetHost)report(error.message);return false;}
  finally{compactChat.busy=false;renderCompactState();}
}
async function runMigrateCommand(command){
  if(!command?.agent){toast('用法：/migrate <目标Agent> [full|main|latest] [后续指示]');return false;}
  const target=(state?.agents||[]).find(agent=>agent?.kind===command.agent);
  if(!target){toast('目标 Agent 未启用：'+command.agent);return false;}
  if(!transcriptMaintenanceAvailable()){toast('会话历史尚未就绪，暂时无法迁移');return false;}
  const operation=command.agent===state?.agent?'compact':'migrate';
  return runTranscriptMaintenance(command.agent,command.scope,operation,{instructions:command.instructions});
}
// runTranscriptMaintenance 是斜杠命令入口：MigrateControl 在忙碌或视图未就绪时
// 静默返回 undefined（防按钮连点），命令入口必须把「未执行」告诉用户。
async function runTranscriptMaintenance(agent,scope,operation,options){
  if(!migrateControl||migrateControl.busy||compactChat.busy){toast('已有迁移或压缩正在进行，请稍候');return false;}
  const result=await migrateControl.migrate(agent,scope,operation,options);
  if(result===undefined){toast('会话尚未加载完成，暂时无法迁移或压缩');return false;}
  return result;
}
const nativeCompactionRecoveryAttempts=new Set();
function nativeCompactionDetails(recovery){
  const text=String(recovery?.prompt||'').trim();
  for(const [scope,prompt] of Object.entries({...COMPACT_PROMPTS,...RETIRED_NATIVE_COMPACT_PROMPTS})){
    if(text!==prompt&&!text.startsWith(prompt+'\n'))continue;
    const suffix=text.slice(prompt.length).trim();
    return {scope:scope==='bare'?'main':scope,instructions:suffix?suffix.split('\n').slice(1).join('\n').trim():'',id:/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(String(recovery.requestId||''))?recovery.requestId:''};
  }
  return null;
}
async function recoverNativeCompaction(view){
  const recovery=view?.nativeCompactionRecovery;
  if(!recovery||recovery.completed||view.id!==currentId)return false;
  const details=nativeCompactionDetails(recovery);if(!details)return false;
  const key='bridge-native-compact:'+JSON.stringify([view.host||'local',view.id,recovery.turnId]);
  if(nativeCompactionRecoveryAttempts.has(key))return false;
  try{if(localStorage.getItem(key))return false;localStorage.setItem(key,'1');}catch{}
  nativeCompactionRecoveryAttempts.add(key);
  toast(t('原生压缩的加密上下文已失效，正在自动改用网关转录压缩'));
  try{
    const accepted=await runGatewayCompact(details.scope,details.instructions,details.id);
    if(!accepted)toast(t('自动网关压缩未能完成，请在聊天详情中重试'));
    return accepted;
  }catch(error){toast(t('自动网关压缩未能完成，请在聊天详情中重试'));return false;}
}
async function runGatewayCompact(scope,instructions='',requestId=''){
  if(!GATEWAY_COMPACT_SCOPES.has(scope)||!currentId)return false;
  if(!transcriptMaintenanceAvailable()){toast('会话历史尚未就绪，暂时无法压缩');return false;}
  $('compact-error').textContent='';
  const options={instructions};if(requestId)options.id=requestId;
  if(currentTeam){
    const {runs,pendingInputs}=await teamContextState(currentTeam.id);
    if(runs.some(run=>!TEAM_TERMINAL_RUN_STATUSES.has(run.status))){toast('团队仍有未结束的 Run，结束或取消后再压缩主控上下文');return false;}
    if(pendingInputs>0){toast('团队仍有待路由或等待处理的输入，处理后再压缩主控上下文');return false;}
    options.teamMaintenance='compact';options.teamId=currentTeam.id;
  }
  return runTranscriptMaintenance(state.agent,scope,'compact',options);
}
function compactGateway(scope){
  if(!GATEWAY_COMPACT_SCOPES.has(scope)||compactMethod!=='gateway'||compactChat.busy||migrateControl?.busy||!currentId||!transcriptMaintenanceAvailable())return;
  runGatewayCompact(scope,compactInstructions());
}
async function compactChat(scope){
  const targetKey=chatKey();
  if(!COMPACT_PROMPTS[scope]||compactMethod!=='native'||compactChat.busy||!currentId||!compactAvailable())return;
  await runNativeCompact(scope,message=>{if(chatKey()===targetKey)$('compact-error').textContent=t(message);},compactInstructions());
}
async function runComposerMaintenance(command){
  const target=currentId,targetHost=currentHost,revision=saveDraft()?.revision;
  sending=true;syncSendButton();
  try{
    const accepted=command.kind==='migrate'?await runMigrateCommand(command):command.kind==='gateway'?await runGatewayCompact(command.scope,command.instructions):await runNativeCompact(command.scope,undefined,command.instructions);
    if(accepted&&Number.isInteger(revision)&&composerDrafts.load(target,targetHost)?.revision===revision)clearComposerDraft(target,targetHost);
  }finally{sending=false;syncSendButton();}
}
function usesDesktopRuntime(view){return view?.agent==='codex'&&(view.executionTarget||view.executionOwner||'desktop')==='desktop';}
// 网关 CLI / ACP 会在发送时自动连接：未连接只是正常空闲，不算故障，只在输入框占位文字里提示，不占横幅。
// 连接中、连接失败、桌面执行方、终端、只读、归档仍需横幅说明或操作。
function idleConnectsOnSend(view,{desktopQueue=false,terminal=false}={}){return !!view&&!view.connected&&!view.activating&&!view.connecting&&!view.connectionError&&!view.readOnly&&!view.archived&&!desktopQueue&&!terminal&&!usesDesktopRuntime(view);}
// 网关托管的 ACP 包装层（npm 包）版本状态：模型对话框里常显，升级或安装失败
// 时打开该 Agent 的聊天提示一次（同一条失败信息不重复）。
function agentWrapperText(status){
  if(!status)return '';
  if(status.state==='external')return t(status.message||'');
  if(status.state==='pending'||status.state==='checking')return t('正在检查 Agent 包装层版本…');
  const version=[status.package,status.installed].filter(Boolean).join(' ')||t('未安装');
  const pin=status.wanted&&status.wanted!=='latest'&&status.wanted!=='manual'?' · '+t('固定版本 ')+status.wanted:'';
  return t('Agent 包装层：')+version+pin+(status.message?' · '+t(status.message):'');
}
const notifiedWrapperFailures=new Set();
function notifyAgentWrapperFailure(view){
  const status=(view?.agents||[]).find(agent=>agent?.kind===view.agent)?.wrapper;
  if(status?.state!=='failed'||!status.message)return;
  const key=view.agent+'|'+status.message;if(notifiedWrapperFailures.has(key))return;
  notifiedWrapperFailures.add(key);toast(t('Agent 包装层：')+t(status.message));
}
function renderState(view){view=applyPendingQueueOrder(view);state=view;notifyAgentWrapperFailure(view);syncChatStatus(view);if(syncCurrentListTitle(view))renderList();const desktopRuntime=usesDesktopRuntime(view);renderAPKDownload(view.files);renderContextUsage(view);const caps=new Set(view.capabilities||[]);const readOnly=!!view.readOnly;const agentName=BridgeI18n.agentLabel(view.agent,view.agentLabel);$('fork-source').hidden=!view.forkedFrom;$('fork-source').textContent=view.forkedFrom?t('来源会话：')+view.forkedFrom.title:'';
  if($('model-dialog').open&&modelTarget===chatKey()){fastModeControl.sync(view);syncModelSave();}
  acknowledgeVisibleActivity();
  $('chat-title').textContent=currentTeam?currentTeam.name:view.loadingHistory?t('正在读取聊天…'):view.title;$('details-title').textContent=$('chat-title').textContent;$('chat-meta').textContent=(BridgeI18n.agentTag(view.agent,view.agentLabel)?BridgeI18n.agentTag(view.agent,view.agentLabel)+' · ':'')+(view.host==='local'?t('此电脑'):view.hostLabel||t('SSH 主机'))+' · '+(view.cwd||t('电脑上的聊天'));$('chat-context').textContent=chatContextLabel(view);$('chat-context').title=view.cwd||'';$('model-name').textContent=view.model||t('模型');$('model-current').textContent=view.model?t('当前模型：')+view.model:'';$('model-current').hidden=!view.model;$('model-effort').textContent=view.effort?'· '+view.effort:'';$('model-effort').hidden=!view.effort;$('model-button').title=[view.model||t('模型'),view.effort].filter(Boolean).join(' · ');const retrying=view.connected&&view.status==='active'?view.retrying:null;const retryCount=retrying&&retrying.nextAttempt&&retrying.maxAttempts?' '+retrying.nextAttempt+'/'+retrying.maxAttempts:'';
const desktopQueue=view.desktopQueueAvailable&&desktopRuntime&&view.host==='local'&&!readOnly&&!view.connected;
const terminal=view.executionTarget==='terminal'&&!readOnly;
$('open-desktop-chat').hidden=!desktopQueue;
$('reconnect').querySelector('span').textContent=t(desktopQueue||terminal?'接入实时控制':'重新连接');
// 团队视图复用主控会话：空闲回收后历史照常可读、发送会自动重连，不再提示“暂未连接”。
const idleTeamLead=!!currentTeam&&!view.connected&&!view.activating&&!view.connecting&&!view.connectionError&&!desktopQueue&&!terminal&&!readOnly;
const idleAutoConnect=!currentTeam&&idleConnectsOnSend(view,{desktopQueue,terminal});
const composerHint=idleAutoConnect?'继续这条聊天，发送时自动连接…':'继续这条聊天…',composerHintText=t(composerHint);$('message').dataset.i18nPlaceholder=composerHint;if($('message').placeholder!==composerHintText)$('message').placeholder=composerHintText;
const migrationText=migrationNotice(view.migration);$('notice').hidden=!!view.archived||(view.connected||idleTeamLead||idleAutoConnect)&&!migrationText&&!view.terminalWaiting;$('reconnect').hidden=!!view.terminalWaiting;$('notice-text').textContent=migrationText||(view.terminalWaiting?t('电脑终端里的 Claude 正在等你回答或授权。问题在回答之前不会写入会话记录，这里看不到，请回电脑处理。从这里发消息不会回答它。'):view.activating?(desktopRuntime?t('正在自动连接；必要时会在电脑 Codex 中打开此聊天。'):t('正在加载会话，请稍候。')):view.connecting?(desktopRuntime?t('连接桌面中'):t('正在连接 ')+agentName+t(' ，可先阅读历史记录。')):t(view.connectionError)||(desktopQueue?t('可发送普通消息到桌面队列。电脑尚未打开此聊天时，可在此打开。'):terminal?t('终端 Codex CLI 暂未接入实时控制，可在终端继续'):(view.writerReleased?t('会话已空闲释放，发送时会重新连接。'):t(view.executionTarget==='cli'?'发送时会自动连接网关 CLI，可先阅读历史。':'暂未连接，可先阅读历史。'))));const closeMigration=$('close-migration-tracking');closeMigration.hidden=view.migration?.state!=='dispatching'||!view.migration?.requestId;const workingSpan=$('working').querySelector('span');if(workingSpan){workingSpan.textContent=retrying?(retrying.statusCode===429?t('模型服务繁忙（429），正在自动重试'):t('模型请求失败，正在自动重试'))+retryCount+'…':agentName+t(' 正在工作…');workingSpan.title=retrying?.errorMessage||'';}$('history').hidden=view.historyComplete||!view.connected;$('working').hidden=view.status!=='active';$('stop').hidden=view.status!=='active'||!view.connected||readOnly;
  renderExecutionState(view);
  $('composer').classList.toggle('archived',view.archived===true);
  $('archive-notice').hidden=view.archived!==true;
  $('restore-chat').hidden=view.archived!==true;
  const sendMode=view.status==='active'?'queue':'send';$('send-mode').value=sendMode;syncTeamQueueMode($('send-mode').value);
  // Skill 能力常在接入后才出现（历史视图首次发送），此时重新拉取打开聊天时缓存的空目录。
  syncSendButton();const skillsHidden=!caps.has('skills')||readOnly;if(!skillsHidden&&$('skills-button').hidden&&!catalogData.skills?.length&&!catalogTasks.skills){resetSkillCatalog();loadSkills().catch(()=>{});}$('skills-button').hidden=skillsHidden;renderPermissionState();syncSendButton();$('rename-chat').hidden=!!currentTeam||!caps.has('rename');if(!caps.has('skills')&&selectedSkills.size){selectedSkills.clear();renderSkillPills();}workModes.render(view,sendMode,sending);$('message').readOnly=readOnly;$('readonly-hint').hidden=!readOnly;$('readonly-text').textContent=readOnly?t(view.readOnlyHint||'此会话正在桌面 App 中运行，手机端只读；可对消息点「从这里分支」在手机继续；「尝试接入」前请先关闭桌面端该会话'):'';$('readonly-upgrade').hidden=!!view.readOnlyHint;$('work-mode-button').hidden=readOnly;$('attach-button').hidden=readOnly;$('model-button').hidden=readOnly;$('readonly-upgrade').disabled=readOnly&&view.status==='active';$('readonly-upgrade').title=readOnly&&view.status==='active'?t('桌面端正在运行回合；结束后再试'):'';$('composer').classList.toggle('read-only',readOnly);migrateControl?.render(view);renderCompactState();renderApprovals(view.requests);renderQueue(view.submissions||[]);updateSkillSuggestions();syncTeamComposer();syncDocumentTitle();recoverNativeCompaction(view);}
function syncTeamQueueMode(mode){
  if(currentTeam&&(mode==='send'||mode==='queue'))teamChat?.setQueueMode(mode==='queue');
}
function jsonPretty(value){return typeof value==='string'?value:JSON.stringify(value,null,2);}
function approvalRisk(params){
  const command=String(params?.command||'').toLowerCase();
  if(params?.networkApprovalContext||/\b(curl|wget|ssh|scp|rsync|nc|netcat)\b/.test(command))return ['network','网络访问'];
  if(/\b(sudo|rm\s+-rf|chmod\s+777|chown)\b/.test(command))return ['high','高风险操作'];
  if(params?.changes||params?.grantRoot)return ['file','文件修改'];
  if(command)return ['command','命令执行'];
  return null;
}
function assessmentBadge(request){
  const a=request?.assessment;
  if(!a||a.source!=='jev')return null;
  if(a.reason==='assess_failed'){
    // The gateway keeps retrying with longer deadlines while the card waits;
    // the user may answer at any time, whichever comes first wins.
    const box=document.createDocumentFragment();
    if(a.retrying){
      box.append(el('p','approval-risk risk-low',t('Jev 评估超时，正在重试')),el('p','approval-context jev-reason',t('可直接手动确认，不必等待')));
    }else{
      box.append(el('p','approval-risk risk-elevated',t('Jev 评估失败')),el('p','approval-context jev-reason',t('未自动批准：已转人工确认')));
    }
    return box;
  }
  const labels={routine:'常规操作',low:'低风险',elevated:'中风险',high:'高风险'};
  const label=labels[a.riskLabel];
  if(!label)return null;
  let text=t(label)+' · Jev';
  if(a.confidence!=null)text+=' '+Math.round(a.confidence*100)+'%';
  if(a.reversible!=null)text+=a.reversible>=0.5?' · '+t('可撤销'):' · '+t('难以撤销');
  const badge=el('p','approval-risk risk-'+a.riskLabel,text);
  const reason=jevHoldReason(a);
  if(!reason)return badge;
  const box=document.createDocumentFragment();
  box.append(badge,el('p','approval-context jev-reason',t('未自动批准：')+t(reason)));
  return box;
}
// Why an assessed card still waits for a tap; the gateway reports the gate
// that stopped auto-approval (internal/jev/approval.go).
function jevHoldReason(a){
  const pct=value=>Math.round(Number(value||0)*100)+'%';
  switch(a.reason){
    case 'recommend_review':return 'Jev 建议人工查看';
    case 'recommend_decline':return 'Jev 建议拒绝';
    case 'recommend_accept_always':return '永久授权需手动确认';
    case 'negative_sum_over_threshold':return t('风险倾向')+' '+pct(a.negativeSum)+' ≥ '+t('阈值')+' '+pct(a.threshold);
    case 'not_reversible_enough':return t('可撤销性')+' '+pct(a.reversible)+' < 80%';
    case 'no_matching_option':return '卡片没有可匹配的允许选项';
  }
  return '';
}
function riskBadge(request,params){
  const fallback=approvalRisk(params);
  return assessmentBadge(request)||(fallback?el('p','approval-risk '+fallback[0],t(fallback[1])):null);
}
function markRecommendation(button,value,recommend){
  if(!recommend||value!==recommend)return;
  button.classList.add('jev-recommend');
  button.title=t('Jev 建议此选项');
  button.prepend(document.createTextNode('★ '));
}
function approvalRiskRank(request){
  const assessment=request?.assessment;
  if(assessment?.source!=='jev')return 4;
  return ({high:0,elevated:1,low:2,routine:3})[assessment.riskLabel]??4;
}
function orderedApprovals(requests){
  return requests.map((request,index)=>({request,index})).sort((a,b)=>approvalRiskRank(a.request)-approvalRiskRank(b.request)||a.index-b.index).map(entry=>entry.request);
}
function renderApprovals(requests){const stamp=JSON.stringify([BridgeI18n.language(),requests]);if(stamp===approvalStamp)return;approvalStamp=stamp;const container=$('approvals'),previous=new Map([...container.children].map(card=>[card.dataset.request,card])),kept=new Set();let position=0;for(const request of orderedApprovals(requests)){const old=previous.get(String(request.id)),requestStamp=JSON.stringify([BridgeI18n.language(),request]),mount=card=>{card.dataset.request=String(request.id);card.approvalRequest=request;card.requestStamp=requestStamp;kept.add(card);const before=container.children[position++];if(before!==card)container.insertBefore(card,before||null);};if(old?.requestStamp===requestStamp){mount(old);continue;}if(request.method==='desktop/question'){mount(renderDesktopQuestion(request));continue;}if(request.method==='acp/requestInput'&&request.supported){mount(renderAcpInput(request));continue;}if(request.method==='acp/requestPermission'&&request.supported){mount(renderAcpApproval(request));continue;}if(request.supported&&request.params?.computerUse){mount(renderComputerApproval(request));continue;}if(request.method==='item/plan/requestImplementation'&&request.supported){mount(renderPlanApproval(request));continue;}const card=el('section','approval');card.dataset.request=String(request.id);const params=request.params||{}, method=request.method;const heading=method.includes('requestUserInput')?t('Codex 需要你的回复'):method.includes('fileChange')?t('允许修改文件？'):method.includes('commandExecution')?t('允许运行此命令？'):method.includes('permissions')?t('允许本轮权限？'):t('待确认请求');card.append(el('h3','',heading));const controls={};if(!request.supported){card.append(el('p','',params.message||t('请在桌面 App 处理此请求')));mount(card);continue;}const badge=riskBadge(request,params);if(badge)card.append(badge);if(params.reason)card.append(el('p','',params.reason));if(params.command){const command=el('pre','approval-command',jsonPretty(params.command));command.setAttribute('aria-label',t('具体命令'));card.append(command);}if(params.cwd){const cwd=el('p','approval-context');cwd.append(el('span','approval-context-label',t('工作目录：')),document.createTextNode(params.cwd));card.append(cwd);}for(const key of ['changes','grantRoot','permissions','networkApprovalContext'])if(params[key])card.append(el('pre','approval-details',jsonPretty(params[key])));const form=el('form');if(method.includes('requestUserInput')){for(const question of params.questions||[]){const label=el('label','',question.question||question.header||question.id);if(question.options?.length){const select=el('select');select.append(new Option(t('请选择…'),''));for(const option of question.options)select.append(new Option(option.label+(option.description?' — '+option.description:''),option.label));select.append(new Option(t('自行填写'),'__custom__'));label.append(select);const custom=el('textarea');custom.rows=2;custom.hidden=true;custom.placeholder=t('输入你的回复');select.onchange=()=>custom.hidden=select.value!=='__custom__';label.append(custom);controls[question.id]=()=>select.value==='__custom__'?custom.value:select.value;}else{const input=el('textarea');input.rows=2;input.required=true;label.append(input);controls[question.id]=()=>input.value;}form.append(label);}}else if(method==='mcpServer/elicitation/request'){if(params.message)form.append(el('p','',params.message));const schema=params.requestedSchema||{};for(const [key,field] of Object.entries(schema.properties||{})){const label=el('label','',field.title||key);let input;if(field.enum){input=el('select');input.append(new Option(t('请选择…'),''));for(const [i,value] of field.enum.entries())input.append(new Option(field.enumNames?.[i]||String(value),String(value)));}else{input=el('input');input.type=field.type==='boolean'?'checkbox':['number','integer'].includes(field.type)?'number':'text';if(input.type==='number')input.step=field.type==='integer'?'1':'any';}input.required=(schema.required||[]).includes(key)&&input.type!=='checkbox';if(field.description)label.append(el('p','muted',field.description));label.append(input);form.append(label);controls[key]=()=>input.type==='checkbox'?input.checked:input.value===''?undefined:['number','integer'].includes(field.type)?Number(input.value):input.value;}}const actions=el('div','actions'),error=el('p','error');async function submit(response){const id=currentId,host=currentHost;approvalBusy++;setLanguageBusy();const buttons=card.querySelectorAll('button');buttons.forEach(b=>b.disabled=true);error.textContent='';try{await respondToRequest(id,host,request,response);submittedRequestIds.add(request.id);bumpRecency(id,host);toast('已发送回应');card.append(el('p','muted',t('已发送，等待桌面确认…')));}catch(e){error.textContent=t(e.message);buttons.forEach(b=>b.disabled=false);}finally{approvalBusy--;setLanguageBusy();}}const isInput=method.includes('requestUserInput'),isMcp=method==='mcpServer/elicitation/request';const yes=el('button','primary',isInput?t('提交回复'):t('本次允许'));markRecommendation(yes,'accept',request.recommend);yes.type='submit';const available=params.availableDecisions;const canAccept=!available||available.includes('accept');if(isInput||isMcp||canAccept)actions.append(yes);if(!isInput){const no=el('button','secondary',t('拒绝'));if(!isMcp)no.title=t('不执行这一步，Agent 可以换个做法继续');markRecommendation(no,'decline',request.recommend);no.type='button';no.onclick=()=>submit(isMcp?{action:'decline'}:{decision:'decline'});if(!available||available.includes('decline'))actions.append(no);if(method.includes('commandExecution')||method.includes('fileChange')||isMcp){const cancel=el('button','secondary',t(isMcp?'取消':'拒绝并停止'));if(!isMcp)cancel.title=t('不执行这一步，并停止本轮回复');cancel.type='button';cancel.onclick=()=>submit(isMcp?{action:'cancel'}:{decision:'cancel'});if(!available||available.includes('cancel'))actions.append(cancel);}}form.onsubmit=event=>{event.preventDefault();if(isInput){const answers={};for(const [key,get] of Object.entries(controls)){const value=get();if(!value.trim()){error.textContent=t('请回答所有问题');return;}answers[key]=[value];}submit({answers});}else if(isMcp){const content={};for(const [key,get] of Object.entries(controls)){const value=get();if(value!==undefined)content[key]=value;}submit({action:'accept',content});}else submit({decision:'accept'});};form.append(actions,error);card.append(form);if(submittedRequestIds.has(request.id)){card.querySelectorAll('button').forEach(button=>button.disabled=true);card.append(el('p','muted',t('已发送，等待桌面确认…')));}mount(card);}for(const card of [...container.children])if(!kept.has(card)){card.planReviewDestroy?.();card.remove();}}
function renderComputerApproval(request){
  const id=currentId,host=currentHost,card=el('section','approval'),computer=request.params.computerUse;
  card.dataset.request=String(request.id);card.append(el('h3','',t('允许使用电脑应用？')),el('p','',computer.app));
  if(request.params.message)card.append(el('p','',request.params.message));
  const badge=riskBadge(request,{});if(badge)card.append(badge);
  const actions=el('div','actions'),error=el('p','error');card.append(actions,error);
  let busy=submittedRequestIds.has(request.id);
  async function submit(response){
    if(busy)return;busy=true;approvalBusy++;setLanguageBusy();actions.querySelectorAll('button').forEach(b=>b.disabled=true);error.textContent='';
    try{await respondToRequest(id,host,request,response);bumpRecency(id,host);if(id===currentId&&host===currentHost)submittedRequestIds.add(request.id);card.append(el('p','muted',t('已发送，等待桌面确认…')));}
    catch(e){error.textContent=t(e.message);busy=false;actions.querySelectorAll('button').forEach(b=>b.disabled=false);}
    finally{approvalBusy--;setLanguageBusy();}
  }
  function choice(label,response,tag,primary=false){const button=el('button',primary?'primary':'secondary',t(label));markRecommendation(button,tag,request.recommend);button.type='button';button.disabled=busy;button.onclick=()=>submit(response);actions.append(button);}
  if(computer.persistModes.includes('always'))choice('始终允许',{action:'accept',persist:'always'},'always');
  choice('拒绝',{action:'decline'},'decline');
  if(computer.persistModes.includes('session'))choice('允许此对话',{action:'accept',persist:'session'},'session',true);
  else choice('本次允许',{action:'accept'},'once',true);
  return card;
}
// 电脑上的 Agent 客户端在提问或等确认计划：网关只读得到内容，答案只能在那边给，所以没有任何按钮。
function renderDesktopQuestion(request){
  const plan=request.params?.planContent,card=el('section','approval '+(plan?'plan-approval':'desktop-question'));
  card.dataset.request=String(request.id);
  card.append(el('h3','',BridgeI18n.agentLabel(state?.agent,state?.agentLabel)+t(plan?' 正在电脑上等你确认计划':' 正在电脑上等你回答')),el('p','muted',t(plan?'请回电脑上确认。从这里发消息不会批准或退回这份计划。':'请回电脑上回答。从这里发消息不会回答这个问题。')));
  if(plan){
    const details=el('details'),content=el('div','plan-content');
    renderMarkdown(content,plan,[],()=>null);details.append(el('summary','',t('查看计划')),content);card.append(details);
    const operations=planOperations(request.params);if(operations)card.append(operations);
    return card;
  }
  for(const question of request.params?.questions||[]){
    const item=el('div','desktop-question-item'),label=[question.header,question.multiSelect?t('可多选'):''].filter(Boolean).join(' · ');
    if(label)item.append(el('p','desktop-question-label',label));
    item.append(el('p','desktop-question-text',question.question));
    if(question.options?.length){
      const list=el('ul');
      for(const option of question.options){
        const entry=el('li','',option.label);
        if(option.description)entry.append(el('span','',option.description));
        list.append(entry);
      }
      item.append(list);
    }
    card.append(item);
  }
  return card;
}
function renderAcpApproval(request){
  const id=currentId,host=currentHost,card=el('section','approval'),params=request.params||{};
  // kimi's AskUserQuestion arrives as a permission request whose options are
  // the answer choices: draw it as a question card, not a risk prompt.
  const question=!!params.question;
  const heading=question?t('Agent 提问你'):t('权限请求'),planText=typeof params.planContent==='string'?params.planContent:'',text=params.text||planText||(params.title||'');
  let planRoot=null;
  card.dataset.request=String(request.id);card.append(el('h3','',heading));
  const versionBadge=planText?window.BridgePlanReview?.versionBadge(params):null;if(versionBadge)card.append(versionBadge);
  const loadHistory=planText&&window.BridgePlanReview?window.BridgePlanReview.memo(()=>api(sessionUrl(id,'plans',host)+'&planId='+encodeURIComponent(params.planId)+'&agent='+encodeURIComponent(state?.agent||''))):null;
  const history=loadHistory?window.BridgePlanReview.historyDetails(params,loadHistory,(node,text)=>renderMarkdown(node,text,[],()=>null)):null;if(history)card.append(history);
  if(text&&text!==heading){const body=el('div','approval-markdown');renderMarkdown(body,text,[],()=>null);card.append(body);if(planText)planRoot=body;}
  if(planText&&planText!==text){const details=el('details','approval-plan'),summary=el('summary','',t('查看计划')),content=el('div','plan-content');renderMarkdown(content,planText,[],()=>null);details.append(summary,content);card.append(details);planRoot=content;}
  const operations=planOperations(params);if(operations)card.append(operations);
  const revisionDiff=planText?window.BridgePlanReview?.diffDetails(params):null;if(revisionDiff)card.append(revisionDiff);
  const previousFeedback=loadHistory?window.BridgePlanReview.previousFeedbackDetails(params,loadHistory,()=>planRoot?.textContent||planText):null;if(previousFeedback)card.append(previousFeedback);
  const badge=question?null:riskBadge(request,params);if(badge)card.append(badge);
  if(!question&&params.command&&!planText){const command=el('pre','approval-command',params.command);command.setAttribute('aria-label',t('具体命令'));card.append(command);}
  const options=params.options||[],actions=el('div','actions'),error=el('p','error');
  const feedback=options.some(option=>option.id==='plan_revise')?el('textarea'):null;
  if(feedback){const label=el('label','',t('修改意见（可选）'));feedback.rows=3;feedback.maxLength=20000;label.append(feedback);card.append(label);}
  const review=planRoot&&feedback?window.BridgePlanReview?.reviewer({root:planRoot,textarea:feedback,params,storageKey:'plan-review:'+chatKey(id,host)+':'+request.id,notify:message=>toast(message)}):null;
  if(review)card.append(review.element);
  card.append(actions,error);
  let busy=submittedRequestIds.has(request.id);
  async function submit(response,extra){
    if(busy)return;busy=true;approvalBusy++;setLanguageBusy();actions.querySelectorAll('button').forEach(b=>b.disabled=true);error.textContent='';
    try{const result=await respondToRequest(id,host,request,response,extra);review?.clear();bumpRecency(id,host);if(id===currentId&&host===currentHost)submittedRequestIds.add(request.id);card.append(el('p','muted',t('已发送，等待桌面确认…')));if(result?.warning)error.textContent=result.warning;}
    catch(e){error.textContent=t(e.message);busy=false;actions.querySelectorAll('button').forEach(b=>b.disabled=false);}
    finally{approvalBusy--;setLanguageBusy();}
  }
  let firstAllow=true;
  for(const option of options){
    const allow=String(option.kind||'').includes('allow');
    const label=question&&!allow&&/^skip$/i.test(option.label||'')?t('跳过'):(option.label||option.id);
    const button=el('button',allow&&firstAllow?'primary':'secondary',label);
    if(allow)firstAllow=false;
    markRecommendation(button,option.id,request.recommend);
    button.type='button';button.disabled=busy;button.onclick=()=>{
      if(option.id!=='plan_revise'){submit({optionId:option.id});return;}
      const text=feedback.value;
      if(review){const problem=review.validate(text);if(problem){error.textContent=problem;return;}submit({optionId:option.id,text:review.format(text)},{planFeedback:review.payload(text)});return;}
      if(!text.trim()){error.textContent=t('请填写修改意见');feedback.focus();return;}
      submit({optionId:option.id,text:window.BridgePlanReview?window.BridgePlanReview.formatFeedback(text,params):text});
    };actions.append(button);
  }
  const cancel=el('button','secondary',t('取消'));cancel.type='button';cancel.disabled=busy;cancel.onclick=()=>submit({cancel:true});actions.append(cancel);
  if(busy)card.append(el('p','muted',t('已发送，等待桌面确认…')));
  if(review)card.planReviewDestroy=review.destroy;
  return card;
}
function planOperations(params){
  if(!Array.isArray(params.allowedPrompts)||!params.allowedPrompts.length)return null;
  const details=el('details','approval-plan-operations'),summary=el('summary','',t('请求允许的操作')+' ('+params.allowedPrompts.length+')'),list=el('ul');
  for(const value of params.allowedPrompts){
    const prompt=typeof value?.prompt==='string'?value.prompt:'';
    const tool=typeof value?.tool==='string'?value.tool:'';
    list.append(el('li','',(prompt||JSON.stringify(value))+(tool?' ('+tool+')':'')));
  }
  details.append(summary,list);
  return details;
}
function renderAcpInput(request){
  // ACP elicitation form: the agent (AskUserQuestion-style) asks the user to
  // answer structured questions; every wrapper field type maps to one control.
  const id=currentId,host=currentHost,card=el('section','approval'),params=request.params||{};
  card.dataset.request=String(request.id);card.append(el('h3','',t('Agent 需要你的回复')));
  if(params.message)card.append(el('p','',params.message));
  const form=el('form'),schemaForm=BridgeSchemaForm.build(params.schema||{},{t});
  form.append(...schemaForm.fields);
  const actions=el('div','actions'),error=el('p','error');
  let busy=submittedRequestIds.has(request.id);
  async function submit(response){
    if(busy)return;busy=true;approvalBusy++;setLanguageBusy();actions.querySelectorAll('button').forEach(b=>b.disabled=true);error.textContent='';
    try{await respondToRequest(id,host,request,response);bumpRecency(id,host);if(id===currentId&&host===currentHost)submittedRequestIds.add(request.id);card.append(el('p','muted',t('已发送，等待桌面确认…')));}
    catch(e){error.textContent=t(e.message);busy=false;actions.querySelectorAll('button').forEach(b=>b.disabled=false);}
    finally{approvalBusy--;setLanguageBusy();}
  }
  const yes=el('button','primary',t('提交回答'));yes.type='submit';yes.disabled=busy;
  const no=el('button','secondary',t('拒绝'));no.type='button';no.disabled=busy;no.onclick=()=>submit({action:'decline'});
  const cancel=el('button','secondary',t('取消'));cancel.type='button';cancel.disabled=busy;cancel.onclick=()=>submit({action:'cancel'});
  actions.append(yes,no,cancel);
  form.onsubmit=event=>{event.preventDefault();const answer=schemaForm.collect();if(answer.missing){error.textContent=t('请填写所有必填项');return;}submit({action:'accept',content:answer.content});};
  form.append(actions,error);card.append(form);
  if(busy)card.append(el('p','muted',t('已发送，等待桌面确认…')));
  return card;
}
function renderPlanApproval(request){
  const id=currentId,host=currentHost,key=chatKey(id,host),card=el('section','approval plan-approval');
  card.dataset.request=String(request.id);card.append(el('h3','',t('计划已就绪')));
  const versionBadge=window.BridgePlanReview?.versionBadge(request.params);if(versionBadge)card.append(versionBadge);
  const loadHistory=window.BridgePlanReview?.memo(()=>api(sessionUrl(id,'plans',host)+'&planId='+encodeURIComponent(request.params.planId)+'&agent='+encodeURIComponent(state?.agent||'')));
  const history=loadHistory?window.BridgePlanReview.historyDetails(request.params,loadHistory,(node,text)=>renderMarkdown(node,text,[],()=>null)):null;if(history)card.append(history);
  const details=el('details'),summary=el('summary','',t('查看计划')),content=el('div','plan-content');
  renderMarkdown(content,request.params.planContent||'',[],()=>null);details.append(summary,content);card.append(details);
  const revisionDiff=window.BridgePlanReview?.diffDetails(request.params);if(revisionDiff)card.append(revisionDiff);
  const previousFeedback=loadHistory?window.BridgePlanReview.previousFeedbackDetails(request.params,loadHistory,()=>content.textContent||request.params.planContent||''):null;if(previousFeedback)card.append(previousFeedback);
  const label=el('label','',t('修改意见（可选）')),input=el('textarea');input.rows=2;input.maxLength=20000;label.append(input);card.append(label);
  const review=window.BridgePlanReview?.reviewer({root:content,textarea:input,params:request.params,storageKey:'plan-review:'+key+':'+request.id,notify:message=>toast(message),onChange:()=>updateActions()});
  if(review)card.append(review.element);
  const actions=el('div','actions'),yes=el('button','primary',t('按照当前规划结果执行')),revise=el('button','secondary',t('按照修改意见继续规划')),error=el('p','error');
  yes.type=revise.type='button';actions.append(yes,revise);card.append(actions,error);
  let busy=submittedRequestIds.has(request.id);
  function updateActions(){
    const hasFeedback=!!input.value.trim()||!!review?.count();
    yes.disabled=busy||hasFeedback;revise.disabled=busy||!hasFeedback;
    yes.className=hasFeedback?'secondary':'primary';revise.className=hasFeedback?'primary':'secondary';
  }
  input.oninput=updateActions;updateActions();
  async function submit(action){
    if(busy)return;
    if(action==='implement'&&(input.value.trim()||review?.count())){updateActions();return;}
    if(action==='revise'){
      const problem=review?review.validate(input.value):input.value.trim()?'':t('请填写修改意见');
      if(problem){error.textContent=problem;return;}
    }
    const response=action==='implement'?{action}:{action,text:review?review.format(input.value):input.value};
    busy=true;approvalBusy++;setLanguageBusy();yes.disabled=revise.disabled=true;error.textContent='';
    try{
      const result=await respondToRequest(id,host,request,response);
      if(result?.status!=='unknown')review?.clear();
      if(currentId!==id||currentHost!==host)return;
      bumpRecency(id,host);submittedRequestIds.add(request.id);
      if(result.status==='unknown'){error.textContent=t('发送结果尚未确认，请查看会话后再操作。');return;}
      workModes.selection=action==='implement'?'default':'plan';sessionStorage.setItem('work-mode:'+key,workModes.selection);workModes.render();
      card.append(el('p','muted',t('已发送，等待桌面确认…')));
    }catch(e){if(currentId===id&&currentHost===host){error.textContent=t(e.message);busy=false;updateActions();}}
    finally{approvalBusy--;setLanguageBusy();}
  }
  yes.onclick=()=>submit('implement');revise.onclick=()=>submit('revise');
  card.planReviewDestroy=review?.destroy;return card;
}
async function ignoreSubmission(value){
  const result=await api('/api/accounts/ignore-submission',value);
  const key='pending:'+chatKey(value.threadId,value.host);
  window.BridgePendingCommands.remove(key,value.submissionId);
  try{if(JSON.parse(sessionStorage.getItem(key))?.id===value.submissionId)sessionStorage.removeItem(key);}catch{}
  if(currentId===value.threadId&&currentHost===value.host&&state){state.submissions=(state.submissions||[]).filter(row=>row.id!==value.submissionId);renderQueue(state.submissions);}
  return result;
}
function renderQueueAttachments(row,target,host){
  if(!row.attachments?.length)return null;
  const root=el('div','queue-attachments');
  row.attachments.forEach((name,index)=>{
    const id=row.attachmentIds?.[index];
    if(!id||!/\.(?:png|jpe?g|gif|webp)$/i.test(name)){root.append(el('small','queue-attachment-name muted',name));return;}
    const source=BridgeConnection.url(sessionUrl(target,'uploads/'+encodeURIComponent(id)+'/preview',host)),original=source+'&variant=original';
    const link=el('a','queue-attachment-image');link.href=original;link.target='_blank';link.rel='noopener';link.dataset.imagePreview=original;link.dataset.imageName=name;
    const image=el('img','attachment-image');image.alt=name;image.loading='lazy';image.decoding='async';image.src=source;
    image.onerror=()=>link.replaceWith(el('small','queue-attachment-name muted',name));
    link.append(image,el('small','queue-attachment-name',name));root.append(link);
  });
  return root;
}
let queueOrderSync=null;
let queueOrderRequest=Promise.resolve();
function uniqueQueueRows(rows){
  const seen=new Set();
  return rows.filter(row=>{if(seen.has(row.id))return false;seen.add(row.id);return true;});
}
function moveQueueRows(rows,id,beforeID){
  const from=rows.findIndex(row=>row.id===id);if(from<0||beforeID===id)return rows;
  const next=[...rows],moving=next.splice(from,1)[0];
  const at=beforeID?next.findIndex(row=>row.id===beforeID):next.length;
  if(at<0)return rows;
  next.splice(at,0,moving);
  return next.every((row,index)=>row===rows[index])?rows:next;
}
function applyQueueOrder(rows,order){
  const rank=new Map(order.filter(row=>row.status==='queued').map((row,index)=>[row.id,index]));
  const queued=rows.map((row,index)=>({row,index})).filter(item=>item.row.status==='queued').sort((a,b)=>{
    const ar=rank.has(a.row.id)?rank.get(a.row.id):rank.size+a.index,br=rank.has(b.row.id)?rank.get(b.row.id):rank.size+b.index;
    return ar-br||a.index-b.index;
  });
  const next=[...rows];let index=0;
  for(let at=0;at<next.length;at++)if(next[at].status==='queued')next[at]=queued[index++].row;
  return next;
}
function queueOrderMatches(rows,order){
  const actual=uniqueQueueRows(rows).filter(row=>row.status==='queued').map(row=>row.id),expected=uniqueQueueRows(order).filter(row=>row.status==='queued').map(row=>row.id);
  const expectedSet=new Set(expected),actualSet=new Set(actual),actualExpected=actual.filter(id=>expectedSet.has(id)),expectedActual=expected.filter(id=>actualSet.has(id));
  return actualExpected.length===expectedActual.length&&actualExpected.every((id,index)=>id===expectedActual[index]);
}
function applyPendingQueueOrder(view){
  const pending=queueOrderSync;
  if(!pending||currentId!==pending.target||currentHost!==pending.host)return view;
  const rows=view.submissions||[];pending.serverRows=rows;
  if(pending.synced&&queueOrderMatches(rows,pending.next)){queueOrderSync=null;return view;}
  return {...view,submissions:applyQueueOrder(rows,pending.next)};
}
async function reorderQueuedMessage(id,beforeID,target,host){
  if(!state||currentId!==target||currentHost!==host)return;
  const previous=state.submissions||[],next=moveQueueRows(previous,id,beforeID);if(next===previous)return;
  const prior=queueOrderSync,serverRows=prior?.target===target&&prior?.host===host?prior.serverRows:previous;
  const pending={target,host,next,serverRows,synced:false};queueOrderSync=pending;
  state.submissions=next;renderQueue(next);
  const request=queueOrderRequest.catch(()=>{}).then(()=>api(sessionUrl(target,'queue',host),{id,action:'reorder',beforeId:beforeID}));
  queueOrderRequest=request;
  try{
    await request;
    if(queueOrderSync===pending){
      pending.synced=true;
      if(queueOrderMatches(pending.serverRows,next)){
        queueOrderSync=null;
        if(currentId===target&&currentHost===host&&state){state.submissions=pending.serverRows;renderQueue(pending.serverRows);}
      }
    }
    toast(t('排队顺序已更新'));
  }catch(error){
    if(queueOrderSync===pending){
      queueOrderSync=null;
      if(currentId===target&&currentHost===host&&state){state.submissions=pending.serverRows;renderQueue(pending.serverRows);}
    }
    toast(error.message);
  }
}
function queueDropBeforeID(sourceID,clientY){
  const cards=[...$('queued').querySelectorAll('.queue-card[data-queue-id]')].filter(card=>card.dataset.queueId!==sourceID);
  for(const card of cards){const rect=card.getBoundingClientRect();if(clientY<rect.top+rect.height/2)return card.dataset.queueId;}
  return '';
}
function bindQueueDrag(handle,card,row,target,host){
  let dragging=false,beforeID=null;
  const clearIndicators=()=>$('queued').querySelectorAll('.queue-drop-before,.queue-drop-after').forEach(item=>item.classList.remove('queue-drop-before','queue-drop-after'));
  handle.onpointerdown=event=>{
    if(event.button!==0)return;
    event.preventDefault();dragging=true;beforeID=null;card.classList.add('queue-dragging');handle.setPointerCapture?.(event.pointerId);
    handle.onpointermove=moveEvent=>{
      if(!dragging)return;event.preventDefault();beforeID=queueDropBeforeID(row.id,moveEvent.clientY);clearIndicators();
      const cards=[...$('queued').querySelectorAll('.queue-card[data-queue-id]')].filter(item=>item!==card);
      const dropCard=beforeID?cards.find(item=>item.dataset.queueId===beforeID):cards[cards.length-1];
      dropCard?.classList.add(beforeID?'queue-drop-before':'queue-drop-after');
    };
    handle.onpointerup=handle.onpointercancel=finishEvent=>{
      if(!dragging)return;dragging=false;card.classList.remove('queue-dragging');clearIndicators();
      if(handle.hasPointerCapture?.(finishEvent.pointerId))handle.releasePointerCapture(finishEvent.pointerId);
      handle.onpointermove=handle.onpointerup=handle.onpointercancel=null;
      if(finishEvent.type==='pointerup'&&beforeID!==null)reorderQueuedMessage(row.id,beforeID,target,host);
    };
  };
  handle.onkeydown=event=>{
    if(event.key!=='ArrowUp'&&event.key!=='ArrowDown')return;
    const queued=uniqueQueueRows(state?.submissions||[]).filter(item=>item.status==='queued'),index=queued.findIndex(item=>item.id===row.id);
    if(index<0||(event.key==='ArrowUp'&&index===0)||(event.key==='ArrowDown'&&index===queued.length-1))return;
    event.preventDefault();
    const beforeID=event.key==='ArrowUp'?queued[index-1].id:(queued[index+2]?.id||'');
    reorderQueuedMessage(row.id,beforeID,target,host);
  };
}
const composerSendsInFlight=new Set();
function renderQueue(rows){
  $('queued').replaceChildren();
  const target=currentId,host=currentHost;
  try{
    const local=window.BridgePendingCommands.records('pending:'+chatKey(target,host)).filter(({payload})=>!composerSendsInFlight.has(payload.id));
    rows=[...rows,...local.map(({payload,auto,expired})=>({id:payload.id,text:payload.text,status:auto?'outbox':'unknown',expired:!!expired,localPending:true,attachmentIds:(payload.attachments||[]).map(item=>typeof item==='string'?item:item.id)}))];
  }catch(error){$('send-error').textContent=t(error.message);}
  const previews=localSends.get(chatKey(target,host));
  for(const row of uniqueQueueRows(rows)){
    if(row.internalTask||previews?.has(row.id))continue;
    const card=el('div','queue-card');
    if(row.status==='waiting_input'&&row.input){
      renderWaitingInput(card,row,target,host);
      $('queued').append(card);
      continue;
    }
    const reply=row.text.startsWith('<send_user_message_question_reply>');
    const failed=row.status==='failed';
    const title=el('strong','',failed?t('发送失败：')+t(row.error||row.lastQueueError||'Agent 拒绝了这条消息'):row.status==='queued'?t(row.waitForCompletion?'等待当前任务完成':'等待派发'):row.status==='outbox'?t('连上后自动发送'):row.expired?t('断开太久，未自动发送，请检查聊天记录后重试'):t('发送结果待确认'));
    if(row.status==='queued'){
      card.dataset.queueId=row.id;
      const handle=el('button','queue-drag-handle','↕');handle.type='button';handle.title=t('拖拽排序（也可用上下方向键）');handle.setAttribute('aria-label',t('拖拽排序'));
      const heading=el('div','queue-card-heading');heading.append(handle,title);card.append(heading);bindQueueDrag(handle,card,row,target,host);
    }else card.append(title);
    const message=el('p','',reply?t('问题回复'):row.text);
    if(row.status==='unknown'&&!reply){
      const details=el('details','queue-message-details');
      details.append(el('summary','',t('查看原文')),message);
      card.append(details);
    }else card.append(message);
    const attachments=renderQueueAttachments(row,target,host);if(attachments)card.append(attachments);
    if(row.localPending){
      const actions=el('div','queue-actions'),retry=el('button','plain',t('重试发送')),remove=el('button','plain',t('移除本地记录'));
      retry.onclick=()=>retryLocalSubmission(row,target,host);
      remove.onclick=()=>{
        if(!window.confirm(t('忽略只会移除未确认提示，不会撤回或重发消息。请先检查聊天记录。')))return;
        window.BridgePendingCommands.remove('pending:'+chatKey(target,host),row.id);
        if(currentId===target&&currentHost===host)renderQueue(state?.submissions||[]);
      };
      actions.append(retry,remove);card.append(actions);
    }else if(row.status==='queued'||failed){
      const sendLabel=failed?t('重试发送'):t('立即发送');
      const actions=el('div','queue-actions');
      const sendNow=el('button','plain',sendLabel);
      sendNow.disabled=switchingExecution;
      sendNow.onclick=async()=>{
        if(switchingExecution)return;
        sendNow.disabled=true;
        startLocalSend(target,host,row);
        try{
          const result=await api(sessionUrl(target,'queue',host),{id:row.id,action:'send'});
          finishLocalSend(target,host,row.id,result);
          if(currentId===target&&currentHost===host&&state){
            state.submissions=(state.submissions||[]).filter(item=>item.id!==row.id);
            if(result.status==='unknown')state.submissions.push({...row,status:'unknown'});
            renderQueue(state.submissions);
          }
          toast(result.status==='unknown'?t('发送结果待确认'):result.desktopQueueId?t('已提交到桌面队列'):failed?t('已重试发送'):t('已立即发送'));
        }catch(e){finishLocalSend(target,host,row.id);if(currentId===target&&currentHost===host&&state)renderQueue(state.submissions||[]);sendNow.disabled=false;toast(e.message);}
      };
      actions.append(sendNow);
      if(failed&&state?.writerConflict&&state.executionTarget==='cli'&&state.executionSwitchSupported&&host==='local'&&!currentTeam&&!row.internalTask&&!/^\/compact(?:\s|$)/.test(row.text)&&(!row.workMode||row.workMode==='default')){
        const desktopRetry=el('button','plain',t('交给桌面并重试'));
        desktopRetry.disabled=switchingExecution;
        desktopRetry.onclick=async()=>{
          if(switchingExecution)return;
          desktopRetry.disabled=true;sendNow.disabled=true;
          try{
            const changed=await switchExecution('desktop');
            if(currentId!==target||currentHost!==host)return;
            if(changed)await sendNow.onclick();
            else toast($('execution-error').textContent||t('执行方未切换，消息未重试'));
          }finally{
            if(currentId===target&&currentHost===host&&state)renderQueue(state.submissions||[]);
          }
        };
        actions.append(desktopRetry);
      }
      if(row.editable!==false){
        const edit=el('button','plain',t('修改'));
        edit.onclick=()=>openQueueEditor(row,target,host);
        actions.append(edit);
      }
      const remove=el('button','plain',t('删除'));
      remove.onclick=async()=>{
        remove.disabled=true;
        try{
          await api(sessionUrl(target,'queue',host),{id:row.id,action:'delete'});
          if(currentId===target&&currentHost===host&&state){state.submissions=(state.submissions||[]).filter(item=>item.id!==row.id);renderQueue(state.submissions);}
          toast(t('已删除排队消息'));
        }catch(e){remove.disabled=false;toast(e.message);}
      };
      actions.append(remove);card.append(actions);
    }else if(row.status==='cancelled'||row.status==='ignored'){
      card.append(el('p','muted',t(row.status==='cancelled'?'消息已取消，草稿已保留':'此消息已忽略，草稿已保留')));
    }else{
      card.append(el('p','muted',t('请检查聊天记录。网关不会自动重发这条消息。')));
      const ignore=el('button','plain',t('忽略'));
      ignore.onclick=async()=>{
        if(!window.confirm(t('忽略只会移除未确认提示，不会撤回或重发消息。请先检查聊天记录。')))return;
        ignore.disabled=true;
        try{accountsPanel?.accept(await ignoreSubmission({threadId:target,submissionId:row.id,host}));toast('已忽略未确认记录');}
        catch(e){ignore.disabled=false;toast(e.message);}
      };card.append(ignore);
    }
    $('queued').append(card);
  }
}
// These previews are UI-only. The native timeline replaces them by requestId,
// independently of whether the stream or the HTTP reply arrives first.
const localSends=new Map();
function renderLocalSends(){
  const root=$('local-sends'),rows=localSends.get(chatKey());
  root.replaceChildren();
  for(const row of rows?.values()||[]){
    if(row.observed||chatTimeline?.showsUserSubmission(row.id))continue;
    const card=el('div','message user local-send-feedback');card.dataset.submissionId=row.id;
    if(row.text)card.append(el('div','message-body',row.text));
    const files=renderQueueAttachments(row,currentId,currentHost);if(files)card.append(files);
    const label=el('small','send-feedback-status',t(row.label));label.setAttribute('role','status');
    card.append(label);root.append(card);
  }
}
function startLocalSend(target,host,row){
  if(!state||currentId!==target||currentHost!==host||host!=='local'||state.agent!=='codex'||currentTeam||row.internalTask||row.shellCommand||row.workMode==='goal')return;
  if(chatTimeline?.hasUserSubmission(row.id))return;
  const key=chatKey(target,host);
  if(!localSends.has(key))localSends.set(key,new Map());
  localSends.get(key).set(row.id,{...row,label:'正在提交…'});
  renderLocalSends();renderQueue(state.submissions||[]);chatTimeline?.jumpBottom();
}
function finishLocalSend(target,host,id,result){
  const key=chatKey(target,host),rows=localSends.get(key),row=rows?.get(id);
  if(!row)return;
  if(result&&submissionReceiptStatus(result)==='accepted'&&!row.observed){
    row.label=result.desktopQueueId?'已进入桌面队列，等待执行':result.steered?'已补充到当前任务':'已接收，正在同步聊天记录';
    if(currentId===target&&currentHost===host){
      const label=$('local-sends').querySelector(`[data-submission-id="${CSS.escape(id)}"] .send-feedback-status`);
      if(label)label.textContent=t(row.label);
    }
  }else{
    rows.delete(id);if(!rows.size)localSends.delete(key);
    if(currentId===target&&currentHost===host)renderLocalSends();
  }
}
let localSendError;
function reconcileLocalSends(target,host,ids,shown=[]){
  const key=chatKey(target,host),rows=localSends.get(key);
  const observed=new Set(ids);
  // 合成行只证明时间线已画出这条消息，不结清待确认记录；预览照样让位，重绘时按时间线过滤。
  let previewsChanged=!!rows?.size;
  for(const id of observed){
    const row=rows?.get(id);
    if(!row||row.observed)continue;
    if(row.label==='正在提交…')row.observed=true;
    else rows.delete(id);
    previewsChanged=true;
  }
  if(rows&&!rows.size)localSends.delete(key);
  if(currentId!==target||currentHost!==host)return;
  if(previewsChanged)renderLocalSends();
  if(host!=='local'||state?.agent!=='codex'||currentTeam)return;
  const pending=window.BridgePendingCommands,context='pending:'+key;
  let reconciled=false;
  try{
    for(const record of pending.records(context)){
      const {payload}=record;
      if(!observed.has(payload.id)||payload.teamId||payload.workMode==='goal')continue;
      pending.remove(context,payload.id);
      const preview=rows?.get(payload.id);
      if(preview)preview.reconciled=true;
      reconciled=true;
      clearAcceptedComposer(target,host,record);
      attachments.clear(key,(payload.attachments||[]).map(item=>typeof item==='string'?item:item.id));
      if(localSendError?.key===key&&localSendError.id===payload.id){
        if($('send-error').textContent===localSendError.text)$('send-error').textContent='';
        localSendError=null;
      }
    }
  }catch(error){$('send-error').textContent=t(error.message);}
  if(reconciled){
    window.BridgeOutbox?.sent();BridgeTransport.expect?.();
    bumpRecency(target,host);renderQueue(state.submissions||[]);syncSendButton();
  }
}
function finishObservedLocalSend(target,host,id){
  if(!localSends.get(chatKey(target,host))?.get(id)?.reconciled)return false;
  finishLocalSend(target,host,id);
  return true;
}
function showLocalSendError(key,id,text){
  localSendError={key,id,text};
  $('send-error').textContent=text;
}
// waiting_input 任务卡：复用排队消息区域，展示问题、过期时间与恢复状态。
function renderWaitingInput(card,row,target,host){
  card.append(el('strong','',t('等待补充信息')),el('p','',row.input.summary||row.text));
  const form=el('form'),controls={};
  for(const question of row.input.questions||[]){
    const label=el('label','',question.question+(question.required===false?t('（可选）'):''));
    const input=el('textarea');input.rows=2;input.maxLength=question.maxLength||20000;
    label.append(input);form.append(label);controls[question.id]=input;
  }
  const actions=el('div','queue-actions'),error=el('p','error');
  const submit=el('button','plain',t('提交并恢复任务'));submit.type='submit';
  const remove=el('button','plain',t('取消任务'));remove.type='button';
  remove.onclick=async()=>{
    remove.disabled=true;
    try{
      await api(sessionUrl(target,'queue',host),{id:row.id,action:'delete'});
      if(currentId===target&&currentHost===host&&state){state.submissions=(state.submissions||[]).filter(item=>item.id!==row.id);renderQueue(state.submissions);}
      toast(t('已取消任务'));
    }catch(e){remove.disabled=false;toast(e.message);}
  };
  actions.append(submit,remove);form.append(actions,error);
  form.onsubmit=async event=>{
    event.preventDefault();
    const answers={};
    for(const question of row.input.questions||[])answers[question.id]=controls[question.id].value;
    for(const question of row.input.questions||[])
      if(question.required!==false&&!answers[question.id].trim()){error.textContent=t('请回答所有问题');return;}
    submit.disabled=true;error.textContent='';
    try{
      const result=await api(sessionUrl(target,'input',host),{id:row.id,answers,version:row.input.version});
      toast(result.status==='duplicate'?t('回答已提交过，任务恢复中'):t('已提交，等待恢复'));
      card.append(el('p','muted',t('已提交，等待恢复')));
    }catch(e){error.textContent=t(e.message);submit.disabled=false;}
  };
  card.append(form);
  if(row.input.expiresAt)card.append(el('small','muted',t('过期时间：')+new Date(row.input.expiresAt*1000).toLocaleString(BridgeI18n.locale())));
}
function openQueueEditor(row,target,host){
  let dialog=$('queue-edit-dialog');
  if(!dialog){
    dialog=document.createElement('dialog');dialog.id='queue-edit-dialog';dialog.className='picker';
    dialog.setAttribute('aria-labelledby','queue-edit-heading');
    dialog.innerHTML='<div class="picker-head"><h2 id="queue-edit-heading"></h2><form method="dialog"><button class="icon-button" type="submit" aria-label="关闭">×</button></form></div><div class="picker-body"><form><textarea rows="8" maxlength="100000" aria-label="排队消息"></textarea><p class="error" role="alert"></p><button class="primary" type="submit"></button></form></div>';
    document.body.append(dialog);
    dialog.querySelector('.picker-body form').onsubmit=async event=>{
      event.preventDefault();
      const targetInfo=dialog.queueTarget;if(!targetInfo)return;
      const text=dialog.querySelector('textarea').value;
      if(!text.trim()){dialog.querySelector('.error').textContent=t('请输入消息');return;}
      const submit=dialog.querySelector('.picker-body button[type=submit]');submit.disabled=true;dialog.querySelector('.error').textContent='';
      try{
        const result=await api(sessionUrl(targetInfo.thread,'queue',targetInfo.host),{id:targetInfo.id,action:'edit',text});
        if(currentId===targetInfo.thread&&currentHost===targetInfo.host&&state){
          const item=(state.submissions||[]).find(entry=>entry.id===targetInfo.id);
          if(item)item.text=result.text;
          renderQueue(state.submissions||[]);
        }
        dialog.close();toast(t('排队消息已修改'));
      }catch(error){dialog.querySelector('.error').textContent=t(error.message);submit.disabled=false;}
    };
  }
  dialog.queueTarget={id:row.id,thread:target,host};
  dialog.querySelector('h2').textContent=t('修改排队消息');
  dialog.querySelector('.icon-button').setAttribute('aria-label',t('关闭'));
  dialog.querySelector('textarea').setAttribute('aria-label',t('排队消息'));
  dialog.querySelector('textarea').value=row.text;
  dialog.querySelector('.picker-body button[type=submit]').textContent=t('保存');
  dialog.querySelector('.error').textContent='';dialog.querySelector('.picker-body button[type=submit]').disabled=false;
  dialog.showModal();dialog.querySelector('textarea').focus();
}
function uuid(){const bytes=crypto.getRandomValues(new Uint8Array(16));bytes[6]=(bytes[6]&15)|64;bytes[8]=(bytes[8]&63)|128;const h=[...bytes].map(x=>x.toString(16).padStart(2,'0')).join('');return h.slice(0,8)+'-'+h.slice(8,12)+'-'+h.slice(12,16)+'-'+h.slice(16,20)+'-'+h.slice(20);}
async function respondToRequest(id,host,request,response,extra={}){
  const identity=JSON.stringify([request.method,request.params,request.turnId]);
  const key='reply:'+chatKey(id,host)+':'+request.id+':'+identity;
  const payload=window.BridgePendingCommands.prepare(key,{commandId:uuid(),requestId:request.id,response,...extra});
  try{
    const result=await api(sessionUrl(id,'respond',host),payload);
    window.BridgePendingCommands.remove(key,payload.commandId);
    return result;
  }catch(error){if(error.code==='command_rejected')window.BridgePendingCommands.remove(key,payload.commandId);throw error;}
}
// Outbox (web/outbox.js): sends that failed on the network go again on their
// own through retryLocalSubmission, with the same id.
function outboxChat(id=currentId,host=currentHost){return {id,host,key:'pending:'+chatKey(id,host)};}
if(window.BridgeOutbox){
  window.BridgeOutbox.send=(payload,chat)=>retryLocalSubmission({id:payload.id},chat.id,chat.host,{auto:true});
  window.BridgeOutbox.onWake=()=>BridgeTransport.wake?.();
  window.BridgeOutbox.onExpired=chat=>{if(currentId===chat.id&&currentHost===chat.host&&!sending)renderQueue(state?.submissions||[]);};
}
async function retryLocalSubmission(row,target,host,{auto=false}={}){
  if(sending)return false;
  const key='pending:'+chatKey(target,host);
  let record;
  try{record=window.BridgePendingCommands.records(key).find(item=>item.payload.id===row.id);}catch(error){if(!auto)toast(error.message);return false;}
  if(!record)return true;
  const {payload}=record;
  const attachmentIds=(payload.attachments||[]).map(item=>typeof item==='string'?item:item.id);
  sending=true;syncSendButton();
  startLocalSend(target,host,{...payload,attachments:attachments.names(chatKey(target,host),attachmentIds),attachmentIds});
  try{
    const result=await api(sessionUrl(target,'send',host),payload);
    if(finishObservedLocalSend(target,host,payload.id))return true;
    if(!applySubmissionReceipt(target,host,key,payload,result))return false;
    if(payload.teamId)confirmTeamInputDestination(payload);
    window.BridgeOutbox?.sent();BridgeTransport.expect?.();
    bumpRecency(target,host);
    clearAcceptedComposer(target,host,record);
    if(currentId===target&&currentHost===host){
      attachments.clear(chatKey(target,host),attachmentIds);
      if($('send-error').textContent===t('网络中断，已保存，连上后自动发送'))$('send-error').textContent='';
      const view=await api(sessionUrl(target,'',host)).catch(()=>null);
      if(view&&currentId===target&&currentHost===host)renderState(view);
    }
    toast(result.steered?t('已补充到当前任务'):result.desktopQueueId?'已进入桌面队列，等待执行':result.status==='queued'?'已加入待发送队列':auto?'已自动发送待发消息':'已重试发送');
    return true;
  }catch(error){
    if(finishObservedLocalSend(target,host,payload.id))return true;
    finishLocalSend(target,host,payload.id);
    if(window.BridgeOutbox?.keep(outboxChat(target,host),payload,error)){
      if(!auto)toast('网络中断，已保存，连上后自动发送');
    }else{
      if(auto)window.BridgeOutbox?.reject(outboxChat(target,host),payload);
      toast(auto?t('自动发送失败：')+t(error.message):error.message);
    }
    return false;
  }
  finally{sending=false;syncSendButton();if(currentId===target&&currentHost===host)renderQueue(state?.submissions||[]);}
}
function canSteerCurrentTurn(view){
  // Codex 需要已接入实时控制；ACP Agent 的 steer 能力已由网关按运行时证据门控。
  return !currentTeam&&view?.status==='active'&&view.connected&&!view.readOnly&&
    (view.agent!=='codex'||!!view.executionOwner)&&!!view.capabilities?.includes('steer');
}
function syncSendButton(){
  const unavailable=!!state?.readOnly||sending||!state||state.loadingHistory||state.activating;
  const dispatch=$('team-dispatch-button');
  if(dispatch){dispatch.hidden=!!currentTeam||!!state?.readOnly;dispatch.disabled=unavailable||!currentId;}
  $('send').disabled=unavailable||!attachments.ready()||(!$('message').value.trim()&&!attachments.ids().length);
  const steer=$('steer-current');
  if(steer){
    steer.hidden=!canSteerCurrentTurn(state)||(!$('message').value.trim()&&!attachments.ids().length);
    steer.disabled=$('send').disabled;
  }
  $('send').dataset.mode=state?.status==='active'?'queue':'send';
  $('send').dataset.pending=String(sending);
  $('send').setAttribute('aria-busy',String(sending));
  $('send-label').textContent=t(sending?'正在提交…':'发送');
}
function clearComposerDraft(target,host){
  composerDrafts.clear(target,host);sessionStorage.removeItem('draft:'+chatKey(target,host));
  if(currentId!==target||currentHost!==host)return;
  $('message').value='';window.BridgePresentation?.resizeMessage();updateSkillSuggestions();syncSendButton();
}
function clearAcceptedComposer(target,host,{payload,draftRevision,draftFields}){
  if(!Number.isInteger(draftRevision)||!draftFields)return;
  const visible=currentId===target&&currentHost===host;
  if(visible){
    const current=composerFields();
    const same=current.text===draftFields.text&&current.selectionStart===draftFields.selectionStart&&
      current.selectionEnd===draftFields.selectionEnd&&current.workMode===draftFields.workMode&&
      JSON.stringify(current.skills)===JSON.stringify(draftFields.skills);
    if(!same)return;
  }
  if(!composerDrafts.confirm(target,host,draftRevision))return;
  workModes.submitted(chatKey(target,host),payload.workMode);
  if(!visible)return;
  $('message').value='';
  selectedSkills.clear();renderSkillPills();
  window.BridgePresentation?.resizeMessage();
  const legacyKey='draft:'+chatKey(target,host);
  if(sessionStorage.getItem(legacyKey)===draftFields.text)sessionStorage.removeItem(legacyKey);
}
function submissionReceiptStatus(result){
  const status=result?.status;
  if(['queued','accepted','failed','cancelled','ignored','unknown'].includes(status))return status;
  // Direct ACP sends may return an empty object; Codex returns its native RPC result.
  return result?.duplicate?'unknown':'accepted';
}
function applySubmissionReceipt(target,host,key,payload,result){
  const status=submissionReceiptStatus(result);
  finishLocalSend(target,host,payload.id,result);
  if(status==='unknown')throw Error(t('消息可能已送达，请检查聊天记录。再次点击不会重复提交。'));
  window.BridgePendingCommands.remove(key,payload.id);
  if(status==='accepted'||status==='queued'){
    if(status==='accepted'&&currentId===target&&currentHost===host&&state){
      state.submissions=(state.submissions||[]).filter(row=>row.id!==payload.id);
      renderQueue(state.submissions);
    }
    return true;
  }
  if(currentId===target&&currentHost===host){
    if(state){
      state.submissions=(state.submissions||[]).filter(item=>item.id!==payload.id);
      if(status==='failed')state.submissions.push({...result,id:payload.id,text:payload.text,mode:payload.mode,status});
      renderQueue(state.submissions);
    }
    const hint=status==='failed'?'消息尚未送达，请重试或编辑草稿':
      status==='cancelled'?'消息已取消，草稿已保留':'此消息已忽略，草稿已保留';
    $('send-error').textContent=t(hint);
    window.BridgePresentation?.showError();
  }
  return false;
}
// 回复里的后续操作按钮：把提示词接到输入框末尾，保留已有草稿；发送仍由用户自己点。
function composeFollowup(prompt){
  const textarea=$('message');
  if(!currentId)return;
  if(state?.readOnly||textarea.readOnly){toast(t('这条聊天当前只读'));return;}
  const before=textarea.value.replace(/\s+$/,'');
  textarea.value=(before?before+'\n\n':'')+prompt;
  // dispatchEvent 让草稿保存、发送按钮同步与高度自适应一起跑。
  textarea.dispatchEvent(new Event('input',{bubbles:true}));
  window.BridgePresentation?.openChat();
  const end=textarea.value.length;
  try{textarea.setSelectionRange(end,end);}catch{}
  textarea.focus();
  textarea.scrollIntoView({block:'nearest'});
  toast(t('已填入输入框，确认后发送'));
}
// ! 命令在网关后台运行（docs/specs/chat-and-timeline.md §4.3）：这里只负责启动，命令卡随
// 时间线出现，结果由网关在命令结束后交给 AI。输入框只在这一次请求期间上锁。
const shellRunRequests=new Map();
async function runShellSubmission(input){
  const command=String(input||'').trim();
  if(!command){$('send-error').textContent=t('请输入要执行的命令');return;}
  const target=currentId,targetHost=currentHost,key=chatKey(target,targetHost);
  // 响应丢失后重发同一条命令沿用原运行标识，网关不会执行第二次。
  let request=shellRunRequests.get(key);
  if(!request||request.command!==command){request={command,id:uuid()};shellRunRequests.set(key,request);}
  const submitted=$('message').value,draft=saveDraft(),draftFields=composerFields();
  sending=true;attachments.setLocked(true);syncSendButton();$('send-error').textContent='';
  try{
    await api(sessionUrl(target,'shell',targetHost),{command,async:true,id:request.id});
    shellRunRequests.delete(key);
    // 命令卡随下一帧时间线出现（meta.shellRuns），这里不另画一张临时卡。
    if(draft)clearAcceptedComposer(target,targetHost,{payload:{workMode:'default'},draftRevision:draft.revision,draftFields});
    else if(currentId===target&&currentHost===targetHost&&$('message').value===submitted){$('message').value='';window.BridgePresentation?.resizeMessage();updateSkillSuggestions();}
    toast(t('命令已开始执行'));
  }catch(error){
    if(currentId===target&&currentHost===targetHost){$('send-error').textContent=t(error.message);window.BridgePresentation?.showError();}
  }finally{sending=false;attachments.setLocked(false);syncSendButton();}
}
$('composer').onsubmit=async event=>{event.preventDefault();closeSkillSuggestions();if(sending||!currentId||state?.readOnly)return;const steering=event.submitter?.id==='steer-current';
  const submittedText=$('message').value;let text=submittedText;if(!attachments.ready()){toast('请等待附件上传完成');return;}const attachmentIds=attachments.ids(),attachmentPayload=attachmentIds.map(id=>({id}));
  if(text.startsWith('!')&&!window.BridgeShellCommand.parse(text)){
    if(currentTeam){$('send-error').textContent=t('团队聊天暂不支持 ! 命令');return;}
    if(attachmentIds.length){toast('请先移除附件后再执行命令');return;}
    if(invalidSkills.size){$('send-error').textContent=t('已选 Skill 已失效，请刷新列表后重新选择');return;}
    await runShellSubmission(text.slice(1));return;
  }
  if(steering&&!canSteerCurrentTurn(state))return;
  if(!text.trim()&&!attachmentIds.length)return;const composerCommand=steering?null:currentTeam?parseTeamCommand(text):parsePlainCommand(text);if(composerCommand?.kind==='goal'){const option=$('work-mode').querySelector('[value=goal]');if(option?.disabled||option?.hidden){$('send-error').textContent=t(state?.status==='active'?'当前回复结束后可开启目标模式':'当前 Agent 不支持目标模式');return;}workModes.selection='goal';$('work-mode').value='goal';workModes.render(state,$('send-mode').value,sending);text=composerCommand.objective;if(!text){$('message').value='';saveDraft();syncSendButton();return;}}if(composerCommand&&composerCommand.kind!=='goal'){if(composerCommand.kind==='unsupported'){toast(composerCommand.message);return;}if(attachmentIds.length){toast(composerCommand.kind==='native'||composerCommand.kind==='gateway'?'请先移除附件后再压缩':composerCommand.kind==='migrate'?'请先移除附件后再迁移':false);return;}if(composerCommand.kind==='newchat'){const agent=composerCommand.agent||state?.agent,cwd=state?.cwd,sourceId=currentId;if(!agent){toast('无法确定当前会话配置，请刷新后重试');return;}if(!cwd){toast('无法确定当前会话目录，请刷新后重试');return;}const title=t('新聊天');sending=true;syncSendButton();try{const result=await api('/api/sessions',{id:uuid(),agent,cwd,title,inheritFrom:sourceId});$('message').value='';composerDrafts.clear(sourceId,currentHost);sessionStorage.removeItem('draft:'+chatKey(sourceId,currentHost));loadList(true).catch(e=>toast(e.message));if(currentId!==result.id)await openChat(result.id,result.host||'local');else toast(result.message||t('新会话已创建'));}catch(error){toast(error.message);}finally{sending=false;syncSendButton();}return;}if(composerCommand.kind==='migrate'){await runComposerMaintenance(composerCommand);return;}await runComposerMaintenance(composerCommand);return;}const mode=steering?'steer':state?.status==='active'?'queue':'send';$('send-mode').value=mode;const workMode=workModes.value(mode);if(workMode==='goal'&&attachmentIds.length){$('send-error').textContent=t('目标模式暂不支持附件');return;}if(invalidSkills.size){$('send-error').textContent=t('已选 Skill 已失效，请刷新列表后重新选择');return;}const skills=[...selectedSkills].sort(),teamFields=currentTeam?teamSubmissionFields(currentTeam.id):{};if(currentTeam&&skills.length){toast('团队聊天暂不支持 Skill');return;}
  const draft=saveDraft(),draftFields=composerFields(),key='pending:'+chatKey();
  let pending,record;
  try{
    pending=window.BridgePendingCommands.prepare(key,{id:uuid(),text,mode,skills,workMode,attachments:attachmentPayload,uiLocale:BridgeI18n.locale(),...teamFields},{draftRevision:draft?.revision,draftFields});
    record=window.BridgePendingCommands.records(key).find(item=>item.payload.id===pending.id);
  }catch(error){
    $('send-error').textContent=t(error.message);
    renderQueue(state?.submissions||[]);
    return;
  }
  sending=true;attachments.setLocked(true);workModes.render(state,mode,true);syncSendButton();
  $('send-error').textContent='';
  const target=currentId,targetHost=currentHost;
  const attachmentNames=attachments.names(chatKey(target,targetHost),attachmentIds);
  startLocalSend(target,targetHost,{...pending,attachments:attachmentNames,attachmentIds});
  try{
    // 请求在途时输入框仍显示原文，本地记录不再画成「发送结果待确认」卡；
    // 时间线先于回执出现时同一条消息只出现一次。回执或失败后照常显示。
    composerSendsInFlight.add(pending.id);
    const result=await api(sessionUrl(target,'send',targetHost),pending).finally(()=>composerSendsInFlight.delete(pending.id));
    if(finishObservedLocalSend(target,targetHost,pending.id))return;
    if(!applySubmissionReceipt(target,targetHost,key,pending,result))return;
    bumpRecency(target,targetHost);
    if(result.runId)teamChat?.accepted(result);
    else if(result.queueStatus)teamChat?.refreshRun(true);
    if(pending.teamId)confirmTeamInputDestination(pending);
    window.BridgeOutbox?.sent();globalThis.BridgeTransport?.expect?.();
    attachments.clear(chatKey(target,targetHost),attachmentIds);
    if(record)clearAcceptedComposer(target,targetHost,record);
    if(result.status==='queued'&&currentId===target&&currentHost===targetHost&&state){
      state.submissions=[...(state.submissions||[]).filter(item=>item.id!==pending.id),{id:pending.id,text,mode:'queue',status:'queued',waitForCompletion:result.waitForCompletion,attachments:attachmentNames,attachmentIds}];
      renderQueue(state.submissions);
    }
    toast(result.steered?t('已补充到当前任务'):result.desktopQueueId?t('已进入桌面队列，等待执行'):result.runId?t('团队已受理'):workMode==='goal'?(result.activation?.status==='queued'?t('目标已创建，启动已排队'):result.activation?t('目标已创建，正在启动'):t('已提交目标请求，等待桌面确认')):result.status==='queued'?t('已加入待发送队列'):t('已发送到会话'));
  }catch(error){
    if(finishObservedLocalSend(target,targetHost,pending.id))return;
    finishLocalSend(target,targetHost,pending.id);
    const kept=window.BridgeOutbox?.keep({id:target,host:targetHost,key},pending,error);
    if(currentId!==target||currentHost!==targetHost)return;
    if(kept){
      showLocalSendError(chatKey(target,targetHost),pending.id,t('网络中断，已保存，连上后自动发送'));
      renderQueue(state?.submissions||[]);
      return;
    }
    const busy=/^(.+) 正在执行。(.+)$/.exec(error.message);
    if(error.code==='stale_empty_chat'){
      window.BridgePendingCommands.remove(key,pending.id);
      recreateStaleChat(target,targetHost,error.body);
      return;
    }
    renderQueue(state?.submissions||[]);
    showLocalSendError(chatKey(target,targetHost),pending.id,busy?busy[1]+t(' 正在执行。')+t(busy[2]):t(error.message));
    window.BridgePresentation?.showError();
  }finally{
    sending=false;attachments.setLocked(false);workModes.render(state,$('send-mode').value,false);syncSendButton();
  }
};
$('message').onkeydown=event=>{
  if(handleSkillKeydown(event))return;
  // IME composition Enter (incl. Safari's post-composition keyCode 229) must not send.
  if(event.key!=='Enter'||event.altKey||event.isComposing||event.keyCode===229)return;
  const enterSends=document.documentElement.dataset.enterMode==='send';
  if(event.metaKey||event.ctrlKey||event.shiftKey!==enterSends){event.preventDefault();$('composer').requestSubmit();}
};
$('stop').onclick=async()=>{
  const button=$('stop');if(button.disabled)return;
  const id=currentId,host=currentHost,expectedTurnId=state?.activeTurnId||'',key='stop:'+chatKey(id,host)+':'+expectedTurnId;
  button.disabled=true;
  try{
    const payload=window.BridgePendingCommands.prepare(key,{commandId:uuid(),expectedTurnId});
    await api(sessionUrl(id,'stop',host),payload);
    window.BridgePendingCommands.remove(key,payload.commandId);toast('已请求停止');
  }catch(e){toast(e.message);}finally{button.disabled=false;}
};
document.querySelectorAll('[data-compact-method]').forEach(button=>button.onclick=()=>selectCompactMethod(button.dataset.compactMethod));
document.querySelectorAll('[data-compact]').forEach(button=>button.onclick=()=>selectCompactScope(button.dataset.compact));
document.querySelectorAll('[data-gateway-compact]').forEach(button=>button.onclick=()=>selectCompactScope(button.dataset.gatewayCompact));
$('compact-confirm').onclick=()=>{if(!compactScope)return;if(compactMethod==='native')compactChat(compactScope);else if(compactMethod==='gateway')compactGateway(compactScope);};
$('history').onclick=async()=>{$('history').disabled=true;try{await api('/api/sessions/'+currentId+'/history',{});toast(t('已请求加载完整历史'));}catch(e){toast(e.message);}finally{$('history').disabled=false;}};
let switchingExecution=false;
function renderExecutionState(view){
  if($('chat-details-dialog').open)syncChatDetailsDelete();
  const codex=view.agent==='codex',target=view.executionTarget||view.executionOwner||'desktop';
  const label=t(target==='terminal'?'终端 Codex CLI':target==='cli'?'网关 Codex CLI':'桌面 Codex App');
  if(codex&&!view.loadingHistory){
    // Codex 用执行方代替 Agent 名：标签本身含 Codex，又能看出由谁在执行。
    $('chat-context').textContent=chatProjectLabel(view)+' · '+label;
    const connection=view.executionTransport==='sharedDaemon'?'已连接共享运行时':view.executionOwner?'已连接':view.connectionError?'连接失败':'未连接';
    $('execution-status').textContent=t('执行方：')+label+' · '+t(connection);
  }
  $('execution-control').hidden=!codex||view.host!=='local'||view.readOnly||!view.executionSwitchSupported;
  $('execution-connection-error').textContent=t(view.connectionError||'');
  $('choose-execution').hidden=$('execution-control').hidden||view.connected||!view.connectionError;
  const button=$('execution-switch');
  button.textContent=t(target==='cli'?'交给桌面执行':'交给网关执行');
  button.disabled=switchingExecution||sending||chatTransferBlocked(view);
  $('execution-desktop').hidden=target!=='terminal';
  $('execution-desktop').disabled=button.disabled;
  $('execution-terminal').hidden=target==='terminal';
  $('execution-terminal').disabled=button.disabled;
  $('terminal-resume').hidden=target!=='terminal';
  $('terminal-command').textContent=target==='terminal'?'codex resume '+currentId:'';
}
function chatTransferBlocked(view){
  return view.status==='active'||(view.requests||[]).length>0||(view.submissions||[]).some(row=>row.status==='queued'||row.status==='unknown');
}
$('choose-execution').onclick=()=>$('chat-details-button').click();
$('execution-switch').onclick=()=>switchExecution((state.executionTarget||state.executionOwner)==='cli'?'desktop':'cli');
$('execution-desktop').onclick=()=>switchExecution('desktop');
$('execution-terminal').onclick=()=>switchExecution('terminal');
$('copy-terminal-command').onclick=()=>window.BridgeClipboard.copy(()=>$('terminal-command').textContent,$('copy-terminal-command'));
async function switchExecution(target){
  if(switchingExecution||!currentId||!state||chatTransferBlocked(state))return;
  const id=currentId,host=currentHost;
  switchingExecution=true;renderExecutionState(state);$('execution-error').textContent='';
  try{
    const result=await api(sessionUrl(id,'execution',host),{target});
    if(currentId!==id||currentHost!==host)return;
    const view=await api(sessionUrl(id,'',host));
    if(currentId!==id||currentHost!==host)return;
    renderState(view);
    if(target==='terminal')toast(t('请在电脑终端执行聊天详情中的命令'));
    else if(view.executionOwner===target)toast(t(target==='cli'?'已交给网关执行，失败消息可另行重试':'已交给桌面，请在 App 中继续'));
    else toast(t(result.executionTarget==='desktop'?'已请求桌面打开，等待接入实时控制':'执行方已更新，尚未连接'));
    return view.executionTarget===target;
  }catch(error){
    if(currentId===id&&currentHost===host){
      $('execution-error').textContent=t(error.message);
      try{
        const view=await api(sessionUrl(id,'',host));
        if(currentId===id&&currentHost===host)renderState(view);
      }catch{}
    }else toast(error.message);
    return false;
  }finally{
    switchingExecution=false;
    if(state)renderExecutionState(state);
  }
};
$('open-desktop-chat').onclick=async()=>{
  const button=$('open-desktop-chat'),id=currentId,host=currentHost;button.disabled=true;
  try{await api(sessionUrl(id,'execution',host),{action:'openDesktop'});toast('已请求在电脑打开此聊天');}
  catch(error){toast(error.message);}
  finally{button.disabled=false;}
};
$('reconnect').onclick=async()=>{const id=currentId,host=currentHost;$('reconnect').disabled=true;try{await api(sessionUrl(id,'reconnect',host),{activate:true});toast(t('会话已重新连接'));}catch(e){toast(e.message);}finally{$('reconnect').disabled=false;}};
$('close-migration-tracking').onclick=async()=>{
  const id=currentId,host=currentHost,migration=state?.migration,button=$('close-migration-tracking');
  if(migration?.state!=='dispatching'||!migration.requestId||
    !window.confirm(t('请先在目标会话核实。结束追踪不会确认已送达，也不会撤回目标任务。')))return;
  button.disabled=true;
  try{
    const result=await api(sessionUrl(id,'migrate',host),{id:migration.requestId,phase:'close_uncertain',verified:true});
    if(currentId===id&&currentHost===host&&state?.migration?.requestId===migration.requestId){
      renderState({...state,migration:result.sent?null:{...migration,state:result.state}});
    }
    toast(result.sent?t('迁移已确认送达'):t('迁移追踪已结束，未确认送达'));
  }catch(error){toast(error.message);}
  finally{button.disabled=false;}
};
$('readonly-upgrade').onclick=async()=>{const id=currentId,host=currentHost;if(!id)return;const button=$('readonly-upgrade');button.disabled=true;try{const result=await api(sessionUrl(id,'reconnect',host)+'&upgrade=1',{activate:true});if(result.readOnly){toast(t(result.hint||'桌面端仍在占用此会话'));return;}toast(t('已切换为可写会话；请勿同时在桌面端继续此会话'));if(currentId===id&&currentHost===host)openChat(id,host,'',true);}catch(e){toast(e.message);}finally{button.disabled=false;}};
document.querySelectorAll('[data-close]').forEach(button=>button.onclick=()=>$(button.dataset.close).close());
// 搜索框清除：清空后派发 input 复用各自的过滤逻辑；按钮显隐由 CSS :placeholder-shown 控制。
document.querySelectorAll('[data-clear]').forEach(button=>button.onclick=()=>{const input=$(button.dataset.clear);input.value='';input.dispatchEvent(new Event('input'));input.focus();});
// preview 是打开聊天时的预读，不会让网关启动 Agent；网关回 deferred 时不缓存，
// 等真正打开模型对话框再完整读取。
async function loadCatalogKind(kind,refresh=false,preview=false){
  if(kind!=='models')throw Error(t('未知目录类型'));
  const target=currentId,targetHost=currentHost;
  if(!refresh&&catalogResults[kind])return catalogResults[kind];
  if(!refresh&&catalogTasks[kind]){
    const pending=await catalogTasks[kind];
    if(preview||!pending?.deferred)return pending;
    if(currentId!==target||currentHost!==targetHost)throw Error(t('聊天已切换'));
  }
  const request=api('/api/sessions/'+target+'/catalog?kind='+kind+(refresh?'&refresh=true':'')+(preview?'&preview=1':'')).then(value=>{
    if(currentId!==target||currentHost!==targetHost)throw Error(t('聊天已切换'));
    if(value?.deferred)return value;
    const payload=value?.[kind]??value?.data??value;
    if(!Array.isArray(payload)){
      const actual=payload===null?'null':typeof payload;
      throw Error(t('模型目录返回无效')+' ('+kind+': '+actual+')');
    }
    catalogData[kind]=payload.map(row=>typeof row==='string'?{id:row,name:row}:row).filter(row=>row&&(row.id||row.model));
    const result={...value,kind,[kind]:catalogData[kind]};
    catalogResults[kind]=result;
    return result;
  }).finally(()=>{if(catalogTasks[kind]&&target===currentId&&targetHost===targetHost)catalogTasks[kind]=null;});
  catalogTasks[kind]=request;
  return request;
}
function resetSkillCatalog(){
  clearTimeout(skillSearchTimer);$('skill-search').value='';$('skill-list').scrollTop=0;skillRequest++;
  catalogData.skills=[];catalogResults.skills=null;catalogTasks.skills=null;
  skillIndex=new Map();skillTotal=0;skillPages=[];skillQuery={q:'',offset:0,limit:200};invalidSkills=new Set();
}
async function loadSkills({refresh=false,append=false}={}){
  const target=currentId,targetHost=currentHost;
  const query={...skillQuery};
  if(!refresh&&!append&&catalogResults.skills)return catalogResults.skills;
  if(!refresh&&!append&&catalogTasks.skills)return catalogTasks.skills;
  if(refresh){
    skillRequest++;catalogTasks.skills=null;catalogResults.skills=null;skillPages=[];skillQuery.offset=0;invalidSkills=new Set();
    $('skill-list').scrollTop=0;
  }
  query.offset=refresh?0:skillQuery.offset;
  const generation=skillRequest;
  const requestKey=chatKey(target,targetHost)+'|'+query.q+'|'+query.offset;
  if(!append&&catalogTasks.skills?.key===requestKey&&catalogTasks.skills?.generation===generation)return catalogTasks.skills;
  const ids=[...selectedSkills].slice(0,8);
  const path='/api/sessions/'+target+'/catalog?kind=skills&q='+encodeURIComponent(query.q)+'&limit='+query.limit+'&offset='+query.offset+(refresh?'&refresh=true':'')+ids.map(id=>'&id='+encodeURIComponent(id)).join('');
  const request=api(path).then(value=>{
    if(currentId!==target||currentHost!==targetHost||generation!==skillRequest)return value;
    const rows=Array.isArray(value?.skills)?value.skills:[];
    if(!Array.isArray(value?.skills))throw Error(t('模型目录返回无效')+' (skills: '+(value?.skills===null?'null':typeof value?.skills)+')');
    if(refresh||!append)skillPages=[];
    const existing=refresh||!append?new Set():new Set(skillPages.map(row=>row.id));
    for(const row of rows){if(!existing.has(row.id)){skillPages.push(row);existing.add(row.id);}}
    catalogData.skills=skillPages;
    for(const row of [...rows,...(Array.isArray(value.selectedSkills)?value.selectedSkills:[])])if(row?.id)skillIndex.set(row.id,row);
    skillTotal=Math.max(0,Number(value.total)||0);
    skillQuery.offset=skillPages.length;
    catalogResults.skills=value;
    const valid=new Set((Array.isArray(value.selectedSkills)?value.selectedSkills:[]).map(row=>row.id));
    const checked=new Set(ids);
    invalidSkills=new Set([...selectedSkills].filter(id=>checked.has(id)?!valid.has(id):invalidSkills.has(id)));
    renderSkillPills();renderSkills();renderSkillCache(value);updateSkillSuggestions();$('skills-error').textContent=[...(value.errors||[]),value.refreshError].filter(Boolean).join('\n');
    return value;
  }).finally(()=>{
    if(catalogTasks.skills===request&&generation===skillRequest)catalogTasks.skills=null;
  });
  request.key=requestKey;request.generation=generation;catalogTasks.skills=request;
  return request;
}
function renderSkillCache(value){
  const node=$('skills-cache');if(!node)return;
  const state=value?.cache?.state;
  node.textContent=state==='stale'?t('正在显示缓存 Skill，后台会自动刷新。'):state==='legacy'?t('正在显示旧版缓存 Skill，后台会自动刷新。'):'';
}
function startCatalog(){
  loadCatalogKind('models',false,true).catch(()=>{});
  resetSkillCatalog();loadSkills().catch(()=>{});
}
function canApplyModelSettings(view){return !!view&&!view.readOnly&&(view.connected||view.agent==='codex'&&(view.executionTarget||view.executionOwner)==='cli');}
function selectedModel(){const id=$('model-select').value;return id==='__custom__'?$('custom-model').value.trim():id;}
function syncModelSave(){
  $('model-save').disabled=modelSaving||modelTarget!==chatKey()||!canApplyModelSettings(state)||!selectedModel();
}
function renderEfforts(){
  const id=$('model-select').value,model=catalogData.models?.find(m=>m.id===id);
  const custom=id==='__custom__';$('custom-model-label').hidden=!custom;$('custom-model').required=custom;
  const options=model?.efforts?.length?model.efforts:state?.agent==='codex'?['low','medium','high','xhigh','max','ultra','persistent']:['none','minimal','low','medium','high','xhigh','max','ultra'];
  const effort=state?.effort||catalogResults.models?.currentEffort;
  $('effort-select').replaceChildren(...options.map(value=>new Option(value,value)));
  $('effort-select').value=[effort,model?.defaultEffort,'medium'].find(value=>options.includes(value))||options[0];
  $('model-description').textContent=custom?t('自定义模型需要当前 API 服务支持。'):(model?.description||'');
  fastModeControl.select(id);syncModelSave();
}
$('model-button').onclick=async()=>{
  const request=++modelRequest,target=chatKey();modelTarget=target;fastModeControl.reset();
  $('model-form').querySelectorAll('input,select,button').forEach(n=>n.disabled=false);
  $('model-error').textContent='';$('model-description').textContent='';$('custom-model-label').hidden=true;$('custom-model').required=false;
  const showWrapper=status=>{const line=$('model-wrapper');if(!line)return;line.textContent=agentWrapperText(status);line.hidden=!line.textContent;line.classList?.toggle('error',status?.state==='failed');};
  showWrapper((state?.agents||[]).find(agent=>agent?.kind===state?.agent)?.wrapper);
  $('model-select').replaceChildren(new Option(t('读取模型列表…'),''));$('model-select').value='';syncModelSave();$('model-dialog').showModal();
  let catalog;
  try{
    catalog=await loadCatalogKind('models');
  }catch(e){
    if(request!==modelRequest||target!==chatKey())return;
    if(state?.agent!=='codex'){$('model-error').textContent=t(e.message);return;}
    catalog={models:[],modelError:e.message};
  }
  if(request!==modelRequest||target!==chatKey())return;
  if(catalog.wrapper)showWrapper(catalog.wrapper);
  // 预选优先用 Agent 模型选项的当前值（Claude 的选项是 default/opus 等别名，
  // 视图里是会话记录的真实模型 ID）；Agent 不接受选项外的模型时不提供自定义。
  const models=catalog.models,listed=id=>models.some(m=>m.id===id);
  const current=[catalog.currentModel,state?.model].find(id=>id&&listed(id))||state?.model||catalog.currentModel||'';
  const allowCustom=catalog.customModels!==false||!listed(current);
  $('model-select').replaceChildren(...models.map(m=>new Option(m.name||m.id,m.id)),...(allowCustom?[new Option(t('自定义模型…'),'__custom__')]:[]));
  $('model-select').value=listed(current)?current:'__custom__';$('custom-model').value=current;
  $('model-error').textContent=catalog.modelError?t(catalog.modelError):'';
  fastModeControl.open(catalog,state,$('model-select').value);renderEfforts();
};
$('model-select').onchange=renderEfforts;
$('custom-model').oninput=syncModelSave;
$('model-form').onsubmit=async event=>{
  event.preventDefault();if(modelSaving||modelTarget!==chatKey()||$('model-save').disabled)return;
  const request=modelRequest,target=currentId,host=currentHost;
  const model=selectedModel();if(!model||!canApplyModelSettings(state))return;
  const body={model,effort:$('effort-select').value,...fastModeControl.payload()};
  modelSaving=true;fastModeControl.setBusy(true);$('model-form').querySelectorAll('input,select,button').forEach(n=>n.disabled=true);$('model-save').disabled=true;$('model-error').textContent='';
  try{
    const result=await api(sessionUrl(target,'settings',host),body);
    if(request===modelRequest&&chatKey(target,host)===chatKey()){$('model-dialog').close();toast(result.confirmed?t('模型设置已同步'):t('模型设置已接受，等待同步'));}
  }catch(e){if(request===modelRequest&&chatKey(target,host)===chatKey())$('model-error').textContent=t(e.message);}
  finally{modelSaving=false;if(request===modelRequest){$('model-form').querySelectorAll('input,select,button').forEach(n=>n.disabled=false);fastModeControl.setBusy(false);}syncModelSave();}
};
function skillSelectionLimit(){return state?.agent==='codex'||!state?8:1;}
function selectSkill(id){
  if(selectedSkills.has(id))return true;
  const limit=skillSelectionLimit();
  if(limit===1){selectedSkills.clear();invalidSkills.clear();}
  else if(selectedSkills.size>=limit){toast('最多选择 8 个 Skill');return false;}
  selectedSkills.add(id);invalidSkills.delete(id);renderSkillPills();renderSkills();return true;
}
// dismiss=true 是用户主动关闭（Esc、点击输入区外部）：记下从开头到这个「/」的正文，
// 还在这个斜杠词里时就不再弹出。
function closeSkillSuggestions(dismiss=false){
  const panel=$('skill-suggestions'),input=$('message'),range=skillSuggestionRange;
  panel.hidden=true;skillSuggestionRange=null;skillSuggestionQuery='';skillSuggestionRows=[];skillSuggestionIndex=0;
  if(dismiss&&range)skillSuggestionDismissed=input.value.slice(0,range.start+1);
  input.setAttribute('aria-expanded','false');input.removeAttribute('aria-activedescendant');
}
function updateSkillSuggestions(){
  const input=$('message');
  if(!currentId||state?.readOnly){closeSkillSuggestions();return;}
  const caret=input.selectionStart;
  if(caret!==input.selectionEnd){closeSkillSuggestions();return;}
  const match=/(?:^|\n)\/([^\s/]*)$/.exec(input.value.slice(0,caret));
  if(!match){closeSkillSuggestions();skillSuggestionDismissed='';return;}
  const start=match.index+match[0].indexOf('/'),query=match[1].toLocaleLowerCase();
  // 用户关掉过这个斜杠词的建议：视图刷新、继续输入都不再弹出；点击输入框、换一个词或
// 重新打开聊天才重新评估。
  if(skillSuggestionDismissed===input.value.slice(0,start+1))return;
  skillSuggestionDismissed='';
  // 命令建议排在 Skill 之前；团队聊天隐藏 Skill，与 syncTeamComposer 同一判定。
  const commands=composerCommandRows(query);
  const skills=$('skills-button').hidden?[]:(Array.isArray(catalogData?.skills)?catalogData.skills:[]).filter(skill=>!selectedSkills.has(skill.id)&&[skill.name,skill.displayName,skill.description].join(' ').toLocaleLowerCase().includes(query)).slice(0,Math.max(0,10-commands.length));
  const rows=[...commands,...skills],panel=$('skill-suggestions');
  skillSuggestionRange={start,end:caret};skillSuggestionRows=rows;
  if(skillSuggestionQuery!==query)skillSuggestionIndex=0;skillSuggestionQuery=query;
  skillSuggestionIndex=Math.min(skillSuggestionIndex,Math.max(0,rows.length-1));
  // 高亮换了位置（方向键、换查询、列表变短、重新打开）才滚动跟随；视图刷新、目录加载
  // 带来的例行重绘保持滚动位置，不抢用户手动滚动。
  const follow=panel.hidden||skillSuggestionRendered!==skillSuggestionIndex;
  skillSuggestionRendered=skillSuggestionIndex;
  panel.replaceChildren();
  if(!rows.length){panel.append(el('p','skill-suggestion-empty',t($('skills-button').hidden?'没有匹配的命令':'没有匹配的命令或 Skill')));}
  rows.forEach((row,index)=>{
    const button=el('button','skill-suggestion'+(index===skillSuggestionIndex?' active':''));button.type='button';button.id='skill-suggestion-'+index;button.setAttribute('role','option');button.setAttribute('aria-selected',String(index===skillSuggestionIndex));
    button.append(el('strong','',row.command?row.token:(row.displayName||row.name)),el('small','',row.command?row.label+' · '+row.description:(row.description||'')));
    // mousedown 阻止默认只为保住输入框焦点（软键盘不收起）；选中放到 click，
    // 触摸拖动滚动列表时浏览器不会派发 click，不再误选按下的那一项。
    button.onmousedown=event=>event.preventDefault();button.onclick=()=>chooseSkillSuggestion(index);panel.append(button);
  });
  panel.hidden=false;input.setAttribute('aria-expanded','true');
  if(rows.length)input.setAttribute('aria-activedescendant','skill-suggestion-'+skillSuggestionIndex);
  else input.removeAttribute('aria-activedescendant');
  if(follow)revealSkillSuggestion();
}
// 把高亮项滚进列表可视区，上下各留出列表内边距。只改列表自己的 scrollTop：
// scrollIntoView 会连带外层容器一起滚。
function revealSkillSuggestion(){
  const panel=$('skill-suggestions'),item=panel.children[skillSuggestionIndex];
  if(!item)return;
  const pad=parseFloat(getComputedStyle(panel).paddingTop)||0,view=panel.clientHeight;
  if(item.offsetTop<panel.scrollTop)panel.scrollTop=item.offsetTop-pad;
  else if(item.offsetTop+item.offsetHeight>panel.scrollTop+view)panel.scrollTop=item.offsetTop+item.offsetHeight+pad-view;
}
function chooseSkillSuggestion(index){
  const row=skillSuggestionRows[index],range=skillSuggestionRange,input=$('message');if(!row||!range)return;
  if(row.command){
    input.value=input.value.slice(0,range.start)+row.token+input.value.slice(range.end);
    input.setSelectionRange(range.start+row.token.length,range.start+row.token.length);
    closeSkillSuggestions();saveDraft();syncSendButton();window.BridgePresentation?.resizeMessage();input.focus();return;
  }
  if(!selectSkill(row.id))return;
  input.value=input.value.slice(0,range.start)+input.value.slice(range.end);input.setSelectionRange(range.start,range.start);
  closeSkillSuggestions();saveDraft();syncSendButton();window.BridgePresentation?.resizeMessage();input.focus();
}
function handleSkillKeydown(event){
  if($('skill-suggestions').hidden||event.isComposing||event.keyCode===229)return false;
  if(event.key==='Escape'){event.preventDefault();closeSkillSuggestions(true);return true;}
  if(!skillSuggestionRows.length)return false;
  if(event.key==='ArrowDown'||event.key==='ArrowUp'){
    event.preventDefault();const delta=event.key==='ArrowDown'?1:-1;skillSuggestionIndex=(skillSuggestionIndex+delta+skillSuggestionRows.length)%skillSuggestionRows.length;updateSkillSuggestions();return true;
  }
  if(event.key==='Enter'||event.key==='Tab'){event.preventDefault();chooseSkillSuggestion(skillSuggestionIndex);return true;}
  return false;
}
function renderSkillPills(){
  $('skill-count').textContent=selectedSkills.size?'('+selectedSkills.size+')':'';
  $('skill-pills').replaceChildren();
  for(const id of selectedSkills){
    const skill=skillIndex.get(id),invalid=invalidSkills.has(id);
    const pill=el('button','skill-pill'+(invalid?' invalid':''),(skill?.displayName||(invalid?t('已失效 Skill'):t('已选 Skill')))+' ×');
    pill.type='button';pill.onclick=()=>{selectedSkills.delete(id);invalidSkills.delete(id);renderSkillPills();renderSkills();};
    $('skill-pills').append(pill);
  }
  if(currentId)sessionStorage.setItem('skills:'+chatKey(),JSON.stringify([...selectedSkills]));
  if(currentId&&state)saveDraft();
}
function renderSkills(){
  const list=$('skill-list'),rows=Array.isArray(catalogData?.skills)?catalogData.skills:[];
  const search=$('skill-search').value.toLocaleLowerCase();
  const visible=search===skillQuery.q.toLocaleLowerCase()?rows:rows.filter(skill=>[skill.name,skill.displayName,skill.description].join(' ').toLocaleLowerCase().includes(search));
  list.replaceChildren();
  for(const skill of visible){
    const label=el('label','skill-option');
    const input=el('input');input.type='checkbox';input.value=skill.id;input.checked=selectedSkills.has(skill.id);
    input.onchange=()=>{
      if(input.checked&&!selectSkill(skill.id))input.checked=false;
      else if(!input.checked){selectedSkills.delete(skill.id);renderSkillPills();}
    };
    const content=el('span');content.append(el('strong','',skill.displayName),el('small','',skill.description));
    label.append(input,content);list.append(label);
  }
  if(!visible.length)list.append(el('p','muted',t('没有匹配的 Skill')));
}
async function openSkills(refresh=false){
  if(!currentId)return;closeSkillSuggestions();$('skills-error').textContent='';if(!$('skills-dialog').open)$('skills-dialog').showModal();
  if(catalogData.skills?.length)renderSkills();
  else $('skill-list').textContent=t('正在读取已安装 Skill…');
  try{await loadSkills({refresh});renderSkills();renderSkillPills();}
  catch(e){
    if(catalogData.skills?.length)renderSkills();
    else $('skill-list').textContent=t('Skill 加载失败，请点击刷新重试');
    $('skills-error').textContent=t(e.message);renderSkillPills();
  }
}
function skillScroll(){
  const list=$('skill-list');
  if(skillTotal>skillPages.length&&list.scrollHeight-list.clientHeight-list.scrollTop<240&&!catalogTasks.skills)loadSkills({append:true}).catch(e=>toast(e.message));
}
$('skills-button').onclick=()=>openSkills();$('skills-refresh').onclick=()=>openSkills(true);
$('skill-list').onscroll=skillScroll;
$('skill-search').oninput=()=>{clearTimeout(skillSearchTimer);skillSearchTimer=setTimeout(()=>{skillRequest++;skillQuery.q=$('skill-search').value;skillQuery.offset=0;skillPages=[];catalogData.skills=[];catalogResults.skills=null;catalogTasks.skills=null;$('skill-list').scrollTop=0;renderSkills();loadSkills().catch(e=>{$('skills-error').textContent=t(e.message);});},200);};
// 输入框已有焦点时再点它，是明确要看被关掉的建议列表；失焦后点回来继续输入不算
// （手机上点输入区外部关闭会收起键盘，点回来时不应又弹出来）。
let messageHadFocus=true;
$('message').addEventListener('pointerdown',()=>{messageHadFocus=document.activeElement===$('message');});
$('message').onclick=()=>{if(messageHadFocus)skillSuggestionDismissed='';updateSkillSuggestions();};
document.addEventListener('pointerdown',event=>{if(!event.target.closest('.composer-input'))closeSkillSuggestions(true);});
window.addEventListener('pagehide',saveDraft);
function startFromLink(){return start().catch(error=>{showLogin();$('login-error').textContent=loginErrorText(error);});}
startFromLink();
/* 深链分发顺序（阶段四）：#run= → #team= → #id~host 默认。
   同一套分发同时服务两个事件：hashchange（转发/通知 click 落 URL，页面可能早已
   打开）和 popstate（安卓返回手势、浏览器后退）。hash 变空即表示退回列表；
   popstate 之后浏览器还会补发一次 hashchange，靠各分支的可见性判断保持幂等。 */
function routeFromLocation(){
  teamRunReturnsBack=!!history.state?.teamRunReturnBack;
  if(location.hash==='#teams'){
    openTeamDashboard({fromRoute:true});
    return;
  }
  if(teamDashboardPage&&!teamDashboardPage.hidden)hideTeamDashboard({fromRoute:true});
  if(typeof parseRunHash==='function'){
    const runRoute=parseRunHash();
    if(runRoute){
      const route='#run='+encodeURIComponent(runRoute.teamId)+'/'+encodeURIComponent(runRoute.runId);
      if(route!==openRunRoute||$('team-run').hidden)openTeamRun(runRoute.teamId,runRoute.runId);
      return;
    }
  }
  if(typeof parseTeamHash==='function'){
    const teamRoute=parseTeamHash();
    if(teamRoute){
      const team=teamChat?.teamById(teamRoute.teamId);
      if(team&&(currentTeam?.id!==team.id||$('chat').hidden))openTeamChat(team);
      else if(!team)toast('团队不存在或已删除');
      return;
    }
  }
  const [id,host='local']=location.hash.slice(1).split('~');
  if(/^[\w.-]{1,128}$/.test(id)){
    // chat-open 同时覆盖聊天页与 Run 页（同一手机互斥布局）：只有聊天面板
    // 本身可见且是同一会话才跳过，Run 页可见时回到聊天需显式 openChat。
    const decodedHost=decodeURIComponent(host);
    if($('chat').hidden||currentId!==id||currentHost!==decodedHost)openChat(id,decodedHost).catch(e=>toast(e.message));
    return;
  }
  // hash 为空：从详情退回列表。认不出的 hash 一律不动（沿用原行为）。
  if(!location.hash&&$('app').classList.contains('chat-open'))closeDetailView();
  if(!location.hash&&$('chat').hidden&&$('team-run').hidden){$('welcome').hidden=false;$('app').classList.remove('team-open');syncWorkspaceNavigation();}
}
window.addEventListener('popstate',()=>{detailPushed=false;routeFromLocation();});
window.addEventListener('hashchange',()=>{
  routeFromLocation();
});
function setLanguageBusy(){$('phone-language').disabled=!!(approvalBusy||creatingChat);$('appearance-language').disabled=$('phone-language').disabled;}
$('phone-language').value=BridgeI18n.language();
$('phone-language').onchange=()=>{
  if(approvalBusy||creatingChat)return;
  const replies=[...$('approvals').querySelectorAll('input,textarea,select')].map(node=>({value:node.value,checked:node.checked}));
  BridgeI18n.setLanguage($('phone-language').value);BridgeI18n.apply();pendingInbox.render();accountPanel?.render();if(typeof accountsPanel!=="undefined")accountsPanel?.render();teamCanvas?.render();renderListMode();renderList();
  if(!$('new-chat-title').dataset.edited)$('new-chat-title').value=t('新聊天');
  renderLoginStatus();
  for(const id of ['login-error','send-error','model-error','skills-error','new-chat-error','notify-error','rename-error','toast'])$(id).textContent=t($(id).textContent);
  renderNewChatProjects();
  updateNewChatDesc();
  if($('model-select').querySelector('[value=__custom__]'))$('model-select').querySelector('[value=__custom__]').textContent=t('自定义模型…');
  if(state){approvalStamp='';renderState(state);[...$('approvals').querySelectorAll('input,textarea,select')].forEach((node,i)=>{if(replies[i]){node.value=replies[i].value;node.checked=replies[i].checked;if(node.tagName==='SELECT')node.dispatchEvent(new Event('change'));}});}
  else syncDocumentTitle();
  renderNotificationState();
  renderLocalNotify();
  if(chatTimeline)chatTimeline.relabel();renderLocalSends();messageActions.relabel();
  window.BridgePresentation?.relabel();attachments.render();syncFollowUpButton();renderActivity();
  renderSkillPills();if(catalogData)renderSkills();updateSkillSuggestions();
};
BridgeI18n.apply();

let renameTarget=null,renameBusy=false;
$('rename-chat').onclick=()=>{
  if(!currentId||renameBusy)return;
  renameTarget={id:currentId,host:currentHost};
  $('rename-title').value=state?.title||$('chat-title').textContent;
  $('rename-error').textContent='';$('chat-details-dialog').close();$('rename-dialog').showModal();
};
$('rename-form').onsubmit=async event=>{
  event.preventDefault();if(renameBusy||!renameTarget)return;
  const target=renameTarget,title=$('rename-title').value.trim();
  if(!title)return;
  renameBusy=true;$('rename-save').disabled=true;$('rename-error').textContent='';
  try{
    const result=await api(sessionUrl(target.id,'rename',target.host),{title});
    if(currentId===target.id&&currentHost===target.host){
      if(state)state.title=result.title;
      syncDocumentTitle();
      $('chat-title').textContent=result.title;$('details-title').textContent=result.title;
    }
    $('rename-dialog').close();toast('聊天名称已修改');
    await loadList(true);
  }catch(error){$('rename-error').textContent=t(error.message);}
  finally{renameBusy=false;$('rename-save').disabled=false;}
};

function deleteChatConfirmation(native){
  return native?t('将尝试从电脑 Codex 中永久删除这条聊天及其记录，无法撤销。若原生删除失败，会改为仅从列表移除，电脑端记录可能保留。确定删除？'):t('将从列表移除这条会话；Agent 侧的记录不会被删除。确定移除？');
}
function deleteChatMessage(result,native){
  if(result.mode==='deleted')return t('会话已删除');
  if(result.warning)return t('原生删除失败，已从列表移除；电脑端记录可能仍保留');
  return native?t('已从列表移除；电脑端记录可能仍保留'):t('已从列表移除；Agent 侧记录仍保留');
}
// 团队主控会话是团队聊天的身份，不能当普通聊天删除（服务端同样拒绝）：删掉后
// 团队绑定悬空、团队聊天整条失效。要换会话去团队设置「重置主控会话」。
function chatDetailsDeleteBlocked(){return currentHost==='local'&&!!teamChat?.teamForSession(currentId);}
function syncChatDetailsDelete(){
  const blocked=chatDetailsDeleteBlocked();
  const archive=$('archive-chat');
  archive.hidden=blocked||currentHost!=='local'||state?.agent!=='codex'||typeof state.archived!=='boolean';
  archive.textContent=t(state?.archived?'恢复聊天':'归档聊天');
  archive.disabled=deleteChatBusy||sending||switchingExecution||!!state&&!state.archived&&chatTransferBlocked(state);
  $('delete-chat').hidden=blocked;
  $('delete-chat-hint').hidden=!blocked;
  if(blocked)$('delete-chat-hint').textContent=t('团队主控会话不能删除：要更换请在团队设置中「重置主控会话」，要结束请删除团队');
}
let deleteChatBusy=false;
function leaveRemovedChat(target,deleted){
  const key=chatKey(target.id,target.host);
  recentInteractions.delete(key);chatReadPositions.delete(key);
  localSends.delete(key);
  if(deleted)clearComposerDraft(target.id,target.host);
  if(currentId!==target.id||currentHost!==target.host)return;
  if(!deleted)saveDraft();
  invalidatePendingChatOpen();chatOpenPending=null;
  chatTimeline?.dispose();chatTimeline=null;
  selectionQuote?.close();closeSkillSuggestions();
  currentId=null;currentHost='local';currentTeam=null;state=null;
  $('message').value='';$('chat-title').textContent='';$('send-error').textContent='';
  for(const id of ['messages','local-sends','approvals','queued'])$(id).replaceChildren();
  $('chat').hidden=true;$('welcome').hidden=false;
  $('app').classList.remove('chat-open');
  const fromList=detailPushed&&!history.state?.chatRunOrigin;
  detailPushed=false;
  window.BridgeModalBack.closeAndReplace($('chat-details-dialog'),location.pathname+location.search,fromList);
  syncDocumentTitle();syncSendButton();
}
async function changeChatVisibility(action){
  if(!currentId||deleteChatBusy)return;
  if(chatDetailsDeleteBlocked()){toast(t('团队主控会话不能删除：要更换请在团队设置中「重置主控会话」，要结束请删除团队'));return;}
  const target={id:currentId,host:currentHost},deleted=action==='delete',restore=action==='restore';
  const native=target.host==='local'&&(state?.agent==='codex'||!state);
  if(deleted&&!window.confirm(deleteChatConfirmation(native)))return;
  const buttons=[$('delete-chat'),$('archive-chat'),$('restore-chat')];
  deleteChatBusy=true;for(const button of buttons)button.disabled=true;
  try{
    const result=await api(sessionUrl(target.id,deleted?'delete':'archive',target.host),deleted?{}:{archived:!restore});
    listRows=listRows.filter(row=>row.id!==target.id||row.host!==target.host);listRevision=null;
    const reopen=restore&&currentId===target.id&&currentHost===target.host;
    if(reopen){$('archived').checked=false;$('search').value='';listRows=[];}
    else if(!restore)leaveRemovedChat(target,deleted);
    renderList();loadList(true).catch(error=>toast(error.message));
    toast(deleted?deleteChatMessage(result,native):t(restore?'聊天已恢复':'聊天已归档'));
    if(reopen)await openChat(target.id,target.host,'',true);
  }catch(error){toast(error.message);}
  finally{
    deleteChatBusy=false;for(const button of buttons)button.disabled=false;
    if($('chat-details-dialog').open)syncChatDetailsDelete();
  }
}
$('delete-chat').onclick=()=>changeChatVisibility('delete');
$('archive-chat').onclick=()=>changeChatVisibility(state?.archived?'restore':'archive');
$('restore-chat').onclick=()=>changeChatVisibility('restore');

function initializeAccounts(){
  accountPanel=new AccountPanel({root:$('account-content'),button:$('account-button'),read:refresh=>api('/api/account'+(refresh?'':'?cached=1')),consume:body=>api('/api/account/reset',body),onHidden:()=>{$('account-details').open=false;},visible:()=>!$('app').hidden&&!document.hidden&&$('accounts-dialog').open&&$('account-details').open});
  accountsPanel=new AccountsPanel({root:$('accounts-content'),read:()=>api('/api/accounts'),request:({action,...value})=>action==='ignoreSubmission'?ignoreSubmission(value):api(action==='details'?'/api/accounts/details':'/api/accounts/switch',value),onChanged:()=>accountPanel.clear(),onUpdate:value=>{accountPanel.schedule();const official=value.current?.kind==='chatgpt';$('account-button').hidden=!official;if(!official)$('account-details').open=false;const label=value.current?.kind==='api'?'API 接入':official?'账号与额度':'账号与接入';$('accounts-button').setAttribute('data-i18n',label);$('accounts-button').textContent=t(label);}});
  // 各池重绘时同步「全部」视图与标签计数；从「全部」发起登录类操作时切到对应池标签（登录框在那里）。
  let poolOverview=null;
  const sync=()=>{if(!$('pool-overview').hidden)poolOverview?.render();syncPoolTabCounts();};
  const focusPool=kind=>()=>{const index=poolTabSections.findIndex(section=>section.key===kind);if(index>=0&&index!==activePool){selectPoolTab(index,false);poolTabSections[index].button.focus();}};
  const pool=(root,kind,label)=>new PoolPanel({root:$(root),kind,label,read:()=>api('/api/pool/'+kind),request:(action,payload)=>api('/api/pool/'+kind+'/'+action,payload||{}),readLogin:()=>api('/api/pool/'+kind+'/login'),onRender:sync,onFocus:focusPool(kind)});
  const poolPanels=[
    pool('pool-content-zcode','zcode','ZCode'),
    pool('pool-content','kimi','Kimi'),
    pool('pool-content-minimax','minimax','MiniMax'),
    pool('pool-content-workbuddy','workbuddy','CodeBuddy / WorkBuddy'),
  ];
  poolOverview=new PoolOverview({root:$('pool-overview'),panels:poolPanels,codex:{value:()=>accountsPanel.value,refresh:()=>accountsPanel.refresh()},openCodex:()=>{selectPoolTab(1);poolTabSections[1].button.focus();}});
  const codexUpdate=accountsPanel.onUpdate;accountsPanel.onUpdate=value=>{codexUpdate(value);sync();};
  // 账号池 tab：「全部」汇总所有已保存账号；Codex 标签就是真实切换面板，其余每个 ACP 池各一个标签。
  // 各接入标签的数字是它已保存的账号数，取自它自己的读取结果；还没读到数据的接入没有数字。
  const accessSections=[
    {key:'codex',label:'Codex',root:$('codex-access'),refresh:()=>accountsPanel.refresh(),count:()=>accountsPanel.value?.accounts?.length},
    ...poolPanels.map(panel=>({key:panel.kind,label:panel.label,root:panel.root,refresh:()=>panel.refresh(),count:()=>panel.value&&!panel.value.readOnly?panel.rows().length:undefined})),
  ];
  poolTabSections=[
    // 「全部」是各接入账号数之和；任一接入还没读到数据就不显示，不把它按 0 计。
    {key:'all',label:'全部',root:$('pool-overview'),refresh:()=>{poolOverview.render();poolOverview.refresh();},count:()=>{const counts=accessSections.map(section=>section.count());return counts.some(count=>count===undefined)?undefined:counts.reduce((sum,count)=>sum+count,0);}},
    ...accessSections,
  ];
  try{activePool=Math.max(0,poolTabSections.findIndex(section=>section.key===localStorage.getItem('bridge-pool-tab')));}catch{}
  const bar=$('pool-tabs');
  for(const [index,section] of poolTabSections.entries()){
    const button=document.createElement('button');
    button.type='button';button.className='pool-tab';button.id='pool-tab-'+section.key;
    const name=document.createElement('span');name.textContent=t(section.label);if(section.key==='all')name.setAttribute('data-i18n',section.label);
    section.countNode=document.createElement('span');section.countNode.className='pool-tab-count';
    button.append(name,section.countNode);
    button.setAttribute('role','tab');button.setAttribute('aria-controls',section.root.id);section.root.setAttribute('aria-labelledby',button.id);
    button.onclick=()=>selectPoolTab(index);
    button.onkeydown=event=>{const step={ArrowRight:1,ArrowLeft:-1}[event.key];if(!step)return;event.preventDefault();const next=(index+step+poolTabSections.length)%poolTabSections.length;selectPoolTab(next);poolTabSections[next].button.focus();};
    bar.append(button);section.button=button;
  }
  selectPoolTab(activePool,false);
}
function selectPoolTab(index,refresh=true){
  activePool=index;
  for(const [other,section] of poolTabSections.entries()){
    const active=other===index;section.root.hidden=!active;
    section.button.classList.toggle('active',active);section.button.setAttribute('aria-selected',String(active));section.button.tabIndex=active?0:-1;
  }
  // 手机上标签横向滚动：选中的标签（含从「全部」卡片跳转过去的）要滚进可见区。
  poolTabSections[index].button.scrollIntoView?.({block:'nearest',inline:'nearest'});
  try{localStorage.setItem('bridge-pool-tab',poolTabSections[index].key);}catch{}
  if(refresh)poolTabSections[index].refresh();
}
// 标签上的账号数：还没读到数据的接入不显示数字，避免把「还没读」显示成 0。
function syncPoolTabCounts(){
  let changed=false;
  for(const section of poolTabSections){
    const count=section.count?.(),text=typeof count==='number'?String(count):'';
    if(section.countNode&&section.countNode.textContent!==text){section.countNode.textContent=text;changed=true;}
  }
  // 数字补齐后各标签变宽，当前标签可能被挤出可视区。
  if(changed)revealPoolTab();
}
// 把当前标签滚进标签栏的可视区。只动标签栏自己的横向滚动，面板内容的纵向位置不受影响；
// 对话框没打开时标签栏没有布局，跳过。
function revealPoolTab(){
  const section=poolTabSections[activePool],bar=$('pool-tabs');
  if(!section?.button||!section.button.offsetWidth)return;
  const tab=section.button.getBoundingClientRect(),edge=bar.getBoundingClientRect();
  if(tab.right>edge.right)bar.scrollLeft+=Math.ceil(tab.right-edge.right);
  else if(tab.left<edge.left)bar.scrollLeft+=Math.floor(tab.left-edge.left);
}
// 打开面板时读取每个接入，而不是只读当前标签：标签上的数字取自各接入自己的读取结果，只读当前标签的话
// 没点过的标签就没有数字，「全部」也凑不齐。「全部」由这些数据汇总，不必单独读。
function refreshAccessSections(){for(const section of poolTabSections)if(section.key!=='all')section.refresh();}
async function openAccounts(){
  if(accountsLoading)return;
  accountsLoading=true;$('accounts-button').disabled=true;
  try{
    await BridgeLazy.load('accounts');
    if(!accountsPanel)initializeAccounts();
    $('accounts-dialog').showModal();revealPoolTab();refreshAccessSections();
  }catch(error){lazyFailed('账号面板加载失败，请再次点击重试：',error);}
  finally{accountsLoading=false;$('accounts-button').disabled=false;}
}
$('accounts-button').onclick=()=>openAccounts();

// Team 编排：主控聊天复用 Lead 会话；独立 Run 页继续承载高级编排。
const teamChat=typeof TeamChatController==='undefined'?null:new TeamChatController({root:$('team-workflow'),request:teamRequest,openRun:(teamId,runId)=>openTeamRun(teamId,runId),onChange:team=>{
  const teams=(teamChat?.teams||[]).filter(row=>row.id!==team.id);teams.push(team);teamChat?.setTeams(teams);renderTeamSidebarTeams(teams);openTeamChat(team);
},onCompactLead:async(team,closeSettings)=>{
  if(currentTeam?.id!==team.id){toast('请先打开此团队的主控聊天');return;}
  try{
    const {runs,pendingInputs}=await teamContextState(team.id);
    if(runs.some(run=>!TEAM_TERMINAL_RUN_STATUSES.has(run.status))){toast('团队仍有未结束的 Run，结束或取消后再压缩主控上下文');return;}
    if(pendingInputs>0){toast('团队仍有待路由或等待处理的输入，处理后再压缩主控上下文');return;}
    const fallback=resolveDefaultCompact();
    compactMethod=fallback.kind;compactScope=fallback.scope;
    $('compact-instructions').value='';$('compact-error').textContent='';renderCompactState();
    teamCompactOpen=true;renderCompactState();
    closeSettings?.();syncChatDetailsDelete();$('chat-details-dialog').showModal();
  }catch(error){toast(error.message);}
},onResetLead:async(team,closeSettings)=>{
  if(!team.leadSessionId){toast('团队缺少主控会话');return;}
  closeSettings?.();
  try{
    const result=await newTeamLeadContext(team,team.leadSessionId);
    if(result&&currentTeam?.id===team.id&&currentId!==result.sessionId)await openChat(result.sessionId,'local',team.id);
  }catch(error){toast(error.message);}
}});
let teamCanvas=null;
globalThis.BridgeTeamCanvas=null;
async function ensureTeamCanvas(){
  await BridgeLazy.load('teamCanvas');
  if(teamCanvas)return;
  teamCanvas=new TeamCanvasController({root:$('team-canvas'),request:teamRequest,
    openRun:(teamId,runId,options)=>openTeamRun(teamId,runId,false,options?.taskId),
    openSession:(sessionId,source)=>openRunConversation(sessionId,{...source,returnTo:'canvas'}),notify:toast});
  globalThis.BridgeTeamCanvas=teamCanvas;
}
function loadSwarmPanel(){
  if(typeof TeamSwarmPanel!=='undefined')return;
  BridgeLazy.load('swarm').then(()=>teamRunScreen?.render()).catch(error=>lazyFailed('Swarm 面板加载失败，Run 详情仍可使用；下次打开 Run 时重试：',error));
}
// Run 页的目标结果用 Markdown 渲染；渲染器原本只随 openChat 加载，深链直达 Run 页时结果会退成纯文本。
function loadMarkdownRenderer(){
  if(typeof renderMarkdown==='function')return;
  BridgeLazy.load('markdown').then(()=>teamRunScreen?.render()).catch(error=>lazyFailed('消息渲染组件加载失败，结果暂以纯文本显示；下次打开 Run 时重试：',error));
}
function loadGraphLayout(){
  if(globalThis.dagre)return;
  BridgeLazy.load('graph').then(()=>{teamsPanel?.render();teamRunScreen?.render();teamChat?.render();}).catch(error=>lazyFailed('图布局加载失败，已使用列表；下次进入团队视图时重试：',error));
}
async function openTeamChat(team){
  // 团队聊天就是 Lead 控制会话（团队唯一的长期会话，成员不绑定会话）。
  if(!team.leadSessionId){toast('团队缺少主控会话');return;}
  const fromDashboard=!!teamDashboardPage&&!teamDashboardPage.hidden;
  if(fromDashboard){hideTeamDashboard({fromRoute:true});teamDashboardNavigation=true;teamRunReturnsBack=false;}
  $('teams-dialog').close();
  // 团队会话复用 Lead 会话：openChat 按 chatRoute 写 #team=，并负责列表→详情压栈。
  await openChat(team.leadSessionId,'local',team.id);
}
function syncTeamComposer(){
  const enabled=!!currentTeam;
  // 团队消息统一进入 autoPlan，由 Lead 决定直接回答或委派成员。
  $('team-settings-button').hidden=!enabled;
  if(enabled)$('skills-button').hidden=true;
  if(enabled)$('work-mode-button').hidden=true;
  $('send-mode').querySelector('option[value="steer"]').disabled=enabled;
  if(enabled){
    if($('send-mode').value==='steer')$('send-mode').value='send';
    $('work-mode').value='default';
    selectedSkills.clear();renderSkillPills();
    $('chat-title').textContent=currentTeam.name;$('details-title').textContent=currentTeam.name;
    $('chat-context').textContent=t('团队')+' · '+chatProjectLabel(state||{});
  }
  teamChat?.refreshRun();
}
$('team-settings-button').onclick=()=>teamChat?.openSettings();
let teamDispatchSource=null,teamDispatchTeams=[],teamDispatchBusy=false,teamDispatchRequest=0;
function syncTeamDispatch(){
  $('team-dispatch-submit').disabled=teamDispatchBusy||!teamDispatchTeams.length||!$('team-dispatch-text').value.trim();
  $('team-dispatch-submit').textContent=t(teamDispatchBusy?'正在提交…':'发送任务');
  for(const id of ['team-dispatch-team','team-dispatch-text','team-dispatch-close','team-dispatch-manage'])$(id).disabled=teamDispatchBusy;
}
function saveTeamDispatchDraft(){
  if(teamDispatchSource)sessionStorage.setItem('team-dispatch-draft:'+chatKey(teamDispatchSource.id,teamDispatchSource.host),JSON.stringify({sourceText:teamDispatchSource.text,text:$('team-dispatch-text').value,teamId:$('team-dispatch-team').value}));
  syncTeamDispatch();
}
async function openTeamDispatch(){
  if(currentTeam||sending||!currentId||!state||state.readOnly||state.loadingHistory||state.activating)return;
  if(!attachments.ready()||attachments.ids().length){toast('请先移除附件后再交给团队，或在团队对话中发送附件。');return;}
  const request=++teamDispatchRequest,project={key:state.project,cwd:state.cwd};
  teamDispatchSource={id:currentId,host:currentHost,text:$('message').value};teamDispatchTeams=[];
  let draft;try{draft=JSON.parse(sessionStorage.getItem('team-dispatch-draft:'+chatKey()));}catch{}
  if(draft?.sourceText!==teamDispatchSource.text)draft=null;
  $('team-dispatch-text').value=draft?.text??teamDispatchSource.text;
  $('team-dispatch-team').replaceChildren(new Option(t('正在加载团队…'),''));
  $('team-dispatch-error').textContent='';$('team-dispatch-manage').hidden=true;
  syncTeamDispatch();$('team-dispatch-dialog').showModal();
  try{
    const value=await teamRequest('/api/teams');
    if(request!==teamDispatchRequest)return;
    teamDispatchTeams=(value.teams||[]).filter(team=>team.leadSessionId);
    teamChat?.setTeams(value.teams||[]);renderList();renderTeamSidebarTeams();
    $('team-dispatch-team').replaceChildren(...teamDispatchTeams.map(team=>new Option(team.name,team.id)));
    const preferred=teamChat?.teamById(draft?.teamId)||teamChat?.teamForProject(project);
    if(preferred&&teamDispatchTeams.some(team=>team.id===preferred.id))$('team-dispatch-team').value=preferred.id;
    if(!teamDispatchTeams.length){$('team-dispatch-error').textContent=t('还没有团队。');$('team-dispatch-manage').hidden=false;}
  }catch(error){if(request===teamDispatchRequest)$('team-dispatch-error').textContent=t(error.message);}
  finally{if(request===teamDispatchRequest)syncTeamDispatch();}
}
async function submitTeamDispatch(event){
  event.preventDefault();
  const source=teamDispatchSource,team=teamDispatchTeams.find(row=>row.id===$('team-dispatch-team').value),text=$('team-dispatch-text').value;
  if(teamDispatchBusy||!source||!team)return;
  if(!text.trim()||[...text].length>10000){$('team-dispatch-error').textContent=t('请输入 1–10000 字的任务。');return;}
  saveTeamDispatchDraft();
  // 独立幂等键：网络失败、关闭重开或刷新后重试，不重复向团队派单。
  const key='team-dispatch:'+chatKey(source.id,source.host)+':'+team.id;let pending;
  try{pending=JSON.parse(sessionStorage.getItem(key));}catch{}
  if(!pending||pending.teamId!==team.id||pending.body?.text!==text){
    const {teamIssueRoutingVersion,teamQueueVersion}=teamSubmissionFields(team.id);
    const fields={teamIssueRoutingVersion};if(teamQueueVersion)fields.queueVersion=teamQueueVersion;
    pending={teamId:team.id,body:{id:uuid(),text,intent:'task',mode:'send',workMode:'default',uiLocale:BridgeI18n.locale(),...fields}};
  }
  sessionStorage.setItem(key,JSON.stringify(pending));teamDispatchBusy=true;syncTeamDispatch();$('team-dispatch-error').textContent='';
  try{
    const result=await api('/api/teams/'+encodeURIComponent(team.id)+'/inputs',pending.body);
    if(!['accepted','queued'].includes(result.status))throw Error(t('消息可能已送达，请检查聊天记录。再次点击不会重复提交。'));
    sessionStorage.removeItem(key);
    sessionStorage.removeItem('team-dispatch-draft:'+chatKey(source.id,source.host));
    if(text===source.text){
      const draftKey='draft:'+chatKey(source.id,source.host);
      if(sessionStorage.getItem(draftKey)===source.text)sessionStorage.removeItem(draftKey);
      if(currentId===source.id&&currentHost===source.host&&$('message').value===source.text)clearComposerDraft(source.id,source.host);
    }
    $('team-dispatch-dialog').close();toast(t('任务已交给团队：')+team.name);
  }catch(error){if($('team-dispatch-dialog').open)$('team-dispatch-error').textContent=t(error.message);}
  finally{teamDispatchBusy=false;syncTeamDispatch();syncSendButton();}
}
$('team-dispatch-button').onclick=()=>openTeamDispatch().catch(error=>toast(error.message));
$('team-dispatch-form').onsubmit=submitTeamDispatch;
$('team-dispatch-text').oninput=saveTeamDispatchDraft;
$('team-dispatch-team').onchange=saveTeamDispatchDraft;
$('team-dispatch-close').onclick=()=>{if(!teamDispatchBusy)$('team-dispatch-dialog').close();};
$('team-dispatch-dialog').addEventListener('cancel',event=>{if(teamDispatchBusy)event.preventDefault();});
$('team-dispatch-dialog').addEventListener('close',()=>{teamDispatchRequest++;teamDispatchSource=null;});
$('team-dispatch-manage').onclick=()=>{$('team-dispatch-dialog').close();openTeamDashboard();};
function createTeamDashboardShell(root){
  const page=el('section','team-dashboard-page');page.id='team-dashboard-page';page.hidden=true;
  const header=el('header','team-dashboard-header');
  const heading=el('div','team-dashboard-heading');
  teamDashboardTitle=el('h1','',t('团队运行'));
  teamDashboardSummary=el('p','team-dashboard-summary muted');
  heading.append(teamDashboardTitle,teamDashboardSummary);
  const back=el('button','team-dashboard-back icon-button','‹');back.type='button';
  back.setAttribute('aria-label',t('返回聊天列表'));back.setAttribute('data-i18n-aria-label','返回聊天列表');
  back.onclick=leaveTeamDashboard;
  header.append(back,heading);
  const content=el('div','team-dashboard-body');content.append(root);
  page.append(header,content);$('main').append(page);
  return page;
}
// 侧栏 Tab 只决定左侧显示哪份列表，与右侧打开的内容解耦：切 Tab 不关闭、
// 不替换已打开的聊天/团队/Run，从哪份列表打开的也不反过来改写 Tab。
// 按标签页记住所选 Tab，刷新后左侧列表不跳变。
let sidebarView=(()=>{try{return sessionStorage.getItem('sidebar-view')==='teams'?'teams':'chats';}catch{return 'chats';}})();
function showSidebarView(view){
  sidebarView=view==='teams'?'teams':'chats';
  try{sessionStorage.setItem('sidebar-view',sidebarView);}catch{}
  syncWorkspaceNavigation();
}
function syncWorkspaceNavigation(){
  const teamOpen=sidebarView==='teams';
  const teamsButton=$('teams-button'),chatsButton=$('chats-button');
  teamsButton?.classList.toggle('active',teamOpen);
  chatsButton?.classList.toggle('active',!teamOpen);
  teamsButton?.setAttribute('aria-current',teamOpen?'page':'false');
  chatsButton?.setAttribute('aria-current',teamOpen?'false':'page');
  const sidebarTitle=$('sidebar-title-text');
  if(sidebarTitle)sidebarTitle.textContent=t(teamOpen?'团队':'聊天');
  const show=(selector,visible)=>{const node=document.querySelector(selector);if(node)node.hidden=!visible;};
  show('#new-chat',!teamOpen);show('#refresh',!teamOpen);show('#search-field',!teamOpen);
  document.querySelector('.list-filters')?.toggleAttribute('hidden',teamOpen);
  show('#sessions',!teamOpen);show('#team-sidebar-list',teamOpen);
  if(teamOpen)renderTeamSidebarTeams();
}
function renderTeamSidebarTeams(teams=teamChat?.teams||[]){
  const root=$('team-sidebar-list');if(!root)return;
  root.replaceChildren();
  // 团队 Tab 的总览入口：Tab 切换不再自动打开工作台，从这里进入。
  if(teamDashboardPage){
    const overview=el('button','team-sidebar-item team-sidebar-overview');overview.type='button';
    // 做成可点的入口卡：标题带箭头，副标题说明进去能看什么，不再像分组小标题。
    overview.append(el('strong','',t('团队运行总览')),el('small','',t('全部团队的 Run、事项和待处理')));
    overview.classList.toggle('selected',!teamDashboardPage.hidden);
    overview.onclick=()=>openTeamDashboard();
    root.append(overview);
  }
  for(const team of teams){
    const item=el('button','team-sidebar-item');item.type='button';
    item.setAttribute('aria-label',team.name+' · '+t('打开团队聊天'));
    const latest=teamsPanel?.teamLatestRun(team.id);
    const summary=latest
      ?[t(TEAM_RUN_STATUS_LABELS[latest.status]||latest.status),latest.nextAction?.label&&t(latest.nextAction.label)].filter(Boolean).join(' · ')
      :((team.members||[]).length+' '+t('名成员'));
    item.append(el('strong','',team.name),el('small','',summary));
    // 高亮跟随右侧实际显示的团队聊天；工作台或 Run 页在前台时不残留旧高亮。
    item.classList.toggle('selected',currentTeam?.id===team.id&&!!teamDashboardPage?.hidden&&$('team-run').hidden);
    item.onclick=()=>openTeamChat(team).catch(error=>toast(error.message));
    root.append(item);
  }
  if(!teams.length)root.append(el('p','team-sidebar-empty muted',t('还没有团队。')));
}
function renderTeamDashboardSummary(panel=teamsPanel){
  if(!panel||!teamDashboardSummary)return;
  const stats=panel.runStats('records');
  // 页头统计的是 Run（runStats('records')），写明对象，避免和事项视图的「需处理事项」对不上。
  const en=BridgeI18n.language()==='en',count=(n,zh,one,many)=>en?n+' '+(n===1?one:many):n+' '+zh;
  const parts=[count(stats.teams,'个团队','team','teams'),count(stats.active,'个 Run 运行中','run active','runs active'),count(stats.attention,'个 Run 待处理','run needs attention','runs need attention')];
  if(panel.lastSynced)parts.push(t('同步于')+' '+panel.lastSynced);
  teamDashboardSummary.textContent=parts.join(' · ');
}
function openTeamDashboard({fromRoute=false}={}){
  if(!teamDashboardPage)return;
  invalidatePendingChatOpen();
  loadGraphLayout();
  if(fromRoute)teamDashboardPushed=!!history.state?.teamDashboard;
  else if(location.hash!=='#teams'){
    history.pushState({teamDashboard:true},'','#teams');teamDashboardPushed=true;
  }
  const wasHidden=teamDashboardPage.hidden;
  teamDashboardPage.hidden=false;
  $('welcome').hidden=true;$('chat').hidden=true;$('team-run').hidden=true;
  $('app').classList.remove('chat-open');$('app').classList.add('team-open');
  // 深链 #teams、「管理团队」等入口不改写侧栏 Tab（N1），只刷新高亮。
  syncWorkspaceNavigation();
  renderTeamDashboardSummary();
  if(wasHidden){teamRunScreen?.close();$('team-run').hidden=true;openRunRoute='';teamsPanel?.refreshAll();teamsPanel?.startPolling();}
}
function hideTeamDashboard({fromRoute=false}={}){
  if(!teamDashboardPage||teamDashboardPage.hidden)return;
  teamDashboardPage.hidden=true;teamsPanel?.stopPolling();$('app').classList.remove('team-open');syncWorkspaceNavigation();
  if(fromRoute)teamDashboardPushed=!!history.state?.teamDashboard;
}
function leaveTeamDashboard(){
  const canReturn=teamDashboardPushed;
  hideTeamDashboard({fromRoute:true});
  if(canReturn)history.back();
  else{
    if(location.hash==='#teams')history.replaceState(null,'',location.pathname+location.search);
    if($('chat').hidden&&$('team-run').hidden)$('welcome').hidden=false;
  }
}
teamDashboardPage=createTeamDashboardShell($('teams-content'));
const teamsPanel=typeof TeamsPanel==='undefined'?null:new TeamsPanel({root:$('teams-content'),request:teamRequest,openRun:(teamId,runId)=>openTeamRun(teamId,runId),openChat:openTeamChat,onChange:teams=>{teamChat?.setTeams(teams);renderList();renderTeamSidebarTeams(teams);},onRender:panel=>{renderTeamDashboardSummary(panel);renderTeamSidebarTeams(panel.teams);}});
const teamRunScreen=typeof TeamRunScreen==='undefined'?null:new TeamRunScreen({root:$('team-run'),request:teamRequest,openChat:openRunConversation,onUnauthorized:()=>showLogin(),onNavigateAway:closeTeamRunView});
/* #run=teamId/runId 深链（阶段四通知 click 载荷契约）：与 #team=、#id~host 等
   前缀互斥，enter()/hashchange 统一按 run→聊天 的顺序分发；id 段与聊天
   深链同口径 [\w.-]{1,128}（team/run 均为 UUID）。 */
let openRunRoute=''; // 已打开的 #run= 路由：openTeamRun 用 replaceState 写 hash，此值防 hashchange 回声重开
function parseTeamHash(){
  if(!location.hash.startsWith('#team='))return null;
  const teamId=decodeURIComponent(location.hash.slice(6));
  return /^[\w.-]{1,128}$/.test(teamId)?{teamId}:null;
}
function parseRunHash(){
  if(!location.hash.startsWith('#run='))return null;
  const rest=location.hash.slice(5),slash=rest.indexOf('/');
  if(slash<=0)return null;
  const teamId=decodeURIComponent(rest.slice(0,slash)),runId=decodeURIComponent(rest.slice(slash+1));
  return /^[\w.-]{1,128}$/.test(teamId)&&/^[\w.-]{1,128}$/.test(runId)?{teamId,runId}:null;
}
// Run 页的返回按钮始终回到所属团队会话，包括直接打开 #run= 深链的桌面场景；
// 仅当团队已被删除、无法还原时才退回原来的列表/历史分支。
function closeTeamRunView(){
  const team=teamRunScreen?.team||teamChat?.teamById(teamRunScreen?.teamId);
  teamRunScreen?.close();openRunRoute='';
  if(teamRunReturnsBack){teamRunReturnsBack=false;history.back();return;}
  if(team){openTeamChat(team).catch(error=>toast(error.message));return;}
  if(detailPushed&&location.hash){history.back();return;}
  $('team-run').hidden=true;
  $('app').classList.remove('chat-open','team-open');
  if(location.hash.startsWith('#run='))history.replaceState(null,'',location.pathname+location.search);
  // 没有打开中的聊天时回欢迎页；聊天仍打开的场景由 openChat 负责显隐。
  if($('chat').hidden)$('welcome').hidden=false;
  syncWorkspaceNavigation();
}
function openTeamRun(teamId,runId,fromRoute=false,taskId='',pendingRow=null){
  if(!teamRunScreen)return;
  invalidatePendingChatOpen();
  loadGraphLayout();loadSwarmPanel();loadMarkdownRenderer();
  const fromDashboard=!!teamDashboardPage&&!teamDashboardPage.hidden;
  openRunRoute='#run='+encodeURIComponent(teamId)+'/'+encodeURIComponent(runId);
  if(fromRoute&&history.state?.teamRunReturnBack)teamRunReturnsBack=true;
  // 从团队聊天（画布、执行记录）进入本团队 Run 与工作台来源一样压一条历史，
  // 让返回按钮与浏览器/手势返回都回到团队聊天（docs/navigation-states.md N6）。
  const fromTeamChat=!fromRoute&&!fromDashboard&&currentTeam?.id===teamId&&!$('chat').hidden&&location.hash==='#team='+encodeURIComponent(teamId);
  if(fromDashboard)hideTeamDashboard({fromRoute:true});
  if((fromDashboard||fromTeamChat)&&!fromRoute){history.pushState({teamRunReturnBack:true},'',openRunRoute);teamRunReturnsBack=true;}
  // 其余列表/会话内互跳沿用现有路由行为；
  // 分享/通知 click 落 URL 的场景由 enter()/hashchange 显式解析。
  else if(!fromDashboard&&location.hash!==openRunRoute)showDetailRoute(openRunRoute);
  $('teams-dialog').close();
  $('welcome').hidden=true;$('chat').hidden=true;$('team-run').hidden=false;
  $('app').classList.remove('team-open');$('app').classList.add('chat-open');
  syncWorkspaceNavigation();
  return teamRunScreen.openRun(teamId,runId).then(()=>{
    if($('team-run').hidden||teamRunScreen.teamId!==teamId||teamRunScreen.runId!==runId)return;
    syncDocumentTitle();
    if(taskId)requestAnimationFrame(()=>teamRunScreen.revealTask(taskId));
    if(pendingRow&&teamRunScreen.detail&&!teamRunScreen.revealPendingRequest(pendingRow)){
      toast('该请求已处理或撤回');
      refreshActivity();
    }
  });
}
/* 团队工作台独立使用 #teams 深链；Run 摘要只在工作台可见时 15s 轮询。 */
if(teamsPanel){
  $('teams-button').onclick=()=>showSidebarView('teams');
  $('chats-button').onclick=()=>showSidebarView('chats');
}
