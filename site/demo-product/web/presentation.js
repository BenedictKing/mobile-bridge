'use strict';
// Appearance is local to this browser; no desktop or account settings are changed.
const ChatAppearance=(()=>{
  // Graphite is the brand default. Settings saved before palette 2 still carry the old
  // default '#38450f' and are migrated once; olive picked afterwards is kept as a preset.
  const defaults={palette:2,theme:'system',accent:'#1f2023',fontSize:16,codeSize:13,density:'standard',enterMode:'newline',defaultCompact:'main',showReasoning:true,showProcess:true,showAccounts:true};
  const legacyAccent='#38450f';
  const compactLevels=['bare','full','main','latest','gateway','gateway-full','gateway-latest'];
  function normalize(value={}){
    if(!value||typeof value!=='object')value={};
    const accent=/^#[0-9a-f]{6}$/i.test(value.accent)?value.accent.toLowerCase():defaults.accent;
    return {palette:2,theme:['system','light','dark'].includes(value.theme)?value.theme:defaults.theme,
      accent:value.palette!==2&&accent===legacyAccent?defaults.accent:accent,
      fontSize:Number.isInteger(value.fontSize)&&value.fontSize>=14&&value.fontSize<=20?value.fontSize:defaults.fontSize,
      codeSize:Number.isInteger(value.codeSize)&&value.codeSize>=11&&value.codeSize<=17?value.codeSize:defaults.codeSize,
      density:['compact','standard','relaxed'].includes(value.density)?value.density:defaults.density,
      enterMode:['newline','send'].includes(value.enterMode)?value.enterMode:defaults.enterMode,
      defaultCompact:compactLevels.includes(value.defaultCompact)?value.defaultCompact:defaults.defaultCompact,
      showReasoning:typeof value.showReasoning==='boolean'?value.showReasoning:defaults.showReasoning,
      showProcess:typeof value.showProcess==='boolean'?value.showProcess:defaults.showProcess,
      showAccounts:typeof value.showAccounts==='boolean'?value.showAccounts:defaults.showAccounts};
  }
  function luminance(hex){
    const rgb=hex.match(/[0-9a-f]{2}/gi).map(v=>parseInt(v,16)/255).map(v=>v<=.04045?v/12.92:((v+.055)/1.055)**2.4);
    return rgb[0]*.2126+rgb[1]*.7152+rgb[2]*.0722;
  }
  function contrast(a,b){const x=luminance(a),y=luminance(b);return (Math.max(x,y)+.05)/(Math.min(x,y)+.05);}
  // text: accent tuned to 4.5:1 on the page. fill: buttons/swatches keep the chosen accent,
  // except dark accents on the dark page, which would vanish, so they use the tuned tone.
  function colors(accent,dark){
    const background=dark?'#16171a':'#fdfcfa';
    let text=accent;
    const rgb=accent.match(/[0-9a-f]{2}/gi).map(v=>parseInt(v,16));
    for(let step=1;contrast(text,background)<4.5&&step<=20;step++){
      text='#'+rgb.map(v=>Math.round(v+((dark?255:0)-v)*step/20).toString(16).padStart(2,'0')).join('');
    }
    const fill=dark&&contrast(accent,background)<3?text:accent;
    return {text,fill,ink:contrast(fill,'#ffffff')>=contrast(fill,'#000000')?'#ffffff':'#000000'};
  }
  return {defaults,normalize,colors};
})();
if(typeof module!=='undefined')module.exports=ChatAppearance;

if(typeof document!=='undefined')(()=>{
  const get=id=>document.getElementById(id),root=document.documentElement;
  const key='bridge-appearance',system=window.matchMedia('(prefers-color-scheme: dark)');
  let saved;try{saved=JSON.parse(localStorage.getItem(key));}catch{}
  let settings=ChatAppearance.normalize(saved),collapsed=false;
  const composer=get('composer'),body=get('composer-body'),toggle=get('composer-toggle'),expander=get('composer-expand'),message=get('message');
  const options=get('composer-options'),optionsButton=get('composer-options-button'),compactMedia=window.matchMedia('(max-width:720px)');
  function setOptionsOpen(value){
    const open=!!value&&compactMedia.matches;options.classList.toggle('is-open',open);
    optionsButton.setAttribute('aria-expanded',String(open));
  }
  optionsButton.onclick=()=>setOptionsOpen(!options.classList.contains('is-open'));
  for(const id of ['model-button','skills-button','permission-button'])get(id).addEventListener('click',()=>setOptionsOpen(false));
  document.querySelectorAll('#work-mode-menu [data-work-mode]').forEach(item=>item.addEventListener('click',()=>setOptionsOpen(false)));
  document.addEventListener('click',event=>{if(options.classList.contains('is-open')&&!options.contains(event.target)&&!optionsButton.contains(event.target))setOptionsOpen(false);});
  document.addEventListener('keydown',event=>{if(event.key==='Escape'&&options.classList.contains('is-open')){setOptionsOpen(false);optionsButton.focus();}});
  compactMedia.addEventListener('change',()=>setOptionsOpen(false));
  function preserveReading(change){
    const timeline=typeof chatTimeline==='undefined'?null:chatTimeline;
    const anchor=timeline?.capture(),bottom=timeline?.following;
    change();
    requestAnimationFrame(()=>{if(timeline&&timeline===chatTimeline)timeline.restore(anchor,bottom);});
  }
  function save(){try{localStorage.setItem(key,JSON.stringify(settings));}catch{}}
  function apply(){
    const dark=settings.theme==='dark'||settings.theme==='system'&&system.matches;
    const colors=ChatAppearance.colors(settings.accent,dark),brand=settings.accent===ChatAppearance.defaults.accent;
    root.dataset.theme=dark?'dark':'light';root.dataset.density=settings.density;
    root.dataset.showAccounts=String(settings.showAccounts);
    root.dataset.enterMode=settings.enterMode;
    get('appearance-accounts').checked=settings.showAccounts;
    root.dataset.showReasoning=String(settings.showReasoning);root.dataset.showProcess=String(settings.showProcess);
    if(typeof chatTimeline!=='undefined')chatTimeline?.setVisibility(settings);
    // The brand accent is defined per theme in presentation.css (graphite / ivory).
    if(brand)for(const name of ['--accent','--accent-ink','--green','--soft'])root.style.removeProperty(name);
    else{
      root.style.setProperty('--accent',colors.fill);
      root.style.setProperty('--accent-ink',colors.ink);
      root.style.setProperty('--green',colors.text);
      root.style.setProperty('--soft',colors.fill+(dark?'24':'12'));
    }
    root.style.setProperty('--message-size',settings.fontSize+'px');
    root.style.setProperty('--code-size',settings.codeSize+'px');
    document.querySelector('meta[name="theme-color"]').content=dark?'#0e0f11':'#f2f0eb';
    try{window.MobileBridgeNative?.setTheme(dark);}catch{}
    for(const [id,value] of Object.entries({theme:settings.theme,accent:settings.accent,font:settings.fontSize,code:settings.codeSize,density:settings.density}))get('appearance-'+id).value=value;
    get('appearance-font-value').textContent=settings.fontSize+' px';get('appearance-code-value').textContent=settings.codeSize+' px';
    get('appearance-reasoning').checked=settings.showReasoning;get('appearance-process').checked=settings.showProcess;
    get('appearance-enter-mode').value=settings.enterMode;updateSendHint();
    if(get('appearance-compact'))get('appearance-compact').value=settings.defaultCompact;
    document.querySelectorAll('[data-accent]').forEach(button=>button.setAttribute('aria-pressed',String(button.dataset.accent===settings.accent.toLowerCase())));
  }
  function change(values){preserveReading(()=>{settings=ChatAppearance.normalize({...settings,...values});apply();save();});}
  function relabel(){
    const text=BridgeI18n.t(collapsed?'展开输入区':'收起输入区');
    toggle.setAttribute('aria-label',text);toggle.title=text;
    toggle.setAttribute('aria-expanded',String(!collapsed));
    get('composer-toggle-label').textContent=text;
  }
  function updateSendHint(){
    const hint=get('send-shortcut');if(!hint)return;
    hint.textContent=settings.enterMode==='send'?'↵':'⇧↵';
    const label=settings.enterMode==='send'?'Enter 发送':'Shift+Enter 发送';
    hint.setAttribute('data-i18n-title',label);hint.title=BridgeI18n.t(label);
  }
  function resizeMessage(){
    if(body.hidden)return;
    preserveReading(()=>{message.style.height='auto';message.style.height=Math.min(160,Math.max(48,message.scrollHeight))+'px';});
  }
  function setCollapsed(value){
    preserveReading(()=>{
      const restoreFocus=value&&body.contains(document.activeElement);
      collapsed=value;body.hidden=value;expander.hidden=!value;composer.classList.toggle('is-collapsed',value);relabel();
      setOptionsOpen(false);if(restoreFocus)expander.focus();
    });
    if(!value)resizeMessage();
  }
  toggle.onclick=()=>setCollapsed(!collapsed);
  expander.onclick=()=>setCollapsed(false);
  message.addEventListener('input',resizeMessage);
  const viewport=window.visualViewport;
  function syncViewport(){
    if(!viewport)return;
    root.style.setProperty('--visual-viewport-height',viewport.height+'px');
    root.style.setProperty('--visual-viewport-offset',viewport.offsetTop+'px');
  }
  viewport?.addEventListener('resize',syncViewport);
  viewport?.addEventListener('scroll',syncViewport);
  syncViewport();
  const pageState=new MutationObserver(()=>document.body.classList.toggle('chat-detail',!get('app').hidden&&get('app').classList.contains('chat-open')));
  pageState.observe(get('app'),{attributes:true,attributeFilter:['hidden','class']});
  document.querySelectorAll('[data-open-appearance]').forEach(button=>button.onclick=()=>{get('appearance-dialog').showModal();window.loadNotificationDefaults?.();window.loadJevSettings?.();window.loadConventions?.();});
  // 团队主控会话不可删除：由 app.js 按当前会话决定是否显示删除入口。
  get('chat-details-button').onclick=()=>{get('details-title').textContent=get('chat-title').textContent;window.syncChatDetailsDelete?.();get('chat-details-dialog').showModal();};
  // This script is loaded after app.js, which binds the existing close controls.
  get('appearance-language').onchange=()=>{get('phone-language').value=get('appearance-language').value;get('phone-language').onchange();get('appearance-language').value=BridgeI18n.language();};
  get('appearance-theme').onchange=()=>change({theme:get('appearance-theme').value});
  get('appearance-accent').oninput=()=>change({accent:get('appearance-accent').value});
  get('appearance-font').oninput=()=>change({fontSize:Number(get('appearance-font').value)});
  get('appearance-code').oninput=()=>change({codeSize:Number(get('appearance-code').value)});
  get('appearance-density').onchange=()=>change({density:get('appearance-density').value});
  get('appearance-enter-mode').onchange=()=>change({enterMode:get('appearance-enter-mode').value});
  if(get('appearance-compact'))get('appearance-compact').onchange=()=>change({defaultCompact:get('appearance-compact').value});
  get('appearance-reasoning').onchange=()=>change({showReasoning:get('appearance-reasoning').checked});
  get('appearance-process').onchange=()=>change({showProcess:get('appearance-process').checked});
  document.querySelectorAll('[data-accent]').forEach(button=>button.onclick=()=>change({accent:button.dataset.accent}));
  get('appearance-accounts').onchange=()=>change({showAccounts:get('appearance-accounts').checked});
  // Android App 注入 MobileBridgeNative；网关入口因此出现在标题栏，浏览器里没有这一组。
  const nativeBridge=window.MobileBridgeNative,gatewayDialog=get('gateway-dialog');
  // 页面始终从公网地址加载，局域网直连发生在 App 的请求拦截层，只能由 App 告知当前线路；旧版 App 没有该接口时不显示这一行。
  const showRoute=route=>{
    if(!route||typeof route.mode!=='string')return;
    const label=route.mode==='lan'?BridgeI18n.t('局域网直连')+(route.host?' · '+route.host:'')
      :route.mode==='probing'?BridgeI18n.t('正在探测局域网…'):BridgeI18n.t('公网连接');
    get('gateway-route').textContent=label;get('gateway-route-row').hidden=false;
  };
  const readRoute=()=>{try{showRoute(JSON.parse(nativeBridge.connection()));}catch{}};
  for(const button of document.querySelectorAll('[data-open-gateway]'))button.onclick=()=>{
    get('gateway-note').textContent='';get('gateway-origin').textContent=location.origin;
    if(nativeBridge?.connection)readRoute();
    gatewayDialog.showModal();
  };
  window.addEventListener('mobilebridge-route',event=>showRoute(event.detail));
  if(nativeBridge){
    root.dataset.native='android';
    for(const button of document.querySelectorAll('.gateway-entry'))button.hidden=false;
    get('gateway-change').onclick=()=>{gatewayDialog.close();nativeBridge.openSettings();};
    get('gateway-reconnect').onclick=()=>{gatewayDialog.close();location.reload();};
    get('gateway-copy').onclick=async()=>{
      const note=get('gateway-note');
      try{await navigator.clipboard.writeText(location.origin);note.textContent=BridgeI18n.t('已复制网关地址');}
      catch{note.textContent=location.origin;}
    };
  }else get('gateway-change').hidden=true;
  get('appearance-reset').onclick=()=>change(ChatAppearance.defaults);
  system.addEventListener('change',()=>{if(settings.theme==='system')preserveReading(apply);});
  window.BridgePresentation={resizeMessage,relabel,openChat:()=>{setCollapsed(false);requestAnimationFrame(resizeMessage);},showError:()=>setCollapsed(false),defaultCompact:()=>settings.defaultCompact};
  apply();relabel();resizeMessage();
  document.body.classList.toggle('chat-detail',!get('app').hidden&&get('app').classList.contains('chat-open'));
})();
