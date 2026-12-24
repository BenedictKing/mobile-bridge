'use strict';
// 真实页面走一遍：写好文字、添加图片但不发送，关掉页面再回来；空聊天已失效时附件跟到新聊天。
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

const PNG=Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==','base64');

test('未发送的文字与图片在关闭页面后仍在，空聊天失效时一起转到新聊天',{skip},async()=>{
  const uploads=new Map(),log=[],state={stale:false};
  const gateway=createGateway({rows:[]});
  const sessions=gateway.sessions,base=gateway.handle;
  gateway.handle=(method,pathname,url,body)=>{
    if(state.stale&&/^\/api\/sessions\/chat-web\/(timeline|changes)$/.test(pathname))return {status:409,body:{error:'空聊天已失效',code:'stale_empty_chat',agent:'claude',cwd:'/projects/web',title:'新聊天'}};
    if(method==='POST'&&pathname==='/api/sessions'){
      log.push('create');sessions.unshift({...sessions[0],id:'chat-new',title:'新聊天'});
      return {status:200,body:{id:'chat-new',host:'local'}};
    }
    if(pathname==='/api/sessions/chat-web/delete'){log.push('delete');return {status:200,body:{ok:true}};}
    if(pathname==='/api/sessions/chat-new/adopt-uploads'){
      log.push('adopt');assert.equal(body.from,'chat-web');
      const rows=body.ids.map(id=>uploads.get('chat-web/'+id));
      for(const row of rows)uploads.set('chat-new/'+row.id,row);
      return {status:200,body:{uploads:rows}};
    }
    return base(method,pathname,url,body);
  };
  const {page,context,errors}=await openApp(browser,{layout:'compact',hash:'#chat-web~local',gateway});
  try{
    await context.route(/\/api\/sessions\/[^/]+\/uploads/,async route=>{
      const request=route.request(),url=new URL(request.url()),[,thread,rest]=/\/sessions\/([^/]+)\/uploads(.*)$/.exec(url.pathname);
      const json=body=>route.fulfill({status:200,contentType:'application/json',body:JSON.stringify(body)});
      if(/\/thumb$/.test(rest)&&request.method()==='POST')return json({thumb:'image/webp',thumbWidth:1,thumbHeight:1});
      if(rest)return route.fulfill({status:200,contentType:'image/png',body:PNG});
      if(request.method()==='POST'){
        const row={id:url.searchParams.get('id'),name:url.searchParams.get('name'),size:PNG.length,image:'image/png'};
        uploads.set(thread+'/'+row.id,row);return json(row);
      }
      return json({uploads:url.searchParams.get('ids').split(',').map(id=>uploads.get(thread+'/'+id)).filter(Boolean)});
    });
    await page.locator('#message').fill('照这张图改一下');
    await page.locator('#attachment-input').setInputFiles({name:'首页 截图.png',mimeType:'image/png',buffer:PNG});
    const chip=target=>target.locator('#attachment-list .attachment-chip');
    await chip(page).getByText('已上传').waitFor();

    // 新标签页不带原来的 sessionStorage，等同关掉 App 后重新打开。
    await page.close();
    const reopen=async()=>{
      const next=await context.newPage();next.on('pageerror',error=>errors.push(error.message));
      await next.goto('http://bridge.test/#chat-web~local');
      await chip(next).waitFor();return next;
    };
    const second=await reopen();
    assert.match(await chip(second).innerText(),/首页 截图\.png[\s\S]*已上传/);
    assert.equal(await second.locator('#message').inputValue(),'照这张图改一下');
    await second.close();

    state.stale=true;
    const third=await reopen();
    await third.waitForFunction(()=>location.hash.startsWith('#chat-new'));
    await chip(third).waitFor();
    assert.match(await chip(third).innerText(),/首页 截图\.png[\s\S]*已上传/);
    assert.equal(await third.locator('#message').inputValue(),'照这张图改一下');
    assert.equal(await third.locator('#toast').innerText(),'原空聊天已失效，已重新创建');
    assert.deepEqual(log,['create','adopt','delete'],'先接管附件，再移除旧聊天');
    assert.equal(await third.locator('#send').isDisabled(),false);
    assert.deepEqual(errors,[],'页面脚本报错');
  }finally{await context.close();}
});
