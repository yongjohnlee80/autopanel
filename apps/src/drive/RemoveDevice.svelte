<script>
  // Whether to end a device.
  import { onMount, untrack } from 'svelte';

  let { session, speech, device, done, close } = $props();
  const it = untrack(() => device);
  const { t, say } = $derived(speech);
  let busy = $state(false);
  let failed = $state('');

  onMount(() => session.onBack(() => (failed = '')));

  const open = (node) => node.showModal();

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await done(it);
    } catch (err) {
      failed = say(err);
      busy = false;
    }
  }
</script>

<dialog {@attach open} onclose={close} aria-labelledby="end-title">
  <form onsubmit={submit}>
    <h2 id="end-title">{t('dev_remove_it', { name: it.name })}</h2>
    <p>{t('dev_remove_why')}</p>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class="acts">
      <button type="button" class="quiet" onclick={close}>{t('cancel')}</button>
      <button disabled={busy}>{t('remove')}</button>
    </p>
  </form>
</dialog>
