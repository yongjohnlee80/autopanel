<script>
  // The drive's page: its lists, and what is done to one entry at a time. After
  // every change the list is read again: the page shows what the core answered,
  // never what it expects.
  import { onDestroy, onMount, untrack } from 'svelte';
  import { fileAt, fileNamed, Folder, folderAt, may, where } from './folder.js';
  import { Queue, State } from './queue.js';
  import words from './words/index.js';
  import Ask from './Ask.svelte';
  import Devices from './Devices.svelte';
  import MoveTo from './MoveTo.svelte';
  import Sending from './Sending.svelte';
  import Share from './Share.svelte';
  import { keepFocus } from '../lib/focus.js';
  import Versions from './Versions.svelte';

  let { session, speech, router, path } = $props();
  const own = $derived(speech.with(words));
  const { t, say, size, date } = $derived(own);

  const call = (verb, param) => session.call(verb, param);
  let seen = $state(0); // the list below is not Svelte's to watch: this says that it changed
  const folder = new Folder(call, () => seen++);
  const list = $derived((seen, { at: folder.at, path: folder.path, nodes: folder.nodes, next: folder.next, state: folder.state, error: folder.error }));
  const at = $derived(where(path));
  const devices = $derived(path === '/drive/devices'); // no list of the drive's, but a page beside them

  let moved = $state(0); // the same for the queue
  let shown = 0; // how many files of the queue the list has been read for
  const queue = new Queue(call, (...a) => session.put(...a), () => {
    moved++;
    arrived();
  });
  const files = $derived((moved, queue.files.map((f) => ({ ...f, of: f }))));
  let picker = $state(null);
  let over = $state(false); // files are held over the page
  let quota = $state(null);
  let deviceHost = $state(null); // where devices open the drive, as last heard; '': nowhere
  let ask = $state.raw(null); // the question that is open: {act, entry, folder, done, close}
  let told = $state(''); // what was done, for a person who can't see it
  let news = $state(''); // the same, while a dialog is open: a reader is told of nothing behind one
  let failed = $state('');
  let undo = $state(null); // the entry that was put in the trash last

  $effect(() => {
    const to = at;
    untrack(() => {
      ask = null; // it was about the list that was left
      undo = null;
      told = news = failed = '';
      if (to) folder.open(to);
    });
  });
  onMount(() => {
    figures();
    // The same person signed in again: what the ended session refused is asked anew.
    return session.onBack(() => {
      failed = '';
      figures();
      if (at) folder.again();
      queue.back();
    });
  });
  // A moment after the dialog has gone, for the page is there again for a reader only then.
  $effect(() => {
    if (ask || !news) return;
    const words = news;
    const wait = setTimeout(() => {
      told = words;
      news = '';
    }, 200);
    return () => clearTimeout(wait);
  });
  onMount(() => keepFocus());
  onDestroy(() => queue.files.forEach((f) => queue.stop(f))); // signed out: nobody is there to be told

  // Closing the tab would leave something undone: the browser asks first.
  $effect(() => {
    if (!(moved, queue.busy)) return;
    const stay = (e) => e.preventDefault();
    addEventListener('beforeunload', stay);
    return () => removeEventListener('beforeunload', stay);
  });

  // Reads the list again for what has arrived: once the queue rests, or after ten
  // files, since each reading is a request that the queue could use.
  function arrived() {
    const done = queue.files.filter((f) => f.state === State.done).length;
    if (done < shown) shown = done; // the list of them was cleared
    if (done === shown || (done - shown < 10 && queue.files.some((f) => f.state === State.sending || f.state === State.waiting))) return;
    shown = done;
    if (at) folder.again(); // a long list is left as it is: a file that was sent may have been moved by now
    figures();
  }

  function send(chosen) {
    failed = '';
    const none = queue.add(chosen, at.folder);
    if (none) failed = t('too_many_files', { n: none });
  }

  function picked() {
    send(picker.files);
    picker.value = ''; // the same file can be picked again
  }

  const holdsFiles = (e) => sends && e.dataTransfer?.types.includes('Files');

  function held(e) {
    if (!holdsFiles(e)) return;
    e.preventDefault();
    over = true;
  }

  function left(e) {
    if (!e.currentTarget.contains(e.relatedTarget)) over = false;
  }

  function drop(e) {
    over = false;
    if (!holdsFiles(e)) return;
    e.preventDefault();
    const items = [...e.dataTransfer.items].filter((i) => i.kind === 'file');
    const chosen = items.filter((i) => !i.webkitGetAsEntry?.()?.isDirectory).map((i) => i.getAsFile()).filter(Boolean);
    if (chosen.length) send(chosen);
    if (chosen.length < items.length) failed = t('no_folders_sent');
  }

  const sends = $derived(at && at.of === '' && list.state !== 'failed');

  const title = $derived.by(() => {
    if (!at) return t('no_such');
    if (at.of === 'trash') return t('trash');
    if (at.of === 'shared') return t('shared');
    return list.path.at(-1)?.name ?? (at.folder ? t('folder') : t('my_files'));
  });

  const about = (entry) => [entry.kind === 'folder' ? t('folder') : size(entry.size), date(entry.trashed || entry.changed), ...(entry.owner ? [t('of', { name: entry.owner })] : [])].join(' · ');

  // Asked for once, and after what changes them: the gate counts a person's
  // requests, and a click is to cost one.
  async function figures() {
    try {
      quota = await call('drive.quota', {});
      deviceHost = quota.device_host ?? '';
    } catch {
      quota = null; // the list says what is wrong; the figures are only left out
    }
  }

  // What a change leaves in the list that is shown.
  function leaves(verb, param, entry) {
    const gone = ['drive.node.trash', 'drive.node.purge'].includes(verb) || (verb === 'drive.node.move' && (param.to ?? 0) !== at?.folder) || at?.of === 'trash';
    return gone ? { drop: param.id } : { put: [entry] };
  }

  /** Makes a change, then shows it in the list. A refusal is thrown to the question
   *  that asked, or said over the list. One that is answered when another list is
   *  shown is not told of there. */
  async function change(verb, param, words, thrown = false) {
    failed = told = news = ''; // the same words twice would be told once
    const from = at;
    let entry;
    try {
      entry = await call(verb, param);
    } catch (e) {
      if (thrown) throw e;
      failed = say(e);
      return false;
    }
    if (at === from) news = words;
    await Promise.all([folder.again(at === from ? leaves(verb, param, entry) : {}), ...(verb === 'drive.node.purge' ? [figures()] : [])]);
    return at === from;
  }

  async function trash(entry) {
    if (await change('drive.node.trash', { id: entry.id }, t('trashed', { name: entry.name }))) undo = entry;
  }

  async function putBack(entry) {
    undo = null;
    await change('drive.node.restore', { id: entry.id }, t('restored', { name: entry.name }));
  }

  // What a question does. It keeps the folder and the entry it was asked about:
  // the address can change under it, by the browser's back button too.
  const does = {
    add: (q, name) => change('drive.folder.add', { folder: q.folder || undefined, name }, t('added', { name }), true),
    rename: (q, name) => change('drive.node.rename', { id: q.entry.id, name }, t('renamed', { name }), true),
    purge: (q) => change('drive.node.purge', { id: q.entry.id }, t('purged', { name: q.entry.name }), true),
    versions: (q, content) => change('drive.node.previous.restore', { id: q.entry.id, content }, t('brought_back', { name: q.entry.name }), true),
    move: (q, to) => change('drive.node.move', { id: q.entry.id, to: to || undefined }, t('moved', { name: q.entry.name }), true),
  };

  /** Opens a question about the list that is shown, or about one entry of it. */
  function question(act, entry) {
    const q = { act, entry, folder: at.folder };
    q.done = (given) => does[act](q, given);
    q.close = () => {
      if (ask === q) ask = null; // an answer that comes late closes no other question
    };
    ask = q;
  }

  // The next page is read as its end comes into view.
  function end(node) {
    const o = new IntersectionObserver((all) => all.some((x) => x.isIntersecting) && folder.more(), { rootMargin: '400px' });
    o.observe(node);
    return () => o.disconnect();
  }
</script>

<nav class="tabs" aria-label={t('lists')}>
  <a href="/drive" onclick={router.click} aria-current={path === '/drive' ? 'page' : undefined}>{t('my_files')}</a>
  <a href="/drive/shared" onclick={router.click} aria-current={at?.of === 'shared' ? 'page' : undefined}>{t('shared')}</a>
  <a href="/drive/trash" onclick={router.click} aria-current={at?.of === 'trash' ? 'page' : undefined}>{t('trash')}</a>
  {#if devices || deviceHost}<a href="/drive/devices" onclick={router.click} aria-current={devices ? 'page' : undefined}>{t('devices')}</a>{/if}
</nav>
<main class={['wide', over && 'over-it']} ondragover={held} ondragleave={left} ondrop={drop}>
  {#if devices}
    <Devices {session} speech={own} {call} host={deviceHost} />
  {:else}
  {#if at?.folder && list.path.length > 1}
    <nav aria-label={t('way')}>
      <ol class="way">
        {#each list.path.slice(0, -1) as step (step.id)}
          <li><a href={folderAt(step.id)} onclick={router.click}><bdi>{step.name}</bdi></a></li>
        {/each}
      </ol>
    </nav>
  {/if}
  <div class="top">
    <h1><bdi>{title}</bdi></h1>
    {#if sends}
      <span class="acts">
        <button onclick={() => picker.click()}>{t('send_files')}</button>
        <button class="quiet" onclick={() => question('add')}>{t('new_folder')}</button>
        <input bind:this={picker} type="file" multiple hidden aria-label={t('send_files')} onchange={picked}>
      </span>
    {/if}
  </div>
  {#if quota}
    <p class="hint">{t('figures', { used: size(quota.used), allowed: size(quota.allowed) })}</p>
  {/if}
  <p class="gone" aria-live="polite">{told}</p>
  {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
  {#if undo}
    <p class="done"><span>{t('trashed', { name: undo.name })}</span> <button class="quiet" onclick={() => putBack(undo)}>{t('undo')}</button></p>
  {/if}
  {/if}

  <Sending speech={own} {queue} {files} there={(where, name) => fileNamed(call, where, name).catch(() => null)} />

  {#if devices}
    <!-- its list is its own -->
  {:else if !at}
    <p><a href="/drive" onclick={router.click}>{t('my_files')}</a></p>
  {:else}
    {#if list.state === 'failed'}
      <p class="bad" role="alert">{say(list.error)}</p>
      <p><button onclick={() => folder.again()}>{t('again')}</button></p>
    {/if}
    {#if list.nodes.length}
      <ul class="rows">
        {#each list.nodes as entry (entry.id)}
          <li>
            <span class="what" aria-hidden="true">{entry.kind === 'folder' ? '▸' : '·'}</span>
            <span class="name">
              {#if at.of === 'trash'}
                <bdi>{entry.name}</bdi>
              {:else if entry.kind === 'folder'}
                <a href={folderAt(entry.id)} onclick={router.click}><bdi>{entry.name}</bdi></a>
              {:else}
                <a href={fileAt(entry.id)} download={entry.name}><bdi>{entry.name}</bdi></a>
              {/if}
              <span class="hint">
                {about(entry)}
              </span>
            </span>
            <span class="acts">
              {#if may(entry, at).rename}<button class="quiet" aria-label={t('rename_it', { name: entry.name })} onclick={() => question('rename', entry)}>{t('rename')}</button>{/if}
              {#if may(entry, at).move}<button class="quiet" aria-label={t('move_it', { name: entry.name })} onclick={() => question('move', entry)}>{t('move')}</button>{/if}
              {#if may(entry, at).versions}<button class="quiet" aria-label={t('versions_of', { name: entry.name })} onclick={() => question('versions', entry)}>{t('versions')}</button>{/if}
              {#if may(entry, at).share}<button class="quiet" aria-label={t('share_it', { name: entry.name })} onclick={() => question('share', entry)}>{t('share')}</button>{/if}
              {#if may(entry, at).trash}<button class="quiet" aria-label={t('remove_it', { name: entry.name })} onclick={() => trash(entry)}>{t('remove')}</button>{/if}
              {#if may(entry, at).restore}<button class="quiet" aria-label={t('restore_it', { name: entry.name })} onclick={() => putBack(entry)}>{t('restore')}</button>{/if}
              {#if may(entry, at).purge}<button class="quiet" aria-label={t('purge_it', { name: entry.name })} onclick={() => question('purge', entry)}>{t('purge')}</button>{/if}
            </span>
          </li>
        {/each}
      </ul>
    {:else if list.state === 'read' && !list.next}
      <p class="hint">{t(at.of === 'trash' ? 'empty_trash' : at.of === 'shared' ? 'empty_shared' : 'empty')}</p>
    {/if}
    {#if list.state === 'reading' || list.state === 'more'}<p class="hint" aria-live="polite">{t('reading')}</p>{/if}
    {#if list.state === 'read' && list.next}
      {#key list.next}<p {@attach end}><button class="quiet" onclick={() => folder.more()}>{t('more')}</button></p>{/key}
    {/if}
  {/if}
</main>

{#if ask}
  {#key ask}
    {#if ask.act === 'move'}
      <MoveTo {session} speech={own} {call} question={ask} from={list.path} />
    {:else if ask.act === 'share'}
      <Share {session} speech={own} {call} question={ask} />
    {:else if ask.act === 'versions'}
      <Versions {session} speech={own} {call} question={ask} />
    {:else}
      <Ask {session} speech={own} question={ask} />
    {/if}
  {/key}
{/if}
