<script>
  // What a file of one's own held before it was replaced, and one of them back.
  import { onMount, untrack } from 'svelte';
  import { Pages } from './pages.js';

  let { session, speech, call, question } = $props();
  const { entry, done, close } = untrack(() => question);
  const { t, say, size, date } = $derived(speech);
  let seen = $state(0); // the list below is not Svelte's to watch: this says that it changed
  const pages = new Pages(async (after) => {
    const { versions, next } = await call('drive.node.previous.list', { id: entry.id, after: after || undefined });
    return { rows: versions, next };
  }, (v) => v.content, () => seen++);
  const list = $derived((seen, { rows: pages.rows, next: pages.next, busy: pages.busy, error: pages.error }));
  let busy = $state(false);
  let failed = $state('');
  const wrong = $derived(failed || (list.error ? say(list.error) : ''));

  async function restore(content) {
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await done(content);
      close();
    } catch (e) {
      failed = say(e);
      busy = false;
    }
  }

  onMount(() => session.onBack(() => {
    failed = '';
    return pages.read();
  }));

  const open = (node) => untrack(() => {
    pages.read();
    node.showModal();
  });
</script>

<dialog {@attach open} onclose={close} aria-labelledby="versions-title">
  <h2 id="versions-title">{t('versions_of', { name: entry.name })}</h2>
  <p class="hint">{t('versions_why')}</p>
  {#if list.rows?.length}
    <ul class="rows pick">
      {#each list.rows as v (v.content)}
        <li>
          <span class="name">{t('until', { date: date(v.kept) })}<span class="hint">{[size(v.size), ...(v.by ? [t('of', { name: v.by })] : [])].join(' · ')}</span></span>
          <span class="acts"><button class="quiet" disabled={busy} aria-label={t('bring_back_it', { date: date(v.kept) })} onclick={() => restore(v.content)}>{t('bring_back')}</button></span>
        </li>
      {/each}
    </ul>
    {#if list.next}<p><button class="quiet" onclick={() => pages.more()}>{t('more')}</button></p>{/if}
  {:else if list.rows}
    <p>{t('no_versions')}</p>
  {:else if !wrong}
    <p class="hint" aria-live="polite">{t('reading')}</p>
  {/if}
  {#if wrong}<p class="bad" role="alert">{wrong}</p>{/if}
  <p class="acts"><button class="quiet" onclick={close}>{t('close')}</button></p>
</dialog>
