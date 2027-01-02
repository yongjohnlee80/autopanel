<script>
  // One question over the page: a change, and what is typed for it. Refused, it stays
  // with what was typed. One that only asks for a yes starts on No. While its call is in
  // flight it can't be put away: asked again, it would be done twice. Where the change
  // needs a fresh code and none stands, the code is asked for here too, and given first.
  import { onMount, untrack } from 'svelte';
  import { failure } from './change.js';

  let { session, speech, title, act, yes = false, fresh, needs = false, done, close, children } = $props();
  const { t } = $derived(speech);
  let busy = $state(false);
  let failed = $state('');
  let code = $state('');
  let stands = $state(untrack(() => fresh?.stands()));
  const asks = $derived(needs && !stands);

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
    let sent = false; // the change itself: what fails before it is not done for sure
    try {
      if (asks) {
        const given = code.trim();
        code = ''; // each is good once
        await fresh.give(given);
        stands = true;
      }
      sent = true;
      await done();
    } catch (err) {
      if (err.name === 'app.fresh_code') {
        fresh.over();
        stands = false;
      }
      failed = sent ? failure(speech, err) : speech.say(err);
      busy = false;
    }
  }

  // A browser lets a second Escape through: the question opens again then.
  const gone = (e) => (busy && e.currentTarget.isConnected ? e.currentTarget.showModal() : close());
</script>

<dialog {@attach open} oncancel={(e) => busy && e.preventDefault()} onclose={gone} aria-labelledby="ask-title" aria-busy={busy}>
  <form onsubmit={submit}>
    <h2 id="ask-title">{title}</h2>
    <fieldset disabled={busy}>
      {@render children()}
      {#if asks}
        <label>{t('code_again')}<input bind:value={code} required maxlength="12" inputmode="numeric" autocomplete="one-time-code" spellcheck="false"></label>
      {/if}
    </fieldset>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class={busy ? 'hint' : 'gone'} role="status">{busy ? t('working') : ''}</p>
    <p class="acts">
      <button type="button" class="quiet" disabled={busy} onclick={close}>{t(yes ? 'no' : 'cancel')}</button>
      <button disabled={busy}>{act}</button>
    </p>
  </form>
</dialog>
