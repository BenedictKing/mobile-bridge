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

test('team issue stages stay distinguishable in both languages',()=>{
  const i18n=loadI18n('en');
  const labels=['待开始','处理中','等待处理','已解决','已关闭'].map(label=>i18n.t(label));
  assert.equal(new Set(labels).size,labels.length,labels.join(' / '));
});
