'use strict';
// 导航状态测试的假网关：只在 Node 侧应答 /api/*，数据形状对齐真实网关
// （Run 目标结果照 EvaluateGoal 对真实账本的投影：pending_confirmation、
// canConfirm、单条 original 条件）。每个用例新建一份，互不串扰。
// rows 替换时间线行；details 按 row key 给出「读取完整正文」返回的全文，
// 用于带 truncated 预览的行。
const HOUR=3600e3;

// taskOutput 按请求地址返回后台任务的一段输出。
function createGateway({rows,details,taskOutput}={}){
  const now=Date.now(),iso=offset=>new Date(now-offset).toISOString();
  const projects=[
    {key:'local|web',name:'web',cwd:'/projects/web',host:'local'},
    {key:'local|ops',name:'ops',cwd:'/projects/ops',host:'local'},
  ];
  const session=(id,title,project,agent,ageMinutes)=>({id,host:'local',hostLabel:'此电脑',title,cwd:project.cwd,
    projectName:project.name,projectKey:project.key,agent,recency:now-ageMinutes*60e3});
  const sessions=[
    session('chat-web','网页导航改版',projects[0],'claude',5),
    session('lead-web','团队：网页',projects[0],'codex',10),
    session('chat-ops','巡检记录',projects[1],'kimi',20),
    session('lead-ops','团队：运维',projects[1],'codex',30),
    session('member-web','成员：评审',projects[0],'claude',40),
  ];
  const team=(id,name,project,lead)=>({id,name,project:project.key,projectCwd:project.cwd,defaultForProject:true,
    leadId:'lead',leadSessionId:lead,version:1,
    members:[{id:'lead',agentKind:'codex',role:'lead',enabled:true,available:true},
      {id:'reviewer',agentKind:'claude',role:'member',enabled:true,available:true}],
    policy:{maxParallelTasks:2,maxProviderConcurrency:1,maxTaskRetries:1,maxRounds:4,maxTasksPerRun:20,autoDispatch:true}});
  const teams=[team('team-web','网页团队',projects[0],'lead-web'),team('team-ops','运维团队',projects[1],'lead-ops')];
  const outcome=(run,status,label,reason,canConfirm)=>({schemaVersion:1,executionStatus:run.status,
    scope:{id:'run',text:run.goal,hash:'scope-'+run.id},status,label,reason,canConfirm,evidenceHash:'ev-'+run.id,
    contract:{revision:1,deliverableKind:'result',criteria:[{id:'original',text:run.goal,state:'unknown'}],
      verify:{requirement:'auto',status:'not_configured'},review:{requirement:'auto',status:'not_configured'}},
    result:{text:'### 结果正文\n\n**'+run.goal+'**'}});
  const task=(id,status,extra={})=>({id,memberId:'reviewer',status,prompt:'任务 '+id,instructionsHead:'任务 '+id,...extra});
  // 成员结果是 Markdown：Run 页任务卡须渲染，不能显示 ###、**、表格竖线等源文。
  const RESULT_MARKDOWN='### 发布说明\n\n- **新增**：`导航`改版\n- 修复返回路径\n\n| 项 | 状态 |\n|---|---|\n| 导航 | 完成 |';
  const runs=[
    // 消息触发、仍在执行：画布当前 Run。
    {id:'run-active',teamId:'team-web',goal:'改版导航',status:'dispatching',round:1,version:3,createdAt:iso(1*HOUR),updatedAt:iso(0.1*HOUR),
      tasks:[task('t1','running',{executionThreadId:'th-1'})],threads:[{id:'th-1',memberId:'reviewer',agentKind:'claude',providerSessionId:'member-web'}]},
    // 网页上直接新建、已失败：不经消息。
    {id:'run-failed',teamId:'team-web',goal:'补齐测试',status:'failed',source:'manual',round:1,version:5,createdAt:iso(5*HOUR),updatedAt:iso(4*HOUR),
      stopReason:'任务 t1 执行失败',tasks:[task('t1','failed')],threads:[]},
    // 旧版本创建（无 source）、执行结束、结果待确认。
    {id:'run-review',teamId:'team-web',goal:'整理发布说明',status:'completed',round:1,version:7,createdAt:iso(8*HOUR),updatedAt:iso(7*HOUR),
      tasks:[task('t1','completed',{result:{result:RESULT_MARKDOWN,resultChars:RESULT_MARKDOWN.length}})],threads:[]},
  ];
  runs[1].goalOutcomes=[{...outcome(runs[1],'unassessed','尚未评估','本次执行未正常完成，已有结果保留；可在团队聊天发送补充需求继续，或关闭追踪。',false),stopReason:runs[1].stopReason}];
  runs[2].goalOutcomes=[outcome(runs[2],'pending_confirmation','结果待确认','本轮执行已结束，请查看最终结果并核对原始要求。',true)];
  for(const run of runs){
    const goal=run.goalOutcomes?.[0];
    run.outcome=goal?{status:goal.status,label:goal.label,closed:false}:undefined;
    run.taskCounts={[run.tasks[0].status]:1};
    run.nextAction=run.status==='dispatching'?{kind:'wait',label:'等待成员完成'}:{kind:'review',label:'查看结果并确认是否满足要求'};
  }
  const inputs={'team-web':[{inputId:'input-1',teamId:'team-web',sequence:1,revision:1,version:1,text:'改版导航',
    acceptedAt:iso(1*HOUR),associationStatus:'linked',runIds:['run-active']}],'team-ops':[]};
  const issues={'team-web':[{id:'issue-nav',teamId:'team-web',title:'改版导航',status:'in_progress',executionStatus:'dispatching',
    inputs:[{inputId:'input-1',revision:1}],runs:[{id:'run-active',status:'dispatching'}],taskCounts:{running:1},
    nextAction:{label:'等待成员完成'},updatedAt:iso(0.1*HOUR)}],'team-ops':[]};
  const summary=run=>{const {tasks,threads,goalOutcomes,...rest}=run;return rest;};
  const meta=id=>{const row=sessions.find(item=>item.id===id)||sessions[0];
    return {...row,connected:true,status:'idle',model:'gpt-test',provider:'openai',effort:'high',permissionMode:'ask',serviceTier:'default',
      collaborationMode:'default',historyComplete:true,readOnly:false,capabilities:[],agents:[],requests:[],submissions:[],
      usage:{used:1000,size:200000,stale:false}};};
  const page=id=>({epoch:'nav',sequence:1,rows:rows||[{key:'u1',role:'user',text:'你好 '+id,order:0,version:'0'},
    {key:'a1',role:'assistant',text:'收到 '+id,order:1,version:'1'}],hasMore:false,before:null,files:[],meta:meta(id)});
  const unknown=new Set();
  // 待跟进标记：键为 host|id，与网关账本一致；列表版本随标记前进。
  const followUps=new Set();let listRevision=1;
  const followUpList=()=>[...followUps].map(key=>{const at=key.indexOf('|');return {host:key.slice(0,at),id:key.slice(at+1),markedAt:now};});

  // url 仅供需要查询参数的动作使用（detail 的 key）；body 是写请求的 JSON。
  function handle(method,pathname,url,body){
    const json=(value,status=200)=>({status,body:value});
    if(pathname==='/api/auth')return json({authenticated:true,csrf:'nav',instanceId:'nav',passwordless:true,transport:'poll'});
    if(pathname==='/api/projects')return json({projects,codexCLISupported:true});
    if(pathname==='/api/sessions')return json({sessions,unavailableHosts:[],followUps:followUpList(),followUpSessions:[]});
    if(pathname==='/api/activity')return json({sessions:sessions.map(row=>({...row,status:'idle',connected:true,pending:false,pendingRequests:0})),pendingInbox:[],listRevision});
    if(pathname==='/api/teams')return json({teams});
    if(pathname==='/api/teams/workspaces')return json({workspaces:[]});
    let match=/^\/api\/teams\/([^/]+)(\/.*)?$/.exec(pathname);
    if(match){
      const teamRow=teams.find(row=>row.id===match[1]),rest=match[2]||'';
      if(!teamRow)return json({error:'团队不存在'},404);
      if(!rest)return json(teamRow);
      if(rest==='/runs')return json({runs:runs.filter(run=>run.teamId===teamRow.id).map(summary)});
      if(rest==='/inputs')return json({teamId:teamRow.id,inputs:inputs[teamRow.id]});
      if(rest==='/issues')return json({teamId:teamRow.id,issues:issues[teamRow.id]});
      if(rest==='/schedule')return json({error:'未配置'},404);
      const runMatch=/^\/runs\/([^/]+)(\/.*)?$/.exec(rest);
      if(runMatch){
        const run=runs.find(row=>row.id===runMatch[1]&&row.teamId===teamRow.id);
        if(!run)return json({error:'Run 不存在'},404);
        if(!runMatch[2])return json(run);
        if(runMatch[2]==='/graph'||runMatch[2]==='/stats')return json({},404);
      }
    }
    match=/^\/api\/sessions\/([^/]+)\/([a-z-]+)$/.exec(pathname);
    if(match){
      const [,id,action]=match;
      if(action==='timeline')return json(page(id));
      if(action==='changes')return json({epoch:'nav',sequence:1,rows:[],hasMore:false,before:null,files:[],meta:meta(id)});
      if(action==='task-output')return taskOutput?json(taskOutput(url)):json({error:'找不到这个后台任务的输出'},404);
      if(action==='detail'){
        const key=(url?.searchParams.get('key')||'').split('.').pop(),row=(rows||[]).find(item=>item.key===key);
        return json({offset:0,next:null,version:row?.version||'0',text:details?.[key]??row?.text??'',files:[]});
      }
      if(action==='catalog'||action==='skills')return json({currentModel:'gpt-test',models:[{id:'gpt-test',name:'GPT Test',efforts:['high'],defaultEffort:'high'}],skills:[],total:0,errors:[]});
      if(action==='notifications')return json({available:false,watching:false,notifyOnCompletion:false});
      if(action==='read')return json({ok:true});
      if(action==='follow-up'){
        const key=(url?.searchParams.get('host')||'local')+'|'+id;
        if(body.marked)followUps.add(key);else followUps.delete(key);
        return json({marked:body.marked,followUps:followUpList(),listRevision:++listRevision});
      }
    }
    unknown.add(method+' '+pathname);
    return json({});
  }
  return {handle,unknown,teams,runs,sessions,followUps};
}

module.exports={createGateway};
