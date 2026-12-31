import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileAt, fileNamed, Folder, folderAt, may, where } from '../src/drive/folder.js';

const entry = (id, more) => ({ id, kind: 'file', name: `f${id}`, mine: true, write: true, ...more });
const later = () => {
  let ok, no;
  const done = new Promise((a, b) => { ok = a; no = b; });
  return { done, ok, no };
};

test('an address names one list or none', () => {
  assert.deepEqual(where('/drive'), { of: '', folder: 0 });
  assert.deepEqual(where('/drive/folder/12'), { of: '', folder: 12 });
  assert.deepEqual(where('/drive/trash'), { of: 'trash', folder: 0 });
  assert.deepEqual(where('/drive/shared'), { of: 'shared', folder: 0 });
  for (const p of ['/drive/folder/', '/drive/folder/0', '/drive/folder/01', '/drive/folder/-1', '/drive/folder/1e3', '/drive/folder/1/x', '/drive/folder/99999999999999999', '/drives', '/drive/Trash', '/']) assert.equal(where(p), null, p);
  assert.deepEqual(where(folderAt(7)), { of: '', folder: 7 });
  assert.deepEqual(where(folderAt(0)), { of: '', folder: 0 });
  assert.equal(fileAt(7), '/v1/drive/file/7');
});

test('what is offered is what the core allows', () => {
  const root = where('/drive'), inside = where('/drive/folder/3'), shared = where('/drive/shared'), trash = where('/drive/trash');
  const theirs = (write) => entry(1, { mine: false, write, owner: 'bob' });
  assert.deepEqual(may(entry(1), root), { rename: true, move: true, trash: true, share: true, versions: true });
  assert.equal(may(entry(1, { kind: 'folder' }), root).versions, false);
  assert.deepEqual(may(theirs(true), inside), { rename: true, move: true, trash: false, share: false, versions: false });
  assert.deepEqual(may(theirs(false), inside), { rename: false, move: false, trash: false, share: false, versions: false });
  assert.deepEqual(may(theirs(true), shared), { rename: false, move: false, trash: false, share: false, versions: false });
  assert.deepEqual(may(entry(1), trash), { restore: true, purge: true });
});

test('a list is read a page at a time, and again as far as it was read', async () => {
  const pages = { '': { path: [], nodes: [entry(1), entry(2)], next: 'b' }, b: { path: [], nodes: [entry(2), entry(3)], next: 'c' }, c: { path: [], nodes: [entry(4)] } };
  const asked = [];
  const f = new Folder(async (verb, p) => { asked.push([verb, p.after ?? '']); return pages[p.after ?? '']; });
  await f.open(where('/drive'));
  assert.deepEqual([f.state, f.next, f.nodes.map((n) => n.id)], ['read', 'b', [1, 2]]);
  await f.more();
  assert.deepEqual([f.next, f.nodes.map((n) => n.id)], ['c', [1, 2, 3]]); // 2 came twice
  asked.length = 0;
  await f.again();
  assert.deepEqual([asked.map((a) => a[1]), f.nodes.map((n) => n.id)], [['', 'b'], [1, 2, 3]]);
  await f.more();
  assert.equal(f.next, '');
  asked.length = 0;
  await f.more(); // the end: nothing is asked
  assert.equal(asked.length, 0);
});

test('an answer that comes late is not shown in another list, nor its failure', async () => {
  for (const fails of [false, true]) {
    const first = later();
    const f = new Folder((verb, p) => (p.folder === 1 ? first.done : Promise.resolve({ path: [{ id: 2, name: 'two' }], nodes: [entry(9)] })));
    const slow = f.open(where('/drive/folder/1'));
    await f.open(where('/drive/folder/2'));
    if (fails) first.no(new Error('late'));
    else first.ok({ path: [{ id: 1, name: 'one' }], nodes: [entry(1)] });
    await slow;
    assert.deepEqual([f.state, f.nodes.map((n) => n.id), f.path[0].id, f.error], ['read', [9], 2, null]);
  }
});

test('a failure is kept, what was shown stays, and trying again reads it', async () => {
  let down = false;
  const f = new Folder(async () => { if (down) throw new Error('down'); return { path: [], nodes: [entry(1)] }; });
  await f.open(where('/drive'));
  down = true;
  await f.again();
  assert.deepEqual([f.state, f.error.message, f.nodes.length], ['failed', 'down', 1]);
  down = false;
  await f.again();
  assert.deepEqual([f.state, f.error], ['read', null]);
  down = true;
  await f.open(where('/drive/trash')); // another list's rows are not left under it
  assert.deepEqual([f.state, f.nodes.length], ['failed', 0]);
});

test('more is not asked for twice at once', async () => {
  let n = 0;
  const wait = later();
  const f = new Folder((verb, p) => { n++; return p.after ? wait.done : Promise.resolve({ path: [], nodes: [entry(1)], next: 'x' }); });
  await f.open(where('/drive'));
  const one = f.more();
  await f.more();
  wait.ok({ path: [], nodes: [entry(2)] });
  await one;
  assert.deepEqual([n, f.nodes.length], [2, 2]);
});

test('the file that has a name is found on any page of its folder; a folder of the name is none to replace', async () => {
  const pages = { '': { nodes: [entry(1, { name: 'A.txt' }), entry(2, { kind: 'folder', name: 'dir' })], next: 'x' }, x: { nodes: [entry(3, { name: 'Caf\u00e9.txt' })] } };
  const asked = [];
  const call = async (verb, p) => { asked.push(p.after ?? ''); return pages[p.after ?? '']; };
  assert.equal((await fileNamed(call, 7, 'a.TXT')).id, 1);
  assert.deepEqual(asked, ['']);
  assert.equal((await fileNamed(call, 7, 'cafe\u0301.txt')).id, 3);
  assert.equal(await fileNamed(call, 7, 'DIR'), null);
  assert.equal(await fileNamed(call, 7, 'none'), null);
});
