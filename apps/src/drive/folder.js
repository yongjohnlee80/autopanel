// WHAT THE DRIVE'S PAGE SHOWS: one list at a time, a folder's, the trash's or
// that of what others shared, by the page's address. Nothing here decides who
// may do what: may() only leaves out what the core would refuse.

/** The list an address names, or null for one that names none. */
export function where(path) {
  if (path === '/drive' || path === '/drive/') return { of: '', folder: 0 };
  if (path === '/drive/shared') return { of: 'shared', folder: 0 };
  if (path === '/drive/trash') return { of: 'trash', folder: 0 };
  const m = /^\/drive\/folder\/([1-9]\d{0,15})$/.exec(path);
  return m ? { of: '', folder: Number(m[1]) } : null;
}

export const folderAt = (id) => (id ? `/drive/folder/${id}` : '/drive');
export const fileAt = (id) => `/v1/drive/file/${id}`;

/** The acts to offer for an entry of a list. */
export function may(entry, at) {
  if (at.of === 'trash') return { restore: entry.mine, purge: entry.mine };
  // One that is shared by itself is its owner's to name; one in a shared folder
  // is named and moved by whoever may change that folder.
  const change = entry.mine || (at.of === '' && at.folder !== 0 && entry.write);
  return { rename: change, move: change, trash: entry.mine, share: entry.mine, versions: entry.mine && entry.kind === 'file' };
}

/** The file of a folder that has a name, or null: none, or a folder has it. The
 *  core tells names apart as this does, but for rare letters; then none is found
 *  and a file is not offered to be replaced. */
export async function fileNamed(call, folder, name) {
  const same = (n) => n.normalize('NFC').toLowerCase() === name.normalize('NFC').toLowerCase();
  let after;
  do {
    const page = await call('drive.list', { folder: folder || undefined, after });
    const n = page.nodes.find((x) => same(x.name));
    if (n) return n.kind === 'file' ? n : null;
    after = page.next;
  } while (after);
  return null;
}

// A list of more rows than this is not read again after a change: every page is a
// request, and the host answers sixty a minute. The change itself is shown in it.
const LONG = 1000;

// As the core orders names: by code point, with no difference of case. It serves
// to find a row's place in a long list; the core's own order comes with the next reading.
const folded = (name) => Array.from(name, (c) => Math.min(...[c, c.toLowerCase(), c.toUpperCase()].filter((x) => [...x].length === 1).map((x) => x.codePointAt(0))));
function before(a, b) {
  for (let i = 0; i < a.length && i < b.length; i++) if (a[i] !== b[i]) return a[i] < b[i];
  return a.length < b.length;
}

const seconds = (n) => new Promise((ok) => setTimeout(ok, n * 1000));

/** One list of the drive, read a page at a time. */
export class Folder {
  at = { of: '', folder: 0 };
  path = [];
  nodes = [];
  next = '';
  state = 'reading'; // reading, more, read, failed
  error = null;
  #call;
  #changed;
  #wait;
  #turn = 0; // an answer that comes after another list was asked for is dropped
  #end = []; // the last name of the last page read, folded: the next page begins after it, whatever became of its row

  constructor(call, changed = () => {}, wait = seconds) {
    this.#call = call;
    this.#changed = changed;
    this.#wait = wait;
  }

  /** Shows another list, from its beginning. */
  async open(at) {
    this.at = at;
    this.path = [];
    this.nodes = [];
    this.next = '';
    await this.#read('reading', false);
  }

  /** The same list after a change: { put } are entries that are in it now, { drop }
   *  the id of one that is not. It is read again as far as it was, and what is shown
   *  stays until the answer is here; a long one takes the change as it is told, and
   *  reads on only when that had failed. */
  async again({ put = [], drop = 0 } = {}) {
    if (this.nodes.length <= LONG) return this.#read(this.state === 'failed' ? 'reading' : 'more', true);
    if (drop) this.nodes = this.nodes.filter((n) => n.id !== drop);
    for (const entry of put) this.#put(entry);
    this.#changed();
    if (this.state === 'failed') await this.#read('more', false, this.next);
  }

  #put(entry) {
    const nodes = this.nodes.filter((n) => n.id !== entry.id);
    const name = folded(entry.name);
    const at = nodes.findIndex((n) => before(name, folded(n.name)));
    this.nodes = nodes;
    if (at >= 0) nodes.splice(at, 0, entry);
    else if (!this.next || !before(this.#end, name)) nodes.push(entry); // otherwise it is on a page still to be read
  }

  /** The next page, when there is one and none is being read. */
  async more() {
    if (this.state !== 'read' || !this.next) return;
    await this.#read('more', false, this.next);
  }

  // One page; past the host's limit it is asked for again when the host says.
  async #page(turn, after) {
    for (;;) {
      try {
        return await this.#call('drive.list', { of: this.at.of || undefined, folder: this.at.folder || undefined, after: after || undefined });
      } catch (e) {
        if (e.status !== 429) throw e;
        await this.#wait(Math.max(e.wait || 0, 1));
        if (turn !== this.#turn) return null;
      }
    }
  }

  async #read(state, whole, after = '') {
    const turn = ++this.#turn;
    const upTo = whole ? this.nodes.length : 0;
    this.state = state;
    this.error = null;
    this.#changed();
    try {
      let nodes = [];
      let path;
      let end;
      let next = after;
      do {
        const page = await this.#page(turn, next);
        if (turn !== this.#turn) return;
        if (after) nodes = this.nodes; // as it is now: a change may have come meanwhile
        // A page can begin with what the one before ended with, when it was renamed between the two.
        const known = new Set(nodes.map((n) => n.id));
        nodes = nodes.concat(page.nodes.filter((n) => !known.has(n.id)));
        path = page.path;
        end = folded(page.nodes.at(-1)?.name ?? '');
        next = page.next ?? '';
      } while (next && nodes.length < upTo);
      this.#end = end;
      Object.assign(this, { nodes, path, next, state: 'read' });
    } catch (e) {
      if (turn !== this.#turn) return;
      this.error = e;
      this.state = 'failed';
    }
    this.#changed();
  }
}
