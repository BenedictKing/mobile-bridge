'use strict';
const test=require('node:test'),assert=require('node:assert/strict'),vm=require('node:vm'),fs=require('node:fs');
class Source{constructor(url){this.url=url;this.handlers={};}addEventListener(kind,fn){this.handlers[kind]=fn;}close(){this.closed=true;}emit(kind,data,id=''){this.handlers[kind]?.({data:JSON.stringify(data),lastEventId:id});}}
async function fixture({timing={},...callbacks}={}){
  const sources=[],cursor={epoch:'e',after:1},status=[];
  const context={Promise,URLSearchParams,AbortController,setTimeout,clearTimeout,setInterval,clearInterval,EventSource:Source,BridgeConnection:{request:async()=>({ok:true,json:async()=>({authenticated:true,transport:'sse'})}),eventSource:url=>{const s=new Source(url);sources.push(s);return s;}}};
  vm.createContext(context);vm.runInContext(fs.readFileSync('web/transport.js','utf8'),context);
  const transport=context.BridgeTransport;Object.assign(transport,timing);const stop=transport.subscribe(action=>'/'+action,{cursor:()=>cursor,onStatus:s=>status.push(s),onChanges:page=>{cursor.after=page.sequence;},...callbacks});
  await new Promise(setImmediate);return{transport,stop,sources,cursor,status};
}
test('ready is distinct from applied synchronization and reconnect uses the applied cursor',async()=>{
  const f=await fixture({onDelta:()=>{}}),source=f.sources[0];
  source.emit('ready',{epoch:'e',sequence:2});source.emit('delta',{epoch:'e',sequence:2},'e.2');source.emit('synchronized',{epoch:'e',sequence:2});
  await new Promise(setImmediate);assert.ok(f.status.includes('synchronizing'));assert.ok(!f.status.includes('live'));
  f.transport.wake();assert.match(f.sources[1].url,/since=e.1/);f.stop();
});
test('retired SSE callbacks cannot apply frames or close the new connection',async()=>{
  const f=await fixture(),old=f.sources[0];f.transport.wake();const current=f.sources[1];
  old.emit('changes',{epoch:'old',sequence:999},'old.999');old.onerror();
  assert.equal(f.cursor.after,1);assert.ok(!current.closed);
  current.emit('changes',{epoch:'e',sequence:2},'e.2');current.emit('synchronized',{epoch:'e',sequence:2});
  await new Promise(setImmediate);assert.equal(f.cursor.after,2);assert.ok(f.status.includes('live'));f.stop();
});

const wait=ms=>new Promise(resolve=>setTimeout(resolve,ms));
test('a short drop says nothing; a long one says reconnecting once the quiet time has passed',async()=>{
  const f=await fixture({timing:{quietMs:40}});const source=f.sources[0];
  source.emit('ready',{epoch:'e',sequence:1});source.emit('synchronized',{epoch:'e',sequence:1});await new Promise(setImmediate);
  f.transport.backoff=()=>5;source.onerror();await wait(20);
  f.sources.at(-1).emit('ready',{epoch:'e',sequence:1});f.sources.at(-1).emit('synchronized',{epoch:'e',sequence:1});
  await wait(60);assert.ok(!f.status.includes('reconnecting'),'a drop under quietMs must stay silent');
  f.transport.backoff=()=>200;f.sources.at(-1).onerror();await wait(70);
  assert.equal(f.status.at(-1),'reconnecting');f.stop();
});
test('a stream that pinged and then went silent is replaced; one that never pinged is left alone',async()=>{
  const quietOld=await fixture({timing:{staleMs:1,watchMs:5,backoff:()=>1}});
  await wait(40);assert.equal(quietOld.sources.length,1,'an older gateway without pings is not watched');quietOld.stop();
  const f=await fixture({timing:{staleMs:1,watchMs:5,backoff:()=>1}});f.sources[0].emit('ping',{});
  await wait(40);assert.ok(f.sources[0].closed);assert.equal(f.sources.length,2,'the dead socket is redialled');f.stop();
});
test('a write with no frame back within expectMs replaces the socket; a frame keeps it',async()=>{
  const f=await fixture({timing:{expectMs:20,backoff:()=>1}});
  f.transport.expect();setTimeout(()=>f.sources[0].emit('ping',{}),5);await wait(40);
  assert.equal(f.sources.length,1,'a frame after the write proves the socket');
  f.transport.expect();await wait(40);
  assert.ok(f.sources[0].closed);assert.equal(f.sources.length,2);f.stop();
});
