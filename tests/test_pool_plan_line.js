'use strict';
// ZCode 账号卡片的套餐行与重置卡行（docs/specs/accounts-and-quotas.md「ZCode 重置卡的手动使用」「ZCode 套餐与订阅」）：
// 标题后面紧跟套餐名或张数，说明接在后面，手机宽度上也只占一行。用真实布局验证。
// 用不上的重置卡按钮把原因收在图标提示里。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,settle}=require('./helpers/nav-browser');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';

let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

const HOUR=3600e3;
function poolFixture(){
  const now=Date.now(),five=used=>({name:'Token 用量',windowUnit:'minute',windowDuration:300,used,limit:1000,resetAt:new Date(now+2*HOUR).toISOString()});
  return {kind:'zcode',activeId:'z1',autoSwitch:true,autoResetCard:true,thresholds:{switch:98,longTerm:99,resetCard:98},history:[],accounts:[
    {id:'z1',label:'账号-21451766',active:true,status:'active',levelName:'Pro',quotaUpdatedAt:now,
      plan:{version:'V2',billingCycle:'quarterly',renewDate:'2027-03-24',expireDate:''},
      quota:{levelName:'Pro',limits:[five(230)],weekly:{name:'周额度',windowUnit:'week',used:320,limit:1000,resetAt:new Date(now+90*HOUR).toISOString()},
        startPlan:{levelName:'Start Plan',limits:[{name:'GLM-5.4',used:990,limit:1000,resetAt:new Date(now+43*HOUR).toISOString()}]},
        resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:now+400*HOUR,weekExpireAt:null}}},
    {id:'z2',label:'账号-41431765',active:false,status:'active',levelName:'Lite',quotaUpdatedAt:now,
      plan:{version:'V1',billingCycle:'annually',renewDate:'',expireDate:'2027-01-14'},
      quota:{levelName:'Lite',limits:[five(0)],weekly:null,resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:null,weekExpireAt:null}}},
    {id:'z3',label:'账号-70831766',active:false,status:'active',levelName:'Pro',quotaUpdatedAt:now,
      plan:{version:'V2',billingCycle:'quarterly',renewDate:'2027-03-26',expireDate:''},
      quota:{levelName:'Pro',limits:[five(0)],weekly:{name:'周额度',windowUnit:'week',used:0,limit:1000,resetAt:new Date(now+90*HOUR).toISOString()},
        resetCredits:{availableCount:0,fiveHourCards:0,weekCards:0,fiveHourExpireAt:null,weekExpireAt:null}}},
    {id:'z4',label:'账号-21451766',active:false,status:'active',levelName:'Pro',quotaUpdatedAt:now,
      plan:{version:'V2',billingCycle:'monthly',renewDate:'2027-01-24',expireDate:''},
      quota:{levelName:'Pro',limits:[five(230)],weekly:{name:'周额度',windowUnit:'week',used:320,limit:1000,resetAt:new Date(now+90*HOUR).toISOString()},
        resetCredits:{availableCount:2,fiveHourCards:1,weekCards:1,fiveHourExpireAt:now+400*HOUR,weekExpireAt:now+800*HOUR}}},
  ]};
}

async function openZCodeCards(layout,language){
  const opened=await openApp(browser,{layout,touch:layout==='compact'}),zcode=poolFixture();
  const {page}=opened;
  await page.route('**/api/accounts',route=>route.fulfill({status:200,contentType:'application/json',body:JSON.stringify({accounts:[],activeId:'',canSwitch:true})}));
  await page.route('**/api/pool/**',route=>{
    const kind=new URL(route.request().url()).pathname.split('/')[3];
    return route.fulfill({status:200,contentType:'application/json',body:JSON.stringify(kind==='zcode'?zcode:{kind,accounts:[],history:[],autoSwitch:true})});
  });
  await page.evaluate(language=>{BridgeI18n.setLanguage(language);openAccounts();},language);
  await page.locator('#accounts-dialog[open]').waitFor();await settle(page);
  await page.evaluate(()=>[...document.querySelectorAll('#accounts-dialog [role=tab]')].find(tab=>/ZCode/.test(tab.textContent)).click());
  await page.locator('#pool-content-zcode .pool-card').first().waitFor();await settle(page);
  return opened;
}

// 各行每一段的位置：从左到右是标题、读数、说明；一行的高度不超过一个行高。
function inlineLines(page){
  return page.evaluate(()=>[...document.querySelectorAll('#pool-content-zcode .pool-card .pool-window-title.inline')].map(line=>{
    const box=node=>{const r=node.getBoundingClientRect();return {left:r.left,right:r.right,top:r.top};};
    const [label,value,note]=line.children;
    return {text:line.textContent.replace(/\s+/g,' ').trim(),height:line.getBoundingClientRect().height,lineHeight:parseFloat(getComputedStyle(line).lineHeight),
      left:line.getBoundingClientRect().left,width:line.clientWidth,scroll:line.scrollWidth,
      label:box(label),value:box(value),note:note?box(note):null};
  }));
}

// 每张卡片依次是套餐行、重置卡行；第二个账号读不到卡的到期日，第三个账号一张卡也没有，第四个账号两种卡都有。
const EXPECTED={
  zh:[/^套餐V2 Pro · 包季 · 2027-03-24 自动续费$/,/^重置卡1 · 5 小时 1 · 最早 \S+ 到期$/,
    /^套餐V1 Lite · 包年 · 2027-01-14 到期$/,/^重置卡1 · 5 小时 1$/,
    /^套餐V2 Pro · 包季 · 2027-03-26 自动续费$/,/^重置卡0$/,
    /^套餐V2 Pro · 包月 · 2027-01-24 自动续费$/,/^重置卡2 · 5 小时 1 · 周卡 1 · 最早 \S+ 到期$/],
  en:[/^PlanV2 Pro · Quarterly · Renews 2027-03-24$/,/^Usage resets1 · 5-hour 1 · First expires \S+$/,
    /^PlanV1 Lite · Yearly · Ends 2027-01-14$/,/^Usage resets1 · 5-hour 1$/,
    /^PlanV2 Pro · Quarterly · Renews 2027-03-26$/,/^Usage resets0$/,
    /^PlanV2 Pro · Monthly · Renews 2027-01-24$/,/^Usage resets2 · 5-hour 1 · Weekly 1 · First expires \S+$/],
};
// 英文的重置卡说明在手机宽度上刚好放不下：允许说明整段折到第二行，其余都必须只占一行。
const mayWrap=(layout,language,text)=>layout==='compact'&&language==='en'&&/First expires/.test(text);
for(const layout of ['desktop','compact'])for(const language of ['zh','en'])test(`${layout} / ${language}：套餐与重置卡各占一行，读数紧跟标题，说明在同一行`,{skip},async()=>{
  const {page,context,errors}=await openZCodeCards(layout,language);
  try{
    const lines=await inlineLines(page);
    if(process.env.POOL_SCREENSHOT)await page.screenshot({path:`${process.env.POOL_SCREENSHOT}-${layout}-${language}.png`});
    assert.equal(lines.length,EXPECTED[language].length);
    lines.forEach((line,i)=>{
      assert.match(line.text,EXPECTED[language][i]);
      assert.ok(line.scroll<=line.width+1,`「${line.text}」溢出卡片：内容宽 ${line.scroll}，可用宽 ${line.width}`);
      assert.ok(line.label.left-line.left<1,`「${line.text}」的标题从行的最左边开始`);
      assert.ok(line.value.left-line.label.right<=10,`「${line.text}」的读数紧跟标题`);
      // 没有卡的账号只有标题和读数，行内没有说明。
      if(!line.note){assert.match(line.text,/(?:重置卡|Usage resets)0$/);return;}
      if(mayWrap(layout,language,line.text)&&line.note.top-line.label.top>1){
        assert.ok(line.note.left-line.left<1,`「${line.text}」的说明整段折到第二行行首`);
        assert.ok(line.height<=line.lineHeight*2.5,`「${line.text}」最多两行：高 ${line.height}，行高 ${line.lineHeight}`);
        return;
      }
      assert.ok(line.height<=line.lineHeight*1.5,`「${line.text}」应只有一行：高 ${line.height}，行高 ${line.lineHeight}`);
      assert.ok(line.note.left-line.value.right<=10,`「${line.text}」的说明紧跟读数`);
      assert.ok(Math.abs(line.note.top-line.label.top)<1,`「${line.text}」的说明与标题在同一行`);
    });
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});

// 当前账号同时持有订阅与 Start Plan（体验套餐）：Start Plan 余额排在订阅窗口之后，
// 标题点名归属，手机宽度上也只占一行；不参与切换，所以已用 99% 也不用警示色。
const START_PLAN={zh:{hint:'免费体验额度，不影响切换',weekly:'周额度'},en:{hint:'free trial allowance, does not gate switching',weekly:'Weekly'}};
function meterRows(page){
  return page.evaluate(()=>[...document.querySelectorAll('#pool-content-zcode .pool-card[data-account="z1"] .pool-quota > .pool-window')].filter(line=>!line.querySelector('.pool-window-title.inline')).map(line=>{
    const title=line.querySelector('.pool-window-title'),label=title.querySelector('span');
    return {label:label.textContent,hint:label.title,high:line.classList.contains('high'),height:title.getBoundingClientRect().height,lineHeight:parseFloat(getComputedStyle(title).lineHeight),
      scroll:line.scrollWidth,width:line.clientWidth};
  }));
}
for(const layout of ['desktop','compact'])for(const language of ['zh','en'])test(`${layout} / ${language}：Start Plan 余额排在订阅窗口之后，标题不折行`,{skip},async()=>{
  const {page,context,errors}=await openZCodeCards(layout,language);
  try{
    const rows=await meterRows(page),want=START_PLAN[language];
    assert.equal(rows.length,3);
    assert.match(rows[0].label,/Token/);
    assert.equal(rows[1].label,want.weekly);
    assert.equal(rows[2].label,'Start Plan · GLM-5.4');
    assert.equal(rows[2].hint,want.hint);
    assert.equal(rows[2].high,false,'体验额度不参与切换，不用警示色');
    assert.ok(rows[2].height<=rows[2].lineHeight*1.5,`「${rows[2].label}」应只有一行：高 ${rows[2].height}，行高 ${rows[2].lineHeight}`);
    assert.ok(rows[2].scroll<=rows[2].width+1,`「${rows[2].label}」溢出卡片：内容宽 ${rows[2].scroll}，可用宽 ${rows[2].width}`);
    if(process.env.POOL_SCREENSHOT){
      await page.locator('#pool-content-zcode .pool-card[data-account="z1"] .pool-quota > .pool-window:last-child').scrollIntoViewIfNeeded();await settle(page);
      await page.screenshot({path:`${process.env.POOL_SCREENSHOT}-startplan-${layout}-${language}.png`});
    }
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});

// 第二个账号的 5 小时额度没有用过：按钮置灰带图标，原因在提示里，不另占一行。
async function idleCard(layout,language){
  const opened=await openZCodeCards(layout,language),{page}=opened,sent=[];
  page.on('request',request=>{if(request.method()==='POST'&&/\/api\/pool\//.test(request.url()))sent.push(request.url());});
  page.on('dialog',dialog=>{sent.push('confirm');void dialog.dismiss();});
  const button=page.locator('#pool-content-zcode .pool-card[data-account="z2"] .pool-reset-actions button');
  await button.scrollIntoViewIfNeeded();await settle(page);
  const tip=()=>page.evaluate(()=>{
    const node=document.querySelector('.pool-tip:popover-open');if(!node)return null;
    const r=node.getBoundingClientRect(),b=document.querySelector('[aria-describedby="'+node.id+'"]').getBoundingClientRect(),card=node.closest('.pool-card').getBoundingClientRect();
    return {text:node.textContent,inCard:r.left>=card.left&&r.right<=card.right,inside:r.left>=0&&r.top>=0&&r.right<=innerWidth&&r.bottom<=innerHeight,
      gap:r.bottom<=b.top?b.top-r.bottom:r.top-b.bottom,overlapsX:r.left<b.right&&r.right>b.left};
  });
  const shot=name=>process.env.POOL_SCREENSHOT&&page.screenshot({path:`${process.env.POOL_SCREENSHOT}-tip-${layout}-${language}-${name}.png`});
  return {...opened,button,tip,sent,shot};
}
// 驱动默认拒绝点按 aria-disabled 的元素；force 只跳过这项检查，发出的仍是真实的鼠标与触摸事件。
const press={force:true};
const REASON={zh:'5 小时额度还没有使用，暂时不用重置',en:'The 5-hour limit is untouched, so there is nothing to reset yet'};
function assertTip(shown,language){
  assert.ok(shown,'提示应已弹出');
  assert.equal(shown.text,REASON[language]);
  assert.ok(shown.inside,'提示完整落在视口内');
  assert.ok(shown.inCard,'提示不越出所在的卡片');
  assert.ok(shown.overlapsX&&shown.gap>=0&&shown.gap<=10,`提示紧挨按钮且不遮住它：间距 ${shown.gap}`);
}

test('desktop：用不上的重置卡按钮悬停或键盘聚焦时弹出原因，点按不用卡',{skip},async()=>{
  const {page,context,errors,button,tip,sent,shot}=await idleCard('desktop','zh');
  try{
    assert.equal(await page.locator('#pool-content-zcode .pool-card[data-account="z2"] .pool-reset>p').count(),0,'原因不再另占一行');
    assert.equal(await button.locator('svg').count(),1);
    assert.equal(await page.locator('#pool-content-zcode .pool-card[data-account="z1"] .pool-reset-actions svg').count(),0,'能用的按钮不带图标');
    assert.equal(await tip(),null);
    await shot('closed');
    await button.hover();assertTip(await tip(),'zh');await shot('hover');
    await button.click(press);assertTip(await tip(),'zh');
    await page.mouse.move(5,5);assert.equal(await tip(),null,'移开后收起');
    // 键盘：Tab 到按钮就弹出；Esc 只收起提示，不关弹窗。
    await page.locator('#pool-content-zcode .pool-card[data-account="z1"] summary').first().focus();
    for(let i=0;i<6&&!await button.evaluate(node=>node===document.activeElement);i++)await page.keyboard.press('Tab');
    await settle(page);assertTip(await tip(),'zh');
    await page.keyboard.press('Escape');
    assert.equal(await tip(),null);
    assert.equal(await page.locator('#accounts-dialog[open]').count(),1,'Esc 只收起提示');
    assert.deepEqual(sent,[],'没有确认框，也没有请求');
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});

for(const language of ['zh','en'])test(`compact / ${language}：触屏点按置灰的重置卡按钮弹出原因，点别处或滚动收起`,{skip},async()=>{
  const {page,context,errors,button,tip,sent,shot}=await idleCard('compact',language);
  try{
    await button.tap(press);assertTip(await tip(),language);await shot('tap');
    await page.locator('#pool-content-zcode .pool-card[data-account="z2"] h3').tap();
    assert.equal(await tip(),null,'点别处收起');
    await button.tap(press);assertTip(await tip(),language);
    await button.evaluate(node=>{for(let box=node.parentElement;box;box=box.parentElement)if(box.scrollHeight>box.clientHeight+20&&/auto|scroll/.test(getComputedStyle(box).overflowY)){box.scrollTop+=box.scrollTop>20?-20:20;return;}throw Error('没有找到滚动区');});
    await settle(page);assert.equal(await tip(),null,'滚动后收起');
    assert.deepEqual(sent,[]);
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});
