import test from 'node:test';
import assert from 'node:assert/strict';
import { Pages } from '../src/drive/pages.js';

const rows = (...ids) => ids.map((id) => ({ id }));

/** A list whose every question waits for the test to answer it. */
function held() {
  const asked = [];
  const p = new Pages((after) => new Promise((ok, no) => asked.push({ after, ok, no })), (r) => r.id);
  return { p, asked, ids: () => p.rows?.map((r) => r.id) ?? null };
}

async function begun() {
  const h = held();
  const first = h.p.read();
  assert.deepEqual([h.p.busy, h.ids()], [true, null]);
  h.asked[0].ok({ rows: rows(1, 2), next: 'b' });
  await first;
  assert.deepEqual([h.p.busy, h.p.next, h.ids()], [false, 'b', [1, 2]]);
  return h;
}

test('more, asked for twice before the answer, is one question and one page', async () => {
  const h = await begun();
  const one = h.p.more();
  const two = h.p.more();
  assert.deepEqual([h.asked.length, h.asked[1].after, h.p.busy], [2, 'b', true]);
  h.asked[1].ok({ rows: rows(2, 3) }); // 2 comes twice
  await Promise.all([one, two]);
  assert.deepEqual([h.ids(), h.p.next, h.p.busy], [[1, 2, 3], '', false]);
  await h.p.more(); // the end
  assert.equal(h.asked.length, 2);
});

test('a page that is out when the list is read afresh is dropped, and so is its failure', async () => {
  for (const [name, late] of [['answered', (q) => q.ok({ rows: rows(3), next: 'c' })], ['failed', (q) => q.no(new Error('late'))]]) {
    for (const before of [true, false]) {
      const h = await begun();
      const old = h.p.more();
      const fresh = h.p.read();
      assert.equal(h.asked[2].after, '');
      if (before) {
        late(h.asked[1]);
        await old;
        assert.deepEqual([h.p.busy, h.ids()], [true, [1, 2]], name);
      }
      h.asked[2].ok({ rows: rows(9), next: 'z' });
      await fresh;
      if (!before) {
        late(h.asked[1]);
        await old;
      }
      assert.deepEqual([h.ids(), h.p.next, h.p.error, h.p.busy], [[9], 'z', null, false], name);
    }
  }
});

test('a failure leaves what is shown, and more can be asked for again', async () => {
  const h = await begun();
  const one = h.p.more();
  h.asked[1].no(new Error('down'));
  await one;
  assert.deepEqual([h.p.error.message, h.ids(), h.p.next, h.p.busy], ['down', [1, 2], 'b', false]);
  const two = h.p.more();
  assert.equal(h.p.error, null);
  h.asked[2].ok({ rows: rows(3) });
  await two;
  assert.deepEqual(h.ids(), [1, 2, 3]);
});
