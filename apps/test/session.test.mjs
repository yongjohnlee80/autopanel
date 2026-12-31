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
  assert.deepEqual(await s.call('drive.list', { folder: 0 }), { ok: 1 });
  assert.deepEqual(h.asked.map((a) => [a.method, a.path, a.csrf]), [
    ['POST', '/v1/session/csrf', undefined], ['POST', '/v1/call/drive.list', 'T']]);
  for (const a of h.asked) assert.equal(a.o.credentials, 'same-origin');
});

test('no session is no error, and another failure is not taken for one', async () => {
  assert.equal(await new Session(host([401, refused('app.unauthorized')]).fetch).state(), null);
  await assert.rejects(new Session(host([500, refused('', 'internal error')]).fetch).state(), { status: 500 });
  await assert.rejects(new Session(host().fetch).state(), { status: 0, name: 'app.no_answer' });
});

test('a sign-in sends the three fields and no older token', async () => {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }], [200, { csrf: 'B', user, expires_at: 1 }], [200, {}]);
  const s = new Session(h.fetch);
  await s.signIn('ana', 'pass phrase', '123456');
  await s.signIn('ana', 'pass phrase', '');
  await s.call('x.y');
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
  await assert.rejects(s.call('a.b'), { name: 'drive.denied', status: 403 });
  await assert.rejects(s.call('a.b'), { name: 'auth.bad_login', status: 401 }); // a wrong old passphrase
  assert.equal(lost, 0);
  await assert.rejects(s.call('a.b'), { status: 401 });
  await assert.rejects(s.call('a.b'), { status: 401 });
  assert.equal(lost, 1);
  assert.equal(h.asked[4].csrf, undefined);
});

test('signing out forgets the token also when the host does not answer', async () => {
  const h = host([200, { csrf: 'A', user, expires_at: 1 }]);
  const s = new Session(h.fetch);
  await s.signIn('ana', 'p', '');
  await assert.rejects(s.signOut(), { status: 0 });
  assert.equal(h.asked[1].csrf, 'A');
  await assert.rejects(s.call('a.b'));
  assert.equal(h.asked[2].csrf, undefined);
});

test('what the page says of a refusal', async () => {
  const of = async (...a) => say(await new Session(host(a).fetch).call('a.b').catch((e) => e));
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
  return { s, h, made };
}

test('a file is sent with the token, tells how far it is, and gives its answer', async () => {
  const { s, made } = await sending();
  const told = [];
  const u = s.put('/v1/drive/upload/T', { size: 10 }, (...a) => told.push(a));
  const [r] = made;
  assert.deepEqual([r.sent.method, r.sent.path, r.sent['X-AP-CSRF'], r.sent.body], ['PUT', '/v1/drive/upload/T', 'A', { size: 10 }]);
  r.upload.onprogress({ loaded: 4, total: 10, lengthComputable: true });
  r.upload.onprogress({ loaded: 9, total: 0, lengthComputable: false });
  r.answer(200, { id: 7 });
  assert.deepEqual(await u.done, { id: 7 });
  assert.deepEqual(told, [[4, 10], [9, 10]]);
  assert.deepEqual(Object.keys(u).sort(), ['done', 'stop']);
  for (const bad of ['https://evil.example.net/v1/', '//evil.example.net/v1/', 'v1/x', '/other']) assert.throws(() => s.put(bad, { size: 1 }), TypeError);
  assert.equal(made.length, 1);
});

test('a file that is refused, stopped or cut off says which', async () => {
  const { s, made } = await sending();
  let lost = 0;
  s.onLost(() => lost++);
  const end = async (how, want) => {
    const u = s.put('/v1/drive/upload/T', { size: 1 });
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
  const { s } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user, expires_at: 1 }], [401, refused('app.unauthorized')], [200, { csrf: 'C', user: other, expires_at: 1 }], [200, { csrf: 'D', user: other, expires_at: 1 }]);
  let back = 0;
  let gone = 0;
  s.onBack(() => back++);
  s.onBack(() => gone++)();
  await assert.rejects(s.call('a.b'));
  await s.signIn('ana', 'p', '');
  assert.deepEqual([back, gone], [1, 0]);
  await assert.rejects(s.call('a.b'));
  await s.signIn('ana', 'p', '');
  await s.signIn('ana', 'p', '');
  assert.equal(back, 1);
});

test('work does not go on for a person who must change their passphrase first', async () => {
  const { s } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user: { ...user, must_change: true }, expires_at: 1 }]);
  let back = 0;
  s.onBack(() => back++);
  await assert.rejects(s.call('a.b'));
  await s.signIn('ana', 'p', '');
  assert.equal(back, 0);
});

test('a late refusal of the session before does not end the one there is', async () => {
  const { s, h, made } = await sending([401, refused('app.unauthorized')], [200, { csrf: 'B', user, expires_at: 1 }], [200, {}]);
  let lost = 0;
  s.onLost(() => lost++);
  const old = s.put('/v1/drive/upload/T', { size: 1 }); // sent with A
  await assert.rejects(s.call('a.b'));
  await s.signIn('ana', 'p', '');
  made[0].answer(401, refused('app.unauthorized'));
  await assert.rejects(old.done, { status: 401 });
  await s.call('a.b');
  assert.equal(lost, 1);
  assert.equal(h.asked.at(-1).csrf, 'B');
});

test('the session says which applications there are', async () => {
  const s = new Session(host([200, { csrf: 'T', user, apps: ['drive'], expires_at: 1 }]).fetch);
  assert.deepEqual((await s.state()).apps, ['drive']);
});

test('a token that another tab\'s sign-in has made useless brings the sign-in', async () => {
  const { s } = await sending([403, refused('app.cross_origin')], [200, { csrf: 'B', user, expires_at: 1 }]);
  let lost = 0;
  s.onLost(() => lost++);
  await assert.rejects(s.call('a.b'), { status: 403 });
  assert.equal(lost, 1);
  await s.signIn('ana', 'p', '');
});
