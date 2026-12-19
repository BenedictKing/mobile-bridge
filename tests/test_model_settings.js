'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

function loadPicker({catalog,error,view={agent:'codex',executionTarget:'cli',executionOwner:'',connected:false,model:'gpt-6.2-astra',effort:'xhigh'}}){
  const ids=['model-button','model-form','model-error','model-description','model-select','model-save','model-dialog','custom-model-label','custom-model','effort-select','fast-mode-control','fast-mode-enabled','fast-mode-status','model-wrapper'];
  const nodes=Object.fromEntries(ids.map(id=>[id,{
    value:'',textContent:'',disabled:false,hidden:false,open:false,classes:new Set(),
    classList:{toggle(name,on){const set=this.owner.classes;on?set.add(name):set.delete(name);}},
    replaceChildren(...choices){this.choices=choices;this.value=choices[0]?.value||'';},
    showModal(){this.open=true;},close(){this.open=false;},
  }]));
  for(const node of Object.values(nodes))node.classList.owner=node;
  const $=id=>nodes[id];
  $('model-form').querySelectorAll=()=>['model-select','custom-model','effort-select','fast-mode-enabled','model-save'].map($);
  const requests=[];let reject=false;
  const app=readFileSync(require.resolve('../web/app.js'),'utf8');
  const fast=readFileSync(require.resolve('../web/fast-mode.js'),'utf8');
  const start=app.indexOf('function canApplyModelSettings'),end=app.indexOf('function skillSelectionLimit',start);
  const runtime=app.slice(app.indexOf('function usesDesktopRuntime'),app.indexOf('function renderState'));
  vm.runInNewContext(fast+`\nconst fastModeControl=new FastModeControl({root:$('fast-mode-control'),input:$('fast-mode-enabled'),status:$('fast-mode-status'),canApply:canApplyModelSettings});\n`+runtime+app.slice(start,end),{
    $,Option:class{constructor(text,value){Object.assign(this,{text,value});}},t:value=>value,toast:()=>{},BridgeI18n:{t:value=>value},
    modelRequest:0,modelTarget:null,modelSaving:false,state:view,currentId:'test-chat',currentHost:'local',
    chatKey:(id='test-chat',host='local')=>host+'|'+id,sessionUrl:(id,action,host)=>`/api/sessions/${id}/${action}?host=${host}`,
    catalogData:{models:catalog?.models||[]},catalogResults:{models:catalog},
    loadCatalogKind:async()=>{if(error)throw error;return catalog;},
    api:async(url,body)=>{
      requests.push({url,body:JSON.parse(JSON.stringify(body))});
      if(reject)throw Error('运行时拒绝该模型');
      return {confirmed:true};
    },
  });
  return {$,requests,reject:value=>{reject=value;},submit:()=>$('model-form').onsubmit({preventDefault(){}})};
}

test('a history-only gateway chat can submit the custom model missing from its API catalog',async()=>{
  const {$,requests,reject,submit}=loadPicker({catalog:{modelSource:'api',models:[{id:'listed',name:'Listed',efforts:['medium']}]}});
  await $('model-button').onclick();
  assert.equal($('model-select').value,'__custom__');
  assert.equal($('custom-model').value,'gpt-6.2-astra');
  assert.equal($('model-error').textContent,'');
  $('custom-model').value='  ';$('custom-model').oninput();
  assert.equal($('model-save').disabled,true);
  await submit();assert.equal(requests.length,0);
  $('custom-model').value='  gpt-6.2-astra  ';$('custom-model').oninput();
  assert.equal($('model-save').disabled,false);
  reject(true);await submit();
  assert.equal($('model-dialog').open,true);
  assert.match($('model-error').textContent,/运行时拒绝/);
  assert.equal($('model-save').disabled,false);
  assert.equal($('custom-model').value,'  gpt-6.2-astra  ');
  reject(false);await submit();
  assert.deepEqual(requests[1],{url:'/api/sessions/test-chat/settings?host=local',body:{model:'gpt-6.2-astra',effort:'xhigh'}});
  assert.equal($('model-dialog').open,false);
});

test('an unavailable catalog still allows a manual Codex ID without bypassing read-only mode',async()=>{
  const error=Error('模型目录超时');
  const manual=loadPicker({error});
  await manual.$('model-button').onclick();
  assert.equal(manual.$('model-select').value,'__custom__');
  assert.equal(manual.$('model-save').disabled,false);
  assert.equal(manual.$('model-error').textContent,error.message);
  const readOnly=loadPicker({error,view:{agent:'codex',executionTarget:'cli',executionOwner:'',connected:false,model:'custom',readOnly:true}});
  await readOnly.$('model-button').onclick();await readOnly.submit();
  assert.equal(readOnly.$('model-save').disabled,true);
  assert.deepEqual(readOnly.requests,[]);
  const desktop=loadPicker({error,view:{agent:'codex',executionTarget:'desktop',executionOwner:'',connected:false,model:'custom'}});
  await desktop.$('model-button').onclick();
  assert.equal(desktop.$('model-save').disabled,true);
});

test('persistent is a Codex effort, respecting explicit model capabilities',async()=>{
  const {$,submit,requests}=loadPicker({catalog:{models:[{id:'limited',efforts:['high']},{id:'capable',efforts:['high','persistent']}]}});
  await $('model-button').onclick();
  const hasPersistent=()=>$('effort-select').choices.some(item=>item.value==='persistent');
  const hasMax=()=>$('effort-select').choices.some(item=>item.value==='max');
  assert.equal(hasPersistent(),true);
  assert.equal(hasMax(),true);
  $('model-select').value='limited';$('model-select').onchange();assert.equal(hasPersistent(),false);
  assert.equal(hasMax(),false);
  $('model-select').value='capable';$('model-select').onchange();assert.equal(hasPersistent(),true);
  assert.equal(hasMax(),false);
  $('effort-select').value='persistent';await submit();
  assert.deepEqual(requests[0].body,{model:'capable',effort:'persistent'});
});

test('gpt-6.3-astra submits and reopens the max effort without catalog metadata',async()=>{
  const view={agent:'codex',executionTarget:'cli',model:'gpt-6.3-astra',effort:'xhigh'};
  const {$,submit,requests}=loadPicker({catalog:{models:[]},view});
  await $('model-button').onclick();
  $('effort-select').value='max';await submit();
  assert.deepEqual(requests[0].body,{model:'gpt-6.3-astra',effort:'max'});
  view.effort='max';await $('model-button').onclick();
  assert.equal($('effort-select').value,'max');
});

test('Claude preselects the advertised alias instead of the transcript model ID and shows wrapper state',async()=>{
  const wrapper={package:'@agentclientprotocol/claude-agent-acp',installed:'0.113.0',wanted:'latest',state:'failed',message:'升级到 0.118.1 失败，继续使用 0.113.0：npm ERR!'};
  const {$,requests,submit}=loadPicker({
    catalog:{models:[{id:'default',name:'Default',efforts:['high','xhigh']},{id:'opus',name:'Opus',efforts:['high','xhigh']}],currentModel:'opus',customModels:false,wrapper},
    view:{agent:'claude',connected:true,model:'claude-opus-5-5',effort:'xhigh'},
  });
  await $('model-button').onclick();
  assert.equal($('model-select').value,'opus');
  assert.equal($('model-select').choices.some(item=>item.value==='__custom__'),false);
  assert.equal($('custom-model-label').hidden,true);
  assert.equal($('model-wrapper').hidden,false);
  assert.match($('model-wrapper').textContent,/0\.113\.0.*升级到 0\.118\.1 失败/);
  assert.equal($('model-wrapper').classes.has('error'),true);
  $('effort-select').value='high';await submit();
  assert.deepEqual(requests[0].body,{model:'opus',effort:'high'});
});

test('an agent that accepts custom models keeps the custom entry for its unlisted current model',async()=>{
  const {$}=loadPicker({
    catalog:{models:[{id:'default',name:'Default',efforts:['high']}],currentModel:'claude-opus-5-5',customModels:true},
    view:{agent:'claude',connected:true,model:'claude-opus-5-5',effort:'high'},
  });
  await $('model-button').onclick();
  assert.equal($('model-select').value,'__custom__');
  assert.equal($('custom-model').value,'claude-opus-5-5');
  assert.equal($('model-wrapper').hidden,true);
});
