'use strict';
// @ts-check
// Each intent has its own storage key: another tab cannot replace its identity.
class PendingCommands{
  constructor(storage,legacy){this.storage=storage;this.legacy=legacy;this.prefix='bridge.pending.v1:';}
  key(context){return this.prefix+encodeURIComponent(context)+':';}
  signature(payload){
    const value={...payload};delete value.id;delete value.commandId;delete value.mode;delete value.uiLocale;
    if(value.attachments)value.attachments=value.attachments.map(item=>typeof item==='string'?item:item.id);
    function canonical(value){if(Array.isArray(value))return value.map(canonical);if(value&&typeof value==='object')return Object.fromEntries(Object.keys(value).sort().map(key=>[key,canonical(value[key])]));return value;}
    return JSON.stringify(canonical(value));
  }
  entries(context){return this.records(context).map(item=>item.payload);}
  // Full records: {version, createdAt, payload, auto?, expired?}. auto marks a
  // send that failed on the network, so it goes again once the link is back.
  records(context){
    const prefix=this.key(context),items=[];
    try{
      const old=this.legacy?.getItem(context);
      if(old){const payload=JSON.parse(old);if(payload){this.save(context,payload);this.legacy.removeItem(context);}}
      for(let i=0;i<this.storage.length;i++){
        const key=this.storage.key(i);if(!key?.startsWith(prefix))continue;
        const item=JSON.parse(this.storage.getItem(key));
        if(item?.version!==1||!(item.payload?.id||item.payload?.commandId))throw Error();
        items.push(item);
      }
    }catch{throw Error('无法读取未确认命令，请检查浏览器存储后重试');}
    return items.sort((a,b)=>a.createdAt-b.createdAt);
  }
  save(context,payload,details={}){
    const id=payload.id||payload.commandId;if(!id)throw Error('命令身份不能为空');
    try{this.storage.setItem(this.key(context)+id,JSON.stringify({version:1,createdAt:Date.now(),payload,...details}));}
    catch{throw Error('无法保存未确认命令，尚未提交，请检查浏览器存储');}
    return payload;
  }
  prepare(context,payload,details={}){
    const prior=this.entries(context),match=prior.find(item=>this.signature(item)===this.signature(payload));
    if(match)return match;
    if(prior.length)throw Error('上一条命令尚未确认，请先重试或核实后移除本地记录');
    return this.save(context,payload,details);
  }
  // Flags live on the record, never in the payload, so signature matching and
  // the gateway's idempotency stay as they were.
  mark(context,id,flags){
    const key=this.key(context)+id;
    try{
      const item=JSON.parse(this.storage.getItem(key));if(!item)return false;
      this.storage.setItem(key,JSON.stringify({...item,...flags}));return true;
    }catch{return false;}
  }
  // Payloads to send again now. A kept send older than maxAge is not sent on
  // its own any more: it stays as an unconfirmed record for the person, and
  // expired counts the ones that just turned so the caller can redraw.
  due(context,now,maxAge){
    const due=[];let expired=0;
    for(const item of this.records(context)){
      if(!item.auto)continue;
      if(now-item.createdAt>maxAge){this.mark(context,item.payload.id||item.payload.commandId,{auto:false,expired:true});expired++;}
      else due.push(item.payload);
    }
    return {due,expired};
  }
  remove(context,id){
    this.storage.removeItem(this.key(context)+id);
    const old=this.legacy?.getItem(context);if(old){try{const payload=JSON.parse(old);if((payload?.id||payload?.commandId)===id)this.legacy.removeItem(context);}catch{}}
  }
  clear(){const keys=[];for(let i=0;i<this.storage.length;i++){const key=this.storage.key(i);if(key?.startsWith(this.prefix))keys.push(key);}for(const key of keys)this.storage.removeItem(key);}
}
// Only a request that never got an answer may be sent again on its own: the
// fetch itself failed or a tunnel had no gateway behind it. A write cut off
// on the LAN link (retryable) is never replayed on the other link by itself.
PendingCommands.networkFailure=error=>!!error&&error.name!=='AbortError'&&!error.retryable&&(error instanceof TypeError||[502,503,504].includes(error.status));
if(typeof module!=='undefined')module.exports={PendingCommands};
if(typeof window!=='undefined'){let storage;try{storage=window.localStorage;}catch{}window.BridgePendingCommands=new PendingCommands(storage,window.sessionStorage);}
