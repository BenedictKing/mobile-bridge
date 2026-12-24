'use strict';
// ZCode 账号卡片的套餐行（docs/specs/accounts-and-quotas.md「ZCode 套餐与订阅」）：
// 「套餐」后面紧跟套餐名，计费周期与日期接在后面，手机宽度上也只占一行。用真实布局验证。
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
        resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:now+400*HOUR,weekExpireAt:null}}},
    {id:'z2',label:'账号-41431765',active:false,status:'active',levelName:'Lite',quotaUpdatedAt:now,
      plan:{version:'V1',billingCycle:'annually',renewDate:'',expireDate:'2027-01-14'},
      quota:{levelName:'Lite',limits:[five(0)],weekly:null,resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:null,weekExpireAt:null}}},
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

// 套餐行各段的位置：从左到右是标题、套餐名、说明；一行的高度不超过一个行高。
function planLines(page){
  return page.evaluate(()=>[...document.querySelectorAll('#pool-content-zcode .pool-card .pool-window-title.inline')].map(line=>{
    const box=node=>{const r=node.getBoundingClientRect();return {left:r.left,right:r.right,top:r.top};};
    const [label,name,note]=line.children;
    return {text:line.textContent.replace(/\s+/g,' ').trim(),height:line.getBoundingClientRect().height,lineHeight:parseFloat(getComputedStyle(line).lineHeight),
      left:line.getBoundingClientRect().left,right:line.getBoundingClientRect().right,width:line.clientWidth,scroll:line.scrollWidth,
      label:box(label),name:box(name),note:box(note)};
  }));
}

for(const layout of ['desktop','compact'])for(const language of ['zh','en'])test(`${layout} / ${language}：套餐名紧跟「套餐」，计费周期与日期在同一行`,{skip},async()=>{
  const {page,context,errors}=await openZCodeCards(layout,language);
  try{
    const lines=await planLines(page);
    assert.equal(lines.length,2);
    const expected=language==='zh'?['套餐V2 Pro · 包季 · 2027-03-24 自动续费','套餐V1 Lite · 包年 · 2027-01-14 到期']
      :['PlanV2 Pro · Quarterly · Renews 2027-03-24','PlanV1 Lite · Yearly · Ends 2027-01-14'];
    lines.forEach((line,i)=>{
      assert.equal(line.text,expected[i]);
      assert.ok(line.height<=line.lineHeight*1.5,`套餐行应只有一行：高 ${line.height}，行高 ${line.lineHeight}`);
      assert.ok(line.scroll<=line.width+1,`套餐行溢出卡片：内容宽 ${line.scroll}，可用宽 ${line.width}`);
      assert.ok(line.label.left-line.left<1,'「套餐」从行的最左边开始');
      assert.ok(line.name.left-line.label.right<=10,'套餐名紧跟「套餐」');
      assert.ok(line.note.left-line.name.right<=10,'日期说明紧跟套餐名');
      assert.ok(Math.abs(line.note.top-line.label.top)<1,'日期说明与「套餐」在同一行');
    });
    if(process.env.POOL_SCREENSHOT)await page.screenshot({path:`${process.env.POOL_SCREENSHOT}-${layout}-${language}.png`});
    assert.deepEqual(errors,[]);
  }finally{await context.close();}
});
