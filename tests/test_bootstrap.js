'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');
const {createBootstrap}=require('../web/bootstrap.js');

function setup(language=null){
  const nodes={},listeners=new Map(),timers=[];
  for(const id of ['bootstrap-status','bootstrap-title','bootstrap-message','bootstrap-retry','login','app']){
    const attributes={};nodes[id]={hidden:id==='login'||id==='app'||id==='bootstrap-retry',setAttribute(name,value){attributes[name]=value;},getAttribute:name=>attributes[name]};
  }
  const win={location:{origin:'https://bridge.test',href:'https://bridge.test/',reload(){this.reloaded=true;}},navigator:{language:'zh-CN'},
    localStorage:{getItem:()=>language},setTimeout(callback){timers.push(callback);return timers.length;},clearTimeout(){},
    addEventListener(name,handler){listeners.set(name,handler);},removeEventListener(name){listeners.delete(name);}};
  const doc={readyState:'complete',getElementById:id=>nodes[id]};
  const bootstrap=createBootstrap(win,doc,100);
  return {nodes,win,bootstrap,timers,error:event=>listeners.get('error')?.(event)};
}

test('startup defaults to English until the application is ready',()=>{
  const {nodes,bootstrap}=setup();
  assert.equal(nodes['bootstrap-status'].hidden,false);assert.equal(nodes['bootstrap-status'].getAttribute('aria-busy'),'true');
  assert.equal(nodes['bootstrap-title'].textContent,'Connecting…');assert.equal(nodes['bootstrap-message'].textContent,'Loading the workspace…');assert.equal(nodes['bootstrap-retry'].textContent,'Reload');
  bootstrap.ready();assert.equal(nodes['bootstrap-status'].hidden,true);assert.equal(nodes['bootstrap-status'].getAttribute('aria-busy'),'false');
  assert.equal(nodes.login.hidden,true);assert.equal(nodes.app.hidden,true);
});

test('startup and application translations use the saved language',()=>{
  const {nodes}=setup('zh');
  assert.equal(nodes['bootstrap-title'].textContent,'正在连接…');assert.equal(nodes['bootstrap-message'].textContent,'正在加载工作台，请稍候。');assert.equal(nodes['bootstrap-retry'].textContent,'重新加载');
  const source=readFileSync(require.resolve('../web/i18n.js'),'utf8');
  function load(saved){
    const context={localStorage:{getItem:()=>saved,setItem(){}}};vm.runInNewContext(source+'\nthis.i18n=BridgeI18n;',context);return context.i18n;
  }
  assert.equal(load(null).language(),'en');assert.equal(load(null).t('连接中'),'Connecting');
  assert.equal(load('zh').language(),'zh');assert.equal(load('zh').t('Connecting'),'连接中');
  assert.equal(load('en').language(),'en');
});

test('initial startup markup is English-only',()=>{
  const html=readFileSync(require.resolve('../web/index.html'),'utf8');
  assert.match(html,/<html lang="en">/);assert.match(html,/<h1 id="bootstrap-title">Connecting…<\/h1>/);
  assert.doesNotMatch(html,/正在连接… \/ Connecting…/);assert.doesNotMatch(html,/正在加载工作台，请稍候。 \/ Loading the workspace…/);
});

test('same-origin required resource failure shows a safe retry state in the saved language',()=>{
  const {nodes,win,error}=setup('zh');
  error({target:{tagName:'SCRIPT',src:'https://bridge.test/app.js'},error:{message:'secret stack'}});
  assert.equal(nodes['bootstrap-status'].hidden,false);assert.equal(nodes.login.hidden,true);assert.equal(nodes.app.hidden,true);
  assert.match(nodes['bootstrap-message'].textContent,/重新加载/);assert.doesNotMatch(nodes['bootstrap-message'].textContent,/secret/);
  nodes['bootstrap-retry'].onclick();assert.equal(win.location.reloaded,true);
});

test('external resources do not own startup failure and a late ready still recovers a timeout',()=>{
  const {nodes,bootstrap,timers,error}=setup();
  error({target:{tagName:'SCRIPT',src:'https://cdn.example/app.js'}});assert.equal(nodes['bootstrap-status'].hidden,false);
  assert.equal(nodes['bootstrap-retry'].hidden,true);
  timers[0]();assert.match(nodes['bootstrap-title'].textContent,/timed out/);
  bootstrap.ready();assert.equal(nodes['bootstrap-status'].hidden,true);assert.equal(nodes.login.hidden,true);
});

test('attributable same-origin runtime errors fail without exposing exception text',()=>{
  const {nodes,error}=setup();
  error({target:{},filename:'https://bridge.test/app.js',error:{message:'private detail'}});
  assert.equal(nodes['bootstrap-status'].hidden,false);assert.doesNotMatch(nodes['bootstrap-message'].textContent,/private detail/);
});
