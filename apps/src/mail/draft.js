// A MESSAGE THAT IS BEING WRITTEN. It is a draft in the mailbox from its first
// save on. Each save makes a new draft in place of the one before, so the saves
// go one after the other, and what is sent is the last one that was saved.
import { people } from './box.js';

/** What the page itself refuses, by a key of its words. */
export class NotYet extends Error {
  constructor(key, values = {}) {
    super(key);
    this.key = key;
    this.values = values;
  }
}

export const mostText = 200 * 1024; // bytes, core/mail/provider's MaxDraftText
export const mostFile = 18 * 1024 * 1024; // MaxUpload
export const mostFiles = 25;
export const mostAll = 25 * 1024 * 1024; // MaxSend, of which a file takes a third more than its size

/** The files of a message that is passed on. What its text and its listed files
 *  do not hold goes along as the message itself, whole: it may have a layout and
 *  no text, more text than is shown, or more files than are listed. */
export function passedOn(m, unnamed, untitled) {
  const whole = (m.html && !m.text.trim()) || m.cut || m.more_files || m.files.length > mostFiles;
  if (!whole) return { whole: false, files: m.files.map((f, i) => ({ message: m.id, file: i, name: f.name || unnamed, size: f.size })) };
  const name = [...m.subject.replace(/[\p{Cc}\u2028\u2029\u202A-\u202E\u2066-\u2069/\\]+/gu, ' ').trim()].slice(0, 60).join('');
  return { whole: true, files: [{ message: m.id, whole: true, name: `${name || untitled}.eml`, size: m.size }] };
}

let made = 0;

export class Draft {
  key = ++made; // for the page: which draft a form is of
  id = ''; // of the draft in the mailbox, '' before the first save
  files = []; // {key, name, size, upload | message and file, sent, error, stop}
  saved = 0; // when it was saved last, ms
  saving = false;
  error = null;
  #fields = { to: '', cc: '', bcc: '', subject: '', text: '' };
  #answers;
  #call;
  #put;
  #changed;
  #rev = 0;
  #kept = 0; // the revision the mailbox has
  #last = Promise.resolve();
  #gone = false;

  /** call(name, param) is a call of the mail page's, put(path, file, onProgress)
   *  an upload's: {done, stop}. from is what it begins with. */
  constructor(call, put, from = {}, changed = () => {}) {
    this.#call = call;
    this.#put = put;
    this.#changed = changed;
    const { id = '', answers = '', files = [], ...fields } = from;
    this.id = id;
    this.#answers = answers;
    Object.assign(this.#fields, fields);
    this.files = files.map((f) => ({ key: ++made, sent: 1, ...f }));
    if (!id && files.length) this.#rev++; // files of a message that is passed on are not in a draft yet
  }

  get fields() {
    return { ...this.#fields };
  }

  get dirty() {
    return !this.#gone && this.#rev !== this.#kept && !this.empty;
  }

  /** Nothing in it that a person wrote: it is not worth a draft. */
  get empty() {
    return !this.id && !this.files.length && Object.values(this.#fields).every((v) => !v.trim());
  }

  /** An address in it that does not read, and so is not in what is kept; ''. */
  get leftOut() {
    return ['to', 'cc', 'bcc'].flatMap((k) => people(this.#fields[k]).bad)[0] ?? '';
  }

  get sending() {
    return this.files.some((f) => !f.error && !f.upload && !f.message);
  }

  write(name, value) {
    if (this.#fields[name] === value) return;
    this.#fields[name] = value;
    this.#touch();
  }

  #touch() {
    this.#rev++;
    this.error = null;
    this.#changed();
  }

  /** Sends chosen files up, each as it is chosen. Answers the key of why one was not taken. */
  attach(chosen) {
    let why = null;
    for (const file of chosen) {
      if (this.files.length >= mostFiles) why = new NotYet('too_many_files', { n: mostFiles });
      else if (file.size > mostFile) why = new NotYet('file_too_large', { name: file.name });
      else if (this.files.reduce((n, f) => n + f.size, file.size) * 1.37 > mostAll) why = new NotYet('all_too_large');
      else this.#up({ key: ++made, name: file.name, size: file.size, sent: 0 }, file);
    }
    this.#changed();
    return why;
  }

  async #up(f, file) {
    this.files.push(f);
    const going = this.#put('/v1/mail/upload', file, (sent, total) => {
      f.sent = total ? sent / total : 1;
      this.#changed();
    });
    f.stop = going.stop;
    try {
      f.upload = (await going.done).upload;
      f.sent = 1;
      if (this.files.includes(f)) this.#touch();
    } catch (e) {
      if (!this.files.includes(f)) return; // taken out, which stopped it
      f.error = e;
      this.#changed();
    }
  }

  takeOut(f) {
    this.files = this.files.filter((x) => x !== f);
    if (!f.upload && !f.message && !f.error) f.stop?.();
    this.#touch();
  }

  /** What the mail server is to keep. An address that does not read is left out of
   *  it: the form still has it, and nothing is sent without it being put right. */
  #body(files) {
    const { to, cc, bcc, subject, text } = this.#fields;
    return {
      replaces: this.id, answers: this.#answers,
      to: people(to).people, cc: people(cc).people, bcc: people(bcc).people,
      subject: subject.replace(/[\p{Cc}\u2028\u2029]+/gu, ' ').trim(), text: text.replaceAll('\0', ''),
      files: files.map((f) => (f.whole ? { message: f.message, whole: true, name: f.name } : f.message ? { message: f.message, file: f.file } : { upload: f.upload, name: f.name.replace(/[\p{Cc}\u2028\u2029]+/gu, ' ') })),
    };
  }

  /** Saves it, when something changed. Saves asked for meanwhile wait their turn. */
  save() {
    const turn = this.#last.then(() => this.#save());
    this.#last = turn.catch(() => {});
    return turn;
  }

  async #save() {
    if (!this.dirty) return;
    if (new TextEncoder().encode(this.#fields.text).length > mostText) throw this.#failed(new NotYet('too_long'));
    const rev = this.#rev;
    const files = this.files.filter((f) => f.upload || f.message);
    this.saving = true;
    this.#changed();
    try {
      const { id } = await this.#call('draft', this.#body(files));
      this.id = id;
      // The new draft has them now: an upload is not kept for long, and the draft
      // they came from is gone.
      files.forEach((f, i) => Object.assign(f, { message: id, file: i, upload: undefined, whole: undefined }));
      this.#kept = rev;
      this.saved = Date.now();
      this.error = null;
    } catch (e) {
      throw this.#failed(this.#learned(e, files));
    } finally {
      this.saving = false;
      this.#changed();
    }
  }

  #failed(e) {
    this.error = e;
    this.#changed();
    return e;
  }

  // What a refusal says of the draft itself.
  #learned(e, files) {
    switch (e.name) {
      case 'mail.not_a_draft': // it went out, by another page or by a send whose answer was lost
        this.id = '';
        return new NotYet('was_sent');
      case 'mail.no_message': { // the draft, or a message a file is of, is not there any more
        const held = files.filter((f) => f.message);
        for (const f of held) Object.assign(f, { error: e, message: undefined });
        this.id = '';
        return held.length ? new NotYet('files_gone') : new NotYet('draft_gone');
      }
      case 'mail.file_gone':
        for (const f of files) if (f.upload) Object.assign(f, { error: e, upload: undefined });
        return new NotYet('files_gone');
    }
    return e;
  }

  /** Throws when somebody it is for could not be kept. Answers how many it is for. */
  checkPeople() {
    const all = ['to', 'cc', 'bcc'].map((k) => people(this.#fields[k]));
    if (this.leftOut) throw new NotYet('bad_address', { address: this.leftOut });
    const n = all.reduce((sum, p) => sum + p.people.length, 0);
    if (n > 50) throw new NotYet('too_many_people');
    return n;
  }

  /** Throws what keeps it from being sent. */
  check() {
    if (!this.checkPeople()) throw new NotYet('nobody');
    if (this.sending) throw new NotYet('files_going');
    if (this.files.some((f) => f.error)) throw new NotYet('files_failed');
  }

  /** Saves and sends it. filed is false when it went out and could not be put with
   *  the sent ones. missed are the addresses it did not go to. When it went to
   *  nobody that is thrown, and it is a draft as before. Asked again after no answer, it never goes out twice: the
   *  draft is no draft any more once it was sent. */
  async send() {
    this.check();
    if (!this.id) this.#rev++; // one with nothing but an address is saved too
    do await this.save(); while (this.dirty); // what goes out is all that was written until now
    try {
      const { sent, draft, filed, missed } = await this.#call('send', { id: this.id });
      if (!sent) {
        if (!draft) { // it is not among the drafts any more: what is here is a new one
          this.id = '';
          this.#rev++;
        }
        const never = missed.filter((m) => !m.later);
        throw new NotYet(never.length ? 'refused' : 'refused_now', { who: (never.length ? never : missed).map((m) => m.address).join(', ') });
      }
      this.#gone = true;
      return { filed, missed: missed.map((m) => m.address) };
    } catch (e) {
      if (e.name === 'mail.not_a_draft') {
        this.#gone = true;
        return { filed: true, missed: [] };
      }
      throw this.#failed(e);
    }
  }

  /** Deletes what the mailbox has of it. */
  async drop() {
    this.#gone = true;
    for (const f of this.files) if (!f.upload && !f.message && !f.error) f.stop?.();
    await this.#last;
    try {
      if (this.id) await this.#call('delete', { ids: [this.id] });
    } catch (e) {
      this.#gone = false;
      throw e;
    }
  }
}
