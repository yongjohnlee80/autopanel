import test from 'node:test';
import assert from 'node:assert/strict';
import { addresses, changes, failure, FreshCode, freeUsers, makeMailbox, needsCode, settle, unsure } from '../src/admin/change.js';
import { CallError } from '../src/lib/session.js';

const all = new Set(['mail.account.add', 'mail.account.set', 'mail.account.join', 'mail.account.unjoin', 'mail.apppassword.add']);
const box = { address: 'ana@example.com', disabled: false, forward_max: 1 };
const refused = (name, status = 422) => new CallError(status, name, name, 0);

// A core that does what it is told to: an error for a verb, or an answer.
const core = (answers) => {
  const asked = [];
  return { asked, call: async (verb, param) => {
    asked.push([verb, param]);
    const a = answers[verb];
    if (a instanceof Error) throw a;
    return a ?? {};
  } };
};

test('a mailbox has the changes that apply to it, and no other', () => {
  assert.deepEqual(changes(box, all), ['app', 'also', 'to', 'give', 'disable']);
  assert.deepEqual(changes({ ...box, join_id: 'j1' }, all), ['app', 'also', 'to', 'take', 'disable']);
  assert.deepEqual(changes({ ...box, disabled: true }, all), ['also', 'to', 'give', 'enable']);
  assert.deepEqual(changes({ ...box, disabled: true, forward_still: true }, all), ['also', 'to', 'give', 'enable', 'stop']);
  assert.deepEqual(changes({ ...box, forward_other: true }, all), ['app', 'also', 'give', 'disable']);
  assert.deepEqual(changes({ ...box, forward_max: 0 }, all), ['app', 'also', 'give', 'disable']);
  assert.deepEqual(changes(box, all, []), ['app', 'also', 'to', 'disable']);
  assert.deepEqual(changes({ ...box, join_id: 'j1' }, all, []), ['app', 'also', 'to', 'take', 'disable']);
  assert.deepEqual(changes(box, all, ['ben']), ['app', 'also', 'to', 'give', 'disable']);
});

test('what a person may not do is not offered', () => {
  assert.deepEqual(changes(box, new Set()), []);
  assert.deepEqual(changes({ ...box, join_id: 'j1' }, new Set(['mail.account.join'])), []);
  assert.deepEqual(changes(box, new Set(['mail.account.unjoin'])), []);
  assert.deepEqual(changes(box, new Set(['mail.apppassword.add'])), ['app']);
});

test('addresses are read from lines, commas and spaces, each once', () => {
  assert.deepEqual(addresses(' a@x.com\n\nb@x.com, a@x.com;c@x.com '), ['a@x.com', 'b@x.com', 'c@x.com']);
  assert.deepEqual(addresses(' \n '), []);
});

test('a mailbox is given to a user who has none; without a list of them a name is typed', () => {
  const users = [{ name: 'ana' }, { name: 'ben' }];
  assert.deepEqual(freeUsers(users, [{ user: 'ana' }]), ['ben']);
  assert.deepEqual(freeUsers(users, []), ['ana', 'ben']);
  assert.equal(freeUsers(undefined, []), null);
  assert.equal(freeUsers(users, undefined), null);
});

test('a new mailbox is made, then given; what was made is never asked for twice', async () => {
  const made = { 'mail.account.add': { address: 'ops@example.com' } };
  let c = core(made);
  assert.deepEqual(await makeMailbox(c.call, 'Ops@example.com', ''), { address: 'ops@example.com', given: '' });
  assert.deepEqual(c.asked, [['mail.account.add', { address: 'Ops@example.com' }]]);
  c = core(made);
  assert.deepEqual(await makeMailbox(c.call, 'Ops@example.com', 'ops'), { address: 'ops@example.com', given: 'ops' });
  assert.deepEqual(c.asked[1], ['mail.account.join', { address: 'ops@example.com', user: 'ops' }]);
  const no = refused('mail.box_taken');
  c = core({ ...made, 'mail.account.join': no });
  assert.deepEqual(await makeMailbox(c.call, 'ops@example.com', 'ops'), { address: 'ops@example.com', given: no });
  c = core({ 'mail.account.add': refused('mail.address_taken') });
  await assert.rejects(makeMailbox(c.call, 'ops@example.com', 'ops'), { name: 'mail.address_taken' });
  assert.equal(c.asked.length, 1);
});

test('an app password is kept when its device signed in, and revoked when it did not', async () => {
  let c = core({});
  assert.deepEqual(await settle(c.call, 'ana@example.com', 'p1', true), { key: 'app_kept' });
  assert.deepEqual(await settle(c.call, 'ana@example.com', 'p1', false), { key: 'app_thrown' });
  assert.deepEqual(c.asked, [['mail.apppassword.keep', { address: 'ana@example.com', id: 'p1' }], ['mail.apppassword.revoke', { address: 'ana@example.com', id: 'p1' }]]);
  c = core({ 'mail.apppassword.keep': refused('mail.expired'), 'mail.apppassword.revoke': refused('mail.unreachable') });
  assert.deepEqual(await settle(c.call, 'a', 'p1', true), { key: 'app_late' });
  assert.deepEqual(await settle(c.call, 'a', 'p1', false), { key: 'app_stops' });
  c = core({ 'mail.apppassword.keep': refused('mail.no_app_password') });
  assert.deepEqual(await settle(c.call, 'a', 'p1', true), { key: 'app_late' });
});

test('an app password that could not be kept can be tried again', async () => {
  const c = core({ 'mail.apppassword.keep': refused('mail.unreachable') });
  await assert.rejects(settle(c.call, 'a', 'p1', true), { name: 'mail.unreachable' });
});

test('no answer, or a fault, leaves open whether a change was made; a refusal does not', () => {
  for (const [e, want] of [[refused('app.no_answer', 0), true], [refused('api.internal', 500), true], [refused('app.failed', 502), true],
    [refused('api.busy', 503), false], [refused('mail.bad_address'), false], [refused('app.unauthorized', 401), false]]) {
    assert.equal(unsure(e), want, `${e.name} ${e.status}`);
    assert.equal(failure({ t: (k) => k, say: () => 'why.' }, e), want ? 'why. maybe_done' : 'why.');
  }
});

test('which calls ask for a fresh code is what their contracts say', () => {
  const set = { verb: 'mail.account.set', fresh: true, fresh_for: ['forward', 'disabled=false'] };
  for (const [contract, param, want] of [[undefined, {}, false], [{ verb: 'a' }, { forward: 1 }, false], [{ verb: 'a', fresh: true }, undefined, true],
    [set, { aliases: [] }, false], [set, undefined, false], [set, { forward: null }, false], [set, { forward: { to: [] } }, true],
    [set, { disabled: false }, true], [set, { disabled: true }, false], [set, { disabled: null }, false], [set, { disabled: true, forward: {} }, true], [{ verb: 'a', fresh: true, fresh_for: [] }, {}, true]]) {
    assert.equal(needsCode(contract, param), want, JSON.stringify([contract, param]));
  }
});

test('a code stands for a while from when it was sent, and no longer than the page that gave it', async () => {
  let now = 1000;
  let answer = Promise.resolve({});
  const asked = [];
  const f = new FreshCode((verb, param) => (asked.push([verb, param]), answer), () => now);
  assert.equal(f.stands(), false);
  answer = Promise.reject(refused('auth.bad_code'));
  await assert.rejects(f.give('000000'), { name: 'auth.bad_code' });
  assert.equal(f.stands(), false);
  answer = Promise.resolve({ until: 1 });
  const given = f.give('123456');
  now += 60_000; // it took its time
  await given;
  assert.deepEqual(asked.at(-1), ['auth.session.fresh', { code: '123456' }]);
  now = 1000 + 14 * 60_000 - 1;
  assert.equal(f.stands(), true);
  now++;
  assert.equal(f.stands(), false);
  await f.give('234567');
  f.over();
  assert.equal(f.stands(), false);
  const late = f.give('345678'); // the session is over before its answer
  f.over();
  await late;
  assert.equal(f.stands(), false);
});
