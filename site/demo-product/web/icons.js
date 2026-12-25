'use strict';
// 共享几何图标。字体字形的墨迹中心随平台字体度量漂移（SF/PingFang 上
// “×”普遍比按钮几何中心低 1~2px 且墨迹偏小），SVG 图标不受字体影响，
// 由按钮的网格居中精确对齐。viewBox 统一 24，默认渲染 18px、1.8 描边，
// 与页头网关图标（20px/1.6）的落墨粗细一致。
const BridgeIcons={
  icon(path,width=18,strokeWidth=1.8){
    const svg=document.createElementNS('http://www.w3.org/2000/svg','svg');
    svg.setAttribute('viewBox','0 0 24 24');
    svg.setAttribute('width',String(width));svg.setAttribute('height',String(width));
    svg.setAttribute('fill','none');svg.setAttribute('stroke','currentColor');
    svg.setAttribute('stroke-width',String(strokeWidth));svg.setAttribute('stroke-linecap','round');
    svg.setAttribute('aria-hidden','true');
    const line=document.createElementNS('http://www.w3.org/2000/svg','path');
    line.setAttribute('d',path);svg.append(line);
    return svg;
  },
  close(){return this.icon('M6 6l12 12M18 6 6 18');},
  plus(){return this.icon('M12 5v14M5 12h14');},
  // 说明标识：圆圈里的 i，用在带提示的控件上。
  info(width=15){return this.icon('M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM12 11v5M12 7.7v.01',width);},
  // 待跟进旗标；已标记时由样式填充旗面。
  flag(){const svg=this.icon('M6 21V4.5h11.5l-2.4 4 2.4 4H6');svg.setAttribute('stroke-linejoin','round');return svg;},
  // 思考摘要的标识：左右脑轮廓加中缝（Lucide brain 线稿，ISC 许可）。
  brain(width=16,state='static'){
    const svg=this.icon('M12 5a3 3 0 1 0-5.997.125 4 4 0 0 0-2.526 5.77 4 4 0 0 0 .556 6.588A4 4 0 1 0 12 18ZM12 5a3 3 0 1 1 5.997.125 4 4 0 0 1 2.526 5.77 4 4 0 0 1-.556 6.588A4 4 0 1 1 12 18ZM15 13a4.5 4.5 0 0 1-3-4 4.5 4.5 0 0 1-3 4M17.599 6.5a3 3 0 0 0 .399-1.375M6.003 5.125A3 3 0 0 0 6.401 6.5M3.477 10.896a4 4 0 0 1 .585-.396M19.938 10.5a4 4 0 0 1 .585.396M6 18a4 4 0 0 1-1.967-.516M19.967 17.484A4 4 0 0 1 18 18',width,1.8);
    svg.setAttribute('stroke-linejoin','round');svg.classList.add('reasoning-icon');
    svg.setAttribute('data-reasoning-state',state===true?'expanded':state===false?'collapsed':'static');
    if(typeof state==='boolean'){
      const badge=document.createElementNS('http://www.w3.org/2000/svg','circle');
      badge.setAttribute('cx','18');badge.setAttribute('cy','18');badge.setAttribute('r','5');badge.setAttribute('fill','var(--surface)');badge.setAttribute('stroke','none');
      const mark=document.createElementNS('http://www.w3.org/2000/svg','path');
      mark.setAttribute('d',state?'M15 18h6':'M15 18h6M18 15v6');mark.setAttribute('stroke-width','2');mark.classList.add('reasoning-state-mark');
      svg.append(badge,mark);
    }
    return svg;
  }
};
if(typeof module!=='undefined')module.exports=BridgeIcons;
