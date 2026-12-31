import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { test } from 'node:test';
import { faults } from '../check.mjs';

const page = '<!doctype html><link rel="stylesheet" href="/assets/a.css"><script type="module" crossorigin src="/assets/a.js"></script><div id="app"></div>';

function bundle(files) {
  const dir = mkdtempSync(join(tmpdir(), 'bundle-'));
  for (const [name, text] of Object.entries({ 'index.html': page, ...files })) {
    if (text === null) continue;
    mkdirSync(dirname(join(dir, name)), { recursive: true });
    writeFileSync(join(dir, name), text);
  }
  return dir;
}

test('a bundle of its own files passes', () => {
  assert.deepEqual(faults(bundle({ 'assets/a.js': 'evaluate(1);import("./b.js")', 'assets/a.css': 'a{background:url(/assets/x.png)}b{src:url("./f.woff2")}', 'icon.svg': '<svg><path d="M0 0"/></svg>' })), []);
});

for (const [what, files, says] of [
  ['no first page', { 'index.html': null, 'a.txt': '' }, /no first page/],
  ['an inline script', { 'index.html': '<script>run()</script>' }, /not a file of the bundle/],
  ['a script from elsewhere', { 'index.html': '<script src="https://x.example/a.js"></script>' }, /not a file of the bundle/],
  ['a script by another host\'s short address', { 'index.html': '<script src="//x.example/a.js"></script>' }, /not a file of the bundle/],
  ['an inline style', { 'index.html': `${page}<style>a{}</style>` }, /inline <style>/],
  ['a style attribute', { 'index.html': `${page}<p style="color:red">` }, /style attribute/],
  ['a handler', { 'index.html': `${page}<p onclick="x()">` }, /event handler/],
  ['a link elsewhere', { 'index.html': `${page}<link href="https://fonts.example/a.css">` }, /not of this host/],
  ['a script that is not there', { 'assets/a.css': '' }, /not in the bundle: \/assets\/a\.js/],
  ['a style that is not there', { 'assets/a.js': '' }, /not in the bundle: \/assets\/a\.css/],
  ['a first page that starts nothing', { 'index.html': '<!doctype html><div id="app"></div>' }, /starts no script/],
  ['a script in a picture', { 'i.svg': '<svg><script href="/a.js"></script></svg>' }, /not a file of the bundle/],
  ['eval', { 'assets/a.js': 'eval("1")' }, /made from text/],
  ['new Function', { 'assets/a.js': 'new Function("return 1")' }, /made from text/],
  ['a module from elsewhere', { 'assets/a.js': 'import("https://x.example/m.js")' }, /module from elsewhere/],
  ['a worker', { 'assets/a.js': 'new Worker("/w.js")' }, /a worker/],
  ['an @import', { 'assets/a.css': '@import "/b.css";' }, /@import/],
  ['a font in the style', { 'assets/a.css': 'a{src:url(data:font/woff2;base64,AA)}' }, /not of this host/],
  ['a type not served', { 'assets/a.js.map': '{}' }, /not served/],
  ['a hidden name', { '.vite/manifest.txt': '' }, /hidden name/],
  ['too much', { 'assets/a.js': 'x'.repeat(601 * 1024) }, /more than/],
]) test(`refused: ${what}`, () => {
  const found = faults(bundle(files));
  assert.ok(found.some((f) => says.test(f)), `${what}: ${JSON.stringify(found)}`);
});
