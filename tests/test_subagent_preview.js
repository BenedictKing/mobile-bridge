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
