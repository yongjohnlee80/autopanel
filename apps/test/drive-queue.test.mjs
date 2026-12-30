import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Queue, State } from '../src/drive/queue.js';

const refusal = (status, name, wait = 0) => Object.assign(new Error(name), { status, name, wait });
const lost = () => refusal(0, 'app.no_answer');
const turn = () => new Promise((ok) => setImmediate(ok));

// Core plays the host: tickets, two places, and rows that say what became of each
// upload. cut decides, for each request, whether it arrives and whether its answer
// does; it is what a connection can do.
class Core {
  rows = new Map();
  names = new Set();
  kept = [];
  asked = [];
  places = 2;
  n = 0;
  cut = () => {}; // (what, param) -> undefined | 'before' | 'after' | an Error the host answers
  hold = null; // a promise the sending waits for

  async #through(what, param, fn) {
    this.asked.push([what, param]);
    const how = this.cut(what, param);
    await turn();
    if (how === 'before') throw lost();
    if (how instanceof Error) throw how;
    const got = await fn();
    if (how === 'after') throw lost();
    return got;
  }

  call = (verb, p) => this.#through(verb, p, () => {
    if (verb === 'drive.upload.begin') {
      if (!p.number && !p.file && this.names.has(p.name)) throw refusal(409, 'drive.name_taken');
      if ([...this.rows.values()].filter((r) => r.state === 'waiting' || r.state === 'sending').length >= this.places) throw refusal(503, 'drive.busy');
      const ticket = `t${++this.n}`;
      this.rows.set(ticket, { state: 'waiting', p });
      return { ticket };
    }
    const r = this.rows.get(p.ticket);
    if (!r) throw refusal(404, 'drive.not_found');
    if (verb === 'drive.upload.cancel' && r.state === 'waiting') r.state = 'not_kept';
    return r.state === 'kept' ? { state: 'kept', now: 'file', id: r.id, name: r.name } : { state: r.state };
  });

  put = (path, file, onProgress) => {
    const ticket = path.split('/').at(-1);
    let stop;
    const stopped = new Promise((_, no) => (stop = () => no(refusal(0, 'app.stopped'))));
    stopped.catch(() => {});
    const done = Promise.race([stopped, this.#through('PUT', ticket, async () => {
      const r = this.rows.get(ticket);
      if (r?.state !== 'waiting') throw refusal(404, 'drive.no_upload');
      r.state = 'sending';
      onProgress(1);
      if (this.hold) await this.hold;
      if (r.state !== 'sending') throw refusal(409, 'drive.stopped');
      return this.commit(ticket);
    })]);
    done.catch(() => {});
    return { done, stop };
  };

  commit(ticket) {
    const r = this.rows.get(ticket);
    const name = r.p.number && this.names.has(r.p.name) ? `${r.p.name} (2)` : (r.p.name ?? 'the file');
    Object.assign(r, { state: 'kept', id: r.p.file ?? 100 + this.n, name });
    this.names.add(name);
    this.kept.push(name);
    return { id: r.id, name, size: 1 };
  }

  count(what) {
    return this.asked.filter((a) => a[0] === what).length;
  }
}

function rig() {
  const core = new Core();
  let now = 0;
  const timers = [];
  const q = new Queue(core.call, core.put, () => {}, (fn, ms) => timers.push({ at: now + ms, fn }));
  const settle = async () => { for (let i = 0; i < 30; i++) await turn(); };
  // pass lets seconds go by, a timer at a time.
  const pass = async (s) => {
    const until = now + s * 1000;
    for (;;) {
      await settle();
      timers.sort((a, b) => a.at - b.at);
      if (!timers.length || timers[0].at > until) break;
      const t = timers.shift();
      now = t.at;
      t.fn();
    }
    now = until;
    await settle();
  };
  return { core, q, pass };
}
const file = (name, size = 1) => ({ name, size });
const states = (q) => q.files.map((f) => f.state).join();

test('files are sent two at a time, each once, under the name the core gives', async () => {
  const { core, q, pass } = rig();
  let go;
  core.hold = new Promise((ok) => (go = ok));
  assert.equal(q.add([file('a'), file('b'), file('c')], 7), 0);
  await pass(1);
  assert.equal(states(q), 'sending,sending,waiting');
  assert.ok(q.busy);
  assert.deepEqual(core.asked[0], ['drive.upload.begin', { folder: 7, name: 'a', number: undefined, size: 1 }]);
  go();
  await pass(1);
  assert.equal(states(q), 'done,done,done');
  assert.deepEqual([core.kept, core.count('PUT'), q.busy], [['a', 'b', 'c'], 3, false]);
  q.clear();
  assert.equal(q.files.length, 0);
});

test('a name that is taken asks, and holds up no other', async () => {
  const { core, q, pass } = rig();
  core.names.add('a').add('b').add('c');
  q.add([file('a'), file('b'), file('c'), file('d')], 0);
  await pass(1);
  assert.equal(states(q), 'asking,asking,asking,done');
  q.answer(q.files[0], 'replace', 42);
  q.answer(q.files[1], 'both');
  q.answer(q.files[2], 'skip');
  await pass(1);
  assert.equal(states(q), 'done,done,stopped,done');
  assert.deepEqual(core.asked.filter((a) => a[0] === 'drive.upload.begin').slice(-2).map((a) => a[1]), [{ file: 42, size: 1 }, { folder: undefined, name: 'b', number: true, size: 1 }]);
  assert.equal(q.files[1].outcome.name, 'b (2)');
  assert.ok(!q.files[0].outcome.apart);
});

test('a file to replace that is gone is asked for by its name once more', async () => {
  const { core, q, pass } = rig();
  core.names.add('a');
  q.add([file('a')], 0);
  await pass(1);
  core.cut = (what, p) => (p.file ? refusal(404, 'drive.not_found') : undefined);
  q.answer(q.files[0], 'replace', 42);
  await pass(1);
  assert.equal(states(q), 'asking');
});

test('one that was to replace a file and is another says so', async () => {
  const { core, q, pass } = rig();
  core.names.add('a');
  q.add([file('a')], 0);
  await pass(1);
  const commit = core.commit.bind(core);
  core.commit = (t) => ({ ...commit(t), id: 77 }); // the core made a new file: the other was removed meanwhile
  q.answer(q.files[0], 'replace', 42);
  await pass(1);
  assert.deepEqual([states(q), q.files[0].outcome.apart, q.files[0].outcome.id], ['done', true, 77]);
});

// Every place where a connection can break: the file is kept once in the end, and
// it is never said to have failed on the way.
for (const [what, cuts] of Object.entries({
  'begin, before it arrives': [['drive.upload.begin', 'before']],
  'begin, its answer': [['drive.upload.begin', 'after']],
  'the bytes, before the claim': [['PUT', 'before']],
  'the answer to the bytes': [['PUT', 'after']],
  'the answer to the bytes, and to the question': [['PUT', 'after'], ['drive.upload.get', 'before'], ['drive.upload.get', 'after']],
  'the bytes twice': [['PUT', 'before'], ['PUT', 'before']],
  'the bytes, and then the answer': [['PUT', 'before'], ['PUT', 'after']],
})) {
  test(`the connection breaks at: ${what}`, async () => {
    const { core, q, pass } = rig();
    const left = [...cuts], seen = new Set();
    core.cut = (w) => {
      const i = left.findIndex((c) => c[0] === w);
      return i < 0 ? undefined : left.splice(i, 1)[0][1];
    };
    q.add([file('a')], 0);
    for (let i = 0; i < 200; i++) {
      seen.add(q.files[0].state);
      await pass(1);
    }
    assert.equal(states(q), 'done');
    assert.deepEqual([core.kept, left.length], [['a'], 0]);
    for (const s of [State.failed, State.unknown, State.stopped]) assert.ok(!seen.has(s), s);
  });
}

test('a lost answer while the sender lives is asked about until it is known', async () => {
  const { core, q, pass } = rig();
  let go;
  core.hold = new Promise((ok) => (go = ok));
  q.add([file('a')], 0);
  await pass(1);
  core.put = null;
  q.files[0].abort(); // the page's end of the connection breaks; the host's sender goes on
  await pass(20);
  assert.equal(states(q), 'settling');
  go();
  await pass(40);
  assert.deepEqual([states(q), core.count('PUT'), core.kept], ['done', 1, ['a']]);
});

test('an upload that is known to be over is said to have failed, and is sent again only on the member\'s word', async () => {
  const { core, q, pass } = rig();
  core.cut = (w) => (w === 'PUT' ? refusal(503, 'drive.failed') : undefined);
  q.add([file('a')], 0);
  await pass(120);
  assert.deepEqual([states(q), q.files[0].error.name, core.count('PUT'), core.count('drive.upload.get')], ['failed', 'drive.failed', 1, 0]);
  core.cut = () => {};
  core.rows.clear();
  q.again(q.files[0]);
  await pass(1);
  assert.deepEqual([states(q), core.kept], ['done', ['a']]);
});

test('one that the core gave up is failed once the core says so, not before', async () => {
  const { core, q, pass } = rig();
  core.cut = (w, p) => {
    if (w !== 'PUT') return undefined;
    core.rows.get(p).state = 'sending';
    return lost();
  };
  q.add([file('a')], 0);
  await pass(60);
  assert.equal(states(q), 'settling');
  core.rows.get('t1').state = 'not_kept';
  await pass(60);
  assert.deepEqual([states(q), core.count('PUT')], ['failed', 1]);
});

test('a ticket that ran out is asked about, then begun again once; a second time it has failed', async () => {
  const { core, q, pass } = rig();
  let outs = 2;
  core.cut = (w, p) => {
    if (w === 'PUT' && outs-- > 0) core.rows.get(p).state = 'not_kept'; // its 15 minutes are over
  };
  q.add([file('a')], 0);
  await pass(5);
  assert.deepEqual([states(q), core.count('drive.upload.begin'), core.count('drive.upload.get')], ['failed', 2, 2]);
  outs = 1;
  q.again(q.files[0]);
  await pass(5);
  assert.deepEqual([states(q), core.kept], ['done', ['a']]);
});

test('a spent ticket whose first sender kept the file begins nothing again', async () => {
  const { core, q, pass } = rig();
  let first = true;
  core.cut = (w, p) => {
    if (w !== 'PUT' || !first) return undefined;
    first = false;
    core.commit(p); // the PUT that broke arrived after all
    return undefined; // and this one, with the same ticket, is told: no such upload
  };
  q.add([file('a')], 0);
  await pass(5);
  assert.deepEqual([states(q), core.kept, core.count('drive.upload.begin')], ['done', ['a'], 1]);
});

test('one that the core has forgotten is in doubt, and is neither kept nor failed', async () => {
  const { core, q, pass } = rig();
  core.cut = (w, p) => (w === 'PUT' ? (core.rows.delete(p), lost()) : undefined);
  q.add([file('a')], 0);
  await pass(60);
  assert.deepEqual([states(q), core.count('PUT'), q.busy], ['unknown', 1, false]);
});

test('the host\'s limit holds the whole queue, and what has a ticket goes first', async () => {
  const { core, q, pass } = rig();
  let limits = 2;
  core.cut = (w) => (w === 'PUT' && limits-- > 0 ? refusal(429, 'api.rate', 10) : undefined);
  q.add(['a', 'b', 'c'].map((n) => file(n)), 0);
  await pass(1);
  const asked = core.asked.length;
  await pass(8);
  assert.equal(core.asked.length, asked); // nothing at all while it is held
  assert.equal(states(q), 'waiting,waiting,waiting');
  await pass(2);
  assert.equal(states(q), 'done,waiting,waiting');
  await pass(3);
  assert.equal(states(q), 'done,done,waiting'); // three seconds between two
  await pass(3);
  assert.equal(states(q), 'done,done,done');
  assert.deepEqual(core.asked.slice(asked, asked + 2), [['PUT', 't1'], ['PUT', 't2']]);
  assert.equal(core.count('drive.upload.begin'), 3);
});

test('a question that meets the host\'s limit is asked again after it', async () => {
  const { core, q, pass } = rig();
  let one = true;
  core.cut = (w) => (w === 'PUT' ? 'after' : w === 'drive.upload.get' && one ? ((one = false), refusal(429, 'api.rate', 10)) : undefined);
  q.add([file('a')], 0);
  await pass(5);
  assert.equal(states(q), 'settling');
  await pass(6);
  assert.equal(states(q), 'done');
});

test('no place at the host: it waits longer each time, and is not failed', async () => {
  const { core, q, pass } = rig();
  core.places = 0;
  q.add([file('a')], 0);
  await pass(100);
  assert.equal(core.count('drive.upload.begin'), 6); // at 0, 5, 15, 35, 65 and 95 seconds
  core.places = 2;
  await pass(31);
  assert.equal(states(q), 'done');
});

test('a session that ends holds everything until the same person is back, and what was sent is asked about first', async () => {
  const { core, q, pass } = rig();
  let ended = false;
  core.cut = (w, p) => {
    if (w === 'PUT' && !ended && core.n === 1) {
      ended = true;
      core.commit(p); // it was kept, and its answer was the session's end
      return refusal(401, 'app.unauthorized');
    }
    return ended && ended !== 'back' ? refusal(401, 'app.unauthorized') : undefined;
  };
  q.add([file('a')], 0);
  await pass(1);
  q.add([file('b')], 0);
  const asked = core.asked.length;
  await pass(300);
  assert.deepEqual([states(q), core.asked.length], ['settling,waiting', asked]);
  ended = 'back';
  q.back();
  await pass(1);
  assert.deepEqual([states(q), core.kept, core.asked[asked][0]], ['done,done', ['a', 'b'], 'drive.upload.get']);
});

test('one that is stopped is never sent again, and says so when it was kept all the same', async () => {
  for (const [how, want, puts] of [['before its claim', 'stopped', 1], ['after its commit', 'done', 1], ['while it waits', 'stopped', 0], ['at its begin', 'stopped', 0], ['while it rests with a ticket', 'stopped', 1]]) {
    const { core, q, pass } = rig();
    let go;
    core.hold = new Promise((ok) => (go = ok));
    if (how === 'before its claim') core.cut = (w) => (w === 'PUT' ? (q.stop(q.files[0]), 'before') : undefined);
    if (how === 'at its begin') core.cut = (w) => { if (w === 'drive.upload.begin') queueMicrotask(() => q.stop(q.files[0])); };
    if (how === 'while it waits') core.places = 0;
    if (how === 'while it rests with a ticket') core.cut = (w) => (w === 'PUT' ? 'before' : undefined);
    q.add([file('a')], 0);
    await pass(1);
    if (how === 'after its commit') {
      go();
      core.commit('t1');
    }
    q.stop(q.files[0]);
    await pass(600);
    assert.deepEqual([states(q), core.count('PUT')], [want, puts], how);
  }
});

test('more files than a tab holds are refused with their number', () => {
  const { core, q } = rig();
  core.places = 0;
  assert.equal(q.add(Array.from({ length: 510 }, (_, i) => file(`f${i}`)), 0), 10);
  assert.equal(q.add([file('one more')], 0), 0); // two of the 500 are on their way
  assert.equal(q.add([file('x'), file('y'), file('z')], 0), 2); // one place is left
});

test('one that is stopped while it waits to be sent again is asked about: its first bytes may have arrived', async () => {
  const { core, q, pass } = rig();
  core.cut = (w) => (w === 'PUT' ? 'before' : undefined);
  q.add([file('a')], 0);
  await pass(1);
  assert.deepEqual([states(q), q.files[0].ticket], ['waiting', 't1']);
  core.commit('t1');
  q.stop(q.files[0]);
  await pass(1);
  assert.deepEqual([states(q), core.count('PUT')], ['done', 1]);
});

test('one that is stopped as the host\'s limit is met is not sent after it', async () => {
  const { core, q, pass } = rig();
  core.cut = (w) => {
    if (w !== 'PUT') return undefined;
    q.files[0].stopped = true; // the member's word and the host's cross
    return refusal(429, 'api.rate', 2);
  };
  q.add([file('a')], 0);
  await pass(60);
  assert.deepEqual([states(q), core.count('PUT')], ['stopped', 1]);
});

test('after a hold the one that has a ticket goes before those that came earlier', async () => {
  const { core, q, pass } = rig();
  core.names.add('a');
  let one = true;
  core.cut = (w) => (w === 'PUT' && one ? ((one = false), refusal(429, 'api.rate', 10)) : undefined);
  q.add([file('a'), file('b')], 0);
  await pass(1);
  assert.equal(states(q), 'asking,waiting');
  q.answer(q.files[0], 'both');
  const asked = core.asked.length;
  await pass(15);
  assert.deepEqual(core.asked.slice(asked, asked + 2).map((a) => a[0]), ['PUT', 'drive.upload.begin']);
  assert.equal(states(q), 'done,done');
});

test('a session that ended before anything was begun asks for nothing until the person is back', async () => {
  const { core, q, pass } = rig();
  let ended = true;
  core.cut = () => (ended ? refusal(401, 'app.unauthorized') : undefined);
  q.add([file('a')], 0);
  await pass(300);
  assert.deepEqual([states(q), core.asked.length], ['waiting', 1]);
  ended = false;
  q.back();
  await pass(1);
  assert.equal(states(q), 'done');
});

test('no place in the host\'s process: that ticket is spent, and another is asked for without a question', async () => {
  const { core, q, pass } = rig();
  let one = true;
  core.cut = (w, p) => {
    if (w !== 'PUT' || !one) return undefined;
    one = false;
    core.rows.get(p).state = 'not_kept';
    return refusal(503, 'drive.busy', 5);
  };
  q.add([file('a')], 0);
  await pass(10);
  assert.deepEqual([states(q), core.count('drive.upload.begin'), core.count('drive.upload.get'), core.count('PUT')], ['done', 2, 0, 2]);
});

test('the queue goes at a pace once it has met the host\'s limit, and at its own again once it was empty', async () => {
  const { core, q, pass } = rig();
  let budget = 20, refused = 0;
  core.cut = () => (budget-- > 0 ? undefined : (refused++, refusal(429, 'api.rate', 1)));
  q.add(Array.from({ length: 40 }, (_, i) => file(`f${i}`)), 0);
  for (let s = 0; s < 150; s++) { // a request a second comes back, as at the gate
    await pass(1);
    budget = Math.min(20, Math.max(0, budget) + 1);
  }
  assert.deepEqual([core.kept.length, q.busy], [40, false]);
  assert.ok(refused <= 6, `${refused} were refused`);
  budget = 20;
  q.add([file('x'), file('y'), file('z')], 0);
  await pass(1);
  assert.equal(core.kept.length, 43);
});

test('a stop ends the ticket: bytes that come after it are not kept, and its place is free', async () => {
  const { core, q, pass } = rig();
  let arrive;
  const way = new Promise((ok) => (arrive = ok));
  const put = core.put;
  core.places = 1;
  const slow = new Queue(core.call, (path, f, onProgress) => {
    let stop;
    const stopped = new Promise((_, no) => (stop = () => no(refusal(0, 'app.stopped'))));
    stopped.catch(() => {});
    const late = way.then(() => put(path, f, onProgress).done); // what left the page before it was stopped
    late.catch(() => {});
    return { done: Promise.race([stopped, late]), stop };
  }, () => {}, () => {});
  slow.add([file('a')], 0);
  await pass(1);
  slow.stop(slow.files[0]);
  await pass(1);
  assert.equal(slow.files[0].state, State.stopped);
  arrive();
  await pass(1);
  assert.deepEqual([core.kept, core.count('PUT')], [[], 1]);
  q.add([file('b')], 0); // the one place
  await pass(1);
  assert.deepEqual(core.kept, ['b']);
});

test('a hold is five seconds at least, whatever the host says of the next request', async () => {
  const { core, q, pass } = rig();
  let one = true;
  core.cut = () => (one ? ((one = false), refusal(429, 'api.rate', 1)) : undefined);
  q.add([file('a')], 0);
  await pass(4);
  assert.equal(core.asked.length, 1);
  await pass(2);
  assert.equal(states(q), 'done');
});
