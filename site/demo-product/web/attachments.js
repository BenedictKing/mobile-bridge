'use strict';
// 与网关 uploads.MaxFolderFiles 保持一致。
const MAX_FOLDER_FILES=1000;
class ChatAttachments {
  constructor({root,button,input,upload,onChange,preview,paste,drop,thumbnail}){
    Object.assign(this,{root,button,input,upload,onChange,preview,thumbnail,drop});this.key=null;this.rows=[];this.drafts=new Map();this.locked=false;
    button.onclick=()=>input.click();input.onchange=()=>{this.add([...input.files]);input.value='';};
    paste?.addEventListener('paste',event=>{
      const files=[...event.clipboardData?.files||[]];
      if(files.length){event.preventDefault();this.add(files);}
    });
    // 整个聊天区都可作为拖拽目标；仅对文件拖拽给出悬停反馈并接管放置。
    const draggingFiles=event=>[...event.dataTransfer?.types||[]].includes('Files');
    drop?.addEventListener('dragover',event=>{if(draggingFiles(event))event.preventDefault();});
    drop?.addEventListener('dragenter',event=>{if(this.key&&!this.locked&&draggingFiles(event))drop.classList.add('drag-target');});
    drop?.addEventListener('dragleave',event=>{if(!drop.contains(event.relatedTarget))drop.classList.remove('drag-target');});
    drop?.addEventListener('drop',event=>{
      drop.classList.remove('drag-target');
      if(!draggingFiles(event))return;
      event.preventDefault();
      // 拖入文件夹时 files 里只有一个读不出内容的目录占位；条目须在事件内同步取出，事件结束后即失效。
      const entries=[...event.dataTransfer.items||[]].filter(item=>item.kind==='file').map(item=>item.webkitGetAsEntry?.()).filter(Boolean);
      if(entries.some(entry=>entry.isDirectory)){this.addEntries(entries);return;}
      const files=[...event.dataTransfer.files];
      if(files.length)this.add(files);
    });
  }
  // 文件夹整体作为一个附件：保留目录结构逐个上传，Agent 收到的是网关上这个文件夹的路径。
  // 跳过以 . 开头的隐藏项；文件数超过上限即停止遍历，交给 add 统一报错。
  async addEntries(entries){
    if(!this.key||this.locked)return;
    const key=this.key,items=[];
    const file=entry=>new Promise((resolve,reject)=>entry.file(resolve,reject));
    const batch=reader=>new Promise((resolve,reject)=>reader.readEntries(resolve,reject));
    const walk=async(entry,prefix,folder)=>{
      if(folder.items.length>MAX_FOLDER_FILES||entry.name.startsWith('.'))return;
      if(entry.isFile){const value=await file(entry);folder.items.push({file:value,path:prefix+entry.name});folder.size+=value.size;return;}
      if(!entry.isDirectory)return;
      const reader=entry.createReader(),children=[];
      for(let rows=await batch(reader);rows.length;rows=await batch(reader))children.push(...rows);
      for(const child of children.sort((a,b)=>a.name.localeCompare(b.name)))await walk(child,prefix+entry.name+'/',folder);
    };
    try{
      for(const entry of entries){
        if(entry.isFile)items.push(await file(entry));
        else if(entry.isDirectory){
          const folder={folder:true,name:entry.name,size:0,items:[]};
          const reader=entry.createReader(),children=[];
          for(let rows=await batch(reader);rows.length;rows=await batch(reader))children.push(...rows);
          for(const child of children.sort((a,b)=>a.name.localeCompare(b.name)))await walk(child,'',folder);
          items.push(folder);
        }
      }
    }catch{if(this.key===key){this.error='无法读取拖入的文件夹';this.render();}return;}
    if(this.key===key)this.add(items);
  }
  open(key){this.key=key;this.error='';if(!this.drafts.has(key)){let saved=[];try{saved=JSON.parse(sessionStorage.getItem('attachments:'+key)||'[]');}catch{}this.drafts.set(key,saved.map(row=>({...row,status:'ready'})));}this.rows=this.drafts.get(key);this.render();}
  save(key,rows){try{sessionStorage.setItem('attachments:'+key,JSON.stringify(rows.filter(r=>r.status==='ready').map(({id,name,size,image,thumb,thumbWidth,thumbHeight,folder,files})=>({id,name,size,image,thumb,thumbWidth,thumbHeight,folder,files}))));}catch{}}
  add(files){
    if(!this.key||this.locked)return;
    const folders=files.filter(f=>f.folder),plain=files.filter(f=>!f.folder);
    if(this.rows.length+files.length>10){this.error='每条消息最多添加 10 个不同附件';this.render();return;}
    if(plain.some(f=>!f.size||f.size>20*1024*1024)){this.error='每个附件需为 1 字节至 20 MB';this.render();return;}
    if(folders.some(f=>!f.items.length)){this.error='文件夹中没有可添加的文件';this.render();return;}
    if(folders.some(f=>f.items.length>MAX_FOLDER_FILES)){this.error='文件夹最多包含 1000 个文件';this.render();return;}
    if(folders.some(f=>f.items.some(item=>item.file.size>20*1024*1024))){this.error='文件夹中的每个文件不能超过 20 MB';this.render();return;}
    if([...this.rows,...files].reduce((n,f)=>n+f.size,0)>100*1024*1024){this.error='每条消息的附件总计不能超过 100 MB';this.render();return;}
    this.error='';const key=this.key,rows=this.rows;
    for(const file of files){
      if(file.folder){rows.push({id:uuid(),name:file.name,size:file.size,folder:true,files:file.items.length,items:file.items,done:0,status:'pending'});continue;}
      const row={id:uuid(),name:file.name,size:file.size,file,status:'pending'};
      if(typeof File!=='undefined'&&file instanceof File&&typeof URL?.createObjectURL==='function')row.objectUrl=URL.createObjectURL(file);
      rows.push(row);
    }
    this.render();this.uploadPending(key,rows);
  }
  async uploadPending(key,rows){
    for(const row of rows.filter(r=>r.status==='pending')){
      if(row.status!=='pending'||!rows.includes(row))continue;
      row.status='uploading';if(this.key===key)this.render();
      try{
        if(row.folder){
          // 逐个上传并记录进度；重试从未完成处继续，服务端对相同内容幂等。
          let result;
          while(row.done<row.items.length){
            const item=row.items[row.done];
            result=await this.upload(key,row.id,item.file,{name:row.name,path:item.path});
            row.done++;
            if(!rows.includes(row))break;
            if(this.key===key)this.render();
          }
          Object.assign(row,result||{},{status:'ready'});delete row.items;
        }else{
          const result=await this.upload(key,row.id,row.file);Object.assign(row,result,{status:'ready'});
        }
        if(row.image&&this.thumbnail){
          try{
            const thumb=await this.thumbnail(key,row.id,row.file);
            Object.assign(row,thumb,{thumb:thumb.mime||thumb.image||'image/webp'});
            if(row.objectUrl&&typeof URL?.revokeObjectURL==='function')URL.revokeObjectURL(row.objectUrl);
            delete row.objectUrl;
          }catch{}
        }
      }
      catch(error){row.status='failed';row.error=error.message;}
      if(this.drafts.get(key)===rows){this.save(key,rows);if(this.key===key)this.render();}
    }
  }
  ready(){return this.rows.every(r=>r.status==='ready');}
  ids(){return this.rows.map(r=>r.id);}
  names(key,ids){const rows=this.drafts.get(key)||[];return ids.map(id=>rows.find(row=>row.id===id)?.name||id);}
  setLocked(value){this.locked=value;this.render();}
  clear(key,ids){
    const rows=this.drafts.get(key)||[];
    for(let i=rows.length-1;i>=0;i--)if(ids.includes(rows[i].id)){
      if(rows[i].objectUrl&&typeof URL?.revokeObjectURL==='function')URL.revokeObjectURL(rows[i].objectUrl);
      rows.splice(i,1);
    }
    if(this.drafts.get(key)===rows){this.save(key,rows);if(this.key===key)this.render();}
  }
  reset(){
    for(const rows of this.drafts.values())for(const row of rows)if(row.objectUrl&&typeof URL?.revokeObjectURL==='function')URL.revokeObjectURL(row.objectUrl);
    this.key=null;this.rows=[];this.drafts.clear();this.error='';this.render();
  }
  async thumbnailBlob(file){
    let width,height,source;
    if(typeof createImageBitmap==='function'){
      source=await createImageBitmap(file);width=source.width;height=source.height;
    }else if(typeof Image==='function'&&typeof URL?.createObjectURL==='function'){
      source=await new Promise((resolve,reject)=>{const image=new Image();image.onload=()=>resolve(image);image.onerror=()=>reject(new Error('无法解码图片'));image.src=URL.createObjectURL(file);});
      width=source.naturalWidth;height=source.naturalHeight;
    }else throw Error('无法生成缩略图');
    const scale=Math.min(1,640/Math.max(width,height)),canvas=document.createElement('canvas');
    canvas.width=Math.max(1,Math.round(width*scale));canvas.height=Math.max(1,Math.round(height*scale));
    const context=canvas.getContext('2d');context.drawImage(source,0,0,canvas.width,canvas.height);
    const close=()=>{if('close' in source&&typeof source.close==='function')source.close();};
    const encode=type=>canvas.convertToBlob
      ?canvas.convertToBlob({type,quality:.8})
      :new Promise((resolve,reject)=>canvas.toBlob(value=>value?resolve(value):reject(new Error('无法生成缩略图')),type,.8));
    let blob=await encode('image/webp');
    if(blob.type!=='image/webp')blob=await encode('image/jpeg');
    close();return {data:blob,width:canvas.width,height:canvas.height,mime:blob.type||'image/jpeg'};
  }
  render(){
    const t=BridgeI18n.t,node=(tag,text,cls)=>{const n=document.createElement(tag);if(text)n.textContent=text;if(cls)n.className=cls;return n;};
    this.root.replaceChildren();this.button.disabled=!this.key||this.locked;
    this.drop?.setAttribute('data-drop-hint',t('松开以添加附件'));
    if(this.error)this.root.append(node('p',t(this.error),'error'));
    for(const row of this.rows){
      const card=node('div',null,'attachment-chip'),info=node('div',null,'attachment-info');
      if(row.image){
        const image=node('img',null,'attachment-thumb');image.alt=row.name;image.decoding='async';
        image.src=(row.status==='ready'&&row.thumb&&this.preview&&this.key)?this.preview(this.key,row.id):(row.objectUrl||'');
        if(row.status==='ready'&&this.preview&&this.key){
          image.dataset.imagePreview=this.preview(this.key,row.id)+'&variant=original';
          image.dataset.imageName=row.name;image.tabIndex=0;image.setAttribute('role','button');
          image.setAttribute('aria-label',t('预览图片')+' '+row.name);
        }
        image.onerror=()=>{if(!image.dataset.publicFallback)image.remove();};card.append(image);
      }
      info.append(node('strong',row.folder?row.name+'/':row.name));
      const progress=row.folder&&row.status==='uploading'?' '+row.done+'/'+row.files:'';
      const status=row.status==='ready'?t('已上传'):row.status==='failed'?t(row.error):t('正在上传…')+progress;
      const size=(row.size/1024/1024>=1?(row.size/1024/1024).toFixed(1)+' MB':Math.ceil(row.size/1024)+' KB');
      info.append(node('small',(row.folder?row.files+' '+t('个文件 · 文件夹')+' · ':'')+size+' · '+status,row.status==='failed'?'error':''));card.append(info);
      if(row.status==='failed'){
        const retry=node('button',t('重试'),'plain');retry.type='button';retry.disabled=this.locked;
        retry.onclick=()=>{row.status='pending';this.uploadPending(this.key,this.rows);};card.append(retry);
      }
      const remove=node('button',null,'attachment-remove');remove.append(BridgeIcons.close());remove.type='button';remove.disabled=this.locked;remove.setAttribute('aria-label',t('移除附件')+' '+row.name);
      remove.onclick=()=>{this.rows.splice(this.rows.indexOf(row),1);this.error='';this.save(this.key,this.rows);this.render();};card.append(remove);this.root.append(card);
    }
    this.root.hidden=!this.rows.length&&!this.error;this.onChange?.();
  }
}
if(typeof module!=='undefined')module.exports={ChatAttachments};
