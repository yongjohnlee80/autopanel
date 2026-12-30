// A short list that is read a page at a time, in a dialog.

/** ask(after) answers { rows, next }. One page is read at a time, and an answer
 *  that comes after the list was read afresh is dropped. */
export class Pages {
  rows = null; // null until the first answer
  next = '';
  busy = false;
  error = null;
  #ask;
  #key;
  #changed;
  #turn = 0;

  constructor(ask, key, changed = () => {}) {
    this.#ask = ask;
    this.#key = key;
    this.#changed = changed;
  }

  /** The list from its beginning. What is shown stays until the answer is here. */
  read() {
    return this.#page('');
  }

  /** The next page, when there is one and nothing is being read. */
  async more() {
    if (!this.busy && this.next) await this.#page(this.next);
  }

  async #page(after) {
    const turn = ++this.#turn;
    this.busy = true;
    this.error = null;
    this.#changed();
    try {
      const page = await this.#ask(after);
      if (turn !== this.#turn) return;
      const before = after ? this.rows : [];
      const known = new Set(before.map(this.#key));
      this.rows = before.concat(page.rows.filter((r) => !known.has(this.#key(r))));
      this.next = page.next ?? '';
    } catch (e) {
      if (turn !== this.#turn) return;
      this.error = e;
    }
    this.busy = false;
    this.#changed();
  }
}
