'use strict';
// selection.js 的浮条行为：这里用一个最小假 DOM 驱动真实模块，
// 覆盖「出现/不出现/点击后写入输入框」三条主路径，不依赖浏览器。
const test=require('node:test');
const assert=require('node:assert/strict');
const BridgeSelection=require('../web/selection.js');

class FakeElement{
  constructor(tag){
    this.tag=tag;this.tagName=tag.toUpperCase();this.children=[];this.parentElement=null;
    this.className='';this.dataset={};this.style={};this.hidden=false;this.textContent='';
    this.offsetWidth=60;this.offsetHeight=36;this.readOnly=false;this.disabled=false;
    this.value='';this.handlers=new Map();
  }
  append(...nodes){for(const node of nodes){if(node&&typeof node==='object')node.parentElement=this;this.children.push(node);}}
  contains(node){for(let cur=node;cur;cur=cur.parentElement||null)if(cur===this)return true;return false;}
  closest(selector){
    for(const part of selector.split(',')){
      const sel=part.trim();
      for(let cur=this;cur;cur=cur.parentElement||null)if(matches(cur,sel))return cur;
    }
    return null;
  }
  addEventListener(type,handler){if(!this.handlers.has(type))this.handlers.set(type,[]);this.handlers.get(type).push(handler);}
  setAttribute(name,value){this.attributes={...this.attributes,[name]:String(value)};}
  getAttribute(name){return this.attributes?.[name]??null;}
  fire(type,event={}){for(const handler of this.handlers.get(type)||[])handler(event);}
  dispatchEvent(event){this.fire(event.type,event);return true;}
  focus(){this.focused=true;}
  setSelectionRange(start,end){this.selection={start,end};}
  scrollIntoView(){this.scrolled=true;}
  getBoundingClientRect(){return {left:0,top:0,width:0,height:0,right:0,bottom:0};}
}
function matches(node,sel){
  if(sel.startsWith('.'))return node.className.split(/\s+/).includes(sel.slice(1));
  if(sel.startsWith('[')){
    const name=sel.slice(1,-1);
    const key=name.startsWith('data-')?name.slice(5).replace(/-([a-z])/g,(_,letter)=>letter.toUpperCase()):name;
    return key in node.dataset;
  }
  return node.tag===sel;
}
const sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms));

function setup({sameRow=true,insideButton=false,readOnly=false,messageOnly=true,plainContent=false,selectedText='原文内容',actions,onPick}={}){
  const body=new FakeElement('body');
  const messages=new FakeElement('div');
  const row=(key)=>{
    const element=new FakeElement('div');
    element.className='message timeline-row assistant';element.dataset.key=key;
    const content=new FakeElement('div');content.className='message-body';
    const text={nodeType:3,parentElement:content,textContent:'原文内容'};
    content.append(text);element.append(content);
    messages.append(element);
    return {element,content,text};
  };
  const first=row('r1'),second=row('r2');
  let start=first.text,end=(sameRow?first:second).text;
  if(plainContent){
    const content=new FakeElement('div');content.className='plan-content';
    const text={nodeType:3,parentElement:content,textContent:'计划原文'};
    content.append(text);messages.append(content);start=text;end=text;
  }
  if(insideButton){
    const button=new FakeElement('button');button.className='message-copy';button.textContent='复制';
    const label={nodeType:3,parentElement:button,textContent:'复制'};
    button.append(label);first.element.append(button);
    start=label;end=label;
  }
  const range={
    startContainer:start,endContainer:end,
    getBoundingClientRect:()=>({left:40,top:200,width:120,height:18,right:160,bottom:218})
  };
  const selection={
    isCollapsed:false,rangeCount:1,
    toString:()=>selectedText,
    getRangeAt:()=>range,
    removeAllRanges(){this.isCollapsed=true;}
  };
  const listeners=new Map();
  const document={
    body,createElement:tag=>new FakeElement(tag),getElementById:()=>null,
    addEventListener(type,handler){if(!listeners.has(type))listeners.set(type,[]);listeners.get(type).push(handler);},
    emit(type,event={}){for(const handler of listeners.get(type)||[])handler(event);}
  };
  const window={innerWidth:390,innerHeight:844,addEventListener(){},getSelection:()=>selection};
  global.document=document;global.window=window;
  const textarea=new FakeElement('textarea');textarea.readOnly=readOnly;
  const form=new FakeElement('form');form.requestSubmit=()=>{form.submits=(form.submits||0)+1;};form.append(textarea);textarea.form=form;
  const notes=[];
  BridgeSelection.attach({root:messages,textarea,enabled:()=>true,notify:message=>notes.push(message),messageOnly,actions,onPick});
  const bar=body.children[body.children.length-1];
  const button=bar.children[0];
  const executeButton=bar.children.find(item=>item.dataset.action==='execute');
  return {document,selection,textarea,form,bar,button,executeButton,notes,messages};
}

test('选中同一条消息的文字后浮出「评论」',async()=>{
  const env=setup();
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,false);
  assert.equal(env.executeButton.hidden,true);
  assert.equal(env.bar.style.top,'226px');
  assert.equal(env.bar.style.left,'70px');
});

test('跨消息的选区不出现（引用没有唯一归属）',async()=>{
  const env=setup({sameRow:false});
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,true);
});

test('选中操作栏按钮的文字不出现',async()=>{
  const env=setup({insideButton:true});
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,true);
});

test('点「评论」把选区写成引用，并把光标留在引用之后',async()=>{
  const env=setup();
  env.document.emit('selectionchange');
  await sleep(220);
  env.bar.fire('pointerdown');
  env.selection.isCollapsed=true;
  env.document.emit('selectionchange');
  env.bar.fire('click',{target:env.button});
  assert.equal(env.textarea.value,'> 原文内容\n\n');
  assert.equal(env.textarea.selection.start,env.textarea.value.length);
  assert.equal(env.bar.hidden,true);
});

test('已有草稿时引用接在草稿之后',async()=>{
  const env=setup();
  env.textarea.value='先帮我看看这段';
  env.document.emit('selectionchange');
  await sleep(220);
  env.bar.fire('click',{target:env.button});
  assert.equal(env.textarea.value,'先帮我看看这段\n\n> 原文内容\n\n');
});

test('计划正文无需消息行身份也能生成选区引用',async()=>{
  const env=setup({messageOnly:false,plainContent:true});
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,false);
  env.bar.fire('click',{target:env.button});
  assert.equal(env.textarea.value,'> 原文内容\n\n');
});

test('只读会话只提示，不往输入框里塞文字',async()=>{
  const env=setup({readOnly:true});
  env.document.emit('selectionchange');
  await sleep(220);
  env.bar.fire('click',{target:env.button});
  assert.equal(env.textarea.value,'');
  assert.deepEqual(env.notes,['这条聊天当前只读，不能引用评论']);
});

test('计划卡片的自定义动作把选区交给调用方，不写输入框',async()=>{
  const picks=[];
  const env=setup({messageOnly:false,plainContent:true,actions:[{key:'comment',label:'批注'},{key:'delete',label:'建议删除'}],onPick:(picked,key)=>picks.push([picked.text,key])});
  assert.deepEqual(env.bar.children.map(button=>button.dataset.i18n),['批注','建议删除']);
  // 浮条晚于页面首次 apply() 创建：按钮文字必须在创建时就写好，不能是空白。
  assert.deepEqual(env.bar.children.map(button=>button.textContent),['批注','建议删除']);
  env.document.emit('selectionchange');
  await sleep(220);
  env.bar.fire('click',{target:env.bar.children[1]});
  assert.deepEqual(picks,[['原文内容','delete']]);
  assert.equal(env.textarea.value,'');
  assert.equal(env.selection.isCollapsed,true);
  assert.equal(env.bar.hidden,true);
});

test('完整 ! 命令同时显示评论和执行，点击执行等同于输入并提交',async()=>{
  const env=setup({selectedText:'  ! git status  \n'});
  let inputs=0;env.textarea.addEventListener('input',()=>inputs++);
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.button.hidden,false);
  assert.equal(env.executeButton.hidden,false);
  assert.equal(env.executeButton.textContent,'执行');
  env.bar.fire('click',{target:env.executeButton});
  assert.equal(env.textarea.value,'! git status');
  assert.equal(inputs,1);
  assert.equal(env.form.submits,1);
  assert.equal(env.selection.isCollapsed,true);
  assert.equal(env.bar.hidden,true);
});

test('裸感叹号不提供执行按钮',async()=>{
  const env=setup({selectedText:'!  \n'});
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,false);
  assert.equal(env.executeButton.hidden,true);
});

test('截断的长命令不提供执行按钮，避免运行不完整内容',async()=>{
  const env=setup({selectedText:'!'+ 'x'.repeat(4000)});
  env.document.emit('selectionchange');
  await sleep(220);
  assert.equal(env.bar.hidden,false);
  assert.equal(env.button.hidden,false);
  assert.equal(env.executeButton.hidden,true);
});

test('只读会话的命令选区只提示，不提交表单',async()=>{
  const env=setup({selectedText:'! git status',readOnly:true});
  env.document.emit('selectionchange');
  await sleep(220);
  env.bar.fire('click',{target:env.executeButton});
  assert.equal(env.form.submits||0,0);
  assert.deepEqual(env.notes,['这条聊天当前只读，不能执行命令']);
});
