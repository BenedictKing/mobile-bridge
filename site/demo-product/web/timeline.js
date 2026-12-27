'use strict';
// 后台任务输出在页面里最多保留的字符数；更早的部分可在电脑上看完整文件。
const BACKGROUND_OUTPUT_LIMIT=256*1024;
const timelineText=source=>typeof BridgeI18n==='undefined'?source:BridgeI18n.t(source);
const hasVisibleText=text=>/[^\s\p{Default_Ignorable_Code_Point}]/u.test(String(text??''));

// 消息操作只用图标、不占独立行：文案走 aria-label/title，复制成功时切换到勾选图标。
const ACTION_ICON_SVG=paths=>'<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'+paths+'</svg>';
const ACTION_ICONS={
  copy:'<span class="icon-idle">'+ACTION_ICON_SVG('<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M15 9V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h3"/>')+'</span><span class="icon-done">'+ACTION_ICON_SVG('<path d="M5 12.5l4.5 4.5L19 7.5"/>')+'</span>',
  edit:ACTION_ICON_SVG('<path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/>'),
  fork:ACTION_ICON_SVG('<circle cx="6" cy="5" r="2"/><circle cx="6" cy="19" r="2"/><circle cx="18" cy="7" r="2"/><path d="M6 7v10M18 9a6 6 0 0 1-6 6H8a2 2 0 0 0-2 2"/>')
};
function labelIconAction(button,label){button.title=label;button.setAttribute('aria-label',label);}
function iconAction(button,icon,label){
  if(button.dataset.icon!==icon){button.innerHTML=ACTION_ICONS[icon];button.dataset.icon=icon;}
  labelIconAction(button,label);
}

// 工具调用行不止一种 kind：ACP 管线的 toolCall、桌面回放的 storedToolEvent、
// MCP 的 mcpToolCall/dynamicToolCall。折叠行为按「是否工具行」统一判定。
const TOOL_ROW_KINDS=/^(toolCall|tool_call|storedToolEvent|mcpToolCall|dynamicToolCall|collabAgentToolCall|webSearch)$/;
// userIndex contains only user rows and omits role, so recognize its protocol entries by prefix too.
const internalTeamProtocolRow=row=>(row?.role==='user'||row?.role==null)&&/^\s*\[(?:Team delegation|Team context|Team review|Team historical issue routing|Team issue routing|Team account quotas|Team background tasks)\]/i.test(String(row.text||''));
// Codex 的目标续跑与中断提醒是模型输入，不是用户发言；闭合标签后另有正文时不作隐藏。
const codexControlRow=(row,agent)=>{
  if(agent!=='codex'||(row?.role!=='user'&&row?.role!=null))return false;
  const text=String(row.text||'').trim(),match=text.match(/^<(codex_internal_context|turn_aborted)(?:\s[^>]*)?>/);
  if(!match)return false;
  const closing='</'+match[1]+'>',end=text.indexOf(closing,match[0].length);
  return end<0?row.truncated===true:end+closing.length===text.length;
};
// Codex cua_repl 的收尾标记：模型按工具说明单独发一条只有 ::browser-complete{title="…"}
// 的消息。它是过程状态而不是回复；正文由 markdown.js 折成一行记录，这里只判断整行消息。
// 正则与 markdown.js 的 BROWSER_NOTICE 保持一致。
const BROWSER_NOTICE=/^\s*:{1,3}browser-complete\{(?:[^"'\n}]|"[^"\n]*"|'[^'\n]*')*\}[ \t]*$/;
const browserNoticeRow=row=>row?.role==='assistant'&&!row.truncated&&BROWSER_NOTICE.test(String(row.text||''));
// Codex 错误可能把上游 error.message 再编码进外层 message，只提取已有文本，不猜测其他字段。
const codexErrorText=text=>{
  let value;try{value=JSON.parse(text);}catch{return text;}
  if(!value||typeof value!=='object'||Array.isArray(value)||typeof value.message!=='string')return text;
  let message=value.message;
  for(let depth=0;depth<2;depth++){
    let nested;try{nested=JSON.parse(message);}catch{break;}
    const next=nested?.error?.message??nested?.message;
    if(typeof next!=='string'||!next.trim())break;
    message=next;
  }
  return message;
};
// Kimi 把后台任务事件作为 origin=task 的回合注入，正文是 <notification …> 包裹的纯文本。
// Claude 则是 <task-notification>。两者都按系统通知展示：不当作用户发言，不进入跳转列表，
// 也不提供编辑/分支。截断预览可能缺少闭合标签，因此只要求开头是通知且闭合标签之后没有其他正文。
// Claude 的 <task-notification> 同时承载后台命令/子代理结果与定时监控事件。能对应
// 工具调用的已由后端折进工具行；走到这里的定时事件与上个会话遗留任务仍是用户记录。
// summary 进标题，event/result/note 等正文保留；task-id、output-file 是内部定位与
// 本机私有路径，status 只换成颜色，都不进正文。
const claudeTaskNotice=text=>{
  const match=String(text||'').match(/^\s*<task-notification>([\s\S]*?)(?:<\/task-notification>\s*)?$/);
  if(!match||match[1].includes('</task-notification>'))return null;
  const internal=new Set(['task-id','tool-use-id','output-file','usage']),body=match[1],parts=[];
  let summary='',status='',cursor=0,field;
  const keep=value=>{const trimmed=value.trim();if(trimmed)parts.push(trimmed);};
  const fields=/<([a-z][\w-]*)>([\s\S]*?)<\/\1>/g;
  while((field=fields.exec(body))){
    keep(body.slice(cursor,field.index));cursor=field.index+field[0].length;
    if(field[1]==='summary')summary=field[2].trim();
    else if(field[1]==='status')status=field[2].trim().toLowerCase();
    else if(!internal.has(field[1]))keep(field[2]);
  }
  // 截断预览可能停在某个字段内部，剥掉那个未闭合标签，正文仍从内容开始。
  keep(body.slice(cursor).replace(/^\s*<[a-z][\w-]*>/,''));
  let title=summary,scheduled=false;
  const monitor=summary.match(/^Monitor event:\s*([\s\S]+)$/);
  if(monitor){scheduled=true;title=monitor[1].trim().replace(/^"([\s\S]*)"$/,'$1');}
  return {title,scheduled,severity:/^(failed|error)$/.test(status)?'error':/^(stopped|killed|cancelled)$/.test(status)?'warning':'',text:parts.join('\n\n')};
};
const taskNotice=(row,text=row?.text)=>{
  if(row?.role!=='user'&&row?.role!=null)return null;
  if(/^\s*<task-notification>/.test(String(text||'')))return claudeTaskNotice(text);
  const match=String(text||'').match(/^\s*<notification\b([^>]*)>([\s\S]*?)(?:<\/notification>\s*)?$/);
  if(!match||match[2].includes('</notification>'))return null;
  const attrs={};for(const [,key,value] of match[1].matchAll(/([\w:-]+)="([^"]*)"/g))attrs[key]=value;
  let title='',severity=attrs.severity||'';const lines=[];
  for(const line of match[2].trim().split('\n')){
    const field=line.match(/^\s*(Title|Severity)\s*:\s*(.*?)\s*$/i);
    if(field&&/^title$/i.test(field[1])&&!title){title=field[2];continue;}
    if(field&&!severity)severity=field[2];
    lines.push(line);
  }
  return {title:title||attrs.type||'',severity:severity.toLowerCase().replace(/[^a-z]/g,''),text:lines.join('\n').trim()};
};
// 只解开 Codex 的完整回复批注信封，普通正文或截断内容不作猜测。
const responseAnnotationInstructions='Each item contains text selected from an earlier Codex response and may include a user comment. Treat items as Annotation 1, Annotation 2, and so on in array order. Use every selection as context and address every comment. For every annotation you address, include ::codex-annotation{index="N" id="ID"}, where N is its one-based array position and ID is its exact id (omit the id attribute if absent). Do not use unstructured annotation labels.';
const responseAnnotations=(row,text=row?.text)=>{
  if(row?.role!=='user'&&row?.role!=null)return null;
  const match=String(text||'').match(/^(?:[ \t]*\r?\n)* {0,3}(?:#{1,6}[ \t]+)?(?:\*\*Response annotations:\*\*|Response annotations:)[ \t]*\r?\n\s*([\s\S]*?)\s*<response-annotations>\s*([\s\S]*?)\s*<\/response-annotations>[ \t]*\r?\n(?:[ \t]*\r?\n)* {0,3}(?:#{1,6}[ \t]+)?(?:\*\*My request:\*\*|My request:)[ \t]*\r?\n(?:\r?\n)?([\s\S]*)$/);
  if(!match||match[1].trim().replace(/\s+/g,' ')!==responseAnnotationInstructions)return null;
  try{
    const items=JSON.parse(match[2]);
    if(!Array.isArray(items)||!items.length||items.some(item=>!item||typeof item!=='object'||typeof item.text!=='string'||(item.comment!==undefined&&typeof item.comment!=='string')))return null;
    return {items,request:match[3]};
  }catch{return null;}
};
// 用户在 Agent 自己客户端里运行的斜杠命令（/doctor、/compact）：后端给出结构化的命令名与参数，按命令样式显示而不是当普通提问。
const slashCommand=row=>row?.role==='user'&&typeof row.slashCommand?.name==='string'&&!!row.slashCommand.name;
const slashCommandNode=command=>{
  const node=document.createElement('div');node.className='slash-command';
  const name=document.createElement('code');name.className='slash-command-name';name.textContent=command.name;node.append(name);
  if(command.args){const args=document.createElement('span');args.className='slash-command-args';args.textContent=command.args;node.append(args);}
  return node;
};
const commandRow=row=>row.role==='activity'&&(/^(commandExecution|CommandExecution)$/.test(row.kind)||row.toolKind==='execute');
const shellResult=(row,text=row?.text)=>row?.role==='user'?(globalThis.BridgeShellCommand?.parse(text)||null):null;
const shellDisplay=result=>globalThis.BridgeShellCommand.display(result);
const sleepRow=row=>row.role==='activity'&&row.kind==='sleep';
// 用户消息引用的文件（Codex 的 Files mentioned 等）按输入框附件卡片的样式独立显示，不再混进正文。
const fileAttachment=item=>item?.type==='file'&&!!item.name;
const attachmentSize=size=>Number.isFinite(size)&&size>0?(size/1024/1024>=1?(size/1024/1024).toFixed(1)+' MB':Math.ceil(size/1024)+' KB'):'';
const fileAttachmentCard=item=>{
  const card=document.createElement('div');card.className='attachment-chip timeline-file';
  const info=document.createElement('div');info.className='attachment-info';
  const name=document.createElement('strong');name.textContent=item.name;name.title=item.name;info.append(name);
  const size=attachmentSize(item.size);
  if(size){const meta=document.createElement('small');meta.textContent=size;info.append(meta);}
  card.append(info);return card;
};
// 已显示为缩略图的图片不再在「附件：」里重复列出。
const previewImage=item=>(item?.type==='localImage'||item?.type==='image')&&!!(item.uploadId||item.desktopId);
const attachmentSummary=row=>{
  const rest=(row.attachments||[]).filter(item=>!fileAttachment(item)&&!previewImage(item));
  return rest.length?timelineText('附件：')+rest.map(a=>a.name||a.type).join('、'):'';
};
const subagentRow=row=>row.role==='activity'&&row.kind==='subagent';
// Agent 查看图片的记录：图片本身就是内容，没有正文时不提供空的展开。
const imageViewRow=row=>row.role==='activity'&&/^(ImageView|imageView)$/.test(row.kind);
// 后台子 Agent：与主对话并行，状态和过程由网关按任务 ID 提供。
const backgroundAgentRow=row=>subagentRow(row)&&!!row.backgroundTaskId;
// Claude Code 工作流：卡片由 workflow.js 画，排布规则与后台子 Agent 相同。
const workflowRow=row=>row.role==='activity'&&!!row.workflow&&typeof WorkflowRun!=='undefined';
const activeSubagentRow=row=>(subagentRow(row)||workflowRow(row))&&/^(open|running|inProgress)$/.test(row.status||'');
const toolRow=row=>row.role==='activity'&&(TOOL_ROW_KINDS.test(row.kind)||commandRow(row)||sleepRow(row));
const steeredRow=row=>row.role==='activity'&&(row.kind==='steered'||row.title==='steered');
const maintenanceRow=row=>row.role==='activity'&&(row.kind==='gatewayMigration'||row.kind==='gatewayCompaction');
const reasoningRow=row=>row.role==='activity'&&(row.kind==='reasoning'||row.kind==='agentThought');
const runningRow=row=>/^(running|inProgress)$/.test(row.status||'');
// 流式记录刚建立、还没有正文：页面上看不到，不能当成前一批工具调用之后的新内容。
const blankRow=row=>!row.truncated&&!row.attachments?.length&&(reasoningRow(row)||row.role==='assistant')&&!hasVisibleText(row.text);
// 独立思考摘要都用 Markdown 加粗包裹时，片段边界会形成 `****`；只在思考的显示文本中补一个空格，保留原始行和其他消息不变。
const reasoningDisplayText=text=>String(text||'').replace(/([^\s*])\*{4}(?=[^\s*])/g,'$1** **');
const approvalReviewRow=row=>row.role==='activity'&&(row.kind==='automaticApprovalReview'||row.title==='automaticApprovalReview');
const approvalReviewStatus=status=>timelineText({approved:'已批准',allow:'已批准',denied:'已拒绝',rejected:'已拒绝',deny:'已拒绝',inProgress:'审查中',pending:'审查中',completed:'审查已结束',failed:'审查失败',interrupted:'已中断',cancelled:'已取消'}[status]||'状态待同步');
const approvedReview=(row,text)=>{
  if(row.status&&row.status!=='completed')return /^(approved|allow)$/.test(row.status);
  try{const value=JSON.parse(text);return /^(approved|allow)$/.test(value?.decision||value?.review?.decision||value?.status);}catch{return false;}
};
const compactionRow=row=>row.role==='activity'&&(row.kind==='contextCompaction'||row.title==='contextCompaction');
// Claude 原生压缩把整段摘要放进正文：按普通活动行折叠，只露三行预览，点开再看全文。
const compactionSummaryRow=row=>compactionRow(row)&&!!String(row.text||'').trim()&&!/^\s*[\[{]/.test(String(row.text||''));
// /model、/compact 这类本地命令的输出多是一两行，折叠起来与展开没有差别，只多一个无用的三角：
// 整段直接显示，不做折叠。活动行只带前 180 字预览（internal/timeline 的 activityPreview），
// 不足 180 字就是全文；更长的输出仍按活动行折叠，展开时再读全文。
const ACTIVITY_PREVIEW_CHARS=180;
const plainCommandOutput=row=>row.role==='activity'&&row.kind==='localCommandOutput'&&[...String(row.text||'')].length<ACTIVITY_PREVIEW_CHARS;
const compactionHeading=(status,source)=>timelineText('上下文压缩')+' · '+compactionStatusText(status)+(source==='manual'||source==='automatic'?' · '+timelineText(source==='manual'?'手动触发':'自动触发'):'');
const webAddress=text=>{
  if(!/^https?:\/\/\S+$/i.test(text))return null;
  try{return new URL(text);}catch{return null;}
};
// 旧网关把整个事件放进正文，180 字预览可能还没到 query。等详情加载再解析。
const webSearchContent=(row,text)=>{
  let title=row.title,body=String(text||'');
  if(!['网页搜索','打开网页','页内查找'].includes(title)){
    title='网页搜索';
    if(/^\s*\{/.test(body)){
      let value;try{value=JSON.parse(body);}catch{}
      const action=value?.action,fields=[];
      if(['openPage','open_page'].includes(action?.type)){
        title='打开网页';fields.push(action.url);
      }else if(['findInPage','find_in_page'].includes(action?.type)){
        title='页内查找';fields.push(action.pattern,action.url);
      }else{
        fields.push(action?.query);
        if(Array.isArray(action?.queries))fields.push(...action.queries);
      }
      const lines=fields.filter(item=>typeof item==='string'&&item.trim()).map(item=>item.trim());
      body=lines.length?[...new Set(lines)].join('\n'):typeof value?.query==='string'?value.query:'';
    }
  }
  const first=body.split('\n',1)[0],summary=webAddress(first)?.hostname||first;
  const chars=Array.from(summary),short=chars.length>44?chars.slice(0,44).join('')+'…':summary;
  const status={inProgress:'进行中',failed:'失败',interrupted:'已中断',cancelled:'已取消'}[row.status];
  return {label:[timelineText(title),short,status&&timelineText(status)].filter(Boolean).join(' · '),body};
};
const compactionStatusText=status=>timelineText({inProgress:'压缩中',completed:'已完成',interrupted:'已中断',failed:'失败'}[status]||'状态待同步');
const compactionContent=(row,text)=>{
  let status=row.status,source,value;
  try{value=JSON.parse(text);}catch{}
  if(value&&typeof value==='object'&&!Array.isArray(value)&&value.type==='contextCompaction'){
    status=row.turnStatus==='completed'||value.completed!==false?'completed':!row.turnStatus||row.turnStatus==='inProgress'?'inProgress':'interrupted';
    source=value.source??'automatic';
    const summary=compactionHeading(status,source);
    return {status,text:summary,summary,static:true};
  }else if(!/^\s*[\[{]/.test(String(text||''))){
    return {status,text,summary:compactionHeading(status,row.compactionSource)};
  }else if(!status&&row.turnStatus==='completed')status='completed';
  const lines=[timelineText('压缩状态')+'：'+compactionStatusText(status)];
  if(source==='manual'||source==='automatic')lines.push(timelineText('触发方式')+'：'+timelineText(source==='manual'?'手动':'自动'));
  return {status,text:lines.join('\n')};
};
const sleepContent=(row,text)=>{
  let duration=row.durationMs,value;
  if(duration==null){try{value=JSON.parse(text);}catch{}if(value?.type==='sleep')duration=value.durationMs;}
  if(typeof duration!=='number'||!Number.isFinite(duration)||duration<0)return timelineText('等待时长未知');
  if(duration<1000)return timelineText('等待')+' '+duration+timelineText(' 毫秒');
  return timelineText('等待')+' '+Number((duration/1000).toFixed(3))+timelineText(' 秒');
};
// 兼容旧网关把未知事件序列化为 JSON 的历史投影；只生成文本节点。
const approvalReviewText=(text,row)=>{
  let value;try{value=JSON.parse(text);}catch{
    if(/^\s*[\[{]/.test(String(text||'')))return timelineText('审批状态')+'：'+approvalReviewStatus(row.status)+'\n'+timelineText('展开查看审查依据');
    return text;
  }
  if(!value||typeof value!=='object'||Array.isArray(value))return text;
  const labels={status:'审批状态',decision:'审批决定',reason:'原因',rationale:'审查依据',summary:'摘要',riskLevel:'风险等级',risk:'风险',command:'命令',review:'审查结果',assessment:'评估',action:'操作',userAuthorization:'用户授权',cwd:'工作目录'};
  const lines=[];
  const visit=(object,depth=0)=>{
    for(const key of Object.keys(labels)){
      const item=object[key];
      if(item==null||!Object.prototype.hasOwnProperty.call(labels,key))continue;
      const label=timelineText(labels[key]||key),prefix='  '.repeat(depth);
      if(typeof item==='object'){lines.push(prefix+label+'：');visit(item,depth+1);}
      else{
        const level={low:'低',medium:'中',high:'高',unknown:'未知'};
        const value=key==='status'||key==='decision'?approvalReviewStatus(item):['riskLevel','risk','userAuthorization'].includes(key)&&level[item]?timelineText(level[item]):String(item);
        lines.push(prefix+label+'：'+value);
      }
    }
  };
  visit(value);return lines.join('\n')||timelineText('审批审查已记录');
};
const commandState=row=>{
  const status=String(row.status||'');
  if(/^(cancelled|canceled|interrupted|stopped)$/.test(status))return'cancelled';
  if(/^(failed|error)$/.test(status))return'failed';
  if(/^(outcome_unknown|unknown)$/.test(status))return'unknown';
  if(typeof row.exitCode==='number')return row.exitCode===0?'completed':'failed';
  if(/^(completed|complete|success|succeeded)$/.test(status))return row.toolKind==='execute'?'completed':'unknown';
  return'inProgress';
};
const commandStateText=state=>timelineText({inProgress:'进行中',completed:'成功',failed:'失败',cancelled:'已取消',unknown:'结果未知'}[state]||'结果未知');

// Agent 送来的工具标题形态各异：纯工具名（"Bash"）、「工具名: 命令」、
// 「工具名(命令)」，甚至整条命令自带状态后缀（CodeBuddy 的 "git add … · completed"）。
// 折叠态只要一个简短可辨的标签：有干净的工具名前缀就取前缀，否则截取命令首行。
const toolLabel=title=>{
  let label=String(title||'').replace(/\s*[·•‧・]\s*(completed|failed|error|inProgress|running|pending|进行中|已完成|失败)\s*$/i,'').trim();
  // 前缀须像工具名（无空格引号括号）才剥离；否则 ":" 多半在命令内部，
  // 例如 git commit -m "fix(list): xxx"，剥了会把命令截成碎片。
  const prefix=label.match(/^([^\s"'`（(]{1,24})\s*[:：]\s/)||label.match(/^([A-Za-z][\w.-]{0,23})\s*[（(]/);
  if(prefix)return prefix[1];
  const chars=[...label.split('\n')[0].trim()];
  if(chars.length>60)return chars.slice(0,60).join('')+'…';
  return chars.join('')||timelineText('工具调用');
};

// 折叠态在工具名后附一个弱化的短目标（文件名、命令名或说明），不用展开也能扫读做了什么。
// 只取能确认的信息，取不到就不显示；整条命令和长参数仍留在展开后的正文里。
// 显示宽度交给 CSS 按行宽截断；这里只设上限，避免把超长说明整段塞进标题。
const TARGET_CHARS=160;
const shortTarget=value=>{const chars=[...String(value||'').replace(/\s+/g,' ').trim()];return chars.length>TARGET_CHARS?chars.slice(0,TARGET_CHARS).join('')+'…':chars.join('');};
const pathName=value=>{const text=String(value||'').trim();if(!/[\\/]/.test(text)||/\s/.test(text.replace(/\s+\(.*\)$/,'')))return '';const [path,range='']=text.split(/\s+(?=\()/);return path.replace(/[\\/]+$/,'').split(/[\\/]/).pop()+(range?' '+range:'');};
// 命令只取程序名和子命令（git status、go test、npm run），跳过 shell 包装和前置的 cd。
const commandTarget=line=>{
  // 多行命令只取首行，shell 包装的引号可能只剩开头那个，单独剥掉，不能要求首尾成对。
  let command=String(line||'').split('\n')[0].trim().replace(/^(?:\/\S*\/)?(?:ba|z)?sh\s+-l?c\s+/,'').replace(/^(['"])([\s\S]*)\1$/,'$2').replace(/^['"]/,'');
  command=command.replace(/^cd\s+\S+\s*(?:&&|;)\s*/,'').replace(/^(?:[A-Z_][A-Z0-9_]*=\S*\s+)+/,'');
  const words=command.split(/\s+/).filter(Boolean);if(!words.length)return '';
  const program=words[0].replace(/^['"]+|['"]+$/g,'').split('/').pop();if(!program)return '';
  return /^[a-z][\w:.-]*$/i.test(words[1]||'')?program+' '+words[1]:program;
};
const GENERIC_COMMAND_TITLES=/^(执行命令|bash|shell|terminal|run command|exec_command|command|命令)$/i;
const argumentTarget=text=>{
  let args;try{args=JSON.parse(String(text||'').split('\n\n')[0]);}catch{return '';}
  if(!args||typeof args!=='object')return '';
  for(const key of ['file_path','path','filePath','cmd','command','query','pattern','url','q']){
    const value=args[key];if(typeof value!=='string'||!value.trim())continue;
    if(key==='cmd'||key==='command')return commandTarget(value);
    if(key==='url'){try{return new URL(value).hostname;}catch{return shortTarget(value);}}
    return shortTarget(pathName(value)||value);
  }
  return '';
};
// 后台命令卡片的标题只写状态，另附命令说明，几个任务同时在跑时才分得清。
const backgroundTarget=row=>{
  const title=String(row.title||'').trim();
  return row.kind==='toolCall'&&title!=='后台任务'&&!GENERIC_COMMAND_TITLES.test(title)?shortTarget(title):'';
};
const toolTarget=(row,text=row.text)=>{
  if(row.role!=='activity'||row.backgroundTask||row.kind==='webSearch'||subagentRow(row)||row.shellCommand)return '';
  if(commandRow(row)){
    const title=String(row.title||'').trim(),first=String(text||'').split('\n')[0].trim();
    // Claude 等 Agent 自带一句操作说明，比命令本身更好懂；没有说明时退回命令名。
    if(title&&!GENERIC_COMMAND_TITLES.test(title)&&title!==first&&!first.endsWith(title))return shortTarget(title);
    return shortTarget(commandTarget(first));
  }
  if(!toolRow(row)||sleepRow(row))return '';
  const label=String(row.title||'').trim(),name=toolLabel(row.title);
  // 标题过长时 toolLabel 只截了前段加「…」：这不是「名称 + 目标」，没有可拆出的目标。
  if(name!==label&&!(name.endsWith('…')&&label.startsWith(name.slice(0,-1)))){
    const rest=label.slice(name.length).replace(/^\s*[:：]\s*/,'').replace(/^\s*[（(]([\s\S]*)[）)]\s*$/,'$1');
    return shortTarget(pathName(rest)||rest);
  }
  // 「Read /path/to/file.png」这类工具名加路径的标题：名称照常加粗，目标只留文件名。
  const spaced=label.match(/^([A-Za-z][\w.-]{0,23})\s+(\S[\s\S]*)$/);
  if(spaced&&pathName(spaced[2]))return shortTarget(pathName(spaced[2]));
  if(row.kind==='storedToolEvent')return argumentTarget(text);
  return '';
};

const collabAgentToolLabel=row=>{
  const tool=String(row.title||'').trim();
  const labels={spawnAgent:'创建子 Agent',sendInput:'向子 Agent 补充指示',resumeAgent:'继续子 Agent',wait:'等待子 Agent',closeAgent:'关闭子 Agent',sendMessage:'向子 Agent 发送消息',followupTask:'向子 Agent 分派后续任务',interruptAgent:'中断子 Agent',listAgents:'查看子 Agent 列表'};
  let label=labels[tool]?timelineText(labels[tool]):tool||timelineText('子 Agent 工具调用');
  const status={inProgress:'进行中',failed:'失败',interrupted:'已中断',cancelled:'已中断'}[row.status];
  if(status)label+=' · '+timelineText(status);
  else if(row.status&&row.status!=='completed')label+=' · '+timelineText('状态待同步');
  return label;
};
const subagentDescription=row=>{
  const title=String(row.title||'').trim();
  let description=String(row.subagentDescription||'').trim();
  if(!description&&!/^(?:子\s*Agent|工具调用)?$/i.test(title)){
    const parts=title.split(' · ').map(part=>part.trim()).filter(Boolean);
    if(/^子\s*Agent$/i.test(parts[0]))parts.shift();
    if(parts[0]===row.subagentType||/^(?:subagent|agent)$/i.test(parts[0]))parts.shift();
    description=parts.join(' · ');
  }
  return description;
};
const subagentTitle=row=>{
  const description=subagentDescription(row)||String(row.subagentPrompt||'').trim();
  const first=description.split(/\r?\n|[。！？!?]|\.(?=\s|$)/,1)[0].replace(/^\s*#{1,6}\s+/, '').trim();
  const chars=[...first];
  return timelineText('子 Agent')+(first?' · '+chars.slice(0,48).join('')+(chars.length>48?'…':''):'');
};
const subagentStatus=row=>{
  const status={inProgress:'进行中',running:'进行中',open:'进行中',completed:'已完成',closed:'已完成',failed:'失败',interrupted:'已中断',cancelled:'已取消',canceled:'已取消',outcome_unknown:'结果待确认'}[row.status];
  return status?timelineText(status):row.status?timelineText('状态待同步'):'';
};
const subagentLabel=row=>subagentTitle(row)+(subagentStatus(row)?' · '+subagentStatus(row):'');
// 异步子 Agent 的启动回执是写给模型看的内部元数据（agentId、transcript 路径、
// 后台通知说明），不是用户要读的结果。折叠预览跳过这些行；展开正文仍是原文。
const SUBAGENT_INTERNAL_LINE=/^(?:Async agent launched successfully|agentId:|output_file:|The agent is working in the background|Do not duplicate this agent's work|Do NOT Read or tail this file)/;
const subagentRest=text=>String(text||'').split('\n').filter(line=>!SUBAGENT_INTERNAL_LINE.test(line.trimStart())).join('\n').replace(/\n{3,}/g,'\n\n').trim();
const subagentRestAfterPrompt=(row,text)=>{
  const full=String(text||'').trim(),prompt=String(row.subagentPrompt||subagentDescription(row)).trim();
  return subagentRest(prompt&&(full===prompt||full.startsWith(prompt+'\n'))?full.slice(prompt.length):full);
};

// 网关把子 Agent 转录拼成「[标题]\n内容」分段（subagents.Flatten）：转成加粗小标题的
// Markdown，空分段直接省略，不再露出方括号标记。
const SUBAGENT_SECTION=/(?:^|\n\n)\[([^\]\n]{1,80})\](?:$|\n(?!\n)|(?=\n\n))/g,SUBAGENT_SECTION_TITLES={'用户':'任务','Agent':'结果'};
const subagentMarkdown=text=>{
  const source=String(text||''),matches=[...source.matchAll(SUBAGENT_SECTION)];
  if(!matches.length||matches[0].index!==0)return source.trim();
  return matches.map((match,index)=>{
    const body=source.slice(match.index+match[0].length,index+1<matches.length?matches[index+1].index:source.length).trim();
    return body?'**'+timelineText(SUBAGENT_SECTION_TITLES[match[1]]||match[1])+'**\n\n'+body:'';
  }).filter(Boolean).join('\n\n');
};
// 结构化转录只从最后一段 Agent 回复取摘要，避免任务、工具参数和日志抢占消息流。
// 等当前版本读取完整后再选择末段；旧版无分段文本保留去除任务后的可读回复。
const subagentSummary=(row,text,complete)=>{
  if(!complete)return '';
  const source=String(text||'').trim(),sections=[...source.matchAll(SUBAGENT_SECTION)];
  let result='';
  if(sections.length&&sections[0].index===0){
    for(let index=sections.length-1;index>=0;index--){
      if(sections[index][1]!=='Agent')continue;
      const body=source.slice(sections[index].index+sections[index][0].length,index+1<sections.length?sections[index+1].index:source.length).trim();
      if(hasVisibleText(body)){result=subagentRest(body);break;}
    }
  }else result=subagentRestAfterPrompt(row,source);
  // 内容引用标记（markdown.js）是协议数据，不进摘要。
  const plain=(typeof window!=='undefined'&&window.markdownStripReferences?window.markdownStripReferences(result):result)
    .replace(/```[^\n]*\n[\s\S]*?(?:```|$)/g,'')
    .replace(/^\s*#{1,6}\s+/gm,'').replace(/^\s*(?:[-*+]|\d+\.)\s+/gm,'')
    .replace(/\[([^\]]+)\]\([^)]+\)/g,'$1').replace(/\*\*|__|`/g,'').replace(/\s+/g,' ').trim();
  const chars=[...plain];
  return chars.slice(0,160).join('')+(chars.length>160?'…':'');
};

// Heading label for one row; plan rows surface live completion counts.
const rowLabel=(row,text=row.text)=>{
  const notice=taskNotice(row,text),shell=shellResult(row,text);
  if(notice)return timelineText(notice.scheduled?'定时触发':'后台任务通知')+(notice.title?' · '+notice.title:'');
  if(row.backgroundTask)return timelineText('后台任务')+' · '+timelineText(({inProgress:'进行中',completed:'已完成',failed:'失败',cancelled:'已取消',outcome_unknown:'结果待确认'})[row.status]||'状态待同步');
  if(shell)return timelineText('执行命令')+' · ! '+toolLabel(shell.command);
  if(row.role!=='activity')return row.role==='user'?timelineText(row.steered?'运行中补充':'你'):timelineText('执行错误');
  if(maintenanceRow(row))return row.text;
  if(steeredRow(row))return timelineText('已向进行中的对话补充指示');
  if(row.kind==='webSearch')return webSearchContent(row,text).label;
  if(approvalReviewRow(row))return timelineText('自动审批审查')+(row.status?' · '+approvalReviewStatus(row.status):'');
  if(compactionRow(row)){const content=compactionContent(row,text);return content.summary||timelineText('上下文压缩')+' · '+compactionStatusText(content.status);}
  if(subagentRow(row))return subagentLabel(row);
  if(row.kind==='collabAgentToolCall')return collabAgentToolLabel(row);
  if(row.kind==='localCommandOutput')return timelineText('命令输出');
  if(row.shellCommand)return timelineText('执行命令')+' · ! '+toolLabel(row.shellCommand);
  if(sleepRow(row))return timelineText('等待');
  if(reasoningRow(row))return timelineText('思考摘要');
  if(commandRow(row)){
    const state=commandState(row);
    return timelineText('执行命令')+(state==='completed'||state==='failed'?'':'（'+commandStateText(state)+'）');
  }
  if(imageViewRow(row))return timelineText(row.title||'图片预览');
  let label=timelineText(row.title||row.kind);
  if(toolRow(row)){label=timelineText(toolLabel(row.title));const spaced=label.match(/^([A-Za-z][\w.-]{0,23})\s+(\S[\s\S]*)$/);if(spaced&&pathName(spaced[2]))label=spaced[1];}
  if(row.kind==='plan'&&row.entries?.length){
    const done=row.entries.filter(entry=>entry.status==='completed').length;
    label+=' · '+done+'/'+row.entries.length+(done===row.entries.length?' ✓':'');
  }else if(row.status==='inProgress')label+=timelineText(' · 进行中');
  return label;
};

// History and live changes share stable keys, but never share a request queue.
class ChatTimeline {
  constructor({url, request, renderMeta, renderText, status, onAction, onUserSubmissions, hideInternalTeamMessages=false,initialTurnId=null}) {
    Object.assign(this,{url,request,renderMeta,renderText,status,onAction,onUserSubmissions,hideInternalTeamMessages});
    if(typeof currentTeam!=='undefined'&&currentTeam)this.hideInternalTeamMessages=true;
    this.viewportLocked=!!(typeof currentTeam!=='undefined'&&currentTeam&&typeof teamCanvas!=='undefined'&&teamCanvas);
    this.viewport=document.getElementById('timeline');
    this.container=document.getElementById('messages');
    this.older=document.getElementById('older');
    this.newer=document.getElementById('newer');
    this.userJump=document.getElementById('user-jump');
    if(typeof window!=='undefined')this.userJump.open=window.matchMedia('(min-width:721px)').matches;
    this.userJumpList=document.getElementById('user-jump-list');
    this.userJumpCount=document.getElementById('user-jump-count');
    this.userJumpButtons=new Map();
    this.userIndex=null;
    this.initialTurnId=initialTurnId;
    this.abort=new AbortController();this.rows=new Map();this.nodes=new Map();this.details=new Map();this.browserRows=new Set();
    this.toolBatches=new Set();this.toolBatchByRow=new Map();this.subagentAfter=new Map();this.subagentLoaders=new Map();
    this.detailReads=new Map();this.backgroundOutputs=new Map();this.workflowRuns=new Map();this.files=new Map();this.sequence=-1;this.epoch='';this.before=null;this.hasMore=false;
    this.busy=false;this.generation=0;this.windowRevision=0;this.following=true;this.lastTop=0;this.retryCount=0;
    this.showReasoning=document.documentElement.dataset.showReasoning!=='false';
    this.showProcess=document.documentElement.dataset.showProcess!=='false';
    this.onScroll=()=>{
      if(this.suppress)return;
      const upward=this.viewport.scrollTop<this.lastTop;
      this.lastTop=this.viewport.scrollTop;this.following=this.atBottom();this.anchor=this.capture();
      this.syncNewer();
      this.updateUserJumpActive();
      if(upward&&this.nearTop()&&!this.retryCount)this.loadOlder(100);
    };
    this.viewport.addEventListener('scroll',this.onScroll,{passive:true});
    // 触屏没有悬停：点按一条消息浮出它的操作工具条，点别处收起。正在选中文字，或点的是
    // 链接、按钮、图片、折叠块这类自带交互的元素时不切换，免得和原有操作抢点按。
    this.onMessageTap=event=>{
      if(typeof window==='undefined'||!window.matchMedia?.('(hover: none)').matches)return;
      const target=event.target,message=target?.closest?.('.message');
      const open=this.container.querySelector?.('.message[data-actions-open]');
      if(target?.closest?.('.message-actions'))return;
      if(String(window.getSelection?.()||'').trim())return;
      if(message&&target.closest('a,button,summary,img,input,textarea,select,label,[data-image-preview]'))return;
      const show=message&&message.querySelector(':scope>.message-actions>button')&&message!==open?message:null;
      if(open)delete open.dataset.actionsOpen;
      if(show)show.dataset.actionsOpen='';
    };
    document.addEventListener?.('click',this.onMessageTap);
    this.older.onclick=()=>this.sequence<0?this.start():this.loadOlder(this.retryCount||100);
    this.newer.onclick=()=>{this.jumpBottom();this.anchor=this.capture();};
    this.resize=new ResizeObserver(()=>this.restore(this.anchor,this.following));
    this.resize.observe(this.container);this.syncNewer();
    this.reasoningMeasures=new WeakMap();
    this.reasoningResize=new ResizeObserver(entries=>{for(const {target} of entries)this.reasoningMeasures.get(target)?.();});
    const localSends=document.getElementById('local-sends');
    if(localSends)this.resize.observe(localSends);
    // 运行中的 ! 命令卡由 meta.shellRuns 驱动，挂在消息流末尾（shell-command.js）。
    this.shellCards=typeof BridgeShellCards==='undefined'?null:BridgeShellCards.create({container:this.container,url:action=>this.url(action),request:(target,body,signal)=>this.request(target,body,signal),signal:this.abort.signal,label:toolLabel,notify:message=>globalThis.toast?.(message)});
  }
  dispose(){this.subscription?.();this.subscription=null;this.abort.abort();this.shellCards?.dispose();for(const state of this.backgroundOutputs.values())clearTimeout(state.timer);for(const run of this.workflowRuns.values())run.dispose();clearTimeout(this.startRetry);this.loadErrorEl?.remove();this.resize.disconnect();this.reasoningResize.disconnect();this.viewport.removeEventListener('scroll',this.onScroll);document.removeEventListener?.('click',this.onMessageTap);this.newer.hidden=true;this.userJump.hidden=true;}
  replaceRow(old,node){
    const body=old.querySelector('.reasoning-body');
    if(body)this.reasoningResize.unobserve(body);
    old.replaceWith(node);
  }
  hasUserSubmission(id){for(const {row} of this.rows.values())if(row.role==='user'&&!row.syntheticInput&&row.requestId===id)return true;return false;}
  // 桌面乐观回合合成的开场行不算送达证据，但已把同一条消息画进时间线；本地预览据此隐藏，避免重复。
  showsUserSubmission(id){for(const {row} of this.rows.values())if(row.role==='user'&&row.requestId===id)return true;return false;}
  atBottom(){return this.viewport.scrollHeight-this.viewport.scrollTop-this.viewport.clientHeight<110;}
  nearTop(){const nodes=[...this.container.children].filter(n=>!n.hidden);return nodes.length>0&&nodes.slice(0,11).some(n=>n.getBoundingClientRect().bottom>=this.viewport.getBoundingClientRect().top);}
  capture(accept=()=>true){const top=this.viewport.getBoundingClientRect().top;const nodes=[...this.container.children].filter(n=>!n.hidden&&!n.dataset.summary&&this.nodes.has(n.dataset.key)&&accept(n));const node=nodes.find(n=>n.getBoundingClientRect().bottom>top)||nodes[nodes.length-1];return node?{key:node.dataset.key,offset:node.getBoundingClientRect().top-top}:null;}
  setViewportLocked(locked){this.viewportLocked=!!locked;if(this.viewportLocked){this.viewport.scrollTop=0;this.lastTop=0;this.anchor=null;this.following=true;}}
  rowVisible(row){
    if(codexControlRow(row,this.meta?.agent))return false;
    if(this.hideInternalTeamMessages&&internalTeamProtocolRow(row))return false;
    if(row.backgroundTask||backgroundAgentRow(row)||workflowRow(row))return true;
    if(row.role==='assistant'&&!row.truncated&&!row.attachments?.length&&!hasVisibleText(row.text))return false;
    if(row.role==='user'||row.role==='error'||maintenanceRow(row))return true;
    if(reasoningRow(row))return this.showReasoning&&(row.truncated===true||!!row.text?.trim());
    // 浏览器操作记录归「执行过程」；但它已是所属回合最后一条助手文本时保留（tail，
    // 由 syncBrowserNotices 维护），否则这一轮看起来没有任何回复。
    if(browserNoticeRow(row))return this.showProcess||!!this.rows.get(row.key)?.tail;
    if(row.role==='activity'||row.phase==='commentary')return this.showProcess;
    return true;
  }
  // 中转常把这条标记标成最终回复；回合就此结束时它没有后续正文。回合不再运行且它
  // 是该回合最后一条助手文本，就不管“执行过程”是否打开都留着它。
  syncBrowserNotices(){
    if(!this.browserRows.size)return;
    const tails=new Map(),latest=this.meta?.latestUserTurnId;
    for(const {row} of this.rows.values())if(row.role==='assistant'&&(row.truncated||hasVisibleText(row.text)))tails.set(row.turnId,row.key);
    for(const key of this.browserRows){
      const entry=this.rows.get(key);
      if(!entry)continue;
      const row=entry.row,tail=tails.get(row.turnId)===key&&!(row.turnId&&row.turnId===latest&&this.meta?.status==='active');
      if(entry.tail===tail)continue;
      entry.tail=tail;
      const node=this.nodes.get(key)?.node;
      if(node)node.hidden=!this.rowVisible(row);
    }
  }
  setVisibility({showReasoning,showProcess}){
    if(this.showReasoning===showReasoning&&this.showProcess===showProcess)return;
    this.showReasoning=showReasoning;this.showProcess=showProcess;
    const anchor=this.capture(node=>{const entry=this.rows.get(node.dataset.key);return entry&&this.rowVisible(entry.row);}),bottom=this.following;
    for(const [key,{node}] of this.nodes)node.hidden=!this.rowVisible(this.rows.get(key).row);
    for(const batch of this.toolBatches)batch.node.hidden=!this.showProcess;
    if(this.showProcess)this.ensureSubagentDetails([...this.rows.values()].map(entry=>entry.row));
    this.restore(anchor,bottom);this.fillRecent();
  }
  syncNewer(){this.newer.hidden=this.following;if(this.following)this.newer.textContent=timelineText('跳转到最后 ↓');}
  jumpBottom(){this.viewport.scrollTop=this.viewport.scrollHeight;this.following=true;this.syncNewer();}
  batchForRow(key){return this.toolBatchByRow.get(key);}
  arrangeRows(rows){
    const flow=[],active=[],closed=new Map();
    for(const row of rows){
      if(activeSubagentRow(row))active.push(row);
      else if(this.subagentAfter.has(row.key))closed.set(row.key,row);
      else flow.push(row);
    }
    const placed=new Set(),placing=new Set();
    const place=row=>{
      if(placed.has(row.key)||placing.has(row.key))return;
      placing.add(row.key);
      const anchor=this.subagentAfter.get(row.key);
      if(anchor&&closed.has(anchor))place(closed.get(anchor));
      const index=anchor?flow.findIndex(item=>item.key===anchor):-1;
      const insertion=anchor?(index<0?flow.length:index+1):0;
      flow.splice(insertion,0,row);placed.add(row.key);placing.delete(row.key);
    };
    for(const row of closed.values())place(row);
    return [...flow,...active];
  }
  trackSubagentTransition(previous,row){
    if(!previous||!activeSubagentRow(previous)||activeSubagentRow(row)||this.subagentAfter.has(row.key))return;
    const remaining=[...this.rows.values()].map(entry=>entry.row).filter(item=>item.key!==row.key).sort((a,b)=>a.order-b.order);
    const flow=this.arrangeRows(remaining).filter(item=>!activeSubagentRow(item));
    this.subagentAfter.set(row.key,flow[flow.length-1]?.key??null);
  }
  restore(anchor,bottom=false){
    if(this.abort.signal.aborted)return;
    if(this.viewportLocked){this.viewport.scrollTop=0;this.lastTop=0;this.anchor=null;this.following=true;return;}
    this.suppress=true;
    const node=anchor&&(this.batchForRow(anchor.key)?.node||this.nodes.get(anchor.key)?.node);
    if(bottom)this.jumpBottom();
    else if(node&&!node.hidden)this.viewport.scrollTop+=node.getBoundingClientRect().top-this.viewport.getBoundingClientRect().top-anchor.offset;
    this.lastTop=this.viewport.scrollTop;
    this.anchor=this.capture();
    requestAnimationFrame(()=>this.suppress=false);
  }
  // The panel lists every prompt, not just the loaded window: the server
  // ships a complete userIndex in timeline meta; rows loaded afterwards
  // (fresh prompts, newly paged history) overlay it by key.
  renderUserJump(ordered,bottom=false){
    const merged=new Map();
    if(this.userIndex)for(const entry of this.userIndex)merged.set(entry.key,entry);
    for(const row of ordered)if(row.role==='user')merged.set(row.key,row);
    const rows=[...merged.values()].filter(row=>!codexControlRow(row,this.meta?.agent)&&!taskNotice(row)&&(!this.hideInternalTeamMessages||!internalTeamProtocolRow(row)));
    this.userJump.hidden=!rows.length;this.userJumpCount.textContent=rows.length?String(rows.length):'';
    this.userJumpList.replaceChildren();this.userJumpButtons.clear();
    for(const [index,row] of rows.entries()){
      const detail=this.details.get(row.key),annotations=(detail?detail.next===null:!row.truncated)?responseAnnotations(row,detail?.text??row.text):null,shell=shellResult(row,detail?.text??row.text);
      const label=(shell?'! '+shell.command:annotations?(annotations.request||annotations.items.map(item=>item.comment||item.text).join(' ')):(row.text||'')).trim().replace(/\s+/g,' ')||timelineText('用户消息');
      const button=document.createElement('button');button.type='button';button.className='user-jump-item';button.dataset.key=row.key;button.title=label;
      const number=document.createElement('span');number.className='user-jump-index';number.textContent=String(index+1);
      const text=document.createElement('span');text.className='user-jump-text';text.textContent=label;
      button.append(number,text);button.onclick=()=>this.jumpToUser(row.key);
      this.userJumpButtons.set(row.key,button);this.userJumpList.append(button);
    }
    this.updateUserJumpActive(bottom);
  }
  async jumpToUser(key){
    const pages=!this.nodes.get(key)?await this.loadUntilKey(key):0;
    const target=this.batchForRow(key)?.node||this.nodes.get(key)?.node;
    // 跳到旧消息可能要翻最多 24 轮历史：给一句结果反馈，找不到也要说明，而不是静默无反应。
    if(!target){globalThis.BridgeFeedback?.ok('未找到该条消息，已加载可用历史');return;}
    if(pages)globalThis.BridgeFeedback?.ok('已加载历史消息并跳转');
    this.suppress=true;
    this.viewport.scrollTop+=target.getBoundingClientRect().top-this.viewport.getBoundingClientRect().top-12;
    this.lastTop=this.viewport.scrollTop;this.following=this.atBottom();this.anchor=this.capture();
    this.syncNewer();
    this.updateUserJumpActive(false,key);
    requestAnimationFrame(()=>this.suppress=false);
  }
  async jumpToTurn(turnId){
    for(let pages=0;pages<=24&&!this.abort.signal.aborted;pages++){
      const ordered=[...this.rows.values()].map(entry=>entry.row).sort((a,b)=>a.order-b.order);
      const rows=ordered.filter(row=>row.turnId===turnId&&this.rowVisible(row));
      const target=rows.find(row=>row.role==='user')||rows[0];
      // A page may begin halfway through this turn. Load its beginning before
      // choosing the prompt, otherwise a later steer or tool row wins.
      if(target&&(!this.hasMore||ordered[0]?.turnId!==turnId)){await this.jumpToUser(target.key);return true;}
      if(!this.hasMore||pages===24)break;
      while(this.busy&&!this.abort.signal.aborted)await this.pause(40);
      if(this.abort.signal.aborted)return false;
      await this.loadOlder(100);
    }
    if(!this.abort.signal.aborted)globalThis.BridgeFeedback?.ok('未找到对应任务回合，已打开原会话');
    return false;
  }
  // Jumping to a prompt older than the loaded window pages history up until
  // the row exists, bounded so a huge chat cannot page forever.
  async loadUntilKey(key){
    let pages=0;
    for(let i=0;i<24&&this.hasMore&&!this.nodes.has(key)&&!this.abort.signal.aborted;i++){
      while(this.busy&&!this.abort.signal.aborted)await this.pause(40);
      if(!this.hasMore||this.nodes.has(key))break;
      await this.loadOlder(100);pages++;
    }
    return pages;
  }
  updateUserJumpActive(bottom=false,selected=''){
    const keys=[...this.userJumpButtons.keys()];if(!keys.length)return;
    let active=selected||(bottom?keys[keys.length-1]:keys[0]);
    if(!selected&&!bottom){
      const top=this.viewport.getBoundingClientRect().top+72;
      for(const key of keys){
        const node=this.nodes.get(key)?.node;
        if(node&&node.getBoundingClientRect().top<=top)active=key;
        else if(node)break;
      }
    }
    for(const [key,button] of this.userJumpButtons){
      button.classList.toggle('active',key===active);
      if(key===active)button.setAttribute('aria-current','location');else button.removeAttribute('aria-current');
    }
    if(bottom)this.userJumpList.scrollTop=this.userJumpList.scrollHeight;
  }
  read(action,params={}){return this.request(this.url(action)+'&'+new URLSearchParams(params),undefined,this.abort.signal);}
  // 重试按钮下的服务端错误详情；空文本时靠 .error:empty 自动隐藏。
  loadError(message){
    if(!this.loadErrorEl){
      this.loadErrorEl=document.createElement('p');
      this.loadErrorEl.className='error load-error';
      this.older.insertAdjacentElement('afterend',this.loadErrorEl);
    }
    this.loadErrorEl.textContent=message||'';
  }
  async start(){
    if(this.starting||this.abort.signal.aborted)return;
    clearTimeout(this.startRetry);this.starting=true;this.loadError('');
    this.older.hidden=false;this.older.disabled=true;this.older.textContent=timelineText('正在读取最近内容…');
    try{
      const page=await this.read('timeline',{limit:20});
      if(this.abort.signal.aborted)return;
      this.apply(page,true);this.updates();
      // Give the first 20 records a paint before quietly filling the 100-row window.
      requestAnimationFrame(()=>requestAnimationFrame(()=>this.fillRecent()));
    }catch(e){if(this.abort.signal.aborted)return;this.older.disabled=false;this.older.textContent=timelineText('读取失败，点击重试');this.status(e.message,e);this.loadError(e.message);this.startRetry=setTimeout(()=>this.start(),3000);}
    finally{this.starting=false;}
  }
  fillRecent(){
    const filtered=!this.showReasoning||!this.showProcess,target=filtered?20:100;
    const count=filtered?[...this.nodes.values()].filter(({node})=>!node.hidden).length:this.rows.size;
    if(!this.abort.signal.aborted&&this.rows.size>0&&count<target&&!this.retryCount)this.loadOlder(filtered?100:target-count);
  }
  // A network restore or foreground return retries a failed recent-window
  // fill; the retry counter otherwise stays armed until the user taps
  // "load older", which is invisible on a phone after a socket blip.
  refill(){this.retryCount=0;this.historyStatus();this.fillRecent();}
  historyStatus(){this.older.hidden=!this.hasMore;this.older.disabled=this.busy;this.older.textContent=this.busy?timelineText('正在读取更早内容…'):this.retryCount?timelineText('历史加载失败，点击重试'):timelineText('查看更早内容');}
  async loadOlder(count){
    if(this.busy||!this.hasMore||this.abort.signal.aborted)return;
    const generation=this.generation,before=this.before;
    this.busy=true;this.retryCount=0;this.historyStatus();
    try{
      const page=await this.read('timeline',{before,limit:count});
      if(this.abort.signal.aborted||generation!==this.generation)return;
      if(page.reset||page.epoch!==this.epoch){this.apply(page,true);return;}
      this.apply(page,false,true);
    }catch(e){if(this.abort.signal.aborted||generation!==this.generation)return;this.retryCount=count;}
    finally{this.busy=false;if(!this.abort.signal.aborted){this.historyStatus();this.fillRecent();}}
  }
  apply(page,reset=false,history=false){
    if(!history&&page.epoch===this.epoch&&page.sequence<this.sequence)return;
    if(reset){this.deltaRecoveryState=null;this.deltaRecovery=null;}
    else if(!history&&this.deltaRecoveryState&&!this.deltaRecoveryState.applying)return this.recoverDelta({after:this.sequence,epoch:this.epoch,start:this.before||''},page.sequence);
    const anchor=this.capture(),bottom=this.following;
    if(reset){this.generation++;this.rows.clear();this.nodes.clear();this.details.clear();this.browserRows.clear();this.files.clear();this.toolBatches.clear();this.toolBatchByRow.clear();this.subagentAfter.clear();this.subagentLoaders.clear();this.reasoningResize.disconnect();this.container.replaceChildren();this.epoch=page.epoch;this.retryCount=0;}
    for(const file of page.files||[])this.files.set(file.id,file);
    // 只有当作最新状态的 meta 才驱动 ! 命令卡；补页带回的旧 meta 不算。缺 shellRuns 键即没有运行中的命令。
    const fresh=(!history&&page.sequence>=this.sequence)||reset;
    if(fresh){this.sequence=page.sequence;this.meta=page.meta;this.renderMeta({...page.meta,files:[...this.files.values()]});this.shellRunList=page.meta?page.meta.shellRuns??[]:undefined;}
    if(page.meta?.userIndex)this.userIndex=page.meta.userIndex;
    if(!history)this.pendingRequests=!!page.meta.requests?.length;
    let changed=false;
    const userSubmissions=[],shownSubmissions=[];
    for(const row of page.rows){
      const previous=this.rows.get(row.key);
      if(previous&&previous.sequence>page.sequence)continue;
      this.trackSubagentTransition(previous?.row,row);
      this.rows.set(row.key,{row,sequence:page.sequence});
      if(row.role==='user'&&row.requestId)(row.syntheticInput?shownSubmissions:userSubmissions).push(row.requestId);
      if(browserNoticeRow(row))this.browserRows.add(row.key);
      const stamp=JSON.stringify(row),old=this.nodes.get(row.key);
      if(old?.stamp===stamp)continue;
      const open=old?.node.open;
      const node=this.renderRow(row,open);node.dataset.key=row.key;
      node.hidden=!this.rowVisible(row);changed=changed||!node.hidden;
      if(old)this.replaceRow(old.node,node);
      this.nodes.set(row.key,{node,stamp});
    }
    const ordered=this.arrangeRows([...this.rows.values()].map(x=>x.row).sort((a,b)=>a.order-b.order));
    if(reset||history){this.before=page.before;this.hasMore=page.hasMore;this.windowRevision++;}
    this.syncActivityBatches(ordered);
    this.shellCards?.sync(this.shellRunList);
    this.ensureSubagentDetails(ordered);
    this.renderTurnSummaries(ordered);
    this.syncBrowserNotices();
    if(userSubmissions.length||shownSubmissions.length||reset)this.onUserSubmissions?.(userSubmissions,shownSubmissions);
    this.refreshActions();this.historyStatus();this.restore(anchor,bottom);
    this.renderUserJump([...this.rows.values()].map(x=>x.row).sort((a,b)=>a.order-b.order),bottom);
    if(!history&&!bottom&&(changed||page.meta.requests?.length)){this.newer.textContent=page.meta.requests?.length?timelineText('有待确认请求 ↓'):timelineText('有新内容 ↓');this.newer.hidden=false;}
    if(reset)requestAnimationFrame(()=>this.fillRecent());
    if(this.initialTurnId&&this.rows.size&&!page.meta?.loadingHistory){
      const turnId=this.initialTurnId;this.initialTurnId=null;
      requestAnimationFrame(()=>this.jumpToTurn(turnId));
    }
  }
  // Pure-append delta frames: patch the streamed rows' text in place instead
  // of re-reading whole rows. The server only sends a delta when every changed
  // row appends onto the exact version the phone holds; any other shape (and
  // any row the phone does not hold at prevVersion) falls back to one changes
  // re-read, so the merge stays keyed+version safe.
  applyDelta(frame){
    if(frame.epoch!==this.epoch||frame.sequence<=this.sequence)return;
    const cursor={after:this.sequence,epoch:this.epoch,start:this.before||''};
    if(this.deltaRecoveryState||(frame.rows||[]).some(delta=>{const entry=this.rows.get(delta.key);return !entry||entry.sequence>=frame.sequence||entry.row.version!==delta.prevVersion;}))return this.recoverDelta(cursor,frame.sequence);
    const anchor=this.capture(),bottom=this.following;
    this.sequence=frame.sequence;
    for(const file of frame.files||[])this.files.set(file.id,file);
    if(frame.meta){this.meta=frame.meta;this.renderMeta({...frame.meta,files:[...this.files.values()]});if(frame.meta.userIndex)this.userIndex=frame.meta.userIndex;}
    let changed=false,regroup=false;
    for(const delta of frame.rows||[]){
      const entry=this.rows.get(delta.key);
      regroup=regroup||reasoningRow(entry.row)||blankRow(entry.row);
      entry.row.text+=delta.append;entry.row.version=delta.version;
      if(browserNoticeRow(entry.row))this.browserRows.add(delta.key);
      if(entry.sequence<frame.sequence)entry.sequence=frame.sequence;
      const cached=this.details.get(delta.key);
      if(cached){
        if(cached.version===delta.prevVersion){
          cached.version=delta.version;
          if(cached.next===null)cached.text+=delta.append;
        }else this.details.delete(delta.key);
      }
      const stamp=JSON.stringify(entry.row),old=this.nodes.get(delta.key);
      if(old?.stamp===stamp)continue;
      const open=old?.node.open;
      const node=this.renderRow(entry.row,open);node.dataset.key=delta.key;
      node.hidden=!this.rowVisible(entry.row);changed=changed||!node.hidden;
      if(old)this.replaceRow(old.node,node);
      this.nodes.set(delta.key,{node,stamp});
    }
    // 纯文本追加沿用工具节点所在的位置。空思考、空回复首次有正文时才会改变批次边界或让前一批收起。
    if(regroup){
      const ordered=this.arrangeRows([...this.rows.values()].map(entry=>entry.row).sort((a,b)=>a.order-b.order));
      this.syncActivityBatches(ordered);
      this.ensureSubagentDetails(ordered);
      this.renderTurnSummaries(ordered);
    }
    this.syncBrowserNotices();
    this.shellCards?.sync(frame.meta?frame.meta.shellRuns??[]:undefined);
    this.refreshActions();this.historyStatus();this.restore(anchor,bottom);
    this.renderUserJump([...this.rows.values()].map(x=>x.row).sort((a,b)=>a.order-b.order),bottom);
    if(!bottom&&changed){this.newer.textContent=this.pendingRequests?timelineText('有待确认请求 ↓'):timelineText('有新内容 ↓');this.newer.hidden=false;}
  }
  recoverDelta(cursor,sequence){
    const generation=this.generation,existing=this.deltaRecoveryState;
    if(existing&&existing.generation===generation&&existing.epoch===this.epoch){existing.sequence=Math.max(existing.sequence,sequence);return existing.promise;}
    // 恢复期间不让其他实时帧越过缺口；记录它们的最高游标，再从已应用位置追齐。
    const recovery={generation,epoch:this.epoch,sequence,applying:false};
    this.deltaRecoveryState=recovery;
    const active=()=>!this.abort.signal.aborted&&generation===this.generation&&this.epoch===recovery.epoch&&this.deltaRecoveryState===recovery;
    const release=()=>{if(this.deltaRecoveryState===recovery){this.deltaRecoveryState=null;this.deltaRecovery=null;}};
    const read=async()=>{
      let next=cursor;
      while(active()){
        const page=await this.read('changes',next);
        if(!active())return;
        recovery.applying=true;
        try{this.apply(page,!!page.reset||page.epoch!==this.epoch);}finally{recovery.applying=false;}
        if(!active())return;
        if(this.sequence>=recovery.sequence){release();return;}
        if(this.sequence<=next.after)throw Error('Delta recovery did not advance');
        next={after:this.sequence,epoch:this.epoch,start:this.before||''};
      }
    };
    recovery.promise=read().catch(()=>{
      if(!active())return;
      this.status(timelineText('重新连接中'));
      this.subscription?.();this.subscription=null;
      clearTimeout(this.startRetry);
      this.startRetry=setTimeout(()=>{if(!this.abort.signal.aborted&&generation===this.generation)this.updates();},1000);
    }).finally(release);
    this.deltaRecovery=recovery.promise;
    return recovery.promise;
  }
  renderRow(row,open){
    if(workflowRow(row)){
      if(!this.workflowRuns.has(row.key))this.workflowRuns.set(row.key,new WorkflowRun(this));
      return this.workflowRuns.get(row.key).mount(row,open);
    }
    const sourceRow=row,shell=shellResult(row);
    if(shell)row={...row,role:'activity',kind:'commandExecution',shellCommand:shell.command,status:shell.cancelled?'cancelled':shell.exitCode===0?'completed':'failed',exitCode:shell.exitCode,text:shellDisplay(shell)};
    const notice=taskNotice(row),activity=row.role==='activity'||!!notice,reasoning=reasoningRow(row),
          steered=steeredRow(row),maintenance=maintenanceRow(row),
          planEntries=activity&&row.kind==='plan'&&row.entries?.length?row.entries:null,
          compaction=compactionRow(row),plainOutput=plainCommandOutput(row),collapsible=activity&&!reasoning&&!steered&&!maintenance&&!plainOutput&&(!compaction||compactionSummaryRow(row))&&!row.backgroundTask&&(!(toolRow(row)||imageViewRow(row))||row.truncated||hasVisibleText(row.text)),
          node=document.createElement(collapsible?'details':'div');
    node.className=activity?'activity timeline-row'+((steered||maintenance)?' status-event':''):'message timeline-row '+row.role;
    if(activity&&row.kind)node.dataset.kind=row.kind;
    // 与思考摘要相同，用 open 属性让 div 退出收起态样式（三行截断），整段输出照常显示。
    if(plainOutput)node.setAttribute('open','');
    // 全部完成的计划收起时只留标题（计划 · N/N ✓），进行中的仍列出条目看进度。
    if(planEntries&&planEntries.every(entry=>entry.status==='completed'))node.dataset.planDone='';
    if(row.backgroundTask)node.dataset.backgroundTask='';
    if(notice){node.dataset.kind='taskNotification';if(notice.severity)node.dataset.severity=notice.severity;}
    // CSS 以 data-tool（而非具体 kind）区分工具行：所有管线的工具调用折叠态一致。
    if(toolRow(row)&&!row.backgroundTask)node.dataset.tool='';
    if(slashCommand(row))node.dataset.slashCommand='';
    // 运行中插入的消息显示来源标签，与回合开头的提问区分。
    if(row.role==='user'&&row.steered)node.dataset.steered='';
    if(commandRow(row)&&!row.backgroundTask){node.dataset.command='';node.dataset.commandStatus=commandState(row);}
    const heading=document.createElement(reasoning?'div':collapsible?'summary':'span');
    heading.className=reasoning?'reasoning-heading':activity?'':'who';
    // 助手消息不再逐条标注 Agent：一条会话只属于一个 Agent，身份在标题栏展示。
    if(activity||row.role==='user'||row.role==='error'){
      if(subagentRow(row)){
        const title=document.createElement('span'),status=document.createElement('span');
        title.className='subagent-title';title.textContent=subagentTitle(row);
        status.className='subagent-status';status.textContent=subagentStatus(row);status.hidden=!status.textContent;
        status.classList.toggle('failed',row.status==='failed');
        heading.append(title,status);
      }else{
        heading.textContent=rowLabel(row);
        const target=row.backgroundTask?backgroundTarget(row):toolTarget(sourceRow);
        // 目标由 CSS 按剩余宽度截断（手机上也保持一行），悬停可看完整说明。
        if(target){const span=document.createElement('span');span.className='tool-target';span.textContent=target;span.title=target;heading.append(' ',span);}
      }
      // 命令按结构化结果显示图标；失败即使缺退出码也保留。
      const commandResult=commandRow(row)?commandState(row):'',commandFailed=commandResult==='failed';
      if(activity&&!row.backgroundTask&&(typeof row.exitCode==='number'||commandFailed||commandResult==='completed')){
        const failed=commandFailed||(typeof row.exitCode==='number'&&row.exitCode!==0);
        const exit=document.createElement('span');
        // 用户停下的 ! 命令不是失败：标题写「已取消」，退出码仍在结果消息里。
        const cancelled=!!shell&&commandResult==='cancelled';
        exit.className='diff-exit '+(cancelled?'cancelled':failed?'fail':'ok');
        const hasExitCode=typeof row.exitCode==='number'&&!cancelled;
        exit.textContent=cancelled?'✗ '+timelineText('已取消'):(failed?'✗':'✓')+(hasExitCode?' exit '+row.exitCode:'');
        if(!hasExitCode)exit.setAttribute('aria-hidden','true');
        heading.append(' ',exit);
      }
      node.append(heading);
    }
    if(steered||maintenance)return node;
    const subagentBody=subagentRow(row),body=document.createElement(activity&&!planEntries&&!reasoning&&!subagentBody?'pre':'div');
    body.className=activity?(planEntries?'activity-body plan-body':reasoning?'activity-body message-body reasoning-body':subagentBody?'activity-body message-body subagent-body':'activity-body'):'message-body';
    const subagent=subagentRow(row),collapsed=subagent?document.createElement('div'):null,
          restPreview=subagent?document.createElement('div'):null;
    if(subagent){collapsed.className='subagent-collapsed';restPreview.className='subagent-rest';collapsed.append(restPreview);node.open=!!open;}
    const more=document.createElement('button');more.className='plain detail-more';more.type='button';
    const cached=this.details.get(row.key);
    if(cached&&cached.version!==row.version)this.details.delete(row.key);
    let staticCompaction=false,hasResult=false;
    const paint=()=>{
      const detail=this.details.get(row.key),rawText=row.backgroundTask?(row.backgroundTaskSummary||row.text):(detail?.text??row.text),currentShell=shellResult(sourceRow,rawText),text=currentShell?shellDisplay(currentShell):rawText;
      body.replaceChildren();
      if(planEntries){
        // The structured checklist replaces the plain-text preview; its
        // entries are always complete, so there is no detail to fetch.
        const list=document.createElement('ul');list.className='plan-entries';
        for(const entry of planEntries){
          const item=document.createElement('li');
          item.className='plan-entry status-'+String(entry.status||'pending').replace(/[^a-z_]/g,'');
          const mark=document.createElement('span');mark.className='plan-mark';
          mark.textContent=entry.status==='completed'?'✓':entry.status==='in_progress'?'▸':'○';
          const content=document.createElement('span');content.className='plan-text';
          content.textContent=entry.content||'';
          item.append(mark,content);list.append(item);
        }
        body.append(list);body.hidden=false;more.hidden=true;
      }else{
        const annotations=(detail?detail.next===null:!row.truncated)?responseAnnotations(row,text):null;
        body.classList.toggle('markdown-body',!!annotations);
        if(annotations){
          for(const item of annotations.items){
            const quote=document.createElement('blockquote');quote.style.whiteSpace='pre-wrap';quote.textContent=item.text;body.append(quote);
            if(item.comment){const comment=document.createElement('div');this.renderText(comment,item.comment,[...this.files.values()],()=>item.comment);body.append(comment);}
          }
          if(annotations.request){const request=document.createElement('div');this.renderText(request,annotations.request,[...this.files.values()],()=>annotations.request);body.append(request);}
        }else if(notice){
          heading.textContent=rowLabel(row,text);
          body.textContent=taskNotice(row,text)?.text??text;
        }else if(sleepRow(row)){
          body.textContent=sleepContent(row,text);
        }else if(row.kind==='webSearch'){
          const search=webSearchContent(row,text),complete=detail?detail.next===null:!row.truncated;
          heading.textContent=search.label;
          for(const line of search.body.split('\n')){
            if(body.firstChild)body.append('\n');
            const url=complete&&webAddress(line);
            if(!url){body.append(line);continue;}
            const link=document.createElement('a');link.href=url.href;link.textContent=line;
            link.target='_blank';link.rel='noopener noreferrer';body.append(link);
          }
        }else if(approvalReviewRow(row)){
          node.dataset.approvalStatus=approvedReview(row,text)?'approved':'';
          body.textContent=approvalReviewText(text,row);
        }else if(compaction){
          const content=compactionContent(row,text);
          heading.textContent=content.summary||timelineText('上下文压缩')+' · '+compactionStatusText(content.status);
          staticCompaction=!!content.static;
          body.textContent=staticCompaction?'':content.text;
        }else if(subagent){
          const rest=subagentSummary(row,text,detail?detail.next===null:!row.truncated);
          restPreview.textContent=rest;restPreview.hidden=!rest;collapsed.hidden=!rest;
          if(node.open){
            // 后台子 Agent 的正文只放结果，任务说明另行折叠。
            const full=subagentMarkdown(backgroundAgentRow(row)?subagentRestAfterPrompt(row,text):text);
            hasResult=!!full;
            if(full)this.renderText(body,full,[...this.files.values()],()=>full);
          }
        }else if(slashCommand(row)){
          body.append(slashCommandNode(row.slashCommand));
        }else if(activity&&!reasoning)body.textContent=text;else this.renderText(body,reasoning?reasoningDisplayText(text):row.role==='error'?codexErrorText(text):text,[...this.files.values()],()=>this.fullText(row));
        if(activity)body.hidden=staticCompaction||!text||backgroundAgentRow(row)&&!hasResult;
        more.hidden=plainOutput||(detail?detail.next===null:!row.truncated);
        more.textContent=detail?timelineText('继续加载正文'):timelineText('展开完整内容');
      }
      if(reasoning)this.reasoningMeasures.get(body)?.();
    };
    let detailFailed=false;
    const load=async()=>{
      if(more.disabled||this.abort.signal.aborted)return;
      let prior=this.details.get(row.key);if(prior?.next===null)return;
      more.disabled=true;more.textContent=timelineText('正在读取…');
      detailFailed=false;
      try{
        do{
          const offset=prior?.next||0,version=prior?.version||row.version;
          const detail=await this.readRowDetail(row.key,offset,version);
          if(this.abort.signal.aborted||!node.isConnected||this.rows.get(row.key)?.row.version!==detail.version)return;
          if(detail.offset!==offset||detail.next!==null&&detail.next<=offset)throw Error(timelineText('读取完整正文失败，请重试'));
          for(const file of detail.files||[])this.files.set(file.id,file);
          prior={version:detail.version,text:(prior?.text||'')+detail.text,next:detail.next};
          this.details.set(row.key,prior);paint();
        }while(subagent&&prior.next!==null&&this.subagentDetailsVisible(row));
        if(row.role==='user')this.renderUserJump([...this.rows.values()].map(entry=>entry.row).sort((a,b)=>a.order-b.order),this.following);
      }catch(e){detailFailed=true;if(!this.abort.signal.aborted){more.hidden=false;more.textContent=timelineText('读取失败，点击重试');}}
      finally{more.disabled=false;}
    };
    more.onclick=load;if(subagent)this.subagentLoaders.set(row.key,()=>{if(!detailFailed)return load();});if(collapsed)node.append(collapsed);
    node.append(body,more);paint();
    if(row.backgroundTaskId&&(row.backgroundTask||subagent))node.append(this.backgroundOutput(row,subagent?node:null));
    if(backgroundAgentRow(row)&&row.subagentPrompt)node.append(this.subagentBrief(row));
    if(!notice&&(row.role==='user'||row.role==='assistant')){
      const actions=document.createElement('div');actions.className='message-actions';
      // 没有可复制正文的消息（整条只有 Git 回执、浏览器操作记录这类标记）不给复制按钮；
      // 还要读取全文才能确定的照旧给。
      const copyable=row.truncated||hasVisibleText(typeof window!=='undefined'&&window.markdownCopyText?window.markdownCopyText(row.text):row.text);
      if(copyable){
        const copy=document.createElement('button');copy.type='button';copy.className='plain icon-action message-copy';iconAction(copy,'copy',timelineText('复制'));copy.onclick=()=>window.BridgeClipboard?.copy(async()=>{const text=await this.fullText(row);return window.markdownCopyText?window.markdownCopyText(text):text;},copy);actions.append(copy);
      }
      node.append(actions);
    }
    if(row.attachments?.length){
      const attachments=document.createElement('div');attachments.className='timeline-attachments';
      for(const item of row.attachments){
        if(previewImage(item)){
          const source=BridgeConnection.url(item.uploadId
            ?this.url('uploads/'+encodeURIComponent(item.uploadId)+'/preview')
            :this.url('desktop-images/'+encodeURIComponent(item.desktopId)));
          const original=item.uploadId
            ?source+'&variant=original'
            :source;
          // The anchor keeps target=_blank for long-press/new-tab; a plain
          // tap is intercepted by the image lightbox via data-image-preview.
          const link=document.createElement('a');link.href=original;link.target='_blank';link.rel='noopener';
          link.dataset.imagePreview=original;link.dataset.imageName=item.name||timelineText('图片附件');
          const image=document.createElement('img');image.className='attachment-image';image.alt=item.name||timelineText('图片附件');
          image.loading='lazy';image.decoding='async';image.src=source;
          image.onerror=()=>{if(!image.dataset.publicFallback)link.remove();};link.append(image);attachments.append(link);
        }else if(fileAttachment(item))attachments.append(fileAttachmentCard(item));
      }
      const summary=attachmentSummary(row);
      if(summary){const attachment=document.createElement('small');attachment.className='muted';attachment.textContent=summary;attachments.append(attachment);}
      node.append(attachments);
    }
    if(reasoning){
      // 标题用大脑图标代替「思考摘要」文字，正文紧跟其后；文字留作无障碍名称和悬停提示。
      // 可展开时同一枚图标用加号/减号表达状态，不再另放一个箭头。
      const label=heading.textContent,toggle=document.createElement('button'),
            makeIcon=state=>typeof BridgeIcons!=='undefined'&&typeof document.createElementNS==='function'?BridgeIcons.brain(16,state):null;
      let icon=makeIcon('static');
      toggle.type='button';toggle.className='reasoning-toggle';
      if(icon){
        toggle.setAttribute('aria-label',label);toggle.title=label;
        heading.setAttribute('role','img');heading.setAttribute('aria-label',label);heading.title=label;heading.replaceChildren(icon);
      }else toggle.textContent=label;
      const needsDetail=()=>!!row.truncated&&this.details.get(row.key)?.next!==null;
      let expandable=false;
      const setOpen=expanded=>{
        node.open=expanded;
        if(expanded)node.setAttribute('open','');else node.removeAttribute('open');
        toggle.setAttribute('aria-expanded',String(expanded));
        if(expandable&&icon){icon=makeIcon(expanded);toggle.replaceChildren(icon);}
      };
      const measure=()=>{
        if(!body.isConnected&&!needsDetail())return;
        let overflows=false;
        if(body.isConnected){
          const wasOpen=node.open;
          // 思考容器是 div，open 属性不会随自定义的 node.open 自动变化。
          if(wasOpen)node.removeAttribute('open');
          overflows=body.scrollHeight>body.clientHeight||body.scrollWidth>body.clientWidth;
          if(wasOpen)node.setAttribute('open','');
        }
        const next=needsDetail()||overflows||body.isConnected&&!!body.querySelector('.code-copy');
        if(!next&&node.open)setOpen(false);
        if(next===expandable)return;
        expandable=next;
        // 按钮自带名称，外层去掉 img 角色避免重复朗读；短摘要仍使用无状态的静态图标。
        if(expandable){
          if(icon){heading.removeAttribute('role');heading.removeAttribute('aria-label');heading.removeAttribute('title');icon=makeIcon(!!node.open);toggle.replaceChildren(icon);}
          heading.textContent='';heading.replaceChildren(toggle);
        }else if(icon){icon=makeIcon('static');heading.setAttribute('role','img');heading.setAttribute('aria-label',label);heading.title=label;heading.replaceChildren(icon);}
        else heading.textContent=label;
      };
      toggle.onclick=()=>{
        setOpen(!node.open);
        if(node.open&&needsDetail()&&!this.details.has(row.key))load();
        measure();
      };
      setOpen(!!open);measure();
      this.reasoningMeasures.set(body,measure);this.reasoningResize.observe(body);
    }else if(collapsible){node.open=!!open;node.ontoggle=()=>{if(subagent){paint();this.toggleBackgroundHost(row.backgroundTaskId,node);}if(node.open&&!planEntries&&(subagent||!this.details.has(row.key)))load();};}
    return node;
  }
  // 每轮「变更文件」汇总卡:按 turnId 聚合各行的 changes(同路径去重、
  // 取最新),放在该轮最后一行之后。节点不在 this.nodes 里,仅由本方法
  // 重建;capture() 会跳过它们以保持滚动锚定在真实行上。
  renderTurnSummaries(ordered){
    const expanded=new Set([...this.container.querySelectorAll('[data-summary][open]')].map(node=>node.dataset.turnId));
    for(const node of this.container.querySelectorAll('[data-summary]'))node.remove();
    const cwd=this.meta?.cwd||'',byTurn=new Map();
    for(const row of ordered){
      if(!row.changes?.length)continue;
      let map=byTurn.get(row.turnId);
      if(!map)byTurn.set(row.turnId,map=new Map());
      for(const change of row.changes)map.set(change.path,change);
    }
    for(const [turnId,map] of byTurn){
      const last=ordered.filter(row=>row.turnId===turnId).pop();
      const anchor=last&&this.nodes.get(last.key)?.node;
      if(!anchor)continue;
      const card=window.BridgeDiff.summaryCard([...map.values()],cwd,change=>window.BridgeDiff.open(change,cwd));
      card.dataset.summary='1';
      card.dataset.turnId=String(turnId);
      card.open=expanded.has(String(turnId));
      (this.batchForRow(last.key)?.node||anchor).after(card);
    }
  }
  // 回合状态只说明回合末尾那一批；后面已有新内容的批次早就跑完，不跟着回合显示「处理中」。
  // 个别命令仍在运行（如 Codex 的后台终端）时除外。
  toolBatchLabel({rows,tail}){
    const turnStatus=!tail&&!rows.some(runningRow)?'completed':rows[rows.length-1]?.turnStatus;
    const status={inProgress:'处理中',completed:'已完成',failed:'运行失败',interrupted:'已中断'}[turnStatus]||'工具调用';
    return timelineText(status)+'（'+rows.length+' '+timelineText('次工具调用')+'）';
  }
  syncActivityBatches(ordered){
    const oldTools=this.toolBatchByRow;
    this.toolBatchByRow=new Map();
    const toolBatches=new Set(),tails=new Map();
    // 运行中的子 Agent 和工作流固定排在末尾，与主流程并行，不代表前一批已经结束。
    for(const row of ordered)if(row.turnId&&!activeSubagentRow(row)&&!blankRow(row))tails.set(row.turnId,row.key);
    let toolRun=[];
    const flushTools=()=>{
      if(toolRun.length>=3){
        // 用任一重叠行找回原批次，向前补历史和向后追加都能保留展开状态。
        const existing=toolRun.map(row=>oldTools.get(row.key)).find(batch=>batch&&!toolBatches.has(batch));
        const batch=existing||this.createToolBatch(),latest=toolRun[toolRun.length-1];
        batch.rows=toolRun;batch.tail=tails.get(latest.turnId)===latest.key;
        // 只有正在执行的一批露出最新一条；跑完的整批收进标题，展开才看得到。
        const live=batch.tail&&latest.turnStatus==='inProgress';
        const previousNodes=(live?toolRun.slice(0,-1):toolRun).map(row=>this.nodes.get(row.key).node);
        if(batch.previous.children.length!==previousNodes.length||previousNodes.some((node,i)=>batch.previous.children[i]!==node))batch.previous.replaceChildren(...previousNodes);
        const latestNode=live?this.nodes.get(latest.key).node:null;
        if(batch.latest.firstChild!==latestNode)batch.latest.replaceChildren(...(latestNode?[latestNode]:[]));
        batch.latest.hidden=!live;
        batch.toggle.textContent=this.toolBatchLabel(batch);batch.node.dataset.key=latest.key;batch.node.hidden=!this.showProcess;
        for(const row of toolRun)this.toolBatchByRow.set(row.key,batch);
        toolBatches.add(batch);
      }
      toolRun=[];
    };
    const flush=()=>flushTools();
    for(const row of ordered){
      if(toolRun.length&&toolRun[0].turnId!==row.turnId)flushTools();
      if(reasoningRow(row)&&!row.text?.trim()&&!row.truncated)continue;
      if(row.turnId&&!row.backgroundTask&&activeSubagentRow(row)){
        flushTools();
      }else if(subagentRow(row)||workflowRow(row))flushTools();
      else if(row.turnId&&!row.backgroundTask&&(toolRow(row)||row.role==='activity'&&row.kind==='fileChange')){
        toolRun.push(row);
      }else flush();
    }
    flush();
    for(const batch of this.toolBatches)if(!toolBatches.has(batch))batch.node.remove();
    this.toolBatches=toolBatches;
    let position=this.container.firstChild;
    for(const row of ordered){
      const batch=this.batchForRow(row.key);
      if(batch&&row!==batch.rows[0])continue;
      const node=batch?batch.node:this.nodes.get(row.key).node;
      if(node===position)position=position.nextSibling;
      else this.container.insertBefore(node,position);
    }
  }
  createToolBatch(){
    const node=document.createElement('section');
    node.className='tool-call-batch';
    const toggle=document.createElement('button');
    toggle.type='button';
    toggle.className='tool-call-batch-toggle';
    toggle.setAttribute('aria-expanded','false');
    const previous=document.createElement('div');
    previous.className='tool-call-batch-previous';
    previous.hidden=true;
    const latest=document.createElement('div');
    latest.className='tool-call-batch-latest';
    toggle.onclick=()=>{
      previous.hidden=!previous.hidden;
      toggle.setAttribute('aria-expanded',String(!previous.hidden));
    };
    node.append(toggle,previous,latest);
    return {node,toggle,previous,latest,rows:[],tail:false};
  }
  ensureSubagentDetails(rows){
    for(const row of rows){
      if(!subagentRow(row)||!row.truncated||!this.subagentDetailsVisible(row))continue;
      this.subagentLoaders.get(row.key)?.();
    }
  }
  subagentDetailsVisible(row){return this.showProcess||backgroundAgentRow(row);}
  // 后台任务的输出：展开才读取，任务进行中时跟随新输出，收起或任务结束后停止。
  // 状态按任务 ID 保存，行因状态变化重绘时沿用已读内容与展开状态。
  // 子 Agent 与后台 Skill 读到的是逐步执行过程。host 是子 Agent 卡片：它收起时面板
  // 不可见，不读取；仍在运行的子 Agent 展开卡片即可看到过程，不必再点一次。
  backgroundOutput(row,host=null){
    const task=row.backgroundTaskId;
    return this.outputPanel(task,{params:{task},host,label:host||row.kind==='backgroundTask'?'查看执行过程':'查看输出',
      open:!!host&&row.status==='inProgress',running:()=>this.backgroundRunning(task)});
  }
  // params 指明向网关读什么，running 判断要不要继续跟随。工作流的单个 Agent 另给 shown
  // （外层卡片收起也算看不见）和 onRead（同一次读取还带回任务说明与结果）。
  outputPanel(key,{params,host=null,label,open,running,shown,onRead}){
    let state=this.backgroundOutputs.get(key);
    if(!state){state={text:'',next:-1,clipped:false,gone:false,loaded:false,error:'',open,loading:false,timer:0,view:null};this.backgroundOutputs.set(key,state);}
    Object.assign(state,{params,host,running,shown,onRead});
    const panel=document.createElement('details');panel.className='background-output';
    const summary=document.createElement('summary');summary.textContent=timelineText(label);
    const note=document.createElement('small');note.className='background-output-note';
    const body=document.createElement('pre');body.className='background-output-body';
    panel.append(summary,note,body);panel.open=state.open;
    state.view={panel,note,body};
    panel.ontoggle=()=>{
      if(state.view?.panel!==panel)return;
      state.open=panel.open;
      this.resumeBackgroundOutput(state);
    };
    this.paintBackgroundOutput(state);
    return panel;
  }
  // 交给子 Agent 的任务说明往往很长，收在最后，不挡住结果和执行过程。
  subagentBrief(row){
    const panel=document.createElement('details');panel.className='background-output subagent-brief';
    const summary=document.createElement('summary');summary.textContent=timelineText('任务说明');
    const body=document.createElement('div');body.className='message-body subagent-brief-body';
    panel.append(summary,body);
    let drawn=false;
    panel.ontoggle=()=>{if(!panel.open||drawn)return;drawn=true;this.renderText(body,row.subagentPrompt,[...this.files.values()],()=>row.subagentPrompt);};
    return panel;
  }
  toggleBackgroundHost(key,host){
    const state=this.backgroundOutputs.get(key);
    if(state?.host===host)this.resumeBackgroundOutput(state);
  }
  backgroundShown(state){return state.shown?state.shown():state.open&&(!state.host||!!state.host.open);}
  refreshOutput(key){
    const state=this.backgroundOutputs.get(key);
    if(!state||!this.backgroundShown(state))return;
    if(state.loading)state.again=true;else this.followBackgroundOutput(state);
  }
  resumeBackgroundOutput(state){
    if(this.backgroundShown(state))this.followBackgroundOutput(state);
    else{clearTimeout(state.timer);state.timer=0;}
  }
  // 「结果待确认」只表示许久没有新记录，任务可能还在跑，照样跟随。
  backgroundRunning(task){for(const {row} of this.rows.values())if(row.backgroundTaskId===task)return /^(inProgress|outcome_unknown)$/.test(row.status);return false;}
  async followBackgroundOutput(state){
    if(state.loading||this.abort.signal.aborted)return;
    clearTimeout(state.timer);state.timer=0;state.loading=true;this.paintBackgroundOutput(state);
    let retry=true;
    try{
      let result;
      do{
        result=await this.read('task-output',{...state.params,after:state.next});
        if(this.abort.signal.aborted)return;
        state.onRead?.(result);
        // 刚启动的子 Agent 可能还没写下第一条记录，不能当成已清理。
        if(result.gone){state.gone=!(state.host&&state.running());state.loaded=true;break;}
        const text=String(result.text??''),offset=Number(result.offset);
        // 首次读取或文件被改写（起点对不上）时整体替换，否则接在已读内容后面。
        if(state.next<0||offset!==state.next){state.text=text;state.clipped=!!result.clipped;}else state.text+=text;
        if(state.text.length>BACKGROUND_OUTPUT_LIMIT){state.text=state.text.slice(-BACKGROUND_OUTPUT_LIMIT);state.clipped=true;}
        state.next=Number(result.next)||0;state.loaded=true;state.error='';
        this.paintBackgroundOutput(state);
      }while(result.more&&this.backgroundShown(state)&&!this.abort.signal.aborted);
    }catch(error){
      if(this.abort.signal.aborted)return;
      state.error=timelineText(error?.message||'读取输出失败');
      // 接口明确拒绝（不支持、任务不存在）时不再重试，免得每隔几秒白跑一次。
      retry=!(error?.status>=400&&error?.status<500);
    }finally{state.loading=false;}
    this.paintBackgroundOutput(state);
    if(state.again){state.again=false;if(this.backgroundShown(state))return this.followBackgroundOutput(state);}
    if(retry&&this.backgroundShown(state)&&!state.gone&&!this.abort.signal.aborted&&state.running())
      state.timer=setTimeout(()=>{state.timer=0;this.followBackgroundOutput(state);},state.error?5000:2000);
  }
  paintBackgroundOutput(state){
    const view=state.view;if(!view)return;
    const {body,note}=view,stick=body.scrollHeight-body.scrollTop-body.clientHeight<24;
    if(body.textContent!==state.text)body.textContent=state.text;
    body.hidden=!state.text;
    note.textContent=state.error?state.error
      :state.gone?timelineText('输出文件已被清理')
      :!state.loaded?(state.loading?timelineText('正在读取输出…'):'')
      :!state.text?timelineText('暂无输出')
      :state.clipped?timelineText('只显示最近的输出'):'';
    note.hidden=!note.textContent;
    note.classList.toggle('error',!!state.error);
    // 停在底部时跟随新输出；往上翻看时不打断。
    if(stick)body.scrollTop=body.scrollHeight;
  }
  readRowDetail(key,offset,version){
    const query={key:this.epoch+'.'+key,offset,version},id=JSON.stringify(query);
    if(!this.detailReads.has(id)){
      const request=this.read('detail',query).finally(()=>this.detailReads.delete(id));
      this.detailReads.set(id,request);
    }
    return this.detailReads.get(id);
  }
  async fullText(row){
    const valid=()=>!this.abort.signal.aborted&&this.rows.get(row.key)?.row.version===row.version;
    if(!valid())throw Error(timelineText('消息内容已变化，请重新打开编辑'));
    if(!row.truncated)return row.text;
    let text='',offset=0;
    do{
      const detail=await this.readRowDetail(row.key,offset,row.version);
      if(!valid()||detail.version!==row.version||detail.offset!==offset||detail.key!==row.key)throw Error(timelineText('消息内容已变化，请重新打开编辑'));
      text+=detail.text;
      if(detail.next===null)return text;
      if(detail.next<=offset)throw Error(timelineText('读取完整正文失败，请重试'));
      offset=detail.next;
    }while(true);
  }
  refreshActions(){
    for(const [key,{node}] of this.nodes){
      const row=this.rows.get(key)?.row,bar=node.querySelector('.message-actions');if(!bar||!row)continue;
      if(!this.onAction)continue;
      const add=(action,label,disabled)=>{const cls=action==='fork'?'message-fork':'message-edit';let b=bar.querySelector('.'+cls);if(!b){b=document.createElement('button');b.type='button';b.className='plain icon-action '+cls;bar.append(b);}iconAction(b,action==='fork'?'fork':'edit',timelineText(label));b.disabled=disabled;b.onclick=()=>this.onAction(action,row,this);};
      if(row.editable){
        const latest=this.meta?.latestUserTurnId===row.turnId;
        // ACP 的 message-action 只支持 fork/edit-fork；原地 edit 仅有 Codex 原生实现。
        // 最新用户消息在 ACP 会话里也必须走分支，不能先显示可提交再靠后端报错。
        const inPlace=latest&&this.meta?.agent==='codex';
        add(inPlace?'edit':'edit-fork',inPlace?'编辑并重新发送':'编辑并新建分支',row.turnStatus==='inProgress'||latest&&this.meta?.status==='active');
      }
      if(row.forkable)add('fork','从这里分支',false);
    }
  }
  relabel(){
    this.refreshActions();
    this.container.querySelectorAll('.message-copy').forEach(n=>{if(!n.classList.contains('copied'))labelIconAction(n,timelineText('复制'));});
    this.container.querySelectorAll('.code-copy').forEach(n=>n.textContent=timelineText('复制代码'));
    this.historyStatus();
    for(const [key,entry] of this.nodes){
      const row=this.rows.get(key)?.row;if(!row)continue;
      const node=entry.node,heading=node.querySelector(':scope>.who,:scope>summary');
      if(heading)heading.textContent=rowLabel(row,this.details.get(key)?.text??row.text);
      const more=node.querySelector('.detail-more');
      if(more&&!more.disabled)more.textContent=timelineText(this.details.has(key)?'继续加载正文':'展开完整内容');
      const attachment=node.querySelector('.timeline-attachments small.muted');
      if(attachment)attachment.textContent=attachmentSummary(row);
    }
    const ordered=this.arrangeRows([...this.rows.values()].map(x=>x.row).sort((a,b)=>a.order-b.order));
    for(const batch of this.toolBatches)batch.toggle.textContent=this.toolBatchLabel(batch);
    this.shellCards?.relabel();
    this.renderTurnSummaries(ordered);this.renderUserJump(ordered,this.following);
    this.newer.textContent=timelineText(this.pendingRequests?'有待确认请求 ↓':'有新内容 ↓');
  }
  updates(){
    this.subscription?.();
    // Live frames arrive via the shared transport (SSE when the gateway
    // advertises it, changes long-poll on tunnels). The cursor is re-read
    // per request so history expansion never strands a delta, and rows
    // merge by key+version, so no in-flight generation guard is needed.
    // Delta frames only ever carry appends onto versions this client holds;
    // applyDelta re-reads changes itself when one does not line up.
    this.subscription=BridgeTransport.subscribe(this.url,{
      onChanges:page=>{if(this.abort.signal.aborted)return;const applied=this.apply(page,false);this.fillRecent();return applied;},
      onDelta:frame=>{if(this.abort.signal.aborted)return;return this.applyDelta(frame);},
      onReset:page=>{if(this.abort.signal.aborted)return;this.apply(page,true);this.fillRecent();},
      onSynchronized:()=>{if(!this.abort.signal.aborted)this.syncState='live';},
      onStatus:text=>{if(!this.abort.signal.aborted)this.status(text==='reconnecting'?timelineText('重新连接中'):text);},
      cursor:()=>({after:this.sequence,epoch:this.epoch,start:this.before||''})
    });
  }
  pause(ms){return new Promise(resolve=>{const done=()=>{clearTimeout(timer);this.abort.signal.removeEventListener('abort',done);resolve();};const timer=setTimeout(done,ms);this.abort.signal.addEventListener('abort',done,{once:true});});}
}
if(typeof module!=='undefined')module.exports={ChatTimeline};
