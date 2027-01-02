// WHAT THE ADMIN PAGES CHANGE: a mailbox's own things, by the verbs the panel calls.
// The core decides each change; here is what can be asked of it, and what came of it.

/** The changes that a mailbox's row (look.js, accountRows) can have now, of those this
 *  person may make: not one that would be refused whatever was typed, nor an app password
 *  for a mailbox that no device can sign in to. users are those who can be given it, or null. */
export function changes(a, may, users = null) {
  const out = [];
  if (!a.disabled && may.has('mail.apppassword.add')) out.push('app');
  if (may.has('mail.account.set')) {
    out.push('also');
    if (!a.forward_other && a.forward_max > 0) out.push('to'); // rules of its own, or not read
  }
  if (a.join_id) {
    if (may.has('mail.account.unjoin')) out.push('take');
  } else if (may.has('mail.account.join') && users?.length !== 0) out.push('give');
  if (may.has('mail.account.set')) {
    out.push(a.disabled ? 'enable' : 'disable');
    if (a.forward_still) out.push('stop'); // disabled when that stopped no forwarding: disabling again does
  }
  return out;
}

/** Whether a call asks for a fresh code, by its verb's contract: each does, or one that
 *  carries one of some keys, or, with "key=false", has anything but true under it. The core
 *  decides; this is for the page to ask in time. */
export const needsCode = (contract, param = {}) =>
  Boolean(contract?.fresh) && (!contract.fresh_for?.length || contract.fresh_for.some((k) => {
    const key = k.replace(/=false$/, '');
    return param[key] !== undefined && param[key] !== null && !(key !== k && param[key] === true);
  }));

/** A code of the second factor, given again in this session: for how long it stands, as
 *  far as this page knows. Less than the core's 15 minutes, by this page's own clock. */
export class FreshCode {
  #call;
  #now;
  #until = 0;
  #turn = 0;

  constructor(call, now = () => Date.now()) {
    this.#call = call;
    this.#now = now;
  }

  stands() {
    return this.#now() < this.#until;
  }

  async give(code) {
    const [sent, turn] = [this.#now(), this.#turn];
    await this.#call('auth.session.fresh', { code });
    if (turn === this.#turn) this.#until = sent + 14 * 60_000;
  }

  /** The core asked for one all the same, or the session is over: also for a code that is
   *  still on its way. */
  over() {
    this.#turn++;
    this.#until = 0;
  }
}

/** The addresses a person typed, one on each line or with commas, each once. */
export const addresses = (text) => [...new Set(text.split(/[\s,;]+/).filter(Boolean))];

/** The users who can be given a mailbox: those with none. null when this person has no
 *  list of the users, and types a name. */
export function freeUsers(users, joins) {
  if (!users || !joins) return null;
  const has = new Set(joins.map((j) => j.user));
  return users.map((u) => u.name).filter((n) => !has.has(n));
}

/** Whether a failure leaves open if the change was made: there was no answer, or one that
 *  isn't the core's word on it. */
export const unsure = (e) => e.name !== 'api.busy' && (e.name === 'app.no_answer' || e.status >= 500);

/** What is said of a change that failed. */
export const failure = ({ t, say }, e) => (unsure(e) ? `${say(e)} ${t('maybe_done')}` : say(e));

/** Makes a mailbox, and gives it to user when one is named. Once the mailbox is there,
 *  what follows is no reason to ask for it again: {address, given} says how it ended,
 *  given being '' for nobody's, the user's name, or the error. */
export async function makeMailbox(call, address, user) {
  const made = await call('mail.account.add', { address });
  if (!user) return { address: made.address, given: '' };
  try {
    await call('mail.account.join', { address: made.address, user });
    return { address: made.address, given: user };
  } catch (error) {
    return { address: made.address, given: error };
  }
}

/** Ends what an app password's page began: kept when its device signed in, else revoked.
 *  {key, error}: the words for how it ended. A failure to keep it is thrown while it can
 *  still be tried again, for its secret is shown nowhere else. */
export async function settle(call, address, id, signedIn) {
  try {
    await call(signedIn ? 'mail.apppassword.keep' : 'mail.apppassword.revoke', { address, id });
    return { key: signedIn ? 'app_kept' : 'app_thrown' };
  } catch (error) {
    if (!signedIn) return { key: 'app_stops' }; // not revoked now, and pending: it ends by itself
    if (error.name === 'mail.expired' || error.name === 'mail.no_app_password') return { key: 'app_late' };
    throw error;
  }
}
