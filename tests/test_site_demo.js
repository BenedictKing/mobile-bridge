'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');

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
