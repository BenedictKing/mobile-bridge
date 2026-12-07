'use strict';
const test=require('node:test');
const assert=require('node:assert/strict');
const {createLazyLoader}=require('../web/lazy.js');

function harness(manifest={},failures=[],fetchImpl){
  const requests=[],nodes=[];
  const document={
    getElementById:id=>id==='bridge-assets'?{textContent:JSON.stringify(manifest)}:null,
    createElement:tag=>({tag,dataset:{},remove(){this.removed=true;}}),
    head:{append(node){
      requests.push(node.dataset.bridgeLazy);nodes.push(node);
      const path=node.dataset.bridgeLazy;
      queueMicrotask(()=>{
        const count=requests.filter(value=>value===path).length;
        if(failures.includes(path)&&count===1)node.onerror();
        else node.onload();
      });
    }},
  };
  return {loader:createLazyLoader(document,fetchImpl),requests,nodes};
}

test('lazy groups do not request assets until their entry is used',async()=>{
  const {loader,requests}=harness();
  assert.deepEqual(requests,[]);
  await loader.load('accounts');
  assert.deepEqual(requests,['/account.js','/accounts.js','/pool.js']);
});

test('production manifest maps deferred assets to hashed URLs',async()=>{
  const {loader,nodes}=harness({'/account.js':'/account.0123456789ab.js'});
  await loader.load('accounts');
  assert.equal(nodes[0].src,'/account.0123456789ab.js');
  assert.equal(nodes[0].async,false);
});

test('concurrent entry calls share one group load',async()=>{
  const {loader,requests}=harness();
  const first=loader.load('graph'),second=loader.load('graph');
  assert.equal(first,second);
  await Promise.all([first,second]);
  assert.deepEqual(requests,['/vendor/dagre.min.js']);
});

test('markdown dependencies finish before the renderer and styles load in parallel',async()=>{
  const {loader,requests}=harness();
  await loader.load('markdown');
  assert.deepEqual(requests.slice(0,4),[
    '/vendor/katex/katex.min.css','/vendor/markdown-it.min.js','/vendor/katex/katex.min.js','/vendor/texmath.js',
  ]);
  assert.deepEqual(requests.slice(4),['/diff.js','/markdown.js']);
});

test('first team canvas load waits for Dagre before requesting the canvas',async()=>{
  const dagre='/vendor/dagre.min.js';
  const {loader,requests}=harness();
  await loader.load('teamCanvas');
  assert.deepEqual(requests,[dagre,'/team-canvas.js']);

  const failed=harness({},[dagre]);
  await assert.rejects(failed.loader.load('teamCanvas'),/dagre\.min\.js/);
  assert.deepEqual(failed.requests,[dagre]);
});

test('team canvas reuses graph layout and swarm stays independent',async()=>{
  const {loader,requests}=harness();
  await loader.load('graph');
  await loader.load('teamCanvas');
  assert.deepEqual(requests,['/vendor/dagre.min.js','/team-canvas.js']);
  await loader.load('swarm');
  assert.deepEqual(requests,['/vendor/dagre.min.js','/team-canvas.js','/team-swarm.js']);
});

test('a failed final resource retries without downloading successful dependencies again',async()=>{
  const {loader,requests,nodes}=harness({},['/markdown.js']);
  await assert.rejects(loader.load('markdown'),/markdown\.js/);
  assert.equal(nodes.at(-1).removed,true);
  await loader.load('markdown');
  assert.equal(requests.filter(path=>path==='/markdown.js').length,2);
  assert.equal(requests.filter(path=>path==='/vendor/katex/katex.min.js').length,1);
});

function indexWith(manifest){
  const html=`<script id="bridge-assets" type="application/json">${JSON.stringify(manifest)}</script>`;
  return async()=>({ok:true,text:async()=>html});
}

test('a hashed asset missing after a gateway upgrade asks for a page refresh',async()=>{
  const canvas='/team-canvas.js',stale={[canvas]:'/team-canvas.aaaaaaaaaaaa.js'};
  const {loader}=harness(stale,[canvas],indexWith({[canvas]:'/team-canvas.bbbbbbbbbbbb.js'}));
  await assert.rejects(loader.load('teamCanvas'),error=>error.outdated===true&&/刷新页面/.test(error.message));
});

test('a hashed asset failure in the current build keeps the original error',async()=>{
  const canvas='/team-canvas.js',current={[canvas]:'/team-canvas.aaaaaaaaaaaa.js'};
  const same=harness(current,[canvas],indexWith(current));
  await assert.rejects(same.loader.load('teamCanvas'),error=>!error.outdated&&/资源加载失败：\/team-canvas\.js/.test(error.message));
  const offline=harness(current,[canvas],async()=>{throw Error('offline');});
  await assert.rejects(offline.loader.load('teamCanvas'),error=>!error.outdated&&/资源加载失败/.test(error.message));
  let fetched=false;
  const dev=harness({},[canvas],async()=>{fetched=true;return {ok:true,text:async()=>''};});
  await assert.rejects(dev.loader.load('teamCanvas'),/资源加载失败/);
  assert.equal(fetched,false);
});

test('unknown groups fail without side effects',async()=>{
  const {loader,requests}=harness();
  await assert.rejects(loader.load('missing'),/未知延迟资源组/);
  assert.deepEqual(requests,[]);
});
