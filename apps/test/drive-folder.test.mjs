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

const limit = (wait) => Object.assign(new Error('limit'), { status: 429, wait });

test('past the host\'s limit the same page is asked for again, when the host says, and nothing has failed', async () => {
  const asked = [], waited = [], states = [];
  let refuse = 2;
  const f = new Folder(async (verb, p) => {
    asked.push(p.after ?? '');
    if (p.after && refuse-- > 0) throw limit(refuse ? 7 : 0);
    return p.after ? { path: [], nodes: [entry(2)] } : { path: [], nodes: [entry(1)], next: 'b' };
  }, () => states.push(f.state), async (s) => { waited.push(s); });
  await f.open(where('/drive'));
  await f.more();
  assert.deepEqual([asked, waited, f.nodes.map((n) => n.id), f.state], [['', 'b', 'b', 'b'], [7, 1], [1, 2], 'read']);
  assert.ok(!states.includes('failed'));
});

test('a list that is left while its page waits asks for nothing more', async () => {
  const wait = later(), asked = [];
  const f = new Folder(async (verb, p) => { asked.push(p.folder ?? 0); if (p.folder === 1) throw limit(1); return { path: [], nodes: [entry(9)] }; }, undefined, () => wait.done);
  const slow = f.open(where('/drive/folder/1'));
  await f.open(where('/drive'));
  wait.ok();
  await slow;
  assert.deepEqual([asked, f.state, f.nodes.map((n) => n.id)], [[1, 0], 'read', [9]]);
});

// A folder of 6 pages of 200, of which `read` have been read.
async function long(read) {
  const name = (i) => `n${String(i).padStart(4, '0')}`;
  const s = { asked: 0, down: false, hold: null };
  s.f = new Folder(async (verb, p) => {
    s.asked++;
    if (s.hold) await s.hold;
    if (s.down) throw new Error('down');
    const from = Number(p.after ?? 0);
    return { path: [], nodes: Array.from({ length: 200 }, (_, i) => entry(from + i + 1, { name: name(from + i + 1) })), next: from + 200 < 1200 ? String(from + 200) : '' };
  });
  await s.f.open(where('/drive'));
  while (s.f.nodes.length < read * 200) await s.f.more();
  s.asked = 0;
  s.names = () => s.f.nodes.map((n) => n.name);
  s.near = (n) => { const all = s.names(), i = all.indexOf(n); return [all[i - 1], all[i + 1]]; };
  return s;
}

test('a long list shows a change without being read again; one of 1,000 is read', async () => {
  const s = await long(6);
  await s.f.again({ drop: 7 });
  assert.deepEqual([s.f.nodes.length, s.near('n0008')], [1199, ['n0006', 'n0009']]);
  await s.f.again({ put: [entry(8, { name: 'N0500 b' })] }); // renamed: at its new place, whatever its case, and not at the old
  assert.deepEqual([s.f.nodes.length, s.near('N0500 b'), s.names().includes('n0008')], [1199, ['n0500', 'n0501'], false]);
  await s.f.again({ put: [entry(5000, { name: 'zz' }), entry(5001, { name: 'a' })] });
  assert.deepEqual([s.names()[0], s.names().at(-1), s.asked], ['a', 'zz', 0]);
  await s.f.again();
  assert.equal(s.asked, 0);

  const short = await long(5);
  await short.f.again({ drop: 7 });
  assert.deepEqual([short.asked, short.f.nodes.length], [5, 1000]);
});

test('letters sort as the core sorts them', async () => {
  const s = await long(6);
  for (const [i, name] of ['n0100\u00df', 'n0100_', 'n0100a', 'N0100B', 'n0100\u{1F600}', 'n0100\uFF21'].entries()) await s.f.again({ put: [entry(6000 + i, { name })] });
  const all = s.names();
  assert.deepEqual(all.slice(all.indexOf('n0100') + 1, all.indexOf('n0101')), ['n0100a', 'N0100B', 'n0100_', 'n0100\u00df', 'n0100\uFF21', 'n0100\u{1F600}']);
});

test('what belongs on a page still to be read comes with it; a change while a page is out stays', async () => {
  const s = await long(6);
  s.f.nodes = s.f.nodes.slice(0, 1100);
  s.f.next = '1100';
  await s.f.again({ put: [entry(5000, { name: 'zz' })] });
  assert.equal(s.f.nodes.length, 1100);
  const wait = later();
  s.hold = wait.done;
  const page = s.f.more();
  await s.f.again({ drop: 5 });
  wait.ok();
  await page;
  assert.deepEqual([s.names().includes('n0005'), s.f.state], [false, 'read']);
});

test('a long list whose next page failed goes on from there', async () => {
  const s = await long(6);
  s.f.nodes = s.f.nodes.slice(0, 1100);
  s.f.next = '1100';
  s.down = true;
  await s.f.more();
  assert.deepEqual([s.f.state, s.f.nodes.length], ['failed', 1100]);
  s.down = false;
  s.asked = 0;
  await s.f.again();
  assert.deepEqual([s.f.state, s.asked, s.f.nodes.length], ['read', 1, 1300]);
});

test('at the end of what was read, a row stays when it changes, and one that goes further waits for its page', async () => {
  const to1100 = async () => {
    const s = await long(6);
    const call = { pages: 0 };
    const f = new Folder(async (verb, p) => {
      call.pages++;
      const from = Number(p.after ?? 0);
      return { path: [], nodes: s.f.nodes.slice(from, from + 220), next: from + 220 < 1200 ? String(from + 220) : '' };
    });
    await f.open(where('/drive'));
    while (f.nodes.length < 1100) await f.more();
    assert.deepEqual([f.next, f.nodes.at(-1).name], ['1100', 'n1100']);
    return f;
  };
  const last = (f) => f.nodes.slice(-2).map((n) => n.name);
  let f = await to1100(); // an earlier version is brought back: the same name
  await f.again({ put: [entry(1100, { name: 'n1100', size: 5 })] });
  assert.deepEqual([last(f), f.nodes.at(-1).size, f.nodes.length], [['n1099', 'n1100'], 5, 1100]);
  f = await to1100(); // a name before the page's end, though no row is after it
  await f.again({ put: [entry(1100, { name: 'n1099 b' })] });
  assert.deepEqual([last(f), f.nodes.length], [['n1099', 'n1099 b'], 1100]);
  f = await to1100(); // a name after it
  await f.again({ put: [entry(1100, { name: 'n1150 b' })] });
  assert.deepEqual([last(f), f.nodes.length], [['n1098', 'n1099'], 1099]);
  f = await to1100(); // the last row goes, and then one that belongs just there comes
  await f.again({ drop: 1100 });
  await f.again({ put: [entry(7000, { name: 'n1099 c' })] });
  assert.deepEqual(last(f), ['n1099', 'n1099 c']);
});
