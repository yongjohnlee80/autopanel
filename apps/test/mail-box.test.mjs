import assert from 'node:assert/strict';
import test from 'node:test';
import { answerTo, arranged, folderAt, fwdSubject, Messages, pathOf, people, reSubject, where, when, written } from '../src/mail/box.js';

test('an address of the page names a folder, a message, or the writing', () => {
  assert.deepEqual(where('/mail'), { role: 'inbox', id: '', message: '' });
  assert.deepEqual(where('/mail/sent/m1'), { role: 'sent', id: '', message: 'm1' });
  assert.deepEqual(where('/mail/f/a-b_1/m1'), { role: '', id: 'a-b_1', message: 'm1' });
  assert.deepEqual(where('/mail/write'), { write: true });
  for (const p of ['/drive', '/mail/nothing', '/mail/f', '/mail/f/', '/mail/inbox/a/b', '/mail/inbox/', '/mail/inbox/a%2Fb', '/mail/f/a..b', '/mail/write/x']) assert.equal(where(p), null, p);
  for (const f of [{ id: 'x', role: 'junk' }, { id: 'inbox', role: '' }, { id: 'q', role: 'somebodys' }]) {
    assert.equal(folderAt([{ id: 'zz', role: 'inbox' }, f], where(pathOf(f, 'm'))), f);
  }
});

test('the folders with a part come first, the others by name', () => {
  const fs = [{ id: '1', name: 'zoo' }, { id: '2', name: 'Trash', role: 'trash' }, { id: '3', name: 'Ärger' }, { id: '4', name: 'Inbox', role: 'inbox' }];
  assert.deepEqual(arranged(fs, 'en').map((f) => f.id), ['4', '2', '3', '1']);
});

test('what is written in an address field is read, and said when it is none', () => {
  const p = (s) => people(s);
  assert.deepEqual(p('ana@example.com; Ben <ben@example.com>,\n"Olsen, Mira" <mira@example.org>'), {
    people: [{ address: 'ana@example.com' }, { name: 'Ben', address: 'ben@example.com' }, { name: 'Olsen, Mira', address: 'mira@example.org' }], bad: [] });
  assert.deepEqual(p('ben.example.com, ana@example').bad, ['ben.example.com', 'ana@example']);
  for (const bad of ['a b@example.com', '<ana@example.com', 'ana@example.com <x>', 'a@b.c d@e.f', 'ana@@example.com', 'ana@example.']) assert.deepEqual([p(bad).people, p(bad).bad.length], [[], 1], bad);
  assert.deepEqual(p(' , ;\n'), { people: [], bad: [] });
  const all = [{ name: 'Olsen, "Mira" \\', address: 'm@example.org' }, { name: 'José Núñez', address: 'j@example.org' }, { address: 'x@example.org' }, { name: 'a <b>', address: 'y@example.org' }];
  assert.deepEqual(p(written(all)).people, all);
});

test('an answer goes to who wrote, and to all but oneself and nobody twice', () => {
  const a = (address) => ({ address });
  const m = { from: [a('mira@x.org')], to: [a('Ana@x.org'), a('ben@x.org')], cc: [a('BEN@x.org'), a('mira@x.org'), a('noa@x.org')], reply_to: [] };
  assert.deepEqual(answerTo(m, 'ana@x.org'), { to: [a('mira@x.org')], cc: [] });
  assert.deepEqual(answerTo(m, 'ana@x.org', true), { to: [a('mira@x.org')], cc: [a('ben@x.org'), a('noa@x.org')] });
  assert.deepEqual(answerTo({ ...m, reply_to: [a('list@x.org')] }, 'ana@x.org', true).to, [a('list@x.org')]);
  const own = { from: [a('ana@x.org')], to: [a('ben@x.org')], cc: [a('noa@x.org')], reply_to: [] };
  assert.deepEqual(answerTo(own, 'ANA@x.org', true), { to: [a('ben@x.org')], cc: [a('noa@x.org')] });
  assert.equal(reSubject('Lamp'), 'Re: Lamp');
  assert.equal(reSubject('RE: Lamp'), 'RE: Lamp');
  assert.equal(fwdSubject('Fw: Lamp'), 'Fw: Lamp');
  assert.equal(fwdSubject('Re: Lamp'), 'Fwd: Re: Lamp');
});

test('a list tells the time of today, and the day of another', () => {
  const now = new Date(2027, 0, 5, 12);
  const at = (...d) => when(new Date(...d) / 1000, 'en-GB', now);
  assert.equal(at(2027, 0, 5, 9, 30), '09:30');
  assert.equal(at(2027, 0, 4, 9, 30), '4 Jan');
  assert.match(at(2026, 11, 31), /2026/);
});

const mail = (n, at = n) => ({ id: `m${n}`, received: at });
const pages = (all, size = 3) => async ({ from }) => ({ messages: all().slice(from, from + size), total: all().length });

test('a list is read on, and read again without losing what is further down', async () => {
  let all = [9, 8, 7, 6, 5, 4, 3].map((n) => mail(n));
  const l = new Messages(pages(() => all));
  await l.open('f');
  await l.more();
  assert.deepEqual(l.rows.map((m) => m.id), ['m9', 'm8', 'm7', 'm6', 'm5', 'm4']);
  all = [mail(10), ...all.filter((m) => m.id !== 'm8')]; // one came, one was deleted elsewhere
  await l.again();
  assert.deepEqual(l.rows.map((m) => m.id), ['m10', 'm9', 'm7', 'm6', 'm5', 'm4']);
  await l.more();
  assert.deepEqual(l.rows.at(-1).id, 'm3');
  assert.equal(l.left, false);
  all = [mail(1)];
  await l.again();
  assert.deepEqual(l.rows.map((m) => m.id), ['m1']);
});

test('a list that ends early is at its end, and an answer for another list is dropped', async () => {
  const l = new Messages(async ({ from }) => ({ messages: from ? [] : [mail(2)], total: 5 }));
  await l.open('f');
  assert.equal(l.left, true);
  await l.more();
  assert.equal(l.left, false);

  const waits = [];
  const two = new Messages((q) => new Promise((r) => waits.push([q.folder, r])));
  const first = two.open('a');
  const second = two.open('b');
  waits[1][1]({ messages: [mail(2)], total: 1 });
  await second;
  waits[0][1]({ messages: [mail(1)], total: 1 });
  await first;
  assert.deepEqual(two.rows, [mail(2)]);
});
