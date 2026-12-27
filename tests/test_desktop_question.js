'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

class Node{
  constructor(tag,cls='',text){this.tag=tag;this.className=cls;this.dataset={};this.children=[];this.text=text===undefined?'':String(text);}
  append(...items){this.children.push(...items);}
  get textContent(){return this.text+this.children.map(item=>item.textContent).join('');}
  all(match){return [this,...this.children.flatMap(item=>item.all('*'))].filter(node=>match==='*'||node.tag===match||node.className.split(' ').includes(match));}
}
const app=readFileSync(require.resolve('../web/app.js'),'utf8');
function setup(language){
  const root={children:[],insertBefore(card){card.remove=()=>root.children.splice(root.children.indexOf(card),1);this.children.push(card);}};
  const dictionary={};
  for(const key of [' 正在电脑上等你回答','请回电脑上回答。从这里发消息不会回答这个问题。','可多选',' 正在电脑上等你确认计划','请回电脑上确认。从这里发消息不会批准或退回这份计划。']){
    const line=readFileSync(require.resolve('../web/i18n.js'),'utf8').split('\n').find(text=>text.startsWith('"'+key+'":'));
    assert.ok(line,'缺少英文翻译：'+key);dictionary[key]=JSON.parse('{'+line.replace(/,\s*$/,'')+'}')[key];
  }
  const rendered=[];
  const context={renderMarkdown:(node,text)=>{rendered.push(text);node.append(new Node('p','',text));},approvalStamp:'',state:{agent:'zcode'},t:key=>language==='en'?dictionary[key]||key:key,
    BridgeI18n:{language:()=>language,agentLabel:kind=>kind==='zcode'?'ZCode':kind},$:()=>root,orderedApprovals:requests=>requests,el:(...args)=>new Node(...args)};
  const render=app.slice(app.indexOf('function renderApprovals('),app.indexOf('function renderComputerApproval'));
  const card=app.slice(app.indexOf('function renderDesktopQuestion('),app.indexOf('function renderAcpApproval('))+app.slice(app.indexOf('function planOperations('),app.indexOf('function renderAcpInput('));
  vm.runInNewContext(render+card+'\nthis.render=renderApprovals;',context);
  return {root,rendered,render:context.render};
}
const request={id:'zcode-ask',method:'desktop/question',supported:false,params:{question:true,questions:[
  {header:'质量指标',question:'“质量”你希望怎么衡量？',multiSelect:true,options:[{label:'功能检查通过率',description:'12 项自动判分'},{label:'<b>时延</b>',description:''}]},
  {header:'',question:'占用多久？',multiSelect:false,options:[]}]}};

test('电脑上的提问列出每个问题和全部选项，但没有任何可提交的控件',()=>{
  const {root,render}=setup('zh');render([request]);
  const card=root.children[0];
  assert.equal(card.dataset.request,'zcode-ask');
  assert.match(card.textContent,/^ZCode 正在电脑上等你回答请回电脑上回答。从这里发消息不会回答这个问题。/);
  assert.equal(card.all('desktop-question-item').length,2);
  assert.deepEqual(card.all('desktop-question-label').map(node=>node.textContent),['质量指标 · 可多选']);
  assert.deepEqual(card.all('desktop-question-text').map(node=>node.textContent),['“质量”你希望怎么衡量？','占用多久？']);
  assert.deepEqual(card.all('li').map(node=>node.textContent),['功能检查通过率12 项自动判分','<b>时延</b>']);
  for(const tag of ['button','input','select','textarea','form'])assert.equal(card.all(tag).length,0);
});

test('回答后卡片消失，英文界面有对应文案',()=>{
  const {root,render}=setup('en');render([request]);
  assert.match(root.children[0].textContent,/^ZCode is waiting for your answer on the computerAnswer it on the computer\./);
  assert.match(root.children[0].textContent,/质量指标 · Select any/);
  render([]);
  assert.equal(root.children.length,0);
});

test('电脑上等确认的计划可展开查看正文和请求的操作，但不能在这里批准',()=>{
  const plan={id:'zcode-plan-1',method:'desktop/question',supported:false,params:{planContent:'# 方案\n\n第一步',allowedPrompts:[{prompt:'run tests',tool:'Bash'}]}};
  const {root,rendered,render}=setup('zh');render([plan]);
  const card=root.children[0];
  assert.equal(card.dataset.request,'zcode-plan-1');
  assert.match(card.textContent,/^ZCode 正在电脑上等你确认计划请回电脑上确认。从这里发消息不会批准或退回这份计划。/);
  assert.deepEqual(rendered,['# 方案\n\n第一步']);
  assert.deepEqual(card.all('summary').map(node=>node.textContent),['查看计划','请求允许的操作 (1)']);
  assert.deepEqual(card.all('li').map(node=>node.textContent),['run tests (Bash)']);
  for(const tag of ['button','input','select','textarea','form'])assert.equal(card.all(tag).length,0);
  delete plan.params.allowedPrompts;render([{...plan}]);
  assert.deepEqual(root.children[0].all('summary').map(node=>node.textContent),['查看计划']);
  const english=setup('en');english.render([plan]);
  assert.match(english.root.children[0].textContent,/^ZCode is waiting on the computer for you to approve its planApprove it on the computer\./);
});
