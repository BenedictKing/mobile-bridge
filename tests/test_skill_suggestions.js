'use strict';
// 输入框「/」建议列表的两组行为，都要在真实引擎里判定（假 DOM 测不出布局，也没有
// 视图轮询）：
// 1. 滚动跟随：列表溢出后用方向键移动高亮，列表跟着滚、高亮项完整可见；换查询时
//    高亮回到首项并回到顶部；同一高亮的例行重绘保留用户手动滚到的位置。
// 2. 关闭后不再弹出：Esc 或点击输入区外部关闭后，还在同一个斜杠词里时视图刷新、
//    继续输入都不弹出（「没有匹配」提示也一样）；输入框仍有焦点时点击它、换一个词
//    或重新打开聊天才重新出现。失焦后点回输入框继续输入不算重新请求。
// 3. 命令完整列出：启用的 Agent 再多，压缩命令也排在最前，不被迁移快捷命令挤出列表；
//    /compact 独立一行，选中发送即原样交给当前 Agent 自己压缩。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,settle}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';

let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

const PANEL='#skill-suggestions';
// 高亮项被列表可视区裁掉的像素数（上、下）；容许 1px 以内的亚像素误差。
function activeRow(page){
  return page.evaluate(selector=>{
    const panel=document.querySelector(selector),item=panel.querySelector('.active');
    const top=panel.getBoundingClientRect().top+panel.clientTop,bottom=top+panel.clientHeight,rect=item.getBoundingClientRect();
    return {index:[...panel.children].indexOf(item),cutTop:top-rect.top,cutBottom:rect.bottom-bottom,scrollTop:panel.scrollTop};
  },PANEL);
}
const scrollTop=page=>page.$eval(PANEL,panel=>panel.scrollTop);
function visible(row,step){
  assert.ok(row.cutTop<=1&&row.cutBottom<=1,
    `${step}后高亮第 ${row.index} 项被裁掉：上方 ${row.cutTop.toFixed(1)}px，下方 ${row.cutBottom.toFixed(1)}px`);
}
function messageInput(page){
  return page.evaluate(()=>document.getElementById('message').dispatchEvent(new Event('input',{bubbles:true})));
}
const shown=page=>page.$eval(PANEL,panel=>!panel.hidden);
// 点输入区外部：落在时间线消息下方的空白处，两种布局都有，不触发其他控件。
async function pressOutside(page,touch){
  const box=await page.locator('#messages').boundingBox();
  await page.locator('#messages')[touch?'tap':'click']({position:{x:box.width/2,y:box.height*0.7}});
}
// 等视图轮询真的跑过几轮：空闲聊天也会持续拉时间线，每次刷新都会重算建议列表。
async function pollsAfter(page,count){
  for(let seen=0;seen<count;seen++)await page.waitForResponse(response=>/\/api\/sessions\/[^/]+\/(timeline|changes)\?/.test(response.url()),{timeout:15000});
}

for(const layout of ['desktop','compact'])test(`${layout} · 方向键在「/」建议列表里移动高亮时列表滚动跟随`,{skip},async()=>{
  const app=await openApp(browser,{layout,hash:'#chat-web~local'});
  const {page}=app;
  try{
    await page.focus('#message');
    await page.keyboard.type('/');
    await page.waitForSelector(PANEL+' .skill-suggestion');
    const rows=await page.locator(PANEL+' .skill-suggestion').count();
    // 列表要溢出，这个用例才有意义。
    assert.ok(await page.$eval(PANEL,panel=>panel.scrollHeight>panel.clientHeight+48),'建议列表应可滚动');
    assert.equal((await activeRow(page)).index,0);

    // 逐项下移：每一步高亮项都完整可见；从末项绕回首项时列表回到顶部。
    for(let step=1;step<=rows;step++){
      await page.keyboard.press('ArrowDown');
      const row=await activeRow(page);
      assert.equal(row.index,step%rows);
      visible(row,`第 ${step} 次下移`);
    }
    assert.ok(await scrollTop(page)<=1,'绕回首项时应回到列表顶部');

    // 从首项上移绕到末项：末项完整可见。
    await page.keyboard.press('ArrowUp');
    const last=await activeRow(page);
    assert.equal(last.index,rows-1);
    visible(last,'从首项上移绕到末项');
    assert.ok(last.scrollTop>0);

    // 再逐项上移回首项：高亮项碰到上沿时列表跟着往上滚。
    for(let step=rows-2;step>=0;step--){
      await page.keyboard.press('ArrowUp');
      const row=await activeRow(page);
      assert.equal(row.index,step);
      visible(row,`上移到第 ${step} 项`);
    }

    // 列表停在末尾时继续输入换查询：高亮回到首项，列表跟着回到顶部。
    await page.keyboard.type('e');
    const narrowed=await activeRow(page);
    assert.equal(narrowed.index,0);
    assert.ok(await scrollTop(page)<=1,'换查询后应回到列表顶部');
    visible(narrowed,'换查询');

    // 同查询、同高亮的例行重绘（视图刷新、目录加载）不动滚动位置，
    // 用户手动滚动浏览列表时不被拉回。
    const manual=await page.$eval(PANEL,panel=>{panel.scrollTop=40;return panel.scrollTop;});
    if(manual>0){
      await messageInput(page);
      assert.equal(await scrollTop(page),manual,'例行重绘不应改变列表滚动位置');
    }
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
});

for(const {name,layout,touch} of [
  {name:'desktop',layout:'desktop'},
  {name:'compact',layout:'compact'},
  {name:'compact 触屏',layout:'compact',touch:true},
])test(`${name} · 关闭「/」建议列表后，同一个斜杠词不再自动弹出`,{skip},async()=>{
  const app=await openApp(browser,{layout,touch,hash:'#chat-web~local'});
  const {page}=app;
  const press=selector=>page.locator(selector)[touch?'tap':'click']();
  try{
    await page.focus('#message');
    await page.keyboard.type('/');
    await page.waitForSelector(PANEL+' .skill-suggestion');

    // 高亮下移两项后按 Esc 关闭：视图轮询刷新几轮后仍然关着，继续输入这个词也不弹。
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Escape');
    assert.equal(await shown(page),false);
    await pollsAfter(page,3);
    assert.equal(await shown(page),false,'Esc 关闭后不应被视图刷新重新弹出');
    await page.keyboard.type('ne');
    assert.equal(await shown(page),false,'还在同一个斜杠词里，继续输入不应弹出');

    // 删掉这个词再输入 /：是新的斜杠词，照常弹出。
    for(let i=0;i<3;i++)await page.keyboard.press('Backspace');
    assert.equal(await shown(page),false);
    await page.keyboard.type('/');
    await page.waitForSelector(PANEL+' .skill-suggestion');
    assert.equal((await activeRow(page)).index,0,'新的斜杠词从首项开始高亮');

    // 输入框仍有焦点时再点它，是明确要看建议：正文不变也重新出现，高亮从首项开始。
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Escape');
    await press('#message');
    assert.equal(await page.$eval('#message',node=>node.value),'/');
    await page.waitForSelector(PANEL+' .skill-suggestion');
    assert.equal((await activeRow(page)).index,0,'重新出现时高亮应从首项开始');

    // 点击输入区外部关闭：视图刷新、继续输入都不弹。
    await pressOutside(page,touch);
    assert.equal(await shown(page),false,'点击输入区外部应关闭建议列表');
    await pollsAfter(page,3);
    assert.equal(await shown(page),false,'点击外部关闭后不应被视图刷新重新弹出');
    // 点回输入框继续输入不算重新请求，仍然关着；已有焦点时再点一次才重新出现。
    await press('#message');
    assert.equal(await shown(page),false,'点回输入框继续输入不应弹出');
    await page.keyboard.type('x');
    assert.equal(await shown(page),false,'点回输入框后继续输入不应弹出');
    await press('#message');
    assert.equal(await shown(page),true,'已有焦点时再点一次应重新出现');

    // 窄屏下关掉后返回列表，再回到同一个聊天：草稿还在，但算重新打开，照常重新评估。
    if(layout==='compact'){
      await page.keyboard.press('Escape');
      await press('#back');
      await press('#sessions .session[data-id="chat-web"]');
      await settle(page);
      assert.equal(await page.$eval('#message',node=>node.value),'/x');
      assert.equal(await shown(page),true,'重新打开聊天后应重新评估建议');
    }
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
});

test('「没有匹配」提示关闭后继续输入不再弹出',{skip},async()=>{
  const app=await openApp(browser,{hash:'#chat-web~local'});
  const {page}=app;
  try{
    // 输入路径这类词时弹出的是「没有匹配」提示，同样要能关掉。
    await page.focus('#message');
    await page.keyboard.type('/zz');
    await page.waitForSelector(PANEL+' .skill-suggestion-empty');
    await page.keyboard.press('Escape');
    await pollsAfter(page,3);
    await page.keyboard.type('z');
    assert.equal(await shown(page),false,'关闭后继续输入不应再弹出');
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
});

// 启用的 Agent 再多，固定不变的压缩命令也排在最前、完整列出；迁移快捷命令跟在后面。
test('启用的 Agent 很多时压缩命令仍排在建议列表最前',{skip},async()=>{
  const kinds=['acpagent','acpagent-review','claude','codex','dsh','kimi','mcode','opencode','workbuddy','zcode'];
  const base=createGateway(),agents=kinds.map(kind=>({kind,label:kind}));
  const gateway={handle(method,pathname,url){
    const {status,body}=base.handle(method,pathname,url);
    if(body?.meta)body.meta={...body.meta,agents};
    return {status,body};
  }};
  const app=await openApp(browser,{hash:'#chat-web~local',gateway});
  const {page}=app;
  const tokens=()=>page.evaluate(()=>[...document.querySelectorAll('#skill-suggestions .skill-suggestion strong')].map(node=>node.textContent));
  try{
    await page.focus('#message');
    await page.keyboard.type('/');
    await page.waitForSelector(PANEL+' .skill-suggestion');
    const all=await tokens();
    // 默认档 main：/compress 打头，等价的 /compact main 与原生其余档位紧随，网关族在后。
    const compression=['/compress','/compact main','/compact','/compact full',
      '/compress gateway','/compress gateway full','/compress gateway latest'];
    assert.deepEqual(all.slice(0,8),['/new',...compression],'压缩命令应紧跟 /new');
    assert.deepEqual(all.slice(8),kinds.map(kind=>'/'+kind),'迁移快捷命令跟在后面，一个不少');

    // 只输入 / 时不用滚动就能看到原生压缩的几档。
    const onScreen=await page.evaluate(selector=>{
      const panel=document.querySelector(selector),top=panel.getBoundingClientRect().top+panel.clientTop,bottom=top+panel.clientHeight;
      return [...panel.querySelectorAll('.skill-suggestion')].filter(item=>{const rect=item.getBoundingClientRect();return rect.top>=top-1&&rect.bottom<=bottom+1;}).map(item=>item.querySelector('strong').textContent);
    },PANEL);
    assert.ok(['/compact','/compact full','/compact main'].every(token=>onScreen.includes(token)),'首屏应能看到原生压缩的三档：'+onScreen.join(' | '));

    // 从首项上移绕到末项（最后一个迁移命令）：列表滚到底，末项完整可见。
    await page.keyboard.press('ArrowUp');
    const last=await activeRow(page);
    assert.equal(last.index,all.length-1);
    visible(last,'绕到末项');

    // 输入 /compact 只剩原生三档。
    await page.keyboard.type('compact');
    assert.deepEqual(await tokens(),['/compact','/compact main','/compact full']);
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
});

// /compact 原样交给当前 Agent：从建议列表选中后发送，请求正文就是 /compact，不带默认档的说明。
test('从建议列表选 /compact 发送，原样交给当前 Agent 压缩',{skip},async()=>{
  const app=await openApp(browser,{hash:'#chat-web~local'});
  const {page}=app,sent=[];
  page.on('request',request=>{if(/\/api\/sessions\/[^/]+\/send\?/.test(request.url()))sent.push(request.postDataJSON());});
  try{
    await page.focus('#message');
    await page.keyboard.type('/compact');
    await page.waitForSelector(PANEL+' .skill-suggestion');
    await page.keyboard.press('Enter');
    assert.equal(await page.$eval('#message',node=>node.value),'/compact');
    assert.equal(await shown(page),false);
    await page.locator('#send').click();
    await page.waitForFunction(()=>document.getElementById('toast')?.textContent.includes('已发送上下文压缩请求'));
    assert.equal(sent.length,1);
    assert.equal(sent[0].text,'/compact');
    assert.equal(sent[0].workMode,'default');

    // 原生「最新」档已取消：/compact latest 只提示改用网关，不发送、不清空输入框。
    await page.locator('#message').fill('/compact latest');
    await page.keyboard.press('Escape');
    await page.locator('#send').click();
    await page.waitForFunction(()=>document.getElementById('toast')?.textContent.includes('/compress gateway latest'));
    assert.equal(sent.length,1,'/compact latest 不应发送');
    assert.equal(await page.$eval('#message',node=>node.value),'/compact latest');
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
});
