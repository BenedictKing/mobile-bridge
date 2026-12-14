'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {browserPath,launch,openApp}=require('./helpers/nav-browser');
const {createGateway}=require('./helpers/nav-gateway');

const missingBrowser=!browserPath();
if(missingBrowser&&process.env.CI)throw Error('CI 环境未找到 Chrome/Chromium：设置 CHROME_PATH');
const skip=missingBrowser&&'环境未就绪：未找到 Chrome/Chromium（可设置 CHROME_PATH）';
const reference='<oai-mem-citation>\n<citation_entries>\nMEMORY.md:3881-3881|note=[定位网页精炼本地回放及已有验证入口]\n</citation_entries>\n<rollout_ids>\n01a1dfad-fbbc-70b1-ae07-90c23ec83ee2\n</rollout_ids>\n</oai-mem-citation>';
const rows=[
  {key:'first-blank',role:'assistant',text:'\u200b'},
  {key:'reply',role:'assistant',text:'这段是回复正文。\n\n'+reference},
  {key:'second-blank',role:'assistant',text:' '},
  {key:'citation-only',role:'assistant',text:reference},
].map((row,order)=>({...row,order,version:'1'}));

test('宽窄屏的空白回复不占空间，记忆引用默认收起且可以展开',{skip},async()=>{
  const browser=await launch();
  try{
    for(const layout of ['desktop','compact']){
      const {page,context,errors}=await openApp(browser,{layout,hash:'#chat-web~local',gateway:createGateway({rows})});
      try{
        const reply=page.locator('#messages [data-key=reply]'),card=reply.locator('.memory-citations');
        const summary=card.locator('summary');
        await summary.waitFor();
        assert.equal(await summary.innerText(),'记忆引用 · 1');
        assert.equal(await card.locator('ul').isVisible(),false);
        assert.equal(await reply.locator('.message-copy').count(),1);
        // 复制按钮在回复开头的左栏，与第一行正文同高，不在正文下面另起一行。
        const place=await reply.evaluate(node=>{
          const copy=node.querySelector('.message-copy').getBoundingClientRect(),text=node.querySelector('.message-body').getBoundingClientRect();
          return {right:copy.right,textLeft:text.left,topGap:Math.abs(copy.top-text.top),below:copy.top>=text.bottom};
        });
        assert.ok(place.right<=place.textLeft,`${layout}: 复制按钮应在正文左侧`);
        assert.ok(place.topGap<=2&&!place.below,`${layout}: 复制按钮应与第一行正文对齐`);
        assert.equal(await page.locator('[data-key=citation-only] .message-copy').count(),0);
        for(const key of ['first-blank','second-blank']){
          const empty=page.locator(`#messages [data-key=${key}]`);
          assert.equal(await empty.boundingBox(),null,`${layout}: ${key} 不得占行`);
          assert.equal(await empty.locator('.message-copy').count(),0);
        }
        await summary.click();
        assert.equal(await card.locator('ul').isVisible(),true);
        assert.match(await card.innerText(),/MEMORY\.md:3881\n定位网页精炼本地回放及已有验证入口/);
        assert.doesNotMatch(await reply.innerText(),/<oai-mem-citation>|citation_entries|rollout_ids/);
        if(process.env.REPLY_RENDER_SCREENSHOT)await page.screenshot({path:`${process.env.REPLY_RENDER_SCREENSHOT}-${layout}.png`});
        await summary.click();
        assert.equal(await card.locator('ul').isVisible(),false);
        assert.deepEqual(errors,[]);
      }finally{await context.close();}
    }
  }finally{await browser.close();}
});
