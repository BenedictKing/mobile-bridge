'use strict';
/* ACP 账号池面板：展示池内账号与窗口额度，支持捕获本机当前登录态
   （新账号导入 / 已有账号更新凭证）、删除快照、网关内登录
   （device flow / 扫码 / OAuth 轮询）、手动刷新额度、切换账号、自动切换开关与分窗口阈值，
   以及备注名（卡片内就地编辑）。kimi/zcode/minimax/workbuddy 各实例化一个。 */
const REMARK_MAX_LENGTH=40; // 与网关 accpool.maxRemarkRunes 一致
// 备注输入框失焦后多久补上被推迟的重绘；其间若还有指针按着就等它松开，最多等这么久。
const EDIT_FLUSH_MS=400,EDIT_FLUSH_MAX_WAIT=3000;

/* 各 kind 的登录配置：providers 非空时登录前先选择（minimax/workbuddy 的
   区域/档位、zcode 的 OAuth provider）。 */
const POOL_LOGIN={
  kimi:{},
  minimax:{providers:[{value:'cn',label:'国内版'},{value:'en',label:'国际版'}]},
  workbuddy:{providers:[{value:'cn',label:'国内版（CodeBuddy / WorkBuddy）'},{value:'ai',label:'国际版（WorkBuddy AI）'}]},
  zcode:{providers:[{value:'zai',label:'z.ai'},{value:'bigmodel',label:'BigModel（智谱）'}]},
};

/* 国际版（WorkBuddy AI）新号要先提交地区再领一次性 trial 才能对话，
   否则腾讯回 14017 trial not activated。地区由使用者决定，这里只给官网短名单。 */
const WORKBUDDY_AI_REGIONS=[
  {code:'HK',label:'中国香港'},{code:'MO',label:'中国澳门'},{code:'SG',label:'新加坡'},
  {code:'TH',label:'泰国'},{code:'PH',label:'菲律宾'},{code:'MY',label:'马来西亚'},{code:'ID',label:'印度尼西亚'},
];

// 正在输入备注的输入框（所在容器 container 内）持有焦点：此时不能整块重建它。
function remarkTyping(container){
  const active=typeof document!=='undefined'?document.activeElement:null;
  return !!active&&!!active.closest?.('.pool-remark')&&!!container?.contains?.(active);
}

class PoolPanel {
  constructor({root,read,request,readLogin,kind,label,onRender=()=>{},onFocus=()=>{}}){
    // onRender：每次重绘后通知「全部」视图同步；onFocus：从「全部」里发起需要登录框的操作时切到本池标签。
    Object.assign(this,{root,read,request,readLogin,kind,label,onRender,onFocus});
    this.value=null;this.loading=false;this.busy=false;this.error='';this.notice='';
    this.login=null; // {session, challenge, provider, reauthId, timer, deadline}
    this.editing=null; // 备注名编辑中的账号：{id, value(草稿), error, saving, focus, select}
    this.renderPending=false; // 输入备注时被推迟的重绘，编辑框失焦或关闭后补上
    this.composedAt=0; // 上次输入法组词结束的时刻
    this.resets=new Map(); // 账号 id/卡类型 → {requestId, error}：没有成功的用卡请求，重试时沿用同一标识
  }
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  button(text,fn){const n=this.node('button',text);n.type='button';n.onclick=fn;return n;}
  time(ms){return typeof ms==='number'&&ms>0?new Date(ms).toLocaleString():BridgeI18n.t('暂未提供');}
  resetTime(value){if(!value)return BridgeI18n.t('暂未提供');const t=new Date(value);return isNaN(t)?value:t.toLocaleString();}
  // 相对时长：「X 天 X 小时后重置」；不足一分钟或已过期则提示刷新（悬浮仍保留绝对时间）。
  spanText(minutes){
    const t=BridgeI18n.t;
    const days=Math.floor(minutes/1440),hours=Math.floor(minutes%1440/60),rest=minutes%60;
    const parts=days>0?[days+t(' 天'),hours>0?hours+t(' 小时'):'']:
      hours>0?[hours+t(' 小时'),rest>0?rest+t(' 分钟'):'']:[rest+t(' 分钟')];
    return parts.filter(Boolean).join(' ');
  }
  untilText(value,suffix){
    const t=BridgeI18n.t;
    if(!value)return '';
    const at=new Date(value).getTime();
    if(isNaN(at))return String(value);
    const minutes=Math.floor((at-Date.now())/60000);
    if(minutes<1)return t('等待刷新');
    return this.spanText(minutes)+t(suffix||'后重置');
  }
  // 「X 分钟前」；不足一分钟视为刚刚（悬浮保留绝对时间）。
  agoText(ms){
    const t=BridgeI18n.t;
    if(typeof ms!=='number'||!(ms>0))return '';
    const minutes=Math.floor((Date.now()-ms)/60000);
    if(minutes<1)return t('刚刚');
    return this.spanText(minutes)+t('前');
  }
  windowLabel(w){
    const t=BridgeI18n.t;
    if(w.windowUnit==='minute'&&w.windowDuration){
      const mins=w.windowDuration;
      if(mins%1440===0)return mins/1440+t(' 天');
      if(mins%60===0)return mins/60+t(' 小时');
      return mins+t(' 分钟');
    }
    if(!w.windowUnit)return '';
    return ({minute:t('分钟'),hour:t('小时'),day:t('天'),week:t('周')})[w.windowUnit]||'';
  }
  async refresh(){
    if(this.loading||this.busy)return;
    this.loading=true;this.error='';this.render();
    try{this.value=await this.read();}
    catch(error){this.error=error.message;}
    finally{this.loading=false;this.render();}
  }
  async perform(action,payload={}){
    if(this.busy)return;
    this.busy=true;this.error='';this.render();
    let succeeded=false;
    try{this.value=await this.request(action,payload);succeeded=true;}
    catch(error){this.error=error.message;}
    finally{
      this.busy=false;
      // checkin/provision/capture 由服务端回执给出具体通知；阈值保存另有 notice，这里只补其余静默成功的动作。
      if(succeeded&&!this.error&&!this.value?.error){
        const notice=action==='settings'
          ?(payload.autoSwitch!==undefined?'自动切换设置已保存':payload.autoResetCard!==undefined?'自动用卡设置已保存':null)
          :({refresh:'额度已刷新',switch:'账号已切换',remove:'账号已删除'})[action];
        if(notice)globalThis.BridgeFeedback?.ok(notice);
      }
      this.render();
    }
  }
  async switchTo(row){
    const t=BridgeI18n.t;
    const confirmation=this.kind==='zcode'
      ?'确认已结束 ZCode 桌面端所有任务（包括未在网关打开的会话）？切换会强制退出并重启桌面端；网关检测到运行回合或待答请求时会拒绝切换。'
      :'确认切换账号？有回合进行中时无法切换；可写会话将以新账号重连，只读历史保持可读。';
    if(!window.confirm(t(confirmation)+'\n'+this.accountRef(row)))return;
    await this.perform('switch',{id:row.id,confirmed:true});
  }
  // 套餐一行的读数：版本 + 等级，例如「V2 Pro」；只有其一时显示其一。
  planText(row){return [row.plan?.version,row.quota?.levelName||row.levelName].filter(Boolean).join(' ');}
  planMeta(plan){
    const t=BridgeI18n.t,cycle=String(plan?.billingCycle||'');
    const label=/year|^annual/i.test(cycle)?t('包年'):/quarter/i.test(cycle)?t('包季'):/month/i.test(cycle)?t('包月'):'';
    const date=plan?.renewDate?t('{date} 自动续费').replace('{date}',plan.renewDate):plan?.expireDate?t('{date} 到期').replace('{date}',plan.expireDate):'';
    return [label,date].filter(Boolean).join(' · ');
  }
  /* 重置卡：张数与最早到期日，持有的每种卡一个使用按钮（备用账号也能用）。
     窗口没有已用额度时用卡没有意义，按钮置灰，原因收进按钮上的图标提示。 */
  resetRows(box,row,resets){
    const t=BridgeI18n.t,quota=row.quota;
    const day=value=>new Date(value).toLocaleDateString(undefined,{month:'numeric',day:'numeric'});
    const kinds=[
      {type:'FIVE_HOUR',name:'5 小时',count:resets.fiveHourCards,expireAt:resets.fiveHourExpireAt,label:'使用 5 小时卡',idle:'5 小时额度还没有使用，暂时不用重置',
        window:(quota.limits||[]).find(w=>!w.auxiliary&&w.windowDuration===300)||(quota.limits||[]).find(w=>!w.auxiliary)},
      {type:'WEEK',name:'周卡',count:resets.weekCards,expireAt:resets.weekExpireAt,label:'使用周卡',idle:'周额度还没有使用，暂时不用重置',window:quota.weekly},
    ];
    const held=kinds.filter(kind=>kind.count>0),expiries=held.map(kind=>kind.expireAt).filter(Boolean);
    // 只列持有的卡的类型和张数；一张卡都没有时只有总张数。
    this.quotaWindow(box,{label:t('重置卡'),value:String(resets.availableCount),inline:true,
      note:[...held.map(kind=>t(kind.name)+' '+kind.count),expiries.length?t('最早 {date} 到期').replace('{date}',day(Math.min(...expiries))):''].filter(Boolean).join(' · ')});
    const usable=held.filter(kind=>kind.window?.limit>0);
    const failed=kinds.map(kind=>this.resets.get(row.id+'/'+kind.type)?.error).filter(Boolean);
    if(!usable.length&&!failed.length)return;
    const area=this.node('div',undefined,'pool-reset'),actions=this.node('div',undefined,'pool-reset-actions');
    if(usable.length)area.append(actions);
    for(const kind of usable){
      const idle=!(kind.window.used>0),use=this.button(t(kind.label),()=>this.useResetCard(row,kind));
      use.disabled=this.busy||this.loading||idle;actions.append(use);
      if(idle&&!this.explainDisabled(use,t(kind.idle)))area.append(this.node('p',t(kind.idle),'account-muted'));
    }
    for(const text of failed){const line=this.node('p',this.resetError(text),'error');line.setAttribute('role','alert');area.append(line);}
    box.append(area);
  }
  /* 置灰的按钮带一个图标，原因在悬停、键盘聚焦或点按时弹出。真正 disabled 的按钮收不到这些事件，
     手机上就看不到原因，所以改用 aria-disabled，点按只弹提示。提示以 popover 进入顶层，不会被弹窗的
     滚动区裁掉；点别处和 Esc 由浏览器收起。不支持 popover 时返回 false，由调用方直接写出原因。 */
  explainDisabled(button,text){
    if(typeof button.showPopover!=='function')return false;
    const tip=this.node('span',text,'pool-tip'),opened=()=>tip.matches(':popover-open');
    tip.id='pool-tip-'+(++poolTips);tip.popover='auto';tip.setAttribute('role','tooltip');
    button.disabled=false;button.setAttribute('aria-disabled','true');button.setAttribute('aria-describedby',tip.id);
    button.append(BridgeIcons.info());button.after(tip);
    const hide=()=>{if(opened())tip.hidePopover();};
    const show=()=>{
      if(!button.isConnected||opened())return;
      tip.showPopover();
      // 默认在按钮上方、与按钮左边对齐（居中会压到旁边的卡片），靠边时收进视口，上方放不下就放到下面。
      const at=button.getBoundingClientRect(),box=tip.getBoundingClientRect(),edge=8,gap=6;
      const above=at.top-gap-box.height;
      tip.style.left=Math.max(edge,Math.min(at.left,document.documentElement.clientWidth-edge-box.width))+'px';
      tip.style.top=(above>=edge?above:at.bottom+gap)+'px';
      document.addEventListener('scroll',hide,{capture:true,passive:true,once:true});
    };
    button.onclick=show;
    button.onpointerenter=event=>{if(event.pointerType==='mouse')show();};
    button.onpointerleave=event=>{if(event.pointerType==='mouse')hide();};
    // 聚焦到屏幕外的按钮会先滚动，等这一帧的滚动事件过去再弹，免得刚弹出就被收起。
    button.onfocus=()=>requestAnimationFrame(()=>{if(button.matches(':focus-visible'))show();});
    button.onblur=hide;
    return true;
  }
  // 网关的失败说明是「结论：官方原文」，只翻译结论。
  resetError(text){
    const cut=text.indexOf('：'),t=BridgeI18n.t;
    return cut<0?t(text):t(text.slice(0,cut))+t('：')+text.slice(cut+1);
  }
  // 用一张卡：逐次确认。请求没有成功时保留标识和原因，重试沿用同一标识，不会多用一张。
  async useResetCard(row,{type,window:quotaWindow}){
    if(this.busy||this.loading)return;
    const t=BridgeI18n.t,week=type==='WEEK',weekly=row.quota?.weekly;
    const percent=w=>Math.round(w.used/w.limit*1000)/10;
    const lines=[t(week?'确认使用一张周重置卡？':'确认使用一张 5 小时重置卡？'),this.accountRef(row),
      [t(week?'周额度已用 ':'5 小时额度已用 ')+percent(quotaWindow)+'%',quotaWindow.resetAt?this.resetMeta(quotaWindow.resetAt,'后重置'):''].filter(Boolean).join(' · ')];
    if(week)lines.push(t('5 小时额度会一起恢复。'));
    else if(weekly?.limit>0&&percent(weekly)>=(this.value?.thresholds?.longTerm??99))lines.push(t('周额度已用尽，恢复 5 小时额度后仍然无法使用。'));
    lines.push(t('用掉的卡无法退回。'));
    if(!window.confirm(lines.join('\n')))return;
    // 局域网 http 页面不是安全上下文，没有 crypto.randomUUID，用 app.js 的 uuid()。
    const key=row.id+'/'+type,attempt=this.resets.get(key)||{requestId:typeof uuid==='function'?uuid():crypto.randomUUID()};
    attempt.error='';this.resets.set(key,attempt);
    this.busy=true;this.error='';this.render();
    try{
      this.value=await this.request('reset-card',{id:row.id,resetType:type,requestId:attempt.requestId,confirmed:true});
      this.resets.delete(key);
      const done=this.value?.resetCard||{};
      globalThis.BridgeFeedback?.ok(done.outcome==='nothingToReset'?'当前没有可重置的额度窗口':done.refreshed===false?'已使用重置卡，额度稍后更新':'已使用重置卡，额度已刷新');
    }catch(error){
      attempt.error=String(error?.message||error);
      // 网关在用卡前会重读额度：重新取一次，让卡片与它看到的一致。读不到就保留原数据。
      try{this.value=await this.read();}catch{/* 错误已写在卡片上 */}
    }finally{this.busy=false;this.render();}
  }
  removeAccount(row){
    const t=BridgeI18n.t;
    if(!window.confirm(t('仅删除池中保存的账号快照，不影响本机当前的登录态。确认删除？')+'\n'+this.accountRef(row)))return;
    this.perform('remove',{id:row.id,confirmed:true});
  }
  // CodeBuddy CN 每日签到：成功后后端顺带刷新额度，回执 message 作为通知。
  async checkin(row){
    await this.perform('checkin',{id:row.id});
    const done=this.value&&this.value.checkin;
    if(done&&done.message)this.showNotice(done.message);
  }
  // 国际版待开通账号：提交所选地区并领取一次性 trial。
  async provision(row,region){
    await this.perform('provision',{id:row.id,region});
    const done=this.value&&this.value.provision;
    if(done&&done.message)this.showNotice(done.message);
  }
  async capture(){
    const t=BridgeI18n.t;
    await this.perform('capture');
    const captured=this.value&&this.value.captured;
    if(captured&&captured.id){
      this.notice=(captured.created?t('已导入当前登录账号：'):t('已从当前登录态更新账号：'))+captured.id;
      // 5.6 起桌面在磁盘上只留 $wbEncrypted 信封：捕获只能拿到密文，
      // 既读不到额度也切不了号，要明文必须走网关内扫码登录。
      if(captured.envelope){
        this.notice=t('捕获到的是 WorkBuddy 加密信封凭据，读不到额度；请在该账号上点「扫码重新登录」换一份明文凭据。');
        this.noticeError=true;
      }
      this.render();
    }
  }
  stopLoginPolling(){
    if(this.login&&this.login.timer){clearInterval(this.login.timer);}
    if(this.login)this.login.timer=null;
  }
  openLogin(reauthId,variant){
    const t=BridgeI18n.t;
    const config=POOL_LOGIN[this.kind];
    if(!config)return;
    this.stopLoginPolling();
    const providers=config.providers||[];
    // 重新登录时默认选中该账号原来的档位，别把 cn 的号登进 ai 的二维码。
    const preferred=providers.find(option=>option.value===String(variant||'').toLowerCase())||providers[0];
    this.login={session:null,challenge:null,reauthId:reauthId||'',provider:preferred?preferred.value:'',phase:'pick',error:''};
    if(!providers.length)this.startLogin();
    this.render();
  }
  async startLogin(){
    const t=BridgeI18n.t,login=this.login;
    if(!login)return;
    login.phase='waiting';login.error='';this.render();
    try{
      const result=await this.request('login',{provider:login.provider,reauthId:login.reauthId});
      login.session=result.login;login.challenge=result.challenge||{};
      login.deadline=Date.now()+(login.challenge.expiresIn||600)*1000;
      this.render();
      this.stopLoginPolling();
      login.timer=setInterval(()=>this.pollLogin(),2000);
    }catch(error){login.phase='pick';login.error=error.message;this.render();}
  }
  async pollLogin(){
    const t=BridgeI18n.t,login=this.login;
    if(!login||!this.readLogin)return;
    try{
      const result=await this.readLogin();
      const session=result.login;
      if(!session)return;
      login.session=session;
      if(session.status==='done'){
        this.stopLoginPolling();
        const accountId=session.accountId||'';
        this.login=null;
        await this.refresh();
        this.notice=t('登录成功')+(accountId?'：'+accountId:'');
        this.render();
        return;
      }
      if(session.status==='failed'||session.status==='cancelled'){
        this.stopLoginPolling();
        login.phase='pick';
        login.error=session.error||t('登录未完成');
        login.session=null;this.render();
        return;
      }
      if(login.deadline&&Date.now()>login.deadline)this.render();
    }catch(error){/* 会话已被取代或网关重启：保持等待，下轮再试 */}
  }
  async cancelLogin(){
    const login=this.login;
    if(!login||login.cancelling)return;
    login.cancelling=true;this.error='';this.render();
    try{
      await this.request('login/cancel');
      // 请求期间轮询可能已完成登录：不要把「已取消」盖在「登录成功」上。
      if(this.login===login){this.stopLoginPolling();this.login=null;this.notice=BridgeI18n.t('登录已取消');}
    }catch(error){
      // 服务端可能仍在等待授权，取消失败时保留登录框与错误，让用户重试。
      if(this.login===login){delete login.cancelling;this.error=error.message||BridgeI18n.t('取消登录失败，请重试');}
      this.render();
      return;
    }
    this.render();
  }
  loginBox(){
    const t=BridgeI18n.t,login=this.login;
    const box=this.node('section',undefined,'account-bucket pool-login');
    const config=POOL_LOGIN[this.kind];
    if(login.phase==='pick'){
      // 从卡片发起的重登写明是哪个账号，免得在多个失效账号之间搞混。
      const target=login.reauthId&&(this.rows().find(row=>row.id===login.reauthId)||{});
      box.append(this.node('h3',target.id?t('重新登录')+' · '+this.accountRef(target):t('添加 {name} 账号').replace('{name}',this.label)));
      if(config.providers){
        const label=this.node('label',undefined,'pool-login-provider');
        const select=document.createElement('select');
        for(const p of config.providers){const option=document.createElement('option');option.value=p.value;option.textContent=t(p.label);select.append(option);}
        select.value=login.provider;select.onchange=()=>{login.provider=select.value;};
        label.append(select);box.append(label);
      }
      if(login.error)box.append(this.node('p',login.error,'error'));
      const start=this.button(t('开始登录'),()=>this.startLogin());
      const cancel=this.button(t('取消'),()=>{this.login=null;this.render();});
      box.append(start,cancel);
      return box;
    }
    const challenge=login.challenge||{};
    box.append(this.node('h3',t('等待完成登录…')));
    if(challenge.userCode){
      const code=this.node('p',undefined,'pool-login-code');
      code.append(this.node('strong',challenge.userCode));
      box.append(code);
    }
    if(challenge.url){
      const link=this.node('a',challenge.url);link.href=challenge.url;link.target='_blank';link.rel='noopener noreferrer';
      const line=this.node('p');line.append(link);box.append(line);
      const copy=this.button(t('复制链接'),()=>window.BridgeClipboard?.copy(()=>challenge.url,copy));
      box.append(copy);
    }
    if(login.deadline){
      const left=Math.max(0,Math.round((login.deadline-Date.now())/1000));
      box.append(this.node('p',t('请在有效期内完成授权，剩余约 ')+Math.floor(left/60)+t(' 分钟'),'account-muted'));
    }
    const cancel=this.button(login.cancelling?t('正在取消…'):t('取消登录'),()=>this.cancelLogin());
    cancel.disabled=!!login.cancelling;
    box.append(cancel);
    return box;
  }
  // 一条额度窗口：标题 + 读数 + 进度条 + 重置/到期说明；非辅助窗口用量 ≥85% 时用警示色突出。
  // note 是跟在读数后面的说明；inline 用于没有进度条的行（套餐、重置卡）：标题、读数、说明连着排在左侧。
  quotaWindow(box,{label,value,pct=null,meta='',note='',title='',hint='',high=false,inline=false}){
    const t=BridgeI18n.t,line=this.node('div',undefined,'pool-window'+(high?' high':''));
    const head=this.node('div',undefined,'pool-window-title'+(inline?' inline':'')),name=this.node('span',label);
    if(hint)name.title=hint;
    head.append(name,this.node('strong',value));
    if(note)head.append(this.node('span',' · '+note,'pool-window-note'));
    line.append(head);
    if(pct!=null){const progress=this.node('progress',undefined,'pool-meter');progress.max=100;progress.value=pct;progress.setAttribute('aria-label',t('已用额度'));line.append(progress);}
    if(meta)line.append(this.node('p',meta,'pool-window-meta'));
    if(title)line.title=title;
    box.append(line);
  }
  // 「X 后重置 · 12/10 17:13」：相对时长便于判断，短日期便于和别的账号对齐比较。
  resetMeta(value,suffix){
    const at=new Date(value);
    const short=isNaN(at.getTime())?'':at.toLocaleString(undefined,{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit'});
    return [this.untilText(value,suffix),short].filter(Boolean).join(' · ');
  }
  quotaRows(card,row){
    const t=BridgeI18n.t,box=this.node('div',undefined,'pool-quota');
    if(row.quotaError)box.append(this.node('p',t(row.quotaError),'error'));
    const quota=row.quota;
    if(!quota){box.append(this.node('p',row.quotaError?t('额度读取失败'):t('尚未读取额度'),'account-muted'));card.append(box);return;}
    const membership=quota.membership;
    if(membership&&membership.hasTokenPlan===false)box.append(this.node('p',t('未订阅 Coding Plan'),'error'));
    else if(membership&&membership.tier)box.append(this.node('p',membership.tier,'account-muted'));
    if(this.kind==='zcode'){
      const plan=this.planText(row);
      if(plan)this.quotaWindow(box,{label:t('套餐'),value:plan,note:this.planMeta(row.plan),inline:true});
      if(quota.resetCredits)this.resetRows(box,row,quota.resetCredits);
    }
    const credits=quota.credits;
    if(credits){
      const asNumber=value=>typeof value==='number'?value:(Number(value)||0);
      const badges=(expired,expiringSoon)=>(expired?' · '+t('已到期'):'')+(expiringSoon?' · '+t('7 天内到期'):'');
      const addRow=(label,used,limit,flags,expireAt)=>{
        const pct=limit>0?Math.min(100,Math.max(0,Math.round(used/limit*1000)/10)):null;
        const amount=limit>0?Math.max(0,Math.round(used))+' / '+Math.round(limit):null;
        this.quotaWindow(box,{
          label:label+(flags||''),pct,high:pct!=null&&pct>=85,
          value:amount==null?t('暂未提供'):t('已用 ')+amount+(pct==null?'':' · '+pct+'%'),
          meta:expireAt?this.resetMeta(expireAt,'后到期'):'',title:expireAt?t('到期时间：')+this.time(expireAt):'',
        });
      };
      const resources=(credits.resources||[]).filter(r=>r.packageName||r.packageCode);
      if(resources.length===1&&asNumber(resources[0].total)>0){
        // 只有一个积分包时，汇总行与明细行是同一组数字，只留带包名的一条。
        const r=resources[0],total=asNumber(r.total),remaining=asNumber(r.remaining);
        addRow(r.packageName||r.packageCode,total-remaining,total,badges(r.expired,r.expiringSoon),r.expireAt);
      }else{
        const total=asNumber(credits.totalCapacity),remaining=asNumber(credits.totalRemaining);
        addRow(t('积分'),total-remaining,total,badges(credits.expired,credits.expiringSoon),credits.soonestExpireAt);
        for(const r of resources){
          const itemTotal=asNumber(r.total),itemRemaining=asNumber(r.remaining);
          addRow(r.packageName||r.packageCode,itemTotal-itemRemaining,itemTotal,badges(r.expired,r.expiringSoon),r.expireAt);
        }
      }
    }
    const usedWindow=(w,label,extra={})=>{
      const pct=w.limit>0?Math.min(100,Math.max(0,Math.round(w.used/w.limit*1000)/10)):null;
      this.quotaWindow(box,{
        label,pct,high:!w.auxiliary&&pct!=null&&pct>=85,value:pct==null?t('暂未提供'):t('已用 ')+pct+'%',
        meta:w.resetAt?this.resetMeta(w.resetAt,'后重置'):'',title:w.resetAt?t('恢复时间：')+this.resetTime(w.resetAt):'',...extra,
      });
    };
    // 名称里已写明时长的窗口（MiniMax 的「5小时额度」）不再重复一遍。
    const windowName=w=>[t(w.name||''),/小时/.test(w.name||'')?'':this.windowLabel(w),w.auxiliary?t('辅助'):''].filter(Boolean).join(' · ');
    for(const w of quota.limits||[])usedWindow(w,windowName(w),w.auxiliary?{hint:t('辅助，不影响切换')}:{});
    if(quota.weekly&&quota.weekly.limit>0)usedWindow(quota.weekly,t('周额度'));
    /* 账号同时持有订阅与 Start Plan（体验套餐）时，Start Plan 余额排在订阅窗口之后：
       标题点名归属，不参与切换，所以不用警示色。 */
    const startPlan=quota.startPlan,startLimits=startPlan?.limits||[];
    for(const w of startLimits)usedWindow(w,[t(startPlan.levelName||'Start Plan'),windowName(w)].filter(Boolean).join(' · '),{hint:t('免费体验额度，不影响切换'),high:false});
    if(!quota.limits?.length&&!quota.weekly&&!quota.credits&&!startLimits.length)box.append(this.node('p',t('暂未提供额度信息'),'account-muted'));
    card.append(box);
  }
  thresholdBox(values){
    const t=BridgeI18n.t,box=this.node('details',undefined,'pool-thresholds');
    box.append(this.node('summary',t('切换阈值设置')));
    box.append(this.node('p',t('已用额度达到阈值即执行；100% 表示用尽后执行。'),'account-muted'));
    const fields=this.node('div',undefined,'pool-threshold-fields');
    const add=(key,label,fallback)=>{
      const field=this.node('label',undefined,'pool-threshold-field');
      const input=this.node('input');input.type='number';input.min='1';input.max='100';input.step='0.1';input.inputMode='decimal';
      input.className='pool-threshold-input';input.dataset.key=key;input.value=values[key]??fallback;
      field.append(this.node('span',t(label)),input);fields.append(field);
    };
    add('switch','普通窗口（5 小时 / 天）',99);
    add('longTerm','周 / 月窗口',99);
    if(this.kind==='zcode')add('resetCard','5 小时重置卡主动核销',98);
    box.append(fields);
    const save=this.button(t('保存阈值'),async()=>{
      const thresholds={};
      for(const input of fields.children){
        const control=input.children[1],value=Number(control.value);
        if(!Number.isFinite(value)||value<=0||value>100){this.error=t('阈值必须大于 0 且不超过 100');this.render();return;}
        thresholds[control.dataset.key]=value;
      }
      await this.perform('settings',{thresholds});
      if(!this.error){this.notice=t('阈值已保存');this.render();}
    });
    save.disabled=this.busy||this.loading;box.append(save);
    return box;
  }
  // 需要重登（含 WorkBuddy 信封态：读不到额度也切不了号）的账号单独成组，只给重新登录出口。
  needsLogin(row){return row.status==='reauth_required'||!!row.tokenEnvelope;}
  pills(row){
    const t=BridgeI18n.t,pills=[];
    if(row.active)pills.push(['current',t('当前使用')]);
    if(row.tokenEnvelope)pills.push(['warning',t('信封态')]);
    else if(row.status==='reauth_required')pills.push(['warning',t('需重新登录')]);
    else if(row.status&&row.status!=='active')pills.push(['',({disabled:t('已停用'),cooling_down:t('冷却中')})[row.status]||row.status]);
    else if(!row.active)pills.push(['',t('备用')]);
    return pills;
  }
  // 账号卡片的通知：池标签不可见（如在「全部」里操作）时改走全局 toast，避免提示无处显示。
  showNotice(text,error=false){
    if(!this.root.closest?.('[hidden]')){this.notice=text;this.noticeError=error;this.render();return;}
    if(!error)globalThis.BridgeFeedback?.ok(text);else{this.error=text;this.render();}
  }
  // 展示名：备注优先，其次服务商给的名称，最后 id。
  displayName(row){return row.remark||row.label||row.id;}
  // 确认框、登录框里要唯一指认一个账号：备注与原名并列。
  accountRef(row){return row.remark&&row.label&&row.remark!==row.label?row.remark+'（'+row.label+'）':this.displayName(row);}
  /* 备注名在卡片内就地编辑，不另开弹窗。编辑状态存在面板上（editing）：卡片在池标签和「全部」里
     都会被整块重建，重建时按它恢复草稿；输入框持有焦点时则推迟重建（见 render）。 */
  openEditor(id){
    if(this.editing?.saving)return;
    if(this.editing?.id===id){this.editing.focus=true;this.render();return;}
    const row=this.rows().find(item=>item.id===id)||{};
    this.editing={id,value:row.remark||'',error:'',saving:false,focus:true,select:!!row.remark};
    this.render();
  }
  cancelEditor(){
    const edit=this.editing;
    if(!edit||edit.saving)return;
    this.editing=null;clearTimeout(this.editFlush);this.render();this.refocus(edit.id);
  }
  commitRemark(){
    // 输入法结束组词的那次回车是「确认候选词」，不算保存（Safari 先发 compositionend 再发这次 keydown）。
    if(Date.now()-this.composedAt<100)return;
    this.saveRemark();
  }
  async saveRemark(){
    const t=BridgeI18n.t,edit=this.editing;
    if(!edit||edit.saving)return;
    if(this.busy){edit.error=t('请稍候，其他操作完成后再保存');this.render();return;}
    const name=edit.value.trim();
    edit.saving=true;edit.error='';this.busy=true;this.render();
    let saved=false;
    try{this.value=await this.request('remark',{id:edit.id,name});saved=true;}
    catch(error){edit.error=t(String(error?.message||error));}
    finally{this.busy=false;edit.saving=false;}
    if(!saved){edit.focus=true;this.render();return;}
    this.editing=null;clearTimeout(this.editFlush);this.render();this.refocus(edit.id);
    globalThis.BridgeFeedback?.ok(name?t('备注已保存'):t('已清除备注名'));
  }
  remarkForm(){
    const t=BridgeI18n.t,edit=this.editing,form=this.node('form',undefined,'pool-remark');
    form.noValidate=true;
    const field=this.node('label',undefined,'pool-remark-field');
    const input=this.node('input');
    input.type='text';input.maxLength=REMARK_MAX_LENGTH;input.value=edit.value;
    input.placeholder=t('例如：小米 14 上注册的号');input.autocomplete='off';input.disabled=edit.saving;
    input.setAttribute('aria-label',t('备注名'));
    field.append(this.node('span',t('备注名')),input);
    const note=this.node('p',edit.error||t('只改这里的显示名，不影响账号本身'),edit.error?'error':'pool-remark-hint');
    if(edit.error)note.setAttribute('role','alert');
    const save=this.button(t('保存'),()=>this.commitRemark());
    save.type='submit';save.className='pool-primary';save.disabled=edit.saving||this.busy;
    const cancel=this.button(t('取消'),()=>this.cancelEditor());cancel.disabled=edit.saving;
    const actions=this.node('div',undefined,'pool-remark-actions');actions.append(save,cancel);
    form.append(field,note,actions);
    form.onsubmit=event=>{event.preventDefault();if(!save.disabled)return this.commitRemark();};
    form.onkeydown=event=>{
      if(event.isComposing||event.keyCode===229)return;
      if(event.key==='Escape'){event.preventDefault();event.stopPropagation();this.cancelEditor();}
      else if(event.key==='Enter'){event.preventDefault();if(!save.disabled)return this.commitRemark();}
    };
    input.oninput=()=>{edit.value=input.value;save.disabled=edit.saving||this.busy;};
    input.addEventListener?.('compositionend',()=>{this.composedAt=Date.now();});
    // 离开编辑框后补上输入期间被推迟的重绘。
    form.addEventListener?.('focusout',event=>{if(!form.contains(event.relatedTarget))this.scheduleEditFlush();});
    return form;
  }
  scheduleEditFlush(){
    clearTimeout(this.editFlush);this.editFlushAt=Date.now();
    this.editFlush=setTimeout(()=>this.flushEdit(),EDIT_FLUSH_MS);
  }
  flushEdit(){
    this.editFlush=null;
    // 还有指针按着就等它松开：现在重建会把正被按的按钮换掉，点击就丢了。
    if(poolPointersDown&&Date.now()-this.editFlushAt<EDIT_FLUSH_MAX_WAIT){this.editFlush=setTimeout(()=>this.flushEdit(),150);return;}
    if(remarkTyping())return;
    if(this.renderPending)this.render();else this.onRender();
  }
  // 编辑框可能渲染在池标签里，也可能在「全部」里：取当前可见的那一个。
  visibleIn(selector){
    const scope=this.root.closest?.('dialog')||document;
    for(const node of scope?.querySelectorAll?.(selector)||[])if(node.getClientRects?.().length)return node;
    return null;
  }
  focusEditor(){
    const edit=this.editing;
    if(!edit?.focus)return;
    edit.focus=false;
    const input=this.visibleIn('.pool-card[data-account="'+edit.id+'"] .pool-remark input');
    if(!input)return;
    input.focus?.({preventScroll:true});
    const end=input.value.length;
    input.setSelectionRange?.(edit.select?0:end,end);
  }
  // 编辑结束后把焦点还给这张卡的 ⋯，键盘用户不至于丢失位置。
  refocus(id){
    this.visibleIn('.pool-card[data-account="'+id+'"] .pool-more summary')?.focus?.({preventScroll:true});
  }
  reauth(row){
    this.onFocus();
    this.openLogin(row.id,row.region);
    this.scrollLogin=true;this.render();
  }
  moreMenu(row){
    const t=BridgeI18n.t,box=this.node('details',undefined,'pool-more');
    const summary=this.node('summary','⋯');summary.setAttribute('aria-label',t('更多操作')+' · '+this.displayName(row));
    const menu=this.node('div',undefined,'pool-menu');
    const rename=this.button(row.remark?t('修改备注名'):t('设置备注名'),()=>{box.open=false;this.openEditor(row.id);});
    const remove=this.button(t('删除保存记录'),()=>{box.open=false;this.removeAccount(row);});
    remove.className='danger';remove.disabled=this.busy||this.loading;
    menu.append(rename,remove);box.append(summary,menu);
    // Esc 先收起菜单，不要连带关掉整个账号对话框。
    box.onkeydown=event=>{if(event.key==='Escape'&&box.open){event.preventDefault();event.stopPropagation();box.open=false;summary.focus();}};
    return box;
  }
  // 一张详细账号卡：身份 + 状态、完整额度窗口、更新时间与就地操作；删除收进 ⋯。
  card(row,{prefix=false}={}){
    const t=BridgeI18n.t,disabled=this.busy||this.loading,expired=this.needsLogin(row);
    const card=this.node('li',undefined,'pool-card'+(expired?' compact':''));
    card.dataset.account=row.id;card.dataset.kind=this.kind;
    const head=this.node('div',undefined,'pool-card-head'),identity=this.node('div',undefined,'pool-card-identity');
    // Codex 与 CodeBuddy 同为 C，WorkBuddy 池用 W 区分。
    const mark=this.node('span',this.kind==='workbuddy'?'W':String(this.label||this.kind).slice(0,1).toUpperCase(),'pool-card-mark');mark.setAttribute('aria-hidden','true');
    // 标题用备注（如果有）；设了备注时服务商原名降到副标题，仍然看得出这是哪个账号。
    const name=this.node('div',undefined,'pool-card-name'),label=row.label||row.id;
    name.append(this.node('h3',this.displayName(row)));
    // 副标题与原名相同时不再重复显示。
    const subtitle=row.email||row.nickname||row.userId||row.provider||row.id;
    const region=row.region?String(row.region).toUpperCase():'';
    // 「全部」里多种接入混排：副标题前加接入名，账号名本身保持原样。
    const meta=[prefix?this.label:'',row.remark&&label!==row.remark?label:'',subtitle!==label&&String(subtitle).toUpperCase()!==region?subtitle:'',region].filter(Boolean).join(' · ');
    if(meta)name.append(this.node('p',meta,'pool-card-meta'));
    identity.append(mark,name);
    const pills=this.node('div',undefined,'pool-card-pills');
    for(const [tone,text] of this.pills(row))pills.append(this.node('span',text,'pool-pill'+(tone?' '+tone:'')));
    head.append(identity,pills);card.append(head);
    if(this.editing?.id===row.id)card.append(this.remarkForm());
    if(expired)card.append(this.node('p',row.tokenEnvelope?t('捕获到的是加密信封凭据，扫码重新登录后可查看额度。'):t('重新登录后可查看额度。'),'pool-card-empty'));
    else this.quotaRows(card,row);
    // 国际版未开通：选地区 + 领 trial（14017 trial not activated 的出口）。
    if(this.kind==='workbuddy'&&String(row.region||'').toLowerCase()==='ai'&&row.aiProvision==='pending'){
      const wrap=this.node('div',undefined,'pool-provision'),select=document.createElement('select');
      select.setAttribute('aria-label',t('地区'));
      for(const region of WORKBUDDY_AI_REGIONS){const option=document.createElement('option');option.value=region.code;option.textContent=t(region.label);select.append(option);}
      const go=this.button(t('开通并领 Trial'),()=>this.provision(row,select.value));go.disabled=disabled;
      wrap.append(select,go);card.append(wrap);
    }
    const foot=this.node('div',undefined,'pool-card-foot');
    if(row.quota&&!expired){
      const updated=this.node('span',t('更新于：')+(this.agoText(row.quotaUpdatedAt)||this.time(row.quotaUpdatedAt)),'pool-card-updated');
      if(typeof row.quotaUpdatedAt==='number')updated.title=this.time(row.quotaUpdatedAt);
      foot.append(updated);
    }
    const actions=this.node('div',undefined,'pool-card-actions');
    if(expired&&POOL_LOGIN[this.kind]){
      const again=this.button(t(row.tokenEnvelope?'扫码重新登录':'重新登录'),()=>this.reauth(row));
      again.className='pool-emphasis';again.disabled=disabled;actions.append(again);
    }else if(!expired&&!row.active){
      // 当前账号已有「当前使用」标记，不再放一个禁用按钮。
      const choose=this.button(t('切换到此账号'),()=>this.switchTo(row));
      choose.className='pool-emphasis';choose.disabled=disabled||(row.status&&row.status!=='active');actions.append(choose);
    }
    // CodeBuddy 国内版：每日签到（当天已签则只显示状态，悬浮可见回执）。
    if(this.kind==='workbuddy'&&!expired&&String(row.region||'').toLowerCase()!=='ai'){
      if(row.checkinAt&&new Date(row.checkinAt).toDateString()===new Date().toDateString()){
        const done=this.node('span',t('已签到'),'account-muted pool-checkin-done');done.title=row.checkinNote||'';actions.append(done);
      }else{
        const checkinBtn=this.button(t('签到'),()=>this.checkin(row));checkinBtn.disabled=disabled;actions.append(checkinBtn);
      }
    }
    actions.append(this.moreMenu(row));
    foot.append(actions);card.append(foot);
    return card;
  }
  rows(){return this.value&&!this.value.readOnly?this.value.accounts||[]:[];}
  render(){
    // 正在输入备注时不重建：整块重建会打断输入法组词、关掉手机软键盘。这次重绘记为待补，失焦后再补。
    if(this.editing&&!this.editing.saving&&remarkTyping(this.root)){this.renderPending=true;return;}
    this.renderPending=false;
    this.renderPanel();
    this.onRender();
    this.focusEditor();
  }
  renderPanel(){
    const t=BridgeI18n.t,root=this.root;root.replaceChildren();
    // 标签已写明是哪个池，这里不再重复“ACP 账号池（xx）”标题。
    if(this.error)root.append(this.node('p',this.error,'error'));
    if(this.loading&&!this.value){root.append(this.node('p',t('正在读取账号池…'),'account-muted'));return;}
    const value=this.value;
    if(!value)return;
    // 账号已被删除（比如在另一台设备上）：它的编辑框没有卡片可挂，草稿一并丢弃。
    if(this.editing&&!this.rows().some(row=>row.id===this.editing.id))this.editing=null;
    if(value.readOnly){
      // Codex 等只读视图：展示当前账号，写操作指向既有管理面板。
      const accounts=value.accounts||[];
      root.append(this.node('p',t('只读视图。Codex 账号的切换与本面板上方的「账号与接入」管理流程一致。'),'account-muted'));
      for(const row of accounts){
        const card=this.node('section',undefined,'account-bucket');
        const identity=this.node('div',undefined,'accounts-identity'),name=this.node('div',undefined,'accounts-name');
        const heading=this.node('h3');heading.textContent=row.name||row.label||row.id;
        const title=this.node('div',undefined,'accounts-name-heading');title.append(heading);
        if(row.id===value.activeId)title.append(this.node('span',t('当前使用'),'accounts-credit'));
        name.append(title,this.node('p',row.email||[row.baseUrl,row.model].filter(Boolean).join(' · ')||row.id,'account-muted'));
        identity.append(name);card.append(identity);
        root.append(card);
      }
      if(!accounts.length)root.append(this.node('p',t('暂无已保存的账号。'),'account-muted'));
      return;
    }
    const disabled=this.busy||this.loading;
    // 工具栏：刷新 → 导入当前登录 → 添加（主按钮）；当前 Tab 就是要操作的 Agent，不再另选。
    const controls=this.node('div',undefined,'pool-controls');
    const refresh=this.button(t('刷新额度'),()=>this.perform('refresh'));refresh.disabled=disabled;
    const captureBtn=this.button(t('导入当前登录'),()=>this.capture());captureBtn.disabled=disabled;
    captureBtn.title=t('读取本机 CLI 当前的登录态：新账号直接导入，已有账号则更新其登录凭证');
    controls.append(refresh,captureBtn);
    if(POOL_LOGIN[this.kind]){
      const addBtn=this.button(t('添加 {name} 账号').replace('{name}',this.label),()=>this.openLogin(''));
      addBtn.className='pool-primary';addBtn.disabled=disabled;
      controls.append(addBtn);
    }
    const autoLabel=this.node('label',undefined,'notification-option');
    this.autoSwitch=document.createElement('input');this.autoSwitch.type='checkbox';
    this.autoSwitch.onchange=()=>{this.autoSwitch.disabled=true;this.perform('settings',{autoSwitch:this.autoSwitch.checked});};
    autoLabel.append(this.autoSwitch,this.node('strong',t('额度用尽时自动切换并继续')));
    controls.append(autoLabel);
    if(this.kind==='zcode'){
      // 与自动切换相互独立：用卡只恢复额度，不换账号；备用账号也会用。
      const cardLabel=this.node('label',undefined,'notification-option'),useCards=document.createElement('input');
      useCards.type='checkbox';useCards.checked=value.autoResetCard!==false;useCards.disabled=disabled;
      useCards.onchange=()=>{useCards.disabled=true;this.perform('settings',{autoResetCard:useCards.checked});};
      cardLabel.append(useCards,this.node('strong',t('自动使用 5 小时重置卡（含备用账号）')));
      controls.append(cardLabel);
    }
    root.append(controls);
    this.autoSwitch.checked=value.autoSwitch!==false;
    this.autoSwitch.disabled=disabled;
    root.append(this.thresholdBox(value.thresholds||{}));
    if(this.notice){root.append(this.node('p',this.notice,this.noticeError?'error':'accounts-credit'));this.notice='';this.noticeError=false;}
    if(this.login){
      const box=this.loginBox();root.append(box);
      // 从卡片上点「重新登录」时登录框在工具栏下方，滚过去免得用户以为没反应。
      if(this.scrollLogin){this.scrollLogin=false;setTimeout(()=>box.scrollIntoView?.({block:'nearest',behavior:'smooth'}),0);}
    }
    if(value.captureError)root.append(this.node('p',t('当前登录态捕获失败：')+value.captureError,'account-muted'));
    const accounts=value.accounts||[];
    // 信封账号在下方卡片里已经写明了原因，这里不再重复同一条红字。
    const envelopeIds=new Set(accounts.filter(row=>row.tokenEnvelope).map(row=>row.id));
    if(value.refreshErrors)for(const[id,msg]of Object.entries(value.refreshErrors)){
      if(envelopeIds.has(id))continue;
      root.append(this.node('p',id+' · '+msg,'error'));
    }
    if(!accounts.length){root.append(this.node('p',t('账号池为空。点击上方「导入当前登录」导入本机已登录的账号。'),'account-muted'));}
    else{
      const usable=accounts.filter(row=>!this.needsLogin(row)).sort((a,b)=>Number(b.active)-Number(a.active));
      const expired=accounts.filter(row=>this.needsLogin(row));
      if(usable.length)root.append(poolGroup(t('{name} 账号').replace('{name}',this.label),usable.map(row=>this.card(row))));
      if(expired.length)root.append(poolGroup(t('需要重新登录'),expired.map(row=>this.card(row))));
    }
    const history=value.history||[];
    if(history.length){
      const box=this.node('details',undefined,'pool-history');
      box.append(this.node('summary',t('切换历史')));
      for(const record of history){
        const line=this.node('p',undefined,'account-muted');
        line.textContent=this.time(record.at)+' · '+(record.from||t('（未登录）'))+' → '+record.to+
          ' · '+((record.trigger==='manual'?t('手动'):record.trigger)||'')+(record.ok?'':' · '+t('失败：')+(record.error||''));
        box.append(line);
      }
      root.append(box);
    }
  }
}

/* 一组账号卡片：组标题 + 数量 + 卡片网格（桌面最多两列、手机单列，由 CSS 容器查询决定）。 */
function poolGroup(title,cards){
  const section=document.createElement('section');section.className='pool-group';
  const head=document.createElement('div');head.className='pool-group-head';
  const heading=document.createElement('h3');heading.textContent=title;
  const count=document.createElement('span');count.textContent=String(cards.length);
  head.append(heading,count);
  const list=document.createElement('ul');list.className='pool-cards';list.append(...cards);
  section.append(head,list);
  return section;
}

/* 「全部」视图：汇总各 ACP 池与 Codex 已保存接入，按当前 / 其他已保存 / 需要重新登录分组。
   卡片操作直接委托给所属池的 PoolPanel；Codex 的切换会重启桌面应用，仍回到 Codex 标签操作。 */
class PoolOverview {
  constructor({root,panels,codex,openCodex=()=>{}}){
    Object.assign(this,{root,panels,codex,openCodex});
  }
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  refresh(){
    for(const panel of this.panels)panel.refresh();
    this.codex.refresh();
  }
  codexRows(){const value=this.codex.value();return value?.accounts||[];}
  codexCard(row,active){
    const t=BridgeI18n.t,card=this.node('li',undefined,'pool-card');
    card.dataset.account=row.id;card.dataset.kind='codex';
    const head=this.node('div',undefined,'pool-card-head'),identity=this.node('div',undefined,'pool-card-identity');
    const mark=this.node('span','C','pool-card-mark');mark.setAttribute('aria-hidden','true');
    const name=this.node('div',undefined,'pool-card-name');
    name.append(this.node('h3',row.name));
    const meta=['Codex',row.kind==='chatgpt'?(row.email||t('官方 ChatGPT 账号')):[row.baseUrl,row.model].filter(Boolean).join(' · ')].filter(Boolean).join(' · ');
    if(meta)name.append(this.node('p',meta,'pool-card-meta'));
    identity.append(mark,name);
    const pills=this.node('div',undefined,'pool-card-pills');
    pills.append(this.node('span',active?t('当前接入'):t('备用'),'pool-pill'+(active?' current':'')));
    head.append(identity,pills);card.append(head);
    const usage=row.details?.usage,box=this.node('div',undefined,'pool-quota');
    if(row.kind==='chatgpt'&&usage?.status==='ready'&&usage.limits?.length){
      const helper=this.panels[0];
      for(const bucket of usage.limits)for(const w of bucket.windows||[]){
        const minutes=w.windowDurationMins;
        const label=minutes?minutes%1440===0?minutes/1440+t(' 天'):minutes%60===0?minutes/60+t(' 小时'):minutes+t(' 分钟'):t('额度窗口');
        const pct=w.remainingPercent==null?null:Math.min(100,Math.max(0,Math.round((100-w.remainingPercent)*10)/10));
        helper.quotaWindow(box,{label:bucket.name+' · '+label,pct,high:pct!=null&&pct>=85,value:pct==null?t('暂未提供'):t('已用 ')+pct+'%',
          meta:w.resetsAt?helper.resetMeta(w.resetsAt*1000,'后重置'):''});
      }
    }else box.append(this.node('p',row.kind==='chatgpt'?t('额度与切换在 Codex 标签中查看。'):t('自定义 API 接入，切换在 Codex 标签中操作。'),'account-muted'));
    card.append(box);
    const foot=this.node('div',undefined,'pool-card-foot'),actions=this.node('div',undefined,'pool-card-actions');
    const open=document.createElement('button');open.type='button';open.textContent=t(active?'在 Codex 中管理':'在 Codex 中切换');open.onclick=()=>this.openCodex();
    if(!active)open.className='pool-emphasis';
    actions.append(open);foot.append(actions);card.append(foot);
    return card;
  }
  // 「全部」由哪些数据决定。Codex 面板每 2 秒轮询一次并带起重绘，数据没变就不重建：
  // 无脑重建会收起刚打开的 ⋯ 菜单。正在输入备注时同样推迟，草稿存在面板上，不会丢。
  render(){
    const signature=JSON.stringify([this.codex.value(),this.panels.map(panel=>[panel.error,panel.busy,panel.loading&&!panel.value,panel.value,
      panel.editing?[panel.editing.id,panel.editing.saving,panel.editing.error]:null,[...panel.resets]])]);
    if(signature===this.rendered)return;
    if(this.panels.some(panel=>panel.editing&&!panel.editing.saving&&remarkTyping(this.root)))return;
    this.rendered=signature;
    const t=BridgeI18n.t,root=this.root;root.replaceChildren();
    root.append(this.node('p',t('选择接入类型后，可刷新额度、导入或添加账号。'),'account-muted pool-overview-hint'));
    for(const panel of this.panels)if(panel.error)root.append(this.node('p',panel.label+' · '+panel.error,'error'));
    const current=[],saved=[],expired=[];
    const codexValue=this.codex.value()||{};
    for(const row of [...this.codexRows()].sort((a,b)=>Number(b.id===codexValue.activeId)-Number(a.id===codexValue.activeId))){
      const active=row.id===codexValue.activeId;
      (active?current:saved).push(this.codexCard(row,active));
    }
    for(const panel of this.panels){
      for(const row of panel.rows()){
        const card=panel.card(row,{prefix:true});
        if(panel.needsLogin(row))expired.push(card);else if(row.active)current.push(card);else saved.push(card);
      }
    }
    if(!current.length&&!saved.length&&!expired.length){
      const loading=this.panels.some(panel=>panel.loading&&!panel.value);
      root.append(this.node('p',loading?t('正在读取账号池…'):t('尚未保存任何账号。选择上方的接入类型后导入或添加账号。'),'account-muted'));
      return;
    }
    if(current.length)root.append(poolGroup(t('当前账号'),current));
    if(saved.length)root.append(poolGroup(t('其他已保存'),saved));
    if(expired.length)root.append(poolGroup(t('需要重新登录'),expired));
  }
}

let poolPointersDown=0; // 当前按下的指针数
let poolTips=0; // 提示的编号，供 aria-describedby 引用
if(typeof document!=='undefined'&&typeof document.addEventListener==='function'){
  const release=()=>{poolPointersDown=Math.max(0,poolPointersDown-1);};
  document.addEventListener('pointerdown',()=>{poolPointersDown++;},true);
  document.addEventListener('pointerup',release,true);
  document.addEventListener('pointercancel',release,true);
  document.addEventListener('pointerdown',event=>{
    for(const open of document.querySelectorAll('details.pool-more[open]'))if(!open.contains(event.target))open.open=false;
    // 点到别的控件就算结束输入备注（草稿保留）：手机上点按钮不会让输入框自己失焦，
    // 不主动失焦的话，之后面板的重绘会一直被推迟。滚动、点空白处沿用系统自己的行为。
    const input=document.activeElement?.closest?.('.pool-remark');
    if(input&&!input.contains(event.target)&&event.target.closest?.('button,a,input,select,textarea,summary'))document.activeElement.blur();
  });
}
if(typeof module!=='undefined')module.exports={PoolPanel,PoolOverview};
