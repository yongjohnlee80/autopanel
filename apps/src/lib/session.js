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

export class Session {
  #fetch;
  #csrf = '';
  #lost = () => {};

  constructor(fetcher = (...a) => fetch(...a)) {
    this.#fetch = fetcher;
  }

  /** fn is run when a call finds that the session has ended. */
  onLost(fn) {
    this.#lost = fn;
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
    if (res.ok && data) return 'result' in data ? data.result : data;
    const e = data?.error ?? {};
    throw new CallError(res.status, e.name || 'app.failed', e.message || `the server answered ${res.status}`, Number(res.headers.get('Retry-After')) || 0);
  }

  /** The user of the live session, or null when there is none. */
  async state() {
    let s;
    try {
      s = await this.#ask('GET', '/v1/session');
    } catch (e) {
      if (e.status === 401) return null;
      throw e;
    }
    await this.#token();
    return s.user;
  }

  async #token() {
    this.#csrf = (await this.#ask('POST', '/v1/session/csrf', {})).csrf;
  }

  async signIn(name, passphrase, code) {
    this.#csrf = '';
    const s = await this.#ask('POST', '/v1/session', { name, passphrase, code });
    this.#csrf = s.csrf;
    return s.user;
  }

  async signOut() {
    try {
      await this.#ask('DELETE', '/v1/session');
    } finally {
      this.#csrf = '';
    }
  }

  /** One call of a verb. A session that has ended is told of once, and thrown. */
  async call(verb, param = {}) {
    try {
      return await this.#ask('POST', `/v1/call/${verb}`, param);
    } catch (e) {
      if (e.status === 401 && this.#csrf) {
        this.#csrf = '';
        this.#lost();
      }
      throw e;
    }
  }
}
