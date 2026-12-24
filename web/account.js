'use strict';
// Shared by the phone and desktop; only sanitized account data reaches this view.
class AccountPanel {
  constructor({root,button,status=null,read,consume,onHidden=()=>{},visible=()=>false}){
    Object.assign(this,{root,button,status,read,consume,onHidden,visible});
    this.value=null;this.generation=0;this.busy=false;this.loading=false;this.checkedAt=0;
    this.timer=null;this.pending=null;this.message='';this.error='';
  }
  clear(){
    clearTimeout(this.timer);
    this.loading=false;
    this.generation++;this.value=null;this.pending=null;this.checkedAt=0;
    this.root.replaceChildren();this.button.hidden=true;this.onHidden();
    if(this.status)this.status.hidden=true;
  }
  schedule(){
    clearTimeout(this.timer);
    if(this.visible())this.timer=setTimeout(()=>{if(this.visible())this.refresh(false);},Math.max(0,300000-(Date.now()-this.checkedAt)));
  }
  async refresh(refresh=true){
    if(this.loading||this.busy)return false;
    const generation=this.generation;this.loading=true;this.render();let succeeded=false;
    try{
      const value=await this.read(refresh);
      if(generation!==this.generation)return false;
      this.accept(value);this.checkedAt=Date.now();succeeded=true;
    }catch(error){
      if(generation!==this.generation)return false;
      // A failed login-type check cannot leave a previous account visible.
      this.value=null;this.checkedAt=Date.now();this.error=error.message;this.root.replaceChildren(this.node('p',BridgeI18n.t('登录状态暂不可用'),'error'));
    }finally{if(generation===this.generation){this.loading=false;this.render();this.schedule();}}
    return succeeded;
  }
  accept(value){
    if(!value?.visible){
      this.value=value;this.pending=null;this.message='';this.error='';
      this.root.replaceChildren();this.button.hidden=true;this.onHidden();this.render();return;
    }
    if(this.value?.accountKey!==value.accountKey){this.pending=null;this.message='';this.error='';}
    this.value=value;this.button.hidden=false;
    this.pending=value.pendingReset||null;
    this.render();
  }
  node(tag,text,cls){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(cls)n.className=cls;return n;}
  time(value){return typeof value==='number'?new Date(value*1000).toLocaleString(BridgeI18n.locale()):BridgeI18n.t('暂未提供');}
  duration(minutes){
    const t=BridgeI18n.t;
    if(typeof minutes!=='number'||minutes<=0)return t('额度窗口');
    if(minutes%1440===0)return minutes/1440+t(' 天');
    if(minutes%60===0)return minutes/60+t(' 小时');
    return minutes+t(' 分钟');
  }
  countdown(minutes){
    const t=BridgeI18n.t,days=Math.floor(minutes/1440),hours=Math.floor(minutes%1440/60),rest=minutes%60;
    return [days?days+t(' 天'):'',hours?hours+t(' 小时'):'',rest?rest+t(' 分钟'):''].filter(Boolean).join(' ');
  }
  // 「X 分钟前」；不足一分钟视为刚刚（悬浮保留绝对时间）。updatedAt 为秒级时间戳。
  agoText(seconds){
    const t=BridgeI18n.t;
    if(typeof seconds!=='number'||!(seconds>0))return '';
    const minutes=Math.floor((Date.now()-seconds*1000)/60000);
    if(minutes<1)return t('刚刚');
    return this.countdown(minutes)+t('前');
  }
  render(){
    const value=this.value;
    if(this.status){
      this.status.hidden=!!value?.visible||(!value&&!this.loading);
      this.status.textContent=BridgeI18n.t(this.loading&&!value?.visible?'正在读取登录状态…':
        ({api:'API 接入',signedOut:'Codex 未登录',unknown:'登录状态未识别',unavailable:'登录状态暂不可用'}[value?.loginType]||'登录状态暂不可用'));
    }
    if(!value?.visible)return;
    const t=BridgeI18n.t,root=this.root;root.replaceChildren();
    const heading=this.node('div',undefined,'account-heading'),refresh=this.node('button',t('查看剩余额度'));
    refresh.type='button';refresh.disabled=this.loading||this.busy;
    refresh.onclick=async()=>{if(await this.refresh())globalThis.BridgeFeedback?.ok('额度已刷新');};
    heading.append(this.node('strong',value.email||t('ChatGPT 账号')),refresh);root.append(heading);
    root.append(this.node('p',t('此电脑 · 账号共享额度')+(value.planType?' · '+value.planType:''),'account-muted'));
    if(value.error)root.append(this.node('p',t(value.error),'error'));
    if(!value.limits.length&&!value.error)root.append(this.node('p',t('暂未提供额度信息'),'account-muted'));
    for(const bucket of value.limits){
      const card=this.node('section',undefined,'account-quota');card.append(this.node('h3',bucket.name));
      if(!bucket.windows.length)card.append(this.node('p',t('暂未提供额度信息'),'account-muted'));
      for(const window of bucket.windows){
        const row=this.node('div',undefined,'account-window');
        const used=window.remainingPercent==null?null:Math.min(100,Math.max(0,Math.round((100-window.remainingPercent)*10)/10));
        row.append(this.node('span',this.duration(window.windowDurationMins)),this.node('strong',used==null?t('暂未提供'):t('已用 ')+used+'%'));
        card.append(row);
        if(used!=null){const progress=this.node('progress');progress.max=100;progress.value=used;progress.setAttribute('aria-label',t('已用额度'));card.append(progress);}
        let reset=t('恢复时间：')+this.time(window.resetsAt);
        if(typeof window.resetsAt==='number'){
          const minutes=Math.floor((window.resetsAt*1000-Date.now())/60000);
          reset=(minutes>0?this.countdown(minutes)+t('后重置'):t('等待刷新'))+' · '+reset;
        }
        card.append(this.node('p',reset,'account-muted'));
      }
      root.append(card);
    }
    const cards=value.resetCredits,section=this.node('section',undefined,'account-cards');
    section.append(this.node('h3',t('重置卡')));
    section.append(this.node('p',cards?.availableCount==null?t('暂未提供重置卡信息'):t('可用数量：')+cards.availableCount));
    if(!value.canReset)section.append(this.node('p',t('请先在 Codex 桌面设置中允许使用额度重置'),'account-muted'));
    if(this.pending){
      section.append(this.node('p',t('上次重置结果尚未确认，请重试原请求。')));
      const retry=this.node('button',t('重试原请求'));retry.type='button';retry.disabled=this.busy||!value.canReset;
      retry.onclick=()=>this.redeem(this.pending.creditId,true);section.append(retry);
    }else if(cards?.availableCount>0){
      if(cards.credits===null){
        const button=this.node('button',t('使用一张重置卡'));button.type='button';button.disabled=this.busy||!value.canReset||!!value.error;
        button.onclick=()=>this.redeem(null);section.append(button);
      }else{
        for(const card of cards.credits||[]){
          const row=this.node('div',undefined,'account-card');
          row.append(this.node('strong',card.title||t('重置卡')));
          if(card.description)row.append(this.node('p',card.description,'account-muted'));
          row.append(this.node('p',card.expiresAt==null?t('未提供到期时间'):t('到期时间：')+this.time(card.expiresAt),'account-muted'));
          const button=this.node('button',t('使用重置卡'));button.type='button';
          button.disabled=this.busy||!value.canReset||!!value.error||card.status!=='available'||card.resetType!=='codexRateLimits'||(card.expiresAt!=null&&card.expiresAt*1000<=Date.now());
          button.onclick=()=>this.redeem(card.id);row.append(button);section.append(row);
        }
        if(!cards.credits.length)section.append(this.node('p',t('卡片详情暂不可用，请刷新后重试'),'account-muted'));
      }
    }
    root.append(section);
    if(this.message){const message=this.node('p',t(this.message));message.setAttribute('role','status');root.append(message);}
    if(this.error){const error=this.node('p',t(this.error),'error');error.setAttribute('role','alert');root.append(error);}
    const updated=this.node('p',t('更新于：')+(this.agoText(value.updatedAt)||this.time(value.updatedAt)),'account-muted');
    if(typeof value.updatedAt==='number')updated.title=this.time(value.updatedAt);
    root.append(updated);
  }
  async redeem(creditId,retry=false){
    const value=this.value;if(this.busy||!value?.visible||!value.canReset)return;
    const t=BridgeI18n.t;
    const card=value.resetCredits?.credits?.find(row=>row.id===creditId);
    const prompt=(retry?t('确认重试同一次重置？'):t('确认使用一张重置卡？'))+'\n'+
      (value.email||t('ChatGPT 账号'))+'\n'+(card?.title||t('重置卡'))+'\n'+t('成功后会消耗一张卡，重置符合条件的账号额度。');
    if(!window.confirm(prompt))return;
    const attempt=retry?this.pending:{requestId:typeof uuid==='function'?uuid():crypto.randomUUID(),accountKey:value.accountKey,creditId};
    if(!attempt)return;
    this.pending=attempt;this.busy=true;this.message='';this.error='';this.render();
    const generation=this.generation;
    try{
      const result=await this.consume({...attempt,confirmed:true});
      if(generation!==this.generation)return;
      this.pending=null;
      this.accept(result.account);
      if(this.value?.accountKey!==attempt.accountKey)return;
      this.message={reset:'已使用重置卡，额度已刷新',alreadyRedeemed:'此重置已完成，额度已刷新',nothingToReset:'当前没有可重置的额度窗口',noCredit:'当前没有可用重置卡'}[result.outcome]||'请刷新查看重置结果';
    }catch(error){
      if(generation!==this.generation)return;
      const reason=t(error.message);
      // 二次读取只用于恢复权威状态：绝不能 clear() 抹掉刚写入的错误和整个面板，
      // 并保留原请求凭据，让用户可以重试同一次消费（结果只允许消费一次）。
      let refreshed=true;
      try{const latest=await this.read();if(generation===this.generation)this.accept(latest);}
      catch{refreshed=false;}
      if(generation!==this.generation)return;
      if(this.value?.accountKey===attempt.accountKey)this.pending=attempt;
      this.error=refreshed?reason:reason+' · '+t('状态刷新失败，请稍后重试');
    }finally{this.busy=false;if(generation===this.generation)this.render();}
  }
}
if(typeof module!=='undefined')module.exports={AccountPanel};
