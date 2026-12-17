'use strict';
// 输入框「/」建议列表的滚动跟随。列表溢出后用方向键移动高亮，列表要跟着滚、
// 高亮项完整可见；换查询时高亮回到首项并回到顶部；同一高亮的例行重绘保留
// 用户手动滚到的位置。这是布局行为，假 DOM 测不出来，判定用真实引擎里的几何位置。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp}=require('./helpers/nav-browser');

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
