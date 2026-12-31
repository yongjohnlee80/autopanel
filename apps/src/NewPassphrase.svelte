<script>
  let { session, speech, user, done, signOut } = $props();
  const { t, say } = $derived(speech);
  let old = $state('');
  let next = $state('');
  let again = $state('');
  let busy = $state(false);
  let failed = $state('');

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    if (next !== again) {
      failed = t('new_differ');
      return;
    }
    busy = true;
    failed = '';
    try {
      await session.call('auth.passphrase.change', { old, new: next });
      done();
    } catch (err) {
      failed = say(err);
    } finally {
      busy = false;
    }
  }
</script>

<main class="card">
  <h1>{t('new_title')}</h1>
  <p>{t('new_why')}</p>
  <form onsubmit={submit}>
    <input class="gone" name="username" autocomplete="username" value={user.name} readonly tabindex="-1" aria-hidden="true">
    <label>{t('new_old')}
      <input bind:value={old} type="password" autocomplete="current-password" required>
    </label>
    <label>{t('new_next')}
      <input bind:value={next} type="password" autocomplete="new-password" required>
    </label>
    <label>{t('new_twice')}
      <input bind:value={again} type="password" autocomplete="new-password" required>
    </label>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <button disabled={busy}>{busy ? t('saving') : t('save')}</button>
    <button type="button" class="quiet" onclick={signOut}>{t('sign_out')}</button>
  </form>
</main>
