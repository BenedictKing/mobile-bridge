'use strict';
// @ts-check
const BridgeLazy=(()=>{
  const groups={
    accounts:{scripts:['/account.js','/accounts.js','/pool.js']},
    markdown:{
      styles:['/vendor/katex/katex.min.css'],
      scripts:['/vendor/markdown-it.min.js','/vendor/katex/katex.min.js','/vendor/texmath.js'],
      after:['/diff.js','/markdown.js'],
    },
    graph:{scripts:['/vendor/dagre.min.js']},
    teamCanvas:{scripts:['/vendor/dagre.min.js','/team-canvas.js']},
    swarm:{scripts:['/team-swarm.js']},
  };
  const manifestPattern=/<script id="bridge-assets" type="application\/json">([^<]*)<\/script>/;
  function createLazyLoader(doc,fetchImpl=globalThis.fetch?.bind(globalThis)){
    const resources=new Map(),loading=new Map();
    let assets=null;
    function asset(path){
      if(!assets){
        const manifest=doc.getElementById('bridge-assets');
        assets=manifest?JSON.parse(manifest.textContent||'{}'):{};
      }
      return assets[path]||path;
    }
    // 哈希地址只在构建内有效：网关升级重启后，旧页面清单里的地址不再存在，重试同一地址永远失败。
    // 失败时拉取最新首页比对清单，地址变了就说明页面过期，需要整页刷新。
    async function outdated(path,url){
      if(url===path||typeof fetchImpl!=='function')return false;
      try{
        const response=await fetchImpl('/',{cache:'no-store',credentials:'same-origin'});
        if(!response.ok)return false;
        const match=manifestPattern.exec(await response.text());
        return !!match&&JSON.parse(match[1])[path]!==url;
      }catch{return false;}
    }
    function loadElement(path,kind){
      const url=asset(path),key=kind+':'+url;
      if(resources.has(key))return resources.get(key);
      const promise=new Promise((resolve,reject)=>{
        const node=doc.createElement(kind==='script'?'script':'link');
        if(kind==='script'){node.src=url;node.async=false;}
        else{node.rel='stylesheet';node.href=url;}
        node.dataset.bridgeLazy=path;
        node.onload=()=>resolve();
        node.onerror=async()=>{
          node.remove();
          if(!await outdated(path,url))return reject(Error('资源加载失败：'+path));
          reject(Object.assign(Error('网关已更新，请刷新页面后重试'),{outdated:true}));
        };
        doc.head.append(node);
      });
      resources.set(key,promise);
      promise.catch(()=>resources.delete(key));
      return promise;
    }
    async function loadScripts(paths=[]){for(const path of paths)await loadElement(path,'script');}
    function load(name){
      if(loading.has(name))return loading.get(name);
      const group=groups[name];
      if(!group)return Promise.reject(Error('未知延迟资源组：'+name));
      const promise=(async()=>{
        await Promise.all([
          Promise.all((group.styles||[]).map(path=>loadElement(path,'style'))),
          loadScripts(group.scripts),
        ]);
        await loadScripts(group.after);
      })();
      loading.set(name,promise);
      promise.catch(()=>loading.delete(name));
      return promise;
    }
    return {load};
  }
  if(typeof module!=='undefined')module.exports={createLazyLoader,groups};
  return typeof document==='undefined'?null:createLazyLoader(document);
})();
