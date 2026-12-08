'use strict';
/* Elicitation 表单（ACP requestInput / AskUserQuestion 风格）：把 requestedSchema
   的每个字段映射成一个控件。聊天审批卡与团队成员提问卡共用，保证两处问题展示
   与回答报文（{action:'accept',content:{字段:值}}）一致。
   build(schema,{t,values,onChange}) 返回 {fields,collect}：fields 是 <label> 列表；
   collect() 返回 {content} 或 {missing:true}（必填项未填）。values 为初始值，
   onChange(values) 在用户修改后回调，供调用方在重渲染间保留草稿。 */
(function(){
  function node(tag,className,text){
    const element=document.createElement(tag);
    if(className)element.className=className;
    if(text!==undefined)element.textContent=text;
    return element;
  }
  function variantsOf(field){
    if(Array.isArray(field.oneOf))return field.oneOf;
    if(Array.isArray(field.enum))return field.enum.map(value=>({const:value,title:String(value)}));
    if(field.type==='array'&&Array.isArray(field.items?.anyOf))return field.items.anyOf;
    if(field.type==='array'&&Array.isArray(field.items?.enum))return field.items.enum.map(value=>({const:value,title:String(value)}));
    return null;
  }
  const optionValue=option=>String(option?.const??option);
  function build(schema,{t=text=>text,values={},onChange}={}){
    const required=new Set(schema?.required||[]),controls={},fields=[];
    for(const [key,field] of Object.entries(schema?.properties||{})){
      const spec=field||{},label=node('label','schema-field',spec.title||spec.description||key);
      if(spec.title&&spec.description)label.append(node('p','muted',spec.description));
      const variants=variantsOf(spec),initial=values[key];
      let input,read;
      if(spec.type==='array'&&variants){
        input=node('div','choice-list');const boxes=[];
        for(const option of variants){
          const value=optionValue(option),row=node('label','',option.title||value),box=node('input');
          box.type='checkbox';box.value=value;box.checked=Array.isArray(initial)&&initial.includes(value);
          row.prepend(box);input.append(row);boxes.push(box);
        }
        read=()=>boxes.filter(box=>box.checked).map(box=>box.value);
      }else if(variants){
        input=node('select');input.append(new Option(t('请选择…'),''));
        for(const option of variants)input.append(new Option(option.title||optionValue(option),optionValue(option)));
        if(initial!==undefined)input.value=String(initial);
        read=()=>input.value;
      }else{
        input=node('input');
        input.type=spec.type==='boolean'?'checkbox':['number','integer'].includes(spec.type)?'number':'text';
        if(input.type==='number')input.step=spec.type==='integer'?'1':'any';
        if(input.type==='text'&&typeof spec.pattern==='string')input.pattern=spec.pattern;
        if(input.type==='checkbox')input.checked=initial===true;else if(initial!==undefined)input.value=String(initial);
        read=()=>input.type==='checkbox'?input.checked:input.value===''?undefined:['number','integer'].includes(spec.type)?Number(input.value):input.value;
      }
      input.required=required.has(key)&&input.type!=='checkbox';
      controls[key]=read;
      if(onChange)input.addEventListener('change',()=>onChange(snapshot())),input.addEventListener('input',()=>onChange(snapshot()));
      label.append(input);fields.push(label);
    }
    function snapshot(){const result={};for(const [key,read] of Object.entries(controls))result[key]=read();return result;}
    function collect(){
      const content={};
      for(const [key,read] of Object.entries(controls)){
        const value=read();
        if(value===undefined||value===''||(Array.isArray(value)&&!value.length)){
          if(required.has(key))return{missing:true};
          continue;
        }
        content[key]=value;
      }
      return{content};
    }
    return{fields,collect};
  }
  const api={build};
  if(typeof window!=='undefined')window.BridgeSchemaForm=api;
  if(typeof module!=='undefined')module.exports=api;
})();
