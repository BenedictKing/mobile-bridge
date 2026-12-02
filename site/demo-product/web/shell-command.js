'use strict';
// The envelope is both the model prompt and the native transcript record. The
// UI recognizes it at render time; no parallel shell-history store is needed.
const SHELL_PROMPT='以下是用户通过 ! 直接执行的终端命令及结果。请理解命令和结果并简要回应；命令已经执行，不要再次执行。';
const SHELL_OPEN='<mobile-bridge-shell>';
const SHELL_CLOSE='</mobile-bridge-shell>';
const shellEscape=value=>String(value??'').replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
const shellUnescape=value=>String(value||'').replace(/&lt;/g,'<').replace(/&gt;/g,'>').replace(/&amp;/g,'&');
const shellTag=(name,value)=>'<'+name+'>'+shellEscape(value)+'</'+name+'>';
function formatShellCommand(result){
  const lines=['! '+String(result.command??''),SHELL_PROMPT,SHELL_OPEN,shellTag('command',result.command),shellTag('cwd',result.cwd),shellTag('exit-code',result.exitCode),shellTag('stdout',result.stdout),shellTag('stderr',result.stderr)];
  if(result.stdoutTruncated)lines.push(shellTag('stdout-truncated','true'));
  if(result.stderrTruncated)lines.push(shellTag('stderr-truncated','true'));
  lines.push(SHELL_CLOSE);
  return lines.join('\n');
}
function shellTagValue(source,name,partial=false){
  const open='<'+name+'>',start=source.indexOf(open);if(start<0)return null;
  const body=source.slice(start+open.length),end=body.indexOf('</'+name+'>');
  if(end<0)return partial?shellUnescape(body):null;
  return shellUnescape(body.slice(0,end));
}
function parseShellCommand(text){
  const source=String(text||''),marker='\n'+SHELL_PROMPT+'\n'+SHELL_OPEN+'\n',markerAt=source.lastIndexOf(marker);
  if(!source.startsWith('! ')||markerAt<2)return null;
  const envelope=source.slice(markerAt+1),command=shellTagValue(envelope,'command'),cwd=shellTagValue(envelope,'cwd'),rawExit=shellTagValue(envelope,'exit-code');
  if(command===null||source.slice(2,markerAt)!==command||cwd===null||rawExit===null||!/^-?\d+$/.test(rawExit))return null;
  return {command,cwd,exitCode:Number(rawExit),stdout:shellTagValue(envelope,'stdout',true)||'',stderr:shellTagValue(envelope,'stderr',true)||'',stdoutTruncated:shellTagValue(envelope,'stdout-truncated')==='true',stderrTruncated:shellTagValue(envelope,'stderr-truncated')==='true',complete:envelope.includes(SHELL_CLOSE)};
}
function shellCommandDisplay(result){
  let text='! '+result.command;
  if(result.stdout)text+='\n'+result.stdout;
  if(result.stderr)text+='\n[stderr]\n'+result.stderr;
  if(!result.stdout&&!result.stderr)text+='\n[no output]';
  if(result.stdoutTruncated||result.stderrTruncated)text+='\n[output truncated]';
  return text;
}
const BridgeShellCommand={format:formatShellCommand,parse:parseShellCommand,display:shellCommandDisplay};
if(typeof window!=='undefined')window.BridgeShellCommand=BridgeShellCommand;
if(typeof module!=='undefined')module.exports=BridgeShellCommand;
