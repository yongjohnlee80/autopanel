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

/** A list, read a page at a time. changed is run after every step of it. */
export class Folder {
  at = { of: '', folder: 0 };
  path = [];
  nodes = [];
  next = '';
  state = 'reading'; // reading, more, read, failed
  error = null;
  #call;
  #changed;
  #turn = 0; // an answer that comes after another list was asked for is dropped

  constructor(call, changed = () => {}) {
    this.#call = call;
    this.#changed = changed;
  }

  /** Shows another list, from its beginning. */
  async open(at) {
    this.at = at;
    this.path = [];
    this.nodes = [];
    await this.#read('reading', false);
  }

  /** The same list again after a change, as far as it was read; what is shown
   *  stays until the answer is here. */
  async again() {
    await this.#read(this.state === 'failed' ? 'reading' : 'more', true);
  }

  /** The next page, when there is one and none is being read. */
  async more() {
    if (this.state !== 'read' || !this.next) return;
    await this.#read('more', false, this.next);
  }

  async #read(state, whole, after = '') {
    const turn = ++this.#turn;
    const upTo = whole ? this.nodes.length : 0;
    this.state = state;
    this.error = null;
    this.#changed();
    try {
      let nodes = after ? this.nodes : [];
      let path;
      let next = after;
      do {
        const page = await this.#call('drive.list', { of: this.at.of || undefined, folder: this.at.folder || undefined, after: next || undefined });
        if (turn !== this.#turn) return;
        // A page can begin with what the one before ended with, when it was renamed between the two.
        const known = new Set(nodes.map((n) => n.id));
        nodes = nodes.concat(page.nodes.filter((n) => !known.has(n.id)));
        path = page.path;
        next = page.next ?? '';
      } while (next && nodes.length < upTo);
      Object.assign(this, { nodes, path, next, state: 'read' });
    } catch (e) {
      if (turn !== this.#turn) return;
      this.error = e;
      this.state = 'failed';
    }
    this.#changed();
  }
}
