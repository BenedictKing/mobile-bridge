'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');

class Node {
  constructor(tag){this.tag=tag;this.children=[];this.dataset={};this.attributes={};this.listeners={};this.textContent='';this.className='';
    const classes=new Set();this.classList={add:name=>classes.add(name),remove:name=>classes.delete(name),contains:name=>classes.has(name)};}
  append(...nodes){this.children.push(...nodes);}
  replaceChildren(...nodes){this.children=nodes;}
  setAttribute(name,value){this.attributes[name]=value;}
  addEventListener(kind,handler){(this.listeners[kind]??=[]).push(handler);}
  contains(){return false;}
}
global.document={createElement:tag=>new Node(tag)};
global.BridgeI18n={t:value=>value};
global.BridgeIcons={close:()=>new Node('svg')};
global.uuid=()=>Math.random().toString(16).slice(2);
const {ChatAttachments}=require('../web/attachments.js');

// 模拟 FileSystemEntry：readEntries 分批返回，最后一批为空。
const fileEntry=(name,size=4)=>({name,isFile:true,isDirectory:false,file:done=>done({name,size})});
const dirEntry=(name,children,batch=2)=>({name,isFile:false,isDirectory:true,createReader(){
  let offset=0;return {readEntries:done=>{const rows=children.slice(offset,offset+batch);offset+=batch;setTimeout(()=>done(rows));}};
}});
const item=entry=>({kind:'file',webkitGetAsEntry:()=>entry});

function setup(){
  const drop=new Node('section'),uploaded=[];
  const attachments=new ChatAttachments({root:new Node('div'),button:new Node('button'),input:new Node('input'),drop,
    upload:async(key,id,file)=>{uploaded.push(file.name);return {};}});
  attachments.open('local|sess');
  const fire=dataTransfer=>{for(const handler of drop.listeners.drop)handler({dataTransfer:{types:['Files'],...dataTransfer},preventDefault(){}});};
  return {attachments,uploaded,fire};
}
const settle=()=>new Promise(resolve=>setTimeout(resolve,20));

test('dropping a folder attaches the files inside it',async()=>{
  const {attachments,uploaded,fire}=setup();
  const folder=dirEntry('src',[fileEntry('b.js'),fileEntry('.env'),fileEntry('empty.txt',0),dirEntry('lib',[fileEntry('c.js')]),fileEntry('a.js'),dirEntry('.git',[fileEntry('HEAD')])]);
  fire({items:[item(folder)],files:[{name:'src',size:96}]});
  await settle();
  // 目录内按名称排序，跳过隐藏项与空文件，子目录递归展开。
  assert.deepEqual(attachments.rows.map(row=>row.name),['a.js','b.js','c.js']);
  assert.equal(attachments.error,'');
  assert.deepEqual(uploaded.sort(),['a.js','b.js','c.js']);
});

test('dropping a folder mixed with files keeps both',async()=>{
  const {attachments,fire}=setup();
  fire({items:[item(fileEntry('notes.md')),item(dirEntry('docs',[fileEntry('guide.md')]))],files:[]});
  await settle();
  assert.deepEqual(attachments.rows.map(row=>row.name),['notes.md','guide.md']);
});

test('dropping a folder over the per-message limit reports it without adding anything',async()=>{
  const {attachments,fire}=setup();
  fire({items:[item(dirEntry('big',Array.from({length:30},(_,i)=>fileEntry('f'+i+'.txt'))))],files:[]});
  await settle();
  assert.equal(attachments.rows.length,0);
  assert.equal(attachments.error,'每条消息最多添加 10 个不同附件');
});

test('dropping an empty folder explains there is nothing to attach',async()=>{
  const {attachments,fire}=setup();
  fire({items:[item(dirEntry('empty',[]))],files:[]});
  await settle();
  assert.equal(attachments.rows.length,0);
  assert.equal(attachments.error,'文件夹中没有可添加的文件');
});

test('plain file drops still use dataTransfer.files',()=>{
  const {attachments,fire}=setup();
  fire({items:[item(fileEntry('a.png'))],files:[{name:'a.png',size:8}]});
  assert.deepEqual(attachments.rows.map(row=>row.name),['a.png']);
});
