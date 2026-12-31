import test from 'node:test';
import assert from 'node:assert/strict';
import { about, address, system, systems } from '../src/drive/devices.js';
import words from '../src/drive/words/index.js';

const speech = { t: (key, v = {}) => [key, ...Object.values(v)].join(':'), date: (n) => `<${n}>` };

test('a device is told by what it opens, what it may do, and when it was used', () => {
  const d = { id: 1, name: 'x', folder: 0, write: true, made: 10, seen: 0, ends: 0 };
  assert.equal(about(d, speech, 100), 'dev_all · dev_writes · dev_unseen · dev_made:<10>');
  assert.equal(about({ ...d, folder: 4, folder_name: 'Docs', write: false, seen: 20, ends: 101 }, speech, 100), 'dev_only:Docs · dev_reads · dev_seen:<20> · dev_made:<10> · dev_ends:<101>');
  assert.equal(about({ ...d, folder: 4, ends: 100 }, speech, 100), 'dev_folder_gone · dev_writes · dev_unseen · dev_made:<10> · dev_ended:<100>');
});

test('the address is the host\'s, over TLS', () => assert.equal(address('files.example.com'), 'https://files.example.com/'));

test('each system has its steps, and a browser is on one of them', () => {
  for (const steps of Object.values(systems)) for (const step of steps) assert.ok(words.en[step], step);
  for (const [agent, is] of [['Mozilla/5.0 (X11; Linux x86_64)', 'linux'], ['Mozilla/5.0 (Macintosh; Intel Mac OS X)', 'mac'], ['Mozilla/5.0 (Windows NT 10.0)', 'windows'],
    ['Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)', 'phone'], ['Mozilla/5.0 (Linux; Android 16)', 'phone'], ['', 'linux']]) {
    assert.equal(system(agent), is, agent);
    assert.ok(systems[is]);
  }
});
