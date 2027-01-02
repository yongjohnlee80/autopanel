<script>
  // One question over the page: a change, and what is typed for it. Refused, it stays
  // with what was typed. One that only asks for a yes starts on No.
  import { onMount, untrack } from 'svelte';
  import { failure } from './change.js';

  let { session, speech, title, act, yes = false, done, late, close, children } = $props();
  const { t } = $derived(speech);
  let busy = $state(false);
  let failed = $state('');
  let shut = false;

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
      if (shut) late(failure(speech, err)); // put away meanwhile: it is said on the page
      failed = failure(speech, err);
      busy = false;
    }
  }

  function gone() {
    shut = true;
    close();
  }
</script>

<dialog {@attach open} onclose={gone} aria-labelledby="ask-title">
  <form onsubmit={submit}>
    <h2 id="ask-title">{title}</h2>
    {@render children()}
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class="acts">
      <button type="button" class="quiet" onclick={gone}>{t(yes ? 'no' : 'cancel')}</button>
      <button disabled={busy}>{act}</button>
    </p>
  </form>
</dialog>
