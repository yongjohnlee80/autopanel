// THE MAILBOX, THE PAGE'S SIDE: its addresses on this host, its list, and how
// people and answers are written. Every rule is the server's; what is checked
// here is checked to say it sooner.

/** The folders with a part of their own, in the order they are shown. */
export const roles = ['inbox', 'drafts', 'sent', 'archive', 'junk', 'trash'];

/** What a path of this page shows: a folder, by its part or its id, a message in
 *  it, or a message that is being written. null is no address of this page. */
export function where(path) {
  const p = path.split('/').slice(1);
  if (p[0] !== 'mail') return null;
  if (p.length === 1 || (p.length === 2 && p[1] === '')) return { role: 'inbox', id: '', message: '' };
  if (p[1] === 'write' && p.length === 2) return { write: true };
  const own = p[1] === 'f';
  const rest = p.slice(own ? 3 : 2);
  if ((own ? !known(p[2]) : !roles.includes(p[1])) || rest.length > 1 || (rest.length === 1 && !known(rest[0]))) return null;
  return { role: own ? '' : p[1], id: own ? p[2] : '', message: rest[0] ?? '' };
}

// An id of the mail server's is letters, digits, - and _: nothing else is put in an address.
const known = (id) => /^[A-Za-z0-9_-]{1,255}$/.test(id ?? '');

/** The address of a folder, and of a message in it. */
export const pathOf = (folder, message = '') => `/mail/${roles.includes(folder.role) ? folder.role : `f/${folder.id}`}${message ? `/${message}` : ''}`;

/** The folders as they are shown: those with a part first, then the others by name. */
export function arranged(folders, lang) {
  const at = (f) => (roles.includes(f.role) ? roles.indexOf(f.role) : roles.length);
  const by = new Intl.Collator(lang);
  return [...folders].sort((a, b) => at(a) - at(b) || by.compare(a.name, b.name));
}

/** The folder a place names, or undefined. */
export const folderAt = (folders, at) => folders.find((f) => (at.role ? f.role === at.role : f.id === at.id));

/** Where the message's file n is downloaded, and the message as it came. */
export const fileAt = (id, n) => `/v1/mail/message/${id}/file/${n}`;
export const rawAt = (id) => `/v1/mail/message/${id}/raw`;
export const htmlAt = (id) => `/v1/mail/message/${id}/html`;

/** A list of messages, read a page at a time. ask({folder, query, from}) answers
 *  {messages, total}. */
export class Messages {
  rows = null; // null until the first answer
  total = 0;
  busy = false;
  error = null;
  #ask;
  #changed;
  #of = null;
  #turn = 0;

  constructor(ask, changed = () => {}) {
    this.#ask = ask;
    this.#changed = changed;
  }

  /** Another list: nothing of the one before is shown for it. */
  open(folder, query = '') {
    this.#of = { folder, query };
    this.rows = null;
    this.total = 0;
    return this.#page(0);
  }

  get left() {
    return this.rows !== null && this.rows.length < this.total;
  }

  async more() {
    if (!this.busy && this.left) await this.#page(this.rows.length);
  }

  /** Its beginning again. What is further down stays, for a person may be there. */
  async again() {
    if (this.#of && !this.busy) await this.#page(0);
  }

  /** What was done to messages here, before the list is read again. */
  put(ids, change) {
    if (!this.rows) return;
    this.rows = this.rows.map((m) => (ids.includes(m.id) ? { ...m, ...change } : m));
    this.#changed();
  }

  drop(ids) {
    if (!this.rows) return;
    const left = this.rows.filter((m) => !ids.includes(m.id));
    this.total -= this.rows.length - left.length;
    this.rows = left;
    this.#changed();
  }

  async #page(from) {
    const turn = ++this.#turn;
    this.busy = true;
    this.error = null;
    this.#changed();
    try {
      const page = await this.#ask({ ...this.#of, from });
      if (turn !== this.#turn) return;
      this.rows = from ? joined(this.rows, page.messages) : refreshed(page.messages, this.rows ?? [], page.total);
      // A list that grew shorter meanwhile answers nothing more: then this is its end.
      this.total = from && !page.messages.length ? this.rows.length : page.total;
    } catch (e) {
      if (turn !== this.#turn) return;
      this.error = e;
    }
    this.busy = false;
    this.#changed();
  }
}

function joined(before, more) {
  const has = new Set(before.map((m) => m.id));
  return before.concat(more.filter((m) => !has.has(m.id)));
}

// The first page as it is now, and below it what was read further down: the ones
// older than its last. All of it is in the first page when that is the whole list.
function refreshed(first, before, total) {
  if (first.length >= total || !first.length) return first;
  const last = first.at(-1).received;
  const has = new Set(first.map((m) => m.id));
  return first.concat(before.slice(first.length - 1).filter((m) => !has.has(m.id) && m.received <= last));
}

/** Reads what a person wrote in an address field: "Ana <ana@example.com>, ben@example.com".
 *  bad is what reads as no address. */
export function people(text) {
  const out = { people: [], bad: [] };
  let part = '';
  let quoted = false;
  let inside = false;
  const end = () => {
    const s = part.trim();
    part = '';
    if (!s) return;
    const m = s.match(/^(.*)<([^<>]*)>$/s);
    const address = (m ? m[2] : s).trim();
    const name = m ? m[1].trim().replace(/^"(.*)"$/s, '$1').replace(/\\(.)/g, '$1') : '';
    if (/^[^\s@<>,;:"()[\]\\]+@[^\s@<>,;:"()[\]\\]+\.[^\s@<>,;:"()[\]\\.]+$/.test(address)) out.people.push(name ? { name, address } : { address });
    else out.bad.push(s);
  };
  for (const c of text) {
    if (c === '"') quoted = !quoted;
    else if (!quoted && c === '<') inside = true;
    else if (!quoted && c === '>') inside = false;
    if (!quoted && !inside && /[,;\n]/.test(c)) end();
    else part += c;
  }
  end();
  return out;
}

/** People as an address field holds them, so that people() reads them back. */
export const written = (list) => list.map((p) => (p.name ? `${/[^\p{L}\p{N} .'-]/u.test(p.name) ? `"${p.name.replace(/["\\]/g, '\\$&')}"` : p.name} <${p.address}>` : p.address)).join(', ');

const same = (a, b) => a.toLowerCase() === b.toLowerCase();

/** Who an answer to m goes to. All is everybody it went to, without this mailbox
 *  and without anybody twice. */
export function answerTo(m, own, all = false) {
  // An answer to what one sent oneself goes on to whom it went.
  const mine = m.from.length === 1 && same(m.from[0].address, own);
  const to = mine ? m.to : m.reply_to?.length ? m.reply_to : m.from;
  if (!all) return { to, cc: [] };
  const seen = new Set([own.toLowerCase(), ...to.map((p) => p.address.toLowerCase())]);
  const cc = [...(mine ? [] : m.to), ...m.cc].filter((p) => {
    const a = p.address.toLowerCase();
    return !seen.has(a) && seen.add(a);
  });
  return { to, cc };
}

/** A subject with Re: or Fwd: before it, once. */
export const reSubject = (s) => (/^\s*(re|aw|sv|antw|r)\s*:/i.test(s) ? s : `Re: ${s}`).trim();
export const fwdSubject = (s) => (/^\s*(fwd?|wg)\s*:/i.test(s) ? s : `Fwd: ${s}`).trim();

/** When a message came, as short as tells it in a list: the time today, the day this year. */
export function when(seconds, lang, now = new Date()) {
  const d = new Date(seconds * 1000);
  const day = (x) => `${x.getFullYear()}-${x.getMonth()}-${x.getDate()}`;
  const how = day(d) === day(now) ? { timeStyle: 'short' } : d.getFullYear() === now.getFullYear() ? { day: 'numeric', month: 'short' } : { dateStyle: 'short' };
  return new Intl.DateTimeFormat(lang, how).format(d);
}
