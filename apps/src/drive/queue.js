// SENDING FILES — one queue, two at a time. What costs most to get wrong: a file
// is never sent twice when the first may have been kept, never said to be kept
// when it was not, and never said to have failed while that is not certain. So
// when an answer is lost the core is asked, by the upload's ticket, what became
// of it; nothing is guessed from a list, and nothing is begun again before the
// one before is known to be over.

export const State = {
  waiting: 'waiting', // for its turn
  asking: 'asking', // its name is taken: the member says what to do
  sending: 'sending',
  settling: 'settling', // its answer was lost, or it was stopped: the core is asked
  done: 'done', // kept; outcome says where it is
  failed: 'failed', // it was not kept, for certain
  stopped: 'stopped', // by the member, and it was not kept
  unknown: 'unknown', // the core has forgotten it: nobody can say
};

const AT_ONCE = 2; // the member's own limit at the host
const MOST = 500; // files that wait in one tab
const HOLD = 5; // seconds at least that the queue waits when the host's limit is met
const GAP = 3; // and then between two files, until it is empty: a file is two of the
// 60 requests a minute that one person has, and the page needs some for its clicks
const again = (n) => [5, 10, 20][n] ?? 30; // seconds before a next try

// What a sender is told when no file was made and none will be.
const certain = new Set(['drive.bad_size', 'drive.stalled', 'drive.failed', 'drive.stopped', 'app.forbidden']);
const over = (e) => e.name === 'app.unauthorized' || e.name === 'app.cross_origin';
const rate = (e) => e.status === 429;

export class Queue {
  files = [];
  #call;
  #put;
  #later;
  #changed;
  #next = 1;
  #sending = 0;
  #held = 0; // the timer's number while the queue waits for the host's word; 0: it does not
  #gone = false; // the session is over, until the same person is back
  #paced = false; // the host's limit was met: files follow one another at a distance
  #gap = false; // the time between two of them

  /** call(verb, param); put(path, file, onProgress) -> {done, stop}; later(fn, ms). */
  constructor(call, put, changed = () => {}, later = (fn, ms) => setTimeout(fn, ms)) {
    this.#call = call;
    this.#put = put;
    this.#changed = changed;
    this.#later = later;
  }

  /** Puts files at the end. It answers how many there was no room for. */
  add(files, folder) {
    const room = Math.max(0, MOST - this.files.filter((f) => f.state === State.waiting || f.state === State.asking).length);
    const list = [...files];
    for (const file of list.slice(0, room)) {
      this.files.push({ key: this.#next++, file, folder, name: file.name, size: file.size, state: State.waiting, sent: 0, asked: 0, ticket: '', target: null, error: null, outcome: null, stopped: false, tries: 0, rests: false, renewed: false, why: null, abort: null });
    }
    this.#pump();
    return Math.max(0, list.length - room);
  }

  /** Whether a file is on its way, or its end is not known: a tab that is closed
   *  now would leave something undone. */
  get busy() {
    return this.files.some((f) => [State.waiting, State.asking, State.sending, State.settling].includes(f.state));
  }

  /** What to do about a name that is taken: replace the file of that id, keep
   *  both, or skip this one. */
  answer(f, what, id = 0) {
    if (f.state !== State.asking) return;
    if (what === 'skip') this.#set(f, State.stopped);
    else {
      f.target = what === 'replace' ? { file: id } : { number: true };
      this.#set(f, State.waiting);
    }
    this.#pump();
  }

  /** Stops one. It is never sent again by itself after this; what became of it is
   *  still found out, since it may have been kept in the last moment. */
  stop(f) {
    if ([State.done, State.failed, State.stopped, State.unknown].includes(f.state)) return;
    f.stopped = true;
    if (f.state === State.sending) f.abort?.();
    else if (f.state !== State.settling) {
      if (f.ticket) this.#settle(f); // it was sent once, and waits to be sent again
      else this.#set(f, State.stopped);
    }
  }

  /** Sends one again from its beginning, on the member's word. */
  again(f) {
    if (![State.failed, State.stopped, State.unknown].includes(f.state)) return;
    Object.assign(f, { ticket: '', sent: 0, error: null, outcome: null, stopped: false, tries: 0, rests: false, renewed: false, why: null });
    this.#set(f, State.waiting);
    this.#pump();
  }

  /** Takes those that are over out of the list. */
  clear() {
    this.files = this.files.filter((f) => ![State.done, State.failed, State.stopped, State.unknown].includes(f.state));
    this.#changed();
  }

  /** The same person has signed in again. */
  back() {
    if (!this.#gone) return;
    this.#gone = false;
    this.#on();
  }

  #set(f, state) {
    f.state = state;
    this.#changed();
  }

  // Goes on after a hold: what is not settled first, since a place may be free then.
  #on() {
    if (this.#held || this.#gone) return;
    for (const f of this.files) if (f.state === State.settling && f.parked) this.#settle(f);
    this.#pump();
  }

  #hold(e) {
    const mine = (this.#held = this.#next++);
    this.#later(() => {
      if (this.#held !== mine) return;
      this.#held = 0;
      this.#on();
    }, Math.max(e.wait || 0, HOLD) * 1000);
    this.#paced = true;
  }

  // What is not about one file: the host's limit, and the session's end. It
  // answers whether e was that.
  #everyones(e) {
    if (over(e)) this.#gone = true;
    else if (rate(e)) this.#hold(e);
    else return false;
    return true;
  }

  #rest(f) {
    f.rests = true;
    this.#set(f, State.waiting);
    this.#later(() => {
      f.rests = false;
      this.#pump();
    }, again(f.tries++) * 1000);
  }

  #pump() {
    if (!this.files.some((f) => f.state === State.waiting || f.state === State.sending)) this.#paced = false;
    while (!this.#held && !this.#gone && !this.#gap && this.#sending < AT_ONCE) {
      const ready = this.files.filter((f) => f.state === State.waiting && !f.rests);
      const f = ready.find((x) => x.ticket) ?? ready[0]; // a ticket holds a place at the host
      if (!f) break;
      this.#sending++;
      if (this.#paced) {
        this.#gap = true;
        this.#later(() => {
          this.#gap = false;
          this.#pump();
        }, GAP * 1000);
      }
      this.#set(f, State.sending);
      this.#send(f).finally(() => {
        this.#sending--;
        this.#pump();
      });
    }
    this.#changed();
  }

  async #send(f) {
    if (!f.ticket) {
      try {
        const where = f.target?.file ? { file: f.target.file } : { folder: f.folder || undefined, name: f.name, number: f.target?.number };
        f.ticket = (await this.#call('drive.upload.begin', { ...where, size: f.size })).ticket;
      } catch (e) {
        this.#notBegun(f, e);
        return;
      }
      if (f.stopped) { // while it was asked for: no byte was sent, and its place is given back
        await this.#settle(f);
        return;
      }
    }
    f.sent = 0;
    const up = this.#put(`/v1/drive/upload/${f.ticket}`, f.file, (sent) => {
      f.sent = sent;
      this.#changed();
    });
    f.abort = up.stop;
    try {
      const made = await up.done;
      this.#kept(f, { now: 'file', id: made.id, name: made.name });
    } catch (e) {
      this.#notSent(f, e);
    } finally {
      f.abort = null;
    }
  }

  // No ticket came, so nothing was sent and nothing was kept, whatever the reason.
  #notBegun(f, e) {
    if (f.stopped) this.#set(f, State.stopped);
    else if (this.#everyones(e)) this.#set(f, State.waiting);
    else if (e.name === 'drive.name_taken') {
      f.asked++;
      this.#set(f, State.asking);
    } else if (f.target?.file && (e.name === 'drive.not_found' || e.name === 'drive.trashed')) {
      f.target = null; // the file to replace is gone: asked for by its name once more
      this.#set(f, State.waiting);
    } else if (e.status === 0 || e.name === 'drive.busy' || e.status === 503) this.#rest(f);
    else this.#failed(f, e);
  }

  #notSent(f, e) {
    f.why = e;
    if (!f.stopped) {
      if (rate(e)) { // the gate's: the host's process has not seen the ticket
        this.#hold(e);
        this.#set(f, State.waiting);
        return;
      }
      if (e.name === 'drive.busy') { // the process's: the ticket is spent and its upload given up
        f.ticket = '';
        this.#rest(f);
        return;
      }
      if (certain.has(e.name)) {
        this.#failed(f, e);
        return;
      }
      if (over(e)) this.#gone = true;
    }
    this.#settle(f);
  }

  #failed(f, e) {
    f.error = e;
    this.#set(f, State.failed);
  }

  #kept(f, outcome) {
    f.outcome = outcome;
    // It was to replace a file that was removed meanwhile, and is a file of its own.
    if (f.target?.file && outcome.id && outcome.id !== f.target.file) f.outcome.apart = true;
    f.sent = f.size;
    this.#set(f, State.done);
  }

  /** Asks the core what became of an upload until it says for certain. One that
   *  the member stopped is ended by the question, if no sender has it yet: its last
   *  bytes may be on their way, and only the core can say that they come too late. */
  async #settle(f) {
    f.parked = this.#held !== 0 || this.#gone;
    this.#set(f, State.settling);
    if (f.parked) return;
    let o;
    try {
      o = await this.#call(f.stopped ? 'drive.upload.cancel' : 'drive.upload.get', { ticket: f.ticket });
    } catch (e) {
      if (e.name === 'drive.not_found') this.#set(f, State.unknown);
      else if (this.#everyones(e)) f.parked = true;
      else this.#settleLater(f);
      return;
    }
    if (o.state === 'kept') this.#kept(f, { now: o.now, id: o.id, name: o.name });
    else if (o.state === 'sending' || (o.state === 'waiting' && f.stopped)) this.#settleLater(f); // stopped while it was asked about
    else if (f.stopped) this.#set(f, State.stopped);
    else if (o.state === 'waiting') this.#rest(f); // with the same ticket: of two senders the core takes one
    else if (f.why?.name === 'drive.no_upload' && !f.renewed) { // its ticket was too old, or another session's
      f.renewed = true;
      f.ticket = '';
      this.#set(f, State.waiting);
      this.#pump();
    } else this.#failed(f, f.why);
  }

  #settleLater(f) {
    this.#later(() => {
      if (f.state === State.settling) this.#settle(f);
    }, again(f.tries++) * 1000);
  }
}
