'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const {copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} = require('node:fs');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {spawnSync} = require('node:child_process');
const {runInNewContext} = require('node:vm');

function loadOfflineWeb() {
  const window = {demoText: chinese => chinese};
  runInNewContext(readFileSync(require.resolve('../site/demo-data/web.js'), 'utf8'), {
    window, location:{href:'https://demo.example/'}, URL, Response, crypto:require('node:crypto').webcrypto,
  });
  return window;
}

test('offline Codex creation preserves its project and execution target when reopened', async () => {
  const window = loadOfflineWeb();
  const get = async path => (await window.fetch(path)).json();
  const create = async payload => {
    const response = await window.fetch('/api/sessions', {method:'POST', body:JSON.stringify(payload)});
    assert.equal(response.status, 200);
    return response.json();
  };
  const {projects, codexCLISupported} = await get('/api/projects');
  assert.equal(codexCLISupported, true);
  const created = [];
  for (const [project, execution] of [[projects[1], 'cli'], [projects[0], 'desktop'], [projects[0], undefined]]) {
    const payload = {project:project.key, title:project.name, execution};
    const result = await create(payload);
    assert.equal(result.executionTarget, execution || 'desktop');
    created.push({id:result.id, project, execution:result.executionTarget});
  }
  const cwd = '/projects/new-dir';
  const first = await create({project:cwd, cwd});
  const saved = (await get('/api/projects')).projects.find(project => project.cwd === cwd);
  assert.equal(saved?.key, first.projectKey);
  assert.equal((await create({project:saved.key})).cwd, cwd);
  assert.equal((await create({project:projects[1].cwd, cwd:projects[1].cwd})).projectKey, projects[1].key);
  const isolated = await create({project:saved.key, execution:'cli', worktree:{base:'head'}});
  assert.ok(isolated.cwd.startsWith(cwd+'/.agents/worktrees/'));
  created.push({id:isolated.id, project:saved, execution:'cli', worktree:isolated.cwd});
  const {sessions} = await get('/api/sessions');
  for (const {id, project, execution, worktree} of created) {
    const {meta} = await get('/api/sessions/' + id + '/timeline');
    for (const row of [sessions.find(s => s.id === id), meta]) {
      assert.deepEqual([row.cwd, row.projectKey, row.agent, row.executionTarget],
        [worktree || project.cwd, project.key, 'codex', execution]);
    }
  }
});

test('web notification settings save and reload the policy through the offline API', async () => {
  const window = loadOfflineWeb();
  const source = readFileSync(require.resolve('../web/app.js'), 'utf8');
  const nodes = Object.fromEntries(['app','notification-requests','notification-completions','notification-settings-error'].map(id => [id, {}]));
  const paths = [];
  const api = async (path, body) => {
    paths.push(path);
    const response = await window.fetch(path, body && {method:'POST', body:JSON.stringify(body)});
    assert.equal(response.status, 200);
    return response.json();
  };
  const save = runInNewContext(source.slice(source.indexOf('let notificationDefaultsRequest'), source.indexOf('let jevSettingsRequest')) + '\nsaveNotificationDefaults', {
    window, $:id => nodes[id], api, currentId:null, t:text => text,
  });
  const requests = nodes['notification-requests'], completion = nodes['notification-completions'];
  await window.loadNotificationDefaults();
  assert.deepEqual([requests.checked, completion.checked], [true, false]);
  requests.checked = false;
  completion.checked = true;
  assert.equal(await save(), true);
  const policy = '/api/notifications/policy/defaults';
  assert.deepEqual(paths, [policy, policy, policy]);
  assert.deepEqual([requests.checked, completion.checked], [false, true]);

  const invalid = await window.fetch(policy, {method:'POST', body:'{"requests":true,"completion":"off"}'});
  assert.equal(invalid.status, 400);
  assert.deepEqual(await (await window.fetch(policy)).json(), {requests:false, completion:true});
  assert.deepEqual(await (await window.fetch('/api/notifications/defaults')).json(), {requests:true, completion:false});
});

test('snapshot CLI preserves published files on bad input and accepts CRLF checkouts', t => {
  const root = mkdtempSync(join(tmpdir(), 'bridge-demo-'));
  t.after(() => rmSync(root, {recursive:true, force:true}));
  const script = join(root, 'scripts/build-site-demo.py');
  const source = join(root, 'web');
  const output = join(root, 'site/demo-product/web');
  mkdirSync(join(root, 'scripts'));
  mkdirSync(output, {recursive:true});
  copyFileSync(require.resolve('../scripts/build-site-demo.py'), script);
  writeFileSync(join(output, 'index.html'), 'published');
  const generate = (...args) => spawnSync('python3', [script, ...args], {cwd:root, encoding:'utf8'});
  const assertRejected = () => {
    for (const args of [[], ['--check']]) {
      const result = generate(...args);
      assert.equal(result.status, 1, result.stderr);
      assert.match(result.stderr, /Cannot read demo source/);
      assert.equal(readFileSync(join(output, 'index.html'), 'utf8'), 'published');
    }
  };
  assertRejected();
  mkdirSync(source);
  writeFileSync(join(source, 'index.html'), '<head></head>\r\n<body></body>\r\n');
  assertRejected();
  writeFileSync(join(source, 'lazy.js'), '');
  assert.equal(spawnSync('git', ['init', '-q'], {cwd:root}).status, 0);
  assert.equal(spawnSync('git', ['-c','user.name=Demo','-c','user.email=demo@example.invalid',
    '-c','commit.gpgsign=false','commit','--allow-empty','-qm','fixture'], {cwd:root}).status, 0);
  const result = generate();
  assert.equal(result.status, 0, result.stderr);
  assert.match(readFileSync(join(output, 'index.html'), 'utf8'), /<\/head>\r\n<body>/);
  assert.equal(generate('--check').status, 0);
});

test('offline mobile preview keeps its browser-only layout adapter', () => {
  const adapter = readFileSync(require.resolve('../site/demo-data/mobile-ui.js'), 'utf8');
  const demo = readFileSync(require.resolve('../site/demo.js'), 'utf8');
  const generator = readFileSync(require.resolve('../scripts/build-site-demo.py'), 'utf8');

  assert.match(adapter, /Browser-only layout shim/);
  assert.doesNotMatch(adapter, /window\.prompt\s*\(|window\.webkit|BridgeMobileChannels|BridgeChannelLink/);
  assert.ok(demo.includes("s.src='../../demo-data/mobile-ui.js'"));
  assert.ok(!generator.includes('mobile/android/assets/mobile-ui.js'));
});

test('offline product preview blocks real gateway traffic', () => {
  const isolation = readFileSync(require.resolve('../site/demo-data/isolation.js'), 'utf8');
  assert.match(isolation, /window\.fetch=async\(\)=>new Response/);
  assert.match(isolation, /window\.EventSource=class/);
  assert.match(isolation, /XMLHttpRequest\.prototype\.open=function\(\)\{throw Error/);
});

test('offline account pool keeps its accounts through panel actions and stores display names', async () => {
  const window = loadOfflineWeb();
  const post = async (path, body) => {
    const response = await window.fetch(path, {method:'POST', body:JSON.stringify(body)});
    assert.equal(response.status, 200);
    return response.json();
  };
  const read = async path => (await window.fetch(path)).json();
  // A remark renames the card title only: the provider label stays as the subtitle.
  const renamed = await post('/api/pool/workbuddy/remark', {id:'workbuddy-1', name:'  小米 14 的号 '});
  assert.equal(renamed.accounts[0].remark, '小米 14 的号');
  assert.equal(renamed.accounts[0].label, 'CodeBuddy 国内版');
  assert.equal((await read('/api/pool/workbuddy')).accounts[0].remark, '小米 14 的号');
  assert.equal((await read('/api/pool/kimi')).accounts[0].remark, '');
  // The other card actions answer with the pool instead of emptying it.
  assert.equal((await post('/api/pool/workbuddy/refresh', {})).accounts.length, 1);
  assert.equal((await post('/api/pool/zcode/settings', {autoSwitch:false})).autoSwitch, false);
  const switched = await post('/api/pool/kimi/switch', {id:'kimi-1', confirmed:true});
  assert.equal(switched.accounts[0].active, true);
  assert.equal((await post('/api/pool/minimax/remove', {id:'minimax-1', confirmed:true})).accounts.length, 0);
  assert.equal((await post('/api/pool/workbuddy/remark', {id:'workbuddy-1', name:''})).accounts[0].remark, '');
});
