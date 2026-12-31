// THE PAGE'S OWN ADDRESSES. The serving process answers the first page for each
// of them, so one can be opened, reloaded and kept as a bookmark; from there
// the page goes from one to the next without a reload.

export class Router {
  #win;
  #heard = () => {};

  constructor(win = window) {
    this.#win = win;
    win.addEventListener('popstate', () => this.#heard(this.path)); // back and forward
  }

  get path() {
    return this.#win.location.pathname;
  }

  /** fn hears the new path after each change, the browser's own included. */
  onChange(fn) {
    this.#heard = fn;
  }

  /** Goes to a path of this page. Anything else is refused: an address that
   *  came from data must not lead a person elsewhere. */
  go(path, { replace = false } = {}) {
    if (!this.#own(path)) throw new TypeError('go: not an address of this page');
    if (path === this.path) return;
    this.#win.history[replace ? 'replaceState' : 'pushState'](null, '', path);
    this.#heard(this.path);
  }

  #own(path) {
    if (typeof path !== 'string' || !path.startsWith('/')) return false;
    const u = new URL(path, this.#win.location.origin);
    return u.origin === this.#win.location.origin && !u.pathname.startsWith('/v1/');
  }

  /** The click of a link to a page of this one: <a href=… onclick={router.click}>.
   *  A new tab, a new window and a download are left to the browser. */
  click = (e) => {
    const a = e.currentTarget;
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || a.target || a.hasAttribute('download')) return;
    const path = a.getAttribute('href');
    if (!this.#own(path)) return;
    e.preventDefault();
    this.go(path);
  };
}
