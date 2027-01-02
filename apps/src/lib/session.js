// THE SESSION, THE PAGE'S SIDE. The cookie that holds it is one no script can
// read. The page holds the second token, in memory alone: it goes with every
// call, and after a reload it is asked for again. Every rule is the core's;
// nothing here decides who may do what.

/** A refusal, or no answer. name is the core's own ("auth.bad_login"). */
export class CallError extends Error {
  constructor(status, name, message, wait) {
    super(message);
    this.status = status; // 0: there was no answer
    this.name = name;
    this.wait = wait; // seconds to wait before asking again, when the host says so
  }
}

function refusal(status, data, wait) {
  const e = data?.error ?? {};
  return new CallError(status, e.name || 'app.failed', e.message || `the server answered ${status}`, Number(wait) || 0);
}

// How often a page that covers itself looks at the clock, in ms. A timer stands still while
// a computer sleeps, and a page that was in front all along is told of no wake: the first
// look after it finds the time over.
const BEAT = 15_000;

export class Session {
  #fetch;
  #newRequest;
  #csrf = '';
  #who = 0; // the account's id: a name can be another person's later
  #lost = () => {};
  #back = new Set();
  #out = new Set();

  #clock;
  #covers = false;
  #idle = 0; // how long the session lasts without a call, in ms; 0 when the host didn't say
  #until = 0; // when that is over, by this page's last call
  #waits = null;

  constructor(fetcher = (...a) => fetch(...a), newRequest = () => new XMLHttpRequest(), clock = { now: () => Date.now(), after: (ms, fn) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t) }) {
    this.#fetch = fetcher;
    this.#newRequest = newRequest;
    this.#clock = clock;
  }

  /** From now on the session's end is told (onLost) once its idle time is over since this
   *  page's last call, with no call for it: what a page shows must not stand there longer. */
  coverWhenIdle() {
    this.#covers = true;
  }

  /** Looks whether the session has been idle for too long. It is looked at by itself, when
   *  that is over and every BEAT before; a page that is seen again asks at once. */
  lookIdle() {
    if (this.#waits !== null) this.#clock.cancel(this.#waits);
    this.#waits = null;
    if (!this.#covers || !this.#idle || !this.#csrf) return;
    const left = this.#until - this.#clock.now();
    if (left > 0) {
      this.#waits = this.#clock.after(Math.min(left, BEAT), () => this.lookIdle());
      return;
    }
    this.#csrf = '';
    this.#lost();
  }

  // used notes a call of the session that was sent at sent and answered.
  #used(sent) {
    this.#until = Math.max(this.#until, sent + this.#idle);
    this.lookIdle();
  }

  /** fn is run when a call finds that the session has ended. */
  onLost(fn) {
    this.#lost = fn;
  }

  /** The session as the page of who is signed in now has it, and the only way to
   *  ask anything by it. A page can outlive its person's session: another may
   *  have signed in over it before it is taken down. What it asks then is
   *  refused here and never sent, for it would be done as the other. */
  mine() {
    const who = this.#who;
    const theirs = (ask) => {
      if (who && who === this.#who) return ask();
      throw new CallError(401, 'app.unauthorized', 'this page is of a person who is not signed in any more', 0);
    };
    const kept = (set) => (fn) => {
      set.add(fn);
      return () => set.delete(fn);
    };
    return {
      /** One call of a verb. A session that has ended is told of once, and thrown. */
      call: async (verb, param = {}) => theirs(() => this.#post(`/v1/call/${verb}`, param)),
      /** The same for a path of this host's API that is not a verb's. */
      post: async (path, param = {}) => theirs(() => this.#post(path, param)),
      /** Sends body (a File) to a path of this host's API, telling onProgress(sent,
       *  total) as it goes. done is its answer, or throws CallError; stop() ends it,
       *  and done throws "app.stopped". The token goes with it and is not shown.
       *  method is the path's own. */
      put: (...a) => {
        try {
          return theirs(() => this.#put(...a));
        } catch (e) {
          if (!(e instanceof CallError)) throw e;
          return { done: Promise.reject(e), stop() {} };
        }
      },
      /** fn is run each time the same person has signed in again after the session
       *  ended, so that work which stopped goes on. The answer takes fn away again. */
      onBack: kept(this.#back),
      /** fn is run before this person signs out, to keep what is not kept yet. It
       *  throws when it can't. The answer takes fn away again. */
      onOut: kept(this.#out),
    };
  }

  /** What the page does before its person signs out. false: something could not be
   *  kept, or took longer than a person waits. */
  async parting(most = 10_000) {
    let late;
    const all = Promise.all([...this.#out].map(async (fn) => fn())).then(() => true, () => false);
    const over = new Promise((done) => (late = setTimeout(done, most, false)));
    try {
      return await Promise.race([all, over]);
    } finally {
      clearTimeout(late);
    }
  }

  // over looks at a refusal of a request that was sent with token: was it that
  // the session has ended, or that the browser has another one now, since a
  // person signed in from another tab, which this token is not good for?
  // Another refusal is neither, whatever its status. And
  // one of a request sent before the person signed in again says nothing of the
  // session they have now.
  #over(e, token) {
    if (!['app.unauthorized', 'app.cross_origin'].includes(e.name) || !token || token !== this.#csrf) return;
    this.#csrf = '';
    this.#lost();
  }

  async #ask(method, path, body) {
    const headers = {};
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    if (this.#csrf) headers['X-AP-CSRF'] = this.#csrf;
    let res;
    try {
      res = await this.#fetch(path, {
        method, headers, body: body === undefined ? undefined : JSON.stringify(body),
        credentials: 'same-origin', cache: 'no-store', redirect: 'error',
      });
    } catch {
      throw new CallError(0, 'app.no_answer', 'no answer', 0);
    }
    if (res.status === 204) return null;
    let data;
    try {
      data = await res.json();
    } catch {
      // It broke off, and what was asked may have been done. A refusal that is not JSON is
      // the gate's or a proxy's: its status says enough.
      if (res.ok) throw new CallError(0, 'app.no_answer', 'the answer broke off', 0);
    }
    if (res.ok) return data;
    throw refusal(res.status, data, res.headers.get('Retry-After'));
  }

  /** Who is signed in, with the applications they have (user.apps), or null. */
  async state() {
    const sent = this.#clock.now();
    let s;
    try {
      s = await this.#ask('POST', '/v1/session/csrf', {}); // the token and whose it is, in one answer
    } catch (e) {
      if (e.status === 401) return null;
      throw e;
    }
    this.#csrf = s.csrf;
    return this.#is(s, sent);
  }

  #is(s, sent) {
    this.#who = s.user.id;
    this.#idle = (s.idle_for ?? 0) * 1000;
    this.#until = 0;
    this.#used(sent);
    return { ...s.user, apps: s.apps ?? [] };
  }

  async signIn(name, passphrase, code) {
    const before = this.#who;
    this.#csrf = '';
    const sent = this.#clock.now();
    const s = await this.#ask('POST', '/v1/session', { name, passphrase, code });
    this.#csrf = s.csrf;
    const user = this.#is(s, sent);
    if (before && before === user.id && !user.must_change) for (const fn of [...this.#back]) fn();
    else { // the work was another person's, or its page gives way to a new passphrase
      this.#back.clear();
      this.#out.clear();
    }
    return user;
  }

  async signOut() {
    try {
      await this.#ask('DELETE', '/v1/session');
    } finally {
      this.#csrf = '';
      this.#who = 0;
      this.#back.clear();
      this.#out.clear();
    }
  }

  async #post(path, param) {
    if (!path.startsWith('/v1/')) throw new TypeError('post: a path of the API');
    const token = this.#csrf;
    const sent = this.#clock.now();
    try {
      const answer = await this.#ask('POST', path, param);
      if (token === this.#csrf) this.#used(sent);
      return answer;
    } catch (e) {
      this.#over(e, token);
      if (e.status && token === this.#csrf) this.#used(sent); // refused, and the session goes on
      throw e;
    }
  }

  #put(path, body, onProgress = () => {}, method = 'PUT') {
    if (!path.startsWith('/v1/')) throw new TypeError('put: a path of the API');
    const token = this.#csrf;
    const r = this.#newRequest();
    const done = new Promise((resolve, reject) => {
      const fail = (name, message) => () => reject(new CallError(0, name, message, 0));
      r.upload.onprogress = (e) => onProgress(e.loaded, e.lengthComputable ? e.total : body.size);
      r.onerror = r.ontimeout = fail('app.no_answer', 'no answer');
      r.onabort = fail('app.stopped', 'stopped');
      r.onload = () => {
        let data = null;
        try {
          data = JSON.parse(r.responseText);
        } catch {
          // as in #ask
        }
        if (r.status >= 200 && r.status < 300) {
          resolve(data);
          return;
        }
        const e = refusal(r.status, data, r.getResponseHeader('Retry-After'));
        this.#over(e, token);
        reject(e);
      };
    });
    r.open(method, path);
    r.setRequestHeader('X-AP-CSRF', token);
    r.setRequestHeader('Content-Type', 'application/octet-stream');
    r.send(body);
    return { done, stop: () => r.abort() };
  }
}
