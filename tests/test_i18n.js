const test=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');

const source=fs.readFileSync(path.join(__dirname,'../web/i18n.js'),'utf8');

function loadI18n(language){
  const previous=global.localStorage;
  global.localStorage={getItem:key=>key==='bridge-language'?language:null};
  try{
    delete require.cache[require.resolve('../web/i18n.js')];
    return require('../web/i18n.js');
  }finally{global.localStorage=previous;}
}

test('i18n dictionary has no duplicate source keys',()=>{
  // 对象字面量里重复的 key 会静默覆盖前一条译文（曾让看板两列都显示 Pending）。
  const start=source.indexOf('const en={'),end=source.indexOf('\n};',start);
  const keys=[...source.slice(start,end).matchAll(/"((?:[^"\\]|\\.)*)"\s*:\s*"/g)].map(match=>match[1]);
  const duplicates=keys.filter((key,index)=>keys.indexOf(key)!==index);
  assert.deepEqual([...new Set(duplicates)],[]);
});

test('chinese mode keeps source strings that are already english',()=>{
  const i18n=loadI18n('zh');
  for(const [key,value] of Object.entries(i18n.dictionary))if(key===value)assert.equal(i18n.t(key),key,key);
  assert.equal(i18n.t('Agent'),'Agent');
});

test('agent names prefer the label the gateway derived from the chat source',()=>{
  const i18n=loadI18n('zh');
  assert.equal(i18n.agentTag('workbuddy'),'CodeBuddy');
  assert.equal(i18n.agentTag('workbuddy','WorkBuddy'),'WorkBuddy');
  assert.equal(i18n.agentLabel('workbuddy'),'CodeBuddy');
  assert.equal(i18n.agentLabel('workbuddy','WorkBuddy'),'WorkBuddy');
  assert.equal(i18n.agentTag('unknown'),'');
});

test('team issue stages stay distinguishable in both languages',()=>{
  const i18n=loadI18n('en');
  const labels=['待开始','处理中','等待处理','已解决','已关闭'].map(label=>i18n.t(label));
  assert.equal(new Set(labels).size,labels.length,labels.join(' / '));
});

test('server-generated goal outcome texts all have english entries',()=>{
  // 目标评估的说明、审查原因和接口错误由后端以中文固定文案返回，前端按词条翻译；
  // 新增或改写文案时漏登记英文，英文界面就会直接显示中文。动态内容不得拼进这些句子。
  const {dictionary}=loadI18n('en');
  const files=['internal/team/goal_outcome.go','internal/team/goal_review.go','internal/httpd/team_goals.go'];
  const missing=[];
  for(const file of files){
    fs.readFileSync(path.join(__dirname,'..',file),'utf8').split('\n').forEach((line,index)=>{
      for(const match of line.replace(/\/\/.*$/,'').matchAll(/"((?:[^"\\]|\\.)*)"/g))
        if(/[\u4e00-\u9fff]/.test(match[1])&&dictionary[match[1]]===undefined)missing.push(file+':'+(index+1)+' '+match[1]);
    });
  }
  assert.deepEqual(missing,[]);
});

test('team echo templates all have english entries',()=>{
  // 最近回音由前端按模板本地化（teams.go teamEchoEvent）；漏登记英文的模板会在英文界面显示中文。
  const {dictionary}=loadI18n('en');
  const source=fs.readFileSync(path.join(__dirname,'../internal/httpd/teams.go'),'utf8');
  const start=source.indexOf('func teamEchoEvent('),end=source.indexOf('\nfunc ',start+1);
  assert.ok(start>0&&end>start,'未找到 teamEchoEvent');
  const missing=[...source.slice(start,end).matchAll(/"((?:[^"\\]|\\.)*)"/g)].map(match=>match[1])
    .filter(text=>/[一-鿿]/.test(text)&&dictionary[text]===undefined);
  assert.deepEqual(missing,[]);
});
