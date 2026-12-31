import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { test } from 'node:test';
import { languages, pick, Speech } from '../src/lib/speech.js';

const src = join(import.meta.dirname, '../src');
const all = readdirSync(src, { recursive: true }).map(String);
const folders = all.filter((f) => f.endsWith('words/index.js')).map((f) => join(src, f));
const values = (w) => [...new Set((typeof w === 'string' ? w : w.other).match(/\{\w+\}/g) ?? [])].sort().join();

test('every key has its words in all six languages, with the same values and every plural form', async () => {
  assert.ok(folders.length > 0);
  for (const f of folders) {
    const words = (await import(f)).default;
    assert.deepEqual(Object.keys(words).sort(), [...languages].sort(), f);
    for (const lang of languages) {
      assert.deepEqual(Object.keys(words[lang]).sort(), Object.keys(words.en).sort(), `${f}: ${lang}`);
      for (const [key, w] of Object.entries(words[lang])) {
        const at = `${f}: ${lang}: ${key}`;
        assert.equal(typeof w, typeof words.en[key], at);
        assert.equal(values(w), values(words.en[key]), at);
        for (const s of typeof w === 'string' ? [w] : Object.values(w)) assert.ok(s.trim(), at);
        if (typeof w === 'object') assert.deepEqual(Object.keys(w).sort(), new Intl.PluralRules(lang).resolvedOptions().pluralCategories.toSorted(), at);
      }
    }
  }
});

test('the pages use no key that has no words, and hold no words of their own', async () => {
  const known = new Set();
  for (const f of folders) for (const k of Object.keys((await import(f)).default.en)) known.add(k);
  for (const f of all.filter((x) => x.endsWith('.svelte'))) {
    const text = readFileSync(join(src, f), 'utf8');
    for (const [, key] of text.matchAll(/\bt\('([^']+)'/g)) assert.ok(known.has(key), `${f}: ${key}`);
    const page = text.replace(/<script>[\s\S]*?<\/script>/, '').replace(/<!--[\s\S]*?-->/g, '').replace(/\{(?:[^{}]|\{[^{}]*\})*\}/g, '');
    const left = page.replace(/<(?:"[^"]*"|[^>"])*>/g, ' ').replace(/AutoPanel/g, '').trim();
    assert.equal(left, '', f);
  }
});

test('the language is the first the browser asks for that there is', () => {
  for (const [wanted, is] of [[['ko-KR', 'en'], 'ko'], [['fr', 'es-MX', 'en'], 'es'], [['pt'], 'pt-BR'], [['PT-br'], 'pt-BR'], [['zh'], 'zh-CN'], [['en-GB'], 'en'], [['fr', 'de'], 'en'], [[], 'en'], [undefined, 'en']]) {
    assert.equal(pick(wanted), is, String(wanted));
  }
});

test('words take values, numbers and plurals as the language has them', () => {
  const words = { en: { files: { one: '{n} file in {where}', other: '{n} files in {where}' } }, es: { files: { one: '{n} archivo en {where}', many: '{n} de archivos en {where}', other: '{n} archivos en {where}' } } };
  const en = new Speech('en').with(words);
  assert.equal(en.t('files', { n: 1, where: 'A' }), '1 file in A');
  assert.equal(en.t('files', { n: 1200, where: '{n}' }), '1,200 files in {n}'); // a value is text: nothing in it is filled in
  assert.equal(new Speech('es').with(words).t('files', { n: 2, where: 'A' }), '2 archivos en A');
  assert.equal(en.t('sign_in'), 'Sign in');
  assert.equal(en.has('toString'), false);
  assert.equal(en.t('constructor'), 'constructor');
});

test('sizes and dates', () => {
  const { size } = new Speech('en');
  assert.deepEqual([0, 1, 1023, 1536, 5 * 2 ** 30, 700 * 2 ** 20].map(size), ['0 bytes', '1 byte', '1,023 bytes', '1.5 kB', '5 GB', '700 MB']);
  assert.match(new Speech('ko').date(1798642133), /2026/);
});

test('an application\'s own words say its own refusals', () => {
  const own = new Speech('en').with({ en: { 'error.drive.full': 'Your drive is full.' } });
  assert.equal(own.say({ name: 'drive.full', message: 'no room', wait: 0 }), 'Your drive is full.');
  assert.equal(own.say({ name: 'drive.new_one', message: 'something the page has no words for', wait: 1 }), 'Something the page has no words for. Try again in a second.');
});
