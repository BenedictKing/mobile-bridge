'use strict';
// 子 Agent 的收起高度、状态可见性和按需渲染需要用真实布局验证。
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

const prompt='检查 Desktop 接入流程。'+('核对账号选择、Agent 切换、失败恢复以及接口字段。'.repeat(60));
const transcript='[用户]\n'+prompt+'\n\n[execute]\n'+('TOOL_LOG_ONLY {"internal":"arguments"}\n'.repeat(100))+
  '\n[Agent]\n## 检查完成\n\n**发现 3 项问题**，已附文件与行号。\n\n[execute]\nTOOL_LOG_ONLY 后续输出';
const resultSummary='检查完成 发现 3 项问题，已附文件与行号。';
const agent=(key,order,status,text=transcript)=>({key,order,status,text,role:'activity',kind:'subagent',version:'1',description:prompt,subagentPrompt:prompt});
const rows=[{key:'u1',role:'user',text:'检查接入流程',order:0,version:'1'},
  {key:'answer',role:'assistant',text:'**检查完成，下面是结论。**',order:1,version:'1'},
  {key:'thought',role:'activity',kind:'reasoning',text:'### 检查入口\n\n**正在核对配置。**',order:2,version:'1'},
  agent('done',3,'completed'),agent('failed',4,'failed'),
  agent('running',5,'open','[用户]\n'+prompt+'\n\n[execute]\nTOOL_LOG_ONLY')];
const row=key=>`#messages .activity[data-key="${key}"]`;

for(const layout of ['desktop','compact']){
  test(`${layout} · 子 Agent 保持两行摘要、独立状态及可操作的完整详情`,{skip},async()=>{
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows})});
    try{
      await page.locator(row('done')).waitFor();
      await page.evaluate(()=>document.fonts.ready);
      await settle(page);
      assert.equal(await page.locator('#messages [data-kind="subagent"]').count(),3);
      assert.equal(await page.locator('.subagent-batch,.subagent-prompt-preview').count(),0);
      for(const theme of ['light','dark']){
        await page.evaluate(theme=>document.documentElement.dataset.theme=theme,theme);
        for(const key of ['done','failed','running']){
          const item=page.locator(row(key));
          const info=await item.evaluate(node=>{
            const title=node.querySelector('.subagent-title'),status=node.querySelector('.subagent-status');
            const bounds=node.getBoundingClientRect(),state=status.getBoundingClientRect();
            // 状态是否完整按「内容不溢出自身盒子」判断，不写死像素：无 CJK 字体的 Linux CI 上「完成」只有约 18px。
            return {height:bounds.height,statusWidth:state.width,statusContent:status.scrollWidth,statusRight:state.right,rowRight:bounds.right,
              titleLine:getComputedStyle(title).whiteSpace,title:title.textContent,
              body:node.querySelector('.activity-body').textContent,
              summary:node.querySelector('.subagent-rest').textContent,
              statusColor:getComputedStyle(status).color,titleColor:getComputedStyle(title).color};
          });
          assert.ok(info.height<=80,`${key} 收起高度为 ${info.height}px`);
          assert.ok(info.statusWidth>0&&info.statusContent<=Math.ceil(info.statusWidth)+1&&info.statusRight<=info.rowRight+1,
            `${key} 状态完整留在行内：宽 ${info.statusWidth}px，内容 ${info.statusContent}px`);
          assert.equal(info.titleLine,'nowrap');
          assert.ok(info.title.length<65,'任务名不携带完整任务契约');
          assert.equal(info.body,'','收起时不渲染完整转录');
          assert.equal(info.summary,key==='running'?'':resultSummary);
          assert.notEqual(info.statusColor,info.titleColor,'状态和任务名有清晰层次');
          assert.ok(!info.summary.includes('TOOL_LOG_ONLY'));
        }
        const thought=await page.locator(row('thought')).evaluate(node=>({
          title:getComputedStyle(node.querySelector('h3')).fontSize,
          text:getComputedStyle(node.querySelector('.reasoning-body')).fontSize,
          strong:getComputedStyle(node.querySelector('strong')).fontWeight
        }));
        assert.equal(thought.title,thought.text,'思考内标题不放大');
        assert.equal(thought.strong,'500','思考粗体不压过最终回复');
        assert.equal(await page.locator(row('thought')+' .reasoning-toggle').count(),0,'短思考无空展开入口');
      }
      const done=page.locator(row('done')),heading=done.locator('summary');
      await heading.click();
      await page.waitForFunction(()=>document.querySelector('[data-key="done"] .activity-body').textContent.includes('TOOL_LOG_ONLY'));
      assert.equal(await done.getAttribute('open'),'');
      assert.ok((await done.locator('.activity-body').innerText()).includes(prompt));
      await heading.press('Enter');
      await page.waitForFunction(()=>!document.querySelector('[data-key="done"]').open&&document.querySelector('[data-key="done"] .activity-body').childElementCount===0);
      assert.equal(await done.locator('.subagent-rest').innerText(),resultSummary);
      await heading.press('Space');
      await page.waitForFunction(()=>document.querySelector('[data-key="done"]').open);
      await heading.press('Space');
      await page.waitForFunction(()=>document.querySelector('[data-key="done"] .activity-body').textContent==='');
      assert.deepEqual(errors,[],'页面脚本报错');
    }finally{await context.close();}
  });
}

for(const layout of ['desktop','compact']){
  test(`${layout} · 运行中的后台子 Agent 展开即显示执行过程并跟随更新`,{skip},async()=>{
    const steps=Array.from({length:40},(_,index)=>`\n22:0${index%10}:00 ▸ 第 ${index+1} 步：渲染说明书并检查成品页\n  $ cd /tmp/work && pdftoppm -r 45 -png -f ${index} -l ${index} manual.pdf /tmp/check/page-with-a-very-long-name\n  └ 完成\n`);
    let sent=0;const reads=[];
    const taskOutput=url=>{
      reads.push(url.searchParams.get('task'));
      const text=sent===0?steps.slice(0,39).join(''):sent===1?steps[39]:'',offset=sent;sent=Math.min(sent+1,2);
      return {task:'a1',text,offset,next:sent,size:2,more:false,clipped:false};
    };
    const background=[rows[0],{...agent('bg',1,'inProgress',prompt),title:'整理第一项材料',subagentDescription:'整理第一项材料',backgroundTaskId:'a1'},
      {key:'cmd',order:2,version:'1',role:'activity',kind:'toolCall',toolKind:'execute',title:'在测试机上跑完整门禁并汇总失败用例',text:'make check',status:'inProgress',backgroundTask:true,backgroundTaskId:'b1',backgroundTaskSummary:'命令已转入后台，Claude 将在完成后继续。'}];
    const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows:background,taskOutput})});
    try{
      const card=page.locator(row('bg')),output=card.locator('.background-output-body');
      await card.waitFor();await settle(page);
      assert.equal(await card.locator('.subagent-status').innerText(),'进行中');
      assert.equal(reads.length,0,'收起时不读取执行过程');
      // .activity 让折叠内容保持可绘制，过程和任务说明要自己收起，否则露出一个空的展开面板。
      const collapsed=async message=>{
        assert.equal(await card.locator('.background-output:visible').count(),0,message);
        const height=await card.evaluate(node=>node.getBoundingClientRect().height);
        assert.ok(height<=80,`${message}：收起高度为 ${height}px`);
      };
      await collapsed('收起时不显示执行过程和任务说明');
      assert.equal(await page.locator(row('cmd')+' .background-output>summary').isVisible(),true,'后台命令没有外层折叠，输出入口照常显示');
      if(process.env.SHOT_DIR)await page.screenshot({path:`${process.env.SHOT_DIR}/agent-collapsed-${layout}.png`});
      await card.locator(':scope>summary').click();
      await page.waitForFunction(()=>document.querySelector('[data-key="bg"] .background-output-body').textContent.includes('第 40 步'),null,{timeout:8000});
      const info=await output.evaluate(node=>{
        const box=node.getBoundingClientRect(),brief=node.closest('.activity').querySelector('.subagent-brief');
        return {atEnd:node.scrollHeight-node.scrollTop-node.clientHeight<24,scrolls:node.scrollHeight>node.clientHeight,height:box.height,
          sideways:node.scrollWidth-node.clientWidth,visible:box.bottom<=innerHeight&&box.bottom>0,briefBelow:box.bottom<=brief.getBoundingClientRect().top+1&&!brief.open,page:document.documentElement.scrollWidth-innerWidth};
      });
      assert.ok(info.scrolls&&info.height<=await page.evaluate(()=>innerHeight*.61),`过程区限高滚动：${JSON.stringify(info)}`);
      assert.ok(info.atEnd,'跟随到最新一步');
      assert.ok(info.sideways<=1&&info.page<=0,`长命令换行，不撑宽页面：${JSON.stringify(info)}`);
      assert.ok(info.visible&&info.briefBelow,'最新进展留在屏幕内，任务说明折叠在后面');
      if(process.env.SHOT_DIR)await page.screenshot({path:`${process.env.SHOT_DIR}/agent-${layout}.png`});
      await card.locator('.subagent-brief>summary').click();
      await page.waitForFunction(text=>document.querySelector('.subagent-brief-body').textContent===text,prompt);
      await card.locator(':scope>summary').click();
      const count=reads.length;
      await page.waitForTimeout(2300);
      assert.equal(reads.length,count,'收起后停止读取');
      await collapsed('再次收起后一并隐藏');
      assert.deepEqual(errors,[],'页面脚本报错');
    }finally{await context.close();}
  });
}
