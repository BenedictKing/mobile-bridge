'use strict';

// API 对象的字段顺序不稳定；数组元素顺序仍参与比较。
function teamCanvasDataEqual(left,right){
  if(left===right)return true;
  if(!left||!right||typeof left!=='object'||typeof right!=='object'||Array.isArray(left)!==Array.isArray(right))return false;
  const keys=Object.keys(left);
  return keys.length===Object.keys(right).length&&keys.every(key=>Object.prototype.hasOwnProperty.call(right,key)&&teamCanvasDataEqual(left[key],right[key]));
}

function teamCanvasAssociations(inputs,issues){
  const inputByID=new Map((inputs||[]).map(input=>[input.inputId||input.id,input]));
  const associations={};
  for(const issue of issues||[]){
    for(const source of issue.inputs||[]){
      const input=inputByID.get(source.inputId);
      if(!input||Number(input.revision||1)!==Number(source.revision||1))continue;
      const linked=associations[source.inputId]||[];
      if(!linked.includes(issue.id))linked.push(issue.id);
      associations[source.inputId]=linked;
    }
  }
  return associations;
}

function teamCanvasLinkedRecords(bubbleRecords,issueRecords){
  const byInputID=new Map(bubbleRecords.map(record=>[record.input.inputId||record.input.id,record]));
  return issueRecords.map(record=>({...record,bubbles:record.bubbles
    .map(bubble=>byInputID.get(bubble.input.inputId||bubble.input.id)).filter((bubble,index,rows)=>bubble&&rows.indexOf(bubble)===index)}));
}

function teamCanvasInputRunID(input,issueIDs){
  if(issueIDs?.length)return'';
  const runIDs=Array.isArray(input?.runIds)?input.runIds:[];
  return runIDs[runIDs.length-1]||'';
}

function teamCanvasFitTransform(viewportWidth,viewportHeight,canvasWidth,canvasHeight,maxScale=1){
  if(viewportWidth<=48||viewportHeight<=48||canvasWidth<=0||canvasHeight<=0)return null;
  const scale=Math.min(maxScale,(viewportWidth-48)/canvasWidth,(viewportHeight-48)/canvasHeight);
  return{scale,x:(viewportWidth-canvasWidth*scale)/2,y:(viewportHeight-canvasHeight*scale)/2};
}

function teamCanvasIssueTone(issue){
  if(['resolved','closed'].includes(issue?.status))return'complete';
  if(['failed','outcome_unknown'].includes(issue?.status)||['failed','outcome_unknown'].includes(issue?.executionStatus))return'failed';
  if(issue?.status==='waiting')return'review';
  if(issue?.status==='in_progress'||['created','dispatching','collecting','reducing','running'].includes(issue?.executionStatus))return'active';
  return'planned';
}

function teamCanvasPulse(inputs,issues){
  const rows=issues||[],tones=rows.map(teamCanvasIssueTone),active=tones.filter(tone=>tone==='active').length;
  // waiting_input / paused 只是等待继续执行；只有执行已经结束且业务仍待确认时才进入验收。
  const review=rows.filter(issue=>teamCanvasIssueTone(issue)==='review'&&issue.executionStatus==='completed').length;
  const complete=tones.filter(tone=>tone==='complete').length;
  return[
    {id:'input',count:(inputs||[]).length,state:inputs?.length?'complete':'empty'},
    {id:'plan',count:(issues||[]).length,state:issues?.length?'complete':'empty'},
    {id:'execute',count:active,state:active?'active':complete?'complete':'empty'},
    {id:'review',count:review,state:review?'attention':complete?'complete':'empty'},
  ];
}

// 以关联关系分组，同一输入或事项只出现一次；组和组内气泡按原始输入顺序排列。
function teamCanvasGroups(bubbleRecords,issueRecords){
  const linked=teamCanvasLinkedRecords(bubbleRecords,issueRecords),byBubble=new Map(bubbleRecords.map(record=>[record,[]]));
  for(const issue of linked)for(const bubble of issue.bubbles)byBubble.get(bubble).push(issue);
  const seenBubbles=new Set(),seenIssues=new Set(),groups=[];
  for(const first of bubbleRecords){
    if(seenBubbles.has(first))continue;
    const group={bubbles:[],issues:[]},queue=[first];seenBubbles.add(first);
    for(let index=0;index<queue.length;index++){
      const bubble=queue[index];group.bubbles.push(bubble);
      for(const issue of byBubble.get(bubble)){
        if(seenIssues.has(issue))continue;
        seenIssues.add(issue);group.issues.push(issue);
        for(const source of issue.bubbles)if(!seenBubbles.has(source)){seenBubbles.add(source);queue.push(source);}
      }
    }
    group.bubbles.sort((a,b)=>bubbleRecords.indexOf(a)-bubbleRecords.indexOf(b));
    group.issues.sort((a,b)=>Math.min(...a.bubbles.map(source=>bubbleRecords.indexOf(source)))-Math.min(...b.bubbles.map(source=>bubbleRecords.indexOf(source)))||linked.indexOf(a)-linked.indexOf(b));
    groups.push(group);
  }
  const orphans=linked.filter(issue=>!seenIssues.has(issue));
  if(orphans.length)groups.push({bubbles:[],issues:orphans});
  return groups;
}

function teamCanvasLayout(bubbleRecords,issueRecords,{width=940,mobile=false}={}){
  width=Math.max(mobile?280:700,width);
  const padding=mobile?16:24,gap=32,inner=width-padding*2;
  const lanes=mobile?1:Math.max(1,Math.min(3,Math.floor((inner+gap)/(640+gap))));
  const laneWidth=(inner-gap*(lanes-1))/lanes,positions=[];
  let cursor=padding,rowHeight=0,lane=0;
  for(const group of teamCanvasGroups(bubbleRecords,issueRecords)){
    const full=group.issues.length>1||group.bubbles.length>2;
    if(full&&lane){cursor+=rowHeight+gap;rowHeight=0;lane=0;}
    const groupWidth=full?inner:laneWidth,x=padding+lane*(laneWidth+gap);
    const bubbleWidth=mobile||!group.issues.length?groupWidth:Math.min(320,Math.max(240,groupWidth*.28));
    const issueX=mobile||!group.bubbles.length?0:bubbleWidth+64;
    const available=groupWidth-issueX,columns=mobile?1:Math.max(1,Math.min(group.issues.length,3,Math.floor((available+22)/322)));
    const issueWidth=(available-22*(columns-1))/columns;
    for(const record of group.bubbles)record.node.style.width=bubbleWidth+'px';
    for(const record of group.issues)record.node.style.width=issueWidth+'px';
    const bubbleHeight=group.bubbles.reduce((sum,record)=>sum+record.node.offsetHeight+14,0)-(group.bubbles.length?14:0);
    const issueRows=[];
    for(let index=0;index<group.issues.length;index+=columns){const records=group.issues.slice(index,index+columns);issueRows.push({records,height:Math.max(...records.map(record=>record.node.offsetHeight))});}
    const issueHeight=issueRows.reduce((sum,row)=>sum+row.height+28,0)-(issueRows.length?28:0);
    const height=mobile?bubbleHeight+issueHeight+(bubbleHeight&&issueHeight?28:0):Math.max(bubbleHeight,issueHeight);
    let y=cursor+(mobile?0:(height-bubbleHeight)/2);
    for(const record of group.bubbles){positions.push({record,key:'m:'+(record.input.inputId||record.input.id),x,y});y+=record.node.offsetHeight+14;}
    y=cursor+(mobile?bubbleHeight+(bubbleHeight&&issueHeight?28:0):(height-issueHeight)/2);
    for(const row of issueRows){
      row.records.forEach((record,column)=>positions.push({record,key:'i:'+record.issue.id,x:x+issueX+column*(issueWidth+22),y,grid:columns>1,busX:x+issueX-28}));
      y+=row.height+28;
    }
    rowHeight=Math.max(rowHeight,height);lane+=full?lanes:1;
    if(lane>=lanes){cursor+=rowHeight+gap;rowHeight=0;lane=0;}
  }
  return{positions,width,height:Math.max(600,cursor+rowHeight+padding)};
}

function teamCanvasOwnerLine(item,t=value=>value,agentLabel=value=>value){
  const displayName=owner=>{
    let kind=owner?.agentKind||'';
    if(!kind&&owner?.name===owner?.memberId&&String(owner.memberId).startsWith('member-'))kind=owner.memberId.slice('member-'.length);
    if(kind){const label=agentLabel(kind);if(label&&label!==kind)return label;}
    return owner?.name;
  };
  if(item?.currentOwner?.name)return t('当前执行人')+' · '+displayName(item.currentOwner);
  if(item?.lastOwner?.name)return t('最后执行人')+' · '+displayName(item.lastOwner);
  return'';
}

function teamCanvasDeliveryRows(run,t=value=>value){
  const delivery=run?.delivery||{},result=delivery.resultSummary||{},rows=[];
  if(result.text)rows.push(result.text+(result.truncated?' · '+t('内容已截断'):''));
  if(delivery.review)rows.push(t('评审结果')+' · '+t(delivery.review.verdict||'状态待同步')+(delivery.review.stale?' · '+t('评审结果已过期'):'')+(delivery.review.reviewIndependence===false?' · '+t('非独立审查'):delivery.review.reviewIndependenceLevel==='same_agent'?' · '+t('同类 Agent 审查'):''));
  if(delivery.verify){
    const unknown=delivery.verify.status==='unknown'||delivery.verify.exitCode===-1;
    const label=delivery.verify.configured===false?t('未配置'):unknown?t('结果未知'):t(delivery.verify.status||'待验证');
    rows.push(t('验证结果')+' · '+label+(!unknown&&delivery.verify.exitCode!==undefined?' · '+t('退出码')+' '+delivery.verify.exitCode:''));
  }
  if(Number(delivery.pendingQuestions)>0)rows.push(t('待回答问题')+' · '+delivery.pendingQuestions);
  for(const workspace of delivery.workspaces||[])rows.push(t('工作区')+' · '+(workspace.workspaceId||workspace.taskId||''));
  return rows;
}

class TeamCanvasController{
  constructor({root,request,openRun,openSession,notify}){
    Object.assign(this,{root,request,openRun,openSession,notify});
    this.current=null;this.inputs=[];this.issues=[];this.currentRun=null;
    this.positions=new Map();this.generation=0;this.pollTimer=null;this.refreshToken=null;
    this.transform={x:0,y:0,scale:1};this.drag=null;this.detailIssue=null;this.detailRun=null;this.detailRequestToken=null;this.focusedIssueID=null;this.detailMode=null;
    this.viewport=document.getElementById('team-canvas-viewport');
    this.stage=document.getElementById('team-canvas-stage');
    this.world=document.getElementById('team-canvas-world');
    this.nodes=document.getElementById('team-canvas-nodes');
    this.wires=document.getElementById('team-canvas-wires');
    this.detail=document.getElementById('team-canvas-detail');
    this.detailResize=document.getElementById('team-canvas-detail-resize');
    this.summary=document.getElementById('team-canvas-summary');
    this.pulse=document.getElementById('team-canvas-pulse');
    this.error=document.getElementById('team-canvas-error');
    this.zoomLabel=document.getElementById('team-canvas-zoom');
    this.boardRoot=document.getElementById('team-project-board');this.view='canvas';this.boardPanel=null;
    this.touchPoints=new Map();this.pinch=null;
    this.liveRoot=this.node('div');
    this.livePanel=typeof TeamLivePanelController==='undefined'?null:new TeamLivePanelController({root:this.liveRoot,request:this.request,
      openRun:(teamID,runID,options)=>this.openRun?.(teamID,runID,options),
      openSession:(sessionID,source)=>this.openSession?.(sessionID,source)});
    this.bindControls();
  }
  t(value){return typeof BridgeI18n!=='undefined'?BridgeI18n.t(value):value;}
  node(tag,text,className){const node=document.createElement(tag);if(text!==undefined)node.textContent=text;if(className)node.className=className;return node;}
  button(text,className,action){const button=this.node('button',text,className);button.type='button';if(action)button.addEventListener('click',action);return button;}
  bindControls(){
    const views=['canvas','board'];
    for(const [index,view] of views.entries()){
      const tab=document.getElementById('team-view-'+view);
      tab.addEventListener('click',()=>this.setView(view));
      tab.addEventListener('keydown',event=>{
        const target={ArrowRight:views[(index+1)%2],ArrowLeft:views[(index+1)%2],Home:'canvas',End:'board'}[event.key];
        if(!target)return;event.preventDefault();this.setView(target);document.getElementById('team-view-'+target).focus();
      });
    }
    document.getElementById('team-canvas-current-run').addEventListener('click',event=>this.openCurrentRun(event.currentTarget));
    document.getElementById('team-canvas-runs').addEventListener('click',event=>this.openRunHistory(event.currentTarget));
    document.getElementById('team-canvas-refresh').addEventListener('click',()=>this.refresh(true));
    document.getElementById('team-canvas-fit').addEventListener('click',()=>this.fitAll());
    document.getElementById('team-canvas-zoom-out').addEventListener('click',()=>this.zoomAt(this.transform.scale/1.2));
    document.getElementById('team-canvas-zoom-in').addEventListener('click',()=>this.zoomAt(this.transform.scale*1.2));
    document.getElementById('team-canvas-detail-close').addEventListener('click',()=>this.closeDetail());
    this.bindDetailResize();
    this.detail.addEventListener('keydown',event=>{
      if(event.key==='Escape'){event.preventDefault();event.stopPropagation();if(!this.livePanel?.clearSelection())this.closeDetail();}
      else if(event.key==='Tab'&&this.detail.getAttribute('aria-modal')==='true'){
        const targets=[...this.detail.querySelectorAll('button:not(:disabled),a[href],input:not(:disabled),select:not(:disabled),textarea:not(:disabled),summary,[tabindex="0"]')].filter(node=>node.offsetWidth&&node.offsetHeight);
        const first=targets[0],last=targets[targets.length-1];
        if(event.shiftKey&&document.activeElement===first){event.preventDefault();last?.focus();}
        else if(!event.shiftKey&&document.activeElement===last){event.preventDefault();first?.focus();}
      }
    });
    document.getElementById('team-canvas-delete-issue').addEventListener('click',()=>this.deleteIssue());
    document.getElementById('team-canvas-open-run').addEventListener('click',()=>{
      const target=this.detailRun;if(target&&this.openRun)this.openRun(this.current.id,target.id);
    });
    this.viewport.addEventListener('pointerdown',event=>this.startTouch(event),{capture:true});
    this.viewport.addEventListener('pointermove',event=>this.moveTouch(event),{capture:true,passive:false});
    this.viewport.addEventListener('pointerup',event=>this.endTouch(event),{capture:true});
    this.viewport.addEventListener('pointercancel',event=>this.endTouch(event),{capture:true});
    this.viewport.addEventListener('pointerdown',event=>this.startPan(event));
    this.viewport.addEventListener('pointermove',event=>this.movePointer(event));
    this.viewport.addEventListener('pointerup',event=>this.endPointer(event));
    this.viewport.addEventListener('pointercancel',event=>this.endPointer(event));
    this.viewport.addEventListener('wheel',event=>{
      if(event.target.closest('.team-canvas-detail'))return;
      event.preventDefault();
      if(event.ctrlKey||event.metaKey)this.zoomAt(this.transform.scale*(event.deltaY<0?1.08:.92),event.clientX,event.clientY);
      else{this.transform.x-=event.deltaX;this.transform.y-=event.deltaY;this.userInteracted=true;this.applyTransform();}
    },{passive:false});
    window.addEventListener('resize',()=>{
      if(this.root.hidden)return;
      if(!this.detail.hidden){
        const modal=String(window.matchMedia('(max-width:720px)').matches);
        if(this.detail.getAttribute('aria-modal')!==modal){
          this.detail.setAttribute('aria-modal',modal);
          this.livePanel?.render();
        }
        this.syncDetailResizeValue();
      }
      this.syncCurrentRunButton();this.render();
    });
  }
  bindDetailResize(){
    const handle=this.detailResize;
    let drag=null;
    handle.addEventListener('pointerdown',event=>{
      if(event.button!==0||!event.isPrimary)return;
      handle.setPointerCapture(event.pointerId);
      drag={id:event.pointerId,startX:event.clientX,offset:event.clientX-this.detail.getBoundingClientRect().left,moved:false};
    });
    handle.addEventListener('pointermove',event=>{
      if(drag?.id!==event.pointerId||(!drag.moved&&event.clientX===drag.startX))return;
      const {right,width}=this.detail.parentElement.getBoundingClientRect();
      drag.moved=true;
      this.setDetailWidth((right-event.clientX+drag.offset)/width);
    });
    handle.addEventListener('lostpointercapture',event=>{
      if(drag?.id!==event.pointerId)return;
      const {moved}=drag;
      drag=null;
      if(moved&&!this.detail.hidden)this.finishDetailResize();
    });
    handle.addEventListener('keydown',event=>{
      const width=this.detail.offsetWidth/this.detail.parentElement.clientWidth;
      const target={ArrowLeft:width+.05,ArrowRight:width-.05,Home:.25,End:.75}[event.key];
      if(target===undefined)return;
      event.preventDefault();
      this.setDetailWidth(target);
      this.finishDetailResize();
    });
  }
  setDetailWidth(fraction){
    const percent=Math.max(25,Math.min(75,fraction*100));
    this.root.style.setProperty('--team-canvas-detail-width',percent+'%');
    this.detailResize.setAttribute('aria-valuenow',String(Math.round(percent)));
  }
  syncDetailResizeValue(){
    if(this.detail.hidden||!this.detail.parentElement?.clientWidth||window.matchMedia('(max-width:720px)').matches)return;
    const percent=100*this.detail.offsetWidth/this.detail.parentElement.clientWidth;
    this.detailResize.setAttribute('aria-valuenow',String(Math.round(percent)));
  }
  finishDetailResize(){
    if(this.view!=='canvas')return;
    this.syncDetailLayout();
    if(this.detailIssue)this.focusItem(this.detailIssue.id);
  }
  visibleCurrentRun(){
    const run=this.currentRun;if(!run)return null;
    // 执行记录保留在历史中；来自团队消息的终态 Run 只有仍关联画布内容时才显示为
    // 当前 Run（消息删除后不残留）。新建、修订、定时 Run 本来就没有消息，结束后
    // 仍要可见，否则失败结果在团队聊天里无处可查。
    const standalone=run.source==='manual'||!!run.scheduledFrom;
    const linked=(this.inputs||[]).some(input=>(input.runIds||[]).includes(run.id))
      ||(this.issues||[]).some(issue=>(issue.runs||[]).some(row=>row.id===run.id));
    return standalone||linked||this.activeRuns({runs:[run]}).length?run:null;
  }
  syncCurrentRunButton(){
    const run=this.visibleCurrentRun(),button=document.getElementById('team-canvas-current-run');if(!button)return;
    button.hidden=this.view==='board'||!run;
    button.disabled=!run;
    const status=run?this.t(typeof teamRunStatusLabel==='function'?teamRunStatusLabel(run.status):run.status):'';
    const full=run?this.t('当前 Run')+' · '+status:this.t('当前 Run'),compact=typeof window!=='undefined'&&typeof window.matchMedia==='function'&&window.matchMedia('(max-width:720px)').matches;
    button.textContent=run&&compact?'Run · '+status:full;button.title=full;
    if(run)button.dataset.status=run.status||'';else delete button.dataset.status;
    if(!run&&this.detailMode==='current')this.closeDetail();
  }
  setCurrentRun(run,team=null){
    this.currentRun=run||null;
    this.syncCurrentRunButton();
    if(this.detailMode==='current'&&run&&(!team||team.id===this.current?.id)){
      const sameRun=this.detailRun?.id===run.id;
      this.detailRun=run;this.renderCurrentDetail(sameRun);
    }
    this.restoreOpenDetail();
  }
  captureDetail(){
    if(this.current&&!this.detail.hidden&&this.detailRun)this.pendingRestore={teamId:this.current.id,mode:this.detailMode,issueId:this.detailIssue?.id||null,runId:this.detailRun.id,selection:this.livePanel?.pinned||null};
  }
  restoreOpenDetail(){
    const restore=this.restoreDetail;if(!restore||this.detailRun||!this.current)return;
    if(restore.mode==='current'&&this.visibleCurrentRun()?.id===restore.runId)this.openCurrentRun(null,restore.selection);
    else if(restore.mode==='issue'){
      const issue=this.issues.find(row=>row.id===restore.issueId);
      if(issue&&(issue.runs||[]).some(run=>run.id===restore.runId))this.openDetail(issue,null,restore.selection);
    }
  }
  openCurrentRun(trigger,selection=null){
    const run=this.visibleCurrentRun();if(!run)return;
    this.openLiveDetail({issue:null,run,trigger,selection});
  }
  /* 执行记录：列出团队全部 Run（含已结束、已从画布隐藏的），保证每个 Run 都能
     从团队聊天打开（docs/navigation-states.md N7）；需处理的排在前面并标出。 */
  openRunHistory(trigger){
    const team=this.current;if(!team)return;
    this.livePanel?.close();
    document.getElementById('team-canvas-detail-error').textContent='';
    this.restoreDetail=null;this.detailIssue=null;this.detailRun=null;this.detailMode='runs';this.detailTrigger=trigger;
    this.detail.hidden=false;this.detail.classList.add('open');this.detail.setAttribute('aria-modal',String(window.matchMedia('(max-width:720px)').matches));
    this.detail.setAttribute('aria-label',this.t('执行记录'));
    this.syncDetailResizeValue();this.syncDetailLayout();
    document.getElementById('team-canvas-detail-id').textContent=team.name||'';
    document.getElementById('team-canvas-detail-title').textContent=this.t('执行记录');
    document.getElementById('team-canvas-detail-status').textContent='';
    document.getElementById('team-canvas-delete-issue').hidden=true;
    document.getElementById('team-canvas-open-run').hidden=true;
    const body=document.getElementById('team-canvas-detail-body');
    body.replaceChildren(this.node('p',this.t('正在读取…'),'muted'));
    const token=this.detailRequestToken={};
    this.request('/api/teams/'+encodeURIComponent(team.id)+'/runs').then(result=>{
      if(this.detailRequestToken!==token||this.detailMode!=='runs')return;
      this.renderRunHistory(team,result.runs||[]);
    }).catch(error=>{
      if(this.detailRequestToken!==token)return;
      body.replaceChildren();document.getElementById('team-canvas-detail-error').textContent=error.message;
    });
    document.getElementById('team-canvas-detail-close').focus({preventScroll:true});
  }
  renderRunHistory(team,runs){
    const body=document.getElementById('team-canvas-detail-body');body.replaceChildren();
    if(!runs.length){body.append(this.node('p',this.t('还没有执行记录。'),'muted'));return;}
    const group=run=>typeof teamRunGroup==='function'?teamRunGroup(run):'';
    const at=run=>Date.parse(run.updatedAt||run.createdAt||'')||0;
    const rows=[...runs].sort((a,b)=>(group(b)==='attention')-(group(a)==='attention')||at(b)-at(a));
    // 状态在前、目标截成两行：同一团队的 Run 目标常常只差中间几个词，状态色
    // （与画布图例同一套色调）才是扫一眼就要分清的信息；全文见 title 与 Run 页。
    const tone=run=>run.status==='failed'?'failed':{attention:'review',active:'active'}[group(run)]||'complete';
    for(const run of rows){
      const status=this.t(typeof teamRunStatusLabel==='function'?teamRunStatusLabel(run.status):run.status);
      const parts=[status];
      if(group(run)==='attention')parts.unshift(this.t('需处理'));
      if(run.outcome?.label&&!run.outcome.closed)parts.push(this.t(run.outcome.label));
      const button=this.button(undefined,'plain team-canvas-source team-canvas-run-row',()=>this.openRun?.(team.id,run.id));
      button.append(this.node('span',parts.join(' · '),'team-canvas-run-status'),this.node('span',run.goal||run.id,'team-canvas-run-goal'));
      if(at(run))button.append(this.node('span',new Date(at(run)).toLocaleString(typeof BridgeI18n!=='undefined'?BridgeI18n.locale():undefined),'team-canvas-run-time'));
      button.title=run.goal||run.id;
      button.dataset.runId=run.id;button.dataset.group=group(run);button.dataset.tone=tone(run);
      body.append(button);
    }
  }
  openLiveDetail({issue,run,trigger,selection}){
    document.getElementById('team-canvas-open-run').hidden=false;
    document.getElementById('team-canvas-detail-error').textContent='';
    this.restoreDetail=null;this.detailIssue=issue;this.detailRun=run;this.detailMode=issue?'issue':'current';this.detailTrigger=trigger;
    this.detail.hidden=false;this.detail.classList.add('open');this.detail.setAttribute('aria-modal',String(window.matchMedia('(max-width:720px)').matches));
    this.detail.setAttribute('aria-label',this.t(issue?'事项详情':'当前 Run'));
    this.syncDetailResizeValue();
    this.syncDetailLayout();if(issue)this.focusItem(issue.id);
    this.detailRequestToken={};this.liveSelection=selection;
    if(issue)this.renderDetail(issue);else this.renderCurrentDetail();
    document.getElementById('team-canvas-detail-close').focus({preventScroll:true});
  }
  syncLivePanel(issue=null){
    const run=this.detailRun;if(!this.livePanel)return;
    if(!run){this.livePanel.close();return;}
    if(this.livePanel.run?.id===run.id)this.livePanel.update({team:this.current,run,issue});
    else this.livePanel.open({team:this.current,run,issue,selection:this.liveSelection});
    this.liveSelection=null;
  }
  renderCurrentDetail(preserveScroll=false){
    const run=this.detailRun;if(!run)return;
    const focus=this.livePanel?.captureFocus();
    document.getElementById('team-canvas-detail-id').textContent='Run · '+this.shortID(run.id);
    document.getElementById('team-canvas-detail-title').textContent=run.goal||run.id;
    document.getElementById('team-canvas-detail-status').textContent=this.statusLabel(run);
    const body=document.getElementById('team-canvas-detail-body'),scrollTop=preserveScroll?body.scrollTop:0;body.replaceChildren();
    const related=this.issues.filter(issue=>(issue.runs||[]).some(row=>row.id===run.id));
    if(related.length){
      const section=this.detailSection('关联事项',[]);
      for(const issue of related)section.append(this.button(issue.title||this.t('团队事项'),'plain team-canvas-source',()=>this.openDetail(issue,null)));
      body.append(section);
    }
    this.syncLivePanel(null);if(this.livePanel)body.append(this.liveRoot);
    this.livePanel?.restoreFocus(focus);
    body.scrollTop=scrollTop;
    document.getElementById('team-canvas-delete-issue').hidden=true;
    const openRunButton=document.getElementById('team-canvas-open-run');openRunButton.disabled=false;openRunButton.textContent=this.t('打开 Run 详情');
  }
  syncDetailLayout(){
    if(!this.viewport)return;
    this.viewport.classList.toggle('detail-docked',!this.detail.hidden);
    if(!this.lastRecords)return;
    this.layout(this.lastRecords.bubbles,this.lastRecords.issues);this.renderWires(this.lastRecords);
  }
  viewportRect(){return(this.stage||this.viewport).getBoundingClientRect();}
  open(team){
    this.captureDetail();
    const restore=team&&this.pendingRestore?.teamId===team.id?this.pendingRestore:null;
    clearInterval(this.pollTimer);
    this.resetTouch();
    this.boardPanel?.stopPolling();this.boardPanel=null;this.boardRoot.replaceChildren();
    this.generation++;this.current=team||null;this.inputs=[];this.issues=[];this.lastRecords=null;this.positions.clear();this.userInteracted=false;this.focusedIssueID=null;this.transform={x:0,y:0,scale:1};this.refreshToken=null;this.refreshQueued=false;this.closeDetail();
    this.nodes.replaceChildren();this.wires.replaceChildren();this.summary.textContent='';
    if(!team){this.root.hidden=true;document.getElementById('chat').classList.remove('team-canvas-active');return;}
    this.root.hidden=false;
    document.getElementById('chat').classList.add('team-canvas-active');
    if(this.viewport.closest('.timeline'))this.viewport.closest('.timeline').scrollTop=0;
    let view='canvas';try{view=localStorage.getItem('team-view:'+team.id)||view;}catch{}
    this.setView(view,false);
    // setView 会清理旧详情；恢复必须在它之后，成员会话期间仍保留来源。
    this.restoreDetail=restore;if(restore)this.pendingRestore=null;
    this.restoreOpenDetail();
    this.pollTimer=setInterval(()=>this.refresh(),5000);
  }
  close(){this.open(null);}
  setView(view,persist=true){
    this.resetTouch();
    this.view=view==='board'?'board':'canvas';
    const board=this.view==='board';
    this.closeDetail();this.viewport.hidden=board;this.boardRoot.hidden=!board;this.summary.hidden=board;
    for(const key of ['canvas','board']){
      const tab=document.getElementById('team-view-'+key),selected=this.view===key;
      tab.setAttribute('aria-selected',String(selected));tab.tabIndex=selected?0:-1;
    }
    for(const id of ['team-canvas-fit','team-canvas-zoom-out','team-canvas-zoom-in','team-canvas-zoom','team-canvas-current-run'])document.getElementById(id).hidden=board;
    if(persist&&this.current)try{localStorage.setItem('team-view:'+this.current.id,this.view);}catch{}
    this.root.classList.toggle('issue-board-view',board);
    (board?this.root:this.viewport).append(this.detail);
    this.render();this.refresh(true);
  }
  accepted(input){
    if(input?.inputId&&this.current?.id===input.teamId){
      const existing=this.inputs.findIndex(row=>(row.inputId||row.id)===input.inputId);
      const row={...input,associationStatus:input.associationStatus||'pending',queueStatus:input.queueStatus||'queued'};
      if(existing>=0)this.inputs.splice(existing,1,row);else this.inputs.push(row);
      this.render();
      requestAnimationFrame(()=>this.focusMessage(row.inputId));
    }
    this.refresh(true);
  }
  afterHistoryRead(){
    if(!this.current)return;
    if(typeof chatTimeline!=='undefined')chatTimeline?.setViewportLocked(true);
    if(this.viewport.closest('.timeline'))this.viewport.closest('.timeline').scrollTop=0;
    requestAnimationFrame(()=>{if(!this.userInteracted)this.fitAll(false,true);});
  }
  async refresh(force=false){
    const team=this.current;if(!team)return;
    if(this.root?.closest?.('[hidden]'))return;
    if(this.refreshToken){if(force)this.refreshQueued=true;return;}
    const token={};this.refreshToken=token;const generation=this.generation;this.error.textContent='';
    try{
      const [issueResult,inputResult]=await Promise.allSettled([
        this.request('/api/teams/'+encodeURIComponent(team.id)+'/issues'),
        this.loadInputs(team.id,generation),
      ]);
      if(generation!==this.generation||this.current?.id!==team.id)return;
      let changed=!this.lastRecords;
      if(issueResult.status==='fulfilled'){
        const issues=Array.isArray(issueResult.value.issues)?issueResult.value.issues:[];
        if(!teamCanvasDataEqual(issues,this.issues)){this.issues=issues;changed=true;}
      }else this.error.textContent=this.t(issueResult.reason?.message||'读取 Issue 失败');
      if(inputResult.status==='fulfilled'){
        if(!teamCanvasDataEqual(inputResult.value,this.inputs)){this.inputs=inputResult.value;changed=true;}
      }else this.error.textContent=this.t(inputResult.reason?.message||'读取输入失败');
      if(generation===this.generation&&this.current?.id===team.id&&changed){
        this.render();this.restoreOpenDetail();
        const latest=this.issues.find(issue=>issue.id===this.detailIssue?.id);
        if(latest&&latest.reviewRunVersion!==this.detailIssue.reviewRunVersion&&!this.detailRefreshing){
          this.detailRefreshing=true;const issueID=latest.id,requestToken=this.detailRequestToken;
          this.request('/api/teams/'+encodeURIComponent(team.id)+'/issues/'+encodeURIComponent(issueID)).then(detail=>{
            if(this.generation!==generation||this.detailIssue?.id!==issueID||this.detailRequestToken!==requestToken)return;
            if(detail.reviewRunVersion<this.detailIssue.reviewRunVersion)return;
            this.detailIssue=detail;this.detailRun=(detail.runs||[])[0]||null;this.renderDetail(detail,true);
          }).catch(error=>{if(this.detailIssue?.id===issueID)document.getElementById('team-canvas-detail-error').textContent=error.message;}).finally(()=>{this.detailRefreshing=false;});
        }
      }
    }catch(error){if(generation===this.generation)this.error.textContent=this.t(error.message||'画布刷新失败');}
    finally{if(this.refreshToken===token)this.refreshToken=null;if(this.refreshQueued){this.refreshQueued=false;queueMicrotask(()=>this.refresh(true));}}
  }
  async loadInputs(teamID,generation){
    const rows=[];let cursor='';
    do{
      const suffix=cursor?'&cursor='+encodeURIComponent(cursor):'';
      const page=await this.request('/api/teams/'+encodeURIComponent(teamID)+'/inputs?limit=100'+suffix);
      if(generation!==this.generation)return rows;
      if(Array.isArray(page.inputs))rows.push(...page.inputs);
      cursor=page.nextCursor||'';
    }while(cursor);
    return rows;
  }
  statusLabel(issue){
    const business={open:'待开始',in_progress:'处理中',waiting:'等待处理',resolved:'已解决',closed:'已关闭'};
    if(business[issue.status]){
      if(issue.status==='waiting'){
        if(issue.executionStatus==='outcome_unknown')return this.t('执行结果待核查');
        if(issue.executionStatus==='failed')return this.t('执行失败');
        if(issue.outcome?.label)return this.t(issue.outcome.label);
      }
      return this.t(business[issue.status]);
    }
    const labels=typeof TEAM_RUN_STATUS_LABELS!=='undefined'?TEAM_RUN_STATUS_LABELS:{};
    const statusLabels={linking:'等待执行路由',clarification:'需要澄清'};
    return this.t(statusLabels[issue.status]||labels[issue.status]||issue.status||'状态待同步');
  }
  progress(issue){
    if(issue?.progress?.known===false)return null;
    const counts=issue?.taskCounts;if(!counts||typeof counts!=='object')return null;
    let total=0,completed=0;
    for(const [status,value] of Object.entries(counts)){const count=Number(value)||0;total+=count;if(status==='completed')completed=count;}
    return total?{total,completed,percent:Math.round(completed/total*100)}:null;
  }
  buildGroups(){
    const associations=teamCanvasAssociations(this.inputs,this.issues);
    const inputs=[...this.inputs].sort((a,b)=>Number(a.sequence||0)-Number(b.sequence||0));
    const bubbles=inputs.map((input,index)=>({input,index:index+1,issueIDs:associations[input.inputId||input.id]||[]}));
    const inputByID=new Map(bubbles.map(row=>[row.input.inputId||row.input.id,row]));
    const issues=this.issues.map(issue=>({issue,bubbles:(issue.inputs||[]).map(source=>inputByID.get(source.inputId)).filter(record=>record&&record.issueIDs.includes(issue.id))}));
    return{bubbles,issues};
  }
  renderPulse(){
    if(!this.pulse)return;
    for(const step of teamCanvasPulse(this.inputs,this.issues)){
      const item=this.pulse.querySelector(`[data-stage="${step.id}"]`);if(!item)continue;
      item.dataset.state=step.state;
      const count=item.querySelector('[data-stage-count]');if(count)count.textContent=String(step.count);
    }
  }
  render(){
    if(this.root.hidden)return;
    this.syncCurrentRunButton();
    this.renderPulse();
    if(this.view==='board'){this.renderBoard();return;}
    this.nodes.replaceChildren();this.wires.replaceChildren();
    const {bubbles,issues}=this.buildGroups();
    const pending=bubbles.filter(({input})=>input.associationStatus==='pending').length;
    const summary=[bubbles.length+' '+this.t('条气泡'),issues.length+' '+this.t('个事项'),pending+' '+this.t('待关联')];
    this.summary.textContent=summary.join(' · ');
    const bubbleRecords=bubbles.map(record=>{
      const node=this.renderMessage(record);node.style.width='320px';this.nodes.append(node);return{...record,node};
    });
    const issueRecords=issues.map(record=>{
      const node=this.renderIssue(record.issue);node.style.width='360px';this.nodes.append(node);
      return{...record,node};
    });
    this.lastRecords={bubbles:bubbleRecords,issues:teamCanvasLinkedRecords(bubbleRecords,issueRecords)};this.layout(bubbleRecords,this.lastRecords.issues);
    this.renderWires(this.lastRecords);
    if(!this.userInteracted)requestAnimationFrame(()=>{if(!this.userInteracted)this.fitAll(false,true);});
  }
  renderBoard(){
    const scroll=this.boardRoot.scrollTop;
    this.boardRoot.replaceChildren();
    const stages=[['open','待开始'],['in_progress','处理中'],['waiting','等待处理'],['resolved','已解决'],['closed','已关闭']];
    const columns=new Map(stages.map(([id,label])=>[id,{label,items:[]}]));
    const current=this.issues.filter(issue=>!issue.historical),historical=this.issues.filter(issue=>issue.historical);
    for(const issue of current){const stage=columns.has(issue.status)?issue.status:'waiting';columns.get(stage).items.push(issue);}
    this.boardRoot.append(this.node('p',this.issues.length+' '+this.t('个事项'),'muted team-issue-board-summary'));
    const grid=this.node('div',undefined,'team-issue-board-grid');
    for(const [id,column] of columns){
      const section=this.node('section',undefined,'team-issue-board-column');section.dataset.stage=id;
      section.append(this.node('h3',this.t(column.label)+' · '+column.items.length));
      if(!column.items.length)section.append(this.node('p',this.t('暂无事项'),'muted'));
      for(const issue of column.items){const card=this.renderIssue(issue);card.classList.add('team-issue-board-card');section.append(card);}
      grid.append(section);
    }
    this.boardRoot.append(grid);
    if(historical.length){
      const history=this.node('details',undefined,'team-issue-history');
      history.append(this.node('summary',this.t('历史记录')+' · '+historical.length));
      for(const issue of historical){const card=this.renderIssue(issue);card.classList.add('team-issue-board-card');history.append(card);}
      this.boardRoot.append(history);
    }
    this.boardRoot.scrollTop=scroll;
  }
  associationLabel(input,issueIDs){
    const runHint=teamCanvasInputRunID(input,issueIDs)?' · '+this.t('查看 Run'):'';
    if(input.queueStatus==='waiting_input')return this.t('等待你处理')+runHint;
    if(input.associationStatus==='clarification')return this.t('需要澄清')+(issueIDs.length?' · '+issueIDs.length+' '+this.t('个事项'):runHint);
    if(issueIDs.length)return this.t('已关联')+' · '+issueIDs.length+' '+this.t('个事项');
    const labels={pending:'正在关联',clarification:'需要澄清',ignored:'无需建项',failed:'关联失败',unclassified:'历史输入未归类'};
    return this.t(labels[input.associationStatus]||'关系待同步')+runHint;
  }
  renderMessage(record){
    const {input,index,issueIDs}=record,id=input.inputId||input.id;
    const linkedRunID=teamCanvasInputRunID(input,issueIDs);
    const card=this.node('div',undefined,'team-canvas-node team-canvas-message');card.dataset.inputId=id;
    card.dataset.state=issueIDs.length?'linked':input.associationStatus||'pending';
    const button=this.button('', 'team-canvas-message-main');card.append(button);
    const head=this.node('div',undefined,'team-canvas-message-head');
    head.append(this.node('span',String(input.sequence||index).padStart(2,'0'),'team-canvas-message-index'));
    if(input.acceptedAt){
      const at=new Date(input.acceptedAt);
      if(Number.isFinite(at.getTime()))head.append(this.node('time',at.toLocaleTimeString(BridgeI18n.locale(),{hour:'2-digit',minute:'2-digit'}),'team-canvas-message-time'));
    }
    const relation=this.associationLabel(input,issueIDs);
    head.append(this.node('span',relation,'team-canvas-message-relation'));
    button.title=input.text||this.t('附件消息');
    button.append(head,this.node('p',input.text||this.t('附件消息'),'team-canvas-message-text'));
    if(input.attachments?.length){
      const attachments=this.node('div',undefined,'timeline-attachments');
      for(const item of input.attachments){
        if(!item.image||!item.sessionId||!item.id)continue;
        const source=BridgeConnection.url(sessionUrl(item.sessionId,'uploads/'+encodeURIComponent(item.id)+'/preview',this.current.host||'local'));
        const original=source+'&variant=original';
        const link=this.node('a');link.href=original;link.target='_blank';link.rel='noopener';
        link.dataset.imagePreview=original;link.dataset.imageName=item.name||this.t('图片附件');
        link.addEventListener('pointerdown',event=>event.stopPropagation());
        const image=this.node('img',undefined,'attachment-image');image.src=source;
        image.alt=item.name||this.t('图片附件');image.loading='lazy';image.decoding='async';
        image.onerror=()=>{link.replaceChildren(this.node('span',image.alt));};
        link.append(image);attachments.append(link);
      }
      card.append(attachments);
    }
    if(input.associationReason)button.append(this.node('span',input.associationReason,'team-canvas-message-reason'));
    if(input.queueStatus==='waiting_input'&&input.waitingReason)button.append(this.node('span',input.waitingReason,'team-canvas-message-reason'));
    // 多个活跃 Run 等用户选归属：就地选择或取消；其余等用户回应的消息
    //（需要澄清、其它停靠）给回复入口，补充内容由主控归集。
    const choosing=input.queueStatus==='waiting_input'&&input.routeChoices?.length&&typeof renderTeamRouteChoices==='function';
    if(choosing){
      const choices=renderTeamRouteChoices(input,{retarget:runId=>this.inputAction(input,'retarget',{runId}),cancel:()=>this.inputAction(input,'cancel')});
      choices.addEventListener('pointerdown',event=>event.stopPropagation());
      card.append(choices);
    }else if(input.routeRevokeAvailable){
      const revoke=this.button(this.t('撤销路由决定'),'plain team-canvas-revoke-route',event=>{event.stopPropagation();this.inputAction(input,'revoke-route');});
      revoke.addEventListener('pointerdown',event=>event.stopPropagation());
      card.append(revoke);
      // 已固定归属但目标还没创建（例如追加目标的任务名额已满）：尚未派发，可直接取消。
      if(input.cancelAvailable){
        const drop=this.button(this.t('取消这条消息'),'plain team-canvas-cancel-input',event=>{event.stopPropagation();this.inputAction(input,'cancel');});
        drop.addEventListener('pointerdown',event=>event.stopPropagation());
        card.append(drop);
      }
      card.append(this.node('p',this.t('撤销后会按当前状态重新规划，已创建的 Run 不会被撤销。'),'team-canvas-message-reason'));
    }else if(input.associationStatus==='clarification'||input.queueStatus==='waiting_input'){
      const reply=this.button(this.t('回复'),'plain team-canvas-reply-input',event=>{
        event.stopPropagation();
        this.prefillComposer(this.t('关于消息')+' #'+String(input.sequence||index).padStart(2,'0')+this.t('的补充：'));
      });
      reply.addEventListener('pointerdown',event=>event.stopPropagation());
      card.append(reply);
      // 已在后续消息里澄清：原消息不再停在「需要澄清」。
      if(input.associationStatus==='clarification'){
        const resolved=this.button(this.t('标记已澄清'),'plain team-canvas-resolve-input',event=>{event.stopPropagation();this.inputAction(input,'resolve-clarification');});
        resolved.addEventListener('pointerdown',event=>event.stopPropagation());
        card.append(resolved);
      }
    }
    // 归类失败：重新交给主控归类（原先失败后只能删除或修改原文）。
    if(input.associationStatus==='failed'&&!choosing){
      const retry=this.button(this.t('重新归类'),'plain team-canvas-retry-input',event=>{event.stopPropagation();this.inputAction(input,'retry-classification');});
      retry.addEventListener('pointerdown',event=>event.stopPropagation());
      card.append(retry);
    }
    button.setAttribute('aria-label','#'+index+' · '+(input.text||this.t('附件消息'))+' · '+relation);
    card.addEventListener('click',event=>{
      if(event.target.closest('[data-image-preview]'))return;
      if(Date.now()<(this.suppressClickUntil||0))return;
      if(issueIDs.length){for(const issueID of issueIDs)this.focusItem(issueID);}
      else if(linkedRunID&&this.openRun)this.openRun(this.current.id,linkedRunID);
    });
    if(!issueIDs.length&&!choosing&&!input.routeRevokeAvailable&&!input.deleteBlocked){
      const remove=this.button(this.t('删除消息'),'plain team-canvas-delete-input',event=>{event.stopPropagation();this.deleteInput(input,remove);});
      remove.setAttribute('aria-label',this.t('删除消息')+' #'+String(input.sequence||index).padStart(2,'0'));
      remove.addEventListener('pointerdown',event=>event.stopPropagation());
      card.append(remove);
    }
    this.bindNodeDrag(card,()=>({key:'m:'+id,record}));
    return card;
  }
  // 输入队列操作（选择归属、取消）：成功后刷新画布，失败显示在画布错误区。
  async inputAction(input,action,extra){
    const team=this.current;if(!team)return;
    try{
      await this.request('/api/teams/'+encodeURIComponent(team.id)+'/inputs/'+encodeURIComponent(input.inputId||input.id)+'/'+action,
        {method:'POST',body:{id:teamUUID(),version:input.version,...extra}});
      if(this.current?.id===team.id)await this.refresh(true);
    }catch(error){if(this.current?.id===team.id)this.error.textContent=error.message;}
  }
  async deleteInput(input,button){
    const team=this.current;if(!team||button.disabled)return;
    if(!window.confirm(this.t('删除这条消息？Run 执行记录保留。')+'\n'+(input.text||this.t('附件消息'))))return;
    button.disabled=true;
    try{
      const path='/api/teams/'+encodeURIComponent(team.id)+'/inputs/'+encodeURIComponent(input.inputId||input.id);
      let version=input.version;
      // 仍在排队或尚未确定归属的停靠消息不能直接删除：先取消（尚未派发），再删除。
      if(input.queueStatus==='queued'||input.queueStatus==='waiting_input'&&!input.routeStatus){
        const cancelled=await this.request(path+'/cancel',{method:'POST',body:{id:teamUUID(),version}});
        version=cancelled?.version??version;
      }
      await this.request(path,{method:'DELETE',body:{version}});
      if(this.current?.id!==team.id)return;
      this.notify?.(this.t('消息已删除'));await this.refresh(true);
    }catch(error){if(this.current?.id===team.id)this.error.textContent=error.message||this.t('删除消息失败');}
    finally{button.disabled=false;}
  }
  renderIssue(issue){
    const button=this.button('', 'team-canvas-node team-canvas-issue');button.dataset.issueId=issue.id;button.dataset.status=issue.status;button.dataset.tone=teamCanvasIssueTone(issue);
    const head=this.node('div',undefined,'team-canvas-issue-head');
    head.append(this.node('span',this.t(issue.scheduled?'定时事项':'事项')+' · '+this.shortID(issue.id),'team-canvas-issue-id'));
    head.append(this.node('span',this.statusLabel(issue),'team-canvas-status'));button.append(head);
    button.append(this.node('strong',issue.title||this.t('团队事项'),'team-canvas-issue-title'));
    const progress=this.progress(issue);
    if(progress){
      const progressBox=this.node('div',undefined,'team-canvas-progress');
      const progressHead=this.node('div',undefined,'team-canvas-progress-head');
      progressHead.append(this.node('strong',this.t('Agent 任务')+' '+progress.completed+'/'+progress.total+' '+this.t('正常结束')));
      progressHead.append(this.node('span',progress.percent+'%'));
      const track=this.node('div',undefined,'team-canvas-progress-track'),fill=this.node('span',undefined,'team-canvas-progress-fill');fill.style.width=progress.percent+'%';track.append(fill);progressBox.append(progressHead,track);button.append(progressBox);
    }else button.append(this.node('p',this.t('进度待同步'),'team-canvas-issue-muted'));
    const owner=teamCanvasOwnerLine(issue,value=>this.t(value),kind=>typeof BridgeI18n!=='undefined'?BridgeI18n.agentLabel(kind):kind);
    const meta=this.node('div',undefined,'team-canvas-issue-meta');
    if(owner)meta.append(this.node('span',owner,'team-canvas-owner'));
    if(issue.lastUpdate?.summary)meta.append(this.node('span',this.t('最近回音')+' · '+this.echo(issue.lastUpdate),'team-canvas-recent-update'));
    if(issue.nextAction?.label)meta.append(this.node('span',this.t('下一步')+' · '+this.t(issue.nextAction.label),'team-canvas-next-action'));
    button.append(meta,this.node('span',this.t('查看事项详情')+' ↗','team-canvas-open-hint'));
    button.setAttribute('aria-label',this.shortID(issue.id)+' '+(issue.title||'')+' · '+this.statusLabel(issue)+' · '+this.t('查看事项详情'));
    button.addEventListener('click',()=>{if(Date.now()>=(this.suppressClickUntil||0))this.openDetail(issue,button);});
    if(this.view!=='board')this.bindNodeDrag(button,()=>({key:'i:'+issue.id,issue}));
    return button;
  }
  layout(bubbleRecords,issueRecords){
    const mobile=window.matchMedia('(max-width:720px)').matches;
    if(this.mobileLayout!==undefined&&this.mobileLayout!==mobile)this.positions.clear();
    const plan=teamCanvasLayout(bubbleRecords,issueRecords,{width:(this.stage||this.viewport).clientWidth||940,mobile});
    let {width,height}=plan;
    for(const {record,key,grid,busX,...position} of plan.positions){
      const node=record.node;let {x,y}=position;
      const override=this.positions.get(key);if(override){x=override.x;y=override.y;}
      node.style.left=x+'px';node.style.top=y+'px';node._canvasPosition={x,y,key};
      node._canvasGrid=grid;node._canvasBusX=busX;
      const padding=mobile?16:24;
      width=Math.max(width,x+node.offsetWidth+padding);height=Math.max(height,y+node.offsetHeight+padding);
    }
    this.world.style.width=width+'px';this.world.style.height=height+'px';
    this.wires.setAttribute('viewBox',`0 0 ${width} ${height}`);this.wires.setAttribute('width',width);this.wires.setAttribute('height',height);
    this.canvasWidth=width;this.canvasHeight=height;this.mobileLayout=mobile;
  }
  renderWires(records){
    this.wires.replaceChildren();
    const defs=document.createElementNS('http://www.w3.org/2000/svg','defs'),marker=document.createElementNS('http://www.w3.org/2000/svg','marker');
    marker.setAttribute('id','team-canvas-arrow');marker.setAttribute('viewBox','0 0 10 10');marker.setAttribute('refX','9');marker.setAttribute('refY','5');marker.setAttribute('markerWidth','6');marker.setAttribute('markerHeight','6');marker.setAttribute('orient','auto-start-reverse');
    const arrow=document.createElementNS('http://www.w3.org/2000/svg','path');arrow.setAttribute('d','M 0 0 L 10 5 L 0 10 z');arrow.setAttribute('class','team-canvas-arrow');marker.append(arrow);defs.append(marker);this.wires.append(defs);
    for(const record of records.issues||[]){
      for(const bubble of record.bubbles){
        const source=bubble.node,target=record.node,path=document.createElementNS('http://www.w3.org/2000/svg','path');
        let d;
        if(this.mobileLayout){const sx=parseFloat(source.style.left)+source.offsetWidth/2,sy=parseFloat(source.style.top)+source.offsetHeight,tx=parseFloat(target.style.left)+target.offsetWidth/2,ty=parseFloat(target.style.top),mid=(sy+ty)/2;d=`M ${sx} ${sy} C ${sx} ${mid}, ${tx} ${mid}, ${tx} ${ty}`;}
        else if(target._canvasGrid){
          // 多列卡片从行间通道接入顶部，避免连线穿过前一列卡片。
          const sx=parseFloat(source.style.left)+source.offsetWidth,sy=parseFloat(source.style.top)+source.offsetHeight/2;
          const tx=parseFloat(target.style.left)+target.offsetWidth/2,ty=parseFloat(target.style.top),bus=target._canvasBusX,lane=ty-12;
          d=`M ${sx} ${sy} C ${bus} ${sy}, ${bus} ${lane}, ${bus} ${lane} L ${tx-6} ${lane} Q ${tx} ${lane}, ${tx} ${lane+6} L ${tx} ${ty}`;
        }
        else{const sx=parseFloat(source.style.left)+source.offsetWidth,sy=parseFloat(source.style.top)+source.offsetHeight/2,tx=parseFloat(target.style.left),ty=parseFloat(target.style.top)+target.offsetHeight/2,mid=(sx+tx)/2;d=`M ${sx} ${sy} C ${mid} ${sy}, ${mid} ${ty}, ${tx} ${ty}`;}
        path.setAttribute('d',d);path.setAttribute('class','team-canvas-wire');path.setAttribute('marker-end','url(#team-canvas-arrow)');path.dataset.target=record.issue.id;this.wires.append(path);
      }
    }
    this.applyFocus();
  }
  shortID(id){return String(id||'').replace(/-/g,'').slice(0,8).toUpperCase();}
  activeRuns(issue){
    return [...new Map((issue.runs||[]).filter(run=>run.id&&!TEAM_TERMINAL_RUN_STATUSES.has(run.status)).map(run=>[run.id,run])).values()];
  }
  applyFocus(){
    const id=this.focusedIssueID;
    this.nodes.querySelectorAll('.team-canvas-related').forEach(item=>item.classList.remove('team-canvas-related'));
    this.wires.querySelectorAll('[data-target]').forEach(path=>path.classList.toggle('team-canvas-related',!!id&&path.dataset.target===id));
    if(!id)return;
    this.nodes.querySelector(`[data-issue-id="${CSS.escape(id)}"]`)?.classList.add('team-canvas-related');
    const linkedIDs=new Set((this.lastRecords?.issues||[]).find(row=>row.issue.id===id)?.bubbles.map(row=>row.input.inputId||row.input.id)||[]);
    for(const inputID of linkedIDs)this.nodes.querySelector(`[data-input-id="${CSS.escape(inputID)}"]`)?.classList.add('team-canvas-related');
  }
  focusItem(id){
    const node=this.nodes.querySelector(`[data-issue-id="${CSS.escape(id)}"]`);if(!node)return;
    this.focusedIssueID=id;this.applyFocus();this.userInteracted=true;
    const related=[node,...((this.lastRecords?.issues||[]).find(row=>row.issue.id===id)?.bubbles||[]).map(row=>row.node)];
    const boxes=related.filter(item=>item?._canvasPosition).map(item=>({...item._canvasPosition,width:item.offsetWidth,height:item.offsetHeight}));
    if(!boxes.length)return;
    const left=Math.min(...boxes.map(box=>box.x)),top=Math.min(...boxes.map(box=>box.y));
    const width=Math.max(...boxes.map(box=>box.x+box.width))-left,height=Math.max(...boxes.map(box=>box.y+box.height))-top;
    const rect=this.viewportRect?this.viewportRect():this.viewport.getBoundingClientRect();
    // 宽屏 stage 已扣除停靠详情；覆盖式详情仍需在剩余画布中定位。
    const docked=this.stage&&window.matchMedia('(min-width:1400px)').matches;
    const detailWidth=!this.mobileLayout&&!this.detail.hidden&&!docked?this.detail.offsetWidth:0;
    const fit=teamCanvasFitTransform(rect.width-detailWidth,rect.height,width,height);
    if(fit){this.transform={scale:fit.scale,x:fit.x-left*fit.scale,y:fit.y-top*fit.scale};this.applyTransform();}
  }
  focusMessage(id){
    const node=this.nodes.querySelector(`[data-input-id="${CSS.escape(id)}"]`),p=node?._canvasPosition;
    if(!p)return;
    const rect=this.viewportRect?this.viewportRect():this.viewport.getBoundingClientRect();
    this.transform.scale=Math.max(this.transform.scale,Math.min(.72,(rect.width-48)/this.canvasWidth));
    this.transform.x=rect.width/2-(p.x+node.offsetWidth/2)*this.transform.scale;
    this.transform.y=rect.height/2-(p.y+node.offsetHeight/2)*this.transform.scale;
    this.userInteracted=true;
    this.applyTransform();
  }
  openDetail(issue,trigger,selection=null){
    // 选中事项即在输入框挂上引用（team-chat.js setTeamIssueReference）。
    if(typeof setTeamIssueReference==='function'&&!issue.scheduled)setTeamIssueReference(this.current?.id,issue);
    const run=(issue.runs||[])[0]||null;
    this.openLiveDetail({issue,run,trigger,selection});
    const requestToken=this.detailRequestToken,teamID=this.current?.id;
    if(!teamID)return;
    this.request('/api/teams/'+encodeURIComponent(teamID)+'/issues/'+encodeURIComponent(issue.id)).then(detail=>{
      if(this.detailRequestToken!==requestToken||this.detailIssue?.id!==issue.id)return;
      this.detailIssue=detail;this.detailRun=(detail.runs||[])[0]||null;this.renderDetail(detail,true);
    }).catch(error=>{
      if(this.detailRequestToken!==requestToken||this.detailIssue?.id!==issue.id)return;
      const body=document.getElementById('team-canvas-detail-body');
      body.append(this.detailSection('交付证据',[this.t('读取事项详情失败')+' · '+String(error.message||error)]));
    });
  }
  renderDetail(issue,preserveScroll=false){
    const focus=this.livePanel?.captureFocus();
    document.getElementById('team-canvas-detail-id').textContent=(issue.scheduled?this.t('定时事项'):'Issue')+' · '+this.shortID(issue.id);
    document.getElementById('team-canvas-detail-title').textContent=issue.title||this.t('团队事项');
    document.getElementById('team-canvas-detail-status').textContent=this.statusLabel(issue);
    const body=document.getElementById('team-canvas-detail-body'),scrollTop=preserveScroll?body.scrollTop:0;body.replaceChildren();
    document.getElementById('team-canvas-delete-issue').hidden=!!issue.scheduled;
    if(!this.detailRun)body.append(this.detailSection('当前着落',[
      teamCanvasOwnerLine(issue,value=>this.t(value),kind=>typeof BridgeI18n!=='undefined'?BridgeI18n.agentLabel(kind):kind),
      this.progress(issue)?this.t('Agent 任务')+' '+this.progress(issue).completed+'/'+this.progress(issue).total+' '+this.t('正常结束'):this.t('进度待同步'),
      issue.nextAction?.label?this.t('下一步')+' · '+this.t(issue.nextAction.label):'',
    ].filter(Boolean)));
    if(this.detailRun){this.syncLivePanel(issue);if(this.livePanel)body.append(this.liveRoot);}else this.livePanel?.close();
    this.livePanel?.restoreFocus(focus);
    const teamID=this.current.id,issueID=issue.id;
    const runPath=runID=>'/api/teams/'+encodeURIComponent(teamID)+'/runs/'+encodeURIComponent(runID);
    if(issue.pendingQuestions?.length&&issue.questionRunId&&typeof renderTeamQuestionCard==='function'){
      // 等你处理的成员请求：就地回答，不必跳 Run 页。
      const section=this.node('section',undefined,'team-canvas-detail-section team-canvas-questions');
      section.append(this.node('h3',this.t('需要你确认')));
      for(const question of issue.pendingQuestions){
        const state=this.questionState(question);
        section.append(renderTeamQuestionCard(question,{state,rerender:()=>this.renderDetail(this.detailIssue||issue,true),
          openSession:question.sessionId&&this.openSession?()=>{
            this.closeDetail();this.openSession(question.sessionId,{teamId:teamID,runId:issue.questionRunId,taskId:question.taskId});
          }:undefined,
          decide:async response=>{
            if(state.busy)return;
            state.busy=true;state.error='';this.renderDetail(this.detailIssue||issue,true);
            try{await this.request(runPath(issue.questionRunId)+'/decision',{method:'POST',body:teamDecisionBody(question,response)});}
            catch(error){state.error=error.message;}
            state.busy=false;await this.reloadDetailIssue(teamID,issueID);
          }}));
      }
      body.append(section);
    }
    if(issue.outcome&&issue.reviewRunId&&typeof renderTeamGoalReview==='function'){
      body.append(renderTeamGoalReview(issue.outcome,{runVersion:issue.reviewRunVersion,
        submit:payload=>this.request(runPath(issue.reviewRunId)+'/goal-review',{method:'POST',body:payload}),
        updated:()=>this.reloadDetailIssue(teamID,issueID),
        feedback:()=>this.askIssueFeedback(issue)}));
    }
    body.append(this.detailSection('最近回音',[
      issue.lastUpdate?.summary?this.echo(issue.lastUpdate):this.t('暂无最近回音'),
      issue.lastUpdate?.at?new Date(issue.lastUpdate.at).toLocaleString(BridgeI18n.locale()):'',
    ].filter(Boolean)));
    const sources=(this.lastRecords?.issues||[]).find(row=>row.issue.id===issue.id)?.bubbles||[];
    if(sources.length){
      const section=this.detailSection('关联原话',[]);
      for(const {input,index} of sources){
        const label='#'+String(input.sequence||index).padStart(2,'0')+' · '+(input.text||this.t('附件消息'));
        section.append(this.button(label,'plain team-canvas-source',()=>{
          this.closeDetail();if(this.view==='board')this.setView('canvas');this.focusMessage(input.inputId||input.id);
        }));
      }
      body.append(section);
    }
    const history=this.node('details',undefined,'team-issue-run-history');
    history.append(this.node('summary',this.t('执行历史')+' · '+(issue.runs||[]).length));
    const runs=(issue.runs||[]).map(run=>{
      const sections=[];
      const progress=this.progress(run),parts=[this.statusLabel(run)];
      if(progress)parts.push(this.t('Agent 任务')+' '+progress.completed+'/'+progress.total+' '+this.t('正常结束'));
      const owner=teamCanvasOwnerLine(run,value=>this.t(value),kind=>typeof BridgeI18n!=='undefined'?BridgeI18n.agentLabel(kind):kind);if(owner)parts.push(owner);
      if(run.nextAction?.label)parts.push(this.t('下一步')+' · '+this.t(run.nextAction.label));
      if(run.lastUpdate?.summary)parts.push(this.t('最近回音')+' · '+this.echo(run.lastUpdate));
      sections.push(this.detailSection('Run · '+this.shortID(run.id),parts));
      if(this.openRun){const teamID=this.current.id;sections[0].append(this.button(this.t('打开 Run 详情'),'plain',()=>this.openRun(teamID,run.id)));}
      const evidence=teamCanvasDeliveryRows(run,value=>this.t(value));
      const result=run.delivery?.resultSummary||{};
      sections.push(this.detailSection('交付证据',evidence.length?evidence:[this.t(result.truncated?'内容已截断':'暂无可展示的执行结果')]));
      return sections;
    });
    for(const sections of runs)history.append(...sections);
    if(runs.length)body.append(history);
    if(!runs.length)body.append(this.detailSection('交付证据',[this.t('暂无可展示的执行结果')]));
    body.scrollTop=scrollTop;
    const openRunButton=document.getElementById('team-canvas-open-run');
    openRunButton.disabled=!this.detailRun;
    openRunButton.textContent=this.detailRun?this.t('打开 Run 详情'):this.t('暂无关联 Run');
    if(!this.deletingIssue)document.getElementById('team-canvas-delete-issue').textContent=this.t(this.activeRuns(issue).length?'取消 Run 并删除':'删除事项与对话');
  }
  async deleteIssue(){
    const issue=this.detailIssue,team=this.current;
    if(!issue||issue.scheduled||!team||this.deletingIssue)return;
    const button=document.getElementById('team-canvas-delete-issue'),errorBox=document.getElementById('team-canvas-detail-error');
    const path='/api/teams/'+encodeURIComponent(team.id)+'/issues/'+encodeURIComponent(issue.id);
    this.deletingIssue=true;button.disabled=true;button.textContent=this.t('正在读取…');errorBox.textContent='';
    let cancelled=0;
    try{
      // 确认前重读关联，不能按打开详情时的旧状态静默取消新增 Run。
      const latest=await this.request(path);
      if(this.current?.id!==team.id||this.detailIssue?.id!==issue.id)return;
      const runs=this.activeRuns(latest);
      const runIDs=new Set(runs.map(run=>run.id));
      const sharedRun=(this.issues||[]).some(other=>other.id!==issue.id&&(other.runs||[]).some(run=>runIDs.has(run.id)));
      if(sharedRun)throw Error(this.t('此事项与其他事项共享运行中的 Run，请等待执行结束后再删除，避免中断其他事项。'));
      const prompt=this.t(runs.length
        ?'将先取消以下未结束的 Run，再删除此事项及独占对话。共享对话保留，但这些 Run 关联的其他事项也会停止执行；已有文件改动不会回退，执行记录保留。确认取消并删除？'
        :'删除此事项及只关联此事项的对话？共享对话及其余关联保留；Run 执行记录保留。确认删除？');
      const runLines=runs.map(run=>'Run '+this.shortID(run.id)+' · '+this.statusLabel(run)+' · '+(run.goal||run.id));
      if(!window.confirm([prompt,latest.title||issue.title||this.t('团队事项'),...runLines].join('\n')))return;
      button.textContent=this.t(runs.length?'正在取消并删除…':'正在删除…');
      for(const run of runs){
        const runPath='/api/teams/'+encodeURIComponent(team.id)+'/runs/'+encodeURIComponent(run.id);
        try{await this.request(runPath+'/cancel',{method:'POST',body:{}});cancelled++;}
        catch(error){
          if(error.status!==409)throw error;
          const current=await this.request(runPath);
          if(this.activeRuns({runs:[current]}).length)throw error;
        }
      }
      await this.request(path,{method:'DELETE',body:{}});
      if(typeof clearTeamIssueReference==='function')clearTeamIssueReference(team.id,issue.id);
      if(this.current?.id!==team.id)return;
      if(this.detailIssue?.id===issue.id)this.closeDetail();
      this.notify?.(this.t('事项及关联对话已删除'));
      await this.refresh(true);
    }catch(error){
      const message=(cancelled?this.t('关联 Run 已取消，但事项尚未删除：'):'')+this.t(error.message||'删除事项失败');
      if(this.current?.id===team.id&&this.detailIssue?.id===issue.id)errorBox.textContent=message;
      else this.notify?.(message);
    }finally{
      this.deletingIssue=false;button.disabled=false;
      button.textContent=this.t(this.detailIssue&&this.activeRuns(this.detailIssue).length?'取消 Run 并删除':'删除事项与对话');
    }
  }
  // 最近回音按模板本地化（team.js teamLastUpdateText）；单独加载画布时退回整句翻译。
  echo(update){return typeof teamLastUpdateText==='function'?teamLastUpdateText(update):this.t(update?.summary||'');}
  detailSection(title,rows){
    const section=this.node('section',undefined,'team-canvas-detail-section');section.append(this.node('h3',this.t(title)));
    for(const row of rows)section.append(this.node('p',row));return section;
  }
  // 成员请求卡的本地态（busy/error/draft），按 questionId 保留，详情重绘不丢草稿。
  questionState(question){
    this.questionStates=this.questionStates||new Map();
    const key=String(question.questionId||'');
    if(!this.questionStates.has(key))this.questionStates.set(key,{busy:false,error:'',draft:''});
    return this.questionStates.get(key);
  }
  // 事项详情内的操作（确认结果、回答请求）完成后补读事项与画布。
  async reloadDetailIssue(teamID,issueID){
    if(this.current?.id!==teamID||this.detailIssue?.id!==issueID)return;
    try{const fresh=await this.request('/api/teams/'+encodeURIComponent(teamID)+'/issues/'+encodeURIComponent(issueID));
      if(this.current?.id!==teamID||this.detailIssue?.id!==issueID)return;
      this.detailIssue=fresh;this.renderDetail(fresh,true);await this.refresh(true);
    }catch(error){document.getElementById('team-canvas-detail-error').textContent=error.message;}
  }
  // 「还有问题」：关闭详情并把团队聊天输入框预填事项标题，补充需求由主控归集到原事项。
  askIssueFeedback(issue){
    this.closeDetail();
    this.prefillComposer(this.t('关于事项')+'「'+(issue.title||this.shortID(issue.id))+'」'+this.t('还有问题：'));
  }
  // 把团队聊天输入框预填前缀并聚焦（保留用户已输入的内容）。
  prefillComposer(prefix){
    const input=document.getElementById('message');if(!input)return;
    if(!input.value.startsWith(prefix))input.value=prefix+input.value;
    input.dispatchEvent(new Event('input',{bubbles:true}));
    input.focus();input.setSelectionRange(input.value.length,input.value.length);
  }
  closeDetail(){
    if(!this.detail)return;
    this.detailRequestToken=null;this.restoreDetail=null;this.livePanel?.close();
    this.detail.classList.remove('open');this.detail.hidden=true;this.detailIssue=null;this.detailRun=null;this.detailMode=null;this.detail.setAttribute('aria-modal','false');
    this.syncDetailLayout();
    this.detailTrigger?.focus?.({preventScroll:true});this.detailTrigger=null;
    if(this.focusedIssueID)this.focusItem(this.focusedIssueID);
  }
  fitAll(userInitiated=true,readable=false){
    const rect=this.viewportRect?this.viewportRect():this.viewport.getBoundingClientRect();if(!rect.width||!rect.height||!this.canvasWidth||!this.canvasHeight)return;
    const fit=teamCanvasFitTransform(rect.width,rect.height,this.canvasWidth,this.canvasHeight,readable?.9:1);
    if(!fit)return;
    if(readable){
      fit.scale=Math.min(1,rect.width/this.canvasWidth);
      fit.x=(rect.width-this.canvasWidth*fit.scale)/2;
      fit.y=0;
    }
    this.transform=fit;
    if(userInitiated)this.userInteracted=true;
    this.applyTransform();
  }
  zoomAt(scale,clientX,clientY){
    const rect=this.viewportRect(),x=clientX===undefined?rect.width/2:clientX-rect.left,y=clientY===undefined?rect.height/2:clientY-rect.top;
    const pointX=(x-this.transform.x)/this.transform.scale,pointY=(y-this.transform.y)/this.transform.scale;
    this.transform.scale=Math.max(.08,Math.min(1.6,scale));
    this.userInteracted=true;
    this.transform.x=x-pointX*this.transform.scale;this.transform.y=y-pointY*this.transform.scale;this.applyTransform();
  }
  applyTransform(){
    const {x,y,scale}=this.transform;this.world.style.transform=`translate(${x}px,${y}px) scale(${scale})`;
    this.zoomLabel.textContent=Math.round(scale*100)+'%';
  }
  startPan(event){
    if(event.button!==0||event.target.closest('.team-canvas-node,.team-canvas-detail,.team-canvas-toolbar,.team-canvas-foot'))return;
    this.drag={type:'pan',pointerId:event.pointerId,startX:event.clientX,startY:event.clientY,x:this.transform.x,y:this.transform.y,moved:false};
    this.viewport.setPointerCapture(event.pointerId);this.viewport.classList.add('dragging');
  }
  resetTouch(){
    for(const id of this.touchPoints?.keys()||[])if(this.viewport.hasPointerCapture?.(id))this.viewport.releasePointerCapture(id);
    this.touchPoints?.clear();this.pinch=null;this.touchPinched=false;this.drag=null;this.viewport.classList?.remove('dragging');
  }
  startTouch(event){
    if(event.pointerType!=='touch'||event.target.closest('.team-canvas-detail'))return;
    this.touchPoints.set(event.pointerId,{x:event.clientX,y:event.clientY});
    if(this.touchPoints.size<2)return;
    if(!this.pinch)this.beginPinch();
    // 从卡片拖拽接管到画布，避免另一根手指移动卡片或触发点击。
    this.drag=null;this.touchPinched=true;this.viewport.classList.remove('dragging');this.userInteracted=true;
    for(const id of this.touchPoints.keys())this.viewport.setPointerCapture(id);
    this.suppressClickUntil=Date.now()+350;event.preventDefault();event.stopPropagation();
  }
  beginPinch(){
    const [a,b]=[...this.touchPoints.values()],rect=this.viewport.getBoundingClientRect();
    const x=(a.x+b.x)/2-rect.left,y=(a.y+b.y)/2-rect.top;
    this.pinch={distance:Math.max(1,Math.hypot(a.x-b.x,a.y-b.y)),scale:this.transform.scale,
      worldX:(x-this.transform.x)/this.transform.scale,worldY:(y-this.transform.y)/this.transform.scale};
  }
  moveTouch(event){
    if(!this.touchPoints.has(event.pointerId))return;
    this.touchPoints.set(event.pointerId,{x:event.clientX,y:event.clientY});
    if(!this.pinch)return;
    const [a,b]=[...this.touchPoints.values()],rect=this.viewport.getBoundingClientRect(),pinch=this.pinch;
    const scale=Math.max(.08,Math.min(1.6,pinch.scale*Math.hypot(a.x-b.x,a.y-b.y)/pinch.distance));
    this.transform={scale,x:(a.x+b.x)/2-rect.left-pinch.worldX*scale,y:(a.y+b.y)/2-rect.top-pinch.worldY*scale};
    this.applyTransform();this.suppressClickUntil=Date.now()+350;event.preventDefault();event.stopPropagation();
  }
  endTouch(event){
    if(!this.touchPoints.delete(event.pointerId))return;
    if(this.viewport.hasPointerCapture(event.pointerId))this.viewport.releasePointerCapture(event.pointerId);
    if(!this.touchPinched)return;
    this.suppressClickUntil=Date.now()+350;
    if(this.touchPoints.size>=2)this.beginPinch();else this.pinch=null;
    if(!this.touchPoints.size)this.touchPinched=false;
    event.stopPropagation();
  }
  bindNodeDrag(node,getData){
    node.addEventListener('pointerdown',event=>{
      if(event.button!==0)return;event.stopPropagation();const data=getData();
      this.drag={type:'node',pointerId:event.pointerId,startX:event.clientX,startY:event.clientY,position:node._canvasPosition||{x:parseFloat(node.style.left)||0,y:parseFloat(node.style.top)||0,key:data.key},node,data,moved:false};
      node.setPointerCapture(event.pointerId);
    });
    node.addEventListener('pointermove',event=>this.movePointer(event));
    node.addEventListener('pointerup',event=>this.endPointer(event));
    node.addEventListener('pointercancel',event=>this.endPointer(event));
  }
  movePointer(event){
    const drag=this.drag;if(!drag||drag.pointerId!==event.pointerId)return;
    const dx=event.clientX-drag.startX,dy=event.clientY-drag.startY;
    if(Math.abs(dx)+Math.abs(dy)>4)drag.moved=true;
    if(!drag.moved)return;
    if(drag.type==='pan'){this.transform.x=drag.x+dx;this.transform.y=drag.y+dy;this.applyTransform();}
    else{
      const x=drag.position.x+dx/this.transform.scale,y=drag.position.y+dy/this.transform.scale;
      drag.node.style.left=x+'px';drag.node.style.top=y+'px';drag.node._canvasPosition={x,y,key:drag.position.key};this.positions.set(drag.position.key,{x,y});this.renderWires(this.lastRecords||[]);
    }
    this.userInteracted=true;
    event.preventDefault();
  }
  endPointer(event){
    if(!this.drag||this.drag.pointerId!==event.pointerId)return;
    if(this.drag.moved)this.suppressClickUntil=Date.now()+240;
    if(this.drag.type==='pan')this.viewport.classList.remove('dragging');
    this.drag=null;
  }
}

if(typeof module!=='undefined'&&module.exports)module.exports={TeamCanvasController,teamCanvasAssociations,teamCanvasLinkedRecords,teamCanvasInputRunID,teamCanvasFitTransform,teamCanvasIssueTone,teamCanvasPulse,teamCanvasGroups,teamCanvasLayout,teamCanvasOwnerLine,teamCanvasDeliveryRows};
