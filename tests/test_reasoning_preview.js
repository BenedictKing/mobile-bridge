'use strict';
// 思考摘要三行预览（docs/specs/chat-and-timeline.md 第 1 节第 21 条）的浏览器测试：
// 收起态高度只随行数变化，与正文是文本、代码块还是表格无关；展开读取全文再收起后
// 回到同样的预览。这是布局行为，假 DOM 测不出来，判定用真实引擎里的几何尺寸。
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

const CODE=Array.from({length:80},(_,i)=>'\tsetting'+String(i).padStart(2,'0')+'\t= 0.'+String(i).padStart(2,'0')).join('\n');
const DETAILS={
  'thought-plain':Array.from({length:80},(_,i)=>'第 '+i+' 段：纯文本思考摘要，没有代码块。').join('\n\n'),
  'thought-code':'Now the Go code. Start with settings.go.\n\n```go\nconst (\n'+CODE+'\n)\n```\n\ndefaults(); add Opportunity.\n\nNote: persisted settings ✓.',
  'thought-code-first':'```go\n'+CODE+'\n```\n\n'+Array.from({length:6},(_,i)=>'第 '+i+' 段说明。').join('\n\n'),
  'thought-table':'| 项 | 值 |\n|---|---|\n'+Array.from({length:80},(_,i)=>'| setting'+String(i).padStart(2,'0')+' | 0.'+String(i).padStart(2,'0')+' |').join('\n'),
};
const PREVIEW=600,ROW=key=>`#messages .activity[data-key="${key}"]`;
const rows=[{key:'u1',role:'user',text:'看下设置',order:0,version:'0'},
  ...Object.keys(DETAILS).map((key,index)=>({key,role:'activity',kind:'reasoning',order:index+1,version:'1',truncated:true,text:DETAILS[key].slice(0,PREVIEW)}))];

async function withTimeline(layout,body){
  const app=await openApp(browser,{layout,hash:'#chat-ops~local',gateway:createGateway({rows,details:DETAILS})});
  try{
    await app.page.waitForSelector(ROW('thought-table'));
    await app.page.evaluate(()=>document.fonts.ready);
    await settle(app.page);
    await body(app.page);
    assert.deepEqual(app.errors,[],'页面脚本报错');
  }finally{await app.context.close();}
}

const measure=(page,key)=>page.$eval(ROW(key),node=>{
  const body=node.querySelector('.activity-body'),pre=body.querySelector('pre'),copy=body.querySelector('.code-copy');
  return {open:node.open,chars:body.textContent.length,height:body.getBoundingClientRect().height,
    preOverflow:pre?getComputedStyle(pre).overflowY:null,preLine:pre?parseFloat(getComputedStyle(pre).lineHeight):0,
    copy:copy?getComputedStyle(copy).display:null};
});

// 展开会让折叠项读取全文，等到正文明显长于截断预览后再量。
async function toggle(page,key,open){
  await page.locator(ROW(key)+' .reasoning-toggle').click();
  await page.waitForFunction(({key,open})=>{
    const node=document.querySelector(`#messages .activity[data-key="${key}"]`);
    return node?.open===open&&(!open||node.querySelector('.activity-body').textContent.length>900);
  },{key,open});
}

for(const layout of ['desktop','compact']){
  test(`${layout} · 思考摘要收起后只保留三行预览，与正文内容类型无关`,{skip},()=>withTimeline(layout,async page=>{
    const plain=await measure(page,'thought-plain');
    assert.equal(plain.open,false);
    // 纯文本摘要的三行预览约 82px；代码块一行比正文一行高，允许相差一个代码行。
    assert.ok(plain.height<110,`纯文本预览 ${plain.height}px 已超过三行`);
    for(const key of ['thought-code','thought-code-first']){
      const row=await measure(page,key);
      assert.ok(Math.abs(row.height-plain.height)<=row.preLine+1,`${key} 收起态 ${row.height}px，纯文本预览 ${plain.height}px`);
      assert.equal(row.copy,'none','收起态不显示复制代码');
      assert.equal(row.preOverflow,'visible','收起态代码块不能滚动');
    }
    // 表格无法按行截断，由 10em（活动行 13px）限高兜底。
    const table=await measure(page,'thought-table');
    assert.ok(table.height<=131,`表格预览 ${table.height}px 超过限高`);
  }));

  test(`${layout} · 思考摘要展开读取全文后再收起回到同样的三行预览`,{skip},()=>withTimeline(layout,async page=>{
    for(const key of Object.keys(DETAILS)){
      const before=await measure(page,key);
      await toggle(page,key,true);
      const opened=await measure(page,key);
      assert.ok(opened.chars>before.chars,`${key} 展开后未读取全文`);
      assert.ok(opened.height>before.height,`${key} 展开后没有变高`);
      if(key!=='thought-plain'&&key!=='thought-table'){assert.notEqual(opened.copy,'none','展开后恢复复制代码');assert.equal(opened.preOverflow,'auto','展开后代码块可滚动');}
      await toggle(page,key,false);
      const closed=await measure(page,key);
      assert.ok(Math.abs(closed.height-before.height)<=1,`${key} 再收起 ${closed.height}px，收起前 ${before.height}px`);
      assert.ok(closed.height<opened.height,`${key} 再收起后仍是展开高度`);
    }
    const closed=await measure(page,'thought-code');
    assert.equal(closed.copy,'none');
    assert.equal(closed.preOverflow,'visible');
  }));
}

test('思考摘要仅在预览未完整显示时提供展开，窗口变窄后重新判断',{skip},async()=>{
  const thought=(key,order,text,options={})=>({key,order,text,role:'activity',kind:'reasoning',version:'1',...options});
  const rows=[thought('short',1,'Checking session routes'),
    thought('responsive',2,'Checking session routes and connection state. '.repeat(7),{kind:'agentThought'}),
    thought('code',3,'```text\n'+Array.from({length:14},(_,i)=>`line ${i}`).join('\n')+'\n```'),
    thought('truncated',4,'Reading',{truncated:true})];
  const {page,context,errors}=await openApp(browser,{hash:'#chat-web~local',gateway:createGateway({rows,details:{truncated:'**Reading the guide sections**'}})});
  try{
    const row=key=>page.locator(ROW(key));
    const toggle=key=>row(key).getByRole('button',{name:'思考摘要',exact:true});
    await row('short').waitFor();
    await toggle('code').waitFor();
    assert.equal(await toggle('short').count(),0);
    // 标题是大脑图标：文字退为无障碍名称，正文紧跟在图标右侧同一行起排。
    const heading=row('short').locator('.reasoning-heading');
    assert.equal(await heading.innerText(),'');
    assert.equal(await heading.getAttribute('aria-label'),'思考摘要');
    assert.equal(await heading.locator('svg.reasoning-icon').count(),1);
    assert.equal(await heading.locator('svg.reasoning-icon').getAttribute('data-reasoning-state'),'static');
    const layout=await row('short').evaluate(node=>{
      const icon=node.querySelector('.reasoning-icon').getBoundingClientRect(),body=node.querySelector('.reasoning-body').getBoundingClientRect();
      return {gap:body.left-icon.right,top:Math.abs(body.top-node.getBoundingClientRect().top)};
    });
    assert.ok(layout.gap>=6&&layout.gap<=14,`图标与正文间距 ${layout.gap}px`);
    assert.ok(layout.top<=1,'正文与图标同一行起排，不另起一行');
    assert.equal(await toggle('code').locator('svg.reasoning-icon').count(),1,'可展开时图标就是展开按钮');
    assert.equal(await toggle('code').locator('svg.reasoning-icon').getAttribute('data-reasoning-state'),'collapsed','收起态使用带加号的图标');
    assert.equal(await toggle('code').locator('.reasoning-chevron').count(),0,'不再使用独立箭头');
    assert.match(await row('short').innerText(),/Checking session routes/);
    assert.equal(await toggle('responsive').count(),0);
    await toggle('truncated').click();
    await row('truncated').getByText('Reading the guide sections').waitFor();
    await toggle('truncated').waitFor({state:'detached'});
    assert.equal(await row('truncated').getAttribute('open'),null,'短摘要全文可见时清除展开状态');

    await page.setViewportSize({width:390,height:844});
    await toggle('responsive').waitFor();
    assert.equal(await toggle('short').count(),0);
    if(process.env.REASONING_PREVIEW_SCREENSHOT)await page.screenshot({path:process.env.REASONING_PREVIEW_SCREENSHOT});
    const body=row('responsive').locator('.reasoning-body');
    const previewHeight=await body.evaluate(node=>node.clientHeight);
    await toggle('responsive').press('Enter');
    assert.equal(await toggle('responsive').getAttribute('aria-expanded'),'true');
    assert.equal(await toggle('responsive').locator('svg.reasoning-icon').getAttribute('data-reasoning-state'),'expanded','展开态使用带减号的图标');
    assert.ok(await body.evaluate(node=>node.clientHeight)>previewHeight);
    await page.evaluate(()=>chatTimeline.applyDelta({epoch:'nav',sequence:2,
      rows:[{key:'responsive',prevVersion:'1',version:'2',append:' Additional context.'}]}));
    assert.equal(await toggle('responsive').getAttribute('aria-expanded'),'true','长摘要更新后仍可收起');
    await page.setViewportSize({width:1280,height:800});
    await toggle('responsive').waitFor({state:'detached'});
    assert.equal(await row('responsive').getAttribute('open'),null,'展开后变宽到全文可见时恢复静态展示');
    await page.setViewportSize({width:390,height:844});
    await toggle('responsive').waitFor();
    await toggle('responsive').press('Enter');
    await toggle('responsive').press('Space');
    assert.equal(await toggle('responsive').getAttribute('aria-expanded'),'false');
    assert.equal(await toggle('responsive').locator('svg.reasoning-icon').getAttribute('data-reasoning-state'),'collapsed','收回后恢复加号图标');
    assert.equal(await body.evaluate(node=>node.clientHeight),previewHeight);
    await page.setViewportSize({width:1280,height:800});
    await toggle('responsive').waitFor({state:'detached'});
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});

test('网关状态提示在浅色和深色主题下使用辅助文字颜色与常规字重',{skip},async()=>{
  const rows=['gatewayCompaction','gatewayMigration'].map((kind,order)=>({key:kind,kind,order,
    role:'activity',version:'1',status:'completed',text:kind==='gatewayCompaction'?'网关压缩已完成':'会话迁移已完成'}));
  const {page,context,errors}=await openApp(browser,{hash:'#chat-web~local',gateway:createGateway({rows})});
  try{
    await page.locator('.status-event').first().waitFor();
    for(const theme of ['light','dark']){
      await page.evaluate(theme=>document.documentElement.dataset.theme=theme,theme);
      for(const key of rows.map(row=>row.key)){
        const style=await page.$eval(ROW(key),node=>({
          color:getComputedStyle(node).color,
          textColor:getComputedStyle(node.firstElementChild).color,
          weight:getComputedStyle(node.firstElementChild).fontWeight
        }));
        assert.equal(style.textColor,style.color,`${theme} 状态文字继承辅助色`);
        assert.equal(style.weight,'400',`${theme} 状态文字使用常规字重`);
      }
    }
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});

for(const layout of ['desktop','compact']){
  test(`${layout} · 空白思考不占行，短摘要紧跟成功或失败的收起命令`,{skip},async()=>{
    const rows=[0,1].flatMap((exitCode,index)=>[
      {key:`command-${index}`,role:'activity',kind:'commandExecution',text:'pwd',exitCode,status:exitCode?'failed':'completed',truncated:true},
      {key:`empty-${index}`,role:'activity',kind:'reasoning',text:' \n \t',truncated:false},
      {key:`short-${index}`,role:'activity',kind:'reasoning',text:index?'Inspecting projection definitions':'Adding selective snapshot tests\nInspecting send behavior',truncated:false},
    ]).map((row,order)=>({...row,order,version:'1',turnId:'same-turn'}));
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows})});
    try{
      const gaps=[];
      for(const index of [0,1]){
        await page.waitForSelector(ROW(`short-${index}`));
        assert.equal(await page.locator(ROW(`empty-${index}`)).isVisible(),false);
        assert.equal(await page.locator(ROW(`short-${index}`)+' .reasoning-toggle').count(),0);
        const gap=await page.evaluate(index=>{
          const command=document.querySelector(`[data-key="command-${index}"]`);
          const thought=document.querySelector(`[data-key="short-${index}"] .reasoning-heading`);
          return thought.getBoundingClientRect().top-command.getBoundingClientRect().bottom;
        },index);
        assert.ok(gap>=0&&gap<=8,`命令与摘要间距 ${gap}px`);
        gaps.push(gap);
      }
      assert.equal(gaps[0],gaps[1]);
      if(process.env.REASONING_SPACING_SCREENSHOT)await page.screenshot({path:`${process.env.REASONING_SPACING_SCREENSHOT}-${layout}.png`});
      assert.deepEqual(errors,[]);
    }finally{await context.close();}
  });
}
