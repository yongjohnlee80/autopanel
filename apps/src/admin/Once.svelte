<script>
  // An app password's secret, which is in the answer that made it and nowhere else. So
  // Escape does not put this away: only saying what came of it does.
  import { untrack } from 'svelte';
  import { failure } from './change.js';

  let { speech, device, made, settled } = $props();
  const { t, date } = $derived(speech);
  const given = $derived([['name', made.user], ['password', made.secret]]);
  const ways = $derived([['incoming', `${made.host}, ${made.imap}, SSL/TLS`], ['outgoing', `${made.host}, ${made.smtp}, SSL/TLS`], ['or', `${made.host}, ${made.submission}, STARTTLS`]]);
  let copied = $state('');
  let busy = $state(false);
  let failed = $state('');

  const open = (node) => untrack(() => node.showModal());

  async function copy(key, words, field) {
    try {
      await navigator.clipboard.writeText(words);
      copied = key;
    } catch {
      getSelection().selectAllChildren(field); // the browser allows no copy: it is marked, to be copied by hand
    }
  }

  async function end(signedIn) {
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await settled(signedIn);
    } catch (e) {
      failed = failure(speech, e);
      busy = false;
    }
  }
</script>

<dialog {@attach open} aria-labelledby="once-title" oncancel={(e) => e.preventDefault()} onkeydown={(e) => e.key === 'Escape' && e.preventDefault()}
  onclose={(e) => e.currentTarget.isConnected && e.currentTarget.showModal()}>
  <h2 id="once-title">{t('app_sign_in', { name: device })}</h2>
  <p class="hint">{t('app_once')}</p>
  {#each given as [key, words] (key)}
    <div class="give">
      <strong id="once-{key}">{t(key)}</strong>
      <code aria-labelledby="once-{key}">{words}</code>
      <button type="button" class="quiet" aria-label={t('copy_it', { what: t(key) })} onclick={(e) => copy(key, words, e.currentTarget.previousElementSibling)}>{t(copied === key ? 'copied' : 'copy')}</button>
    </div>
  {/each}
  <p class="gone" role="status">{copied ? t('copied_it', { what: t(copied) }) : ''}</p>
  <dl>
    {#each ways as [key, way] (key)}<dt>{t(key)}</dt><dd>{way}</dd>{/each}
  </dl>
  <p>{t('app_did', { time: date(made.expires_at) })}</p>
  {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
  <p class="acts">
    <button type="button" class="quiet" disabled={busy} onclick={() => end(false)}>{t('throw_away')}</button>
    <button type="button" disabled={busy} onclick={() => end(true)}>{t('it_signed_in')}</button>
  </p>
</dialog>
