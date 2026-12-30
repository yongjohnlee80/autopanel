import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Router } from '../src/lib/router.js';

function browser(path) {
  const win = new EventTarget();
  const past = [path];
  win.location = { origin: 'https://app.example.com', get pathname() { return past.at(-1); } };
  win.history = { pushState: (a, b, p) => past.push(p), replaceState: (a, b, p) => past.splice(-1, 1, p) };
  win.back = () => { past.pop(); win.dispatchEvent(new Event('popstate')); };
  win.past = past;
  return win;
}
const link = (href, more = {}, attrs = {}) => {
  const e = { button: 0, defaultPrevented: false, stopped: false, preventDefault() { this.stopped = true; }, ...more };
  e.currentTarget = { target: attrs.target ?? '', hasAttribute: (n) => n in attrs, getAttribute: () => href };
  return e;
};

test('the page goes to its own addresses, and hears back and forward', () => {
  const win = browser('/drive');
  const r = new Router(win);
  const heard = [];
  r.onChange((p) => heard.push(p));
  r.go('/drive/folder/7');
  r.go('/drive/folder/7'); // where it is already
  r.go('/drive/trash', { replace: true });
  win.back();
  assert.deepEqual(heard, ['/drive/folder/7', '/drive/trash', '/drive']);
  assert.equal(r.path, '/drive');
});

test('an address that is not the page\'s own is never gone to', () => {
  const win = browser('/');
  const r = new Router(win);
  for (const bad of ['//evil.example.net', '/\\evil.example.net', 'https://evil.example.net/', 'javascript:alert(1)', 'drive', '/v1/session', '', null, undefined]) {
    assert.throws(() => r.go(bad), TypeError, String(bad));
    const e = link(bad);
    r.click(e);
    assert.equal(e.stopped, false, String(bad));
  }
  assert.deepEqual(win.past, ['/']);
});

test('a click with a key, another button, a target or a download is the browser\'s', () => {
  const win = browser('/');
  const r = new Router(win);
  for (const e of [link('/a', { ctrlKey: true }), link('/a', { metaKey: true }), link('/a', { shiftKey: true }), link('/a', { altKey: true }), link('/a', { button: 1 }),
    link('/a', { defaultPrevented: true }), link('/a', {}, { target: '_blank' }), link('/a', {}, { download: '' })]) {
    r.click(e);
    assert.equal(e.stopped, false);
  }
  assert.equal(r.path, '/');
  const plain = link('/a');
  r.click(plain);
  assert.equal(plain.stopped, true);
  assert.equal(r.path, '/a');
});
