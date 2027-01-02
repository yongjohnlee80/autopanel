import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Session } from '../src/lib/session.js';
import { Speech } from '../src/lib/speech.js';

const { say } = new Speech('en');

const user = { id: 7, name: 'ana', role: 'member', must_change: false };

/** A host that answers from a list, and what it was asked. */
function host(...answers) {
  const asked = [];
  return {
    asked,
    fetch: async (path, o) => {
      asked.push({ path, method: o.method, csrf: o.headers['X-AP-CSRF'], body: o.body && JSON.parse(o.body), o });
      const a = answers.shift();
      if (!a) throw new TypeError('network');
      const [status, body, headers] = a;
      return new Response(status === 204 ? null : JSON.stringify(body), { status, headers });
    },
  };
}
const refused = (name, message = 'refused') => ({ error: { code: 0, name, message } });

test('a page that opens on a live session asks for its token, and sends it with each call', async () => {
  const h = host([200, { csrf: 'T', user, expires_at: 1 }], [200, { ok: 1 }]);
  const s = new Session(h.fetch);
  assert.deepEqual(await s.state(), { ...user, apps: [] });
  assert.deepEqual(await s.mine().call('drive.list', { folder: 0 }), { ok: 1 });
  assert.deepEqual(h.asked.map((a) => [a.method, a.path, a.csrf]), [
    ['POST', '/v1/session/csrf', undefined], ['POST', '/v1/call/drive.list', 'T']]);
  for (const a of h.asked) assert.equal(a.o.credentials, 'same-origin');
});

test('no session is no error, and another failure is not taken for one', async () => {
  assert.equal(await new Session(host([401, refused('app.unauthorized')]).fetch).state(), null);
  await assert.rejects(new Session(host([500, refused('', 'internal error')]).fetch).state(), { status: 500 });
  await assert.rejects(new Session(host().fetch).state(), { status: 0, name: 'app.no_answer' });
});

test('an answer that breaks off is no answer, and one that is null is an answer', async () => {
  const answers = [[200, JSON.stringify({ csrf: 'T', user })], [200, '{"id": "1'], [502, '<h1>Bad gateway</h1>'], [200, 'null']];
  const s = new Session(async () => {
    const [status, body] = answers.shift();
    return new Response(body, { status });
  });
  await s.state();
  await assert.rejects(s.mine().call('a.change'), { status: 0, name: 'app.no_answer' });
  await assert.rejects(s.mine().call('a.change'), { status: 502, name: 'app.failed' });
  assert.equal(await s.mine().call('a.list'), null);
});

test('a sign-in sends the three fields and no older token', async () => {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }], [200, { csrf: 'B', user, expires_at: 1 }], [200, {}]);
  const s = new Session(h.fetch);
  await s.signIn('ana', 'pass phrase', '123456');
  await s.signIn('ana', 'pass phrase', '');
  await s.mine().call('x.y');
  assert.deepEqual(h.asked[0].body, { name: 'ana', passphrase: 'pass phrase', code: '123456' });
  assert.equal(h.asked[1].csrf, undefined);
  assert.equal(h.asked[2].csrf, 'B');
});

test('a session that ended is told of once; a refusal that is not that is not', async () => {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }], [403, refused('drive.denied')], [401, refused('auth.bad_login')], [401, refused('app.unauthorized')], [401, refused('app.unauthorized')]);
  const s = new Session(h.fetch);
  let lost = 0;
  s.onLost(() => lost++);
  await s.signIn('ana', 'p', '');
  const mine = s.mine();
  await assert.rejects(mine.call('a.b'), { name: 'drive.denied', status: 403 });
  await assert.rejects(mine.call('a.b'), { name: 'auth.bad_login', status: 401 }); // a wrong old passphrase
  assert.equal(lost, 0);
  await assert.rejects(mine.call('a.b'), { status: 401 });
  await assert.rejects(mine.call('a.b'), { status: 401 });
  assert.equal(lost, 1);
  assert.equal(h.asked[4].csrf, undefined);
});

test('signing out forgets the token also when the host does not answer', async () => {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }]);
  const s = new Session(h.fetch);
  await s.signIn('ana', 'p', '');
  const mine = s.mine();
  await assert.rejects(s.signOut(), { status: 0 });
  assert.equal(h.asked[1].csrf, 'A');
  await assert.rejects(mine.call('a.b'), { name: 'app.unauthorized' });
  await assert.rejects(s.mine().call('a.b'), { name: 'app.unauthorized' }); // nobody's page
  assert.equal(h.asked.length, 2); // neither was sent
});

test('what the page says of a refusal', async () => {
  const of = async (...a) => {
    const s = new Session(host([200, { csrf: 'A', user, expires_at: 1 }], a).fetch);
    await s.state();
    return say(await s.mine().call('a.b').catch((e) => e));
  };
  assert.equal(await of(401, refused('auth.bad_login', 'wrong user, passphrase or code')), 'That name, passphrase or code is not right, or the last try was too recent. Wait a little, then try again.');
  assert.equal(await of(429, refused('app.login_rate'), { 'Retry-After': '12' }), 'Too many tries from this address. Try again in 12 seconds.');
  assert.equal(await of(400, refused('auth.weak', 'that passphrase is too easy to guess')), 'That passphrase is too easy to guess.');
  assert.equal(await of(502, 'not the core\'s'), 'The server answered 502.');
});

/** A stand-in for the browser's upload request. */
function upload() {
  const r = { upload: {}, sent: {}, open: (m, p) => Object.assign(r.sent, { method: m, path: p }), setRequestHeader: (k, v) => { r.sent[k] = v; }, send: (b) => { r.sent.body = b; },
    abort: () => r.onabort(), getResponseHeader: () => r.wait ?? null, answer: (status, body, wait) => { r.status = status; r.wait = wait; r.responseText = typeof body === 'string' ? body : JSON.stringify(body); r.onload(); } };
  return r;
}
async function sending(...answers) {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }], ...answers);
  const made = [];
  const s = new Session(h.fetch, () => { made.push(upload()); return made.at(-1); });
  await s.signIn('ana', 'p', '');
  return { s, h, made, mine: s.mine() };
}

test('a file is sent with the token, tells how far it is, and gives its answer', async () => {
  const { s, made, mine } = await sending();
  const told = [];
  const u = mine.put('/v1/drive/upload/T', { size: 10 }, (...a) => told.push(a));
  const [r] = made;
  assert.deepEqual([r.sent.method, r.sent.path, r.sent['X-AP-CSRF'], r.sent.body], ['PUT', '/v1/drive/upload/T', 'A', { size: 10 }]);
  r.upload.onprogress({ loaded: 4, total: 10, lengthComputable: true });
  r.upload.onprogress({ loaded: 9, total: 0, lengthComputable: false });
  r.answer(200, { id: 7 });
  assert.deepEqual(await u.done, { id: 7 });
  assert.deepEqual(told, [[4, 10], [9, 10]]);
  assert.deepEqual(Object.keys(u).sort(), ['done', 'stop']);
  for (const bad of ['https://evil.example.net/v1/', '//evil.example.net/v1/', 'v1/x', '/other']) assert.throws(() => mine.put(bad, { size: 1 }), TypeError);
  assert.equal(made.length, 1);
});

test('a file that is refused, stopped or cut off says which', async () => {
  const { s, made, mine } = await sending();
  let lost = 0;
  s.onLost(() => lost++);
  const end = async (how, want) => {
    const u = mine.put('/v1/drive/upload/T', { size: 1 });
    how(made.at(-1), u);
    await assert.rejects(u.done, want);
  };
  await end((r) => r.answer(413, refused('drive.full'), '9'), { status: 413, name: 'drive.full', wait: 9 });
  await end((r) => r.answer(502, 'not JSON'), { status: 502, name: 'app.failed' });
  await end((r) => r.onerror(), { status: 0, name: 'app.no_answer' });
  await end((r, u) => u.stop(), { status: 0, name: 'app.stopped' });
  assert.equal(lost, 0);
  await end((r) => r.answer(401, refused('app.unauthorized')), { status: 401 });
  assert.equal(lost, 1);
});

test('the same person signed in again goes on; another person does not', async () => {
  const other = { ...user, id: 8 }; // of the same name: the account was removed and made again
  const { s, mine } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user, expires_at: 1 }], [401, refused('app.unauthorized')], [200, { csrf: 'C', user: other, expires_at: 1 }], [200, { csrf: 'D', user: other, expires_at: 1 }]);
  let back = 0;
  let gone = 0;
  mine.onBack(() => back++);
  mine.onBack(() => gone++)();
  await assert.rejects(mine.call('a.b'));
  await s.signIn('ana', 'p', '');
  assert.deepEqual([back, gone], [1, 0]);
  await assert.rejects(mine.call('a.b'));
  await s.signIn('ana', 'p', '');
  await s.signIn('ana', 'p', '');
  assert.equal(back, 1);
});

test('work does not go on for a person who must change their passphrase first', async () => {
  const { s, mine } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user: { ...user, must_change: true }, expires_at: 1 }]);
  let back = 0;
  mine.onBack(() => back++);
  await assert.rejects(mine.call('a.b'));
  await s.signIn('ana', 'p', '');
  assert.equal(back, 0);
});

test('a late refusal of the session before does not end the one there is', async () => {
  const { s, h, made, mine } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user, expires_at: 1 }], [200, {}]);
  let lost = 0;
  s.onLost(() => lost++);
  const old = mine.put('/v1/drive/upload/T', { size: 1 }); // sent with A
  await assert.rejects(mine.call('a.b'));
  await s.signIn('ana', 'p', '');
  made[0].answer(401, refused('app.unauthorized'));
  await assert.rejects(old.done, { status: 401 });
  await mine.call('a.b');
  assert.equal(lost, 1);
  assert.equal(h.asked.at(-1).csrf, 'B');
});

test('the session says which applications there are', async () => {
  const s = new Session(host([200, { csrf: 'T', user, apps: ['drive'], expires_at: 1 }]).fetch);
  assert.deepEqual((await s.state()).apps, ['drive']);
});

test('a token that another tab\'s sign-in has made useless brings the sign-in', async () => {
  const { s, mine } = await sending([403, refused('app.cross_origin')], [200, { csrf: 'B', user, expires_at: 1 }]);
  let lost = 0;
  s.onLost(() => lost++);
  await assert.rejects(mine.call('a.b'), { status: 403 });
  assert.equal(lost, 1);
  await s.signIn('ana', 'p', '');
});

test('what a page asks after its person has gone is refused, and never sent as another', async () => {
  const other = { ...user, id: 8, name: 'ben' };
  const { s, h, made, mine } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user: other, expires_at: 1 }], [200, { ok: 1 }]);
  let lost = 0;
  s.onLost(() => lost++);
  await assert.rejects(mine.post('/v1/mail/draft', { text: 'private' }), { status: 401 });
  await s.signIn('ben', 'p', ''); // over ana's page, which is taken down only now
  const sent = h.asked.length;
  await assert.rejects(mine.post('/v1/mail/draft', { text: 'private' }), { status: 401, name: 'app.unauthorized' });
  await assert.rejects(mine.call('drive.list'), { name: 'app.unauthorized' });
  const up = mine.put('/v1/mail/upload', { size: 1 });
  up.stop();
  await assert.rejects(up.done, { name: 'app.unauthorized' });
  assert.deepEqual([h.asked.length, made.length, lost], [sent, 0, 1]); // and ben's session is not told to be over
  assert.deepEqual(await s.mine().call('drive.list'), { ok: 1 });
});

test('before a person signs out their page keeps what it has, and it is known when it can not', async () => {
  const { s, mine } = await sending([200, { id: 'd1' }], [200, { id: 'd2' }], [204]);
  const off = mine.onOut(() => { throw new Error('a file is still going up'); });
  assert.equal(await s.parting(), false);
  off();
  mine.onOut(() => mine.post('/v1/mail/draft', { text: 'the last words' }));
  assert.equal(await s.parting(), true);
  mine.onOut(() => new Promise(() => {}));
  assert.equal(await s.parting(5), false); // nobody waits for ever
  await s.signOut();
  assert.equal(await s.parting(5), true); // it was that person's
});

/** A clock that a test moves, with its timers. */
function hands() {
  const due = new Map();
  let at = 1_000_000, n = 0;
  return {
    now: () => at,
    after: (ms, fn) => (due.set(++n, { at: at + ms, fn }), n),
    cancel: (t) => due.delete(t),
    waiting: () => due.size,
    sleep(ms) { // a computer's: the time goes on, and no timer does
      at += ms;
      for (const d of due.values()) d.at += ms;
    },
    go(ms) {
      at += ms;
      for (const [t, d] of [...due]) if (d.at <= at) { due.delete(t); d.fn(); }
    },
  };
}
const opened = (o = {}) => [200, { csrf: 'A', user, expires_at: 1, idle_for: 900, ...o }];

test('a page that covers itself is told of the end when the idle time is over, and asks nothing for it', async () => {
  const c = hands(), h = host(opened(), [200, {}], [403, refused('x.denied')], opened({ csrf: 'B' }), [200, {}]);
  const s = new Session(h.fetch, undefined, c);
  let lost = 0;
  s.onLost(() => lost++);
  s.coverWhenIdle();
  await s.signIn('ana', 'p', '');
  c.go(600_000);
  await s.mine().call('a.b'); // each call that is answered begins it anew, a refusal too
  c.go(600_000);
  await assert.rejects(s.mine().call('a.b'));
  c.go(899_999);
  assert.deepEqual([lost, c.waiting()], [0, 1]);
  c.go(1);
  assert.deepEqual([lost, c.waiting(), h.asked.length], [1, 0, 3]);
  c.go(9_000_000);
  s.lookIdle();
  assert.equal(lost, 1); // told once
  await s.signIn('ana', 'p', ''); // and the next session has its own time
  c.go(899_999);
  assert.equal(lost, 1);
  await s.mine().call('a.b');
  assert.equal(h.asked.at(-1).csrf, 'B');
});

test('a computer that slept is looked at as it wakes, and a call with no answer is no use of the session', async () => {
  const c = hands(), h = host(opened());
  const s = new Session(h.fetch, undefined, c);
  let lost = 0;
  s.onLost(() => lost++);
  s.coverWhenIdle();
  await s.state();
  c.sleep(600_000);
  s.lookIdle();
  assert.equal(lost, 0);
  await assert.rejects(s.mine().call('a.b'), { name: 'app.no_answer' });
  c.sleep(300_000);
  s.lookIdle();
  assert.equal(lost, 1);
});

test('a computer that slept with the page in front is looked at soon after it wakes, with no word of the browser', async () => {
  const c = hands(), h = host(opened());
  const s = new Session(h.fetch, undefined, c);
  let lost = 0;
  s.onLost(() => lost++);
  s.coverWhenIdle();
  await s.state();
  for (let i = 0; i < 20; i++) c.go(15_000); // five minutes in front of it
  c.sleep(7_200_000);
  assert.deepEqual([lost, c.waiting()], [0, 1]);
  c.go(15_000);
  assert.deepEqual([lost, c.waiting(), h.asked.length], [1, 0, 1]);
});

test('a page that does not cover itself, a host that says no time, and one signed out are told nothing', async () => {
  for (const [covers, o, out] of [[false, {}, false], [true, { idle_for: undefined }, false], [true, {}, true]]) {
    const c = hands(), s = new Session(host(opened(o), [204]).fetch, undefined, c);
    let lost = 0;
    s.onLost(() => lost++);
    if (covers) s.coverWhenIdle();
    await s.signIn('ana', 'p', '');
    if (out) await s.signOut();
    c.go(90_000_000);
    s.lookIdle();
    assert.equal(lost, 0);
  }
});
