'use strict';

const BridgePendingInbox=(()=>{
  const labels={permission:'权限确认',plan:'计划审阅',question:'Agent 提问',input:'需要回复',dispatch:'批准派发'};
  const t=key=>BridgeI18n.t(key);
  const node=(tag,cls,text)=>{
    const element=document.createElement(tag);
    if(cls)element.className=cls;
    if(text)element.textContent=text;
    return element;
  };
  function rowKey(row){
    return JSON.stringify([row.agent,row.host,row.sessionId,row.requestId,row.teamId,row.runId,row.actionKey]);
  }
  function create({button,badge,dialog,list,status,retry,refresh,open,empty}){
    let rows=null,failed=false,stamp='';
    function render(){
      badge.textContent=String(rows?.length||0);
      badge.hidden=!rows?.length;
      if(!dialog.open)return;
      status.textContent=failed?t('待处理刷新失败'):rows===null?t('正在加载…'):rows.length?'':t('没有待处理的请求');
      retry.hidden=!failed;
      const nextStamp=JSON.stringify([BridgeI18n.language(),rows]);
      if(nextStamp===stamp)return;
      stamp=nextStamp;
      const focused=document.activeElement?.dataset?.inboxKey;
      const entries=(rows||[]).map(row=>{
        const item=node('li','pending-inbox-item');
        const link=node('button','pending-inbox-row');
        link.type='button';
        link.dataset.inboxKey=rowKey(row);
        const lead=node('span','pending-inbox-lead');
        const title=row.title||(row.runId?t('运行详情'):t('未命名聊天'));
        lead.append(node('strong','pending-inbox-source',title),node('span','pending-inbox-kind',t(labels[row.kind]||labels.permission)));
        link.append(lead);
        const source=row.runId?row.teamName:[BridgeI18n.agentTag(row.agent)||row.agent,row.host==='local'?'':row.host].filter(Boolean).join(' · ');
        if(source)link.append(node('span','pending-inbox-meta',source));
        if(row.summary)link.append(node('span','pending-inbox-summary',row.summary));
        link.onclick=()=>open(row);
        item.append(link);
        return item;
      });
      list.replaceChildren(...entries);
      if(focused){
        const replacement=entries.find(item=>item.firstChild.dataset.inboxKey===focused);
        (replacement?.firstChild||dialog.querySelector('[autofocus]'))?.focus({preventScroll:true});
      }
    }
    button.onclick=()=>{
      // 已确认没有待处理时不弹整屏面板，只轻提示一句，同时后台刷新一次。
      if(empty&&rows&&!rows.length&&!failed){empty();refresh();return;}
      dialog.showModal();
      render();
      refresh();
    };
    dialog.querySelector('[data-pending-close]').onclick=()=>dialog.close();
    retry.onclick=refresh;
    return {
      received(value){
        if(!Array.isArray(value))return;
        rows=value;
        failed=false;
        render();
      },
      fail(){
        failed=true;
        render();
      },
      reset(){
        rows=null;
        failed=false;
        stamp='';
        list.replaceChildren();
        render();
      },
      render
    };
  }
  function reveal(container,field,id){
    const card=[...container.querySelectorAll('[data-'+field+']')].find(element=>element.getAttribute('data-'+field)===String(id));
    if(!card)return false;
    card.tabIndex=-1;
    card.scrollIntoView({block:'nearest'});
    card.focus({preventScroll:true});
    return true;
  }
  return {create,reveal};
})();
if(typeof module!=='undefined')module.exports=BridgePendingInbox;
