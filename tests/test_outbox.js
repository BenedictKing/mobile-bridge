'use strict';
const test=require('node:test'),assert=require('node:assert/strict');
const {PendingCommands,MemoryStorage}=require('./helpers/pending_commands.js');
const {Outbox}=require('../web/outbox.js');
function fixture(options={}){
  const timers=[],pending=new PendingCommands(new MemoryStorage());
  const outbox=new Outbox(pending,{timers:{setTimeout:(fn,ms)=>{timers.push({fn,ms});return timers.length;}},...options});
  const chat={id:'thread',host:'local',key:'pending:local|thread'};
  return {pending,outbox,chat,timers};
}
const offline=()=>new TypeError('Failed to fetch');
test('a send that failed on the network is kept and scheduled; a refusal or a steer is not',()=>{
  const f=fixture();let woke=0;f.outbox.onWake=()=>woke++;
  const message=f.pending.prepare(f.chat.key,{id:'one',text:'hi',mode:'send'});
  assert.equal(f.outbox.keep(f.chat,message,Object.assign(Error('busy'),{status:409})),false);
  assert.equal(f.outbox.keep(f.chat,{...message,mode:'steer'},offline()),false,'a late steer could land on the wrong turn');
  assert.equal(f.timers.length,0);
  assert.equal(f.outbox.keep(f.chat,message,offline()),true);
  assert.equal(woke,1,'the stream is redialled at once');
  assert.deepEqual(f.timers.map(timer=>timer.ms),[3000]);
  assert.equal(f.pending.records(f.chat.key)[0].auto,true);
});
test('flush sends what is due in order, stops at the first failure and backs off',async()=>{
  const f=fixture();const sent=[];
  for(const id of ['one','two']){f.pending.save(f.chat.key,{id,text:id});f.pending.mark(f.chat.key,id,{auto:true});}
  f.outbox.send=async payload=>{sent.push(payload.id);f.outbox.keep(f.chat,payload,offline());return false;};
  await f.outbox.flush(f.chat);
  assert.deepEqual(sent,['one'],'a failed send stops the round');
  f.timers.shift().fn();await new Promise(setImmediate);
  assert.deepEqual(f.timers.map(timer=>timer.ms),[6000],'each failure doubles the wait');
  f.outbox.send=async payload=>{sent.push(payload.id);f.pending.remove(f.chat.key,payload.id);f.outbox.sent();return true;};
  await f.outbox.flush(f.chat);
  assert.deepEqual(sent,['one','one','one','two']);assert.deepEqual(f.pending.records(f.chat.key),[]);
  assert.equal(f.outbox.failures,0);
});
test('a page busy sending gets the round again later; nothing due does nothing',async()=>{
  const f=fixture();f.outbox.send=async()=>false;
  await f.outbox.flush(f.chat);assert.equal(f.timers.length,0);
  f.pending.save(f.chat.key,{id:'one',text:'a'});f.pending.mark(f.chat.key,'one',{auto:true});
  await f.outbox.flush(f.chat);
  assert.equal(f.timers.length,1,'still marked after the round, so it is scheduled');
});
test('an old kept send expires once, tells the page, and waits for a tap',async()=>{
  const f=fixture({maxAge:1000});const expired=[];f.outbox.onExpired=chat=>expired.push(chat.id);
  let sends=0;f.outbox.send=async()=>{sends++;return true;};
  f.pending.save(f.chat.key,{id:'one',text:'a'});
  const key=f.pending.key(f.chat.key)+'one',record=JSON.parse(f.pending.storage.getItem(key));
  f.pending.storage.setItem(key,JSON.stringify({...record,createdAt:Date.now()-5000,auto:true}));
  await f.outbox.flush(f.chat);await f.outbox.flush(f.chat);
  assert.equal(sends,0);assert.deepEqual(expired,['thread']);
  assert.equal(f.pending.records(f.chat.key)[0].expired,true);
});
test('a refused automatic send stops being automatic',()=>{
  const f=fixture();f.pending.save(f.chat.key,{id:'one',text:'a'});f.pending.mark(f.chat.key,'one',{auto:true});
  f.outbox.reject(f.chat,{id:'one'});
  assert.equal(f.pending.records(f.chat.key)[0].auto,false);
});
