'use strict';
// @ts-check
// Outbox: a message whose send failed on the network stays in the pending
// store marked auto and goes again with the same id (the gateway dedupes it)
// when the chat's stream is live again, the page returns to the foreground,
// or on a backoff timer. A steer is never sent late: by then the turn it
// meant to steer may be over. Past maxAge a kept send waits for a tap.
// The page supplies send(payload, chat) -> Promise<boolean>; a chat is
// {id, host, key} where key is the pending store context.
class Outbox{
  constructor(pending,{maxAge=30*60*1000,timers=globalThis}={}){
    this.pending=pending;this.maxAge=maxAge;this.timers=timers;
    this.send=null;this.onExpired=null;this.onWake=null;
    this.flushing=false;this.timer=null;this.failures=0;
  }
  // After a failed send: true when it was kept to go again on its own.
  keep(chat,payload,error){
    if(payload.mode==='steer'||!this.pending.constructor.networkFailure(error))return false;
    if(!this.pending.mark(chat.key,payload.id,{auto:true,expired:false}))return false;
    this.onWake?.();this.schedule(chat);
    return true;
  }
  // An automatic send the gateway answered with a refusal waits for a tap.
  reject(chat,payload){this.pending.mark(chat.key,payload.id,{auto:false});}
  sent(){this.failures=0;}
  schedule(chat){
    if(this.timer!==null)return;
    const delay=Math.min(3000<<Math.min(this.failures++,4),30000);
    this.timer=this.timers.setTimeout(()=>{this.timer=null;this.flush(chat);},delay);
  }
  due(chat){
    try{
      const {due,expired}=this.pending.due(chat.key,Date.now(),this.maxAge);
      if(expired)this.onExpired?.(chat);
      return due;
    }catch{return [];}
  }
  async flush(chat){
    if(!chat?.id||!this.due(chat).length)return;
    if(this.flushing||!this.send){this.schedule(chat);return;}
    this.flushing=true;
    try{
      for(const payload of this.due(chat))if(!await this.send(payload,chat))break;
    }finally{this.flushing=false;}
    // Still marked after the round (the page was busy sending): try again.
    if(this.due(chat).length)this.schedule(chat);
  }
}
if(typeof module!=='undefined')module.exports={Outbox};
if(typeof window!=='undefined'&&window.BridgePendingCommands)window.BridgeOutbox=new Outbox(window.BridgePendingCommands);
