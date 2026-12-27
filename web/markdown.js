'use strict';
(() => {
  const markdown = window.markdownit({html:false, linkify:true, breaks:true});
  // Math delimiters must be consumed before Markdown removes backslash escapes.
  markdown.use(texmath, {engine:window.katex, delimiters:['brackets','dollars']});
  // CommonMark treats punctuation immediately before a closing `**` followed by
  // CJK text as a non-closing delimiter (for example `**验证通过：**后端`).
  // Keep the source and all code spans untouched, but accept that natural CJK
  // sentence form as strong emphasis in the rendered message.
  const isCjkWord = code => code >= 0x3400 && code <= 0x4dbf ||
    code >= 0x4e00 && code <= 0x9fff || code >= 0xf900 && code <= 0xfaff ||
    code >= 0x20000 && code <= 0x323af || code >= 0x3040 && code <= 0x30ff ||
    code >= 0xac00 && code <= 0xd7af;
  const cjkStrong = (state, silent) => {
    const source = state.src, start = state.pos;
    if (source.slice(start, start + 2) !== '**' || source[start + 2] === '*' ||
        start > 0 && source[start - 1] === '*') return false;
    let codeRun = 0, close = -1;
    for (let index = start + 2; index < state.posMax - 1; index++) {
      const char = source[index];
      if (char === '\\') { index++; continue; }
      if (char === '`') {
        let run = 1;
        while (source[index + run] === '`') run++;
        if (!codeRun) codeRun = run;
        else if (codeRun === run) codeRun = 0;
        index += run - 1;
        continue;
      }
      if (!codeRun && char === '*' && source[index + 1] === '*') {
        close = index;
        break;
      }
    }
    if (close < 0 || source[close - 1] === '*' || source[close + 2] === '*') return false;
    const content = source.slice(start + 2, close), chars = [...content];
    if (!chars.length || /[\r\n]/.test(content) ||
        markdown.utils.isWhiteSpace(chars[0].codePointAt(0)) ||
        markdown.utils.isWhiteSpace(chars.at(-1).codePointAt(0)) ||
        !markdown.utils.isPunctChar(chars.at(-1))) return false;
    const after = source.codePointAt(close + 2);
    if (!isCjkWord(after)) return false;
    state.pos = close + 2;
    if (silent) return true;
    state.push('strong_open', 'strong', 1).markup = '**';
    const inner = state.md.parseInline(content, state.env);
    if (inner[0]?.children) {
      state.tokens.push(...inner[0].children);
      state.tokens_meta.push(...inner[0].children.map(() => null));
    }
    state.push('strong_close', 'strong', -1).markup = '**';
    return true;
  };
  markdown.inline.ruler.before('emphasis', 'cjk_strong', cjkStrong);
  // 表格的一行只能写在同一行里，单元格内换行只有 <br> 这一种写法。只认单元格：正文里的
  // <br> 多半是在谈论标签或贴 HTML 源码，转成换行会丢字。放在 linkify 和 text_join 之前，
  // 这时 \< 与 &lt; 还是独立的 text_special，不会被误认成标签；行内代码是 code_inline。
  // 只换成换行 token，其余 HTML 仍不解析。Go 侧预览见 team.MarkdownPlainText。
  markdown.core.ruler.after('inline', 'table_line_break', state => {
    state.tokens.forEach((token, index) => {
      if (token.type !== 'inline' || !/^t[hd]_open$/.test(state.tokens[index - 1]?.type)) return;
      token.children = token.children.flatMap(child => {
        if (child.type !== 'text' || !/<br/i.test(child.content)) return [child];
        return child.content.split(/<br\s*\/?>/i).flatMap((content, part) => {
          const text = new state.Token('text', '', 0);
          text.content = content;
          return part ? [new state.Token('hardbreak', 'br', 0), text] : [text];
        });
      });
    });
  });
  const tags = new Set(['p','h1','h2','h3','h4','h5','h6','ul','ol','li','strong','em','s','blockquote','hr','br','table','thead','tbody','tr','th','td']);
  // 代码块（围栏/缩进，含引用与列表内）所占的 0 基行号：动作信封落在其中视为协议示例。
  const codeLines = source => {
    const lines = new Set();
    for (const token of markdown.parse(source, {})) {
      if ((token.type === 'fence' || token.type === 'code_block') && token.map) for (let line = token.map[0]; line < token.map[1]; line++) lines.add(line);
    }
    return lines;
  };
  // 指令属性（宽松扫描）：key="可含 \" 转义的值" 或 key=裸值。评审评论在严格语法
  // 解析不了时仍按它兜底，不让原文漏到正文。
  const directiveAttrs = source => {
    const attrs={};
    for(const match of source.matchAll(/([\w-]+)=(?:"((?:[^"\\]|\\.)*)"|([^\s}]+))/g)){
      attrs[match[1]]=match[2]!==undefined?match[2].replace(/\\(.)/g,(_,char)=>char==='n'?'\n':char):match[3];
    }
    return attrs;
  };
  /* 回复里的 Assistant 指令（Codex、ZCode）。语法移植 codex-rs/tui/src/
     assistant_directives.rs：1–3 个冒号 + 名字 +（仅 codex-followup）[标签] +
     {key="值" key='值' key=裸值}。值里不能换行，重复或空的 key、缺右花括号都算
     没写完，保持原文。引号转义分两种约定：Git 回执保留反斜杠（cwd="C:\repo\"
     才闭合得了），评审评论把 \" 当转义。 */
  const DIRECTIVE_NAME = /^[A-Za-z0-9_-]*/;
  const trimAttributeSpace = value => value.replace(/^[ \t]+/, '');
  const hasOwn = (object, key) => Object.prototype.hasOwnProperty.call(object, key);
  // followup 标签到配对的 ] 为止：括号可嵌套，反引号里的括号不算，\] 是字面量；
  // 反引号到行尾都没配上时退回去，把它当普通字符重数（与 Codex 一致）。
  function labelEnd(source, from, restarts = 8) {
    let depth = 1, code = 0, codeStart = 0;
    const replay = () => code && restarts > 0 ? labelEnd(source, codeStart, restarts - 1) : -1;
    for (let index = from; index < source.length; index++) {
      const char = source[index];
      if (char === '\n' || char === '\r') return replay();
      if (code) {
        if (char !== '`') continue;
        let run = 1;
        while (source[index + run] === '`') run++;
        if (run === code) code = 0;
        index += run - 1;
      } else if (char === '\\' && source[index + 1] !== undefined) index++;
      else if (char === '`') {
        let run = 1;
        while (source[index + run] === '`') run++;
        code = run;
        codeStart = index + run;
        index += run - 1;
      } else if (char === '[') depth++;
      else if (char === ']' && --depth === 0) return index;
    }
    return replay();
  }
  // 返回 {name, label, attrs, length}；length 是指令在 source 开头占的字符数。
  function parseDirective(source, escaping) {
    let colons = 0;
    while (source[colons] === ':') colons++;
    if (colons < 1 || colons > 3) return null;
    const name = DIRECTIVE_NAME.exec(source.slice(colons))[0];
    if (!/^[A-Za-z]/.test(name)) return null;
    let rest = source.slice(colons + name.length), label = null;
    if (name === 'codex-followup' && rest[0] === '[') {
      const end = labelEnd(rest, 1);
      if (end < 0) return null;
      label = rest.slice(1, end);
      rest = rest.slice(end + 1);
    }
    if (rest[0] !== '{') return null;
    const attrs = {};
    rest = rest.slice(1);
    for (;;) {
      rest = trimAttributeSpace(rest);
      if (rest[0] === '}') return {name, label, attrs, length: source.length - rest.length + 1};
      const key = DIRECTIVE_NAME.exec(rest)[0];
      rest = trimAttributeSpace(rest.slice(key.length));
      if (!key || hasOwn(attrs, key) || rest[0] !== '=') return null;
      rest = trimAttributeSpace(rest.slice(1));
      const quote = rest[0];
      if (quote === '"' || quote === "'") {
        let end = 1;
        while (end < rest.length && rest[end] !== quote && rest[end] !== '\n' && rest[end] !== '\r') {
          end += rest[end] === '\\' && escaping === 'backslash' && rest[end + 1] === quote ? 2 : 1;
        }
        if (end >= rest.length) return null;
        attrs[key] = escaping === 'backslash' ? rest.slice(1, end).split('\\' + quote).join(quote) : rest.slice(1, end);
        rest = rest.slice(end + 1);
      } else {
        const stop = rest.search(/[ \t}\n\r]/), end = stop < 0 ? rest.length : stop;
        if (!end) return null;
        attrs[key] = rest.slice(0, end);
        rest = rest.slice(end);
      }
    }
  }
  // Codex 引用路径末尾的源码定位：:行、:行:列、:起-止、:起:列-止:列。
  const LOCATION_SUFFIX = /:[0-9]+(?::[0-9]+)?(?:[-–][0-9]+(?::[0-9]+)?)?$/;
  const THREAD_LINK = /^codex:\/\/threads\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;
  const threadLink = target => THREAD_LINK.exec(target)?.[1] || '';
  // 行内指令：文件引用和后续操作可以夹在正文、括号或同一行多条之间。
  const INLINE_DIRECTIVE = /^:{1,3}(?:(?:codex|zcode)-file-citation\{|codex-followup\[)/;
  markdown.inline.ruler.after('text', 'assistant_directive', (state, silent) => {
    const source = state.src, position = state.pos;
    if (source[position] !== ':' || state.linkLevel) return false;
    // 连续冒号只从第一颗起匹配；前面是奇数个反斜杠时它是转义后的字面量。
    if (source[position - 1] === ':') return false;
    let escaped = 0;
    while (source[position - 1 - escaped] === '\\') escaped++;
    if (escaped % 2) return false;
    const rest = source.slice(position, state.posMax);
    if (!INLINE_DIRECTIVE.test(rest)) return false;
    // 引用先按「反斜杠不转义」解析（Windows 路径的结尾反斜杠才保得住），其余指令先按「\" 转义」。
    const citation = /file-citation\{/.test(rest.slice(0, 28));
    const orders = citation ? ['literal', 'backslash'] : ['backslash', 'literal'];
    const directive = parseDirective(rest, orders[0]) || parseDirective(rest, orders[1]);
    if (!directive) return false;
    // 引用必须有 path；后续操作必须是单冒号写法且标签非空（Codex 同样只认这一种）。
    if (citation ? !directive.attrs.path : !rest.startsWith(':codex-followup[') || !directive.label.trim()) return false;
    if (!silent) state.push('assistant_directive', '', 0).meta = directive;
    state.pos = position + directive.length;
    return true;
  });
  // Git 回执 → 只读的操作记录。cwd 必填，isDraft 只认字面量 true，与 Codex 一致。
  const GIT_LABELS = {stage:'已暂存', commit:'已提交', branch:'已创建分支', push:'已推送', pr:'已创建 PR'};
  const gitAction = directive => {
    const attrs = directive.attrs, cwd = (attrs.cwd || '').trim();
    if (!cwd) return null;
    const branch = (attrs.branch || '').trim(), url = (attrs.url || '').trim();
    switch (directive.name) {
      case 'git-stage': return {kind:'stage', cwd};
      case 'git-commit': return {kind:'commit', cwd};
      case 'git-create-branch': return branch ? {kind:'branch', cwd, branch} : null;
      case 'git-push': return branch ? {kind:'push', cwd, branch} : null;
      case 'git-create-pr':
        return branch ? {kind:'pr', cwd, branch, draft:attrs.isDraft === 'true', url:/^https?:\/\/\S+$/i.test(url) ? url : ''} : null;
    }
    return null;
  };
  // 摘出一行里的 Git 回执，返回剩余文字与有效操作。没写完整但已闭合的回执同样
  // 摘掉；连花括号都没闭合时保留原文。行内代码里的是示例，原样保留。
  const receipts = original => {
    let text = '', cursor = 0;
    const actions = [];
    for (let at = original.indexOf('::git-'); at >= 0; at = original.indexOf('::git-', at + 1)) {
      if (inCodeSpan(original, at)) continue;
      text += original.slice(cursor, at);
      const rest = original.slice(at);
      const directive = parseDirective(rest, 'literal'), open = rest.indexOf('{');
      if (!directive && (open < 0 || !rest.includes('}', open))) return {text: text + rest, actions};
      if (directive) { const action = gitAction(directive); if (action) actions.push(action); }
      cursor = at + (directive ? directive.length : rest.indexOf('}', open) + 1);
      at = cursor - 1;
    }
    return {text: text + original.slice(cursor), actions};
  };
  const TAG_LINE = /^\[[^\]\n]*\][ \t]*\r?\n$/, REALTIME_MARKER = /^(?:\[[^\]\n]*\][ \t]*)?:{1,3}codex-realtime-inline\{\}[ \t]*\r?\n$/;
  // cua_repl 的收尾标记：模型按工具说明单独发一条只有 ::browser-complete{title="…"} 的消息。
  // 它是过程状态而不是回复，独占一行时折成一行只读记录，标题是模型写的结果原文。
  // timeline.js 用同一条正则判断整行消息，两处必须一致。
  const BROWSER_NOTICE = /^[ \t]*:{1,3}browser-complete\{((?:[^"'\n}]|"[^"\n]*"|'[^'\n]*')*)\}[ \t]*\r?\n?$/;
  // 流式输出里还没写完的标记：名字是 ::browser-complete{ 的一段前缀，或花括号没闭合。
  const BROWSER_OPENING='::browser-complete{';
  const browserOpening=line=>{
    const body=line.replace(/^[ \t]+/,'').replace(/\r?\n$/,'');
    return !body.includes('\n')&&(body.startsWith('::')&&body.length<BROWSER_OPENING.length&&BROWSER_OPENING.startsWith(body)||body.startsWith(BROWSER_OPENING)&&!body.includes('}'));
  };
  const BROWSER_TAIL = /(?:^|\n)[ \t]*::[A-Za-z-]*\r?\n?$/;
  // 独占一行或夹在行内的协议标记（代码块内的除外）单独切成卡片：Codex 可视化
  // （\uE200visualize\uE202{json}\uE201 与 ::codex-inline-vis{file=…}）、ZCode/Codex
  // 代码评审评论（::code-comment{…}，相邻多条合成一张卡）、Git 回执、浏览器操作记录与语音标记。
  const LINE_MARKER = /visualize|code-comment\{|codex-inline-vis\{|::git-|codex-realtime-inline\{\}|browser-complete\{|<oai-mem-citation>/;
  const sourceLines = source => source.match(/[^\n]*\n|[^\n]+$/g) || [];
  const MEMORY_ENTRY = /^([^\r\n]+?):([0-9]+)(?:-([0-9]+))?\|note=\[([^\r\n]*)\][ \t]*\r?\n?$/;
  const ROLLOUT_ID = /^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i;
  function memoryCitationAt(lines, index) {
    if (!/^<oai-mem-citation>[ \t]*\r?\n$/.test(lines[index])) return null;
    const line = at => (lines[at] || '').replace(/[ \t\r\n]+$/, '');
    if (line(++index) !== '<citation_entries>') return null;
    const entries = [];
    let entry;
    while ((entry = MEMORY_ENTRY.exec(lines[++index] || ''))) {
      const [, file, start, end, note] = entry;
      entries.push({location: file + ':' + start + (end && end !== start ? '-' + end : ''), note});
    }
    if (!entries.length || line(index) !== '</citation_entries>') return null;
    const rollouts = [];
    if (line(++index) === '<rollout_ids>') {
      while (ROLLOUT_ID.test(line(++index))) rollouts.push(line(index));
      if (line(index++) !== '</rollout_ids>') return null;
    }
    return line(index) === '</oai-mem-citation>' ? {end: index, entries, rollouts} : null;
  }
  const lineCardSegments = text => {
    const source=String(text||'');
    if(!LINE_MARKER.test(source)&&!BROWSER_TAIL.test(source)&&!source.includes('\uE200'))return [{type:'text',text:source}];
    const excluded=codeLines(source),parts=[],seen=new Set(),lines=sourceLines(source);
    let plain='',heldTag='',held=false;
    const flush=()=>{if(plain){parts.push({type:'text',text:plain});plain='';}};
    // 卡片前的空白没有意义：截掉再切，段落尾部不会多出一个空行。
    const cut=()=>{plain=plain.replace(/\s+$/,'');flush();};
    // 相邻的同类标记合成一张卡，标记之间的空行不打断。
    const gather=(type,item)=>{cut();const last=parts.at(-1);if(last?.type===type)last.items.push(item);else parts.push({type,items:[item]});};
    for(let index=0;index<lines.length;index++){
      let line=lines[index];
      if(excluded.has(index)){plain+=heldTag;heldTag='';plain+=line;continue;}
      const memory=memoryCitationAt(lines,index);
      if(memory){cut();parts.push({type:'memory',...memory});index=memory.end;continue;}
      const browser=BROWSER_NOTICE.exec(line);
      if(browser){gather('browser',(directiveAttrs(browser[1]).title||'').trim());continue;}
      // 没写完的标记只可能是流式中的最后一行；夹在中间的是残缺写法，照原样保留。
      if(index===lines.length-1&&browserOpening(line)){held=true;continue;}
      // 语音会话的首行标记：[标签] 与 ::codex-realtime-inline{} 只给语音时间线用，
      // 后面才是给人看的正文。
      if(heldTag||index===0){
        const marker=REALTIME_MARKER.test(line);
        if(index===0&&TAG_LINE.test(line)&&!marker){heldTag=line;continue;}
        if(!marker)plain+=heldTag;
        heldTag='';
        if(marker)continue;
      }
      const lead=/^[ \t]*:{1,3}(?:code-comment|codex-inline-vis)\{/.exec(line);
      if(lead){
        const start=line.length-line.trimStart().length;
        const directive=parseDirective(line.slice(start),'backslash')||parseDirective(line.slice(start),'literal');
        if(directive?.name==='codex-inline-vis'){
          // 行尾必须就是 }：后面还有别的字说明这一行不是指令。
          if(!line.slice(start+directive.length).trim()){
            const file=(directive.attrs.file||'').trim();
            cut();
            parts.push(file?{type:'visualization',path:file}:{type:'unavailable'});
            continue;
          }
        }else if(directive?.name==='code-comment'&&(directive.attrs.title||directive.attrs.body)){
          gather('comments',directive.attrs);
          // 指令后的同一行文字照旧是正文。
          line=line.slice(0,start)+line.slice(start+directive.length);
        }else if(!directive){
          const legacy=/^[ \t]*:{1,3}code-comment\{(.*)\}[ \t]*\r?\n?$/.exec(line),attrs=legacy&&directiveAttrs(legacy[1]);
          if(attrs&&(attrs.title||attrs.body)){gather('comments',attrs);continue;}
        }
      }
      const found=receipts(line);
      if(found.actions.length||found.text!==line){
        plain+=stripReferences(found.text);
        for(const action of found.actions){
          const key=JSON.stringify(action);
          if(!seen.has(key)){seen.add(key);gather('git',action);}
        }
        continue;
      }
      const reference=/^[ \t]*\uE200visualize\uE202(.*)\uE201[ \t]*\r?\n?$/.exec(line);
      if(reference){
        try{
          const payload=JSON.parse(reference[1]);
          if(typeof payload.path==='string'&&payload.path){cut();parts.push({type:'visualization',path:payload.path});continue;}
        }catch{}
      }
      plain+=stripReferences(line);
    }
    plain+=heldTag;
    flush();
    // 扣下了没写完的标记时正文可以为空，这时不能退回原文。
    return parts.length||held?parts:[{type:'text',text:source}];
  };
  // 渲染与复制共用的切片：Lead 动作信封和协议卡片单独成段，其余正文走 Markdown。
  const segments = text => {
    const parts=typeof splitTeamActions === 'function' ? splitTeamActions(text, codeLines) : [{type:'text', text:String(text || '')}];
    return parts.flatMap(part=>part.type==='text'?lineCardSegments(part.text):[part]);
  };
  // index 是否落在行内代码里：按反引号串配对判断。
  const inCodeSpan = (line, index) => {
    let open = 0;
    for (let at = 0; at < index;) {
      if (line[at] !== '`') { at++; continue; }
      let run = 1;
      while (line[at + run] === '`') run++;
      if (!open) open = run; else if (open === run) open = 0;
      at += run;
    }
    return !!open;
  };
  // Codex 内容引用标记：\uE200 + 名字 + \uE202 + 载荷 + \uE201，联网搜索与查看图片的来源是
  // cite，载荷为 turn…search…/view… 编号，多条以 \uE202 相连。三个码点都在私用区，字体里
  // 没有字形，照原样渲染是一串方框；桌面端按 \uE200…\uE201 整体识别，原文不进可见文本，
  // 语法与此一致：起始与结束之间不能有空白，名字不限。$ 不带 m 标志，所以没闭合的
  // \uE200… 尾巴只在整段末尾才算（流式输出写到一半），夹在正文中间的保持原文。
  // 行内代码里的示例保留；Go 侧 textutil.stripContentReferences 与此保持一致。
  // 按行调用：inCodeSpan 只认同一行里的反引号。
  const REFERENCE = /\uE200[^\s\uE200\uE201]*(?:\uE201|$)/g;
  const stripReferences = line => {
    if (!line.includes('\uE200')) return line;
    let out = '', cursor = 0;
    for (const match of line.matchAll(REFERENCE)) {
      if (inCodeSpan(line, match.index)) continue;
      out += line.slice(cursor, match.index);
      cursor = match.index + match[0].length;
    }
    return out + line.slice(cursor);
  };
  // 整段文本的入口：子 Agent 摘要（timeline.js）用。
  window.markdownStripReferences = text => sourceLines(String(text || '')).map(stripReferences).join('');
  // 后续操作指令换成标签，其余文字保持原样。
  const labelFollowups = line => {
    if (!line.includes(':codex-followup[')) return line;
    let result = '', at = 0;
    for (const match of line.matchAll(/:codex-followup\[/g)) {
      const start = match.index;
      if (start < at || line[start - 1] === ':' || inCodeSpan(line, start)) continue;
      let escaped = 0;
      while (line[start - 1 - escaped] === '\\') escaped++;
      if (escaped % 2) continue;
      const directive = parseDirective(line.slice(start), 'backslash') || parseDirective(line.slice(start), 'literal');
      if (!directive || !directive.label.trim()) continue;
      result += line.slice(at, start) + directive.label.trim();
      at = start + directive.length;
    }
    return result + line.slice(at);
  };
  // 复制正文时与 Codex 一致：后续操作只留标签（不外泄提示词），Git 回执、浏览器
  // 操作记录、记忆引用、语音标记和内容引用不进剪贴板；其余指令保持原文。
  window.markdownCopyText = text => {
    const source=String(text||'');
    if(!LINE_MARKER.test(source)&&!source.includes('\uE200'))return source;
    const excluded=codeLines(source),lines=sourceLines(source),out=[];
    for(let index=0;index<lines.length;index++){
      const line=lines[index];
      if(excluded.has(index)){out.push(line);continue;}
      const memory=memoryCitationAt(lines,index);
      if(memory){index=memory.end;continue;}
      if(BROWSER_NOTICE.test(line))continue;
      if(REALTIME_MARKER.test(line)&&index<lines.length-1){
        if(index===1&&TAG_LINE.test(lines[0]))out[out.length-1]='';
        continue;
      }
      out.push(stripReferences(labelFollowups(receipts(line).text)));
    }
    return out.join('');
  };

  // Build nodes from parsed tokens; model output never becomes executable HTML.
  window.renderMarkdown = function(node, text, files = [], fileUrl = () => '', options = {}) {
    const t = x => typeof BridgeI18n === 'undefined' ? x : BridgeI18n.t(x);
    const body = document.createElement('div');
    body.className = 'markdown-body';
    const artifacts = new Map(files.map(file => [markdown.normalizeLink(file.reference), file]));
    const htmlArtifact = file => /\.html?$/i.test(String(file?.reference || ''));
    function target(reference) {
      const file = artifacts.get(reference);
      if (file) return {url:fileUrl(file), file};
      if (/^https?:\/\//i.test(reference)) return {url:reference};
      return null;
    }
    function link(url, title) {
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.target = '_blank';
      anchor.rel = 'noopener noreferrer';
      if (title) anchor.title = title;
      return anchor;
    }
    // 代码评审评论卡：标题行给优先级、标题与文件位置（路径只留末两段，全路径放 title），
    // 点开看评论正文；对齐桌面端「N 条评论」的折叠卡。
    function codeCommentsCard(comments) {
      const details = document.createElement('details');
      details.className = 'code-comments';
      details.open = true;
      const summary = document.createElement('summary');
      summary.textContent = comments.length + ' ' + t('条评论');
      details.append(summary);
      for (const comment of comments) {
        const commentBody=String(comment.body??'');
        const hasBody=/[^\s\u200b-\u200f\u2060\ufeff]/u.test(commentBody);
        const item = document.createElement(hasBody?'details':'div');
        item.className = 'code-comment';
        const head = document.createElement(hasBody?'summary':'div');
        const rawTitle = String(comment.title || ''), prefixed = /^\[[Pp](\d)\]\s*/.exec(rawTitle);
        // 优先级一律放进徽标：标题自带 [P1] 时以标题为准（与 Codex 一致），
        // 否则取属性里的 0–3（可写成 P2）；标题不再重复这个前缀。
        const level = prefixed ? prefixed[1] : String(comment.priority ?? '').trim().replace(/^[Pp]/, '');
        const priority = /^\d$/.test(level) && Number(level) <= 3 ? 'P' + level : '';
        if (priority) {
          const badge = document.createElement('span');
          badge.className = 'code-comment-priority';
          badge.textContent = priority;
          head.append(badge);
        }
        const title = document.createElement('strong');
        title.textContent = (prefixed ? rawTitle.slice(prefixed[0].length) : rawTitle).trim() || t('评论');
        head.append(title);
        if (comment.file) {
          const location = document.createElement('span');
          location.className = 'code-comment-location';
          const short = String(comment.file).split('/').filter(Boolean).slice(-2).join('/');
          location.textContent = short + (comment.start ? ':' + comment.start + (comment.end && comment.end !== comment.start ? '-' + comment.end : '') : '');
          location.title = comment.file;
          head.append(location);
        }
        item.append(head);
        if (hasBody) {
          const text = document.createElement('div');
          text.className = 'code-comment-body';
          appendTokens(markdown.parse(commentBody, {}), text);
          item.append(text);
        }
        details.append(item);
      }
      return details;
    }
    // 可视化指令指向的文件。同一个文件可能已被内容引用按绝对路径登记，而指令里
    // 写的是相对文件名，这时按文件名在可视化目录的条目里再找一次。
    function visualizationTarget(path) {
      const direct = target(markdown.normalizeLink(path));
      if (direct) return direct;
      const name = String(path).split(/[\\/]/).filter(Boolean).pop();
      const file = name && files.find(file => /[/\\]visualizations[/\\]/.test(String(file.reference)) && file.name === name);
      return file ? {url:fileUrl(file), file} : null;
    }
    const unavailable = () => {
      const paragraph = document.createElement('p');
      paragraph.className = 'muted visualization-unavailable';
      paragraph.textContent = t('可视化文件不可用');
      return paragraph;
    };
    // Git 回执：Codex 桌面端拿它同步仓库面板，正文里并不显示；手机上看不到仓库
    // 面板，折成一行只读的操作记录，带网址的 PR 可以打开。
    function gitReceiptsCard(actions) {
      const box = document.createElement('div');
      box.className = 'git-receipts';
      for (const action of actions) {
        const openable = action.kind === 'pr' && action.url;
        const node = document.createElement(openable ? 'a' : 'span');
        node.className = 'git-receipt';
        node.title = action.cwd;
        node.append(t(action.kind === 'pr' && action.draft ? '已创建草稿 PR' : GIT_LABELS[action.kind]));
        if (action.branch) {
          node.append(' ');
          const code = document.createElement('code');
          code.textContent = action.branch;
          node.append(code);
        }
        if (openable) { node.href = action.url; node.target = '_blank'; node.rel = 'noopener noreferrer'; }
        box.append(node);
      }
      return box;
    }
    // 浏览器操作记录：cua_repl 的收尾标记折成一行，标题是模型写的结果（可能是
    // “没找到会话”“已停止”），所以前缀只说“浏览器操作”，不写完成或成功。
    function browserNoticesCard(titles) {
      const box = document.createElement('div');
      box.className = 'browser-notices';
      for (const title of titles) {
        const node = document.createElement('span');
        node.className = 'browser-notice';
        node.textContent = title ? t('浏览器操作') + ' · ' + title : t('浏览器操作');
        box.append(node);
      }
      return box;
    }
    function memoryCitationCard({entries,rollouts}) {
      const card=document.createElement('details'),summary=document.createElement('summary');
      card.className='memory-citations';
      summary.textContent=t('记忆引用')+' · '+entries.length;
      const list=document.createElement('ul');
      for(const {location,note} of entries){
        const item=document.createElement('li'),source=document.createElement('code');
        source.textContent=location;item.append(source);
        if(note){const description=document.createElement('span');description.textContent=note;item.append(description);}
        list.append(item);
      }
      card.append(summary,list);
      if(rollouts.length){
        const ids=document.createElement('div');ids.className='memory-rollouts';ids.append(t('历史会话 ID'));
        for(const id of rollouts){const code=document.createElement('code');code.textContent=id;ids.append(code);}
        card.append(ids);
      }
      return card;
    }
    // 行内指令的展示：文件引用 → 文件名标签（带 :行[-行] 定位后缀时一并显示），
    // 网址引用 → 网址本身；后续操作 → 把提示词填进输入框的按钮。
    function appendDirective(directive, parent) {
      const attrs = directive.attrs;
      if (directive.name === 'codex-followup') {
        const children = () => markdown.parseInline(directive.label.trim(), {});
        const prompt = String(attrs.prompt ?? '').trim();
        // 没有输入框可填（团队结果、审批卡）或缺提示词时，和 Codex 终端一样只留标签。
        if (!options.followup || !prompt) return appendTokens(children(), parent, true);
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'followup';
        button.onclick = () => options.followup(prompt);
        parent.append(button);
        return appendTokens(children(), button, true);
      }
      const path = String(attrs.path), remote = /^https?:\/\/\S+$/i.test(path), thread = threadLink(path);
      const location = remote || thread ? '' : LOCATION_SUFFIX.exec(path)?.[0] || '';
      const leaf = (location ? path.slice(0, path.length - location.length) : path).split(/[\\/]/).filter(Boolean).pop() || path;
      const destination = remote || thread ? null : target(markdown.normalizeLink(path));
      // 可访问的文件给下载链接，其余只显示文件名（完整路径放 title）；网址与
      // 会话链接可打开，会话链接在网关内跳转。
      const external = destination?.file ? destination.url : remote ? path : '';
      const element = external ? link(external, path) : thread && options.threadUrl ? document.createElement('a') : document.createElement('span');
      element.className = 'file-citation' + (remote ? ' file-citation-url' : '');
      element.textContent = remote || thread ? path : leaf + location;
      if (destination?.file) element.download = destination.file.name || '';
      else if (thread) { if (options.threadUrl) element.href = options.threadUrl(thread); }
      else if (!remote) element.title = path;
      parent.append(element);
    }
    // 可视化预览卡。「预览 文件名」是 <details> 的标题行，只负责展开/收起沙箱
    // iframe（展开时才加载 src）；「下载」放在 details 之外、绝对定位在标题行右侧，
    // 折叠时也可见，点击只下载，不会连带展开。同一张卡上两个点击区互不重叠。
    function htmlPreview(file, url) {
      const name = file.name || file.reference;
      const card = document.createElement('div');
      card.className = 'artifact-preview';
      const download = link(url, null);
      download.className = 'artifact-download';
      download.textContent = t('下载');
      download.download = name;
      const details = document.createElement('details');
      const summary = document.createElement('summary');
      summary.textContent = t('预览') + ' ' + name;
      const frame = document.createElement('iframe');
      frame.className = 'artifact-frame';
      frame.title = name;
      frame.setAttribute('sandbox', 'allow-scripts');
      frame.setAttribute('loading', 'lazy');
      frame.setAttribute('referrerpolicy', 'no-referrer');
      details.ontoggle = () => { if (details.open && !frame.src) frame.src = url; };
      details.append(summary, frame);
      card.append(download, details);
      return card;
    }
    let codeIndex=0;
    // plain：只取文字与行内格式，不生成链接（后续操作按钮里不能再嵌链接）。
    function appendTokens(tokens, root, plain = false) {
      const parents = [root];
      for (const token of tokens) {
        if (token.hidden) continue;
        const parent = parents[parents.length - 1];
        if (token.type === 'inline') {
          appendTokens(token.children || [], parent);
        } else if (token.type.startsWith('math_')) {
          const display = token.block || token.type === 'math_inline_double';
          const formula = document.createElement(token.block ? 'div' : 'span');
          formula.className = display ? 'math-display' : 'math-inline';
          try {
            window.katex.render(token.content, formula, {
              displayMode:display, throwOnError:true, trust:false,
              maxExpand:1000, maxSize:20, strict:'ignore'
            });
          } catch {
            // Incomplete or unsupported TeX stays readable during streaming.
            const source = document.createElement('code');
            source.textContent = token.content;
            formula.append(source);
          }
          if (token.type.endsWith('_eqno')) {
            const number = document.createElement('span');
            number.className = 'math-number';
            number.textContent = '(' + token.info + ')';
            formula.append(number);
          }
          parent.append(formula);
        } else if (token.type === 'text') {
          parent.append(document.createTextNode(token.content));
        } else if (token.type === 'assistant_directive') {
          appendDirective(token.meta, parent);
        } else if (token.type === 'file_citation') {
          // 会话可访问的文件给下载链接，其余只显示文件名，完整路径放 title。
          const path = String(token.meta.path);
          const destination = target(markdown.normalizeLink(path));
          const element = destination?.file ? link(destination.url, path) : document.createElement('span');
          if (destination?.file) element.download = destination.file.name || '';
          else element.title = path;
          element.className = 'file-citation';
          element.textContent = path.split(/[\\/]/).filter(Boolean).pop() || path;
          parent.append(element);
        } else if (token.type === 'softbreak' || token.type === 'hardbreak') {
          parent.append(document.createElement('br'));
        } else if (token.type === 'code_inline' || token.type === 'code_block' || token.type === 'fence') {
          const code = document.createElement('code');
          code.textContent = token.content;
          if (token.type === 'code_inline') parent.append(code);
          else {
            const pre = document.createElement('pre');
            pre.append(code);
            const wrapper=document.createElement('div');wrapper.className='code-block';
            const button=document.createElement('button');button.className='plain code-copy';button.type='button';button.textContent=typeof BridgeI18n==='undefined'?'复制代码':BridgeI18n.t('复制代码');
            const index=codeIndex++;
            button.onclick=()=>window.BridgeClipboard?.copy(async()=>{
              if(!options.fullText)return token.content;
              const complete=await options.fullText();
              // 与渲染同一切片计数：信封卡片不占代码块序号。
              const blocks=segments(complete).filter(part=>part.type==='text').flatMap(part=>markdown.parse(part.text,{})).filter(t=>t.type==='fence'||t.type==='code_block');
              if(!blocks[index])throw Error('读取完整正文失败，请重试');
              return blocks[index].content;
            },button);
            wrapper.append(button,pre);parent.append(wrapper);
          }
        } else if (token.type === 'image') {
          const destination = target(token.attrGet('src') || '');
          const label = token.content || destination?.file?.name || '图片';
          if (destination?.file?.image) {
            // The lightbox opens the image in place; the anchor keeps the
            // full-size new-tab entry for long-press / modifier clicks.
            const imageUrl = BridgeConnection.url(destination.url);
            const anchor = link(imageUrl, token.attrGet('title'));
            anchor.dataset.imagePreview = imageUrl;
            anchor.dataset.imageName = label;
            const image = document.createElement('img');
            image.className = 'artifact-image';
            image.src = imageUrl;
            image.alt = label;
            image.loading = 'lazy';
            anchor.append(image);
            parent.append(anchor);
          } else if (destination) {
            // Remote images remain links instead of making background requests.
            const anchor = link(destination.url, token.attrGet('title'));
            // 本地 HTML 与其他文件引用一样下载：页面依赖同目录的样式和脚本，
            // 单个文件取到时无法完整呈现，不做页内预览。
            if (htmlArtifact(destination.file)) anchor.download = destination.file.name || '';
            anchor.textContent = label;
            parent.append(anchor);
          } else parent.append(document.createTextNode(label));
        } else if (token.nesting === -1) {
          parents.pop();
        } else {
          let element;
          if (token.type === 'link_open') {
            const reference = token.attrGet('href') || '', thread = plain ? '' : threadLink(reference);
            const destination = plain || thread ? null : target(reference);
            // 会话链接在网关内打开对应聊天，不交给系统的 codex:// 协议处理器。
            if (thread) {
              if (!options.threadUrl) { element = document.createElement('span'); element.title = reference; }
              else { element = document.createElement('a'); element.href = options.threadUrl(thread); }
            } else {
              // 本地文件（含 .html/.htm）一律按下载链接展示，不做页内预览。
              element = destination ? link(destination.url, token.attrGet('title')) : document.createElement('span');
              if (destination?.file) element.download = destination.file.name || '';
            }
          } else if (tags.has(token.tag)) {
            element = document.createElement(token.tag);
            if (token.tag === 'ol' && token.attrGet('start')) element.start = Number(token.attrGet('start'));
            const alignment = /^text-align:(left|center|right)$/.exec(token.attrGet('style') || '');
            if (alignment) element.className = 'align-' + alignment[1];
          } else continue;
          if (token.tag === 'table') {
            const scroll = document.createElement('div');
            scroll.className = 'markdown-table';
            scroll.tabIndex = 0;
            scroll.setAttribute('role', 'region');
            scroll.setAttribute('aria-label', '表格，可横向滚动');
            scroll.append(element);
            parent.append(scroll);
          } else parent.append(element);
          if (token.nesting === 1) parents.push(element);
        }
      }
    }
    // 协议卡片不占 Markdown 代码块序号，复制按钮仍按同一切片取全文代码块。
    for (const part of segments(text)) {
      if (part.type === 'actions') body.append(renderTeamActionsCard(part, t));
      else if(part.type==='visualization'){
        const destination=visualizationTarget(part.path);
        if(destination?.file&&htmlArtifact(destination.file))body.append(htmlPreview(destination.file,destination.url));
        else body.append(unavailable());
      }else if(part.type==='unavailable')body.append(unavailable());
      else if(part.type==='comments')body.append(codeCommentsCard(part.items));
      else if(part.type==='git')body.append(gitReceiptsCard(part.items));
      else if(part.type==='browser')body.append(browserNoticesCard(part.items));
      else if(part.type==='memory')body.append(memoryCitationCard(part));
      else appendTokens(markdown.parse(part.text, {}), body);
    }
    node.append(body);
  };
})();
