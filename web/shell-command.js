'use strict';
// The envelope is both the model prompt and the native transcript record. The
// UI recognizes it at render time; no parallel shell-history store is needed.
const SHELL_PROMPT='以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。';
const SHELL_OPEN='<mobile-bridge-shell>';
const SHELL_CLOSE='</mobile-bridge-shell>';
const shellEscape=value=>String(value??'').replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
const shellUnescape=value=>String(value||'').replace(/&lt;/g,'<').replace(/&gt;/g,'>').replace(/&amp;/g,'&');
const shellTag=(name,value)=>'<'+name+'>'+shellEscape(value)+'</'+name+'>';
function formatShellCommand(result){
  const lines=['! '+String(result.command??''),SHELL_PROMPT,SHELL_OPEN,shellTag('command',result.command),shellTag('cwd',result.cwd),shellTag('exit-code',result.exitCode)];
  if(result.cancelled)lines.push(shellTag('cancelled','true'));
  lines.push(shellTag('stdout',result.stdout),shellTag('stderr',result.stderr));
  if(result.stdoutTruncated)lines.push(shellTag('stdout-truncated','true'));
  if(result.stderrTruncated)lines.push(shellTag('stderr-truncated','true'));
  lines.push(SHELL_CLOSE);
  return lines.join('\n');
}
function shellTagValue(source,name,partial=false){
  const open='<'+name+'>',start=source.indexOf(open);if(start<0)return null;
  const body=source.slice(start+open.length),end=body.indexOf('</'+name+'>');
  if(end<0)return partial?shellUnescape(body):null;
  return shellUnescape(body.slice(0,end));
}
function parseShellCommand(text){
  const source=String(text||''),marker='\n'+SHELL_PROMPT+'\n'+SHELL_OPEN+'\n',markerAt=source.lastIndexOf(marker);
  if(!source.startsWith('! ')||markerAt<2)return null;
  const envelope=source.slice(markerAt+1),command=shellTagValue(envelope,'command'),cwd=shellTagValue(envelope,'cwd'),rawExit=shellTagValue(envelope,'exit-code');
  if(command===null||source.slice(2,markerAt)!==command||cwd===null||rawExit===null||!/^-?\d+$/.test(rawExit))return null;
  return {command,cwd,exitCode:Number(rawExit),cancelled:shellTagValue(envelope,'cancelled')==='true',stdout:shellTagValue(envelope,'stdout',true)||'',stderr:shellTagValue(envelope,'stderr',true)||'',stdoutTruncated:shellTagValue(envelope,'stdout-truncated')==='true',stderrTruncated:shellTagValue(envelope,'stderr-truncated')==='true',complete:envelope.includes(SHELL_CLOSE)};
}
function shellCommandDisplay(result){
  let text='! '+result.command;
  if(result.stdout)text+='\n'+result.stdout;
  if(result.stderr)text+='\n[stderr]\n'+result.stderr;
  if(!result.stdout&&!result.stderr)text+='\n[no output]';
  if(result.stdoutTruncated||result.stderrTruncated)text+='\n[output truncated]';
  return text;
}

// 运行中的 ! 命令卡（docs/specs/chat-and-timeline.md §4.3）。网关把运行记录放在时间线
// meta.shellRuns；这里把它画成与工具调用同款的「执行命令」卡，固定在消息流末尾。结果
// 消息进入记录后网关撤下记录，由消息自身的命令卡原位接替，所以两边的外观逐项一致。
// meta 是卡片的唯一来源：启动请求的应答不画卡，命令再短也不会留下一张没人更新的卡。
const SHELL_RUN_DELIVERY={queued:'等待当前任务完成后发给 AI',accepted:'已发给 AI',failed:'发送失败，请在待发队列中重试',unknown:'发送结果待确认，请在待发队列中核对',cancelled:'结果未发给 AI',ignored:'结果未发给 AI'};
// 时间线帧不带输出；晚到的旧帧也不能把已结束的命令退回进行中。
const mergeShellRun=(current,incoming)=>({
  ...current,...incoming,
  ...(current&&current.status!=='running'&&incoming.status==='running'?{status:current.status,exitCode:current.exitCode,durationMs:current.durationMs}:{}),
});
// 输出读取的应答只更新状态，不改动命令、工作目录和开始时间。
const shellRunState=fresh=>({status:fresh.status,exitCode:fresh.exitCode,durationMs:fresh.durationMs,delivery:fresh.delivery,error:fresh.error});
function createShellCards({container,request,url,signal,label,notify,now=()=>Date.now()}){
  const t=source=>typeof BridgeI18n==='undefined'?source:BridgeI18n.t(source);
  const entries=new Map();
  const elapsed=startedAt=>{
    const seconds=Math.floor(Math.max(0,now()-Number(startedAt||0))/1000);
    return seconds<60?seconds+'s':Math.floor(seconds/60)+'m '+seconds%60+'s';
  };
  // 卡片正文与结果消息的命令卡逐字相同，接替时内容不跳变。
  function bodyText(entry){
    const run=entry.run,output=entry.output;
    let text='! '+run.command;
    if(!output)return text;
    if(output.stdout)text+='\n'+output.stdout;
    if(output.stderr)text+='\n[stderr]\n'+output.stderr;
    if(run.status!=='running'&&!output.stdout&&!output.stderr)text+='\n[no output]';
    if(output.stdoutTruncated||output.stderrTruncated)text+='\n[output truncated]';
    return text;
  }
  function paint(entry){
    const run=entry.run,running=run.status==='running';
    const cancelled=!running&&run.status==='cancelled',failed=!running&&!cancelled&&run.exitCode!==0;
    if(!running)entry.stopping=false;
    entry.node.dataset.commandStatus=running?'inProgress':cancelled?'cancelled':failed?'failed':'completed';
    entry.title.textContent=t('执行命令')+' · ! '+label(run.command);
    entry.badge.hidden=running;
    entry.badge.className='diff-exit shell-run-badge '+(cancelled?'cancelled':failed?'fail':'ok');
    entry.badge.textContent=cancelled?'✗ '+t('已取消'):failed?'✗ exit '+run.exitCode:'✓ exit 0';
    entry.state.hidden=!running;
    entry.state.textContent=entry.stopping?t('正在停止…'):t('进行中')+' · '+elapsed(run.startedAt);
    entry.stop.hidden=!running||entry.stopping;
    const delivery=running?'':SHELL_RUN_DELIVERY[run.delivery]||'';
    entry.note.hidden=!delivery;
    entry.note.textContent=delivery?t(delivery):'';
    entry.note.title=delivery&&run.error?t(run.error):'';
    if(entry.output)entry.body.textContent=bodyText(entry);
    // 进行中每秒刷新已运行时长；结束后不再计时。
    clearTimeout(entry.timer);
    if(running&&!signal.aborted)entry.timer=setTimeout(()=>{entry.timer=0;paint(entry);},1000);
  }
  function build(run){
    const card=document.createElement('details');card.className='activity timeline-row shell-run';
    card.dataset.kind='commandExecution';card.dataset.tool='';card.dataset.command='';card.dataset.shellRun=run.id;card.dataset.key='shell-run-'+run.id;
    const heading=document.createElement('summary'),title=document.createElement('span'),badge=document.createElement('span');
    title.className='shell-run-title';badge.className='diff-exit shell-run-badge';badge.hidden=true;
    const state=document.createElement('span');state.className='shell-run-state';state.hidden=true;
    const stop=document.createElement('button');stop.type='button';stop.className='plain shell-run-stop';stop.textContent=t('停止');
    stop.title=t('停止执行这条命令');stop.setAttribute('aria-label',t('停止执行这条命令'));
    const note=document.createElement('span');note.className='shell-run-note';note.hidden=true;
    const body=document.createElement('pre');body.className='activity-body';
    heading.append(title,badge,state,stop,note);card.append(heading,body);
    return {run,node:card,title,badge,state,stop,note,body,output:null,stopping:false,loading:false,timer:0,retry:0,controller:null};
  }
  // 展开才读取输出：进行中每有新输出就更新，收起或结束后停止。
  async function follow(entry){
    if(entry.loading)return;
    entry.loading=true;
    try{
      while(!signal.aborted&&entries.get(entry.run.id)===entry){
        const controller=entry.controller,running=entry.run.status==='running';
        // 结束后只补读一次，拿到比进行中快照更完整的结果。
        if(!controller||controller.signal.aborted||!(running?entry.node.open:!entry.output||entry.output.status==='running'))break;
        const params=entry.output?{run:entry.run.id,after:entry.output.revision,wait:10}:{run:entry.run.id};
        const fresh=await request(url('shell')+'&'+new URLSearchParams(params),undefined,controller.signal);
        if(signal.aborted||entries.get(entry.run.id)!==entry)break;
        if(!fresh||typeof fresh.status!=='string'||typeof fresh.id!=='string')throw Error(t('读取命令输出失败'));
        entry.output=fresh;entry.run=mergeShellRun(entry.run,shellRunState(fresh));paint(entry);
      }
    }catch(error){
      // 收起与离开页面会中止在途请求，卡片撤下后也不再续读；网络抖动则稍后重试，
      // 卡片保留已读到的输出。
      if(!entry.controller?.signal.aborted&&!signal.aborted&&entries.get(entry.run.id)===entry)
        entry.retry=setTimeout(()=>{entry.retry=0;if(entry.node.open)follow(entry);},1500);
    }finally{entry.loading=false;}
  }
  function open(entry){entry.controller?.abort();entry.controller=new AbortController();follow(entry);}
  function close(entry){entry.controller?.abort();entry.controller=null;clearTimeout(entry.retry);}
  function upsert(run){
    let entry=entries.get(run.id);
    if(!entry){
      entry=build(run);
      entry.stop.onclick=async event=>{
        // 按钮在 summary 里：不拦下默认行为会顺带展开卡片。
        event.preventDefault();
        if(entry.stopping||entry.run.status!=='running')return;
        entry.stopping=true;paint(entry);
        try{await request(url('shell'),{run:entry.run.id,action:'cancel'});}
        catch(error){entry.stopping=false;paint(entry);notify?.(t(error.message));}
      };
      entry.node.ontoggle=()=>{if(entry.node.open)open(entry);else close(entry);};
      entries.set(run.id,entry);
    }else entry.run=mergeShellRun(entry.run,run);
    paint(entry);
  }
  return {
    // list 是时间线 meta.shellRuns；没被列出的运行记录已经交给了结果消息。
    sync(list){
      if(!Array.isArray(list))return;
      const seen=new Set();
      for(const run of list)if(run?.id){seen.add(run.id);upsert(run);}
      for(const [id,entry] of entries){
        if(seen.has(id))continue;
        close(entry);clearTimeout(entry.timer);entry.node.remove();entries.delete(id);
      }
      // 固定在消息流末尾，按开始时间排列。
      const ordered=[...entries.values()],cards=[...container.children].filter(child=>child.dataset?.shellRun);
      if(cards.length!==ordered.length||cards.some((child,index)=>child!==ordered[index].node))for(const entry of ordered)container.append(entry.node);
    },
    relabel(){for(const entry of entries.values())paint(entry);},
    dispose(){for(const entry of entries.values()){close(entry);clearTimeout(entry.timer);entry.node.remove();}entries.clear();},
    // 测试与调试入口：按运行标识取卡片，或取卡片数量。
    entry:id=>entries.get(id),
    get size(){return entries.size;},
  };
}
const BridgeShellCommand={format:formatShellCommand,parse:parseShellCommand,display:shellCommandDisplay};
const BridgeShellCards={create:createShellCards,DELIVERY:SHELL_RUN_DELIVERY};
if(typeof window!=='undefined'){window.BridgeShellCommand=BridgeShellCommand;window.BridgeShellCards=BridgeShellCards;}
if(typeof module!=='undefined'){module.exports=BridgeShellCommand;module.exports.BridgeShellCards=BridgeShellCards;}
