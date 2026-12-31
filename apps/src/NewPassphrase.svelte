<script>
  import { say } from './lib/words.js';

  let { session, user, done, signOut } = $props();
  let old = $state('');
  let next = $state('');
  let again = $state('');
  let busy = $state(false);
  let failed = $state('');

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    if (next !== again) {
      failed = 'The two new passphrases are not the same.';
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
  <h1>Choose a new passphrase</h1>
  <p>Your passphrase was set for you. Choose one only you know before you go on.</p>
  <form onsubmit={submit}>
    <input class="gone" name="username" autocomplete="username" value={user.name} readonly tabindex="-1" aria-hidden="true">
    <label>The one you signed in with
      <input bind:value={old} type="password" autocomplete="current-password" required>
    </label>
    <label>New passphrase
      <input bind:value={next} type="password" autocomplete="new-password" required>
    </label>
    <label>New passphrase, again
      <input bind:value={again} type="password" autocomplete="new-password" required>
    </label>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <button disabled={busy}>{busy ? 'Saving…' : 'Save'}</button>
    <button type="button" class="quiet" onclick={signOut}>Sign out</button>
  </form>
</main>
