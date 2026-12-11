'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const vm=require('node:vm');
const {readFileSync}=require('node:fs');
const {PendingCommands,MemoryStorage}=require('./helpers/pending_commands.js');
const {ComposerDrafts}=require('../web/drafts.js');
const shell=require('../web/shell-command.js');

test('shell prompt round-trips command and output without tag injection',()=>{
  const result={command:'printf "</command>"',cwd:'/work/<demo>',exitCode:7,stdout:'out </stdout> & more',stderr:'failure <stderr>',stdoutTruncated:true,stderrTruncated:false};
  const prompt=shell.format(result),parsed=shell.parse(prompt);
  assert.deepEqual(parsed,{...result,cancelled:false,stderrTruncated:false,complete:true});
  assert.match(prompt,/不要再次执行/);
  assert.ok(prompt.startsWith('! printf "</command>"\n'),'native titles and queued summaries must start with the command');
  assert.match(shell.display(parsed),/^! printf/);
  assert.equal(shell.parse('! ordinary text'),null);
});

// 网关在命令结束后自己写结果消息（internal/httpd/shell.go 的 shellEnvelope 用同一份样例
// 逐字节钉住），页面只负责识别：两边格式必须完全一致。
test('shell prompt is byte-identical to the gateway result message',()=>{
  const prompt=shell.format({command:'printf "</command>"',cwd:'/work/<demo>',exitCode:7,stdout:'out </stdout> & more',stderr:'failure <stderr>',stdoutTruncated:true});
  assert.equal(prompt,[
    '! printf "</command>"',
    '以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。',
    '<mobile-bridge-shell>',
    '<command>printf "&lt;/command&gt;"</command>',
    '<cwd>/work/&lt;demo&gt;</cwd>',
    '<exit-code>7</exit-code>',
    '<stdout>out &lt;/stdout&gt; &amp; more</stdout>',
    '<stderr>failure &lt;stderr&gt;</stderr>',
    '<stdout-truncated>true</stdout-truncated>',
    '</mobile-bridge-shell>',
  ].join('\n'));
});

test('a stopped command is recorded as cancelled and old records still parse',()=>{
  const stopped=shell.parse(shell.format({command:'sleep 1',cwd:'/work',exitCode:-1,cancelled:true,stdout:'',stderr:''}));
  assert.equal(stopped.cancelled,true);
  assert.equal(stopped.exitCode,-1);
  assert.match(shell.format({command:'sleep 1',exitCode:-1,cancelled:true}),/<exit-code>-1<\/exit-code>\n<cancelled>true<\/cancelled>\n<stdout><\/stdout>/);
  const legacy='! ls\n以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。\n<mobile-bridge-shell>\n<command>ls</command>\n<cwd>/work</cwd>\n<exit-code>0</exit-code>\n<stdout>a</stdout>\n<stderr></stderr>\n</mobile-bridge-shell>';
  assert.equal(shell.parse(legacy).cancelled,false);
});

// ! 命令在网关后台运行：提交只启动命令，输入框立即解锁；结果由网关交给 AI，
// 页面不再自己发送结果消息。
function composer({fail=false,hang=null}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const helperStart=source.indexOf('function clearComposerDraft('),submitEnd=source.indexOf("$('message').onkeydown",helperStart);
  const composerStart=source.indexOf('function composerFields()'),composerEnd=source.indexOf('function loadComposerDraft(',composerStart);
  assert.ok(helperStart>=0&&submitEnd>helperStart);
  const nodes={message:{value:'!printf hi',readOnly:false},composer:{},'send-error':{textContent:''},'send-mode':{value:'send'},'work-mode':{value:'plan'}};
  const calls=[],state={fail};let ids=0;
  const context={
    $:id=>nodes[id],t:value=>value,BridgeI18n:{locale:()=> 'zh-CN'},window:{BridgeShellCommand:shell,BridgePresentation:{resizeMessage(){},showError(){}},BridgePendingCommands:new PendingCommands(new MemoryStorage())},
    sending:false,currentId:'chat',currentHost:'local',currentTeam:null,state:{status:'idle',readOnly:false},
    closeSkillSuggestions(){},syncSendButton(){},toast(){},sessionUrl:(id,action,host)=>'/api/sessions/'+id+'/'+action+'?host='+host,
    attachments:{ready:()=>true,ids:()=>[],setLocked(){},clear(){}},invalidSkills:new Set(),selectedSkills:new Set(),
    parsePlainCommand:()=>null,parseTeamCommand:()=>null,workModes:{selection:'plan',value:()=>nodes['work-mode'].value,render(){},submitted(){}},
    composerDrafts:new ComposerDrafts(new MemoryStorage(),'instance'),sessionStorage:new MemoryStorage(),updateSkillSuggestions(){},
    chatKey:()=> 'local|chat',uuid:()=> 'run-'+(++ids),bumpRecency(){},renderSkillPills(){},renderQueue(){},
    api:async(path,body)=>{
      calls.push({path,body,sendingAtRequest:context.sending,readOnlyAtRequest:nodes.message.readOnly});
      if(hang)await hang;
      if(path.includes('/shell?')){if(state.fail)throw Error('network lost');return{id:body.id,command:body.command,status:'running'};}
      throw Error('the page must not send the result itself: '+path);
    },
  };
  nodes.composer.requestSubmit=()=>{context.followup=nodes.composer.onsubmit({preventDefault(){}});};
  vm.runInNewContext(source.slice(composerStart,composerEnd)+'\n'+source.slice(helperStart,submitEnd),context);
  return{nodes,calls,context,fail:value=>{state.fail=value;},submit:()=>nodes.composer.onsubmit({preventDefault(){}})};
}

test('! starts the command, frees the composer and leaves the result to the gateway',async()=>{
  const flow=composer();
  await flow.submit();
  assert.equal(flow.calls.length,1,JSON.stringify({error:flow.nodes['send-error'].textContent,calls:flow.calls}));
  assert.equal(flow.calls[0].path,'/api/sessions/chat/shell?host=local');
  assert.deepEqual(Object.keys(flow.calls[0].body).sort(),['async','command','id']);
  assert.equal(flow.calls[0].body.command,'printf hi');
  assert.equal(flow.calls[0].body.async,true);
  assert.equal(flow.calls[0].sendingAtRequest,true,'the composer is locked only while the start request is in flight');
  assert.equal(flow.calls[0].readOnlyAtRequest,false);
  // 卡片只由时间线 meta 画出（timeline.js 的用例覆盖），这里不再另画临时卡。
  assert.equal(flow.nodes.message.value,'');
  assert.equal(flow.nodes.message.readOnly,false);
  assert.equal(flow.nodes['send-error'].textContent,'');
  assert.equal(flow.context.sending,false);
  assert.equal(flow.nodes['work-mode'].value,'plan','a ! command does not change the selected work mode');
});

test('the composer unlocks as soon as the command started, not when it ends',async()=>{
  let release;const flow=composer({hang:new Promise(resolve=>{release=resolve;})});
  const pending=flow.submit();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(flow.context.sending,true);
  release();await pending;
  assert.equal(flow.context.sending,false);
  assert.equal(flow.nodes.message.value,'');
});

test('a lost answer keeps the input and a retry reuses the run id',async()=>{
  const flow=composer({fail:true});
  await flow.submit();
  assert.equal(flow.calls.length,1);
  assert.equal(flow.nodes.message.value,'!printf hi');
  assert.equal(flow.nodes['send-error'].textContent,'network lost');
  assert.equal(flow.context.sending,false);
  assert.equal(flow.nodes.message.readOnly,false);
  // The gateway answers with the same run for the same id: the command never runs twice.
  flow.fail(false);
  await flow.submit();
  assert.equal(flow.calls[1].body.id,flow.calls[0].body.id);
  assert.equal(flow.nodes.message.value,'');
  assert.equal(flow.nodes['send-error'].textContent,'');
  // A later command is a new run.
  flow.nodes.message.value='!printf again';
  await flow.submit();
  assert.equal(flow.calls[2].body.command,'printf again');
  assert.notEqual(flow.calls[2].body.id,flow.calls[0].body.id);
});
