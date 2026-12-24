'use strict';
// Claude Code 工作流：一次调用在后台启动多个 Agent。时间线行只带名称与完成数；阶段和各
// Agent 的进度在展开后按任务 ID 向网关读取，进行中时跟随，收起或结束后停止。
const workflowText=source=>typeof BridgeI18n==='undefined'?source:BridgeI18n.t(source);
const workflowNode=(tag,cls,text)=>{const node=document.createElement(tag);if(cls)node.className=cls;if(text!==undefined)node.textContent=text;return node;};
const workflowSeconds=ms=>Math.max(0,Math.round((Number(ms)||0)/1000));
const workflowDuration=ms=>{
  const seconds=workflowSeconds(ms),minutes=Math.floor(seconds/60),hours=Math.floor(minutes/60);
  if(!minutes)return seconds+workflowText(' 秒');
  if(!hours)return minutes+workflowText(' 分钟');
  return hours+workflowText(' 小时')+(minutes%60?' '+minutes%60+workflowText(' 分钟'):'');
};
const workflowTokens=value=>{
  const count=Number(value)||0;
  return (count<1000?String(count):count<1000000?(count/1000).toFixed(1)+'k':(count/1000000).toFixed(2)+'M')+' tokens';
};
const WORKFLOW_AGENT_STATES={running:'进行中',done:'已完成',failed:'失败',stopped:'已停止'};
// 超过这么久没有新记录才提示，免得正常的模型思考也被标出来。
const WORKFLOW_QUIET_MS=60000;
// 让 parent 的子节点依次等于 nodes。只挪动位置不对的节点：节点一旦离开文档，滚动位置就没了。
const workflowArrange=(parent,nodes)=>{
  let position=parent.firstChild;
  for(const node of nodes){
    if(node===position)position=position.nextSibling;
    else parent.insertBefore(node,position);
  }
  while(position){const next=position.nextSibling;position.remove();position=next;}
};
const workflowSetText=(node,text)=>{if(node.textContent!==text)node.textContent=text;node.hidden=!text;};

class WorkflowRun{
  constructor(timeline){
    Object.assign(this,{timeline,row:null,host:null,progress:null,error:'',fresh:false,loading:false,again:false,timer:0,ticker:0,skew:0,agents:new Map(),phases:new Map()});
    this.title=workflowNode('span','subagent-title');this.status=workflowNode('span','subagent-status workflow-status');
    this.body=workflowNode('div','workflow-body');
    this.about=workflowNode('p','workflow-about');this.note=workflowNode('p','workflow-note');
    this.totals=workflowNode('p','workflow-totals');this.list=workflowNode('div','workflow-phases');
    this.body.append(this.about,this.note,this.totals,this.list);
  }
  // 行状态变化时时间线会重绘整行：内容节点原样挂到新行上，已展开的 Agent 不会收起。
  mount(row,open){
    const scrolled=[...this.body.querySelectorAll?.('pre')||[]].map(node=>[node,node.scrollTop]);
    const node=workflowNode('details','activity timeline-row'),heading=document.createElement('summary');
    node.dataset.kind='workflow';heading.append(this.title,this.status);node.append(heading,this.body);
    this.row=row;this.host=node;this.fresh=false;node.open=!!open;
    node.ontoggle=()=>{if(this.host===node)this.resume();};
    this.paint();this.tick();
    if(scrolled.length)requestAnimationFrame(()=>{for(const [pre,top] of scrolled)pre.scrollTop=top;});
    return node;
  }
  get task(){return this.row?.backgroundTaskId||'';}
  // 「结果待确认」只表示许久没有新记录，运行可能还在继续。
  running(){return /^(open|running|inProgress|outcome_unknown)$/.test(this.row?.status||'');}
  shown(){return !!this.host?.open;}
  ended(){return this.timeline.abort.signal.aborted;}
  now(){return Date.now()+this.skew;}
  dispose(){clearTimeout(this.timer);clearTimeout(this.ticker);}
  // 收起时不向网关读取，标题上的用时靠本地时钟走。
  tick(){
    clearTimeout(this.ticker);this.ticker=0;
    if(!this.running()||this.ended())return;
    this.ticker=setTimeout(()=>{this.paintStatus();this.tick();},10000);
  }
  resume(){
    clearTimeout(this.timer);this.timer=0;
    // 正在读取时行状态又变了：读回来的可能是旧进度，读完再补一次。
    if(this.shown()){if(this.loading)this.again=true;else this.follow();}
    for(const view of this.agents.values())this.timeline.toggleBackgroundHost(view.key,view.node);
  }
  async follow(){
    if(!this.task||this.loading||this.ended())return;
    clearTimeout(this.timer);this.timer=0;this.loading=true;this.paint();
    let retry=true;
    try{
      const result=await this.timeline.read('task-output',{task:this.task});
      if(this.ended())return;
      if(!result?.workflow)throw Error('读取工作流进度失败');
      this.progress=result.workflow;this.fresh=true;this.error='';
      this.skew=(Number(this.progress.now)||Date.now())-Date.now();
    }catch(error){
      if(this.ended())return;
      this.error=workflowText(error?.message||'读取工作流进度失败');
      retry=!(error?.status>=400&&error?.status<500);
    }finally{this.loading=false;}
    this.paint();
    if(this.again){this.again=false;if(this.shown())return this.follow();}
    if(retry&&this.shown()&&this.running())this.timer=setTimeout(()=>{this.timer=0;this.follow();},this.error?5000:3000);
  }
  // 收起期间只有行在更新，之前读到的进度已经旧了。
  counts(){
    const card=this.row.workflow,agents=this.fresh&&this.progress?.agents;
    if(!agents)return {done:Number(card.done)||0,total:Number(card.agents)||0};
    return {done:agents.filter(agent=>agent.state==='done').length,total:agents.length};
  }
  paintStatus(){
    const row=this.row,card=row.workflow,{done,total}=this.counts();
    const started=Number(card.startedAt)||0,elapsed=Number(card.durationMs)||(started&&this.running()?this.now()-started:0);
    this.status.textContent=[subagentStatus(row),total?done+'/'+total:'',elapsed>0?workflowDuration(elapsed):''].filter(Boolean).join(' · ');
    this.status.classList.toggle('failed',row.status==='failed');
  }
  paint(){
    const row=this.row,progress=this.progress;
    this.title.textContent=workflowText('工作流')+(row.workflow.name?' · '+row.workflow.name:'');
    this.title.title=row.workflow.name||'';
    this.paintStatus();
    workflowSetText(this.about,String(row.workflow.description||''));
    this.note.classList.toggle('error',!!this.error||row.status==='failed');
    workflowSetText(this.note,this.error||workflowText(String(row.output||''))||(progress?progress.agents.length?'':workflowText(this.running()?'还没有启动 Agent':'没有启动过 Agent')
      :this.loading?workflowText('正在读取进度…'):this.task?'':workflowText(this.running()?'正在等待运行记录…':'')));
    workflowSetText(this.totals,progress?.agents.length?[workflowTokens(progress.tokens),(Number(progress.toolCalls)||0)+workflowText(' 次工具调用')].join(' · '):'');
    if(progress)this.paintPhases(progress);
  }
  paintPhases(progress){
    const groups=new Map((progress.phases||[]).map(phase=>[phase.title,{detail:phase.detail||'',agents:[]}]));
    for(const agent of progress.agents){
      const title=agent.phase||'';
      if(!groups.has(title))groups.set(title,{detail:'',agents:[]});
      groups.get(title).agents.push(agent);
    }
    const nodes=[];let number=0;
    for(const [title,group] of groups){
      let view=this.phases.get(title);
      if(!view){
        view={node:workflowNode('section','workflow-phase'),head:workflowNode('div','workflow-phase-head'),name:workflowNode('strong'),count:workflowNode('span','workflow-phase-count'),
          detail:workflowNode('p','workflow-phase-detail'),list:workflowNode('div','workflow-agents')};
        view.head.append(view.name,view.count);view.node.append(view.head,view.detail,view.list);this.phases.set(title,view);
      }
      const done=group.agents.filter(agent=>agent.state==='done').length;
      if(title)number++;
      view.head.hidden=!title&&groups.size===1;
      view.name.textContent=title?number+' '+title:workflowText('未分阶段');
      view.count.textContent=group.agents.length?done+'/'+group.agents.length:workflowText(this.running()?'未开始':'未运行');
      view.node.classList.toggle('waiting',!group.agents.length);
      workflowSetText(view.detail,group.detail);
      workflowArrange(view.list,group.agents.map(agent=>this.paintAgent(agent)));
      nodes.push(view.node);
    }
    workflowArrange(this.list,nodes);
  }
  paintAgent(agent){
    let view=this.agents.get(agent.id);
    if(!view){view=this.createAgent(agent);this.agents.set(agent.id,view);}
    const state=WORKFLOW_AGENT_STATES[agent.state]?agent.state:'stopped',running=state==='running',now=this.now();
    // 刚结束的 Agent 再读一次，取回最后几步和结果。
    if(view.state==='running'&&!running)this.timeline.refreshOutput(view.key);
    view.state=state;view.node.dataset.state=state;
    view.dot.setAttribute('aria-label',workflowText(WORKFLOW_AGENT_STATES[state]));view.dot.title=workflowText(WORKFLOW_AGENT_STATES[state]);
    view.name.textContent=agent.label||agent.type||workflowText('子 Agent');view.name.title=view.name.textContent;
    const elapsed=Number(agent.durationMs)||(running&&agent.startedAt?now-agent.startedAt:0);
    workflowSetText(view.meta,[agent.model,Number(agent.tokens)?workflowTokens(agent.tokens):'',Number(agent.toolCalls)?agent.toolCalls+workflowText(' 次工具调用'):'',elapsed>0?workflowDuration(elapsed):''].filter(Boolean).join(' · '));
    const quiet=running&&agent.activeAt?now-agent.activeAt:0;
    workflowSetText(view.step,running?[agent.lastTool||'',quiet>=WORKFLOW_QUIET_MS?workflowText('{time}没有新记录').replace('{time}',workflowDuration(quiet)):''].filter(Boolean).join(' · '):'');
    return view.node;
  }
  createAgent(agent){
    const view={key:this.task+'/'+agent.id,node:workflowNode('details','workflow-agent'),dot:workflowNode('i','workflow-dot'),name:workflowNode('span','workflow-agent-name'),
      meta:workflowNode('small','workflow-agent-meta'),step:workflowNode('small','workflow-agent-step'),result:workflowNode('div','workflow-result'),brief:null,resultText:'',state:agent.state};
    const heading=document.createElement('summary');
    view.dot.setAttribute('role','img');heading.append(view.dot,view.name,view.meta,view.step);
    view.result.hidden=true;view.node.append(heading,view.result);
    const running=()=>view.state==='running'&&this.running();
    // 首次展开才建面板：读取由面板的跟随逻辑负责，任务说明和结果随同一次读取返回。
    view.node.ontoggle=()=>{
      if(!view.panel&&view.node.open){
        view.panel=this.timeline.outputPanel(view.key,{params:{task:this.task,agent:agent.id},host:view.node,label:'查看执行过程',open:running(),running,
          shown:()=>view.node.open&&this.shown(),onRead:result=>this.paintAgentDetail(view,result)});
        view.node.append(view.panel);
      }
      this.timeline.toggleBackgroundHost(view.key,view.node);
    };
    return view;
  }
  paintAgentDetail(view,result){
    if(result.prompt&&!view.brief){view.brief=this.timeline.subagentBrief({subagentPrompt:result.prompt});view.node.append(view.brief);}
    const text=String(result.result||'');
    if(!text||text===view.resultText)return;
    view.resultText=text;view.result.hidden=false;
    let structured=false;
    if(/^[[{]/.test(text))try{JSON.parse(text);structured=true;}catch{}
    const body=workflowNode(structured?'pre':'div',structured?'background-output-body':'message-body subagent-brief-body');
    if(structured)body.textContent=text;
    else this.timeline.renderText(body,text,[...this.timeline.files.values()],()=>text);
    view.result.replaceChildren(workflowNode('strong','workflow-result-title',workflowText('结果')),body);
  }
}
if(typeof module!=='undefined')module.exports={WorkflowRun,workflowDuration,workflowTokens};
