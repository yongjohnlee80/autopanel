import test from 'node:test';
import assert from 'node:assert/strict';
import { accountRows, attention, camel, ending, failures, forwards, found, mailWord, pageAt, PAGES, pathOf, readAt, Reads, recordsWords, routeRows, stackState, wellness } from '../src/admin/look.js';

const up = { active: 'active', health: 'healthy' };
const held = () => {
  const asked = [];
  const reads = new Reads((verb, param) => new Promise((ok, no) => asked.push({ verb, param, ok, no })), () => {}, () => asked.length * 10);
  return { asked, reads };
};

test('an address names a page the person has, and any other is the overview', () => {
  const all = PAGES.map(([p]) => p);
  for (const p of all) assert.equal(pageAt(pathOf(p), all), p);
  assert.equal(pageAt('/', all), 'overview');
  assert.equal(pageAt('/users', all.filter((p) => p !== 'users')), 'overview');
  assert.equal(pageAt('/nowhere/at/all', all), 'overview');
});

test('a read that fails keeps the last good answer and its time, and hides no other', async () => {
  const { asked, reads } = held();
  const a = reads.read('a', { limit: 1 });
  const b = reads.read('b');
  assert.deepEqual([reads.of('a').busy, reads.of('a').value, asked[0].param], [true, undefined, { limit: 1 }]);
  asked[0].ok(['one']);
  asked[1].no(new Error('no'));
  await Promise.all([a, b]);
  assert.deepEqual({ ...reads.of('a') }, { value: ['one'], at: 20, error: null, busy: false });
  assert.equal(reads.of('b').error.message, 'no');
  const again = reads.read('a');
  assert.deepEqual([reads.of('a').busy, reads.of('a').value], [true, ['one']]);
  asked[2].no(new Error('gone'));
  await again;
  assert.deepEqual([reads.of('a').value, reads.of('a').at, reads.of('a').error.message, reads.of('a').busy], [['one'], 20, 'gone', false]);
  const good = reads.read('a');
  asked[3].ok(['two']);
  await good;
  assert.deepEqual([reads.of('a').value, reads.of('a').error], [['two'], null]);
});

test('an answer that comes after a later question is dropped, and so is its failure', async () => {
  for (const late of [(q) => q.ok('old'), (q) => q.no(new Error('old'))]) {
    const { asked, reads } = held();
    const first = reads.read('a');
    const second = reads.read('a');
    asked[1].ok('new');
    await second;
    late(asked[0]);
    await first;
    assert.deepEqual([reads.of('a').value, reads.of('a').error, reads.of('a').busy], ['new', null, false]);
  }
});

test('when a page was read is the oldest time there is; one that was not asked has none', () => {
  assert.equal(readAt([{ at: 20 }, { at: 0 }, { at: 10 }]), 10);
  assert.equal(readAt([{ at: 0 }, { at: 0 }]), 0);
  assert.equal(readAt([]), 0);
});

test('each part that could not be read is named, with why, and when what is shown of it was read', () => {
  const gone = new Error('no answer');
  const kept = { 'certs.list': { error: gone, at: 30 }, 'gate.route.list': { error: new Error('no answer'), at: 20 }, 'sys.status': { error: new Error('broken'), at: 0 }, 'sys.update.get': { error: new Error('broken'), at: 0 }, 'sys.checks': { error: null, at: 9 } };
  const list = failures(Object.keys(kept), (v) => kept[v]);
  assert.deepEqual(list.map((f) => [f.error.message, f.parts, f.at]), [['no answer', ['certificates', 'routes'], 20], ['broken', ['version'], 0]]);
  // two parts of one word that fail each in its own way are two rows, and the page tells them apart
  kept['sys.update.get'].error = new Error('late');
  const two = failures(['sys.status', 'sys.update.get'], (v) => kept[v]);
  assert.deepEqual([two.map((f) => f.parts[0]), new Set(two.map((f) => f.key)).size], [['version', 'version'], 2]);
  assert.deepEqual(failures(['sys.checks'], (v) => kept[v]), []);
});

test('after another sign-in nothing of before is kept, nor what comes late', async () => {
  const { asked, reads } = held();
  const a = reads.read('a');
  asked[0].ok('one');
  await a;
  const late = reads.read('b');
  reads.clear();
  asked[1].ok('two');
  await late;
  assert.deepEqual([reads.of('a').value, reads.of('b').value, reads.of('b').busy], [undefined, undefined, false]);
});

test('mail\'s DNS records are called right only after a pass that looked at them all', () => {
  const well = { synced_at: 5, sync_errors: [], records_not_ok: [], records_manual: 0 };
  for (const [o, is] of [[{}, [['records_ok', 0]]], [{ synced_at: 0 }, [['records_unchecked', 0]]], [{ sync_errors: ['no answer'] }, [['records_trouble', 0]]], [{ records_manual: 3 }, [['records_manual', 3]]],
    [{ records_not_ok: [{ count: 1 }, { count: 2 }], records_manual: 3, sync_errors: ['x'] }, [['records_wrong', 3], ['records_trouble', 0], ['records_manual', 3]]]]) assert.deepEqual(recordsWords({ ...well, ...o }), is);
  assert.deepEqual(recordsWords({}), [['records_unchecked', 0]]);
});

test('a container is well only when it runs and is not unhealthy; one that somebody stopped is no fault', () => {
  for (const [c, is] of [[up, 'well'], [{ active: 'active', health: '' }, 'well'], [{ active: 'active', health: 'starting' }, 'well'], [{ active: 'active', health: 'unhealthy' }, 'bad'],
    [{ active: 'failed' }, 'bad'], [{ active: 'inactive' }, 'bad'], [{ active: 'absent' }, 'bad'], [{ active: 'inactive', stopped: true }, 'stopped'], [{ active: 'unknown' }, 'unknown']]) assert.equal(wellness(c), is, JSON.stringify(c));
  const s = (state, ...containers) => stackState({ state, containers });
  assert.deepEqual(s('deployed', up, { active: 'failed' }), { mark: 'bad', word: 'not_well', bad: 1, stopped: 0, unknown: 0, all: 2 });
  assert.equal(s('deployed', up, up).word, 'running');
  assert.deepEqual([s('deployed', { stopped: true }).word, s('deployed', { stopped: true }).mark], ['stopped', '']);
  for (const others of [[], [up], [{ stopped: true }]]) assert.deepEqual([s('deployed', { active: 'unknown' }, ...others).mark, s('deployed', { active: 'unknown' }, ...others).word], ['warn', 'unknown']);
  assert.equal(s('deployed', { active: 'unknown' }, { active: 'failed' }).mark, 'bad');
  assert.deepEqual([s('deploying', { active: 'inactive' }).mark, s('incomplete').mark], ['', 'bad']);
});

test('what needs somebody: alerts first, then what may wait, each with its page; a well server needs nobody', () => {
  const list = attention({
    checks: [{ id: 'reboot-required', severity: 'notice', detail: '' }, { id: 'cert-expiring', severity: 'alert', detail: 'a.example.com' }],
    stacks: [{ name: 'shop', state: 'deployed', containers: [up, { active: 'failed' }] }, { name: 'wiki', state: 'deployed', containers: [up] }],
    queue: { failing: 2, sample: [{ why: 'try later' }] },
  });
  assert.deepEqual(list.map((n) => [n.mark, n.kind, n.page]), [['bad', 'check', 'routes'], ['bad', 'stack', 'stacks'], ['warn', 'check', ''], ['warn', 'queue', 'mail']]);
  assert.deepEqual([list[0].key, list[1].name, list[1].n, list[3].why], ['certExpiring', 'shop', 1, 'try later']);
  assert.deepEqual(attention({ checks: [], stacks: [], queue: { failing: 0 } }), []);
  assert.deepEqual(attention({}), []);
  const unsure = attention({ checks: [], stacks: [{ name: 'wiki', state: 'deployed', containers: [up, { active: 'unknown' }] }] });
  assert.deepEqual(unsure.map((n) => [n.mark, n.kind, n.name, n.word, n.page]), [['warn', 'stack', 'wiki', 'unknown', 'stacks']]); // not "nothing needs you"
  assert.equal(camel('mail-port-25'), 'mailPort25');
});

test('routes have their names\' certificates, and a name AutoPanel serves itself is there without a route', () => {
  const rows = routeRows(
    [{ id: 2, host: 'b.example.com', path_prefix: '/api', upstream: 'http://127.0.0.1:2' }, { id: 1, host: 'b.example.com', path_prefix: '/', upstream: 'http://127.0.0.1:1' }],
    [{ host: 'b.example.com', state: 'due', error: 'refused' }, { host: 'a.example.com', state: 'ok' }, { host: 'c.example.com', state: 'none' }],
  );
  assert.deepEqual(rows.map((r) => [r.name, r.mark, r.upstream]), [['a.example.com', 'ok', ''], ['b.example.com', 'bad', 'http://127.0.0.1:1'], ['b.example.com/api', 'bad', 'http://127.0.0.1:2'], ['c.example.com', '', '']]);
  assert.equal(new Set(rows.map((r) => r.id)).size, 4);
  assert.deepEqual(routeRows([{ id: 1, host: 'x', path_prefix: '/', upstream: 'u' }], undefined).map((r) => r.mark), ['']);
  assert.equal(routeRows([], [{ host: 'x', state: 'due', error: '' }])[0].mark, 'ok'); // renewed at the next visit
});

test('an account says whose it is by the join\'s id, and only by that', () => {
  const rows = accountRows([{ address: 'a@x', join: 'joined', join_id: '7' }, { address: 'b@x' }, { address: 'c@x', disabled: true }, { address: 'd@x', join: 'broken', join_id: '8' }], [{ id: '7', address: 'old@x', user: 'ana' }]);
  assert.deepEqual(rows.map((r) => [r.id, r.user, r.mark]), [['a@x', 'ana', ''], ['b@x', '', ''], ['c@x', '', 'warn'], ['d@x', '', 'warn']]);
});

test('the mail server runs when its stack does, and nothing is said of one that could not be read', () => {
  const mail = (...containers) => [{ name: 'mail', containers }];
  for (const [status, stacks, is] of [[{ set_up: false }, mail(up), 'not_set_up'], [{ set_up: true }, mail(up), 'running'], [{ set_up: true }, mail({ active: 'failed' }), 'down'],
    [{ set_up: true }, mail({ stopped: true }), 'stopped_by'], [{ set_up: true }, mail({ active: 'unknown' }), 'unknown'], [{ set_up: true }, undefined, 'unknown'], [{ set_up: true }, [], 'unknown']]) assert.equal(mailWord(status, stacks), is);
});

test('an entry of the log that failed is told, however it says so', () => {
  for (const [e, bad, said] of [[{ outcome: 'ok' }, false, 'ok'], [{ outcome: 'attempt' }, false, 'attempt'], [{ outcome: 'services.unhealthy', detail: 'x' }, true, 'services.unhealthy'],
    [{ detail: 'failed: passphrase' }, true, 'failed: passphrase'], [{ detail: 'refused: the role' }, true, 'refused: the role'], [{ detail: 'session 1' }, false, 'session 1'], [{}, false, '']]) assert.deepEqual(ending(e), { said, bad });
});

test('a search finds every word, in any part and any case', () => {
  const log = [{ actor: 'root', action: 'services.apply', subject: 'name "Shop"' }, { actor: 'ops', action: 'services.apply', subject: 'name "wiki"' }];
  assert.deepEqual(found(log, 'SHOP root').length, 1);
  assert.deepEqual(found(log, 'shop ops').length, 0);
  assert.equal(found(log, '  ').length, 2);
  assert.deepEqual(found(undefined, 'x'), []);
});

test('where a mailbox sends its mail on to, and whether it does so while it is disabled', () => {
  const t = (k, v) => (v ? `${k}[${v.what}]` : k);
  const forward = { to: ['ana@elsewhere.net'], keep: true };
  for (const [a, want] of [[{}, ''], [{ disabled: true, forward_paused: true }, ''], [{ forward }, 'ana@elsewhere.net (copy_kept)'],
    [{ forward: { to: ['a@x', 'b@y'], keep: false } }, 'a@x, b@y (copy_not)'], [{ forward_other: true }, 'forward_other'],
    [{ disabled: true, forward, forward_paused: true }, 'forward_paused[ana@elsewhere.net (copy_kept)]'],
    [{ disabled: true, forward, forward_still: true }, 'forward_still[ana@elsewhere.net (copy_kept)]'],
    [{ disabled: true, forward_other: true, forward_paused: true }, 'forward_paused[forward_other]'],
    [{ disabled: true, forward_other: true, forward_still: true }, 'forward_still[forward_other]']]) {
    assert.equal(forwards(a, t), want, JSON.stringify(a));
  }
});
