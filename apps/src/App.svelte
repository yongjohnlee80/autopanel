<script>
  import { Session } from './lib/session.js';
  import { say } from './lib/words.js';
  import SignIn from './SignIn.svelte';
  import NewPassphrase from './NewPassphrase.svelte';
  import Home from './Home.svelte';

  const session = new Session();
  let user = $state(null);
  let view = $state('starting'); // starting, unreachable, signin, page
  let notice = $state('');

  session.onLost(() => {
    user = null;
    view = 'signin';
    notice = 'You were signed out. Sign in again.';
  });

  async function start() {
    view = 'starting';
    try {
      user = await session.state();
      view = user ? 'page' : 'signin';
    } catch (e) {
      notice = say(e);
      view = 'unreachable';
    }
  }

  function signedIn(u) {
    user = u;
    notice = '';
    view = 'page';
  }

  async function signOut() {
    try {
      await session.signOut();
      notice = '';
    } catch (e) {
      // the page forgets the session either way, but says that the host may not have
      notice = `Signing out may not have reached the server. ${say(e)}`;
    }
    user = null;
    view = 'signin';
  }

  start();
</script>

{#if view === 'starting'}
  <p class="still" aria-live="polite">Opening…</p>
{:else if view === 'unreachable'}
  <main class="card">
    <h1>AutoPanel</h1>
    <p role="alert">{notice}</p>
    <button onclick={start}>Try again</button>
  </main>
{:else if view === 'signin'}
  <SignIn {session} {notice} done={signedIn} />
{:else if user.must_change}
  <NewPassphrase {session} {user} done={() => (user = { ...user, must_change: false })} {signOut} />
{:else}
  <Home {user} {signOut} />
{/if}
