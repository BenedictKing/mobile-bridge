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
  for(const key of [' 正在电脑上等你回答','请回电脑上回答。从这里发消息不会回答这个问题。','可多选']){
    const line=readFileSync(require.resolve('../web/i18n.js'),'utf8').split('\n').find(text=>text.startsWith('"'+key+'":'));
    assert.ok(line,'缺少英文翻译：'+key);dictionary[key]=JSON.parse('{'+line.replace(/,\s*$/,'')+'}')[key];
  }
  const context={approvalStamp:'',state:{agent:'zcode'},t:key=>language==='en'?dictionary[key]||key:key,
    BridgeI18n:{language:()=>language,agentLabel:kind=>kind==='zcode'?'ZCode':kind},$:()=>root,orderedApprovals:requests=>requests,el:(...args)=>new Node(...args)};
  const render=app.slice(app.indexOf('function renderApprovals('),app.indexOf('function renderComputerApproval'));
  const card=app.slice(app.indexOf('function renderDesktopQuestion('),app.indexOf('function renderAcpApproval('));
  vm.runInNewContext(render+card+'\nthis.render=renderApprovals;',context);
  return {root,render:context.render};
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
