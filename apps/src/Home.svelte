<script>
  // The head of every page, and what a signed-in person sees with no application. Mail and
  // the drive each add a page of their own (docs/decisions/site.md): its
  // component by its first name in the address, given session, speech, router,
  // path and user.
  let { user, speech, router, signOut, app } = $props();
  const { t } = $derived(speech);
</script>

<header>
  <strong>AutoPanel</strong>
  {#if user.apps?.length > 1}
    <nav aria-label={t('applications')}>
      {#each user.apps as a (a)}<a href={`/${a}`} onclick={router.click} aria-current={a === app ? 'page' : undefined}>{t(a)}</a>{/each}
    </nav>
  {/if}
  <span class="who">{user.name}</span>
  <button class="quiet" onclick={signOut}>{t('sign_out')}</button>
</header>
{#if !app}
  <main class="card">
    <h1>{t('signed_in')}</h1>
    <p>{t('none_yet')}</p>
  </main>
{/if}
