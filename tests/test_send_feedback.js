'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
const preview='#local-sends .local-send-feedback';
const path='**/api/sessions/chat-web/';
const text='再看一下附件';
const png=Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII=','base64');

for(const [layout,scenario] of [['desktop','accepted'],['compact','accepted'],['compact','handoff failed'],['desktop','changed chat']]){
  test(`${layout}: 写锁冲突恢复 ${scenario}`,{skip},async()=>{
    const gateway=createGateway(),handle=gateway.handle,calls=[];
    const row={id:'original-failed-id',status:'failed',text:'继续',workMode:'default',error:'原客户端仍保持写入连接'};
    const meta={...gateway.sessions[0],agent:'codex',connected:false,status:'idle',executionTarget:'cli',executionOwner:'',
      executionSwitchSupported:true,writerConflict:true,connectionError:'原客户端仍保持写入连接',capabilities:[],requests:[],submissions:[row]};
    gateway.handle=(method,pathname,url)=>{
      const result=handle(method,pathname,url);
      if(pathname.startsWith('/api/sessions/chat-web/')&&(pathname.endsWith('/timeline')||pathname.endsWith('/changes')))result.body.meta=meta;
      return result;
    };
    const app=await openApp(browser,{layout,hash:'#chat-web~local',gateway});
    const {page,context}=app;
    let finishHandoff;
    try{
      await context.route(path+'execution?*',async route=>{
        calls.push({action:'execution',body:route.request().postDataJSON()});
        if(scenario==='changed chat')await new Promise(resolve=>{finishHandoff=resolve;});
        if(scenario==='handoff failed')return route.fulfill({status:409,json:{error:'交接失败，原会话保持不变'}});
        Object.assign(meta,{executionTarget:'desktop',writerConflict:false,connectionError:''});
        return route.fulfill({json:{executionTarget:'desktop',opened:true}});
      });
      await context.route('**/api/sessions/chat-web?*',route=>route.fulfill({json:meta}));
      await context.route(path+'queue?*',route=>{
        calls.push({action:'queue',body:route.request().postDataJSON()});meta.submissions=[];
        return route.fulfill({json:{status:'accepted',id:row.id,desktopQueueId:'native-original'}});
      });
      await page.fill('#message','尚未发送的新草稿');
      const recovery=page.locator('#queued').getByRole('button',{name:'交给桌面并重试',exact:true});
      await recovery.click();
      if(scenario==='changed chat'){
        await page.waitForFunction(()=>document.querySelector('#execution-switch').disabled);
        await page.locator('#sessions .session[data-id="chat-ops"]').click();
        finishHandoff();
        await page.waitForTimeout(150);
        assert.equal(calls.some(call=>call.action==='queue'),false);
      }else if(scenario==='handoff failed'){
        await page.waitForFunction(()=>document.getElementById('toast').textContent.includes('交接失败'));
        assert.equal(await recovery.isEnabled(),true);
        assert.equal(await page.inputValue('#message'),'尚未发送的新草稿');
        assert.equal(calls.some(call=>call.action==='queue'),false);
      }else{
        await page.waitForFunction(()=>document.getElementById('toast').textContent==='已提交到桌面队列');
        assert.equal(calls.length,2);
        assert.deepEqual(calls[0],{action:'execution',body:{target:'desktop'}});
        assert.deepEqual(calls[1],{action:'queue',body:{id:row.id,action:'send'}});
        assert.equal(await page.inputValue('#message'),'尚未发送的新草稿');
        assert.equal(await recovery.count(),0);
      }
      assert.deepEqual(app.errors,[]);
    }finally{finishHandoff?.();await context.close();}
  });
}

let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

async function withChat(layout,status,run){
  const gateway=createGateway({rows:[{key:'previous',role:'user',text,order:0,version:'0'}]});
  const handle=gateway.handle;
  let seen=0;
  const meta={...gateway.sessions[0],agent:'codex',status,connected:true,executionTarget:'cli',executionOwner:'cli',capabilities:['steer'],requests:[],submissions:[]};
  const rows=[];
  gateway.handle=(method,pathname,url)=>{
    const result=handle(method,pathname,url);
    if(pathname==='/api/sessions/chat-web/timeline')result.body.meta=meta;
    if(pathname==='/api/sessions/chat-web/changes'){
      const changes=rows.slice(seen);seen=rows.length;
      Object.assign(result.body,{sequence:1+seen,rows:changes,meta});
    }
    return result;
  };
  const app=await openApp(browser,{layout,hash:'#chat-web~local',gateway});
  const {page,context}=app;
  try{
    await page.waitForSelector('#messages [data-key=previous]');
    await context.route(path+'uploads/**',async route=>{
      const url=new URL(route.request().url());
      if(url.pathname.endsWith('/preview'))return route.fulfill({contentType:'image/png',body:png});
      return route.fulfill({json:{id:url.searchParams.get('id'),name:'附件.png',size:png.length,image:'image/png'}});
    });
    await context.route(path+'uploads?*',route=>{
      const url=new URL(route.request().url());
      return route.fulfill({json:{id:url.searchParams.get('id'),name:'附件.png',size:png.length,image:'image/png'}});
    });
    const publish=(body,key)=>rows.push({key,role:'user',requestId:body.id,text:body.text,order:rows.length+1,version:'1',
      attachments:body.attachments.map(({id})=>({type:'localImage',uploadId:id,name:'附件.png'}))});
    await run({page,context,publish,meta});
    assert.deepEqual(app.errors,[]);
  }finally{await context.close();}
}

for(const [layout,streamFirst] of [['desktop',false],['compact',true]]){
  test(`${layout}: 附件先可见，回执和时间线无论谁先到都只保留一条`,{skip},()=>withChat(layout,streamFirst?'active':'idle',async({page,context,publish})=>{
    let release;
    const gate=new Promise(resolve=>{release=resolve;});
    try{
      await context.route(path+'send?*',async route=>{
        await gate;
        await route.fulfill({json:streamFirst?{status:'accepted',steered:true}:{turn:{id:'t'}}});
      });
      await page.locator('#attachment-input').setInputFiles({name:'附件.png',mimeType:'image/png',buffer:png});
      if(!streamFirst)await page.fill('#message',text);
      const request=page.waitForRequest(path+'send?*');
      await page.click('#send');
      const payload=(await request).postDataJSON();
      assert.equal(payload.mode,streamFirst?'queue':'send');
      assert.equal(payload.text,streamFirst?'':text);
      const card=page.locator(preview);
      assert.match(await card.innerText(),/正在提交/);
      await page.waitForFunction(selector=>document.querySelector(selector+' img')?.naturalWidth>0,preview);
      if(process.env.SEND_FEEDBACK_SCREENSHOT)await page.screenshot({path:`${process.env.SEND_FEEDBACK_SCREENSHOT}-${layout}.png`});
      if(streamFirst){
        publish(payload,'native');
        await page.waitForSelector('#messages [data-key=native] img');
        assert.equal(await card.count(),0);
      }
      release();
      if(!streamFirst){
        await page.waitForSelector(preview+' :text("已接收，正在同步聊天记录")');
        assert.equal(await page.inputValue('#message'),'');
        publish(payload,'native');
        await page.waitForSelector('#messages [data-key=native] img');
      }else await page.waitForSelector('#send[aria-busy=false]');
      assert.equal(await card.count(),0);
      assert.equal(await page.locator('#queued .queue-card').count(),0);
      assert.equal(await page.locator('#messages .message.user').count(),2);
    }finally{release();}
  }));
}

test('真实队列保留等待和修改入口，失败不清除新草稿',{skip},()=>withChat('desktop','active',async({page,context,meta})=>{
  let requestCount=0;
  await context.route(path+'send?*',async route=>{
    if(++requestCount>1)return route.fulfill({status:409,json:{error:'测试：接收失败'}});
    const body=route.request().postDataJSON();
    meta.submissions=[{id:body.id,text:body.text,status:'queued',waitForCompletion:true}];
    return route.fulfill({json:{status:'queued',waitForCompletion:true}});
  });
  await page.fill('#message','留到当前任务完成');
  await page.click('#send');
  const queued=page.locator('#queued .queue-card').filter({hasText:'留到当前任务完成'});
  await queued.waitFor();
  assert.match(await queued.innerText(),/等待当前任务完成/);
  assert.equal(await queued.getByRole('button',{name:'修改',exact:true}).count(),1);
  assert.equal(await page.locator(preview).count(),0);
  await page.fill('#message','请保留这条草稿');
  await page.click('#send');
  await page.waitForSelector('#send-error :text("测试：接收失败"),#send-error:text("测试：接收失败")');
  assert.equal(await page.inputValue('#message'),'请保留这条草稿');
  assert.equal(await page.locator(preview).count(),0);
}));

test('重试已接收的消息时，状态读取失败不移除临时消息，历史已显示的消息也不重复',{skip},()=>withChat('desktop','idle',async({page,context,publish})=>{
  let accepted=false;
  await context.route('**/api/sessions/chat-web?*',route=>route.fulfill({status:503,json:{error:'状态暂不可读'}}));
  await context.route(path+'send?*',route=>accepted?route.fulfill({json:{status:'accepted',duplicate:true}}):route.fulfill({status:409,json:{error:'测试：回执不可用'}}));
  for(const streamFirst of [false,true]){
    accepted=false;
    await page.fill('#message',streamFirst?'消息已经出现在历史中':'临时消息等待同步');
    const request=page.waitForRequest(path+'send?*');
    await page.click('#send');
    const body=(await request).postDataJSON();
    const retry=page.locator('#queued').getByRole('button',{name:'重试发送',exact:true});
    await retry.waitFor();
    if(streamFirst){publish(body,'existing');await page.waitForSelector('#messages [data-key=existing]');}
    accepted=true;
    await retry.click();
    await retry.waitFor({state:'detached'});
    if(streamFirst)assert.equal(await page.locator(preview).count(),0);
    else{
      await page.waitForSelector(preview+' :text("已接收，正在同步聊天记录")');
      publish(body,'resolved');
      await page.waitForSelector('#messages [data-key=resolved]');
      assert.equal(await page.locator(preview).count(),0);
    }
    assert.equal(await retry.count(),0);
  }
}));
