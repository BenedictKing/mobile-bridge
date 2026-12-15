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

async function withChat(layout,status,run,agent='codex'){
  const gateway=createGateway({rows:[{key:'previous',role:'user',text,order:0,version:'0'}]});
  const handle=gateway.handle;
  let seen=0;
  const meta={...gateway.sessions[0],agent,status,connected:true,executionTarget:'cli',executionOwner:'cli',capabilities:['steer'],requests:[],submissions:[]};
  const rows=[];
  gateway.handle=(method,pathname,url)=>{
    const result=handle(method,pathname,url);
    if(pathname==='/api/sessions/chat-web/timeline'){
      seen=rows.length;
      Object.assign(result.body,{meta,sequence:1+seen,rows:[...result.body.rows,...rows]});
    }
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
    const publish=(body,key,extras={})=>rows.push({key,role:'user',requestId:body.id,text:body.text,order:rows.length+1,version:'1',...extras,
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

test('同 ID 的重试回执已接收时，状态读取失败不移除临时消息',{skip},()=>withChat('desktop','idle',async({page,context,publish})=>{
  let accepted=false;
  await context.route('**/api/sessions/chat-web?*',route=>route.fulfill({status:503,json:{error:'状态暂不可读'}}));
  await context.route(path+'send?*',route=>accepted?route.fulfill({json:{status:'accepted',duplicate:true}}):route.fulfill({status:409,json:{error:'测试：回执不可用'}}));
  await page.fill('#message','临时消息等待同步');
  const request=page.waitForRequest(path+'send?*');
  await page.click('#send');
  const body=(await request).postDataJSON();
  const retry=page.locator('#queued').getByRole('button',{name:'重试发送',exact:true});
  await retry.waitFor();
  accepted=true;
  await retry.click();
  await retry.waitFor({state:'detached'});
  await page.waitForSelector(preview+' :text("已接收，正在同步聊天记录")');
  publish(body,'resolved');
  await page.waitForSelector('#messages [data-key=resolved]');
  assert.equal(await page.locator(preview).count(),0);
}));

// 桌面乐观回合先合成开场行时，时间线已经画出这条消息：本地「正在提交…」预览要让位，
// 但合成行不算送达证据，待确认记录要等原生消息或回执才结清。
test('合成开场行出现后本地预览让位，不重复显示同一条消息',{skip},()=>withChat('desktop','idle',async({page,context,publish})=>{
  let release;
  const gate=new Promise(resolve=>{release=resolve;});
  try{
    await context.route(path+'send?*',async route=>{await gate;await route.fulfill({json:{turn:{id:'t'}}});});
    await page.fill('#message',text);
    const request=page.waitForRequest(path+'send?*');
    await page.click('#send');
    const body=(await request).postDataJSON();
    await page.waitForSelector(preview);
    const pending=()=>page.evaluate(id=>window.BridgePendingCommands.records('pending:local|chat-web').some(row=>row.payload.id===id),body.id);
    publish(body,'optimistic',{syntheticInput:true});
    await page.waitForSelector('#messages [data-key=optimistic]');
    await page.locator(preview).waitFor({state:'detached'});
    assert.equal(await pending(),true);
    release();
    await page.waitForSelector('#send[aria-busy=false]');
    assert.equal(await page.locator(preview).count(),0);
    assert.equal(await page.locator('#queued .queue-card').count(),0);
    assert.equal(await page.locator('#messages .message.user').count(),2);
  }finally{release();}
}));

for(const scenario of ['回执先丢失','原生消息先到','刷新时已在历史']){
  test(`${scenario}：仅原生用户消息的相同提交 ID 能消除本地待确认`,{skip},()=>withChat('desktop','idle',async({page,context,publish})=>{
    let release,calls=0;
    const gate=new Promise(resolve=>{release=resolve;});
    try{
      await context.route(path+'send?*',async route=>{
        calls++;
        await gate;
        await route.fulfill({status:409,json:{error:'测试：回执不可用'}});
      });
      await page.fill('#message',text);
      const request=page.waitForRequest(path+'send?*');
      await page.click('#send');
      const body=(await request).postDataJSON();
      const pending=()=>page.evaluate(id=>window.BridgePendingCommands.records('pending:local|chat-web').some(row=>row.payload.id===id),body.id);
      const card=page.locator('#queued .queue-card').filter({hasText:'发送结果待确认'});
      if(scenario!=='原生消息先到'){
        release();
        await card.waitFor();
        if(process.env.SEND_FEEDBACK_SCREENSHOT&&scenario==='回执先丢失')await page.screenshot({path:process.env.SEND_FEEDBACK_SCREENSHOT+'-unconfirmed.png'});
      }
      publish({...body,id:'another-id'},'same-text');
      publish(body,'optimistic',{syntheticInput:true});
      await page.waitForSelector('#messages [data-key=optimistic]');
      assert.equal(await pending(),true);
      if(scenario==='回执先丢失')await page.fill('#message','后来写的新草稿');
      publish(body,'observed');
      if(scenario==='刷新时已在历史')await page.reload();
      await page.waitForSelector('#messages [data-key=observed]');
      await card.waitFor({state:'detached'});
      release();
      await page.waitForSelector('#send[aria-busy=false]');
      assert.equal(await pending(),false);
      assert.equal(await page.inputValue('#message'),scenario==='回执先丢失'?'后来写的新草稿':'');
      assert.equal(await page.locator('#send-error').textContent(),'');
      assert.equal(calls,1);
      if(process.env.SEND_FEEDBACK_SCREENSHOT&&scenario==='回执先丢失')await page.screenshot({path:process.env.SEND_FEEDBACK_SCREENSHOT+'-confirmed.png'});
    }finally{release();}
  }));
}

// ACP 会话（Claude 等）的时间线用户行不带 requestId，只能等回执确认；回执到达前
// 不能把在途消息再画成「发送结果待确认」卡，否则同一条消息会短暂出现两次。
test('compact: ACP 时间线先于回执出现时不显示待确认卡',{skip},()=>withChat('compact','idle',async({page,context,publish})=>{
  let release;
  const gate=new Promise(resolve=>{release=resolve;});
  try{
    await context.route(path+'send?*',async route=>{await gate;await route.fulfill({json:{}});});
    await page.fill('#message','运行中再看一下');
    const request=page.waitForRequest(path+'send?*');
    await page.click('#send');
    const payload=(await request).postDataJSON();
    publish({...payload,attachments:[]},'native',{requestId:undefined});
    await page.waitForSelector('#messages [data-key=native]');
    await page.waitForTimeout(200);
    assert.equal(await page.locator('#queued .queue-card').count(),0);
    release();
    await page.waitForSelector('#send[aria-busy=false]');
    assert.equal(await page.inputValue('#message'),'');
    assert.equal(await page.locator('#queued .queue-card').count(),0);
    assert.equal(await page.locator('#messages .message.user').count(),2);
  }finally{release();}
},'claude'));
