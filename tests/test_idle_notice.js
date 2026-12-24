'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

const app=readFileSync(require.resolve('../web/app.js'),'utf8');
const runtime=app.slice(app.indexOf('function usesDesktopRuntime'),app.indexOf('function renderState'));
const context={};
vm.runInNewContext(runtime+'\nthis.idleConnectsOnSend=idleConnectsOnSend;',context);
const {idleConnectsOnSend}=context;

test('发送即自动连接的空闲聊天不占横幅，只走输入框提示', ()=>{
  assert.equal(idleConnectsOnSend({agent:'claude',connected:false}),true);
  assert.equal(idleConnectsOnSend({agent:'codex',executionTarget:'cli',connected:false}),true);
  assert.equal(idleConnectsOnSend({agent:'codex',executionTarget:'cli',connected:false,writerReleased:true}),true);
});

test('连接中、失败、只读、归档、桌面执行方与终端仍保留横幅', ()=>{
  const idle={agent:'claude',connected:false};
  assert.equal(idleConnectsOnSend({...idle,connected:true}),false);
  assert.equal(idleConnectsOnSend({...idle,activating:true}),false);
  assert.equal(idleConnectsOnSend({...idle,connecting:true}),false);
  assert.equal(idleConnectsOnSend({...idle,connectionError:'ACP 启动失败'}),false);
  assert.equal(idleConnectsOnSend({...idle,readOnly:true}),false);
  assert.equal(idleConnectsOnSend({...idle,archived:true}),false);
  assert.equal(idleConnectsOnSend({agent:'codex',executionTarget:'desktop',connected:false}),false);
  assert.equal(idleConnectsOnSend(idle,{desktopQueue:true}),false);
  assert.equal(idleConnectsOnSend(idle,{terminal:true}),false);
});

test('空闲提示接入输入框占位文字并有英文翻译', ()=>{
  assert.match(app,/composerHint=idleAutoConnect\?'继续这条聊天，发送时自动连接…':'继续这条聊天…'/);
  assert.match(app,/\(view\.connected\|\|idleTeamLead\|\|idleAutoConnect\)&&!migrationText/);
  const i18n=readFileSync(require.resolve('../web/i18n.js'),'utf8');
  assert.match(i18n,/"继续这条聊天，发送时自动连接…": "Continue this chat — connects on send…"/);
});

test('终端里的 Claude 在等用户时，已连接的聊天也显示提示且不提供重新连接', ()=>{
  const line=app.split('\n').find(text=>text.startsWith('const migrationText=migrationNotice('));
  const statement=line.slice(0,line.indexOf('const closeMigration='));
  const render=view=>{
    const nodes={};
    vm.runInNewContext(statement,{view,nodes,$:id=>nodes[id]??={},t:text=>text,migrationNotice:()=>'',agentName:'Claude',
      idleTeamLead:false,idleAutoConnect:false,desktopRuntime:false,desktopQueue:false,terminal:false});
    return nodes;
  };
  const waiting=render({connected:true,terminalWaiting:true});
  assert.equal(waiting.notice.hidden,false);
  assert.equal(waiting.reconnect.hidden,true);
  assert.match(waiting['notice-text'].textContent,/请回电脑处理/);
  assert.ok(readFileSync(require.resolve('../web/i18n.js'),'utf8').includes('"'+waiting['notice-text'].textContent+'": "'));
  const normal=render({connected:true});
  assert.equal(normal.notice.hidden,true);
  assert.equal(normal.reconnect.hidden,false);
  assert.equal(render({connected:true,terminalWaiting:true,archived:true}).notice.hidden,true);
});

test('打开聊天只预读模型目录，打开模型对话框才完整读取', async()=>{
  const start=app.indexOf('async function loadCatalogKind('),source=app.slice(start,app.indexOf('\nfunction resetSkillCatalog',start));
  const paths=[],context={currentId:'s1',currentHost:'local',t:text=>text,encodeURIComponent,
    catalogData:{models:null},catalogResults:{models:null},catalogTasks:{models:null},
    api:async path=>{paths.push(path);return path.includes('preview=1')?{models:[],deferred:true}:{models:[{id:'opus'}]};}};
  vm.runInNewContext(source+'\nthis.load=loadCatalogKind;',context);
  const preview=context.load('models',false,true),dialog=context.load('models');
  assert.equal((await preview).deferred,true);
  assert.equal((await dialog).models[0].id,'opus');
  assert.deepEqual(paths,['/api/sessions/s1/catalog?kind=models&preview=1','/api/sessions/s1/catalog?kind=models']);
  await context.load('models');
  assert.equal(paths.length,2);
});
