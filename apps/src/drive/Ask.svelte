<script>
  // One question over the page: a name for a folder or a new one for an entry,
  // or whether to remove something for good.
  import { onMount, untrack } from 'svelte';

  let { session, speech, question } = $props();
  // Its own question, taken once: a property is read anew each time, and the page
  // may have another question by then, or none.
  const { act, entry, done, close } = untrack(() => question);
  const name = entry?.name ?? '';
  const { t, say } = $derived(speech);
  let given = $state(name);
  let busy = $state(false);
  let failed = $state('');

  onMount(() => session.onBack(() => (failed = ''))); // what is typed stays

  const open = (node) => node.showModal(); // the browser gives the focus back as it closes

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await done(given);
      close();
    } catch (err) {
      failed = say(err);
      busy = false;
    }
  }
</script>

<dialog {@attach open} onclose={close} aria-labelledby="ask-title">
  <form onsubmit={submit}>
    <h2 id="ask-title">{t(act === 'add' ? 'new_folder' : act === 'rename' ? 'rename_it' : 'purge_it', { name })}</h2>
    {#if act === 'purge'}
      <p>{t('purge_why')}</p>
    {:else}
      <!-- svelte-ignore a11y_autofocus -->
      <label>{t('name')}<input bind:value={given} required maxlength="255" autocomplete="off" spellcheck="false" autofocus></label>
    {/if}
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class="acts">
      <button type="button" class="quiet" onclick={close}>{t('cancel')}</button>
      <button disabled={busy}>{t(act === 'add' ? 'add' : act === 'rename' ? 'rename' : 'purge')}</button>
    </p>
  </form>
</dialog>
