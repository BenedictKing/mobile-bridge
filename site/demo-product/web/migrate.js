/* Cross-agent session migration entry, rendered inside the chat details dialog. */
const MIGRATE_SCOPES=[
  {key:'full',label:'完全复制历史'},
  {key:'main',label:'只复制主要历史'},
  {key:'latest',label:'只复制最新提问和结果'}];
function migrationNotice(migration){
  if(!migration)return '';
  const text=value=>typeof BridgeI18n==='undefined'?value:BridgeI18n.t(value);
  if(migration.state==='tracking_closed')return text('迁移追踪已结束，未确认目标已收到内容；网关不会重发。');
  if(migration.state==='dispatching')return text('迁移发送结果待确认，请在目标 App 核实；不会自动重复发送。');
  const warning=String(migration.warning||'').trim();
  return text('迁移尚未发送，正文已保存。')+(warning?' '+text(warning):'');
}
class MigrateControl {
  // allowed=false 时不提供迁移目标（团队主控：迁走会脱离团队，换主控走团队设置）；
  // 同 Agent 的网关转录压缩走 migrate()，不受影响。
  constructor({root,request,onMigrated=()=>{},onError=()=>{},onBusy=()=>{},enabled=()=>true,allowed=()=>true}){
    Object.assign(this,{root,request,onMigrated,onError,onBusy,enabled,allowed});
    this.view=null;this.busy=false;this.picked=null;
    this.prepared=null;this.choice={model:'',effort:''};  // Settings step: {id,kind,scope,catalog}.
    this.instructions='';this.epoch=0;this.confirming=false;this.uncertain=null;
  }
  text(value){return typeof BridgeI18n==='undefined'?value:BridgeI18n.t(value);}
  locale(){return typeof BridgeI18n==='undefined'?'zh-CN':BridgeI18n.locale();}
  label(kind){return typeof BridgeI18n==='undefined'?kind:BridgeI18n.agentLabel(kind);}
  node(tag,text,className){const n=document.createElement(tag);if(text!==undefined)n.textContent=text;if(className)n.className=className;return n;}
  targets(){return this.allowed()?(this.view?.agents||[]).filter(agent=>agent&&agent.kind&&agent.kind!==this.view?.agent):[];}
  render(view){
    if(view){
      if(this.view&&view.id!==this.view.id){this.cancel();this.picked=null;this.instructions='';}  // Another chat's details.
      this.view=view;
    }
    if(this.busy)return;  // A confirm/POST cycle owns the controls.
    this.root.replaceChildren();
    const targets=this.targets();
    this.root.hidden=!targets.length;
    if(!targets.length){this.cancel();this.picked=null;return;}
    // State updates re-render while picking; keep the chosen target valid.
    if(this.picked&&!targets.some(agent=>agent.kind===this.picked)){this.cancel();this.picked=null;}
    if(this.picked&&this.prepared){
      this.renderSettings();
    }else if(this.picked){
      this.renderScopes();
    }else{
      this.renderTargets(targets);
    }
  }
  renderTargets(targets){
    this.root.append(this.node('p',this.text('迁移到其他 Agent'),'migrate-heading'));
    const row=this.node('div',undefined,'migrate-targets');
    for(const agent of targets){
      const button=this.node('button',this.text('迁移到 ')+(agent.label||agent.kind));
      button.type='button';button.className='plain migrate-target';button.dataset.agent=agent.kind;button.disabled=!this.enabled();
      button.onclick=()=>{this.picked=agent.kind;this.render();};
      row.append(button);
    }
    this.root.append(row);
  }
  renderScopes(){
    this.root.append(this.node('p',this.text('选择复制范围'),'migrate-heading'));
    this.root.append(this.node('p',this.text('排队中和明确发送失败的用户消息会一并复制；原会话队列保留，请在新会话继续。'),'hint'));
    const row=this.node('div',undefined,'migrate-scopes');
    for(const scope of MIGRATE_SCOPES){
      const button=this.node('button',this.text(scope.label));
      button.type='button';button.className='plain migrate-scope';button.dataset.scope=scope.key;button.disabled=!this.enabled();
      button.onclick=()=>this.prepare(this.picked,scope.key);
      row.append(button);
    }
    const back=this.node('button',this.text('返回'));
    back.type='button';back.className='plain migrate-back';
    back.onclick=()=>{this.picked=null;this.render();};
    row.append(back);
    this.root.append(row);
  }
  body(kind,scope,id,extra){
    return {agent:kind,scope,id,uiLocale:this.locale(),...extra};
  }
  newId(){
    if(typeof crypto!=='undefined'&&typeof crypto.randomUUID==='function')return crypto.randomUUID();
    const bytes=new Uint8Array(16);
    if(typeof crypto!=='undefined'&&typeof crypto.getRandomValues==='function')crypto.getRandomValues(bytes);
    else for(let i=0;i<bytes.length;i++)bytes[i]=Math.floor(Math.random()*256);
    bytes[6]=(bytes[6]&15)|64;bytes[8]=(bytes[8]&63)|128;
    const hex=Array.from(bytes,value=>value.toString(16).padStart(2,'0')).join('');
    return [hex.slice(0,8),hex.slice(8,12),hex.slice(12,16),hex.slice(16,20),hex.slice(20)].join('-');
  }
  // Asks the gateway for the target's real model catalog. ACP agents only
  // advertise models once a session exists, so the gateway creates the
  // (still empty) target session here and the confirm step reuses it.
  async prepare(kind,scope){
    if(this.busy||!this.view||!this.enabled())return;
    this.busy=true;
    [...this.root.querySelectorAll('button')].forEach(b=>b.disabled=true);
    this.onBusy(true);
    const epoch=this.epoch,id=this.newId();
    try{
      const result=await this.request(this.body(kind,scope,id,{phase:'prepare'}));
      const prepared={id,kind,scope,catalog:result?.catalog||{}};
      if(epoch!==this.epoch)this.abandon(prepared);  // Dismissed while the target was being prepared.
      else{this.prepared=prepared;this.choice={model:'',effort:''};}
    }catch(error){
      if(epoch===this.epoch)this.onError(error);
    }finally{
      this.busy=false;
      this.render();
      this.onBusy(false);
    }
  }
  // Drops the empty target session a prepare created. Best effort: a failure
  // only leaves an empty chat in the target agent's list.
  abandon(prepared){
    Promise.resolve(this.request(this.body(prepared.kind,prepared.scope,prepared.id,{phase:'abandon'}))).catch(()=>{});
  }
  // Leaves the settings step. A running confirm owns the prepared session
  // (the gateway is configuring and prompting it), so it is never abandoned.
  cancel(){
    this.epoch++;
    const prepared=this.prepared;
    this.prepared=null;this.choice={model:'',effort:''};
    if(prepared&&!this.confirming)this.abandon(prepared);
  }
  back(){
    this.cancel();
    this.render();
  }
  // The details dialog was closed or replaced: forget any half-made choice.
  dismiss(){
    this.cancel();
    this.picked=null;this.instructions='';
    this.render();
  }
  models(){return Array.isArray(this.prepared?.catalog?.models)?this.prepared.catalog.models:[];}
  efforts(model){
    const list=Array.isArray(model?.efforts)?model.efforts:[],catalog=this.prepared?.catalog||{};
    return {list,initial:[catalog.currentEffort,model?.defaultEffort].find(value=>value&&list.includes(value))||list[0]||''};
  }
  option(value,text){const n=document.createElement('option');n.value=value;n.textContent=text;return n;}
  field(label,select){
    const wrap=this.node('label',undefined,'migrate-field');
    wrap.append(this.node('span',this.text(label)),select);
    return wrap;
  }
  renderSettings(){
    const catalog=this.prepared.catalog,models=this.models();
    this.root.append(this.node('p',this.text('选择目标模型与思考强度'),'migrate-heading'));
    if(!models.length){
      this.root.append(this.node('p',this.text(catalog.catalogError?'无法读取目标模型列表，将使用目标 Agent 的默认设置。':'目标 Agent 没有可选模型，将使用其默认设置。'),'muted'));
    }else{
      const modelSelect=this.node('select',undefined,'migrate-model');
      modelSelect.append(this.option('',this.text('使用目标 Agent 的默认设置')));
      for(const model of models)modelSelect.append(this.option(model.id,model.name||model.id));
      const effortSelect=this.node('select',undefined,'migrate-effort');
      const paint=()=>{
        const model=models.find(item=>item.id===this.choice.model),{list,initial}=this.efforts(model);
        effortSelect.replaceChildren(...list.map(value=>this.option(value,value)));
        if(model&&!list.includes(this.choice.effort))this.choice.effort=initial;
        effortSelect.value=model?this.choice.effort:'';
        effortSelect.disabled=!model||!list.length;
      };
      modelSelect.value=this.choice.model;
      modelSelect.onchange=()=>{this.choice={model:modelSelect.value,effort:''};paint();};
      effortSelect.onchange=()=>{this.choice.effort=effortSelect.value;};
      paint();
      this.root.append(this.field('模型',modelSelect),this.field('思考强度',effortSelect));
    }
    const instructions=this.node('textarea',undefined,'migrate-instructions');
    instructions.rows=3;instructions.maxLength=8000;instructions.value=this.instructions;
    instructions.placeholder=this.text('例如：继续实现剩余功能，并运行完整测试。');
    instructions.oninput=()=>{this.instructions=instructions.value;};
    this.root.append(this.field('后续指示（可选）',instructions));
    const row=this.node('div',undefined,'migrate-scopes');
    const start=this.node('button',this.text('开始迁移'));
    start.type='button';start.className='primary migrate-start';start.disabled=!this.enabled();
    start.onclick=()=>this.migrate(this.picked,this.prepared.scope,'migrate',{id:this.prepared.id,model:this.choice.model,effort:this.choice.model?this.choice.effort:'',instructions:this.instructions});
    const back=this.node('button',this.text('返回'));
    back.type='button';back.className='plain migrate-back';
    back.onclick=()=>this.back();
    row.append(start,back);
    this.root.append(row);
  }
  async migrate(kind,scope='main',operation='migrate',options={}){
    // 不再弹确认：迁移不动源会话，且设置页/入口已写明将创建新会话的说明。
    if(this.busy||!this.view||!this.enabled())return;
    const label=this.label(kind);
    this.busy=true;this.confirming=!!options.id;
    const buttons=[...this.root.querySelectorAll('button')];buttons.forEach(b=>b.disabled=true);
    this.onBusy(true);
    try{
      const extra=options.model?{model:options.model,effort:options.effort||''}:{};
      const instructions=String(options.instructions||'').trim();if(instructions)extra.instructions=instructions;
      if(options.teamMaintenance==='compact'&&options.teamId){extra.teamMaintenance='compact';extra.teamId=options.teamId;}
      // 无预备步骤的请求（网关压缩、斜杠命令）在结果未知时复用同一 id 重试，
      // 由网关幂等账本去重，避免响应丢失后重复创建会话并重发转录。
      const key=JSON.stringify([this.view.id,kind,scope,extra]);
      if(!options.id&&this.uncertain?.key!==key)this.uncertain={key,id:this.newId()};
      const body=this.body(kind,scope,options.id||this.uncertain.id,extra);
      let result;
      try{result=await this.request(body);}
      catch(error){if(!options.id&&error?.status&&error.status<500)this.uncertain=null;throw error;}
      if(!options.id)this.uncertain=null;
      this.prepared=null;  // The target session is now a real migration.
      await this.onMigrated(result,label,body,operation);
      return true;
    }catch(error){
      this.onError(error,operation);
      return false;
    }finally{
      this.busy=false;this.confirming=false;
      this.render();
      this.onBusy(false);
    }
  }
}
