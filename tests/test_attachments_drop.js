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
global.sessionStorage={store:{},getItem(k){return this.store[k]??null;},setItem(k,v){this.store[k]=v;}};
let counter=0;global.uuid=()=>'id-'+(++counter);
const {ChatAttachments}=require('../web/attachments.js');

// 模拟 FileSystemEntry：readEntries 分批返回，最后一批为空。
const fileEntry=(name,size=4)=>({name,isFile:true,isDirectory:false,file:done=>done({name,size})});
const dirEntry=(name,children,batch=2)=>({name,isFile:false,isDirectory:true,createReader(){
  let offset=0;return {readEntries:done=>{const rows=children.slice(offset,offset+batch);offset+=batch;setTimeout(()=>done(rows));}};
}});
const item=entry=>({kind:'file',webkitGetAsEntry:()=>entry});

function setup({fail}={}){
  sessionStorage.store={};
  const drop=new Node('section'),calls=[];
  const attachments=new ChatAttachments({root:new Node('div'),button:new Node('button'),input:new Node('input'),drop,
    upload:async(key,id,file,folder)=>{
      if(fail&&fail(file,folder)){throw Error('网络中断');}
      calls.push({id,name:folder?.name||file.name,path:folder?.path});
      return folder?{id,name:folder.name,size:1,folder:true,files:calls.filter(c=>c.id===id).length}:{id,name:file.name,size:file.size};
    }});
  attachments.open('local|sess');
  const fire=dataTransfer=>{for(const handler of drop.listeners.drop)handler({dataTransfer:{types:['Files'],...dataTransfer},preventDefault(){}});};
  return {attachments,calls,fire};
}
const settle=()=>new Promise(resolve=>setTimeout(resolve,30));

test('dropping a folder attaches it as one folder that keeps its structure',async()=>{
  const {attachments,calls,fire}=setup();
  const folder=dirEntry('src',[fileEntry('b.js'),fileEntry('.env'),fileEntry('__init__.py',0),dirEntry('lib',[fileEntry('c.js')]),fileEntry('a.js'),dirEntry('.git',[fileEntry('HEAD')])]);
  fire({items:[item(folder)],files:[{name:'src',size:96}]});
  await settle();
  assert.equal(attachments.rows.length,1);
  const [row]=attachments.rows;
  assert.equal(row.name,'src');assert.equal(row.folder,true);assert.equal(row.status,'ready');assert.equal(row.files,4);
  assert.equal(row.items,undefined,'File handles are dropped once uploaded');
  // 隐藏项被跳过，空文件保留，子目录路径相对文件夹根，均归到同一个附件 id。
  assert.deepEqual(calls.map(c=>c.path),['__init__.py','a.js','b.js','lib/c.js']);
  assert.ok(calls.every(c=>c.id===row.id&&c.name==='src'));
  assert.deepEqual(attachments.ids(),[row.id]);
  assert.deepEqual(JSON.parse(sessionStorage.getItem('attachments:local|sess')).map(r=>[r.name,r.folder,r.files]),[['src',true,4]]);
});

test('a folder dropped with loose files counts as one attachment next to them',async()=>{
  const {attachments,fire}=setup();
  fire({items:[item(fileEntry('notes.md')),item(dirEntry('docs',[fileEntry('guide.md'),fileEntry('faq.md')]))],files:[]});
  await settle();
  assert.deepEqual(attachments.rows.map(row=>[row.name,!!row.folder]),[['notes.md',false],['docs',true]]);
});

test('a failed folder upload resumes from the first missing file on retry',async()=>{
  let broken=true;
  const {attachments,calls,fire}=setup({fail:(file)=>broken&&file.name==='b.txt'});
  fire({items:[item(dirEntry('data',[fileEntry('a.txt'),fileEntry('b.txt'),fileEntry('c.txt')]))],files:[]});
  await settle();
  const [row]=attachments.rows;
  assert.equal(row.status,'failed');assert.equal(row.done,1);assert.equal(attachments.ready(),false);
  broken=false;row.status='pending';await attachments.uploadPending(attachments.key,attachments.rows);
  assert.equal(row.status,'ready');
  assert.deepEqual(calls.map(c=>c.path),['a.txt','b.txt','c.txt']);
});

test('folder limits and empty folders are reported without adding anything',async()=>{
  for(const [children,error] of [
    [[],'文件夹中没有可添加的文件'],
    [Array.from({length:1001},(_,i)=>fileEntry('f'+i)),'文件夹最多包含 1000 个文件'],
    [[fileEntry('huge.bin',21*1024*1024)],'文件夹中的每个文件不能超过 20 MB'],
  ]){
    const {attachments,fire}=setup();
    fire({items:[item(dirEntry('box',children,500))],files:[]});
    await settle();
    assert.equal(attachments.rows.length,0);
    assert.equal(attachments.error,error);
  }
});

test('plain file drops still use dataTransfer.files',()=>{
  const {attachments,fire}=setup();
  fire({items:[item(fileEntry('a.png'))],files:[{name:'a.png',size:8}]});
  assert.deepEqual(attachments.rows.map(row=>row.name),['a.png']);
});
