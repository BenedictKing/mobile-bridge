'use strict';
// 未发送的附件草稿：关掉页面后仍在、过期时说明、空聊天换新时跟着走。
const test=require('node:test');
const assert=require('node:assert/strict');

class Node{
  constructor(tag){this.tag=tag;this.children=[];this.dataset={};this.attributes={};this.textContent='';this.className='';}
  append(...nodes){this.children.push(...nodes);}
  replaceChildren(...nodes){this.children=nodes;}
  setAttribute(name,value){this.attributes[name]=value;}
  addEventListener(){}
}
const storage=()=>{const map=new Map();return {map,get length(){return map.size;},key:index=>[...map.keys()][index]??null,getItem:key=>map.get(key)??null,setItem:(key,value)=>map.set(key,String(value)),removeItem:key=>map.delete(key)};};
global.document={createElement:tag=>new Node(tag)};
global.BridgeI18n={t:value=>value};
global.BridgeIcons={close:()=>new Node('svg')};
let counter=0;global.uuid=()=>'id-'+(++counter);
const {ChatAttachments}=require('../web/attachments.js');

const settle=()=>new Promise(resolve=>setTimeout(resolve,10));
const file=name=>({name,size:4});
// 每次 page() 相当于重新打开页面：内存清空，localStorage 沿用，sessionStorage 归标签页所有。
function page(store,options={}){
  const uploads=[],root=new Node('div');
  const attachments=new ChatAttachments({root,button:new Node('button'),input:new Node('input'),store,
    upload:async(key,id,value,folder)=>{uploads.push([key,folder?folder.name+'/'+folder.path:value.name]);return folder?{id,name:folder.name,size:4,folder:true,files:1}:{id,name:value.name,size:value.size};},...options});
  attachments.configure('gateway');
  return {attachments,uploads,root};
}

test('attachments of an unsent draft survive closing the page',async()=>{
  const store=storage();global.sessionStorage=storage();
  const first=page(store);
  first.attachments.open('local|chat');first.attachments.add([file('截屏.png'),file('说明.md')]);await settle();
  const ids=first.attachments.ids();
  global.sessionStorage=storage();
  const asked=[],second=page(store,{available:async(key,list)=>{asked.push([key,[...list]]);return list;}});
  second.attachments.open('local|chat');await settle();
  assert.deepEqual(second.attachments.rows.map(row=>[row.id,row.name,row.status]),[[ids[0],'截屏.png','ready'],[ids[1],'说明.md','ready']]);
  assert.deepEqual(asked,[['local|chat',ids]]);
  assert.equal(second.attachments.expired,'');

  second.attachments.clear('local|chat',ids);
  assert.equal(store.map.size,0,'sent attachments leave nothing behind');
  const other=page(store);other.attachments.configure('another-gateway');other.attachments.open('local|chat');
  assert.deepEqual(other.attachments.rows,[]);
});

test('expired attachments are named instead of failing at send time',async()=>{
  const store=storage();global.sessionStorage=storage();
  const first=page(store);first.attachments.open('local|chat');first.attachments.add([file('旧图.png'),file('留下.md')]);await settle();
  const [,kept]=first.attachments.ids();
  const second=page(store,{available:async()=>[kept]});
  second.attachments.open('local|chat');await settle();
  assert.deepEqual(second.attachments.ids(),[kept]);
  assert.equal(second.root.hidden,false);
  assert.ok(second.root.children.some(node=>node.textContent==='部分附件已过期，请重新添加：旧图.png'));
  assert.deepEqual(JSON.parse([...store.map.values()][0]).map(row=>row.name),['留下.md']);
  second.attachments.add([file('旧图.png')]);
  assert.equal(second.attachments.expired,'','adding a file answers the notice');
  // 断网或旧网关答不上来时不能当成过期。
  const offline=page(store,{available:async()=>{throw Error('offline');}});
  offline.attachments.open('local|chat');await settle();
  assert.ok(offline.attachments.ids().includes(kept));
});

test('a draft kept by the previous version moves out of the tab',()=>{
  const store=storage();global.sessionStorage=storage();
  sessionStorage.setItem('attachments:local|chat',JSON.stringify([{id:'old',name:'a.txt',size:1}]));
  const {attachments}=page(store);attachments.open('local|chat');
  assert.deepEqual(attachments.ids(),['old']);
  assert.equal(sessionStorage.getItem('attachments:local|chat'),null);
  assert.equal(store.map.size,1);
});

test('a replaced empty chat takes its attachments along',async()=>{
  const store=storage();global.sessionStorage=storage();
  const adopted=[];
  const {attachments,uploads}=page(store,{adopt:async(from,to,ids)=>{adopted.push([from,to,[...ids]]);return ids.slice(0,1);}});
  attachments.open('local|old');attachments.add([file('a.png'),file('b.md')]);await settle();
  const [first,second]=attachments.ids();
  attachments.rows.push({id:'restored',name:'只剩记录.pdf',size:9,status:'ready'},{id:'failed',name:'c.txt',size:4,file:file('c.txt'),status:'failed',error:'网络中断'});
  const lost=await attachments.move('local|old','local|new');
  attachments.open('local|new');await settle();
  assert.deepEqual(adopted,[['local|old','local|new',[first,second,'restored']]]);
  assert.deepEqual(lost,['只剩记录.pdf']);
  assert.deepEqual(attachments.rows.map(row=>[row.name,row.status]),[['a.png','ready'],['b.md','ready'],['c.txt','ready']]);
  assert.equal(attachments.rows[0].id,first,'adopted uploads keep their id');
  assert.notEqual(attachments.rows[1].id,second);
  assert.deepEqual(uploads.slice(2),[['local|new','b.md'],['local|new','c.txt']]);
  assert.deepEqual([...store.map.keys()].map(key=>JSON.parse(key.slice('attachments-v2:'.length))),[['gateway','local|new']]);
});

test('logging out forgets the drafts of every chat',async()=>{
  const store=storage();global.sessionStorage=storage();store.setItem('list-mode','recent');
  const {attachments}=page(store);
  for(const key of ['local|one','local|two']){attachments.open(key);attachments.add([file('a.txt')]);}
  await settle();
  attachments.forget();
  assert.deepEqual([...store.map.keys()],['list-mode']);
  assert.deepEqual(attachments.rows,[]);
});
