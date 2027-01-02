<script>
  // The admin host's page: the server, to look at, and a mailbox's own things to change. Which pages a person has is what
  // the core lets them ask (/v1/contracts); each verb checks for itself. Nothing is
  // read by itself: every read is a call, and a page that is left open must still
  // come to the end of its session.
  import { onMount, untrack } from 'svelte';
  import { keepFocus } from '../lib/focus.js';
  import NewPassphrase from '../NewPassphrase.svelte';
  import { FreshCode } from './change.js';
  import { failures, PAGES, pageAt, pathOf, readAt, Reads } from './look.js';
  import words from './words/index.js';
  import Overview from './Overview.svelte';
  import Routes from './Routes.svelte';
  import Stacks from './Stacks.svelte';
  import Mail from './Mail.svelte';
  import Users from './Users.svelte';
  import Log from './Log.svelte';

  let { session: everyones, speech, router, path, user, over, signOut, changed } = $props();
  const session = untrack(() => everyones.mine());
  const own = $derived(speech.with(words));
  const { t, say } = $derived(own);
  onMount(() => keepFocus());
  const VIEWS = { overview: Overview, routes: Routes, stacks: Stacks, mail: Mail, users: Users, log: Log };
  // What each page reads. One that this person may not ask is not asked.
  const ASKS = {
    overview: [['sys.checks'], ['sys.metrics'], ['sys.status'], ['services.list'], ['certs.list'], ['mail.status'], ['mail.queue'], ['sys.update.get']],
    routes: [['gate.route.list'], ['certs.list']],
    stacks: [['services.list']],
    mail: [['mail.status'], ['services.list'], ['mail.account.list'], ['mail.account.joins'], ['mail.queue'], ['auth.user.list']],
    users: [['auth.user.list']],
    log: [['sys.audit.list', { limit: 1000 }]],
  };

  let may = $state.raw(null); // the verbs this person has, each with its contract; null until they are known
  const fresh = new FreshCode((verb, param) => session.call(verb, param));
  let wrong = $state.raw(null); // why they are not
  let seen = $state(0); // reads is not Svelte's to watch: this says that it changed
  const reads = new Reads((verb, param) => session.call(verb, param), () => seen++);
  const of = (verb) => (seen, reads.of(verb));

  const pages = $derived(may ? PAGES.filter(([, verb]) => may.has(verb)).map(([name]) => name) : []);
  const page = $derived(pageAt(path, pages));
  const asked = $derived(may ? ASKS[page].map(([verb]) => verb).filter((v) => may.has(v)) : []);
  const busy = $derived((seen, asked.some((v) => reads.of(v).busy)));
  const failed = $derived((seen, failures(asked, (v) => reads.of(v))));
  const at = $derived((seen, readAt(asked.map((v) => reads.of(v)))));
  const View = $derived(VIEWS[page]);

  // Which sign-in this is: what was asked for one before it sets nothing any more.
  let turn = 0;

  function drop() {
    may = null;
    wrong = null;
    reads.clear();
    fresh.over();
    return ++turn;
  }

  async function begin() {
    const mine = drop();
    try {
      const verbs = (await session.call('api.contracts')).map((c) => [c.verb, c]);
      if (mine === turn) may = new Map(verbs);
    } catch (e) {
      if (mine === turn) wrong = e;
    }
  }

  // Mail's own verbs answer nothing useful before it is set up, so its state is read first.
  async function look() {
    const mine = turn;
    const asks = ASKS[page].filter(([verb]) => may.has(verb));
    const mail = asks.filter(([verb]) => verb.startsWith('mail.') && verb !== 'mail.status');
    await Promise.all(asks.filter((a) => !mail.includes(a)).map(([verb, param]) => reads.read(verb, param)));
    if (mine === turn && reads.of('mail.status').value?.set_up) await Promise.all(mail.map(([verb, param]) => reads.read(verb, param)));
  }

  // Reads some of the page's verbs again, after a change.
  const again = (verbs) => Promise.all(ASKS[page].filter(([verb]) => verbs.includes(verb) && may?.has(verb)).map(([verb, param]) => reads.read(verb, param)));

  $effect(() => {
    if (may && page) untrack(look);
  });
  // The session is over: what was read goes from the document too, not only from sight.
  $effect(() => {
    if (over) untrack(drop);
  });
  // Signed in again over the page: the person may have another role since, so what
  // they have is asked anew, and nothing of before is shown.
  $effect(() => session.onBack(begin));
  untrack(() => !user.must_change && begin());
</script>

<div class="page" hidden={over} inert={over}>
  {#if user.must_change}
    <NewPassphrase {session} {speech} {user} done={() => { changed(); begin(); }} {signOut} />
  {:else}
    <header class="adm">
      <strong>AutoPanel</strong>
      <nav aria-label={t('pages')}>
        {#each pages as p (p)}<a href={pathOf(p)} onclick={router.click} aria-current={p === page ? 'page' : undefined}>{t(p)}</a>{/each}
      </nav>
      <span class="who">{user.name}</span>
      <button class="quiet" onclick={signOut}>{t('sign_out')}</button>
    </header>
    <main class="wide adm">
      {#if may}
        <div class="top">
          <h1>{t(page)}</h1>
          <span class="when">
            <span role="status">{#if busy}{t('reading')}{:else if at}{t('read_at', { time: own.date(at) })}{/if}</span>
            <button class="quiet" onclick={look} disabled={busy}>{t('refresh')}</button>
          </span>
        </div>
        {#each failed as f (f.key)}<p class="bad" role="alert">{f.parts.map((p) => t(p)).join(', ')}{': '}{say(f.error)}{#if f.at}{' '}{t('older_from', { time: own.date(f.at) })}{/if}</p>{/each}
        {#key page}<View speech={own} {router} {of} {may} {session} {again} {fresh} />{/key}
      {:else if wrong}
        <p class="bad" role="alert">{say(wrong)}</p>
        <button onclick={begin}>{t('again')}</button>
      {:else}
        <p class="still" aria-live="polite">{t('opening')}</p>
      {/if}
    </main>
  {/if}
</div>
