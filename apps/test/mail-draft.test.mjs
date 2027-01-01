import assert from 'node:assert/strict';
import test from 'node:test';
import { Draft, mostFile, mostText, passedOn } from '../src/mail/draft.js';

const refusal = (name, status = 400) => Object.assign(new Error(name), { name, status });

// A mailbox that keeps drafts as the mail page's process does: a new one in place of the one before.
function mailbox() {
  const b = { drafts: new Map(), sent: [], calls: [], n: 0, fail: {}, uploads: [] };
  b.call = async (name, q) => {
    b.calls.push([name, structuredClone(q)]);
    await null;
    const e = b.fail[name]?.shift();
    if (e) throw e;
    if (name === 'draft') {
      if (q.replaces && b.sent.includes(q.replaces)) throw refusal('mail.not_a_draft', 409);
      if (q.replaces && !b.drafts.has(q.replaces)) throw refusal('mail.no_message', 404);
      for (const f of q.files) if (f.message && !['other', 'm1'].includes(f.message) && !b.drafts.get(f.message)?.files[f.file]) throw refusal('mail.no_message', 404);
      const id = `d${++b.n}`;
      b.drafts.set(id, q);
      b.drafts.delete(q.replaces);
      return { id };
    }
    if (name === 'send') {
      if (b.sent.includes(q.id)) throw refusal('mail.not_a_draft', 409);
      b.sent.push(q.id);
      b.out = b.drafts.get(q.id);
      b.drafts.delete(q.id);
      const lost = b.fail.sent?.shift();
      if (lost) throw lost;
      const missed = b.missed?.shift();
      if (missed?.all) {
        b.sent.pop();
        if (missed.draft) b.drafts.set(q.id, b.out);
        return { sent: false, draft: missed.draft, filed: false, missed: missed.all };
      }
      return { sent: true, draft: false, filed: true, missed: missed ?? [] };
    }
    if (name === 'delete') for (const id of q.ids) b.drafts.delete(id);
    return { done: true };
  };
  b.put = (path, file, on) => {
    const up = { path, file, on, stopped: false };
    up.done = new Promise((resolve, reject) => Object.assign(up, { resolve, reject }));
    b.uploads.push(up);
    return { done: up.done, stop: () => (up.stopped = true) };
  };
  return b;
}
const file = (name, size = 10) => ({ name, size });
const settled = () => new Promise((r) => setTimeout(r));

test('a draft is saved in place of the one before, one save after the other', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put);
  assert.equal(d.dirty, false);
  await d.save();
  assert.equal(b.calls.length, 0); // nothing was written
  d.write('text', 'one');
  const first = d.save();
  while (!b.calls.length) await null; // it is on its way
  d.write('text', 'two');
  const second = d.save();
  assert.equal(b.calls.length, 1); // and the next waits for it
  await Promise.all([first, second]);
  assert.deepEqual([...b.drafts.values()].map((q) => q.text), ['two']);
  assert.deepEqual(b.calls.map((c) => c[1].replaces), ['', 'd1']);
  await d.save();
  assert.equal(b.calls.length, 2); // nothing new
});

test('what does not read as an address is left out of a draft, and keeps it from being sent', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { to: 'ben@example.com, ana.example.com', subject: 'a\nBcc: x@example.com', text: 'x\0y' });
  d.write('cc', 'noa@example.com');
  await d.save();
  const q = b.calls[0][1];
  assert.deepEqual([q.to, q.cc], [[{ address: 'ben@example.com' }], [{ address: 'noa@example.com' }]]);
  assert.equal(q.subject, 'a Bcc: x@example.com');
  assert.equal(q.text, 'xy');
  await assert.rejects(d.send(), (e) => e.key === 'bad_address' && e.values.address === 'ana.example.com');
  assert.equal(b.sent.length, 0);
  d.write('to', '');
  d.write('cc', ' ');
  await assert.rejects(d.send(), (e) => e.key === 'nobody');
});

test('files go up when they are chosen, and are the draft\'s after a save', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { to: 'ben@example.com' });
  assert.equal(d.attach([file('a.txt'), file('b.txt')]), null);
  assert.equal(b.uploads[0].path, '/v1/mail/upload');
  await assert.rejects(d.send(), (e) => e.key === 'files_going');
  b.uploads[1].resolve({ upload: 'u2' });
  await settled();
  await d.save(); // the first is not there yet, and is not waited for
  assert.deepEqual(b.calls.at(-1)[1].files, [{ upload: 'u2', name: 'b.txt' }]);
  b.uploads[0].resolve({ upload: 'u1' });
  await settled();
  await d.send();
  assert.deepEqual(b.out.files, [{ upload: 'u1', name: 'a.txt' }, { message: 'd1', file: 0 }]); // in the order they are shown
});

test('a file that is too large, one too many, or taken out on its way', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put);
  assert.equal(d.attach([file('big', mostFile + 1)]).key, 'file_too_large');
  assert.equal(d.attach([file('a', mostFile), file('b', mostFile)]).key, 'all_too_large');
  assert.equal(d.files.length, 1);
  d.takeOut(d.files[0]);
  assert.equal(b.uploads[0].stopped, true);
  b.uploads[0].reject(refusal('app.stopped', 0));
  await settled();
  assert.deepEqual(d.files, []);
  assert.equal(d.attach(Array.from({ length: 26 }, (_, i) => file(`f${i}`))).key, 'too_many_files');
  b.uploads.at(-1).reject(refusal('mail.busy', 503));
  await settled();
  assert.equal(d.files.at(-1).error.name, 'mail.busy');
});

test('a send whose answer was lost is asked again, and goes out once', async () => {
  const b = mailbox();
  b.fail.sent = [refusal('app.no_answer', 0)];
  const d = new Draft(b.call, b.put, { to: 'ben@example.com', text: 'hi' });
  await assert.rejects(d.send(), (e) => e.name === 'app.no_answer');
  assert.deepEqual(await d.send(), { filed: true, missed: [] });
  assert.equal(b.sent.length, 1);
});

test('what is changed after it went out unseen is a new message, and is not lost', async () => {
  const b = mailbox();
  b.fail.sent = [refusal('app.no_answer', 0)];
  const d = new Draft(b.call, b.put, { to: 'ben@example.com', text: 'hi' });
  await assert.rejects(d.send());
  d.write('text', 'hi, and more');
  await assert.rejects(d.save(), (e) => e.key === 'was_sent');
  assert.equal(d.dirty, true);
  await d.save();
  assert.equal([...b.drafts.values()][0].text, 'hi, and more');
});

test('a draft deleted elsewhere, and a file the mail server let go, are said and not lost in silence', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { text: 'a' });
  d.write('text', 'ab');
  await d.save();
  b.drafts.clear();
  d.write('text', 'abc');
  await assert.rejects(d.save(), (e) => e.key === 'draft_gone');
  await d.save();
  assert.equal(b.drafts.size, 1);

  d.attach([file('a.txt')]);
  b.uploads[0].resolve({ upload: 'old' });
  await settled();
  b.fail.draft = [refusal('mail.file_gone', 410)];
  await assert.rejects(d.save(), (e) => e.key === 'files_gone');
  d.write('to', 'ben@example.com');
  await assert.rejects(d.send(), (e) => e.key === 'files_failed');
  d.takeOut(d.files[0]);
  await d.send();
  assert.equal(b.sent.length, 1);
});

test('a text longer than a draft takes is said, by its bytes', async () => {
  const d = new Draft(mailbox().call);
  d.write('text', '가'.repeat(mostText / 3 + 1));
  await assert.rejects(d.save(), (e) => e.key === 'too_long');
});

test('deleting waits for the save that runs, and deletes what it made', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put);
  d.write('text', 'a');
  d.save();
  await d.drop();
  assert.equal(b.drafts.size, 0);
  assert.equal(d.dirty, false);
});

test('a message passed on has its files before anything is changed in it', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { subject: 'Fwd: x', files: [{ message: 'other', file: 2, name: 'a.pdf', size: 5 }] });
  assert.equal(d.dirty, true);
  await d.save();
  assert.deepEqual(b.calls[0][1].files, [{ message: 'other', file: 2 }]);
  const kept = new Draft(b.call, b.put, { id: 'd1', text: 'x', files: [{ message: 'd1', file: 0, name: 'a.pdf', size: 5 }] });
  assert.equal(kept.dirty, false); // a draft that was opened is as the mailbox has it
});

test('what is written until it goes out is in it', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { to: 'ben@example.com' });
  d.write('text', 'Yes');
  const sent = d.send();
  while (!b.calls.length) await null; // the save is on its way
  d.write('text', 'Yes, but not before Monday');
  await sent;
  assert.equal(b.out.text, 'Yes, but not before Monday');
  assert.equal(b.sent.length, 1);
});

test('an address that is left out of what is kept is known', async () => {
  const b = mailbox();
  const d = new Draft(b.call, b.put, { to: 'ben@example.com' });
  assert.equal(d.leftOut, '');
  d.write('cc', 'ana.example.com');
  await d.save();
  assert.equal(d.leftOut, 'ana.example.com');
  assert.deepEqual(b.calls[0][1].cc, []);
});

test('a message goes along whole when its text and its files do not hold all of it', async () => {
  const m = { id: 'm1', subject: 'Re: a/b\u202E\n', text: 'hi', html: true, cut: false, more_files: false, size: 9, files: [{ name: '', size: 5 }] };
  assert.deepEqual(passedOn(m, 'unnamed', 'Message'), { whole: false, files: [{ message: 'm1', file: 0, name: 'unnamed', size: 5 }] });
  const whole = { whole: true, files: [{ message: 'm1', whole: true, name: 'Re: a b.eml', size: 9 }] };
  for (const how of [{ text: ' \n' }, { cut: true }, { more_files: true }, { files: Array(26).fill({ name: 'x', size: 1 }) }]) assert.deepEqual(passedOn({ ...m, ...how }, 'unnamed', 'Message'), whole);
  assert.equal(passedOn({ ...m, text: '', subject: '' }, 'unnamed', 'Message').files[0].name, 'Message.eml');
  assert.ok(new TextEncoder().encode(passedOn({ ...m, text: '', subject: '😀'.repeat(200) }, '', '').files[0].name).length <= 255);
  assert.equal(passedOn({ ...m, text: '', html: false }, 'unnamed', 'Message').whole, false); // empty, and nothing is hidden

  const b = mailbox();
  const d = new Draft(b.call, b.put, { files: whole.files });
  await d.save();
  assert.deepEqual(b.calls[0][1].files, [{ message: 'm1', whole: true, name: 'Re: a b.eml' }]);
  d.write('text', 'see the file');
  await d.save();
  assert.deepEqual(b.calls[1][1].files, [{ message: 'd1', file: 0 }]); // the draft's own by now
});

test('a message that went to nobody is not said to be sent, and can be sent again', async () => {
  const b = mailbox();
  const a = (address, later = false) => ({ address, later });
  b.missed = [{ all: [a('bne@example.com'), a('noa@example.com', true)], draft: true }, { all: [a('noa@example.com', true)], draft: false }, [a('noa@example.com')]];
  const d = new Draft(b.call, b.put, { to: 'bne@example.com, noa@example.com', text: 'hi' });
  await assert.rejects(d.send(), (e) => e.key === 'refused' && e.values.who === 'bne@example.com');
  assert.equal(d.id, 'd1'); // the draft is as it was
  d.write('to', 'ben@example.com, noa@example.com');
  await assert.rejects(d.send(), (e) => e.key === 'refused_now' && e.values.who === 'noa@example.com');
  assert.deepEqual(await d.send(), { filed: true, missed: ['noa@example.com'] }); // as a new draft, since the one before is none
  assert.equal(b.sent.length, 1);
  assert.equal(b.out.text, 'hi');
});
