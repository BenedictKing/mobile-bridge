'use strict';
// 导航状态规格（docs/navigation-states.md）的浏览器测试：按「入口 × 布局」逐格
// 断言 N1–N7，再验证工作台 W1–W3。判定标准是规格，不是当前实现。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,observe,settle}=require('./helpers/nav-browser');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';

let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

async function withApp(options,body){
  const app=await openApp(browser,options);
  try{await body(app);assert.deepEqual(app.errors,[],'页面脚本报错');}
  finally{await app.context.close();}
}
async function click(page,selector){await page.locator(selector).first().click();await settle(page);}
async function clickText(page,scope,text){await page.locator(scope).getByText(text,{exact:false}).first().click();await settle(page);}
async function switchTab(page,tab){await click(page,tab==='teams'?'#teams-button':'#chats-button');}
const highlights=(state,tab)=>tab==='teams'?state.selectedTeams:state.selectedChats;

const TEAM_ROW='#team-sidebar-list .team-sidebar-item:not(.team-sidebar-overview)';
const ENTRIES=[
  {name:'聊天列表普通行',tab:'chats',open:page=>click(page,'#sessions .session[data-id="chat-web"]'),
    right:'chat:网页导航改版',hash:'#chat-web~local',chats:['chat-web'],teams:[]},
  {name:'聊天列表主控会话行',tab:'chats',open:page=>click(page,'#sessions .session[data-id="lead-web"]'),
    right:'team:网页团队',hash:'#team=team-web',chats:['lead-web'],teams:['网页团队']},
  {name:'聊天列表项目默认团队行',tab:'chats',listMode:'project',open:page=>click(page,'#sessions .default-team[data-team-id="team-web"]'),
    right:'team:网页团队',hash:'#team=team-web',chats:['team:team-web'],teams:['网页团队']},
  {name:'团队列表团队行',tab:'teams',open:page=>clickText(page,TEAM_ROW,'网页团队'),
    right:'team:网页团队',hash:'#team=team-web',chats:['lead-web'],teams:['网页团队']},
  {name:'团队列表「团队运行总览」',tab:'teams',open:page=>click(page,'#team-sidebar-list .team-sidebar-overview'),
    right:'dashboard',hash:'#teams',chats:[],teams:['团队运行总览']},
];

for(const layout of ['desktop','compact'])for(const entry of ENTRIES){
  test(`${layout} · ${entry.name}：N1–N6`,{skip},()=>withApp({layout,listMode:entry.listMode},async({page})=>{
    if(entry.tab==='teams')await switchTab(page,'teams');
    await entry.open(page);
    const opened=await observe(page);
    assert.equal(opened.tab,entry.tab,'N1 打开内容不应改写 Tab');
    assert.equal(opened.right,entry.right,'右侧内容');
    assert.equal(opened.hash,entry.hash,'N3 URL 只由右侧内容决定');
    if(layout==='desktop'){
      assert.deepEqual(highlights(opened,entry.tab),entry[entry.tab],'N4 当前列表高亮');
      const other=entry.tab==='teams'?'chats':'teams';
      await switchTab(page,other);
      const switched=await observe(page);
      assert.equal(switched.right,entry.right,'N2 切 Tab 不动右侧');
      assert.equal(switched.hash,entry.hash,'N2 切 Tab 不动 URL');
      assert.deepEqual(highlights(switched,other),entry[other],'N4 另一份列表高亮');
      await switchTab(page,entry.tab);
    }
    await page.reload();await page.waitForFunction(()=>!document.getElementById('app').hidden);await settle(page);
    const reloaded=await observe(page);
    assert.equal(reloaded.right,entry.right,'N5 刷新还原右侧');
    assert.equal(reloaded.tab,entry.tab,'N5 刷新还原 Tab');
    assert.equal(reloaded.hash,entry.hash,'N5 刷新后 URL 不变');
    if(layout==='compact'){
      await page.goBack();await settle(page);
      const back=await observe(page);
      assert.equal(back.listVisible,true,'N6 返回一次回到列表');
      assert.equal(back.tab,entry.tab,'N6 返回不改 Tab');
      assert.equal(back.hash,'','N6 回到列表后 URL 清空');
    }
  }));
}

// [深链, 右侧内容, 落地后的 URL]：主控会话深链显示团队聊天，URL 归一为 #team=。
const DEEP_LINKS=[
  ['#chat-web~local','chat:网页导航改版'],['#team=team-web','team:网页团队'],
  ['#lead-web~local','team:网页团队','#team=team-web'],
  ['#teams','dashboard'],['#run=team-web/run-failed','run:补齐测试'],
];
for(const layout of ['desktop','compact'])for(const [hash,right,landed=hash] of DEEP_LINKS){
  test(`${layout} · 深链 ${hash}：N1 N3`,{skip},()=>withApp({layout,hash},async({page})=>{
    const state=await observe(page);
    assert.equal(state.right,right,'深链打开对应内容');
    assert.equal(state.hash,landed,'N3 URL 只由右侧内容决定');
    assert.equal(state.tab,'chats','N1 深链不改写 Tab');
  }));
}

async function openTeamFromSidebar(page){await switchTab(page,'teams');await clickText(page,TEAM_ROW,'网页团队');}
async function openRunsList(page){await click(page,'#team-canvas-runs');}

// 深链直达 Run 页没有经过聊天页（Markdown 渲染器原本只随聊天加载），目标结果仍须按 Markdown 渲染。
for(const layout of ['desktop','compact'])test(`${layout} · 深链直达 Run 页时目标结果按 Markdown 渲染`,{skip},()=>withApp({layout,hash:'#run=team-web/run-failed'},async({page})=>{
  await page.waitForSelector('#team-run .team-goal-result .message-body h3',{timeout:5000});
  const body=await page.$eval('#team-run .team-goal-result .message-body',node=>node.textContent);
  assert.doesNotMatch(body,/###|\*\*/,'结果仍是未渲染的 Markdown 源文');
}));

for(const layout of ['desktop','compact'])test(`${layout} · Run 页任务卡的成员结果按 Markdown 渲染`,{skip},()=>withApp({layout,hash:'#run=team-web/run-review'},async({page})=>{
  await page.locator('#team-run details').evaluateAll(nodes=>nodes.forEach(node=>{node.open=true;}));
  const body=page.locator('#team-run .task-result-markdown').first();
  await body.waitFor({timeout:5000});
  assert.equal(await body.locator('h3').count(),1,'标题未渲染');
  assert.equal(await body.locator('table').count(),1,'表格未渲染');
  assert.doesNotMatch(await body.textContent(),/###|\*\*|\|---/,'仍有 Markdown 源文');
  if(process.env.NAV_SCREENSHOT_DIR)await body.screenshot({path:process.env.NAV_SCREENSHOT_DIR+'/task-result-'+layout+'.png'});
}));

test('团队聊天能打开该团队全部 Run：N7',{skip},()=>withApp({},async({page,gateway})=>{
  await openTeamFromSidebar(page);
  for(const run of gateway.runs.filter(row=>row.teamId==='team-web')){
    await openRunsList(page);
    await clickText(page,'#team-canvas-detail',run.goal);
    const state=await observe(page);
    assert.equal(state.right,'run:'+run.goal,'N7 打开 '+run.id);
    assert.equal(state.hash,'#run=team-web/'+run.id);
    await page.locator('#team-run .team-run-back').first().click();await settle(page);
    assert.equal((await observe(page)).right,'team:网页团队','Run 页返回回到团队聊天');
  }
}));

test('需处理的 Run 打开后有出口：W2 W3',{skip},()=>withApp({},async({page})=>{
  await openTeamFromSidebar(page);
  for(const [goal,action] of [['整理发布说明','确认符合要求'],['补齐测试','关闭追踪']]){
    await openRunsList(page);
    await clickText(page,'#team-canvas-detail',goal);
    const button=page.locator('#team-run button',{hasText:action}).first();
    assert.equal(await button.isVisible(),true,goal+' 缺少出口「'+action+'」');
    assert.equal(await button.isEnabled(),true,goal+' 的「'+action+'」不可用');
    await page.locator('#team-run .team-run-back').first().click();await settle(page);
  }
}));

test('工作台计数口径不随视图漂移：W1',{skip},()=>withApp({},async({page})=>{
  await switchTab(page,'teams');
  await click(page,'#team-sidebar-list .team-sidebar-overview');
  const read=()=>page.$eval('.team-dashboard-summary',node=>node.textContent.replace(/ · 同步于.*$/,''));
  const views=await page.$$eval('.team-view-tab',nodes=>nodes.map(node=>node.textContent.trim()));
  assert.ok(views.length>=2,'工作台至少有两个视图');
  const summaries=[];
  for(const view of views){await clickText(page,'.team-dashboard-body',view);summaries.push([view,await read()]);}
  assert.equal(new Set(summaries.map(([,text])=>text)).size,1,'W1 页头摘要随视图变化：'+JSON.stringify(summaries));
  const kpis=await page.$$eval('.team-kpi span',nodes=>nodes.map(node=>node.textContent.trim()));
  assert.ok(!kpis.includes('需处理'),'W1 KPI 需写明计数对象：'+kpis.join('/'));
}));

for(const layout of ['desktop','compact'])test(`${layout} · 从工作台进入团队 / Run 后返回回到工作台：N6`,{skip},()=>withApp({layout},async({page})=>{
  await switchTab(page,'teams');
  await click(page,'#team-sidebar-list .team-sidebar-overview');
  await page.locator('.team-dashboard-body .team-card',{hasText:'网页团队'}).getByText('打开团队聊天').click();await settle(page);
  assert.equal((await observe(page)).right,'team:网页团队');
  await page.goBack();await settle(page);
  assert.equal((await observe(page)).right,'dashboard','从工作台进团队后返回');
  await clickText(page,'.team-dashboard-body','执行记录');
  await clickText(page,'.team-dashboard-body','补齐测试');
  assert.equal((await observe(page)).right,'run:补齐测试');
  await page.goBack();await settle(page);
  assert.equal((await observe(page)).right,'dashboard','从工作台进 Run 后返回');
}));

// 返回按钮与浏览器返回必须落到同一处；桌面上团队聊天 → Run 后后退不能直接离开应用。
for(const layout of ['desktop','compact'])test(`${layout} · 团队聊天打开 Run 后返回回到团队聊天：N6`,{skip},()=>withApp({layout},async({page})=>{
  await openTeamFromSidebar(page);
  const openRun=async()=>{
    await openRunsList(page);
    await clickText(page,'#team-canvas-detail','补齐测试');
    assert.equal((await observe(page)).right,'run:补齐测试');
  };
  await openRun();
  await page.locator('#team-run .team-run-back').first().click();await settle(page);
  assert.equal((await observe(page)).right,'team:网页团队','返回按钮回到团队聊天');
  await openRun();
  await page.goBack();await settle(page);
  const back=await observe(page);
  assert.equal(back.right,'team:网页团队','浏览器返回回到团队聊天');
  assert.equal(back.hash,'#team=team-web');
  if(layout==='compact'){
    // 两种返回都不能多留历史条目：再返回一次必回列表。
    await page.goBack();await settle(page);
    const list=await observe(page);
    assert.equal(list.listVisible,true,'再返回一次回到列表');
    assert.equal(list.tab,'teams');
  }
}));

for(const layout of ['desktop','compact'])test(`${layout} · Run 页打开成员会话后返回回到 Run：N6`,{skip},()=>withApp({layout,hash:'#run=team-web/run-active'},async({page})=>{
  await page.locator('#team-run').getByText('打开原会话').first().click();await settle(page);
  const opened=await observe(page);
  assert.equal(opened.right,'chat:成员：评审');
  assert.equal(opened.hash,'#member-web~local');
  await page.goBack();await settle(page);
  const back=await observe(page);
  assert.equal(back.right,'run:改版导航','返回回到来源 Run');
  assert.equal(back.hash,'#run=team-web/run-active');
}));
