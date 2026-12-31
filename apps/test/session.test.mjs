import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Session } from '../src/lib/session.js';
import { say } from '../src/lib/words.js';

const user = { name: 'ana', role: 'member', must_change: false };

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
  const h = host([200, { user, expires_at: 1 }], [200, { csrf: 'T' }], [200, { result: { ok: 1 } }]);
  const s = new Session(h.fetch);
  assert.deepEqual(await s.state(), user);
  assert.deepEqual(await s.call('drive.list', { folder: 0 }), { ok: 1 });
  assert.deepEqual(h.asked.map((a) => [a.method, a.path, a.csrf]), [
    ['GET', '/v1/session', undefined], ['POST', '/v1/session/csrf', undefined], ['POST', '/v1/call/drive.list', 'T']]);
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
  const h = host([200, { csrf: 'A', user, expires_at: 1 }], [403, refused('drive.denied')], [401, refused('app.unauthorized')], [401, refused('app.unauthorized')]);
  const s = new Session(h.fetch);
  let lost = 0;
  s.onLost(() => lost++);
  await s.signIn('ana', 'p', '');
  await assert.rejects(s.call('a.b'), { name: 'drive.denied', status: 403 });
  assert.equal(lost, 0);
  await assert.rejects(s.call('a.b'), { status: 401 });
  await assert.rejects(s.call('a.b'), { status: 401 });
  assert.equal(lost, 1);
  assert.equal(h.asked[3].csrf, undefined);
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
