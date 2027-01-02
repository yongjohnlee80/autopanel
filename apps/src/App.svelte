<script>
  import { tick } from 'svelte';
  import { Router } from './lib/router.js';
  import { Session } from './lib/session.js';
  import { Speech, pick } from './lib/speech.js';
  import SignIn from './SignIn.svelte';

  // What a signed-in person sees: the members' pages, or the admin host's; and whether it is
  // covered as soon as the session has been idle for too long.
  let { Page, covers = false } = $props();

  const session = new Session();
  // svelte-ignore state_referenced_locally (a page is the one or the other for good)
  if (covers) session.coverWhenIdle();
  const router = new Router();
  const speech = new Speech(pick(navigator.languages));
  const { t, say } = speech;
  document.documentElement.lang = speech.lang;

  let user = $state(null);
  let view = $state('starting'); // starting, unreachable, signin, page
  let over = $state(false); // the session ended: the sign-in is shown, the page is kept behind it
  let notice = $state('');
  let path = $state(router.path);
  let left = null; // what had the focus when the session ended
  let unsaved = $state(false); // signing out was put off: the page holds something that could not be kept
  let leaving = false;

  router.onChange(async (p) => {
    const before = document.activeElement;
    path = p;
    await tick();
    // A page that puts a person somewhere itself, as in a form's first field, knows better.
    const now = document.activeElement;
    if (now === before || now === document.body) toHeading();
  });

  // The application an address belongs to, when this person has it; the first
  // they have for the bare address.
  const app = $derived.by(() => {
    const has = user?.apps ?? [];
    const first = path.split('/')[1];
    return first ? has.find((a) => a === first) : has[0];
  });

  $effect(() => {
    if (view === 'page' && path === '/' && app) router.go(`/${app}`, { replace: true });
  });

  // A person who can't see the page is told of the change by its heading.
  function toHeading() {
    const h = document.querySelector('.page:not([hidden]) h1');
    if (!h) return;
    h.tabIndex = -1;
    h.focus();
  }

  session.onLost(() => {
    left = document.activeElement;
    notice = t('ended_over');
    over = true;
  });

  // The page behind may have a question of its own open (a modal dialog), and a
  // browser lets nothing outside the topmost one be used. So the sign-in over a
  // page is a modal dialog too, opened last, and Escape does not put it away: a browser may close one at the
  // second Escape whatever oncancel says, so the key is stopped too.
  const onTop = (dialog) => dialog.showModal();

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

  async function signedIn(u) {
    const same = over && u.id === user.id;
    user = u; // another person's page is made anew: it is keyed by the account's id
    over = false;
    unsaved = false;
    notice = '';
    view = 'page';
    await tick();
    if (same && left?.isConnected) left.focus();
    else toHeading();
    left = null;
  }

  // What is being written is kept first. When it can't be, that is said, and
  // the second time a person goes without it.
  async function signOut() {
    if (leaving) return;
    leaving = true;
    const kept = await session.parting();
    leaving = false;
    if (over) return; // the session had ended: the sign-in is shown over the page
    if (!kept && !unsaved) {
      unsaved = true;
      setTimeout(() => (unsaved = false), 60_000); // what is written after that is warned of again
      return;
    }
    unsaved = false;
    try {
      await session.signOut();
      notice = '';
    } catch (e) {
      // the page forgets the session either way, but says that the host may not have
      notice = `${t('out_unsure')} ${say(e)}`;
    }
    user = null;
    over = false;
    view = 'signin';
  }

  start();
</script>

<svelte:document onvisibilitychange={() => document.visibilityState === 'visible' && session.lookIdle()} />
<svelte:window onfocus={() => session.lookIdle()} onpageshow={() => session.lookIdle()} />

{#if view === 'starting'}
  <p class="still" aria-live="polite">{t('opening')}</p>
{:else if view === 'unreachable'}
  <main class="card">
    <h1>AutoPanel</h1>
    <p role="alert">{notice}</p>
    <button onclick={start}>{t('again')}</button>
  </main>
{:else}
  {#if view === 'signin'}
    <SignIn {session} {speech} {notice} done={signedIn} />
  {:else if over}
    <dialog class="over" aria-label={t('sign_in')} {@attach onTop} oncancel={(e) => e.preventDefault()}
      onkeydown={(e) => e.key === 'Escape' && e.preventDefault()} onclose={(e) => over && e.currentTarget.showModal()}>
      <SignIn {session} {speech} {notice} done={signedIn} />
    </dialog>
  {/if}
  {#if user}
    {#key user.id}
      <Page {session} {speech} {router} {path} {user} {app} {over} {unsaved} {signOut} changed={() => (user = { ...user, must_change: false })} />
    {/key}
  {/if}
{/if}
