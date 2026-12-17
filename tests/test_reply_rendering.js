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
  {key:'question',role:'user',text:'这段是问题。',editable:true,forkable:true},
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
        // 回复操作按需浮出：平时不可见、不占版面，正文从左缘起排；悬停时浮在回复右下角。
        const actions=reply.locator('.message-actions');
        const box=()=>reply.evaluate(node=>{
          const bar=node.querySelector('.message-actions'),body=node.querySelector('.message-body');
          const b=bar.getBoundingClientRect(),t=body.getBoundingClientRect(),n=node.getBoundingClientRect();
          return {opacity:getComputedStyle(bar).opacity,barLeft:b.left,barRight:b.right,barTop:b.top,barBottom:b.bottom,textLeft:t.left,textTop:t.top,textBottom:t.bottom,nodeLeft:n.left,nodeRight:n.right,nodeBottom:n.bottom,extra:n.height-t.height};
        });
        await page.mouse.move(0,0);
        const idle=await box();
        assert.equal(idle.opacity,'0',`${layout}: 平时不显示操作`);
        assert.equal(idle.textLeft,idle.nodeLeft,`${layout}: 正文不为按钮让出左栏`);
        assert.ok(idle.extra<=1,`${layout}: 操作不占版面，多出 ${idle.extra}px`);
        await reply.locator('.message-body').hover();
        await page.waitForFunction(()=>getComputedStyle(document.querySelector('[data-key=reply] .message-actions')).opacity==='1');
        const shown=await box();
        const barCenter=(shown.barLeft+shown.barRight)/2,nodeCenter=(shown.nodeLeft+shown.nodeRight)/2,barHeight=shown.barBottom-shown.barTop;
        assert.ok(Math.abs(barCenter-nodeCenter)<=1&&shown.barTop>shown.textTop&&shown.barBottom>shown.nodeBottom,`${layout}: 悬停时浮在底部居中`);
        assert.ok(Math.abs(shown.barBottom-(shown.nodeBottom+22-barHeight/4))<=1,`${layout}: 工具条上移自身高度的 1/4 贴近正文`);
        assert.equal(await actions.locator('.message-copy').isVisible(),true);
        assert.equal(await page.locator('[data-key=citation-only] .message-copy').count(),0);
        const user=page.locator('#messages [data-key=question]'),userBar=user.locator('.message-actions');
        const userCopy=()=>userBar.locator('.message-copy').evaluate(node=>getComputedStyle(node).display);
        assert.equal(await userBar.evaluate(node=>getComputedStyle(node).opacity),'1',`${layout}: 用户复制无悬停也常驻`);
        assert.equal(await userBar.evaluate(node=>getComputedStyle(node).pointerEvents),'auto',`${layout}: 常驻复制可以直接点击`);
        assert.notEqual(await userCopy(),'none');
        assert.equal(await userBar.locator('.message-edit').count(),1);
        assert.equal(await userBar.locator('.message-fork').count(),1);
        assert.equal(await userBar.locator('.message-edit').evaluate(node=>getComputedStyle(node).display),'none',`${layout}: 编辑仍按需浮出`);
        assert.equal(await userBar.locator('.message-fork').evaluate(node=>getComputedStyle(node).display),'none',`${layout}: 分支仍按需浮出`);
        await user.locator('.message-body').hover();
        assert.notEqual(await userBar.locator('.message-edit').evaluate(node=>getComputedStyle(node).display),'none');
        assert.notEqual(await userBar.locator('.message-fork').evaluate(node=>getComputedStyle(node).display),'none');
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

test('触屏点按回复浮出操作，点别处收起，点折叠块不触发',{skip},async()=>{
  const browser=await launch();
  try{
    const {page,context,errors}=await openApp(browser,{layout:'compact',touch:true,hash:'#chat-web~local',gateway:createGateway({rows})});
    try{
      const reply=page.locator('#messages [data-key=reply]'),opacity=()=>reply.locator('.message-actions').evaluate(node=>getComputedStyle(node).opacity);
      await reply.locator('.message-body').waitFor();
      assert.equal(await opacity(),'0');
      await reply.locator('.message-body p').first().tap();
      assert.equal(await reply.getAttribute('data-actions-open'),'');
      await page.locator('#timeline').tap({position:{x:5,y:5}});
      assert.equal(await reply.getAttribute('data-actions-open'),null,'点别处收起');
      await reply.locator('.memory-citations summary').tap();
      assert.equal(await reply.getAttribute('data-actions-open'),null,'点折叠块只展开引用');
      // 点复制会弹出复制选项对话框，挡住后续点按，放在最后。
      await reply.locator('.message-body p').first().tap();
      await page.waitForFunction(()=>getComputedStyle(document.querySelector('[data-key=reply] .message-actions')).opacity==='1');
      await reply.locator('.message-copy').tap();
      assert.equal(await reply.getAttribute('data-actions-open'),'','点工具条里的按钮不收起');
      assert.deepEqual(errors,[]);
    }finally{await context.close();}
  }finally{await browser.close();}
});
