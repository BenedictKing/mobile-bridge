'use strict';
// 浏览器驱动：用 playwright-core + 本机 / CI 自带的 Chrome（不下载浏览器），
// 把 web/ 源码当静态站点打开，/api/* 交给 nav-gateway 假网关应答。
const fs=require('node:fs'),path=require('node:path');
const {createGateway}=require('./nav-gateway');
const WEB=path.join(__dirname,'..','..','web');
const ORIGIN='http://bridge.test';

function browserPath(){
  const candidates=[process.env.CHROME_PATH,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome','/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/google-chrome','/usr/bin/google-chrome-stable','/usr/bin/chromium','/usr/bin/chromium-browser'];
  return candidates.find(file=>file&&fs.existsSync(file))||null;
}

async function launch(){
  const {chromium}=require('playwright-core');
  return chromium.launch({executablePath:browserPath()});
}

const LAYOUTS={desktop:{width:1280,height:800},compact:{width:390,height:844}};

// 每个用例一个独立上下文（独立 sessionStorage/localStorage/历史栈）和一份假网关；
// 需要自定义时间线数据时传入自带数据的假网关。
// touch 模拟触屏手机（无悬停、可点按），用于只在触屏上生效的交互。
async function openApp(browser,{layout='desktop',hash='',listMode='recent',gateway=createGateway(),touch=false}={}){
  const context=await browser.newContext({viewport:LAYOUTS[layout],locale:'zh-CN',...(touch?{hasTouch:true,isMobile:true}:{})});
  const errors=[];
  await context.addInitScript(mode=>{
    if(!sessionStorage.getItem('nav-test-init')){sessionStorage.setItem('nav-test-init','1');localStorage.setItem('list-mode',mode);localStorage.setItem('bridge-language','zh');}
  },listMode);
  await context.route(ORIGIN+'/**',async route=>{
    const request=route.request(),url=new URL(request.url());
    if(url.pathname.startsWith('/api/')){
      const {status,body}=gateway.handle(request.method(),url.pathname,url,request.postData()?request.postDataJSON():undefined);
      return route.fulfill({status,contentType:'application/json',body:JSON.stringify(body)});
    }
    const file=path.join(WEB,url.pathname==='/'?'index.html':decodeURIComponent(url.pathname));
    if(!file.startsWith(WEB)||!fs.existsSync(file)||fs.statSync(file).isDirectory())return route.fulfill({status:404,body:''});
    return route.fulfill({status:200,path:file});
  });
  const page=await context.newPage();
  page.setDefaultTimeout(5000);
  page.on('pageerror',error=>errors.push(error.message));
  trackRequests(page);
  await page.goto(ORIGIN+'/'+hash);
  await page.waitForFunction(()=>!document.getElementById('app').hidden&&document.querySelectorAll('#sessions .session').length>0);
  await settle(page);
  return {page,context,gateway,errors};
}

// 在途请求计数：懒加载脚本与 timeline 首读期间 DOM 可能长时间不变，
// 只看 DOM 会在慢机器（CI）上把「还没打开」误判为稳定。
const inflight=new WeakMap();
function trackRequests(page){
  inflight.set(page,0);
  const done=()=>inflight.set(page,Math.max(0,inflight.get(page)-1));
  page.on('request',()=>inflight.set(page,inflight.get(page)+1));
  page.on('requestfinished',done);page.on('requestfailed',done);
}

// 等异步打开（懒加载、timeline 首读）落地：主线程空闲、没有在途请求，且连续四次 DOM 观测一致才视为稳定。
async function settle(page){
  let last='',same=0;
  for(let i=0;i<80;i++){
    await page.waitForTimeout(50);
    await page.evaluate(()=>new Promise(resolve=>requestIdleCallback(resolve,{timeout:500})));
    const now=JSON.stringify(await observe(page));
    same=now===last&&!inflight.get(page)?same+1:0;
    if(same>=3)return;
    last=now;
  }
}

// 从 DOM 读出第 1/2 节定义的状态，不依赖内部变量。
function observe(page){
  return page.evaluate(()=>{
    const $=id=>document.getElementById(id),shown=node=>!!node&&!node.hidden&&node.getClientRects().length>0;
    const app=$('app'),compact=matchMedia('(max-width:720px)').matches;
    const detailOpen=!compact||app.classList.contains('chat-open')||app.classList.contains('team-open');
    let right='welcome';
    if(detailOpen){
      if(shown($('team-dashboard-page')))right='dashboard';
      else if(shown($('team-run')))right='run:'+($('team-run').querySelector('h1,h2')?.textContent||'').trim();
      else if(shown($('chat')))right=(shown($('team-settings-button'))?'team:':'chat:')+$('chat-title').textContent.trim();
    }
    const tab=$('teams-button').classList.contains('active')?'teams':'chats';
    const selectedChats=[...document.querySelectorAll('#sessions .selected')].map(node=>node.dataset.teamId?'team:'+node.dataset.teamId:node.dataset.id);
    const selectedTeams=[...document.querySelectorAll('#team-sidebar-list .selected')].map(node=>node.querySelector('strong')?.textContent.trim());
    return {tab,right,hash:decodeURIComponent(location.hash),selectedChats,selectedTeams,listVisible:compact?!detailOpen:true};
  });
}

module.exports={browserPath,launch,openApp,observe,settle};
