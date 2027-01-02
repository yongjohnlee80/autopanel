<script>
  // One question over the page: a change, and what is typed for it. Refused, it stays
  // with what was typed. One that only asks for a yes starts on No. While its call is in
  // flight it can't be put away: asked again, it would be done twice.
  import { onMount, untrack } from 'svelte';
  import { failure } from './change.js';

  let { session, speech, title, act, yes = false, done, close, children } = $props();
  const { t } = $derived(speech);
  let busy = $state(false);
  let failed = $state('');

  onMount(() => session.onBack(() => (failed = '')));

  const open = (node) => untrack(() => {
    node.showModal();
    if (yes) node.querySelector('.acts button').focus();
  });

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await done();
    } catch (err) {
      failed = failure(speech, err);
      busy = false;
    }
  }

  // A browser lets a second Escape through: the question opens again then.
  const gone = (e) => (busy && e.currentTarget.isConnected ? e.currentTarget.showModal() : close());
</script>

<dialog {@attach open} oncancel={(e) => busy && e.preventDefault()} onclose={gone} aria-labelledby="ask-title" aria-busy={busy}>
  <form onsubmit={submit}>
    <h2 id="ask-title">{title}</h2>
    {@render children()}
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class={busy ? 'hint' : 'gone'} role="status">{busy ? t('working') : ''}</p>
    <p class="acts">
      <button type="button" class="quiet" disabled={busy} onclick={close}>{t(yes ? 'no' : 'cancel')}</button>
      <button disabled={busy}>{act}</button>
    </p>
  </form>
</dialog>
