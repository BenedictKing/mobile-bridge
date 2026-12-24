'use strict';
// 账号面板打开时的操作提示（docs/specs/accounts-and-quotas.md §3）：弹窗在浏览器顶层，提示必须盖在它的遮罩之上。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,settle}=require('./helpers/nav-browser');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';

let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

function poolFixture(){
  const HOUR=3600e3,now=Date.now();
  const five=used=>({name:'Token 用量',windowUnit:'minute',windowDuration:300,used,limit:1000,resetAt:new Date(now+2*HOUR).toISOString()});
  return {kind:'zcode',activeId:'z1',autoSwitch:true,autoResetCard:true,thresholds:{switch:98,longTerm:99,resetCard:98},history:[],accounts:[
    {id:'z1',label:'ZCode 账号-1766',active:true,status:'active',levelName:'Pro',quotaUpdatedAt:now,
      plan:{version:'V2',billingCycle:'monthly',renewDate:'2027-01-24',expireDate:''},
      quota:{levelName:'Pro',limits:[five(1000)],weekly:{name:'周额度',windowUnit:'week',used:320,limit:1000,resetAt:new Date(now+90*HOUR).toISOString()},
        resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:now+400*HOUR,weekExpireAt:null}}},
    {id:'z2',label:'ZCode 账号-1765',active:false,status:'active',levelName:'Lite',quotaUpdatedAt:now,
      plan:{version:'V1',billingCycle:'yearly',renewDate:'',expireDate:'2027-03-02'},
      quota:{levelName:'Lite',limits:[five(0)],weekly:null,resetCredits:{availableCount:1,fiveHourCards:1,weekCards:0,fiveHourExpireAt:null,weekExpireAt:null}}},
  ]};
}

for(const layout of ['desktop','compact'])test(`${layout}：账号面板里的操作提示显示在弹窗遮罩之上`,{skip},async()=>{
  const {page,context,errors}=await openApp(browser,{layout,touch:layout==='compact'});
  try{
    const zcode=poolFixture(),posts=[];
    await page.route('**/api/accounts',route=>route.fulfill({status:200,contentType:'application/json',body:JSON.stringify({accounts:[],activeId:'',canSwitch:true})}));
    await page.route('**/api/pool/**',async route=>{
      const request=route.request(),kind=new URL(request.url()).pathname.split('/')[3];
      if(kind!=='zcode')return route.fulfill({status:200,contentType:'application/json',body:JSON.stringify({kind,accounts:[],history:[],autoSwitch:true})});
      if(request.method()==='POST'){
        const body=request.postDataJSON();posts.push(body);
        if(typeof body.autoSwitch==='boolean')zcode.autoSwitch=body.autoSwitch;
        if(body.resetType){zcode.accounts[0].quota.limits[0].used=0;zcode.accounts[0].quota.resetCredits={availableCount:0,fiveHourCards:0,weekCards:0};return route.fulfill({status:200,contentType:'application/json',body:JSON.stringify({...zcode,resetCard:{id:body.id,outcome:'used',refreshed:true}})});}
      }
      return route.fulfill({status:200,contentType:'application/json',body:JSON.stringify(zcode)});
    });
    // 基准：没有弹窗时提示本身的像素。文字与位置相同，被遮罩盖住就会变暗、变糊。
    const shot=async()=>{
      const box=await page.locator('#toast').boundingBox();
      return {box,image:await page.screenshot({clip:{x:Math.ceil(box.x)+8,y:Math.ceil(box.y)+6,width:Math.floor(box.width)-16,height:Math.floor(box.height)-12}})};
    };
    await page.evaluate(()=>toast('自动切换设置已保存'));
    const plain=await shot();
    await page.evaluate(()=>openAccounts());
    await page.locator('#accounts-dialog[open]').waitFor();await settle(page);
    await page.evaluate(()=>[...document.querySelectorAll('#accounts-dialog [role=tab]')].find(tab=>/ZCode/.test(tab.textContent)).click());
    await page.locator('#pool-content-zcode .pool-card').first().waitFor();
    if(process.env.ACCOUNTS_SCREENSHOT)await page.screenshot({path:`${process.env.ACCOUNTS_SCREENSHOT}-${layout}-card.png`});
    await page.locator('#pool-content-zcode input[type=checkbox]').first().click();
    await page.waitForFunction(()=>document.getElementById('toast').textContent==='自动切换设置已保存'&&document.getElementById('toast').matches(':popover-open'));
    const over=await shot();
    if(process.env.ACCOUNTS_SCREENSHOT)await page.screenshot({path:`${process.env.ACCOUNTS_SCREENSHOT}-${layout}-toast.png`});
    assert.deepEqual(over.box,plain.box,'位置不变');
    assert.ok(over.image.equals(plain.image),'提示被弹窗或遮罩盖住');
    assert.deepEqual(posts,[{autoSwitch:false}]);

    // 手动用卡：确认后卡片更新，提示同样可见；备用账号没有已用额度时按钮禁用。
    page.on('dialog',dialog=>dialog.accept());
    const card=id=>page.locator(`#pool-content-zcode .pool-card[data-account="${id}"]`);
    assert.equal(await card('z2').getByRole('button',{name:'使用 5 小时卡'}).isDisabled(),true);
    await card('z1').getByRole('button',{name:'使用 5 小时卡'}).click();
    await page.waitForFunction(()=>document.getElementById('toast').textContent==='已使用重置卡，额度已刷新');
    assert.equal(await card('z1').getByRole('button',{name:'使用 5 小时卡'}).count(),0);
    assert.equal(posts[1].resetType,'FIVE_HOUR');
    // 提示自己收起，不留在顶层。
    await page.waitForFunction(()=>document.getElementById('toast').hidden&&!document.getElementById('toast').matches(':popover-open'),undefined,{timeout:7000});
    assert.deepEqual(errors,[],'页面脚本报错');
  }finally{await context.close();}
});
