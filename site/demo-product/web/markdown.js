'use strict';
(() => {
  const markdown = window.markdownit({html:false, linkify:true, breaks:true});
  // Math delimiters must be consumed before Markdown removes backslash escapes.
  markdown.use(texmath, {engine:window.katex, delimiters:['brackets','dollars']});
  const tags = new Set(['p','h1','h2','h3','h4','h5','h6','ul','ol','li','strong','em','s','blockquote','hr','br','table','thead','tbody','tr','th','td']);
  // 代码块（围栏/缩进，含引用与列表内）所占的 0 基行号：动作信封落在其中视为协议示例。
  const codeLines = source => {
    const lines = new Set();
    for (const token of markdown.parse(source, {})) {
      if ((token.type === 'fence' || token.type === 'code_block') && token.map) for (let line = token.map[0]; line < token.map[1]; line++) lines.add(line);
    }
    return lines;
  };
  // 指令属性：key="可含 \" 转义的值" 或 key=裸值。
  const directiveAttrs = source => {
    const attrs={};
    for(const match of source.matchAll(/([\w-]+)=(?:"((?:[^"\\]|\\.)*)"|([^\s}]+))/g)){
      attrs[match[1]]=match[2]!==undefined?match[2].replace(/\\(.)/g,(_,char)=>char==='n'?'\n':char):match[3];
    }
    return attrs;
  };
  // Codex 行内文件引用 :codex-file-citation{path="…" purpose="source"}：可夹在正文、
  // 括号或同一行多条之间，所以按行内规则识别，渲染成文件名标签（代码里的原样保留）。
  const citationPrefix = /^::?codex-file-citation\{/;
  markdown.inline.ruler.after('text', 'file_citation', (state, silent) => {
    if (state.src.charCodeAt(state.pos) !== 0x3A) return false;
    const head = citationPrefix.exec(state.src.slice(state.pos, state.pos + 24));
    if (!head) return false;
    let index = state.pos + head[0].length, quoted = false;
    for (; index < state.posMax; index++) {
      const char = state.src[index];
      if (char === '\n') return false;
      if (quoted && char === '\\') index++;
      else if (char === '"') quoted = !quoted;
      else if (!quoted && char === '}') break;
    }
    if (index >= state.posMax) return false;
    const attrs = directiveAttrs(state.src.slice(state.pos + head[0].length, index));
    if (!attrs.path) return false;
    if (!silent) state.push('file_citation', '', 0).meta = attrs;
    state.pos = index + 1;
    return true;
  });
  // 独占一行的协议标记（代码块内的除外）单独切成卡片：Codex 可视化
  // （\uE200visualize\uE202{json}\uE201）与 ZCode/Codex 代码评审评论
  // （::code-comment{title=… body=… file=… start=… priority=…}，相邻多条合成一张卡）。
  const lineCardSegments = text => {
    const source=String(text||''),prefix='\uE200visualize\uE202';
    if(!source.includes(prefix)&&!source.includes('::code-comment{'))return [{type:'text',text:source}];
    const excluded=codeLines(source),parts=[];
    let plain='';
    const flush=()=>{if(plain){parts.push({type:'text',text:plain});plain='';}};
    for(const [index,line] of (source.match(/[^\n]*\n|[^\n]+$/g)||[]).entries()){
      if(excluded.has(index)){plain+=line;continue;}
      const match=/^[\t ]*\uE200visualize\uE202(.*)\uE201[\t ]*\r?\n?$/.exec(line);
      if(match){
        try{
          const payload=JSON.parse(match[1]);
          if(typeof payload.path==='string'&&payload.path){flush();parts.push({type:'visualization',path:payload.path});continue;}
        }catch{}
      }
      const comment=/^[\t ]*::code-comment\{(.*)\}[\t ]*\r?\n?$/.exec(line);
      if(comment){
        const attrs=directiveAttrs(comment[1]);
        if(attrs.title||attrs.body){
          // 评论之间的空行不打断同一张卡。
          if(!plain.trim()&&parts.at(-1)?.type==='comments')plain='';
          flush();
          const last=parts.at(-1);
          if(last?.type==='comments')last.comments.push(attrs);
          else parts.push({type:'comments',comments:[attrs]});
          continue;
        }
      }
      plain+=line;
    }
    flush();
    return parts.length?parts:[{type:'text',text:source}];
  };
  // 渲染与复制共用的切片：Lead 动作信封和 Codex 可视化单独成卡片，其余正文走 Markdown。
  const segments = text => {
    const parts=typeof splitTeamActions === 'function' ? splitTeamActions(text, codeLines) : [{type:'text', text:String(text || '')}];
    return parts.flatMap(part=>part.type==='text'?lineCardSegments(part.text):[part]);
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
        const item = document.createElement('details');
        item.className = 'code-comment';
        const head = document.createElement('summary');
        const priority = /^\d+$/.test(String(comment.priority ?? '')) ? 'P' + comment.priority : '';
        if (priority) {
          const badge = document.createElement('span');
          badge.className = 'code-comment-priority';
          badge.textContent = priority;
          head.append(badge);
        }
        const title = document.createElement('strong');
        title.textContent = String(comment.title || '').replace(/^\[P\d+\]\s*/, '') || t('评论');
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
        if (comment.body) {
          const text = document.createElement('div');
          text.className = 'code-comment-body';
          appendTokens(markdown.parse(String(comment.body), {}), text);
          item.append(text);
        }
        details.append(item);
      }
      return details;
    }
    // Collapsed in-chat preview for .html/.htm artifacts: a sandboxed iframe
    // that only fetches its src when expanded, plus a keep-new-tab link.
    function htmlPreview(file, url) {
      const name = file.name || file.reference;
      const details = document.createElement('details');
      details.className = 'artifact-preview';
      const summary = document.createElement('summary');
      summary.append(t('预览') + ' ' + name + ' · ');
      const opener = link(url, null);
      opener.textContent = t('在新标签打开');
      summary.append(opener);
      const frame = document.createElement('iframe');
      frame.className = 'artifact-frame';
      frame.title = name;
      frame.setAttribute('sandbox', 'allow-scripts');
      frame.setAttribute('loading', 'lazy');
      frame.setAttribute('referrerpolicy', 'no-referrer');
      details.ontoggle = () => { if (details.open && !frame.src) frame.src = url; };
      details.append(summary, frame);
      return details;
    }
    let codeIndex=0;
    function appendTokens(tokens, root) {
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
          if (destination?.file && htmlArtifact(destination.file)) {
            parent.append(htmlPreview(destination.file, destination.url));
          } else if (destination?.file?.image) {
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
            anchor.textContent = label;
            parent.append(anchor);
          } else parent.append(document.createTextNode(label));
        } else if (token.nesting === -1) {
          const closed = parents.pop();
          // An inline link to an HTML artifact gains its preview right after
          // the anchor (the anchor is the parent's last child here).
          if (closed?.dataset?.artifactPreview && closed.parentNode) {
            closed.parentNode.append(htmlPreview(closed.previewFile, closed.previewUrl));
          }
        } else {
          let element;
          if (token.type === 'link_open') {
            const destination = target(token.attrGet('href') || '');
            if (destination?.file && htmlArtifact(destination.file)) {
              element = link(destination.url, token.attrGet('title'));
              element.dataset.artifactPreview = '1';
              element.previewFile = destination.file;
              element.previewUrl = destination.url;
            } else {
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
        const destination=target(markdown.normalizeLink(part.path));
        if(destination?.file&&htmlArtifact(destination.file))body.append(htmlPreview(destination.file,destination.url));
        else{
          const unavailable=document.createElement('p');unavailable.className='muted visualization-unavailable';
          unavailable.textContent=t('可视化文件不可用');body.append(unavailable);
        }
      }else if(part.type==='comments')body.append(codeCommentsCard(part.comments));
      else appendTokens(markdown.parse(part.text, {}), body);
    }
    node.append(body);
  };
})();
