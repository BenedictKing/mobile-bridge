'use strict';
// One live-update channel per chat. SSE carries ready/changes/reset frames
// when the gateway advertises it; tunnel hosts keep the changes long-poll.
// Both map onto the same callbacks so the timeline never knows the channel.
// Declared with var so manual browser checks can stub it from the console.
var BridgeTransport={
  // Capped doubling; only an application-level ready/success clears it.
  backoff(failures){return Math.min(1000<<Math.min(failures-1,8),32000);},
  // A drop shorter than this says nothing, so a flapping link never flickers.
  quietMs:2500,
  // A stream that has shown its pings (12s apart) and then stays silent this
  // long is half-open, e.g. a phone that moved networks: it is replaced.
  staleMs:30000,
  watchMs:5000,
  // After a write the gateway answers on the stream at once; nothing by then
  // means the socket only looks open.
  expectMs:6000,
  // Gateway long-polls wait 12s; a request still open past this is stalled.
  pollTimeoutMs:35000,
  // Active channels. A foreground return resyncs every open channel now
  // instead of waiting out a backoff ladder or a silently stalled socket.
  channels:new Set(),
  wake(){for(const channel of [...BridgeTransport.channels])channel.wake();},
  // Called after a write reached the gateway: each SSE channel must show a
  // frame within expectMs or it is replaced.
  expect(){for(const channel of [...BridgeTransport.channels])channel.expect();},
  subscribe(url,{onChanges,onReset,onDelta,onStatus,onSynchronized,cursor}){
    let closed=false,failures=0,source=null,timer=null,polling=null,resume=null,lastId='',connecting=false,pacing=false,pollSession=0;
    let quiet=null,watchdog=null,expecting=null,lastFrame=0,pinged=false;
    const channel={wake,expect};
    function report(status){
      if(status==='reconnecting'){
        if(quiet===null)quiet=setTimeout(()=>{quiet=null;if(!closed)onStatus?.('reconnecting');},BridgeTransport.quietMs);
        return;
      }
      if(quiet!==null){clearTimeout(quiet);quiet=null;}
      onStatus?.(status);
    }
    function unwatch(){
      if(watchdog!==null)clearInterval(watchdog);
      if(expecting!==null)clearTimeout(expecting);
      watchdog=expecting=null;
    }
    function stop(){
      closed=true;BridgeTransport.channels.delete(channel);
      unwatch();
      if(quiet!==null)clearTimeout(quiet);
      quiet=null;
      if(source)source.close();
      source=null;
      if(polling){polling.abort();polling=null;}
      if(timer!==null)clearTimeout(timer);
      timer=null;
    }
    function unauthorized(){if(BridgeConnection.active){BridgeConnection.disconnected();retry();return;}stop();onStatus?.('unauthorized');}
    function retry(){
      if(closed)return;
      report('reconnecting');
      timer=setTimeout(()=>{timer=null;resume?resume():start();},BridgeTransport.backoff(++failures));
    }
    // A dead socket is treated like an error frame: drop it and probe.
    function stale(expected){
      if(closed||!source||source!==expected)return;
      unwatch();source.close();source=null;probe();
    }
    function expect(){
      if(closed||!source||expecting!==null)return;
      const expected=source,since=Date.now();
      expecting=setTimeout(()=>{expecting=null;if(lastFrame<since)stale(expected);},BridgeTransport.expectMs);
    }
    function wake(){
      // Foreground return: a stalled SSE socket is replaced and a pending
      // backoff fires now. A healthy long poll needs no push — its next
      // cycle is 200ms away and an in-flight request lands on its own.
      if(closed||connecting||pacing||polling)return;
      unwatch();
      if(source){source.close();source=null;}
      if(timer!==null){clearTimeout(timer);timer=null;}
      failures=0;
      resume?resume():start();
    }
    // Only a definite auth loss logs out; network errors always reconnect.
    async function probe(){
      try{
        const response=await BridgeConnection.request('/api/auth',{credentials:'same-origin',cache:'no-store'});
        const info=response.ok?await response.json():null;
        if(closed)return;
        if(!info||info.authenticated===false)unauthorized();else retry();
      }catch{retry();}
    }
    async function start(){
      if(closed||connecting)return;
      connecting=true;
      try{
        const response=await BridgeConnection.request('/api/auth',{credentials:'same-origin',cache:'no-store'});
        const info=response.ok?await response.json():null;
        if(closed)return;
        if(!info||info.authenticated===false)return unauthorized();
        if(info.transport==='sse'&&typeof EventSource!=='undefined')return subscribeSse();
        subscribePoll();
      }catch{retry();}
      finally{connecting=false;}
    }
    let syncPoint=null;
    function synchronized(){
      if(closed||!syncPoint)return;
      const applied=cursor?.()||{};
      if(applied.epoch===syncPoint.epoch&&applied.after>=syncPoint.sequence){syncPoint=null;onSynchronized?.();report('live');}
    }
    function sseHandler(kind,expectedSource){
      return message=>{
        if(closed||source!==expectedSource)return;
        lastFrame=Date.now();
        lastId=message.lastEventId||lastId;
        try{
          const page=JSON.parse(message.data);
          // delta frames patch rows in place (timeline.applyDelta); a frame
          // the timeline cannot apply falls back to a changes re-read there.
          const applied=kind==='delta'?onDelta?.(page):(kind==='reset'?onReset:onChanges)?.(page);
          Promise.resolve(applied).then(synchronized);
        }
        catch{/* A malformed frame never reaches apply; the next frame re-syncs. */}
      };
    }
    function subscribeSse(){
      resume=subscribeSse;
      // Wake and a late retry timer can race; always replace the old socket.
      if(source){source.close();source=null;}
      // Reconnects are managed here, not by EventSource, so the backoff and
      // the resume cursor stay ours; ?since= replays what the browser would
      // have sent in Last-Event-ID on its own retry.
      const current=cursor?.()||{};
      const since=current.epoch&&current.after>=0?current.epoch+'.'+current.after:lastId;
      const target=url('events')+(url('events').includes('?')?'&':'?')+'incremental=1&sync=1'
        +(since?'&since='+encodeURIComponent(since):'');
      source=BridgeConnection.eventSource(target);
      const expectedSource=source;
      syncPoint=null;unwatch();lastFrame=Date.now();pinged=false;
      // Only a gateway that pings is watched: an older remote host keeps a
      // quiet stream alive with comments the page never sees.
      watchdog=setInterval(()=>{if(pinged&&Date.now()-lastFrame>BridgeTransport.staleMs)stale(expectedSource);},BridgeTransport.watchMs);
      const seen=()=>{if(source===expectedSource)lastFrame=Date.now();};
      source.addEventListener('ready',()=>{if(source!==expectedSource)return;seen();failures=0;report('synchronizing');});
      source.addEventListener('ping',()=>{if(source!==expectedSource)return;seen();pinged=true;});
      source.addEventListener('synchronized',message=>{if(closed||source!==expectedSource)return;seen();try{syncPoint=JSON.parse(message.data);synchronized();}catch{}});
      source.addEventListener('changes',sseHandler('changes',expectedSource));
      source.addEventListener('delta',sseHandler('delta',expectedSource));
      source.addEventListener('reset',sseHandler('reset',expectedSource));
      source.addEventListener('logout',unauthorized);
      source.onerror=()=>{if(closed||source!==expectedSource)return;unwatch();source.close();source=null;probe();};
    }
    async function subscribePoll(){
      resume=subscribePoll;
      // A second entry (wake racing a retry) must retire the older loop.
      const session=++pollSession;
      while(!closed&&session===pollSession){
        let page=null;
        try{
          // The cursor is re-read every cycle: history loads may have moved
          // the window start while the previous long-poll was in flight.
          const state=cursor?.()||{};
          const target=url('changes')+(url('changes').includes('?')?'&':'?')
            +new URLSearchParams({after:state.after??-1,epoch:state.epoch||'',start:state.start||''});
          const controller=polling=new AbortController();let stalled=false;
          const deadline=setTimeout(()=>{stalled=true;controller.abort();},BridgeTransport.pollTimeoutMs);
          // The deadline covers the body too: a stalled socket can hang there.
          let response;
          try{
            response=await BridgeConnection.request(target,{credentials:'same-origin',cache:'no-store',signal:controller.signal});
            if(!closed&&response.ok)page=await response.json();
          }
          catch(error){throw stalled?Error('stalled'):error;}
          finally{clearTimeout(deadline);}
          if(closed)return;
          if(response.status===401)return unauthorized();
          if(!response.ok)throw Error('HTTP '+response.status);
          failures=0;
        }catch(error){
          if(closed||error?.name==='AbortError')return;
          return probe();
        }
        (page&&page.reset?onReset:onChanges)?.(page);
        onSynchronized?.();report('live');
        pacing=true;
        await new Promise(resolve=>{timer=setTimeout(resolve,200);});
        pacing=false;timer=null;
      }
    }
    start();
    BridgeTransport.channels.add(channel);
    return stop;
  }
};
