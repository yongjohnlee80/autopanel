<script>
  import { say } from './lib/words.js';

  let { session, notice, done } = $props();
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
  <h1>Sign in</h1>
  {#if notice && !failed}<p role="status">{notice}</p>{/if}
  <form onsubmit={submit}>
    <label>Name
      <input bind:value={name} name="username" autocomplete="username" autocapitalize="none" spellcheck="false" required maxlength="32">
    </label>
    <label>Passphrase
      <input bind:value={passphrase} type="password" name="password" autocomplete="current-password" required>
    </label>
    <label>Code <span class="hint">from your authenticator, if you have set one up</span>
      <input bind:value={code} name="code" inputmode="numeric" autocomplete="one-time-code" spellcheck="false" maxlength="16">
    </label>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <button disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button>
  </form>
</main>
