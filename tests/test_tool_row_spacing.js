'use strict';
// 收起的过程记录下边距（docs/specs/chat-and-timeline.md 第 1 节第 2、11 条）的浏览器测试：
// 工具、命令和文件变更收起后都只有一行标题，相邻或在同一批次里时行距是同一个值；
// 批次最后一行不留外边距，跑完的批次收起时只占标题一行。间距由外边距叠出来，假 DOM 测不出来，判定用真实引擎里的位置。
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp,settle}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
let browser;
test.before(async()=>{if(!skip)browser=await launch();});
test.after(async()=>{await browser?.close();});

// 一个回合里四种过程记录连续出现，合成一个批次，最新一条是命令行。其后各放一对
// 「思考摘要 + 单条记录」对照批次之外的间距，最后一对思考摘要后面接的是消息。
const rows=[
  {key:'u1',role:'user',text:'看看这些文件',order:0,version:'1'},
  {key:'batch-read-1',role:'activity',kind:'toolCall',title:'Read: a_parser.py',text:'content',turnId:'t1',order:1,version:'1'},
  {key:'batch-read-2',role:'activity',kind:'toolCall',title:'Read: b_parser.py',text:'content',turnId:'t1',order:2,version:'1'},
  {key:'batch-edit',role:'activity',kind:'fileChange',text:'detail',turnId:'t1',order:3,version:'1'},
  {key:'batch-cmd',role:'activity',kind:'commandExecution',status:'completed',exitCode:0,text:'go test ./...',turnId:'t1',turnStatus:'inProgress',order:4,version:'1'},
  {key:'a1',role:'assistant',text:'第一步完成。',order:5,version:'1'},
  {key:'thought-cmd',role:'activity',kind:'reasoning',text:'先跑一遍测试。',turnId:'t2',order:6,version:'1'},
  {key:'lone-cmd',role:'activity',kind:'commandExecution',status:'completed',exitCode:0,text:'go vet ./...',turnId:'t2',order:7,version:'1'},
  {key:'a2',role:'assistant',text:'再读一个文件。',order:8,version:'1'},
  {key:'thought-read',role:'activity',kind:'reasoning',text:'需要确认入口。',turnId:'t3',order:9,version:'1'},
  {key:'lone-read',role:'activity',kind:'toolCall',title:'Read: entry.go',text:'content',turnId:'t3',order:10,version:'1'},
  {key:'a3',role:'assistant',text:'都看完了。',order:11,version:'1'},
  {key:'thought-msg',role:'activity',kind:'reasoning',text:'最后总结一下。',turnId:'t4',order:12,version:'1'},
  {key:'a4',role:'assistant',text:'总结如下。',order:13,version:'1'},
];
const BATCH=['batch-read-1','batch-read-2','batch-edit','batch-cmd'];
const TIGHT=6,COMPACT=8,REGULAR=12;
const row=key=>`#messages .activity[data-key="${key}"]`;

for(const layout of ['desktop','compact']){
  test(`${layout} · 收起的工具、命令和文件变更行距一致，批次最新一行不留外边距`,{skip},async()=>{
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows})});
    try{
      await page.locator(row('batch-cmd')).waitFor();
      await page.locator('.tool-call-batch-toggle').click();
      await page.waitForFunction(()=>!document.querySelector('.tool-call-batch-previous').hidden);
      await page.evaluate(()=>document.fonts.ready);
      await settle(page);
      const info=await page.evaluate(keys=>{
        // 批次容器与最新一行共用 data-key，这里只量行本身。
        const node=key=>document.querySelector(`#messages :is(.activity,.message)[data-key="${key}"]`),rect=key=>node(key).getBoundingClientRect();
        const gap=(a,b)=>Math.round((rect(b).top-rect(a).bottom)*100)/100,margin=key=>getComputedStyle(node(key)).marginBottom;
        const batch=document.querySelector('.tool-call-batch');
        return {
          batchKeys:[...batch.querySelectorAll('.activity')].map(el=>el.dataset.key),
          latest:batch.querySelector('.tool-call-batch-latest').firstChild.dataset.key,
          gaps:keys.slice(0,-1).map((key,index)=>gap(key,keys[index+1])),
          margins:keys.map(margin),
          heights:keys.map(key=>rect(key).height),
          bodies:keys.map(key=>getComputedStyle(node(key).querySelector('.activity-body')).display),
          batchMargin:getComputedStyle(batch).marginBottom,
          afterBatch:gap('batch-cmd','a1'),afterLone:gap('lone-cmd','a2'),
          thoughtBeforeCommand:gap('thought-cmd','lone-cmd'),thoughtBeforeRead:gap('thought-read','lone-read'),
          loneCommand:margin('lone-cmd'),loneRead:margin('lone-read'),thoughtBeforeMessage:margin('thought-msg'),
        };
      },BATCH);
      assert.deepEqual(errors,[],'页面脚本报错');
      assert.deepEqual(info.batchKeys,BATCH);
      assert.equal(info.latest,'batch-cmd','最新一条是命令行，放在批次末尾');
      assert.deepEqual(info.bodies,BATCH.map(()=>'none'),'收起的过程记录不显示正文');
      assert.ok(info.heights.every(height=>height===info.heights[0]),`批次各行高度不一致：${info.heights}`);
      // 同一批次里相邻两行之间的距离是同一个值，不随行类型变化。
      info.gaps.forEach((gapValue,index)=>assert.ok(Math.abs(gapValue-TIGHT)<0.5,`${BATCH[index]} 与下一行相距 ${gapValue}px`));
      assert.deepEqual(info.margins.slice(0,-1),BATCH.slice(0,-1).map(()=>'6px'));
      assert.equal(info.margins[BATCH.length-1],'0px','批次最新一行不留外边距');
      assert.equal(info.batchMargin,'12px');
      assert.equal(info.afterBatch,info.afterLone,'批次下方与单条记录下方的间距一致');
      // 批次之外：思考摘要紧接收起的过程记录时压缩间距，命令和工具一视同仁；记录本身同样收紧。
      assert.ok(Math.abs(info.thoughtBeforeCommand-COMPACT)<0.5&&Math.abs(info.thoughtBeforeRead-COMPACT)<0.5,
        `思考摘要到命令 ${info.thoughtBeforeCommand}px，到工具 ${info.thoughtBeforeRead}px`);
      assert.equal(info.loneCommand,'6px');
      assert.equal(info.loneRead,'6px');
      // 对照：思考摘要后面接的是消息时保持常规间距。
      assert.equal(info.thoughtBeforeMessage,REGULAR+'px');
    }finally{await context.close();}
  });
}

// 同一回合里前一批已经跑完、后一批还在执行：前一批只剩标题一行，后一批才露出最新命令。
const command=(key,order)=>({key,role:'activity',kind:'commandExecution',status:'completed',exitCode:0,text:'go test ./...',turnId:'t1',turnStatus:'inProgress',order,version:'1'});
const running=[
  {key:'u1',role:'user',text:'查一下来源',turnId:'t1',turnStatus:'inProgress',order:0,version:'1'},
  command('done-1',1),command('done-2',2),command('done-3',3),
  {key:'a1',role:'assistant',text:'差额已经对上。',turnId:'t1',turnStatus:'inProgress',order:4,version:'1'},
  command('live-1',5),command('live-2',6),command('live-3',7),
];

for(const layout of ['desktop','compact']){
  test(`${layout} · 跑完的批次收成一行，只有正在执行的批次露出最新命令`,{skip},async()=>{
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows:running})});
    try{
      await page.locator(row('live-3')).waitFor();
      await page.evaluate(()=>document.fonts.ready);
      await settle(page);
      const read=()=>page.evaluate(()=>[...document.querySelectorAll('.tool-call-batch')].map(batch=>{
        const box=batch.getBoundingClientRect(),toggle=batch.querySelector('.tool-call-batch-toggle').getBoundingClientRect(),rows=[...batch.querySelectorAll('.activity')].filter(el=>el.getBoundingClientRect().height);
        return {title:batch.querySelector('.tool-call-batch-toggle').textContent,extra:Math.round(box.height-toggle.height),shown:rows.map(el=>el.dataset.key),
          tail:rows.length?Math.round(box.bottom-rows.at(-1).getBoundingClientRect().bottom):0};
      }));
      const [done,live]=await read();
      assert.deepEqual([done.title,done.shown,done.extra],['已完成（3 次工具调用）',[],0]);
      assert.deepEqual([live.title,live.shown],['处理中（3 次工具调用）',['live-3']]);
      await page.locator('.tool-call-batch-toggle').first().click();
      await settle(page);
      const [opened]=await read();
      assert.deepEqual(opened.shown,['done-1','done-2','done-3'],'展开后按原顺序列出全部调用');
      assert.equal(opened.tail,0,'最后一行不留外边距，由批次统一留出');
      assert.deepEqual(errors,[],'页面脚本报错');
    }finally{await context.close();}
  });
}
