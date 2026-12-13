'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

for(const layout of ['desktop','compact']){
  test(`${layout}: Codex 释放后的首次轮询显示未查看标记，打开后清除`,{skip},async()=>{
    const gateway=createGateway(),handle=gateway.handle;
    gateway.sessions[0].agent='codex';
    let pending=true,reads=0;
    gateway.handle=(method,pathname,url)=>{
      if(pathname==='/api/activity')return {status:200,body:{sessions:[{
        id:'chat-web',host:'local',connected:false,status:'unknown',turnId:'turn-1',turnStatus:'completed',pending,
      }],pendingInbox:[]}};
      if(pathname==='/api/sessions/chat-web/read'){pending=false;reads++;}
      return handle(method,pathname,url);
    };
    const {page,context,errors}=await openApp(browser,{layout,gateway});
    try{
      const row=page.locator('#sessions .session[data-id="chat-web"]');
      await row.locator('.session-indicator.completed').waitFor({state:'visible'});
      assert.equal(await row.locator('.session-activity-label').textContent(),'已完成，未查看');
      await row.click();
      await page.waitForFunction(()=>document.getElementById('chat-title').textContent==='网页导航改版');
      await row.locator('.session-indicator').waitFor({state:'detached'});
      assert.ok(reads>0,'opening the chat acknowledges the gateway');
      await page.evaluate(()=>refreshActivity());
      assert.equal(await row.locator('.session-activity-label').count(),0);
      assert.deepEqual(errors,[]);
    }finally{await context.close();}
  });
}
