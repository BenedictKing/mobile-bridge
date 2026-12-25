'use strict';
// ZCode 账号卡片的套餐行与重置卡行（docs/specs/accounts-and-quotas.md「ZCode 重置卡的手动使用」「ZCode 套餐与订阅」）：
// 标题后面紧跟套餐名或张数，说明接在后面，手机宽度上也只占一行。用真实布局验证。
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

// 各行每一段的位置：从左到右是标题、读数、说明；一行的高度不超过一个行高。
function inlineLines(page){
  return page.evaluate(()=>[...document.querySelectorAll('#pool-content-zcode .pool-card .pool-window-title.inline')].map(line=>{
    const box=node=>{const r=node.getBoundingClientRect();return {left:r.left,right:r.right,top:r.top};};
    const [label,value,note]=line.children;
    return {text:line.textContent.replace(/\s+/g,' ').trim(),height:line.getBoundingClientRect().height,lineHeight:parseFloat(getComputedStyle(line).lineHeight),
      left:line.getBoundingClientRect().left,width:line.clientWidth,scroll:line.scrollWidth,
      label:box(label),value:box(value),note:box(note)};
  }));
}

// 每张卡片依次是套餐行、重置卡行；第二个账号读不到卡的到期日。
const EXPECTED={
  zh:[/^套餐V2 Pro · 包季 · 2027-03-24 自动续费$/,/^重置卡1 · 5 小时：1 · 周卡：0 · 最早 \S+ 到期$/,
    /^套餐V1 Lite · 包年 · 2027-01-14 到期$/,/^重置卡1 · 5 小时：1 · 周卡：0$/],
  en:[/^PlanV2 Pro · Quarterly · Renews 2027-03-24$/,/^Usage resets1 · 5-hour: 1 · Weekly: 0 · First expires \S+$/,
    /^PlanV1 Lite · Yearly · Ends 2027-01-14$/,/^Usage resets1 · 5-hour: 1 · Weekly: 0$/],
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
