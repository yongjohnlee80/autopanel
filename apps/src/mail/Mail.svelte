<script>
  // The mail page: the folders, a list, and beside it the message that is open
  // or the one that is being written. On a small screen one of them at a time.
  import { onDestroy, onMount, untrack } from 'svelte';
  import { keepFocus } from '../lib/focus.js';
  import { arranged, answerTo, folderAt, fwdSubject, Messages, pathOf, reSubject, where, when, written } from './box.js';
  import { Draft, NotYet, passedOn } from './draft.js';
  import words from './words/index.js';
  import Reader from './Reader.svelte';
  import Writer from './Writer.svelte';

  let { session, speech, router, path } = $props();
  const own = $derived(speech.with(words));
  const { t, say, date } = $derived(own);
  const call = (name, param) => session.post(`/v1/mail/${name}`, param);

  let box = $state.raw(null); // {address, folders}
  let wrong = $state.raw(null); // why there is no mailbox to show
  let seen = $state(0); // the list below is not Svelte's to watch: this says that it changed
  const messages = new Messages((q) => call('list', q), () => seen++);
  const list = $derived((seen, { rows: messages.rows, left: messages.left, busy: messages.busy, error: messages.error }));

  const at = $derived(where(path));
  let last = $state.raw({ role: 'inbox', id: '', message: '' }); // the folder that is shown, also while one writes
  const folders = $derived(box ? arranged(box.folders, own.lang) : []);
  const folder = $derived(box ? folderAt(box.folders, last) : undefined);
  const nameOf = (f) => (own.has(`folder.${f.role}`) ? t(`folder.${f.role}`) : f.name);
  const figure = (f) => (f.role === 'drafts' ? f.total : f.unread);
  const outgoing = $derived(['sent', 'drafts'].includes(folder?.role));

  let query = $state(''); // what is searched for, '' for the folder's own list
  let typed = $state('');
  let open = $state.raw(null); // the message that is open, {id} until it is read
  let failed = $state.raw(null); // why it could not be read
  let draft = $state.raw(null);
  let turned = $state(0); // the draft changed, for the same reason as seen
  let quote = $state.raw(null); // the message that is answered, under the form
  let heading = $state('new_message');
  let note = $state(''); // what the form says of the message it is made from
  let left = null; // the draft that was written last, which may still be being kept
  let told = $state('');
  let bad = $state('');
  let undo = $state.raw(null); // what puts the last change back
  let unfolded = $state(false); // the folders, on a small screen
  let reads = 0;

  const quiet = () => {
    told = bad = '';
    undo = null;
  };

  // The figures beside the folders, and whether there is a mailbox at all.
  async function look() {
    try {
      box = await call('box');
      wrong = null;
    } catch (e) {
      if (!box) wrong = e; // else the page goes on with what it has, and the list says what is wrong
    }
  }

  $effect(() => {
    const to = at;
    untrack(() => {
      if (to && !to.write) last = to;
      if (!to?.write && draft) leave();
      if (to?.write && !draft) begin({});
    });
  });

  // A folder's list, or what was searched for in all of the mail.
  const shown = $derived(folder ? `${folder.id} ${query}` : '');
  $effect(() => {
    if (shown) untrack(() => messages.open(query ? '' : folder.id, query));
  });

  const reading = $derived(at?.message ?? '');
  $effect(() => {
    const id = reading;
    untrack(() => {
      if (id) read(id);
      else open = failed = null;
    });
  });

  async function read(id) {
    const turn = ++reads;
    failed = null;
    open = messages.rows?.find((m) => m.id === id) ?? { id };
    try {
      const m = await call('message', { id });
      if (turn !== reads) return;
      open = m;
      if (!m.seen && !m.draft) mark(m, { seen: true }, true);
    } catch (e) {
      if (turn === reads) failed = e;
    }
  }

  /** Marks the open message. quietly: what opening it does by itself is not an
   *  error to tell of. */
  async function mark(m, change, quietly = false) {
    try {
      await call('mark', { ids: [m.id], ...change });
      messages.put([m.id], change);
      if (open?.id === m.id) open = { ...open, ...change };
      look();
    } catch (e) {
      if (!quietly) bad = say(e);
    }
  }

  async function unread(m) {
    quiet();
    router.go(pathOf(folder)); // else it would be read again at once
    await mark(m, { seen: false });
  }

  // After something was done to the open message the list is where one goes on.
  const back = () => router.go(pathOf(folder ?? last));

  async function move(m, to) {
    quiet();
    const from = m.folders?.[0];
    try {
      await call('move', { ids: [m.id], folder: to.id });
    } catch (e) {
      bad = say(e);
      return;
    }
    messages.drop([m.id]);
    back();
    told = to.role === 'trash' ? t('trashed') : t('moved_to', { name: nameOf(to) });
    if (from && from !== to.id) undo = () => putBack(m, from);
    look();
  }

  async function putBack(m, from) {
    quiet();
    try {
      await call('move', { ids: [m.id], folder: from });
      told = t('put_back');
      messages.again();
      look();
    } catch (e) {
      bad = say(e);
    }
  }

  async function remove(m) {
    const trash = box.folders.find((f) => f.role === 'trash');
    if (trash && !m.folders?.includes(trash.id)) return move(m, trash);
    quiet();
    try {
      await call('delete', { ids: [m.id] });
    } catch (e) {
      bad = say(e);
      return;
    }
    messages.drop([m.id]);
    back();
    told = t('purged');
    look();
  }

  // WRITING

  function begin(from, title = 'new_message', under = null, about = '') {
    draft = new Draft(call, (p, file, on) => session.put(p, file, on, 'POST'), from, () => turned++);
    heading = title;
    quote = under;
    note = about;
  }

  function write(from, title, under, about) {
    quiet();
    begin(from, title, under, about);
    router.go('/mail/write');
  }

  const said = (m) => `${t('wrote', { name: m.from[0]?.name || m.from[0]?.address || '', date: date(m.received) })}\n\n${m.text}`;

  function answer(m, all) {
    const { to, cc } = answerTo(m, box.address, all);
    write({ answers: m.id, to: written(to), cc: written(cc), subject: reSubject(m.subject) }, 'reply', m);
  }

  function forward(m) {
    const { whole, files } = passedOn(m, t('unnamed'), t('message'));
    write({ subject: fwdSubject(m.subject), text: m.text.trim() ? `\n\n${said(m)}` : '', files }, 'forward', null, whole ? 'goes_whole' : '');
  }

  const goOn = (m) =>
    write({ id: m.id, to: written(m.to), cc: written(m.cc), bcc: written(m.bcc), subject: m.subject, text: m.text, files: m.files.map((f, i) => ({ message: m.id, file: i, name: f.name || t('unnamed'), size: f.size })) }, 'draft');

  // Somewhere else was gone to: what was written is kept, and the page comes
  // back to it when it could not be.
  async function leave() {
    const d = draft;
    const was = [heading, quote, note];
    draft = null;
    left = d;
    try {
      const fresh = d.dirty;
      await d.save();
      const out = d.leftOut;
      if (out) told = t('kept_without', { address: out });
      else if (fresh) told = t('kept');
      else return;
      if (folder?.role === 'drafts') messages.again();
      look();
    } catch {
      if (draft) return; // another is being written by now; this one is the browser's to warn of no more
      draft = d;
      [heading, quote, note] = was;
      router.go('/mail/write');
    }
  }

  function sent({ filed, missed }) {
    close(filed ? t('sent') : t('sent_not_filed'));
    if (missed.length) bad = t('sent_but', { who: missed.join(', ') });
  }

  function close(words) {
    draft = null;
    back();
    told = words;
    messages.again();
    look();
  }

  // The same person signed in again: what the ended session refused is asked anew.
  onMount(() =>
    session.onBack(() => {
      look();
      messages.again();
      if (failed && reading) read(reading);
      if (draft?.dirty) draft.save().catch(() => {});
    }));
  onMount(() =>
    session.onOut(async () => {
      await left?.save();
      if (!draft) return;
      await draft.save();
      if (draft?.sending) throw new NotYet('files_going');
      if (draft?.leftOut) throw new NotYet('bad_address', { address: draft.leftOut });
    }));
  onMount(() => keepFocus());
  onMount(look);

  // Nothing is sent to the page by itself: it asks each minute while it is looked at.
  onMount(() => {
    const timer = setInterval(() => {
      if (document.hidden || !box) return;
      look();
      messages.again();
    }, 60_000);
    return () => clearInterval(timer);
  });

  $effect(() => {
    if (!(turned, draft?.dirty || draft?.sending)) return;
    const stay = (e) => e.preventDefault();
    addEventListener('beforeunload', stay);
    return () => removeEventListener('beforeunload', stay);
  });
  // To another application: what was written since the last save is kept too.
  onDestroy(() => {
    draft?.files.forEach((f) => !f.upload && !f.message && f.stop?.());
    if (draft?.dirty) draft.save().catch(() => {});
  });

  function search(e) {
    e.preventDefault();
    quiet();
    query = typed.trim();
    if (at?.message || at?.write) back();
  }

  function chose(e) {
    quiet();
    query = typed = '';
    unfolded = false;
    router.click(e);
  }

  function end(node) {
    const o = new IntersectionObserver((all) => all.some((x) => x.isIntersecting) && messages.more(), { rootMargin: '300px' });
    o.observe(node);
    return () => o.disconnect();
  }

  const whom = (m) => {
    const ps = outgoing && !query ? m.to : m.from;
    const names = ps.map((p) => p.name || p.address).join(', ');
    return outgoing && !query ? t('to_whom', { names: names || t('nobody_yet') }) : names || t('no_sender');
  };
  const states = ['mail.no_mailbox', 'mail.broken', 'mail.disabled'];
</script>

{#if wrong}
  <main class="card">
    <h1>{t('mail')}</h1>
    <p role={states.includes(wrong.name) ? undefined : 'alert'}>{say(wrong)}</p>
    {#if !states.includes(wrong.name)}<button onclick={look}>{t('again')}</button>{/if}
  </main>
{:else if !box}
  <p class="still" aria-live="polite">{t('opening')}</p>
{:else}
  <p class="gone" aria-live="polite">{told}</p>
  {#if told || bad}
    <div class="note">
      {#if bad}<span class="bad" role="alert">{bad}</span>{:else}<span aria-hidden="true">{told}</span>{/if}
      {#if undo}<button class="quiet" onclick={undo}>{t('undo')}</button>{/if}
    </div>
  {/if}
  <main class={['mail', (reading || at?.write) && 'reading']}>
    <nav class={['folds', unfolded && 'all']} aria-label={t('folders')}>
      <button onclick={() => write({})}>{t('write')}</button>
      <button class="quiet which" aria-expanded={unfolded} onclick={() => (unfolded = !unfolded)}><bdi>{folder ? nameOf(folder) : t('folders')}</bdi></button>
      <ul>
        {#each folders as f (f.id)}
          <li><a href={pathOf(f)} onclick={chose} aria-current={f === folder && !query ? 'page' : undefined}>
            <bdi>{nameOf(f)}</bdi>{#if figure(f)}<span class="hint">{new Intl.NumberFormat(own.lang).format(figure(f))} <span class="gone">{t(f.role === 'drafts' ? 'n_drafts' : 'n_unread')}</span></span>{/if}
          </a></li>
        {/each}
      </ul>
    </nav>
    <section class="list" aria-label={t('messages')}>
      <form role="search" onsubmit={search}>
        <input type="search" bind:value={typed} maxlength="200" placeholder={t('search_all')} aria-label={t('search_all')}>
        <button class="quiet">{t('search')}</button>
      </form>
      <svelte:element this={reading || at?.write ? 'h2' : 'h1'} class="of"><bdi>{query ? t('found_for', { query }) : folder ? nameOf(folder) : t('no_folder')}</bdi></svelte:element>
      {#if list.error}
        <p class="bad" role="alert">{say(list.error)}</p>
        <p><button onclick={() => messages.again()}>{t('again')}</button></p>
      {/if}
      {#if list.rows?.length}
        <ul>
          {#each list.rows as m (m.id)}
            <li><a href={pathOf(folder, m.id)} onclick={(e) => (quiet(), router.click(e))} class={['m', !m.seen && !m.draft && 'new']} aria-current={m.id === reading ? 'true' : undefined}>
              <span class="whom"><bdi>{whom(m)}</bdi>{#if !m.seen && !m.draft}<span class="gone">{t('unread')}</span>{/if}</span>
              <span class="hint">{#if m.flagged}<span title={t('flagged')}>{'⚑'}<span class="gone">{t('flagged')}</span></span>{/if} {#if m.attachments}<span title={t('has_files')}>{'⌇'}<span class="gone">{t('has_files')}</span></span>{/if} <time datetime={new Date(m.received * 1000).toISOString()}>{when(m.received, own.lang)}</time></span>
              <span class="subject"><bdi>{m.bare ? t('bare') : m.subject || t('no_subject')}</bdi></span>
              <span class="hint preview"><bdi>{m.preview}</bdi></span>
            </a></li>
          {/each}
        </ul>
      {:else if list.rows && !list.busy && !list.error}
        <p class="empty">{t(query ? 'nothing_found' : 'nothing_here')}</p>
      {/if}
      {#if list.busy && !list.rows}<p class="empty" aria-live="polite">{t('reading')}</p>{/if}
      {#if list.left && !list.busy}
        {#key list.rows.length}<p class="empty" {@attach end}><button class="quiet" onclick={() => messages.more()}>{t('more')}</button></p>{/key}
      {/if}
    </section>
    <section class="read" aria-label={t(at?.write ? 'writing' : 'message')}>
      {#if at?.write && draft}
        {#key draft.key}
          <Writer speech={own} {draft} {turned} {quote} {heading} {note} {said} onback={back}
            onsent={sent} onkept={() => close(t('kept'))} ondropped={() => close(t('draft_deleted'))} />
        {/key}
      {:else if open && reading}
        {#key open.id}
          <Reader speech={own} message={open} {failed} {folders} {nameOf} {folder} again={() => read(reading)} onback={back}
            {answer} {forward} {goOn} {move} {remove} {unread} flag={(m) => (quiet(), mark(m, { flagged: !m.flagged }))} />
        {/key}
      {:else if !at}
        <p class="empty"><a href="/mail" onclick={router.click}>{t('to_inbox')}</a></p>
      {:else}
        <p class="empty">{t('choose')}</p>
      {/if}
    </section>
  </main>
{/if}
