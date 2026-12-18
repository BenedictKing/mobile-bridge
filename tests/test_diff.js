'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const vm = require('node:vm');

class FakeNode {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.className = '';
    this.textContent = '';
    if (tag === 'details') this.open = false;
  }
  append(...nodes) { this.children.push(...nodes); }
}

function loadDiff() {
  const context = {
    window: {},
    document: {createElement: tag => new FakeNode(tag)},
    BridgeIcons: {close: () => new FakeNode('svg')},
  };
  vm.runInNewContext(readFileSync(require.resolve('../web/diff.js'), 'utf8'), context);
  return context.window.BridgeDiff;
}

function changes(count) {
  return Array.from({length: count}, (_, index) => ({
    path: `web/file-${index + 1}.js`,
    diff: '@@ -1 +1 @@\n-old\n+new',
  }));
}

test('plan diff reuses line pairing with old and new line numbers', () => {
  const result = loadDiff().pairRows('first\nold\nlast', 'first\nnew\nlast');
  assert.equal(result.degraded, false);
  assert.deepEqual(Array.from(result.rows, row => row.kind), ['context', 'del', 'add', 'context']);
  assert.equal(result.rows[1].oldNo, 2);
  assert.equal(result.rows[2].newNo, 2);
});

test('unified rows leave unnumbered apply_patch hunks without line numbers', () => {
  const rows = loadDiff().unifiedRows('@@ def run\n-old\n+new\n keep\n@@ -10,2 +10,2 @@\n-a\n+b');
  assert.deepEqual(Array.from(rows, row => row.kind), ['hunk', 'del', 'add', 'context', 'hunk', 'del', 'add']);
  assert.equal(rows[1].oldNo, undefined);
  assert.equal(rows[2].newNo, undefined);
  assert.equal(rows[3].oldNo, undefined);
  assert.equal(rows[5].oldNo, 10);
  assert.equal(rows[6].newNo, 10);
  const stats = loadDiff().lineStats({path: 'a.py', diff: '@@ def run\n-old\n+new'});
  assert.equal(stats.add, 1);
  assert.equal(stats.del, 1);
});

test('turn diff summary starts collapsed and shows aggregate line counts', () => {
  const card = loadDiff().summaryCard(changes(5), '', () => {});
  assert.equal(card.tagName, 'DETAILS');
  assert.equal(card.open, false);
  assert.equal(card.children[0].tagName, 'SUMMARY');
  assert.equal(card.children[0].children.find(node => node.className === 'diff-stat-add').textContent, '+5');
  assert.equal(card.children[0].children.find(node => node.className === 'diff-stat-del').textContent, '−5');
  assert.equal(card.children[1].children.length, 5);
});

test('turn diff summary keeps files clickable after expansion', () => {
  let opened = null;
  const card = loadDiff().summaryCard(changes(6), '', change => { opened = change; });
  assert.equal(card.tagName, 'DETAILS');
  assert.equal(card.open, false);
  assert.equal(card.children[0].tagName, 'SUMMARY');
  assert.equal(card.children[0].children[0], '6');
  assert.equal(card.children[1].children.length, 6);
  card.open = true;
  card.children[1].children[5].onclick();
  assert.equal(opened.path, 'web/file-6.js');
});

test('truncated file counts stay explicitly incomplete', () => {
  const rows = changes(1);
  rows[0].truncated = true;
  const card = loadDiff().summaryCard(rows, '', () => {});
  assert(card.children[0].children.includes('部分统计不可用'));
  assert(!card.children[1].children[0].children.some(node => node.className === 'diff-stat-add'));
});

test('demo turn diff summary uses the same collapse threshold', () => {
  const source = readFileSync(require.resolve('../site/demo-product/web/diff.js'), 'utf8');
  const production = readFileSync(require.resolve('../web/diff.js'), 'utf8');
  const start = source.indexOf('  function summaryCard(');
  const end = source.indexOf('\n  let dialog', start);
  assert.ok(start >= 0 && end > start);
  assert.ok(production.includes(source.slice(start, end)));
});
