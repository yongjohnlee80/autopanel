<script>
  // The drive's page: its lists, and what is done to one entry at a time. After
  // every change the list is read again: the page shows what the core answered,
  // never what it expects.
  import { onMount, untrack } from 'svelte';
  import { fileAt, Folder, folderAt, may, where } from './folder.js';
  import words from './words/index.js';
  import Ask from './Ask.svelte';
  import MoveTo from './MoveTo.svelte';

  let { session, speech, router, path } = $props();
  const own = $derived(speech.with(words));
  const { t, say, size, date } = $derived(own);

  const call = (verb, param) => session.call(verb, param);
  let seen = $state(0); // the list below is not Svelte's to watch: this says that it changed
  const folder = new Folder(call, () => seen++);
  const list = $derived((seen, { at: folder.at, path: folder.path, nodes: folder.nodes, next: folder.next, state: folder.state, error: folder.error }));
  const at = $derived(where(path));
  let quota = $state(null);
  let ask = $state.raw(null); // the question that is open: {act, entry, folder, done, close}
  let told = $state(''); // what was done, for a person who can't see it
  let failed = $state('');
  let undo = $state(null); // the entry that was put in the trash last

  $effect(() => {
    const to = at;
    untrack(() => {
      ask = null; // it was about the list that was left
      undo = null;
      told = failed = '';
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
    });
  });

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
    } catch {
      quota = null; // the list says what is wrong; the figures are only left out
    }
  }

  /** Makes a change, then reads the list again. A refusal is
   *  thrown to the question that asked, or said over the list. */
  async function change(verb, param, words, thrown = false) {
    failed = '';
    try {
      await call(verb, param);
    } catch (e) {
      if (thrown) throw e;
      failed = say(e);
      return false;
    }
    told = words;
    await Promise.all([folder.again(), ...(verb === 'drive.node.purge' ? [figures()] : [])]);
    return true;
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
</nav>
<main class="wide">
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
    {#if at && at.of === '' && list.state !== 'failed'}
      <button class="quiet" onclick={() => question('add')}>{t('new_folder')}</button>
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

  {#if !at}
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

{#if ask?.act === 'move'}
  <MoveTo {session} speech={own} {call} entry={ask.entry} from={list.path} done={ask.done} close={ask.close} />
{:else if ask}
  <Ask {session} speech={own} act={ask.act} name={ask.entry?.name ?? ''} done={ask.done} close={ask.close} />
{/if}
