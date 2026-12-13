'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

function inbox(){
  const source=readFileSync(require.resolve('../web/pending-inbox.js'),'utf8');
  const context={BridgeI18n:{t:value=>value,language:()=> 'zh',agentTag:()=>''},document:{createElement:()=>({append(){},dataset:{}}),activeElement:null}};
  vm.runInNewContext(source+'\nthis.BridgePendingInbox=BridgePendingInbox;',context);
  const calls={modal:0,refresh:0,empty:0};
  const dialog={open:false,showModal(){this.open=true;calls.modal++;},close(){this.open=false;},querySelector:()=>({onclick:null,focus(){}})};
  const button={onclick:null},nodes=()=>({textContent:'',hidden:false,replaceChildren(){}});
  const panel=context.BridgePendingInbox.create({button,badge:nodes(),dialog,list:nodes(),status:nodes(),retry:nodes(),
    refresh:()=>{calls.refresh++;},open(){},empty:()=>{calls.empty++;}});
  return{panel,button,dialog,calls};
}

test('a confirmed empty inbox answers with a hint instead of a full-screen panel',()=>{
  const {panel,button,calls}=inbox();
  // 还没读到列表：照常打开面板显示加载中。
  button.onclick();
  assert.deepEqual(calls,{modal:1,refresh:1,empty:0});
  const second=inbox();
  second.panel.received([]);
  second.button.onclick();
  assert.deepEqual(second.calls,{modal:0,refresh:1,empty:1});
  second.panel.received([{kind:'permission',title:'待确认'}]);
  second.button.onclick();
  assert.equal(second.calls.modal,1);
  void panel;
});
