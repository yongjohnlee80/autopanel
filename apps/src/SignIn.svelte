<script>
  let { session, speech, notice, done } = $props();
  const { t, say } = $derived(speech);
  let name = $state('');
  let passphrase = $state('');
  let code = $state('');
  let busy = $state(false);
  let failed = $state('');

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    failed = '';
    try {
      const user = await session.signIn(name.trim(), passphrase, code.replaceAll(' ', ''));
      passphrase = '';
      done(user);
    } catch (err) {
      failed = say(err);
      code = ''; // used or wrong: a code is good once
    } finally {
      busy = false;
    }
  }
</script>

<main class="card">
  <h1>{t('sign_in')}</h1>
  {#if notice && !failed}<p role="status">{notice}</p>{/if}
  <form onsubmit={submit}>
    <label>{t('name')}
      <input bind:value={name} name="username" autocomplete="username" autocapitalize="none" spellcheck="false" required maxlength="32">
    </label>
    <label>{t('passphrase')}
      <input bind:value={passphrase} type="password" name="password" autocomplete="current-password" required>
    </label>
    <label>{t('code')} <span class="hint">{t('code_hint')}</span>
      <input bind:value={code} name="code" inputmode="numeric" autocomplete="one-time-code" spellcheck="false" maxlength="16">
    </label>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <button disabled={busy}>{busy ? t('signing_in') : t('sign_in')}</button>
  </form>
</main>
