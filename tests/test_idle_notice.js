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
