// THE BUNDLE'S CHECK, run by every build of it: nothing in it is of a kind
// the applications' policy blocks, or the serving process does not serve. A
// page that broke a rule would fail in a browser, on a host, after a release.
//
//   script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' blob:; connect-src 'self'
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { extname, join, relative } from 'node:path';
import { pathToFileURL } from 'node:url';

const types = new Set(['.html', '.js', '.css', '.svg', '.png', '.webp', '.ico', '.woff2', '.txt']); // host/site/apps.go, appTypes
const most = 600 * 1024;

export function faults(dir) {
  const out = [];
  let total = 0;
  const files = readdirSync(dir, { recursive: true }).map(String).filter((f) => statSync(join(dir, f)).isFile());
  if (!files.includes('index.html')) out.push('index.html: there is no first page');
  const has = (url) => files.includes(url.slice(1).split(/[?#]/)[0]);
  for (const f of files) {
    const bad = (what) => out.push(`${relative('.', f)}: ${what}`);
    const ext = extname(f);
    if (f.split(/[\\/]/).some((p) => p.startsWith('.'))) bad('a hidden name is not served');
    if (!types.has(ext)) bad('a type that is not served');
    const text = readFileSync(join(dir, f), 'utf8');
    total += statSync(join(dir, f)).size;
    if (ext === '.html' || ext === '.svg') {
      for (const [tag, attrs, body] of text.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
        if (ext === '.svg' || body.trim() || !/\ssrc="\/[^/"][^"]*"/.test(attrs)) bad(`a script that is not a file of the bundle: ${tag.slice(0, 80)}`);
      }
      if (/<style\b/i.test(text)) bad('an inline <style>');
      if (/\sstyle\s*=/i.test(text)) bad('a style attribute');
      if (/\son[a-z]+\s*=/i.test(text)) bad('an event handler attribute');
      if (/<base\b|<iframe\b|<object\b|<embed\b/i.test(text)) bad('an element the page has no use for');
      if (f === 'index.html' && !/<script\b[^>]*\ssrc="/i.test(text)) bad('the first page starts no script');
      for (const [, url] of text.matchAll(/\s(?:src|href)="([^"]*)"/gi)) {
        if (!/^\/(?!\/)/.test(url)) bad(`an address that is not of this host: ${url}`);
        else if (!has(url)) bad(`a file that is not in the bundle: ${url}`);
      }
    }
    if (ext === '.js') {
      if (/\beval\s*\(|\bnew\s+Function\b|\bFunction\s*\(\s*["'`]/.test(text)) bad('code made from text (eval, new Function)');
      if (/\bimport\s*\(\s*["'`](?:https?:|\/\/|data:|blob:)/.test(text) || /\bfrom\s*["'](?:https?:|\/\/|data:)/.test(text)) bad('a module from elsewhere');
      if (/new\s+(?:Shared)?Worker\s*\(/.test(text)) bad('a worker, which the policy does not allow');
    }
    if (ext === '.css') {
      if (/@import\b/i.test(text)) bad('an @import');
      for (const [, url] of text.matchAll(/url\(\s*["']?([^"')]+)/gi)) if (!/^(?:\/(?!\/)|\.{0,2}\/?[\w@-])/.test(url) || /^[a-z]+:/i.test(url)) bad(`an address that is not of this host: ${url}`);
    }
  }
  if (total > most) out.push(`the bundle is ${total} bytes, more than ${most}`);
  return out;
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
  const found = faults(process.argv[2]);
  for (const f of found) console.error(`the bundle's check: ${f}`);
  if (found.length) process.exit(1);
  console.log('the bundle breaks none of its policy\'s rules');
}
