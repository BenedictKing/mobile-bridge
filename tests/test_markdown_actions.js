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
function render(source,files=[],options={}){
  copies.length=0;
  const node=new Node('div');
  window.renderMarkdown(node,source,files,file=>'/files/'+file.id,{fullText:async()=>source,...options});
  return node;
}
const ID='019e60fc-0518-7c21-9596-980fe97225ba';
function tagged(node,tag,out=[]){if(node.tag===tag)out.push(node);node.children.forEach(child=>tagged(child,tag,out));return out;}
const without=(node,...classes)=>classes.reduce((visible,cls)=>find(node,cls).reduce((left,item)=>left.replace(text(item),''),visible),text(node));
const CLICKS=[];
const envelope='<team-actions>\n{"actions":[{"type":"delegate","member":"m1","task":"go"}]}\n</team-actions>';
const memoryBlock='<oai-mem-citation>\n<citation_entries>\nMEMORY.md:3881-3881|note=[定位网页精炼本地回放及已有验证入口]\n</citation_entries>\n<rollout_ids>\n01a1dfad-fbbc-70b1-ae07-90c23ec83ee2\n</rollout_ids>\n</oai-mem-citation>';

test('table cells break lines at <br>; code, escapes and text outside tables stay literal',()=>{
  const row=cells=>'| 组 | 配置 |\n|---|---|\n| '+cells.join(' | ')+' |';
  const cellsOf=source=>tagged(render(source),'td');
  const lines=cell=>{
    const out=[''];
    (function walk(node){if(node.tag==='br'){out.push('');return;}out[out.length-1]+=node.textContent;node.children.forEach(walk);})(cell);
    return out;
  };
  const [group,config]=cellsOf(row(['甲<br/>乙<BR />丙','① Loop关<br>**② 粗<br>体**<br>`--spec` 2']));
  assert.deepEqual(lines(group),['甲','乙','丙']);
  assert.deepEqual(lines(config),['① Loop关','② 粗','体','--spec 2']);
  assert.equal(tagged(tagged(config,'strong')[0],'br').length,1);
  // 表头同样换行；网址后面紧跟 <br> 时标签不会并进链接。
  assert.deepEqual(lines(tagged(render('| 数<br>量 |\n|---|\n| 1 |'),'th')[0]),['数','量']);
  const [linked]=cellsOf('| 地址 |\n|---|\n| https://example.com/a<br>说明 |');
  assert.equal(tagged(linked,'a')[0].href,'https://example.com/a');
  assert.deepEqual(lines(linked),['https://example.com/a','说明']);
  // 行内代码、转义和实体写法是在展示标签本身。
  const [code,escaped]=cellsOf(row(['`<br>`','\\<br> 与 &lt;br&gt;']));
  assert.deepEqual([lines(code),lines(escaped)],[['<br>'],['<br> 与 <br>']]);
  // 其他标签不解析；表格以外的 <br> 是正文文字。
  assert.deepEqual(lines(cellsOf(row(['<b>粗</b>','<img src=x>']))[0]),['<b>粗</b>']);
  const outside=render('修段首 <br> 造成的空行标题');
  assert.equal(tagged(outside,'br').length,0);
  assert.equal(text(outside),'修段首 <br> 造成的空行标题');
  // 复制得到的仍是 Markdown 原文。
  assert.equal(window.markdownCopyText(row(['甲<br>乙','丙'])),row(['甲<br>乙','丙']));
});

test('memory citations are a collapsed, read-only supplement, never copied as reply text',()=>{
  const source='正文\n\n'+memoryBlock;
  const node=render(source),[card]=find(node,'memory-citations');
  assert.equal(card.tag,'details');assert.ok(!card.open);
  assert.equal(text(tagged(card,'summary')[0]),'记忆引用 · 1');
  assert.deepEqual(tagged(card,'code').map(text),['MEMORY.md:3881','01a1dfad-fbbc-70b1-ae07-90c23ec83ee2']);
  assert.match(text(card),/定位网页精炼本地回放及已有验证入口/);
  assert.equal(tagged(card,'a').length,0);
  assert.doesNotMatch(text(node),/<oai-mem-citation>|citation_entries|rollout_ids/);
  assert.equal(window.markdownCopyText(source).trimEnd(),'正文');
  assert.equal(window.markdownCopyText(memoryBlock),'');
  const multiple=memoryBlock.replace('</citation_entries>','rollout_summaries/example.md:12-14|note=[<em>原样显示</em>]\n</citation_entries>')
    .replace(/<rollout_ids>[\s\S]*?<\/rollout_ids>\n/,'').replace(/\n/g,'\r\n');
  const multi=render(multiple);
  assert.deepEqual(tagged(multi,'code').map(text),['MEMORY.md:3881','rollout_summaries/example.md:12-14']);
  assert.equal(tagged(multi,'em').length,0);
  assert.match(text(multi),/<em>原样显示<\/em>/);
});

test('memory citation examples and incomplete blocks remain literal',()=>{
  for(const source of ['```xml\n'+memoryBlock+'\n```','前文 '+memoryBlock,memoryBlock.replace('</oai-mem-citation>','')]){
    assert.equal(find(render(source),'memory-citations').length,0);
    assert.equal(window.markdownCopyText(source),source);
  }
});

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

test('CJK punctuation can close strong emphasis without a separating space',()=>{
  const source='**验证通过：**后端，**接口正常。**继续';
  const node=render(source);
  assert.deepEqual(tagged(node,'strong').map(text),['验证通过：','接口正常。']);
  assert.equal(text(node),'验证通过：后端，接口正常。继续');

  const linked=render('[**验证通过：**后端](https://example.com)');
  assert.deepEqual(tagged(linked,'strong').map(text),['验证通过：']);
  assert.equal(text(linked),'验证通过：后端');

  const literal=render('`**验证通过：**后端`\n\n```text\n**验证通过：**后端\n```');
  assert.equal(tagged(literal,'strong').length,0);
  assert.match(text(literal),/\*\*验证通过：\*\*后端/);

  const escaped=render('\\**验证通过：**后端');
  assert.equal(tagged(escaped,'strong').length,0);
  assert.equal(text(escaped),'**验证通过：**后端');
});

// 预览卡上「展开/收起」与「下载」是两个互不包含的点击区：标题行不带链接，点了只切换
// 预览；「下载」带 download 属性，和其他文件一样下载，而不是在新标签打开页面。
function assertPreviewCard(card,url,name){
  const [details]=tagged(card,'details'),[summary]=tagged(card,'summary');
  assert.ok(details&&summary,'the card is a disclosure');
  assert.equal(tagged(summary,'a').length,0,'tapping the title row only toggles the preview');
  const links=tagged(card,'a');
  assert.equal(links.length,1);
  assert.equal(links[0].className,'artifact-download');
  assert.equal(links[0].href,url);assert.equal(links[0].download,name);assert.equal(links[0].textContent,'下载');
  assert.ok(!details.children.includes(links[0]),'the download link stays visible while the preview is collapsed');
  assert.doesNotMatch(text(card),/在新标签打开/);
  const [frame]=tagged(card,'iframe');
  assert.equal(frame.attributes.sandbox,'allow-scripts');
  assert.equal(frame.src,undefined,'the sandboxed frame loads nothing before it is expanded');
  details.open=true;details.ontoggle();
  assert.equal(frame.src,url,'expanding loads the artifact');
  details.ontoggle();
  assert.equal(frame.src,url,'a later toggle event does not reload the frame');
}

test('Codex visualize directives render their HTML artifact preview',()=>{
  const path='/tmp/chart.html';
  const directive='\uE200visualize\uE202'+JSON.stringify({path,mode:'wide'})+'\uE201';
  const node=render('前文\n'+directive+'\n后文',[{id:'file-1',reference:path,name:'chart.html'}]);
  const [card]=find(node,'artifact-preview');
  assert.ok(card);
  assert.match(text(card),/chart\.html/);
  assertPreviewCard(card,'/files/file-1','chart.html');
  assert.doesNotMatch(text(node),/visualize/);
});

test('markdown links and images to HTML artifacts download like other files',()=>{
  // 工作目录里的页面引用同目录的样式和脚本，单个文件取到时预览不出完整效果：
  // 正文里的 .html 链接、图片写法和文件引用都按普通文件下载，不长出预览卡。
  const page={id:'page-1',reference:'/repo/web/index.html',name:'index.html'},readme={id:'readme-1',reference:'/repo/README.md',name:'README.md'};
  const files=[page,readme,{id:'shot-1',reference:'/repo/shot.png',name:'shot.png',image:'image/png'}];
  const node=render('- 前端：[web/index.html](/repo/web/index.html) · [README](/repo/README.md)\n\n![页面](/repo/web/index.html)\n\n![示意图](/repo/shot.png)',files);
  assert.equal(find(node,'artifact-preview').length,0);
  assert.deepEqual(tagged(node,'a').map(link=>[text(link),link.download]),[['web/index.html','index.html'],['README','README.md'],['页面','index.html'],['',undefined]]);
  assert.equal(tagged(node,'img').length,1,'images still render in place');
  const cited=render('改了 :codex-file-citation{path="/repo/web/index.html"}',[page]);
  assert.equal(find(cited,'artifact-preview').length,0);
  assert.equal(tagged(cited,'a')[0].download,'index.html');
});

test('visualize directives inside code blocks stay literal',()=>{
  const directive='\uE200visualize\uE202{"path":"/tmp/chart.html"}\uE201';
  const node=render('```\n'+directive+'\n```',[{id:'file-1',reference:'/tmp/chart.html',name:'chart.html'}]);
  assert.equal(find(node,'artifact-preview').length,0);
  assert.match(text(node),/visualize/);
});

// Codex 联网搜索或看图后写在句末的内容引用标记：三个码点都在私用区，字体里没有字形，
// 照原样渲染是一串方框（桌面端不显示）。正文与剪贴板都不出现，代码示例保持原文。
test('Codex content references never reach the page or the clipboard',()=>{
  const reference='\uE200cite\uE202turn707658807view1\uE202turn707658807view0\uE201';
  const source='建议一致。'+reference+'\n\n探测\uE200cite\uE202turn930589639search0\uE201已处理';
  const node=render(source);
  assert.doesNotMatch(text(node),/[\uE200-\uE201]|cite|turn\d+/);
  assert.match(text(node),/建议一致。/);
  assert.match(text(node),/探测已处理/);
  assert.equal(window.markdownCopyText(source),'建议一致。\n\n探测已处理');
  // 流式输出写到一半：正文末尾没闭合的尾巴不闪现。
  const streaming=render('结论\uE200cite\uE202turn707658807vi');
  assert.doesNotMatch(text(streaming),/\uE200/);
  assert.match(text(streaming),/结论/);
  assert.equal(window.markdownCopyText('结论\uE200cite\uE202turn70'),'结论');
  // 夹在正文中间、后面还有换行的未闭合标记无法确认是标记，保持原文。
  const open='前文 \uE200cite\uE202turn1view0\n后文';
  assert.equal(window.markdownCopyText(open),open);
  // 代码示例保持原文。
  const quoted='`'+reference+'`\n\n```\n'+reference+'\n```';
  assert.equal(window.markdownCopyText(quoted),quoted);
  assert.match(text(render(quoted)),/cite/);
  // 其他名字的闭合标记同样隐藏；整段入口逐行处理，尾巴只在整段末尾算。
  assert.equal(window.markdownStripReferences('A\uE200memcite\uE202UM\uE2024\uE201B\nC \uE200cite\uE202a\uE201 D\nE \uE200bar'),'AB\nC  D\nE ');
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

test('code comments without readable body have no disclosure affordance',()=>{
  const node=render('::code-comment{title="仅标题" file="src/a.ts" start=4}\n\n::code-comment{title="空白正文" body="   "}\n\n::code-comment{title="有正文" body="说明"}');
  const items=find(node,'code-comment');
  assert.equal(items.length,3);
  assert.equal(items[0].tag,'div');assert.equal(items[1].tag,'div');assert.equal(items[2].tag,'details');
});

test('Codex followups render as buttons that hand the prompt to the composer',()=>{
  const source='Next actions:\n\n- :codex-followup[Add **revenue charts**]{prompt="Add a \\"Q3\\" chart with } labels"}\n- :codex-followup[Inspect `items[0]`]{prompt="Format the spreadsheet"}\n\nOr :codex-followup[explain café totals]{prompt="Explain $x$ and *all* totals"}.';
  const node=render(source,[],{followup:prompt=>CLICKS.push(prompt)});
  const buttons=find(node,'followup');
  assert.deepEqual(buttons.map(text),['Add revenue charts','Inspect items[0]','explain café totals']);
  assert.deepEqual(buttons[0].children.map(child=>child.tag),['#text','strong','#text'],'labels keep inline Markdown');
  assert.equal(buttons[1].children[1].tag,'code');
  assert.equal(find(node,'file-citation').length+buttons.flatMap(button=>find(button,'a')).length,0,'no link ends up inside a button');
  buttons.forEach(button=>button.onclick());
  assert.deepEqual(CLICKS,['Add a "Q3" chart with } labels','Format the spreadsheet','Explain $x$ and *all* totals']);
  assert.doesNotMatch(text(node),/codex-followup|prompt=/);
  assert.match(text(node),/^Next actions:Add revenue chartsInspect items\[0\]Or explain café totals\.$/);
  // 没有输入框可填、或缺提示词时，和 Codex 终端一样只留标签。
  const plain=render('- :codex-followup[Open settings]{prompt="/config"}\n- :codex-followup[No prompt]{}');
  assert.equal(find(plain,'followup').length,0);
  assert.match(text(plain),/^Open settingsNo prompt$/);
});

test('followups stay literal in code, links, escaped form and incomplete output',()=>{
  const directive=':codex-followup[Add charts]{prompt="secret"}';
  // 反斜杠转义后的冒号按 Markdown 规则照常显示，所以 \:codex… 显示成 :codex…。
  const literal='`'+directive+'`|\\:'+directive+'|[label](:codex-followup[Add]{prompt="secret"})|::'+directive+'|'+directive.slice(0,-8);
  const node=render(literal);
  assert.equal(find(node,'followup').length,0);
  // 链接目标里的指令不显示：目标不是行内正文，链接又打不开，只剩链接文字。
  assert.equal(text(node).split('codex-followup[').length,5);
  assert.match(text(node),/\|label\|/,'a directive in a link destination is not a label');
  const titled=render('[link](https://a.b ":codex-followup[L]{prompt=\\"p\\"}")');
  assert.equal(find(titled,'followup').length,0);
  assert.equal(tagged(titled,'a')[0].href,'https://a.b');
});

test('Git receipts fold into one read-only record and leave the message body',()=>{
  const source='Done\n\n::git-stage{cwd="/repo"} ::git-push{cwd="/repo" branch="feat/x"} ::git-stage{cwd="/repo"} ::git-create-branch{cwd="C:\\repo\\" branch="feat"} ::git-create-pr{cwd="/repo" branch="feat/x" url="https://github.com/o/r/pull/46" isDraft=true}\n\nSecond ::git-commit{cwd="/repo"} ::git-push{cwd="/repo"} ::git-anything{a="b"} ::git-push{cwd="/repo"';
  const node=render(source);
  const records=find(node,'git-receipts');
  assert.deepEqual(records.map(record=>text(record)),['已暂存已推送 feat/x已创建分支 feat已创建草稿 PR feat/x','已提交']);
  const items=records.flatMap(record=>find(record,'git-receipt'));
  assert.deepEqual(items.map(item=>item.tag),['span','span','span','a','span'],'only the PR with an https url opens');
  assert.equal(items[0].title,'/repo');assert.equal(items[2].title,'C:\\repo\\','the literal quoting convention keeps the trailing backslash');
  assert.equal(items[3].href,'https://github.com/o/r/pull/46');
  assert.equal(without(node,'git-receipts'),'DoneSecond    ::git-push{cwd="/repo"','deduplicated receipts and malformed closed ones disappear; an unclosed one stays');
  const fenced=render('```\n::git-stage{cwd="/repo"}\n```\n\nMention `::git-commit{cwd="/repo"}` and ::git-push{cwd="/repo" branch="b" url="javascript:alert(1)"}');
  assert.equal(find(fenced,'git-receipts').length,1);
  assert.equal(find(fenced,'git-receipt')[0].tag,'span','non-https urls never become links');
  assert.match(text(fenced),/^复制代码::git-stage\{cwd="\/repo"\}\nMention ::git-commit\{cwd="\/repo"\} and已推送 b$/);
});

test('Codex inline visualization directives render the thread visualization preview',()=>{
  const chart={id:'v1',reference:'/Users/me/.codex/visualizations/2026/11/08/'+ID+'/chart.html',name:'chart.html'};
  const node=render('Before\n::codex-inline-vis{file="chart.html"}\nAfter\n\n:::codex-inline-vis{file="missing.html"}\n\n::codex-inline-vis{file="chart.html"} trailing\n\n```\n::codex-inline-vis{file="chart.html"}\n```',[chart]);
  assert.equal(find(node,'artifact-preview').length,1,'found by file name although the entry was registered by absolute path');
  assert.match(text(find(node,'artifact-preview')[0]),/chart\.html/);
  assertPreviewCard(find(node,'artifact-preview')[0],'/files/v1','chart.html');
  assert.equal(find(node,'visualization-unavailable').length,1);
  const visible=without(node,'artifact-preview','visualization-unavailable');
  assert.equal(visible,'BeforeAfter::codex-inline-vis{file="chart.html"} trailing复制代码::codex-inline-vis{file="chart.html"}\n','trailing text and fenced examples stay literal');
});

test('voice realtime marker on the first line is not shown',()=>{
  const inline=render('[analysis] ::codex-realtime-inline{}\nVisible explanation');
  assert.equal(text(inline),'Visible explanation');
  assert.equal(text(render('::codex-realtime-inline{}\nNext message')),'Next message');
  assert.equal(text(render('[final]\n::codex-realtime-inline{}\nText')),'Text');
  // 只有标记、标记不在首行或首行只是普通方括号文字时，原文照旧。
  assert.equal(text(render('::codex-realtime-inline{}')),'::codex-realtime-inline{}');
  assert.equal(text(render('Intro\n::codex-realtime-inline{}\nText')),'Intro::codex-realtime-inline{}Text');
  assert.equal(text(render('[Update]\nFixed the bug')),'[Update]Fixed the bug');
});

test('file citations follow the Codex grammar and keep source locations',()=>{
  const inside='/Users/me/docs/扫描 样本.pdf',source='/Users/me/proj/src/app.rs';
  const files=[{id:'file-1',reference:inside,name:'扫描 样本.pdf'},{id:'file-2',reference:source+':10:2-20:4',name:'app.rs'}];
  const node=render("A :::zcode-file-citation{path='"+inside+"'} B :codex-file-citation{path=\""+source+":10:2-20:4\" purpose=\"source\"} C :codex-file-citation{path=\""+source+'\"} D :codex-file-citation{path="https://example.com/report:10"} E :codex-file-citation{path="/Users/me/C:\\repo\\"} F :codex-file-citation{purpose="output"} G ::::codex-file-citation{path="'+inside+'"}',files);
  const chips=find(node,'file-citation');
  assert.deepEqual(chips.map(text),['扫描 样本.pdf','app.rs:10:2-20:4','app.rs','https://example.com/report:10','repo']);
  assert.deepEqual(chips.map(chip=>chip.tag),['a','a','span','a','span']);
  assert.equal(chips[1].href,'/files/file-2','the location suffix is dropped for the lookup only');
  assert.equal(chips[2].title,source);
  assert.equal(chips[3].target,'_blank');
  assert.equal(chips[4].title,'/Users/me/C:\\repo\\');
  assert.match(text(node),/F :codex-file-citation\{purpose="output"\}/,'a citation without a path is not a directive');
  assert.equal(text(node).split('codex-file-citation').length,3,'four colons are not a directive either');
});

test('codex thread links open inside the gateway',()=>{
  const node=render('[other thread](codex://threads/'+ID+') [bad](codex://threads/not-a-thread) [cite](https://example.com)',[],{threadUrl:thread=>'#'+thread+'~local'});
  const anchors=tagged(node,'a');
  assert.deepEqual(anchors.map(anchor=>[anchor.href,anchor.target]),[['#'+ID+'~local',undefined],['https://example.com','_blank']]);
  assert.equal(text(anchors[0]),'other thread');
  const bare=render('[other thread](codex://threads/'+ID+')');
  assert.equal(tagged(bare,'a').length,0,'without a route the link stays plain text');
  const citation=render(':codex-file-citation{path="codex://threads/'+ID+'"}',[],{threadUrl:thread=>'#'+thread+'~local'});
  assert.equal(find(citation,'file-citation')[0].href,'#'+ID+'~local');
});

test('copy text keeps followup labels but never their prompts, and drops receipts',()=>{
  const source='Next\n\n- :codex-followup[Add charts]{prompt="secret prompt"}\n\n```text\n:codex-followup[In code]{prompt="keep"}\n```\n\nDone ::git-stage{cwd="/repo"} ::git-push{cwd="/repo" branch="x"}\n`::git-commit{cwd="/x"}`';
  assert.equal(window.markdownCopyText(source),'Next\n\n- Add charts\n\n```text\n:codex-followup[In code]{prompt="keep"}\n```\n\nDone  \n`::git-commit{cwd="/x"}`');
  assert.equal(window.markdownCopyText('[analysis] ::codex-realtime-inline{}\nVisible'),'Visible');
  assert.equal(window.markdownCopyText('[final]\n::codex-realtime-inline{}\nText'),'Text');
  assert.equal(window.markdownCopyText('普通回复'),'普通回复');
});

test('code comments take the priority from the title before the attribute',()=>{
  const node=render("::code-comment{title='[P1] Clamp the range' body='The line range should match.' file='src/range.ts' start=8 end=2 priority=3}");
  const item=find(node,'code-comment')[0];
  assert.equal(text(find(item,'code-comment-priority')[0]),'P1','the title priority wins over priority=3');
  assert.equal(text(tagged(item,'strong')[0]),'Clamp the range');
  const plain=render("::code-comment{title='Second' body='Body' file='a.ts' priority='P0'}");
  assert.equal(text(find(plain,'code-comment-priority')[0]),'P0');
  assert.equal(text(find(item,'code-comment-location')[0]),'src/range.ts:8-2');
});

test('cua browser completion markers fold into a read-only record and never reach the body',()=>{
  const marker='::browser-complete{title="Checked browser availability"}';
  const node=render(marker);
  const records=find(node,'browser-notices');
  assert.deepEqual(records.map(text),['浏览器操作 · Checked browser availability']);
  assert.equal(find(records[0],'browser-notice')[0].tag,'span','the record is read-only, not a link');
  assert.equal(without(node,'browser-notices'),'','a marker-only message has no body text left');
  // 相邻的合成一组；没有标题时只剩前缀；1–3 个冒号与转义引号都认。
  const grouped=render('::browser-complete{title="Found no browser session"}\n\n:browser-complete{}\n\n:::browser-complete{title="Paused for a \\"code\\""}');
  assert.equal(find(grouped,'browser-notices').length,1);
  assert.deepEqual(find(grouped,'browser-notice').map(text),['浏览器操作 · Found no browser session','浏览器操作','浏览器操作 · Paused for a "code"']);
  // 夹在正文里的独占一行标记：正文保留，标记折成记录，顺序不变。
  const inside=render('Intro\n::browser-complete{title="A"}\nOutro');
  assert.equal(without(inside,'browser-notices'),'IntroOutro');
  assert.equal(text(find(inside,'browser-notice')[0]),'浏览器操作 · A');
  // 与别的文字同行、代码块、行内代码和转义写法保持原文。
  const literal=render('Note ::browser-complete{title="A"}\n\n```\n::browser-complete{title="B"}\n```\n\n`::browser-complete{title="C"}` and \\::browser-complete{title="D"}');
  assert.equal(find(literal,'browser-notices').length,0);
  assert.match(text(literal),/Note ::browser-complete\{title="A"\}/);
  assert.match(text(literal),/::browser-complete\{title="D"\}/);
  // 流式输出：名字没写全、花括号没闭合时先不出原文，不闪现半截指令。
  for(const partial of ['::','::b','::browser-co','::browser-complete','::browser-complete{','::browser-complete{title="Che'])assert.equal(text(render(partial)),'',partial);
  assert.equal(text(render('Intro\n::browser-complete{title="Che')),'Intro');
  // 已经换行的残缺写法不是流式中的半截，照原样保留。
  assert.match(text(render('::browser-complete{title="a\nnext')),/^::browser-complete\{title="a/);
  // 复制：记录不进剪贴板，代码块里的照旧。
  assert.equal(window.markdownCopyText(marker),'');
  assert.equal(window.markdownCopyText(marker+'\n\nDone'),'\nDone');
  assert.equal(window.markdownCopyText('```\n'+marker+'\n```'),'```\n'+marker+'\n```');
});
