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

export class Session {
  #fetch;
  #newRequest;
  #csrf = '';
  #who = 0; // the account's id: a name can be another person's later
  #lost = () => {};
  #back = new Set();

  constructor(fetcher = (...a) => fetch(...a), newRequest = () => new XMLHttpRequest()) {
    this.#fetch = fetcher;
    this.#newRequest = newRequest;
  }

  /** fn is run when a call finds that the session has ended. */
  onLost(fn) {
    this.#lost = fn;
  }

  /** fn is run each time the same person has signed in again after that, so
   *  that work which stopped goes on. The answer takes fn away again. */
  onBack(fn) {
    this.#back.add(fn);
    return () => this.#back.delete(fn);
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
    let data = null;
    try {
      data = await res.json();
    } catch {
      // an answer that is not JSON is the gate's or a proxy's: the status says enough
    }
    if (res.ok && data) return data;
    throw refusal(res.status, data, res.headers.get('Retry-After'));
  }

  /** Who is signed in, with the applications they have (user.apps), or null. */
  async state() {
    let s;
    try {
      s = await this.#ask('POST', '/v1/session/csrf', {}); // the token and whose it is, in one answer
    } catch (e) {
      if (e.status === 401) return null;
      throw e;
    }
    this.#csrf = s.csrf;
    return this.#is(s);
  }

  #is(s) {
    this.#who = s.user.id;
    return { ...s.user, apps: s.apps ?? [] };
  }

  async signIn(name, passphrase, code) {
    const before = this.#who;
    this.#csrf = '';
    const s = await this.#ask('POST', '/v1/session', { name, passphrase, code });
    this.#csrf = s.csrf;
    const user = this.#is(s);
    if (before && before === user.id && !user.must_change) for (const fn of [...this.#back]) fn();
    else this.#back.clear(); // the work was another person's, or its page gives way to a new passphrase
    return user;
  }

  async signOut() {
    try {
      await this.#ask('DELETE', '/v1/session');
    } finally {
      this.#csrf = '';
      this.#who = 0;
      this.#back.clear();
    }
  }

  /** One call of a verb. A session that has ended is told of once, and thrown. */
  call(verb, param = {}) {
    return this.post(`/v1/call/${verb}`, param);
  }

  /** The same for a path of this host's API that is not a verb's. */
  async post(path, param = {}) {
    if (!path.startsWith('/v1/')) throw new TypeError('post: a path of the API');
    const token = this.#csrf;
    try {
      return await this.#ask('POST', path, param);
    } catch (e) {
      this.#over(e, token);
      throw e;
    }
  }

  /** Sends body (a File) to a path of this host's API, telling onProgress(sent,
   *  total) as it goes. done is its answer, or throws CallError; stop() ends it,
   *  and done throws "app.stopped". The token goes with it and is not shown.
   *  method is the path's own. */
  put(path, body, onProgress = () => {}, method = 'PUT') {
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
