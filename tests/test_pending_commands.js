'use strict';
const test=require('node:test'),assert=require('node:assert/strict');
const {PendingCommands,MemoryStorage:Storage}=require('./helpers/pending_commands.js');
test('ACK loss and an active-to-idle transition preserve the complete original intent',()=>{
  const storage=new Storage(),first=new PendingCommands(storage);
  const payload={id:'old',text:'hello',mode:'queue',workMode:'default',skills:['skill'],attachments:[{id:'file'}]};
  first.prepare('pending:local|thread',payload);
  const restarted=new PendingCommands(storage);
  assert.deepEqual(restarted.prepare('pending:local|thread',{...payload,id:'new',mode:'send'}),payload);
  assert.throws(()=>restarted.prepare('pending:local|thread',{...payload,id:'other',text:'different'}),/尚未确认/);
});
test('separate message keys survive two tabs and stale ACKs do not delete another intent',()=>{
  const storage=new Storage(),one=new PendingCommands(storage),two=new PendingCommands(storage);
  one.save('pending:thread',{id:'one',text:'a'});two.save('pending:thread',{id:'two',text:'b'});
  one.remove('pending:thread','one');assert.deepEqual(two.entries('pending:thread'),[{id:'two',text:'b'}]);
});
test('legacy pending messages migrate without changing their identity',()=>{
  const storage=new Storage(),legacy=new Storage();legacy.setItem('pending:thread',JSON.stringify({id:'old',text:'a',mode:'send'}));
  const pending=new PendingCommands(storage,legacy);
  assert.equal(pending.entries('pending:thread')[0].id,'old');assert.equal(legacy.getItem('pending:thread'),null);
  assert.equal(new PendingCommands(storage).entries('pending:thread')[0].id,'old');
});
test('unwritable or damaged persistence fails before a new command is returned',()=>{
  const storage=new Storage();storage.setItem=()=>{throw Error('quota')};
  assert.throws(()=>new PendingCommands(storage).prepare('pending:thread',{id:'one',text:'a'}),/尚未提交/);
  const damaged=new Storage(),pending=new PendingCommands(damaged);damaged.setItem(pending.key('thread')+'one','broken');
  assert.throws(()=>pending.prepare('thread',{id:'two',text:'a'}),/无法读取/);
});
test('logout clears only this application pending namespace',()=>{
  const storage=new Storage(),pending=new PendingCommands(storage);storage.setItem('unrelated','keep');pending.save('thread',{id:'one'});pending.clear();assert.equal(storage.getItem('unrelated'),'keep');assert.deepEqual(pending.entries('thread'),[]);
});
test('a send kept after a network failure is due again until it is too old, without touching its identity',()=>{
  const storage=new Storage(),pending=new PendingCommands(storage),context='pending:local|thread';
  const payload={id:'one',text:'hello',mode:'send'};pending.prepare(context,payload);
  assert.deepEqual(pending.due(context,Date.now(),60000),{due:[],expired:0},'an unmarked record is never sent on its own');
  assert.ok(pending.mark(context,'one',{auto:true}));
  assert.deepEqual(pending.due(context,Date.now(),60000),{due:[payload],expired:0});
  assert.deepEqual(pending.prepare(context,{...payload,id:'retyped'}),payload,'the flag stays out of the signature');
  const created=pending.records(context)[0].createdAt;
  assert.deepEqual(pending.due(context,created+60001,60000),{due:[],expired:1});
  assert.deepEqual(pending.due(context,created+60002,60000),{due:[],expired:0},'it expires once');
  const record=pending.records(context)[0];
  assert.equal(record.auto,false);assert.equal(record.expired,true);assert.deepEqual(record.payload,payload,'an expired send stays for the person to check');
});
test('only a request that never got an answer counts as a network failure',()=>{
  const failure=PendingCommands.networkFailure;
  assert.ok(failure(new TypeError('Failed to fetch')));
  assert.ok(!failure(Object.assign(Error('局域网连接中断，请重试'),{retryable:true})),'a write cut off on the LAN link is not replayed on another link');
  assert.ok(failure(Object.assign(Error('Bad Gateway'),{status:502})));
  assert.ok(!failure(Object.assign(Error('busy'),{status:409})),'a gateway answer is final');
  assert.ok(!failure(Error('消息可能已送达，请检查聊天记录。')),'an unknown outcome is never resent on its own');
  assert.ok(!failure(Object.assign(new TypeError('aborted'),{name:'AbortError'})));
});
