<script>
  // What a file of one's own held before it was replaced, and one of them back.
  import { onMount, untrack } from 'svelte';

  let { session, speech, call, question } = $props();
  const { entry, done, close } = untrack(() => question);
  const { t, say, size, date } = $derived(speech);
  let versions = $state(null);
  let next = $state('');
  let busy = $state(false);
  let failed = $state('');

  async function read(after = '') {
    failed = '';
    try {
      const page = await call('drive.node.previous.list', { id: entry.id, after: after || undefined });
      versions = after ? versions.concat(page.versions) : page.versions;
      next = page.next ?? '';
    } catch (e) {
      failed = say(e);
    }
  }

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

  onMount(() => session.onBack(() => read()));

  const open = (node) => untrack(() => {
    read();
    node.showModal();
  });
</script>

<dialog {@attach open} onclose={close} aria-labelledby="versions-title">
  <h2 id="versions-title">{t('versions_of', { name: entry.name })}</h2>
  <p class="hint">{t('versions_why')}</p>
  {#if versions?.length}
    <ul class="rows pick">
      {#each versions as v (v.content)}
        <li>
          <span class="name">{t('until', { date: date(v.kept) })}<span class="hint">{[size(v.size), ...(v.by ? [t('of', { name: v.by })] : [])].join(' · ')}</span></span>
          <span class="acts"><button class="quiet" disabled={busy} aria-label={t('bring_back_it', { date: date(v.kept) })} onclick={() => restore(v.content)}>{t('bring_back')}</button></span>
        </li>
      {/each}
    </ul>
    {#if next}<p><button class="quiet" onclick={() => read(next)}>{t('more')}</button></p>{/if}
  {:else if versions}
    <p>{t('no_versions')}</p>
  {:else if !failed}
    <p class="hint" aria-live="polite">{t('reading')}</p>
  {/if}
  {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
  <p class="acts"><button class="quiet" onclick={close}>{t('close')}</button></p>
</dialog>
