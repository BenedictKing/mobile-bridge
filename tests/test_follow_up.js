'use strict';
// 待跟进标记（docs/specs/connections-clients-notifications.md §5.5）的浏览器测试。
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
const HEADER='#chat .chat-head .follow-up-button';
const row=(id,scope='#sessions')=>`${scope} .session[data-id="${id}"]`;
const GROUP='#sessions .follow-up-group';
async function click(page,selector){await page.locator(selector).first().click();await settle(page);}
async function groupRows(page){return page.locator(GROUP+' .session').evaluateAll(nodes=>nodes.map(node=>node.dataset.id));}

for(const layout of ['desktop','compact'])test(`${layout}：标记后置顶，打开和刷新都不清除，只能手动清除`,{skip},()=>withApp({layout},async({page,gateway})=>{
  const back=async()=>{if(layout==='compact')await click(page,'#back');};
  assert.equal(await page.locator(GROUP).count(),0);
  await click(page,row('chat-ops'));
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'false');
  await click(page,HEADER);
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'true');
  assert.deepEqual([...gateway.followUps],['local|chat-ops']);
  await back();
  assert.deepEqual(await groupRows(page),['chat-ops']);
  assert.equal(await page.locator(row('chat-ops')).count(),1,'不在时间分段里重复');
  assert.match(await page.locator('#sessions>*').first().getAttribute('class'),/follow-up-group/);

  await click(page,row('chat-web'));await back();
  await click(page,row('chat-ops',GROUP));
  await page.reload();await page.waitForFunction(()=>document.querySelectorAll('#sessions .session').length>0);await settle(page);
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'true');
  await back();
  assert.deepEqual(await groupRows(page),['chat-ops'],'打开、切换和刷新后仍在');

  const before=await observe(page);
  await click(page,GROUP+' .follow-up-row .follow-up-button');
  assert.equal(await page.locator(GROUP).count(),0);
  assert.equal(await page.locator(row('chat-ops')).count(),1,'回到时间分段');
  assert.equal(gateway.followUps.size,0);
  const after=await observe(page);
  assert.deepEqual([after.right,after.hash],[before.right,before.hash],'在列表里清除不会打开聊天');
}));

test('另一台设备的标记在活动轮询后出现',{skip},()=>withApp({},async({page,gateway})=>{
  await click(page,row('chat-web'));
  gateway.handle('POST','/api/sessions/chat-web/follow-up',new URL('http://bridge.test/?host=local'),{marked:true});
  await page.locator(GROUP+' .session').waitFor({timeout:8000});
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'true');
}));

test('标记不在已加载列表里的聊天会重载列表并置顶',{skip},()=>withApp({},async({page,gateway})=>{
  // 列表不含这条聊天，标记后网关把它放进 followUpSessions。
  const beyond=gateway.sessions.pop();
  await page.route(/\/api\/sessions\?/,route=>route.fulfill({status:200,contentType:'application/json',
    body:JSON.stringify({...gateway.handle('GET','/api/sessions').body,followUpSessions:gateway.followUps.size?[beyond]:[]})}));
  await page.locator('#refresh').click();await settle(page);
  assert.equal(await page.locator(row('member-web')).count(),0);
  await page.evaluate(()=>openChat('member-web','local'));await settle(page);
  await click(page,HEADER);
  assert.deepEqual(await groupRows(page),['member-web']);
}));

test('列表请求途中清除，迟到的旧响应不恢复标记',{skip},()=>withApp({},async({page,gateway})=>{
  await click(page,row('chat-web'));await click(page,HEADER);
  // 列表版本不变，排除活动轮询重载把结果纠正回来。
  await page.route('**/api/activity',route=>route.fulfill({status:200,contentType:'application/json',body:JSON.stringify({sessions:[],pendingInbox:[],listRevision:2})}));
  let release;const requested=new Promise(resolve=>{
    page.route(/\/api\/sessions\?/,async route=>{
      const body=JSON.stringify(gateway.handle('GET','/api/sessions').body);
      resolve();await new Promise(done=>{release=done;});
      await route.fulfill({status:200,contentType:'application/json',body});
    });
  });
  await page.locator('#refresh').click();await requested;
  await page.locator(HEADER).click();
  await page.waitForFunction(()=>document.getElementById('follow-up-button').getAttribute('aria-pressed')==='false');
  release();await settle(page);
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'false');
  assert.equal(await page.locator(GROUP).count(),0);
}));

test('按项目查看：标记主控会话后只有那一行高亮，默认团队行仍可打开',{skip},()=>withApp({listMode:'project'},async({page})=>{
  await click(page,'#sessions .default-team[data-team-id="team-web"]');
  assert.deepEqual((await observe(page)).selectedChats,['team:team-web']);
  await click(page,HEADER);
  assert.deepEqual((await observe(page)).selectedChats,['lead-web']);
  assert.equal(await page.locator('#sessions .default-team[data-team-id="team-web"]').count(),1);
  await click(page,GROUP+' .follow-up-row .follow-up-button');
  assert.deepEqual((await observe(page)).selectedChats,['team:team-web']);
}));

test('保存失败时保持原状并提示',{skip},()=>withApp({},async({page})=>{
  await click(page,row('chat-web'));
  await page.route('**/follow-up?**',route=>route.fulfill({status:500,contentType:'application/json',body:JSON.stringify({error:'待跟进标记写入失败'})}));
  await click(page,HEADER);
  assert.equal(await page.locator(HEADER).getAttribute('aria-pressed'),'false');
  assert.equal(await page.locator(GROUP).count(),0);
  assert.match(await page.locator('#toast').textContent(),/写入失败/);
  assert.equal(await page.locator(HEADER).isEnabled(),true);
}));

test('从 Run 打开的成员会话不显示旗标',{skip},()=>withApp({hash:'#run=team-web/run-active'},async({page})=>{
  await page.evaluate(()=>openRunConversation('member-web',{teamId:'team-web',runId:'run-active',taskId:'t1',returnTo:'run'}));
  await settle(page);
  assert.equal(await page.locator('#chat-title').isVisible(),true);
  assert.equal(await page.locator(HEADER).isVisible(),false);
}));

test('390px 标题栏放得下所有按钮，点按区域不小于 44px',{skip},()=>withApp({layout:'compact',touch:true},async({page})=>{
  await click(page,row('lead-web'));
  await page.evaluate(()=>{const status=document.getElementById('status');status.hidden=false;status.textContent='正在运行';});
  const boxes=await page.locator('#chat .chat-head>*').evaluateAll(nodes=>nodes.filter(node=>node.getClientRects().length).map(node=>{const box=node.getBoundingClientRect();return {id:node.id||node.className,left:box.left,right:box.right,width:box.width,height:box.height};}));
  for(const [index,box] of boxes.entries()){
    assert.ok(box.left>=0&&box.right<=390,JSON.stringify(boxes));
    if(index)assert.ok(box.left>=boxes[index-1].right-0.5,`按钮重叠：${JSON.stringify(boxes)}`);
  }
  const flag=boxes.find(box=>box.id==='follow-up-button');
  assert.ok(flag.width>=44&&flag.height>=44,JSON.stringify(flag));
}));
