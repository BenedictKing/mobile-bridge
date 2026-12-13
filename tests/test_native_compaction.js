'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
const conflict='无法接入此聊天，其他 Codex 客户端仍保持写入连接。';
let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

for(const [layout,scenario] of [
  ['desktop','command'],['compact','command'],['desktop','details'],['compact','new draft'],
  ['compact','conflict'],['compact','offline'],['desktop','active'],['desktop','pending'],['desktop','changed chat'],
]){
  test(`${layout}: 原生压缩接入 ${scenario}`,{skip},async()=>{
    const gateway=createGateway(),handle=gateway.handle,calls=[];
    const meta={...gateway.sessions[0],agent:'codex',connected:false,status:'notLoaded',executionTarget:'cli',
      executionSwitchSupported:true,requests:[],submissions:[],capabilities:[]};
    gateway.handle=(method,pathname,url)=>{
      const result=handle(method,pathname,url);
      if(pathname.startsWith('/api/sessions/chat-web/')&&(pathname.endsWith('/timeline')||pathname.endsWith('/changes')))result.body.meta=meta;
      return result;
    };
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway});
    let release;
    const waiting=['new draft','changed chat'].includes(scenario);
    const gate=waiting?new Promise(resolve=>{release=resolve;}):Promise.resolve();
    try{
      await context.route('**/api/sessions/chat-web?*',route=>route.fulfill({json:meta}));
      await context.route('**/api/sessions/chat-web/reconnect?*',async route=>{
        calls.push('reconnect');assert.deepEqual(route.request().postDataJSON(),{activate:true});
        await gate;
        if(scenario==='conflict')return route.fulfill({status:409,json:{error:conflict}});
        Object.assign(meta,{connected:scenario!=='offline',executionOwner:scenario==='offline'?'':'cli',status:scenario==='active'?'active':'idle',requests:scenario==='pending'?[{id:'approval',method:'test',params:{}}]:[]});
        return route.fulfill({json:{ok:true}});
      });
      await context.route('**/api/sessions/chat-web/send?*',route=>{
        calls.push(route.request().postDataJSON());
        return route.fulfill({json:{status:'accepted'}});
      });
      const draft=scenario==='details'?'详情页压缩不改草稿':'/compress bare';
      await page.fill('#message',draft);
      if(scenario==='details'){
        await page.click('#chat-details-button');
        await page.click('[data-compact-method="native"]');
        assert.match(await page.locator('#compact-native-hint').innerText(),/尝试连接当前执行方/);
        await page.click('[data-compact="main"]');
        await page.click('#compact-confirm');
      }else await page.click('#send');
      if(waiting){
        await page.waitForFunction(()=>document.querySelector('#send').getAttribute('aria-busy')==='true');
        if(scenario==='changed chat')await page.locator('#sessions .session[data-id="chat-ops"]').click();
        else await page.fill('#message','等待接入时写的新草稿');
        release();
      }
      if(scenario==='changed chat'){
        await page.waitForFunction(()=>document.querySelector('#send').getAttribute('aria-busy')==='false');
        assert.deepEqual(calls,['reconnect']);
      }else if(['conflict','offline','active','pending'].includes(scenario)){
        const reason={conflict:/其他 Codex 客户端仍保持写入连接/,offline:/原生压缩需要实时执行连接/,active:/等待本轮结束/,pending:/先处理后再压缩/}[scenario];
        await page.waitForFunction(()=>document.querySelector('#send').getAttribute('aria-busy')==='false');
        assert.match(await page.locator('#toast').innerText(),reason);
        assert.match(await page.locator('#send-error').innerText(),reason);
        assert.equal(await page.inputValue('#message'),draft);
        assert.deepEqual(calls,['reconnect']);
        if(process.env.COMPACTION_SCREENSHOT&&scenario==='conflict')await page.screenshot({path:`${process.env.COMPACTION_SCREENSHOT}-compact.png`});
      }else{
        await page.waitForFunction(()=>document.querySelector('#toast').textContent==='已发送上下文压缩请求');
        assert.equal(calls.length,2);
        assert.equal(calls[1].mode,'send');
        assert.equal(calls[1].workMode,'default');
        assert.equal(calls[1].text,scenario==='details'?'/compact 保留主要历史、当前目标、关键决策和最新结果，重点压缩执行过程与工具输出。':'/compact');
        assert.equal(await page.inputValue('#message'),scenario==='details'?draft:scenario==='new draft'?'等待接入时写的新草稿':'');
        if(process.env.COMPACTION_SCREENSHOT&&scenario==='details'){
          await page.click('#chat-details-button');await page.click('[data-compact-method="native"]');
          await page.screenshot({path:`${process.env.COMPACTION_SCREENSHOT}-desktop.png`});
        }
      }
      assert.deepEqual(errors,[]);
    }finally{release?.();await context.close();}
  });
}
