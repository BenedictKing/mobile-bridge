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
  assert.deepEqual(parsed,{...result,stderrTruncated:false,complete:true});
  assert.match(prompt,/不要再次执行/);
  assert.ok(prompt.startsWith('! printf "</command>"\n'),'native titles and queued summaries must start with the command');
  assert.match(shell.display(parsed),/^! printf/);
  assert.equal(shell.parse('! ordinary text'),null);
});

function composer({active=false,fail=false}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const helperStart=source.indexOf('function clearComposerDraft('),submitEnd=source.indexOf("$('message').onkeydown",helperStart);
  const composerStart=source.indexOf('function composerFields()'),composerEnd=source.indexOf('function loadComposerDraft(',composerStart);
  assert.ok(helperStart>=0&&submitEnd>helperStart);
  const nodes={message:{value:'!printf hi',readOnly:false},composer:{},'send-error':{textContent:''},'send-mode':{value:'send'},'work-mode':{value:'goal'}};
  const calls=[],result={command:'printf hi',cwd:'/work',exitCode:0,stdout:'hi\n',stderr:'',stdoutTruncated:false,stderrTruncated:false};
  const context={
    $:id=>nodes[id],t:value=>value,BridgeI18n:{locale:()=> 'zh-CN'},window:{BridgeShellCommand:shell,BridgePresentation:{resizeMessage(){},showError(){}},BridgePendingCommands:new PendingCommands(new MemoryStorage())},
    sending:false,currentId:'chat',currentHost:'local',currentTeam:null,state:{status:active?'active':'idle',readOnly:false},
    closeSkillSuggestions(){},syncSendButton(){},toast(){},sessionUrl:(id,action,host)=>'/api/sessions/'+id+'/'+action+'?host='+host,
    attachments:{ready:()=>true,ids:()=>[],setLocked(){},clear(){}},invalidSkills:new Set(),selectedSkills:new Set(),
    parsePlainCommand:()=>null,parseTeamCommand:()=>null,workModes:{selection:'goal',value:()=>nodes['work-mode'].value,render(){},submitted(){}},
    composerDrafts:new ComposerDrafts(new MemoryStorage(),'instance'),sessionStorage:new MemoryStorage(),updateSkillSuggestions(){},
    chatKey:()=> 'local|chat',uuid:()=> 'request-1',bumpRecency(){},renderSkillPills(){},renderQueue(){},
    api:async(path,body)=>{calls.push({path,body});if(path.includes('/shell?')){if(fail)throw Error('network lost');return result;}return{status:active?'queued':'accepted'};},
  };
  nodes.composer.requestSubmit=()=>{context.followup=nodes.composer.onsubmit({preventDefault(){}});};
  vm.runInNewContext(source.slice(composerStart,composerEnd)+'\n'+source.slice(helperStart,submitEnd),context);
  return{nodes,calls,context,result};
}

test('! executes first and then sends the exact record through the normal composer',async()=>{
  const flow=composer({active:true});
  await flow.nodes.composer.onsubmit({preventDefault(){}});await flow.context.followup;
  assert.equal(flow.calls.length,2,JSON.stringify({error:flow.nodes['send-error'].textContent,value:flow.nodes.message.value,calls:flow.calls}));
  assert.equal(flow.calls[0].path,'/api/sessions/chat/shell?host=local');
  assert.equal(flow.calls[0].body.command,'printf hi');
  assert.equal(Object.keys(flow.calls[0].body).length,1);
  assert.equal(flow.calls[1].path,'/api/sessions/chat/send?host=local');
  assert.deepEqual(shell.parse(flow.calls[1].body.text),{...flow.result,complete:true});
  assert.equal(flow.calls[1].body.mode,'queue');
  assert.equal(flow.calls[1].body.workMode,'default');
  assert.equal(flow.nodes.message.value,'');
});

test('a transport failure does not send or silently execute a replacement command',async()=>{
  const flow=composer({fail:true});
  await flow.nodes.composer.onsubmit({preventDefault(){}});
  assert.equal(flow.calls.length,1);
  assert.equal(flow.context.followup,undefined);
  assert.equal(flow.nodes.message.value,'!printf hi');
  assert.equal(flow.nodes['send-error'].textContent,'network lost');
});
