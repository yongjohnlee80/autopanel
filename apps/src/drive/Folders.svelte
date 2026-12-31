<script>
  // The folders of one's drive, walked: what a question about a folder shows. The
  // list is the caller's: a Folder, and which of its entries to offer. With shared,
  // what others shared is a second place to begin at.
  let { speech, folder, list, own = true, shared = false } = $props();
  const { t, say } = $derived(speech);
  let theirs = $state(false); // it began at what others shared
  const go = (of, id) => () => folder.open({ of, folder: id });
  const begin = (of) => () => {
    theirs = of === 'shared';
    folder.open({ of, folder: 0 });
  };
</script>

{#if shared}
  <p class="acts begin">
    <button type="button" class="quiet" aria-pressed={!theirs} onclick={begin('')}>{t('my_files')}</button>
    <button type="button" class="quiet" aria-pressed={theirs} onclick={begin('shared')}>{t('shared')}</button>
  </p>
{/if}
<ol class="way">
  {#if own}<li><button type="button" class="link" onclick={begin(theirs ? 'shared' : '')}>{t(theirs ? 'shared' : 'my_files')}</button></li>{/if}
  {#each list.path as step (step.id)}
    <li><button type="button" class="link" onclick={go('', step.id)}><bdi>{step.name}</bdi></button></li>
  {/each}
</ol>
{#if list.state === 'failed'}<p class="bad" role="alert">{say(list.error)}</p>{/if}
{#if list.folders.length}
  <ul class="rows pick">
    {#each list.folders as f (f.id)}
      <li><button type="button" class="link" onclick={go('', f.id)}><bdi>{f.name}</bdi></button></li>
    {/each}
  </ul>
{/if}
{#if list.state === 'reading' || list.state === 'more'}<p class="hint" aria-live="polite">{t('reading')}</p>
{:else if list.next}<p><button type="button" class="quiet" onclick={() => folder.more()}>{t('more')}</button></p>
{:else if list.state === 'read' && !list.folders.length}<p class="hint">{t('no_folders')}</p>{/if}
