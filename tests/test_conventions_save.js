'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {readFileSync}=require('node:fs');
const vm=require('node:vm');

// 从 app.js 抽出产物路径约定的读写段（与 test_user_settings.js 的抽取惯例一致）。
// 保存失败后要先重读再写原因：重读开头会清掉错误文字，顺序反了用户就看不到失败原因。
function load({failSave=false}={}){
  const source=readFileSync(require.resolve('../web/app.js'),'utf8');
  const start=source.indexOf('let conventionsRequest='),end=source.indexOf('let compactDefault=',start);
  assert.ok(start>=0&&end>start,'conventions block not found in app.js');
  const nodes={'conventions-artifact-paths':{checked:false,disabled:false,onchange:null},'conventions-error':{textContent:''}};
  const calls=[];let stored=false;
  const context={
    $:id=>nodes[id],t:value=>value,window:{},
    api:async(path,body)=>{
      assert.equal(path,'/api/conventions');
      if(body===undefined)return{artifactPaths:stored};
      calls.push(body);
      if(failSave)throw new Error('save failed');
      stored=Boolean(body.artifactPaths);
      return{artifactPaths:stored};
    },
  };
  vm.runInNewContext(source.slice(start,end)+'\nthis.loadConventions=window.loadConventions;this.saveConventions=saveConventions;this.dirty=()=>conventionsDirty;',context);
  return{calls,context,input:nodes['conventions-artifact-paths'],error:nodes['conventions-error']};
}

test('a failed conventions save keeps its reason visible and returns to the stored value',async()=>{
  const {calls,context,input,error}=load({failSave:true});
  await context.loadConventions();
  input.checked=true;input.onchange();
  assert.equal(await context.saveConventions(),false);
  assert.equal(error.textContent,'save failed');
  assert.equal(input.checked,false);
  assert.equal(input.disabled,false);
  assert.equal(context.dirty(),false);
  assert.equal(calls.length,1);
});

test('a successful conventions save commits the staged choice',async()=>{
  const {calls,context,input,error}=load();
  await context.loadConventions();
  input.checked=true;input.onchange();
  assert.equal(await context.saveConventions(),true);
  assert.equal(calls.length,1);
  assert.equal(calls[0].artifactPaths,true);
  assert.equal(input.disabled,false);
  assert.equal(context.dirty(),false);
  assert.equal(error.textContent,'');
  await context.loadConventions();
  assert.equal(input.checked,true);
});

test('an untouched conventions switch is not submitted',async()=>{
  const {calls,context}=load();
  await context.loadConventions();
  assert.equal(await context.saveConventions(),true);
  assert.equal(calls.length,0);
});
