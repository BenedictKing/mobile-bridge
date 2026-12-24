'use strict';
// 工作流卡片：阶段与 Agent 的进度、按需读取，以及行重绘后保留展开状态，用真实布局验证。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,settle}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');
const {workflowDuration,workflowTokens}=require('../web/workflow.js');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

test('用时与 tokens 的写法',()=>{
  assert.deepEqual([4000,61000,3600000,3902961].map(workflowDuration),['4 秒','1 分钟','1 小时','1 小时 5 分钟']);
  assert.deepEqual([0,950,195900,1915660].map(workflowTokens),['0 tokens','950 tokens','195.9k tokens','1.92M tokens']);
});

const minute=60000;
const tool=(key,order)=>({key,order,version:'1',role:'activity',kind:'toolCall',toolKind:'read',title:'Read',text:'/work/'+key+'.md',status:'completed',turnId:'t1'});
const workflowRow=(status,extra={})=>({key:'flow',order:3,version:status,role:'activity',kind:'toolCall',toolKind:'other',title:'Workflow',text:'起草并核对五份验收方案',status,output:'',turnId:'t1',
  backgroundTaskId:'w1',workflow:{name:'acceptance-plan-designs',description:'起草并核对五份验收方案',agents:3,done:1,startedAt:Date.now()-11*minute,...extra}});
const rows=status=>[{key:'u1',role:'user',text:'出五份方案',order:0,version:'1',turnId:'t1'},tool('a',1),tool('b',2),workflowRow(status),tool('c',4),tool('d',5),tool('e',6),
  {key:'answer',role:'assistant',text:'工作流已启动。',order:7,version:'1',turnId:'t1'}];
const progress=(status='running')=>{
  const now=Date.now(),running=status==='running';
  return {task:'w1',workflow:{status,now,startedAt:now-11*minute,tokens:195900,toolCalls:42,
    phases:[{title:'Design',detail:'每份方案由一个 Agent 起草'},{title:'Verify',detail:'逐份核对并指出缺口'}],
    agents:[
      {id:'a1',label:'plan:导航改版的验收方案与回归范围说明，名称很长时应当截断而不是撑宽页面',phase:'Design',type:'Explore',model:'claude-opus-5-6',state:'done',lastTool:'',startedAt:now-10*minute,activeAt:now-4*minute,durationMs:6*minute,tokens:91200,toolCalls:20},
      {id:'a2',label:'plan:附件上传',phase:'Design',type:'',model:'claude-opus-5-6',state:running?'running':'done',lastTool:'Read internal/uploads/uploads.go',startedAt:now-10*minute,activeAt:now-2*minute,durationMs:0,tokens:80000,toolCalls:15},
      {id:'a3',label:'plan:提醒通道',phase:'Design',type:'',model:'claude-opus-5-6',state:running?'running':'failed',lastTool:'$ go test ./internal/notify',startedAt:now-10*minute,activeAt:now-2000,durationMs:0,tokens:24700,toolCalls:7},
    ]}};
};

function gateway(status){
  const reads=[],state={status:status==='inProgress'?'running':'completed'};let stepReads=0;
  const taskOutput=url=>{
    const agent=url.searchParams.get('agent'),after=Number(url.searchParams.get('after'));
    reads.push((agent||'run')+(agent?':'+after:''));
    if(!agent)return progress(state.status);
    stepReads++;
    const first=after<0,text=first?'22:01:00 ▸ 核对上传目录\n  $ rg -n original internal/uploads\n  └ 完成\n':stepReads===2?'22:02:00 ▸ 补充命名规则\n':'';
    return {task:'w1',agent,text,offset:first?0:after,next:first?10:20,size:20,more:false,clipped:false,...(first?{prompt:'起草**附件上传**的验收方案。\n\n- 覆盖重名文件\n- 覆盖过期草稿'}:{}),
      ...(agent==='a1'?{result:JSON.stringify({title:'导航改版',items:['返回路径','深链']},null,2)}:state.status==='completed'?{result:'## 方案\n\n**已完成**，共 6 条。'}:{})};
  };
  return {reads,state,gateway:createGateway({rows:rows(status),taskOutput})};
}
const flow='#messages [data-key="flow"]';

for(const layout of ['desktop','compact']){
  test(`${layout} · 进行中的工作流展示阶段、Agent 进度与过程`,{skip},async()=>{
    const fake=gateway('inProgress');
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:fake.gateway});
    try{
      const card=page.locator(flow);
      await card.waitFor();await page.evaluate(()=>document.fonts.ready);await settle(page);
      const collapsed=await card.evaluate(node=>({title:node.querySelector('.subagent-title').textContent,status:node.querySelector('.subagent-status').textContent,height:node.getBoundingClientRect().height,
        body:node.querySelector('.workflow-body').getBoundingClientRect().height,batched:!!node.closest('.tool-call-batch'),last:node===node.parentElement.lastElementChild||!node.nextElementSibling?.dataset.key}));
      assert.equal(collapsed.title,'工作流 · acceptance-plan-designs');
      assert.equal(collapsed.status,'进行中 · 1/3 · 11 分钟');
      assert.ok(collapsed.height<=48&&collapsed.body===0,`收起时只有一行：${JSON.stringify(collapsed)}`);
      assert.ok(!collapsed.batched&&collapsed.last,'不并入工具批次，进行中时排在末尾');
      assert.equal(await page.locator('.tool-call-batch').count(),1,'其余工具调用照常成批');
      assert.deepEqual(fake.reads,[],'收起时不读取进度');

      await card.locator(':scope>summary').click();
      await card.locator('.workflow-agent').first().waitFor();
      const phases=await card.locator('.workflow-phase').evaluateAll(nodes=>nodes.map(node=>[...node.querySelectorAll('.workflow-phase-head>*')].map(item=>item.textContent)));
      assert.deepEqual(phases,[['1 Design','1/3'],['2 Verify','未开始']]);
      assert.match(await card.locator('.workflow-totals').innerText(),/195\.9k tokens · 42 次工具调用/);
      assert.deepEqual(await card.locator('.workflow-agent').evaluateAll(nodes=>nodes.map(node=>[node.dataset.state,node.querySelector('.workflow-dot').getAttribute('aria-label'),node.querySelector('.workflow-agent-meta').textContent,node.querySelector('.workflow-agent-step').textContent])),[
        ['done','已完成','claude-opus-5-6 · 91.2k tokens · 20 次工具调用 · 6 分钟',''],
        ['running','进行中','claude-opus-5-6 · 80.0k tokens · 15 次工具调用 · 10 分钟','Read internal/uploads/uploads.go · 2 分钟没有新记录'],
        ['running','进行中','claude-opus-5-6 · 24.7k tokens · 7 次工具调用 · 10 分钟','$ go test ./internal/notify']]);
      const wide=await page.evaluate(()=>[...document.querySelectorAll('#messages [data-key="flow"] *')].filter(node=>node.getBoundingClientRect().right>innerWidth+1).length);
      assert.equal(wide,0,'长名称不撑宽页面');
      assert.ok(await card.locator('.workflow-agent>summary').first().evaluate(node=>node.getBoundingClientRect().height>=36));

      if(process.env.SHOT_DIR)await page.screenshot({path:`${process.env.SHOT_DIR}/workflow-${layout}-list.png`});
      const agent=card.locator('.workflow-agent').nth(1);
      await agent.locator(':scope>summary').click();
      await page.waitForFunction(()=>document.querySelectorAll('.workflow-agent')[1].querySelector('.background-output-body')?.textContent.includes('核对上传目录'));
      assert.equal(await agent.locator('.background-output').first().getAttribute('open'),'','进行中的 Agent 展开即见过程');
      await agent.locator('.subagent-brief>summary').click();
      assert.equal(await agent.locator('.subagent-brief-body strong').innerText(),'附件上传','任务说明按 Markdown 显示');
      const finished=card.locator('.workflow-agent').first();
      await finished.locator(':scope>summary').click();
      await finished.locator('.workflow-result pre').waitFor();
      assert.match(await finished.locator('.workflow-result').innerText(),/结果[\s\S]*"title": "导航改版"/);
      assert.equal(await finished.locator('.background-output').first().getAttribute('open'),null,'已结束的 Agent 先看结果，过程收起');
      if(process.env.SHOT_DIR)for(const theme of ['light','dark']){
        await page.evaluate(theme=>document.documentElement.dataset.theme=theme,theme);
        await card.locator(':scope>summary').scrollIntoViewIfNeeded();await settle(page);
        await page.screenshot({path:`${process.env.SHOT_DIR}/workflow-${layout}-${theme}.png`});
      }

      // 行因完成数变化而重绘：展开的 Agent、面板和已读内容都保留。
      await page.evaluate(row=>chatTimeline.apply({epoch:chatTimeline.epoch,sequence:chatTimeline.sequence+1,rows:[row],hasMore:false,before:null,files:[],meta:chatTimeline.meta}),workflowRow('inProgress',{done:2}));
      assert.equal(await card.getAttribute('open'),'');
      assert.equal(await agent.getAttribute('open'),'');
      assert.ok((await agent.locator('.background-output-body').innerText()).includes('核对上传目录'));

      // 结束：读回最终进度与刚结束的 Agent 的结果，随后不再读取。
      fake.state.status='completed';
      await page.evaluate(row=>chatTimeline.apply({epoch:chatTimeline.epoch,sequence:chatTimeline.sequence+1,rows:[row],hasMore:false,before:null,files:[],meta:chatTimeline.meta}),workflowRow('completed',{done:2,durationMs:65*minute}));
      await agent.locator('.workflow-result strong',{hasText:'已完成'}).waitFor();
      assert.equal(await card.locator('.subagent-status').innerText(),'已完成 · 2/3 · 1 小时 5 分钟');
      assert.deepEqual(await card.locator('.workflow-phase-count').allInnerTexts(),['2/3','未运行']);
      await page.evaluate(()=>chatTimeline.apply({epoch:chatTimeline.epoch,sequence:chatTimeline.sequence+1,rows:[{key:'later',role:'assistant',text:'五份方案都写好了。',order:8,version:'1',turnId:'t2'}],hasMore:false,before:null,files:[],meta:chatTimeline.meta}));
      assert.deepEqual(await card.evaluate(node=>[node.previousElementSibling.dataset.key,node.nextElementSibling.dataset.key]),['answer','later'],'结束时留在原位，之后的消息接在后面');
      await page.waitForTimeout(400);
      const count=fake.reads.length;
      await page.waitForTimeout(3600);
      assert.equal(fake.reads.length,count,'结束后停止读取');
      assert.deepEqual(errors,[],'页面脚本报错');
    }finally{await context.close();}
  });
}

test('收起工作流后停止读取，「执行过程」关闭时仍可见',{skip},async()=>{
  const fake=gateway('inProgress');
  const {page,context,errors}=await openApp(browser,{layout:'desktop',hash:'#chat-web~local',gateway:fake.gateway});
  try{
    const card=page.locator(flow);
    await card.waitFor();
    await page.evaluate(()=>chatTimeline.setVisibility({showReasoning:true,showProcess:false}));
    assert.ok(await card.isVisible());
    await card.locator(':scope>summary').click();
    await card.locator('.workflow-agent').nth(1).locator(':scope>summary').click();
    await page.waitForFunction(()=>document.querySelector('.workflow-agent .background-output-body')?.textContent);
    await card.locator(':scope>summary').click();
    await page.waitForTimeout(200);
    const count=fake.reads.length;
    await page.waitForTimeout(3600);
    assert.equal(fake.reads.length,count);
    // 收起期间行仍会更新，标题以它为准，不停在展开时读到的旧进度。
    await page.evaluate(row=>chatTimeline.apply({epoch:chatTimeline.epoch,sequence:chatTimeline.sequence+1,rows:[row],hasMore:false,before:null,files:[],meta:chatTimeline.meta}),{...workflowRow('inProgress',{agents:5,done:3}),version:'later'});
    assert.match(await card.locator('.subagent-status').innerText(),/· 3\/5 ·/);
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});
