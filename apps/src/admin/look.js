// WHAT THE ADMIN PAGES SHOW, made from what the core answers. Nothing here asks
// anything or changes anything: what can be changed is change.js's.

/** The pages, in their order, each with the verb a person must have for it. */
export const PAGES = [
  ['overview', 'sys.status'],
  ['routes', 'gate.route.list'],
  ['stacks', 'services.list'],
  ['mail', 'mail.status'],
  ['users', 'auth.user.list'],
  ['log', 'sys.audit.list'],
];

/** How a row's state is drawn; the words beside it say the same. */
export const MARKS = { ok: '✓', bad: '!', warn: '!', '': '·' };

export const pathOf = (page) => (page === 'overview' ? '/' : `/${page}`);

/** The page an address names, of those this person may have; the overview for any other. */
export function pageAt(path, pages) {
  const name = path.split('/')[1] || 'overview';
  return pages.includes(name) ? name : 'overview';
}

/** What was read, by its verb: {value, at, error, busy}. Each read is by itself, so
 *  one that fails hides no other; the last good answer stays beside a failure; and an
 *  answer that comes after a later question's is dropped. */
export class Reads {
  #call;
  #now;
  #changed;
  #turn = new Map();
  #kept = new Map();

  constructor(call, changed = () => {}, now = () => Date.now() / 1000) {
    this.#call = call;
    this.#changed = changed;
    this.#now = now;
  }

  of(verb) {
    return this.#kept.get(verb) ?? { value: undefined, at: 0, error: null, busy: false };
  }

  /** Forgets everything, also what is still on its way: the person may be another
   *  role's since. */
  clear() {
    for (const [verb, turn] of this.#turn) this.#turn.set(verb, turn + 1);
    this.#kept.clear();
    this.#changed();
  }

  async read(verb, param) {
    const turn = (this.#turn.get(verb) ?? 0) + 1;
    this.#turn.set(verb, turn);
    const put = (v) => {
      if (this.#turn.get(verb) !== turn) return;
      this.#kept.set(verb, { ...this.of(verb), busy: false, ...v });
      this.#changed();
    };
    put({ busy: true });
    try {
      put({ value: await this.#call(verb, param), at: this.#now(), error: null });
    } catch (error) {
      put({ error });
    }
  }
}

/** What a verb reads, by the word the pages have for it. */
const PARTS = {
  'sys.checks': 'checks', 'sys.metrics': 'this_server', 'sys.status': 'version', 'sys.update.get': 'version', 'services.list': 'stacks', 'certs.list': 'certificates',
  'gate.route.list': 'routes', 'mail.status': 'mail_server', 'mail.queue': 'waiting', 'mail.account.list': 'accounts', 'mail.account.joins': 'belongs_to',
  'auth.user.list': 'users', 'sys.audit.list': 'log',
};

/** When the oldest of these reads was answered, 0 when none was: one that is not
 *  asked, as mail's where there is no mail, has no time. */
export function readAt(reads) {
  const times = reads.map((r) => r.at).filter((at) => at > 0);
  return times.length ? Math.min(...times) : 0;
}

/** The reads that failed, by what is wrong: {key, error, parts (their words), at}. at is
 *  when the oldest of what is still shown of them was read, 0 for nothing shown. */
export function failures(verbs, of) {
  const out = new Map();
  for (const verb of verbs) {
    const { error } = of(verb);
    if (!error) continue;
    const key = JSON.stringify([error.name, error.message]);
    if (!out.has(key)) out.set(key, { error, verbs: [] });
    out.get(key).verbs.push(verb);
  }
  return [...out].map(([key, f]) => ({ key, error: f.error, parts: [...new Set(f.verbs.map((v) => PARTS[v] ?? v))], at: readAt(f.verbs.map(of)) }));
}

/** A check's id ("unit-failed") as its words' key has it ("unitFailed"). */
export const camel = (id) => id.replace(/-([a-z0-9])/g, (_, c) => c.toUpperCase());

/** The page where a check's matter is seen, '' for none. */
export function pageOfCheck(id) {
  if (id.startsWith('cert-')) return 'routes';
  if (id.startsWith('stack-')) return 'stacks';
  if (id.startsWith('mail-')) return 'mail';
  return '';
}

/** How a container is: 'stopped' by a person, 'well', 'bad', or 'unknown' when the host
 *  could not say. */
export function wellness(c) {
  if (c.stopped) return 'stopped';
  if (c.active === 'unknown') return 'unknown';
  return c.active === 'active' && c.health !== 'unhealthy' ? 'well' : 'bad';
}

/** A stack's row: how many of its containers are not as they should be, and of how many
 *  the host could not say. A stack that is being changed is not judged. */
export function stackState(s) {
  const all = s.containers ?? [];
  const bad = all.filter((c) => wellness(c) === 'bad').length;
  const stopped = all.filter((c) => c.stopped).length;
  const unknown = all.filter((c) => wellness(c) === 'unknown').length;
  if (s.state !== 'deployed') return { mark: s.state === 'incomplete' ? 'bad' : '', word: s.state, bad, stopped, unknown, all: all.length };
  const mark = bad ? 'bad' : unknown ? 'warn' : stopped ? '' : 'ok';
  const word = bad ? 'not_well' : unknown ? 'unknown' : stopped === all.length && stopped ? 'stopped' : 'running';
  return { mark, word, bad, stopped, unknown, all: all.length };
}

/** The mail server's state in a word, by its stack: what mail.status says of it is
 *  that it was installed, not that it runs. */
export function mailWord(status, stacks) {
  if (!status.set_up) return 'not_set_up';
  const all = stacks?.find((s) => s.name === 'mail')?.containers ?? [];
  const is = all.map(wellness);
  if (!is.length || is.includes('unknown')) return 'unknown';
  return is.every((w) => w === 'well') ? 'running' : is.includes('bad') ? 'down' : 'stopped_by';
}

/** What is known of mail's DNS records, each a word and a number: what the last pass
 *  found wrong; that there was none, or that it had errors; those that are a person's
 *  to publish, which no pass looks at; and that they are right only with none of these. */
export function recordsWords(status) {
  const wrong = (status.records_not_ok ?? []).reduce((n, r) => n + r.count, 0);
  const out = [];
  if (wrong) out.push(['records_wrong', wrong]);
  if (!status.synced_at) out.push(['records_unchecked', 0]);
  else if (status.sync_errors?.length) out.push(['records_trouble', 0]);
  if (status.records_manual) out.push(['records_manual', status.records_manual]);
  return out.length ? out : [['records_ok', 0]];
}

/** What needs somebody, the gravest first: the host's checks, the stacks that don't
 *  run or can't be judged, and mail that is refused. Each is {mark, kind, …, page}. */
export function attention({ checks, stacks, queue }) {
  const out = (checks ?? []).map((c) => ({ mark: c.severity === 'alert' ? 'bad' : 'warn', kind: 'check', key: camel(c.id), id: c.id, detail: c.detail, page: pageOfCheck(c.id) }));
  for (const s of stacks ?? []) {
    const is = stackState(s);
    if (is.mark === 'bad' || is.mark === 'warn') out.push({ mark: is.mark, kind: 'stack', name: s.name, n: is.bad, all: is.all, word: is.word, page: 'stacks' });
  }
  if (queue?.failing) out.push({ mark: 'warn', kind: 'queue', n: queue.failing, why: queue.sample?.[0]?.why ?? '', page: 'mail' });
  return out.sort((a, b) => (a.mark === 'bad' ? 0 : 1) - (b.mark === 'bad' ? 0 : 1));
}

/** The routes with their names' certificates, then the names AutoPanel serves itself
 *  (a site, mail, these pages), which have a certificate and no route. */
export function routeRows(routes, certs) {
  const of = new Map((certs ?? []).map((c) => [c.host, c]));
  const mark = (c) => (!c || c.state === 'none' ? '' : c.state === 'ok' ? 'ok' : c.state === 'due' && !c.error ? 'ok' : 'bad');
  const rows = (routes ?? []).map((r) => {
    const cert = of.get(r.host);
    return { id: `r${r.id}`, host: r.host, name: r.host + (r.path_prefix === '/' ? '' : r.path_prefix), upstream: r.upstream, cert, mark: mark(cert) };
  });
  const routed = new Set((routes ?? []).map((r) => r.host));
  for (const c of certs ?? []) if (!routed.has(c.host)) rows.push({ id: `c${c.host}`, host: c.host, name: c.host, upstream: '', cert: c, mark: mark(c) });
  return rows.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
}

/** The mail accounts, each with the user it is joined to. */
export function accountRows(accounts, joins) {
  const of = new Map((joins ?? []).map((j) => [j.id, j]));
  return (accounts ?? []).map((a) => ({ ...a, id: a.address, user: a.join_id ? (of.get(a.join_id)?.user ?? '') : '', mark: a.disabled || a.join === 'broken' ? 'warn' : '' }));
}

/** Where a mailbox's mail is sent on to, or that it has rules of its own, and whether that is
 *  so while it is disabled. '' for a mailbox that sends nothing on. */
export function forwards(a, t) {
  const what = a.forward_other ? t('forward_other') : a.forward ? `${[].concat(a.forward.to).join(', ')} (${t(a.forward.keep ? 'copy_kept' : 'copy_not')})` : '';
  if (!what) return '';
  return a.forward_paused ? t('forward_paused', { what }) : a.forward_still ? t('forward_still', { what }) : what;
}

/** How a log's entry ended: what it says itself, and whether that is a failure. */
export function ending(e) {
  const said = e.outcome || e.detail || '';
  const bad = e.outcome ? !['ok', 'attempt'].includes(e.outcome) : /^(failed|refused)\b/.test(e.detail ?? '');
  return { said, bad };
}

/** The entries that hold every word of query, in any of their parts. */
export function found(entries, query) {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return entries ?? [];
  return (entries ?? []).filter((e) => {
    const text = [e.actor, e.action, e.subject, e.detail, e.outcome].join(' ').toLowerCase();
    return words.every((w) => text.includes(w));
  });
}
