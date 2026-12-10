'use strict';
// markdown.js 用真实 markdown-it 渲染 Lead 动作信封：合法块成卡片、代码里的协议示例保持原文，
// 复制按钮的代码块序号与渲染同一切片对齐，没有信封的消息渲染结果不变。
const test=require('node:test');
const assert=require('node:assert/strict');
const path=require('node:path');
const web=path.join(__dirname,'..','web');

class Node{
  constructor(tag){this.tag=tag;this.children=[];this.className='';this.textContent='';this.dataset={};this.attributes={};}
  append(...nodes){for(const node of nodes)this.children.push(typeof node==='string'?Object.assign(new Node('#text'),{textContent:node}):node);}
  setAttribute(name,value){this.attributes[name]=value;}
}
global.document={createElement:tag=>new Node(tag),createTextNode:text=>Object.assign(new Node('#text'),{textContent:text})};
const copies=[];
global.window={markdownit:require(path.join(web,'vendor','markdown-it.min.js')),katex:{render(){}},BridgeClipboard:{copy:producer=>copies.push(producer)}};
global.texmath=require(path.join(web,'vendor','texmath.js'));
global.BridgeConnection={url:value=>value};
const chat=require(path.join(web,'team-chat.js'));
global.splitTeamActions=chat.splitTeamActions;global.renderTeamActionsCard=chat.renderTeamActionsCard;
require(path.join(web,'markdown.js'));

function find(node,cls,out=[]){if(String(node.className).split(/\s+/).includes(cls))out.push(node);node.children.forEach(child=>find(child,cls,out));return out;}
function text(node){return node.textContent+node.children.map(text).join('');}
function render(source,files=[]){
  copies.length=0;
  const node=new Node('div');
  window.renderMarkdown(node,source,files,file=>'/files/'+file.id,{fullText:async()=>source});
  return node;
}
const envelope='<team-actions>\n{"actions":[{"type":"delegate","member":"m1","task":"go"}]}\n</team-actions>';

test('code copy buttons stay aligned after an envelope becomes a card',async()=>{
  const source='计划\n\n'+envelope+'\n\n```js\nconsole.log(1)\n```\n\n```sh\necho 2\n```\n';
  const node=render(source);
  assert.equal(find(node,'team-actions-card').length,1);
  find(node,'code-copy').forEach(button=>button.onclick());
  assert.deepEqual(await Promise.all(copies.map(producer=>producer())),['console.log(1)\n','echo 2\n']);
});

test('protocol examples inside code stay as code',async()=>{
  const indented='示例：\n\n    '+envelope.replace(/\n/g,'\n    ')+'\n\n```js\nconsole.log(1)\n```\n';
  const node=render(indented);
  assert.equal(find(node,'team-actions-card').length,0);
  find(node,'code-copy').forEach(button=>button.onclick());
  const copied=await Promise.all(copies.map(producer=>producer()));
  assert.equal(copied.length,2,'缩进信封与围栏各算一个代码块');
  assert.equal(copied[1],'console.log(1)\n','复制按钮仍取到对应的代码块');
  const quoted=render('> ```\n> '+envelope.replace(/\n/g,'\n> ')+'\n> ```\n');
  assert.equal(find(quoted,'team-actions-card').length,0);
  assert.match(text(quoted),/<team-actions>/);
});

test('messages without envelopes render as before',()=>{
  const node=render('# 标题\n\n- 一\n- 二\n\n`code` 与 <team-actions> 字样');
  assert.equal(find(node,'team-actions-card').length,0);
  assert.match(text(node),/<team-actions> 字样/);
});

test('Codex visualize directives render their HTML artifact preview',()=>{
  const path='/tmp/chart.html';
  const directive='\uE200visualize\uE202'+JSON.stringify({path,mode:'wide'})+'\uE201';
  const node=render('前文\n'+directive+'\n后文',[{id:'file-1',reference:path,name:'chart.html'}]);
  assert.equal(find(node,'artifact-preview').length,1);
  assert.match(text(node),/chart\.html/);
  assert.doesNotMatch(text(node),/visualize/);
});

test('visualize directives inside code blocks stay literal',()=>{
  const directive='\uE200visualize\uE202{"path":"/tmp/chart.html"}\uE201';
  const node=render('```\n'+directive+'\n```',[{id:'file-1',reference:'/tmp/chart.html',name:'chart.html'}]);
  assert.equal(find(node,'artifact-preview').length,0);
  assert.match(text(node),/visualize/);
});

test('Codex file citations render inline file chips',()=>{
  const inside='/Users/me/docs/扫描 样本.pdf',outside='/Users/me/other/公积金.pdf';
  const source='扫描样本：:codex-file-citation{path="'+inside+'" purpose="source"} · :codex-file-citation{path="'+outside+'" purpose="source"}\n\n- 第 21 页（:codex-file-citation{path="'+outside+'" purpose="source"}）\n\n`:codex-file-citation{path="/tmp/x.pdf"}`';
  const node=render(source,[{id:'file-1',reference:inside,name:'扫描 样本.pdf'}]);
  const chips=find(node,'file-citation');
  assert.deepEqual(chips.map(chip=>chip.textContent),['扫描 样本.pdf','公积金.pdf','公积金.pdf']);
  assert.equal(chips[0].tag,'a');assert.equal(chips[0].href,'/files/file-1');assert.equal(chips[0].download,'扫描 样本.pdf');
  assert.equal(chips[1].tag,'span');assert.equal(chips[1].title,outside);
  const visible=text(node);
  assert.match(visible,/扫描样本：扫描 样本\.pdf · 公积金\.pdf/);
  assert.equal(visible.split('codex-file-citation').length,2,'only the inline-code example stays literal');
});

test('code-comment directives become one collapsible comments card outside code blocks',()=>{
  const directive=String.raw`::code-comment{title="[P2] 零命中搜索抛 traceback" body="webserver 返回 \"Files\": null，改成 r.get('Files') or []。" file="/Users/me/works/codehub/server/codehub-server" start=590 end=590 priority=2}`;
  const second='::code-comment{title="缺少超时" body="请求没有设置超时" file="client/ga" start=12 end=18 priority=1}';
  const node=render('发现的 bug：\n\n'+directive+'\n\n'+second+'\n\n我没有动代码。\n\n```text\n'+directive+'\n```\n');
  const cards=find(node,'code-comments');
  assert.equal(cards.length,1,'adjacent comments share one card');
  const card=text(cards[0]);
  assert.match(card,/^2 条评论/);
  assert.match(card,/P2零命中搜索抛 traceback/,'priority badge replaces the [P2] title prefix');
  assert.match(card,/server\/codehub-server:590/);assert.doesNotMatch(card,/:590-590/);
  assert.match(card,/client\/ga:12-18/);
  assert.match(card,/"Files": null/,'escaped quotes in the body are unescaped');
  assert.equal(find(node,'code-comment-location')[0].title,'/Users/me/works/codehub/server/codehub-server');
  const rest=text(node).replace(card,'');
  assert.match(rest,/发现的 bug/);assert.match(rest,/我没有动代码/);
  assert.equal(rest.split('::code-comment{').length,2,'only the fenced example stays as raw text');
});
